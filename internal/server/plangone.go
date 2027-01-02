package server

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/todo"
)

// A plan never stalls quietly (slice M9). For a plan with a slice table
// approved since (ledger.Plan.Lifecycle), the hub notices a shepherd or a
// slice's worker whose agent is gone.
//
// Gone is not "I cannot see it". An agent is gone only when its host is
// reachable, the host's agent list was read lately, and the agent has been
// missing from at least goneLooks different reads of it over goneAfter. Any
// doubt starts the count again: a host that is down or asleep (no list), a
// list that could not be read, a hub that just restarted (the count is in
// memory), an agent that is parked or being restarted, a resumed agent the
// ledger has not caught up with. A streamed agent is listed between turns,
// and a list whose other sources failed does not count.
//
// A dead shepherd hands the plan back to its coordinator, once (Plan.Gone),
// and files one to-do; only the user's own answer starts a new shepherd. A
// dead worker is told to the plan's owner, once (Plan.GoneTold). The hub
// also ends the shepherd's loop once it has reported and the plan is done.

const (
	// DefaultAgentGoneAfter is how long an agent must be missing to be gone.
	DefaultAgentGoneAfter = 5 * time.Minute
	// goneLooks is how many different reads of the list must miss it.
	goneLooks = 3
	// goneFresh is how old a host's agent list may be and still count (a host
	// reads its list every 30 s at least).
	goneFresh = 2 * time.Minute

	// SourceShepherdGone marks the to-do that offers a new shepherd.
	SourceShepherdGone = "hub-shepherd-gone"

	goneStartNew = 1 // the options of that to-do, in order
	goneLeave    = 2
)

// goneWatch counts the reads that missed each watched agent.
type goneWatch struct {
	mu    sync.Mutex
	after time.Duration // 0: nothing is ever gone
	m     map[string]*goneSeen

	// seams, replaced by tests
	listed func(host string) (time.Time, bool)
	notify func(ctx context.Context, a herdr.AgentInfo, text string) error
}

type goneSeen struct {
	since, list time.Time
	looks       int
}

func (g *goneWatch) reset(id string) {
	g.mu.Lock()
	delete(g.m, id)
	g.mu.Unlock()
}

// miss counts a read of the list, taken at list, that did not hold the agent,
// and says whether that makes it gone.
func (g *goneWatch) miss(id string, list, now time.Time, after time.Duration) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]*goneSeen{}
	}
	st := g.m[id]
	if st == nil {
		st = &goneSeen{since: now}
		g.m[id] = st
	}
	if list.After(st.list) {
		st.list = list
		st.looks++
	}
	return st.looks >= goneLooks && now.Sub(st.since) >= after
}

func (s *Server) listedAt(host string) (time.Time, bool) {
	if s.gone.listed != nil {
		return s.gone.listed(host)
	}
	return s.fleet.ListedAt(host)
}

// entryListed: the entry's agent is in the list. A pane id that now runs an
// agent the hub started for another handoff is not the entry's; a renamed
// agent still is.
func (s *Server) entryListed(e ledger.Entry, agents []herdr.AgentInfo) bool {
	for _, a := range agents {
		if a.ID != e.AgentID || e.HostInstance != "" && a.Instance != "" && a.Instance != e.HostInstance {
			continue
		}
		if e.AgentName == "" || a.Name == "" || a.Name == e.AgentName {
			return true
		}
		for _, o := range s.ledger.Entries() {
			if o.ID != e.ID && o.AgentID == a.ID && o.AgentName == a.Name && o.CreatedAt.After(e.CreatedAt) {
				return false
			}
		}
		return true
	}
	return false
}

// moveFollowed is how long an agent that moved may be at its new id before
// its handoff follows (agentmoved.go): longer, and it is not there.
const moveFollowed = 5 * time.Minute

// parkedIn: the park record says the entry's agent is parked, or that it has
// just gone between herdr and the stream, under a new id.
func parkedIn(recs []parkedRecord, e ledger.Entry) bool {
	pr, ok := parkLookup(recs, e.AgentID, e.AgentName)
	if !ok || pr.Rec.Parked() {
		return ok
	}
	now := time.Now()
	return len(movesIn([]parkedRecord{pr}, now)) == 1 && now.Sub(*pr.Rec.ResumedAt) < moveFollowed
}

// parkedOnPeer asks the entry's host for its park records, so a peer's park
// the hub has not fetched yet is not taken for a death. known false: the host
// could not say.
func (s *Server) parkedOnPeer(ctx context.Context, e ledger.Entry) (parked, known bool) {
	if e.Host == "" || e.Host == s.fleet.LocalName() {
		return false, true
	}
	var res struct {
		Parked []park.Record `json:"parked"`
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if lerr := s.callHost(cctx, e.Host, "parked", url.Values{"all": {"1"}}, nil, &res); lerr != nil {
		return false, lerr.code == "park_unavailable"
	}
	var recs []parkedRecord
	for _, r := range res.Parked {
		recs = append(recs, parkedRecord{Host: e.Host, Rec: r})
	}
	return parkedIn(recs, e), true
}

// agentGone says whether the entry's agent is gone (see the top of the file).
// It is asked once per pass: each call counts a look.
func (s *Server) agentGone(ctx context.Context, e ledger.Entry, agents []herdr.AgentInfo, now time.Time) bool {
	return s.gone.after > 0 && s.missingFor(ctx, e, agents, now, s.gone.after)
}

// missingFor is that check with the time the agent must be missing.
func (s *Server) missingFor(ctx context.Context, e ledger.Entry, agents []herdr.AgentInfo, now time.Time, after time.Duration) bool {
	g := &s.gone
	switch {
	case e.AgentID == "":
		return false
	case e.Status == ledger.Waiting, e.Status == ledger.Failed, e.Status == ledger.Archived:
		g.reset(e.ID)
		return false
	}
	if s.entryListed(e, agents) || parkedIn(s.parkSnapshot(), e) || s.restarting(e) {
		g.reset(e.ID)
		return false
	}
	list := now // Lost: the ledger already knows its machine is gone
	if e.Status != ledger.Lost {
		at, ok := s.listedAt(e.Host)
		if !ok || now.Sub(at) > goneFresh {
			g.reset(e.ID)
			return false
		}
		list = at
	}
	if !g.miss(e.ID, list, now, after) {
		return false
	}
	if e.Status != ledger.Lost {
		if parked, known := s.parkedOnPeer(ctx, e); parked || !known {
			g.reset(e.ID)
			return false
		}
	}
	return true
}

// restarting: the hub is restarting the agent of this host's pane right now.
func (s *Server) restarting(e ledger.Entry) bool {
	if e.Host != s.fleet.LocalName() {
		return false
	}
	s.restart.mu.Lock()
	defer s.restart.mu.Unlock()
	return s.restart.busy[e.PaneID]
}

// endedByReport: the worker said it was done with `comebye report`.
func endedByReport(e ledger.Entry) bool {
	return e.ReportSource == "explicit" && e.FinalReport != "" && e.Status != ledger.Running
}

// planGoneStep is one look at the plans the hub follows: what landed, whose
// agent is gone, and which shepherd's loop is over.
func (s *Server) planGoneStep(ctx context.Context, agents []herdr.AgentInfo, now time.Time) {
	if s.ledger == nil {
		return
	}
	s.finishGoneWaiting(ctx, agents, now)
	s.evalPlans() // a commit whose CI the hub cannot read counts after a while
	for _, p := range s.ledger.Plans() {
		if ctx.Err() != nil {
			return
		}
		if !p.Lifecycle {
			continue
		}
		if p.Cancelled != "" || p.Outcome == ledger.PlanDone {
			s.endShepherdLoop(p, now)
			s.dropGone(p, "the plan is over")
			continue
		}
		s.watchShepherd(ctx, p, agents, now)
		if p, ok := s.ledger.GetPlan(p.ID); ok {
			s.watchWorkers(ctx, p, agents, now)
		}
	}
}

// endShepherdLoop: the shepherd reported and its plan is done, so the hub
// clears its loop; the shepherd need not. The entry may be running again by
// this look (something was typed into it after the report), so what counts is
// the report on file, not the status.
func (s *Server) endShepherdLoop(p ledger.Plan, now time.Time) {
	if p.Outcome != ledger.PlanDone || p.Shepherd == "" {
		return
	}
	e, ok := s.ledger.Get(p.Shepherd)
	if !ok || e.Loop == "" || e.ReportSource != "explicit" || e.FinalReport == "" || !e.Active() {
		return
	}
	if err := s.ledger.EndLoop(e.ID, now); err != nil {
		log.Printf("plan %s: ending the shepherd's loop: %v", p.ID, err)
		return
	}
	log.Printf("plan %s: done and the shepherd %s reported: its loop is over", p.ID, e.ID)
}

// dropGone forgets a dead shepherd (the plan ended, or another shepherd runs)
// and closes the to-do that offered a new one.
func (s *Server) dropGone(p ledger.Plan, why string) {
	if p.Gone == nil {
		return
	}
	s.closeGoneTodo(p.Gone.Todo, why)
	if _, _, err := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { q.Gone = nil; return nil }); err != nil {
		log.Printf("plan %s: %v", p.ID, err)
	}
}

func (s *Server) closeGoneTodo(id, why string) {
	if id == "" || s.todos == nil {
		return
	}
	if it, ok := s.todos.Get(id); ok && it.Active() {
		if _, err := s.todos.Close(id, todo.TodoDropped, todo.AutoCreator, why); err != nil {
			log.Printf("to-do %s: %v", id, err)
		}
	}
}

// watchShepherd notices a dead shepherd and follows up on one.
func (s *Server) watchShepherd(ctx context.Context, p ledger.Plan, agents []herdr.AgentInfo, now time.Time) {
	if ph := s.planPhase(p); ph == phaseDrafting || ph == phaseDeciding {
		return
	}
	if p.Gone != nil {
		s.followGone(ctx, p, agents, now)
		return
	}
	if p.Shepherd == "" {
		return
	}
	e, ok := s.ledger.Get(p.Shepherd)
	if !ok || endedByReport(e) {
		return
	}
	// A removed shepherd that never reported is gone as much as a closed one.
	if !s.agentGone(ctx, e, agents, now) {
		return
	}
	s.shepherdMu.Lock()
	defer s.shepherdMu.Unlock()
	handed := false
	p, _, err := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		if q.Shepherd == e.ID && q.Gone == nil {
			q.Shepherd, handed = "", true
			q.Gone = &ledger.ShepherdGone{Entry: e.ID, Name: nameOr(e), At: now.UTC()}
		}
		return nil
	})
	if err != nil {
		log.Printf("plan %s: %v", p.ID, err)
		return
	}
	if handed {
		log.Printf("plan %s: the shepherd %s (%s) is gone: the plan is back with its coordinator", p.ID, e.ID, e.AgentID)
		s.gone.reset(e.ID)
	}
}

// followGone does what a dead shepherd still needs: it takes the plan back if
// it turns up, tells the coordinator, and offers the user a new one.
func (s *Server) followGone(ctx context.Context, p ledger.Plan, agents []herdr.AgentInfo, now time.Time) {
	g := p.Gone
	old, have := s.ledger.Get(g.Entry)
	if g.Replacing != "" {
		if n, ok := s.ledger.Get(g.Replacing); ok && p.Shepherd == n.ID && n.Status == ledger.Running && n.AgentID != "" {
			s.rebindShepherdTodos(old, n)
			s.dropGone(p, "a new shepherd runs")
		}
		return
	}
	if p.Shepherd != "" {
		s.dropGone(p, "a shepherd runs")
		return
	}
	if have && old.Status != ledger.Removed && old.Status != ledger.Lost && old.Status != ledger.Failed && s.entryListed(old, agents) {
		s.takeBack(ctx, p, old)
		return
	}
	if g.Told == nil {
		name := plainText(g.Name, 80)
		text := fmt.Sprintf("Comebye (hub notice): the shepherd of plan %q (%s), %s, is gone without a report. The plan is yours again: its members report to you, and you may hand off into it (`comebye plan show %s`). What it had handed off still runs. The user has a to-do offering a new shepherd: start none yourself.",
			plainText(p.Title, maxPlanTitle), safeText(p.ID), name, safeText(p.ID))
		if s.tellPlanOwner(ctx, p, fmt.Sprintf("plangone/%s/%s/%d", p.ID, g.Entry, g.At.Unix()), text) {
			_, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
				if q.Gone != nil && q.Gone.Told == nil {
					t := now.UTC()
					q.Gone.Told = &t
				}
				return nil
			})
		}
	}
	if g.Todo == "" {
		s.fileGoneTodo(p, old, have)
	}
}

// takeBack: the same shepherd turned up before a new one was started, so it
// owns the plan again and the to-do is closed.
func (s *Server) takeBack(ctx context.Context, p ledger.Plan, old ledger.Entry) {
	s.shepherdMu.Lock()
	restored := false
	var todoID string
	q, _, err := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		if q.Shepherd == "" && q.Gone != nil && q.Gone.Entry == old.ID && q.Gone.Replacing == "" {
			todoID, q.Shepherd, q.Gone, restored = q.Gone.Todo, old.ID, nil, true
		}
		return nil
	})
	s.shepherdMu.Unlock()
	if err != nil || !restored {
		return
	}
	s.gone.reset(old.ID)
	s.closeGoneTodo(todoID, "the shepherd is back")
	log.Printf("plan %s: the shepherd %s is back and owns the plan again", p.ID, old.ID)
	if p.Gone.Told != nil && q.ReplyTo != nil && q.ReplyTo.AgentID != "" {
		s.tellAgent(q.ReplyTo.AgentID, q.ReplyTo.Name, fmt.Sprintf("Comebye (hub notice): the shepherd of plan %q (%s), %s, is back and owns the plan again. Hand off nothing into it.",
			plainText(p.Title, maxPlanTitle), safeText(p.ID), plainText(p.Gone.Name, 80)))
	}
}

// fileGoneTodo offers the user a new shepherd, written to be read on a phone.
// A to-do that cannot be filed now (the list is full) is tried again.
func (s *Server) fileGoneTodo(p ledger.Plan, old ledger.Entry, have bool) {
	if s.todos == nil {
		return
	}
	members := s.ledger.Members(p.ID)
	landed, running, landing := 0, []string{}, []string{}
	for _, id := range p.Approved {
		switch p.SliceState(id, members) {
		case ledger.SliceLanded:
			landed++
		case ledger.SliceHandedOff:
			running = append(running, safeText(id))
		}
	}
	for _, m := range members {
		if m.Status == ledger.Landing {
			landing = append(landing, safeText(orDefault(m.Slice, m.Branch)))
		}
	}
	var cx strings.Builder
	fmt.Fprintf(&cx, "The shepherd, the agent seeing your plan \"%s\" through, is no longer running and did not report that it finished. The coordinator has been told and has the plan until you choose.\n\n", plainText(p.Title, maxPlanTitle))
	fmt.Fprintf(&cx, "- %d of %d slices have landed.\n", landed, len(p.Approved))
	if len(running) > 0 {
		fmt.Fprintf(&cx, "- Still being built: %s. Those workers keep running.\n", strings.Join(running, ", "))
	}
	if len(landing) > 0 {
		fmt.Fprintf(&cx, "- Landing now: %s.\n", strings.Join(landing, ", "))
	}
	if have && old.Host != "" {
		fmt.Fprintf(&cx, "- It ran on %s.\n", safeText(old.Host))
	}
	if p.Gone.Why != "" {
		fmt.Fprintf(&cx, "\nThe last try to start a new one failed: %s\n", plainText(p.Gone.Why, 200))
	}
	no := false
	opts := []todo.TodoOption{
		{Label: "Start a new shepherd", Detail: "A new one takes over, told where the plan stands."},
		{Label: "Leave it with the coordinator", Detail: "No new shepherd. The coordinator sees the plan through."},
	}
	for i := range opts {
		opts[i].StartsWork = &no // the hub itself acts on the user's answer
	}
	cx.WriteString("\nYour options:\n")
	for i, o := range opts {
		fmt.Fprintf(&cx, "%d. **%s** - %s\n", i+1, o.Label, o.Detail)
	}
	it := todo.Todo{
		Question:  oneLine("The shepherd of plan \""+plainText(p.Title, 80)+"\" is gone. Start a new one?", todo.TodoMaxQuestion),
		Context:   block(cx.String(), todo.TodoMaxContext),
		Kind:      "decision",
		Options:   opts,
		Recommend: []int{goneStartNew},
		Links:     []todo.TodoLink{{Label: "Open the plan", URL: "/#/plan/" + p.ID}},
		CreatedBy: todo.AutoCreator,
		Source:    SourceShepherdGone,
		AutoKey:   fmt.Sprintf("shepherdgone/%s/%s/%d/%d", p.ID, p.Gone.Entry, p.Gone.At.Unix(), p.Shepherds),
	}
	out, _, err := s.todos.Add(it)
	if err != nil {
		log.Printf("plan %s: the to-do offering a new shepherd was not filed: %v", p.ID, err)
		return
	}
	_, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		if q.Gone != nil {
			q.Gone.Todo = out.ID
		}
		return nil
	})
}

// grantShepherdAnswer acts on the user's own answer in the app to the to-do
// offering a new shepherd. An agent's recorded answer starts nothing.
func (s *Server) grantShepherdAnswer(it todo.Todo) {
	if it.Source != SourceShepherdGone || it.Answer == nil || it.Answer.Via != "app" || s.ledger == nil || s.todos == nil {
		return
	}
	start, leave := chose(it, goneStartNew), chose(it, goneLeave)
	if start == leave {
		return // words, or both: the coordinator relays it as any other answer
	}
	var plan ledger.Plan
	for _, p := range s.ledger.Plans() {
		if p.Gone != nil && p.Gone.Todo == it.ID {
			plan = p
		}
	}
	if plan.ID == "" {
		return
	}
	// The hub acts on it itself: nothing is relayed, and the item is closed.
	if _, err := s.todos.Close(it.ID, todo.TodoDone, it.Answer.By, ""); err != nil {
		log.Printf("to-do %s: %v", it.ID, err)
	}
	if leave {
		if plan.ReplyTo != nil && plan.ReplyTo.AgentID != "" {
			s.tellAgent(plan.ReplyTo.AgentID, plan.ReplyTo.Name, fmt.Sprintf("Comebye (hub notice): the user leaves plan %q (%s) with you: no new shepherd is started. See it through (`comebye plan show %s`).",
				plainText(plan.Title, maxPlanTitle), safeText(plan.ID), safeText(plan.ID)))
		}
		return
	}
	s.spawn(func() { s.replaceShepherd(plan.ID) })
}

// replaceShepherd queues a new shepherd for a plan whose last one died. It is
// one step under shepherdMu, so two answers start one. The new one gets a
// branch of its own (shepherd/<plan>-2, -3, …): the old one's branch and
// worktree stay as they are.
func (s *Server) replaceShepherd(planID string) {
	s.shepherdMu.Lock()
	defer s.shepherdMu.Unlock()
	p, ok := s.ledger.GetPlan(planID)
	if !ok || !p.Lifecycle || p.Cancelled != "" || p.Outcome == ledger.PlanDone || p.Shepherd != "" || p.Gone == nil || p.Gone.Replacing != "" {
		return
	}
	old, ok := s.ledger.Get(p.Gone.Entry)
	if !ok {
		s.goneFailed(planID, "the last shepherd is no longer in the ledger, so its host and repository are not known")
		return
	}
	n := max(p.Shepherds, 1) + 1
	accepted := ledger.AcceptedSet{}
	if p.Accepted != nil {
		accepted = *p.Accepted
	}
	brief := shepherdBrief(p, s.planPageLine(p), accepted.Result, accepted.Note, accepted.NotUser) + "\n" + s.planStands(p, old)
	from := p.By
	if from == "" {
		from = "the hub"
	}
	model, thinking := old.Model, old.Thinking
	if old.Kind == "claude" {
		// The user's setting decides when there is one. Unset, the new one
		// keeps the last one's model: a hub upgrade that changes the start
		// value moves no plan that already had a shepherd.
		if m, source := s.shepherdModel(); source == "setting" || model == "" {
			model = m
		}
		thinking = ""
	}
	b := handoffBody{
		Host: old.Host, Repo: old.Repo, Branch: fmt.Sprintf("%s-%d", shepherdBranch(p.ID), n), Base: old.Base, Kind: old.Kind,
		Model: model, Thinking: thinking,
		Name: fmt.Sprintf("shepherd-%s-%d", p.ID, n), Brief: brief,
		Loop:      shepherdLoop(p),
		LoopEvery: shepherdBackstopMinutes,
	}
	status, payload := s.queueHandoff(b, from, p.ReplyTo, nil)
	m, _ := payload.(map[string]any)
	e, ok := m["entry"].(ledger.Entry)
	if !ok || e.ID == "" || status != 200 {
		why, _ := m["message"].(string)
		log.Printf("plan %s: the new shepherd could not be queued (HTTP %d): %v", p.ID, status, payload)
		s.goneFailed(planID, orDefault(why, fmt.Sprintf("HTTP %d", status)))
		return
	}
	if _, _, err := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		q.Shepherd, q.Shepherds = e.ID, n
		if q.Gone != nil {
			q.Gone.Replacing = e.ID
		}
		return nil
	}); err != nil {
		log.Printf("plan %s: %v", p.ID, err)
	}
	// Should the old one turn up now, it is not the owner: no more passes for it.
	if old.Loop != "" && old.Active() {
		if _, err := s.ledger.SetLoop(old.ID, "", 0); err != nil {
			log.Printf("plan %s: clearing the old shepherd's loop: %v", p.ID, err)
		}
	}
	log.Printf("plan %s: a new shepherd is queued (%s) after %s", p.ID, e.ID, old.ID)
}

// goneFailed records why a new shepherd did not start, and clears the to-do
// so the next pass asks the user again.
func (s *Server) goneFailed(planID, why string) {
	_, _, _ = s.ledger.UpdatePlan(planID, func(q *ledger.Plan) error {
		if q.Gone != nil {
			q.Gone.Todo, q.Gone.Replacing, q.Gone.Why = "", "", why
		}
		return nil
	})
}

// rebindShepherdTodos moves the open items that waited on the dead shepherd
// to the new one, so the user's answer reaches somebody.
func (s *Server) rebindShepherdTodos(old, n ledger.Entry) {
	if s.todos == nil || old.AgentID == "" || n.AgentID == "" || old.AgentID == n.AgentID {
		return
	}
	for _, t := range s.todos.List("") {
		if t.State != todo.TodoOpen || t.Waiting == nil || t.Waiting.ID != old.AgentID {
			continue
		}
		if _, err := s.todos.Mutate(t.ID, func(it *todo.Todo) error {
			if it.Waiting != nil {
				w := *it.Waiting // copy on write: served copies share the pointer
				w.ID, w.Name, w.Instance = n.AgentID, n.AgentName, s.hostInstance(idHost(n.AgentID))
				it.Waiting = &w
			}
			return nil
		}); err != nil {
			log.Printf("to-do %s: %v", t.ID, err)
		}
	}
}

// watchWorkers tells the plan's owner, once, of a slice's worker that is gone
// without a report.
func (s *Server) watchWorkers(ctx context.Context, p ledger.Plan, agents []herdr.AgentInfo, now time.Time) {
	members := s.ledger.Members(p.ID)
	for _, m := range members {
		if !goneWatched(p, members, m) {
			continue
		}
		_, told := p.GoneTold[m.ID]
		// Finished without its own report: gone, its slice is not built (GoneAt).
		unmarked := m.Status == ledger.Finished && m.GoneAt == nil && !m.OwnReport()
		if told && !unmarked {
			continue
		}
		switch m.Status {
		case ledger.Running, ledger.Lost:
		case ledger.Finished:
			if m.ReportSource == "explicit" && !unmarked {
				continue
			}
		case ledger.Removed:
			if m.FinishedAt != nil {
				continue
			}
		default:
			continue
		}
		if !s.agentGone(ctx, m, agents, now) {
			continue
		}
		if unmarked {
			if err := s.ledger.MarkGone(m.ID, now); err != nil {
				log.Printf("ledger: %v", err)
			}
		}
		// An earlier round's report: not built, but no notice, as before.
		if told || m.Status == ledger.Finished && m.ReportSource == "explicit" {
			continue
		}
		text := "Comebye (hub notice): the worker of slice " + safeText(m.Slice) + " of plan " + safeText(p.ID) + " (handoff " + safeText(m.ID) + ") is gone without a report. " +
			"Look at what it left with `comebye read " + safeText(m.ID) + "`, then hand the slice to a fresh worker (`comebye handoff --plan " + safeText(p.ID) + " --slice " + safeText(m.Slice) + "`) or ask the user. This notice is sent once."
		if !s.tellPlanOwner(ctx, p, "plandeadworker/"+m.ID, text) {
			continue
		}
		log.Printf("plan %s: told the owner that the worker of slice %s (%s) is gone", p.ID, m.Slice, m.ID)
		p, _, _ = s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
			if q.GoneTold == nil {
				q.GoneTold = map[string]time.Time{}
			}
			q.GoneTold[m.ID] = now.UTC()
			return nil
		})
	}
}

// goneWatched: m is a slice's worker whose death the plan's owner is told of.
// One removed with its work on the base left nothing to hand to another.
func goneWatched(p ledger.Plan, members []ledger.Entry, m ledger.Entry) bool {
	if m.Status == ledger.Removed && ledger.InBase(m) {
		return false
	}
	return m.Slice != "" && m.Lands == "" && p.SliceApproved(m.Slice) &&
		p.SliceState(m.Slice, members) != ledger.SliceLanded && !replacedWorker(members, m)
}

// finishGoneWaiting finishes the workers that stopped without a report and
// whose agent went during their quiet time (ledger/stopped.go), by the same
// rule for gone as a plan's: an unreachable host, a stale list or a hub that
// just restarted finishes nobody. With -agent-gone-after negative the default
// time is used here, so that a closed worker is still not waited for forever.
func (s *Server) finishGoneWaiting(ctx context.Context, agents []herdr.AgentInfo, now time.Time) {
	after := s.gone.after
	if after <= 0 {
		after = DefaultAgentGoneAfter
	}
	for _, e := range s.ledger.WaitedFor() {
		if !s.missingFor(ctx, e, agents, now, after) {
			continue
		}
		if _, err := s.ledger.FinishGone(e.ID, *e.IdleAt, now, !s.planTellsOfLoss(e)); err != nil {
			log.Printf("ledger: %v", err)
		}
	}
}

// planTellsOfLoss: the plan's owner was told that e's worker is gone, or is
// about to be (watchWorkers, which tries until the owner can take it), so a
// "stopped without a report" notice would be the second message.
func (s *Server) planTellsOfLoss(e ledger.Entry) bool {
	p, ok := s.ledger.GetPlan(e.PlanID)
	if !ok {
		return false
	}
	if _, told := p.GoneTold[e.ID]; told {
		return true
	}
	return s.gone.after > 0 && p.Lifecycle && p.Cancelled == "" && p.Outcome != ledger.PlanDone &&
		goneWatched(p, s.ledger.Members(p.ID), e)
}

// replacedWorker: the slice was handed off again since m.
func replacedWorker(members []ledger.Entry, m ledger.Entry) bool {
	for _, o := range members {
		if o.ID != m.ID && o.Slice == m.Slice && o.CreatedAt.After(m.CreatedAt) && o.Status != ledger.Failed && o.Status != ledger.Waiting {
			return true
		}
	}
	return false
}

// tellPlanOwner types a notice into the plan's owner (else the coordinator
// that takes its notices), send-once under key. false: nobody could take it
// yet, so it is tried again. A plan with no owning agent has nobody to tell.
func (s *Server) tellPlanOwner(ctx context.Context, p ledger.Plan, key, text string) bool {
	owner, _ := s.planOwner(p)
	if owner == nil {
		return true
	}
	var target *herdr.AgentInfo
	found := false
	for _, a := range s.countAgents() {
		if a.ID == owner.AgentID {
			found = true
			if canTakePrompt(a) {
				target = &a
			}
			break
		}
	}
	gone := ""
	if !found {
		rt := s.routeCoordinator(owner, s.planProject(p))
		target, gone = rt.Agent, rt.Gone
	}
	if target == nil {
		return false
	}
	sctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	out, _, err := s.deliverNotice(sctx, key, *target, text+goneNote(gone), s.gone.notify, true)
	switch {
	case out == outbox.Flying:
		return false
	case out == outbox.Already, out == outbox.QueuedNow:
		return true
	case err != nil:
		if !s.heldFor(err, target.ID, senderLoop) {
			log.Printf("plan %s: telling %s: %v", p.ID, target.ID, err)
		}
		return false
	}
	s.outbox.Settle(key, target.ID, outbox.ProofAck)
	return true
}
