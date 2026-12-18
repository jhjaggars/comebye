package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/jhjaggars/comebye/internal/signin"
)

// Readiness: whether an agent kind can take work on this host right now.
// 2026-12-16: four handoffs went to a new VM whose Claude Code had never
// been signed in. Each worker opened on Claude's login or first-run screen,
// its brief was typed into that screen and lost, and the hub called all four
// finished. So a host checks a kind before it starts one: Claude must be
// signed in (`claude auth status`) and past its first-run screens
// (hasCompletedOnboarding in Claude's config), and pi must list models. A
// kind that is not ready is refused before any worktree or pane is made
// (code agent_not_ready); the hub holds the handoff and files one to-do for
// the user (signinhold.go).
//
// Only a definite answer refuses: a probe that cannot run (no claude on
// PATH, a version without `auth status`) or a config that cannot be read
// counts as ready, so a broken probe never stops every launch.

const codeNotReady = "agent_not_ready"

// Reasons a kind is not ready.
const (
	notReadySignIn   = "sign_in"   // not signed in
	notReadyFirstRun = "first_run" // first-run setup not done
	notReadyNoModels = "no_models" // pi lists no models
)

// agentReady is one kind's readiness on this host.
type agentReady struct {
	Ready bool `json:"ready"`
	// Reason is notReadySignIn, notReadyFirstRun or notReadyNoModels.
	Reason string `json:"reason,omitempty"`
	// Message says what is wrong, for a person ("Claude is not signed in on wk1").
	Message string `json:"message,omitempty"`
}

// workerTools are the programs a worker needs on its host, reported (not
// enforced) in the host's settings.
var workerTools = []string{"git", "gh"}

// kindDisplay is the name a person knows a kind by.
func kindDisplay(kind string) string {
	switch kind {
	case "claude":
		return "Claude"
	case "pi":
		return "pi"
	case "codex":
		return "Codex"
	}
	return kind
}

// readyOf is kind's readiness on this host (the hook, in tests).
func (s *Server) readyOf(ctx context.Context, kind string) agentReady {
	if s.kindReady != nil {
		return s.kindReady(ctx, kind)
	}
	if s.cfg.TestMode && s.cfg.TestAgentsReady { // a browser check's throwaway hub: its HOME has no sign-in
		return agentReady{Ready: true}
	}
	host := s.fleet.LocalName()
	switch kind {
	case "claude":
		auth := s.signin.AuthState(ctx, []string{kind})[kind]
		switch {
		case auth.State == signin.AuthSignedOut:
			return agentReady{Reason: notReadySignIn, Message: "Claude is not signed in on " + host}
		case auth.State == signin.AuthUnknown:
			return agentReady{Ready: true} // no answer: not a reason to refuse
		case !claudeOnboarded():
			return agentReady{Reason: notReadyFirstRun, Message: "Claude's first-run setup (text style, security notes) has not been done on " + host}
		}
	case "pi":
		if c := s.modelCatalog(ctx, kind); c != nil && c.Error == "" && len(c.Models) == 0 {
			return agentReady{Reason: notReadyNoModels, Message: "pi lists no models on " + host + " (no provider is set up)"}
		}
	}
	return agentReady{Ready: true}
}

// claudeOnboarded reports whether Claude Code's first-run screens were
// answered on this host: hasCompletedOnboarding in its global config, which
// Claude writes after the security notes. A config that exists but cannot
// be read as JSON counts as done (not a reason to refuse); a missing one
// is a host where Claude never ran.
func claudeOnboarded() bool {
	path, err := claudeConfigPath()
	if err != nil {
		return true
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return !os.IsNotExist(err)
	}
	var top struct {
		Done *bool `json:"hasCompletedOnboarding"`
	}
	if json.Unmarshal(raw, &top) != nil {
		return true
	}
	return top.Done != nil && *top.Done
}

// toolsPresent says which of workerTools this host has: on comebye's PATH,
// or in ~/.local/bin (first on a worker's PATH).
func toolsPresent() map[string]bool {
	home, _ := os.UserHomeDir()
	out := map[string]bool{}
	for _, t := range workerTools {
		_, err := exec.LookPath(t)
		out[t] = err == nil
		if !out[t] && home != "" {
			fi, err := os.Stat(filepath.Join(home, ".local", "bin", t))
			out[t] = err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0
		}
	}
	return out
}

// notReadyError is the refusal of a start of kind, when it is not ready.
func (s *Server) notReadyError(ctx context.Context, kind string) *launchError {
	r := s.readyOf(ctx, kind)
	if r.Ready {
		return nil
	}
	return &launchError{status: http.StatusConflict, code: codeNotReady, kind: kind, reason: r.Reason,
		message: r.Message + ": no agent was started (" + readySteps(kind, r.Reason, s.fleet.LocalName(), false) + ")"}
}

// readySteps says how to make kind ready on host: one line, or (long) a
// Markdown list for a to-do.
func readySteps(kind, reason, host string, long bool) string {
	switch {
	case kind == "claude" && reason == notReadySignIn:
		if !long {
			return "sign it in: the app's Peers screen, " + host + ", Sign in; or `claude auth login` in a terminal on " + host
		}
		return "1. In the app: **Peers → " + host + " → Claude → Sign in**, open the link, sign in and paste the code back.\n" +
			"   Or in a terminal on " + host + ": `claude auth login`.\n" +
			"2. If Claude has never run on " + host + ", start `claude` there once and answer its first screens (text style, security notes), then quit it.\n" +
			"3. Nothing else: the held tasks start by themselves within a minute of the check passing."
	case kind == "claude" && reason == notReadyFirstRun:
		if !long {
			return "start `claude` once in a terminal on " + host + " and answer its first screens"
		}
		return "1. In a terminal on " + host + ", start `claude` once and answer its first screens (text style, security notes), then quit it.\n" +
			"2. Nothing else: the held tasks start by themselves within a minute of the check passing."
	case kind == "pi":
		if !long {
			return "set up a provider for pi on " + host + " so that `pi --list-models` lists models"
		}
		return "1. Set up a provider for pi on " + host + " (its key in ~/.pi/agent/auth.json), so that `pi --list-models` lists models.\n" +
			"2. Nothing else: the held tasks start by themselves once it does."
	}
	return "make " + kind + " ready on " + host
}

// readinessView is what a host's settings say of its kinds and tools.
func (s *Server) readinessView(ctx context.Context, kinds []string) (map[string]agentReady, map[string]bool) {
	ready := make(map[string]agentReady, len(kinds))
	for _, k := range kinds {
		ready[k] = s.readyOf(ctx, k)
	}
	return ready, toolsPresent()
}

// notReadyText is the one-line state of a kind for a person.
func notReadyText(kind, reason string) string {
	switch reason {
	case notReadySignIn:
		return kindDisplay(kind) + ": not signed in"
	case notReadyFirstRun:
		return kindDisplay(kind) + ": first-run setup not done"
	case notReadyNoModels:
		return kindDisplay(kind) + ": no models"
	}
	return kindDisplay(kind) + ": not ready"
}
