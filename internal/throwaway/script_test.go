package throwaway

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts' side (tools/throwaway.sh): a harness refuses an agent pane's
// environment, throwaway_run starts one without it, and throwaway_env gives
// what it runs a HOME of its own and nothing inherited.
func runScript(t *testing.T, env []string, body string) (string, int) {
	t.Helper()
	sh, err := filepath.Abs("../../tools/throwaway.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", ". "+sh+"\n"+body)
	cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
	out, err := cmd.CombinedOutput()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return string(out), code
}

func TestScriptGuardRefusesAnAgentPane(t *testing.T) {
	for _, v := range []string{"HERDR_PANE_ID=w3:p1", "HERDR_SOCKET_PATH=/x/herdr.sock", "COMEBYE_URL=http://127.0.0.1:8741", "COMEBYE_STATE_DIR=/home/real/.local/state/comebye", "COMEBYE_CHAT_TOKEN=x"} {
		out, code := runScript(t, []string{"HOME=/home/real", v}, "throwaway_guard; echo started")
		name, _, _ := strings.Cut(v, "=")
		if code != 2 || strings.Contains(out, "started") || !strings.Contains(out, "refusing to start") || !strings.Contains(out, name) {
			t.Errorf("with %s: exit %d, %q; want a refusal naming it", v, code, out)
		}
	}
	if out, code := runScript(t, []string{"HOME=/home/real", "COMEBYE_CAPPED=1"}, "throwaway_guard; echo started"); code != 0 || !strings.Contains(out, "started") {
		t.Errorf("a clean environment was refused: exit %d, %q", code, out)
	}
}

func TestScriptRunAndEnvDropTheRealEnvironment(t *testing.T) {
	out, code := runScript(t, []string{"HOME=/home/real", "HERDR_PANE_ID=w3:p1", "COMEBYE_URL=http://127.0.0.1:8741"},
		"throwaway_run bash -c 'echo pane=$HERDR_PANE_ID url=$COMEBYE_URL'")
	if code != 0 || !strings.Contains(out, "pane= url=") {
		t.Errorf("throwaway_run passed the agent's environment on: exit %d, %q", code, out)
	}
	root := t.TempDir()
	out, code = runScript(t, []string{"HOME=/home/real", "COMEBYE_WORKTREE_ROOT=/home/real/.worktrees", "XDG_STATE_HOME=/home/real/.local/state", "COMEBYE_CAPPED=1"},
		"throwaway_env "+root+"; echo home=$HOME wt=$COMEBYE_WORKTREE_ROOT xdg=$XDG_STATE_HOME capped=$COMEBYE_CAPPED")
	if code != 0 || !strings.Contains(out, "home="+root+"/home wt= xdg= capped=1") {
		t.Errorf("throwaway_env: exit %d, %q", code, out)
	}
}
