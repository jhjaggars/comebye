package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/scratch"
	"github.com/jhjaggars/comebye/internal/statusline"
	"github.com/jhjaggars/comebye/internal/usage"
)

// A Claude agent Comebye starts gets the plan-limits status line through
// --settings, first (before --allowedTools, which takes what follows); the
// user's settings.json is not touched (#158).
func TestClaudeStartGetsTheStatusLine(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	userDoc := `{"statusLine":{"type":"command","command":"mine.sh","padding":1}}`
	os.WriteFile(filepath.Join(cfg, "settings.json"), []byte(userDoc), 0o644)
	repo := t.TempDir()
	const sid = "c3eb8f54-0000-4000-8000-000000000003"
	proj := filepath.Join(cfg, "projects", scratch.ProjectDir(repo))
	os.MkdirAll(proj, 0o755)
	os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte("{}\n"), 0o644)
	e := restartServer(t, herdr.AgentInfo{PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusDone, CWD: repo,
		AgentSession: &herdr.AgentSessionInfo{Agent: "claude", Kind: "id", Value: sid}})
	e.s.cfg.StatusLineExe = "/opt/bin/comebye"
	e.fh.set(func(f *fakeLaunchHerdr) {
		e.rf.procs["w1:p1"] = []map[string]any{agentProc("claude", 100, "claude", "--model", "opus", "--allowedTools", "Bash(comebye report:*)")}
	})
	code, r := e.post(t, `{"agent":"w1:p1"}`)
	if code != 200 {
		t.Fatalf("restart = %d %v", code, r)
	}
	settings := filepath.Join(statusline.Dir(e.s.cfg.StateDir), "settings.json")
	want := `["--settings","` + settings + `","--resume","` + sid + `","--model","opus","--allowedTools","Bash(comebye report:*)"]`
	if got := e.startArgs(t, 0); got != want {
		t.Fatalf("start args = %s\nwant %s", got, want)
	}
	var m struct {
		StatusLine struct {
			Command string
			Padding int
		} `json:"statusLine"`
	}
	b, _ := os.ReadFile(settings)
	if err := json.Unmarshal(b, &m); err != nil || m.StatusLine.Command != "/opt/bin/comebye statusline --state-dir "+e.s.cfg.StateDir || m.StatusLine.Padding != 1 {
		t.Fatalf("settings = %s %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(cfg, "settings.json")); string(b) != userDoc {
		t.Fatal("the user's settings.json was changed")
	}
}

// Readings the status line dropped in the spool are this host's limits at
// the next ask.
func TestUsageLimitsTakesInTheSpool(t *testing.T) {
	e := restartServer(t)
	if e.s.usage == nil || e.s.usage.limits == nil {
		t.Fatal("plan limits are off")
	}
	acct := usage.AccountKey("claude", "acct-test-1")
	now := time.Now().Unix()
	if err := usage.WriteLimitsSpool(usage.LimitsSpoolDir(e.s.cfg.StateDir), usage.Limits{Provider: "claude", Account: acct, Plan: "max",
		Windows: []usage.LimitWindow{{ID: "five_hour", UsedPct: 37, ResetsAt: now + 3600, Seen: now}}, Seen: now}); err != nil {
		t.Fatal(err)
	}
	w := do(e.s, "GET", "/api/usage/limits", userHdr, "")
	var snap usage.LimitsSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(snap.Limits) != 1 || snap.Limits[0].Account != acct || snap.Limits[0].Windows[0].UsedPct != 37 || snap.Limits[0].Windows[0].Host != "desk" {
		t.Fatalf("limits = %s", w.Body)
	}
	if strings.Contains(w.Body.String(), "acct-test-1") {
		t.Fatal("the account id itself was answered")
	}
}

type fakeLimitReader struct {
	ls  []usage.Limits
	err error
	n   int
}

func (f *fakeLimitReader) Read(ctx context.Context) ([]usage.Limits, error) {
	f.n++
	return f.ls, f.err
}

// An in-server reader (Codex's) is read at each usage pass, and what it
// read is this host's limits; a reader's error leaves the others' readings.
func TestUsageLimitReadersAreRecorded(t *testing.T) {
	e := restartServer(t)
	if e.s.usage == nil || e.s.usage.limits == nil {
		t.Fatal("plan limits are off")
	}
	acct := usage.AccountKey("codex", "acct-test-2")
	now := time.Now().Unix()
	ok := &fakeLimitReader{ls: []usage.Limits{{Provider: "codex", Account: acct, Plan: "plus", Source: "app-server",
		Windows: []usage.LimitWindow{{ID: "primary", Label: "5 hours", WindowMin: 300, UsedPct: 12, ResetsAt: now + 3600, Seen: now}}, Seen: now}}}
	bad := &fakeLimitReader{err: errors.New("codex: no answer")}
	e.s.cfg.Usage.LimitReaders = []LimitReader{bad, ok}
	e.s.usageOnce(context.Background())
	if ok.n != 1 || bad.n != 1 {
		t.Fatalf("reads = %d, %d", ok.n, bad.n)
	}
	w := do(e.s, "GET", "/api/usage/limits", userHdr, "")
	var snap usage.LimitsSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snap); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(snap.Limits) != 1 || snap.Limits[0].Provider != "codex" || snap.Limits[0].Windows[0].UsedPct != 12 || snap.Limits[0].Windows[0].Host != "desk" {
		t.Fatalf("limits = %s", w.Body)
	}
}
