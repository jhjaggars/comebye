package ledger

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A queued step that was cancelled (failed) while its worker was starting
// stays failed: starting it is refused, not written over it.
func TestStartQueuedRefusesAnEntryNoLongerWaiting(t *testing.T) {
	s := memStore()
	q, _ := s.Add(Entry{Host: "h", RepoName: "r", Branch: "b", Status: Waiting})
	if _, ok, err := s.FailQueued(q.ID, "cancelled"); !ok || err != nil {
		t.Fatalf("FailQueued = %v, %v", ok, err)
	}
	_, err := s.StartQueued(q.ID, Entry{Host: "h", RepoName: "r", Branch: "b", Status: Running, AgentID: "h/w1:p1"})
	if !errors.Is(err, ErrNotWaiting) {
		t.Fatalf("StartQueued on a failed entry: err = %v, want ErrNotWaiting", err)
	}
	if got, _ := s.Get(q.ID); got.Status != Failed || got.Error != "cancelled" {
		t.Fatalf("entry = %s %q, want failed \"cancelled\"", got.Status, got.Error)
	}
}

func TestStartQueuedKeepsIdentityAndPlace(t *testing.T) {
	s := memStore()
	q, _ := s.Add(Entry{Host: "h", RepoName: "r", Branch: "b", Status: Waiting, After: []string{"hX"}, WaitKind: "cap"})
	got, err := s.StartQueued(q.ID, Entry{Host: "h", RepoName: "r", Branch: "b", Status: Running, AgentID: "h/w1:p1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != q.ID || !got.CreatedAt.Equal(q.CreatedAt) || len(got.After) != 1 || got.Status != Running || got.WaitKind != "" {
		t.Fatalf("started = %+v", got)
	}
	// A start can only end running or failed.
	q2, _ := s.Add(Entry{Status: Waiting})
	if _, err := s.StartQueued(q2.ID, Entry{Status: Landed}); !errors.Is(err, ErrIllegal) {
		t.Fatalf("start into landed: err = %v, want ErrIllegal", err)
	}
}

func TestNamedOperations(t *testing.T) {
	s := memStore()
	w, _ := s.Add(Entry{Status: Waiting})
	if _, err := s.SetWait(w.ID, "cap", "3 running"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(w.ID); got.WaitKind != "cap" || got.WaitNote != "3 running" {
		t.Fatalf("wait = %q %q", got.WaitKind, got.WaitNote)
	}
	r, _ := s.Add(Entry{Status: Running, AgentID: "h/w1:p1"})
	if _, err := s.SetWait(r.ID, "cap", "x"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(r.ID); got.WaitKind != "" {
		t.Fatal("a running entry got a wait reason")
	}
	if _, err := s.JoinPlan(r.ID, "pl1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SwitchModel(r.ID, "m2", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SwitchModel(r.ID, "", "high"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MoveReply(r.ID, Ref{AgentID: "h/w2:p1", Name: "c2"}); err != nil {
		t.Fatal(err)
	}
	rec := AutoRemoval{At: time.Now(), Reason: "landed"}
	if _, err := s.RecordRemoval(r.ID, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UndoRemoval(r.ID, time.Now(), "restored"); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(r.ID)
	if got.PlanID != "pl1" || got.Model != "m2" || got.Thinking != "high" || got.ReplyTo.Name != "c2" ||
		got.AutoRemoved == nil || got.AutoRemoved.UndoNote != "restored" || got.Status != Running {
		t.Fatalf("entry = %+v", got)
	}
	if _, err := s.JoinPlan("nope", "pl1"); !errors.Is(err, ErrNoEntry) {
		t.Fatalf("JoinPlan on no entry: %v", err)
	}
}

func TestRestartStartsANewRound(t *testing.T) {
	s := memStore()
	now := time.Now().UTC()
	e, _ := s.Add(Entry{Status: Running, AgentID: "h/w1:p1"})
	s.Report("h/w1:p1", "done", now)
	s.SetMark(Mark{AgentID: "h/w1:p1", By: "u"})
	got, err := s.Restart(e.ID, func(x *Entry) {
		x.AgentID = "h/w2:p1"
		x.Status = Removed // a restart's own fields cannot move the status
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != Running || got.Mark != nil || got.MarkedFrom != "" || got.FinishedAt != nil || got.FinalReport != "" || got.AgentID != "h/w2:p1" {
		t.Fatalf("restarted = %+v", got)
	}
	// Archived work restarts too, and leaves the archive.
	if _, _, err := s.Report("h/w2:p1", "again", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Archive(e.ID, Archival{By: "u", Why: "old"}); err != nil {
		t.Fatal(err)
	}
	got, err = s.Restart(e.ID, nil)
	if err != nil || got.Status != Running || got.Archive != nil {
		t.Fatalf("restart of archived = %s %v, %v", got.Status, got.Archive, err)
	}
	// A removed entry has no session to restart.
	s.Removed("h/w2:p1", nil, now)
	if _, err := s.Restart(e.ID, nil); !errors.Is(err, ErrIllegal) {
		t.Fatalf("restart of removed: err = %v, want ErrIllegal", err)
	}
}

// Every change of status the store makes is one the table allows, and an
// illegal one is refused when Strict is on.
func TestIllegalChangeIsRefused(t *testing.T) {
	defer func(old bool) { Strict = old }(Strict)
	var logged []string
	defer func(old func(string, ...any)) { logf = old }(logf)
	logf = func(f string, a ...any) { logged = append(logged, f) }

	e := &Entry{ID: "h1", Status: Removed}
	Strict = false
	if !setStatus(e, EvWork, Running) || e.Status != Running || len(logged) != 1 {
		t.Fatalf("log-only: status %s, logged %d", e.Status, len(logged))
	}
	e.Status = Removed
	Strict = true
	if setStatus(e, EvWork, Running) || e.Status != Removed || len(logged) != 2 {
		t.Fatalf("strict: status %s, logged %d", e.Status, len(logged))
	}
	if !setStatus(&Entry{Status: Finished}, EvWork, Running) {
		t.Fatal("finished -> running on work refused")
	}
}

func TestTableIsWellFormed(t *testing.T) {
	known := map[Status]bool{"": true}
	for _, st := range Statuses {
		known[st] = true
	}
	seen := map[Transition]bool{}
	events := map[Event]bool{}
	for _, tr := range Transitions {
		if !known[tr.From] || !known[tr.To] || tr.To == "" || tr.From == tr.To {
			t.Errorf("bad transition %+v", tr)
		}
		if seen[Transition{From: tr.From, Event: tr.Event, To: tr.To}] {
			t.Errorf("duplicate %+v", tr)
		}
		seen[Transition{From: tr.From, Event: tr.Event, To: tr.To}] = true
		if tr.Why == "" {
			t.Errorf("%+v has no label for the diagram", tr)
		}
		events[tr.Event] = true
	}
	for _, ev := range Events {
		if !events[ev] {
			t.Errorf("event %s has no transition", ev)
		}
	}
	// Every status but the end states can be left, and every one reached.
	for _, st := range Statuses {
		in, out := false, false
		for _, tr := range Transitions {
			in = in || tr.To == st
			out = out || tr.From == st
		}
		if !in {
			t.Errorf("%s is never reached", st)
		}
		if !out && st != Removed && st != Failed && st != Lost {
			t.Errorf("%s is never left", st)
		}
	}
}

// Only the ledger package changes an entry in place: outside it, an entry
// changes through a named operation, and Fixture (tests only) is never
// called from a program file.
func TestNoFreeFormEditsOutsideTheLedger(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "web":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		if f.Name.Name == "ledger" && filepath.Base(filepath.Dir(path)) == "ledger" {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Fixture" {
				return true
			}
			t.Errorf("%s: ledger Fixture is for tests only", fset.Position(sel.Pos()))
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// memStore is a store kept in memory only.
func memStore() *Store { return &Store{data: file{Version: 1}} }
