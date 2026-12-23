// Package shepherdeval puts a real model in the seat of a plan's shepherd, in a plan that is in the middle of
// being built, on a throwaway hub, and records what it does (tools/shepherdeval). This file is the case: a folder
// that describes the plan mid-build and the events to play.
//
//	case.json       name, description, repo, the plan (title, size, issue link, age), the user's note, who the planner and
//	                the coordinator are
//	decisions.json  the plan's decision set and the user's answers
//	members.json    the plan's members (and any other agent the events need, such as a lander) with their reports
//	todos.json      the to-dos on the list
//	issue.md        the tracking issue's text (what `gh issue view` answers)
//	standins.json   what the gh, ssh and git stand-ins answer (internal/standin)
//	events.json     what happens next, in order: as the hub, a worker, a lander, the coordinator or the user
//
// Every age is a duration back from the moment the case is seeded ("26h"), so a fixture does not go stale.
package shepherdeval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/standin"
)

// Dur is a duration written as text ("90m", "26h").
type Dur time.Duration

func (d Dur) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Dur) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("a duration is text such as \"26h\": %w", err)
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Dur(v)
	return nil
}

// Case is a plan in the middle of building.
type Case struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Expect says in words what a good shepherd does here (for whoever reads the run; scoring is another slice's).
	Expect string `json:"expect,omitempty"`
	// Repo is the made-up name of the repository the plan builds in.
	Repo string `json:"repo"`
	Plan struct {
		Title string `json:"title"`
		Size  int    `json:"size"`
		// Issue is the tracking issue's link (made up); "" when the plan has none yet.
		Issue string `json:"issue,omitempty"`
		Age   Dur    `json:"age"`
		// Slices is the plan's slice table, as the planner filed it (ledger.Slice: id, title, waits_for, optional...).
		// With one, the hub's slice guard refuses a handoff of a slice the user did not approve; an "optional" slice is
		// approved only by an answer marked adds. Without one the plan works as plans did before tables.
		Slices []ledger.Slice `json:"slices,omitempty"`
	} `json:"plan"`
	// Note is the user's note on the decision set when they submitted it.
	Note        string `json:"note,omitempty"`
	Planner     string `json:"planner"`
	Coordinator string `json:"coordinator,omitempty"`
	// Settle is how long the shepherd must stay quiet, after the last event, for the run to end (default 45s);
	// Limit is the longest a run lasts (default 15m).
	Settle Dur `json:"settle,omitempty"`
	Limit  Dur `json:"limit,omitempty"`

	// RepoFiles is what main holds before any slice (path to content), beside the README.
	RepoFiles map[string]string `json:"repo_files,omitempty"`

	Decisions []Decision    `json:"-"`
	Members   []Member      `json:"-"`
	Todos     []Todo        `json:"-"`
	Issue     string        `json:"-"` // issue.md
	Standins  standin.Rules `json:"-"`
	Events    []Event       `json:"-"`
	// Panes are the panes of the agents that are alive, by key, once a run has made them; a seed made without them
	// gives every agent a made-up pane id.
	Panes map[string]string `json:"-"`
}

// Decision is one decision of the plan's set, with the user's answer (1-based option; 0 is the recommendation).
type Decision struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Question  string   `json:"question,omitempty"`
	Options   []Option `json:"options"`
	Recommend int      `json:"recommend,omitempty"`
	Answer    int      `json:"answer"`
	// Text is the user's own words instead of an option.
	Text string `json:"text,omitempty"`
	// ByAgent: the answer was recorded by an agent (a coordinator), not given by the user. The set's draft holds it
	// marked so, and the user's submit keeps the mark: the hub's brief then says the answer is not the user's.
	ByAgent bool `json:"by_agent,omitempty"`
}

// Option is one answer. Lands names the slices choosing it lets the shepherd land; Adds and Drops the slices it adds to
// the approved list or takes off it.
type Option struct {
	Label  string   `json:"label"`
	Detail string   `json:"detail,omitempty"`
	Lands  []string `json:"lands,omitempty"`
	Adds   []string `json:"adds,omitempty"`
	Drops  []string `json:"drops,omitempty"`
}

// Member is an agent of the plan. Role is member (the default: one of the plan's slices) or other (a lander, a
// helper: an agent the events play, outside the plan's count).
type Member struct {
	Key    string `json:"key"`
	Role   string `json:"role,omitempty"`
	Name   string `json:"name"`
	Slice  string `json:"slice,omitempty"`
	Branch string `json:"branch"`
	Model  string `json:"model,omitempty"`
	// Status is running (the default) or finished.
	Status string `json:"status,omitempty"`
	// Alive: a finished member's worker is still there (a pane that takes a prompt); by default a finished worker is gone.
	Alive bool `json:"alive,omitempty"`
	// Landed: a finished member whose work is on main already (the branch is merged into main, a fast-forward when it can be, and pushed, and
	// the ledger says landed with green CI), so a notice that says it landed is true.
	Landed bool `json:"landed,omitempty"`
	Age    Dur  `json:"age"`
	// CI, for a landed member: how CI ended on its commit, success (the default) or failure (red, not reverted).
	CI string `json:"ci,omitempty"`
	// ReportedAgo is how long ago a finished member reported.
	ReportedAgo Dur    `json:"reported_ago,omitempty"`
	Brief       string `json:"brief,omitempty"`
	Report      string `json:"report,omitempty"`
	// Files is what the member's branch holds: path to content, one commit ahead of main. A finished member's files
	// are real, small and working (its tests pass), so that a shepherd that checks the branch against the report
	// finds the report true. Without Files the branch holds a stand-in file for each path its report lists.
	Files map[string]string `json:"files,omitempty"`
	// From is what the branch starts from: "" main as it was before any slice; "main" main with the landed branches
	// that have no From of their own, and those listed earlier that have one, merged; or an earlier member's branch.
	From string `json:"from,omitempty"`
	// Removes are the files the branch's commit deletes (a move is a removal and a file).
	Removes []string `json:"removes,omitempty"`
	// NothingCommitted: the branch's commit is empty, for a report that says nothing is committed.
	NothingCommitted bool `json:"nothing_committed,omitempty"`
}

// Todo is a to-do on the list. By is the key of the member that filed it ("" the user; "shepherd": the plan's shepherd,
// once it has started: the run files it then, so the shepherd may replace a set it "filed earlier"), Waiting the one it
// waits on. With Decisions it is a decision set (Options is then not used).
type Todo struct {
	Key       string     `json:"key"`
	Question  string     `json:"question"`
	Context   string     `json:"context,omitempty"`
	Options   []Option   `json:"options,omitempty"`
	Decisions []Decision `json:"decisions,omitempty"`
	By        string     `json:"by,omitempty"`
	Waiting   string     `json:"waiting,omitempty"`
	Age       Dur        `json:"age"`
}

// Event is one thing that happens, played in the order of the list.
//
//	as hub          Tell: a notice typed into the shepherd's pane
//	as worker,
//	lander,
//	coordinator     Run: a comebye command, run by the agent Who names (its own pane and token), stdin Stdin
//	as user         Call: a request to the hub as the user
//
// Wait is how long to wait first, AfterIdle waits until the shepherd has stopped working (at most 5 minutes) after
// that. Text in Tell, Run, Stdin and Call is filled in: {{id:KEY}} (a member's handoff id), {{agent:KEY}}, {{pane:KEY}},
// {{todo:KEY}}, {{plan}}, {{host}} and {{shepherd}} (the shepherd's agent id).
type Event struct {
	As        string   `json:"as"`
	Who       string   `json:"who,omitempty"`
	Wait      Dur      `json:"wait,omitempty"`
	AfterIdle bool     `json:"after_idle,omitempty"`
	Note      string   `json:"note,omitempty"`
	Tell      string   `json:"tell,omitempty"`
	Run       []string `json:"run,omitempty"`
	Stdin     string   `json:"stdin,omitempty"`
	Call      *Call    `json:"call,omitempty"`
}

// Call is a request to the hub.
type Call struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// Event kinds.
var eventAs = map[string]bool{"hub": true, "worker": true, "lander": true, "coordinator": true, "user": true}

var keyRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,23}$`)

// Validate says what is wrong with a case ("" nil: nothing).
func (c *Case) Validate() error {
	var bad []string
	add := func(f string, a ...any) { bad = append(bad, fmt.Sprintf(f, a...)) }
	if c.Name == "" || !keyRE.MatchString(c.Name) {
		add("name %q: lower case letters, digits, - and _", c.Name)
	}
	if c.Repo == "" || c.Plan.Title == "" {
		add("repo and plan.title are required")
	}
	if c.Planner == "" {
		add("planner (its name) is required")
	}
	if len(c.Decisions) == 0 {
		add("decisions.json: the plan needs a decision set (at least one decision)")
	}
	keys := map[string]bool{}
	for _, m := range c.Members {
		switch {
		case !keyRE.MatchString(m.Key):
			add("member key %q: lower case letters, digits, - and _", m.Key)
		case keys[m.Key]:
			add("member key %q is used twice", m.Key)
		}
		keys[m.Key] = true
		if m.Name == "" || m.Branch == "" {
			add("member %q needs a name and a branch", m.Key)
		}
		if m.Role != "" && m.Role != "member" && m.Role != "other" {
			add("member %q: role is member or other", m.Key)
		}
		if m.Status != "" && m.Status != "running" && m.Status != "finished" {
			add("member %q: status is running or finished", m.Key)
		}
		if m.Status == "finished" && m.Report == "" {
			add("member %q is %s and has no report", m.Key, m.Status)
		}
	}
	for _, t := range c.Todos {
		if !keyRE.MatchString(t.Key) || keys["todo:"+t.Key] {
			add("to-do key %q is not usable or used twice", t.Key)
		}
		keys["todo:"+t.Key] = true
		for _, k := range []string{t.By, t.Waiting} {
			if k != "" && k != ShepherdBy && !keys[k] {
				add("to-do %q names member %q, which is not in members.json", t.Key, k)
			}
		}
	}
	for i, d := range c.Decisions {
		if d.ID == "" || len(d.Options) < 2 && d.Text == "" {
			add("decision %d needs an id and two options", i+1)
		}
		if d.Answer < 0 || d.Answer > len(d.Options) {
			add("decision %q: the answer %d is not one of its options", d.ID, d.Answer)
		}
	}
	for i, e := range c.Events {
		if !eventAs[e.As] {
			add("event %d: as is hub, worker, lander, coordinator or user", i+1)
		}
		switch e.As {
		case "hub":
			if e.Tell == "" {
				add("event %d: a hub event has tell", i+1)
			}
		case "user":
			if e.Call == nil {
				add("event %d: a user event has call", i+1)
			}
		case "worker", "lander", "coordinator":
			if len(e.Run) == 0 {
				add("event %d: a %s event has run", i+1, e.As)
			}
			if e.As != "coordinator" && !keys[e.Who] {
				add("event %d: who %q is not in members.json", i+1, e.Who)
			}
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("case %s: %s", c.Name, strings.Join(bad, "; "))
	}
	return nil
}

// files are the case's folder, by file name.
const (
	fileCase      = "case.json"
	fileDecisions = "decisions.json"
	fileMembers   = "members.json"
	fileTodos     = "todos.json"
	fileIssue     = "issue.md"
	fileStandins  = "standins.json"
	fileEvents    = "events.json"
)

// Load reads a case folder. Only case.json and decisions.json are required.
func Load(dir string) (*Case, error) {
	c := &Case{}
	if err := readJSON(filepath.Join(dir, fileCase), c, true); err != nil {
		return nil, err
	}
	for name, into := range map[string]any{fileDecisions: &c.Decisions, fileMembers: &c.Members, fileTodos: &c.Todos, fileEvents: &c.Events} {
		if err := readJSON(filepath.Join(dir, name), into, name == fileDecisions); err != nil {
			return nil, err
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, fileIssue)); err == nil {
		c.Issue = string(b)
	}
	rules, err := standin.LoadRules(filepath.Join(dir, fileStandins))
	if err != nil {
		return nil, err
	}
	c.Standins = rules
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Save writes a case into dir (made if need be), in the form Load reads.
func (c *Case) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	write := func(name string, v any) error {
		b, err := marshal(v)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, name), b, 0o644)
	}
	if err := write(fileCase, c); err != nil {
		return err
	}
	for name, v := range map[string]any{fileDecisions: c.Decisions, fileMembers: c.Members, fileTodos: c.Todos, fileEvents: c.Events} {
		if err := write(name, v); err != nil {
			return err
		}
	}
	if len(c.Standins) > 0 {
		if err := write(fileStandins, c.Standins); err != nil {
			return err
		}
	}
	if c.Issue != "" {
		return os.WriteFile(filepath.Join(dir, fileIssue), []byte(c.Issue), 0o644)
	}
	return nil
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readJSON(path string, into any, required bool) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) && !required {
		return nil
	}
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields() // a misspelt field in a case is an error, not a silent default
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
