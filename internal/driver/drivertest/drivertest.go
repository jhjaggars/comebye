// Package drivertest is the conformance suite every driver must pass
// (internal/driver). A driver's test gives Run a World: a stand-in for the
// runtime behind the driver (a fake herdr, a fake OpenClaw gateway) that
// can make an agent do what a real one does and say what the agent was
// sent. H6 and H11 run their drivers through it too.
package drivertest

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
)

// World is the runtime behind a driver under test, freshly made for one
// subtest.
type World interface {
	// Driver is the driver under test, driving this world.
	Driver() driver.Driver
	// Agent names an idle agent that runs from the start.
	Agent() string
	// StartRequest is a request that starts a new agent named name.
	StartRequest(t *testing.T, name string) driver.StartRequest
	// Say makes the agent named target show text, as its own output.
	Say(t *testing.T, target, text string)
	// Sent is every prompt the agent named target was sent, in order.
	Sent(t *testing.T, target string) []string
	// Ask makes the agent named target wait on a dialog whose first option
	// answers it.
	Ask(t *testing.T, target string)
	// Answered reports whether that dialog was answered.
	Answered(t *testing.T, target string) bool
	// Interrupted reports whether the agent's turn was stopped.
	Interrupted(t *testing.T, target string) bool
	// Typed is everything Type wrote to the agent's screen, in order (none
	// for a driver with no screen).
	Typed(t *testing.T, target string) string
}

// Run runs the suite: newWorld makes a fresh world for each subtest.
func Run(t *testing.T, newWorld func(t *testing.T) World) {
	ctx := func(t *testing.T) context.Context {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		t.Cleanup(cancel)
		return c
	}

	t.Run("List", func(t *testing.T) {
		w := newWorld(t)
		got, err := w.Driver().List(ctx(t))
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		a, ok := named(got, w.Agent())
		if !ok {
			t.Fatalf("List = %v; want it to have %s", names(got), w.Agent())
		}
		if a.PaneID == "" {
			t.Errorf("%s has no pane id", w.Agent())
		}
		if !w.Driver().Owns(a) {
			t.Errorf("the driver does not own its own agent %+v", a)
		}
		if !w.Driver().HasScreen() && a.Agent == "" {
			t.Errorf("%s has no kind", w.Agent())
		}
	})

	t.Run("Get", func(t *testing.T) {
		w := newWorld(t)
		byName := get(t, w, w.Agent())
		byPane, err := w.Driver().Get(ctx(t), byName.PaneID)
		if err != nil || byPane.PaneID != byName.PaneID {
			t.Errorf("Get(%s) = %+v, %v; want the agent Get(%s) gave", byName.PaneID, byPane, err, w.Agent())
		}
		if _, err := w.Driver().Get(ctx(t), "no-such-agent"); err == nil {
			t.Errorf("Get of an agent that does not exist did not fail")
		}
	})

	t.Run("Start", func(t *testing.T) {
		w := newWorld(t)
		a, err := w.Driver().Start(ctx(t), w.StartRequest(t, "started"))
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		if a.PaneID == "" {
			t.Fatalf("Start returned %+v; want a pane id", a)
		}
		eventually(t, "the started agent is listed", func() bool {
			got, err := w.Driver().List(ctx(t))
			return err == nil && slices.ContainsFunc(got, func(x agent.AgentInfo) bool { return x.PaneID == a.PaneID })
		})
	})

	t.Run("Prompt", func(t *testing.T) {
		w := newWorld(t)
		const text = "conformance: say hello"
		if _, err := w.Driver().Prompt(ctx(t), w.Agent(), text, driver.PromptOptions{}); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		eventually(t, "the agent was sent the prompt", func() bool {
			return slices.Contains(w.Sent(t, w.Agent()), text)
		})
	})

	t.Run("Read", func(t *testing.T) {
		w := newWorld(t)
		a := get(t, w, w.Agent())
		w.Say(t, w.Agent(), "conformance-marker-41")
		eventually(t, "Read shows what the agent said", func() bool {
			res, err := w.Driver().Read(ctx(t), a, driver.ReadRequest{Source: "recent_unwrapped", Lines: 50})
			return err == nil && strings.Contains(res.Text, "conformance-marker-41")
		})
	})

	t.Run("Answer", func(t *testing.T) {
		w := newWorld(t)
		w.Ask(t, w.Agent())
		var d *dialog.Dialog
		var a agent.AgentInfo
		eventually(t, "the dialog shows", func() bool {
			a = get(t, w, w.Agent())
			var err error
			d, err = w.Driver().Dialog(ctx(t), a, driver.DialogRequest{})
			return err == nil && d != nil
		})
		if d.Fingerprint == "" || len(d.Options) == 0 || !d.Answerable {
			t.Fatalf("dialog = %+v; want an answerable one with a fingerprint and options", d)
		}
		if err := w.Driver().CheckAnswer(dialog.ActionSelect); err != nil {
			t.Fatalf("CheckAnswer(select) = %v", err)
		}
		if err := w.Driver().CheckAnswer("no-such-action"); !driver.IsCode(err, "bad_answer") {
			t.Errorf("CheckAnswer(no-such-action) = %v; want bad_answer", err)
		}
		if _, err := w.Driver().Answer(ctx(t), a, d, dialog.ActionSelect, 0); err != nil {
			t.Fatalf("Answer: %v", err)
		}
		eventually(t, "the dialog was answered", func() bool { return w.Answered(t, w.Agent()) })
	})

	t.Run("PromptAtADialogIsRefused", func(t *testing.T) {
		w := newWorld(t)
		w.Ask(t, w.Agent())
		var a agent.AgentInfo
		eventually(t, "the agent is blocked", func() bool {
			a = get(t, w, w.Agent())
			return a.Status == agent.StatusBlocked
		})
		// The server guards first, then prompts (handlePrompt): one of the
		// two must refuse.
		const text = "conformance: typed into a dialog"
		if err := w.Driver().Guard(ctx(t), a, nil, false); err == nil {
			if _, err := w.Driver().Prompt(ctx(t), w.Agent(), text, driver.PromptOptions{}); err == nil {
				t.Fatalf("neither Guard nor Prompt refused a prompt to an agent at a dialog")
			}
		}
		if slices.Contains(w.Sent(t, w.Agent()), text) {
			t.Errorf("the prompt reached the agent")
		}
	})

	t.Run("TypeAtADialog", func(t *testing.T) {
		// A setup screen's field (Claude's sign-in code) is typed into
		// while the agent is blocked, where a prompt is refused.
		w := newWorld(t)
		w.Ask(t, w.Agent())
		var a agent.AgentInfo
		eventually(t, "the agent is blocked", func() bool {
			a = get(t, w, w.Agent())
			return a.Status == agent.StatusBlocked
		})
		const text = "conformance-typed-code"
		err := w.Driver().Type(ctx(t), a, text)
		if !w.Driver().HasScreen() {
			if !driver.IsCode(err, "no_screen") {
				t.Fatalf("Type with no screen = %v; want no_screen", err)
			}
		} else {
			if err != nil {
				t.Fatalf("Type: %v", err)
			}
			eventually(t, "the text was typed", func() bool { return strings.Contains(w.Typed(t, w.Agent()), text) })
		}
		if slices.Contains(w.Sent(t, w.Agent()), text) {
			t.Errorf("Type sent the text as a prompt")
		}
	})

	t.Run("Interrupt", func(t *testing.T) {
		w := newWorld(t)
		if err := w.Driver().Interrupt(ctx(t), get(t, w, w.Agent())); err != nil {
			t.Fatalf("Interrupt: %v", err)
		}
		eventually(t, "the turn was stopped", func() bool { return w.Interrupted(t, w.Agent()) })
	})

	t.Run("KeysThatStop", func(t *testing.T) {
		w := newWorld(t)
		if err := w.Driver().Keys(ctx(t), w.Agent(), []string{"esc"}); err != nil {
			t.Fatalf("Keys(esc): %v", err)
		}
		eventually(t, "Escape stopped the turn", func() bool { return w.Interrupted(t, w.Agent()) })
	})

	t.Run("Stop", func(t *testing.T) {
		w := newWorld(t)
		if _, err := w.Driver().Prompt(ctx(t), w.Agent(), "conformance: work", driver.PromptOptions{}); err != nil {
			t.Fatalf("Prompt: %v", err)
		}
		if err := w.Driver().Stop(ctx(t), get(t, w, w.Agent())); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		eventually(t, "the agent no longer runs a turn", func() bool {
			a, err := w.Driver().Get(ctx(t), w.Agent())
			return err != nil || a.Status != agent.StatusWorking
		})
	})
}

func get(t *testing.T, w World, target string) agent.AgentInfo {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := w.Driver().Get(c, target)
	if err != nil {
		t.Fatalf("Get(%s): %v", target, err)
	}
	return a
}

func named(as []agent.AgentInfo, name string) (agent.AgentInfo, bool) {
	for _, a := range as {
		if a.Name == name {
			return a, true
		}
	}
	return agent.AgentInfo{}, false
}

func names(as []agent.AgentInfo) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Name)
	}
	return out
}

// eventually polls cond for up to 10 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
