package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// changeRig is scopeRig (A desk/w1:p1 main, B desk/w3:p1 coord-b; the home
// agent desk/w2:p1) with desk and its agents labelled personal, so only
// scope refuses, and work B owns: a running work handoff, a to-do waiting on
// B and a prompt B queued to the home agent (which works on work-proj).
type changeRig struct {
	*routeRig
	work, home ledger.Entry
	todo       string
	prompt     string
}

func newChangeRig(t *testing.T, scopeA, scopeB string) *changeRig {
	t.Helper()
	r := scopeRig(t, scopeA, scopeB)
	l := r.s.labels.get()
	l.Hosts = map[string]Side{"desk": SidePersonal}
	l.Models = map[string]Side{"claude@desk": SidePersonal, "pi@desk": SidePersonal}
	if _, err := r.s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	rg := &changeRig{routeRig: r}
	add := func(e ledger.Entry) ledger.Entry {
		got, err := r.s.ledger.Add(e)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	// The home agent (w2:p1) is B's worker on work-proj.
	rg.work = add(ledger.Entry{Host: "desk", RepoName: "work-proj", Branch: "feat/w", AgentID: "desk/w2:p1", PaneID: "w2:p1", Status: ledger.Running, ReplyTo: refB, LoopState: ledger.LoopState{Loop: "watch the PR"}})
	rg.home = add(ledger.Entry{Host: "desk", RepoName: "home-proj", Branch: "feat/h", AgentID: "desk/w8:p8", Status: ledger.Finished, ReplyTo: refB})
	it, _, err := r.s.todos.Add(todo.Todo{Question: "B's question?", Kind: "decision", CreatedBy: "coord-b", CreatedByID: refB.AgentID, Waiting: &todo.TodoAgent{ID: refB.AgentID, Name: refB.Name}})
	if err != nil {
		t.Fatal(err)
	}
	rg.todo = it.ID
	p, _, err := r.s.pq.add(QueuedPrompt{Agent: "desk/w2:p1", Name: "home", Text: "next step", From: "coord-b", FromID: refB.AgentID})
	if err != nil {
		t.Fatal(err)
	}
	rg.prompt = p.ID
	return rg
}

func handoverOf(t *testing.T, body []byte) handover {
	t.Helper()
	var v struct {
		Handover handover `json:"handover"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return v.Handover
}

func itemIDs(its []handoverItem) map[string]string {
	out := map[string]string{}
	for _, it := range its {
		out[it.ID] = it.Kind + "→" + it.ToID
	}
	return out
}

func (rg *changeRig) entry(id string) ledger.Entry {
	e, _ := rg.s.ledger.Get(id)
	return e
}

func (rg *changeRig) queued(id string) QueuedPrompt {
	for _, it := range rg.s.pq.list("", true) {
		if it.ID == id {
			return it
		}
	}
	return QueuedPrompt{}
}

// Removing a coordinator hands its work to one whose scope covers it.
func TestRemoveCoordinatorHandsOver(t *testing.T) {
	rg := newChangeRig(t, "all", "work")
	body := `{"agent_id":"` + refB.AgentID + `","role":"","dry_run":true}`
	w := do(rg.s, "POST", "/api/roles", userHdr, body)
	h := handoverOf(t, w.Body.Bytes())
	if w.Code != 200 || len(h.Moved) != 3 || len(h.Held) != 1 {
		t.Fatalf("dry run = %d %+v", w.Code, h)
	}
	if !rg.s.isCoordinatorID(refB.AgentID) || rg.entry(rg.work.ID).ReplyTo.AgentID != refB.AgentID {
		t.Fatal("the dry run changed something")
	}
	w = do(rg.s, "POST", "/api/roles", userHdr, `{"agent_id":"`+refB.AgentID+`","role":""}`)
	h = handoverOf(t, w.Body.Bytes())
	if w.Code != 200 || rg.s.isCoordinatorID(refB.AgentID) {
		t.Fatalf("remove = %d %s", w.Code, w.Body)
	}
	ids := itemIDs(h.Moved)
	if ids[rg.work.ID] != "handoff→"+refA.AgentID || ids[rg.home.ID] != "handoff→"+refA.AgentID || ids[rg.todo] != "todo→"+refA.AgentID {
		t.Fatalf("moved %v", ids)
	}
	if got := rg.entry(rg.work.ID); got.ReplyTo == nil || got.ReplyTo.AgentID != refA.AgentID || got.Loop == "" {
		t.Fatalf("work handoff = %+v", got.ReplyTo)
	}
	if it, _ := rg.s.todos.Get(rg.todo); it.Waiting.ID != refA.AgentID || !strings.Contains(it.Context, "Handed over from coord-b") {
		t.Fatalf("to-do = %+v %q", it.Waiting, it.Context)
	}
	// Its queued prompt is held, never sent as someone else's; the user gets
	// a to-do, and may release it.
	if q := rg.queued(rg.prompt); q.ScopeHeld == "" || q.State != QueuePending {
		t.Fatalf("prompt = %+v", q)
	}
	if h.Todo == "" {
		t.Fatal("no to-do for what is held")
	}
	rg.s.deliverQueue(rg.s.fleet.Agents())
	if len(rg.to("desk/w2:p1")) != 0 {
		t.Fatalf("held prompt sent: %v", rg.to("desk/w2:p1"))
	}
	if w := do(rg.s, "POST", "/api/queue/"+rg.prompt+"/release", agentHdr("w1:p1"), `{}`); w.Code == 200 {
		t.Fatalf("an agent released a held prompt: %s", w.Body)
	}
	if w := do(rg.s, "POST", "/api/queue/"+rg.prompt+"/release", userHdr, `{}`); w.Code != 200 {
		t.Fatalf("release = %d %s", w.Code, w.Body)
	}
	rg.s.deliverQueue(rg.s.fleet.Agents())
	waitFor(t, func() bool { return len(rg.to("desk/w2:p1")) == 1 })
	if _, ok := rg.s.roles.retiredOf(refB.AgentID, refB.Name); !ok {
		t.Fatal("not remembered")
	}
}

// With no coordinator in its scope, a removed coordinator's work is held: its
// workers keep its scope, and its to-dos are read and answered only by one
// whose scope contains it.
func TestRemoveCoordinatorHolds(t *testing.T) {
	rg := newChangeRig(t, "all", "work")
	// A covers only home-proj (set behind the main rule's back).
	if err := rg.s.roles.setScope(refA.AgentID, &Scope{Projects: []string{"home-proj"}}); err != nil {
		t.Fatal(err)
	}
	w := do(rg.s, "POST", "/api/roles", userHdr, `{"agent_id":"`+refB.AgentID+`","role":""}`)
	h := handoverOf(t, w.Body.Bytes())
	held := itemIDs(h.Held)
	if _, ok := held[rg.work.ID]; !ok || held[rg.todo] == "" || held[rg.prompt] == "" {
		t.Fatalf("held %v moved %v", held, itemIDs(h.Moved))
	}
	if itemIDs(h.Moved)[rg.home.ID] != "handoff→"+refA.AgentID {
		t.Fatalf("home handoff not moved: %v", itemIDs(h.Moved))
	}
	if it, ok := rg.s.todos.Get(h.Todo); !ok || !strings.Contains(it.Question, "coordinator coord-b was removed") {
		t.Fatalf("held to-do = %+v", it)
	}
	// The worker keeps B's scope (work) as its ceiling.
	wk := do(rg.s, "POST", "/api/handoffs", agentHdr("w2:p1"), `{"host":"desk","repo":"/x/home-proj","branch":"feat/sub","kind":"claude","brief":"Do it."}`)
	if !refusedFor(wk.Code, wk.Body.String(), "out_of_scope") || !strings.Contains(wk.Body.String(), "coord-b (removed)") {
		t.Fatalf("held worker crossed its removed coordinator's scope = %d %s", wk.Code, wk.Body)
	}
	// A (home-proj only) neither reads nor answers B's held to-do.
	if w := do(rg.s, "GET", "/api/todos/"+rg.todo, agentHdr("w1:p1"), ""); w.Code != http.StatusNotFound {
		t.Fatalf("A read the held to-do = %d %s", w.Code, w.Body)
	}
	if w := do(rg.s, "POST", "/api/todos/"+rg.todo+"/done", agentHdr("w1:p1"), `{}`); !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Fatalf("A answered the held to-do = %d %s", w.Code, w.Body)
	}
	// Given the scope, A picks it up.
	if err := rg.s.roles.setScope(refA.AgentID, ScopeAll()); err != nil {
		t.Fatal(err)
	}
	if w := do(rg.s, "GET", "/api/todos/"+rg.todo, agentHdr("w1:p1"), ""); w.Code != 200 {
		t.Fatalf("A with scope all = %d %s", w.Code, w.Body)
	}
	if w := do(rg.s, "POST", "/api/todos/"+rg.todo+"/done", agentHdr("w1:p1"), `{}`); w.Code != 200 {
		t.Fatalf("A with scope all, done = %d %s", w.Code, w.Body)
	}
	// Notices about the held handoff name the removed coordinator.
	if rt := rg.s.routeCoordinator(refB, "work-proj"); rt.Agent == nil || rt.Agent.ID != refA.AgentID || rt.Gone != "coord-b" {
		t.Fatalf("route = %+v", rt)
	}
}

// Narrowing a scope hands over what the new scope leaves out; it is refused
// while some of it would have no taker, unless the user says hold.
func TestNarrowScope(t *testing.T) {
	rg := newChangeRig(t, "all", "all")
	set := func(body string) *httptestRecorder { return rec5(do(rg.s, "POST", "/api/roles/scope", userHdr, body)) }
	r := set(`{"agent_id":"` + refB.AgentID + `","scope":"work","dry_run":true}`)
	h := handoverOf(t, r.body)
	if r.code != 200 || itemIDs(h.Moved)[rg.home.ID] != "handoff→"+refA.AgentID || len(itemIDs(h.Moved)) != 1 || len(h.Held) != 0 {
		t.Fatalf("dry run = %d %+v", r.code, h)
	}
	if sc, _ := rg.s.roleScope(refB.AgentID, ""); !sc.all() {
		t.Fatal("the dry run changed the scope")
	}
	r = set(`{"agent_id":"` + refB.AgentID + `","scope":"work"}`)
	if r.code != 200 || rg.entry(rg.home.ID).ReplyTo.AgentID != refA.AgentID || rg.entry(rg.work.ID).ReplyTo.AgentID != refB.AgentID {
		t.Fatalf("narrow = %d %s", r.code, r.body)
	}
	// B narrowed to home-proj, with A covering only home-proj too: the work
	// handoff and the prompt to the work agent have no taker.
	if err := rg.s.roles.setScope(refA.AgentID, &Scope{Projects: []string{"home-proj"}}); err != nil {
		t.Fatal(err)
	}
	r = set(`{"agent_id":"` + refB.AgentID + `","scope":"project:home-proj"}`)
	if r.code != http.StatusConflict || !strings.Contains(string(r.body), "scope_would_strand") {
		t.Fatalf("stranding narrow = %d %s", r.code, r.body)
	}
	if sc, _ := rg.s.roleScope(refB.AgentID, ""); sc.String() != "work" {
		t.Fatalf("refused narrow changed the scope to %s", sc)
	}
	r = set(`{"agent_id":"` + refB.AgentID + `","scope":"project:home-proj","hold":true}`)
	h = handoverOf(t, r.body)
	if r.code != 200 || len(h.Held) != 2 || h.Todo == "" || rg.queued(rg.prompt).ScopeHeld == "" {
		t.Fatalf("narrow --hold = %d %s", r.code, r.body)
	}
}

// A queued prompt is checked again when it would go: one to an agent that
// left its sender's scope since is held.
func TestQueueHeldAtDelivery(t *testing.T) {
	rg := newChangeRig(t, "all", "work")
	if err := rg.s.roles.setScope(refB.AgentID, &Scope{Projects: []string{"home-proj"}}); err != nil {
		t.Fatal(err)
	}
	rg.s.deliverQueue(rg.s.fleet.Agents())
	q := rg.queued(rg.prompt)
	if q.ScopeHeld == "" || len(rg.to("desk/w2:p1")) != 0 {
		t.Fatalf("prompt = %+v sent %v", q, rg.to("desk/w2:p1"))
	}
	found := false
	for _, it := range rg.s.todos.List("") {
		found = found || strings.Contains(it.Question, "Prompts queued by coord-b are held")
	}
	if !found {
		t.Fatal("no to-do")
	}
	// A queued handoff of a removed coordinator is not started.
	e, err := rg.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "work-proj", Branch: "feat/q", Status: ledger.Waiting, ReplyTo: refB, Brief: "Do it."})
	if err != nil {
		t.Fatal(err)
	}
	if err := rg.s.roles.retire(refB.AgentID, retiredCoord{Name: refB.Name, Scope: &Scope{Sides: []Side{SideWork}}}); err != nil {
		t.Fatal(err)
	}
	if err := rg.s.roles.set(refB.AgentID, Role{}); err != nil {
		t.Fatal(err)
	}
	if why := rg.s.queuedHandoffHold(e); !strings.Contains(why, "coord-b was removed") {
		t.Fatalf("queued handoff hold = %q", why)
	}
}

// The both-ways switch is the user's, off by default, and refused while a
// coordinator would keep a scope it does not allow.
func TestRuleSwitch(t *testing.T) {
	rg := newChangeRig(t, "all", "work")
	if l := rg.s.labels.get(); l.rule() != RuleOneWay {
		t.Fatalf("default rule %s", l.rule())
	}
	put := func(hdr map[string]string, body string) *httptestRecorder {
		return rec5(do(rg.s, "PUT", "/api/labels/rule", hdr, body))
	}
	if r := put(agentHdr("w1:p1"), `{"rule":"both"}`); r.code == 200 {
		t.Fatalf("an agent switched the rule: %s", r.body)
	}
	// A (main, all) and B (work, on a personal host) both conflict.
	r := put(userHdr, `{"rule":"both"}`)
	if r.code != http.StatusConflict || !strings.Contains(string(r.body), "rule_conflicts") || !strings.Contains(string(r.body), "coordinator (all)") {
		t.Fatalf("switch with all = %d %s", r.code, r.body)
	}
	// PUT /api/labels changing the rule is checked the same way.
	l := rg.s.labels.get()
	l.Rule = RuleBoth
	b, _ := json.Marshal(l)
	if w := do(rg.s, "PUT", "/api/labels", userHdr, string(b)); w.Code != http.StatusConflict {
		t.Fatalf("PUT labels with rule both = %d %s", w.Code, w.Body)
	}
	r = put(userHdr, `{"rule":"both","scopes":{"coordinator":"personal","coord-b":"personal"},"dry_run":true}`)
	if r.code != 200 || rg.s.labels.get().rule() != RuleOneWay {
		t.Fatalf("dry run = %d %s", r.code, r.body)
	}
	r = put(userHdr, `{"rule":"both","scopes":{"coordinator":"personal","coord-b":"personal"}}`)
	if r.code != 200 || rg.s.labels.get().rule() != RuleBoth {
		t.Fatalf("switch = %d %s", r.code, r.body)
	}
	if sc, _ := rg.s.roleScope(refA.AgentID, ""); sc.String() != "personal" || !rg.s.isMainID(refA.AgentID) {
		t.Fatalf("A's scope %s main %v", sc, rg.s.isMainID(refA.AgentID))
	}
	// Main covers one whole side now; scope all is refused for anyone.
	if w := do(rg.s, "POST", "/api/roles/scope", userHdr, `{"agent_id":"`+refB.AgentID+`","scope":"all","hold":true}`); w.Code == 200 {
		t.Fatalf("scope all under both = %d %s", w.Code, w.Body)
	}
	// Under both, a personal-side agent reads nothing about no project: a
	// to-do about no agent is the user's alone.
	it, _, err := rg.s.todos.Add(todo.Todo{Question: "about nothing?", Kind: "decision", CreatedBy: "me"})
	if err != nil {
		t.Fatal(err)
	}
	if w := do(rg.s, "GET", "/api/todos/"+it.ID, agentHdr("w2:p1"), ""); w.Code != http.StatusNotFound {
		t.Fatalf("personal agent read a to-do about no project under both = %d", w.Code)
	}
	// Back to one-way: main must be all again, in the same call.
	if r := put(userHdr, `{"rule":"one-way"}`); r.code != http.StatusConflict || !strings.Contains(string(r.body), "main coordinator") {
		t.Fatalf("back with main personal = %d %s", r.code, r.body)
	}
	if r := put(userHdr, `{"rule":"one-way","scopes":{"coordinator":"all"}}`); r.code != 200 || rg.s.labels.get().rule() != RuleOneWay {
		t.Fatalf("back = %d %s", r.code, r.body)
	}
	if sc, _ := rg.s.roleScope(refA.AgentID, ""); !sc.all() {
		t.Fatalf("main's scope %s", sc)
	}
}

func TestEffScopeAndContains(t *testing.T) {
	l := &Labels{Projects: map[string]Side{"h": SidePersonal, "w": SideWork}}
	all, work, pers := ScopeAll(), &Scope{Sides: []Side{SideWork}}, &Scope{Sides: []Side{SidePersonal}}
	if !effScope(l, nil, SidePersonal).all() || effScope(l, nil, SideWork).String() != "work" {
		t.Fatal("unscoped reach")
	}
	if !all.contains(l, work) || work.contains(l, all) || work.contains(l, pers) || !work.contains(l, &Scope{Projects: []string{"w"}}) {
		t.Fatal("contains")
	}
	if (&Scope{Projects: []string{"w"}}).contains(l, work) {
		t.Fatal("a project contains its side")
	}
	l.Rule = RuleBoth
	if got := effScope(l, all, SidePersonal); got.String() != "personal" {
		t.Fatalf("both ways cuts all to %s", got)
	}
	if effScope(l, nil, SidePersonal).all() {
		t.Fatal("both ways: personal reach all")
	}
	if !mainFits(l, pers) || mainFits(l, all) || mainFits(nil, pers) || !mainFits(nil, all) {
		t.Fatal("mainFits")
	}
}

type httptestRecorder struct {
	code int
	body []byte
}

func rec5(w interface {
	Result() *http.Response
}) *httptestRecorder {
	res := w.Result()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := res.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return &httptestRecorder{code: res.StatusCode, body: []byte(b.String())}
}

var _ = herdr.StatusIdle
