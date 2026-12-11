package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// The plan gate over a plan's sets: an open set waits, a submitted one
// goes, a dropped one fails the plan, and a superseded one is not counted
// (#151 slice 2).
func TestPlanGateStates(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	set := func(state string, submitted bool) Todo {
		ts := &TodoSet{Plan: "p1"}
		if submitted {
			ts.SubmittedAt = &at
		}
		return Todo{ID: "t" + state, State: state, Set: ts}
	}
	for _, c := range []struct {
		name  string
		items []Todo
		want  string
	}{
		{"no set", nil, "go"},
		{"open", []Todo{set(TodoOpen, false)}, "wait"},
		{"submitted", []Todo{set(TodoAnswered, true)}, "go"},
		{"dropped", []Todo{set(TodoDropped, false)}, "fail"},
		{"superseded alone", []Todo{set(TodoSuperseded, false)}, "go"},
		{"superseded, new open", []Todo{set(TodoSuperseded, false), set(TodoOpen, false)}, "wait"},
		{"superseded, new submitted", []Todo{set(TodoSuperseded, false), set(TodoAnswered, true)}, "go"},
	} {
		ts := newTodoStore("")
		ts.data.Items = c.items
		if got, _ := ts.planGate("p1"); got != c.want {
			t.Errorf("%s: gate = %s, want %s", c.name, got, c.want)
		}
	}
}

// replaceBody is setBody revised: D1 unchanged, D3's labels changed, D6
// unchanged, and a new D7.
const replaceBody = `{"question":"How do we add the backend? (revised)","kind":"decision","replaces":"%s","set":{
 "decisions":[
  {"id":"D1","title":"Layout, reworded","options":[{"label":"One bucket","detail":"new detail"},{"label":"Bucket each"}],"recommend":2,"release_early":true},
  {"id":"D3","title":"Migration","one_way":true,"options":[{"label":"Dual-write"},{"label":"Big-bang"},{"label":"Shadow"}],"recommend":1},
  {"id":"D6","title":"Rollout","options":[{"label":"Per-tenant flag"},{"label":"All at once"}],"recommend":1},
  {"id":"D7","title":"Region","options":[{"label":"One"},{"label":"Two"}],"recommend":1}]}}`

func replaceAdd(t *testing.T, s *Server, hdr map[string]string, old, extra string) (int, Todo, string) {
	t.Helper()
	body := strings.Replace(replaceBody, "%s", old, 1)
	if extra != "" {
		body = strings.Replace(body, `"kind":"decision",`, `"kind":"decision",`+extra+`,`, 1)
	}
	w := do(s, "POST", "/api/todos", hdr, body)
	if w.Code != http.StatusCreated {
		return w.Code, Todo{}, w.Body.String()
	}
	return w.Code, todoOf(t, w.Body.Bytes()), w.Body.String()
}

// The carry-over rules: a choice carries when the decision's id and option
// labels are unchanged (detail, title and recommend may change), and is
// flagged; the old set closes as superseded with a link to the new one.
func TestSetReplacesCarriesChoices(t *testing.T) {
	s, _, _ := todoServer(t)
	old := setAdd(t, s, setBody)
	if c, _ := putDraft(s, old.ID, `{"choices":{"D1":{"option":2,"confirmed":true},"D3":{"option":1,"confirmed":true},"D6":{"text":"flag per region"}},"note":"n"}`); c != 200 {
		t.Fatalf("draft = %d", c)
	}
	code, nu, body := replaceAdd(t, s, agentHdr("w2:p1"), old.ID, "")
	if code != 201 {
		t.Fatalf("replace = %d %s", code, body)
	}
	ch := nu.Set.Draft.Choices
	if c := ch["D1"]; c.Option != 2 || !c.Confirmed || !c.Carried {
		t.Errorf("D1 (labels unchanged) = %+v", c)
	}
	if c := ch["D6"]; c.Text != "flag per region" || !c.Carried {
		t.Errorf("D6 (text answer) = %+v", c)
	}
	if _, ok := ch["D3"]; ok {
		t.Errorf("D3's labels changed, yet it carried: %+v", ch["D3"])
	}
	if _, ok := ch["D7"]; ok {
		t.Errorf("D7 is new, yet it has a choice")
	}
	// D1 is release_early and was confirmed (so told) in the old set: not told again.
	if !contains(nu.Set.Released, "D1") || len(nu.Set.EarlyPending) != 0 {
		t.Errorf("released = %v pending = %v", nu.Set.Released, nu.Set.EarlyPending)
	}
	if nu.Set.Replaces != old.ID || nu.State != TodoOpen {
		t.Errorf("new = %+v", nu)
	}
	o, _ := s.todos.get(old.ID)
	if o.State != TodoSuperseded || o.Set.SupersededBy != nu.ID || o.ClosedAt == nil || o.Notice != nil {
		t.Errorf("old = %+v set %+v", o, o.Set)
	}
	// Changing a carried choice clears its mark; saving it unchanged keeps it.
	if c, m := putDraft(s, nu.ID, `{"choices":{"D1":{"option":2,"confirmed":true,"carried":true},"D6":{"option":2,"confirmed":true,"carried":true}}}`); c != 200 {
		t.Fatalf("draft = %d %v", c, m)
	}
	g, _ := s.todos.get(nu.ID)
	if !g.Set.Draft.Choices["D1"].Carried || g.Set.Draft.Choices["D6"].Carried {
		t.Errorf("after edit: %+v", g.Set.Draft.Choices)
	}
	// The list knows the state.
	if w := do(s, "GET", "/api/todos?state=superseded", userHdr, ""); w.Code != 200 || !strings.Contains(w.Body.String(), old.ID) || strings.Contains(w.Body.String(), `"id":"`+nu.ID) {
		t.Errorf("list superseded = %d %s", w.Code, w.Body)
	}
}

// What --replaces refuses: an unknown item, one that is not a set, a set
// already submitted or closed, and another agent's set.
func TestSetReplacesRefuses(t *testing.T) {
	s, _, _ := todoServer(t)
	if c, _, b := replaceAdd(t, s, agentHdr("w2:p1"), "t0000000000", ""); c != 404 {
		t.Errorf("unknown = %d %s", c, b)
	}
	plain := do(s, "POST", "/api/todos", userHdr, `{"question":"plain?","kind":"followup"}`)
	if c, _, b := replaceAdd(t, s, agentHdr("w2:p1"), todoOf(t, plain.Body.Bytes()).ID, ""); c != 409 || !strings.Contains(b, "not_a_set") {
		t.Errorf("not a set = %d %s", c, b)
	}
	old := setAdd(t, s, setBody)
	if c, _, b := replaceAdd(t, s, agentHdr("w3:p1"), old.ID, ""); c != 403 {
		t.Errorf("other agent = %d %s", c, b)
	}
	putDraft(s, old.ID, `{"choices":{"D1":{"option":1,"confirmed":true},"D3":{"option":1,"confirmed":true},"D6":{"option":1,"confirmed":true}}}`)
	if w := do(s, "POST", "/api/todos/"+old.ID+"/submit", userHdr, ``); w.Code != 200 {
		t.Fatalf("submit = %d", w.Code)
	}
	if c, _, b := replaceAdd(t, s, agentHdr("w2:p1"), old.ID, ""); c != 409 || !strings.Contains(b, "set_closed") {
		t.Errorf("submitted = %d %s", c, b)
	}
	// replaces needs a set.
	if w := do(s, "POST", "/api/todos", userHdr, `{"question":"q?","kind":"followup","replaces":"`+old.ID+`"}`); w.Code != 400 {
		t.Errorf("replaces without a set = %d %s", w.Code, w.Body)
	}
	// A superseded set cannot be replaced twice.
	o2 := setAdd(t, s, strings.Replace(setBody, "backend?", "backend, again?", 1))
	if c, _, b := replaceAdd(t, s, agentHdr("w2:p1"), o2.ID, ""); c != 201 {
		t.Fatalf("replace = %d %s", c, b)
	}
	if c, _, b := replaceAdd(t, s, agentHdr("w2:p1"), o2.ID, ""); c != 409 {
		t.Errorf("twice = %d %s", c, b)
	}
}

// The waiting agent and the page carry over unless given again; the plan
// carries, and the plan's sets get the new id.
func TestSetReplacesCarriesWaitingPagePlan(t *testing.T) {
	s, _ := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Build it"}`)
	body := strings.Replace(setBody, `"set":{`, `"set":{"plan":"`+p.ID+`",`, 1)
	body = strings.Replace(body, `"kind":"decision",`, `"kind":"decision","waiting":"h1/w9:p1",`, 1)
	w := do(s, "POST", "/api/todos", userHdr, body)
	if w.Code != 201 {
		t.Fatalf("add = %d %s", w.Code, w.Body)
	}
	old := todoOf(t, w.Body.Bytes())
	code, nu, b := replaceAdd(t, s, userHdr, old.ID, "")
	if code != 201 {
		t.Fatalf("replace = %d %s", code, b)
	}
	if nu.Waiting == nil || nu.Waiting.ID != "h1/w9:p1" || nu.Set.Plan != p.ID {
		t.Errorf("new = waiting %+v plan %q", nu.Waiting, nu.Set.Plan)
	}
	if pl, _ := s.ledger.GetPlan(p.ID); !contains(pl.Sets, nu.ID) || !contains(pl.Sets, old.ID) {
		t.Errorf("plan sets = %v", pl.Sets)
	}
	// Given again: no-wait wins over the old waiting agent.
	code, nu2, b := replaceAdd(t, s, userHdr, nu.ID, `"no_wait":true`)
	if code != 201 || nu2.Waiting != nil {
		t.Fatalf("no_wait = %d %+v %s", code, nu2.Waiting, b)
	}
	// Another plan is refused.
	p2 := newPlanOn(t, s, `{"title":"Other"}`)
	b2 := strings.Replace(strings.Replace(replaceBody, "%s", nu2.ID, 1), `"set":{`, `"set":{"plan":"`+p2.ID+`",`, 1)
	if w := do(s, "POST", "/api/todos", userHdr, b2); w.Code != 409 || !strings.Contains(w.Body.String(), "plan_mismatch") {
		t.Errorf("other plan = %d %s", w.Code, w.Body)
	}
}

// Replacing a plan's set keeps its queued handoffs waiting (not failed), and
// Submit on the new set starts them.
func TestSetReplacesKeepsPlanWaiting(t *testing.T) {
	s, peer := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Build it"}`)
	body := strings.Replace(setBody, `"set":{`, `"set":{"plan":"`+p.ID+`",`, 1)
	old := todoOf(t, do(s, "POST", "/api/todos", userHdr, body).Body.Bytes())
	_, q := queue(t, s, p.ID, "feat/x", ``)
	code, nu, b := replaceAdd(t, s, userHdr, old.ID, "")
	if code != 201 {
		t.Fatalf("replace = %d %s", code, b)
	}
	s.observeLedger(nil)
	s.releasing.Wait()
	if g, _ := s.ledger.Get(q.ID); g.Status != ledger.Waiting || len(peer.saw("POST /api/worker")) != 0 {
		t.Fatalf("after replace: %+v", g)
	}
	if st, _ := s.todos.planGate(p.ID); st != "wait" {
		t.Fatalf("gate = %s", st)
	}
	if c, m := putDraft(s, nu.ID, `{"accept_suggestions":true,"choices":{"D3":{"option":1,"confirmed":true}}}`); c != 200 {
		t.Fatalf("draft = %d %v", c, m)
	}
	if w := do(s, "POST", "/api/todos/"+nu.ID+"/submit", userHdr, ``); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	waitFor(t, func() bool { g, _ := s.ledger.Get(q.ID); return g.Status == ledger.Running })
}
