package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver/pi"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// idleHolders is a holders' service of dir that outlives the server of the
// rig it is made for: that one waits for it, also as the test ends.
func idleHolders(t *testing.T, dir string) func(context.Context) error {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return func(context.Context) error {
		return holder.Daemon(ctx, holder.DaemonOptions{Dir: dir, Logf: func(string, ...any) {}})
	}
}

// The stream setting is one choice, off, claude or on; its older name turns
// claude on and both off, and never takes pi along or away unasked.
func TestStreamSetting(t *testing.T) {
	r, _ := newStreamRig(t, func(c *Config) {
		c.Stream.Pi = pi.New(pi.Options{Dir: t.TempDir(), Bin: func() string { return "" }})
		c.Stream.Install = func(context.Context) (string, error) { return "", nil }
		c.Stream.Daemon = idleHolders(t, c.Stream.Driver.Dir)
	})
	for _, x := range []struct{ put, mode string }{
		{"", streamOff},
		{`{"claude_stream":true}`, streamClaude},
		{`{"stream":"on"}`, streamAll},
		{`{"claude_stream":true}`, streamAll}, // an older CLI or app saying "on" again
		{`{"default_kind":"claude"}`, streamAll},
		{`{"stream":"claude"}`, streamClaude},
		{`{"stream":"on"}`, streamAll},
		{`{"claude_stream":false}`, streamOff},
		{`{"claude_stream":true}`, streamClaude},
		{`{"stream":"off"}`, streamOff},
	} {
		if x.put != "" {
			if code, body := r.put(t, x.put); code != http.StatusOK {
				t.Fatalf("%s: %d %s", x.put, code, body)
			}
		}
		var v settingsView
		decode(t, do(r.s, "GET", "/api/settings", setUser, ""), &v)
		if v.ClaudeStream.Mode != x.mode || v.ClaudeStream.On != (x.mode != streamOff) {
			t.Errorf("after %s: %+v, want %s", x.put, v.ClaudeStream, x.mode)
		}
		if got := r.s.streamsKind("pi"); got != (x.mode == streamAll) {
			t.Errorf("after %s: pi over the stream: %v", x.put, got)
		}
		if got := r.s.streamsKind("claude"); got != (x.mode != streamOff) {
			t.Errorf("after %s: claude over the stream: %v", x.put, got)
		}
	}
	if code, body := r.put(t, `{"stream":"both"}`); code != http.StatusBadRequest || !strings.Contains(body, "stream") {
		t.Errorf("an unknown value: %d %s", code, body)
	}
	hub := newSettingsRig(t, nil)
	if code, body := hub.put(t, `{"stream":"on"}`); code != http.StatusBadRequest || !strings.Contains(body, "runs no agents") {
		t.Errorf("a hub that runs no agents: %d %s", code, body)
	}
}

// With claude alone on, a pi launch goes to herdr as before; with pi on it
// does not touch herdr.
func TestStreamSettingChoosesPisRuntime(t *testing.T) {
	r, d := newStreamRig(t, func(c *Config) {
		c.Stream.Install = func(context.Context) (string, error) { return "", nil }
		c.Stream.Daemon = idleHolders(t, c.Stream.Driver.Dir)
	})
	r.s.cfg.Stream.Pi = pi.New(pi.Options{Dir: d.Dir, Bin: func() string { return "/opt/pi" }})
	if code, body := r.put(t, `{"stream":"on"}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if code, m := r.launch(t, `{"dir":"ROOT/repo","kind":"pi"}`); code == http.StatusOK || r.fh.called("workspace.create") {
		t.Fatalf("on: %d %v; herdr's workspace.create called: %v", code, m, r.fh.called("workspace.create"))
	}
	if code, body := r.put(t, `{"stream":"claude"}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if code, m := r.launch(t, `{"dir":"ROOT/repo","kind":"pi"}`); code != http.StatusOK || !r.fh.called("workspace.create") {
		t.Fatalf("claude: %d %v", code, m)
	}
}

// A streamed pi's model and thinking level are switched on its session, and it
// keeps them through a restart.
func TestSwitchModelOfAStreamedPi(t *testing.T) { t.Run("pi", testSwitchModelOfAStreamedPi) }

func testSwitchModelOfAStreamedPi(t *testing.T) {
	r, a := streamedW(t)
	if _, err := r.h.ledger.Add(ledger.Entry{ID: "h1", AgentID: "desk/" + a.PaneID, PaneID: a.PaneID, AgentName: "w", Host: "desk", Status: ledger.Running, Worktree: r.repo}); err != nil {
		t.Fatal(err)
	}
	path := "/api/agents/" + a.PaneID + "/model"
	if code, m := r.call(path, `{"model":"fake/nosuch"}`); code != 400 || m["code"] != "unknown_model" {
		t.Fatalf("an unknown model: %d %v", code, m)
	}
	if m := r.must(path, `{"model":"fake/two","thinking":"high"}`); m["runs"] != "fake/two" {
		t.Fatalf("switched: %v", m)
	}
	if e, _ := r.h.ledger.ByAgent("desk/" + a.PaneID); e.Model != "fake/two" {
		t.Errorf("the handoff has %q", e.Model)
	}
	on := func() {
		t.Helper()
		r.say(a.PaneID, "x")
		got, _ := r.h.drv.Get(context.Background(), a.PaneID)
		if got.StateLabels["model"] != "fake/two" || got.StateLabels["thinking"] != "high" || claudeSession(got) != claudeSession(a) {
			t.Errorf("runs %v on %s", got.StateLabels, claudeSession(got))
		}
	}
	on()
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	r.idle(r.h, a.PaneID)
	on()
	r.working(a.PaneID, "[[long]] build")
	if code, m := r.call(path, `{"model":"fake/three"}`); code != 409 || m["code"] != "agent_busy" {
		t.Errorf("while it works: %d %v", code, m)
	}
}

// What an extension asks is named in the list by its own words.
func TestDescribeBlockedOnAPiDialog(t *testing.T) {
	for _, x := range []struct {
		d           dialog.Dialog
		kind, label string
	}{
		{dialog.Dialog{Kind: pi.ConfirmDialog, Title: "Run it?", Question: "make deploy"}, "question", "question (Run it?)"},
		{dialog.Dialog{Kind: pi.SelectDialog, Title: "Which color?"}, "question", "question (Which color?)"},
		{dialog.Dialog{Kind: pi.TextDialog, Title: "An extension asks", Question: "What name?"}, "question", "question (What name?)"},
		{dialog.Dialog{Kind: pi.ScreenDialog, Title: "An extension wants its own screen"}, "choice", "an extension's screen, which shows only in a terminal"},
	} {
		if got, _ := describeBlocked(&x.d, nil); got.Kind != x.kind || got.Label != x.label {
			t.Errorf("%s: %+v", x.d.Kind, got)
		}
	}
}

// A project's own pi settings, which a streamed pi passes over, are warned of
// where one starts, and only there.
func TestPiSkipsAProjectsOwnSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	r, _ := newStreamRig(t, nil)
	dir := t.TempDir()
	if w := r.s.piSkips("pi", dir); w != "" {
		t.Errorf("a plain folder: %s", w)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".pi", "extensions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if w := r.s.piSkips("pi", dir); !strings.Contains(w, "/trust") || !strings.Contains(w, ".pi") {
		t.Errorf("a folder with pi extensions: %q", w)
	}
	if w := r.s.piSkips("claude", dir); w != "" {
		t.Errorf("claude: %s", w)
	}
	b, _ := json.Marshal(map[string]any{dir: true})
	home, _ := os.UserHomeDir()
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".pi", "agent", "trust.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if w := r.s.piSkips("pi", dir); w != "" {
		t.Errorf("a trusted one: %s", w)
	}
}
