package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeClaudeHost puts the sign-in tests' fake claude first on PATH, with a
// throw-away HOME and no CLAUDE_CONFIG_DIR: `claude auth status` says signed
// in once $HOME/.claude/fake-ok exists. It returns HOME.
func fakeClaudeHost(t *testing.T) string {
	t.Helper()
	home, bin := t.TempDir(), t.TempDir()
	src, err := os.ReadFile("../signin/testdata/claude")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "claude"), src, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	return home
}

func signInFake(t *testing.T, home string, onboarded bool) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "fake-ok"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if onboarded {
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"numStartups":1,"hasCompletedOnboarding":true}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A worker start for a Claude that is not signed in is refused before any
// worktree or pane is made, with the kind and the reason for the hub; a
// signed-in Claude whose first-run screens were never answered is refused
// too. Signed in and set up, it starts.
func TestWorkerRefusedUntilClaudeIsReady(t *testing.T) {
	home := fakeClaudeHost(t)
	root, repo, wtRoot := workerTree(t)
	fh, client := startFakeLaunchHerdr(t)
	wts := []map[string]any{{"path": repo, "branch": "main", "is_linked_worktree": false, "label": "proj"}}
	fh.set(func(f *fakeLaunchHerdr) { f.hook = worktreeHook(t, &wts, nil) })

	for _, c := range []struct {
		name, reason, says string
	}{
		{"signed out", notReadySignIn, "Claude is not signed in on desk"},
		{"first run", notReadyFirstRun, "first-run setup"},
	} {
		if c.reason == notReadyFirstRun {
			signInFake(t, home, false)
		}
		s := newWorkerServer(t, client, root, wtRoot) // a fresh server: the sign-in state is cached a minute
		s.kindReady = nil
		fh.set(func(f *fakeLaunchHerdr) { f.calls = nil })
		code, r := startWorkerReq(t, s, `{"repo":"`+repo+`","branch":"fix/x","kind":"claude","prompt":"brief"}`)
		if code != 409 || r["code"] != codeNotReady || r["kind"] != "claude" || r["reason"] != c.reason || !strings.Contains(r["message"].(string), c.says) {
			t.Fatalf("%s: %d %v", c.name, code, r)
		}
		for _, m := range fh.methods() {
			if m == "worktree.create" || m == "agent.start" || m == "workspace.create" {
				t.Fatalf("%s: herdr was asked to %s", c.name, m)
			}
		}
		// The host's settings say the same, for the Peers card.
		v := s.settingsView()
		if got := v.AgentReady["claude"]; got.Ready || got.Reason != c.reason {
			t.Fatalf("%s: settings agent_ready = %+v", c.name, got)
		}
		if _, ok := v.Tools["git"]; !ok {
			t.Fatalf("%s: tools = %v", c.name, v.Tools)
		}
	}

	signInFake(t, home, true)
	s := newWorkerServer(t, client, root, wtRoot)
	s.kindReady = nil
	if code, r := startWorkerReq(t, s, `{"repo":"`+repo+`","branch":"fix/x","kind":"claude","prompt":"brief"}`); code != 200 {
		t.Fatalf("ready: %d %v", code, r)
	}
	if got := s.settingsView().AgentReady["claude"]; !got.Ready {
		t.Fatalf("ready: settings say %+v", got)
	}
}

// A user's release of a held handoff starts the worker anyway: the check may
// be wrong (Claude configured some way comebye does not see).
func TestWorkerIgnoreReady(t *testing.T) {
	fakeClaudeHost(t)
	root, repo, wtRoot := workerTree(t)
	fh, client := startFakeLaunchHerdr(t)
	wts := []map[string]any{{"path": repo, "branch": "main", "is_linked_worktree": false, "label": "proj"}}
	fh.set(func(f *fakeLaunchHerdr) { f.hook = worktreeHook(t, &wts, nil) })
	s := newWorkerServer(t, client, root, wtRoot)
	s.kindReady = nil
	if code, r := startWorkerReq(t, s, `{"repo":"`+repo+`","branch":"fix/y","kind":"claude","prompt":"brief","ignore_ready":true}`); code != 200 {
		t.Fatalf("released: %d %v", code, r)
	}
}

// No answer is not a reason to refuse: a host with no claude on PATH (or one
// too old for `auth status`) is ready as far as the check knows, and so is a
// pi whose model listing failed; a pi that lists no models is not.
func TestReadyOfUnknownIsReady(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	s := newServer(t, Config{HostName: "desk"}, nil, nil)
	s.kindReady = nil
	if r := s.readyOf(context.Background(), "claude"); !r.Ready {
		t.Fatalf("no claude: %+v", r)
	}
	s.listModels = func(context.Context, string) *modelCatalog { return &modelCatalog{Kind: "pi", Error: "pi: not found"} }
	if r := s.readyOf(context.Background(), "pi"); !r.Ready {
		t.Fatalf("pi listing failed: %+v", r)
	}
	s2 := newServer(t, Config{HostName: "desk"}, nil, nil)
	s2.kindReady = nil
	s2.listModels = func(context.Context, string) *modelCatalog { return &modelCatalog{Kind: "pi"} }
	if r := s2.readyOf(context.Background(), "pi"); r.Ready || r.Reason != notReadyNoModels {
		t.Fatalf("pi with no models: %+v", r)
	}
}

// -test-agents-ready makes every kind ready on a -test-mode hub (a browser
// check's throwaway HOME has no Claude sign-in), and is ignored without
// -test-mode, so a real hub still refuses a signed-out Claude.
func TestAgentsReadyOverrideOnlyInTestMode(t *testing.T) {
	fakeClaudeHost(t) // signed out
	root, _, wtRoot := workerTree(t)
	_, client := startFakeLaunchHerdr(t)
	for _, c := range []struct {
		name            string
		testMode, ready bool
		want            bool
	}{
		{"override in test mode", true, true, true},
		{"override without test mode", false, true, false},
		{"test mode without override", true, false, false},
	} {
		s := newWorkerServer(t, client, root, wtRoot)
		s.kindReady = nil
		s.cfg.TestMode, s.cfg.TestAgentsReady = c.testMode, c.ready
		r := s.readyOf(context.Background(), "claude")
		if r.Ready != c.want {
			t.Fatalf("%s: ready %v, want %v (%+v)", c.name, r.Ready, c.want, r)
		}
		if !c.want && r.Reason != notReadySignIn {
			t.Fatalf("%s: reason %q", c.name, r.Reason)
		}
		if e := s.notReadyError(context.Background(), "claude"); (e == nil) != c.want {
			t.Fatalf("%s: refusal %v", c.name, e)
		}
	}
}
