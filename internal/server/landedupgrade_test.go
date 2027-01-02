package server

// testdata/ledger_partial_landed.json was written by the version before
// landed members counted without a finish time: landed work removed by the
// clean-up, a queued step skipped for it, and plans settled as partial.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

func TestUpgradeWithPlansWronglyPartial(t *testing.T) {
	raw, err := os.ReadFile("testdata/ledger_partial_landed.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ledger.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s, _, _ := coordServer(t)
	if s.ledger, err = ledger.Open(path); err != nil {
		t.Fatal(err)
	}
	pu := &pushed{}
	s.planPush = pu.fn
	plans := func() map[string]ledger.Plan {
		m := map[string]ledger.Plan{}
		for _, p := range s.ledger.Plans() {
			m[p.Title] = p
		}
		return m
	}
	entries := func() map[string]ledger.Entry {
		m := map[string]ledger.Entry{}
		for _, e := range s.ledger.Entries() {
			m[e.Branch] = e
		}
		return m
	}
	before := plans()
	if before["open"].Outcome != ledger.PlanPartial || before["alldone"].Outcome != ledger.PlanPartial || before["real"].Outcome != ledger.PlanPartial {
		t.Fatalf("the file is not what it should be: %+v", before)
	}
	if e := entries()["a2"]; e.Status != ledger.Failed {
		t.Fatalf("a2 = %s", e.Status)
	}

	for i := range 3 { // the first passes after the start
		now := time.Now().Add(time.Duration(i) * time.Minute)
		s.planGoneStep(context.Background(), nil, now)
		s.sliceNoticeStep(context.Background(), nil, now)
		s.releaseQueued()
		s.evalPlans()
		s.bg.Wait()
	}

	after := plans()
	for title, want := range map[string]string{"open": "", "alldone": ledger.PlanDone, "real": ledger.PlanPartial, "queued": ""} {
		if got := after[title].Outcome; got != want {
			t.Errorf("%s: outcome %q, want %q", title, got, want)
		}
	}
	if got := viewStates(s.planViewOf(after["open"])); got != "P1=landed P2=ready P3=landed" {
		t.Errorf("open: %s", got)
	}
	if got := pu.get(); len(got) != 0 {
		t.Errorf("pushes: %v", got)
	}
	if got := s.ledger.PendingPlanCallbacks(); len(got) != 0 {
		t.Errorf("notices: %+v", got)
	}
	for _, id := range []string{"desk/w1:p1"} {
		if got := s.pq.list(id, false); len(got) != 0 {
			t.Errorf("queued prompts: %+v", got)
		}
	}
	if e := entries(); e["a2"].Status != ledger.Failed || e["d2"].Status != ledger.Waiting || e["d1"].Status != ledger.Running || len(e) != 9 {
		t.Errorf("entries: a2 %s, d2 %s, d1 %s, %d in all", e["a2"].Status, e["d2"].Status, e["d1"].Status, len(e))
	}
}
