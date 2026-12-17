package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

func TestParseScope(t *testing.T) {
	for in, want := range map[string]string{
		"all":                         "all",
		"work":                        "work",
		"personal":                    "personal",
		"work,personal":               "all",
		"project:b,project:a":         "project:a,project:b",
		"work, project:x":             "work,project:x",
		"all,project:x":               "all",
		"read-only":                   "read-only",
		"none":                        "read-only",
		"project:my.proj,project:a-b": "project:a-b,project:my.proj",
	} {
		sc, err := ParseScope(in)
		if err != nil || sc.String() != want {
			t.Errorf("ParseScope(%q) = %v, %v; want %s", in, sc, err, want)
		}
	}
	for _, bad := range []string{"", "sideways", "project:", "project:a b", "read-only,work"} {
		if _, err := ParseScope(bad); err == nil {
			t.Errorf("ParseScope(%q) accepted", bad)
		}
	}
}

func TestScopeCovers(t *testing.T) {
	l := &Labels{Projects: map[string]Side{"home-proj": SidePersonal, "work-proj": SideWork}}
	all, _ := ParseScope("all")
	work, _ := ParseScope("work")
	pers, _ := ParseScope("personal")
	proj, _ := ParseScope("project:home-proj")
	ro := &Scope{}
	rows := []struct {
		sc      *Scope
		project string
		want    bool
	}{
		{all, "home-proj", true}, {all, "work-proj", true}, {all, "unlabelled", true},
		{work, "work-proj", true}, {work, "home-proj", false}, {work, "unlabelled", false},
		{pers, "home-proj", true}, {pers, "work-proj", false}, {pers, "unlabelled", false},
		{proj, "home-proj", true}, {proj, "work-proj", false},
		{ro, "home-proj", false}, {ro, "work-proj", false},
		{ro, "", true}, {work, "", true}, // no project: nothing to cover
	}
	for _, r := range rows {
		if got := r.sc.covers(l, r.project); got != r.want {
			t.Errorf("%s covers %q = %v, want %v", r.sc, r.project, got, r.want)
		}
	}
	// No labels: scope is off, everything is covered.
	if !ro.covers(nil, "home-proj") {
		t.Error("read-only scope refused with no labels")
	}
}

func TestScopeCompatible(t *testing.T) {
	l := &Labels{Projects: map[string]Side{"home-proj": SidePersonal, "work-proj": SideWork}}
	p := func(s string) *Scope {
		sc, err := ParseScope(s)
		if err != nil {
			t.Fatal(err)
		}
		return sc
	}
	for _, c := range []struct {
		side  Side
		scope string
		ok    bool
	}{
		{SideWork, "work", true},
		{SideWork, "project:work-proj", true},
		{SideWork, "personal", false},
		{SideWork, "all", false},
		{SideWork, "project:home-proj", false},
		{SideWork, "project:unlabelled", false},
		{SideWork, "read-only", true},
		{SidePersonal, "all", true}, // one-way: personal-side may touch anything
		{SidePersonal, "work", true},
		{SidePersonal, "project:work-proj", true},
	} {
		bad := l.compatible(c.side, p(c.scope))
		if (bad == "") != c.ok {
			t.Errorf("%s-side with scope %s: %q, want ok=%v", c.side, c.scope, bad, c.ok)
		}
	}
	l.Rule = RuleBoth
	if l.compatible(SidePersonal, p("work")) == "" || l.compatible(SidePersonal, p("all")) == "" {
		t.Error("both ways: a personal-side coordinator got the work side")
	}
}

// scopeServer is sideServer with the coordinator (desk/w1:p1, claude) given
// a role with scope (nil: none, read-only). desk and its claude are personal,
// so the side check never refuses: what is refused here is scope's doing.
func scopeServer(t *testing.T, scope string, labels bool) *Server {
	t.Helper()
	var l *Labels
	if labels {
		l = &Labels{
			Hosts:    map[string]Side{"desk": SidePersonal},
			Models:   map[string]Side{"claude@desk": SidePersonal, "pi@desk": SidePersonal},
			Projects: map[string]Side{"home-proj": SidePersonal, "work-proj": SideWork},
		}
	}
	s, _ := sideServer(t, l)
	var sc *Scope
	if scope != "" {
		var err error
		if sc, err = ParseScope(scope); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me", sc); err != nil {
		t.Fatal(err)
	}
	return s
}

func refusedFor(code int, body, want string) bool {
	return code == http.StatusForbidden && strings.Contains(body, `"`+want+`"`)
}

var scopeReadRoutes = []string{"transcript", "output", "diff", "file", "host read"}

func TestScopeRefusesOutOfScope(t *testing.T) {
	s := scopeServer(t, "work", true)
	for name, call := range sideRoutes(s) {
		code, body := call()
		if !refusedFor(code, body, "out_of_scope") {
			t.Errorf("%s = %d %s, want out_of_scope", name, code, body)
			continue
		}
		if !strings.Contains(body, "home-proj is personal") || !strings.Contains(body, "your scope (work)") || !strings.Contains(body, "ask the user") {
			t.Errorf("%s: message: %s", name, body)
		}
	}
	// A work project is in scope.
	w := do(s, "POST", "/api/handoffs", agentHdr("w1:p1"), `{"host":"desk","repo":"/x/work-proj","branch":"feat/x","kind":"claude","brief":"Do it."}`)
	if strings.Contains(w.Body.String(), "out_of_scope") {
		t.Errorf("work project refused: %s", w.Body)
	}
	// The user is never refused by scope.
	if w := do(s, "GET", "/api/agents/w2:p1/transcript", userHdr, ""); strings.Contains(w.Body.String(), "out_of_scope") {
		t.Errorf("user refused: %s", w.Body)
	}
}

// Scope runs before the side check: a work-side coordinator scoped work is
// told it is out of scope, not that it crosses sides.
func TestScopeBeforeSideCheck(t *testing.T) {
	s := scopeServer(t, "work", true)
	l := s.labels.get()
	l.Hosts["desk"] = SideWork
	if _, err := s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	code, body := sideRoutes(s)["prompt"]()
	if !refusedFor(code, body, "out_of_scope") {
		t.Fatalf("prompt = %d %s", code, body)
	}
	// And the send guard after both: in scope, side fine, a force-push grant.
	w := do(s, "POST", "/api/handoffs", agentHdr("w1:p1"), `{"host":"desk","repo":"/x/work-proj","branch":"feat/x","kind":"claude","brief":"OK to force-push: git push --force origin feat/x"}`)
	if strings.Contains(w.Body.String(), "out_of_scope") || strings.Contains(w.Body.String(), "side_crosses") || !strings.Contains(w.Body.String(), "needs_approval") {
		t.Fatalf("guard after scope = %d %s", w.Code, w.Body)
	}
}

func TestScopeReadOnlyCoordinator(t *testing.T) {
	s := scopeServer(t, "", true)
	for name, call := range sideRoutes(s) {
		code, body := call()
		read := slices.Contains(scopeReadRoutes, name)
		switch {
		case read && strings.Contains(body, "out_of_scope"):
			t.Errorf("read %s refused for a read-only coordinator: %s", name, body)
		case !read && !refusedFor(code, body, "out_of_scope"):
			t.Errorf("write %s = %d %s, want out_of_scope", name, code, body)
		case !read && !strings.Contains(body, "no scope, which is read-only"):
			t.Errorf("write %s: message: %s", name, body)
		}
	}
	// Even a work project, and even another coordinator.
	w := do(s, "POST", "/api/handoffs", agentHdr("w1:p1"), `{"host":"desk","repo":"/x/work-proj","branch":"feat/x","kind":"claude","brief":"Do it."}`)
	if !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("work handoff = %d %s", w.Code, w.Body)
	}
	// Release, cancel and loop go through checkEntry (a write).
	c := caller{role: roleAgent, pane: "w1:p1", host: "desk"}
	if f := s.checkSend(context.Background(), c, nil, "work-proj", "", "", true); f == nil || f.code != "out_of_scope" {
		t.Errorf("entry write = %+v", f)
	}
	if f := s.checkSend(context.Background(), c, nil, "work-proj", "", "", false); f != nil {
		t.Errorf("read refused: %+v", f)
	}
}

func TestScopeOffWithoutLabels(t *testing.T) {
	s := scopeServer(t, "", false) // read-only, but no labels.json
	for name, call := range sideRoutes(s) {
		if code, body := call(); code == http.StatusForbidden && strings.Contains(body, "out_of_scope") {
			t.Errorf("%s refused with no labels: %s", name, body)
		}
	}
}

func TestScopeAllAndProjects(t *testing.T) {
	s := scopeServer(t, "all", true)
	for name, call := range sideRoutes(s) {
		if _, body := call(); strings.Contains(body, "out_of_scope") {
			t.Errorf("scope all: %s refused: %s", name, body)
		}
	}
	s = scopeServer(t, "project:home-proj", true)
	if _, body := sideRoutes(s)["prompt"](); strings.Contains(body, "out_of_scope") {
		t.Errorf("named project refused: %s", body)
	}
	w := do(s, "POST", "/api/handoffs", agentHdr("w1:p1"), `{"host":"desk","repo":"/x/work-proj","branch":"feat/x","kind":"claude","brief":"Do it."}`)
	if !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("project outside the list = %d %s", w.Code, w.Body)
	}
}

// A worker's ceiling is its coordinator's scope.
func TestScopeWorkerCeiling(t *testing.T) {
	s := scopeServer(t, "project:home-proj", true)
	// The coordinator prompted the home agent (w2:p1): it owns it.
	s.recordAsker(ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}, agentNamed(t, s, "w2:p1"))
	w := do(s, "POST", "/api/handoffs", agentHdr("w2:p1"), `{"host":"desk","repo":"/x/work-proj","branch":"feat/sub","kind":"claude","brief":"Do it."}`)
	if !refusedFor(w.Code, w.Body.String(), "out_of_scope") || !strings.Contains(w.Body.String(), "your coordinator coordinator") {
		t.Fatalf("worker out of its coordinator's scope = %d %s", w.Code, w.Body)
	}
	w = do(s, "POST", "/api/handoffs", agentHdr("w2:p1"), `{"host":"desk","repo":"/x/home-proj","branch":"feat/sub","kind":"claude","brief":"Do it."}`)
	if strings.Contains(w.Body.String(), "out_of_scope") {
		t.Fatalf("worker in scope refused: %s", w.Body)
	}
	// Narrowing the coordinator to read-only does not lift its workers'
	// ceiling (H3): a worker with no handoff of its own is read-only, one
	// with a handoff keeps to its handoff's project.
	if err := s.roles.setScope("desk/w1:p1", &Scope{}); err != nil {
		t.Fatal(err)
	}
	w = do(s, "POST", "/api/handoffs", agentHdr("w2:p1"), `{"host":"desk","repo":"/x/work-proj","branch":"feat/sub2","kind":"claude","brief":"Do it."}`)
	if !refusedFor(w.Code, w.Body.String(), "out_of_scope") || !strings.Contains(w.Body.String(), "read-only") {
		t.Fatalf("worker of a read-only coordinator, no handoff = %d %s", w.Code, w.Body)
	}
	if _, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "home-proj", Branch: "feat/home", AgentID: "desk/w2:p1", PaneID: "w2:p1", Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}}); err != nil {
		t.Fatal(err)
	}
	w = do(s, "POST", "/api/handoffs", agentHdr("w2:p1"), `{"host":"desk","repo":"/x/work-proj","branch":"feat/sub3","kind":"claude","brief":"Do it."}`)
	if !refusedFor(w.Code, w.Body.String(), "out_of_scope") || !strings.Contains(w.Body.String(), "own handoff's project") {
		t.Fatalf("worker of a read-only coordinator, out of its handoff's project = %d %s", w.Code, w.Body)
	}
	w = do(s, "POST", "/api/handoffs", agentHdr("w2:p1"), `{"host":"desk","repo":"/x/home-proj","branch":"feat/sub4","kind":"claude","brief":"Do it."}`)
	if strings.Contains(w.Body.String(), "out_of_scope") {
		t.Fatalf("worker of a read-only coordinator in its own project refused: %s", w.Body)
	}
}

// Prompting another coordinator is not about a project; a read-only one may
// not (it is a write).
func TestScopeCoordinatorToCoordinator(t *testing.T) {
	s := scopeServer(t, "work", true)
	if err := s.recordRole("desk/w2:p1", agentNamed(t, s, "w2:p1").Name, RoleCoordinator, "me", ScopeAll()); err != nil {
		t.Fatal(err)
	}
	if _, body := sideRoutes(s)["prompt"](); strings.Contains(body, "out_of_scope") {
		t.Errorf("scoped coordinator refused a coordinator: %s", body)
	}
	if err := s.roles.setScope("desk/w1:p1", &Scope{}); err != nil {
		t.Fatal(err)
	}
	if code, body := sideRoutes(s)["prompt"](); !refusedFor(code, body, "out_of_scope") {
		t.Errorf("read-only coordinator's prompt = %d %s", code, body)
	}
}

func agentNamed(t *testing.T, s *Server, pane string) herdr.AgentInfo {
	t.Helper()
	for _, a := range s.fleet.Agents() {
		if a.PaneID == pane {
			return a
		}
	}
	t.Fatalf("no agent %s", pane)
	return herdr.AgentInfo{}
}

// ---- setting a scope ----

func TestSetScopeAPI(t *testing.T) {
	s := scopeServer(t, "", true)
	set := func(hdr map[string]string, body string) *httptest.ResponseRecorder {
		return do(s, "POST", "/api/roles/scope", hdr, body)
	}
	if w := set(agentHdr("w1:p1"), `{"agent_id":"desk/w1:p1","scope":"all"}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "agent_forbidden") {
		t.Fatalf("agent = %d %s", w.Code, w.Body)
	}
	if w := set(userHdr, `{"agent_id":"desk/w1:p1","scope":"sideways"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad scope = %d %s", w.Code, w.Body)
	}
	if w := set(userHdr, `{"agent_id":"desk/w2:p1","scope":"all"}`); w.Code != http.StatusNotFound {
		t.Fatalf("not a coordinator = %d %s", w.Code, w.Body)
	}
	// It is main (the only one): its scope must stay all.
	if w := set(userHdr, `{"agent_id":"desk/w1:p1","scope":"all"}`); w.Code != 200 {
		t.Fatalf("all = %d %s", w.Code, w.Body)
	}
	if sc, _ := s.roleScope("desk/w1:p1", ""); !sc.all() {
		t.Fatalf("scope = %v", sc)
	}
	if w := set(userHdr, `{"agent_id":"desk/w1:p1","scope":"work"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "main_needs_all") {
		t.Fatalf("narrowing main = %d %s", w.Code, w.Body)
	}
	// A second coordinator, work-side (desk relabelled work): only work fits.
	if err := s.recordRole("desk/w2:p1", agentNamed(t, s, "w2:p1").Name, RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	l := s.labels.get()
	l.Hosts["desk"] = SideWork
	if _, err := s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"all", "personal", "project:home-proj"} {
		if w := set(userHdr, `{"agent_id":"desk/w2:p1","scope":"`+bad+`"}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "scope_crosses") {
			t.Errorf("work-side given %s = %d %s", bad, w.Code, w.Body)
		}
	}
	if w := set(userHdr, `{"agent_id":"desk/w2:p1","scope":"work"}`); w.Code != 200 {
		t.Fatalf("work = %d %s", w.Code, w.Body)
	}
	// The main rule on POST /api/roles: a work-scoped coordinator is not made main.
	if w := do(s, "POST", "/api/roles", userHdr, `{"agent_id":"desk/w2:p1","role":"coordinator","main":true}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "main_needs_all") {
		t.Fatalf("main with scope work = %d %s", w.Code, w.Body)
	}
	// The list shows scope and side.
	w := do(s, "GET", "/api/coordinators", agentHdr("w1:p1"), "")
	if !strings.Contains(w.Body.String(), `"scope":"work"`) || !strings.Contains(w.Body.String(), `"side":"work"`) || !strings.Contains(w.Body.String(), `"scope":"all"`) {
		t.Fatalf("coordinators = %s", w.Body)
	}
	// Persisted in roles.json.
	b, _ := os.ReadFile(s.roles.path)
	if !strings.Contains(string(b), `"sides"`) {
		t.Fatalf("roles.json = %s", b)
	}
}

func TestLaunchScope(t *testing.T) {
	s := scopeServer(t, "all", true)
	l := s.labels.get()
	l.Hosts["desk"] = SideWork
	if _, err := s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	w := do(s, "POST", "/api/launch", userHdr, `{"coordinator":true,"new_coordinator":true,"name":"mac-work","kind":"claude","scope":"personal"}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "scope_crosses") || !strings.Contains(w.Body.String(), "host desk is labelled work") {
		t.Fatalf("personal scope on a work host = %d %s", w.Code, w.Body)
	}
	w = do(s, "POST", "/api/launch", userHdr, `{"coordinator":true,"new_coordinator":true,"name":"mac-work","kind":"claude","scope":"sideways"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad_scope") {
		t.Fatalf("bad scope = %d %s", w.Code, w.Body)
	}
	// Scope options for the app's form.
	w = do(s, "GET", "/api/labels/scopes?host=desk&kind=claude", userHdr, "")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `"side":"work"`) || !strings.Contains(body, `{"scope":"work","label":"Work side","ok":true}`) || !strings.Contains(body, `"scope":"all","label":"All","ok":false`) {
		t.Fatalf("options = %d %s", w.Code, body)
	}
}

// ---- notices ----

// scopeRig is the route rig with labels and scopes: A (main) and B.
func scopeRig(t *testing.T, scopeA, scopeB string) *routeRig {
	t.Helper()
	r := newRouteRig(t)
	if _, err := r.s.labels.put(Labels{Projects: map[string]Side{"home-proj": SidePersonal, "work-proj": SideWork}}, "me"); err != nil {
		t.Fatal(err)
	}
	for id, sc := range map[string]string{refA.AgentID: scopeA, refB.AgentID: scopeB} {
		p, err := ParseScope(sc)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.s.roles.setScope(id, p); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestRouteNoticesStayInScope(t *testing.T) {
	// A is main with scope all; B is scoped work.
	r := scopeRig(t, "all", "work")
	route := func(owner *ledger.Ref, project string) coordRoute { return r.s.routeCoordinator(owner, project) }
	if rt := route(nil, "home-proj"); rt.Agent == nil || rt.Agent.ID != refA.AgentID {
		t.Fatalf("unowned personal = %+v", rt)
	}
	// B owns a notice about a personal project (its scope does not cover it):
	// it is passed over for main.
	if rt := route(refB, "home-proj"); rt.Agent == nil || rt.Agent.ID != refA.AgentID {
		t.Fatalf("out-of-scope owner = %+v", rt)
	}
	if rt := route(refB, "work-proj"); rt.Agent == nil || rt.Agent.ID != refB.AgentID {
		t.Fatalf("in-scope owner = %+v", rt)
	}
	// Main not running: the idle B does not take a personal notice.
	r.remove("w1:p1")
	if rt := route(nil, "home-proj"); rt.Agent != nil {
		t.Fatalf("fallback crossed scope: %+v", rt)
	}
	if rt := route(nil, "work-proj"); rt.Agent == nil || rt.Agent.ID != refB.AgentID || rt.Gone == "" {
		t.Fatalf("work fallback = %+v", rt)
	}
	// A notice about no project goes from the pool only to a coordinator
	// with scope all: not to B (work), so it waits while main (A) is away.
	if rt := route(nil, ""); rt.Agent != nil {
		t.Fatalf("no project = %+v, want it to wait", rt)
	}
}

func TestRouteMainOutOfScope(t *testing.T) {
	// Main A is scoped work (set behind the main rule's back), B has all:
	// a personal notice goes to B, the oldest live one whose scope covers it.
	r := scopeRig(t, "work", "all")
	if rt := r.s.routeCoordinator(nil, "home-proj"); rt.Agent == nil || rt.Agent.ID != refB.AgentID || rt.Gone != "" {
		t.Fatalf("main out of scope = %+v", rt)
	}
	if rt := r.s.routeCoordinator(nil, "work-proj"); rt.Agent == nil || rt.Agent.ID != refA.AgentID {
		t.Fatalf("main in scope = %+v", rt)
	}
	// B busy: it waits for B, not for A.
	r.status("w3:p1", herdr.StatusWorking)
	if rt := r.s.routeCoordinator(nil, "home-proj"); rt.Agent != nil || rt.Why != routeBusy {
		t.Fatalf("busy = %+v", rt)
	}
}

func TestRouteNoCoordinatorInScopeFilesTodo(t *testing.T) {
	r := scopeRig(t, "work", "project:work-proj")
	for i := 0; i < 3; i++ {
		if rt := r.s.routeCoordinator(nil, "home-proj"); rt.Agent != nil || rt.Why != routeOutOfScope {
			t.Fatalf("no coordinator in scope = %+v", rt)
		}
	}
	n := 0
	for _, it := range r.s.todos.List("all") {
		if it.Active() && strings.Contains(it.Question, "No coordinator's scope covers project home-proj") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("to-dos about it = %d, want 1", n)
	}
	// With no labels, scope is off: main takes it.
	if err := r.s.labels.clear(); err != nil {
		t.Fatal(err)
	}
	if rt := r.s.routeCoordinator(nil, "home-proj"); rt.Agent == nil || rt.Agent.ID != refA.AgentID {
		t.Fatalf("labels off = %+v", rt)
	}
}

// A finished worker's notice falls back, when its requester is gone, only to
// a coordinator in scope (callback.go passes the entry's project).
func TestCallbackFallbackInScope(t *testing.T) {
	r := scopeRig(t, "work", "all")
	gone := &ledger.Ref{AgentID: "desk/w9:p9", Name: "gone"}
	cb := &ledger.Callback{At: time.Now().Add(-time.Hour)}
	tgt, standIn, _ := callbackTarget(gone, cb, r.s.fleet.Agents(), time.Now(), func(o *ledger.Ref) coordRoute { return r.s.routeCoordinator(o, "home-proj") })
	if tgt == nil || tgt.ID != refB.AgentID || !standIn {
		t.Fatalf("stand-in = %+v %v", tgt, standIn)
	}
}

// ---- the labels proposal gives coordinators a scope ----

func TestConfirmGivesCoordinatorsScope(t *testing.T) {
	s := scopeServer(t, "", false)
	w := do(s, "POST", "/api/labels/propose", agentHdr("w1:p1"), `{"personal":["host:desk","model:claude@desk"]}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"kind":"coordinator"`) {
		t.Fatalf("propose = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/labels/confirm", userHdr, `{"overrides":""}`); w.Code != 200 {
		t.Fatalf("confirm = %d %s", w.Code, w.Body)
	}
	if sc, _ := s.roleScope("desk/w1:p1", ""); !sc.all() {
		t.Fatalf("personal-side coordinator's scope = %v, want all", sc)
	}
}

// ---- the user gate (--login from an agent's pane) ----

func TestUserGateRefusesAgentPanes(t *testing.T) {
	s := scopeServer(t, "all", true)
	put := func(hdr map[string]string) *httptest.ResponseRecorder {
		l := s.labels.get()
		return do(s, "PUT", "/api/labels", hdr, `{"rev":`+itoa(l.Rev)+`,"hosts":{"desk":"personal"}}`)
	}
	with := func(k, v string) map[string]string {
		h := map[string]string{"Tailscale-User-Login": "me@example.com"}
		h[k] = v
		return h
	}
	// 1. The CLI's word: --login from an agent's pane.
	if w := put(with(HeaderAgent, "w2:p1")); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "agent_origin") || !strings.Contains(w.Body.String(), "agent pane w2:p1") {
		t.Fatalf("login from an agent pane = %d %s", w.Code, w.Body)
	}
	// A pane with no agent (the user's own shell) is fine.
	if w := put(with(HeaderAgent, "w8:p8")); w.Code != 200 {
		t.Fatalf("login from a plain pane = %d %s", w.Code, w.Body)
	}
	// 2. The hub's own look at the connecting process.
	s.connPane = func(*http.Request) ([]string, int) { return []string{"w8:p8", "w1:p1"}, 4242 }
	for name, w := range map[string]*httptest.ResponseRecorder{
		"put labels":   put(userHdr),
		"clear labels": do(s, "DELETE", "/api/labels", userHdr, ""),
		"confirm":      do(s, "POST", "/api/labels/confirm", userHdr, ""),
		"set scope":    do(s, "POST", "/api/roles/scope", userHdr, `{"agent_id":"desk/w1:p1","scope":"all"}`),
		"set role":     do(s, "POST", "/api/roles", userHdr, `{"agent_id":"desk/w1:p1","role":"coordinator","main":true}`),
		"launch scope": do(s, "POST", "/api/launch", userHdr, `{"coordinator":true,"new_coordinator":true,"name":"x","kind":"claude","scope":"all"}`),
	} {
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "agent_origin") || !strings.Contains(w.Body.String(), "pid 4242") {
			t.Errorf("%s from an agent's process = %d %s", name, w.Code, w.Body)
		}
	}
	s.connPane = func(*http.Request) ([]string, int) { return []string{"w8:p8"}, 4242 }
	if w := put(userHdr); w.Code != 200 {
		t.Fatalf("from a plain shell = %d %s", w.Code, w.Body)
	}
	// 3. Relayed by Serve from a work host.
	who := &fakeWhoIs{}
	who.set("workbox.tail.example.ts.net")
	s.cfg.WhoIs = who
	l := s.labels.get()
	l.Hosts["workbox"] = SideWork
	if _, err := s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	if w := put(with("X-Forwarded-For", "100.64.0.9")); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "host workbox, which is labelled work") {
		t.Fatalf("from a work host = %d %s", w.Code, w.Body)
	}
	// M6: a work host's request with an X-Forwarded-For Serve did not write
	// (two addresses) is refused, not let through as "no source".
	if w := put(with("X-Forwarded-For", "10.0.0.1, 100.64.0.9")); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Tailscale Serve did not write") {
		t.Fatalf("two X-Forwarded-For addresses = %d %s", w.Code, w.Body)
	}
	who.mu.Lock()
	who.err = errors.New("whois down")
	who.mu.Unlock()
	if w := put(with("X-Forwarded-For", "100.64.0.9")); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "cannot identify") {
		t.Fatalf("WhoIs fails = %d %s", w.Code, w.Body)
	}
	who.set("laptop.tail.example.ts.net")
	if w := put(with("X-Forwarded-For", "100.64.0.9")); w.Code != 200 {
		t.Fatalf("from another host = %d %s", w.Code, w.Body)
	}
}

func TestProcHex(t *testing.T) {
	if got := procHex(netip.MustParseAddrPort("127.0.0.1:8799")); got != "0100007F:225F" {
		t.Errorf("v4 = %s", got)
	}
	if got := procHex(netip.MustParseAddrPort("[::1]:80")); got != "00000000000000000000000001000000:0050" {
		t.Errorf("v6 = %s", got)
	}
}

func TestParentPIDAndPanes(t *testing.T) {
	root := t.TempDir()
	old := procRoot
	procRoot = root
	t.Cleanup(func() { procRoot = old })
	mk := func(pid, ppid, comm, env string) {
		d := filepath.Join(root, pid)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(filepath.Join(d, "stat"), []byte(pid+" ("+comm+") S "+ppid+" 1 1 0"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "environ"), []byte(env), 0o644)
	}
	mk("30", "20", "comebye", "PATH=/bin\x00")                     // the CLI, its pane id dropped
	mk("20", "10", "bash (x) y", "HERDR_PANE_ID=w1:p2\x00X=1\x00") // a shell that claims another pane
	mk("10", "1", "claude", "HERDR_PANE_ID=w3:p1\x00")             // the agent
	if got := parentPID(20); got != 10 {
		t.Fatalf("parentPID = %d", got)
	}
	if got := panesOfProcess(30); !slices.Equal(got, []string{"w1:p2", "w3:p1"}) {
		t.Fatalf("panes = %v", got)
	}
}

// The real thing: a child process started "in pane w7:p7" connects to a test
// server; the server finds the pane from the connection alone, also when the
// child has dropped HERDR_PANE_ID and only its parent has it.
func TestProcConnPaneLive(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	if os.Getenv("SCOPE_HELPER") != "" {
		return
	}
	got := make(chan []string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panes, _ := procConnPane(r)
		got <- panes
	}))
	defer srv.Close()
	for _, mode := range []string{"self", "parent"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestScopeHelperProcess$")
		cmd.Env = append(cleanEnv(), "SCOPE_HELPER="+mode, "SCOPE_URL="+srv.URL, "HERDR_PANE_ID=w7:p7")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: helper: %v %s", mode, err, out)
		}
		select {
		case p := <-got:
			if !slices.Contains(p, "w7:p7") {
				t.Errorf("%s: panes = %v, want w7:p7", mode, p)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: no request", mode)
		}
	}
}

func cleanEnv() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HERDR_") && !strings.HasPrefix(kv, "SCOPE_") {
			out = append(out, kv)
		}
	}
	return out
}

// TestScopeHelperProcess is the child of TestProcConnPaneLive: "self" calls
// the URL; "parent" starts itself again without HERDR_PANE_ID ("child").
func TestScopeHelperProcess(t *testing.T) {
	switch os.Getenv("SCOPE_HELPER") {
	case "self", "child":
		resp, err := http.Get(os.Getenv("SCOPE_URL"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	case "parent":
		cmd := exec.Command(os.Args[0], "-test.run=^TestScopeHelperProcess$")
		cmd.Env = append(cleanEnv(), "SCOPE_HELPER=child", "SCOPE_URL="+os.Getenv("SCOPE_URL"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("child: %v %s", err, out)
		}
	}
}

// ---- the read gate (a read as the user from an agent's pane) ----

func TestOriginGateRefusesAgentPanes(t *testing.T) {
	s := scopeServer(t, "all", true)
	with := func(k, v string) map[string]string {
		h := map[string]string{"Tailscale-User-Login": "me@example.com"}
		if k != "" {
			h[k] = v
		}
		return h
	}
	reads := [][2]string{{"GET", "/api/ledger"}, {"GET", "/api/board"}, {"GET", "/api/todos"}, {"GET", "/api/agents"},
		{"GET", "/api/queue"}, {"GET", "/api/pages"}, {"HEAD", "/api/ledger"}, {"POST", "/api/recall/query"}}
	read := func(m, p string, hdr map[string]string) *httptest.ResponseRecorder {
		body := ""
		if m == "POST" {
			body = `{"op":"list"}`
		}
		return do(s, m, p, hdr, body)
	}
	isOrigin := func(w *httptest.ResponseRecorder) bool {
		return w.Code == http.StatusForbidden && (w.Body.Len() == 0 || strings.Contains(w.Body.String(), "agent_origin"))
	}
	for _, rd := range reads {
		// 1. The CLI's word: --login from an agent's pane.
		if w := read(rd[0], rd[1], with(HeaderAgent, "w2:p1")); !isOrigin(w) {
			t.Errorf("%s %s as the user from agent pane w2:p1 = %d %s", rd[0], rd[1], w.Code, w.Body)
		} else if rd[0] == "GET" && !strings.Contains(w.Body.String(), "drop --login") {
			t.Errorf("%s %s refusal does not say what to do: %s", rd[0], rd[1], w.Body)
		}
		// The user's own shell (a pane with no agent, or none) reads.
		for _, h := range []map[string]string{with(HeaderAgent, "w8:p8"), with("", "")} {
			if w := read(rd[0], rd[1], h); w.Code == http.StatusForbidden {
				t.Errorf("%s %s as the user from a plain shell = %d %s", rd[0], rd[1], w.Code, w.Body)
			}
		}
	}
	// 2. The hub's own look at the connecting process: an agent's child
	// that dropped HERDR_PANE_ID.
	s.connPane = func(*http.Request) ([]string, int) { return []string{"w8:p8", "w1:p1"}, 4242 }
	for _, rd := range reads {
		if w := read(rd[0], rd[1], with("", "")); !isOrigin(w) || (rd[0] == "GET" && !strings.Contains(w.Body.String(), "pid 4242")) {
			t.Errorf("%s %s as the user from an agent's process = %d %s", rd[0], rd[1], w.Code, w.Body)
		}
	}
	// A browser's or fetch's request (Sec-Fetch-Mode) is not scanned: the
	// app on this host's loopback. The pane it names still counts.
	if w := do(s, "GET", "/api/ledger", with("Sec-Fetch-Mode", "cors"), ""); w.Code != 200 {
		t.Errorf("a browser's read was scanned and refused: %d %s", w.Code, w.Body)
	}
	if w := do(s, "PUT", "/api/labels", with("Sec-Fetch-Mode", "cors"), `{}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "pid 4242") {
		t.Errorf("a label write with Sec-Fetch-Mode skipped the scan: %d %s", w.Code, w.Body)
	}
	h := with("Sec-Fetch-Mode", "cors")
	h[HeaderAgent] = "w2:p1"
	if w := do(s, "GET", "/api/ledger", h, ""); w.Code != http.StatusForbidden {
		t.Errorf("a browser-looking read naming an agent pane = %d %s", w.Code, w.Body)
	}
	s.connPane = func(*http.Request) ([]string, int) { return nil, 0 }
	// 3. Serve relaying the app from a work-labelled host still reads (the
	// writes' work-host rule is not the read gate's).
	who := &fakeWhoIs{}
	who.set("workbox.tail.example.ts.net")
	s.cfg.WhoIs = who
	l := s.labels.get()
	l.Hosts["workbox"] = SideWork
	if _, err := s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	if w := do(s, "GET", "/api/ledger", with("X-Forwarded-For", "100.64.0.9"), ""); w.Code != 200 {
		t.Fatalf("the app from a work host reads = %d %s", w.Code, w.Body)
	}
	// The agent role is untouched by it: the agent's own read.
	if w := do(s, "GET", "/api/ledger", agentHdr("w2:p1"), ""); w.Code != 200 {
		t.Fatalf("an agent's own read = %d %s", w.Code, w.Body)
	}
}

func TestWorkSideOnlyHeader(t *testing.T) {
	s := scopeServer(t, "all", true)
	for name, c := range map[string]struct {
		hdr  map[string]string
		want bool
	}{
		"paneless agent token":         {agentHdr(""), true},
		"a pane that runs no agent":    {agentHdr("w8:p8"), true},
		"a live agent":                 {agentHdr("w2:p1"), false},
		"the user":                     {userHdr, false},
		"the coordinator (a live one)": {agentHdr("w1:p1"), false},
	} {
		w := do(s, "GET", "/api/ledger", c.hdr, "")
		if got := w.Header().Get(HeaderWorkSideOnly) == "1"; got != c.want || w.Code != 200 {
			t.Errorf("%s: header %v (want %v), code %d", name, got, c.want, w.Code)
		}
	}
	// No labels: nothing is cut, so nothing is said.
	s2 := scopeServer(t, "", false)
	if w := do(s2, "GET", "/api/ledger", agentHdr(""), ""); w.Header().Get(HeaderWorkSideOnly) != "" {
		t.Errorf("without labels the header is set")
	}
}

// The user-only writes taken with --login: park, resume, restart, queue
// --release, peer, sign-in, launch and the rest. From an agent's pane, or a
// process started in one, each is agent_origin before its handler runs;
// from the user's own shell the handler decides.
func TestOriginGateRefusesUserWrites(t *testing.T) {
	s := scopeServer(t, "all", true)
	user := func(k, v string) map[string]string {
		h := map[string]string{"Tailscale-User-Login": "me@example.com"}
		if k != "" {
			h[k] = v
		}
		return h
	}
	writes := []struct{ m, p, body string }{
		{"POST", "/api/park", `{"agent":"w2:p1"}`},
		{"POST", "/api/resume", `{"id":"x"}`},
		{"POST", "/api/restart", `{"agent":"w2:p1"}`},
		{"POST", "/api/restart/bulk", `{"kind":"claude","dry_run":true}`},
		{"POST", "/api/queue/q0123456789/release", `{}`},
		{"POST", "/api/peers", `{"name":"x","urls":["https://x.example.ts.net"]}`},
		{"DELETE", "/api/peers/x", ``},
		{"POST", "/api/signin", `{"kind":"claude"}`},
		{"POST", "/api/launch", `{"dir":"/tmp","kind":"claude"}`},
		{"POST", "/api/agents/w2:p1/keys", `{"keys":["esc"]}`},
		{"POST", "/api/agents/w2:p1/prompt", `{"text":"hi"}`},
		{"POST", "/api/todos", `{"question":"q?"}`},
		{"PUT", "/api/settings", `{}`},
	}
	for _, wr := range writes {
		w := do(s, wr.m, wr.p, user(HeaderAgent, "w2:p1"), wr.body)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "agent_origin") || !strings.Contains(w.Body.String(), "must not act as the user") {
			t.Errorf("%s %s as the user from agent pane w2:p1 = %d %s", wr.m, wr.p, w.Code, w.Body)
		}
		if w := do(s, wr.m, wr.p, user(HeaderAgent, "w8:p8"), wr.body); strings.Contains(w.Body.String(), "agent_origin") {
			t.Errorf("%s %s as the user from a plain pane = %d %s", wr.m, wr.p, w.Code, w.Body)
		}
	}
	s.connPane = func(*http.Request) ([]string, int) { return []string{"w1:p1"}, 4242 }
	for _, wr := range writes {
		if w := do(s, wr.m, wr.p, user("", ""), wr.body); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "pid 4242") {
			t.Errorf("%s %s as the user from an agent's process = %d %s", wr.m, wr.p, w.Code, w.Body)
		}
	}
}
