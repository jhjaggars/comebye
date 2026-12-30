package ledger

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
)

func TestPlanSettles(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	now := time.Now()
	p, _ := s.AddPlan(Plan{Title: "add foo", Size: 2, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	a, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running, PlanID: p.ID})
	if got := s.EvalPlans(now, nil); len(got) != 0 {
		t.Fatalf("settled with one of two members: %+v", got)
	}
	b, _ := s.Add(Entry{AgentID: "desk/w9:p2", Status: Running, PlanID: p.ID})
	both := func(sa, sb herdr.AgentStatus) []herdr.AgentInfo {
		return []herdr.AgentInfo{agent(a.AgentID, sa), agent(b.AgentID, sb)}
	}
	s.Observe(both(herdr.StatusWorking, herdr.StatusWorking), now)
	s.Observe(both(herdr.StatusIdle, herdr.StatusWorking), now)
	if got := s.EvalPlans(now, nil); len(got) != 0 {
		t.Fatalf("settled with a member working: %+v", got)
	}
	s.Observe(both(herdr.StatusIdle, herdr.StatusIdle), now)
	got := s.EvalPlans(now, nil)
	if len(got) != 1 || got[0].Outcome != PlanDone || got[0].Callback == nil || got[0].Callback.State != CallbackPending {
		t.Fatalf("settled = %+v", got)
	}
	// Once: a second look settles nothing new, and the callback is findable.
	if got := s.EvalPlans(now, nil); len(got) != 0 {
		t.Fatalf("settled twice: %+v", got)
	}
	pc := s.PendingPlanCallbacks()
	if len(pc) != 1 {
		t.Fatalf("pending = %+v", pc)
	}
	s.PlanCallbackDone(p.ID, pc[0].Callback.At, CallbackDelivered, "desk/w1:p1", now)
	if len(s.PendingPlanCallbacks()) != 0 {
		t.Fatal("still pending")
	}

	// A member back at work (to land, say) does not reopen the plan, and
	// finishing again does not tell anyone a second time.
	for round := 0; round < 3; round++ {
		s.Observe(both(herdr.StatusIdle, herdr.StatusWorking), now)
		if got := s.EvalPlans(now, nil); len(got) != 0 {
			t.Fatalf("settled again while a member worked: %+v", got)
		}
		if q, _ := s.GetPlan(p.ID); q.Outcome != PlanDone || !q.Notified {
			t.Fatalf("reopened: %+v", q)
		}
		s.Observe(both(herdr.StatusIdle, herdr.StatusIdle), now)
		if got := s.EvalPlans(now, nil); len(got) != 0 {
			t.Fatalf("settled twice: %+v", got)
		}
		if len(s.PendingPlanCallbacks()) != 0 {
			t.Fatal("creator told again")
		}
	}
	// A finished member that is removed later still counts as finished.
	s.Removed(a.AgentID, nil, now)
	if got := s.EvalPlans(now, nil); len(got) != 0 {
		t.Fatalf("removal of a finished member changed the plan: %+v", got)
	}
	if q, _ := s.GetPlan(p.ID); q.Outcome != PlanDone {
		t.Fatalf("plan = %+v", q)
	}
}

func TestPlanPartial(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	now := time.Now()
	p, _ := s.AddPlan(Plan{Title: "x", Size: 2})
	ok, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running, PlanID: p.ID})
	s.Add(Entry{Status: Failed, Error: "no room", PlanID: p.ID})
	if got := s.EvalPlans(now, nil); len(got) != 0 {
		t.Fatalf("settled with a member pending: %+v", got)
	}
	s.Observe([]herdr.AgentInfo{agent(ok.AgentID, herdr.StatusWorking)}, now)
	s.Observe([]herdr.AgentInfo{agent(ok.AgentID, herdr.StatusIdle)}, now)
	got := s.EvalPlans(now, nil)
	if len(got) != 1 || got[0].Outcome != PlanPartial || got[0].Callback != nil {
		t.Fatalf("settled = %+v", got)
	}
	// A worker removed before it ever finished is a failed member.
	if MemberOutcome(Entry{Status: Removed}) != MemberFailed || MemberOutcome(Entry{Status: ReadyToRemove}) != MemberPending {
		t.Fatal("member outcomes")
	}
}

// A plan saved before it had links loads unchanged; its links round-trip.
func TestPlanLinksRoundTripAndOldPlansLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.json")
	old := `{"entries":[],"plans":[{"id":"p0ld","title":"Old","size":2,"by":"the user","created_at":"2026-01-02T03:04:05Z"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := s.GetPlan("p0ld")
	if !ok || p.Title != "Old" || p.Size != 2 || p.Planner != "" || p.Page != "" || p.Sets != nil || p.Shepherd != "" || p.Issue != "" {
		t.Fatalf("old plan = %+v", p)
	}
	if _, ok, err := s.UpdatePlan("p0ld", func(q *Plan) error {
		q.Planner, q.Page, q.Shepherd, q.Issue = "h1", "pg_1", "h2", "https://example.com/i/1"
		q.Sets = append(q.Sets, "t1", "t2")
		return nil
	}); !ok || err != nil {
		t.Fatalf("update = %v %v", ok, err)
	}
	// An error from fn changes nothing; an unknown plan says so.
	if _, _, err := s.UpdatePlan("p0ld", func(q *Plan) error { q.Page = "x"; return os.ErrInvalid }); err == nil {
		t.Fatal("no error")
	}
	if _, ok, _ := s.UpdatePlan("nope", func(*Plan) error { return nil }); ok {
		t.Fatal("unknown plan found")
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ = s2.GetPlan("p0ld")
	if p.Planner != "h1" || p.Page != "pg_1" || p.Shepherd != "h2" || p.Issue != "https://example.com/i/1" || len(p.Sets) != 2 || p.Sets[1] != "t2" {
		t.Fatalf("reloaded = %+v", p)
	}
	// A copy handed out does not share its sets with the store.
	p.Sets[0] = "changed"
	if q, _ := s2.GetPlan("p0ld"); q.Sets[0] != "t1" {
		t.Fatalf("sets shared: %+v", q.Sets)
	}
}

// A plan settles only when the hub says it is building, and never without a size.
func TestPlanSettlesOnlyWhenBuilding(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	now := time.Now()
	fin := now.UTC()
	p, _ := s.AddPlan(Plan{Title: "gated", Size: 1})
	free, _ := s.AddPlan(Plan{Title: "no size"})
	s.Add(Entry{AgentID: "desk/w1:p1", Status: Finished, RoundState: RoundState{FinishedAt: &fin}, PlanID: p.ID})
	s.Add(Entry{AgentID: "desk/w1:p2", Status: Finished, RoundState: RoundState{FinishedAt: &fin}, PlanID: free.ID})
	building := false
	gate := func(Plan) bool { return building }
	if got := s.EvalPlans(now, gate); len(got) != 0 {
		t.Fatalf("settled before building: %+v", got)
	}
	building = true
	got := s.EvalPlans(now, gate)
	if len(got) != 1 || got[0].ID != p.ID || got[0].Outcome != PlanDone {
		t.Fatalf("settled = %+v", got)
	}
}

// A slice cancelled in one plan and run again in another (on another host,
// say) moved: the first plan counts it by the second's handoff, and reads
// done once that finishes, without telling anyone a second time.
func TestPlanMovedSlices(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	t0 := time.Now().Add(-time.Hour)
	fin := t0.Add(10 * time.Minute)
	a, _ := s.AddPlan(Plan{Title: "ladder", Size: 2, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	s.Add(Entry{Host: "desk", RepoName: "comebye", Branch: "feat/one", Status: Removed, RoundState: RoundState{FinishedAt: &fin}, PlanID: a.ID, CreatedAt: t0})
	cut, _ := s.Add(Entry{Host: "desk", RepoName: "comebye", Branch: "feat/two", Status: Failed, PlanID: a.ID, CreatedAt: t0.Add(time.Minute)})
	// An unrelated plan's handoff of another branch, and an older one of the same: neither is a move.
	other, _ := s.AddPlan(Plan{Title: "other", Size: 1})
	s.Add(Entry{Host: "kv1", RepoName: "comebye", Branch: "feat/two", Status: Removed, RoundState: RoundState{FinishedAt: &fin}, PlanID: other.ID, CreatedAt: t0.Add(-time.Hour)})
	s.Add(Entry{Host: "kv1", RepoName: "other", Branch: "feat/two", Status: Running, PlanID: other.ID, CreatedAt: t0.Add(2 * time.Minute)})
	if got := s.EvalPlans(t0, nil); len(got) != 1 || got[0].ID != a.ID || got[0].Outcome != PlanPartial {
		t.Fatalf("settled = %+v", got)
	}
	if _, _, ok := s.Moved(cut.ID); ok {
		t.Fatal("moved before any other plan took the slice")
	}
	s.PlanCallbackDone(a.ID, s.PendingPlanCallbacks()[0].Callback.At, CallbackDelivered, "desk/w1:p1", t0)

	// The slice is run again in a new plan, on another host.
	b, _ := s.AddPlan(Plan{Title: "ladder on kv1", Size: 1})
	re, _ := s.Add(Entry{Host: "kv1", RepoName: "comebye", Branch: "feat/two", Status: Running, PlanID: b.ID, CreatedAt: t0.Add(5 * time.Minute)})
	to, o, ok := s.Moved(cut.ID)
	if !ok || to.ID != re.ID || o != MemberPending {
		t.Fatalf("moved = %v %q %v", to.ID, o, ok)
	}
	if got := s.EvalPlans(t0, nil); len(got) != 0 {
		t.Fatalf("settled while the moved slice works: %+v", got)
	}
	if q, _ := s.GetPlan(a.ID); q.Outcome != PlanPartial {
		t.Fatalf("plan = %+v", q)
	}
	// It finishes there: the new plan is done and tells; the first reads done quietly.
	s.Fixture(re.ID, func(e *Entry) { e.Status, e.FinishedAt = Removed, &fin })
	got := s.EvalPlans(t0, nil)
	if len(got) != 1 || got[0].ID != b.ID || got[0].Outcome != PlanDone {
		t.Fatalf("settled = %+v", got)
	}
	q, _ := s.GetPlan(a.ID)
	if q.Outcome != PlanDone {
		t.Fatalf("first plan = %+v", q)
	}
	if len(s.PendingPlanCallbacks()) != 0 { // the first plan told its creator once, as partial
		t.Fatalf("pending = %+v", s.PendingPlanCallbacks())
	}
	if _, o, _ := s.Moved(cut.ID); o != MemberOK {
		t.Fatalf("moved outcome = %q", o)
	}
}

// A cancelled plan whose queued slices all moved and finished reads done.
func TestPlanCancelledMovedDone(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	t0 := time.Now().Add(-time.Hour)
	fin := t0.Add(10 * time.Minute)
	a, _ := s.AddPlan(Plan{Title: "glass", Size: 1})
	s.Add(Entry{RepoName: "comebye", Branch: "feat/list", Status: Failed, PlanID: a.ID, CreatedAt: t0})
	if _, _, err := s.CancelPlan(a.ID, "coordinator", t0); err != nil {
		t.Fatal(err)
	}
	b, _ := s.AddPlan(Plan{Title: "glass on kv1", Size: 1})
	re, _ := s.Add(Entry{RepoName: "comebye", Branch: "feat/list", Status: Running, PlanID: b.ID, CreatedAt: t0.Add(time.Minute)})
	s.EvalPlans(t0, nil)
	if q, _ := s.GetPlan(a.ID); q.Outcome != PlanPartial {
		t.Fatalf("cancelled plan = %+v", q)
	}
	s.Fixture(re.ID, func(e *Entry) { e.Status, e.FinishedAt = Finished, &fin })
	s.EvalPlans(t0, nil)
	if q, _ := s.GetPlan(a.ID); q.Outcome != PlanDone || q.Cancelled == "" {
		t.Fatalf("cancelled plan = %+v", q)
	}
}

// A cancelled plan whose members finish later, none moved, stays partial.
func TestPlanCancelledStaysPartial(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	t0 := time.Now()
	a, _ := s.AddPlan(Plan{Title: "x", Size: 1})
	e, _ := s.Add(Entry{RepoName: "r", Branch: "b", Status: Running, PlanID: a.ID, CreatedAt: t0})
	s.CancelPlan(a.ID, "me", t0)
	s.Fixture(e.ID, func(e *Entry) { e.Status, e.FinishedAt = Finished, &t0 })
	s.EvalPlans(t0, nil)
	if q, _ := s.GetPlan(a.ID); q.Outcome != PlanPartial {
		t.Fatalf("plan = %+v", q)
	}
}
