package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
)

// The reproduction: a finish was announced to the requester; the same
// finish comes up again for the coordinator as a stand-in (the requester
// is gone), with other words and another target, so the old per-agent,
// per-text dedup let it through. The coordinator got two notices.
func TestFinishIsNotAnnouncedTwiceViaStandIn(t *testing.T) {
	s, fh, _ := coordServer(t)
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	coord := cbAgent("w1:p1", "coordinator", herdr.StatusIdle)
	spawner := cbAgent("w5:p1", "spawner", herdr.StatusIdle)
	e := cbFinished(t, s, &ledger.Ref{AgentID: "desk/w5:p1", Name: "spawner"}, coord, spawner)

	s.deliverCallbacks([]herdr.AgentInfo{coord, spawner})
	waitFor(t, func() bool { g, _ := s.ledger.Get(e.ID); return g.Callback.State == ledger.CallbackDelivered })
	if n := promptCount(fh); n != 1 {
		t.Fatalf("prompts = %d", n)
	}

	// The same finish is queued again (same report round), the requester is
	// gone and the fallback wait is over: the coordinator is the target.
	s.ledger.Fixture(e.ID, func(en *ledger.Entry) {
		en.Callback = &ledger.Callback{State: ledger.CallbackPending, At: time.Now().Add(-callbackFallback - time.Minute), Seq: en.ReportSeq}
	})
	s.deliverCallbacks([]herdr.AgentInfo{coord})
	waitFor(t, func() bool { g, _ := s.ledger.Get(e.ID); return g.Callback.State == ledger.CallbackDelivered })
	time.Sleep(50 * time.Millisecond)
	if n := promptCount(fh); n != 1 {
		t.Fatalf("the finish reached an agent %d times, want once", n)
	}
}

// A send that failed is not recorded as sent: the retry goes out.
func TestFailedFinishNoticeIsRetried(t *testing.T) {
	s, fh, _ := coordServer(t)
	idle := cbAgent("w1:p1", "coordinator", herdr.StatusIdle)
	e := cbFinished(t, s, &ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}, idle)
	fh.set(func(f *fakeLaunchHerdr) {
		f.hook = func(m string, _ map[string]any) (any, *herdr.Error, bool) {
			if m == "agent.prompt" {
				return nil, &herdr.Error{Code: "boom", Message: "write failed"}, true
			}
			return nil, nil, false
		}
	})
	s.deliverCallbacks([]herdr.AgentInfo{idle})
	waitFor(t, func() bool { return fh.call("agent.prompt") != nil })
	waitFor(t, func() bool {
		r, ok := s.outbox.Get(finishSubjectOf(t, s, e.ID))
		return ok && r.State == outbox.Pending && r.Tries == 1
	})
	if g, _ := s.ledger.Get(e.ID); g.Callback.State != ledger.CallbackPending {
		t.Fatalf("callback = %+v", g.Callback)
	}
	fh.set(func(f *fakeLaunchHerdr) { f.hook = nil })
	s.coord.mu.Lock()
	delete(s.coord.calling, e.ID) // the retry spacing is over
	s.coord.mu.Unlock()
	s.deliverCallbacks([]herdr.AgentInfo{idle})
	waitFor(t, func() bool { g, _ := s.ledger.Get(e.ID); return g.Callback.State == ledger.CallbackDelivered })
}

func finishSubjectOf(t *testing.T, s *Server, id string) string {
	g, _ := s.ledger.Get(id)
	return finishSubject(g)
}

// What an older hub recorded as sent (sent.json) is read into the outbox
// as sent, so an upgraded hub sends none of it again; what the outbox
// already knows is left alone.
func TestSentRecordIsReadIntoTheOutbox(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().UTC()
	os.WriteFile(filepath.Join(dir, "sent.json"), []byte(`{"sent":[`+
		`{"subject":"handoff/h1/finished/1","to":"desk/w1:p1","at":"`+now.Format(time.RFC3339)+`"},`+
		`{"subject":"relay/t1/5","to":"desk/w2:p1","at":"`+now.Format(time.RFC3339)+`"},`+
		`{"subject":"old","to":"x","at":"`+now.Add(-outbox.Keep-time.Hour).Format(time.RFC3339)+`"}]}`), 0o600)
	b := outbox.Open(filepath.Join(dir, "outbox.json"))
	b.Put(outbox.Record{Key: "relay/t1/5", To: "desk/w2:p1", State: outbox.Pending, Mark: -1})
	importSent(dir, b)
	if r, ok := b.Get("handoff/h1/finished/1"); !ok || r.State != outbox.Sent || r.To != "desk/w1:p1" || r.Proof != outbox.ProofEarlier {
		t.Fatalf("imported = %+v", r)
	}
	if r, _ := b.Get("relay/t1/5"); r.State != outbox.Pending {
		t.Fatalf("a known record was overwritten: %+v", r)
	}
	if _, ok := b.Get("old"); ok {
		t.Fatal("an expired record was imported")
	}
}
