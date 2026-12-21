package server

import (
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// shepRig is a loopRig whose worker is the shepherd of a plan with one
// waiting member. A test plays the shepherd: when a pass is sent it ends it
// with passEnd, as the ledger does when the agent's turn ends.
type shepRig struct {
	*loopRig
	plan   ledger.Plan
	member string
}

func newShepRig(t *testing.T, lastPass time.Duration) *shepRig {
	t.Helper()
	r := newLoopRig(t, "shepherd pass for plan p1: run comebye plan show p1")
	pass := autoT0.Add(lastPass)
	r.s.ledger.Fixture(r.id, func(e *ledger.Entry) { e.LoopEveryMinutes, e.LastPassAt = 120, &pass })
	p, err := r.s.ledger.AddPlan(ledger.Plan{Title: "Plan focus", Shepherd: r.id})
	if err != nil {
		t.Fatal(err)
	}
	m, err := r.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/b", Slice: "P2", PlanID: p.ID, Status: ledger.Waiting})
	if err != nil {
		t.Fatal(err)
	}
	return &shepRig{loopRig: r, plan: p, member: m.ID}
}

// passEnd: the shepherd's turn ended m minutes after the start.
func (r *shepRig) passEnd(m float64) {
	end := autoT0.Add(time.Duration(m * float64(time.Minute)))
	r.s.ledger.Fixture(r.id, func(e *ledger.Entry) { e.LastPassAt = &end })
}

// run steps the clock every 10 minutes from `from` to `to` (minutes); each
// pass the hub sends is taken at once and ends a minute later. It returns
// the minutes at which a pass was sent.
func (r *shepRig) run(from, to float64) []float64 {
	var sent []float64
	for m := from; m <= to; m += 10 {
		before, _ := r.counts()
		r.at(m, herdr.StatusIdle)
		if n, _ := r.counts(); n > before {
			sent = append(sent, m)
			r.passEnd(m + 1)
		}
	}
	return sent
}

const dayMin = 24 * 60.0

// Four quiet days give four passes, one a day, not 48.
func TestShepherdSleepsWhileThePlanIsQuiet(t *testing.T) {
	r := newShepRig(t, 0)
	sent := r.run(1, 4*dayMin+100)
	if len(sent) != 4 {
		t.Fatalf("four quiet days: %d passes at %v, want 4", len(sent), sent)
	}
	// Each a day after the last pass ended.
	for i := 1; i < len(sent); i++ {
		if sent[i]-sent[i-1] < dayMin {
			t.Errorf("passes at %v: less than a day apart", sent)
		}
	}
	if p := r.nudges[0]; !strings.HasPrefix(p, loopPassLead) || !strings.Contains(p, "daily look") || !strings.Contains(p, "shepherd pass for plan p1") {
		t.Fatalf("pass = %q", p)
	}
}

// A hold's date passing wakes the shepherd once, and not again.
func TestShepherdWokenWhenAHoldPasses(t *testing.T) {
	r := newShepRig(t, 0)
	until := autoT0.Add(5 * time.Hour)
	r.s.ledger.Fixture(r.member, func(e *ledger.Entry) {
		e.Hold = &ledger.Hold{Reason: "the shadow period", Until: &until, At: autoT0}
	})
	if sent := r.run(1, 299); len(sent) != 0 {
		t.Fatalf("passes before the date: %v", sent)
	}
	sent := r.run(300, 4*60+300)
	if len(sent) != 1 || sent[0] != 300 {
		t.Fatalf("the date passed: passes at %v, want one at 300", sent)
	}
	if p := r.nudges[0]; !strings.Contains(p, "something changed") || !strings.Contains(p, "P2") || !strings.Contains(p, "the shadow period") {
		t.Fatalf("pass = %q", p)
	}
	// The hold stays over, and is no new event: the next pass is the daily one.
	if sent := r.run(4*60+310, dayMin+330); len(sent) != 1 || sent[0] < dayMin+300 {
		t.Fatalf("after the event: passes at %v, want only the daily one", sent)
	}
	// A hold with no date, or one cleared, is no event.
	r2 := newShepRig(t, 0)
	r2.s.ledger.Fixture(r2.member, func(e *ledger.Entry) { e.Hold = &ledger.Hold{Reason: "sign-off", At: autoT0} })
	if sent := r2.run(1, dayMin-20); len(sent) != 0 {
		t.Fatalf("a hold with no date woke it: %v", sent)
	}
}

// An answer the hub does not relay to the shepherd wakes it; one it types
// into the shepherd's pane does not add a second prompt.
func TestShepherdWokenByAnAnswerItIsNotTold(t *testing.T) {
	r := newShepRig(t, 0)
	shep, _ := r.s.ledger.Get(r.id)
	clock := autoT0.Add(2 * time.Hour)
	r.s.todos.Now = func() time.Time { return clock }
	add := func(q string, waiting bool) todo.Todo {
		it := todo.Todo{Question: q, Kind: "decision", CreatedBy: "shepherd", CreatedByID: shep.AgentID, Source: todo.SourceAgent}
		if waiting {
			it.Waiting = &todo.TodoAgent{ID: shep.AgentID, Name: "pr-watch"}
		}
		got, _, err := r.s.todos.Add(it)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	told := add("Which way for the slice that is relayed?", true)
	if _, err := r.s.todos.Answer(told.ID, todo.TodoAnswer{Text: "use the second way", By: "me", Via: "app"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.s.todos.Get(told.ID); r.s.relayGate(got) != "" {
		t.Skipf("the rig's answer is gated (%s): this case needs an ungated one", r.s.relayGate(got))
	}
	if sent := r.run(125, 300); len(sent) != 0 {
		t.Fatalf("an answer the hub relays added a pass: %v", sent)
	}
	clock = autoT0.Add(6 * time.Hour)
	own := add("Land slice P3?", false) // nobody waits on it: the hub relays nothing
	if _, err := r.s.todos.Answer(own.ID, todo.TodoAnswer{Text: "land it", By: "me", Via: "app"}); err != nil {
		t.Fatal(err)
	}
	sent := r.run(361, 360+dayMin-30)
	if len(sent) != 1 || sent[0] != 361 {
		t.Fatalf("an answer nobody relays: passes at %v, want one at 361", sent)
	}
	if p := r.nudges[0]; !strings.Contains(p, "to-do "+own.ID+" was answered") {
		t.Fatalf("pass = %q", p)
	}
}

// Nothing is sent twice for one event: not while the pass runs or waits to
// be taken, and a restarted hub does not send it again. A pass the shepherd
// never took is sent again after two hours, not a day later.
func TestShepherdEventSentOnce(t *testing.T) {
	r := newShepRig(t, 0)
	until := autoT0.Add(time.Hour)
	r.s.ledger.Fixture(r.member, func(e *ledger.Entry) { e.Hold = &ledger.Hold{Reason: "the freeze", Until: &until, At: autoT0} })
	r.at(60, herdr.StatusIdle)
	r.want(1, 0, "the hold's date passed")
	for _, m := range []float64{60.2, 61, 90, 150, 179} { // not taken: no pass ended
		r.at(m, herdr.StatusIdle)
	}
	r.want(1, 0, "no second prompt for the same event")
	// A restarted hub forgets what it sent: the outbox still knows.
	r.s.loops.m = map[string]*loopSt{}
	r.at(100, herdr.StatusIdle)
	r.want(1, 0, "the restarted hub does not send the event again")
	// Never taken: sent again after the retry, once.
	// (the restarted hub noted it at minute 100)
	r.at(219, herdr.StatusIdle)
	r.want(1, 0, "not before the retry")
	r.at(220, herdr.StatusIdle)
	r.at(221, herdr.StatusIdle)
	r.want(2, 0, "a lost pass is sent again after two hours")
	r.passEnd(225)
	r.at(230, herdr.StatusIdle)
	r.at(60+dayMin, herdr.StatusIdle)
	r.want(2, 0, "taken: nothing more until the daily one")
}

// The daily pass cannot be starved: a pass that never ends sends nothing and
// stops nothing, and a restarted hub counts from the ledger's last pass end,
// or from now when the ledger has none (due a day later, never never).
func TestShepherdBackstopSurvivesRestartAndALongPass(t *testing.T) {
	r := newShepRig(t, 0)
	for m := 1.0; m <= 2*dayMin; m += 30 { // a pass that never ends: working all along
		r.at(m, herdr.StatusWorking)
	}
	r.want(0, 0, "no pass while one runs")
	end := autoT0.Add(2*time.Duration(dayMin)*time.Minute + time.Minute)
	r.s.ledger.Fixture(r.id, func(e *ledger.Entry) { e.LastPassAt = &end })
	r.at(2*dayMin+2, herdr.StatusIdle)
	r.want(0, 0, "just after the pass")
	// The hub restarts: its clock is empty, the ledger has the pass end.
	r.s.loops.m = map[string]*loopSt{}
	r.at(3*dayMin, herdr.StatusIdle)
	r.want(0, 0, "a restart does not make a pass due early")
	r.at(3*dayMin+1, herdr.StatusIdle)
	r.want(1, 0, "a day after the last pass ended")

	// No pass end on record (a shepherd that never ran a pass): the clock starts when the hub first sees it idle.
	r2 := newShepRig(t, 0)
	r2.s.ledger.Fixture(r2.id, func(e *ledger.Entry) { e.LastPassAt = nil })
	r2.at(10, herdr.StatusIdle)
	r2.at(dayMin+9, herdr.StatusIdle)
	r2.want(0, 0, "a day from first seen")
	r2.at(dayMin+10, herdr.StatusIdle)
	r2.want(1, 0, "due a day after the hub first saw it idle")
}

// A shepherd started before the daily rule has the two-hour loop on its
// entry: it is brought to the daily one, so the hub's own views agree.
func TestShepherdEarlierLoopMovedToDaily(t *testing.T) {
	r := newShepRig(t, 0)
	r.at(1, herdr.StatusIdle)
	if e, _ := r.s.ledger.Get(r.id); e.LoopEveryMinutes != shepherdBackstopMinutes {
		t.Fatalf("loop every = %d min", e.LoopEveryMinutes)
	}
	r.at(121, herdr.StatusIdle)
	r.want(0, 0, "two hours is no longer a pass")
}

// A loop that is not a shepherd's keeps its own clock and text.
func TestNonShepherdLoopKeepsItsClock(t *testing.T) {
	r := newLoopRig(t, "run a steward pass")
	pass := autoT0
	r.s.ledger.Fixture(r.id, func(e *ledger.Entry) { e.LoopEveryMinutes, e.LastPassAt = 120, &pass })
	// A plan that has a member waiting on a passed hold, but another worker as shepherd.
	p, _ := r.s.ledger.AddPlan(ledger.Plan{Title: "Plan", Shepherd: "someone-else"})
	until := autoT0.Add(time.Hour)
	r.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/b", PlanID: p.ID, Status: ledger.Waiting, Hold: &ledger.Hold{Reason: "x", Until: &until, At: autoT0}})
	r.at(119, herdr.StatusIdle)
	r.want(0, 0, "not before its interval")
	r.at(120, herdr.StatusIdle)
	r.want(1, 0, "its interval")
	if !strings.Contains(r.nudges[0], "your next pass is due (you run every 2h)") {
		t.Fatalf("pass = %q", r.nudges[0])
	}
	if e, _ := r.s.ledger.Get(r.id); e.LoopEveryMinutes != 120 {
		t.Fatalf("a non-shepherd loop was changed: %d", e.LoopEveryMinutes)
	}
}
