package server

import (
	"context"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// A worker that is gone during the quiet time it got after a progress note
// (ledger/stopped.go): when the hub takes it for gone, and who says so.

// waitingRig is goneRig with a worker that posted a note and went idle.
type waitingRig struct {
	*goneRig
	id string // the waited-for entry
}

// newWaitingRig stops the plan's slice worker, or (outside) a worker of no
// plan, both asked for by the shepherd.
func newWaitingRig(t *testing.T, outside bool) *waitingRig {
	t.Helper()
	r := &waitingRig{goneRig: newGoneRig(t)}
	s := r.s
	reply := &ledger.Ref{AgentID: rigShep, Name: "shep"}
	r.id = r.worker.ID
	agent := r.worker.AgentID
	if outside {
		agent = "desk/w7:p1"
		e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "fix/y", AgentID: agent, PaneID: "w7:p1", AgentName: "w7", Status: ledger.Running})
		if err != nil {
			t.Fatal(err)
		}
		r.id = e.ID
	}
	s.ledger.Fixture(r.id, func(e *ledger.Entry) { e.ReplyTo = reply })
	s.ledger.Note(agent, "running the tests", "", autoT0)
	a := func(st herdr.AgentStatus) []herdr.AgentInfo {
		if outside {
			return []herdr.AgentInfo{rAgent("w7:p1", "w7", st, autoT0)}
		}
		return []herdr.AgentInfo{rAgent("w9:p1", "w1", st, autoT0)}
	}
	s.ledger.Observe(a(herdr.StatusWorking), autoT0)
	s.ledger.Observe(a(herdr.StatusIdle), autoT0)
	r.alive(true, false) // and its pane closes
	return r
}

// see is one pass of the hub, min minutes after the worker stopped.
func (r *waitingRig) see(min ...float64) {
	for _, m := range min {
		r.s.ledger.Observe(r.agentsSnapshot(), autoT0.Add(time.Duration(m*float64(time.Minute))))
		r.step(m)
	}
}

func (r *waitingRig) entry() ledger.Entry {
	e, _ := r.s.ledger.Get(r.id)
	return e
}

// messages counts what the shepherd hears of the worker.
func (r *waitingRig) messages() (gone, stopped int) {
	if r.entry().Callback != nil {
		stopped = 1
	}
	return r.said("(handoff " + r.id + ") is gone without a report"), stopped
}

func TestVanishedSliceWorkerIsToldOnce(t *testing.T) {
	r := newWaitingRig(t, false)
	r.see(1, 3, 5, 7, 9, 20, 31, 33, 40)
	if g := r.entry(); g.Status != ledger.Finished {
		t.Fatalf("waited for: %s", g.Status)
	}
	if gone, stopped := r.messages(); gone != 1 || stopped != 0 {
		t.Fatalf("messages: %d gone, %d stopped", gone, stopped)
	}
}

// The owner is busy past the quiet time: the entry finishes before the plan
// could tell it, and it still hears once.
func TestVanishedSliceWorkerWithABusyOwnerIsToldOnce(t *testing.T) {
	r := newWaitingRig(t, false)
	shep := func(st herdr.AgentStatus) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.agents = []herdr.AgentInfo{rAgent("w5:p1", "shep", st, autoT0)}
	}
	shep(herdr.StatusWorking)
	r.see(1, 3, 5, 7, 31, 33)
	if g := r.entry(); g.Status != ledger.Finished {
		t.Fatalf("waited for: %s", g.Status)
	}
	shep(herdr.StatusIdle)
	r.see(40, 42)
	if gone, stopped := r.messages(); gone != 1 || stopped != 0 {
		t.Fatalf("messages: %d gone, %d stopped", gone, stopped)
	}
}

// With no plan to tell of it, the notice is the one message; it goes once
// several reads over the gone time missed the worker, not on the first.
func TestVanishedWorkerOutsideAPlanIsToldOnce(t *testing.T) {
	r := newWaitingRig(t, true)
	r.see(30) // the first look that misses it
	if g := r.entry(); g.Status != ledger.Running {
		t.Fatalf("gone on one read: %s", g.Status)
	}
	r.see(32, 36, 38)
	if g := r.entry(); g.Status != ledger.Finished {
		t.Fatalf("waited for: %s", g.Status)
	}
	if gone, stopped := r.messages(); gone != 0 || stopped != 1 {
		t.Fatalf("messages: %d gone, %d stopped", gone, stopped)
	}
}

func TestOutOfSightWorkerIsNotFinished(t *testing.T) {
	cases := map[string]func(r *waitingRig){
		"unreachable host": func(r *waitingRig) { r.listOK = false },
		"stale list":       func(r *waitingRig) { r.frozen, r.listAt = true, autoT0.Add(-time.Hour) },
	}
	for name, set := range cases {
		t.Run(name, func(t *testing.T) {
			r := newWaitingRig(t, true)
			set(r)
			r.see(1, 10, 20, 31, 40, 50)
			if g := r.entry(); g.Status != ledger.Running || g.Callback != nil {
				t.Fatalf("finished a worker it cannot see: %s %+v", g.Status, g.Callback)
			}
			// Seen to be missing after all, it is finished.
			r.listOK, r.frozen = true, false
			r.see(51, 53, 57)
			if g := r.entry(); g.Status != ledger.Finished {
				t.Fatalf("waited for: %s", g.Status)
			}
		})
	}
}

// A hub restarted in the middle of the wait has forgotten what it counted,
// and may not have its peers' lists yet: it counts from the start.
func TestRestartedHubDoesNotFinishOnItsFirstLook(t *testing.T) {
	r := newWaitingRig(t, true)
	r.see(1, 3)
	r.s.gone.mu.Lock()
	r.s.gone.m = nil
	r.s.gone.mu.Unlock()
	r.listOK = false
	r.s.ledger.Observe(nil, autoT0.Add(31*time.Minute))
	r.s.planGoneStep(context.Background(), nil, autoT0.Add(31*time.Minute))
	r.listOK = true
	r.see(32)
	if g := r.entry(); g.Status != ledger.Running {
		t.Fatalf("finished on the first look: %s", g.Status)
	}
	// Its agent turns up: still waited for by its own status, not as gone.
	r.mu.Lock()
	r.agents = append(r.agents, rAgent("w7:p1", "w7", herdr.StatusWorking, autoT0))
	r.mu.Unlock()
	r.see(34, 45)
	if g := r.entry(); g.Status != ledger.Running || g.IdleAt != nil {
		t.Fatalf("a working agent: %+v", g.IdleAt)
	}
}
