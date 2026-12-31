package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jhjaggars/comebye/internal/digest"
)

// Several coordinators (docs/agents.md "Several coordinators"): each has its
// own notes file and its own digest; the main one keeps the original path.

// coordNameRe is what a coordinator's name must look like to name a
// directory (the hub's agent-name rule).
var coordNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// coordinatorsDir holds the other coordinators' directories: <state>/coordinators/<name>/.
func coordinatorsDir(e *Env) string { return filepath.Join(StateDir(e.Getenv), "coordinators") }

// coordStatePath is the coordinator's notes file: the main coordinator's is
// the one every install already has (<state>/coordinator/state.md, so an
// upgrade loses no notes); another's is <state>/coordinators/<name>/state.md.
func coordStatePath(e *Env, name string, main bool) string {
	if main || !coordNameRe.MatchString(name) {
		return filepath.Join(coordinatorDir(e), stateFileName)
	}
	return filepath.Join(coordinatorsDir(e), name, stateFileName)
}

// apiCoordinator is one entry of GET /api/coordinators.
type apiCoordinator struct {
	ID       string    `json:"id"`
	Host     string    `json:"host"`
	PaneID   string    `json:"pane_id"`
	Name     string    `json:"name"`
	Main     bool      `json:"main"`
	Status   string    `json:"status"`
	At       time.Time `json:"at"`
	Scope    string    `json:"scope,omitempty"`
	Side     string    `json:"side,omitempty"`
	Handoffs []string  `json:"handoffs"`
	Closed   []string  `json:"closed"`
	Todos    []string  `json:"todos"`
	Plans    []string  `json:"plans"`
}

func (c *client) getCoordinators() ([]apiCoordinator, error) {
	var r struct {
		Coordinators []apiCoordinator `json:"coordinators"`
	}
	if err := c.call("GET", "/api/coordinators", nil, nil, &r); err != nil {
		return nil, err
	}
	return r.Coordinators, nil
}

// coordScope is what one coordinator owns, for filtering the digest.
type coordScope struct {
	self     apiCoordinator
	mine     map[string]bool // ids of its handoffs, to-dos and plans
	foreign  map[string]bool // the others'
	others   []apiCoordinator
	scoped   bool // more than one coordinator: the digest keeps to its own
	notFound bool
}

// scopeFor finds agent (a qualified id) among coordinators. Alone, or not
// found (not a recorded coordinator, an old hub): nothing is filtered.
func scopeFor(cs []apiCoordinator, agent string) coordScope {
	sc := coordScope{mine: map[string]bool{}, foreign: map[string]bool{}}
	found := false
	for _, c := range cs {
		if c.ID == agent {
			sc.self, found = c, true
		}
	}
	if !found {
		sc.notFound = true
		return sc
	}
	for _, c := range cs {
		ids := append(append(append(append([]string(nil), c.Handoffs...), c.Closed...), c.Todos...), c.Plans...)
		if c.ID == sc.self.ID {
			for _, id := range ids {
				sc.mine[id] = true
			}
			continue
		}
		sc.others = append(sc.others, c)
		for _, id := range ids {
			sc.foreign[id] = true
		}
	}
	sc.scoped = len(sc.others) > 0
	return sc
}

// keepEvent says whether a hub-log event (about subject) is this
// coordinator's: its own work's, or, for main, what no other coordinator owns.
func (sc coordScope) keepEvent(subject string) bool {
	return sc.mine[subject] || (sc.self.Main && !sc.foreign[subject])
}

// othersSummary is one line per other coordinator.
func (sc coordScope) othersSummary() string {
	var lines []string
	for _, o := range sc.others {
		tag := ""
		if o.Main {
			tag = " (main)"
		}
		lines = append(lines, fmt.Sprintf("- %s%s: %d handoffs, %d to-dos, %d plans open", orDashStr(o.Name), tag, len(o.Handoffs), len(o.Todos), len(o.Plans)))
	}
	return strings.Join(lines, "\n")
}

func orDashStr(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// applyScope narrows the digest's input to the coordinator's own work.
func applyScope(in *digest.Input, sc coordScope, plans []apiPlan) {
	in.Name, in.Main, in.Scoped = sc.self.Name, sc.self.Main, true
	in.Others = sc.othersSummary()
	todos := in.Todos[:0:0]
	for _, t := range in.Todos {
		if sc.mine[t.ID] {
			todos = append(todos, t)
		}
	}
	in.Todos = todos
	hs := in.Handoffs[:0:0]
	for _, h := range in.Handoffs {
		if sc.mine[h.ID] {
			hs = append(hs, h)
		}
	}
	in.Handoffs = hs
	for _, p := range plans {
		if sc.mine[p.ID] {
			in.Plans = append(in.Plans, digest.Plan{ID: p.ID, Title: p.Title, Size: p.Size, Done: p.Done})
		}
	}
	for i, l := range in.Board {
		kept := l.Items[:0:0]
		for _, it := range l.Items {
			if it.ID == "" || sc.keepEvent(it.ID) {
				kept = append(kept, it)
			}
		}
		in.Board[i].Count -= len(l.Items) - len(kept)
		if in.Board[i].Count < len(kept) {
			in.Board[i].Count = len(kept)
		}
		in.Board[i].Items = kept
	}
}

// ---- list ----

func cmdCoordList(e *Env, o *coordOpts, pos []string) error {
	if len(pos) > 0 {
		return usageErr("unexpected argument %q", pos[0])
	}
	o.out.asJSON = o.json
	if err := o.out.check(); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	cs, err := c.getCoordinators()
	if err != nil {
		return err
	}
	me := ""
	if w, err := c.getWhoami(); err == nil {
		me = w.Agent
	}
	rows := make([]coordRow, 0, len(cs))
	for _, co := range cs {
		rows = append(rows, coordRow{co, coordStatePath(e, co.Name, co.Main), co.ID == me})
	}
	l := listOut[coordRow]{items: rows, searched: "are registered with the hub",
		hints: []string{"start one from the app's \"+\" sheet (Coordinator), or with `comebye coordinator new NAME` (the user's alone)"}}
	return emitList(e, &o.out, coordList, l, func(rows []coordRow, total string) error {
		return printCoordList(e, c, me, rows, total)
	})
}

// coordRow is one coordinator of coordinator list.
type coordRow struct {
	apiCoordinator
	StateFile string `json:"state_file"`
	You       bool   `json:"you,omitempty"`
}

// printCoordList is coordinator list's table.
func printCoordList(e *Env, c *client, me string, rows []coordRow, total string) error {
	if len(rows) == 0 {
		fmt.Fprintln(e.Stdout, total)
		return nil
	}
	tw := tabwriter.NewWriter(e.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tMAIN\tHOST/PANE\tSTATUS\tSIDE\tSCOPE\tHANDOFFS\tTO-DOS\tPLANS\tSTATE FILE")
	for _, r := range rows {
		co := r.apiCoordinator
		name := dash(co.Name)
		if co.ID == me {
			name += " *"
		}
		mainMark := ""
		if co.Main {
			mainMark = "main"
		}
		state := coordStatePath(e, co.Name, co.Main)
		if co.Host != "" && onOtherHost(c, co.Host) {
			state += " (on " + co.Host + ")"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%d\t%d\t%s\n", name, mainMark, firstNonEmpty(co.ID, co.Host+"/"+co.PaneID), dash(co.Status), dash(co.Side), dash(co.Scope), len(co.Handoffs), len(co.Todos), len(co.Plans), state)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(e.Stdout, total)
	if me != "" {
		fmt.Fprintln(e.Stdout, "\n* you. Open counts are each coordinator's own (work nobody owns counts as main's).")
	}
	return nil
}

// onOtherHost reports whether host is not this CLI's own host (so a path printed for
// it is on another machine). Unknown: false.
func onOtherHost(c *client, host string) bool {
	me, err := c.getWhoami()
	return err == nil && me.Host != "" && host != me.Host
}

// ---- new ----

func cmdCoordNew(e *Env, o *coordOpts, pos []string) error {
	host, dir, kind, asJSON, login := &o.host, &o.dir, &o.kind, &o.json, &o.login
	model, thinking, scope := &o.model, &o.thinking, &o.scope
	if len(pos) != 1 {
		return usageErr("want one name: comebye coordinator new NAME [--host H] [--dir DIR] [--kind K] [--model M] [--thinking LEVEL]")
	}
	name := pos[0]
	if !coordNameRe.MatchString(name) {
		return usageErr("a coordinator's name is lowercase letters, digits, - and _, starting with a letter (at most 32), got %q", name)
	}
	if *dir != "" && !filepath.IsAbs(*dir) {
		return usageErr("--dir must be an absolute path on the host that runs it")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	// Starting an agent is the user's alone: an agent token is refused.
	if c.user = peerLogin(e, *login); c.user == "" {
		return usageErr("coordinator new needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)")
	}
	body := map[string]any{"coordinator": true, "new_coordinator": true, "name": name}
	if *dir != "" {
		body["dir"] = *dir
	}
	if o.trust {
		body["trust"] = true
	}
	if *kind != "" {
		body["kind"] = *kind
	}
	// The host checks them before anything starts (unknown_model and the
	// like), so a coordinator never starts on a model it was not meant to.
	if *model != "" {
		body["model"] = *model
	}
	if *thinking != "" {
		body["thinking"] = *thinking
	}
	// The hub checks the scope against the host's and the model's side
	// before anything starts (scope_crosses).
	if *scope != "" {
		body["scope"] = *scope
	}
	path := "/api/launch"
	if *host != "" {
		path = "/api/hosts/" + *host + "/launch"
	}
	data, err := c.raw("POST", path, nil, body)
	var ae *apiError
	if errors.As(err, &ae) && ae.code == "folder_not_trusted" {
		return fmt.Errorf("%w (then add --trust)", err)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Stream bool `json:"stream"`
		Agent  struct {
			ID     string `json:"id"`
			Host   string `json:"host"`
			PaneID string `json:"pane_id"`
			Name   string `json:"name"`
			CWD    string `json:"cwd"`
		} `json:"agent"`
		Warnings    []string `json:"warnings"`
		PromptError string   `json:"prompt_error"`
		PromptNote  string   `json:"prompt_note"`
		Scope       string   `json:"scope"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("unexpected answer: %v", err)
	}
	where := firstNonEmpty(r.Agent.ID, r.Agent.Host+"/"+r.Agent.PaneID)
	fmt.Fprintf(e.Stdout, "Started coordinator %s (%s) in %s\n", name, where, dash(r.Agent.CWD))
	if r.Scope != "" {
		fmt.Fprintf(e.Stdout, "  scope:   %s\n", r.Scope)
	}
	// The notes file follows the main mark: the first coordinator on a hub is
	// main, and keeps the original path.
	isMain := false
	if cs, err := c.getCoordinators(); err == nil {
		for _, co := range cs {
			if co.ID == r.Agent.ID {
				isMain = co.Main
			}
		}
	}
	mainNote := ""
	if isMain {
		mainNote = "; it is the main coordinator, the first registered"
	}
	fmt.Fprintf(e.Stdout, "  notes:   %s (on %s%s)\n", coordStatePath(e, name, isMain), firstNonEmpty(r.Agent.Host, *host, "its host"), mainNote)
	pane := ", or in its herdr pane"
	if r.Stream {
		pane = ""
	}
	fmt.Fprintf(e.Stdout, `
Talk to it: open %s in the app (it is pinned with the Coordinators)%s.
Work it hands off, to-dos its workers file and agents it prompts answer to it, not to main.
`, name, pane)
	for _, wn := range r.Warnings {
		fmt.Fprintf(e.Stdout, "warning: %s\n", wn)
	}
	if r.PromptError != "" {
		fmt.Fprintf(e.Stdout, "warning: %s\n", r.PromptError)
	}
	if r.PromptNote != "" {
		fmt.Fprintf(e.Stdout, "note: %s\n", r.PromptNote)
	}
	return nil
}

// scopedLedger keeps the entries that are the coordinator's own (all of them
// when it is not scoped), so its handoffs and events are its alone.
func scopedLedger(lg *ledgerResp, sc coordScope) *ledgerResp {
	if !sc.scoped {
		return lg
	}
	out := *lg
	out.Entries = nil
	for _, en := range lg.Entries {
		if sc.keepEvent(en.ID) {
			out.Entries = append(out.Entries, en)
		}
	}
	return &out
}

// ---- scope ----

// cmdCoordScope: `comebye coordinator scope AGENT SCOPE` sets what a
// coordinator may work on. The user's alone: it goes out as the user's login,
// and the hub refuses it from a shell in an agent's pane.
func cmdCoordScope(e *Env, o *coordOpts, pos []string) error {
	if len(pos) != 2 {
		return usageErr("want a coordinator and a scope: comebye coordinator scope AGENT all|work|personal|project:NAME[,…]|read-only")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if c.user = peerLogin(e, o.login); c.user == "" {
		return usageErr("coordinator scope needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)")
	}
	id, err := coordID(c, pos[0])
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/roles/scope", nil, map[string]any{"agent_id": id, "scope": pos[1], "dry_run": o.dryRun, "hold": o.hold})
	if err != nil {
		return err
	}
	if o.json {
		return rawJSON(e, data)
	}
	var r struct {
		Roles map[string]struct {
			Scope *struct {
				Sides    []string `json:"sides"`
				Projects []string `json:"projects"`
			} `json:"scope"`
		} `json:"roles"`
		Handover apiHandover `json:"handover"`
	}
	_ = json.Unmarshal(data, &r)
	if o.dryRun {
		fmt.Fprintf(e.Stdout, "Setting %s's scope to %s would:\n", pos[0], pos[1])
		printHandover(e, r.Handover, true)
		return nil
	}
	fmt.Fprintf(e.Stdout, "%s's scope is now %s.\n", pos[0], scopeWords(r.Roles[id].Scope))
	printHandover(e, r.Handover, false)
	return nil
}

// coordID is the fleet id of the coordinator AGENT names (an id, a pane or
// a name).
func coordID(c *client, agent string) (string, error) {
	cs, err := c.getCoordinators()
	if err != nil {
		return "", err
	}
	for _, co := range cs {
		if co.ID == agent || co.PaneID == agent || (co.Name != "" && co.Name == agent) {
			return co.ID, nil
		}
	}
	return "", usageErr("no coordinator %q: `comebye coordinator list` lists them", agent)
}

// cmdCoordRm: `comebye coordinator rm AGENT` removes a coordinator's role
// and hands its work over (the user's alone).
func cmdCoordRm(e *Env, o *coordOpts, pos []string) error {
	if len(pos) != 1 {
		return usageErr("want one coordinator: comebye coordinator rm AGENT")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if c.user = peerLogin(e, o.login); c.user == "" {
		return usageErr("coordinator rm needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)")
	}
	id, err := coordID(c, pos[0])
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/roles", nil, map[string]any{"agent_id": id, "role": "", "dry_run": o.dryRun})
	if err != nil {
		return err
	}
	if o.json {
		return rawJSON(e, data)
	}
	var r struct {
		Handover apiHandover `json:"handover"`
	}
	_ = json.Unmarshal(data, &r)
	if o.dryRun {
		fmt.Fprintf(e.Stdout, "Removing coordinator %s would:\n", pos[0])
		printHandover(e, r.Handover, true)
		return nil
	}
	fmt.Fprintf(e.Stdout, "%s is no longer a coordinator (its pane keeps running).\n", pos[0])
	printHandover(e, r.Handover, false)
	return nil
}

// apiHandover is what removing a coordinator, or changing its scope, hands
// over (the hub's handover, scopechange.go).
type apiHandover struct {
	Coordinator string `json:"coordinator"`
	Moved       []struct {
		Kind, ID, What, To string
	} `json:"moved"`
	Held []struct {
		Kind, ID, What string
	} `json:"held"`
	Todo string `json:"todo"`
}

func printHandover(e *Env, h apiHandover, dry bool) {
	if len(h.Moved) == 0 && len(h.Held) == 0 {
		if dry {
			fmt.Fprintln(e.Stdout, "  hand nothing over: everything it owns stays with it.")
		}
		return
	}
	verb, hold := "Handed over", "Held (no coordinator in scope takes it)"
	if dry {
		verb, hold = "  hand over", "  hold (no coordinator in scope would take it)"
	}
	for _, it := range h.Moved {
		fmt.Fprintf(e.Stdout, "%s %s %s: %s → %s\n", verb, it.Kind, it.ID, it.What, it.To)
	}
	for _, it := range h.Held {
		fmt.Fprintf(e.Stdout, "%s: %s %s: %s\n", hold, it.Kind, it.ID, it.What)
	}
	if h.Todo != "" {
		fmt.Fprintf(e.Stdout, "Filed %s for the user about what is held.\n", h.Todo)
	}
}

// scopeWords writes a role's scope as the CLI takes it.
func scopeWords(sc *struct {
	Sides    []string `json:"sides"`
	Projects []string `json:"projects"`
}) string {
	if sc == nil || (len(sc.Sides) == 0 && len(sc.Projects) == 0) {
		return "read-only"
	}
	if len(sc.Sides) == 2 {
		return "all"
	}
	parts := append([]string(nil), sc.Sides...)
	for _, p := range sc.Projects {
		parts = append(parts, "project:"+p)
	}
	return strings.Join(parts, ",")
}
