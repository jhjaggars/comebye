package ledger

import (
	"fmt"
	"testing"
	"time"
)

// The proofs a member's record may carry that its work is on the base.
var (
	inBaseAt = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	landedCheck = func(e *Entry) { e.LandCheck = &LandCheck{At: inBaseAt, OK: true, State: LandLanded} }
	oldCheck    = func(e *Entry) { e.LandCheck = &LandCheck{At: inBaseAt, OK: true} } // from before states
	autoProof   = func(e *Entry) { e.AutoRemoved = &AutoRemoval{At: inBaseAt, Landed: "every commit is in origin/main"} }
	withCI      = func(state, revert string) func(*Entry) {
		return func(e *Entry) { landedCheck(e); e.LandCheck.CI = &CI{State: state, Revert: revert} }
	}
	checked = func(state string, at time.Duration) func(*Entry) {
		return func(e *Entry) { e.LandCheck = &LandCheck{At: inBaseAt.Add(at), State: state} }
	}
)

func TestMemberOutcomeByProof(t *testing.T) {
	both := func(a, b func(*Entry)) func(*Entry) { return func(e *Entry) { a(e); b(e) } }
	for _, c := range []struct {
		name   string
		mod    func(*Entry)
		proved bool
	}{
		{"no proof", func(*Entry) {}, false},
		{"landing check", landedCheck, true},
		{"landing check from before states", oldCheck, true},
		{"automatic removal", autoProof, true},
		{"removal of a branch with no commits", func(e *Entry) { e.AutoRemoved = &AutoRemoval{Landed: "no commits beyond origin/main"} }, false},
		{"failed check", checked(LandFailed, 0), false},
		{"pending check", checked(LandPending, 0), false},
		{"pending check before the removal's proof", both(checked(LandPending, -time.Minute), autoProof), true},
		{"failed check after the removal's proof", both(autoProof, checked(LandFailed, time.Minute)), false},
		{"CI red, not reverted", withCI(CIFailure, RevertNo), true},
		{"CI red, revert unknown", withCI(CIFailure, ""), true},
		{"reverted", withCI(CIFailure, RevertYes), false},
		{"reverted, removed with its commits in the base", both(withCI(CIFailure, RevertYes), autoProof), false},
	} {
		for _, status := range []Status{Landing, Landed, ReadyToRemove, Removed, Archived} {
			t.Run(fmt.Sprintf("%s/%s", c.name, status), func(t *testing.T) {
				e := Entry{Status: status}
				c.mod(&e)
				want := MemberPending
				switch {
				case status == Landing, status == Landed:
					want = MemberOK // as before: it reported before it was approved to land
				case c.proved:
					want = MemberOK
				case status == Removed:
					want = MemberFailed
				}
				if got := MemberOutcome(e); got != want {
					t.Fatalf("%s, want %s", got, want)
				}
			})
		}
	}
	// A failed handoff and one back at work are not made ok by an old proof.
	for status, want := range map[Status]string{Failed: MemberFailed, Running: MemberPending} {
		e := Entry{Status: status}
		landedCheck(&e)
		if got := MemberOutcome(e); got != want {
			t.Fatalf("%s: %s, want %s", status, got, want)
		}
	}
}

// landedPlan is a plan of slices P1 and P2, approved: P1 was approved to land
// and landed by a lander (no finish time), P2 runs. Without Lifecycle it is a
// plan from before the hub followed one.
func landedPlan(t *testing.T, lifecycle bool) (s *Store, plan string, p1, p2 string) {
	t.Helper()
	s, _ = openTemp(t)
	p, err := s.AddPlan(Plan{Title: "x", Size: 2, Lifecycle: lifecycle, Approved: []string{"P1", "P2"}, ApprovedAt: &inBaseAt,
		Slices: []Slice{{ID: "P1"}, {ID: "P2", WaitsFor: []string{"P1"}}}, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.Add(Entry{PlanID: p.ID, Slice: "P1", Branch: "a", Host: "h", RepoName: "r", Status: Running, CreatedAt: inBaseAt.Add(-time.Hour)})
	b, _ := s.Add(Entry{PlanID: p.ID, Slice: "P2", Branch: "b", Host: "h", RepoName: "r", Status: Running, CreatedAt: inBaseAt.Add(-time.Hour)})
	setEntry(s, a.ID, func(e *Entry) {
		e.Status, e.FinalReport, e.ReportSource = Landed, "r", "explicit"
		landedCheck(e)
	})
	return s, p.ID, a.ID, b.ID
}

func removed(e *Entry) { e.Status, e.RemovedAt = Removed, &inBaseAt }

func green(Entry) bool { return true }

func planNow(s *Store, plan string) Plan { p, _ := s.GetPlan(plan); return p }

func TestPlanOfALandedMemberThroughItsLife(t *testing.T) {
	for _, lifecycle := range []bool{true, false} {
		t.Run(fmt.Sprintf("lifecycle %v", lifecycle), func(t *testing.T) {
			s, plan, p1, p2 := landedPlan(t, lifecycle)
			told := 0
			for _, status := range []Status{ReadyToRemove, Removed, Archived} {
				setEntry(s, p1, func(e *Entry) { removed(e); e.Status = status })
				told += len(s.EvalPlans(inBaseAt, nil, green))
				p := planNow(s, plan)
				if p.Outcome != "" || p.SliceState("P1", s.Members(plan)) != SliceLanded {
					t.Fatalf("%s: outcome %q, P1 %s", status, p.Outcome, p.SliceState("P1", s.Members(plan)))
				}
			}
			setEntry(s, p1, removed)
			setEntry(s, p2, func(e *Entry) { e.Status, e.FinalReport = Landed, "r"; landedCheck(e) })
			told += len(s.EvalPlans(inBaseAt, nil, green))
			setEntry(s, p2, removed)
			told += len(s.EvalPlans(inBaseAt, nil, green))
			if o := planNow(s, plan).Outcome; o != PlanDone || told != 1 {
				t.Fatalf("outcome %q, told %d", o, told)
			}
		})
	}
}

func TestPlanOfARemovedMemberWithoutProofIsPartial(t *testing.T) {
	for _, lifecycle := range []bool{true, false} {
		for name, mod := range map[string]func(*Entry){
			"no landing": func(e *Entry) { e.LandCheck = nil },
			"check":      checked(LandPending, 0),
			"reverted":   withCI(CIFailure, RevertYes),
		} {
			t.Run(fmt.Sprintf("%s/lifecycle %v", name, lifecycle), func(t *testing.T) {
				s, plan, p1, p2 := landedPlan(t, lifecycle)
				setEntry(s, p1, func(e *Entry) { removed(e); mod(e) })
				setEntry(s, p2, func(e *Entry) { e.Status, e.FinishedAt = Finished, &inBaseAt })
				s.EvalPlans(inBaseAt, nil, func(e Entry) bool { return false })
				if o := planNow(s, plan).Outcome; o != PlanPartial {
					t.Fatalf("outcome %q", o)
				}
				// and it is not taken back, however often it is looked at
				if n := len(s.EvalPlans(inBaseAt, nil, green)); n != 0 || planNow(s, plan).Outcome != PlanPartial {
					t.Fatalf("told %d, outcome %q", n, planNow(s, plan).Outcome)
				}
			})
		}
	}
}

// A removal's own proof, with no landing check: the member counts, its slice
// reads as reported, and it is not "landed" (no check found it there).
func TestPlanOfAMemberProvedByItsRemovalOnly(t *testing.T) {
	for _, lifecycle := range []bool{true, false} {
		s, plan, p1, _ := landedPlan(t, lifecycle)
		setEntry(s, p1, func(e *Entry) { removed(e); e.LandCheck = nil; autoProof(e) })
		s.EvalPlans(inBaseAt, nil, green)
		p := planNow(s, plan)
		if st := p.SliceState("P1", s.Members(plan)); p.Outcome != "" || st != SliceReported {
			t.Fatalf("lifecycle %v: outcome %q, P1 %s", lifecycle, p.Outcome, st)
		}
	}
}

// settledWrongly stores the plan as the version before settled it: partial,
// its notice to the creator done or still waiting.
func settledWrongly(t *testing.T, s *Store, plan, callback string) {
	t.Helper()
	if _, _, err := s.UpdatePlan(plan, func(p *Plan) error {
		p.Outcome, p.SettledAt, p.Notified = PlanPartial, &inBaseAt, true
		p.Callback = &Callback{State: callback, At: inBaseAt}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWronglyPartialPlanGoesBack(t *testing.T) {
	later := inBaseAt.Add(48 * time.Hour)
	for _, lifecycle := range []bool{true, false} {
		t.Run(fmt.Sprintf("open again/lifecycle %v", lifecycle), func(t *testing.T) {
			s, plan, p1, p2 := landedPlan(t, lifecycle)
			setEntry(s, p1, removed)
			settledWrongly(t, s, plan, CallbackPending)
			if n := len(s.EvalPlans(later, nil, green)); n != 0 {
				t.Fatalf("told %d", n)
			}
			if p := planNow(s, plan); p.Outcome != "" || p.SettledAt != nil || p.Callback != nil || len(s.PendingPlanCallbacks()) != 0 {
				t.Fatalf("%+v", p)
			}
			setEntry(s, p2, func(e *Entry) { e.Status = Landed; landedCheck(e) })
			if n := len(s.EvalPlans(later, nil, green)); n != 1 || planNow(s, plan).Outcome != PlanDone {
				t.Fatalf("told %d, %q", n, planNow(s, plan).Outcome)
			}
		})
		t.Run(fmt.Sprintf("done, silently/lifecycle %v", lifecycle), func(t *testing.T) {
			s, plan, p1, p2 := landedPlan(t, lifecycle)
			setEntry(s, p1, removed)
			setEntry(s, p2, func(e *Entry) { removed(e); landedCheck(e) })
			settledWrongly(t, s, plan, CallbackDelivered)
			if n := len(s.EvalPlans(later, nil, green)); n != 0 {
				t.Fatalf("told %d", n)
			}
			p := planNow(s, plan)
			if p.Outcome != PlanDone || !p.SettledAt.Equal(inBaseAt) || len(s.PendingPlanCallbacks()) != 0 {
				t.Fatalf("%+v", p)
			}
		})
		t.Run(fmt.Sprintf("cancelled stays/lifecycle %v", lifecycle), func(t *testing.T) {
			s, plan, p1, _ := landedPlan(t, lifecycle)
			setEntry(s, p1, removed)
			settledWrongly(t, s, plan, CallbackDelivered)
			s.UpdatePlan(plan, func(p *Plan) error { p.Cancelled = "the user"; return nil })
			s.EvalPlans(later, nil, green)
			if o := planNow(s, plan).Outcome; o != PlanPartial {
				t.Fatalf("outcome %q", o)
			}
		})
		t.Run(fmt.Sprintf("partial for another reason too/lifecycle %v", lifecycle), func(t *testing.T) {
			s, plan, p1, p2 := landedPlan(t, lifecycle)
			setEntry(s, p1, removed)
			setEntry(s, p2, func(e *Entry) { e.Status = Failed })
			settledWrongly(t, s, plan, CallbackDelivered)
			if n := len(s.EvalPlans(later, nil, green)); n != 0 || planNow(s, plan).Outcome != PlanPartial {
				t.Fatalf("told %d, %q", n, planNow(s, plan).Outcome)
			}
		})
		t.Run(fmt.Sprintf("done stays/lifecycle %v", lifecycle), func(t *testing.T) {
			s, plan, p1, _ := landedPlan(t, lifecycle)
			setEntry(s, p1, removed)
			s.UpdatePlan(plan, func(p *Plan) error { p.Outcome = PlanDone; return nil })
			if n := len(s.EvalPlans(later, nil, green)); n != 0 || planNow(s, plan).Outcome != PlanDone {
				t.Fatalf("told %d, %q", n, planNow(s, plan).Outcome)
			}
		})
	}
}

// A queued step the hub failed because the step before read as removed
// unfinished: it stays failed (nothing old starts by itself) and does not keep
// its plan partial, also through a chain of steps. One skipped after a step
// that really failed does.
func TestStepsSkippedForLandedWork(t *testing.T) {
	const why = "skipped: the earlier step on a failed or was removed unfinished"
	for _, lifecycle := range []bool{true, false} {
		for _, real := range []bool{false, true} {
			t.Run(fmt.Sprintf("lifecycle %v, really failed %v", lifecycle, real), func(t *testing.T) {
				s, plan, p1, p2 := landedPlan(t, lifecycle)
				setEntry(s, p1, removed)
				if real {
					setEntry(s, p1, func(e *Entry) { e.LandCheck = nil })
				}
				setEntry(s, p2, func(e *Entry) { e.Status, e.Error, e.After = Failed, why, []string{p1} })
				third, _ := s.Add(Entry{PlanID: plan, Slice: "P2", Branch: "c", Host: "h", RepoName: "r", Status: Failed, Error: why, After: []string{p2}})
				settledWrongly(t, s, plan, CallbackDelivered)
				if n := len(s.EvalPlans(inBaseAt, nil, green)); n != 0 {
					t.Fatalf("told %d", n)
				}
				want := ""
				if real {
					want = PlanPartial
				}
				p := planNow(s, plan)
				if p.Outcome != want {
					t.Fatalf("outcome %q, want %q", p.Outcome, want)
				}
				for _, id := range []string{p2, third.ID} {
					if e, _ := s.Get(id); e.Status != Failed {
						t.Fatalf("%s is %s", id, e.Status)
					}
				}
				if !real {
					if st := p.SliceState("P2", s.Members(plan)); st != SliceReady {
						t.Fatalf("P2 %s", st)
					}
				}
			})
		}
	}
}

// A landed and removed member beside a replaced one: the plan goes back, and a
// replaced mark on a member that turns out to have landed no longer drops it.
func TestLandedMemberMeetsAReplacedOne(t *testing.T) {
	for _, lifecycle := range []bool{true, false} {
		t.Run(fmt.Sprintf("lifecycle %v", lifecycle), func(t *testing.T) {
			s, plan, p1, p2 := landedPlan(t, lifecycle)
			setEntry(s, p1, removed)
			setEntry(s, p2, func(e *Entry) { e.Status = Failed })
			settledWrongly(t, s, plan, CallbackDelivered)
			second, _ := s.Add(Entry{PlanID: plan, Slice: "P2", Branch: "b-again", Host: "h", RepoName: "r", Status: Running, CreatedAt: inBaseAt})
			if err := s.ReplaceMember(plan, p1, second.ID, "the user", inBaseAt, green); err == nil {
				t.Fatal("a landed and removed member was marked as replaced")
			}
			if err := s.ReplaceMember(plan, p2, second.ID, "the user", inBaseAt, green); err != nil {
				t.Fatal(err)
			}
			if n := len(s.EvalPlans(inBaseAt, nil, green)); n != 0 || planNow(s, plan).Outcome != "" {
				t.Fatalf("told %d, %q", n, planNow(s, plan).Outcome)
			}
			setEntry(s, second.ID, func(e *Entry) { removed(e); landedCheck(e) })
			if n := len(s.EvalPlans(inBaseAt, nil, green)); n != 1 || planNow(s, plan).Outcome != PlanDone {
				t.Fatalf("told %d, %q", n, planNow(s, plan).Outcome)
			}
			// A mark made while p1 still read as failed.
			setEntry(s, p1, func(e *Entry) { e.Replaced = &Replaced{By: second.ID} })
			if n := len(s.Members(plan)); n != 2 {
				t.Fatalf("members %d", n)
			}
		})
	}
}
