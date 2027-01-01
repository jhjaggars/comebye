package cli

import (
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

func noCallers(t *testing.T, ids ...string) {
	old := callerAgents
	callerAgents = func() []string { return ids }
	t.Cleanup(func() { callerAgents = old })
}

// Attach and watch are the user's alone: an agent is refused before anything
// else is looked at, whichever way it shows that it is one.
func TestAttachRefusesAgents(t *testing.T) {
	terminal := map[string]string{"COMEBYE_AGENT_ID": "", "HERDR_PANE_ID": ""}
	for _, c := range []struct {
		name    string
		env     map[string]string
		callers []string
		refused bool
	}{
		{"a held agent", map[string]string{"COMEBYE_AGENT_ID": heldID, "HERDR_PANE_ID": ""}, nil, true},
		{"a held agent that cleared its id", terminal, []string{heldID}, true},
		{"a herdr agent", map[string]string{"HERDR_PANE_ID": "w1:p1"}, nil, true},
		{"a herdr agent that cleared its id", terminal, []string{"w1:p1"}, true},
		{"a chat helper", map[string]string{"COMEBYE_AGENT_ID": "", "HERDR_PANE_ID": "", chatTokenEnv: "x"}, nil, true},
		{"the user's shell in a herdr pane with no agent", map[string]string{"HERDR_PANE_ID": "w7:p7"}, nil, false},
		{"the user's terminal", terminal, nil, false},
	} {
		for _, cmd := range []string{"attach", "watch"} {
			t.Run(c.name+"/"+cmd, func(t *testing.T) {
				noCallers(t, c.callers...)
				f, e, _, errb := newFake(t)
				f.answers["GET /api/agents"] = answer{body: strings.NewReplacer(`"h/`, `"lab/`, `"h"`, `"lab"`).Replace(streamedAgentsJSON)}
				env := map[string]string{"HOME": t.TempDir(), "COMEBYE_HOLDERS_DIR": t.TempDir()}
				for k, v := range c.env {
					env[k] = v
				}
				old := e.Getenv
				e.Getenv = func(k string) string {
					if v, ok := env[k]; ok {
						return v
					}
					return old(k)
				}
				if code := run(e, cmd, "streamy"); code == 0 {
					t.Fatal("it ran")
				}
				if got := strings.Contains(errb.String(), "the user's alone"); got != c.refused {
					t.Fatalf("refused %v, want %v: %s", got, c.refused, errb)
				}
			})
		}
	}
}

func TestHeldAgentByName(t *testing.T) {
	f, e, _, _ := newFake(t)
	f.answers["GET /api/agents"] = answer{body: `{"agents":[
 {"id":"lab/w1:p1","host":"lab","pane_id":"w1:p1","name":"herdy","agent":"claude","agent_status":"idle"},
 {"id":"far/held-1","host":"far","pane_id":"held-1","name":"distant","agent":"claude","agent_status":"idle","state_labels":{"runtime":"stream"}}
],"hosts":[{"name":"lab","local":true,"status":"ok"},{"name":"far","status":"ok"}]}`}
	dir := t.TempDir()
	old := e.Getenv
	e.Getenv = func(k string) string {
		if k == "COMEBYE_HOLDERS_DIR" {
			return dir
		}
		return old(k)
	}
	s := holder.Spec{ID: heldID, Argv: []string{"claude"}, Dir: "/", State: holder.StateRun,
		Labels: map[string]string{held.LabelDriver: claude.DriverLabel, held.LabelName: "fix-login"}}
	if err := holder.WriteSpec(dir, s); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fix-login", heldID, "lab/" + heldID} {
		if _, got, err := heldAgent(e, name); err != nil || got.ID != heldID {
			t.Errorf("%s: %v %v", name, got.ID, err)
		}
	}
	for name, want := range map[string]string{"herdy": "runs in a herdr pane", "distant": "runs on far", "nobody": "no streamed agent"} {
		if _, _, err := heldAgent(e, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
}

func TestTerminalEnv(t *testing.T) {
	got := terminalEnv([]string{"TERM=xterm", "LC_ALL=C", "ANTHROPIC_API_KEY=k", "PATH=/evil", "HOME=/x", "COLORTERM=truecolor"})
	if strings.Join(got, " ") != "TERM=xterm LC_ALL=C COLORTERM=truecolor" {
		t.Fatalf("%q", got)
	}
}
