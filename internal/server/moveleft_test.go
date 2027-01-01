package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/park"
)

// streamedW is a rig with the streamed agent w, whose session herdr will name
// in w9:p1.
func streamedW(t *testing.T) (*moveRig, herdr.AgentInfo) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	r.rf.sessions["w9:p1"] = r.inHerdr(claudeSession(a))
	return r, a
}

func (r *moveRig) keep(pane, text string, state outbox.State) string {
	id := held.NewMessageID()
	r.h.messages.Put(outbox.Record{Key: messageKey(id), To: "desk/" + pane, State: state, Ack: true, Tag: id, Mark: -1, Text: text})
	return id
}

// The first try to give a message to its moved agent is refused (the user
// types in that pane): it is tried again, and not given up.
func TestForwardedMessageIsTriedAgain(t *testing.T) { eachKind(t, testForwardedMessageIsTriedAgain) }

func testForwardedMessageIsTriedAgain(t *testing.T) {
	r, a := streamedW(t)
	refuse := 2
	r.h.fh.set(func(f *fakeLaunchHerdr) {
		inner := f.hook
		f.hook = func(method string, p map[string]any) (any, *herdr.Error, bool) {
			if s, _ := p["text"].(string); method == "agent.prompt" && strings.Contains(s, "waits for it") && refuse > 0 {
				refuse--
				return nil, &herdr.Error{Code: "input_busy", Message: "text in the box"}, true
			}
			return inner(method, p)
		}
	})
	rec := r.must("/api/park", `{"agent":"`+a.PaneID+`","name":"w"}`)["record"].(map[string]any)
	id := r.keep(a.PaneID, "waits for it", outbox.Pending)
	r.stream(false)
	r.must("/api/resume", `{"id":"`+rec["id"].(string)+`","no_note":true}`)
	waitUntil(t, "the message to be sent", func() bool {
		m, ok := r.h.messages.Get(messageKey(id))
		if !ok {
			t.Fatal("the message was dropped")
		}
		return m.State == outbox.Sent
	})
	if n := r.typed("waits for it"); n != 1 || refuse != 0 {
		t.Errorf("typed %d times, with %d refusals to come", n, refuse)
	}
}

// claude took a message and comebye had not seen it when the agent moved: it
// is not typed again.
func TestTakenMessageIsNotForwarded(t *testing.T) { eachKind(t, testTakenMessageIsNotForwarded) }

func testTakenMessageIsNotForwarded(t *testing.T) {
	r, a := streamedW(t)
	id := held.NewMessageID()
	if took, err := r.h.drv.Send(context.Background(), a.PaneID, id, "taken before", 5*time.Second); err != nil || !took {
		t.Fatal(took, err)
	}
	r.idle(r.h, a.PaneID)
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	r.h.messages.Put(outbox.Record{Key: messageKey(id), To: "desk/" + a.PaneID, State: outbox.Sending, Ack: true, Tag: id, Mark: -1, Text: "taken before"})
	waitUntil(t, "the message to be settled", func() bool { m, _ := r.h.messages.Get(messageKey(id)); return m.State == outbox.Sent })
	if n := r.typed("taken before"); n != 0 {
		t.Errorf("typed %d times", n)
	}
}

// A notice its agent had not taken when it moved: the host gives it, and the
// sender, who asks again, does not.
func TestNoticeToAMovingAgentArrivesOnce(t *testing.T) {
	eachKind(t, testNoticeToAMovingAgentArrivesOnce)
}

func testNoticeToAMovingAgentArrivesOnce(t *testing.T) {
	r, a := streamedW(t)
	r.working(a.PaneID, "[[long]] build")
	r.h.ackWait = 100 * time.Millisecond
	a.Host, a.ID = "desk", "desk/"+a.PaneID
	if out, _, err := r.h.deliverNotice(context.Background(), "n1", a, "the notice", nil, true); out != outbox.Flying {
		t.Fatal(out, err)
	}
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w","force":true}`)
	waitUntil(t, "the agent in herdr", func() bool { return r.h.resolveAgent("w9:p1") != nil })
	now := *r.h.resolveAgent("w9:p1")
	waitUntil(t, "the notice to be settled", func() bool {
		out, _, err := r.h.deliverNotice(context.Background(), "n1", now, "the notice", nil, true)
		if err != nil {
			t.Log(err)
		}
		return out == outbox.Delivered || out == outbox.Already
	})
	time.Sleep(1200 * time.Millisecond) // the host gives its copy at its next look
	if n := r.typed("the notice") + r.arrived("the notice"); n != 1 {
		t.Errorf("it arrived %d times", n)
	}
}

// A notice whose agent is parked goes to a stand-in as its own message, in
// herdr and over the stream.
func TestNoticeToAStandInIsItsOwn(t *testing.T) { eachKind(t, testNoticeToAStandInIsItsOwn) }

func testNoticeToAStandInIsItsOwn(t *testing.T) {
	r, a := streamedW(t)
	b := r.start(r.h, "b")
	r.must("/api/park", `{"agent":"`+a.PaneID+`","name":"w"}`)
	for _, key := range []string{"n1", "n2"} {
		id := r.keep(a.PaneID, "for w "+key, outbox.Pending)
		r.h.outbox.Put(outbox.Record{Key: key, To: "desk/" + a.PaneID, State: outbox.Sending, Ack: true, Tag: id, Mark: -1})
	}
	if out, _, err := r.h.deliverNotice(context.Background(), "n1", b, "to the stand-in", nil, true); out != outbox.Delivered {
		t.Errorf("over the stream: %s %v", out, err)
	}
	args := []string{"--resume", claudeSession(a)}
	if _, err := r.h.startAgent(context.Background(), "c", r.kind, "w9:p1", args...); err != nil {
		t.Fatal(err)
	}
	c := herdr.AgentInfo{ID: "desk/w9:p1", Host: "desk", PaneID: "w9:p1", Name: "c", Agent: r.kind, Status: herdr.StatusIdle}
	if out, _, err := r.h.deliverNotice(context.Background(), "n2", c, "to the other", nil, true); out != outbox.Delivered || r.typed("to the other") != 1 {
		t.Errorf("in herdr: %s %v, typed %d", out, err, r.typed("to the other"))
	}
}

// Two moves later the sender of a message that arrived in between is told so.
func TestMessageIsKnownAfterTwoMoves(t *testing.T) { eachKind(t, testMessageIsKnownAfterTwoMoves) }

func testMessageIsKnownAfterTwoMoves(t *testing.T) {
	r, a := streamedW(t)
	id := r.keep(a.PaneID, "between", outbox.Sent)
	r.h.outbox.Put(outbox.Record{Key: "n1", To: "desk/" + a.PaneID, State: outbox.Sending, Ack: true, Tag: id, Mark: -1})
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	r.stream(true)
	b := r.idle(r.h, paneOfAnswer(r.must("/api/restart", `{"agent":"w9:p1","name":"w","force_schedule":true}`)))
	if out, _, err := r.h.deliverNotice(context.Background(), "n1", b, "between", nil, true); out != outbox.Delivered || r.arrived("between") != 0 {
		t.Errorf("%s %v, arrived %d times more", out, err, r.arrived("between"))
	}
}

// An agent that starts later in the pane another left keeps its own handoff.
func TestReusedPaneKeepsItsHandoff(t *testing.T) { eachKind(t, testReusedPaneKeepsItsHandoff) }

func testReusedPaneKeepsItsHandoff(t *testing.T) {
	r := newMovedRig(t, "w5:p1")
	const held = "held-00000000000a"
	r.move(t, "pk_0000000001", "w5:p1", held)
	r.s.rebindParked([]herdr.AgentInfo{{ID: "desk/" + held, Host: "desk", PaneID: held, Name: "w"}})
	r.holdsAll(t, "desk/"+held)
	for _, name := range []string{"next", "w"} { // the same name later is another agent too
		e, err := r.s.ledger.Add(ledger.Entry{AgentID: "desk/w5:p1", PaneID: "w5:p1", AgentName: name, Status: ledger.Running})
		if err != nil {
			t.Fatal(err)
		}
		q, _, err := r.s.pq.add(QueuedPrompt{Agent: "desk/w5:p1", Text: "for " + name, From: "the user"})
		if err != nil {
			t.Fatal(err)
		}
		r.s.rebindParked([]herdr.AgentInfo{{ID: "desk/" + held, Host: "desk", PaneID: held, Name: "w"}, {ID: "desk/w5:p1", Host: "desk", PaneID: "w5:p1", Name: name}})
		if got, ok := r.s.ledger.ByAgent("desk/w5:p1"); !ok || got.ID != e.ID {
			t.Errorf("%s lost its handoff: %v %+v", name, ok, got)
		}
		for _, it := range r.s.pq.list("", false) {
			if it.ID == q.ID && it.Agent != "desk/w5:p1" {
				t.Errorf("the prompt for %s went to %s", name, it.Agent)
			}
		}
	}
}

// comebye stops in the middle of a move. The next one finishes it.
func TestMoveCutShortIsFinished(t *testing.T) { eachKind(t, testMoveCutShortIsFinished) }

func testMoveCutShortIsFinished(t *testing.T) {
	record := func(r *moveRig, a herdr.AgentInfo, pane, going string) park.Record {
		rec := park.Record{ID: park.NewID(), Name: "w", Kind: r.kind, Host: "desk", SessionKind: a.AgentSession.Kind, Session: claudeSession(a), CWD: r.repo, Worktree: r.repo,
			PaneID: pane, Why: park.WhyMoved, ParkedAt: time.Now(), Going: going}
		if err := r.h.parkStore().Add(rec); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	resumedAs := func(t *testing.T, r *moveRig, rec park.Record) string {
		t.Helper()
		var got park.Record
		waitUntil(t, "the move to be finished", func() bool { got, _ = r.h.parkStore().Get(rec.ID); return !got.Parked() })
		if got.Going != "" {
			t.Errorf("still going to %s", got.Going)
		}
		return got.ResumedPane
	}
	ctx := context.Background()

	t.Run("started in herdr", func(t *testing.T) {
		r, a := streamedW(t)
		r.h.stop()
		rec := record(r, a, a.PaneID, park.GoingHerdr)
		if err := r.h.drv.Park(ctx, a.PaneID, false); err != nil {
			t.Fatal(err)
		}
		args, _ := park.ResumeArgs(r.kind, rec.SessionKind, rec.Session, nil)
		if _, err := r.h.startAgent(ctx, "w", r.kind, "w9:p1", args...); err != nil {
			t.Fatal(err)
		}
		r.stream(false)
		go r.h.RunMessages(ctx)
		if got := resumedAs(t, r, rec); got != "w9:p1" {
			t.Fatalf("it went to %s", got)
		}
		if r.h.drv.Parked(a.PaneID) || holder.Held(r.dir, a.PaneID) {
			t.Error("the streamed side is not over")
		}
		waitUntil(t, "its note", func() bool { return r.typed("run in a herdr pane again") == 1 })
	})
	t.Run("started over the stream", func(t *testing.T) {
		r, a := streamedW(t)
		r.h.stop()
		rec := record(r, a, "w5:p1", a.PaneID)
		go r.h.RunMessages(ctx)
		if got := resumedAs(t, r, rec); got != a.PaneID {
			t.Fatalf("it went to %s", got)
		}
		r.once(r.h, a.PaneID, "run over comebye's stream")
	})
	t.Run("stopped, and nothing started", func(t *testing.T) {
		r, a := streamedW(t)
		r.h.stop()
		rec := record(r, a, a.PaneID, "")
		if err := r.h.drv.Park(ctx, a.PaneID, false); err != nil {
			t.Fatal(err)
		}
		go r.h.RunMessages(ctx)
		if got := resumedAs(t, r, rec); got != a.PaneID {
			t.Fatalf("it went to %s", got)
		}
		r.idle(r.h, a.PaneID)
	})
	t.Run("left parked on purpose", func(t *testing.T) {
		r, a := streamedW(t)
		r.h.stop()
		rec := record(r, a, a.PaneID, "")
		if err := r.h.drv.Park(ctx, a.PaneID, false); err != nil {
			t.Fatal(err)
		}
		// Said to the user between the look at the list and the claim.
		_, _ = r.h.parkStore().Update(rec.ID, func(p *park.Record) { p.Why = "" })
		if done, resume := r.h.followStart(ctx, rec.ID, map[string]time.Time{}); !done || resume {
			t.Errorf("done %v, resume %v", done, resume)
		}
	})
	t.Run("not stopped yet", func(t *testing.T) {
		r, a := streamedW(t)
		r.h.stop()
		rec := record(r, a, a.PaneID, "")
		pid := r.h.streamPID(a.PaneID)
		go r.h.RunMessages(ctx)
		waitUntil(t, "the record to go", func() bool { _, ok := r.h.parkStore().Get(rec.ID); return !ok })
		if r.h.streamPID(a.PaneID) != pid {
			t.Error("it was restarted")
		}
	})
	t.Run("still looked for", func(t *testing.T) {
		r, a := streamedW(t)
		r.h.stop()
		rec := record(r, a, a.PaneID, park.GoingHerdr)
		if err := r.h.drv.Park(ctx, a.PaneID, false); err != nil {
			t.Fatal(err)
		}
		seen := map[string]time.Time{}
		r.h.followStarts(ctx, seen)
		if code, m := r.call("/api/resume", `{"id":"`+rec.ID+`"}`); code != 409 || m["code"] != codeStillRuns {
			t.Fatalf("a second start beside it: %d %v", code, m)
		}
		seen[rec.ID] = time.Now().Add(-time.Hour) // it never came
		r.h.followStarts(ctx, seen)
		if got := resumedAs(t, r, rec); got != a.PaneID {
			t.Fatalf("it went to %s", got)
		}
	})
}

// There is nothing to call off for an agent in herdr, and it is not restarted.
func TestCancelDoesNotRestartAHerdrAgent(t *testing.T) {
	eachKind(t, testCancelDoesNotRestartAHerdrAgent)
}

func testCancelDoesNotRestartAHerdrAgent(t *testing.T) {
	r, a := streamedW(t)
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	code, m := r.call("/api/restart", `{"agent":"w9:p1","name":"w","cancel":true,"force_schedule":true}`)
	if code != 409 || m["code"] != "no_restart_waiting" || len(r.rf.exits) != 0 {
		t.Errorf("%d %v, exits %v", code, m, r.rf.exits)
	}
}

// A forced move cuts a turn off: the agent is told so where it runs then, once,
// and with the right reason when it had to go back.
func TestForcedMoveTellsOfTheCut(t *testing.T) { eachKind(t, testForcedMoveTellsOfTheCut) }

func testForcedMoveTellsOfTheCut(t *testing.T) {
	r, a := streamedW(t)
	r.stream(false)
	r.working(a.PaneID, "[[long]] build")
	r.rf.startFail = 1
	m := r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w","force":true}`)
	if paneOfAnswer(m) != a.PaneID || !strings.Contains(m["note"].(string), "it was stopped before the turn ended") {
		t.Fatalf("back over the stream: %v", m)
	}
	r.once(r.h, a.PaneID, "cut off in the middle of a turn")

	r.working(a.PaneID, "[[long]] deploy")
	m = r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w","force":true}`)
	if paneOfAnswer(m) != "w9:p1" || !strings.Contains(m["note"].(string), "cut off in the middle of a turn") {
		t.Fatalf("to herdr: %v", m)
	}
	time.Sleep(1200 * time.Millisecond)
	if n := r.typed("cut off in the middle of a turn"); n != 1 {
		t.Errorf("told %d times", n)
	}
}

// What was started over the stream has not ended: the pane is not started
// beside it.
func TestRetryWaitsForTheStreamedAttempt(t *testing.T) {
	eachKind(t, testRetryWaitsForTheStreamedAttempt)
}

func testRetryWaitsForTheStreamedAttempt(t *testing.T) {
	r, a := streamedW(t)
	r.h.restart.setPending("w9:p1", &restartPending{name: "x", kind: r.kind, sessionKind: a.AgentSession.Kind, session: claudeSession(a), args: []string{"--resume", claudeSession(a)}, at: time.Now(), held: a.PaneID})
	code, m := r.call("/api/restart", `{"agent":"w9:p1"}`)
	if code != 409 || m["code"] != codeStillRuns || len(r.rf.starts) != 0 {
		t.Fatalf("%d %v, starts %v", code, m, r.rf.starts)
	}
	r.h.drv.Forget(a.PaneID)
	if code, m = r.call("/api/restart", `{"agent":"w9:p1"}`); code != 200 || len(r.rf.starts) != 1 {
		t.Errorf("once it ended: %d %v", code, m)
	}
}
