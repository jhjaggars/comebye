package server

import (
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// The rule under test: a plan, and a handoff, act only for their owner, a
// recorded coordinator or the user. coordServer's fleet on host desk has
// w1:p1 and w2:p1; neither is a coordinator until a test records it.

func ownedPlan(t *testing.T, s *Server, owner string) ledger.Plan {
	t.Helper()
	p := ledger.Plan{Title: "owned", Size: 2, Page: "pg_original"}
	if owner != "" {
		p.ReplyTo = &ledger.Ref{AgentID: owner}
	}
	got, err := s.ledger.AddPlan(p)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func recordCoordinator(t *testing.T, s *Server, id, name string) {
	t.Helper()
	if err := s.roles.set(id, Role{Role: RoleCoordinator, Name: name, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

func planPage(s *Server, id string) string {
	p, _ := s.ledger.GetPlan(id)
	return p.Page
}

func TestPlanPageIsFiledOnlyByItsOwnerPlannerCoordinatorOrUser(t *testing.T) {
	s, _, _ := coordServer(t)
	p := ownedPlan(t, s, "desk/w1:p1")
	publish := func(hdr map[string]string, extra map[string]any) (int, string) {
		m := map[string]any{"body": "# the plan"}
		for k, v := range extra {
			m[k] = v
		}
		w := do(s, "POST", "/api/pages", hdr, pubJSON(m))
		return w.Code, w.Body.String()
	}

	// Another agent, and an agent-role caller with no pane, are refused.
	for name, hdr := range map[string]map[string]string{"another agent": agentHdr("w2:p1"), "no pane": agentHdr("")} {
		if code, body := publish(hdr, map[string]any{"plan": p.ID}); code != 403 || !strings.Contains(body, "not_plan_owner") {
			t.Fatalf("%s: publish --plan = %d %s", name, code, body)
		}
		if got := planPage(s, p.ID); got != "pg_original" {
			t.Fatalf("%s: the plan's Page changed to %s", name, got)
		}
	}
	// Its owner, and the user, may.
	if code, body := publish(agentHdr("w1:p1"), map[string]any{"plan": p.ID}); code != 201 || planPage(s, p.ID) == "pg_original" {
		t.Fatalf("owner: publish --plan = %d %s, page %s", code, body, planPage(s, p.ID))
	}
	if code, body := publish(userHdr, map[string]any{"plan": p.ID}); code != 201 {
		t.Fatalf("user: publish --plan = %d %s", code, body)
	}

	// The planner may file its plan's Page.
	planner, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "plan/x", AgentID: "desk/w2:p1", Status: ledger.Running})
	s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { q.Planner = planner.ID; return nil })
	if code, body := publish(agentHdr("w2:p1"), map[string]any{"plan": p.ID}); code != 201 {
		t.Fatalf("planner: publish --plan = %d %s", code, body)
	}

	// A plan with no agent owner (the user's) is a coordinator's or the user's.
	q := ownedPlan(t, s, "")
	if code, body := publish(agentHdr("w2:p1"), map[string]any{"plan": q.ID}); code != 403 || !strings.Contains(body, "not_plan_owner") {
		t.Fatalf("another agent on the user's plan = %d %s", code, body)
	}
	recordCoordinator(t, s, "desk/w2:p1", "home")
	if code, body := publish(agentHdr("w2:p1"), map[string]any{"plan": q.ID}); code != 201 {
		t.Fatalf("coordinator on the user's plan = %d %s", code, body)
	}
}

func TestSettledPlanKeepsItsPageAgainstAgents(t *testing.T) {
	s, _, _ := coordServer(t)
	p := ownedPlan(t, s, "desk/w1:p1")
	s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { q.Outcome = ledger.PlanDone; return nil })
	w := do(s, "POST", "/api/pages", agentHdr("w1:p1"), pubJSON(map[string]any{"body": "# later", "plan": p.ID}))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "plan_page_fixed") || planPage(s, p.ID) != "pg_original" {
		t.Fatalf("owner on a settled plan = %d %s, page %s", w.Code, w.Body, planPage(s, p.ID))
	}
	if w := do(s, "POST", "/api/pages", userHdr, pubJSON(map[string]any{"body": "# later", "plan": p.ID})); w.Code != 201 {
		t.Fatalf("user on a settled plan = %d %s", w.Code, w.Body)
	}
}

func TestPlannerPageIsFiledOnlyForThePlannersOwnAgent(t *testing.T) {
	s, _, _ := coordServer(t)
	p, _ := s.ledger.AddPlan(ledger.Plan{Title: "drafting", ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})
	planner, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "plan/x", AgentID: "desk/w9:p1", Status: ledger.Running})
	s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { q.Planner = planner.ID; return nil })
	w := do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"body": "# not mine", "handoff": planner.ID}))
	if w.Code != 201 {
		t.Fatalf("publish = %d %s", w.Code, w.Body)
	}
	if got := planPage(s, p.ID); got != "" {
		t.Fatalf("another agent naming the planner's handoff filed the plan's Page: %s", got)
	}
}

func TestPlanSizeIssueAndCancelAreTheOwnersOrACoordinators(t *testing.T) {
	s, _, _ := coordServer(t)
	p := ownedPlan(t, s, "desk/w1:p1")
	routes := []struct{ path, body string }{
		{"/api/plans/" + p.ID + "/size", `{"size":3}`},
		{"/api/plans/" + p.ID + "/issue", `{"issue":"https://example.com/i/1"}`},
		{"/api/plans/" + p.ID + "/cancel", `{}`},
	}
	for _, rt := range routes {
		for name, hdr := range map[string]map[string]string{"another agent": agentHdr("w2:p1"), "no pane": agentHdr("")} {
			if w := do(s, "POST", rt.path, hdr, rt.body); w.Code != 403 || !strings.Contains(w.Body.String(), "not_plan_owner") {
				t.Fatalf("%s %s = %d %s", name, rt.path, w.Code, w.Body)
			}
		}
	}
	got, _ := s.ledger.GetPlan(p.ID)
	if got.Size != 2 || got.Issue != "" || got.Cancelled != "" {
		t.Fatalf("the plan changed: %+v", got)
	}
	for _, rt := range routes[:2] {
		if w := do(s, "POST", rt.path, agentHdr("w1:p1"), rt.body); w.Code != 200 {
			t.Fatalf("owner %s = %d %s", rt.path, w.Code, w.Body)
		}
	}
	recordCoordinator(t, s, "desk/w2:p1", "home")
	if w := do(s, "POST", routes[2].path, agentHdr("w2:p1"), routes[2].body); w.Code != 200 {
		t.Fatalf("coordinator cancel = %d %s", w.Code, w.Body)
	}
}

func TestHandoffActionsAreTheOwnersOrACoordinators(t *testing.T) {
	s, _, _ := coordServer(t)
	p := ownedPlan(t, s, "desk/w1:p1")
	first, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/first", AgentID: "desk/w8:p1", Status: ledger.Running, PlanID: p.ID, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})
	waiting, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/next", Status: ledger.Waiting, PlanID: p.ID, After: []string{first.ID}})
	running, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/run", AgentID: "desk/w9:p1", Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})

	refused := []struct{ path, body string }{
		{"/api/handoffs/" + waiting.ID + "/release", ``},
		{"/api/handoffs/" + waiting.ID + "/cancel", ``},
		{"/api/handoffs/" + waiting.ID + "/hold", `{"reason":"the shadow period"}`},
		{"/api/handoffs/" + running.ID + "/loop", `{"every":"1h","loop":"run a pass"}`},
		{"/api/handoffs/" + running.ID + "/standing", `{"standing":"watches the PRs"}`},
	}
	for _, rt := range refused {
		for name, hdr := range map[string]map[string]string{"another agent": agentHdr("w2:p1"), "no pane": agentHdr("")} {
			if w := do(s, "POST", rt.path, hdr, rt.body); w.Code != 403 || !strings.Contains(w.Body.String(), "not_handoff_owner") {
				t.Fatalf("%s %s = %d %s", name, rt.path, w.Code, w.Body)
			}
		}
	}
	if g, _ := s.ledger.Get(waiting.ID); g.Status != ledger.Waiting {
		t.Fatalf("waiting handoff = %s", g.Status)
	}
	if g, _ := s.ledger.Get(running.ID); g.Loop != "" || g.Standing != "" {
		t.Fatalf("running handoff = loop %q standing %q", g.Loop, g.Standing)
	}

	// The requester sets a standing role; the plan's owner cancels its member.
	if w := do(s, "POST", "/api/handoffs/"+running.ID+"/standing", agentHdr("w1:p1"), `{"standing":"watches the PRs"}`); w.Code != 200 {
		t.Fatalf("requester standing = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/handoffs/"+waiting.ID+"/cancel", agentHdr("w1:p1"), ``); w.Code != 200 {
		t.Fatalf("plan owner cancel = %d %s", w.Code, w.Body)
	}
	// A coordinator and the user may too.
	recordCoordinator(t, s, "desk/w2:p1", "home")
	if w := do(s, "POST", "/api/handoffs/"+running.ID+"/standing", agentHdr("w2:p1"), `{"clear":true}`); w.Code != 200 {
		t.Fatalf("coordinator standing clear = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/handoffs/"+running.ID+"/loop", userHdr, `{"every":"1h","loop":"run a pass"}`); w.Code != 200 {
		t.Fatalf("user loop = %d %s", w.Code, w.Body)
	}
}

func TestAWorkerSetsItsOwnStandingRole(t *testing.T) {
	s, _, _ := coordServer(t)
	e, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/self", AgentID: "desk/w2:p1", Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})
	if w := do(s, "POST", "/api/handoffs/"+e.ID+"/standing", agentHdr("w2:p1"), `{"standing":"waits on the user's decisions"}`); w.Code != 200 {
		t.Fatalf("self standing = %d %s", w.Code, w.Body)
	}
}

func TestResumingFromTheArchiveIsTheUsers(t *testing.T) {
	s, _, _ := coordServer(t)
	recordCoordinator(t, s, "desk/w1:p1", "coordinator")
	e, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/old", AgentID: "desk/w7:p1", AgentName: "old", Status: ledger.Archived, Archive: &ledger.Archival{From: ledger.Finished, ParkID: "pk_0123456789"}})
	w := do(s, "POST", "/api/archived/restore", agentHdr("w1:p1"), `{"ref":"`+e.ID+`","resume":true}`)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "resume_user_only") {
		t.Fatalf("coordinator restore --resume = %d %s", w.Code, w.Body)
	}
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Archived {
		t.Fatalf("entry = %s, want still archived", g.Status)
	}
	if w := do(s, "POST", "/api/archived/restore", agentHdr("w1:p1"), `{"ref":"`+e.ID+`"}`); w.Code != 200 {
		t.Fatalf("coordinator restore = %d %s", w.Code, w.Body)
	}
}
