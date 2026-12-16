package ledger

import (
	"flag"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
)

// TestRandomEventSequences drives the store through 10,000 random sequences
// of what the hub does to an entry (start, observe, report, land, mark,
// archive, remove, restart, lose ...) with Strict on, and after each step
// checks that the status changed only as the table allows and that the
// fields that go with a status hold.
func TestRandomEventSequences(t *testing.T) {
	defer func(old bool) { Strict = old }(Strict)
	defer func(old func(string, ...any)) { logf = old }(logf)
	Strict = true
	var illegal []string
	logf = func(f string, a ...any) { illegal = append(illegal, fmt.Sprintf(f, a...)) }

	seqs, steps := 10000, 30
	if testing.Short() {
		seqs = 1000
	}
	rng := rand.New(rand.NewSource(1))
	type pair struct{ from, to Status }
	seen := map[pair]bool{}
	for seq := 0; seq < seqs; seq++ {
		s := memStore()
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		var ids []string
		agentOf := map[string]string{}
		var trail []string
		for step := 0; step < steps; step++ {
			now = now.Add(time.Duration(1+rng.Intn(120)) * time.Minute)
			before := map[string]Status{}
			for _, e := range s.Entries() {
				before[e.ID] = e.Status
			}
			op := randomOp(rng, s, &ids, agentOf, now)
			trail = append(trail, op)
			if len(illegal) > 0 {
				t.Fatalf("sequence %d: %s\n  after %s", seq, strings.Join(illegal, "; "), strings.Join(trail, ", "))
			}
			for _, e := range s.Entries() {
				from := before[e.ID] // "" for a new entry
				seen[pair{from, e.Status}] = true
				if from != e.Status && !legalAny(from, e.Status) {
					t.Fatalf("sequence %d: %s went %q -> %s, which no event allows\n  after %s", seq, e.ID, from, e.Status, strings.Join(trail, ", "))
				}
				if msg := invariant(e); msg != "" {
					t.Fatalf("sequence %d: %s (%s): %s\n  after %s", seq, e.ID, e.Status, msg, strings.Join(trail, ", "))
				}
			}
		}
	}
	// The sequences reach every change in the table (but a new entry's
	// that the hub never makes: Add takes running, waiting or failed).
	for _, tr := range Transitions {
		if !seen[pair{tr.From, tr.To}] && !(tr.From == "" && tr.To == Failed) {
			t.Errorf("no sequence made %s -> %s (%s)", tr.From, tr.To, tr.Event)
		}
	}
}

func legalAny(from, to Status) bool {
	for _, ev := range Events {
		if Legal(from, ev, to) {
			return true
		}
	}
	return false
}

// invariant says what is wrong with e for its status ("": nothing).
func invariant(e Entry) string {
	switch {
	case e.Status == Archived && e.Archive == nil:
		return "archived without an archive record"
	case e.Archive != nil && e.Status != Archived && e.Status != Removed:
		return "an archive record on an entry that is not archived"
	case e.Status == ReadyToRemove && e.Mark == nil:
		return "marked without a mark"
	case e.Mark != nil && e.Status != ReadyToRemove && e.Status != Removed:
		return "a mark on an entry that is not marked"
	case e.MarkedFrom != "" && e.Status != ReadyToRemove && e.Status != Removed:
		return "marked_from on an entry that is not marked"
	case e.Status == Removed && e.RemovedAt == nil:
		return "removed without a time"
	case e.Status == Lost && e.LostAt == nil:
		return "lost without a time"
	case e.Status == Landing && e.Approval == nil:
		return "landing without an approval"
	case e.Status == Running && e.FinishedAt != nil:
		return "running with a finish time"
	case e.Status == Finished && e.FinishedAt == nil:
		return "finished without a finish time"
	}
	return ""
}

// randomOp does one random thing to the store and says what it did.
func randomOp(rng *rand.Rand, s *Store, ids *[]string, agentOf map[string]string, now time.Time) string {
	newAgent := func() string { return fmt.Sprintf("h/w%d:p1", rng.Intn(1000000)) }
	if len(*ids) == 0 || rng.Intn(15) == 0 {
		st := Running
		if rng.Intn(3) == 0 {
			st = Waiting
		}
		e := Entry{Host: "h", HostInstance: "i1", Status: st}
		if st == Running {
			e.AgentID = newAgent()
		}
		got, _ := s.Add(e)
		*ids = append(*ids, got.ID)
		agentOf[got.ID] = got.AgentID
		return "add " + string(st)
	}
	id := (*ids)[rng.Intn(len(*ids))]
	ag := agentOf[id]
	cur, _ := s.Get(id)
	statuses := []herdr.AgentStatus{herdr.StatusWorking, herdr.StatusIdle, herdr.StatusDone}
	switch rng.Intn(19) {
	case 0:
		st := statuses[rng.Intn(len(statuses))]
		inst := "i1"
		if rng.Intn(20) == 0 {
			inst = "i2"
		}
		s.Observe([]herdr.AgentInfo{{ID: ag, Status: st, Instance: inst}}, now)
		return "observe " + string(st) + " " + inst
	case 1, 2:
		st := statuses[rng.Intn(len(statuses))]
		s.Observe([]herdr.AgentInfo{{ID: ag, Status: st, Instance: "i1"}}, now)
		return "observe " + string(st)
	case 3:
		s.Report(ag, []string{"done", "done again"}[rng.Intn(2)], now)
		return "report"
	case 4:
		s.Note(ag, "working", "", now)
		return "note"
	case 5:
		if rng.Intn(2) == 0 {
			s.SetLoop(id, "watch", time.Hour)
			return "loop on"
		}
		s.SetLoop(id, "", 0)
		return "loop off"
	case 6:
		s.StartLanding(ag, Approval{By: "u", At: now, Base: "main"})
		return "land"
	case 7:
		s.CancelLanding(ag)
		return "cancel landing"
	case 8:
		c := LandCheck{At: now, Verdict: "v"}
		switch rng.Intn(3) {
		case 0:
			c.OK = true
		case 1:
			c.State = LandFailed
		}
		s.SetLandCheck(id, cur.FinishedAt, c)
		return fmt.Sprintf("land check ok=%v state=%s", c.OK, c.State)
	case 9:
		s.SetMark(Mark{AgentID: ag, By: "u", At: now, Reason: "done"})
		return "mark"
	case 10:
		s.ClearMark(ag)
		return "unmark"
	case 11:
		s.Archive(id, Archival{At: now, By: "hub", Why: "old"})
		return "archive"
	case 12:
		s.Unarchive(id, "u", "restored")
		return "unarchive"
	case 13:
		s.NotePark(ag, ParkEvent{ID: fmt.Sprint(rng.Int()), Event: "resumed", At: now}, nil)
		return "resumed"
	case 14:
		if rng.Intn(3) == 0 {
			s.Removed(ag, nil, now)
			return "removed"
		}
		return "nothing"
	case 15:
		if rng.Intn(4) == 0 {
			s.LoseInstance("h", "i1", "replaced")
			return "lose"
		}
		return "nothing"
	case 16:
		a := newAgent()
		if _, err := s.Restart(id, func(e *Entry) { e.AgentID = a }); err == nil {
			agentOf[id] = a
		}
		return "restart"
	case 17:
		s.FailQueued(id, "cancelled")
		return "fail queued"
	default:
		a := newAgent()
		st := Running
		if rng.Intn(4) == 0 {
			st, a = Failed, ""
		}
		if _, err := s.StartQueued(id, Entry{Host: "h", HostInstance: "i1", Status: st, AgentID: a}); err == nil {
			agentOf[id] = a
		}
		return "start queued " + string(st)
	}
}

var update = flag.Bool("update", false, "rewrite the generated state diagram in docs/lifecycle.md")

const (
	diagramStart = "<!-- generated from internal/ledger.Transitions: go test ./internal/ledger -run TestLifecycleDiagram -update -->"
	diagramEnd   = "<!-- end of generated diagram -->"
)

// The state diagram in docs/lifecycle.md is the table's.
func TestLifecycleDiagram(t *testing.T) {
	path := filepath.Join("..", "..", "docs", "lifecycle.md")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	i, j := strings.Index(doc, diagramStart), strings.Index(doc, diagramEnd)
	if i < 0 || j < i {
		t.Fatalf("%s has no generated diagram between %q and %q", path, diagramStart, diagramEnd)
	}
	want := diagramStart + "\n\n```mermaid\n" + Diagram() + "```\n\n"
	if doc[i:j] == want {
		return
	}
	if !*update {
		t.Fatalf("the state diagram in %s is stale: run go test ./internal/ledger -run TestLifecycleDiagram -update", path)
	}
	if err := os.WriteFile(path, []byte(doc[:i]+want+doc[j:]), 0o644); err != nil {
		t.Fatal(err)
	}
}
