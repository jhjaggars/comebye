package ledger

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// storedPlan is a ledger with one plan of one approved slice whose worker has
// reported and landed nothing. extra goes into the plan.
func storedPlan(t *testing.T, extra string) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ledger.json")
	doc := `{"version":1,"plans":[{"id":"h0123456789a","title":"Old","size":1,"slices":[{"id":"P1","title":"The store"}],"approved":["P1"],"approved_at":"2026-01-01T00:00:00Z"` + extra + `}],
"entries":[{"id":"hd0123456789","host":"desk","plan_id":"h0123456789a","slice":"P1","status":"finished","finished_at":"2026-01-01T00:00:00Z","final_report":"done","report_source":"explicit"}]}`
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A plan stored before slice M9 is done when its workers have reported, as it
// was; one approved since is done when its slice has landed.
func TestEvalPlansDoneMeansLandedOnlyForNewPlans(t *testing.T) {
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	old := storedPlan(t, "")
	p, _ := old.GetPlan("h0123456789a")
	if p.Lifecycle || p.Gone != nil {
		t.Fatalf("an old plan read as %+v", p)
	}
	if got := old.EvalPlans(now, nil); len(got) != 1 || got[0].Outcome != PlanDone {
		t.Fatalf("old plan: %+v", got)
	}

	s := storedPlan(t, `,"lifecycle":true`)
	if got := s.EvalPlans(now, nil); len(got) != 0 {
		t.Fatalf("done before anything landed: %+v", got)
	}
	if !s.SlicesReported("h0123456789a") {
		t.Fatal("not built")
	}
	s.Fixture("hd0123456789", func(e *Entry) {
		e.Status, e.LandCheck = Landed, &LandCheck{At: now, OK: true, State: LandLanded, CI: &CI{State: CIFailure}}
	})
	if got := s.EvalPlans(now, nil); len(got) != 0 {
		t.Fatalf("done with red CI: %+v", got)
	}
	s.Fixture("hd0123456789", func(e *Entry) { e.LandCheck.CI = &CI{State: CISuccess} })
	if got := s.EvalPlans(now, nil); len(got) != 1 || got[0].Outcome != PlanDone {
		t.Fatalf("landed and green: %+v", got)
	}
	if got := s.EvalPlans(now, nil); len(got) != 0 {
		t.Fatalf("settled twice: %+v", got)
	}
}

// A slice with only failed workers makes a plan partial, not built for ever.
func TestEvalPlansPartialWhenASliceHasNoWorkerLeft(t *testing.T) {
	s := storedPlan(t, `,"lifecycle":true`)
	s.Fixture("hd0123456789", func(e *Entry) { e.Status, e.FinalReport, e.ReportSource = Failed, "", "" })
	if got := s.EvalPlans(time.Now(), nil); len(got) != 1 || got[0].Outcome != PlanPartial {
		t.Fatalf("got %+v", got)
	}
}
