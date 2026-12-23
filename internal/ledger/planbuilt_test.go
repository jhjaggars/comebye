package ledger

import (
	"testing"
	"time"
)

// A moved slice is judged by the handoff that took it up.
func TestSlicesReportedFollowsAMovedSlice(t *testing.T) {
	s := storedPlan(t, `,"lifecycle":true`)
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s.Fixture("hd0123456789", func(e *Entry) {
		e.Status, e.Branch, e.RepoName, e.FinishedAt, e.FinalReport, e.ReportSource, e.CreatedAt = Failed, "feat/p1", "proj", nil, "", "", at
	})
	moved, err := s.Add(Entry{Host: "lab", RepoName: "proj", Branch: "feat/p1", PlanID: "h999999999999", Slice: "P1", Status: Running, CreatedAt: at.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if s.SlicesReported("h0123456789a") {
		t.Fatal("built while the moved slice runs")
	}
	done := at.Add(2 * time.Hour)
	s.Fixture(moved.ID, func(e *Entry) { e.Status, e.FinishedAt, e.ReportSource = Finished, &done, "explicit" })
	if !s.SlicesReported("h0123456789a") {
		t.Fatal("not built once the moved slice reported")
	}
}

// A ledger written before GoneAt: the owner was told the worker is gone.
func TestSlicesReportedReadsOldGoneTold(t *testing.T) {
	for told, want := range map[string]bool{
		"2026-01-02T00:00:00Z": false, // told after that finish
		"2025-12-31T00:00:00Z": true,  // told before: it turned up and finished again
	} {
		s := storedPlan(t, `,"lifecycle":true,"gone_told":{"hd0123456789":"`+told+`"}`)
		s.Fixture("hd0123456789", func(e *Entry) { e.ReportSource = "" })
		if got := s.SlicesReported("h0123456789a"); got != want {
			t.Errorf("told %s: built = %v", told, got)
		}
		p, _ := s.GetPlan("h0123456789a")
		want := map[bool]string{true: SliceReported, false: SliceHandedOff}[want]
		if got := p.SliceState("P1", s.Members(p.ID)); got != want {
			t.Errorf("told %s: state = %s", told, got)
		}
	}
}

// A plan from before the hub followed it reads as it did.
func TestSliceStateOfAPlanWithoutTheLifecycle(t *testing.T) {
	s := storedPlan(t, "")
	s.Fixture("hd0123456789", func(e *Entry) { e.Status, e.ReportSource = Removed, "" })
	p, _ := s.GetPlan("h0123456789a")
	if got := p.SliceState("P1", s.Members(p.ID)); got != SliceReported {
		t.Fatalf("state = %s", got)
	}
}
