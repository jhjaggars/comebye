package standin

// The stand-in for the agents themselves: `claude` and `pi` on a throwaway world's PATH. The hub asks them whether
// they are signed in and which models they list, and starts its workers with them, so a claude shepherd's world and a
// pi shepherd's get the same answers. Only the shepherd is a real model: a launch in the shepherd's worktree runs the
// real program of the run's kind (when the config names one), and every other launch is a worker that sits idle, is
// "working" once it has been given its task, and keeps what is typed into it.
//
// The config is a JSON file named by TOOLS_AGENTS (AgentConfig). What these programs print looks like the real
// ones', as what the command stand-ins print does.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// AgentNames are the programs the agent stand-in is linked as.
var AgentNames = []string{"claude", "pi"}

// IsAgent reports whether tool is one of AgentNames.
func IsAgent(tool string) bool { return slices.Contains(AgentNames, tool) }

// EnvAgents names the agents' config file.
const EnvAgents = "TOOLS_AGENTS"

// AgentConfig is the world's agents.
type AgentConfig struct {
	// Real names the real program of a kind: only the shepherd's kind has one (a run holds one sign-in).
	Real map[string]string `json:"real"`
	// Worktrees is the hub's worktree root: the shepherd's worktree is WORKTREES/REPO/shepherd-*.
	Worktrees string `json:"worktrees"`
	// Typed is where a worker keeps what is typed into it.
	Typed string `json:"typed"`
	// PiModels are the models `pi --list-models` lists, as provider/model.
	PiModels []string `json:"pi_models"`
	// Herdr and Session name the herdr a worker reports its state to.
	Herdr   string `json:"herdr"`
	Session string `json:"session"`
}

// AgentAction is what the stand-in does for a launch: run Real, or print Stdout and exit, or be a worker.
type AgentAction struct {
	Real   string
	Stdout string
	Worker bool
}

// DecideAgent picks the action for tool (claude or pi) called with args in cwd.
func DecideAgent(c AgentConfig, tool, cwd string, args []string) AgentAction {
	first := func(w ...string) bool { return len(args) >= len(w) && slices.Equal(args[:len(w)], w) }
	switch {
	case tool == "claude" && first("auth", "status"):
		return AgentAction{Stdout: `{"loggedIn":true,"authMethod":"claude.ai"}` + "\n"}
	case tool == "pi" && first("--list-models"):
		var b strings.Builder
		b.WriteString("provider      model        context  max-out  thinking  images\n")
		for _, m := range c.PiModels {
			if p, id, ok := strings.Cut(m, "/"); ok {
				fmt.Fprintf(&b, "%s  %s  400K  128K  yes  yes\n", p, id)
			}
		}
		return AgentAction{Stdout: b.String()}
	case c.Real[tool] != "" && ShepherdsDir(c.Worktrees, cwd):
		return AgentAction{Real: c.Real[tool]}
	case first("--version") || first("-v"):
		if tool == "pi" {
			return AgentAction{Stdout: "0.60.0\n"}
		}
		return AgentAction{Stdout: "2.1.117 (Claude Code)\n"}
	case len(args) > 0 && !strings.HasPrefix(args[0], "-"):
		// A subcommand (claude mcp ..., pi update): nothing to do, and no worker.
		return AgentAction{Stdout: ""}
	}
	return AgentAction{Worker: true}
}

// ShepherdsDir reports whether cwd is in the shepherd's worktree.
func ShepherdsDir(worktrees, cwd string) bool {
	rel, err := filepath.Rel(worktrees, cwd)
	if worktrees == "" || err != nil || !filepath.IsLocal(rel) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	return len(parts) >= 2 && strings.HasPrefix(parts[1], "shepherd-")
}

// RunAgent is one call of the agent stand-in. It returns the exit code, or the real program the caller must run.
func RunAgent(tool string, args []string, env func(string) string, stdin io.Reader, stdout, stderr io.Writer) (code int, realBin string) {
	var c AgentConfig
	b, err := os.ReadFile(env(EnvAgents))
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: no configuration: %v\n", tool, err)
		return 1, ""
	}
	cwd, _ := os.Getwd()
	a := DecideAgent(c, tool, cwd, args)
	switch {
	case a.Real != "":
		return 0, a.Real
	case !a.Worker:
		_, _ = io.WriteString(stdout, a.Stdout)
		return 0, ""
	}
	work(c, tool, cwd, args, env("HERDR_PANE_ID"), stdin, stdout)
	return 0, ""
}

// work is a stand-in worker: it says it is idle, and working once it has a task (on its command line or typed in).
func work(c AgentConfig, tool, cwd string, args []string, pane string, stdin io.Reader, stdout io.Writer) {
	report := func(state string) {
		if c.Herdr == "" || pane == "" {
			return
		}
		_ = exec.Command(c.Herdr, "--session", c.Session, "pane", "report-agent", pane, "--source", tool, "--agent", tool, "--state", state).Run()
	}
	var log io.Writer = io.Discard
	if c.Typed != "" {
		if f, err := os.OpenFile(filepath.Join(c.Typed, "worker-"+filepath.Base(cwd)+".log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			defer f.Close()
			log = f
		}
	}
	fmt.Fprint(stdout, "> \n")
	busy := false
	start := func(task string) {
		fmt.Fprintln(log, task)
		if !busy {
			busy = true
			report("working")
		}
	}
	// A first prompt on the command line follows "--".
	if i := slices.Index(args, "--"); i >= 0 && i+1 < len(args) {
		start(strings.Join(args[i+1:], " "))
	} else {
		report("idle")
	}
	sc := bufio.NewScanner(stdin)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if line := sc.Text(); strings.TrimSpace(line) != "" {
			start(line)
		}
	}
}
