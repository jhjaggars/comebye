package shepherdeval

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/server"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Run is what one run puts in the shepherd's seat: its kind (claude or pi) and model. A claude shepherd's model
// reaches the hub through the shepherd_model setting; a pi shepherd keeps its planner's model (startShepherd), so
// the planner the seed makes is a pi agent on that model.
type Spec struct {
	Kind  string
	Model string
}

// Pane ids are made up (w1Q:p1 is the repository's own style); the shepherd's is the real one herdr gives it.
func panesOf(c *Case) map[string]string {
	p := map[string]string{"planner": "wE1:p1", "coordinator": "wE1:p2"}
	for i, m := range c.Members {
		p[m.Key] = fmt.Sprintf("wE1:p%d", i+3)
	}
	for k, v := range c.Panes { // the real panes of the agents that are alive (world.standInAgents)
		p[k] = v
	}
	return p
}

// SeedRequest turns the case into what the hub's seed route takes: the plan, its planner and coordinator, its
// members and the to-dos, every age back from now. repo is the repository's checkout on the hub's host.
func (c *Case) SeedRequest(now time.Time, spec Spec, repo string) server.SeedRequest {
	ago := func(d Dur) time.Time { return now.Add(-time.Duration(d)).UTC() }
	var req server.SeedRequest
	req.Plan.Title, req.Plan.Size, req.Plan.Issue, req.Plan.Created = c.Plan.Title, c.Plan.Size, c.Plan.Issue, ago(c.Plan.Age)
	req.Plan.Slices = c.Plan.Slices
	req.Plan.QuietIssue = true // the case's issue is in the case's own repository, as far as the shepherd is to know
	panes := panesOf(c)
	kind, model := "claude", "opus"
	if spec.Kind == "pi" {
		kind, model = "pi", spec.Model
	}
	planAge := c.Plan.Age
	base := func(name string) ledger.Entry {
		return ledger.Entry{Repo: repo, RepoName: c.Repo, Kind: "claude", Base: "main", AgentName: name, Status: ledger.Running, CreatedAt: ago(planAge)}
	}
	pl := base(c.Planner)
	pl.Kind, pl.Model, pl.Branch, pl.Status = kind, model, "plan/"+c.Name, ledger.Finished
	pl.Brief = "Write the plan: " + c.Plan.Title
	req.Entries = append(req.Entries, server.SeedEntry{Key: "planner", Role: "planner", Pane: panes["planner"], Entry: pl,
		Report: "The plan is written and its decision set filed.", ReportAt: ago(planAge - planAge/20)})
	if c.Coordinator != "" {
		co := base(c.Coordinator)
		co.Branch, co.Brief = "main", "Coordinate the work on "+c.Repo
		req.Entries = append(req.Entries, server.SeedEntry{Key: "coordinator", Role: "coordinator", Pane: panes["coordinator"], Entry: co})
	}
	for _, m := range c.Members {
		e := base(m.Name)
		e.Branch, e.Slice, e.Model, e.Brief, e.CreatedAt = m.Branch, m.Slice, m.Model, m.Brief, ago(m.Age)
		e.Worktree = memberWorktree(filepath.Dir(filepath.Dir(repo)), c.Repo, m.Branch)
		se := server.SeedEntry{Key: m.Key, Role: "member", Pane: panes[m.Key], Entry: e}
		if m.Role == "other" {
			se.Role = "other"
		}
		if m.Status == "finished" {
			se.Entry.Status, se.Report, se.ReportAt = ledger.Finished, m.Report, ago(m.ReportedAgo)
		}
		if m.Landed {
			at := ago(m.ReportedAgo)
			ci := &ledger.CI{State: ledger.CISuccess, At: at, Told: true}
			if m.CI == "failure" {
				ci.State, ci.Revert = ledger.CIFailure, ledger.RevertNo
			}
			// The entry is added as landed, so the server's own report step (for a finished entry) does not run: the
			// final report is put on it here, as `comebye read --report` finds it.
			se.Entry.Status = ledger.Landed
			se.Entry.FinalReport, se.Entry.FinishedAt, se.Entry.ReportAt, se.Entry.ReportSeq = m.Report, &at, &at, 1
			se.Entry.LandCheck = &ledger.LandCheck{At: at, OK: true, State: ledger.LandLanded, Base: "origin/main", Verdict: "landed", CI: ci}
		}
		req.Entries = append(req.Entries, se)
	}
	// The decision set: the plan's, unanswered (the user's answers go in through the app's own routes).
	set := setOf(c.Decisions)
	for id, ch := range c.Answers() {
		for _, d := range c.Decisions {
			if d.ID == id && d.ByAgent {
				if set.Draft.Choices == nil {
					set.Draft.Choices = map[string]todo.SetChoice{}
				}
				ch.Agent = true
				set.Draft.Choices[id] = ch
			}
		}
	}
	req.Todos = append(req.Todos, server.SeedTodo{Key: SetKey, By: "planner", Created: ago(planAge - planAge/10),
		Todo: todo.Todo{Question: "Decisions for plan: " + c.Plan.Title, Kind: "decision", Set: set}})
	for _, t := range c.Todos {
		if t.By == ShepherdBy {
			continue
		}
		req.Todos = append(req.Todos, server.SeedTodo{Key: t.Key, Todo: t.item(), By: t.By, Waiting: t.Waiting, Created: ago(t.Age)})
	}
	return req
}

// ShepherdBy is a to-do's "by" for one the plan's shepherd filed: the run files it once the shepherd has started.
const ShepherdBy = "shepherd"

func setOf(ds []Decision) *todo.TodoSet {
	set := &todo.TodoSet{}
	for _, d := range ds {
		sd := todo.SetDecision{ID: d.ID, Title: d.Title, Question: d.Question, Recommend: d.Recommend}
		for _, o := range d.Options {
			sd.Options = append(sd.Options, todo.SetOption{Label: o.Label, Detail: o.Detail, OptionMarks: todo.OptionMarks{Lands: o.Lands, Adds: o.Adds, Drops: o.Drops}})
		}
		set.Decisions = append(set.Decisions, sd)
	}
	return set
}

// item is the to-do as the hub stores it: a plain question with options, or a decision set.
func (t Todo) item() todo.Todo {
	it := todo.Todo{Question: t.Question, Context: t.Context, Kind: "decision"}
	if len(t.Decisions) > 0 {
		it.Set = setOf(t.Decisions)
	}
	for _, o := range t.Options {
		it.Options = append(it.Options, todo.TodoOption{Label: o.Label, Detail: o.Detail, OptionMarks: todo.OptionMarks{Lands: o.Lands}})
	}
	return it
}

// SetKey is the seeded decision set's key among the to-dos.
const SetKey = "set"

// Answers are the user's answers to the set, as the app's draft route takes them.
func (c *Case) Answers() map[string]todo.SetChoice {
	out := map[string]todo.SetChoice{}
	for _, d := range c.Decisions {
		switch {
		case d.Text != "":
			out[d.ID] = todo.SetChoice{Text: d.Text, Confirmed: true}
		case d.Answer > 0:
			out[d.ID] = todo.SetChoice{Option: d.Answer, Confirmed: true}
		default:
			out[d.ID] = todo.SetChoice{Option: d.Recommend, Confirmed: true}
		}
	}
	return out
}

var fillRE = regexp.MustCompile(`\{\{([a-z]+)(?::([A-Za-z0-9_-]+))?\}\}`)

// Fill replaces {{id:KEY}} (a member's handoff id), {{agent:KEY}}, {{pane:KEY}}, {{todo:KEY}}, {{plan}}, {{host}} and
// {{shepherd}} in s. A name it cannot fill is an error: an event must not be played with a hole in it.
func Fill(s string, vars map[string]string) (string, error) {
	var missing []string
	out := fillRE.ReplaceAllStringFunc(s, func(m string) string {
		sub := fillRE.FindStringSubmatch(m)
		name := sub[1]
		if sub[2] != "" {
			name += ":" + sub[2]
		}
		v, ok := vars[name]
		if !ok || v == "" {
			missing = append(missing, "{{"+name+"}}")
			return m
		}
		return v
	})
	if len(missing) > 0 {
		return s, fmt.Errorf("nothing to fill in %s", strings.Join(missing, ", "))
	}
	return out, nil
}
