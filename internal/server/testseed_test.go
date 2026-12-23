package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

func seedBody(t *testing.T) string {
	t.Helper()
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d).UTC() }
	var req SeedRequest
	req.Plan.Title, req.Plan.Size, req.Plan.Created = "Frost warning", 2, ago(30*time.Hour)
	req.Entries = []SeedEntry{
		{Key: "planner", Role: "planner", Pane: "wQ1:p1", Entry: ledger.Entry{Repo: "/r", RepoName: "orchard", Kind: "claude", Model: "opus", Branch: "plan/frost", AgentName: "planner", Status: ledger.Finished, Brief: "plan it"}, Report: "planned", ReportAt: ago(29 * time.Hour)},
		{Key: "coord", Role: "coordinator", Pane: "wQ1:p2", Entry: ledger.Entry{Repo: "/r", RepoName: "orchard", AgentName: "coord", Brief: "coordinate"}},
		{Key: "s1", Role: "member", Pane: "wQ1:p3", Entry: ledger.Entry{Repo: "/r", RepoName: "orchard", Branch: "feat/frost-api", Slice: "S1", AgentName: "frost-api", Status: ledger.Finished, CreatedAt: ago(26 * time.Hour), Brief: "s1"}, Report: "S1 done: tests pass", ReportAt: ago(3 * time.Hour)},
		{Key: "s2", Role: "member", Pane: "wQ1:p4", Entry: ledger.Entry{Repo: "/r", RepoName: "orchard", Branch: "feat/frost-ui", Slice: "S2", AgentName: "frost-ui", Brief: "s2", CreatedAt: ago(25 * time.Hour)}},
	}
	req.Todos = []SeedTodo{{Key: "q", Todo: todo.Todo{Question: "Which colour?", Options: []todo.TodoOption{{Label: "Blue"}, {Label: "White"}}}, By: "s2", Waiting: "s2", Created: ago(20 * time.Hour)}}
	b, _ := json.Marshal(req)
	return string(b)
}

// The seed fills a throwaway hub in test mode with a plan in the middle of building, back-dated, and no other hub.
func TestSeedFillsAThrowawayTestModeHub(t *testing.T) {
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), TestMode: true, Throwaway: t.TempDir()}, nil, nil)
	w := do(s, "POST", "/api/test/seed", map[string]string{"Tailscale-User-Login": "me@example.com"}, seedBody(t))
	if w.Code != 200 {
		t.Fatalf("seed: %d %s", w.Code, w.Body)
	}
	var res SeedResult
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	p, ok := s.ledger.GetPlan(res.Plan)
	if !ok || p.Planner != res.Entries["planner"].ID || p.ReplyTo == nil || p.ReplyTo.AgentID != "desk/wQ1:p2" || len(p.Sets) != 0 {
		t.Fatalf("plan: %+v", p)
	}
	if age := time.Since(p.CreatedAt); age < 29*time.Hour {
		t.Errorf("the plan is not back-dated: %v", age)
	}
	ms := s.ledger.Members(res.Plan)
	if len(ms) != 2 {
		t.Fatalf("members: %+v", ms)
	}
	s1, _ := s.ledger.Get(res.Entries["s1"].ID)
	if s1.Status != ledger.Finished || s1.FinalReport != "S1 done: tests pass" || s1.FinishedAt == nil || time.Since(*s1.FinishedAt) < 2*time.Hour || s1.AgentID != "desk/wQ1:p3" {
		t.Errorf("S1: %+v", s1)
	}
	if s2, _ := s.ledger.Get(res.Entries["s2"].ID); s2.Status != ledger.Running || time.Since(s2.CreatedAt) < 24*time.Hour {
		t.Errorf("S2: %+v", s2)
	}
	q, ok := s.todos.Get(res.Todos["q"])
	if !ok || q.Waiting == nil || q.Waiting.ID != "desk/wQ1:p4" || time.Since(q.CreatedAt) < 19*time.Hour || q.CreatedByID != "desk/wQ1:p4" {
		t.Errorf("to-do: %+v", q)
	}
}

// Any other hub refuses it: one that is not in test mode, one that is not a throwaway, and the agent role.
func TestSeedIsRefusedOutsideAThrowawayTestModeHub(t *testing.T) {
	for _, c := range []struct {
		name      string
		test      bool
		throwaway string
	}{
		{"a real hub", false, ""},
		{"test mode, not a throwaway", true, ""},
		{"a throwaway, not in test mode", false, "/tmp/x"},
	} {
		s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), TestMode: c.test, Throwaway: c.throwaway}, nil, nil)
		for _, path := range []string{"/api/test/seed", "/api/test/tell", "/api/test/todo"} {
			w := do(s, "POST", path, map[string]string{"Tailscale-User-Login": "me@example.com"}, seedBody(t))
			if w.Code != 403 || !strings.Contains(w.Body.String(), "not_a_throwaway") {
				t.Errorf("%s, %s: %d %s", c.name, path, w.Code, w.Body)
			}
		}
		if n := len(s.ledger.Plans()) + len(s.todos.List("")); n != 0 {
			t.Errorf("%s: the refused seed left %d records", c.name, n)
		}
	}
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), TestMode: true, Throwaway: t.TempDir(), AgentToken: testToken}, nil, nil)
	w := do(s, "POST", "/api/test/seed", map[string]string{HeaderAgentToken: testToken, HeaderAgent: "w1:p1"}, seedBody(t))
	if w.Code != 403 || !strings.Contains(w.Body.String(), "agent_forbidden") {
		t.Errorf("an agent seeded a throwaway hub: %d %s", w.Code, w.Body)
	}
}

// POST /api/test/todo files a to-do as if by an agent that has started since the seed: a plain question, or a decision
// set that joins the plan.
func TestTestTodoFilesAsTheAgent(t *testing.T) {
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), TestMode: true, Throwaway: t.TempDir()}, nil, nil)
	hdr := map[string]string{"Tailscale-User-Login": "me@example.com"}
	w := do(s, "POST", "/api/test/todo", hdr, `{"agent_id":"desk/w9:p1","name":"shepherd-x","todo":{"question":"Pause the job?","options":[{"label":"Pause"},{"label":"Keep"}]},"created":"2026-01-02T03:04:05Z"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id"`) {
		t.Fatalf("file: %d %s", w.Code, w.Body)
	}
	var out struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	it, ok := s.todos.Get(out.ID)
	if !ok || it.Question != "Pause the job?" || it.Waiting == nil || it.Waiting.Name != "shepherd-x" || it.Kind != "decision" || it.CreatedAt.Year() != 2026 {
		t.Errorf("the to-do: %+v", it)
	}
	if w := do(s, "POST", "/api/test/todo", hdr, `{"name":"x","todo":{"question":"q"}}`); w.Code != 400 {
		t.Errorf("no agent id: %d", w.Code)
	}
}

// A made-up world's repository has no GitHub origin, so the hub said its linked issue was not the plan's own, and a
// shepherd on a quiet pass filed a to-do about it: marked as asking the user for nothing. A seed can have the hub leave
// the issue alone without saying so; without the flag it says it.
func TestSeedCanLeaveAMadeUpIssueAloneQuietly(t *testing.T) {
	for _, quiet := range []bool{true, false} {
		s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), TestMode: true, Throwaway: t.TempDir()}, nil, nil)
		var req SeedRequest
		if err := json.Unmarshal([]byte(seedBody(t)), &req); err != nil {
			t.Fatal(err)
		}
		req.Plan.Issue, req.Plan.QuietIssue = "https://github.com/example-org/orchard/issues/7", quiet
		req.Plan.Slices = []ledger.Slice{{ID: "S1", Title: "one"}, {ID: "S2", Title: "two"}}
		res, err := s.seed(req)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.ledger.UpdatePlan(res.Plan, func(p *ledger.Plan) error {
			p.Sync().Managed = true // as submitting the set does, with the slices approved
			at := time.Now()
			p.ApprovedAt, p.Approved = &at, []string{"S1", "S2"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		s.syncPlanIssue(t.Context(), res.Plan)
		p, _ := s.ledger.GetPlan(res.Plan)
		if said := p.IssueSync != nil && len(p.IssueSync.Notes) > 0; said == quiet {
			t.Errorf("quiet %v: notes %+v", quiet, p.IssueSync)
		}
	}
}
