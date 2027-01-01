package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/park"
)

// sendThrough starts a restart of pane and sends messages to it, by its id and
// by its name, all the way through it. Each must be accepted.
func (r *moveRig) sendThrough(what, pane string) (answer map[string]any, texts []string) {
	r.t.Helper()
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		// Not before it: a message starts a turn, which the restart waits for.
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if r.h.onMove.left(pane) {
				break
			}
		}
		for i := 0; ; i++ {
			target := []string{pane, "w"}[i%2]
			text := fmt.Sprintf("%s, number %d.", what, i)
			texts = append(texts, text)
			if w := postPrompt(r.h.Server, target, `{"text":"`+text+`"}`); w.Code != 200 {
				r.t.Errorf("%s, to %s: %d %s", text, target, w.Code, w.Body)
			}
			select {
			case <-done:
				return
			case <-time.After(200 * time.Millisecond):
			}
			if !r.h.restart.free(pane) {
				continue
			}
			return
		}
	})
	answer = r.must("/api/restart", `{"agent":"`+pane+`","name":"w","force_schedule":true}`)
	close(done)
	wg.Wait()
	late := what + ", just after it."
	if w := postPrompt(r.h.Server, pane, `{"text":"`+late+`"}`); w.Code != 200 {
		r.t.Errorf("%s: %d %s", late, w.Code, w.Body)
	}
	return answer, append(texts, late)
}

// eachOnce waits for the texts and checks that each went in once, here or
// there.
func (r *moveRig) eachOnce(texts []string) {
	r.t.Helper()
	count := func(s string) int { return r.typed(s) + r.arrived(s) }
	for _, s := range texts {
		waitUntil(r.t, s, func() bool { return count(s) > 0 })
	}
	time.Sleep(1200 * time.Millisecond) // a second look of RunMessages
	for _, s := range texts {
		if n := count(s); n != 1 {
			r.t.Errorf("%q arrived %d times", s, n)
		}
	}
	if len(texts) < 4 {
		r.t.Errorf("only %d messages: the move was over too soon to say anything", len(texts))
	}
}

// A message sent while an agent goes from one side to the other is accepted
// and arrives once, where the agent runs next; or where it came back, when the
// move does not work.
func TestMessageDuringAMove(t *testing.T) { eachKind(t, testMessageDuringAMove) }

func testMessageDuringAMove(t *testing.T) {
	const slow = 500 * time.Millisecond
	for _, c := range []struct {
		name     string
		toStream bool
		fails    bool
	}{{"to herdr", false, false}, {"to herdr, which fails", false, true}, {"to the stream", true, false}, {"to the stream, which fails", true, true}} {
		t.Run(c.name, func(t *testing.T) {
			r := newMoveRig(t)
			r.stream(true)
			a := r.start(r.h, "w")
			sid := claudeSession(a)
			r.rf.sessions["w9:p1"] = r.inHerdr(sid)
			pane := a.PaneID
			if c.toStream {
				r.stream(false)
				r.must("/api/restart", `{"agent":"`+pane+`","name":"w"}`)
				pane = "w9:p1"
				waitUntil(t, "it to be listed in herdr", func() bool { return r.h.resolveAgent(pane) != nil })
			}
			r.stream(c.toStream)
			set := func(m map[string]time.Duration) {
				r.h.fh.mu.Lock()
				r.slow = m
				r.h.fh.mu.Unlock()
			}
			set(map[string]time.Duration{"workspace.create": slow, "agent.start": slow, "pane.process_info": slow / 2})
			if c.fails && !c.toStream {
				r.rf.startFail = 1
			}
			if c.fails && c.toStream {
				defer r.h.loses(r.session(sid))()
			}
			m, texts := r.sendThrough("sent in a move", pane)
			set(nil)
			if at := paneOfAnswer(m); (at == pane) != c.fails {
				t.Fatalf("it runs as %s, was %s: %v", at, pane, m)
			}
			r.eachOnce(texts)
		})
	}
}

// A message to an agent that is parked, not moved, is refused as before.
func TestMessageToAParkedAgentIsRefused(t *testing.T) {
	eachKind(t, testMessageToAParkedAgentIsRefused)
}

func testMessageToAParkedAgentIsRefused(t *testing.T) {
	r, a := streamedW(t)
	r.must("/api/park", `{"agent":"`+a.PaneID+`","name":"w"}`)
	waitUntil(t, "it to leave the list", func() bool { return r.h.resolveAgent(a.PaneID) == nil })
	for _, target := range []string{a.PaneID, "w"} {
		if w := postPrompt(r.h.Server, target, `{"text":"to a parked one"}`); w.Code == 200 {
			t.Errorf("to %s: %d %s", target, w.Code, w.Body)
		}
	}
	if as := r.h.messages.List(); strings.Contains(fmt.Sprint(as), "to a parked one") {
		t.Errorf("kept: %+v", as)
	}
}

// The same window in a fresh start and in a model switch: a message sent all
// through them goes in once, after /clear into the new session.
func TestMessageDuringAFreshStartAndAModelSwitch(t *testing.T) {
	r := newMoveRig(t)
	r.writeHook(true)
	a := r.coordinator()
	before := claudeSession(a)
	send := func(what string, act func()) (texts []string) {
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			for i := 0; ; i++ {
				text := fmt.Sprintf("%s, number %d.", what, i)
				if w := postPrompt(r.h.Server, a.PaneID, `{"text":"`+text+`"}`); w.Code != 200 {
					t.Errorf("%s: %d %s", text, w.Code, w.Body)
				}
				texts = append(texts, text)
				select {
				case <-stop:
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		})
		act()
		close(stop)
		wg.Wait()
		return texts
	}
	texts := send("sent in a fresh start", func() {
		waitUntil(t, "/clear to be asked for", func() bool {
			_, err := r.h.cl.Clear(context.Background(), a.PaneID, 5*time.Second, r.h.digestLanded)
			return err == nil
		})
	})
	if r.sessionNow(a.PaneID) == before {
		t.Fatal("no new session")
	}
	texts = append(texts, send("sent in a switch", func() {
		waitUntil(t, "the switch", func() bool { _, err := r.h.cl.SetModel(context.Background(), a.PaneID, "sonnet"); return err == nil })
	})...)
	r.eachOnce(texts)
}

// comebye stopped in the middle of a move to the stream, with a message kept:
// the next one finishes the move and gives it to the agent, and not to another
// one that has its old pane by then.
func TestMessageOutlivesAComebyeStoppedInAMove(t *testing.T) {
	eachKind(t, testMessageOutlivesAComebyeStoppedInAMove)
}

func testMessageOutlivesAComebyeStoppedInAMove(t *testing.T) {
	r, a := streamedW(t)
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	r.stream(true)
	r.h.stop()
	r.h.waitBackground()
	rec := park.Record{ID: park.NewID(), Name: "w", Kind: r.kind, Host: "desk", SessionKind: a.AgentSession.Kind, Session: claudeSession(a),
		CWD: r.repo, Worktree: r.repo, PaneID: "w9:p1", Why: park.WhyMoved, ParkedAt: time.Now()}
	if err := r.h.parkStore().Add(rec); err != nil {
		t.Fatal(err)
	}
	id := held.NewMessageID()
	r.h.messages.Put(outbox.Record{Key: messageKey(id), To: "desk/w9:p1", State: outbox.Pending, Ack: true, Tag: id, Mark: -1, Text: "kept over a stop", Move: rec.ID})
	old := r.herdr
	r.herdr = func(fh *fakeLaunchHerdr) {
		old(fh)
		fh.set(func(f *fakeLaunchHerdr) {
			f.agents = []herdr.AgentInfo{{PaneID: "w9:p1", WorkspaceID: "w9", Name: "other", Agent: r.kind, Status: herdr.StatusIdle, CWD: "/"}}
		})
	}
	r.h = r.newHub()
	waitUntil(t, "the message", func() bool { return r.arrived("kept over a stop")+r.typed("kept over a stop") > 0 })
	time.Sleep(1200 * time.Millisecond)
	if n, m := r.arrived("kept over a stop"), r.typed("kept over a stop"); n != 1 || m != 0 {
		t.Errorf("it arrived %d times, and was typed into the pane %d times", n, m)
	}
}

// movedW is agent w in herdr's pane w9:p1, with claude_stream on again.
func movedW(t *testing.T) (*moveRig, herdr.AgentInfo) {
	t.Helper()
	r, a := streamedW(t)
	r.rf.sessions["w9:p1"] = r.inHerdr(claudeSession(a))
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	waitUntil(t, "in herdr", func() bool { return r.h.resolveAgent("w9:p1") != nil })
	r.stream(true)
	return r, a
}

// other puts another agent in w's old pane.
func (r *moveRig) other() {
	r.h.fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{{PaneID: "w9:p1", WorkspaceID: "w9", Name: "other", Agent: r.kind, Status: herdr.StatusIdle, CWD: "/"}}
	})
	r.h.manager.Refresh()
	waitUntil(r.t, "the other agent", func() bool { a := r.h.resolveAgent("w9:p1"); return a != nil && a.Name == "other" })
}

// A message kept for an agent whose move left no record is not another's that
// runs in its pane by then.
func TestKeptMessageIsNotTypedIntoAnotherAgent(t *testing.T) {
	eachKind(t, testKeptMessageIsNotTypedIntoAnotherAgent)
}

func testKeptMessageIsNotTypedIntoAnotherAgent(t *testing.T) {
	r, a := movedW(t)
	r.other()
	for _, name := range []string{"w", ""} {
		id := held.NewMessageID()
		r.h.messages.Put(outbox.Record{Key: messageKey(id), To: "desk/w9:p1", State: outbox.Pending, Ack: true, Tag: id, Mark: -1, Text: "meant for w",
			Move: park.NewID(), Name: name, Session: claudeSession(a)})
	}
	// A queued send whose turn comes when the agent has gone.
	r.h.forwardMessage(outbox.Record{Key: messageKey(held.NewMessageID()), To: "desk/w9:p1", Mark: -1, Text: "meant for w", Move: park.NewID(), Name: "w", Session: claudeSession(a)}, "w9:p1", "w9:p1")
	time.Sleep(2500 * time.Millisecond)
	if n := r.typed("meant for w"); n != 0 {
		t.Errorf("typed into the other agent %d times", n)
	}

	// One sent to the agent that has the pane now is that agent's, also while the
	// move of the one before it is being finished.
	rec := park.Record{ID: park.NewID(), Name: "w", Kind: r.kind, Host: "desk", SessionKind: a.AgentSession.Kind, Session: claudeSession(a),
		CWD: r.repo, Worktree: r.repo, PaneID: "w9:p1", Why: park.WhyMoved, ParkedAt: time.Now()}
	r.h.starting.Store(rec.ID, true) // so it stays under way
	if err := r.h.parkStore().Add(rec); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{"other", "w9:p1"} {
		if w := postPrompt(r.h.Server, to, `{"text":"for the other"}`); w.Code != 200 {
			t.Errorf("to %s: %d %s", to, w.Code, w.Body)
		}
	}
	if n := r.typed("for the other"); n != 2 {
		t.Errorf("%d of 2 were typed into its pane", n)
	}
}

// A message sent as the move begins is typed before it, and then the restart
// says so, or it is kept; it is never refused.
func TestMessageAsAMoveBegins(t *testing.T) { eachKind(t, testMessageAsAMoveBegins) }

func testMessageAsAMoveBegins(t *testing.T) {
	for _, off := range []time.Duration{0, 200, 400} {
		t.Run((off * time.Millisecond).String(), func(t *testing.T) {
			r, _ := movedW(t)
			r.h.fh.mu.Lock()
			r.slow = map[string]time.Duration{"pane.read": 150 * time.Millisecond}
			r.h.fh.mu.Unlock()
			done := make(chan int)
			go func() {
				code, _ := r.call("/api/restart", `{"agent":"w9:p1","name":"w","force_schedule":true}`)
				done <- code
			}()
			time.Sleep(off * time.Millisecond)
			if w := postPrompt(r.h.Server, "w9:p1", `{"text":"raced"}`); w.Code != 200 {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			if code := <-done; code != 200 && code != 409 {
				t.Errorf("the restart: %d", code)
			}
			waitUntil(t, "the message", func() bool { return r.typed("raced")+r.arrived("raced") > 0 })
			time.Sleep(1200 * time.Millisecond)
			if n := r.typed("raced") + r.arrived("raced"); n != 1 {
				t.Errorf("it arrived %d times", n)
			}
		})
	}
}

// Messages sent while the next comebye finishes a move that was cut short.
func TestMessageWhileACutMoveIsFinished(t *testing.T) {
	eachKind(t, testMessageWhileACutMoveIsFinished)
}

func testMessageWhileACutMoveIsFinished(t *testing.T) {
	r, a := streamedW(t)
	if err := r.h.drv.Park(t.Context(), a.PaneID, false); err != nil {
		t.Fatal(err)
	}
	r.stream(false)
	r.h.stop()
	r.h.waitBackground()
	if err := r.h.parkStore().Add(park.Record{ID: park.NewID(), Name: "w", Kind: r.kind, Host: "desk", SessionKind: a.AgentSession.Kind, Session: claudeSession(a),
		CWD: r.repo, Worktree: r.repo, PaneID: a.PaneID, Why: park.WhyMoved, ParkedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	r.h.fh.mu.Lock() // a last call to the stopped hub's herdr may still be answered
	r.rf.sessions["w9:p1"] = r.inHerdr(claudeSession(a))
	r.slow = map[string]time.Duration{"workspace.create": time.Second, "agent.start": time.Second}
	r.h.fh.mu.Unlock()
	r.h = r.newHub()
	var texts []string
	for i := range 8 {
		text := fmt.Sprintf("while it is finished, number %d.", i)
		if w := postPrompt(r.h.Server, []string{a.PaneID, "w"}[i%2], `{"text":"`+text+`"}`); w.Code != 200 {
			t.Errorf("%s %d %s", text, w.Code, w.Body)
		}
		texts = append(texts, text)
		time.Sleep(400 * time.Millisecond)
	}
	for _, text := range texts {
		waitUntil(t, text, func() bool { return r.typed(text)+r.arrived(text) > 0 })
	}
	time.Sleep(1200 * time.Millisecond)
	for _, text := range texts {
		if n := r.typed(text) + r.arrived(text); n != 1 {
			t.Errorf("%s arrived %d times", text, n)
		}
	}
}

// Kept in a move that failed, and the agent moved again before it went in.
func TestKeptMessageFollowsALaterMove(t *testing.T) { eachKind(t, testKeptMessageFollowsALaterMove) }

func testKeptMessageFollowsALaterMove(t *testing.T) {
	r, a := movedW(t)
	now := paneOfAnswer(r.must("/api/restart", `{"agent":"w9:p1","name":"w","force_schedule":true}`))
	r.idle(r.h, now)
	to, _ := r.h.whereNow(outbox.Record{To: "desk/w9:p1", Move: park.NewID(), Name: "w", Session: claudeSession(a)}, "w9:p1")
	if to == nil || to.PaneID != now {
		t.Errorf("it goes to %v, not %s", to, now)
	}
}

// Two kept messages arrive in the order they were sent, though the first try of
// the first is held.
func TestKeptMessagesKeepTheirOrder(t *testing.T) { eachKind(t, testKeptMessagesKeepTheirOrder) }

func testKeptMessagesKeepTheirOrder(t *testing.T) {
	r, a := movedW(t)
	keep := 1
	r.h.fh.set(func(f *fakeLaunchHerdr) {
		inner := f.hook
		f.hook = func(method string, p map[string]any) (any, *herdr.Error, bool) {
			if s, _ := p["text"].(string); method == "agent.prompt" && strings.Contains(s, "one of two") && keep > 0 {
				keep--
				return nil, &herdr.Error{Code: "input_busy", Message: "text in the box"}, true
			}
			return inner(method, p)
		}
	})
	for _, text := range []string{"one of two", "two of two"} {
		id := held.NewMessageID()
		r.h.messages.Put(outbox.Record{Key: messageKey(id), To: "desk/w9:p1", State: outbox.Pending, Ack: true, Tag: id, Mark: -1, Text: text,
			Move: park.NewID(), Name: "w", Session: claudeSession(a)})
	}
	waitUntil(t, "both", func() bool { return r.typed("one of two") > 0 && r.typed("two of two") > 0 })
	r.h.fh.mu.Lock()
	defer r.h.fh.mu.Unlock()
	if all := strings.Join(r.took, "|"); keep != 0 || strings.Index(all, "one of two") > strings.Index(all, "two of two") {
		t.Errorf("keep %d more, typed %q", keep, r.took)
	}
}

// Who the agent of a move is.
func TestMovingIs(t *testing.T) {
	mv := moving{"m", "w9:p1", "w", "s1"}
	sess := func(v string) *herdr.AgentSessionInfo { return &herdr.AgentSessionInfo{Value: v} }
	for _, c := range []struct {
		what string
		a    herdr.AgentInfo
		want bool
	}{
		{"its name, in another pane", herdr.AgentInfo{PaneID: "w3:p1", Name: "w"}, true},
		{"its pane and session, the name cleared", herdr.AgentInfo{PaneID: "w9:p1", AgentSession: sess("s1")}, true},
		{"its pane, unnamed, another session", herdr.AgentInfo{PaneID: "w9:p1", AgentSession: sess("s2")}, false},
		{"its pane, another name", herdr.AgentInfo{PaneID: "w9:p1", Name: "other", AgentSession: sess("s1")}, false},
	} {
		if got := mv.is(c.a); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
	var m movingPanes
	settled, _ := m.leaves(mv)
	again, ok := m.leaves(mv)
	again()
	if ok || !m.left("w9:p1") {
		t.Error("a second look at the same move ended it")
	}
	settled()
	done, ok := m.types(context.Background(), herdr.AgentInfo{PaneID: "w9:p1", Name: "w"})
	if _, moves := m.leaves(mv); !ok || moves {
		t.Error("a move began while a prompt was typed")
	}
	done()
	if _, ok := m.leaves(mv); !ok {
		t.Error("no move after the prompt")
	}
}
