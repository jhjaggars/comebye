package ledger

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// replacedFixture is a plan of two with a failed first attempt and, under
// another branch name, the handoff that did its work.
func replacedFixture(t *testing.T) (s *Store, path, plan, failed, did string, now time.Time) {
	t.Helper()
	path = filepath.Join(t.TempDir(), "ledger.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now = time.Now().UTC()
	p, _ := s.AddPlan(Plan{Title: "x", Size: 2, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	f, _ := s.Add(Entry{Status: Failed, Error: "no agent", PlanID: p.ID, Host: "lab", RepoName: "r", Branch: "feat/a", CreatedAt: now.Add(-time.Hour)})
	d := addDone(t, s, p.ID, "feat/a-again", now.Add(-time.Minute))
	return s, path, p.ID, f.ID, d, now
}

func addDone(t *testing.T, s *Store, plan, branch string, at time.Time) string {
	t.Helper()
	e, err := s.Add(Entry{Status: Running, PlanID: plan, Host: "desk", RepoName: "r", Branch: branch, CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	setEntry(s, e.ID, func(e *Entry) { e.Status, e.FinishedAt = Finished, &at })
	return e.ID
}

func setEntry(s *Store, id string, fn func(*Entry)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s.entryLocked(id))
}

func outcomeOf(s *Store, plan string) string { p, _ := s.GetPlan(plan); return p.Outcome }

// Without the mark the failed attempt is a member, so a plan of two settles
// as partial with one slice's work done and the other not handed off.
func TestReplacedWithoutMarkSettlesEarly(t *testing.T) {
	s, _, plan, _, _, now := replacedFixture(t)
	s.EvalPlans(now, nil)
	if got := len(s.Members(plan)); got != 2 || outcomeOf(s, plan) != PlanPartial {
		t.Fatalf("members %d, outcome %q", got, outcomeOf(s, plan))
	}
}

func TestReplacedMarkAndUndo(t *testing.T) {
	s, path, plan, failed, did, now := replacedFixture(t)
	s.EvalPlans(now, nil) // settled early, as partial
	if err := s.ReplaceMember(plan, failed, did, "the user", now, nil); err != nil {
		t.Fatal(err)
	}
	// One of two is handed off: open again, and nothing settles.
	if got := s.EvalPlans(now, nil); len(got) != 0 || outcomeOf(s, plan) != "" || len(s.PendingPlanCallbacks()) != 0 {
		t.Fatalf("settled %+v, outcome %q", got, outcomeOf(s, plan))
	}
	if m := s.Members(plan); len(m) != 1 || m[0].ID != did {
		t.Fatalf("members = %+v", m)
	}

	// The record survives a restart.
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	r := s.ReplacedMembers(plan)
	if len(r) != 1 || r[0].ID != failed || r[0].Replaced.By != did || r[0].Replaced.Who != "the user" || r[0].Error != "no agent" {
		t.Fatalf("replaced = %+v", r)
	}
	if len(s.Members(plan)) != 1 {
		t.Fatal("counted again after a restart")
	}

	// The second handoff finishes the plan.
	later := now.Add(time.Minute)
	addDone(t, s, plan, "feat/b", later)
	if got := s.EvalPlans(later, nil); len(got) != 1 || got[0].Outcome != PlanDone {
		t.Fatalf("settled = %+v", got)
	}

	// Undone, the plan is judged again: one of its members failed.
	if err := s.UnreplaceMember(plan, failed); err != nil {
		t.Fatal(err)
	}
	if got := s.EvalPlans(later, nil); len(got) != 1 || got[0].Outcome != PlanPartial {
		t.Fatalf("after undo = %+v", got)
	}
	if len(s.Members(plan)) != 3 || len(s.ReplacedMembers(plan)) != 0 {
		t.Fatal("undo did not bring the member back")
	}
	// Marked again on the settled plan: done.
	if err := s.ReplaceMember(plan, failed, did, "the user", later, nil); err != nil {
		t.Fatal(err)
	}
	if got := s.EvalPlans(later, nil); len(got) != 1 || got[0].Outcome != PlanDone {
		t.Fatalf("marked on the settled plan = %+v", got)
	}
}

// A partial plan with another failure keeps its settling: nothing new to say.
func TestReplacedLeavesARealPartialPlanSettled(t *testing.T) {
	s, _, plan, failed, did, now := replacedFixture(t)
	s.Add(Entry{Status: Failed, PlanID: plan, RepoName: "r", Branch: "feat/c", CreatedAt: now})
	s.Add(Entry{Status: Failed, PlanID: plan, RepoName: "r", Branch: "feat/d", CreatedAt: now})
	s.EvalPlans(now, nil)
	before, _ := s.GetPlan(plan)
	if err := s.ReplaceMember(plan, failed, did, "x", now, nil); err != nil {
		t.Fatal(err)
	}
	after, _ := s.GetPlan(plan)
	if after.Outcome != PlanPartial || after.SettledAt == nil || !after.SettledAt.Equal(*before.SettledAt) {
		t.Fatalf("plan = %+v", after)
	}
}

func TestReplacedRefusals(t *testing.T) {
	s, _, plan, failed, did, now := replacedFixture(t)
	other, _ := s.AddPlan(Plan{Title: "y"})
	elsewhere := addDone(t, s, other.ID, "feat/e", now)
	failed2, _ := s.Add(Entry{Status: Failed, PlanID: plan, RepoName: "r", Branch: "feat/f", CreatedAt: now})
	earlier := addDone(t, s, plan, "feat/g", now.Add(-2*time.Hour))
	for _, c := range []struct {
		name, plan, id, by string
		want               error
	}{
		{"unknown entry", plan, "h000", did, ErrNoMember},
		{"unknown replacement", plan, failed, "h000", ErrNoMember},
		{"unknown plan", "p000", failed, did, ErrNoMember},
		{"entry of another plan", plan, elsewhere, did, ErrNoMember},
		{"not failed", plan, earlier, did, ErrNotFailed},
		{"itself", plan, failed, failed, ErrReplacementSelf},
		{"other plan", plan, failed, elsewhere, ErrReplacementPlan},
		{"replacement failed", plan, failed, failed2.ID, ErrReplacementFailed},
		{"earlier handoff", plan, failed, earlier, ErrReplacementNotLater},
	} {
		if err := s.ReplaceMember(c.plan, c.id, c.by, "x", now, nil); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	if err := s.UnreplaceMember(plan, failed); !errors.Is(err, ErrNotReplaced) {
		t.Errorf("undo unmarked: %v", err)
	}
	if len(s.ReplacedMembers(plan)) != 0 {
		t.Fatal("a refusal marked something")
	}
	// A cycle: failed <- failed2, then the other way round.
	setEntry(s, failed2.ID, func(e *Entry) { e.Replaced = &Replaced{By: failed} })
	if err := s.ReplaceMember(plan, failed, failed2.ID, "x", now, nil); !errors.Is(err, ErrReplacementCycle) {
		t.Errorf("cycle: %v", err)
	}
}

// In a plan with a slice table the replaced attempt keeps no slice from
// landing, and is no worker of it.
func TestReplacedSlices(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	now := time.Now().UTC()
	p, _ := s.AddPlan(Plan{Title: "x", Size: 1, Lifecycle: true, Approved: []string{"P1"}})
	// Removed before it finished: failed too, and it had a worker.
	f, _ := s.Add(Entry{Status: Running, PlanID: p.ID, Slice: "P1", RepoName: "r", Branch: "a", CreatedAt: now.Add(-time.Hour)})
	setEntry(s, f.ID, func(e *Entry) { e.Status = Removed })
	d := addDone(t, s, p.ID, "a2", now.Add(-time.Minute))
	setEntry(s, d, func(e *Entry) { e.Slice = "P1" })
	s.mu.Lock()
	all, lost := s.approvedLandedLocked(s.planLocked(p.ID), func(Entry) bool { return true })
	s.mu.Unlock()
	if all || lost {
		t.Fatalf("before: all %v lost %v", all, lost)
	}
	if err := s.ReplaceMember(p.ID, f.ID, d, "x", now, nil); err != nil {
		t.Fatal(err)
	}
	if !s.SlicesReported(p.ID) {
		t.Fatal("the slice is not reported")
	}
	setEntry(s, d, func(e *Entry) {
		e.Status, e.LandCheck = Landed, &LandCheck{OK: true, At: now}
	})
	if got := s.EvalPlans(now, nil, func(Entry) bool { return true }); len(got) != 1 || got[0].Outcome != PlanDone {
		t.Fatalf("settled = %+v", got)
	}
}

// A ledger from before the mark loads, and saves without the field.
func TestReplacedOldLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	old := `{"entries":[{"id":"h0ld","plan_id":"p0ld","status":"failed","branch":"a","created_at":"2026-01-02T03:04:05Z"}],"plans":[{"id":"p0ld","title":"Old","size":1}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if e := s.Members("p0ld"); len(e) != 1 || e[0].Replaced != nil || len(s.ReplacedMembers("p0ld")) != 0 {
		t.Fatalf("members = %+v", e)
	}
}
