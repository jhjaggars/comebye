package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

const trioSet = `{"question":"Plan the trio","kind":"decision","set":{"decisions":[
 {"id":"D1","title":"What ties the trio together?","options":[{"label":"Extend the plan record"},{"label":"A new record"}],"recommend":1},
 {"id":"D2","title":"Where does the summary live?","options":[{"label":"On the card"},{"label":"On a page"}],"recommend":1},
 {"id":"D3","title":"Who may edit it?","options":[{"label":"Workers"},{"label":"Coordinators"}],"recommend":2}]}}`

func fileSet(t *testing.T, s *Server, pane, body string) Todo {
	t.Helper()
	w := do(s, "POST", "/api/todos", agentHdr(pane), body)
	if w.Code != http.StatusCreated {
		t.Fatalf("set create = %d %s", w.Code, w.Body)
	}
	return todoOf(t, w.Body.Bytes())
}

// The report of 2026-12-11: a worker filed its decisions as a set, then its
// report named the set and relisted the decisions as numbered lines. The
// hub filed them again as loose items; now it files nothing and links the
// report to the set.
func TestReportNamingSetFilesNothing(t *testing.T) {
	s, e := decisionsServer(t)
	set := fileSet(t, s, "w9:p1", trioSet)
	text := "## Summary\nx\n## Decisions for the user\nAll 3 are filed as decision set " + set.ID + ":\n" +
		"1. What ties the trio together. Recommend: 1, extend the plan record.\n" +
		"2. Where does the summary live. Recommend: 1.\n" +
		"3. Who may edit it. Recommend: 2.\n"
	if c := report(t, s, text); c != http.StatusOK {
		t.Fatalf("report = %d", c)
	}
	items := activeItems(s)
	if len(items) != 1 || items[0].ID != set.ID {
		t.Fatalf("want only the set: %+v", items)
	}
	if !linksHandoff(items[0], e.ID) {
		t.Fatalf("the set is not linked to the report: %+v", items[0].Links)
	}
	// Re-sent: still nothing, and the links are not doubled.
	report(t, s, text)
	if items := activeItems(s); len(items) != 1 || len(items[0].Links) != 2 {
		t.Fatalf("after repeat: %+v", items)
	}
}

// The same report without the set's id: the worker's own open set for the
// handoff is the report's decision item.
func TestReportWithWorkersOpenSetFilesNothing(t *testing.T) {
	s, e := decisionsServer(t)
	set := fileSet(t, s, "w9:p1", trioSet)
	report(t, s, "## Decisions for the user\n1. What ties the trio together?\n   1. Extend\n   2. New\n2. Where does the summary live?\n")
	items := activeItems(s)
	if len(items) != 1 || items[0].ID != set.ID || !linksHandoff(items[0], e.ID) {
		t.Fatalf("want only the set, linked: %+v", items)
	}
	// "None." links nothing and files nothing.
	s2, _ := decisionsServer(t)
	set2 := fileSet(t, s2, "w9:p1", trioSet)
	report(t, s2, "## Decisions for the user\nNone.\n")
	if items := activeItems(s2); len(items) != 1 || items[0].ID != set2.ID || len(items[0].Links) != 0 {
		t.Fatalf("None: %+v", items)
	}
}

// Three decisions and no set: one set, each numbered line a decision, the
// choices parsed where present.
func TestReportThreeDecisionsMakeOneSet(t *testing.T) {
	s, _ := decisionsServer(t)
	report(t, s, "## Decisions for the user\n1. What ties the trio together?\n   1. Extend the plan record\n   2. A new record\n   Recommend: 1\n2. Where does the summary live?\n3. Who may edit it?\n")
	items := activeItems(s)
	if len(items) != 1 || items[0].Set == nil || len(items[0].Set.Decisions) != 3 {
		t.Fatalf("want one set of 3: %+v", items)
	}
	ds := items[0].Set.Decisions
	if len(ds[0].Options) != 2 || ds[0].Recommend != 1 || len(ds[1].Options) != 0 || ds[2].Title != "Who may edit it?" {
		t.Fatalf("decisions = %+v", ds)
	}
}

// A worker's second open decision for the user is refused with the way to
// file a set; the same question again, a follow-up, and a coordinator are
// not.
func TestSecondDecisionRefused(t *testing.T) {
	s, _ := decisionsServer(t)
	add := func(pane, body string) (int, string) {
		w := do(s, "POST", "/api/todos", agentHdr(pane), body)
		return w.Code, w.Body.String()
	}
	c, body := add("w9:p1", `{"question":"Keep the CSV format?","kind":"decision"}`)
	if c != http.StatusCreated {
		t.Fatalf("first = %d %s", c, body)
	}
	first := todoOf(t, []byte(body))
	c, body = add("w9:p1", `{"question":"Which compression?","kind":"decision","options":[{"label":"gzip"},{"label":"zstd"}]}`)
	if c != http.StatusConflict || !strings.Contains(body, `"use_a_set"`) || !strings.Contains(body, "todo set create --from FILE") || !strings.Contains(body, first.ID) {
		t.Fatalf("second = %d %s", c, body)
	}
	if c, body = add("w9:p1", `{"question":"Keep the CSV format?","kind":"decision"}`); c != http.StatusCreated || !strings.Contains(body, `"duplicate":true`) {
		t.Fatalf("same again = %d %s", c, body)
	}
	if c, body = add("w9:p1", `{"question":"Look at the logs later","kind":"followup"}`); c != http.StatusCreated {
		t.Fatalf("followup = %d %s", c, body)
	}
	for _, q := range []string{"Relay one?", "Relay two?"} {
		if c, body = add("w1:p1", `{"question":"`+q+`","kind":"decision"}`); c != http.StatusCreated {
			t.Fatalf("coordinator %q = %d %s", q, c, body)
		}
	}
	// Once the first is answered, a new decision is fine.
	if _, err := s.todos.answer(first.ID, TodoAnswer{Text: "ok", By: "me", Via: "app"}); err != nil {
		t.Fatal(err)
	}
	if c, body = add("w9:p1", `{"question":"Which compression?","kind":"decision"}`); c != http.StatusCreated {
		t.Fatalf("after the answer = %d %s", c, body)
	}
}

// An agent outside a handoff is held to it within a short window.
func TestSecondDecisionWindowOutsideHandoff(t *testing.T) {
	s, _, _ := todoServer(t)
	now := time.Now()
	s.todos.now = func() time.Time { return now }
	if c := do(s, "POST", "/api/todos", agentHdr("w4:p1"), `{"question":"First?"}`).Code; c != http.StatusCreated {
		t.Fatalf("first = %d", c)
	}
	if c := do(s, "POST", "/api/todos", agentHdr("w4:p1"), `{"question":"Second?"}`).Code; c != http.StatusConflict {
		t.Fatalf("second inside the window = %d", c)
	}
	now = now.Add(oneSetWindow + time.Minute)
	if c := do(s, "POST", "/api/todos", agentHdr("w4:p1"), `{"question":"Second?"}`).Code; c != http.StatusCreated {
		t.Fatalf("second after the window = %d", c)
	}
}

// One decision whose context is a numbered list of questions is several
// decisions; a numbered list of choices is not.
func TestDecisionContextWithManyQuestionsRefused(t *testing.T) {
	s, _, _ := todoServer(t)
	qs := `{"question":"Some questions","context":"Please answer:\n1. Which port?\n2. Which host should run it?\n3. Keep the old key?\n"}`
	w := do(s, "POST", "/api/todos", agentHdr("w4:p1"), qs)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "3 questions") || !strings.Contains(w.Body.String(), "todo set create") {
		t.Fatalf("questions = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/todos", agentHdr("w1:p1"), qs); w.Code != http.StatusCreated {
		t.Fatalf("a coordinator relaying = %d %s", w.Code, w.Body)
	}
	choices := `{"question":"Which port?","context":"1. 8080 - the default\n2. 9090 - free\n3. 7070 - why not?\n"}`
	if w := do(s, "POST", "/api/todos", agentHdr("w5:p1"), choices); w.Code != http.StatusCreated {
		t.Fatalf("choices = %d %s", w.Code, w.Body)
	}
	if n := contextQuestions("```\n1. a?\n2. b?\n3. c?\n```\n"); n != 0 {
		t.Fatalf("fenced questions counted: %d", n)
	}
}

// A set filed after a loose decision takes it in; `todo set add` adds one
// more decision to the set, and a second loose decision points at it.
func TestSetTakesInLooseDecisionAndGrows(t *testing.T) {
	s, _ := decisionsServer(t)
	loose := todoOf(t, do(s, "POST", "/api/todos", agentHdr("w9:p1"), `{"question":"What ties the trio together?","kind":"decision"}`).Body.Bytes())
	set := fileSet(t, s, "w9:p1", trioSet)
	if g, _ := s.todos.get(loose.ID); g.State != TodoDropped || !strings.Contains(g.DropReason, set.ID) {
		t.Fatalf("loose item = %+v", g)
	}
	w := do(s, "POST", "/api/todos", agentHdr("w9:p1"), `{"question":"Ship it Friday?","kind":"decision"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "todo set add "+set.ID) {
		t.Fatalf("second = %d %s", w.Code, w.Body)
	}
	add := func(pane, body string) *httpResult {
		r := do(s, "POST", "/api/todos/"+set.ID+"/decisions", agentHdr(pane), body)
		return &httpResult{r.Code, r.Body.String()}
	}
	if r := add("w9:p1", `{"question":"Ship it Friday?","options":[{"label":"yes"},{"label":"no"}],"recommend":[2]}`); r.code != http.StatusCreated {
		t.Fatalf("set add = %d %s", r.code, r.body)
	}
	g, _ := s.todos.get(set.ID)
	if n := len(g.Set.Decisions); n != 4 || g.Set.Decisions[3].ID != "D4" || g.Set.Decisions[3].Recommend != 2 || !strings.Contains(g.Context, "D4 Ship it Friday?") {
		t.Fatalf("set = %+v", g.Set.Decisions)
	}
	if r := add("w9:p1", `{"question":"ship it friday"}`); r.code != http.StatusConflict || !strings.Contains(r.body, "already_asked") {
		t.Fatalf("again = %d %s", r.code, r.body)
	}
	if r := add("w4:p1", `{"question":"Another?"}`); r.code != http.StatusForbidden {
		t.Fatalf("another agent = %d %s", r.code, r.body)
	}
	if r := add("w1:p1", `{"question":"From the coordinator?"}`); r.code != http.StatusCreated {
		t.Fatalf("coordinator = %d %s", r.code, r.body)
	}
	if r := do(s, "POST", "/api/todos/"+loose.ID+"/decisions", agentHdr("w1:p1"), `{"question":"x?"}`); r.Code != http.StatusConflict {
		t.Fatalf("not a set = %d %s", r.Code, r.Body)
	}
	var b map[string]any
	_ = json.Unmarshal([]byte(add("w9:p1", `{"question":"q","options":[{"label":"a"}]}`).body), &b)
	if b["code"] != "bad_options" {
		t.Fatalf("one option = %v", b)
	}
}

type httpResult struct {
	code int
	body string
}

// A set's decision may have no options (answered in words), never one.
func TestCleanSetOpenDecision(t *testing.T) {
	if _, err := cleanSet(&TodoSet{Decisions: []SetDecision{{ID: "D1", Title: "Why?"}}}); err != nil {
		t.Fatalf("open decision: %v", err)
	}
	if _, err := cleanSet(&TodoSet{Decisions: []SetDecision{{ID: "D1", Title: "Why?", Options: []SetOption{{Label: "a"}}}}}); err == nil {
		t.Fatal("one option accepted")
	}
	if _, err := cleanSet(&TodoSet{Decisions: []SetDecision{{ID: "D1", Title: "Why?", Recommend: 1}}}); err == nil {
		t.Fatal("a recommendation without options accepted")
	}
}
