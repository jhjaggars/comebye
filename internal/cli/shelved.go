package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jhjaggars/comebye/internal/buildout"
)

// `comebye shelved`: finished work put away (the hub's archived.go, whose
// status, routes and fields keep the word archived). It lists the shelved
// sessions, shelves one at once (add) and brings one back (restore). Both are
// the user's or a coordinator's; an agent never shelves itself.

type archivedItem struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Name string `json:"name"`
}

type archivedRecord struct {
	At            time.Time      `json:"at"`
	By            string         `json:"by"`
	Why           string         `json:"why"`
	From          string         `json:"from"`
	Left          []archivedItem `json:"left"`
	ParkID        string         `json:"park_id"`
	BuildFreed    int64          `json:"build_freed"`
	BuildDirs     []string       `json:"build_dirs"`
	BuildPending  bool           `json:"build_pending"`
	WorktreeBytes int64          `json:"worktree_bytes"`
	Unmerged      int            `json:"unmerged"`
	Unpushed      int            `json:"unpushed"`
}

// archivedSession is one archived session of GET /api/archived.
type archivedSession struct {
	ID      string         `json:"id"`
	Name    string         `json:"name"`
	Host    string         `json:"host"`
	Project string         `json:"project"`
	Branch  string         `json:"branch"`
	Purpose string         `json:"purpose"`
	Archive archivedRecord `json:"archive"`
}

type archivedListResp struct {
	Archived      []archivedSession `json:"archived"`
	Count         int               `json:"count"`
	BuildFreed    int64             `json:"build_freed"`
	WorktreeBytes int64             `json:"worktree_bytes"`
}

// archivedOpts are archived's flags (archivedSpec.flags binds them).
type archivedOpts struct {
	asJSON, resume bool
	reason         string
	out            outOpts
}

func (o *archivedOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.reason, "reason", "", "add: why it can be put away (required for an agent)")
	fs.BoolVar(&o.resume, "resume", false, "restore: also resume its parked pane")
	o.out.bindOut(fs)
}

// archivedList is archived list's items: archived sessions (archivedView in
// internal/server/archived.go), newest first.
var archivedList = &listSpec{
	cmd:      "shelved list",
	noun:     "shelved sessions",
	defaults: []string{"id", "name", "project", "branch", "archive"},
	fields:   []string{"id", "name", "project", "branch", "archive", "host", "purpose"},
	newest:   true,
	extras:   []string{"build_freed", "worktree_bytes"},
	next:     []string{"`comebye shelved restore NAME [--resume]` brings one back"},
}

var shelvedSpec = &cmdSpec{
	name:         "shelved",
	summary:      "finished work put away: list the shelved sessions (project, branch, why, commits not in main, what is left, disk, build output freed), shelve one at once, or bring one back to the state it was shelved from (--resume also resumes its pane). The hub shelves finished work by itself after 7 days without progress (3 for research, plan, review, spike, poc, eval and test work); it keeps the worktree source, branches and transcript and clears only regenerable build output. Shelving and restoring are the user's or a coordinator's",
	flags:        func(fs *flag.FlagSet) { new(archivedOpts).bind(fs) },
	common:       []string{"json"},
	defaultVerb:  "list",
	placeholders: map[string]string{"reason": "TEXT", "fields": "a,b|all", "limit": "N"},
	examples: []string{
		`comebye shelved`,
		`comebye shelved add feat-old-thing --reason "superseded by #140"`,
		`comebye shelved restore feat-old-thing --resume`,
	},
	verbs: []verbSpec{
		{name: "list", summary: "the shelved sessions, with what each keeps and frees", flags: []string{"fields", "limit", "full"}, list: archivedList,
			examples: []string{`comebye shelved list`, `comebye shelved list --json --fields name,archive --limit 5`}},
		{name: "add", args: "NAME --reason TEXT", summary: "shelve a session now (a worker's name, its agent id or its handoff id)", flags: []string{"reason"},
			examples: []string{`comebye shelved add feat-old-thing --reason "superseded by #140"`}},
		{name: "restore", args: "NAME", summary: "bring a shelved session back to the state it was shelved from", flags: []string{"resume"},
			examples: []string{`comebye shelved restore feat-old-thing`, `comebye shelved restore feat-old-thing --resume`}},
	},
}

func cmdShelved(e *Env, args []string) error {
	var o archivedOpts
	fs := flag.NewFlagSet("shelved", flag.ContinueOnError)
	o.bind(fs)
	v, pos, err := parseVerb(e, shelvedSpec, fs, args)
	if err != nil {
		return err
	}
	switch v.name {
	case "add":
		return cmdArchivedAdd(e, &o, pos)
	case "restore":
		return cmdArchivedRestore(e, &o, pos)
	}
	asJSON := &o.asJSON
	if err := noArgs(pos); err != nil {
		return err
	}
	o.out.asJSON = *asJSON
	if err := o.out.check(); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	data, err := c.raw("GET", "/api/archived", nil, nil)
	if err != nil {
		return err
	}
	var r archivedListResp
	var raw struct {
		Archived []json.RawMessage `json:"archived"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	l := listOut[archivedSession]{items: r.Archived, searched: "(the hub shelves finished work after 7 days without progress)",
		extra: map[string]any{"build_freed": r.BuildFreed, "worktree_bytes": r.WorktreeBytes}}
	if json.Unmarshal(data, &raw) == nil && len(raw.Archived) == len(r.Archived) {
		l.raw = raw.Archived
	}
	return emitList(e, &o.out, archivedList, l, func(items []archivedSession, total string) error {
		return printArchived(e, &o.out, &r, items, total)
	})
}

// printArchived is shelved list's table.
func printArchived(e *Env, o *outOpts, r *archivedListResp, items []archivedSession, total string) error {
	if len(items) == 0 {
		fmt.Fprintln(e.Stdout, total)
		return nil
	}
	tw := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tPROJECT\tBRANCH\tSHELVED\tWHY\tNOT IN MAIN\tLEFT\tDISK\tBUILD FREED")
	for _, a := range items {
		x := a.Archive
		commits := "?"
		if x.Unmerged >= 0 {
			commits = fmt.Sprintf("%d", x.Unmerged)
			if x.Unpushed > 0 {
				commits += fmt.Sprintf(" (%d unpushed)", x.Unpushed)
			} else if x.Unpushed == 0 && x.Unmerged > 0 {
				commits += " (pushed)"
			}
		}
		var left []string
		for _, it := range x.Left {
			left = append(left, strings.TrimSpace(orDash(it.Text, it.Name)))
		}
		freed := "-"
		switch {
		case x.BuildPending:
			freed = "pending (host down)"
		case x.BuildFreed > 0:
			freed = buildout.Human(x.BuildFreed)
			if len(x.BuildDirs) > 0 {
				freed += ": " + strings.Join(x.BuildDirs, ", ")
			}
		}
		disk := "-"
		if x.WorktreeBytes > 0 {
			disk = buildout.Human(x.WorktreeBytes)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", a.Name, dash(a.Project), dash(a.Branch), ago(e, x.At), clipText(x.Why, 60), commits, dash(clipText(strings.Join(left, "; "), 60)), disk, freed)
	}
	tw.Flush()
	fmt.Fprintf(e.Stdout, "\n%s; %s of build output freed", total, buildout.Human(r.BuildFreed))
	if r.WorktreeBytes > 0 {
		fmt.Fprintf(e.Stdout, "; their worktrees use %s", buildout.Human(r.WorktreeBytes))
	}
	fmt.Fprintln(e.Stdout, ". No source is ever deleted. Bring one back with: comebye shelved restore NAME [--resume]")
	return nil
}

func orDash(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return dash(b)
}

func clipText(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func cmdArchivedAdd(e *Env, o *archivedOpts, pos []string) error {
	asJSON, reason := &o.asJSON, &o.reason
	if len(pos) != 1 {
		return usageErr("want one NAME (a worker's name, its agent id or its handoff id)")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/archived", nil, map[string]any{"ref": pos[0], "reason": *reason})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Entry struct {
			ID        string         `json:"id"`
			AgentName string         `json:"agent_name"`
			Branch    string         `json:"branch"`
			Archive   archivedRecord `json:"archive"`
		} `json:"entry"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	x := r.Entry.Archive
	fmt.Fprintf(e.Stdout, "Shelved %s (%s, %s). Its worktree source, branches and transcript are kept.\n", orDash(r.Entry.AgentName, r.Entry.ID), r.Entry.ID, dash(r.Entry.Branch))
	if x.ParkID != "" {
		fmt.Fprintf(e.Stdout, "Its pane was parked as %s.\n", x.ParkID)
	}
	switch {
	case x.BuildPending:
		fmt.Fprintln(e.Stdout, "Its host did not answer: the build output is cleared when it is up.")
	case x.BuildFreed > 0:
		fmt.Fprintf(e.Stdout, "Freed %s of build output.\n", buildout.Human(x.BuildFreed))
	}
	fmt.Fprintf(e.Stdout, "Bring it back with: comebye shelved restore %s\n", orDash(r.Entry.AgentName, r.Entry.ID))
	return nil
}

func cmdArchivedRestore(e *Env, o *archivedOpts, pos []string) error {
	asJSON, resume := &o.asJSON, &o.resume
	if len(pos) != 1 {
		return usageErr("want one NAME (a worker's name, its agent id or its handoff id)")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if *resume {
		c.ownerAs(e)
	}
	data, err := c.raw("POST", "/api/archived/restore", nil, map[string]any{"ref": pos[0], "resume": *resume})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Entry struct {
			ID        string `json:"id"`
			AgentName string `json:"agent_name"`
			Status    string `json:"status"`
		} `json:"entry"`
		Resume *struct {
			Agent struct {
				ID string `json:"id"`
			} `json:"agent"`
		} `json:"resume"`
		ResumeError string `json:"resume_error"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "Restored %s (%s): it is %s again.\n", orDash(r.Entry.AgentName, r.Entry.ID), r.Entry.ID, r.Entry.Status)
	switch {
	case r.ResumeError != "":
		fmt.Fprintf(e.Stdout, "Not resumed: %s\n", r.ResumeError)
	case r.Resume != nil:
		fmt.Fprintf(e.Stdout, "Resumed as %s.\n", r.Resume.Agent.ID)
	}
	return nil
}
