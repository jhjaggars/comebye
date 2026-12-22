package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The table a planner files: P2 waits for P1, P3 (optional) for P2, P4
// stands alone.
const sliceTable = `{"slices":[
 {"id":"P1","title":"Store","model":"opus","hosts":["kube"],"intent":"Keep the table.","spec":"Write slices.go."},
 {"id":"P2","title":"Guard","waits_for":["P1"],"intent":"Refuse what was not approved."},
 {"id":"P3","title":"Card","waits_for":["P2"],"optional":true},
 {"id":"P4","title":"Docs"}]}`

// A set whose answers add the optional P3 and drop P4.
const sliceSetBody = `{"question":"Which slices?","kind":"decision","set":{
 "decisions":[
  {"id":"D1","title":"The card","options":[{"label":"Build the card","adds":["P3"]},{"label":"Skip it"}],"recommend":1},
  {"id":"D2","title":"The docs","options":[{"label":"Leave docs out","drops":["P4"]},{"label":"Write them"}],"recommend":1}]}}`

type slicePlan struct {
	t     *testing.T
	s     *Server
	plan  string
	coord map[string]string
}

func (sp slicePlan) hand(h map[string]string, branch, slice string) (int, string, ledger.Entry) {
	sp.t.Helper()
	extra := ""
	if slice != "" {
		extra = `,"slice":"` + slice + `"`
	}
	w := do(sp.s, "POST", "/api/handoffs", h, `{"host":"kube","repo":"/home/k/code/proj","branch":"`+branch+`","kind":"claude","brief":"Do it.","plan":"`+sp.plan+`"`+extra+`}`)
	sp.s.releasing.Wait()
	var r struct {
		Entry ledger.Entry `json:"entry"`
	}
	json.Unmarshal(w.Body.Bytes(), &r)
	return w.Code, w.Body.String(), r.Entry
}

func (sp slicePlan) view() planView {
	sp.t.Helper()
	return sp.s.planViewOf(getPlan(sp.t, sp.s, sp.plan))
}

func sliceStates(v planView) map[string]string {
	out := map[string]string{}
	for _, sl := range v.Slices {
		out[sl.ID] = sl.State
	}
	return out
}

func newSlicePlan(t *testing.T) slicePlan {
	t.Helper()
	s, _ := shepherdServer(t)
	coord := agentHdr("w1:p1")
	w := do(s, "POST", "/api/plans", coord, `{"title":"Slices as data"}`)
	var pr struct {
		Plan planView `json:"plan"`
	}
	json.Unmarshal(w.Body.Bytes(), &pr)
	sp := slicePlan{t: t, s: s, plan: pr.Plan.ID, coord: coord}
	if w := do(s, "POST", "/api/handoffs", coord, `{"host":"kube","repo":"/home/k/code/proj","branch":"plan/slices","kind":"claude","brief":"Plan it.","plan":"`+sp.plan+`","role":"planner"}`); w.Code != 200 {
		t.Fatalf("planner = %d %s", w.Code, w.Body)
	}
	s.releasing.Wait()
	return sp
}

// The whole path: the planner files the table, nothing goes before the
// user approves it, the set freezes the approved list (its adds and
// drops), and the guard refuses an unapproved slice and one whose earlier
// slice has not landed, each saying to ask the user. Landing (the hub's
// check, not a report) opens the next slice, and a later answer drops one.
func TestSliceGuard(t *testing.T) {
	sp := newSlicePlan(t)
	s := sp.s
	planner, _ := s.ledger.Get(getPlan(t, s, sp.plan).Planner)
	ph, pp, _ := strings.Cut(planner.AgentID, "/")

	// A bad table is refused with the reason; another agent may not file one.
	if w := do(s, "POST", "/api/plans/"+sp.plan+"/slices", agentHdrOn(ph, pp), `{"slices":[{"id":"P1","title":"a","waits_for":["P2"]},{"id":"P2","title":"b","waits_for":["P1"]}]}`); w.Code != 400 || !strings.Contains(w.Body.String(), "circle") {
		t.Fatalf("cycle = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/plans/"+sp.plan+"/slices", agentHdr("w9:p1"), sliceTable); w.Code != 403 {
		t.Fatalf("stranger = %d %s", w.Code, w.Body)
	}
	// The planner files it.
	if w := do(s, "POST", "/api/plans/"+sp.plan+"/slices", agentHdrOn(ph, pp), sliceTable); w.Code != 200 {
		t.Fatalf("table = %d %s", w.Code, w.Body)
	}
	v := sp.view()
	if len(v.Slices) != 4 || v.Slices[0].Intent != "Keep the table." || v.Slices[0].Model != "opus" || v.SlicesBy == "" {
		t.Fatalf("view = %+v", v.Slices)
	}
	if st := sliceStates(v); st["P1"] != ledger.SliceProposed || st["P4"] != ledger.SliceProposed {
		t.Fatalf("before the set = %v", st)
	}
	// The list of plans leaves the briefs out; the plan itself has them.
	for _, pv := range s.planViews() {
		if pv.ID == sp.plan && (pv.Slices[0].Intent != "" || pv.Slices[0].Spec != "") {
			t.Fatalf("the list carries briefs: %+v", pv.Slices[0])
		}
	}

	// Drafting: nothing of the plan is handed off before the user approves.
	if code, body, _ := sp.hand(sp.coord, "feat/p1", "P1"); code != 409 || !strings.Contains(body, codeSlicesUndecided) || !strings.Contains(body, "Ask the user") {
		t.Fatalf("P1 while drafting = %d %s", code, body)
	}

	// The set is open: handoffs queue (and are checked when they would
	// start); a slice that is not in the table is refused now.
	set := todoOf(t, do(s, "POST", "/api/todos", userHdr, strings.Replace(sliceSetBody, `"set":{`, `"set":{"plan":"`+sp.plan+`",`, 1)).Body.Bytes())
	if code, body, _ := sp.hand(sp.coord, "feat/p9", "P9"); code != 404 || !strings.Contains(body, codeUnknownSlice) || !strings.Contains(body, "Ask the user") {
		t.Fatalf("P9 = %d %s", code, body)
	}
	_, _, q1 := sp.hand(sp.coord, "feat/p1", "P1")
	_, _, q2 := sp.hand(sp.coord, "feat/p2", "P2")
	_, _, q4 := sp.hand(sp.coord, "feat/p4", "P4")
	for _, e := range []ledger.Entry{q1, q2, q4} {
		if e.Status != ledger.Waiting {
			t.Fatalf("queued = %+v", e)
		}
	}

	// Submit: the approved list is frozen (P3 added, P4 dropped), the size
	// is set from it.
	if w := do(s, "PUT", "/api/todos/"+set.ID+"/draft", userHdr, `{"choices":{"D1":{"option":1,"confirmed":true},"D2":{"option":1,"confirmed":true}}}`); w.Code != 200 {
		t.Fatalf("draft = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/todos/"+set.ID+"/submit", userHdr, ``); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	p := getPlan(t, s, sp.plan)
	if !p.SlicesFrozen() || !slices.Equal(p.Approved, []string{"P1", "P2", "P3"}) || p.Size != 3 || len(p.SliceChanges) != 2 {
		t.Fatalf("frozen = %+v", p)
	}
	// P1 starts; P2 waits for P1 to land (the hub orders it); P4 fails, with why.
	running := func(e ledger.Entry) bool { return e.Status == ledger.Running }
	q1 = waitEntry(t, s, q1.ID, running)
	q4 = waitEntry(t, s, q4.ID, func(e ledger.Entry) bool { return e.Status == ledger.Failed })
	if !strings.Contains(q4.Error, "not approved") {
		t.Fatalf("P4 failed with %q", q4.Error)
	}
	s.releaseQueued()
	s.bg.Wait()
	if e, _ := s.ledger.Get(q2.ID); e.Status != ledger.Waiting {
		t.Fatalf("P2 started before P1 landed: %+v", e)
	}

	// Building: the shepherd hands off. The guard refuses, for each state.
	shep := waitEntry(t, s, getPlan(t, s, sp.plan).Shepherd, running)
	host, pane, _ := strings.Cut(shep.AgentID, "/")
	sh := agentHdrOn(host, pane)
	for _, c := range []struct {
		branch, slice string
		code          int
		want          string
	}{
		{"feat/p4b", "P4", 403, codeSliceNotApproved},
		{"feat/none", "", 400, codeSliceRequired},
		{"feat/p9b", "P9", 404, codeUnknownSlice},
		{"feat/p3", "P3", 409, codeSliceWaiting},
	} {
		code, body, _ := sp.hand(sh, c.branch, c.slice)
		if code != c.code || !strings.Contains(body, c.want) || !strings.Contains(body, "ask the user") && !strings.Contains(body, "Ask the user") {
			t.Errorf("%q = %d %s", c.slice, code, body)
		}
	}
	if st := sliceStates(sp.view()); st["P1"] != ledger.SliceHandedOff || st["P2"] != ledger.SliceWaiting || st["P3"] != ledger.SliceWaiting || st["P4"] != ledger.SliceDropped {
		t.Fatalf("states = %v", st)
	}

	// P1 reports: a report is not a landing, so P2 still waits.
	at := time.Now()
	s.ledger.Fixture(q1.ID, func(e *ledger.Entry) { e.Status, e.FinishedAt, e.FinalReport = ledger.Finished, &at, "done" })
	s.releaseQueued()
	s.bg.Wait()
	if st := sliceStates(sp.view()); st["P1"] != ledger.SliceReported || st["P2"] != ledger.SliceWaiting {
		t.Fatalf("after the report = %v", st)
	}
	// The hub's landing check found P1 on the base: P2 starts by itself.
	s.ledger.Fixture(q1.ID, func(e *ledger.Entry) {
		e.Status, e.LandCheck = ledger.Landed, &ledger.LandCheck{At: at, OK: true, State: ledger.LandLanded}
	})
	s.releaseQueued()
	q2 = waitEntry(t, s, q2.ID, running)
	if st := sliceStates(sp.view()); st["P1"] != ledger.SliceLanded || st["P2"] != ledger.SliceHandedOff || st["P3"] != ledger.SliceWaiting {
		t.Fatalf("after landing = %v", st)
	}

	// A later answer marked drops=P3, on an item the shepherd waits on: an
	// agent's recorded answer changes nothing, the user's drops it.
	ask := `{"question":"Build the card after all?","options":[{"label":"Drop the card","drops":["P3"],"starts_work":false},{"label":"Keep it","starts_work":false}]}`
	q := todoOf(t, do(s, "POST", "/api/todos", sh, ask).Body.Bytes())
	relayed, err := s.todos.Answer(q.ID, todo.TodoAnswer{Text: "ok 1", Choice: []int{1}, By: "coordinator", Via: "relay"})
	if err != nil {
		t.Fatal(err)
	}
	s.grantSliceChanges(relayed)
	if p := getPlan(t, s, sp.plan); !p.SliceApproved("P3") {
		t.Fatal("an agent's answer dropped a slice")
	}
	q = todoOf(t, do(s, "POST", "/api/todos", sh, strings.Replace(ask, "after all", "at all", 1)).Body.Bytes())
	if w := do(s, "POST", "/api/todos/"+q.ID+"/answer", userHdr, `{"choice":[1],"text":"ok 1"}`); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
	p = getPlan(t, s, sp.plan)
	if p.SliceApproved("P3") || p.Size != 2 || p.SliceChanges[len(p.SliceChanges)-1].Todo != q.ID {
		t.Fatalf("after the drop = %+v", p)
	}
	// And one marked adds=P4 puts P4 back: it has no earlier slice, so it goes.
	q = todoOf(t, do(s, "POST", "/api/todos", sh, `{"question":"Write the docs?","options":[{"label":"Write them","adds":["P4"],"starts_work":false},{"label":"No","starts_work":false}]}`).Body.Bytes())
	if w := do(s, "POST", "/api/todos/"+q.ID+"/answer", userHdr, `{"choice":[1],"text":"ok 1"}`); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
	if code, body, e := sp.hand(sh, "feat/p4c", "P4"); code != 200 || e.Slice != "P4" {
		t.Fatalf("P4 after the add = %d %s", code, body)
	}
	if st := sliceStates(sp.view()); st["P3"] != ledger.SliceDropped || st["P4"] != ledger.SliceHandedOff {
		t.Fatalf("final = %v", st)
	}

	// After the freeze a new table must keep every approved slice.
	if w := do(s, "POST", "/api/plans/"+sp.plan+"/slices", sh, `{"slices":[{"id":"P1","title":"Store"}]}`); w.Code != 409 || !strings.Contains(w.Body.String(), "approved") {
		t.Fatalf("refile dropping approved = %d %s", w.Code, w.Body)
	}
}

// A plan without a table works as before: handoffs with or without a slice
// go, nothing is frozen, and a table cannot be added once it is building.
func TestSlicesOldPlanUntouched(t *testing.T) {
	sp := newSlicePlan(t)
	s := sp.s
	if code, body, _ := sp.hand(sp.coord, "feat/x", "Z9"); code != 200 {
		t.Fatalf("old plan, any slice = %d %s", code, body)
	}
	set := todoOf(t, do(s, "POST", "/api/todos", userHdr, strings.Replace(sliceSetBody, `"set":{`, `"set":{"plan":"`+sp.plan+`",`, 1)).Body.Bytes())
	if w := do(s, "PUT", "/api/todos/"+set.ID+"/draft", userHdr, `{"choices":{"D1":{"option":1,"confirmed":true},"D2":{"option":1,"confirmed":true}}}`); w.Code != 200 {
		t.Fatalf("draft = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/todos/"+set.ID+"/submit", userHdr, ``); w.Code != 200 {
		t.Fatalf("submit = %d %s", w.Code, w.Body)
	}
	p := getPlan(t, s, sp.plan)
	if p.HasSlices() || p.SlicesFrozen() || p.Approved != nil || p.SliceChanges != nil || p.Size != 1 {
		t.Fatalf("old plan changed: %+v", p)
	}
	if f := s.sliceGuard(p, "", false); f != nil {
		t.Fatalf("old plan refused: %+v", f)
	}
	if v := sp.view(); v.Slices != nil {
		t.Fatalf("old plan shows slices: %+v", v.Slices)
	}
	if w := do(s, "POST", "/api/plans/"+sp.plan+"/slices", userHdr, sliceTable); w.Code != 409 || !strings.Contains(w.Body.String(), "plan_running") {
		t.Fatalf("table on a running plan = %d %s", w.Code, w.Body)
	}
}

// The option marks are checked when an item is added.
func TestSliceMarksChecked(t *testing.T) {
	s, _ := shepherdServer(t)
	for _, body := range []string{
		`{"question":"q","options":[{"label":"a","adds":["all"]},{"label":"b"}]}`,
		`{"question":"q","options":[{"label":"a","drops":["no good"]},{"label":"b"}]}`,
		`{"question":"q","options":[{"label":"a","adds":["P1"],"drops":["P1"]},{"label":"b"}]}`,
	} {
		if w := do(s, "POST", "/api/todos", userHdr, body); w.Code != 400 {
			t.Errorf("%s = %d %s", body, w.Code, w.Body)
		}
	}
}
