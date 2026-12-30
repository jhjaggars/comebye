package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/pages"
)

func getPlanView(t *testing.T, s *Server, id string) planView {
	t.Helper()
	w := do(s, "GET", "/api/plans/"+id, nil, "")
	if w.Code != 200 {
		t.Fatalf("get plan = %d %s", w.Code, w.Body)
	}
	var r struct {
		Plan planView `json:"plan"`
	}
	json.Unmarshal(w.Body.Bytes(), &r)
	return r.Plan
}

func submitSet(t *testing.T, s *Server, id string) {
	t.Helper()
	if w := do(s, "PUT", "/api/todos/"+id+"/draft", userHdr, `{"choices":{"D1":{"option":1,"confirmed":true},"D3":{"option":1,"confirmed":true},"D6":{"option":1,"confirmed":true}}}`); w.Code != 200 {
		t.Fatalf("draft = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/todos/"+id+"/submit", userHdr, ``); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
}

// A plan made without a size is drafted by a planner, gets its Page and
// its decision set, and takes its size from the handoffs queued on it when
// the set is submitted (#151).
func TestPlanLinksPlannerPageSetsAndPhase(t *testing.T) {
	s, _ := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Plan focus"}`)
	if p.Size != 0 || p.Phase != phaseDrafting || p.Sets == nil || len(p.Sets) != 0 {
		t.Fatalf("new plan = %+v", p)
	}

	// The planner role: needs a plan, never waits, and is not a member.
	hand := func(extra string) (int, string) {
		w := do(s, "POST", "/api/handoffs", nil, `{"host":"kube","repo":"/home/k/code/proj","branch":"plan/focus","kind":"claude","brief":"Write the plan.","from":"coordinator"`+extra+`}`)
		s.releasing.Wait()
		return w.Code, w.Body.String()
	}
	for _, bad := range []string{`,"role":"planner"`, `,"role":"boss","plan":"` + p.ID + `"`, `,"role":"planner","plan":"` + p.ID + `","after":["x"]`} {
		if code, body := hand(bad); code != 400 || !strings.Contains(body, "bad_role") {
			t.Fatalf("%s = %d %s", bad, code, body)
		}
	}
	if code, body := hand(`,"role":"planner","plan":"pnope"`); code != 404 {
		t.Fatalf("unknown plan = %d %s", code, body)
	}
	code, body := hand(`,"role":"planner","plan":"` + p.ID + `"`)
	if code != 200 {
		t.Fatalf("planner = %d %s", code, body)
	}
	var hr struct {
		Entry ledger.Entry `json:"entry"`
	}
	json.Unmarshal([]byte(body), &hr)
	if hr.Entry.ID == "" || hr.Entry.PlanID != "" || hr.Entry.Status != ledger.Running {
		t.Fatalf("planner entry = %+v", hr.Entry)
	}
	v := getPlanView(t, s, p.ID)
	if v.Planner != hr.Entry.ID || len(v.Members) != 0 || v.Phase != phaseDrafting {
		t.Fatalf("after planner = %+v", v)
	}

	// The planner's first Page (by its handoff) is the plan's Page; a later
	// one of its own does not replace it, an explicit --plan does.
	pub := func(m map[string]any) string {
		w := do(s, "POST", "/api/pages", nil, pubJSON(m))
		if w.Code != 201 && w.Code != 200 {
			t.Fatalf("publish = %d %s", w.Code, w.Body)
		}
		var r struct {
			Page pages.Page `json:"page"`
		}
		json.Unmarshal(w.Body.Bytes(), &r)
		return r.Page.ID
	}
	first := pub(map[string]any{"body": "<h1>Plan</h1>", "handoff": hr.Entry.ID})
	if v := getPlanView(t, s, p.ID); v.Page != first {
		t.Fatalf("page = %q, want %q", v.Page, first)
	}
	pub(map[string]any{"body": "<h1>Notes</h1>", "handoff": hr.Entry.ID})
	if v := getPlanView(t, s, p.ID); v.Page != first {
		t.Fatalf("a second Page replaced the plan's: %q", v.Page)
	}
	if w := do(s, "POST", "/api/pages", nil, pubJSON(map[string]any{"body": "x", "plan": "pnope"})); w.Code != 404 {
		t.Fatalf("unknown plan = %d %s", w.Code, w.Body)
	}
	named := pub(map[string]any{"body": "<h1>Plan v2</h1>", "plan": p.ID})
	if v := getPlanView(t, s, p.ID); v.Page != named {
		t.Fatalf("--plan page = %q, want %q", v.Page, named)
	}

	// A set naming the plan joins its sets: the plan is deciding, and the
	// planner (not a member) still is not held.
	set := todoOf(t, do(s, "POST", "/api/todos", userHdr, strings.Replace(setBody, `"set":{`, `"set":{"plan":"`+p.ID+`",`, 1)).Body.Bytes())
	if v := getPlanView(t, s, p.ID); len(v.Sets) != 1 || v.Sets[0] != set.ID || v.Phase != phaseDeciding {
		t.Fatalf("after set = %+v", v)
	}
	// Members queue while it is decided; with no size the plan is never full.
	for _, b := range []string{"feat/a", "feat/b", "feat/c"} {
		if code, q := queue(t, s, p.ID, b, ``); code != 200 || q.Status != ledger.Waiting {
			t.Fatalf("queue %s = %d %+v", b, code, q)
		}
	}
	// Submitting it: building, and the size is the queued handoffs.
	submitSet(t, s, set.ID)
	v = getPlanView(t, s, p.ID)
	if v.Phase != phaseBuilding || v.Size != 3 || v.State != ledger.PlanOpen {
		t.Fatalf("after submit = %+v", v)
	}

	// The issue link: a URL only.
	if w := do(s, "POST", "/api/plans/"+p.ID+"/issue", nil, `{"issue":"javascript:alert(1)"}`); w.Code != 400 {
		t.Fatalf("bad issue = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/plans/"+p.ID+"/issue", nil, `{"issue":"https://example.com/o/r/issues/1"}`); w.Code != 200 {
		t.Fatalf("issue = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/plans/pnope/issue", nil, `{"issue":""}`); w.Code != 404 {
		t.Fatalf("unknown plan = %d", w.Code)
	}

	// The list carries every field.
	w := do(s, "GET", "/api/plans", nil, "")
	var raw struct {
		Plans []map[string]any `json:"plans"`
	}
	json.Unmarshal(w.Body.Bytes(), &raw)
	if len(raw.Plans) != 1 {
		t.Fatalf("list = %s", w.Body)
	}
	for _, k := range []string{"planner", "page", "sets", "issue", "phase", "size"} {
		if _, ok := raw.Plans[0][k]; !ok {
			t.Fatalf("list lacks %s: %s", k, w.Body)
		}
	}
}

// A plan never settles before it is building, nor without a size; plan
// size sets it.
func TestPlanDoesNotSettleWhileDraftingOrDeciding(t *testing.T) {
	s, _ := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Early"}`)
	now := time.Now().UTC()
	s.ledger.Add(ledger.Entry{Host: "kube", RepoName: "proj", Branch: "feat/done", AgentID: "kube/wD:p1", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &now}, PlanID: p.ID})

	settled := func() string {
		s.evalPlans()
		q, _ := s.ledger.GetPlan(p.ID)
		return q.Outcome
	}
	// Drafting, no size: a finished member does not settle it.
	if o := settled(); o != "" {
		t.Fatalf("settled with no size: %s", o)
	}
	if v := getPlanView(t, s, p.ID); v.Phase != phaseDrafting {
		t.Fatalf("phase = %s", v.Phase)
	}
	for _, bad := range []string{`{"size":0}`, `{"size":21}`} {
		if w := do(s, "POST", "/api/plans/"+p.ID+"/size", nil, bad); w.Code != 400 {
			t.Fatalf("%s = %d", bad, w.Code)
		}
	}
	// Deciding, with a size: still open.
	set := todoOf(t, do(s, "POST", "/api/todos", userHdr, strings.Replace(setBody, `"set":{`, `"set":{"plan":"`+p.ID+`",`, 1)).Body.Bytes())
	if w := do(s, "POST", "/api/plans/"+p.ID+"/size", nil, `{"size":1}`); w.Code != 200 {
		t.Fatalf("size = %d %s", w.Code, w.Body)
	}
	if o := settled(); o != "" {
		t.Fatalf("settled while deciding: %s", o)
	}
	if v := getPlanView(t, s, p.ID); v.Phase != phaseDeciding || v.Size != 1 {
		t.Fatalf("view = %+v", v)
	}
	// Submitted: building, and it settles. The size it was given stays.
	submitSet(t, s, set.ID)
	waitFor(t, func() bool { return settled() == ledger.PlanDone })
	v := getPlanView(t, s, p.ID)
	if v.Phase != ledger.PlanDone || v.Size != 1 {
		t.Fatalf("settled view = %+v", v)
	}
	if w := do(s, "POST", "/api/plans/"+p.ID+"/size", nil, `{"size":2}`); w.Code != 409 {
		t.Fatalf("size of a done plan = %d", w.Code)
	}
}

// A plan made the old way (a size, no set) builds and settles as before.
func TestPlanWithSizeAndNoSetIsBuilding(t *testing.T) {
	s, _ := afterServer(t)
	p := newPlanOn(t, s, `{"title":"Old way","size":1}`)
	if p.Phase != phaseDrafting {
		t.Fatalf("no members yet: %s", p.Phase)
	}
	now := time.Now().UTC()
	s.ledger.Add(ledger.Entry{Host: "kube", RepoName: "proj", Branch: "feat/x", AgentID: "kube/wX:p1", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &now}, PlanID: p.ID})
	s.evalPlans()
	if v := getPlanView(t, s, p.ID); v.Phase != ledger.PlanDone {
		t.Fatalf("phase = %s", v.Phase)
	}
}
