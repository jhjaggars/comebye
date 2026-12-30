package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

type neededRig struct {
	t  *testing.T
	s  *Server
	id string // the handoff
}

// newNeededRig: a running handoff worker desk/w9:p1, started at autoT0,
// standing when standing is non-empty.
func newNeededRig(t *testing.T, standing string) *neededRig {
	t.Helper()
	s, _, _ := todoServer(t)
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "chore/shepherd", AgentID: "desk/w9:p1", PaneID: "w9:p1", AgentName: "shepherd", Status: ledger.Running, CreatedAt: autoT0, LoopState: ledger.LoopState{Standing: standing}})
	if err != nil {
		t.Fatal(err)
	}
	s.ledger.Fixture(e.ID, func(x *ledger.Entry) { x.CreatedAt = autoT0 })
	return &neededRig{t: t, s: s, id: e.ID}
}

func (r *neededRig) step(at time.Duration) int {
	now := autoT0.Add(at)
	r.s.todos.Now = func() time.Time { return now }
	return r.s.stillNeededStep(context.Background(), []herdr.AgentInfo{rAgent("w9:p1", "shepherd", herdr.StatusIdle, autoT0)}, now)
}

func (r *neededRig) items(state string) []todo.Todo {
	var out []todo.Todo
	for _, it := range r.s.todos.List("all") {
		if it.Source == SourceStillNeeded && (state == "" || string(it.State) == state) {
			out = append(out, it)
		}
	}
	return out
}

const nday = 24 * time.Hour

// A standing worker quiet for 7 days gets exactly one to-do, waiting on it.
func TestStillNeededOneTodo(t *testing.T) {
	r := newNeededRig(t, "shepherds PR 12 to merge")
	if n := r.step(6 * nday); n != 0 || len(r.items("")) != 0 {
		t.Fatalf("6 days: filed %d", n)
	}
	if n := r.step(7*nday + time.Minute); n != 1 {
		t.Fatalf("7 days: filed %d, want 1", n)
	}
	got := r.items(string(todo.TodoOpen))
	if len(got) != 1 || got[0].Waiting == nil || got[0].Waiting.ID != "desk/w9:p1" || got[0].CreatedBy != todo.AutoCreator {
		t.Fatalf("items = %+v", got)
	}
	if !strings.HasPrefix(got[0].Question, "Is shepherd still needed?") || !strings.Contains(got[0].Context, "shepherds PR 12 to merge") {
		t.Fatalf("question %q context %q", got[0].Question, got[0].Context)
	}
	// Later passes, a day or a month on, file nothing more.
	for _, at := range []time.Duration{7*nday + time.Hour, 8 * nday, 40 * nday} {
		if n := r.step(at); n != 0 {
			t.Fatalf("%s: filed again", at)
		}
	}
	// Answered and closed: still not asked again about the same quiet spell,
	// even after the closed item is pruned.
	if _, err := r.s.todos.Close(got[0].ID, todo.TodoDone, "the user", ""); err != nil {
		t.Fatal(err)
	}
	r.s.todos.Mu.Lock()
	r.s.todos.Data.Items = nil
	r.s.todos.Mu.Unlock()
	if n := r.step(60 * nday); n != 0 {
		t.Fatalf("asked again about the same spell")
	}
	if e, _ := r.s.ledger.Get(r.id); e.NeededAsked == nil || !e.NeededAsked.Equal(autoT0) {
		t.Fatalf("NeededAsked = %v", e.NeededAsked)
	}
}

// A progress note closes the item; a week of quiet after it asks once more.
func TestStillNeededNoteClosesAndStartsANewSpell(t *testing.T) {
	r := newNeededRig(t, "waits on a decision")
	r.step(8 * nday)
	if len(r.items(string(todo.TodoOpen))) != 1 {
		t.Fatal("no item")
	}
	if _, ok, err := r.s.ledger.Note("desk/w9:p1", "still waiting on the decision", "", autoT0.Add(9*nday)); err != nil || !ok {
		t.Fatalf("note: %v %v", ok, err)
	}
	r.step(9*nday + time.Hour)
	if open, dropped := r.items(string(todo.TodoOpen)), r.items(string(todo.TodoDropped)); len(open) != 0 || len(dropped) != 1 || !strings.Contains(dropped[0].DropReason, "progress note") {
		t.Fatalf("open %d dropped %+v", len(open), dropped)
	}
	if n := r.step(15 * nday); n != 0 {
		t.Fatal("asked under 7 days after the note")
	}
	if n := r.step(16*nday + time.Hour); n != 1 {
		t.Fatalf("a new quiet spell: filed %d, want 1", n)
	}
}

// Not standing, or marked, or ended: never asked; an item closes when its
// agent stops standing.
func TestStillNeededOnlyStanding(t *testing.T) {
	r := newNeededRig(t, "")
	if n := r.step(30 * nday); n != 0 {
		t.Fatal("asked a worker that is not standing")
	}
	// A loop implies standing.
	r.s.ledger.Fixture(r.id, func(x *ledger.Entry) { x.Loop = "watches CI" })
	if n := r.step(30*nday + time.Hour); n != 1 {
		t.Fatalf("loop worker: filed %d, want 1", n)
	}
	r.s.ledger.Fixture(r.id, func(x *ledger.Entry) { x.Loop, x.Standing = "", "" })
	r.step(31 * nday)
	if dropped := r.items(string(todo.TodoDropped)); len(dropped) != 1 || !strings.Contains(dropped[0].DropReason, "no longer standing") {
		t.Fatalf("dropped = %+v", dropped)
	}

	m := newNeededRig(t, "stands by")
	m.s.ledger.Fixture(m.id, func(x *ledger.Entry) { x.Mark = &ledger.Mark{AgentID: "desk/w9:p1", By: "the user"} })
	if n := m.step(30 * nday); n != 0 {
		t.Fatal("asked about a marked worker")
	}
}

// A to-do the worker or the coordinator already has waiting on it comes
// first: the hub asks on a later pass, once it is closed.
func TestStillNeededWaitsForAnOpenItem(t *testing.T) {
	r := newNeededRig(t, "stands by")
	it, _, err := r.s.todos.Add(todo.Todo{Question: "which way?", Kind: "decision", Waiting: &todo.TodoAgent{ID: "desk/w9:p1", Name: "shepherd"}, CreatedBy: "desk/w9:p1"})
	if err != nil {
		t.Fatal(err)
	}
	if n := r.step(8 * nday); n != 0 {
		t.Fatal("filed beside an open item")
	}
	if _, err := r.s.todos.Close(it.ID, todo.TodoDone, "the user", ""); err != nil {
		t.Fatal(err)
	}
	if n := r.step(8*nday + time.Hour); n != 1 {
		t.Fatalf("filed %d after the item closed, want 1", n)
	}
}
