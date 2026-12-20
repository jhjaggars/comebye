package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/idle"
)

// streamRig is a settings rig whose host can run streamed agents: a claude
// driver over an empty holders directory, claude installed.
func newStreamRig(t *testing.T, mod func(*Config)) (*settingsRig, *claude.Driver) {
	t.Helper()
	hdir, err := os.MkdirTemp("", "hs") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(hdir) })
	d := &claude.Driver{Dir: hdir, Bin: func() string { return "/opt/comebye/claude/" + claude.Version + "/claude" }}
	r := newSettingsRig(t, func(c *Config) {
		c.Stream = StreamConfig{Driver: d}
		if mod != nil {
			mod(c)
		}
	})
	r.s.findExec = func(name string) bool { return name == "claude" || name == "pi" }
	return r, d
}

func (f *fakeLaunchHerdr) called(method string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.Method == method {
			return true
		}
	}
	return false
}

// Off (the default), a claude launch goes to herdr as before, even where
// the host can stream; on, it does not touch herdr.
func TestClaudeStreamSettingChoosesTheRuntime(t *testing.T) {
	r, _ := newStreamRig(t, nil)
	var v settingsView
	decode(t, do(r.s, "GET", "/api/settings", setUser, ""), &v)
	if v.ClaudeStream.On || !v.ClaudeStream.Available || v.ClaudeStream.Version != claude.Version {
		t.Fatalf("default: %+v", v.ClaudeStream)
	}
	if code, m := r.launch(t, `{"dir":"ROOT/repo","kind":"claude"}`); code != http.StatusOK || !r.fh.called("workspace.create") || m["stream"] != nil {
		t.Fatalf("off: %d %v; herdr's workspace.create called: %v", code, m, r.fh.called("workspace.create"))
	}

	r2, _ := newStreamRig(t, func(c *Config) {
		// Its preparation does nothing here: no install, no service.
		c.Stream.Install = func(context.Context) (string, error) { return "", nil }
		c.Stream.Daemon = func(ctx context.Context) error { <-ctx.Done(); return nil }
	})
	if code, body := r2.put(t, `{"claude_stream":true}`); code != http.StatusOK {
		t.Fatalf("turn on: %d %s", code, body)
	}
	if !r2.s.streamOn() {
		t.Fatal("the setting did not turn on")
	}
	// No holders' service runs in this test: the start is refused, by
	// the stream, and herdr is never asked for a workspace.
	code, m := r2.launch(t, `{"dir":"ROOT/repo","kind":"claude"}`)
	if code != http.StatusServiceUnavailable || m["code"] != "holders_not_running" || r2.fh.called("workspace.create") {
		t.Fatalf("on: %d %v; herdr's workspace.create called: %v", code, m, r2.fh.called("workspace.create"))
	}
	// Another kind still goes to herdr.
	if code, m := r2.launch(t, `{"dir":"ROOT/repo","kind":"pi"}`); code != http.StatusOK || !r2.fh.called("workspace.create") {
		t.Fatalf("pi with it on: %d %v", code, m)
	}
	if code, _ := r2.put(t, `{"claude_stream":false}`); code != http.StatusOK || r2.s.streamOn() {
		t.Fatalf("turn off: %d, on %v", code, r2.s.streamOn())
	}
}

// A host that runs no agents (a hub only) refuses the setting.
func TestClaudeStreamSettingNeedsAgents(t *testing.T) {
	r := newSettingsRig(t, nil)
	if code, body := r.put(t, `{"claude_stream":true}`); code != http.StatusBadRequest || !strings.Contains(body, "claude_stream") {
		t.Fatalf("%d %s", code, body)
	}
	var v settingsView
	decode(t, do(r.s, "GET", "/api/settings", setUser, ""), &v)
	if v.ClaudeStream.Available || v.ClaudeStream.On {
		t.Fatalf("%+v", v.ClaudeStream)
	}
}

// Turning it on installs the pinned claude when it is missing and starts
// the holders' service; the settings say how it went.
func TestTurningClaudeStreamOnPreparesTheHost(t *testing.T) {
	var mu sync.Mutex
	installed := ""
	r, d := newStreamRig(t, nil)
	d.Bin = func() string { mu.Lock(); defer mu.Unlock(); return installed }
	ctx, cancel := context.WithCancel(context.Background())
	daemonDone := make(chan struct{})
	t.Cleanup(func() { cancel(); <-daemonDone })
	r.s.cfg.Stream.Install = func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		installed = "/opt/comebye/claude/" + claude.Version + "/claude"
		return installed, nil
	}
	r.s.cfg.Stream.Daemon = func(context.Context) error {
		defer close(daemonDone)
		return holder.Daemon(ctx, holder.DaemonOptions{Dir: d.Dir, Exe: os.Args[0], Logf: t.Logf})
	}
	if code, body := r.put(t, `{"claude_stream":true}`); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		var v settingsView
		decode(t, do(r.s, "GET", "/api/settings", setUser, ""), &v)
		cs := v.ClaudeStream
		if cs.State == "ready" && cs.Installed && cs.Holders && cs.On {
			break
		}
		if cs.State == "failed" || time.Now().After(deadline) {
			t.Fatalf("%+v", cs)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Park, restart, reset and a model switch refuse a streamed agent, by
// name, until they work on one (H10); a herdr agent is not refused.
func TestStreamedAgentRefusals(t *testing.T) {
	root, _ := launchTree(t)
	fh, client := startFakeLaunchHerdr(t)
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{
			{PaneID: "held-0123456789ab", Name: "streamy", Agent: "claude", Status: herdr.StatusIdle, CWD: root + "/repo",
				StateLabels: map[string]string{"runtime": claude.Runtime}},
			{PaneID: "w1:p1", WorkspaceID: "w1", Name: "herdy", Agent: "claude", Status: herdr.StatusIdle, CWD: root + "/repo"},
		}
	})
	m := managerWith(t, client, "desk", 2)
	s := newServer(t, Config{ReadLines: 100, HostName: "desk", LaunchRoots: []string{root}, StateDir: t.TempDir()}, client, m)
	ctx := context.Background()
	check := func(what string, code string, msg string) {
		t.Helper()
		if code != codeStreamed || !strings.Contains(msg, "streamy runs over the stream") || !strings.Contains(msg, "remove it and start a new one") {
			t.Errorf("%s: %s %q", what, code, msg)
		}
	}
	_, lerr := s.parkAgent(ctx, parkBody{Agent: "held-0123456789ab"}, "me")
	if lerr == nil {
		t.Fatal("park: not refused")
	}
	check("park", lerr.code, lerr.message)
	_, lerr = s.restartAgent(ctx, restartBody{Agent: "held-0123456789ab"}, "me")
	if lerr == nil {
		t.Fatal("restart: not refused")
	}
	check("restart", lerr.code, lerr.message)
	status, payload := s.resetLocal(ctx, "held-0123456789ab", resetBody{})
	p, _ := payload.(map[string]string)
	if status != http.StatusConflict {
		t.Errorf("reset: %d %v", status, payload)
	}
	check("reset", p["code"], p["message"])
	status, payload = s.switchModel(ctx, "streamy", switchBody{Model: "opus"})
	p, _ = payload.(map[string]string)
	if status != http.StatusConflict {
		t.Errorf("model switch: %d %v", status, payload)
	}
	check("model switch", p["code"], p["message"])
	// Nothing parks one by itself: the park suggestion and the automatic
	// park both stop at parkBlock.
	if why := s.parkBlock(ctx, m.Agents()[0], time.Hour, time.Now(), holdOpts{}); !strings.Contains(why, "stream") && m.Agents()[0].Name == "streamy" {
		t.Errorf("parkBlock(streamy) = %q", why)
	}
	for _, a := range m.Agents() {
		if a.Name == "streamy" {
			if why := s.parkBlock(ctx, a, time.Hour, time.Now(), holdOpts{}); !strings.Contains(why, "stream") {
				t.Errorf("parkBlock(streamy) = %q", why)
			}
		}
	}
	if lerr := s.streamedRefusal("herdy", "a restart"); lerr != nil {
		t.Errorf("a herdr agent was refused: %v", lerr.message)
	}
}

// A streamed agent keeps the host up: a hold while it works (renewed each
// look), one of a day from when it began to wait on the user, none when it
// is idle or gone.
func TestStreamHolds(t *testing.T) {
	r, _ := newStreamRig(t, nil)
	s := r.s
	var mu sync.Mutex
	var agents []herdr.AgentInfo
	set := func(status herdr.AgentStatus, bg int) {
		mu.Lock()
		defer mu.Unlock()
		a := herdr.AgentInfo{PaneID: "held-0123456789ab", Name: "streamy", Agent: "claude", Status: status, StateLabels: map[string]string{"runtime": claude.Runtime}}
		for range bg {
			a.Background = append(a.Background, herdr.BackgroundTask{Kind: "bash", Label: "sleep"})
		}
		agents = []herdr.AgentInfo{a}
	}
	s.streamList = func(context.Context) ([]herdr.AgentInfo, error) {
		mu.Lock()
		defer mu.Unlock()
		return append([]herdr.AgentInfo(nil), agents...), nil
	}
	dir := idle.HoldsDir(s.cfg.StateDir)
	hold := func(now time.Time) *idle.Hold {
		for _, h := range idle.ActiveHolds(dir, now) {
			if h.Name == "stream-held-0123456789ab" {
				return &h
			}
		}
		return nil
	}
	t0 := time.Now()
	set(herdr.StatusIdle, 0)
	s.syncStreamHolds(t0)
	if h := hold(t0); h != nil {
		t.Fatalf("idle: held %+v", h)
	}
	set(herdr.StatusWorking, 0)
	s.syncStreamHolds(t0)
	h := hold(t0)
	if h == nil || !strings.Contains(h.Reason, "streamy is working") {
		t.Fatalf("working: %+v", h)
	}
	first := h.Until
	time.Sleep(1100 * time.Millisecond) // holds keep whole seconds
	s.syncStreamHolds(time.Now())
	if h := hold(time.Now()); h == nil || !h.Until.After(first) {
		t.Fatalf("working, a look later: not renewed: %+v (was until %v)", h, first)
	}
	set(herdr.StatusIdle, 0)
	s.syncStreamHolds(time.Now())
	if h := hold(time.Now()); h != nil {
		t.Fatalf("idle again: still held %+v", h)
	}
	// Idle with a background task that will wake it: held.
	set(herdr.StatusIdle, 1)
	s.syncStreamHolds(time.Now())
	if hold(time.Now()) == nil {
		t.Fatal("idle with a background task: not held")
	}
	set(herdr.StatusIdle, 0)
	s.syncStreamHolds(time.Now())

	// Waiting on the user: a day from when it began, not renewed.
	set(herdr.StatusBlocked, 0)
	tb := time.Now()
	s.syncStreamHolds(tb)
	h = hold(tb)
	if h == nil || !strings.Contains(h.Reason, "waits on the user") || h.Until.Sub(tb) < 23*time.Hour || h.Until.Sub(tb) > 25*time.Hour {
		t.Fatalf("blocked: %+v", h)
	}
	s.syncStreamHolds(tb.Add(time.Hour))
	if h2 := hold(tb); h2 == nil || !h2.Until.Equal(h.Until) {
		t.Fatalf("blocked an hour later: %+v, want until %v", h2, h.Until)
	}
	s.syncStreamHolds(tb.Add(25 * time.Hour))
	if h := hold(tb); h != nil {
		t.Fatalf("blocked past a day: still held %+v", h)
	}
	// Taken over in a terminal: a day from when, in case it is forgotten.
	tt := time.Now()
	mu.Lock()
	agents = []herdr.AgentInfo{{PaneID: "held-0123456789ab", Name: "streamy", Agent: "claude", Status: herdr.StatusWorking,
		StateLabels: map[string]string{"runtime": claude.Runtime}, Taken: &herdr.Taken{Since: tt}}}
	mu.Unlock()
	s.syncStreamHolds(tt)
	if h := hold(tt); h == nil || !strings.Contains(h.Reason, "taken over in a terminal") || h.Until.Sub(tt) < 23*time.Hour {
		t.Fatalf("taken over: %+v", h)
	}
	s.syncStreamHolds(tt.Add(25 * time.Hour))
	if h := hold(tt); h != nil {
		t.Fatalf("taken over for more than a day: still held %+v", h)
	}
	// Gone: its hold goes too.
	set(herdr.StatusWorking, 0)
	s.syncStreamHolds(time.Now())
	mu.Lock()
	agents = nil
	mu.Unlock()
	s.syncStreamHolds(time.Now())
	if h := hold(time.Now()); h != nil {
		t.Fatalf("gone: still held %+v", h)
	}
	if _, err := os.Stat(filepath.Join(dir, "stream-held-0123456789ab")); !os.IsNotExist(err) {
		t.Fatalf("the hold file is still there: %v", err)
	}
}

// The plan's limits come from the stream's rate-limit events.
func TestStreamLimitWindows(t *testing.T) {
	u5, u7 := 0.07, 0.42
	at := time.Unix(1_800_000_000, 0)
	wins := claude.LimitWindows(claude.RateLimitInfo{Status: "allowed", UnifiedWindows: map[string]claude.RateWindow{
		"five_hour": {Utilization: &u5, ResetsAt: 1_800_003_600},
		"seven_day": {Utilization: &u7, ResetsAt: 1_800_300_000},
		"other":     {Utilization: &u7},
	}}, at)
	if len(wins) != 2 || wins[0].ID != "five_hour" || wins[0].UsedPct != 7 || wins[0].ResetsAt != 1_800_003_600 || wins[0].WindowMin != 300 ||
		wins[1].ID != "seven_day" || wins[1].UsedPct != 42 || wins[0].Seen != at.Unix() || wins[0].Source != claude.LimitsSource {
		t.Fatalf("%+v", wins)
	}
}

// The holders' unit gives the agents the PATH herdr's unit gives its panes,
// and lets the host's env file change it.
func TestHolderUnitPath(t *testing.T) {
	path := func(file string) string {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(string(b), "\n") {
			if p, ok := strings.CutPrefix(l, "Environment=PATH="); ok {
				return p
			}
		}
		return ""
	}
	unit := "../../deploy/comebye-agents.service"
	if got, herdr := path(unit), path("../../tools/worker/scripts/bootstrap-user.sh"); got == "" || got != herdr || !strings.HasPrefix(got, "%h/.local/bin:") {
		t.Fatalf("the holders' PATH is %q, herdr's %q", got, herdr)
	}
	b, _ := os.ReadFile(unit)
	// EnvironmentFile= wins over Environment= (systemd.exec(5)).
	if !strings.Contains(string(b), "\nEnvironmentFile=-%h/.config/comebye/env\n") {
		t.Error("the unit does not read ~/.config/comebye/env")
	}
	// A changed unit must replace the one installed before it.
	const current = "b387c4fc3c276aaa53ff329c1f8a584b33e9bd022a32dedd73b29a068c26e31c"
	if sum := fmt.Sprintf("%x", sha256.Sum256(b)); sum != current {
		t.Errorf("deploy/comebye-agents.service changed: add %s to oldHolderUnits (if a release had it), and put %s here", current, sum)
	}
	if slices.Contains(oldHolderUnits, current) {
		t.Error("oldHolderUnits has the current unit")
	}
}

// The unit v0.5.80 installed is replaced and the service restarted; the
// user's own is left alone, and a failed restart is tried again.
func TestOldHolderUnitIsReplaced(t *testing.T) {
	old := "[Unit]\nDescription=an earlier release's\n"
	was := oldHolderUnits
	oldHolderUnits = append(slices.Clone(was), fmt.Sprintf("%x", sha256.Sum256([]byte(old))))
	t.Cleanup(func() { oldHolderUnits = was })
	const unit = "[Unit]\nDescription=this release's\n"
	const restarted = "daemon-reload|try-restart comebye-agents.service"
	for _, c := range []struct {
		name, installed string
		fail            bool
		want, calls     string
	}{
		{name: "none installed", want: ""},
		{name: "an earlier release's", installed: old, want: unit, calls: restarted},
		{name: "this release's", installed: unit, want: unit},
		{name: "changed by the user", installed: old + "# mine\nEnvironment=PATH=/opt/bin\n", want: old + "# mine\nEnvironment=PATH=/opt/bin\n"},
		{name: "the restart fails", installed: old, fail: true, want: old, calls: restarted},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			p := filepath.Join(home, ".config", "systemd", "user", "comebye-agents.service")
			if c.installed != "" {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(c.installed), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			err := updateHolderUnit(context.Background(), unit, func(_ context.Context, args ...string) error {
				calls = append(calls, strings.Join(args, " "))
				if c.fail && args[0] == "try-restart" {
					return errors.New("no bus")
				}
				return nil
			})
			if (err != nil) != c.fail {
				t.Fatalf("err = %v", err)
			}
			if got, _ := os.ReadFile(p); string(got) != c.want {
				t.Errorf("the unit is now %q, want %q", got, c.want)
			}
			if got := strings.Join(calls, "|"); got != c.calls {
				t.Errorf("systemctl: %q, want %q", got, c.calls)
			}
		})
	}
}
