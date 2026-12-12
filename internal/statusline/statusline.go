// Package statusline is Comebye's tap on Claude Code's status line (#158).
//
// Comebye starts its Claude agents with --settings naming a status line
// command of its own, `comebye statusline` (the user's settings.json is
// never edited). Claude Code runs it after each reply with a JSON document
// on stdin; when the session is on a Pro, Max or Ultra subscription, that
// document holds rate_limits.five_hour and .seven_day (used_percentage,
// resets_at). The tap records them as a plan-limits reading of the account
// (a hash of its id, from `claude auth status`), then runs the status line
// command the user configured, with the same stdin, and prints its output,
// so the user's status line looks as it did. Nothing in it may fail the
// status line: any error of the tap's own is dropped.
package statusline

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

// Provider is the plan-limits provider this tap reads.
const Provider = "claude"

// Source names this reader on a reading.
const Source = "statusline"

// GuardEnv is set for the user's command, so a status line that itself
// runs `comebye statusline` does not run it again.
const GuardEnv = "COMEBYE_STATUSLINE"

// Input is the part of Claude Code's status line document the tap uses.
type Input struct {
	Cwd       string `json:"cwd"`
	Workspace struct {
		CurrentDir string `json:"current_dir"`
		ProjectDir string `json:"project_dir"`
	} `json:"workspace"`
	Model struct {
		DisplayName string `json:"display_name"`
	} `json:"model"`
	RateLimits *struct {
		FiveHour *Window `json:"five_hour"`
		SevenDay *Window `json:"seven_day"`
	} `json:"rate_limits"`
}

// Window is one rate-limit window as the status line gives it. Both fields
// may be missing or null.
type Window struct {
	UsedPercentage *float64        `json:"used_percentage"`
	ResetsAt       json.RawMessage `json:"resets_at"`
}

// Parse reads a status line document. A document that is not JSON is an
// error; any field may be missing.
func Parse(b []byte) (Input, error) {
	var in Input
	err := json.Unmarshal(b, &in)
	return in, err
}

// windowSpecs are the windows the status line documents, in its names.
var windowSpecs = []struct {
	id, label string
	min       int
}{
	{"five_hour", "5 hours", 5 * 60},
	{"seven_day", "7 days", 7 * 24 * 60},
}

// Windows are the rate-limit windows in the document, as limit windows
// seen at now. None when rate_limits is absent (not a subscriber, or
// before the session's first reply); a window Claude Code dropped (its
// reset passed) is simply not there, and the store keeps its last reading.
func (in Input) Windows(now time.Time) []usage.LimitWindow {
	if in.RateLimits == nil {
		return nil
	}
	var out []usage.LimitWindow
	for i, w := range []*Window{in.RateLimits.FiveHour, in.RateLimits.SevenDay} {
		if w == nil || w.UsedPercentage == nil || math.IsNaN(*w.UsedPercentage) || math.IsInf(*w.UsedPercentage, 0) {
			continue
		}
		s := windowSpecs[i]
		out = append(out, usage.LimitWindow{ID: s.id, Label: s.label, WindowMin: s.min,
			UsedPct: *w.UsedPercentage, ResetsAt: resetsAt(w.ResetsAt), Seen: now.Unix(), Source: Source})
	}
	return out
}

// resetsAt reads resets_at: unix seconds (documented), tolerating
// milliseconds and an RFC 3339 string. 0 when unknown.
func resetsAt(raw json.RawMessage) int64 {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		if f > 1e12 { // milliseconds
			f /= 1000
		}
		if f > 0 && f < 1e11 {
			return int64(f)
		}
		return 0
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Unix()
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// Account is the subscription account a session runs on, as stored: a key
// (a hash of the account or organisation id) and the plan. Never an email.
type Account struct {
	Key  string `json:"key,omitempty"`
	Plan string `json:"plan,omitempty"`
}

// AccountFromAuthStatus maps `claude auth status --json` to an account:
// the key hashes the account id when there is one, else the organisation
// id; the plan is planTier, else subscriptionType. ok is false when the
// answer says signed out, has no id, or is not on a claude.ai login. Only
// these fields are read; the rest of the answer (an email among it) is
// dropped here.
func AccountFromAuthStatus(b []byte) (Account, bool) {
	var st struct {
		LoggedIn         *bool  `json:"loggedIn"`
		AuthMethod       string `json:"authMethod"`
		AccountUUID      string `json:"accountUuid"`
		AccountID        string `json:"accountId"`
		OrgID            string `json:"orgId"`
		SubscriptionType string `json:"subscriptionType"`
		PlanTier         string `json:"planTier"`
	}
	if json.Unmarshal(b, &st) != nil || st.LoggedIn == nil || !*st.LoggedIn {
		return Account{}, false
	}
	id := firstNonEmpty(st.AccountUUID, st.AccountID, st.OrgID)
	if id == "" || usage.HasEmail(id) {
		return Account{}, false
	}
	plan := firstNonEmpty(st.PlanTier, st.SubscriptionType)
	if usage.HasEmail(plan) {
		plan = ""
	}
	return Account{Key: usage.AccountKey(Provider, id), Plan: plan}, true
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s = strings.TrimSpace(s); s != "" {
			return s
		}
	}
	return ""
}

// Account cache: `claude auth status` runs at most every accountTTL per
// Claude config directory (a failed or signed-out answer is retried
// sooner), so the status line stays fast.
const (
	accountTTL    = 10 * time.Minute
	accountNegTTL = 2 * time.Minute
	authTimeout   = 5 * time.Second
	userTimeout   = 10 * time.Second
)

type accountCache struct {
	Config string `json:"config"` // a hash of the Claude config directory
	Key    string `json:"key,omitempty"`
	Plan   string `json:"plan,omitempty"`
	At     int64  `json:"at"`
}

// Dir is the tap's own directory under a state directory: its account
// cache and the settings files Comebye hands Claude.
func Dir(stateDir string) string { return filepath.Join(stateDir, "statusline") }

// Config is one run of the tap.
type Config struct {
	StateDir string
	Stdin    []byte
	Stdout   io.Writer
	Stderr   io.Writer
	Getenv   func(string) string
	Now      func() time.Time
	// AuthStatus runs `claude auth status --json` (tests replace it).
	AuthStatus func(ctx context.Context) ([]byte, error)
	// Shell runs the user's status line command with stdin (tests
	// replace it): its stdout, and an error when it failed.
	Shell func(ctx context.Context, command string, stdin []byte) ([]byte, error)
}

// Run records the limits in the document and prints the user's status
// line. It never fails: an error of the tap's own is dropped, and the
// user's command failing prints nothing, as it would have without the tap.
func Run(ctx context.Context, c Config) {
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Getenv == nil {
		c.Getenv = os.Getenv
	}
	if c.AuthStatus == nil {
		c.AuthStatus = claudeAuthStatus
	}
	if c.Shell == nil {
		c.Shell = func(ctx context.Context, command string, stdin []byte) ([]byte, error) {
			return runShell(ctx, command, stdin, c.Stderr)
		}
	}
	in, perr := Parse(c.Stdin)
	if c.Getenv(GuardEnv) != "" {
		return // the user's own status line ran us again: print nothing
	}
	// The user's status line and the account lookup run side by side.
	type userOut struct {
		b   []byte
		ok  bool
		has bool
	}
	uc := make(chan userOut, 1)
	go func() {
		cmd := UserCommand(in, c.Getenv)
		if cmd == "" {
			uc <- userOut{}
			return
		}
		uctx, cancel := context.WithTimeout(ctx, userTimeout)
		defer cancel()
		b, err := c.Shell(uctx, cmd, c.Stdin)
		uc <- userOut{b: b, ok: err == nil, has: true}
	}()
	var wins []usage.LimitWindow
	if perr == nil && c.StateDir != "" {
		wins = in.Windows(c.Now())
	}
	if len(wins) > 0 {
		if acct, ok := c.account(ctx); ok {
			_ = usage.WriteLimitsSpool(usage.LimitsSpoolDir(c.StateDir), usage.Limits{Provider: Provider, Account: acct.Key,
				Plan: acct.Plan, Windows: wins, Seen: c.Now().Unix(), Source: Source})
		}
	}
	u := <-uc
	switch {
	case u.has && u.ok:
		_, _ = c.Stdout.Write(u.b)
	case !u.has:
		fmt.Fprintln(c.Stdout, Minimal(in, wins))
	}
}

// Minimal is the status line printed when the user has none of their own:
// the model, the directory and the limits.
func Minimal(in Input, wins []usage.LimitWindow) string {
	var parts []string
	if m := strings.TrimSpace(in.Model.DisplayName); m != "" {
		parts = append(parts, m)
	}
	if d := firstNonEmpty(in.Workspace.CurrentDir, in.Cwd); d != "" {
		parts = append(parts, filepath.Base(d))
	}
	short := map[string]string{"five_hour": "5h", "seven_day": "7d"}
	for _, w := range wins {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", short[w.ID], w.UsedPct))
	}
	if len(parts) == 0 {
		return "claude"
	}
	return strings.Join(parts, " · ")
}

// account is the session's account, from the cache when it is fresh.
func (c Config) account(ctx context.Context) (Account, bool) {
	cfgDir := claudeConfigDir(c.Getenv)
	h := sha256.Sum256([]byte(cfgDir))
	cfgKey := hex.EncodeToString(h[:8])
	path := filepath.Join(Dir(c.StateDir), "claude-account-"+cfgKey+".json")
	now := c.Now()
	if b, err := os.ReadFile(path); err == nil {
		var ac accountCache
		if json.Unmarshal(b, &ac) == nil && ac.Config == cfgKey {
			age := now.Sub(time.Unix(ac.At, 0))
			if ac.Key != "" && age >= 0 && age < accountTTL {
				return Account{Key: ac.Key, Plan: ac.Plan}, true
			}
			if ac.Key == "" && age >= 0 && age < accountNegTTL {
				return Account{}, false
			}
		}
	}
	actx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	out, _ := c.AuthStatus(actx) // a signed-out claude exits 1 and still answers
	acct, ok := AccountFromAuthStatus(out)
	ac := accountCache{Config: cfgKey, At: now.Unix()}
	if ok {
		ac.Key, ac.Plan = acct.Key, acct.Plan
	}
	if b, err := json.Marshal(ac); err == nil {
		_ = writeFile(path, b)
	}
	return acct, ok
}

func claudeConfigDir(getenv func(string) string) string {
	if d := getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".claude")
}

func claudeAuthStatus(ctx context.Context) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "claude", "auth", "status", "--json")
	cmd.Env = append(os.Environ(), GuardEnv+"=1")
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

func runShell(ctx context.Context, command string, stdin []byte, stderr io.Writer) ([]byte, error) {
	sh := "sh"
	if p, err := exec.LookPath("bash"); err == nil {
		sh = p
	}
	cmd := exec.CommandContext(ctx, sh, "-c", command)
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Env = append(os.Environ(), GuardEnv+"=1")
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(b)
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		_ = os.Remove(tmp.Name())
	}
	return werr
}
