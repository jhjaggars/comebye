package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// Regression tests for the coordinator scope review (the hardening branch):
// each fails on the code before it and passes after.

// H1: a scoped coordinator reads another coordinator (its screen,
// transcript, git state) only when its reach contains that one's. Prompting
// it stays allowed.
func TestHardenH1CoordinatorReads(t *testing.T) {
	s := scopeServer(t, "work", true)
	if err := s.recordRole("desk/w2:p1", agentNamed(t, s, "w2:p1").Name, RoleCoordinator, "me", ScopeAll()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/agents/w2:p1/output", "/api/agents/w2:p1/transcript", "/api/inspect?agent=desk/w2:p1"} {
		w := do(s, "GET", path, agentHdr("w1:p1"), "")
		if !refusedFor(w.Code, w.Body.String(), "out_of_scope") || !strings.Contains(w.Body.String(), "coordinator home") {
			t.Errorf("work coordinator reads an all coordinator: %s = %d %s", path, w.Code, w.Body)
		}
	}
	if w := do(s, "POST", "/api/agents/w2:p1/prompt", agentHdr("w1:p1"), `{"text":"hello"}`); scopeRefused(w.Body.String()) {
		t.Errorf("prompting another coordinator refused: %s", w.Body)
	}
	// Its non-prompt writes need the same reach (a model switch).
	if w := do(s, "POST", "/api/agents/w2:p1/model", agentHdr("w1:p1"), `{"model":"x"}`); !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("model switch of a wider coordinator = %d %s", w.Code, w.Body)
	}
	// The all coordinator reads the work one.
	if w := do(s, "GET", "/api/agents/w1:p1/output", agentHdr("w2:p1"), ""); scopeRefused(w.Body.String()) {
		t.Errorf("all coordinator refused reading a work one: %s", w.Body)
	}
	// Two coordinators of the same scope read each other.
	if err := s.roles.setScope("desk/w2:p1", &Scope{Sides: []Side{SideWork}}); err != nil {
		t.Fatal(err)
	}
	if w := do(s, "GET", "/api/agents/w2:p1/output", agentHdr("w1:p1"), ""); strings.Contains(w.Body.String(), "out_of_scope") {
		t.Errorf("same-scope coordinator read refused: %s", w.Body)
	}
}

// H2: removing a coordinator's role does not lift the scope of the agent
// still running in its pane.
func TestHardenH2RemovedCoordinatorKeepsCeiling(t *testing.T) {
	s := scopeServer(t, "work", true)
	before := do(s, "GET", "/api/agents/w2:p1/output", agentHdr("w1:p1"), "")
	if !refusedFor(before.Code, before.Body.String(), "out_of_scope") {
		t.Fatalf("before: %d %s", before.Code, before.Body)
	}
	if w := do(s, "POST", "/api/roles", userHdr, `{"agent_id":"desk/w1:p1","role":""}`); w.Code != 200 {
		t.Fatalf("remove role = %d %s", w.Code, w.Body)
	}
	for name, call := range sideRoutes(s) {
		code, body := call()
		if !refusedFor(code, body, "out_of_scope") {
			t.Errorf("removed coordinator: %s = %d %s, want out_of_scope", name, code, body)
		}
	}
	w := do(s, "GET", "/api/agents", agentHdr("w1:p1"), "")
	if strings.Contains(w.Body.String(), `"w2:p1"`) && strings.Contains(w.Body.String(), "home-proj") {
		t.Errorf("removed coordinator lists the out-of-scope agent's project: %s", w.Body)
	}
	// A removed coordinator with no scope is read-only.
	s = scopeServer(t, "read-only", true)
	if w := do(s, "POST", "/api/roles", userHdr, `{"agent_id":"desk/w1:p1","role":""}`); w.Code != 200 {
		t.Fatalf("remove role = %d %s", w.Code, w.Body)
	}
	if code, body := sideRoutes(s)["prompt"](); !refusedFor(code, body, "out_of_scope") || !strings.Contains(body, "removed") {
		t.Errorf("removed read-only coordinator prompts = %d %s", code, body)
	}
}

// H2: the ceiling is tied to the session the pane ran when it was removed.
func TestHardenH2SessionBound(t *testing.T) {
	rc := retiredCoord{Session: "s1"}
	a := herdr.AgentInfo{AgentSession: &herdr.AgentSessionInfo{Value: "s1"}}
	if !rc.sameSession(a) {
		t.Error("same session not matched")
	}
	a.AgentSession.Value = "s2"
	if rc.sameSession(a) {
		t.Error("a new session in the pane still held")
	}
	if !(retiredCoord{}).sameSession(a) || !rc.sameSession(herdr.AgentInfo{}) {
		t.Error("an unknown session must fail closed")
	}
}

// H3: a worker of a coordinator the user removed, with no scope, keeps a
// ceiling (its own handoff's project).
func TestHardenH3WorkerOfRemovedReadOnly(t *testing.T) {
	s := scopeServer(t, "read-only", true)
	if _, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "home-proj", Branch: "feat/h", AgentID: "desk/w2:p1", PaneID: "w2:p1", Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.removeCoordinator(t.Context(), "desk/w1:p1", "me"); err != nil {
		t.Fatal(err)
	}
	h, ok := s.scopeOf(agentNamed(t, s, "w2:p1"))
	if !ok || h.scope.empty() || !h.scope.covers(s.labels.get(), "home-proj") || h.scope.covers(s.labels.get(), "work-proj") {
		t.Fatalf("worker ceiling = %+v %v", h.scope, ok)
	}
}

// H5: an agent-token request the hub cannot match to a live agent fails
// closed: reads as a work-side agent, writes only a prompt to a coordinator.
func TestHardenH5UnknownCaller(t *testing.T) {
	s := scopeServer(t, "all", true)
	for _, pane := range []string{"", "w99:p9"} {
		hdr := agentHdr(pane)
		if w := do(s, "GET", "/api/agents/w2:p1/output", hdr, ""); w.Code != 403 {
			t.Errorf("pane %q reads a personal agent = %d %s", pane, w.Code, w.Body)
		}
		if w := do(s, "POST", "/api/agents/w2:p1/prompt", hdr, `{"text":"hello"}`); !refusedFor(w.Code, w.Body.String(), "unknown_caller") {
			t.Errorf("pane %q prompts an agent = %d %s", pane, w.Code, w.Body)
		}
		if w := do(s, "POST", "/api/queue", hdr, `{"agent":"desk/w2:p1","text":"later"}`); !refusedFor(w.Code, w.Body.String(), "unknown_caller") {
			t.Errorf("pane %q queues to an agent = %d %s", pane, w.Code, w.Body)
		}
		// The steward stage's prompt to the coordinator still goes.
		if w := do(s, "POST", "/api/queue", hdr, `{"agent":"desk/w1:p1","text":"Steward check"}`); w.Code/100 != 2 {
			t.Errorf("pane %q queues to the coordinator = %d %s", pane, w.Code, w.Body)
		}
		w := do(s, "GET", "/api/agents", hdr, "")
		var v struct {
			Agents []herdr.AgentInfo `json:"agents"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		for _, a := range v.Agents {
			if a.PaneID == "w2:p1" && a.CWD != "" {
				t.Errorf("pane %q sees the personal agent's details: %+v", pane, a)
			}
		}
	}
	// No labels: scope is off, nothing changes.
	s = scopeServer(t, "", false)
	if w := do(s, "POST", "/api/agents/w2:p1/prompt", agentHdr(""), `{"text":"hello"}`); w.Code == 403 {
		t.Errorf("no labels: paneless prompt refused: %s", w.Body)
	}
}

// H5: a forwarded agent request's host is the node Serve relayed it from
// (WhoIs), not the host it claims.
func TestHardenH5ForwardedHost(t *testing.T) {
	s, _, _ := coordServer(t)
	req := func(xff ...string) *http.Request {
		r := httptest.NewRequest("GET", "/api/agents", nil)
		r.Header.Set(HeaderForwarded, "1")
		r.Header.Set(HeaderAgentHost, "desk")
		for _, v := range xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		return r
	}
	if got := s.forwardedHost(req("100.64.0.9")); got != "desk" {
		t.Errorf("no WhoIs: host = %q, want the claimed desk", got)
	}
	who := &fakeWhoIs{}
	who.set("peerbox.example.ts.net")
	s.cfg.WhoIs = who
	if got := s.forwardedHost(req("100.64.0.9")); got != "peerbox" {
		t.Errorf("WhoIs peerbox claiming desk: host = %q", got)
	}
	if got := s.forwardedHost(req("10.0.0.1", "100.64.0.9")); got != "" {
		t.Errorf("two X-Forwarded-For values (not from Serve): host = %q", got)
	}
	if got := s.forwardedHost(req()); got != "desk" {
		t.Errorf("loopback (no X-Forwarded-For): host = %q", got)
	}
}

// M2: a held handoff's notices do not go straight to its narrowed (or
// removed) coordinator: they go to one in scope.
func TestHardenM2HeldNoticesRouted(t *testing.T) {
	rg := newChangeRig(t, "all", "work")
	if !rg.s.directOK(refB, "work-proj") {
		t.Fatal("before: B covers work-proj")
	}
	// Narrowed without moving its work (as --hold leaves it).
	if err := rg.s.roles.setScope(refB.AgentID, &Scope{Projects: []string{"home-proj"}}); err != nil {
		t.Fatal(err)
	}
	if rg.s.directOK(refB, "work-proj") {
		t.Fatal("narrowed B still a direct target for work-proj")
	}
	to, err := rg.s.loopNotifyRequester(t.Context(), rg.work, "loopdead/test", "Comebye (hub notice): test")
	if err != nil || to == refB.AgentID || to != refA.AgentID {
		t.Fatalf("loop notice went to %q (%v), want A", to, err)
	}
	// Removed: the same.
	if _, err := rg.s.removeCoordinator(t.Context(), refB.AgentID, "me"); err != nil {
		t.Fatal(err)
	}
	if rg.s.directOK(refB, "home-proj") {
		t.Fatal("a removed coordinator is still a direct target")
	}
}

// M3: a notice about no project goes from the pool only to a coordinator
// with scope all; a plan over several projects goes to its owner only when
// its scope covers each.
func TestHardenM3NoProjectNotices(t *testing.T) {
	r := scopeRig(t, "all", "work")
	// Main (A, all) away: the pool must not hand a no-project notice to B (work).
	if err := r.s.roles.setScope(refA.AgentID, &Scope{Sides: []Side{SidePersonal}}); err != nil {
		t.Fatal(err)
	}
	if rt := r.s.poolRoute(""); rt.Agent != nil {
		t.Fatalf("no-project notice went to %s with nobody at scope all", rt.Agent.ID)
	}
	found := false
	for _, it := range r.s.todos.List("") {
		found = found || strings.Contains(it.Question, "No coordinator has scope all")
	}
	if !found {
		t.Error("no to-do for the waiting no-project notices")
	}
	if err := r.s.roles.setScope(refA.AgentID, ScopeAll()); err != nil {
		t.Fatal(err)
	}
	if rt := r.s.poolRoute(""); rt.Agent == nil || rt.Agent.ID != refA.AgentID {
		t.Fatalf("scope all main = %+v", rt)
	}
	// A plan over home-proj and work-proj: B (work) does not cover it.
	both := "home-proj" + projectSep + "work-proj"
	if r.s.coordCovers(r.s.labels.get(), refB.AgentID, refB.Name, both) || r.s.directOK(refB, both) {
		t.Error("B (work) covers a plan over a personal and a work project")
	}
	if rt := r.s.routeCoordinator(refB, both); rt.Agent != nil && rt.Agent.ID == refB.AgentID {
		t.Error("plan notice routed to B")
	}
	if !r.s.coordCovers(r.s.labels.get(), refB.AgentID, refB.Name, "work-proj") {
		t.Error("B does not cover work-proj")
	}
}

// M4: cancelling a queued prompt is checked like reading and sending it.
func TestHardenM4QueueCancelScope(t *testing.T) {
	s := scopeServer(t, "work", true)
	// The target can take a prompt, so the queue starts delivering it at
	// once: hold that delivery until the test ends, so the prompt is still
	// pending when it is cancelled (on a loaded runner the delivery came
	// first and the user's cancel found nothing to cancel).
	held := make(chan struct{})
	t.Cleanup(func() { close(held) })
	s.pq.send = func(ctx context.Context, _ herdr.AgentInfo, _ string) error {
		select {
		case <-held:
		case <-ctx.Done():
		}
		return nil
	}
	w := do(s, "POST", "/api/queue", userHdr, `{"agent":"desk/w2:p1","text":"personal note"}`)
	var v struct {
		Queued QueuedPrompt `json:"queued"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.Queued.ID == "" {
		t.Fatalf("queue = %d %s", w.Code, w.Body)
	}
	w = do(s, "DELETE", "/api/queue/"+v.Queued.ID, agentHdr("w1:p1"), "")
	if w.Code != 404 || strings.Contains(w.Body.String(), "personal note") {
		t.Fatalf("out-of-scope cancel = %d %s", w.Code, w.Body)
	}
	if w := do(s, "DELETE", "/api/queue/"+v.Queued.ID, userHdr, ""); w.Code != 200 {
		t.Fatalf("the user's cancel = %d %s", w.Code, w.Body)
	}
}

// M5: show (pin or clear) and deliveries on an agent out of scope are refused.
func TestHardenM5ShowDeliverScope(t *testing.T) {
	s := scopeServer(t, "work", true)
	if w := do(s, "POST", "/api/show", agentHdr("w1:p1"), `{"agent_id":"desk/w2:p1","clear":true}`); !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("show clear out of scope = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/show", agentHdr("w1:p1"), `{"agent_id":"desk/w2:p1","path":"README.md"}`); !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("show pin out of scope = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/deliveries", agentHdr("w1:p1"), `{"agent_id":"desk/w2:p1","pages":["pg_0123456789"]}`); !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("deliver out of scope = %d %s", w.Code, w.Body)
	}
	// Its own pin is its own.
	if w := do(s, "POST", "/api/show", agentHdr("w1:p1"), `{"agent_id":"desk/w1:p1","clear":true}`); w.Code != 200 {
		t.Errorf("own show clear = %d %s", w.Code, w.Body)
	}
}

// L4: unreadable roles fail closed: while labels exist every agent is
// read-only, until a role write saves the file again.
func TestHardenL4RolesUnreadable(t *testing.T) {
	s := scopeServer(t, "all", true)
	if code, body := sideRoutes(s)["prompt"](); refusedFor(code, body, "roles_unreadable") {
		t.Fatalf("before: %s", body)
	}
	s.roles.mu.Lock()
	s.roles.broken = true
	s.roles.mu.Unlock()
	if code, body := sideRoutes(s)["prompt"](); !refusedFor(code, body, "roles_unreadable") {
		t.Errorf("broken roles: prompt = %d %s", code, body)
	}
	if code, body := sideRoutes(s)["output"](); refusedFor(code, body, "roles_unreadable") {
		t.Errorf("broken roles: a read refused: %s", body)
	}
	if err := s.roles.setScope("desk/w1:p1", ScopeAll()); err != nil {
		t.Fatal(err)
	}
	if code, body := sideRoutes(s)["prompt"](); refusedFor(code, body, "roles_unreadable") {
		t.Errorf("after a save: %s", body)
	}
	// A roles-retired.json that does not parse sets it too.
	dir := t.TempDir()
	st := &roleStore{path: dir + "/roles.json", data: map[string]Role{}}
	if err := os.WriteFile(dir+"/roles-retired.json", []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !st.unreadable() {
		t.Error("a broken roles-retired.json is not unreadable")
	}
}

// L2: a Page cannot be filed onto a handoff the caller may not read.
func TestHardenL2PageOnOtherHandoff(t *testing.T) {
	s := scopeServer(t, "work", true)
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "home-proj", Branch: "feat/h", AgentID: "desk/w2:p1", PaneID: "w2:p1", Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	w := do(s, "POST", "/api/pages", agentHdr("w1:p1"), `{"title":"x","body":"# x","kind":"md","handoff":"`+e.ID+`"}`)
	if !refusedFor(w.Code, w.Body.String(), "out_of_scope") {
		t.Errorf("page onto an out-of-scope handoff = %d %s", w.Code, w.Body)
	}
}
