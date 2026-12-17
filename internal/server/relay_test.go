package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/todo"
)

// ansRig is todoServer plus a recorder for what the hub relays itself.
type ansRig struct {
	s     *Server
	coord *[]string // what reached the coordinator
	cmu   *sync.Mutex
	mu    sync.Mutex
	got   []string // relays: "agent id: text"
	err   error    // what the relay send returns (nil: delivered)
}

func newAnsRig(t *testing.T) *ansRig {
	t.Helper()
	s, coord, cmu := todoServer(t)
	r := &ansRig{s: s, coord: coord, cmu: cmu}
	s.todos.RelaySend = func(_ context.Context, a herdr.AgentInfo, text string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.err != nil {
			return r.err
		}
		r.got = append(r.got, a.ID+": "+text)
		return nil
	}
	return r
}

func (r *ansRig) relays() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.got...)
}

func (r *ansRig) setErr(err error) {
	r.mu.Lock()
	r.err = err
	r.mu.Unlock()
}

func (r *ansRig) told() []string {
	r.cmu.Lock()
	defer r.cmu.Unlock()
	return append([]string(nil), *r.coord...)
}

// add files an item waiting on the worker w2:p1 (name "home").
func (r *ansRig) add(t *testing.T, body string) todo.Todo {
	t.Helper()
	return todoOf(t, do(r.s, "POST", "/api/todos", agentHdr("w2:p1"), body).Body.Bytes())
}

func (r *ansRig) answer(t *testing.T, id, text string) {
	t.Helper()
	if w := do(r.s, "POST", "/api/todos/"+id+"/answer", userHdr, `{"text":"`+text+`"}`); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
}

// until polls cond for two seconds.
func until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (r *ansRig) state(id string) todo.Todo {
	it, _ := r.s.todos.Get(id)
	return it
}

// quiet waits until no background relay of the item is running. A queued or
// given-up relay records its state before the goroutine drops its in-flight
// mark, and a deliverTodoNotices pass in between is skipped, so a test that
// settles the queue and then runs one pass must wait here first.
func (r *ansRig) quiet(t *testing.T, id string) {
	t.Helper()
	until(t, "the relay goroutine to finish", func() bool {
		r.s.todos.Mu.Lock()
		defer r.s.todos.Mu.Unlock()
		return !r.s.todos.Relaying[id]
	})
}

// retryNow lets the retry pause of a failed relay pass. It waits for the
// relay goroutine first: that records the failure time after the item's
// Relay state, so clearing it earlier is undone and the next pass is skipped.
func (r *ansRig) retryNow(t *testing.T, id string) {
	t.Helper()
	r.quiet(t, id)
	r.s.todos.Mu.Lock()
	r.s.todos.RelayFail = map[string]time.Time{}
	r.s.todos.Mu.Unlock()
}

// eventsN waits for n events of the kind: the hub logs a relay's event after
// it closes the item, so the closed state is not a signal that it is there.
func (r *ansRig) eventsN(t *testing.T, kind string, n int) []Event {
	t.Helper()
	until(t, "the "+kind+" event(s)", func() bool { return len(r.events(kind)) >= n })
	return r.events(kind)
}

func (r *ansRig) events(kind string) []Event {
	return r.s.events.query(time.Time{}, []string{kind}, 0)
}

// pause lets a wrong send show up.
func pause() { time.Sleep(120 * time.Millisecond) }

func TestRelayPassesTheAnswerClosesAndLogs(t *testing.T) {
	r := newAnsRig(t)
	it := r.add(t, `{"question":"Which key should the service use?","options":[{"label":"Mint a key","detail":"fresh, rotates"},{"label":"Reuse the old key"}]}`)
	r.answer(t, it.ID, "ok 2")
	until(t, "the relay", func() bool { return len(r.relays()) == 1 })
	got := r.relays()[0]
	for _, want := range []string{"desk/w2:p1: Comebye (hub relay)", it.ID, "Which key should the service use?", `"ok 2"`, "Reuse the old key", "the user's own answer, typed by the hub"} {
		if !strings.Contains(got, want) {
			t.Errorf("relay lacks %q: %s", want, got)
		}
	}
	until(t, "the item to close", func() bool { return r.state(it.ID).State == todo.TodoDone })
	if g := r.state(it.ID); g.ClosedBy != "hub" || g.Notice != nil {
		t.Fatalf("closed = %+v", g)
	}
	ev := r.eventsN(t, evRelay, 1)
	pause() // a wrong second event would show up now
	ev = r.events(evRelay)
	if len(ev) != 1 || ev[0].Subject != it.ID || ev[0].Who != "home" || !strings.Contains(ev[0].Text, "ok 2") || !strings.Contains(ev[0].Text, "closed") {
		t.Fatalf("events = %+v", ev)
	}
	pause()
	if n := r.told(); len(n) != 0 {
		t.Fatalf("the coordinator was told: %v", n)
	}
	// A later pass sends nothing more.
	r.quiet(t, it.ID)
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	pause()
	if n := len(r.relays()); n != 1 {
		t.Fatalf("relays = %d", n)
	}
}

func TestRelayLeavesADeliveredRecord(t *testing.T) {
	r := newAnsRig(t)
	it := r.add(t, `{"question":"Which key should the service use?","options":[{"label":"Mint a key"},{"label":"Reuse the old key"}]}`)
	r.answer(t, it.ID, "ok 2")
	until(t, "the item to close", func() bool { return r.state(it.ID).State == todo.TodoDone })
	g := r.state(it.ID)
	rl := g.Relay
	if rl == nil || rl.State != relayDelivered || rl.To != "home" || rl.At.IsZero() {
		t.Fatalf("relay = %+v", rl)
	}
	got := r.relays()[0]
	text := strings.TrimPrefix(got, "desk/w2:p1: ")
	// The relay carries its tag into the transcript, and the record names it.
	if rl.Notice == "" || !strings.HasSuffix(text, noticeTag(rl.Notice)) || rl.Notice != noticeID(strings.TrimSuffix(text, noticeTag(rl.Notice))) {
		t.Fatalf("notice = %q, text %q", rl.Notice, text)
	}
	// The API hands the record out, so todo show can print it.
	if b := do(r.s, "GET", "/api/todos/"+it.ID, userHdr, "").Body.String(); !strings.Contains(b, `"state":"delivered"`) || !strings.Contains(b, `"to":"home"`) {
		t.Fatalf("api = %s", b)
	}
}

func TestRelayContextChoiceThatHoldsIsRelayed(t *testing.T) {
	r := newAnsRig(t)
	it := r.add(t, `{"question":"Land PR #85?","context":"1. Land it on main\n2. Hold it."}`)
	r.answer(t, it.ID, "ok 2")
	until(t, "the relay", func() bool { return len(r.relays()) == 1 })
	until(t, "the item to close", func() bool { return r.state(it.ID).State == todo.TodoDone })
	pause()
	if n := r.told(); len(n) != 0 {
		t.Fatalf("the coordinator was told: %v", n)
	}
}

func TestRelayFreeTextIsTheUsersOwnWords(t *testing.T) {
	r := newAnsRig(t)
	it := r.add(t, `{"question":"Branch?"}`)
	r.answer(t, it.ID, "yes, but do it on a branch")
	until(t, "the relay", func() bool { return len(r.relays()) == 1 })
	if g := r.relays()[0]; !strings.Contains(g, `Their words: "yes, but do it on a branch"`) {
		t.Fatalf("relay = %s", g)
	}
}

func TestRelayGatesGoToTheCoordinator(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(t *testing.T, r *ansRig, it todo.Todo)
		body   string
		answer string
	}{
		{name: "coordinator waiting", answer: "yes", body: `{"question":"q"}`,
			setup: func(t *testing.T, r *ansRig, it todo.Todo) {
				r.s.todos.Mutate(it.ID, func(i *todo.Todo) error {
					i.Waiting = &todo.TodoAgent{ID: "desk/w1:p1", Name: "coordinator"}
					return nil
				})
			}},
		{name: "release", answer: "yes", body: `{"question":"q"}`,
			setup: func(t *testing.T, r *ansRig, it todo.Todo) {
				r.s.todos.Mutate(it.ID, func(i *todo.Todo) error { i.Kind = "release"; return nil })
			}},
		{name: "approval", answer: "yes", body: `{"question":"q"}`,
			setup: func(t *testing.T, r *ansRig, it todo.Todo) {
				r.s.todos.Mutate(it.ID, func(i *todo.Todo) error { i.Kind = "approval"; return nil })
			}},
		{name: "option text says land", answer: "ok 1", body: `{"question":"q","options":[{"label":"Land it now"},{"label":"Wait"}]}`},
		{name: "option detail says merge", answer: "ok 2", body: `{"question":"q","options":[{"label":"Wait"},{"label":"Go","detail":"then merge the PR"}]}`},
		{name: "free text says approve", answer: "I approve", body: `{"question":"q"}`},
		{name: "free text says start", answer: "yes, start on it", body: `{"question":"q"}`},
		{name: "decision set with a plan", answer: "", body: `{"question":"q"}`,
			setup: func(t *testing.T, r *ansRig, it todo.Todo) {
				r.s.todos.Mutate(it.ID, func(i *todo.Todo) error { i.Set = &todo.TodoSet{Plan: "pl_1"}; return nil })
			}},
		{name: "ok N picks a land line from the context's list", answer: "ok 1", body: `{"question":"Next step for the sweep branch?","context":"1. Land it on main\n2. Hold it."}`},
		{name: "yes to a question that says land", answer: "yes", body: `{"question":"Land PR #85?"}`},
		{name: "bare ok N to a question that says land", answer: "ok 1", body: `{"question":"Land PR #85?"}`},
		{name: "item about a handoff awaiting landing", answer: "yes", body: `{"question":"q"}`,
			setup: func(t *testing.T, r *ansRig, it todo.Todo) {
				e, err := r.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "p", Branch: "b", AgentID: "desk/w9:p1", Status: ledger.Finished})
				if err != nil {
					t.Fatal(err)
				}
				r.s.todos.Mutate(it.ID, func(i *todo.Todo) error { i.Links = []todo.TodoLink{{Handoff: e.ID}}; return nil })
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newAnsRig(t)
			it := r.add(t, c.body)
			if c.setup != nil {
				c.setup(t, r, it)
			}
			if c.name == "decision set with a plan" {
				// answered as a whole: submit-style answer on the item
				r.s.todos.Mutate(it.ID, func(i *todo.Todo) error {
					i.State, i.Answer, i.Notice = todo.TodoAnswered, &todo.TodoAnswer{Text: "Decisions: all", By: "me", Via: "app", At: time.Now()}, &todo.TodoNotice{State: todo.TodoNoticePending, At: time.Now()}
					return nil
				})
				r.s.deliverTodoNotices(r.s.fleet.Agents())
			} else {
				r.answer(t, it.ID, c.answer)
			}
			until(t, "the coordinator notice", func() bool { return len(r.told()) == 1 })
			if n := r.told()[0]; !strings.Contains(n, "the user answered to-do item(s) "+it.ID) {
				t.Fatalf("notice = %s", n)
			}
			pause()
			if n := r.relays(); len(n) != 0 {
				t.Fatalf("the hub relayed a gate: %v", n)
			}
			if g := r.state(it.ID); g.State != todo.TodoAnswered {
				t.Fatalf("state = %s", g.State)
			}
			if ev := r.events(evRelay); len(ev) != 0 {
				t.Fatalf("events = %+v", ev)
			}
		})
	}
}

func TestRelayToAParkedAgentQueuesAndClosesOnDelivery(t *testing.T) {
	r := newAnsRig(t)
	rec := park.Record{ID: "pk_ghost00001", Name: "ghost", Kind: "claude", Host: "desk", PaneID: "w5:p1", ParkedAt: time.Now().Add(-time.Hour)}
	if err := r.s.parkStore().Add(rec); err != nil {
		t.Fatal(err)
	}
	it := todoOf(t, do(r.s, "POST", "/api/todos", userHdr, `{"question":"Cover egress too?","waiting":"desk/w5:p1"}`).Body.Bytes())
	r.answer(t, it.ID, "yes")
	until(t, "the queued relay", func() bool { return r.state(it.ID).Relay != nil && r.state(it.ID).Relay.State == relayQueued })
	q := r.s.pq.list("desk/w5:p1", false)
	if len(q) != 1 || !strings.Contains(q[0].Text, "Comebye (hub relay)") || !strings.Contains(q[0].Text, `"yes"`) {
		t.Fatalf("queue = %+v", q)
	}
	if !strings.Contains(queueText(q[0]), "[Queued by the hub") {
		t.Fatalf("stamp = %q", queueText(q[0]))
	}
	if g := r.state(it.ID); g.State != todo.TodoAnswered || len(r.relays()) != 0 || len(r.told()) != 0 {
		t.Fatalf("answered=%v relays=%v told=%v", g.State, r.relays(), r.told())
	}
	// The queue delivers it (after the resume): the next pass closes the item.
	r.quiet(t, it.ID)
	if _, err := r.s.pq.settle(q[0].ID, QueueDelivered, false); err != nil {
		t.Fatal(err)
	}
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	until(t, "the item to close", func() bool { return r.state(it.ID).State == todo.TodoDone })
	if rl := r.state(it.ID).Relay; rl == nil || rl.State != relayDelivered || rl.To != "ghost" || rl.Notice != "" {
		t.Fatalf("relay = %+v", rl)
	}
	if ev := r.eventsN(t, evRelay, 2); len(ev) != 2 { // queued, then relayed
		t.Fatalf("events = %+v", ev)
	}
	pause()
	if n := r.told(); len(n) != 0 {
		t.Fatalf("told = %v", n)
	}
}

func TestRelayQueueExpiryTellsTheCoordinator(t *testing.T) {
	r := newAnsRig(t)
	r.setErr(errDialogOpen) // the agent sits at a dialog: queued
	it := r.add(t, `{"question":"Which?"}`)
	r.answer(t, it.ID, "the second")
	until(t, "the queued relay", func() bool { return r.state(it.ID).Relay != nil && r.state(it.ID).Relay.State == relayQueued })
	q := r.s.pq.list("desk/w2:p1", false)
	if len(q) != 1 {
		t.Fatalf("queue = %+v", q)
	}
	// It expires on the queue (2 hours without the agent taking it).
	r.quiet(t, it.ID)
	if _, err := r.s.pq.settle(q[0].ID, QueueExpired, true); err != nil {
		t.Fatal(err)
	}
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	until(t, "the coordinator notice", func() bool { return len(r.told()) == 1 })
	n := r.told()[0]
	if !strings.Contains(n, it.ID) || !strings.Contains(n, "could not") || !strings.Contains(n, "expired after 2 hours") {
		t.Fatalf("notice = %s", n)
	}
	if g := r.state(it.ID); g.State != todo.TodoAnswered {
		t.Fatalf("state = %s", g.State)
	}
	if ev := r.events(evRelayFailed); len(ev) != 1 || !strings.Contains(ev[0].Text, "expired") {
		t.Fatalf("events = %+v", ev)
	}
}

func TestRelayToAGoneAgentTellsTheCoordinator(t *testing.T) {
	r := newAnsRig(t)
	it := r.add(t, `{"question":"Which?"}`)
	r.s.todos.Mutate(it.ID, func(i *todo.Todo) error { i.Waiting.Instance = "an-older-incarnation"; return nil })
	r.answer(t, it.ID, "the second")
	until(t, "the coordinator notice", func() bool { return len(r.told()) == 1 })
	if n := r.told()[0]; !strings.Contains(n, "the waiting agent is gone") || !strings.Contains(n, "relay it by hand") {
		t.Fatalf("notice = %s", n)
	}
	if g := r.state(it.ID); g.State != todo.TodoAnswered || len(r.relays()) != 0 {
		t.Fatalf("state = %s relays = %v", g.State, r.relays())
	}
	if ev := r.events(evRelayFailed); len(ev) != 1 {
		t.Fatalf("events = %+v", ev)
	}
}

func TestRelayFailedSendsKeepTheItemAndTellTheCoordinator(t *testing.T) {
	r := newAnsRig(t)
	r.setErr(errors.New("boom: write failed"))
	it := r.add(t, `{"question":"Which?"}`)
	r.answer(t, it.ID, "the second")
	fail := func(n int) {
		t.Helper()
		until(t, "a failed try", func() bool {
			g := r.state(it.ID)
			return g.Relay != nil && (g.Relay.Tries == n || g.Relay.State == relayGaveUp)
		})
		r.retryNow(t, it.ID)
	}
	fail(1)
	if n := r.told(); len(n) != 0 {
		t.Fatalf("told after one failure: %v", n)
	}
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	fail(2)
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	until(t, "the coordinator notice", func() bool { return len(r.told()) == 1 })
	if n := r.told()[0]; !strings.Contains(n, "3 sends failed") || !strings.Contains(n, "boom") {
		t.Fatalf("notice = %s", n)
	}
	if g := r.state(it.ID); g.State != todo.TodoAnswered || g.Relay.State != relayGaveUp {
		t.Fatalf("item = %+v", g)
	}
	if rec, ok := r.s.outbox.Get(relaySubject(r.state(it.ID))); ok && rec.State == outbox.Sent {
		t.Fatalf("a failed relay is recorded as sent: %+v", rec)
	}
	if ev := r.events(evRelayFailed); len(ev) != 1 {
		t.Fatalf("events = %+v", ev)
	}
	// The coordinator told once; no more passes resend it.
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	pause()
	if n := r.told(); len(n) != 1 {
		t.Fatalf("told = %v", n)
	}
}

func TestRelayAFailureThatRecoversIsRelayedOnce(t *testing.T) {
	r := newAnsRig(t)
	r.setErr(errors.New("flaky"))
	it := r.add(t, `{"question":"Which?"}`)
	r.answer(t, it.ID, "the second")
	until(t, "a failed try", func() bool { g := r.state(it.ID); return g.Relay != nil && g.Relay.Tries == 1 })
	r.setErr(nil)
	r.retryNow(t, it.ID)
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	until(t, "the item to close", func() bool { return r.state(it.ID).State == todo.TodoDone })
	if n := len(r.relays()); n != 1 || len(r.told()) != 0 {
		t.Fatalf("relays = %d told = %v", n, r.told())
	}
}

func TestRelayAClaimedAnswerIsNotSentAgain(t *testing.T) {
	r := newAnsRig(t)
	it := r.add(t, `{"question":"Which?"}`)
	// A hub that died while sending left the send started, and the agent's
	// transcript cannot be read to tell whether it arrived.
	r.s.todos.Mutate(it.ID, func(i *todo.Todo) error {
		i.State, i.Answer, i.Notice = todo.TodoAnswered, &todo.TodoAnswer{Text: "the second", By: "me", Via: "app", At: time.Now()}, &todo.TodoNotice{State: todo.TodoNoticePending, At: time.Now()}
		return nil
	})
	r.s.outbox.Put(outbox.Record{Key: relaySubject(r.state(it.ID)), To: "desk/w2:p1", State: outbox.Sending, Tag: "abcdef", Mark: -1, Tries: 1})
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	until(t, "the coordinator notice", func() bool { return len(r.told()) == 1 })
	if n := r.told()[0]; !strings.Contains(n, "may or may not have arrived") {
		t.Fatalf("notice = %s", n)
	}
	pause()
	if n := r.relays(); len(n) != 0 {
		t.Fatalf("sent again: %v", n)
	}
}

func TestRelayConcurrentPassesSendOnce(t *testing.T) {
	r := newAnsRig(t)
	it := r.add(t, `{"question":"Which?"}`)
	r.answer(t, it.ID, "the second")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.s.deliverTodoNotices(r.s.fleet.Agents()) }()
	}
	wg.Wait()
	until(t, "the item to close", func() bool { return r.state(it.ID).State == todo.TodoDone })
	pause()
	if n := len(r.relays()); n != 1 {
		t.Fatalf("relays = %d", n)
	}
}

func TestRelayDecisionSetEarlyThenFinal(t *testing.T) {
	r := newAnsRig(t)
	it := setAdd(t, r.s, setBody)
	putDraft(r.s, it.ID, `{"choices":{"D1":{"option":1,"confirmed":true}}}`)
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	until(t, "the early relay", func() bool { return len(r.relays()) == 1 })
	got := r.relays()[0]
	if !strings.Contains(got, "desk/w2:p1: Comebye (hub relay)") || !strings.Contains(got, "D1 Layout: One bucket") || !strings.Contains(got, "ahead of Submit") {
		t.Fatalf("early relay = %s", got)
	}
	until(t, "the early notice to settle", func() bool { g := r.state(it.ID); return g.Notice != nil && g.Notice.State == todo.TodoNoticeSent })
	if g := r.state(it.ID); g.State != todo.TodoOpen || len(g.Set.EarlyPending) != 0 {
		t.Fatalf("after early = %s %v", g.State, g.Set.EarlyPending)
	}
	pause()
	if n := r.told(); len(n) != 0 {
		t.Fatalf("told = %v", n)
	}
	// Saving the same early choice again does not relay again.
	putDraft(r.s, it.ID, `{"choices":{"D1":{"option":1,"confirmed":true},"D3":{"option":1,"confirmed":true},"D6":{"option":1,"confirmed":true}}}`)
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	pause()
	if n := len(r.relays()); n != 1 {
		t.Fatalf("relays = %d", n)
	}
	// Submit: the final answer is relayed and the item closes.
	if w := do(r.s, "POST", "/api/todos/"+it.ID+"/submit", userHdr, ``); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	until(t, "the final relay", func() bool { return len(r.relays()) == 2 })
	if g := r.relays()[1]; !strings.Contains(g, "the user answered your to-do") || !strings.Contains(g, "Layout") {
		t.Fatalf("final relay = %s", g)
	}
	until(t, "the item to close", func() bool { return r.state(it.ID).State == todo.TodoDone })
	if n := r.told(); len(n) != 0 {
		t.Fatalf("told = %v", n)
	}
	if ev := r.eventsN(t, evRelay, 2); len(ev) != 2 {
		t.Fatalf("events = %+v", ev)
	}
}

func TestRelayDecisionSetEarlyGateGoesToTheCoordinator(t *testing.T) {
	r := newAnsRig(t)
	body := strings.Replace(setBody, `{"label":"One bucket"}`, `{"label":"Start with one bucket"}`, 1)
	it := setAdd(t, r.s, body)
	putDraft(r.s, it.ID, `{"choices":{"D1":{"option":1,"confirmed":true}}}`)
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	until(t, "the early notice", func() bool { return len(r.told()) == 1 })
	if n := r.told()[0]; !strings.Contains(n, "settled decision(s) D1") {
		t.Fatalf("notice = %s", n)
	}
	pause()
	if n := r.relays(); len(n) != 0 {
		t.Fatalf("relayed a gate: %v", n)
	}
}
