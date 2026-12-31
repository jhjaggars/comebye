package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/pages"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/todo"
)

// movedRig is a hub that keeps something of every kind for the agent "w" at
// from, and something of another agent's that had or has the same id.
type movedRig struct {
	s      *Server
	todo   string
	page   string
	from   string
	at     time.Time
	parked int
}

func newMovedRig(t *testing.T, from string) *movedRig {
	t.Helper()
	s, _, _ := todoServer(t)
	r := &movedRig{s: s, from: "desk/" + from, at: time.Now()}
	dir := t.TempDir()
	s.moves = openAgentMoves(filepath.Join(dir, "agent-moves.json"))
	if s.ledger == nil {
		t.Fatal("no ledger")
	}
	before := r.at.Add(-time.Hour)
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err := s.ledger.Add(ledger.Entry{AgentID: r.from, PaneID: from, AgentName: "w", WorkspaceID: "w5", Status: ledger.Running, CreatedAt: before})
	ok(err)
	_, err = s.ledger.Add(ledger.Entry{AgentID: "desk/w9:p9", AgentName: "x", Status: ledger.Running, CreatedAt: before, ReplyTo: &ledger.Ref{AgentID: r.from, Name: "w"}})
	ok(err)
	td, _, err := s.todos.Add(todo.Todo{Question: "Which?", Kind: "decision", CreatedBy: "w (" + r.from + ")", CreatedByID: r.from,
		Waiting: &todo.TodoAgent{ID: r.from, Name: "w"}, ProposedBy: &todo.TodoProposer{ID: r.from, Name: "w"}})
	ok(err)
	r.todo = td.ID
	s.pages = pages.NewPageStore(filepath.Join(dir, "pages"))
	pg, _, err := s.pages.Publish(pages.PageIn{Kind: "md", Body: []byte("# Findings")}, pages.PageWho{By: "w (" + r.from + ")", Agent: r.from, Host: "desk"})
	ok(err)
	r.page = pg.ID
	ok(s.pins.set(r.from, docPin{Path: "PLAN.md", At: before}))
	s.resets = &resetStore{path: filepath.Join(dir, "coordinator-reset.json"), busy: map[string]bool{}}
	last := ResetRecord{At: before, AgentID: r.from, Name: "w"}
	ok(s.resets.update(func(f *resetFile) {
		f.Last, f.History = &last, []ResetRecord{last, {At: before, AgentID: r.from, Name: "another"}}
		f.Due[r.from] = resetDue{Since: before, Name: "w"}
		f.Going[r.from] = resetGoing{At: before, Name: "w", Session: "s1"}
	}))
	s.askers = &askerStore{data: map[string]Asker{}}
	ok(s.askers.set("desk/w9:p9", Asker{Name: "x", Coord: ledger.Ref{AgentID: r.from, Name: "w"}, At: before}))
	s.roles = &roleStore{path: filepath.Join(dir, "roles.json"), data: map[string]Role{r.from: {Role: RoleChat, Name: "w"}}, retired: map[string]retiredCoord{r.from: {Name: "w", Side: SideWork}}}
	r.at = time.Now()
	return r
}

func (r *movedRig) move(t *testing.T, id, from, to string) {
	t.Helper()
	at := time.Now()
	r.at = at
	if err := r.s.parkStore().Add(park.Record{ID: id, Name: "w", Kind: "claude", Host: "desk", PaneID: from, ParkedAt: at.Add(-time.Second), ResumedAt: &at, ResumedPane: to}); err != nil {
		t.Fatal(err)
	}
}

// holdsAll checks that everything is id's.
func (r *movedRig) holdsAll(t *testing.T, id string) {
	t.Helper()
	s := r.s
	e, ok := s.ledger.ByAgent(id)
	if !ok || e.PaneID != paneOf(id) || e.WorkspaceID != "" || e.Status != ledger.Running {
		t.Errorf("handoff: %v %+v", ok, e)
	}
	if x, _ := s.ledger.ByAgent("desk/w9:p9"); x.ReplyTo.AgentID != id {
		t.Errorf("reply to %+v", x.ReplyTo)
	}
	it, _ := s.todos.Get(r.todo)
	if it.Waiting.ID != id || it.CreatedByID != id || it.CreatedBy != "w ("+id+")" || it.ProposedBy.ID != id {
		t.Errorf("to-do: %+v %+v %+v", it, it.Waiting, it.ProposedBy)
	}
	p, _ := s.pages.Get(r.page)
	who := pages.PageWho{By: "w (" + id + ")", Agent: id, Host: "desk"}
	if !who.MayDelete(p) || !who.MayOwn(p) {
		t.Errorf("the Page is not its own: %+v", p)
	}
	if _, _, err := s.pages.Publish(pages.PageIn{ID: p.ID, Kind: "md", Body: []byte("# More")}, who); err != nil {
		t.Errorf("a new version: %v", err)
	}
	if _, ok := s.pins.get(id); !ok {
		t.Error("the pinned document stayed")
	}
	f := s.resets.get()
	if f.Last.AgentID != id || f.History[0].AgentID != id || f.History[1].AgentID != r.from || f.Due[id].Name != "w" || f.Going[id].Session != "s1" || len(f.Due) != 1 || len(f.Going) != 1 {
		t.Errorf("fresh starts: %+v", f)
	}
	if a, _ := s.askers.get("desk/w9:p9"); a.Coord.AgentID != id {
		t.Errorf("asker %+v", a)
	}
	if _, ok := s.roles.get(id); !ok {
		t.Error("the role stayed")
	}
	if _, ok := s.roles.data[r.from]; ok && id != r.from {
		t.Error("the old id has the role still")
	}
	if _, ok := s.roles.retired[id]; !ok {
		t.Error("the limit of a removed coordinator stayed")
	}
}

func TestAgentMovedTakesEverythingAlong(t *testing.T) {
	const held = "held-00000000000a"
	for _, c := range []struct{ name, from, to string }{{"to the stream", "w5:p1", held}, {"to herdr", held, "w5:p1"}} {
		t.Run(c.name, func(t *testing.T) {
			r := newMovedRig(t, c.from)
			r.move(t, "pk_move00001", c.from, c.to)
			// Not before it is seen there.
			r.s.rebindParked([]herdr.AgentInfo{cbAgent("w1:p1", "other", herdr.StatusIdle)})
			if _, ok := r.s.ledger.ByAgent("desk/" + c.from); !ok {
				t.Fatal("followed an agent nobody saw")
			}
			r.s.rebindParked([]herdr.AgentInfo{cbAgent(c.to, "w", herdr.StatusIdle)})
			r.holdsAll(t, "desk/"+c.to)
		})
	}
}

// Two moves before the hub looks, as when it was down.
func TestAgentMovedTwiceUnseen(t *testing.T) {
	r := newMovedRig(t, "w5:p1")
	r.move(t, "pk_move00001", "w5:p1", "held-00000000000a")
	r.move(t, "pk_move00002", "held-00000000000a", "w7:p1")
	r.s.rebindParked([]herdr.AgentInfo{cbAgent("w7:p1", "w", herdr.StatusIdle)})
	r.holdsAll(t, "desk/w7:p1")
}

// A pane id is used again: what its next agent leaves there is its own, also
// after a restart of comebye; and a record that cannot be read moves nothing.
func TestAgentMovedOnce(t *testing.T) {
	const held = "held-00000000000a"
	r := newMovedRig(t, "w5:p1")
	r.move(t, "pk_move00001", "w5:p1", held)
	live := []herdr.AgentInfo{cbAgent(held, "w", herdr.StatusIdle), cbAgent("w5:p1", "w", herdr.StatusIdle)}
	r.s.rebindParked(live)
	r.holdsAll(t, "desk/"+held)
	next := func() string {
		r.s.pins.data["desk/w5:p1"] = docPin{Path: "NEXT.md"}
		r.s.moves = openAgentMoves(r.s.moves.path)
		r.s.rebindParked(live)
		return r.s.pins.data["desk/w5:p1"].Path
	}
	if next() != "NEXT.md" {
		t.Error("the next agent's document was taken")
	}
	if err := os.WriteFile(r.s.moves.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if next() != "NEXT.md" {
		t.Error("applied without knowing what was applied")
	}
}

// An agent parked and resumed in herdr is no move: only what followed it before does.
func TestResumeInHerdrIsNoMove(t *testing.T) {
	r := newMovedRig(t, "w5:p1")
	r.move(t, "pk_move00001", "w5:p1", "w8:p1")
	r.s.rebindParked([]herdr.AgentInfo{cbAgent("w8:p1", "w", herdr.StatusIdle)})
	if p, _ := r.s.pages.Get(r.page); p.Agent != "desk/w5:p1" {
		t.Errorf("Page: %+v", p)
	}
	if e, ok := r.s.ledger.ByAgent("desk/w8:p1"); !ok || e.AgentName != "w" {
		t.Error("the handoff did not follow")
	}
}
