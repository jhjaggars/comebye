package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// A step queued behind a worker that stops with a progress note: neither the
// stop nor the reply the hub takes later starts it, and the worker's own
// report starts it exactly once.
func TestStoppedAfterNoteStartsNextStepOnce(t *testing.T) {
	s, peer := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Research then build","size":2}`)
	first, _ := s.ledger.Add(ledger.Entry{Host: "kube", RepoName: "proj", Branch: "research/x", AgentID: "kube/wR:p1", PaneID: "wR:p1",
		Status: ledger.Running, PlanID: p.ID})
	_, q := queue(t, s, p.ID, "feat/x", `"`+first.ID+`"`)
	s.latest = func(context.Context, string, string) *transcript.Latest {
		return &transcript.Latest{Text: "Running the tests, then I report."}
	}
	see := func(st herdr.AgentStatus) {
		s.observeLedger([]herdr.AgentInfo{{ID: first.AgentID, Host: "kube", PaneID: "wR:p1", Status: st}})
		s.waitBackground()
		s.releasing.Wait()
	}
	see(herdr.StatusWorking)
	s.ledger.Note(first.AgentID, "running the tests", "", time.Now())
	see(herdr.StatusIdle)
	if g, _ := s.ledger.Get(first.ID); g.Status != ledger.Running || g.LastPassReport == "" {
		t.Fatalf("taken at once: %+v", g)
	}
	s.ledger.Fixture(first.ID, func(e *ledger.Entry) {
		old := time.Now().Add(-time.Hour)
		e.IdleAt, e.Progress.At = &old, old
	})
	s.coord.mu.Lock()
	delete(s.coord.reporting, first.ID) // the captures are a quiet time apart, past reportRetry
	s.coord.mu.Unlock()
	see(herdr.StatusIdle)
	g, _ := s.ledger.Get(first.ID)
	if g.Status != ledger.Finished || g.ReportSource != "" || g.FinalReport == "" {
		t.Fatalf("not taken after the quiet time: %+v", g)
	}
	if st, _ := s.ledger.Get(q.ID); st.Status != ledger.Waiting || len(peer.saw("POST /api/worker")) != 0 {
		t.Fatalf("started on a taken reply: %+v", st)
	}
	see(herdr.StatusWorking)
	s.ledger.Report(first.AgentID, "## Summary\ndone", time.Now())
	for i := 0; i < 3; i++ {
		see(herdr.StatusIdle)
	}
	waitFor(t, func() bool { g, _ := s.ledger.Get(q.ID); return g.Status == ledger.Running })
	s.releasing.Wait()
	s.waitBackground()
	if n := len(peer.saw("POST /api/worker")); n != 1 {
		t.Fatalf("next step started %d times", n)
	}
}

func TestStoppedNoticeDoesNotSayFinished(t *testing.T) {
	e := ledger.Entry{ID: "ab12", Host: "desk", RepoName: "proj", Branch: "feat/x", Status: ledger.Finished, RoundState: ledger.RoundState{FinalReport: "Ready to push."}}
	got := callbackText(e, false)
	if !strings.Contains(got, "stopped without a report; this is its last message") || strings.Contains(got, ") finished") {
		t.Fatalf("notice = %s", got)
	}
	e.FinalReport = ""
	if got = callbackText(e, false); !strings.Contains(got, "could not read a last message") {
		t.Fatalf("notice without a reply = %s", got)
	}
	e.ReportSource = "explicit"
	if got = callbackText(e, false); !strings.Contains(got, ") finished.") {
		t.Fatalf("a reported worker = %s", got)
	}
}
