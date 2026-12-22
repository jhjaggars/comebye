package server

import (
	"context"
	"fmt"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// A waiting shepherd sleeps. The shepherd of a plan is a standing loop, but
// its passes are not on a two-hour clock: one that found nothing changed was
// a model turn that learned what the hub already knew. The hub sends it a
// pass when something happened on its plan since the last pass ended, and
// otherwise once a day (shepherdBackstop) as a backstop.
//
// What counts as something happened, read from the ledger and the to-do
// list (so a restarted hub reads the same):
//
//   - a hold's date passed on a member waiting to start (the hub starts
//     nothing by itself then: somebody has to look);
//   - an answer to a to-do the shepherd filed (or waits on) that the hub
//     does not relay to it: a relay is typed into its pane, which wakes it.
//
// A slice's ready notice (a slice that waited is ready, or can never be;
// slicewaits.go) is typed into the shepherd's pane the same way: it wakes
// the shepherd by itself and is not an event here.
//
// A member's report, a landing's result, red CI and a worker at a dialog
// reach the shepherd as hub notices (noticeRef), and a message for it is
// typed into its pane: those wake it themselves and add no pass of their
// own. Any turn that ends, a notice's too, is a pass end (LastPassAt), so
// the backstop counts from it.
//
// An event is acted on once: a pass is sent only for an event newer than
// both the last pass end and the last pass the hub sent. A pass the shepherd
// did not take is sent again after shepherdRetry, not a day later, so a lost
// prompt cannot stall the plan.
const (
	// shepherdBackstopMinutes is the shepherd's backstop pass (`--loop 24h`).
	shepherdBackstopMinutes = 24 * 60
	shepherdBackstop        = shepherdBackstopMinutes * time.Minute
	// shepherdRetry is when a pass the shepherd did not take is sent again.
	shepherdRetry = 2 * time.Hour
)

// shepherdPlan is the plan whose shepherd the entry is.
func (s *Server) shepherdPlan(e ledger.Entry) (ledger.Plan, bool) {
	if s.ledger == nil {
		return ledger.Plan{}, false
	}
	for _, p := range s.ledger.Plans() {
		if p.Shepherd == e.ID {
			return p, true
		}
	}
	return ledger.Plan{}, false
}

// planEvent is the newest thing that happened on a plan which the shepherd
// is not told by a notice.
type planEvent struct {
	At   time.Time
	What string // one plain line, for the pass
}

// planEventOf finds the newest such event at or before now (ok false: none).
func (s *Server) planEventOf(p ledger.Plan, shep ledger.Entry, now time.Time) (planEvent, bool) {
	var best planEvent
	found := false
	note := func(at time.Time, what string) {
		if at.After(now) {
			return
		}
		if !found || at.After(best.At) {
			best, found = planEvent{At: at, What: what}, true
		}
	}
	for _, m := range s.ledger.Members(p.ID) {
		if m.Status == ledger.Waiting && m.Hold != nil && m.Hold.Until != nil && m.Hold.Over(now) {
			note(*m.Hold.Until, "the hold on "+safeText(orDefault(m.Slice, m.Branch))+" ("+plainText(m.Hold.Reason, 80)+") is over")
		}
	}
	if s.todos != nil && shep.AgentID != "" {
		for _, t := range s.todos.List("") {
			mine := t.CreatedByID == shep.AgentID || waitingID(t) == shep.AgentID
			if !mine || t.Answer == nil || s.relayGate(t) == "" {
				continue // not its own, unanswered, or the hub types the answer into its pane
			}
			if landUndecided(t) {
				// The user's answer to the hub's own landing question: the hub is
				// acting on it (landask.go) and then types what it did into the
				// shepherd's pane, once. A pass now would reach the shepherd
				// before the lander does, and tell it nothing the relay will not.
				continue
			}
			note(t.Answer.At, "to-do "+safeText(t.ID)+" was answered")
		}
	}
	return best, found
}

// shepherdPassText is the prompt that starts a shepherd's pass: why it is
// sent, then the loop's own text.
func shepherdPassText(e ledger.Entry, why string) string {
	return loopPassLead + why + " Run one pass now: " + cleanLoop(e.Loop) +
		". When the pass is done, just stop: the hub sends the next one when something changes on your plan, and once a day otherwise, so do not schedule a wakeup or a cron. If the plan is over, file your report with `comebye report -`."
}

// shepherdPass sends the plan's shepherd its next pass when one is due.
func (s *Server) shepherdPass(ctx context.Context, l *loopMon, e ledger.Entry, a herdr.AgentInfo, p ledger.Plan, now time.Time) {
	if e.Status == ledger.Running && e.LoopEveryMinutes < shepherdBackstopMinutes {
		// A shepherd started before the daily rule was given the two-hour one.
		if got, err := s.ledger.SetLoop(e.ID, e.Loop, shepherdBackstop); err == nil {
			e = got
		}
	}
	l.mu.Lock()
	st := l.m[e.ID]
	base := st.start
	if e.LastPassAt != nil {
		base = *e.LastPassAt
	}
	sent := st.passAt
	l.mu.Unlock()

	var due time.Time
	var subject, why string
	if ev, ok := s.planEventOf(p, e, now); ok && ev.At.After(base) && ev.At.After(sent) {
		due = ev.At
		subject = fmt.Sprintf("pass/%s/ev/%d", e.ID, ev.At.Unix())
		why = "something changed on your plan: " + ev.What + "."
	} else {
		every := shepherdBackstop
		if d := e.LoopEvery(); d > every {
			every = d
		}
		why = "your daily look at the plan is due (nothing the hub sends you has changed it since your last pass)."
		due = base.Add(every)
		if sent.After(base) {
			// Sent, and no pass ended since: the shepherd did not take it.
			due = sent.Add(shepherdRetry)
			why = "your last pass was sent and not taken; the hub sends it again."
		}
		subject = fmt.Sprintf("pass/%s/%d", e.ID, due.Unix())
		if now.Before(due) {
			return
		}
	}
	s.sendPass(ctx, l, e, a, subject, shepherdPassText(e, why), due, now)
}
