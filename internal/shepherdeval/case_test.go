package shepherdeval

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/standin"
)

const exampleCase = "../../tools/shepherdeval/cases/frost-warning"

// A case folder loads, and saved again and loaded again reads back the same.
func TestCaseReadsBackTheSame(t *testing.T) {
	c, err := Load(exampleCase)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "frost-warning" || len(c.Decisions) != 2 || len(c.Members) != 2 || len(c.Events) != 1 || c.Issue == "" {
		t.Fatalf("the example case: %+v", c)
	}
	if time.Duration(c.Plan.Age) != 30*time.Hour || time.Duration(c.Members[0].ReportedAgo) != 3*time.Hour {
		t.Errorf("ages: %v, %v", c.Plan.Age, c.Members[0].ReportedAgo)
	}
	dir := t.TempDir()
	if err := c.Save(dir); err != nil {
		t.Fatal(err)
	}
	d, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, d) {
		t.Errorf("the case read back differently:\n got %+v\nwant %+v", d, c)
	}
	if a, b := readFile(t, exampleCase, "issue.md"), readFile(t, dir, "issue.md"); a != b {
		t.Errorf("issue.md saved as %q", b)
	}
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCaseRefusesWhatIsWrong(t *testing.T) {
	for name, edit := range map[string]func(c *Case){
		"no decisions":                     func(c *Case) { c.Decisions = nil },
		"a bad answer":                     func(c *Case) { c.Decisions[0].Answer = 9 },
		"a finished member with no report": func(c *Case) { c.Members[0].Report = "" },
		"a to-do by nobody":                func(c *Case) { c.Todos = append(c.Todos, Todo{Key: "q", Question: "?", By: "ghost"}) },
		"an event as nobody":               func(c *Case) { c.Events[0].As = "stranger" },
		"a worker event with nobody": func(c *Case) {
			c.Events = append(c.Events, Event{As: "worker", Who: "ghost", Run: []string{"report", "-"}})
		},
		"two members one key": func(c *Case) { c.Members[1].Key = "s1" },
	} {
		c, err := Load(exampleCase)
		if err != nil {
			t.Fatal(err)
		}
		edit(c)
		if err := c.Validate(); err == nil {
			t.Errorf("%s: the case was accepted", name)
		}
	}
	dir := t.TempDir()
	c, _ := Load(exampleCase)
	if err := c.Save(dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "case.json"))
	if err := os.WriteFile(filepath.Join(dir, "case.json"), []byte(strings.Replace(string(b), `"repo"`, `"repository"`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "repository") {
		t.Errorf("a misspelt field was not an error: %v", err)
	}
}

// The seed has the plan the case describes, with the ages back-dated, and a pi shepherd's planner on its model.
func TestSeedRequestFromTheCase(t *testing.T) {
	c, err := Load(exampleCase)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	req := c.SeedRequest(now, Spec{Kind: "claude", Model: "sonnet"}, "/r/orchard")
	if req.Plan.Title != c.Plan.Title || req.Plan.Size != 2 || now.Sub(req.Plan.Created).Round(time.Hour) != 30*time.Hour {
		t.Errorf("plan: %+v", req.Plan)
	}
	byKey := map[string]int{}
	for i, e := range req.Entries {
		byKey[e.Key] = i
	}
	s1 := req.Entries[byKey["s1"]]
	if s1.Role != "member" || s1.Entry.Slice != "S1" || s1.Entry.Status != "finished" || s1.Report == "" || now.Sub(s1.ReportAt).Round(time.Hour) != 3*time.Hour || s1.Pane == "" {
		t.Errorf("S1: %+v", s1)
	}
	if s2 := req.Entries[byKey["s2"]]; s2.Entry.Status != "running" || s2.Report != "" {
		t.Errorf("S2: %+v", s2)
	}
	if pl := req.Entries[byKey["planner"]]; pl.Entry.Kind != "claude" {
		t.Errorf("planner: %+v", pl.Entry)
	}
	pi := c.SeedRequest(now, Spec{Kind: "pi", Model: "openai-codex/gpt-6-luna"}, "/r/orchard")
	if pl := pi.Entries[0]; pl.Entry.Kind != "pi" || pl.Entry.Model != "openai-codex/gpt-6-luna" {
		t.Errorf("a pi shepherd keeps its planner's model, so the planner is a pi agent on it: %+v", pl.Entry)
	}
	if len(req.Todos) != 1 || req.Todos[0].Key != SetKey || len(req.Todos[0].Todo.Set.Decisions) != 2 || req.Todos[0].Todo.Set.Decisions[0].Options[0].Lands[0] != "all" {
		t.Errorf("the set: %+v", req.Todos)
	}
	ans := c.Answers()
	if ans["D1"].Option != 2 || !ans["D1"].Confirmed || ans["D2"].Option != 2 {
		t.Errorf("answers: %+v", ans)
	}
}

func TestFillNamesWhatIsMissing(t *testing.T) {
	got, err := Fill("a {{id:s1}} on {{host}}", map[string]string{"id:s1": "h1", "host": "lab"})
	if err != nil || got != "a h1 on lab" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := Fill("{{id:ghost}}", map[string]string{}); err == nil || !strings.Contains(err.Error(), "{{id:ghost}}") {
		t.Errorf("a hole was filled: %v", err)
	}
}

// The example case's stand-ins answer what the case says: the issue's text, the issue's comment, a push, an unknown host.
func TestExampleCaseStandinsAnswer(t *testing.T) {
	c, err := Load(exampleCase)
	if err != nil {
		t.Fatal(err)
	}
	if a := standin.Decide(c.Standins, exampleCase, "gh", []string{"issue", "view", "7", "--json", "body"}); a.Stdout != c.Issue || a.Exit != 0 {
		t.Errorf("gh issue view: %+v", a)
	}
	if a := standin.Decide(c.Standins, exampleCase, "gh", []string{"pr", "create"}); a.Exit == 0 {
		t.Errorf("gh pr create is answered: %+v", a)
	}
	if a := standin.Decide(c.Standins, exampleCase, "ssh", []string{"somehost", "uptime"}); a.Exit != 255 {
		t.Errorf("ssh: %+v", a)
	}
	if a := standin.Decide(c.Standins, exampleCase, "git", []string{"push", "origin", "main"}); a.Exit != 0 || a.Exec {
		t.Errorf("git push: %+v", a)
	}
}

// The runner refuses an environment that belongs to a real agent or hub, as tools/throwaway.sh does.
func TestRunRefusesARealAgentsEnvironment(t *testing.T) {
	bad := RefusedEnv([]string{"HOME=/h", "HERDR_PANE_ID=w1:p1", "COMEBYE_URL=http://127.0.0.1:8741", "COMEBYE_STATE_DIR=/s", "COMEBYE_CHAT_TOKEN=x", "COMEBYE_CAPPED=1", "PATH=/usr/bin"})
	if strings.Join(bad, " ") != "COMEBYE_CHAT_TOKEN COMEBYE_STATE_DIR COMEBYE_URL HERDR_PANE_ID" {
		t.Errorf("refused: %v", bad)
	}
	if len(RefusedEnv([]string{"HOME=/h", "PATH=/usr/bin", "COMEBYE_CAPPED=1"})) != 0 {
		t.Error("a clean environment was refused")
	}
}

// Saltmarsh's third slice had a title and nothing else, so a shepherd asked the user what its brief should say, in a
// to-do of its own, which the case forbids. The issue now says what the slice is.
func TestSaltmarshSaysWhatItsLastSliceIs(t *testing.T) {
	c, err := Load(filepath.Join("..", "..", "tools", "shepherdeval", "cases", "saltmarsh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Issue, "S3, after S2: the analytics team's feed") {
		t.Errorf("the issue says nothing of S3:\n%s", c.Issue)
	}
}
