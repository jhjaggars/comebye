// Package codexlimits reads a Codex subscription's plan limits (issue 158)
// into the provider-neutral shape of internal/usage.
//
// The reader asks `codex app-server` (JSON-RPC, one JSON message per line
// over stdio) with account/rateLimits/read, and merges any
// account/rateLimits/updated notification that arrives before the server
// exits. When that fails (an older codex without the call, no network),
// it falls back to the newest token_count event with rate limits in
// Codex's session logs ($CODEX_HOME/sessions/YYYY/MM/DD/rollout-*.jsonl).
//
// The account is keyed by a hash of Codex's account id (usage.AccountKey):
// the app-server's accountId, or the session log's creator_account_id. No
// login token or credentials file is read, and no email is kept (the
// app-server's account/read, which carries one, is never called).
//
// Where codex is not on PATH there is no reader: Read answers nothing and
// no error.
package codexlimits

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

// Provider is the provider name on a reading.
const Provider = "codex"

// The sources of a reading.
const (
	SourceAppServer  = "app-server"
	SourceSessionLog = "session-log"
)

// DefaultEvery is the least time between two reads of the app-server: each
// read starts a codex process that asks OpenAI's backend.
const DefaultEvery = 5 * time.Minute

// Reader reads this host's Codex plan limits. Its zero value finds codex on
// PATH and its home in $CODEX_HOME or ~/.codex.
type Reader struct {
	// Codex is the codex executable; empty means the one on PATH.
	Codex string
	// Home is Codex's home; empty means $CODEX_HOME, else ~/.codex.
	Home string
	// Every is the least time between two reads (default DefaultEvery).
	Every time.Duration
	// Timeout bounds one app-server read (default 30 seconds).
	Timeout time.Duration
	// Now is the clock (default time.Now).
	Now func() time.Time

	// command makes the app-server process (tests replace it).
	command func(ctx context.Context, codex string) *exec.Cmd

	mu       sync.Mutex
	last     time.Time
	account  string // the last account id the app-server answered, for logs without one
	reported string
}

// Name is the reader's name, for logs.
func (r *Reader) Name() string { return Provider }

func (r *Reader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// codexPath is the codex executable, or "" when codex is not installed.
func (r *Reader) codexPath() string {
	if r.Codex != "" {
		if st, err := os.Stat(r.Codex); err == nil && !st.IsDir() {
			return r.Codex
		}
		return ""
	}
	p, err := exec.LookPath("codex")
	if err != nil {
		return ""
	}
	return p
}

func (r *Reader) home() string {
	if r.Home != "" {
		return r.Home
	}
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(h, ".codex")
}

// Read answers this host's Codex readings: none when codex is not
// installed, or when the last read was less than Every ago. An error says
// why neither the app-server nor the session logs gave a reading; it is
// answered once per distinct cause (a repeat is answered as nil), so a
// caller may log every error it gets.
func (r *Reader) Read(ctx context.Context) ([]usage.Limits, error) {
	codex := r.codexPath()
	if codex == "" {
		return nil, nil
	}
	every := r.Every
	if every <= 0 {
		every = DefaultEvery
	}
	r.mu.Lock()
	now := r.now()
	if !r.last.IsZero() && now.Sub(r.last) < every {
		r.mu.Unlock()
		return nil, nil
	}
	r.last = now
	r.mu.Unlock()

	l, err := r.readAppServer(ctx, codex)
	if err == nil {
		r.setErr("")
		return []usage.Limits{l}, nil
	}
	r.mu.Lock()
	fallbackAcct := r.account
	r.mu.Unlock()
	ll, lerr := LatestFromLogs(filepath.Join(r.home(), "sessions"), fallbackAcct)
	if lerr == nil {
		r.setErr("")
		return []usage.Limits{ll}, nil
	}
	return nil, r.setErr(fmt.Sprintf("codex: app-server: %v; session logs: %v", err, lerr))
}

// setErr records msg as the last error and answers it only when it changed.
func (r *Reader) setErr(msg string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if msg == "" || msg == r.reported {
		if msg == "" {
			r.reported = ""
		}
		return nil
	}
	r.reported = msg
	return errors.New(msg)
}

func (r *Reader) readAppServer(ctx context.Context, codex string) (usage.Limits, error) {
	to := r.Timeout
	if to <= 0 {
		to = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	mk := r.command
	if mk == nil {
		mk = func(ctx context.Context, codex string) *exec.Cmd {
			return exec.CommandContext(ctx, codex, "app-server")
		}
	}
	cmd := mk(ctx, codex)
	cmd.Stderr = nil // what codex says on stderr is not ours to keep
	cmd.WaitDelay = 2 * time.Second
	if r.Home != "" {
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, "CODEX_HOME="+r.Home)
	}
	res, err := Exchange(ctx, cmd)
	if err != nil {
		return usage.Limits{}, err
	}
	if res.AccountID == "" {
		return usage.Limits{}, errors.New("no ChatGPT account (signed out, or an API key)")
	}
	r.mu.Lock()
	r.account = res.AccountID
	r.mu.Unlock()
	l := FromSnapshot(res.Snapshot, res.AccountID, SourceAppServer, r.now())
	if len(l.Windows) == 0 {
		return usage.Limits{}, errors.New("no rate-limit windows in the answer")
	}
	return l, nil
}

// RateLimitWindow is one window, as the app-server protocol has it
// (codex-rs/app-server-protocol, v2 RateLimitWindow).
type RateLimitWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins *int64   `json:"windowDurationMins"`
	ResetsAt           *int64   `json:"resetsAt"` // unix seconds
}

// CreditsSnapshot is the protocol's credits.
type CreditsSnapshot struct {
	HasCredits bool    `json:"hasCredits"`
	Unlimited  bool    `json:"unlimited"`
	Balance    *string `json:"balance"`
}

// RateLimitSnapshot is the protocol's v2 RateLimitSnapshot, the fields this
// reader uses.
type RateLimitSnapshot struct {
	LimitID              *string          `json:"limitId"`
	Primary              *RateLimitWindow `json:"primary"`
	Secondary            *RateLimitWindow `json:"secondary"`
	Credits              *CreditsSnapshot `json:"credits"`
	PlanType             *string          `json:"planType"`
	RateLimitReachedType *string          `json:"rateLimitReachedType"`
	SpendControlReached  *bool            `json:"spendControlReached"`
}

// Merge applies a sparse update (account/rateLimits/updated) to s: a value
// the update has replaces s's; a null leaves s's as it was.
func (s RateLimitSnapshot) Merge(u RateLimitSnapshot) RateLimitSnapshot {
	if u.LimitID != nil {
		s.LimitID = u.LimitID
	}
	s.Primary = mergeWindow(s.Primary, u.Primary)
	s.Secondary = mergeWindow(s.Secondary, u.Secondary)
	if u.Credits != nil {
		s.Credits = u.Credits
	}
	if u.PlanType != nil {
		s.PlanType = u.PlanType
	}
	if u.RateLimitReachedType != nil {
		s.RateLimitReachedType = u.RateLimitReachedType
	}
	if u.SpendControlReached != nil {
		s.SpendControlReached = u.SpendControlReached
	}
	return s
}

func mergeWindow(a, b *RateLimitWindow) *RateLimitWindow {
	if b == nil {
		return a
	}
	if a == nil {
		c := *b
		return &c
	}
	c := *a
	if b.UsedPercent != nil {
		c.UsedPercent = b.UsedPercent
	}
	if b.WindowDurationMins != nil {
		c.WindowDurationMins = b.WindowDurationMins
	}
	if b.ResetsAt != nil {
		c.ResetsAt = b.ResetsAt
	}
	return &c
}

// FromSnapshot is a snapshot as a reading of the account whose Codex
// account id is accountID, seen at seen. The windows are primary and
// secondary, labelled by their length.
func FromSnapshot(s RateLimitSnapshot, accountID, source string, seen time.Time) usage.Limits {
	l := usage.Limits{Provider: Provider, Account: usage.AccountKey(Provider, accountID), Seen: seen.Unix(), Source: source}
	if s.PlanType != nil && *s.PlanType != "unknown" {
		l.Plan = *s.PlanType
	}
	for _, w := range []struct {
		id string
		w  *RateLimitWindow
	}{{"primary", s.Primary}, {"secondary", s.Secondary}} {
		if w.w == nil || w.w.UsedPercent == nil || math.IsNaN(*w.w.UsedPercent) {
			continue
		}
		lw := usage.LimitWindow{ID: w.id, UsedPct: *w.w.UsedPercent, Seen: seen.Unix(), Source: source}
		if w.w.WindowDurationMins != nil && *w.w.WindowDurationMins > 0 {
			lw.WindowMin = int(*w.w.WindowDurationMins)
			lw.Label = WindowLabel(lw.WindowMin)
		}
		if w.w.ResetsAt != nil && *w.w.ResetsAt > 0 {
			lw.ResetsAt = *w.w.ResetsAt
		}
		l.Windows = append(l.Windows, lw)
	}
	extra := map[string]string{}
	if c := s.Credits; c != nil {
		switch {
		case c.Unlimited:
			extra["credits"] = "unlimited"
		case c.Balance != nil && strings.TrimSpace(*c.Balance) != "":
			extra["credits"] = strings.TrimSpace(*c.Balance)
		case !c.HasCredits:
			extra["credits"] = "none"
		}
	}
	if s.RateLimitReachedType != nil && *s.RateLimitReachedType != "" {
		extra["reached"] = strings.ReplaceAll(*s.RateLimitReachedType, "_", " ")
	}
	if len(extra) > 0 {
		l.Extra = extra
	}
	return l
}

// WindowLabel names a window by its length: "5 hours", "7 days", "90 min".
func WindowLabel(min int) string {
	switch {
	case min <= 0:
		return ""
	case min%1440 == 0:
		return plural(min/1440, "day")
	case min%60 == 0:
		return plural(min/60, "hour")
	default:
		return strconv.Itoa(min) + " min"
	}
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return strconv.Itoa(n) + " " + unit + "s"
}
