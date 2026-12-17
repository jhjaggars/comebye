package server

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// setCleanUp sets "Clean up automatically" (the sweep loop's switch).
func setCleanUp(t *testing.T, s *Server, on bool) {
	t.Helper()
	if s.settings == nil {
		s.settings = openSettings(settingsPath(t.TempDir()))
	}
	s.settings.mu.Lock()
	s.settings.cur.SweepLoop = &sweepLoopSettings{Enabled: &on}
	s.settings.mu.Unlock()
}

// With "Clean up automatically" off, the automatic removal leaves a landed,
// clean, SAFE worker in the review: one switch governs automatic removal.
func TestAutoRemoveObeysCleanUpSwitch(t *testing.T) {
	s, r, _ := autoFix(t)
	setCleanUp(t, s, false)
	stays(t, s, r, "clean up off")
	if newJanitor(s).stage("autoremove").on() {
		t.Fatal("the autoremove stage is on with clean up off")
	}
	setCleanUp(t, s, true)
	if got := s.autoRemoveStep(context.Background(), time.Now()); len(got) != 1 {
		t.Fatalf("clean up on: removed %v", got)
	}
}

// The switch is read again just before the removal: turned off while the
// review ran, nothing is removed.
func TestAutoRemoveSwitchOffMidPass(t *testing.T) {
	s, r, _ := autoFix(t)
	autoRemoveBeforeConfirm = func() { setCleanUp(t, s, false) }
	t.Cleanup(func() { autoRemoveBeforeConfirm = nil })
	stays(t, s, r, "switched off mid-pass")
}

// A gone-host record is cleared only when both switches are on.
func TestAutoRemoveGoneHostObeysCleanUpSwitch(t *testing.T) {
	f := newSweepFix(t)
	s := f.s
	s.autoRemove = true
	setCleanUp(t, s, false)
	id := "oldbox/w9:ghost"
	e, err := s.ledger.Add(ledger.Entry{Host: "oldbox", Repo: "/x", RepoName: "proj", Branch: "ghost", Base: "main", AgentID: id, PaneID: "w9:ghost", AgentName: "ghost", Worktree: "/x/wt/ghost", Status: ledger.ReadyToRemove})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ledger.SetMark(ledger.Mark{AgentID: id, By: todo.AutoCreator, Reason: "Sweep: host oldbox is not in this hub's fleet any more", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := s.autoRemoveStep(context.Background(), time.Now()); len(got) != 0 {
		t.Fatalf("removed with clean up off: %v", got)
	}
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.ReadyToRemove {
		t.Fatalf("status = %s", g.Status)
	}
	setCleanUp(t, s, true)
	if got := s.autoRemoveStep(context.Background(), time.Now()); len(got) != 1 || got[0] != id {
		t.Fatalf("both on: removed %v", got)
	}
}

// Both switches, all four combinations: only on/on removes.
func TestAutoRemoveBothSwitches(t *testing.T) {
	for _, c := range []struct{ flag, cleanUp, removes bool }{
		{false, false, false}, {false, true, false}, {true, false, false}, {true, true, true},
	} {
		t.Run(fmt.Sprintf("flag=%v,cleanup=%v", c.flag, c.cleanUp), func(t *testing.T) {
			s, r, _ := autoFix(t)
			s.autoRemove = c.flag
			setCleanUp(t, s, c.cleanUp)
			if on := newJanitor(s).stage("autoremove").on(); on != c.removes {
				t.Fatalf("stage on = %v", on)
			}
			if !c.removes {
				stays(t, s, r, "a switch off")
				return
			}
			if got := s.autoRemoveStep(context.Background(), time.Now()); len(got) != 1 {
				t.Fatalf("removed %v", got)
			}
		})
	}
}
