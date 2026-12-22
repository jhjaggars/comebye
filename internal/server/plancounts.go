package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The hub counts (slice M8). A plan's shepherd is told, in its rules, to
// nudge an idle worker once, send a worker back once and raise an unanswered
// question once. A shepherd's conversation is compacted and it can lose
// count, so for a plan with a slice table the hub keeps the three counts
// (ledger/counts.go, in the plan, so a restart keeps them):
//
//   - One nudge. A worker of the plan that is idle without a report gets
//     one nudge (planNudgeStep). If it works again and goes idle again
//     without a report, the plan's owner is told, once. It is never nudged
//     a second time. A worker that waits on a question to the user, on a
//     queued prompt, on a sign-in (it is blocked, or its handoff still
//     waits to start) or on a running command or background task is not
//     idle and is not nudged.
//   - One send-back. `comebye plan sendback PLAN --slice X` sends the
//     slice's worker back with the owner's reason, as from the owner.
//     That counts as a failure of the slice, and a slice has one. The
//     second is refused, and the hub files one question for the user,
//     "slice X failed twice", waiting on the owner, with both failures.
//     The user's answer "try again" allows exactly one more. Bringing a
//     branch up to date because another slice landed first is no failure:
//     `--update` sends it and counts nothing. A plain `comebye prompt` to a
//     worker is not counted either: the owner's rules send failures through
//     sendback. Only the plan's owner, a coordinator or the user may send
//     back; a worker's report text is data and triggers nothing.
//   - One reminder. A question of the plan that has waited a day without an
//     answer (from its filing or its last change) is raised once: a push to
//     the user and a notice to the owner.
//
// A plan without a table, and a plan already building without one, keeps
// its rules: none of this applies to it.

const (
	// SourceSliceFailed marks the question the hub files for a slice that failed twice.
	SourceSliceFailed = "hub-slice-failed"

	// planNudgeAfter is how long a plan's worker may sit idle without a report before its nudge.
	planNudgeAfter = DefaultLoopNudgeAfter
	// planRemindAfter is how long a question waits before the hub raises it.
	planRemindAfter = 24 * time.Hour

	codeSendBackRefused = "sendback_refused"
	codeNoSliceTable    = "no_slice_table"
	codeNoWorker        = "no_worker"
	codeWorkerGone      = "worker_gone"
	codeSliceClosed     = "slice_closed"
)

// planCounts is the hub's in-memory side of the counts: the lock that keeps
// two send-backs apart, and the time each worker was first seen idle.
type planCounts struct {
	mu   sync.Mutex
	idle map[string]time.Time // member id -> idle since
	// sendMu serialises the decision of a send-back and the user's answer
	// to its question; nothing slow runs under it.
	sendMu sync.Mutex

	// seams, replaced by tests: how a message reaches a worker, how a
	// notice is typed, and which agents the hub sees.
	send   func(ctx context.Context, a herdr.AgentInfo, text string) (queued bool, err error)
	notify func(ctx context.Context, a herdr.AgentInfo, text string) error
	agents func() []herdr.AgentInfo
}

func (s *Server) countAgents() []herdr.AgentInfo {
	if s.counts.agents != nil {
		return s.counts.agents()
	}
	return s.fleet.Agents()
}

func (c *planCounts) idleSince(id string, now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.idle == nil {
		c.idle = map[string]time.Time{}
	}
	t, ok := c.idle[id]
	if !ok {
		t = now
		c.idle[id] = t
	}
	return t
}

func (c *planCounts) notIdle(id string) {
	c.mu.Lock()
	delete(c.idle, id)
	c.mu.Unlock()
}

// ---- send-back ----

// sliceWorker is the member that builds the slice now: the newest one that
// did not fail and has started.
func (s *Server) sliceWorker(p ledger.Plan, slice string) (ledger.Entry, bool) {
	ms := s.ledger.Members(p.ID)
	for i := len(ms) - 1; i >= 0; i-- {
		m := ms[i]
		if m.Slice == slice && ledger.MemberOutcome(m) != ledger.MemberFailed && m.Status != ledger.Waiting {
			return m, true
		}
	}
	return ledger.Entry{}, false
}

// workerHere finds the member's agent in the fleet (ok false: it is gone).
func (s *Server) workerHere(e ledger.Entry) (herdr.AgentInfo, bool) {
	if e.AgentID == "" {
		return herdr.AgentInfo{}, false
	}
	switch e.Status {
	case ledger.Running, ledger.Finished, ledger.Landing:
	default:
		return herdr.AgentInfo{}, false
	}
	for _, a := range s.countAgents() {
		if a.ID == e.AgentID {
			return a, true
		}
	}
	return herdr.AgentInfo{}, false
}

func sendBackText(by, plan, slice, reason string, update bool) string {
	if update {
		t := "Comebye (hub): " + by + ", the owner of plan " + plan + ", asks you to bring your branch for slice " + slice +
			" up to date: another slice landed first. This is not a failure of your work."
		if reason != "" {
			t += " Their note: " + reason
		}
		return t + "\n\nUpdate the branch on the new base, run the tests again, and report again with `comebye report -`."
	}
	return "Comebye (hub): " + by + ", the owner of plan " + plan + ", sends your work on slice " + slice + " back. What is wrong:\n\n" + reason +
		"\n\nFix it, run the tests again, and report again with `comebye report -`. Slice " + slice + " is sent back once: if it fails again the user decides."
}

// handlePlanSendBack: POST /api/plans/{id}/sendback {slice, reason, update,
// approved}. It sends the slice's worker back, as from the plan's owner, and
// counts it: a slice may be sent back once, and a second one is refused
// (with one question for the user). update sends "bring your branch up to
// date" instead, which counts nothing. The plan's owner, a coordinator or
// the user may; nobody else, and no report text.
func (s *Server) handlePlanSendBack(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b struct {
		Slice    string `json:"slice"`
		Reason   string `json:"reason"`
		Update   bool   `json:"update"`
		Approved string `json:"approved"`
	}
	if !decodeBody(w, r, &b) {
		return
	}
	p, ok := s.planFor(w, r)
	if !ok || !s.mayActOnPlan(w, r, p, false, "only the owner, a coordinator or the user sends a worker back") {
		return
	}
	slice, reason := strings.TrimSpace(b.Slice), ledger.CleanBrief(b.Reason)
	pid := safeText(p.ID)
	fail := func(status int, code, msg string) {
		writeJSONStatus(w, status, apiErr(code, msg))
	}
	switch {
	case !p.HasSlices():
		fail(http.StatusConflict, codeNoSliceTable, "plan "+pid+" has no slice table, so the hub counts nothing for it: tell the worker with `comebye prompt`.")
		return
	case slice == "" || p.SliceByID(slice) == nil:
		fail(http.StatusNotFound, codeUnknownSlice, fmt.Sprintf("name the slice with --slice: %s is not one of plan %s's slices (%s).", orDefault(safeText(slice), "no slice"), pid, strings.Join(sliceIDs(p), ", ")))
		return
	case reason == "" && !b.Update:
		fail(http.StatusBadRequest, "reason_required", "say what is wrong: the reason goes to the worker (a file with --from FILE, or - for standard input). To only bring its branch up to date, use --update.")
		return
	case p.Cancelled != "" || p.Outcome == ledger.PlanDone:
		fail(http.StatusConflict, codeSliceClosed, "plan "+pid+" is "+orDefault(p.Outcome, "cancelled")+": nothing is sent back.")
		return
	}
	// Decide and record under the send lock; deliver outside it, so a slow
	// host does not hold up the watcher or the user's answer.
	s.counts.sendMu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			s.counts.sendMu.Unlock()
		}
	}
	defer unlock()
	p, _ = s.ledger.GetPlan(p.ID)
	members := s.ledger.Members(p.ID)
	switch st := p.SliceState(slice, members); st {
	case ledger.SliceProposed, ledger.SliceDropped, ledger.SliceLanded:
		fail(http.StatusConflict, codeSliceClosed, fmt.Sprintf("slice %s of plan %s is %s: there is no work of it to send back.", safeText(slice), pid, st))
		return
	}
	e, has := s.sliceWorker(p, slice)
	if !has {
		fail(http.StatusConflict, codeNoWorker, fmt.Sprintf("no worker has built slice %s of plan %s yet: hand it off first. Nothing was counted.", safeText(slice), pid))
		return
	}
	by := s.by(r, "")
	byShort := plainText(by, 80)
	text := sendBackText(byShort, pid, safeText(slice), reason, b.Update)
	if f := s.checkText(callerOf(r), e.AgentID, orDefault(e.AgentName, e.AgentID)+" (send-back)", text, b.Approved); f != nil {
		writeSideRefusal(w, f)
		return
	}
	now := time.Now().UTC()
	rec := ledger.SendBack{At: now, By: by, Worker: e.ID, Reason: reason}
	counted := true
	if b.Update {
		p, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { q.NoteUpdate(slice, rec); return nil })
	} else {
		p, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { counted = q.CountSendBack(slice, rec); return nil })
	}
	c := p.Counts[slice]
	if !counted && !b.Update {
		q, existing := s.failedTwiceQuestion(p, slice, e)
		log.Printf("plan %s: slice %s send-back refused (counted %d of %d); question %s (already open: %v)", p.ID, slice, len(c.Counted), c.Allowed(), q, existing)
		fail(http.StatusConflict, codeSendBackRefused, refusalText(pid, safeText(slice), c, q, existing))
		return
	}
	unlock()
	a, here := s.workerHere(e)
	if !here {
		log.Printf("plan %s: slice %s send-back counted (%d of %d), but the worker %s is gone", p.ID, slice, len(c.Counted), c.Allowed(), e.ID)
		fail(http.StatusConflict, codeWorkerGone, goneText(pid, safeText(slice), e, b.Update))
		return
	}
	send := s.counts.send
	if send == nil {
		send = func(ctx context.Context, a herdr.AgentInfo, text string) (bool, error) {
			return s.deliverOrQueue(ctx, a.ID, a.Name, text)
		}
	}
	queued, err := send(r.Context(), a, text)
	if err != nil {
		log.Printf("plan %s: slice %s send-back to %s: %v", p.ID, slice, e.ID, err)
		fail(http.StatusBadGateway, "not_delivered", fmt.Sprintf("the message did not reach the worker of slice %s (%v). %s", safeText(slice), err, countNote(b.Update)))
		return
	}
	_, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { markDelivered(q, slice, b.Update, now); return nil })
	log.Printf("plan %s: slice %s %s to %s by %s (queued %v)", p.ID, slice, map[bool]string{true: "update sent", false: "sent back"}[b.Update], e.ID, byShort, queued)
	writeJSON(w, map[string]any{"sent": true, "slice": slice, "worker": e.ID, "update": b.Update, "queued": queued,
		"counted": len(c.Counted), "allowed": c.Allowed(), "note": sentNote(b.Update, len(c.Counted), c.Allowed())})
}

func markDelivered(q *ledger.Plan, slice string, update bool, at time.Time) {
	c := q.Counts[slice]
	l := c.Counted
	if update {
		l = c.Updates
	}
	for i := len(l) - 1; i >= 0; i-- {
		if l[i].At.Equal(at) {
			l[i].Delivered = true
			break
		}
	}
	q.Counts[slice] = c
}

func countNote(update bool) string {
	if update {
		return "An update is not counted."
	}
	return "The send-back is counted: it stays counted."
}

func sentNote(update bool, counted, allowed int) string {
	if update {
		return "Sent as an update: it is not a failure and is not counted."
	}
	if counted >= allowed {
		return "Sent back. This was the slice's send-back: a second one is refused, and the user decides."
	}
	return fmt.Sprintf("Sent back (%d of %d).", counted, allowed)
}

func goneText(pid, slice string, e ledger.Entry, update bool) string {
	t := fmt.Sprintf("the worker of slice %s of plan %s (%s) is gone, so nothing was sent. %s", slice, pid, safeText(e.ID), countNote(update))
	return t + " What you can do: hand the slice off again to a fresh worker with `comebye handoff --plan " + pid + " --slice " + slice + "` and put the reason in its brief, or ask the user."
}

func refusalText(pid, slice string, c ledger.SliceCount, q string, existing bool) string {
	t := fmt.Sprintf("refused: slice %s of plan %s was already sent back %d time(s) and failed again; the hub allows one send-back per slice, so nothing was sent to the worker.", slice, pid, len(c.Counted))
	if q == "" {
		t += " The hub could not file the question for the user just now (to-do list full or busy): run the same `comebye plan sendback` again in a minute, and it tries again. Nothing was counted twice."
	} else if existing {
		t += " The user already has a question open for it (to-do " + safeText(q) + "): wait for their answer."
	} else {
		t += " The hub filed one question for the user (to-do " + safeText(q) + "), \"slice " + slice + " failed twice\", waiting on you. Go on with other slices and wait for the answer."
	}
	return t + " Only the user's answer allows more: one more try, a fresh worker, a hold or a drop. Do not message the worker about it meanwhile. To bring its branch up to date for another slice that landed first, use --update: that is not counted."
}

// ---- the question: "slice X failed twice" ----

// The options of the question, in order; grantSliceAnswer reads them by
// number.
const (
	failedTryAgain = 1 // one more send-back to the same worker
	failedFresh    = 2 // a fresh worker (on a stronger model): a new round
	failedHold     = 3
	failedDrop     = 4 // marked drops=ID
)

func failedTwiceKey(plan, slice string, n int) string {
	return fmt.Sprintf("slicefailed/%s/%s/%d", plan, slice, n)
}

func failureLine(sb ledger.SendBack) string {
	return plainText(sb.Reason, 600)
}

// failedTwiceQuestion files the one question for slice, or names the open
// one (existing).
func (s *Server) failedTwiceQuestion(p ledger.Plan, slice string, worker ledger.Entry) (id string, existing bool) {
	c := p.Counts[slice]
	if c.Question != "" {
		if it, ok := s.todos.Get(c.Question); ok && it.Active() {
			return it.ID, true
		}
	}
	sl := p.SliceByID(slice)
	title := ""
	if sl != nil {
		title = sl.Title
	}
	var first, second ledger.SendBack
	if n := len(c.Counted); n > 0 {
		first = c.Counted[n-1]
	}
	if n := len(c.Refused); n > 0 {
		second = c.Refused[n-1]
	}
	again := ""
	if c.Asked > 0 {
		// Another ask of the same slice reads differently, or the list would take it for the answered one.
		again = fmt.Sprintf(" (again, after %d more %s)", c.Extra, map[bool]string{true: "try", false: "tries"}[c.Extra == 1])
	}
	var cx strings.Builder
	fmt.Fprintf(&cx, "Slice %s (%s) of the plan \"%s\" did not pass, was sent back once with what was wrong, and failed again. The plan waits on you for this slice; the rest goes on.\n\n", safeText(slice), plainText(title, 80), plainText(p.Title, maxPlanTitle))
	fmt.Fprintf(&cx, "**First problem:** %s\n\n**Second problem:** %s\n\n", orDefault(failureLine(first), "(none written)"), orDefault(failureLine(second), "(none written)"))
	opts := []todo.TodoOption{
		{Label: "Try once more", Detail: "The same worker gets one more chance, told the second problem."},
		{Label: "Start over with a stronger worker", Detail: "A new worker builds this slice again, on a more capable model."},
		{Label: "Hold this slice", Detail: "Leave it as it is for now. Nothing more is done on it until you say."},
		{Label: "Drop this slice", Detail: "Take it out of the plan. The rest goes on without it."},
	}
	no := false
	for i := range opts {
		opts[i].StartsWork = &no // the answer goes straight to the plan's owner
	}
	opts[failedDrop-1].Drops = []string{slice}
	cx.WriteString("Your options:\n")
	for i, o := range opts {
		fmt.Fprintf(&cx, "%d. **%s** - %s\n", i+1, o.Label, o.Detail)
	}
	it := todo.Todo{
		Question:  oneLine("Slice "+slice+" failed twice"+again+". What should happen?", todo.TodoMaxQuestion),
		Context:   block(cx.String(), todo.TodoMaxContext),
		Kind:      "decision",
		Options:   opts,
		Recommend: []int{failedTryAgain},
		Links:     []todo.TodoLink{{Label: "Open the plan", URL: "/#/plan/" + p.ID}},
		CreatedBy: todo.AutoCreator,
		Source:    SourceSliceFailed,
		AutoKey:   failedTwiceKey(p.ID, slice, c.Asked+1),
	}
	if worker.ID != "" {
		it.Links = append(it.Links, todo.TodoLink{Label: "The worker's last report", Handoff: worker.ID, Kind: "report"})
	}
	if owner, _ := s.planOwner(p); owner != nil {
		it.Waiting = &todo.TodoAgent{ID: owner.AgentID, Name: owner.Name, Instance: s.hostInstance(hostOfAgent(owner.AgentID))}
	}
	out, dup, err := s.todos.Add(it)
	if err != nil {
		// Not filed (the to-do rate limit, a full list): nothing is recorded,
		// so the next send-back tries again.
		log.Printf("plan %s: slice %s question not filed: %v", p.ID, slice, err)
		return "", false
	}
	if dup {
		return out.ID, true
	}
	_, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		cc := q.Counts[slice]
		cc.Question, cc.Asked = out.ID, cc.Asked+1
		q.Counts[slice] = cc
		return nil
	})
	return out.ID, false
}

func hostOfAgent(id string) string {
	h, _, _ := strings.Cut(id, "/")
	return h
}

// grantSliceAnswer applies the user's answer in the app to a "failed
// twice" question: "try once more" allows exactly one more send-back; "a
// stronger worker" starts the slice's count again for the new worker. Hold
// and drop change no count (drop is the option's drops= mark). An agent's
// recorded answer changes nothing.
func (s *Server) grantSliceAnswer(it todo.Todo) {
	if it.Source != SourceSliceFailed || it.Answer == nil || it.Answer.Via != "app" || s.ledger == nil {
		return
	}
	plan, slice := "", ""
	for _, p := range s.ledger.Plans() {
		for id, c := range p.Counts {
			if c.Question == it.ID {
				plan, slice = p.ID, id
			}
		}
	}
	if plan == "" {
		return
	}
	s.counts.sendMu.Lock()
	defer s.counts.sendMu.Unlock()
	_, _, _ = s.ledger.UpdatePlan(plan, func(p *ledger.Plan) error {
		switch {
		case chose(it, failedTryAgain):
			p.AllowOneMore(slice)
		case chose(it, failedFresh):
			p.StartFreshRound(slice)
		default:
			p.CloseQuestion(slice)
		}
		return nil
	})
}

func chose(it todo.Todo, n int) bool {
	for _, c := range it.Answer.Choice {
		if c == n {
			return true
		}
	}
	return false
}

// ---- the plan counts' step: nudge and reminder ----

// planCountsStep is one look at the fleet: the one nudge of each idle
// worker of a plan with a table, and the reminders of questions that
// waited a day.
func (s *Server) planCountsStep(ctx context.Context, agents []herdr.AgentInfo, now time.Time) {
	if s.ledger == nil {
		return
	}
	byID := map[string]herdr.AgentInfo{}
	for _, a := range agents {
		byID[a.ID] = a
	}
	for _, p := range s.ledger.Plans() {
		if ctx.Err() != nil {
			return
		}
		if !p.HasSlices() || p.Cancelled != "" || p.Outcome == ledger.PlanDone {
			continue
		}
		for _, m := range s.ledger.Members(p.ID) {
			s.planNudge(ctx, p, m, byID, now)
		}
		s.planRemind(ctx, p, now)
	}
}

// nudgeable: the member is a worker that has not reported (still running, or
// its turn ended without a report), and is not a loop (those have their own
// clock, loopnudge.go).
func nudgeable(e ledger.Entry) bool {
	if e.Loop != "" || e.Slice == "" {
		return false
	}
	switch e.Status {
	case ledger.Running:
		return true
	case ledger.Finished:
		return e.ReportSource != "explicit"
	}
	return false
}

// excused says why an idle worker is still not idle: it waits on someone
// else or on something running.
func (s *Server) excused(a herdr.AgentInfo) string {
	switch {
	case len(a.Background) > 0:
		return "a background task runs"
	case s.pq != nil && len(s.pq.list(a.ID, false)) > 0:
		return "a prompt waits for it in the queue"
	}
	if s.todos != nil {
		for _, t := range s.todos.List("") {
			if t.State == todo.TodoOpen && t.Waiting != nil && t.Waiting.ID == a.ID && t.CreatedBy != todo.AutoCreator {
				return "it waits for an answer to a question to the user"
			}
		}
	}
	return ""
}

func (s *Server) planNudge(ctx context.Context, p ledger.Plan, e ledger.Entry, byID map[string]herdr.AgentInfo, now time.Time) {
	c := &s.counts
	if !nudgeable(e) {
		c.notIdle(e.ID)
		return
	}
	a, ok := byID[e.AgentID]
	if !ok {
		c.notIdle(e.ID) // gone from the fleet: nothing to nudge
		return
	}
	rec, nudged := p.Nudges[e.ID]
	switch {
	case a.Status == herdr.StatusWorking:
		c.notIdle(e.ID)
		if nudged && !rec.Resumed {
			_, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
				if n, ok := q.Nudges[e.ID]; ok {
					n.Resumed = true
					q.Nudges[e.ID] = n
				}
				return nil
			})
		}
		return
	case !canTakePrompt(a) || s.excused(a) != "":
		c.notIdle(e.ID) // blocked (a dialog, a sign-in), unknown, or waiting on something
		return
	}
	since := c.idleSince(e.ID, now)
	if now.Sub(since) < planNudgeAfter {
		return
	}
	switch {
	case !nudged:
		s.sendPlanNudge(ctx, p, e, a, now)
	case rec.Told == nil && now.Sub(rec.At) >= planNudgeAfter && s.nudgeTyped(e.ID):
		// Still idle a full wait after the nudge (it worked again or not):
		// the owner decides. Not before the nudge was typed (not merely queued).
		s.tellOwnerIdleAgain(ctx, p, e, now, rec.Resumed, now.Sub(since))
	}
}

func planNudgeText(e ledger.Entry, plan string) string {
	return "Comebye (hub nudge): you are idle and have not reported on slice " + safeText(e.Slice) + " of plan " + safeText(plan) +
		". If you are done, file your report with `comebye report -`. If you are stuck, say so in your report. Otherwise carry on. This is the only nudge you get."
}

func (s *Server) sendPlanNudge(ctx context.Context, p ledger.Plan, e ledger.Entry, a herdr.AgentInfo, now time.Time) {
	key := "plannudge/" + e.ID
	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	out, _, err := s.deliverNotice(sctx, key, a, planNudgeText(e, p.ID), s.counts.notify, true)
	switch out {
	case outbox.Flying:
		return
	case outbox.Already, outbox.QueuedNow:
		// Sent already (the hub restarted before it recorded it): count it.
	default:
		if err != nil {
			if !s.heldFor(err, a.ID, senderLoop) {
				log.Printf("plan %s: nudge to %s: %v", p.ID, e.ID, err)
			}
			return
		}
	}
	_, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		if q.Nudges == nil {
			q.Nudges = map[string]ledger.NudgeRecord{}
		}
		if _, ok := q.Nudges[e.ID]; !ok {
			q.Nudges[e.ID] = ledger.NudgeRecord{At: now}
		}
		return nil
	})
	log.Printf("plan %s: nudged the worker of slice %s (%s), idle without a report", p.ID, e.Slice, e.ID)
}

// nudgeTyped: the nudge went into the worker's pane (its outbox record is sent).
func (s *Server) nudgeTyped(id string) bool {
	r, ok := s.outbox.Get("plannudge/" + id)
	return ok && r.State == outbox.Sent
}

func (s *Server) tellOwnerIdleAgain(ctx context.Context, p ledger.Plan, e ledger.Entry, now time.Time, resumed bool, idle time.Duration) {
	key := "plannudge-told/" + e.ID
	what := "was nudged once and has not answered: it is still idle without a report"
	if resumed {
		what = "was nudged once, worked again, and is idle again without a report"
	}
	text := "Comebye (hub notice): the worker of slice " + safeText(e.Slice) + " of plan " + safeText(p.ID) + " (handoff " + safeText(e.ID) +
		") " + what + " (idle " + idle.Round(time.Minute).String() + "). The hub nudges it no more. Look at it with `comebye read " + safeText(e.ID) +
		"`, then decide: tell it what to do with `comebye prompt`, or hand the slice to a fresh worker. If it failed, `comebye plan sendback " + safeText(p.ID) + " --slice " + safeText(e.Slice) + "` counts."
	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	to, err := s.noticeOwner(sctx, p, key, text)
	if err != nil || to == "" {
		if err != nil && !isInputBusy(err) {
			log.Printf("plan %s: telling the owner about %s: %v", p.ID, e.ID, err)
		}
		return
	}
	s.outbox.Settle(key, to, outbox.ProofAck)
	_, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		if n, ok := q.Nudges[e.ID]; ok && n.Told == nil {
			t := now
			n.Told = &t
			q.Nudges[e.ID] = n
		}
		return nil
	})
	log.Printf("plan %s: told %s that the worker of slice %s is idle again", p.ID, to, e.Slice)
}

// ---- the reminder ----

// planQuestions are the open questions that belong to the plan: filed by or
// waiting on its running shepherd, the hub's questions about its slices, its
// own decision sets, and those tied to one of its members. A coordinator that
// owns a plan while it is drafted or has no shepherd owns other work too, so
// what it filed is not the plan's for that.
func (s *Server) planQuestions(p ledger.Plan) []todo.Todo {
	if s.todos == nil {
		return nil
	}
	shepherd := ""
	if owner, shep := s.planOwner(p); shep && owner != nil {
		shepherd = owner.AgentID
	}
	members := map[string]bool{}
	for _, m := range s.ledger.Members(p.ID) {
		members[m.ID] = true
	}
	var out []todo.Todo
	for _, t := range s.todos.List("") {
		mine := shepherd != "" && (t.CreatedByID == shepherd || waitingID(t) == shepherd)
		mine = mine || t.Source == SourceSliceFailed && strings.HasPrefix(t.AutoKey, "slicefailed/"+p.ID+"/")
		mine = mine || slices.Contains(p.Sets, t.ID) || t.Set != nil && t.Set.Plan == p.ID
		mine = mine || t.Land != nil && t.Land.Plan == p.ID // the hub's landing question for one of its slices
		for _, l := range t.Links {
			mine = mine || l.Handoff != "" && members[l.Handoff]
		}
		if mine {
			out = append(out, t)
		}
	}
	return out
}

// remindedElsewhere: another plan raised the question already (it is raised once in all).
func (s *Server) remindedElsewhere(plan, id string) bool {
	for _, q := range s.ledger.Plans() {
		if _, ok := q.Reminded[id]; ok && q.ID != plan {
			return true
		}
	}
	return false
}

// planRemind raises, once, each open question of the plan that has waited
// a day since it was filed or last changed. A question the user put aside
// on purpose (dropped, or a guess they have not kept) is not open and is
// not raised, nor is an answered one (the steward's pass looks at those).
func (s *Server) planRemind(ctx context.Context, p ledger.Plan, now time.Time) {
	for _, t := range s.planQuestions(p) {
		if t.State != todo.TodoOpen || t.Suggested {
			continue
		}
		since := t.UpdatedAt
		if t.CreatedAt.After(since) {
			since = t.CreatedAt
		}
		if s.remindedElsewhere(p.ID, t.ID) {
			continue
		}
		if at, done := p.Reminded[t.ID]; done {
			s.remindOwner(ctx, p, t, at.Sub(since)) // the owner's part, until it is sent
			continue
		}
		if now.Sub(since) < planRemindAfter {
			continue
		}
		// Record first: the user is raised once, and a failed push is not retried.
		got, _, _ := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
			if _, done := q.Reminded[t.ID]; done {
				return errors.New("reminded")
			}
			if q.Reminded == nil {
				q.Reminded = map[string]time.Time{}
			}
			q.Reminded[t.ID] = now
			return nil
		})
		if !got.Reminded[t.ID].Equal(now) {
			continue
		}
		s.raiseQuestion(ctx, p, t, now.Sub(since))
		s.remindOwner(ctx, p, t, now.Sub(since))
	}
}

func (s *Server) raiseQuestion(ctx context.Context, p ledger.Plan, t todo.Todo, waited time.Duration) {
	q := plainText(t.Question, 100)
	if s.planPush != nil {
		s.planPush("todo/"+t.ID, "Still waiting for you: "+q, "This question of the plan \""+plainText(p.Title, 60)+"\" has waited "+waitedText(waited)+" for an answer.")
	}
	log.Printf("plan %s: raised question %s after %s", p.ID, t.ID, waited.Round(time.Minute))
}

// remindOwner tells the plan's owner, once (a send-once key), that the hub
// raised the question with the user. It is tried again on the next steps
// until the owner can take it.
func (s *Server) remindOwner(ctx context.Context, p ledger.Plan, t todo.Todo, waited time.Duration) {
	key := "remind/" + t.ID
	if r, ok := s.outbox.Get(key); ok && r.State == outbox.Sent {
		return
	}
	text := "Comebye (hub notice): the question " + safeText(t.ID) + " of plan " + safeText(p.ID) + " (\"" + plainText(t.Question, 100) + "\") has waited " + waitedText(waited) +
		" for the user's answer. The hub raised it with the user once; do not raise it again, and go on with whatever does not depend on it."
	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	if to, err := s.noticeOwner(sctx, p, key, text); err != nil && !isInputBusy(err) {
		log.Printf("plan %s: reminder of %s to the owner: %v", p.ID, t.ID, err)
	} else if to != "" {
		s.outbox.Settle(key, to, outbox.ProofAck)
	}
}

// noticeOwner types a notice into the plan's owner, send-once under key. It
// returns who got it; "" with no error means the owner cannot take it yet
// (busy, or not in the fleet).
func (s *Server) noticeOwner(ctx context.Context, p ledger.Plan, key, text string) (string, error) {
	owner, _ := s.planOwner(p)
	if owner == nil {
		return "", nil
	}
	for _, a := range s.countAgents() {
		if a.ID != owner.AgentID {
			continue
		}
		if !canTakePrompt(a) {
			return "", nil
		}
		out, rec, err := s.deliverNotice(ctx, key, a, text, s.counts.notify, true)
		switch out {
		case outbox.Flying:
			return "", nil
		case outbox.Already:
			return rec.To, nil
		}
		s.heldFor(err, a.ID, senderLoop)
		return a.ID, err
	}
	return "", nil
}

func waitedText(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	}
	return fmt.Sprintf("%d hours", int(d/time.Hour))
}
