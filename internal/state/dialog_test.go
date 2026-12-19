package state

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/herdr"
)

// herdr reports a dialog it does not know as idle: Pi's "Trust project
// folder?" startup prompt, Claude Code's safeguard stop ("Session paused")
// when herdr's footer rule misses it, a numbered choice no detector reads.
// The screen says otherwise, so the list shows the agent as blocked. A
// Claude agent at its prompt, under a reply that ends in a numbered list,
// stays idle.
func TestIdleAgentAtDialogIsBlocked(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("../dialog/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	fh, client := startFakeHerdr(t)
	fh.screens = map[string]string{
		"wS:p1": read("pi_trust_initial.txt"),
		"wS:p2": claudeIdleAfterList,
		"wS:p3": read("claude_safeguard_paused.txt"),
		"wS:p4": unknownChoice,
	}
	fh.set(
		herdr.AgentInfo{Name: "pi1", Agent: "pi", PaneID: "wS:p1", Status: herdr.StatusIdle},
		herdr.AgentInfo{Name: "cl1", Agent: "claude", PaneID: "wS:p2", Status: herdr.StatusIdle},
		herdr.AgentInfo{Name: "sg1", Agent: "claude", PaneID: "wS:p3", Status: herdr.StatusDone},
		herdr.AgentInfo{Name: "cx1", Agent: "codex", PaneID: "wS:p4", Status: herdr.StatusIdle},
	)
	m := New(client, nil)
	m.SetHost("h")
	if err := m.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := map[string]herdr.AgentStatus{}
	for _, a := range m.Agents() {
		got[a.Name] = a.Status
	}
	want := map[string]herdr.AgentStatus{"pi1": herdr.StatusBlocked, "cl1": herdr.StatusIdle, "sg1": herdr.StatusBlocked, "cx1": herdr.StatusBlocked}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %v, want %v (all: %v)", k, got[k], v, got)
		}
	}
	// Once the prompt is gone the agent reads as herdr says: idle.
	fh.mu.Lock()
	fh.screens = nil
	fh.screen = " all done\n\n > \n"
	fh.mu.Unlock()
	if err := m.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, a := range m.Agents() {
		if a.Status == herdr.StatusBlocked {
			t.Fatalf("after answering: %s is %v", a.Name, a.Status)
		}
	}
}

// claudeIdleAfterList is Claude Code at its prompt under a reply that ends
// in a numbered list: not a choice.
const claudeIdleAfterList = `● Two ways to go:

  1. Keep the cache
  2. Drop it

────────────────────────────────────────
❯
────────────────────────────────────────
  ? for shortcuts
`

// unknownChoice is a numbered choice in no layout the parsers know (an
// agent marking the highlight with "›", numbers with ")").
const unknownChoice = `Update available: 0.9 -> 1.0

› 1) Update now
  2) Skip
  3) Skip until next version

  Press enter to continue
`

// herdr decides "blocked" from text anywhere in the recent screen, so a busy
// agent whose command output contains a dialog phrase is called blocked
// while nobody is asked anything (rollout-v0518, 2026-11-09, during long
// gh/ssh/podman commands). The screen shows no dialog and a running
// spinner: the agent is working.
func TestBlockedWithoutDialogAndWithSpinnerIsWorking(t *testing.T) {
	const longCommand = `● Bash(gh run watch 42669596484 --exit-status)
  ⎿  Run CI (42669596484) · main
     Do you want to proceed? yes, the old release notes said so
     ✓ build in 2m1s

✻ Running… (3m 2s · ↓ 2.1k tokens)

────────────────────────────────────────
 >
────────────────────────────────────────
  ⏵⏵ auto mode on (shift+tab to cycle)
`
	fh, client := startFakeHerdr(t)
	fh.screen = longCommand
	fh.set(herdr.AgentInfo{Name: "rollout", Agent: "claude", PaneID: "wS:p1", Status: herdr.StatusBlocked})
	m := New(client, nil)
	m.SetHost("h")
	if err := m.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	a := m.Agents()[0]
	if a.Status != herdr.StatusWorking || !strings.Contains(a.StatusNote, "running: Running") {
		t.Fatalf("status = %v, note = %q; want working with a note", a.Status, a.StatusNote)
	}

	// A real permission prompt stays blocked, spinner or not.
	prompt, err := os.ReadFile("../dialog/testdata/pi_trust_initial.txt")
	if err != nil {
		t.Fatal(err)
	}
	fh.mu.Lock()
	fh.screen = string(prompt) + "\n⠋ Working... (esc to cancel)\n"
	fh.mu.Unlock()
	fh.set(herdr.AgentInfo{Name: "pi1", Agent: "pi", PaneID: "wS:p2", Status: herdr.StatusBlocked})
	if err := m.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := m.Agents()[0].Status; st != herdr.StatusBlocked || m.Agents()[0].StatusNote != "" {
		t.Fatalf("with a dialog: %v %q", st, m.Agents()[0].StatusNote)
	}

	// Blocked, nothing recognised and no spinner: it may be a dialog this
	// app does not know, so it stays blocked.
	fh.mu.Lock()
	fh.screen = "Some unknown prompt\n[a] accept  [r] reject\n"
	fh.mu.Unlock()
	if err := m.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := m.Agents()[0].Status; st != herdr.StatusBlocked {
		t.Fatalf("unknown dialog: %v", st)
	}
}

// The status event's fast path does not apply "blocked": it would notify
// before the screen check has run.
func TestBlockedEventWaitsForTheScreenCheck(t *testing.T) {
	fh, client := startFakeHerdr(t)
	fh.screen = "✻ Running… (1m 2s)\n\n > \n"
	fh.set(herdr.AgentInfo{Name: "rollout", Agent: "claude", PaneID: "wS:p1", Status: herdr.StatusWorking})
	m := New(client, nil)
	m.SetHost("h")
	if err := m.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.onEvent(herdr.PushEvent{Event: "pane.agent_status_changed", Data: []byte(`{"pane_id":"wS:p1","agent_status":"blocked"}`)})
	if st := m.Agents()[0].Status; st != herdr.StatusWorking {
		t.Fatalf("a blocked event flipped the cached status to %v before the check", st)
	}
}

// A Claude on its login or first-run screens never took any work: herdr may
// call it idle, done or unknown (2026-12-16: four workers on a VM that was
// never signed in were marked finished). The screen makes it blocked, with
// Setup saying on what and a note the card shows; once the screen is gone it
// reads as herdr says.
func TestAgentOnSetupScreenIsBlocked(t *testing.T) {
	read := func(name string) string {
		b, err := os.ReadFile("../dialog/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	fh, client := startFakeHerdr(t)
	fh.screens = map[string]string{
		"wS:p1": read("claude_setup_login.txt"),
		"wS:p2": read("claude_setup_security.txt"),
		"wS:p3": read("claude_setup_paste_code.txt"),
		"wS:p4": read("claude_setup_theme.txt"),
		"wS:p5": read("claude_setup_auto_mode.txt"),
		"wS:p6": read("claude_trust_353.txt"),
	}
	fh.set(
		herdr.AgentInfo{Name: "login", Agent: "claude", PaneID: "wS:p1", Status: herdr.StatusIdle},
		herdr.AgentInfo{Name: "notes", Agent: "claude", PaneID: "wS:p2", Status: herdr.StatusDone},
		herdr.AgentInfo{Name: "code", Agent: "claude", PaneID: "wS:p3", Status: herdr.StatusUnknown},
		herdr.AgentInfo{Name: "theme", Agent: "claude", PaneID: "wS:p4", Status: herdr.StatusBlocked},
		herdr.AgentInfo{Name: "auto", Agent: "claude", PaneID: "wS:p5", Status: herdr.StatusIdle},
		herdr.AgentInfo{Name: "trust", Agent: "claude", PaneID: "wS:p6", Status: herdr.StatusBlocked},
	)
	m := New(client, nil)
	m.SetHost("h")
	if err := m.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"login": "sign_in", "notes": "first_run", "code": "sign_in", "theme": "first_run", "auto": "auto_mode", "trust": "trust"}
	for _, a := range m.Agents() {
		if a.Status != herdr.StatusBlocked || a.Setup != want[a.Name] || (!strings.Contains(a.StatusNote, "Claude shows its") && !strings.Contains(a.StatusNote, "Claude asks whether")) {
			t.Errorf("%s: %v setup=%q note=%q, want blocked on %s", a.Name, a.Status, a.Setup, a.StatusNote, want[a.Name])
		}
	}
	// herdr's own event calls the auto-mode question idle: the agent stays
	// blocked, with no moment of "idle" until the next read of its screen.
	m.applyStatus("wS:p5", herdr.StatusIdle)
	for _, a := range m.Agents() {
		if a.Name == "auto" && a.Status != herdr.StatusBlocked {
			t.Errorf("herdr's idle event moved an agent on a setup screen to %v", a.Status)
		}
	}
	fh.mu.Lock()
	fh.screens = nil
	fh.screen = claudeIdleAfterList
	fh.mu.Unlock()
	if err := m.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, a := range m.Agents() {
		if a.Setup != "" || (a.Name != "theme" && a.Name != "trust" && a.Status == herdr.StatusBlocked) {
			t.Errorf("signed in, at its prompt: %s is %v setup=%q", a.Name, a.Status, a.Setup)
		}
	}
}
