package ledger

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
)

func keptStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func agentAt(id, name string, st herdr.AgentStatus) []herdr.AgentInfo {
	return []herdr.AgentInfo{{ID: id, Name: name, Status: st}}
}

// An unmark keeps a worker: the mark goes, Kept is recorded (and survives a
// reopen), and the keep ends only once the agent has worked and is idle again.
func TestKeepMarkWorker(t *testing.T) {
	s := keptStore(t)
	fin := time.Now().Add(-time.Hour)
	e, err := s.Add(Entry{Host: "h", Branch: "b", AgentID: "h/w1:p1", AgentName: "one", Status: Finished, RoundState: RoundState{FinishedAt: &fin, FinalReport: "done"}})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.KeepMark("h/w1:p1", Kept{By: "the user"}); ok || err != nil {
		t.Fatalf("kept an unmarked agent: %v %v", ok, err)
	}
	if s.KeptOf("h/w1:p1") != nil {
		t.Fatal("a keep without a mark")
	}
	if _, err := s.SetMark(Mark{AgentID: "h/w1:p1", By: "hub", Reason: "Sweep: merged"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.KeepMark("h/w1:p1", Kept{By: "the user"}); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	g, _ := s.Get(e.ID)
	if g.Status != Finished || g.Mark != nil || g.Kept == nil || g.Kept.By != "the user" || g.Kept.At.IsZero() {
		t.Fatalf("after keep: %s %+v %+v", g.Status, g.Mark, g.Kept)
	}
	s2, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if s2.KeptOf("h/w1:p1") == nil {
		t.Fatal("keep lost on reopen")
	}
	s = s2
	// Idle, idle: still kept.
	s.Observe(agentAt("h/w1:p1", "one", herdr.StatusIdle), time.Now())
	s.Observe(agentAt("h/w1:p1", "one", herdr.StatusIdle), time.Now())
	if k := s.KeptOf("h/w1:p1"); k == nil || k.Worked {
		t.Fatalf("idle ended the keep: %+v", k)
	}
	// Another agent's work in the same pane id does not count.
	s.Observe(agentAt("h/w1:p1", "other", herdr.StatusWorking), time.Now())
	if k := s.KeptOf("h/w1:p1"); k == nil || k.Worked {
		t.Fatalf("another agent's work counted: %+v", k)
	}
	// Work, then idle: the round ended.
	s.Observe(agentAt("h/w1:p1", "one", herdr.StatusWorking), time.Now())
	if k := s.KeptOf("h/w1:p1"); k == nil || !k.Worked {
		t.Fatalf("working: %+v", k)
	}
	s.Observe(agentAt("h/w1:p1", "one", herdr.StatusIdle), time.Now())
	if k := s.KeptOf("h/w1:p1"); k != nil {
		t.Fatalf("still kept after its round of work: %+v", k)
	}
}

// A new report ends the keep; the same report filed again does not.
func TestKeepEndsOnANewReport(t *testing.T) {
	s := keptStore(t)
	fin := time.Now().Add(-time.Hour)
	if _, err := s.Add(Entry{Host: "h", Branch: "b", AgentID: "h/w1:p1", AgentName: "one", Status: Finished, RoundState: RoundState{FinishedAt: &fin, FinalReport: "done", ReportSource: "explicit", ReportAt: &fin}}); err != nil {
		t.Fatal(err)
	}
	s.SetMark(Mark{AgentID: "h/w1:p1", By: "hub"})
	s.KeepMark("h/w1:p1", Kept{By: "the user"})
	if _, _, err := s.Report("h/w1:p1", "done", time.Now()); err != nil {
		t.Fatal(err)
	}
	if s.KeptOf("h/w1:p1") == nil {
		t.Fatal("the same report again ended the keep")
	}
	if _, _, err := s.Report("h/w1:p1", "did more", time.Now()); err != nil {
		t.Fatal(err)
	}
	if k := s.KeptOf("h/w1:p1"); k != nil {
		t.Fatalf("a new report left the keep: %+v", k)
	}
}

// A deliberate mark takes the keep off.
func TestMarkEndsTheKeep(t *testing.T) {
	s := keptStore(t)
	if _, err := s.Add(Entry{Host: "h", Branch: "b", AgentID: "h/w1:p1", Status: Finished}); err != nil {
		t.Fatal(err)
	}
	s.SetMark(Mark{AgentID: "h/w1:p1", By: "hub"})
	s.KeepMark("h/w1:p1", Kept{By: "the user"})
	if _, err := s.SetMark(Mark{AgentID: "h/w1:p1", By: "coord", Reason: "really done"}); err != nil {
		t.Fatal(err)
	}
	if k := s.KeptOf("h/w1:p1"); k != nil {
		t.Fatalf("kept after a new mark: %+v", k)
	}
}

// An agent that is not a worker is kept in the ledger's own list, with the
// same rules; removing it drops the keep.
func TestKeepStandalone(t *testing.T) {
	s := keptStore(t)
	s.SetMark(Mark{AgentID: "h/w9:p1", Name: "byhand", By: "hub"})
	if ok, err := s.KeepMark("h/w9:p1", Kept{By: "the user"}); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if len(s.Marks()) != 0 {
		t.Fatalf("marks = %+v", s.Marks())
	}
	l := s.KeptList()
	if len(l) != 1 || l[0].AgentID != "h/w9:p1" || l[0].Name != "byhand" {
		t.Fatalf("kept = %+v", l)
	}
	s.Observe(agentAt("h/w9:p1", "byhand", herdr.StatusWorking), time.Now())
	s.Observe(agentAt("h/w9:p1", "byhand", herdr.StatusDone), time.Now())
	if len(s.KeptList()) != 0 {
		t.Fatalf("kept after work = %+v", s.KeptList())
	}
	s.SetMark(Mark{AgentID: "h/w9:p1", Name: "byhand", By: "hub"})
	s.KeepMark("h/w9:p1", Kept{By: "the user"})
	if _, err := s.Removed("h/w9:p1", nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if s.KeptOf("h/w9:p1") != nil {
		t.Fatal("kept after removal")
	}
	// Old keeps are pruned.
	s.mu.Lock()
	s.data.Kept = []*Kept{{AgentID: "h/old", At: time.Now().Add(-keptKeep - time.Hour)}, {AgentID: "h/new", At: time.Now()}}
	s.mu.Unlock()
	s.Observe(nil, time.Now())
	if l := s.KeptList(); len(l) != 1 || l[0].AgentID != "h/new" {
		t.Fatalf("pruned = %+v", l)
	}
}

// Kept while at work (the mark's "what is left?" turn): that turn ending does
// not end the keep; the next one does.
func TestKeepWhileBusy(t *testing.T) {
	s := keptStore(t)
	if _, err := s.Add(Entry{Host: "h", Branch: "b", AgentID: "h/w1:p1", AgentName: "one", Status: Finished}); err != nil {
		t.Fatal(err)
	}
	s.SetMark(Mark{AgentID: "h/w1:p1", By: "hub"})
	s.KeepMark("h/w1:p1", Kept{By: "the user", Busy: true})
	s.Observe(agentAt("h/w1:p1", "one", herdr.StatusWorking), time.Now())
	s.Observe(agentAt("h/w1:p1", "one", herdr.StatusIdle), time.Now())
	if k := s.KeptOf("h/w1:p1"); k == nil || k.Busy || k.Worked {
		t.Fatalf("the turn it was kept in ended the keep: %+v", k)
	}
	s.Observe(agentAt("h/w1:p1", "one", herdr.StatusWorking), time.Now())
	s.Observe(agentAt("h/w1:p1", "one", herdr.StatusIdle), time.Now())
	if k := s.KeptOf("h/w1:p1"); k != nil {
		t.Fatalf("still kept after its next round: %+v", k)
	}
}
