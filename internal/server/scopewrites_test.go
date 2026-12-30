package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// writeRig is scopeServer with work for the slice 3 routes: a finished
// worker on home-proj (the live agent w2:p1), one on work-proj (gone), an
// archived session of each, a mark and a to-do waiting on each.
type writeRig struct {
	s                      *Server
	home, work             ledger.Entry
	homeArch, workArch     ledger.Entry
	homeTodo, workTodo     string
	homeAgent, workAgent   string
	homeMarked, workMarked string
}

func newWriteRig(t *testing.T, scope string, labels bool) *writeRig {
	t.Helper()
	s := scopeServer(t, scope, labels)
	rg := &writeRig{s: s, homeAgent: "desk/w2:p1", workAgent: "desk/w9:p9"}
	add := func(e ledger.Entry) ledger.Entry {
		got, err := s.ledger.Add(e)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	rg.home = add(ledger.Entry{Host: "desk", RepoName: "home-proj", Branch: "feat/home", AgentID: rg.homeAgent, PaneID: "w2:p1", Status: ledger.Finished, RoundState: ledger.RoundState{FinalReport: "## Summary\nDone."}})
	rg.work = add(ledger.Entry{Host: "desk", RepoName: "work-proj", Branch: "feat/work", AgentID: rg.workAgent, PaneID: "w9:p9", Status: ledger.Finished, RoundState: ledger.RoundState{FinalReport: "## Summary\nDone."}})
	rg.homeArch = add(ledger.Entry{Host: "desk", RepoName: "home-proj", Branch: "feat/home-old", AgentID: "desk/w7:p7", Status: ledger.Archived})
	rg.workArch = add(ledger.Entry{Host: "desk", RepoName: "work-proj", Branch: "feat/work-old", AgentID: "desk/w6:p6", Status: ledger.Archived})
	todo := func(q, waiting string) string {
		it, _, err := s.todos.Add(todo.Todo{Question: q, Kind: "decision", CreatedBy: "w", Waiting: &todo.TodoAgent{ID: waiting, Instance: s.hostInstance("desk")}})
		if err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	rg.homeTodo, rg.workTodo = todo("home question?", rg.homeAgent), todo("work question?", rg.workAgent)
	// Marks for reask and cleanup, set by the user.
	for _, id := range []string{rg.homeAgent, rg.workAgent} {
		if w := do(s, "POST", "/api/marks", userHdr, `{"agent_id":"`+id+`","reason":"done","no_ask":true}`); w.Code != 200 {
			t.Fatalf("user mark %s = %d %s", id, w.Code, w.Body)
		}
	}
	return rg
}

// routes are the slice 3 writes about one side's work (home or work).
func (rg *writeRig) routes(home bool) map[string]func(hdr map[string]string) (int, string) {
	e, arch, agent, todo := rg.work, rg.workArch, rg.workAgent, rg.workTodo
	if home {
		e, arch, agent, todo = rg.home, rg.homeArch, rg.homeAgent, rg.homeTodo
	}
	r := func(method, path, body string) func(map[string]string) (int, string) {
		return func(hdr map[string]string) (int, string) {
			w := do(rg.s, method, path, hdr, body)
			return w.Code, w.Body.String()
		}
	}
	return map[string]func(map[string]string) (int, string){
		"land":         r("POST", "/api/landings", `{"agent_id":"`+agent+`","note":"the user said ok"}`),
		"land cancel":  r("POST", "/api/landings", `{"agent_id":"`+agent+`","cancel":true}`),
		"land queue":   r("POST", "/api/landings/queue", `{"agent_id":"`+agent+`","action":"skip"}`),
		"mark":         r("POST", "/api/marks", `{"agent_id":"`+agent+`","reason":"done","no_ask":true}`),
		"reask":        r("POST", "/api/marks/reask", `{"agent_id":"`+agent+`"}`),
		"cleanup":      r("POST", "/api/marks/cleanup", `{"agent_id":"`+agent+`"}`),
		"unmark":       r("POST", "/api/marks/clear", `{"agent_id":"`+agent+`"}`),
		"todo add":     r("POST", "/api/todos", `{"question":"may it?","waiting":"`+agent+`"}`),
		"todo answer":  r("POST", "/api/todos/"+todo+"/answer", `{"text":"ok 1"}`),
		"todo draft":   r("PUT", "/api/todos/"+todo+"/draft", `{"text":"ok"}`),
		"todo submit":  r("POST", "/api/todos/"+todo+"/submit", `{}`),
		"todo verdict": r("POST", "/api/todos/"+todo+"/verdict", `{"verdict":"good"}`),
		"todo undo":    r("POST", "/api/todos/"+todo+"/undo", `{}`),
		"todo keep":    r("POST", "/api/todos/"+todo+"/keep", `{}`),
		"todo dismiss": r("POST", "/api/todos/"+todo+"/dismiss", `{}`),
		"todo done":    r("POST", "/api/todos/"+todo+"/done", `{}`),
		"todo drop":    r("POST", "/api/todos/"+todo+"/drop", `{"reason":"no"}`),
		"loop":         r("POST", "/api/handoffs/"+e.ID+"/loop", `{"clear":true}`),
		"standing":     r("POST", "/api/handoffs/"+e.ID+"/standing", `{"clear":true}`),
		"archive":      r("POST", "/api/archived", `{"ref":"`+e.ID+`","reason":"put away"}`),
		"restore":      r("POST", "/api/archived/restore", `{"ref":"`+arch.ID+`"}`),
	}
}

func scopeRefused(body string) bool {
	return strings.Contains(body, `"out_of_scope"`) || strings.Contains(body, `"side_crosses"`)
}

// A work-scoped coordinator is refused on every write about home-proj, and
// not on work-proj.
func TestScopeWritesOutOfScope(t *testing.T) {
	for name := range newWriteRig(t, "work", true).routes(true) {
		rg := newWriteRig(t, "work", true) // each route on fresh state
		code, body := rg.routes(true)[name](agentHdr("w1:p1"))
		if !refusedFor(code, body, "out_of_scope") || !strings.Contains(body, "home-proj is personal") || !strings.Contains(body, "your scope (work)") {
			t.Errorf("%s on home-proj = %d %s, want out_of_scope", name, code, body)
		}
		rg = newWriteRig(t, "work", true)
		if _, body := rg.routes(false)[name](agentHdr("w1:p1")); scopeRefused(body) {
			t.Errorf("%s on work-proj refused: %s", name, body)
		}
	}
}

// A read-only coordinator is refused on every write, in scope or not.
func TestScopeWritesReadOnly(t *testing.T) {
	for name := range newWriteRig(t, "", true).routes(true) {
		for _, home := range []bool{true, false} {
			rg := newWriteRig(t, "", true)
			code, body := rg.routes(home)[name](agentHdr("w1:p1"))
			if !refusedFor(code, body, "out_of_scope") || !strings.Contains(body, "no scope, which is read-only") {
				t.Errorf("%s (home %v) = %d %s, want out_of_scope", name, home, code, body)
			}
		}
	}
	rg := newWriteRig(t, "", true)
	if w := do(rg.s, "POST", "/api/plans", agentHdr("w1:p1"), `{"title":"x","size":1}`); !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("plan = %d %s", w.Code, w.Body)
	}
	if w := do(rg.s, "POST", "/api/sweep", agentHdr("w1:p1"), `{}`); !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("sweep = %d %s", w.Code, w.Body)
	}
	if w := do(rg.s, "POST", "/api/sweep", agentHdr("w1:p1"), `{"dry_run":true}`); scopeRefused(w.Body.String()) {
		t.Errorf("dry-run sweep (a read) refused: %s", w.Body)
	}
	// Filing its own to-do (how it asks the user) is still fine.
	if w := do(rg.s, "POST", "/api/todos", agentHdr("w1:p1"), `{"question":"give me a scope?"}`); w.Code != http.StatusCreated {
		t.Errorf("own to-do = %d %s", w.Code, w.Body)
	}
}

// Off with no labels, and never for the user.
func TestScopeWritesUserAndNoLabels(t *testing.T) {
	for name := range newWriteRig(t, "", true).routes(true) {
		rg := newWriteRig(t, "", false)
		if _, body := rg.routes(true)[name](agentHdr("w1:p1")); scopeRefused(body) {
			t.Errorf("%s refused with no labels: %s", name, body)
		}
		rg = newWriteRig(t, "", true)
		if _, body := rg.routes(true)[name](userHdr); scopeRefused(body) {
			t.Errorf("%s refused for the user: %s", name, body)
		}
	}
}

func TestScopeWritesPlans(t *testing.T) {
	rg := newWriteRig(t, "work", true)
	if w := do(rg.s, "POST", "/api/plans", agentHdr("w1:p1"), `{"title":"x","size":1}`); w.Code != 200 {
		t.Errorf("scoped coordinator's plan = %d %s", w.Code, w.Body)
	}
}

// A scoped coordinator's sweep looks only at its scope.
func TestScopeWritesSweep(t *testing.T) {
	rg := newWriteRig(t, "work", true)
	w := do(rg.s, "POST", "/api/sweep", agentHdr("w1:p1"), `{}`)
	if w.Code != 200 {
		t.Fatalf("sweep = %d %s", w.Code, w.Body)
	}
	var res sweepResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, g := range [][]sweepItem{res.Ready, res.NeedsLook, res.Delivered, res.Gone} {
		for _, it := range g {
			if it.Repo == "home-proj" {
				t.Errorf("home-proj item swept: %+v", it)
			}
		}
	}
	for _, it := range res.Skipped {
		if it.Repo == "home-proj" && it.Reason == outOfScopeReason {
			seen = true
		}
		if it.Repo == "work-proj" && it.Reason == outOfScopeReason {
			t.Errorf("work-proj skipped as out of scope: %+v", it)
		}
	}
	if !seen {
		t.Errorf("no home-proj item skipped as out of scope: %s", w.Body)
	}
}

// A to-do waiting on the coordinator itself is not about a project; one
// waiting on another coordinator is acted on only by a coordinator whose
// reach contains that one's (it cannot read it otherwise either).
func TestScopeWritesTodoOnCoordinator(t *testing.T) {
	rg := newWriteRig(t, "work", true)
	it, _, err := rg.s.todos.Add(todo.Todo{Question: "mine?", Kind: "decision", CreatedBy: "w", Waiting: &todo.TodoAgent{ID: "desk/w1:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	if w := do(rg.s, "POST", "/api/todos/"+it.ID+"/done", agentHdr("w1:p1"), `{}`); w.Code != 200 {
		t.Errorf("own to-do done = %d %s", w.Code, w.Body)
	}
	if err := rg.s.recordRole(rg.homeAgent, agentNamed(t, rg.s, "w2:p1").Name, RoleCoordinator, "me", ScopeAll()); err != nil {
		t.Fatal(err)
	}
	if w := do(rg.s, "POST", "/api/todos/"+rg.homeTodo+"/done", agentHdr("w1:p1"), `{}`); !scopeRefused(w.Body.String()) {
		t.Errorf("to-do waiting on a wider coordinator (all) done by a work one = %d %s", w.Code, w.Body)
	}
	if err := rg.s.roles.setScope(rg.homeAgent, &Scope{Sides: []Side{SideWork}}); err != nil {
		t.Fatal(err)
	}
	if w := do(rg.s, "POST", "/api/todos/"+rg.homeTodo+"/done", agentHdr("w1:p1"), `{}`); scopeRefused(w.Body.String()) {
		t.Errorf("to-do waiting on a coordinator of the same scope refused: %s", w.Body)
	}
}

// Settings writes are the user's alone, not from an agent's pane.
func TestSettingsUserGate(t *testing.T) {
	rg := newWriteRig(t, "all", true)
	hdr := map[string]string{"Tailscale-User-Login": "me@example.com", HeaderAgent: "w2:p1"}
	for _, path := range []string{"/api/settings", "/api/hosts/desk/settings"} {
		if w := do(rg.s, "PUT", path, hdr, `{}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "agent_origin") {
			t.Errorf("%s from an agent pane = %d %s", path, w.Code, w.Body)
		}
		if w := do(rg.s, "PUT", path, userHdr, `{}`); w.Code == http.StatusForbidden {
			t.Errorf("%s from the user = %d %s", path, w.Code, w.Body)
		}
	}
}

// The automatic main keeps the main rule.
func TestEnsureMainPrefersAll(t *testing.T) {
	st := &roleStore{data: map[string]Role{}}
	older, newer := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	st.data["a"] = Role{Role: RoleCoordinator, At: older, Scope: &Scope{Sides: []Side{SideWork}}}
	st.data["b"] = Role{Role: RoleCoordinator, At: newer, Scope: ScopeAll()}
	st.ensureMainLocked()
	if !st.data["b"].Main || st.data["a"].Main {
		t.Fatalf("main = %+v", st.data)
	}
	// With labels and no coordinator of scope all: none is made main.
	st = &roleStore{data: map[string]Role{"a": {Role: RoleCoordinator, At: older}}, needAll: func() bool { return true }}
	st.ensureMainLocked()
	if st.data["a"].Main {
		t.Fatal("a read-only coordinator was made main under labels")
	}
	// Without labels the oldest is, as before.
	st.needAll = func() bool { return false }
	st.ensureMainLocked()
	if !st.data["a"].Main {
		t.Fatal("no main without labels")
	}
}
