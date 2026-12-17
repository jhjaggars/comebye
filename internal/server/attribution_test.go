package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The rule under test: an answer is passed on as the user's only when the
// user gave it. A verdict, a choice, a note or a submit an agent recorded (a
// coordinator included) is labelled as that agent's, by name, wherever the
// hub passes it on. In todoServer, desk/w1:p1 ("coordinator") is a recorded
// coordinator and desk/w2:p1 ("home") a worker.

func TestAVerdictACoordinatorRecordsReachesThePublisherAsTheCoordinators(t *testing.T) {
	s, p, sent, mu := reviewServer(t, "desk/w2:p1")
	it := addReview(t, s, p, "")
	w := do(s, "POST", "/api/todos/"+it.ID+"/verdict", agentHdr("w1:p1"), `{"verdict":"changes","note":"ship the other layout","kind":"fix"}`)
	got := todoOf(t, w.Body.Bytes())
	if w.Code != 200 || got.Review == nil || !got.Review.Verdict.Agent {
		t.Fatalf("verdict = %d %s", w.Code, w.Body)
	}
	fix, _ := s.todos.Get(got.Review.FixID)
	if strings.Contains(fix.Context, "The note is the user's own words") || !strings.Contains(fix.Context, "an agent, not the user") {
		t.Fatalf("the Fix calls the note the user's:\n%s", fix.Context)
	}
	s.deliverReviewRoutes(s.fleet.Agents())
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(*sent) == 1 })
	mu.Lock()
	defer mu.Unlock()
	m := (*sent)[0]
	if !strings.HasPrefix(m, "desk/w2:p1: ") || strings.Contains(m, "the user reviewed") || strings.Contains(m, "Their note") ||
		!strings.Contains(m, "coordinator (desk/w1:p1), an agent, not the user, recorded a verdict") || !strings.Contains(m, "not the user's own verdict") ||
		!strings.Contains(m, "ship the other layout") {
		t.Fatalf("notice = %s", m)
	}
}

func TestAVerdictTheUserGivesIsStillTheUsers(t *testing.T) {
	s, p, sent, mu := reviewServer(t, "desk/w2:p1")
	it := addReview(t, s, p, "")
	w := do(s, "POST", "/api/todos/"+it.ID+"/verdict", userHdr, `{"verdict":"changes","note":"cut off"}`)
	if got := todoOf(t, w.Body.Bytes()); w.Code != 200 || got.Review.Verdict.Agent {
		t.Fatalf("verdict = %d %s", w.Code, w.Body)
	}
	s.deliverReviewRoutes(s.fleet.Agents())
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(*sent) == 1 })
	mu.Lock()
	defer mu.Unlock()
	if m := (*sent)[0]; !strings.Contains(m, "the user reviewed") || !strings.Contains(m, "Their note: cut off") || strings.Contains(m, "an agent, not the user") {
		t.Fatalf("notice = %s", m)
	}
}

func TestEarlyChoicesACoordinatorMakesAreNotRelayedAsTheUsers(t *testing.T) {
	r := newAnsRig(t)
	it := setAdd(t, r.s, setBody)
	// A request cannot say a choice is the user's: the hub decides.
	if w := do(r.s, "PUT", "/api/todos/"+it.ID+"/draft", agentHdr("w1:p1"), `{"choices":{"D1":{"option":1,"confirmed":true,"agent":false}}}`); w.Code != 200 {
		t.Fatalf("draft = %d %s", w.Code, w.Body)
	}
	if g := r.state(it.ID); !g.Set.Draft.Choices["D1"].Agent {
		t.Fatalf("choice = %+v", g.Set.Draft.Choices["D1"])
	}
	r.s.deliverTodoNotices(r.s.fleet.Agents())
	until(t, "the coordinator's notice", func() bool { return len(r.told()) == 1 })
	if n := r.told()[0]; strings.Contains(n, "the user settled") || !strings.Contains(n, "an agent, not the user") {
		t.Fatalf("notice = %s", n)
	}
	pause()
	if rl := r.relays(); len(rl) != 0 {
		t.Fatalf("relayed as the user's: %v", rl)
	}
	// The user saving the draft unchanged does not make the choice theirs.
	putDraft(r.s, it.ID, `{"choices":{"D1":{"option":1,"confirmed":true}}}`)
	if g := r.state(it.ID); !g.Set.Draft.Choices["D1"].Agent {
		t.Fatalf("an unchanged choice became the user's: %+v", g.Set.Draft.Choices["D1"])
	}
	// The user submits: the answer marks the coordinator's choice, and the
	// hub leaves it to the coordinator to pass on.
	putDraft(r.s, it.ID, `{"choices":{"D1":{"option":1,"confirmed":true},"D3":{"option":1,"confirmed":true},"D6":{"option":1,"confirmed":true}}}`)
	if w := do(r.s, "POST", "/api/todos/"+it.ID+"/submit", userHdr, ``); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	g := r.state(it.ID)
	if !g.Set.Result.Decisions["D1"].Agent || g.Set.Result.Decisions["D3"].Agent || !strings.Contains(g.Answer.Text, "One bucket (suggested)"+todo.ByAgentMark) ||
		strings.Contains(g.Answer.Text, "Dual-write (suggested)"+todo.ByAgentMark) {
		t.Fatalf("result = %+v\n%s", g.Set.Result, g.Answer.Text)
	}
	if why := r.s.relayGate(g); why == "" {
		t.Fatal("the hub would relay an agent's choice as the user's")
	}
}

func TestANoteACoordinatorWritesOnASetIsLabelledAsTheirs(t *testing.T) {
	r := newAnsRig(t)
	it := setAdd(t, r.s, setBody)
	coord := agentHdr("w1:p1")
	do(r.s, "PUT", "/api/todos/"+it.ID+"/draft", coord, `{"choices":{"D1":{"option":1,"confirmed":true},"D3":{"option":1,"confirmed":true},"D6":{"option":1,"confirmed":true}},"note":"go big"}`)
	if w := do(r.s, "POST", "/api/todos/"+it.ID+"/submit", coord, `{"note":"and fast"}`); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	g := r.state(it.ID)
	if strings.Contains(g.Answer.Text, "the user's") || strings.Contains(g.Answer.Text, "The user's") ||
		!strings.Contains(g.Answer.Text, "A note on the set (written by coordinator (desk/w1:p1), an agent, not the user)") ||
		!strings.Contains(g.Answer.Text, "Notes given with the submit (written by coordinator (desk/w1:p1), an agent, not the user)") {
		t.Fatalf("answer:\n%s", g.Answer.Text)
	}
}

// A plan's set a coordinator submits starts the shepherd with a brief that
// says the answers are not the user's own.
func TestAPlanSetACoordinatorSubmitsIsNotTheUsersInTheShepherdsBrief(t *testing.T) {
	s, _ := shepherdServer(t)
	recordCoordinator(t, s, "desk/w1:p1", "coordinator")
	coord := agentHdr("w1:p1")
	w := do(s, "POST", "/api/plans", coord, `{"title":"Plan focus"}`)
	var pr struct {
		Plan planView `json:"plan"`
	}
	json.Unmarshal(w.Body.Bytes(), &pr)
	p := pr.Plan
	hw := do(s, "POST", "/api/handoffs", coord, `{"host":"kube","repo":"/home/k/code/proj","branch":"plan/focus","kind":"claude","brief":"Do it.","plan":"`+p.ID+`","role":"planner"}`)
	s.releasing.Wait()
	if hw.Code != 200 {
		t.Fatalf("planner = %d %s", hw.Code, hw.Body)
	}
	set := todoOf(t, do(s, "POST", "/api/todos", userHdr, strings.Replace(setBody, `"set":{`, `"set":{"plan":"`+p.ID+`",`, 1)).Body.Bytes())
	do(s, "POST", "/api/handoffs", coord, `{"host":"kube","repo":"/home/k/code/proj","branch":"feat/a","kind":"claude","brief":"Do it.","plan":"`+p.ID+`"}`)
	s.releasing.Wait()
	if w := do(s, "PUT", "/api/todos/"+set.ID+"/draft", coord, `{"choices":{"D1":{"option":1,"confirmed":true},"D3":{"option":1,"confirmed":true},"D6":{"option":1,"confirmed":true}}}`); w.Code != 200 {
		t.Fatalf("draft = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/todos/"+set.ID+"/submit", coord, ``); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	v := s.planViewOf(getPlan(t, s, p.ID))
	if v.Shepherd == "" {
		t.Fatalf("no shepherd: %+v", v)
	}
	shep := waitEntry(t, s, v.Shepherd, func(e ledger.Entry) bool { return e.Brief != "" })
	if strings.Contains(shep.Brief, "The answers are the user's.") || strings.Contains(shep.Brief, "## The user's note") ||
		strings.Contains(shep.Brief, "The user has accepted") || !strings.Contains(shep.Brief, "submitted by desk/w1:p1, an agent, not the user") {
		t.Fatalf("shepherd brief:\n%s", shep.Brief)
	}
}

func TestShepherdBriefSaysWhoElseAnswered(t *testing.T) {
	p := ledger.Plan{ID: "h0123456789a", Title: "t"}
	if b := shepherdBrief(p, "", "x", "n", ""); !strings.Contains(b, "The answers are the user's.") || !strings.Contains(b, "## The user's note") || !strings.Contains(b, "The user has accepted") {
		t.Fatalf("the user's brief:\n%s", b)
	}
	b := shepherdBrief(p, "", "x", "n", "the set was submitted by "+agentGiver("c (desk/w1:p1)"))
	if strings.Contains(b, "The answers are the user's.") || strings.Contains(b, "## The user's note") || strings.Contains(b, "The user has accepted") || !strings.Contains(b, "an agent, not the user") {
		t.Fatalf("an agent's brief:\n%s", b)
	}
}
