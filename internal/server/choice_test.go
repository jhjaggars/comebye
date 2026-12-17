package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// answerBody posts a raw answer body as the user.
func (r *ansRig) answerBody(t *testing.T, id, body string) {
	t.Helper()
	if w := do(r.s, "POST", "/api/todos/"+id+"/answer", userHdr, body); w.Code != 200 {
		t.Fatalf("answer %s = %d %s", body, w.Code, w.Body)
	}
}

// The relay with and without the starts_work mark: a marked choice is
// judged by its mark, an unmarked one (or a typed answer) by its words.
func TestRelayChoiceMark(t *testing.T) {
	const small = `{"question":"Which first?","options":[{"label":"Start with the small one","starts_work":false},{"label":"Start with the big one","starts_work":true}]}`
	const plain = `{"question":"Which first?","options":[{"label":"Start with the small one"},{"label":"Start with the big one"}]}`
	const mixed = `{"question":"How?","options":[{"label":"Hold it","starts_work":false},{"label":"Merge later"}]}`
	cases := []struct {
		name, item, answer string
		relayed            bool
	}{
		{"marked not starting work is relayed", small, `{"choice":[1],"text":"ok 1"}`, true},
		{"the same choice unmarked is a gate (the word match)", plain, `{"choice":[1],"text":"ok 1"}`, false},
		{"marked starting work is a gate with no gate word", `{"question":"Next?","options":[{"label":"Wait a day"},{"label":"Do the rewrite","starts_work":true}]}`, `{"choice":[2],"text":"ok 2"}`, false},
		{"an unmarked choice with no gate word is relayed", `{"question":"Next?","options":[{"label":"Wait a day"},{"label":"Do the rewrite","starts_work":true}]}`, `{"choice":[1],"text":"ok 1"}`, true},
		{"an old client's text-only ok N uses the mark", small, `{"text":"ok 1"}`, true},
		{"a choice with no text uses the mark", small, `{"choice":[1]}`, true},
		{"a typed answer is word-matched", small, `{"text":"start now please"}`, false},
		{"a combination with a marked starter is a gate", small, `{"choice":[1,2],"text":"ok 1+2"}`, false},
		{"a combination with an unmarked gate word falls back to the words", mixed, `{"choice":[1,2],"text":"ok 1+2"}`, false},
		{"the marked half alone is relayed", mixed, `{"choice":[1],"text":"ok 1"}`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newAnsRig(t)
			it := r.add(t, c.item)
			r.answerBody(t, it.ID, c.answer)
			if c.relayed {
				until(t, "the relay", func() bool { return len(r.relays()) == 1 })
				until(t, "the item to close", func() bool { return r.state(it.ID).State == todo.TodoDone })
				pause()
				if n := r.told(); len(n) != 0 {
					t.Fatalf("the coordinator was told: %v", n)
				}
				return
			}
			until(t, "the coordinator notice", func() bool { return len(r.told()) == 1 })
			pause()
			if n := r.relays(); len(n) != 0 {
				t.Fatalf("the hub relayed a gate: %v", n)
			}
		})
	}
}

// The answer stores the choice with the text; an old client's "ok N"
// gets its choice from the text, and a choice that disagrees is refused.
func TestAnswerStoresChoice(t *testing.T) {
	r := newAnsRig(t)
	n := 0
	opts := func() string { // a new question each time: the same one is the same item
		n++
		return `{"question":"Which key? (` + strconv.Itoa(n) + `)","options":[{"label":"Mint a key"},{"label":"Reuse the old key"},{"label":"Ask security"}]}`
	}
	stored := func(body string) todo.TodoAnswer {
		t.Helper()
		it := r.add(t, opts())
		r.answerBody(t, it.ID, body)
		g := r.state(it.ID)
		if g.Answer == nil {
			t.Fatalf("%s: no answer", body)
		}
		return *g.Answer
	}
	if a := stored(`{"choice":[2],"text":"ok 2"}`); a.Text != "ok 2" || len(a.Choice) != 1 || a.Choice[0] != 2 {
		t.Fatalf("choice and text = %+v", a)
	}
	if a := stored(`{"choice":[3,1]}`); a.Text != "ok 1+3" || len(a.Choice) != 2 || a.Choice[0] != 1 || a.Choice[1] != 3 {
		t.Fatalf("choice alone = %+v", a)
	}
	if a := stored(`{"text":"ok 2"}`); len(a.Choice) != 1 || a.Choice[0] != 2 {
		t.Fatalf("text only = %+v", a)
	}
	if a := stored(`{"text":"neither, ask me tomorrow"}`); a.Choice != nil {
		t.Fatalf("typed = %+v", a)
	}
	for _, bad := range []string{`{"choice":[4],"text":"ok 4"}`, `{"choice":[0]}`, `{"choice":[2],"text":"ok 3"}`} {
		it := r.add(t, opts())
		if w := do(r.s, "POST", "/api/todos/"+it.ID+"/answer", userHdr, bad); w.Code != 400 || !strings.Contains(w.Body.String(), "bad_choice") {
			t.Fatalf("%s = %d %s", bad, w.Code, w.Body)
		}
		do(r.s, "POST", "/api/todos/"+it.ID+"/drop", userHdr, `{}`) // one open decision at a time
	}
	// An item with no options takes no choice.
	it := r.add(t, `{"question":"Branch?"}`)
	if w := do(r.s, "POST", "/api/todos/"+it.ID+"/answer", userHdr, `{"choice":[1]}`); w.Code != 400 {
		t.Fatalf("choice on a plain item = %d %s", w.Code, w.Body)
	}
	// The mark is checked when the item is added.
	if w := do(r.s, "POST", "/api/todos", agentHdr("w2:p1"), `{"question":"q","options":[{"label":"a","lands":["not an id!"]},{"label":"b"}]}`); w.Code != 400 {
		t.Fatalf("bad lands = %d %s", w.Code, w.Body)
	}
}

// landPlan makes a plan, its member on slice P1 and one on slice P2,
// submits its set (sets the land rule) and starts its shepherd.
func landPlan(t *testing.T, setJSON string, draft string) (s *Server, plan string, p1, p2 ledger.Entry, shep ledger.Entry) {
	t.Helper()
	s, _ = shepherdServer(t)
	coord := agentHdr("w1:p1")
	w := do(s, "POST", "/api/plans", coord, `{"title":"Plan focus"}`)
	var pr struct {
		Plan planView `json:"plan"`
	}
	json.Unmarshal(w.Body.Bytes(), &pr)
	plan = pr.Plan.ID
	if w := do(s, "POST", "/api/handoffs", coord, `{"host":"kube","repo":"/home/k/code/proj","branch":"plan/focus","kind":"claude","brief":"Plan it.","plan":"`+plan+`","role":"planner"}`); w.Code != 200 {
		t.Fatalf("planner = %d %s", w.Code, w.Body)
	}
	s.releasing.Wait()
	set := todoOf(t, do(s, "POST", "/api/todos", userHdr, strings.Replace(setJSON, `"set":{`, `"set":{"plan":"`+plan+`",`, 1)).Body.Bytes())
	hand := func(branch, slice string) ledger.Entry {
		w := do(s, "POST", "/api/handoffs", coord, `{"host":"kube","repo":"/home/k/code/proj","branch":"`+branch+`","kind":"claude","brief":"Do it.","plan":"`+plan+`","slice":"`+slice+`"}`)
		s.releasing.Wait()
		var r struct {
			Entry ledger.Entry `json:"entry"`
		}
		json.Unmarshal(w.Body.Bytes(), &r)
		if w.Code != 200 || r.Entry.Slice != slice {
			t.Fatalf("handoff %s = %d %s", slice, w.Code, w.Body)
		}
		return r.Entry
	}
	p1, p2 = hand("feat/a", "P1"), hand("feat/b", "P2")
	if w := do(s, "PUT", "/api/todos/"+set.ID+"/draft", userHdr, draft); w.Code != 200 {
		t.Fatalf("draft = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/todos/"+set.ID+"/submit", userHdr, ``); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	v := s.planViewOf(getPlan(t, s, plan))
	shep = waitEntry(t, s, v.Shepherd, func(e ledger.Entry) bool { return e.Status == ledger.Running })
	running := func(e ledger.Entry) bool { return e.Status == ledger.Running && e.AgentID != "" }
	p1, p2 = waitEntry(t, s, p1.ID, running), waitEntry(t, s, p2.ID, running)
	return
}

const landSetBody = `{"question":"How do we build it?","kind":"decision","set":{
 "decisions":[
  {"id":"D1","title":"Layout","options":[{"label":"One bucket"},{"label":"Bucket each"}],"recommend":1},
  {"id":"LAND","title":"Landing","options":[{"label":"Land each slice on green CI","lands":["P1"]},{"label":"Ask me before each landing"}],"recommend":1}]}}`

// A shepherd lands a slice the user's answer covers, and is refused one it
// does not; a plan approved before the rule keeps today's rule.
func TestShepherdLandsOnlyWhatTheAnswerCovers(t *testing.T) {
	s, plan, p1, p2, shep := landPlan(t, landSetBody, `{"choices":{"D1":{"option":1,"confirmed":true},"LAND":{"option":1,"confirmed":true}}}`)
	host, pane, _ := strings.Cut(shep.AgentID, "/")
	c := callerOf(asAgent(host, pane))
	if p := getPlan(t, s, plan); p.LandRule != ledger.LandRuleAnswers || len(p.LandPerms) != 1 || p.LandPerms[0].Slices[0] != "P1" {
		t.Fatalf("plan = %+v", p)
	}
	if ok, why := s.shepherdLands(c, p1); !ok {
		t.Fatalf("P1 is covered, refused: %s", why)
	}
	if ok, why := s.shepherdLands(c, p2); ok || !strings.Contains(why, "P2") {
		t.Fatalf("P2 is not covered: %v %q", ok, why)
	}
	// Over HTTP the refusal says why (the member has no report yet, so a
	// covered landing stops at not_ready, past the check).
	land := func(e ledger.Entry) (int, string) {
		w := do(s, "POST", "/api/landings", agentHdrOn(host, pane), `{"agent_id":"`+e.AgentID+`","note":"the user said ok"}`)
		return w.Code, w.Body.String()
	}
	if code, body := land(p2); code != 403 || !strings.Contains(body, "land_not_covered") {
		t.Fatalf("land P2 = %d %s", code, body)
	}
	if code, body := land(p1); code == 403 {
		t.Fatalf("land P1 = %d %s", code, body)
	}

	// The shepherd asks; the user's choice in the app covers P2 too.
	q := todoOf(t, do(s, "POST", "/api/todos", agentHdrOn(host, pane), `{"question":"Land slice P2?","options":[{"label":"Land it","lands":["P2"],"starts_work":false},{"label":"Hold it","starts_work":false}]}`).Body.Bytes())
	// An agent's recorded answer is not the user's: it grants nothing.
	relayed, err := s.todos.Answer(q.ID, todo.TodoAnswer{Text: "ok 1", Choice: []int{1}, By: "coordinator", Via: "relay"})
	if err != nil {
		t.Fatal(err)
	}
	s.grantLanding(relayed)
	if ok, _ := s.shepherdLands(c, p2); ok {
		t.Fatal("an agent's answer granted a landing")
	}
	q = todoOf(t, do(s, "POST", "/api/todos", agentHdrOn(host, pane), `{"question":"Land slice P2 now?","options":[{"label":"Land it","lands":["P2"],"starts_work":false},{"label":"Hold it","starts_work":false}]}`).Body.Bytes())
	if w := do(s, "POST", "/api/todos/"+q.ID+"/answer", userHdr, `{"choice":[1],"text":"ok 1"}`); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
	if ok, why := s.shepherdLands(c, p2); !ok {
		t.Fatalf("P2 after the user's ok: %s", why)
	}
	if p := getPlan(t, s, plan); len(p.LandPerms) != 2 || p.LandPerms[1].Todo != q.ID || p.LandPerms[1].Option != "Land it" {
		t.Fatalf("perms = %+v", p.LandPerms)
	}

	// A plan approved before this rule: the shepherd lands any member.
	s.ledger.UpdatePlan(plan, func(p *ledger.Plan) error { p.LandRule, p.LandPerms = "", nil; return nil })
	if ok, why := s.shepherdLands(c, p2); !ok {
		t.Fatalf("old plan refused: %s", why)
	}
	// Nobody else gains anything.
	if ok, _ := s.shepherdLands(callerOf(asAgent("desk", "w1:p1")), p1); ok {
		t.Fatal("the land grant is too wide")
	}
}

// The other landing answer grants nothing; "all" covers every slice.
func TestShepherdLandPermissionChoices(t *testing.T) {
	s, _, p1, _, shep := landPlan(t, landSetBody, `{"choices":{"D1":{"option":1,"confirmed":true},"LAND":{"option":2,"confirmed":true}}}`)
	host, pane, _ := strings.Cut(shep.AgentID, "/")
	if ok, _ := s.shepherdLands(callerOf(asAgent(host, pane)), p1); ok {
		t.Fatal("ask-me-first granted a landing")
	}
	all := strings.Replace(landSetBody, `"lands":["P1"]`, `"lands":["all"]`, 1)
	s, _, p1, p2, shep := landPlan(t, all, `{"choices":{"D1":{"option":1,"confirmed":true},"LAND":{"option":1,"confirmed":true}}}`)
	host, pane, _ = strings.Cut(shep.AgentID, "/")
	for _, e := range []ledger.Entry{p1, p2} {
		if ok, why := s.shepherdLands(callerOf(asAgent(host, pane)), e); !ok {
			t.Fatalf("all does not cover %s: %s", e.Slice, why)
		}
	}
}

// agentHdrOn is a request a peer forwarded for its agent host/pane.
func agentHdrOn(host, pane string) map[string]string {
	return map[string]string{"Tailscale-User-Login": "me@example.com", HeaderForwarded: "1", HeaderAgent: pane, HeaderAgentHost: host}
}
