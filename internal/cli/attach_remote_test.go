package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const farID = "held-0123456789ab"

func farAgents(host, id, name string) string {
	return `{"agents":[
 {"id":"` + host + `/` + id + `","host":"` + host + `","pane_id":"` + id + `","name":"` + name + `","agent":"claude","agent_status":"idle","cwd":"/work/proj","state_labels":{"runtime":"stream"}},
 {"id":"lab/held-aaaaaaaaaaaa","host":"lab","pane_id":"held-aaaaaaaaaaaa","name":"near","agent":"claude","agent_status":"working","cwd":"/work/other","state_labels":{"runtime":"stream"}},
 {"id":"lab/w1:p1","host":"lab","pane_id":"w1:p1","name":"herdy","agent":"claude","agent_status":"idle"}
],"hosts":[{"name":"lab","local":true,"status":"ok"},{"name":"far","status":"ok"},{"name":"-oProxyCommand=x","status":"ok"},{"name":"bad host","status":"ok"}]}`
}

// newHop is a user's terminal with a fake ssh on PATH that records its
// arguments and exits with $FAKE_SSH_STATUS.
func newHop(t *testing.T, agents string) (*Env, string, string, func() string) {
	t.Helper()
	noCallers(t)
	f, e, out, errb := newFake(t)
	f.answers["GET /api/agents"] = answer{body: agents}
	bin, home, log := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "ssh.log")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\" >> " + log + "; done\nprintf -- '--end--\\n' >> " + log + "\nexit ${FAKE_SSH_STATUS:-0}\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	env := map[string]string{"HOME": home, "COMEBYE_HOLDERS_DIR": t.TempDir(), "HERDR_PANE_ID": "", "COMEBYE_AGENT_ID": ""}
	old := e.Getenv
	e.Getenv = func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return old(k)
	}
	oldT := termCheck
	termCheck = func(*Env) bool { return true }
	t.Cleanup(func() { termCheck = oldT })
	return e, home, log, func() string { return out.String() + errb.String() }
}

func sshCalls(t *testing.T, log string) [][]string {
	b, _ := os.ReadFile(log)
	var calls [][]string
	var cur []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "--end--" {
			calls = append(calls, cur)
			cur = nil
		} else if l != "" {
			cur = append(cur, l)
		}
	}
	return calls
}

func TestAttachHopsOverSSH(t *testing.T) {
	e, home, log, _ := newHop(t, farAgents("far", farID, "distant"))
	// No worker config: plain ssh.
	if code := run(e, "attach", "distant", "--now", "--yes"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	want := "-t -- far .local/bin/comebye attach --here --now --yes " + farID
	if c := sshCalls(t, log); len(c) != 1 || strings.Join(c[0], " ") != want {
		t.Fatalf("ssh %q, want %q", c, want)
	}
	// The worker tool's private config, when there is one.
	cfg := filepath.Join(home, ".local", "state", "comebye-worker", "far", "ssh_config")
	os.MkdirAll(filepath.Dir(cfg), 0o700)
	os.WriteFile(cfg, []byte("Host far\n"), 0o600)
	os.Remove(log)
	if code := run(e, "attach", "far/"+farID); code != 0 {
		t.Fatal(code)
	}
	want = "-F " + cfg + " -t -- far .local/bin/comebye attach --here " + farID
	if c := sshCalls(t, log); len(c) != 1 || strings.Join(c[0], " ") != want {
		t.Fatalf("ssh %q, want %q", c, want)
	}
}

func TestWorkerConfigFollowsItsOverrides(t *testing.T) {
	e, home, _, _ := newHop(t, "{}")
	state := filepath.Join(t.TempDir(), "elsewhere")
	os.MkdirAll(filepath.Join(state, "far"), 0o700)
	cfg := filepath.Join(state, "far", "ssh_config")
	os.WriteFile(cfg, nil, 0o600)
	if got := workerSSHConfig(e, "far"); got != "" {
		t.Fatalf("found %q", got)
	}
	// state_dir in the worker's config file.
	os.MkdirAll(filepath.Join(home, ".config", "comebye-worker"), 0o700)
	os.WriteFile(filepath.Join(home, ".config", "comebye-worker", "config"), []byte("# c\nstate_dir = \""+state+"\"\n"), 0o600)
	if got := workerSSHConfig(e, "far"); got != cfg {
		t.Fatalf("state_dir: %q", got)
	}
	// XDG_STATE_HOME, with no config file.
	os.Remove(filepath.Join(home, ".config", "comebye-worker", "config"))
	xdg := t.TempDir()
	os.MkdirAll(filepath.Join(xdg, "comebye-worker", "far"), 0o700)
	os.WriteFile(filepath.Join(xdg, "comebye-worker", "far", "ssh_config"), nil, 0o600)
	old := e.Getenv
	e.Getenv = func(k string) string {
		if k == "XDG_STATE_HOME" {
			return xdg
		}
		return old(k)
	}
	if got := workerSSHConfig(e, "far"); got != filepath.Join(xdg, "comebye-worker", "far", "ssh_config") {
		t.Fatalf("xdg: %q", got)
	}
}

func TestWatchHopsWithItsFlags(t *testing.T) {
	e, _, log, _ := newHop(t, farAgents("far", farID, "distant"))
	if code := run(e, "watch", "distant", "--lines", "7"); code != 0 {
		t.Fatal(code)
	}
	want := "-t -- far .local/bin/comebye watch --here --lines 7 " + farID
	if c := sshCalls(t, log); len(c) != 1 || strings.Join(c[0], " ") != want {
		t.Fatalf("ssh %q, want %q", c, want)
	}
}

func TestHopPassesBackTheExitStatusAndSaysWhatFailed(t *testing.T) {
	e, _, _, all := newHop(t, farAgents("far", farID, "distant"))
	t.Setenv("FAKE_SSH_STATUS", "3")
	if code := run(e, "attach", "distant"); code != 3 {
		t.Fatalf("exit %d", code)
	}
	t.Setenv("FAKE_SSH_STATUS", "255")
	if code := run(e, "attach", "distant"); code != 255 && code != 1 {
		t.Fatalf("exit %d", code)
	}
	if s := all(); !strings.Contains(s, "could not reach far over ssh (tried `ssh far`)") || !strings.Contains(s, "`ssh far` works from here") {
		t.Fatalf("message: %s", s)
	}
}

func TestHopRefusesAnAgentBeforeSSH(t *testing.T) {
	e, _, log, _ := newHop(t, farAgents("far", farID, "distant"))
	old := e.Getenv
	e.Getenv = func(k string) string {
		if k == "COMEBYE_AGENT_ID" {
			return heldID
		}
		return old(k)
	}
	for _, v := range []string{"attach", "watch"} {
		if code := run(e, v, "distant"); code == 0 {
			t.Fatal("ran")
		}
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("ssh ran")
	}
}

func TestHopChecksWhatTheHubSays(t *testing.T) {
	for _, c := range []struct{ name, host, id, agent string }{
		{"a host that is an option", "-oProxyCommand=x", farID, "evil"},
		{"a host with a space", "bad host", farID, "evil"},
		{"an id that is a command", "far", "held-0123456789ab; rm -rf ~", "evil"},
		{"an id that is a pane", "far", "w1:p1", "evil"},
		{"a host the hub does not list", "stranger", farID, "evil"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _, log, _ := newHop(t, farAgents(c.host, c.id, c.agent))
			_ = run(e, "attach", c.agent)
			if _, err := os.Stat(log); err == nil {
				t.Fatal("ssh ran")
			}
		})
	}
}

func TestHopNeverShowsAnAgentsControlCharacters(t *testing.T) {
	e, _, _, all := newHop(t, farAgents("-oProxyCommand=x", farID, "evil\\u001b]0;pwn\\u0007\\nname"))
	_ = run(e, "attach", "-oProxyCommand=x/"+farID)
	if s := all(); strings.ContainsAny(s, "\x1b\x07") {
		t.Fatalf("%q", s)
	}
	// And in the list.
	e, _, _, all = newHop(t, strings.Replace(farAgents("far", farID, "x"), `"name":"x"`, `"name":"a\u001b[2Jb"`, 1))
	e.Stdin = strings.NewReader("9\n")
	_ = run(e, "attach")
	if s := all(); strings.ContainsAny(s, "\x1b") || !strings.Contains(s, "a[2Jb") {
		t.Fatalf("%q", s)
	}
}

func TestAttachListsAndPicks(t *testing.T) {
	e, _, log, all := newHop(t, farAgents("far", farID, "distant"))
	e.Stdin = strings.NewReader("1\n")
	if code := run(e, "attach"); code != 0 {
		t.Fatalf("exit %d: %s", code, all())
	}
	s := all()
	for _, w := range []string{"distant", "far", "idle", "proj", "near", "working", "other"} {
		if !strings.Contains(s, w) {
			t.Errorf("list lacks %q: %s", w, s)
		}
	}
	if strings.Contains(s, "herdy") {
		t.Errorf("a herdr agent is listed: %s", s)
	}
	if c := sshCalls(t, log); len(c) != 1 || !strings.HasSuffix(strings.Join(c[0], " "), farID) {
		t.Fatalf("ssh %q", c)
	}
	// A bad number does nothing.
	os.Remove(log)
	e.Stdin = strings.NewReader("7\n")
	if code := run(e, "attach"); code == 0 {
		t.Fatal("picked")
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("ssh ran")
	}
}

func TestAttachWithoutAgentOffATerminalIsAUsageError(t *testing.T) {
	e, _, _, _ := newHop(t, farAgents("far", farID, "distant"))
	termCheck = func(*Env) bool { return false }
	for _, v := range []string{"attach", "watch"} {
		if code := run(e, v); code != 2 {
			t.Fatalf("%s: exit %d", v, code)
		}
	}
}

func TestHopNeverGoesOnAndKnowsNoNames(t *testing.T) {
	e, _, log, _ := newHop(t, farAgents("far", farID, "distant"))
	// What the other side runs: --here, an agent that is not there is an error, no ssh.
	if code := run(e, "attach", "--here", "distant"); code == 0 {
		t.Fatal("ran")
	}
	if code := run(e, "watch", "--here", "distant"); code == 0 {
		t.Fatal("ran")
	}
	if code := run(e, "attach", "--here"); code != 2 {
		t.Fatal(code)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("ssh ran")
	}
}

func TestAttachUnknownName(t *testing.T) {
	e, _, log, all := newHop(t, farAgents("far", farID, "distant"))
	if code := run(e, "attach", "nobody"); code == 0 || !strings.Contains(all(), "no streamed agent") {
		t.Fatalf("%d %s", code, all())
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("ssh ran")
	}
}
