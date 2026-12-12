package statusline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/usage"
)

var t0 = time.Unix(1738400000, 0) // before both fixture resets

// doc is a fixture with its project directory moved to proj.
func doc(t *testing.T, name, proj string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return bytes.ReplaceAll(b, []byte("/work/proj"), []byte(proj))
}

type harness struct {
	state, cfg, proj string
	env              map[string]string
	authCalls        int
	auth             string // fixture name
	shellCalls       []string
	shellOut         string
	shellErr         error
	now              time.Time
}

func newHarness(t *testing.T) *harness {
	h := &harness{state: t.TempDir(), cfg: t.TempDir(), proj: t.TempDir(), auth: "auth_status.json", now: t0}
	h.env = map[string]string{"CLAUDE_CONFIG_DIR": h.cfg, "HOME": t.TempDir()}
	return h
}

func (h *harness) run(t *testing.T, stdin []byte) string {
	t.Helper()
	var out bytes.Buffer
	Run(context.Background(), Config{StateDir: h.state, Stdin: stdin, Stdout: &out, Stderr: &out,
		Getenv: func(k string) string { return h.env[k] },
		Now:    func() time.Time { return h.now },
		AuthStatus: func(context.Context) ([]byte, error) {
			h.authCalls++
			return os.ReadFile(filepath.Join("testdata", h.auth))
		},
		Shell: func(_ context.Context, cmd string, in []byte) ([]byte, error) {
			h.shellCalls = append(h.shellCalls, cmd)
			if !bytes.Equal(in, stdin) {
				t.Errorf("the user's command got another stdin")
			}
			return []byte(h.shellOut), h.shellErr
		}})
	return out.String()
}

// spool is what the tap left for the server.
func (h *harness) spool(t *testing.T) []usage.Limits {
	t.Helper()
	ents, _ := os.ReadDir(usage.LimitsSpoolDir(h.state))
	var out []usage.Limits
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(usage.LimitsSpoolDir(h.state), e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var l usage.Limits
		if err := json.Unmarshal(b, &l); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	return out
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	b, _ := json.Marshal(v)
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseWindowsFromTheDocumentedFixture(t *testing.T) {
	in, err := Parse(doc(t, "full.json", "/p"))
	if err != nil {
		t.Fatal(err)
	}
	w := in.Windows(t0)
	if len(w) != 2 {
		t.Fatalf("windows = %+v", w)
	}
	if w[0].ID != "five_hour" || w[0].UsedPct != 23.5 || w[0].ResetsAt != 1738425600 || w[0].WindowMin != 300 || w[0].Seen != t0.Unix() {
		t.Errorf("five_hour = %+v", w[0])
	}
	if w[1].ID != "seven_day" || w[1].UsedPct != 41.2 || w[1].ResetsAt != 1738857600 || w[1].WindowMin != 7*24*60 {
		t.Errorf("seven_day = %+v", w[1])
	}
	if in.Model.DisplayName != "Opus" || in.Workspace.ProjectDir != "/p" {
		t.Errorf("input = %+v", in)
	}
}

func TestResetsAtForms(t *testing.T) {
	for raw, want := range map[string]int64{
		`1738425600`: 1738425600, `1738425600000`: 1738425600, `"2025-02-01T16:00:00Z"`: 1738425600,
		`"1738425600"`: 1738425600, `null`: 0, ``: 0, `-5`: 0, `"soon"`: 0,
	} {
		if got := resetsAt(json.RawMessage(raw)); got != want {
			t.Errorf("resetsAt(%s) = %d, want %d", raw, got, want)
		}
	}
}

func TestAccountFromAuthStatusKeepsNoEmail(t *testing.T) {
	b, _ := os.ReadFile("testdata/auth_status.json")
	a, ok := AccountFromAuthStatus(b)
	if !ok || a.Plan != "max_5x" || a.Key != usage.AccountKey("claude", "00000000-0000-4000-8000-0000000000aa") {
		t.Fatalf("account = %+v %v", a, ok)
	}
	if strings.Contains(a.Key, "@") || strings.Contains(a.Plan, "@") {
		t.Fatal("an email in the account")
	}
	// An account id wins over the organisation; subscriptionType stands in for a missing tier.
	a2, _ := AccountFromAuthStatus([]byte(`{"loggedIn":true,"accountUuid":"acct-test-1","orgId":"org-test-1","subscriptionType":"pro"}`))
	if a2.Key != usage.AccountKey("claude", "acct-test-1") || a2.Plan != "pro" {
		t.Errorf("account = %+v", a2)
	}
	for _, in := range []string{`{"loggedIn":false,"orgId":"x"}`, `{"loggedIn":true}`, `{"orgId":"x"}`, `not json`, ``,
		`{"loggedIn":true,"orgId":"someone@example.com"}`} {
		if a, ok := AccountFromAuthStatus([]byte(in)); ok {
			t.Errorf("%s: account %+v", in, a)
		}
	}
}

func TestRunRecordsAndChainsTheUsersStatusLine(t *testing.T) {
	h := newHarness(t)
	writeJSON(t, filepath.Join(h.cfg, "settings.json"), map[string]any{"statusLine": map[string]any{"type": "command", "command": "~/.claude/mine.sh"}})
	h.shellOut = "my line\nsecond row\n"
	out := h.run(t, doc(t, "full.json", h.proj))
	if out != "my line\nsecond row\n" {
		t.Fatalf("printed %q", out)
	}
	if len(h.shellCalls) != 1 || h.shellCalls[0] != "~/.claude/mine.sh" {
		t.Fatalf("ran %v", h.shellCalls)
	}
	sp := h.spool(t)
	if len(sp) != 1 {
		t.Fatalf("spool = %+v", sp)
	}
	l := sp[0]
	if l.Provider != "claude" || l.Account != usage.AccountKey("claude", "00000000-0000-4000-8000-0000000000aa") || l.Plan != "max_5x" ||
		len(l.Windows) != 2 || l.Source != Source || l.Seen != t0.Unix() {
		t.Fatalf("reading = %+v", l)
	}
	// The second run reads the account from the cache.
	h.run(t, doc(t, "full.json", h.proj))
	if h.authCalls != 1 {
		t.Errorf("claude auth status ran %d times", h.authCalls)
	}
	// After the cache's life it is asked again.
	h.now = t0.Add(accountTTL + time.Second)
	h.run(t, doc(t, "full.json", h.proj))
	if h.authCalls != 2 {
		t.Errorf("claude auth status ran %d times after the cache aged", h.authCalls)
	}
	noEmailUnder(t, h.state)
}

// noEmailUnder fails when any file under dir holds an email.
func noEmailUnder(t *testing.T, dir string) {
	t.Helper()
	filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			b, _ := os.ReadFile(p)
			if usage.HasEmail(string(b)) || bytes.Contains(b, []byte("@")) {
				t.Errorf("%s holds an email: %s", p, b)
			}
		}
		return nil
	})
}

func TestRunWithoutRateLimitsRecordsNothing(t *testing.T) {
	h := newHarness(t)
	out := h.run(t, doc(t, "no_limits.json", h.proj))
	if len(h.spool(t)) != 0 || h.authCalls != 0 {
		t.Fatalf("recorded without rate_limits: %+v, %d auth calls", h.spool(t), h.authCalls)
	}
	// No status line of the user's: a minimal one.
	if want := "Opus · " + filepath.Base(h.proj) + "\n"; out != want {
		t.Errorf("printed %q, want %q", out, want)
	}
	if len(h.shellCalls) != 0 {
		t.Errorf("ran %v", h.shellCalls)
	}
}

func TestRunMinimalShowsTheWindows(t *testing.T) {
	h := newHarness(t)
	out := h.run(t, doc(t, "full.json", h.proj))
	if want := "Opus · " + filepath.Base(h.proj) + " · 5h 24% · 7d 41%\n"; out != want {
		t.Errorf("printed %q, want %q", out, want)
	}
}

func TestRunSignedOutRecordsNothingAndAsksAgainLater(t *testing.T) {
	h := newHarness(t)
	h.auth = "auth_signed_out.json"
	h.run(t, doc(t, "full.json", h.proj))
	h.run(t, doc(t, "full.json", h.proj))
	if len(h.spool(t)) != 0 || h.authCalls != 1 {
		t.Fatalf("spool %+v, %d auth calls", h.spool(t), h.authCalls)
	}
	h.now = t0.Add(accountNegTTL + time.Second)
	h.auth = "auth_status.json"
	h.run(t, doc(t, "full.json", h.proj))
	if len(h.spool(t)) != 1 || h.authCalls != 2 {
		t.Fatalf("after sign-in: spool %+v, %d auth calls", h.spool(t), h.authCalls)
	}
}

func TestRunNeverFails(t *testing.T) {
	h := newHarness(t)
	// Not JSON, empty, and a state directory that cannot be written: a line all the same.
	for _, in := range []string{"", "{", "null", `{"rate_limits":{"five_hour":{"used_percentage":"lots"}}}`} {
		if out := h.run(t, []byte(in)); out != "claude\n" {
			t.Errorf("%q: printed %q", in, out)
		}
	}
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, nil, 0o600)
	h.state = filepath.Join(f, "under-a-file")
	if out := h.run(t, doc(t, "full.json", h.proj)); !strings.HasPrefix(out, "Opus") {
		t.Errorf("printed %q", out)
	}
	// The user's command failing prints nothing, as it would have alone.
	h = newHarness(t)
	writeJSON(t, filepath.Join(h.cfg, "settings.json"), map[string]any{"statusLine": map[string]any{"type": "command", "command": "false"}})
	h.shellOut, h.shellErr = "partial", errors.New("exit status 1")
	if out := h.run(t, doc(t, "full.json", h.proj)); out != "" {
		t.Errorf("printed %q for a failed command", out)
	}
	if len(h.spool(t)) != 1 {
		t.Errorf("the reading was lost when the user's command failed")
	}
}

func TestRunUnderItsOwnGuardPrintsNothing(t *testing.T) {
	h := newHarness(t)
	h.env[GuardEnv] = "1"
	if out := h.run(t, doc(t, "full.json", h.proj)); out != "" || len(h.spool(t)) != 0 {
		t.Fatalf("printed %q", out)
	}
}

func TestUserCommandRanksTheSettingsFiles(t *testing.T) {
	h := newHarness(t)
	in, _ := Parse(doc(t, "full.json", h.proj))
	get := func(k string) string { return h.env[k] }
	if c := UserCommand(in, get); c != "" {
		t.Fatalf("no settings: %q", c)
	}
	writeJSON(t, filepath.Join(h.cfg, "settings.json"), map[string]any{"statusLine": map[string]any{"type": "command", "command": "user.sh"}})
	if c := UserCommand(in, get); c != "user.sh" {
		t.Fatalf("user: %q", c)
	}
	writeJSON(t, filepath.Join(h.proj, ".claude", "settings.json"), map[string]any{"statusLine": map[string]any{"type": "command", "command": "project.sh"}})
	if c := UserCommand(in, get); c != "project.sh" {
		t.Fatalf("project: %q", c)
	}
	// The tap itself is passed over: no loop.
	writeJSON(t, filepath.Join(h.proj, ".claude", "settings.local.json"), map[string]any{"statusLine": map[string]any{"type": "command", "command": "/opt/comebye statusline --state-dir /s"}})
	if c := UserCommand(in, get); c != "project.sh" {
		t.Fatalf("local tap: %q", c)
	}
	writeJSON(t, filepath.Join(h.proj, ".claude", "settings.local.json"), map[string]any{"statusLine": map[string]any{"type": "command", "command": "local.sh"}})
	if c := UserCommand(in, get); c != "local.sh" {
		t.Fatalf("local: %q", c)
	}
	// HOME/.claude when CLAUDE_CONFIG_DIR is not set.
	delete(h.env, "CLAUDE_CONFIG_DIR")
	writeJSON(t, filepath.Join(h.env["HOME"], ".claude", "settings.json"), map[string]any{"statusLine": map[string]any{"command": "home.sh"}})
	in.Workspace.ProjectDir, in.Cwd, in.Workspace.CurrentDir = "", "", ""
	if c := UserCommand(in, get); c != "home.sh" {
		t.Fatalf("home: %q", c)
	}
}

// A window Claude Code dropped after its reset: the reading names only the
// week, and the store keeps the five hours' last reading, marked passed.
func TestAWindowThatDisappearsAfterReset(t *testing.T) {
	h := newHarness(t)
	h.run(t, doc(t, "full.json", h.proj))
	st, err := usage.OpenLimits(filepath.Join(h.state, "limits.json"), "host-a")
	if err != nil {
		t.Fatal(err)
	}
	if n := st.IngestSpool(usage.LimitsSpoolDir(h.state)); n != 1 {
		t.Fatalf("ingested %d", n)
	}
	h.now = time.Unix(1738425600+60, 0) // past the five hours' reset
	h.run(t, doc(t, "week_only.json", h.proj))
	if sp := h.spool(t); len(sp) != 1 || len(sp[0].Windows) != 1 || sp[0].Windows[0].ID != "seven_day" {
		t.Fatalf("spool = %+v", sp)
	}
	st.IngestSpool(usage.LimitsSpoolDir(h.state))
	m := usage.MergeLimits(st.Snapshot().Limits, h.now)
	if len(m) != 1 || len(m[0].Windows) != 2 {
		t.Fatalf("merged = %+v", m)
	}
	five, week := m[0].Windows[0], m[0].Windows[1]
	if five.ID != "five_hour" || !five.Passed || five.UsedPct != 23.5 {
		t.Errorf("five_hour = %+v", five)
	}
	if week.ID != "seven_day" || week.Passed || week.UsedPct != 44 || week.Seen != h.now.Unix() {
		t.Errorf("seven_day = %+v", week)
	}
}

func TestRunWithARealShell(t *testing.T) {
	h := newHarness(t)
	writeJSON(t, filepath.Join(h.cfg, "settings.json"), map[string]any{"statusLine": map[string]any{
		"type": "command", "command": `read -r l; case "$l" in *rate_limits*) echo "saw $` + GuardEnv + `";; esac`}})
	var out bytes.Buffer
	Run(context.Background(), Config{StateDir: h.state, Stdin: []byte(`{"rate_limits":{}}` + "\n"), Stdout: &out,
		Getenv: func(k string) string { return h.env[k] }})
	if out.String() != "saw 1\n" {
		t.Fatalf("printed %q", out.String())
	}
}
