package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// entryHold is a handoff's hold as GET /api/ledger shows it, and its plan's
// member's as GET /api/plans/{id} does (they must agree).
func entryHold(t *testing.T, s *Server, id, plan string) *holdView {
	t.Helper()
	var l ledgerView
	json.Unmarshal(do(s, "GET", "/api/ledger", nil, "").Body.Bytes(), &l)
	var p struct{ Plan planView }
	json.Unmarshal(do(s, "GET", "/api/plans/"+plan, nil, "").Body.Bytes(), &p)
	var a, b *holdView
	for _, e := range l.Entries {
		if e.ID == id {
			a = e.Hold
		}
	}
	for _, m := range p.Plan.Members {
		if m.ID == id {
			b = m.Hold
		}
	}
	if x, y := fmt.Sprintf("%+v", a), fmt.Sprintf("%+v", b); (a == nil) != (b == nil) || (a != nil && (a.Reason != b.Reason || a.Over != b.Over || a.Ready != b.Ready)) {
		t.Fatalf("ledger hold %s, plan hold %s", x, y)
	}
	return a
}

// A held step does not start when its steps report, nor when its time
// passes: the views say it is ready, and releasing it starts it.
func TestHeldStepIsNeverStartedByTheHub(t *testing.T) {
	s, peer := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Shadow","size":2}`)
	first, _ := s.ledger.Add(ledger.Entry{Host: "kube", RepoName: "proj", Branch: "feat/shadow", AgentID: "kube/wR:p1", Status: ledger.Running, PlanID: p.ID})
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	w := do(s, "POST", "/api/handoffs", nil, `{"host":"kube","repo":"/home/k/code/proj","branch":"feat/switch","kind":"claude","brief":"Switch.","from":"coordinator","plan":"`+p.ID+`","after":["`+first.ID+`"],"hold":"waiting for the shadow period","hold_until":"`+until.Format(time.RFC3339)+`"}`)
	var r struct {
		Entry  ledger.Entry
		Queued bool
	}
	json.Unmarshal(w.Body.Bytes(), &r)
	s.releasing.Wait()
	if w.Code != 200 || !r.Queued || r.Entry.Hold == nil || r.Entry.Hold.Reason != "the shadow period" || !r.Entry.Hold.Until.Equal(until) || r.Entry.Hold.By == "" {
		t.Fatalf("handoff = %d %s", w.Code, w.Body)
	}
	id := r.Entry.ID
	if h := entryHold(t, s, id, p.ID); h == nil || h.Over || h.Ready {
		t.Fatalf("hold = %+v", h)
	}

	past := func() {
		s.ledger.Fixture(id, func(e *ledger.Entry) { u := time.Now().Add(-time.Minute); e.Hold.Until = &u })
	}
	past()
	if h := entryHold(t, s, id, p.ID); !h.Over || h.Ready { // over, but its step still runs
		t.Fatalf("over before the step reported = %+v", h)
	}
	s.ledger.Fixture(first.ID, func(e *ledger.Entry) {
		now := time.Now()
		e.Status, e.FinishedAt, e.FinalReport, e.ReportSource = ledger.Finished, &now, "Same answers.", "explicit"
	})
	s.releaseQueued()
	s.bg.Wait()
	if h := entryHold(t, s, id, p.ID); !h.Over || !h.Ready {
		t.Fatalf("over and reported = %+v", h)
	}
	if n := len(peer.saw("POST /api/worker")); n != 0 {
		t.Fatalf("the hub started a held step (%d)", n)
	}
	if b := do(s, "GET", "/api/board", nil, "").Body.String(); !strings.Contains(b, "shadow period over: ready to start") {
		t.Errorf("the board does not say so: %s", b)
	}
	if w := do(s, "POST", "/api/handoffs/"+id+"/release", nil, ""); w.Code != 200 {
		t.Fatalf("release = %d %s", w.Code, w.Body)
	}
	if g, _ := s.ledger.Get(id); g.Status != ledger.Running || g.Hold != nil || len(peer.saw("POST /api/worker")) != 1 {
		t.Fatalf("released = %+v", g)
	}
}

func TestHoldIsSetChangedAndCleared(t *testing.T) {
	s, peer := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Shadow","size":2}`)
	first, _ := s.ledger.Add(ledger.Entry{Host: "kube", RepoName: "proj", Branch: "feat/shadow", AgentID: "kube/wR:p1", Status: ledger.Running, PlanID: p.ID})
	_, q := queue(t, s, p.ID, "feat/switch", `"`+first.ID+`"`)
	if q.Hold != nil || entryHold(t, s, q.ID, p.ID) != nil {
		t.Fatalf("held without a hold: %+v", q.Hold)
	}
	path := "/api/handoffs/" + q.ID + "/hold"
	for _, body := range []string{`{}`, `{"reason":"  "}`, `{"until":"2099-01-01T00:00:00Z"}`, `{"reason":"x","until":"tomorrow"}`, `{"reason":"x","until":"2020-01-01T00:00:00Z"}`, `{"clear":true,"reason":"x"}`} {
		if w := do(s, "POST", path, nil, body); w.Code != 400 || !strings.Contains(w.Body.String(), "bad_hold") {
			t.Errorf("%s = %d %s", body, w.Code, w.Body)
		}
	}
	if w := do(s, "POST", "/api/handoffs", nil, `{"host":"kube","repo":"/r","branch":"c","brief":"b","hold_until":"2099-01-01T00:00:00Z"}`); w.Code != 400 || !strings.Contains(w.Body.String(), "bad_hold") {
		t.Errorf("hold_until without hold = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/handoffs/"+first.ID+"/hold", nil, `{"reason":"x"}`); w.Code != 404 {
		t.Errorf("hold on a running handoff = %d", w.Code)
	}
	if w := do(s, "POST", path, nil, `{"reason":"the shadow period","until":"2099-01-01T00:00:00+02:00"}`); w.Code != 200 {
		t.Fatalf("hold = %d %s", w.Code, w.Body)
	}
	if h := entryHold(t, s, q.ID, p.ID); h == nil || h.Until.Format(time.RFC3339) != "2098-12-31T22:00:00Z" {
		t.Fatalf("hold = %+v", h)
	}
	if w := do(s, "POST", path, nil, `{"reason":"the review"}`); w.Code != 200 { // no end known
		t.Fatalf("change = %d %s", w.Code, w.Body)
	}
	if h := entryHold(t, s, q.ID, p.ID); h.Reason != "the review" || h.Until != nil || h.Over {
		t.Fatalf("changed = %+v", h)
	}
	s.ledger.Fixture(first.ID, func(e *ledger.Entry) {
		now := time.Now()
		e.Status, e.FinishedAt, e.FinalReport, e.ReportSource = ledger.Finished, &now, "Done.", "explicit"
	})
	s.releaseQueued()
	s.bg.Wait()
	if n := len(peer.saw("POST /api/worker")); n != 0 {
		t.Fatalf("started while held (%d)", n)
	}
	// Cleared, it is back in its queue: its step has reported, so it starts.
	if w := do(s, "POST", path, nil, `{"clear":true}`); w.Code != 200 || strings.Contains(w.Body.String(), `"hold"`) {
		t.Fatalf("clear = %d %s", w.Code, w.Body)
	}
	s.releasing.Wait()
	s.bg.Wait()
	if g, _ := s.ledger.Get(q.ID); g.Status != ledger.Running || len(peer.saw("POST /api/worker")) != 1 {
		t.Fatalf("after clear = %+v", g)
	}
}

// A failed earlier step still fails a held one: a hold waits, it does not keep.
func TestHeldStepFailsWithItsStep(t *testing.T) {
	s, _ := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Shadow","size":2}`)
	first, _ := s.ledger.Add(ledger.Entry{Host: "kube", RepoName: "proj", Branch: "feat/shadow", Status: ledger.Running, PlanID: p.ID})
	_, q := queue(t, s, p.ID, "feat/switch", `"`+first.ID+`"`)
	do(s, "POST", "/api/handoffs/"+q.ID+"/hold", nil, `{"reason":"the shadow period"}`)
	s.ledger.Fixture(first.ID, func(e *ledger.Entry) { e.Status = ledger.Failed })
	s.releaseQueued()
	if g, _ := s.ledger.Get(q.ID); g.Status != ledger.Failed || g.Hold != nil {
		t.Fatalf("entry = %+v", g)
	}
}
