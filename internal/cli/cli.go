// Package cli is the comebye command line: the subcommands an agent acting
// as coordinator uses to read the fleet and the hub's ledger and to do the
// workflow's steps (hand off, prompt, mark, file to-dos). It
// talks to the local Comebye server with the local agent token, as the
// restricted "agent" role; a peer forwards to its hub. It runs in the same
// binary as the server: `comebye <subcommand>`.
package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jhjaggars/comebye/internal/buildout"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/playbook"
	"github.com/jhjaggars/comebye/internal/report"
	"github.com/jhjaggars/comebye/internal/scratch"
	"github.com/jhjaggars/comebye/internal/vocab"
	"github.com/jhjaggars/comebye/internal/wtpath"
)

// Env is the CLI's environment (replaced in tests).
type Env struct {
	Stdout, Stderr io.Writer
	Stdin          io.Reader
	Getenv         func(string) string
	Hostname       func() (string, error)
	// HTTP, when set, makes the requests (tests).
	HTTP *http.Client
	// Now is the current time and Sleep waits (tests replace them; nil
	// Sleep is time.Sleep).
	Now   func() time.Time
	Sleep func(time.Duration)
	// TTY: Stdout is a terminal, so --json is indented; otherwise it is
	// compact.
	TTY bool
	// ErrTTY: Stderr is a terminal (the hint for a renamed command).
	ErrTTY bool
}

// OSEnv is the real environment.
func OSEnv() *Env {
	return &Env{Stdout: os.Stdout, Stderr: os.Stderr, Stdin: os.Stdin, Getenv: os.Getenv, Hostname: os.Hostname, Now: time.Now, TTY: isTerminal(os.Stdout), ErrTTY: isTerminal(os.Stderr)}
}

type command struct {
	name, args, summary string
	run                 func(e *Env, args []string) error
}

var commands []command

func init() {
	commands = []command{
		{"agents", "", "", cmdAgents},           // agentsSpec
		{"board", "", "", cmdBoard},             // boardSpec
		{"log", "", "", cmdLog},                 // logSpec
		{"shadow", "", "", cmdShadow},           // shadowSpec
		{"ledger", "", "", cmdLedger},           // ledgerSpec
		{"shelved", "", "", cmdShelved},         // shelvedSpec
		{"read", "", "", cmdRead},               // readSpec
		{"inspect", "", "", cmdInspect},         // inspectSpec
		{"handoff", "", "", cmdHandoff},         // handoffSpec
		{startCmd, "", "", cmdHandoffStart},     // handoffStartSpec
		{"model", "", "", cmdModel},             // modelSpec
		{"models", "", "", cmdModels},           // modelsSpec
		{"plan", "", "", cmdPlan},               // planSpec
		{"cancel", "", "", cmdCancel},           // cancelSpec
		{"hold", "", "", cmdHold},               // holdSpec
		{"loop", "", "", cmdLoop},               // loopSpec
		{"standing", "", "", cmdStanding},       // standingSpec
		{"report", "", "", cmdReport},           // reportSpec
		{"push", "", "", cmdPush},               // pushSpec
		{"prompt", "", "", cmdPrompt},           // promptSpec
		{"attach", "", "", cmdAttach},           // attachSpec
		{"watch", "", "", cmdWatch},             // watchSpec
		{"land", "", "", cmdLand},               // landSpec
		{"queue", "", "", cmdQueue},             // queueSpec
		{"todo", "", "", cmdTodo},               // args and summary: todoSpec
		{"publish", "", "", cmdPublish},         // publishSpec
		{"pages", "", "", cmdPages},             // args and summary: pagesSpec
		{"coordinator", "", "", cmdCoordinator}, // coordinatorSpec
		{"hook", "", "", cmdHook},               // hookSpec
		{"pushhook", "", "", cmdPushhook},       // pushhookSpec
		{"skill", "", "", cmdSkill},             // skillSpec
		{"mod", "", "", cmdMod},                 // modSpec
		{"mark", "", "", cmdMark},               // markSpec
		{"show", "", "", cmdShow},               // showSpec
		{"deliver", "", "", cmdDeliver},         // deliverSpec
		{"scratch", "", "", cmdScratch},         // scratchSpec
		{"park", "", "", cmdPark},               // parkSpec
		{"restart", "", "", cmdRestart},         // restartSpec
		{"parked", "", "", cmdParked},           // parkedSpec
		{"resume", "", "", cmdResume},           // resumeSpec
		{"sweep", "", "", cmdSweep},             // sweepSpec
		{"unmark", "", "", cmdUnmark},           // unmarkSpec
		{"reask", "", "", cmdReask},             // reaskSpec
		{"usage", "", "", cmdUsage},             // usageSpec
		{"statusline", "", "", cmdStatusline},   // statuslineSpec
		{"summaries", "", "", cmdSummaries},     // summariesSpec
		{"settings", "", "", cmdSettings},       // settingsSpec
		{"labels", "", "", cmdLabels},           // labelsSpec
		{"peer", "", "", cmdPeer},               // peerSpec
		{"stt", "", "", cmdSTT},                 // sttSpec
		{"playbook", "", "", cmdPlaybook},       // playbookSpec
		{"presets", "", "", cmdPresets},         // presetsSpec
		{"archive", "", "", cmdArchive},         // archiveSpec
		{"recall", "", "", cmdRecall},           // args and summary: recallSpec
		{"gpg", "", "", cmdGPG},                 // gpgSpec
		{"passkeys", "", "", cmdPasskeys},       // passkeysSpec
		{"idle", "", "", cmdIdle},               // idleSpec
		{"upgrade", "", "", cmdUpgrade},         // upgradeSpec
		{"signin", "", "", cmdSignin},           // signinSpec
		{"whoami", "", "", cmdWhoami},           // whoamiSpec
		{"api", "", "", cmdAPI},                 // apiSpec
		{"steward", "", "", cmdSteward},         // stewardSpec
		{"version", "", "print this binary's version (also -v, -V or --version)", nil}, // cmdVersion; no verbs, like help
		{"help", "[COMMAND]", "this help", nil},
	}
	// A command on a spec takes its usage line and summary from it.
	for i := range commands {
		if s := specs[commands[i].name]; s != nil {
			commands[i].args, commands[i].summary = s.usageLine(), s.summary
		}
	}
}

// specs are the commands described by a cmdSpec (spec.go): every command
// but help and version (the conformance test holds it).
var specs = map[string]*cmdSpec{
	"usage":       usageSpec,
	"statusline":  statuslineSpec,
	"publish":     publishSpec,
	"land":        landSpec,
	"handoff":     handoffSpec,
	"prompt":      promptSpec,
	"attach":      attachSpec,
	"watch":       watchSpec,
	"report":      reportSpec,
	"push":        pushSpec,
	"read":        readSpec,
	"ledger":      ledgerSpec,
	"log":         logSpec,
	"shadow":      shadowSpec,
	"board":       boardSpec,
	"agents":      agentsSpec,
	"archive":     archiveSpec,
	"coordinator": coordinatorSpec,
	"gpg":         gpgSpec,
	"passkeys":    passkeysSpec,
	"loop":        loopSpec,
	"standing":    standingSpec,
	"hook":        hookSpec,
	"stt":         sttSpec,
	"todo":        todoSpec,
	"pages":       pagesSpec,
	"recall":      recallSpec,
	"shelved":     shelvedSpec,
	"inspect":     inspectSpec,
	"model":       modelSpec,
	"models":      modelsSpec,
	"plan":        planSpec,
	startCmd:      handoffStartSpec,
	"cancel":      cancelSpec,
	"hold":        holdSpec,
	"queue":       queueSpec,
	"skill":       skillSpec,
	"mod":         modSpec,
	"mark":        markSpec,
	"show":        showSpec,
	"deliver":     deliverSpec,
	"scratch":     scratchSpec,
	"park":        parkSpec,
	"restart":     restartSpec,
	"parked":      parkedSpec,
	"resume":      resumeSpec,
	"sweep":       sweepSpec,
	"unmark":      unmarkSpec,
	"reask":       reaskSpec,
	"summaries":   summariesSpec,
	"settings":    settingsSpec,
	"labels":      labelsSpec,
	"peer":        peerSpec,
	"playbook":    playbookSpec,
	"presets":     presetsSpec,
	"idle":        idleSpec,
	"upgrade":     upgradeSpec,
	"signin":      signinSpec,
	"whoami":      whoamiSpec,
	"pushhook":    pushhookSpec,
	"api":         apiSpec,
	"steward":     stewardSpec,
}

// IsCommand reports whether name is a subcommand (main uses it to choose
// between the CLI and the server).
func IsCommand(name string) bool {
	if _, ok := oldNames[name]; ok {
		return true
	}
	for _, c := range commands {
		if c.name == name {
			return true
		}
	}
	return false
}

// Summary lists the subcommands, for the server's -h.
func Summary() string {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, c := range commands {
		fmt.Fprintf(tw, "  comebye %s\t%s\n", c.name, c.summary+alsoSpelled(c.name))
	}
	tw.Flush()
	return b.String()
}

// alsoSpelled notes a command's former name in the command list.
func alsoSpelled(name string) string {
	if old := formerName(name); old != "" {
		return " (also spelled `comebye " + old + "`)"
	}
	return ""
}

// usageError is a mistake in the command line (exit status 2).
type usageError struct{ msg string }

func (u *usageError) Error() string { return u.msg }

func usageErr(format string, a ...any) error { return &usageError{fmt.Sprintf(format, a...)} }

// Run runs a subcommand (args[0]) and returns the exit status: 0 on
// success, 1 when the call failed, 2 for a usage error.
func Run(args []string, e *Env) int {
	if e.Now == nil {
		e.Now = time.Now
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		if len(args) > 1 {
			if args[1] == "version" {
				cmdVersion(e, []string{"--help"})
				return 0
			}
			words, old := commandWords(args[1:])
			if s := specs[words[0]]; s != nil {
				hintRename(e, old, args)
				writeCmdHelp(e.Stdout, s, s.flagSet())
				return 0
			}
		}
		help(e.Stdout)
		return 0
	}
	args, old := commandWords(args)
	hintRename(e, old, args[1:])
	for _, c := range commands {
		run := c.run
		if c.name == "version" {
			run = cmdVersion // verbless like help, so it stays off the spec allow-list
		}
		if c.name != args[0] || run == nil {
			continue
		}
		err := run(e, args[1:])
		var ue *usageError
		var es exitStatus
		switch {
		case err == nil, errors.Is(err, errHelpShown):
			return 0
		case errors.Is(err, errNotIdle):
			return 1
		case errors.As(err, &es):
			return int(es)
		case errors.As(err, &ue):
			fmt.Fprintf(e.Stderr, "comebye %s: %s\nusage: comebye %s %s\n", c.name, ue.msg, c.name, c.args)
			if s := specs[c.name]; s != nil && len(s.verbs) > 0 {
				fmt.Fprintf(e.Stderr, "`comebye %s --help` (or `comebye %s VERB --help`) shows the flags and examples.\n", c.name, c.name)
			} else {
				fmt.Fprintf(e.Stderr, "`comebye %s --help` shows the flags and examples.\n", c.name)
			}
			return 2
		default:
			fmt.Fprintf(e.Stderr, "comebye %s: %s\n", c.name, err)
			return 1
		}
	}
	unknownCommand(e, args[0])
	return 2
}

func help(w io.Writer) {
	fmt.Fprint(w, `comebye: the coordinator's command line for Comebye.

Usage:
`)
	for _, c := range commands {
		fmt.Fprintf(w, "  comebye %s %s\n      %s\n", c.name, c.args, c.summary+alsoSpelled(c.name))
	}
	fmt.Fprint(w, `
AGENT is a host-qualified id (lab/w1Q:p1), a pane id on this host
(w1Q:p1) or an agent name; an ambiguous name is refused.

The CLI talks to the local Comebye (COMEBYE_URL, default `+DefaultURL+`)
with the agent token in its state directory (COMEBYE_STATE_DIR), as the
restricted agent role; $HERDR_PANE_ID identifies the calling agent (or
$COMEBYE_AGENT_ID, for an agent a holder runs).
"comebye serve" runs the server (see comebye serve -h). Bare comebye, or
comebye with only server flags, still starts it outside an agent
environment, but that spelling is deprecated; in an agent's environment
($HERDR_PANE_ID or $COMEBYE_AGENT_ID set) bare comebye prints a short home
view instead.
`)
}

// parse parses flags that may come before, between or after positional
// arguments, and returns the positional ones.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, &helpError{fs}
			}
			// pos so far: a spec command names the verb in its error.
			return pos, usageErr("%v", err)
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, nil
		}
		// A lone "-" is an argument (stdin), and so is everything after
		// "--" (fs.Parse consumed it already when it stopped there).
		if len(args) > len(rest) && args[len(args)-len(rest)-1] == "--" {
			return append(pos, rest...), nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// jsonOut prints v as JSON: indented on a terminal, compact otherwise
// (piped to jq or read by an agent).
func jsonOut(e *Env, v any) error {
	enc := json.NewEncoder(e.Stdout)
	if e.TTY {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

// rawJSON prints a JSON answer as jsonOut does.
func rawJSON(e *Env, data []byte) error {
	var b bytes.Buffer
	var err error
	if e.TTY {
		err = json.Indent(&b, data, "", "  ")
	} else {
		err = json.Compact(&b, data)
	}
	if err != nil {
		_, err := e.Stdout.Write(data)
		return err
	}
	b.WriteByte('\n')
	_, err = e.Stdout.Write(b.Bytes())
	return err
}

// readInput reads FILE, or stdin for "-".
func readInput(e *Env, arg string, limit int64) (string, error) {
	var r io.Reader
	if arg == "-" {
		r = e.Stdin
	} else {
		f, err := os.Open(arg)
		if err != nil {
			return "", err
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) > limit {
		return "", fmt.Errorf("%s is larger than %d bytes", arg, limit)
	}
	return string(b), nil
}

// statusText is the STATUS column: the status, and for a working worker that
// has written nothing for a long time, how long it has been quiet.
func statusText(e *Env, r agentRow) string {
	if r.QuietSince == nil {
		return r.Status
	}
	return r.Status + " (quiet " + strings.TrimSuffix(ago(e, *r.QuietSince), " ago") + ")"
}

func ago(e *Env, t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := e.Now().Sub(t)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ---- agents ----

type agentRow struct {
	ID     string `json:"id"`
	Host   string `json:"host"`
	PaneID string `json:"pane_id"`
	Name   string `json:"name,omitempty"`
	Kind   string `json:"kind,omitempty"`
	// Model and Thinking are known for ledger workers: what the handoff
	// asked for (empty: the agent's default, or an agent not handed off).
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	Status   string `json:"status"`
	Project  string `json:"project,omitempty"`
	Branch   string `json:"branch,omitempty"`
	CWD      string `json:"cwd,omitempty"`
	// Role: coordinator, worker (a ledger handoff or a linked worktree),
	// home (a repository's primary checkout) or "".
	Role string `json:"role,omitempty"`
	// Side is the agent's side, work or personal, while the hub's side check
	// is on (comebye labels); empty while it is off.
	Side string `json:"side,omitempty"`
	// Main marks the main coordinator: the one events nobody owns go to.
	Main   bool   `json:"main,omitempty"`
	Ledger string `json:"ledger_status,omitempty"`
	Self   bool   `json:"self,omitempty"`
	// Instance is the host's incarnation: it differs when a host name has
	// been taken over by another machine (--json only).
	Instance string `json:"instance,omitempty"`
	// QuietSince is set on a working worker whose session file has not been
	// written since then (the hub's quiet mark).
	QuietSince *time.Time `json:"quiet_since,omitempty"`
	// RunningSec, Note, NoteAt and NoteAgeSec are filled by --long: how long
	// the handoff has run, and its latest progress note with its age.
	RunningSec int64      `json:"running_sec,omitempty"`
	Note       string     `json:"note,omitempty"`
	NoteAt     *time.Time `json:"note_at,omitempty"`
	NoteAgeSec int64      `json:"note_age_sec,omitempty"`
}

func baseName(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// worktreeParts matches a worker's checkout under ~/.worktrees, laid out
// by name (<repo>/<branch>) or by origin (<host>/<owner>/<repo>/<branch>):
// see wtpath.
func worktreeParts(cwd string) (repo, branch string, ok bool) {
	return wtpath.Parse(cwd)
}

// agentsOpts are agents's flags (agentsSpec.flags binds them).
type agentsOpts struct {
	outOpts
	login string
	hostF string
	long  bool
	overF string
}

func (o *agentsOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.hostF, "host", "", "only this host's agents")
	fs.BoolVar(&o.long, "long", false, "only workers that have run longer than --over, with their latest progress note and its age")
	fs.StringVar(&o.overF, "over", "2h", "with --long, how long a worker must have run (a duration such as 90m or 2h)")
	fs.StringVar(&o.login, "login", "", readLoginUsage)
	o.bindOut(fs)
}

// agentsList is agents's items: agentRow, coordinators first, then by
// project.
var agentsList = &listSpec{
	cmd:      "agents",
	noun:     "agents",
	defaults: []string{"id", "name", "kind", "status", "project", "role"},
	fields: []string{"id", "name", "kind", "status", "project", "role", "side", "host", "pane_id", "model", "thinking", "branch",
		"cwd", "main", "ledger_status", "self", "instance", "quiet_since", "running_sec", "note", "note_at", "note_age_sec"},
	extras: []string{"hosts"},
	next:   []string{"`comebye read AGENT` prints an agent's last messages", "`comebye prompt AGENT TEXT` sends it one"},
}

var agentsSpec = &cmdSpec{
	name:         "agents",
	flags:        func(fs *flag.FlagSet) { new(agentsOpts).bind(fs) },
	summary:      "every agent on every host: project, branch, status, role; --long lists only workers running longer than --over, with their latest progress note and its age",
	list:         agentsList,
	placeholders: map[string]string{"host": "HOST", "over": "DURATION", "login": "LOGIN", "fields": "a,b|all", "limit": "N"},
	examples: []string{
		`comebye agents`,
		`comebye agents --host myhost --json --login you@example.com`,
		`comebye agents --long --over 90m`,
	},
}

func cmdAgents(e *Env, args []string) error {
	var o agentsOpts
	fs := flag.NewFlagSet("agents", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, agentsSpec, fs, args)
	if err != nil {
		return err
	}
	hostF, long, overF := &o.hostF, &o.long, &o.overF
	if err := noArgs(pos); err != nil {
		return err
	}
	if err := o.check(); err != nil {
		return err
	}
	over, derr := time.ParseDuration(*overF)
	if derr != nil || over < 0 {
		return usageErr("--over wants a duration such as 90m or 2h, not %q", *overF)
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	c.readAs(e, o.login)
	defer c.workSideNote(e)
	ar, err := c.getAgents()
	if err != nil {
		return err
	}
	if err := knownHost(ar, *hostF); err != nil {
		return err
	}
	who, _ := c.getWhoami()
	lg, _ := c.getLedger() // optional: no hub, no ledger
	sides := agentSides(c) // optional too: nil while the side check is off
	entries := map[string]apiEntry{}
	roles := map[string]apiRole{}
	if lg != nil {
		for _, en := range lg.Entries {
			if en.AgentID != "" && onBoard(en.Status) {
				entries[en.AgentID] = en
			}
		}
		roles = lg.Roles
	}
	var rows []agentRow
	now := e.Now()
	for _, a := range ar.Agents {
		if *hostF != "" && a.Host != *hostF {
			continue
		}
		r := agentRow{ID: a.ID, Host: a.Host, PaneID: a.PaneID, Name: a.Name, Kind: a.Agent, Status: a.Status, CWD: a.CWD, Instance: a.Instance}
		if a.Status == "working" {
			r.QuietSince = a.QuietSince
		}
		en, isEntry := entries[a.ID]
		if isEntry && en.HostInstance != "" && a.Instance != "" && en.HostInstance != a.Instance {
			isEntry = false // an earlier machine of that name
		}
		wtRepo, wtBranch, inWT := worktreeParts(a.CWD)
		switch {
		case a.Worktree != nil && a.Worktree.Repo != "":
			r.Project, r.Branch = a.Worktree.Repo, a.Worktree.Branch
		case isEntry:
			r.Project, r.Branch = en.RepoName, en.Branch
		case inWT:
			r.Project, r.Branch = wtRepo, wtBranch
		case a.CWD != "":
			r.Project = baseName(a.CWD)
		}
		if isEntry {
			r.Ledger = en.Status
			r.Model, r.Thinking = en.Model, en.Thinking
			if r.Branch == "" {
				r.Branch = en.Branch
			}
			if *long {
				if a.Status != "working" || en.CreatedAt.IsZero() || now.Sub(en.CreatedAt) < over {
					continue
				}
				r.RunningSec = int64(now.Sub(en.CreatedAt).Seconds())
				if en.Progress != nil && en.Progress.Text != "" {
					at := en.Progress.At
					r.Note, r.NoteAt, r.NoteAgeSec = en.Progress.Text, &at, int64(now.Sub(at).Seconds())
				}
			}
		} else if *long {
			continue
		}
		switch {
		case roles[a.ID].Role == "coordinator" && (roles[a.ID].Name == "" || a.Name == "" || roles[a.ID].Name == a.Name):
			r.Role = "coordinator"
			r.Main = roles[a.ID].Main
		case isEntry || (a.Worktree != nil && a.Worktree.Linked) || inWT:
			r.Role = "worker"
		case a.Worktree != nil:
			r.Role = "home"
		}
		r.Self = who != nil && who.Agent != "" && who.Agent == a.ID
		r.Side = sides[a.ID]
		rows = append(rows, r)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if (a.Role == "coordinator") != (b.Role == "coordinator") {
			return a.Role == "coordinator"
		}
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		if (a.Role == "worker") != (b.Role == "worker") {
			return b.Role == "worker"
		}
		return a.ID < b.ID
	})
	l := listOut[agentRow]{items: rows, extra: map[string]any{"hosts": ar.Hosts}}
	switch {
	case *long && *hostF != "":
		l.searched = fmt.Sprintf("on host %s have run longer than %s (--long)", *hostF, *overF)
	case *long:
		l.searched = fmt.Sprintf("have run longer than %s (--long)", *overF)
		l.hints = []string{"`comebye agents --long --over 30m` looks at shorter runs"}
	case *hostF != "":
		l.searched = "on host " + *hostF
		l.hints = []string{"`comebye agents` lists every host's agents"}
	default:
		l.searched = "on any host"
	}
	return emitList(e, &o.outOpts, agentsList, l, func(rows []agentRow, total string) error {
		return printAgents(e, &o, ar, rows, total)
	})
}

// printAgents is agents's table (or --long's lines), then the peers that
// did not answer.
func printAgents(e *Env, o *agentsOpts, ar *agentsResp, rows []agentRow, total string) error {
	hostF, long := &o.hostF, &o.long
	if *long {
		for _, r := range rows {
			fmt.Fprintf(e.Stdout, "%s  %s  running %s  %s\n", r.ID, dash(r.Name), shortDur(time.Duration(r.RunningSec)*time.Second), dash(r.Branch))
			if r.Note == "" {
				fmt.Fprintln(e.Stdout, "  no progress note yet")
			} else {
				fmt.Fprintf(e.Stdout, "  note %s ago: %s\n", shortDur(time.Duration(r.NoteAgeSec)*time.Second), o.cell(r.Note))
			}
		}
		fmt.Fprintln(e.Stdout, total)
		return nil
	}
	tw := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
	if len(rows) > 0 {
		fmt.Fprintln(tw, "AGENT\tNAME\tKIND\tMODEL\tSTATUS\tPROJECT\tBRANCH\tROLE\tSIDE")
	}
	for _, r := range rows {
		role := r.Role
		if r.Main {
			role += " (main)"
		}
		if r.Ledger != "" && r.Ledger != "running" {
			role += " (" + r.Ledger + ")"
		}
		if r.Self {
			role = strings.TrimSpace(role + " (you)")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, dash(r.Name), dash(r.Kind), dash(modelLabel(r.Model, r.Thinking)), statusText(e, r), dash(r.Project), dash(r.Branch), dash(role), dash(r.Side))
	}
	tw.Flush()
	fmt.Fprintln(e.Stdout, total)
	for _, h := range ar.Hosts {
		if !h.Local && h.Status != "ok" && (*hostF == "" || *hostF == h.Name) {
			// "peer gateway unreachable: dns (since 3h ago): cannot resolve
			// ..." - the class names what broke, the since for how long,
			// the error how to fix it - instead of a bare error string.
			if h.Status == "connecting" {
				fmt.Fprintf(e.Stdout, "peer %s: connecting, not reached yet\n", h.Name)
				continue
			}
			why := "unreachable"
			if h.Class != "" {
				why = h.Class
			}
			since := ""
			if h.Since != nil {
				if a := ago(e, *h.Since); a != "" {
					since = " (since " + a + ")"
				}
			}
			fmt.Fprintf(e.Stdout, "peer %s unreachable: %s%s", h.Name, why, since)
			if h.Error != "" {
				fmt.Fprintf(e.Stdout, ": %s", h.Error)
			}
			// Which address last answered, when the peer has more than one.
			if h.Addr != "" {
				fmt.Fprintf(e.Stdout, " (last answered at %s)", h.Addr)
			}
			fmt.Fprint(e.Stdout, "\n")
			fmt.Fprintln(e.Stdout, "  its agents are not listed; the hub keeps retrying")
		}
	}
	for _, w := range versionWarnings(ar.Hosts) {
		if *hostF == "" || strings.Contains(w, "host "+*hostF+" ") {
			fmt.Fprintln(e.Stdout, w)
		}
	}
	return nil
}

// shortDur renders a duration compactly: 45s, 12m, 3h, 2d.
func shortDur(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// versionWarnings lists one line per reachable peer whose version differs
// from the hub's, or that reports none (too old to send the header).
func versionWarnings(hosts []apiHost) []string {
	hub := ""
	for _, h := range hosts {
		if h.Local {
			hub = h.Version
		}
	}
	var out []string
	for _, h := range hosts {
		switch {
		case h.Local || h.Status != "ok" || hub == "":
		case h.Version == "":
			out = append(out, fmt.Sprintf("warning: host %s does not report its version (too old?); the hub runs %s", h.Name, hub))
		case h.Version != hub:
			out = append(out, fmt.Sprintf("warning: host %s runs %s, the hub runs %s; upgrade the one that is behind (comebye upgrade on that host)", h.Name, h.Version, hub))
		}
	}
	return out
}

// knownHost: a --host filter that names no host the hub knows is a usage
// error ("no such host"), not an empty list.
// checkHost is knownHost for a command's --host: a host the hub does not
// know is a usage error. When the hub cannot list its hosts the command's
// own call says what went wrong.
func checkHost(c *client, host string) error {
	if host == "" {
		return nil
	}
	ar, err := c.getAgents()
	if err != nil {
		return nil
	}
	return knownHost(ar, host)
}

func knownHost(ar *agentsResp, host string) error {
	if host == "" || len(ar.Hosts) == 0 {
		return nil // no filter, or a hub too old to list its hosts
	}
	var names []string
	for _, h := range ar.Hosts {
		if h.Name == host {
			return nil
		}
		names = append(names, h.Name)
	}
	for _, a := range ar.Agents {
		if a.Host == host {
			return nil
		}
	}
	sort.Strings(names)
	return usageErr("no such host %q (the hub knows %s)", host, strings.Join(names, ", "))
}

// ---- ledger ----

// ledgerOpts are ledger's flags (ledgerSpec.flags binds them).
type ledgerOpts struct {
	outOpts
	login        string
	active       bool
	archivedOnly bool
}

func (o *ledgerOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.active, "active", false, "hide removed and failed handoffs")
	fs.BoolVar(&o.archivedOnly, "archived", false, "show only the archived handoffs (`comebye shelved` lists them with what they hold)")
	fs.StringVar(&o.login, "login", "", readLoginUsage)
	o.bindOut(fs)
}

// ledgerList is the ledger's items: the hub's ledger entries (entryView in
// internal/server/handoff.go), oldest first.
var ledgerList = &listSpec{
	cmd:      "ledger",
	noun:     "handoffs",
	defaults: []string{"id", "status", "host", "repo_name", "branch", "agent_name"},
	fields: []string{"id", "status", "host", "repo_name", "branch", "agent_name", "agent_id", "pane_id", "host_instance",
		"repo", "base", "worktree", "kind", "purpose", "model", "thinking", "brief", "from", "error", "created_at",
		"finished_at", "removed_at", "final_report", "report_at", "report_source", "report_age", "newer_reply_age",
		"loop", "loop_every_minutes", "standing", "last_pass_at", "last_pass_report", "progress", "plan_id", "after", "wait_kind",
		"wait_note", "hold", "replaced", "callback", "mark", "archive", "approval", "land_check", "live", "candidate", "checks", "queue"},
	tail:      true,
	next:      []string{"`comebye read ID --report` prints a handoff's final report", "`comebye inspect AGENT` checks a worker's git state"},
	extras:    []string{"marks", "roles"},
	allExtras: []string{"asks", "plans"},
}

var ledgerSpec = &cmdSpec{
	name:         "ledger",
	flags:        func(fs *flag.FlagSet) { new(ledgerOpts).bind(fs) },
	summary:      "the hub's handoffs: status, branch, worker, report, marks, hints; --archived shows only the archived ones",
	list:         ledgerList,
	placeholders: map[string]string{"login": "LOGIN", "fields": "a,b|all", "limit": "N"},
	examples: []string{
		`comebye ledger --active --login you@example.com`,
		`comebye ledger --json --fields id,status,final_report --limit 5`,
		`comebye ledger --archived --json --fields all --full`,
	},
}

func cmdLedger(e *Env, args []string) error {
	var o ledgerOpts
	fs := flag.NewFlagSet("ledger", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, ledgerSpec, fs, args)
	if err != nil {
		return err
	}
	if err := noArgs(pos); err != nil {
		return err
	}
	if err := o.check(); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	c.readAs(e, o.login)
	defer c.workSideNote(e)
	data, err := c.raw("GET", "/api/ledger", nil, nil)
	if err != nil {
		return err
	}
	var lg ledgerResp
	var all map[string]json.RawMessage
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &lg); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	if err := json.Unmarshal(all["entries"], &raw); err != nil && all["entries"] != nil {
		return err
	}
	// The filters, once, for the table and the JSON alike.
	l := listOut[apiEntry]{extra: map[string]any{}, more: map[string]any{}}
	switch {
	case o.active:
		l.searched = "match --active (removed and failed ones hidden)"
		l.hints = []string{"`comebye ledger` lists every handoff"}
	case o.archivedOnly:
		l.searched = "are archived"
		l.hints = []string{"`comebye ledger` lists every handoff"}
	default:
		l.hints = []string{"`comebye handoff --help` says how to start one"}
	}
	for i, en := range lg.Entries {
		if o.active && (en.Status == "removed" || en.Status == "failed") {
			continue
		}
		if o.archivedOnly && en.Status != "archived" {
			continue
		}
		l.items = append(l.items, en)
		if i < len(raw) {
			l.raw = append(l.raw, raw[i])
		}
	}
	if len(l.raw) != len(l.items) {
		l.raw = nil
	}
	for _, k := range ledgerList.extras {
		if v, ok := all[k]; ok {
			l.extra[k] = v
		}
	}
	for _, k := range ledgerList.allExtras {
		if v, ok := all[k]; ok {
			l.more[k] = v
		}
	}
	return emitList(e, &o.outOpts, ledgerList, l, func(entries []apiEntry, total string) error {
		return printLedger(e, &o.outOpts, &lg, entries, total)
	})
}

// printLedger is the ledger's table, then the marks and asks.
func printLedger(e *Env, o *outOpts, lg *ledgerResp, entries []apiEntry, total string) error {
	tw := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
	if len(entries) > 0 {
		fmt.Fprintln(tw, "ENTRY\tSTATUS\tHOST\tREPO\tBRANCH\tWORKER\tMODEL\tREPORT\tNOTES")
	}
	for _, en := range entries {
		worker := en.AgentName
		if en.AgentID != "" {
			worker = strings.TrimSpace(worker + " " + en.AgentID)
		}
		var notes []string
		switch {
		case en.Status == "removed" || en.Status == "failed" || en.Status == "lost":
		case en.Live.Present:
			notes = append(notes, "agent "+en.Live.Status)
		case en.AgentID != "":
			notes = append(notes, "agent gone")
		}
		if en.Candidate {
			into := "its base"
			if en.Checks != nil && en.Checks.BaseUsed != "" {
				into = en.Checks.BaseUsed
			}
			notes = append(notes, "candidate: finished, clean and merged into "+into)
		} else if en.Checks != nil && (en.Status == "finished" || en.Status == "landed") {
			if en.Checks.Dirty {
				notes = append(notes, "uncommitted changes")
			}
			if en.Checks.Unmerged > 0 {
				notes = append(notes, fmt.Sprintf("not merged: %d commits not in %s", en.Checks.Unmerged, dash(en.Checks.BaseUsed)))
			}
			if en.Checks.OffHead != nil {
				notes = append(notes, "commits checked out in the worktree are not in the default branch")
			}
			if en.Checks.Unmerged == 0 && en.Checks.OffHead == nil && en.Checks.Own != nil && *en.Checks.Own == 0 {
				notes = append(notes, "no commits of its own: follows the idle clock")
			}
		}
		if a := en.Approval; a != nil {
			notes = append(notes, "landing approved by "+dash(a.By)+": "+dash(a.Note))
		}
		if l := en.LandCheck; l != nil {
			switch {
			case l.OK && len(l.Landed) > 0:
				notes = append(notes, "landed on "+dash(l.Base)+" as "+strings.Join(shortSHAs(l.Landed), ", "))
			case l.OK:
				notes = append(notes, "landed on "+dash(l.Base))
			default:
				notes = append(notes, "landing check failed: "+dash(l.Verdict))
			}
		}
		if en.Loop != "" && en.Status != "removed" && en.Status != "failed" {
			notes = append(notes, loopNote(e, en))
		}
		if en.Standing != "" && en.Status != "removed" && en.Status != "failed" {
			notes = append(notes, "standing: "+en.Standing)
		}
		if en.PlanID != "" {
			notes = append(notes, "plan "+en.PlanID)
		}
		if en.Replaced != nil && (en.Status == "failed" || en.Status == "removed") {
			notes = append(notes, "replaced by "+en.Replaced.By)
		}
		if en.ModelWhy != "" && en.Model != "" {
			notes = append(notes, "model: "+en.ModelWhy)
		}
		if en.Status == "waiting" && en.Hold != nil {
			notes = append(notes, en.Hold.text(en.After)+" (`comebye handoff start "+en.ID+"` starts it, `comebye hold "+en.ID+" --clear` puts it back in its queue)")
		} else if en.Status == "waiting" && en.WaitKind == "cap" && len(en.After) == 0 {
			notes = append(notes, en.WaitNote+" (`comebye handoff start "+en.ID+"` starts it now)")
		} else if en.Status == "waiting" && en.WaitKind == "not_ready" {
			notes = append(notes, en.WaitNote+" (`comebye handoff start "+en.ID+"` starts it anyway)")
		} else if en.Status == "waiting" {
			notes = append(notes, "waiting for "+strings.Join(en.After, ", ")+" to report (`comebye handoff start "+en.ID+"` starts it now)")
		}
		if en.Callback != nil {
			cb := "callback " + en.Callback.State
			if en.Callback.To != "" {
				cb += " to " + en.Callback.To
			}
			notes = append(notes, cb)
		}
		if en.Mark != nil {
			notes = append(notes, "marked by "+dash(en.Mark.By)+": "+dash(en.Mark.Reason))
			if a := askText(en.Mark.Ask); a != "" {
				notes = append(notes, a)
			}
		}
		if u := en.Unmarked; u != nil && en.Mark == nil && e.Now().Sub(u.At) < unmarkShown {
			notes = append(notes, unmarkText(u))
		}
		if k := en.Kept; k != nil && en.Mark == nil {
			notes = append(notes, "kept by "+dash(k.By)+" "+ago(e, k.At)+": not marked again until its next round of work ends")
		}
		if x := en.Archive; x != nil {
			n := "archived " + ago(e, x.At) + " by " + dash(x.By) + ": " + dash(x.Why)
			if x.BuildFreed > 0 {
				n += "; freed " + buildout.Human(x.BuildFreed) + " of build output"
			}
			notes = append(notes, n)
		}
		if en.Error != "" {
			notes = append(notes, "error: "+en.Error)
		}
		report := "no"
		if en.FinalReport != "" {
			report = "yes, " + reportAgeShort(e, en)
		} else if en.Status == "running" {
			report = "-"
		}
		if r := newerReply(en); r != nil {
			report += ", newer reply " + ago(e, *r)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", en.ID, en.Status, en.Host, dash(en.RepoName), en.Branch, dash(worker), dash(modelLabel(en.Model, en.Thinking)), report, o.cell(strings.Join(notes, "; ")))
	}
	tw.Flush()
	fmt.Fprintln(e.Stdout, total)
	if len(lg.Marks) > 0 {
		fmt.Fprintln(e.Stdout, "\nOther sessions marked ready to remove:")
		for _, m := range lg.Marks {
			fmt.Fprintf(e.Stdout, "  %s %s: marked by %s %s: %s\n", m.AgentID, dash(m.Name), dash(m.By), ago(e, m.At), dash(m.Reason))
			if a := askText(m.Ask); a != "" {
				fmt.Fprintf(e.Stdout, "    %s\n", a)
			}
		}
	}
	var unmarked []apiUnmark
	for _, u := range lg.Unmarks {
		if e.Now().Sub(u.At) < unmarkShown {
			unmarked = append(unmarked, u)
		}
	}
	if len(unmarked) > 0 {
		fmt.Fprintln(e.Stdout, "\nOther sessions the hub unmarked (the user talked to them):")
		for _, u := range unmarked {
			fmt.Fprintf(e.Stdout, "  %s %s: %s\n", u.AgentID, dash(u.Name), unmarkText(&u))
		}
	}
	printAsks(e, lg)
	return nil
}

// unmarkShown is how long `comebye ledger` lists a mark the hub took off.
const unmarkShown = 24 * time.Hour

// unmarkText is one unmark: "unmarked: you chatted with it at 15:04 (marked
// by coordinator: done)".
func unmarkText(u *apiUnmark) string {
	t := dash(u.Reason)
	if u.MarkBy != "" || u.MarkReason != "" {
		t += " (marked by " + dash(u.MarkBy) + ": " + dash(u.MarkReason) + ")"
	}
	return t
}

// ---- read ----

type apiMessage struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Time   string `json:"time"`
	Text   string `json:"text"`
	Note   string `json:"note"`
	Tool   string `json:"tool"`
	Args   string `json:"args"`
	Result string `json:"result"`
	Err    bool   `json:"err"`
	Ms     int64  `json:"ms"`
}

// readOpts are read's flags (readSpec.flags binds them).
type readOpts struct {
	login   string
	asJSON  bool
	lines   int
	report  bool
	summary bool
}

func (o *readOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.IntVar(&o.lines, "lines", 20, "how many recent messages (raw terminal: lines)")
	fs.BoolVar(&o.report, "report", false, "print a worker's final report from the ledger (any other agent: its last reply)")
	fs.BoolVar(&o.summary, "summary", false, "with --report: only the report's Summary and Decisions for the user, and a list of the other sections (the full report is one command away)")
	fs.StringVar(&o.login, "login", "", readLoginUsage)
}

var readSpec = &cmdSpec{
	name:         "read",
	flags:        func(fs *flag.FlagSet) { new(readOpts).bind(fs) },
	summary:      "an agent's recent messages, or its final report (--summary: just its Summary and Decisions for the user)",
	args:         "AGENT",
	placeholders: map[string]string{"lines": "N", "login": "LOGIN"},
	examples: []string{
		`comebye read lab/w1Q:p1 --lines 50`,
		`comebye read feat-x --report --summary`,
		`comebye read feat-x --report --login you@example.com`,
	},
}

func cmdRead(e *Env, args []string) error {
	var o readOpts
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, readSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, lines, report, summary := &o.asJSON, &o.lines, &o.report, &o.summary
	if len(pos) != 1 {
		return usageErr("want exactly one AGENT")
	}
	if *lines < 1 || *lines > 500 {
		return usageErr("--lines must be between 1 and 500")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	c.readAs(e, o.login)
	defer c.workSideNote(e)
	if *summary && !*report {
		return usageErr("--summary goes with --report")
	}
	if *report {
		return readReport(e, c, pos[0], *asJSON, *summary)
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	data, err := c.raw("GET", hostPath(t, "transcript"), url.Values{"limit": {strconv.Itoa(*lines)}}, nil)
	var ae *apiError
	if errors.As(err, &ae) && ae.code == "no_session" {
		// No session file (an agent kind without transcripts): the
		// terminal's recent output instead.
		out, err := c.raw("GET", hostPath(t, "output"), url.Values{"lines": {strconv.Itoa(max(*lines, 40))}}, nil)
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, out)
		}
		var o struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(out, &o)
		fmt.Fprintf(e.Stdout, "%s: no session transcript; recent terminal output:\n\n%s\n", t.label(), strings.TrimRight(o.Text, "\n"))
		return nil
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var tr struct {
		Messages []apiMessage `json:"messages"`
		More     bool         `json:"more"`
	}
	if err := json.Unmarshal(data, &tr); err != nil {
		return fmt.Errorf("unexpected transcript: %v", err)
	}
	status := ""
	if t.Live != nil {
		status = " · " + t.Live.Status
	}
	fmt.Fprintf(e.Stdout, "%s%s · last %d messages\n", t.label(), status, len(tr.Messages))
	for _, m := range tr.Messages {
		renderMessage(e.Stdout, m)
	}
	return nil
}

func renderMessage(w io.Writer, m apiMessage) {
	when := ""
	if t, err := time.Parse(time.RFC3339Nano, m.Time); err == nil {
		when = " · " + t.Local().Format("Jan 2 15:04")
	}
	switch m.Kind {
	case "user", "assistant":
		fmt.Fprintf(w, "\n── %s%s\n%s\n", m.Kind, when, strings.TrimRight(m.Text, "\n"))
	case "tool":
		res := "running"
		switch {
		case m.Err:
			res = "error"
		case m.Result != "" || m.Ms > 0:
			res = "ok"
		}
		first, _, _ := strings.Cut(strings.TrimSpace(m.Result), "\n")
		if len(first) > 120 {
			first = first[:120] + "…"
		}
		args := m.Args
		if len(args) > 160 {
			args = args[:160] + "…"
		}
		line := fmt.Sprintf("  · %s %s → %s", m.Tool, args, res)
		if first != "" {
			line += ": " + first
		}
		fmt.Fprintln(w, line)
	default:
		if t := strings.TrimSpace(m.Note + m.Text); t != "" {
			fmt.Fprintf(w, "\n── %s%s\n%s\n", m.Kind, when, t)
		}
	}
}

// readReport prints the final report of a ledger worker: AGENT is a
// worker's agent (live or not) or a ledger entry id.
func readReport(e *Env, c *client, arg string, asJSON, summary bool) error {
	lg, err := c.getLedger()
	if err != nil {
		return err
	}
	var found *apiEntry
	for i := range lg.Entries {
		if lg.Entries[i].ID == arg {
			found = &lg.Entries[i]
		}
	}
	if found == nil {
		ids := map[string]bool{arg: true}
		if t, err := c.resolve(arg); err == nil {
			ids[t.ID] = true
		}
		for i := len(lg.Entries) - 1; i >= 0 && found == nil; i-- {
			en := &lg.Entries[i]
			if ids[en.AgentID] || (en.AgentName != "" && en.AgentName == arg) || en.Branch == arg {
				found = en
			}
		}
	}
	if found == nil {
		return lastReply(e, c, arg, asJSON)
	}
	if found.FinalReport == "" && !asJSON {
		if r := newerReply(*found); r != nil {
			// No report yet, but a pass ended: its last reply is what there is.
			fmt.Fprintf(e.Stdout, "%s on %s/%s (%s, %s) has no final report yet. Its last reply, from %s (a pass that ended without a report; not a report):\n\n%s\n",
				dash(found.AgentName), found.RepoName, found.Branch, found.ID, found.Status, ago(e, *r), strings.TrimRight(found.LastPassReport, "\n"))
			return nil
		}
		return fmt.Errorf("%s (%s) has no final report yet (status %s%s)", found.Branch, found.ID, found.Status, replacedNote(*found))
	}
	var hub *apiHubCheck
	if found.FinalReport != "" {
		var h apiHubCheck
		if err := c.call("GET", "/api/ledger/"+url.PathEscape(found.ID)+"/hubcheck", nil, nil, &h); err == nil {
			hub = &h
		}
	}
	if asJSON {
		out := map[string]any{"entry": found.ID, "agent_id": found.AgentID, "branch": found.Branch, "status": found.Status, "final_report": found.FinalReport, "hub_checked": hub,
			"report_at": found.ReportAt, "report_seq": found.ReportSeq, "report_source": found.ReportSource}
		if found.Replaced != nil {
			out["replaced"] = found.Replaced
		}
		if found.FinalReport != "" {
			out["report_age"] = reportAgeShort(e, *found)
		}
		if r := newerReply(*found); r != nil {
			out["newer_reply"] = found.LastPassReport
			out["newer_reply_at"] = r
			out["newer_reply_age"] = ago(e, *r)
		}
		return jsonOut(e, out)
	}
	body := strings.TrimRight(found.FinalReport, "\n")
	title := "Final report"
	if summary {
		body, title = summarizeReport(body, found.ID), "Summary of the final report"
	}
	fmt.Fprintf(e.Stdout, "%s of %s on %s/%s (%s, %s, %s):\n", title, dash(found.AgentName), found.RepoName, found.Branch, found.ID, found.Status, reportAgeLong(e, *found))
	if found.Replaced != nil {
		fmt.Fprintf(e.Stdout, "Marked as replaced%s\n", replacedNote(*found))
	}
	if r := newerReply(*found); r != nil {
		fmt.Fprintf(e.Stdout, "Note: the worker's last reply, from %s, is newer than this report; it is shown after it.\n", ago(e, *r))
	}
	fmt.Fprintf(e.Stdout, "\n%s\n", body)
	printHubCheck(e.Stdout, hub)
	if r := newerReply(*found); r != nil {
		fmt.Fprintf(e.Stdout, "\n── Newer: the worker's last reply, from %s (a turn that ended without a report: not a report)\n\n%s\n", ago(e, *r), strings.TrimRight(found.LastPassReport, "\n"))
	}
	return nil
}

// reportAgeShort says how old an entry's report is: "2h ago", or "age
// unknown" for a report from before the hub recorded report times.
func reportAgeShort(e *Env, en apiEntry) string {
	if en.ReportAt == nil {
		return "age unknown"
	}
	return ago(e, *en.ReportAt)
}

// reportAgeLong is the read --report header's account of the report: which
// one it is and how old ("report 3 from 2h ago").
func reportAgeLong(e *Env, en apiEntry) string {
	what := "report"
	switch {
	case en.ReportSource != "explicit":
		what = "report (its last reply, taken by the hub)"
	case en.ReportSeq > 1:
		what = fmt.Sprintf("report %d", en.ReportSeq)
	}
	if en.ReportAt == nil {
		return what + " from an unrecorded time (before report times were kept)"
	}
	return what + " from " + ago(e, *en.ReportAt)
}

// newerReply is when the reply kept beside the report was written, when it
// is newer than the report (nil otherwise).
func newerReply(en apiEntry) *time.Time {
	r := en.LastPassReportAt
	if en.LastPassReport == "" || r == nil || (en.ReportAt != nil && !r.After(*en.ReportAt)) {
		return nil
	}
	return r
}

// apiHubCheck is the hub's check of a report (GET /api/ledger/ID/hubcheck).
type apiHubCheck struct {
	Items []struct {
		Kind  string `json:"kind"`
		State string `json:"state"`
		Text  string `json:"text"`
	} `json:"items"`
	Contradictions int    `json:"contradictions"`
	Note           string `json:"note"`
}

// printHubCheck prints the hub-checked block that goes beside a report: facts
// the hub looked up itself, and the report's claims that they contradict.
func printHubCheck(w io.Writer, h *apiHubCheck) {
	if h == nil || (len(h.Items) == 0 && h.Note == "") {
		return
	}
	title := "Hub-checked (the hub looked these up; the report above is the worker's own word)"
	if h.Contradictions > 0 {
		title = fmt.Sprintf("Hub-checked: %d claim(s) in the report CONTRADICT what the hub found", h.Contradictions)
	}
	fmt.Fprintf(w, "\n── %s\n", title)
	if h.Note != "" {
		fmt.Fprintf(w, "   %s\n", h.Note)
	}
	for _, it := range h.Items {
		mark := map[string]string{"ok": "✓", "warn": "!", "bad": "✗"}[it.State]
		if mark == "" {
			mark = "·"
		}
		fmt.Fprintf(w, " %s %s\n", mark, it.Text)
	}
}

// summarizeReport keeps what a coordinator needs to decide whether to read
// on: the report's Summary and what it asks of the user, and a line per
// other section. Reports follow the worker format (## Summary, ## Changes,
// ## Verification, ## Follow-ups, ## Decisions for the user); one without
// those headings is cut to its first lines.
func summarizeReport(text, id string) string {
	secs := report.Parse(text).Top()
	more := "\n\n(the full report: `comebye read " + id + " --report`)"
	if len(secs) == 0 {
		lines := strings.Split(text, "\n")
		if len(lines) > 12 {
			return strings.Join(lines[:12], "\n") + "\n…" + more
		}
		return text
	}
	dec := report.Decisions(text)
	var out, rest []string
	for _, s := range secs {
		body, name := s.Body(), s.Name
		if s.Canon != "" {
			name = s.Canon
		}
		if s.Canon == report.DecisionsFor {
			body = dec.Raw
		}
		switch {
		case s.Canon == report.Summary, s.Canon == report.DecisionsFor && dec.Asks():
			out = append(out, "## "+name+"\n"+body)
		case report.SaysNone(body):
			rest = append(rest, name+": none")
		default:
			n := 0
			if body != "" {
				n = len(strings.Split(body, "\n"))
			}
			rest = append(rest, fmt.Sprintf("%s: %d lines", name, n))
		}
	}
	res := strings.Join(out, "\n\n")
	if len(rest) > 0 {
		res += "\n\n(not shown: " + strings.Join(rest, "; ") + ")"
	}
	return res + more
}

// lastReply stands in for the final report of an agent that is not a
// ledger worker (started before the ledger, or not by a handoff): its
// latest assistant message.
func lastReply(e *Env, c *client, arg string, asJSON bool) error {
	t, err := c.resolve(arg)
	if err != nil {
		return err
	}
	data, err := c.raw("GET", hostPath(t, "transcript"), url.Values{"limit": {"40"}}, nil)
	var ae *apiError
	if errors.As(err, &ae) && ae.code == "no_session" {
		return fmt.Errorf("%s is not a worker in the ledger and has no session transcript; try `comebye read %s`", t.label(), arg)
	}
	if err != nil {
		return err
	}
	var tr struct {
		Messages []apiMessage `json:"messages"`
	}
	if err := json.Unmarshal(data, &tr); err != nil {
		return fmt.Errorf("unexpected transcript: %v", err)
	}
	var last *apiMessage
	for i := len(tr.Messages) - 1; i >= 0 && last == nil; i-- {
		if m := &tr.Messages[i]; m.Kind == "assistant" && strings.TrimSpace(m.Text) != "" {
			last = m
		}
	}
	if asJSON {
		text := ""
		if last != nil {
			text = last.Text
		}
		return jsonOut(e, map[string]any{"agent_id": t.ID, "ledger": false, "last_reply": text})
	}
	if last == nil {
		return fmt.Errorf("%s is not a worker in the ledger and has no reply in its recent messages", t.label())
	}
	when := ""
	if a := ago(e, parseTime(last.Time)); a != "" {
		when = " (" + a + ")"
	}
	fmt.Fprintf(e.Stdout, "%s is not a worker in the ledger; its last reply%s:\n\n%s\n", t.label(), when, strings.TrimRight(last.Text, "\n"))
	return nil
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// ---- inspect ----

type apiInspection struct {
	AgentID  string `json:"agent_id"`
	Host     string `json:"host"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	EntryID  string `json:"entry_id"`
	Model    string `json:"model"`
	Thinking string `json:"thinking"`
	Checks   struct {
		Path        string   `json:"path"`
		Exists      bool     `json:"exists"`
		Primary     bool     `json:"primary"`
		Branch      string   `json:"branch"`
		Dirty       bool     `json:"dirty"`
		Unmerged    int      `json:"unmerged_commits"`
		BaseUsed    string   `json:"base_used"`
		Tip         string   `json:"tip"`
		Gone        bool     `json:"gone"`
		RepoMissing string   `json:"repo_missing"`
		RepoNote    string   `json:"repo_note"`
		Records     []string `json:"records"`
		Landed      []struct {
			SHA string `json:"sha"`
			As  string `json:"as"`
		} `json:"landed"`
		InProgress string `json:"in_progress"`
		Error      string `json:"error"`
		OffHead    *struct {
			Branch  string `json:"branch"`
			Commits int    `json:"commits"`
		} `json:"off_head"`
		Detail *struct {
			Status  []string `json:"status"`
			Commits []struct {
				SHA     string `json:"sha"`
				Subject string `json:"subject"`
			} `json:"commits"`
			DiffStat      string `json:"diff_stat"`
			Upstream      string `json:"upstream"`
			Unpushed      int    `json:"unpushed"`
			Diff          string `json:"diff"`
			WorkDiff      string `json:"work_diff"`
			DiffTruncated bool   `json:"diff_truncated"`
		} `json:"detail"`
	} `json:"checks"`
}

// landedSuffix says where commits that landed under other SHAs went.
func landedSuffix(base string, l []struct {
	SHA string `json:"sha"`
	As  string `json:"as"`
}) string {
	var as []string
	for _, x := range l {
		if len(x.As) >= 7 {
			as = append(as, x.As[:7])
		}
	}
	switch {
	case len(as) > 0:
		return fmt.Sprintf(" (landed on %s as %s)", base, strings.Join(as, ", "))
	case len(l) > 0:
		return fmt.Sprintf(" (landed on %s under other SHAs)", base)
	}
	return ""
}

// inspectOpts are inspect's flags (inspectSpec.flags binds them).
type inspectOpts struct{ asJSON, diff bool }

func (o *inspectOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.diff, "diff", false, "include the diffs (the branch against its base, then uncommitted changes)")
}

var inspectSpec = &cmdSpec{
	name:    "inspect",
	flags:   func(fs *flag.FlagSet) { new(inspectOpts).bind(fs) },
	summary: "an agent's git state on its host: uncommitted files, unmerged and unpushed commits",
	args:    "AGENT",
	examples: []string{
		`comebye inspect myhost/w1Q:p1`,
		`comebye inspect feat-x --diff`,
		`comebye inspect feat-x --json`,
	},
}

func cmdInspect(e *Env, args []string) error {
	var o inspectOpts
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, inspectSpec, fs, args)
	asJSON, diff := &o.asJSON, &o.diff
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("want exactly one AGENT")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	q := url.Values{"agent": {t.ID}}
	if *diff {
		q.Set("diff", "1")
	}
	data, err := c.raw("GET", "/api/inspect", q, nil)
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var in apiInspection
	if err := json.Unmarshal(data, &in); err != nil {
		return fmt.Errorf("unexpected answer: %v", err)
	}
	ch := in.Checks
	w := e.Stdout
	status := in.Status
	if status == "" {
		status = "gone"
	}
	fmt.Fprintf(w, "%s · %s · on %s\n", t.label(), status, in.Host)
	if m := modelLabel(in.Model, in.Thinking); m != "" {
		fmt.Fprintf(w, "model:    %s\n", m)
	}
	switch {
	case !ch.Exists:
		fmt.Fprintf(w, "checkout: %s does not exist (any more)\n", ch.Path)
		switch {
		case !ch.Gone && ch.RepoMissing != "":
			fmt.Fprintf(w, "merged:   unknown · %s\n", ch.RepoMissing)
		case !ch.Gone:
			fmt.Fprintf(w, "merged:   unknown · no repository on record to check its commits against\n")
		case ch.Error != "":
			fmt.Fprintf(w, "merged:   unknown · %s\n", ch.Error)
		case ch.Unmerged > 0:
			fmt.Fprintf(w, "merged:   NO · %s has %d commits not in %s\n", strings.Join(ch.Records, ", "), ch.Unmerged, dash(ch.BaseUsed))
		case len(ch.Records) == 0:
			fmt.Fprintf(w, "merged:   yes · the worktree and branch were removed; nothing of it exists outside %s\n", dash(ch.BaseUsed))
		default:
			fmt.Fprintf(w, "merged:   yes · every commit of %s is in %s%s\n", strings.Join(ch.Records, ", "), dash(ch.BaseUsed), landedSuffix(ch.BaseUsed, ch.Landed))
		}
		if ch.RepoNote != "" {
			fmt.Fprintf(w, "          (%s)\n", ch.RepoNote)
		}
		return nil
	case ch.Primary:
		fmt.Fprintf(w, "checkout: %s (the repository's primary checkout)\n", ch.Path)
	default:
		fmt.Fprintf(w, "worktree: %s\n", ch.Path)
	}
	fmt.Fprintf(w, "branch:   %s (tip %s)\n", dash(ch.Branch), dash(shortTip(ch.Tip)))
	if ch.InProgress != "" {
		fmt.Fprintf(w, "WARNING:  a %s is in progress\n", ch.InProgress)
	}
	if o := ch.OffHead; o != nil {
		where := "no branch (detached HEAD)"
		if o.Branch != "" {
			where = "another branch, " + o.Branch
		}
		n := "commits that could not be compared"
		if o.Commits >= 0 {
			n = fmt.Sprintf("%d %s only there, not in the default branch", o.Commits, map[bool]string{true: "commit", false: "commits"}[o.Commits == 1])
		}
		fmt.Fprintf(w, "WARNING:  the worktree is on %s: %s\n", where, n)
	}
	if ch.Error != "" {
		fmt.Fprintf(w, "error:    %s\n", ch.Error)
	}
	d := ch.Detail
	if d == nil {
		return nil
	}
	base := dash(ch.BaseUsed)
	switch {
	case ch.Unmerged < 0:
		fmt.Fprintf(w, "merged:   unknown · could not compare with %s\n", base)
	case ch.Unmerged == 0:
		fmt.Fprintf(w, "merged:   yes · every commit is in %s%s\n", base, landedSuffix(ch.BaseUsed, ch.Landed))
	default:
		fmt.Fprintf(w, "merged:   NO · %d commits not in %s (a squash-merged PR whose patch differs still counts: check the PR)\n", ch.Unmerged, base)
	}
	pushed := "no upstream"
	if d.Upstream != "" {
		pushed = "upstream " + d.Upstream
	}
	switch {
	case d.Unpushed > 0:
		pushed += fmt.Sprintf(" · %d commits on no remote (only here)", d.Unpushed)
	case d.Unpushed == 0 && ch.Unmerged > 0:
		pushed += " · every unmerged commit is on a remote, but pushed is not merged"
	case d.Unpushed == 0:
		pushed += " · nothing only here"
	default:
		pushed += " · unknown"
	}
	fmt.Fprintf(w, "pushed:   %s\n", pushed)
	if len(d.Commits) > 0 {
		fmt.Fprintf(w, "\nUnmerged commits:\n")
		for _, cm := range d.Commits {
			fmt.Fprintf(w, "  %s %s\n", cm.SHA, cm.Subject)
		}
	}
	if len(d.Status) > 0 {
		fmt.Fprintf(w, "\nUncommitted (git status --porcelain):\n")
		for _, l := range d.Status {
			fmt.Fprintf(w, "  %s\n", l)
		}
	} else {
		fmt.Fprintf(w, "\nNo uncommitted changes.\n")
	}
	if d.DiffStat != "" {
		fmt.Fprintf(w, "\nChanged against the base:\n%s\n", d.DiffStat)
	}
	if d.Diff != "" {
		fmt.Fprintf(w, "\n── diff: the branch against its base\n%s", d.Diff)
	}
	if d.WorkDiff != "" {
		fmt.Fprintf(w, "\n── diff: uncommitted changes\n%s", d.WorkDiff)
	}
	if d.DiffTruncated {
		fmt.Fprintf(w, "\n(diff truncated)\n")
	}
	return nil
}

func shortTip(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ---- handoff ----

// handoffOpts are handoff's flags (handoffSpec.flags binds them).
type handoffOpts struct {
	asJSON   bool
	host     string
	repo     string
	branch   string
	base     string
	kind     string
	purpose  string
	loop     string
	standing string
	name     string
	model    string
	thinking string
	brief    string
	plan     string
	slice    string
	role     string
	after    stringList
	hold     string
	holdTill string
	approved string
}

func (o *handoffOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.host, "host", "", "the host to run the worker on")
	fs.StringVar(&o.repo, "repo", "", "the repository's primary checkout (absolute path on that host)")
	fs.StringVar(&o.branch, "branch", "", "the worker's branch (created from --base when new)")
	fs.StringVar(&o.base, "base", "", "the base branch (default: origin's freshly fetched default branch; if the fetch fails, the local one, with a warning)")
	fs.StringVar(&o.kind, "kind", "", "the agent kind (default: the host's own default, see `comebye settings --host H`; naming another kind is allowed but warned about, and refused outside the host's allowed kinds)")
	fs.StringVar(&o.purpose, "purpose", "", "the branch is not meant to merge (smoke is test): its report is the deliverable, so the board lists it under Reports and the sweep apart. Left out, the hub infers it from the branch prefix (research/, plan/, poc/, eval/, test/, …) and says so")
	fs.StringVar(&o.purpose, "workflow", "", "the same as --purpose")
	fs.StringVar(&o.loop, "loop", "", "what this worker keeps doing, e.g. \"watch PR 118 until merged or CI red\": it is meant to keep looping, so the hub nudges it if it goes idle with nothing running (10 minutes idle, again 20 minutes later, then tells you)")
	fs.StringVar(&o.standing, "standing", "", "a standing role: what this worker stands by to do, e.g. \"drives the open PRs; daily check\". A standing worker is held: the hub never marks, parks, archives or removes it by itself, even after it reports, until `comebye standing clear` (a --loop is standing too)")
	fs.StringVar(&o.name, "name", "", "the worker's name (default: from the branch)")
	fs.StringVar(&o.model, "model", "", "the worker's model, required for claude and pi (see `comebye models`): sonnet for ordinary fixes, landers, docs, tests, research; opus for hard design, cross-cutting refactors, debugging that already defeated a Sonnet worker")
	fs.StringVar(&o.thinking, "thinking", "", "pi's thinking level (default: pi's own)")
	fs.StringVar(&o.brief, "brief", "", "the brief: a markdown file, or - for stdin")
	fs.StringVar(&o.plan, "plan", "", "join this plan (from `comebye plan create`)")
	fs.StringVar(&o.slice, "slice", "", "with --plan: the id of the plan's slice this worker builds (P3 on the plan's Page): the user's landing permissions name slices, and the hub checks them when the plan's shepherd lands")
	fs.StringVar(&o.role, "role", "", "with --plan: planner makes this the agent that writes the plan (not a member: it does not count toward the size, and it starts while the plan is decided)")
	fs.StringVar(&o.approved, "approved", "", "the to-do the hub filed when it refused this brief (needs_approval: it grants a force-push, or a kubectl delete over a label filter or all namespaces), once the user answered it ok in the app; it allows this exact brief once")
	fs.Var(&o.after, "after", "wait for this earlier step of the plan (its id or branch; repeat or comma-separate) and start when it has reported")
	fs.StringVar(&o.hold, "hold", "", "queue it and do not start it by itself: what it waits for, e.g. \"the shadow period\" (the plan's card says so; `comebye handoff start ID` starts it, `comebye hold` changes or clears the hold)")
	fs.StringVar(&o.holdTill, "hold-until", "", "with --hold: when that is expected to be over, "+holdWhen+". Passing it starts nothing: the app and `comebye plan show` then say it is ready to start")
}

var handoffSpec = &cmdSpec{
	name:    "handoff",
	flags:   func(fs *flag.FlagSet) { new(handoffOpts).bind(fs) },
	summary: "hand work to a new worker on its own branch and worktree (`comebye handoff start ID` starts one that is waiting)",
	args:    "--host H --repo PATH --branch B --brief FILE|-",
	enums: map[string]enum{
		"kind":     oneOf(herdr.LaunchKinds...),
		"thinking": oneOf(thinkingLevels...),
		"purpose":  oneOf(append(append([]string{}, ledger.DisposablePurposes...), "smoke")...),
		"workflow": oneOf(append(append([]string{}, ledger.DisposablePurposes...), "smoke")...),
		"role":     oneOf("planner"),
	},
	placeholders: map[string]string{
		"host": "HOST", "repo": "PATH", "branch": "BRANCH", "base": "BRANCH", "brief": "FILE|-", "plan": "ID", "slice": "ID",
		"after": "ID|BRANCH", "loop": "TEXT", "standing": "TEXT", "name": "NAME", "model": "MODEL", "approved": "TODO_ID",
		"hold": "TEXT", "hold-until": "WHEN",
	},
	examples: []string{
		`comebye handoff --host myhost --repo /home/me/code/app --branch feat/x --brief brief.md`,
		`comebye handoff --host myhost --repo /home/me/code/app --branch feat/z --plan p0123456789 --after feat/x --brief brief.md`,
		`comebye handoff --host myhost --repo /home/me/code/app --branch plan/axi --plan p0123456789 --role planner --brief brief.md`,
	},
}

func cmdHandoff(e *Env, args []string) error {
	var o handoffOpts
	fs := flag.NewFlagSet("handoff", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, handoffSpec, fs, args)
	if err != nil {
		return err
	}
	after := o.after
	asJSON, host, repo, branch, base, kind, purpose, loop, name, model, thinking, brief, plan := &o.asJSON, &o.host, &o.repo, &o.branch, &o.base, &o.kind, &o.purpose, &o.loop, &o.name, &o.model, &o.thinking, &o.brief, &o.plan
	switch {
	case len(pos) > 0 && pos[0] == "start":
		return usageErr("`start` goes right after `handoff`: comebye handoff start ID")
	case len(pos) > 0:
		return usageErr("unexpected argument %q", pos[0])
	case *host == "", *repo == "", *branch == "", *brief == "":
		return usageErr("--host, --repo, --branch and --brief are required")
	case !strings.HasPrefix(*repo, "/"):
		return usageErr("--repo must be an absolute path on the host")
	case len(after) > 0 && *plan == "":
		return usageErr("--after needs --plan")
	case o.role != "" && *plan == "":
		return usageErr("--role needs --plan")
	case o.slice != "" && *plan == "":
		return usageErr("--slice needs --plan")
	case o.role != "" && len(after) > 0:
		return usageErr("a planner does not wait: leave out --after")
	case o.holdTill != "" && strings.TrimSpace(o.hold) == "":
		return usageErr("--hold-until needs --hold: what the handoff waits for")
	case *purpose != "" && !ledger.DisposablePurpose(*purpose):
		return usageErr("--purpose must be one of %s (or smoke, the same as test)", strings.Join(ledger.DisposablePurposes, ", "))
	case strings.TrimSpace(*model) == "" && vocab.ModelRequired(strings.TrimSpace(*kind)):
		return usageErr("%s", vocab.ModelRequiredMessage(strings.TrimSpace(*kind)))
	}
	until, err := parseHoldUntil(e.Now(), o.holdTill)
	if err != nil {
		return usageErr("--hold-until: %v", err)
	}
	text, err := readInput(e, *brief, 1<<20)
	if err != nil {
		return fmt.Errorf("brief: %v", err)
	}
	if strings.TrimSpace(text) == "" {
		return usageErr("the brief is empty")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if *plan != "" {
		c.ownerAs(e)
	}
	body := map[string]any{"host": *host, "repo": *repo, "branch": *branch, "brief": text}
	if o.approved != "" {
		body["approved"] = o.approved
	}
	if len(after) > 0 {
		body["after"] = []string(after)
	}
	for k, v := range map[string]string{"base": *base, "kind": *kind, "name": *name, "plan": *plan, "slice": o.slice, "role": o.role, "model": *model, "thinking": *thinking, "purpose": *purpose, "loop": *loop, "standing": o.standing, "hold": o.hold, "hold_until": until} {
		if v != "" {
			body[k] = v
		}
	}
	data, err := c.raw("POST", "/api/handoffs", nil, body)
	if err != nil {
		return err
	}
	if o.hold != "" {
		var got struct {
			Entry apiEntry `json:"entry"`
		}
		if json.Unmarshal(data, &got) == nil && got.Entry.Hold == nil {
			// A hub from before holds ignores the field.
			fmt.Fprintf(e.Stderr, "comebye handoff: warning: the hub did not record the hold, so nothing holds %s back: check it with `comebye ledger`, and upgrade the hub\n", dash(got.Entry.ID))
		}
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Entry     apiEntry `json:"entry"`
		Existing  bool     `json:"existing"`
		Restarted bool     `json:"restarted"`
		Queued    bool     `json:"queued"`
		Ignored   []string `json:"ignored"`
		Worker    struct {
			Warnings []string `json:"warnings"`
		} `json:"worker"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("unexpected answer: %v", err)
	}
	// A warning about the host's settings goes to stderr, where a script
	// that parses stdout still sees it.
	for _, w := range r.Worker.Warnings {
		fmt.Fprintf(e.Stderr, "comebye handoff: warning: %s\n", w)
	}
	if len(r.Ignored) > 0 {
		verb := "was"
		if len(r.Ignored) > 1 {
			verb = "were"
		}
		fmt.Fprintf(e.Stderr, "comebye handoff: warning: the worker is already running: %s %s not applied\n", joinAnd(r.Ignored), verb)
	}
	en := r.Entry
	switch {
	case r.Queued && en.WaitKind == "not_ready":
		// Its host's agent is not signed in (or not set up): nothing was
		// started, and the hub filed one To do with the steps.
		fmt.Fprintf(e.Stdout, "Held %s on %s (%s), not started: %s `comebye handoff start %s` starts it anyway if the check is wrong; `comebye cancel %s` gives up.\n", en.Branch, en.Host, en.ID, en.WaitNote, en.ID, en.ID)
	case r.Queued && en.Hold != nil:
		fmt.Fprintf(e.Stdout, "Queued %s on %s (%s), %s. Nothing starts it by itself: `comebye handoff start %s` starts it, `comebye hold %s --clear` puts it back in its queue, `comebye cancel %s` gives up.\n",
			en.Branch, en.Host, en.ID, en.Hold.text(en.After), en.ID, en.ID, en.ID)
	case r.Queued && en.WaitKind == "cap":
		fmt.Fprintf(e.Stdout, "Queued %s on %s (%s): %s `comebye handoff start %s` starts it now; `comebye cancel %s` gives up.\n", en.Branch, en.Host, en.ID, en.WaitNote, en.ID, en.ID)
	case r.Queued:
		fmt.Fprintf(e.Stdout, "Queued %s on %s (%s): it starts when %s has reported, with the report(s) quoted after its brief. `comebye handoff start %s` starts it now; `comebye cancel %s` gives up.\n",
			en.Branch, en.Host, en.ID, strings.Join(en.After, ", "), en.ID, en.ID)
	case r.Restarted:
		fmt.Fprintf(e.Stdout, "The earlier worker on %s was gone: started %s (%s) in its worktree.\n", en.Branch, dash(en.AgentName), en.AgentID)
	case r.Existing:
		fmt.Fprintf(e.Stdout, "Already handed off: %s on %s is %s (%s, %s). Nothing new was started; use `comebye prompt` to give it more work.\n", en.Branch, en.Host, en.Status, dash(en.AgentName), en.AgentID)
	default:
		fmt.Fprintf(e.Stdout, "Handed off %s on %s to %s (%s).\n", en.Branch, en.Host, dash(en.AgentName), en.AgentID)
	}
	fmt.Fprintf(e.Stdout, "  entry:    %s\n  worktree: %s\n  base:     %s\n", en.ID, dash(en.Worktree), dash(en.Base))
	if en.Kind != "" && en.KindSource != "" {
		fmt.Fprintf(e.Stdout, "  agent:    %s (%s)\n", en.Kind, kindSourceLabel(en.KindSource))
	}
	if m := modelLabel(en.Model, en.Thinking); m != "" {
		if en.ModelWhy != "" {
			m += " (" + en.ModelWhy + ")"
		}
		fmt.Fprintf(e.Stdout, "  model:    %s\n", m)
	}
	if p := purposeLabel(en.Purpose, en.PurposeSrc); p != "" {
		fmt.Fprintf(e.Stdout, "  purpose:  %s\n", p)
	}
	if en.Error != "" {
		fmt.Fprintf(e.Stdout, "  warning:  %s\n", en.Error)
	}
	return nil
}

// joinAnd joins words as "a", "a and b" or "a, b and c".
func joinAnd(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// purposeLabel says what purpose a handoff recorded and where it came from.
func purposeLabel(purpose, source string) string {
	switch {
	case source == ledger.PurposeFromBranch:
		return purpose + " (from the branch name; pass --purpose to set it)"
	case source == ledger.PurposeFromNone:
		return "none: work meant to land (pass --purpose if it is not)"
	case purpose != "":
		return purpose
	}
	return ""
}

// ---- prompt ----

// promptOpts are prompt's flags (promptSpec.flags binds them).
type promptOpts struct {
	asJSON   bool
	queue    bool
	approved string
}

func (o *promptOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.approved, "approved", "", "the to-do the hub filed when it refused this text (needs_approval: it grants a force-push, or a kubectl delete over a label filter or all namespaces), once the user answered it ok in the app; it allows this exact text to this agent once")
	fs.BoolVar(&o.queue, "queue", false, "hold the prompt on the hub and send it once the agent is idle with no question open (up to 2 hours) instead of failing; for a parked agent it is held up to 7 days and sent after it is resumed")
}

var promptSpec = &cmdSpec{
	name:         "prompt",
	flags:        func(fs *flag.FlagSet) { new(promptOpts).bind(fs) },
	summary:      "send an agent a message; --queue holds it until the agent can take it",
	args:         "AGENT TEXT|-",
	placeholders: map[string]string{"approved": "TODO_ID"},
	examples: []string{
		`comebye prompt lab/w1Q:p1 "rebase onto main and rerun the tests"`,
		`comebye prompt feat-x - --queue < note.md`,
	},
}

func cmdPrompt(e *Env, args []string) error {
	var o promptOpts
	fs := flag.NewFlagSet("prompt", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, promptSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, queue := &o.asJSON, &o.queue
	if len(pos) < 2 {
		return usageErr("want AGENT and TEXT (or - to read stdin)")
	}
	text := strings.Join(pos[1:], " ")
	if len(pos) == 2 && pos[1] == "-" {
		if text, err = readInput(e, "-", 1<<20); err != nil {
			return err
		}
	}
	if strings.TrimSpace(text) == "" {
		return usageErr("the text is empty")
	}
	// TEXT is sent as is, never read from a file: a path that exists is
	// almost always a mistake, and the agent would get the path itself.
	if len(pos) == 2 && pos[1] != "-" {
		if fi, err := os.Stat(pos[1]); err == nil && fi.Mode().IsRegular() {
			return usageErr("%q is a file, and TEXT is sent as is; to send its contents, run: comebye prompt %s - < %s", pos[1], pos[0], pos[1])
		}
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		// Not running: a parked agent can still be sent a queued prompt, delivered after a resume.
		pt, ok := parkedTarget(c, pos[0])
		switch {
		case ok && *queue:
			t, err = pt, nil
		case ok:
			return fmt.Errorf("%s is parked (its pane is closed): resume it with `comebye resume %s`, or add --queue to hold the prompt until it is resumed", pos[0], pos[0])
		default:
			return err
		}
	}
	if c.pane != "" {
		if w, err := c.getWhoami(); err == nil && w.Agent == t.ID {
			return errors.New("refusing to prompt yourself")
		}
	}
	return sendPrompt(e, c, t, text, *queue, *asJSON, o.approved)
}

// sendPrompt delivers text to t through the normal prompt path (the host's
// dialog guard applies), or queues it on the hub.
func sendPrompt(e *Env, c *client, t target, text string, queue, asJSON bool, approved string) error {
	if queue {
		return queuePrompt(e, c, t, text, asJSON, approved)
	}
	body := map[string]string{"text": text}
	if approved != "" {
		body["approved"] = approved
	}
	if t.Live.streamed() {
		body["id"] = held.NewMessageID()
		c.once = true
		defer func() { c.once = false }()
	}
	data, err := c.raw("POST", hostPath(t, "prompt"), nil, body)
	var ae *apiError
	if errors.As(err, &ae) && ae.code == "input_busy" {
		// The user has text in that agent's input box: typing over it would
		// mix the two messages. Hold the prompt on the hub instead; it is
		// sent once the box has been empty for a few seconds.
		if !asJSON {
			fmt.Fprintf(e.Stdout, "Held: the user is typing in %s's input box.\n", t.label())
		}
		if qerr := queuePrompt(e, c, t, text, asJSON, approved); qerr != nil {
			return fmt.Errorf("the user is typing in %s's input box, and the prompt could not be held: %v", t.label(), qerr)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if asJSON {
		return rawJSON(e, data)
	}
	var ans struct {
		Message struct{ State string }
	}
	if json.Unmarshal(data, &ans) == nil && ans.Message.State == "sending" {
		if t.Live.Taken != nil {
			fmt.Fprintf(e.Stdout, "Held for %s: the user has taken it over in a terminal, and it gets the message when they hand it back.\n", t.label())
			return nil
		}
		fmt.Fprintf(e.Stdout, "Handed to %s: it is working, and takes the message at its next step.\n", t.label())
		return nil
	}
	fmt.Fprintf(e.Stdout, "Sent to %s.\n", t.label())
	return nil
}

// ---- land ----

// landPrompt is the standard land request sent to a finished worker.
//
// ahead is how many landings into the same base the worker has to wait
// for: when it is more than 0 the prompt says to wait for the hub's "you're
// up" first (the landing queue, docs/lifecycle.md).
//
// landCmd is the repository's land check (`land_check` in .comebye.toml on
// origin/<base>, which the hub reads when it records the approval): step 2
// and the queued text name it, and say CI runs the full suite. "" (no
// file, no key, or an old hub) keeps the generic "all of the tests".
func landPrompt(base string, deploy bool, branch string, ahead int, landCmd string) string {
	var b strings.Builder
	if ahead > 0 {
		test, retest := "run the tests", "re-run the tests (the full ones)"
		if landCmd != "" {
			test = "run the land check (`" + landCmd + "`)"
			retest = "re-run the land check (CI runs the full suite; run nothing more)"
		}
		fmt.Fprintf(&b, "Your landing on `%s` is QUEUED: %d landing(s) are ahead of yours. Landings take turns so nobody rebases and retests because another push moved the base. Do NOT push, and do not start step 3 or later, until the hub sends you a message that starts \"You're up\". Until then you may prepare: rebase onto `origin/%s` and %s, so your turn is quick, but do not push, and do not report. Then wait (go idle). When you are up, `git fetch origin`: if `origin/%s` is still the commit you last rebased and tested on, push at once; if it moved, rebase again and %s before pushing. If you cannot land, report that with `comebye report -`: it frees the slot.\n\nThe steps, for when it is your turn:\n\n", base, ahead, base, test, base, retest)
	}
	fmt.Fprintf(&b, "Your report is accepted and the user has OKed landing your work. This message is your authorisation to do exactly these steps, and nothing beyond them:\n\n")
	fmt.Fprintf(&b, "1. `git fetch origin`, then rebase (or cherry-pick) your commits onto the latest `origin/%s` as plain commits: no merge commits, and no merge commits that exist only to carry a signature. Resolve conflicts in your own work; if one is not obviously yours to resolve, stop and report. Before pushing, check that `git log --merges origin/%s..HEAD` prints nothing. Sign commits only as the repository's git config says (`commit.gpgsign`); if signing fails, stop and report (first, if GPG is only locked, run `comebye gpg unlock`, wait for `comebye gpg status` to say unlocked, and retry): never push unsigned commits to a repository that wants them signed, and never add a merge commit to carry a signature.\n", base, base)
	if landCmd != "" {
		fmt.Fprintf(&b, "2. Run this repository's land check on the rebased result: `%s` (its `.comebye.toml` on `origin/%s` names it). CI runs the full suite; run nothing more. If the check fails, stop and report; do not push.\n", landCmd, base)
	} else {
		b.WriteString("2. Re-run the tests (and vet/format checks) on the rebased result: all of the project's tests, including its documented UI or browser tests (see its docs or CLAUDE.md), not only the Go or unit ones. If they fail, stop and report; do not push.\n")
	}
	fmt.Fprintf(&b, "3. Push as a fast-forward of `%s` (`git push origin HEAD:%s`). Never force-push, never rewrite pushed history. If the push is rejected because %s moved, fetch, rebase again and re-test; do not force.\n", base, base, base)
	fmt.Fprintf(&b, "4. Watch CI for the pushed commit until it finishes; you keep the landing slot through CI, until you report. `gh run list --branch %s --commit SHA` (SHA: the commit you pushed, `git rev-parse HEAD`) lists its runs; for each, `gh run watch ID --exit-status`. If the watch might outlast a tool timeout, run it in the background and wait for it to finish. Confirm the result with `gh run view ID --json conclusion`: do not pipe the watch through `tail` or the like, which hides its exit status.\n", base)
	fmt.Fprintf(&b, "   - If CI fails, rerun the failed jobs once (`gh run rerun ID --failed`) and watch that run again.\n")
	fmt.Fprintf(&b, "   - If it is still red, revert your own landed commits at once: `git fetch origin`, then `git revert --no-edit` your commits as they are on `origin/%s`, newest first (plain revert commits: no force-push, no history rewrite, no fixes), and push them as a fast-forward (`git push origin HEAD:%s`; if %s moved, rebase the revert commits onto it and push again). Then report what failed (the job and the run link) and the revert SHA(s). The hub tells the coordinator CI failed and whether you reverted.\n", base, base, base)
	fmt.Fprintf(&b, "5. Clean up your branch: detach your worktree first (`git switch --detach origin/%s`), then delete the local branch (`git branch -D BRANCH`; it is merged, but your SHAs may differ from the pushed ones). Delete the remote branch only if `git ls-remote --heads origin BRANCH` shows it; if you never pushed it, there is nothing to delete. The worktree stays; the session is removed separately.\n", base)
	b.WriteString("\nWhile a long step runs (rebase, tests, CI), tell the hub what you are doing with `comebye report --progress --phase rebase|tests|push|ci \"<what you are doing>\"`. That is a progress note: it finishes nothing, and the card shows \"landing: tests running\". Never send `comebye report -` for it, nor before you have pushed: a report is you saying you are done, and the hub then checks that your work is on `origin/" + base + "`. If you wait on a background task, say so in a note first; the task ending wakes you.\n")
	if ahead == 0 {
		b.WriteString("\nYou hold the landing slot for `" + base + "` until you report, through CI after your push: other landings wait for you, so keep going, and tell the hub if you cannot finish (`comebye report -`). The slot is released if you hold it too long.\n")
	}
	b.WriteString("\nDo all of this in your own worktree. Never touch the repository's primary checkout, or any other checkout: it may hold the user's uncommitted work.\n")
	if branch != "" {
		fmt.Fprintf(&b, "\nThe work to land is on branch `%s` (a follow-on to your first task): land that branch, and the hub checks that one.\n", branch)
	}
	if deploy {
		b.WriteString("\n6. Deploy as the project's docs describe, once CI is green (not after a revert).\n")
		b.WriteString("\nThen report with `comebye report -`, in the same format as your first report (Summary, Changes, Verification grouped as Verified live / Unit tests only / Not verified, Follow-ups): the landed commit hashes, the test and CI results, and the deploy result.\n")
	} else {
		b.WriteString("\nDo not deploy: that is a separate step, done only when asked.\n")
		b.WriteString("\nThen report with `comebye report -`, in the same format as your first report (Summary, Changes, Verification grouped as Verified live / Unit tests only / Not verified, Follow-ups): the landed commit hashes and the test and CI results (and, after a revert, what failed and the revert SHA).\n")
	}
	b.WriteString("\nThe hub watches `origin/" + base + "` while you land: the entry counts as landed only if every commit you were approved to land is in `origin/" + base + "`, and it shows landed as soon as they are. It is shown as failed only if you report that you are done (or stop) and they are not.\n")
	return b.String()
}

// landOpts are land's flags (landSpec.flags binds them).
type landOpts struct {
	asJSON bool
	queue  bool
	base   string
	deploy bool
	note   string
	branch string
	status bool
	move   int
	skip   bool
	// via, repo, commit: land through a lander on another host.
	via    string
	repo   string
	commit string
	// ready: say the slice is ready; the hub files the landing question.
	ready bool
	// out: --status's --fields, --limit and --full (asJSON is asJSON).
	out outOpts
}

func (o *landOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.queue, "queue", false, "hold the prompt on the hub and send it once the agent is idle with no question open (up to 2 hours) instead of failing")
	fs.StringVar(&o.base, "base", "main", "the branch to land on")
	fs.BoolVar(&o.deploy, "deploy", false, "also deploy after CI is green (only when the user asked for it)")
	fs.StringVar(&o.note, "note", "", "how the user OKed landing, in their words (required)")
	fs.StringVar(&o.branch, "branch", "", "the branch the work lands from, when it is not the handoff's own (a follow-on task on a new branch); the hub's landing check follows it")
	fs.BoolVar(&o.status, "status", false, "show the landing queues (who is landing, who waits) instead of landing")
	fs.IntVar(&o.move, "move", 0, "move AGENT's landing to this place in its queue (1 is the front; the one landing now keeps the front)")
	fs.BoolVar(&o.skip, "skip", false, "send AGENT's landing to the back of its queue; if it is landing now, its turn passes to the next worker")
	fs.StringVar(&o.via, "via", "", "for a worker that cannot push: the hub starts a lander on this host, from a fixed template, to land the approved commit (the worker is not prompted)")
	fs.StringVar(&o.repo, "repo", "", "with --via: the repository on that host (default: the one with the worker's origin, else its name)")
	fs.StringVar(&o.commit, "commit", "", "with --via: the commit the user OKed; refused if the worker's branch is not at it")
	fs.BoolVar(&o.ready, "ready", false, "say the worker's slice is ready to land: the hub files the one landing question for the user (the report's summary, the worker's risk view, the hub's own checks); their \"Land it\" starts the lander by itself. With --via HOST, the lander starts there (default: the worker's own host). AGENT may be left out when the worker says it of itself")
	o.out.bindOut(fs)
}

// landList is land --status's items: one per landing in a queue (the
// hub's queues, one per host, repo and base, flattened), in queue order.
var landList = &listSpec{
	cmd:      "land --status",
	noun:     "landings",
	defaults: []string{"agent_name", "branch", "repo", "base", "position", "turn"},
	fields:   []string{"agent_name", "branch", "repo", "base", "position", "turn", "agent_id", "host", "turn_at"},
	extras:   []string{"turn_timeout_seconds"},
	next:     []string{"`comebye land AGENT --move N` moves a waiting landing; `--skip` sends one to the back"},
}

var landSpec = &cmdSpec{
	name:         "land",
	flags:        func(fs *flag.FlagSet) { new(landOpts).bind(fs) },
	summary:      "after the user OKs it, record the approval and tell a finished worker to land its own work: rebase as plain commits, test, fast-forward push, watch CI, delete its branch, report; the hub then checks it landed. --status shows the landing queues; --move and --skip reorder them",
	args:         "AGENT --note TEXT [--via HOST] | [AGENT] --ready [--via HOST] | --status | AGENT --move N | AGENT --skip",
	placeholders: map[string]string{"note": `"THE USER'S OK"`, "base": "BRANCH", "branch": "BRANCH", "move": "N", "fields": "a,b|all", "limit": "N", "via": "HOST", "repo": "PATH", "commit": "SHA"},
	list:         landList,
	examples: []string{
		`comebye land feat-x --note "user: yes, land it"`,
		`comebye land feat-x --ready`,
		`comebye land --status`,
	},
}

func cmdLand(e *Env, args []string) error {
	var o landOpts
	fs := flag.NewFlagSet("land", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, landSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, queue, base, deploy, note, branch, status, move, skip := &o.asJSON, &o.queue, &o.base, &o.deploy, &o.note, &o.branch, &o.status, &o.move, &o.skip
	if *status {
		if len(pos) != 0 {
			return usageErr("--status takes no AGENT")
		}
		o.out.asJSON = *asJSON
		if err := o.out.check(); err != nil {
			return err
		}
		return landStatus(e, &o.out)
	}
	if o.ready {
		if len(pos) > 1 || *move > 0 || *skip || *deploy || *queue || o.note != "" || o.repo != "" || o.commit != "" {
			return usageErr("--ready takes at most one AGENT, and only --via and --json besides")
		}
		return landReady(e, pos, strings.TrimSpace(o.via), *asJSON)
	}
	if *move > 0 || *skip {
		if len(pos) != 1 || (*move > 0 && *skip) {
			return usageErr("want exactly one AGENT, and one of --move N or --skip")
		}
		return landQueueEdit(e, pos[0], *move, *skip, *asJSON)
	}
	if len(pos) != 1 {
		return usageErr("want exactly one AGENT")
	}
	if strings.TrimSpace(*base) == "" || strings.HasPrefix(*base, "-") || strings.ContainsAny(*base, " \t\n`$\\") {
		return usageErr("bad --base %q", *base)
	}
	if br := strings.TrimSpace(*branch); br != "" && (strings.HasPrefix(br, "-") || strings.ContainsAny(br, " \t\n`$\\")) {
		return usageErr("bad --branch %q", *branch)
	}
	if strings.TrimSpace(*note) == "" {
		return usageErr("say how the user OKed landing: --note \"<their words>\" (land only after they did)")
	}
	via := strings.TrimSpace(o.via)
	if via == "" && (o.repo != "" || o.commit != "") {
		return usageErr("--repo and --commit go with --via HOST")
	}
	if via != "" && (*deploy || *queue) {
		return usageErr("--via does not go with --deploy or --queue: the hub starts the lander itself")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	if c.pane != "" {
		if w, err := c.getWhoami(); err == nil && w.Agent == t.ID {
			return errors.New("refusing to prompt yourself")
		}
	}
	lg, err := c.getLedger()
	if err != nil {
		return err
	}
	var en *apiEntry
	for i := range lg.Entries {
		if lg.Entries[i].AgentID == t.ID && lg.Entries[i].Status != "removed" && lg.Entries[i].Status != "failed" && lg.Entries[i].Status != "lost" {
			en = &lg.Entries[i]
		}
	}
	if en == nil {
		return fmt.Errorf("%s has no handoff in the ledger: land is for workers started with `comebye handoff`", t.label())
	}
	retry := en.Status == "landing" && en.FinishedAt == nil
	if !retry && (en.Status != "finished" || strings.TrimSpace(en.FinalReport) == "") {
		return fmt.Errorf("%s is not ready to land: its ledger entry is %q and %s; land after the worker has finished and reported", t.label(), en.Status, map[bool]string{true: "has a final report", false: "has no final report"}[strings.TrimSpace(en.FinalReport) != ""])
	}
	// A report-only handoff (research, poc, eval, …) is not meant to merge:
	// say so, but the user's OK still lands it.
	if p := ledger.PurposeOf(en.Purpose, en.Branch); ledger.DisposablePurpose(p) && !*asJSON {
		how := "its branch name"
		if en.Purpose != "" && (en.PurposeSrc == ledger.PurposeFromFlag || en.PurposeSrc == "") {
			how = "its handoff"
		}
		fmt.Fprintf(e.Stderr, "comebye land: warning: %s is %s work (from %s): its report is the deliverable and its branch is not meant to merge. Landing it anyway, as the user OKed.\n", t.label(), p, how)
	}
	if via != "" {
		return landVia(e, c, t, via, *note, *base, strings.TrimSpace(*branch), o.repo, o.commit, *asJSON)
	}
	// Record the approval first (the entry becomes landing), then send the
	// prompt; if it cannot be sent, the landing is undone. A deploy is the
	// user's alone (server/deploygate.go): from the user's own terminal it
	// goes as the user, and the worker is told to deploy only when the hub
	// recorded it on the approval.
	lb := map[string]any{"agent_id": t.ID, "note": *note, "base": *base, "branch": strings.TrimSpace(*branch)}
	if *deploy {
		c.ownerAs(e)
		lb["deploy"] = true
	}
	data, err := c.raw("POST", "/api/landings", nil, lb)
	if err != nil {
		var ae *apiError
		if *deploy && errors.As(err, &ae) && ae.code == "deploy_user_only" {
			return fmt.Errorf("refused: %s (land without --deploy, and ask the user to deploy)", ae.message)
		}
		return err
	}
	var lr struct {
		Entry struct {
			Approval *struct {
				LandCmd string `json:"land_cmd"`
				Deploy  bool   `json:"deploy"`
			} `json:"approval"`
		} `json:"entry"`
		Queue *struct {
			Ahead int  `json:"ahead"`
			Turn  bool `json:"turn"`
		} `json:"queue"`
	}
	_ = json.Unmarshal(data, &lr)
	ahead := 0
	if lr.Queue != nil && !lr.Queue.Turn {
		ahead = max(lr.Queue.Ahead, 1)
	}
	landCmd := ""
	if a := lr.Entry.Approval; a != nil {
		landCmd = a.LandCmd
	}
	if *deploy && (lr.Entry.Approval == nil || !lr.Entry.Approval.Deploy) {
		if _, cerr := c.raw("POST", "/api/landings", nil, map[string]any{"agent_id": t.ID, "cancel": true}); cerr != nil {
			return fmt.Errorf("the hub did not record the deploy (is it older than this CLI?), and undoing the landing failed: %v; its entry still says landing", cerr)
		}
		return errors.New("the hub did not record the deploy (is it older than this CLI?): nothing was sent and the landing was undone")
	}
	if ahead > 0 && !*asJSON {
		fmt.Fprintf(e.Stdout, "Queued: %d landing(s) ahead on %s. The hub tells %s when it is up.\n", ahead, *base, t.label())
	}
	if err := sendPrompt(e, c, t, landPrompt(*base, *deploy, strings.TrimSpace(*branch), ahead, landCmd), *queue, *asJSON, ""); err != nil {
		if _, cerr := c.raw("POST", "/api/landings", nil, map[string]any{"agent_id": t.ID, "cancel": true}); cerr != nil {
			return fmt.Errorf("%w (and undoing the landing failed: %v; its entry still says landing)", err, cerr)
		}
		return fmt.Errorf("%w (the landing was not recorded)", err)
	}
	return nil
}

// landReady says a slice is ready: the hub files the landing question and
// the user's "Land it" starts the landing. No AGENT: the worker itself.
func landReady(e *Env, pos []string, via string, asJSON bool) error {
	c, err := newClient(e)
	if err != nil {
		return err
	}
	body := map[string]any{"via": via}
	label := "your slice"
	if len(pos) == 1 {
		t, err := c.resolve(pos[0])
		if err != nil {
			return err
		}
		body["agent_id"], label = t.ID, t.label()
	}
	data, err := c.raw("POST", "/api/landings/ready", nil, body)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return fmt.Errorf("refused (%s): %s", ae.code, ae.message)
		}
		return err
	}
	if asJSON {
		_, err := e.Stdout.Write(append(data, '\n'))
		return err
	}
	var r struct {
		Todo struct {
			ID   string `json:"id"`
			Land struct {
				Slice string `json:"slice"`
				Tip   string `json:"tip"`
				Via   string `json:"via"`
			} `json:"land"`
		} `json:"todo"`
	}
	_ = json.Unmarshal(data, &r)
	tip := r.Todo.Land.Tip
	if len(tip) > 12 {
		tip = tip[:12]
	}
	fmt.Fprintf(e.Stdout, "Asked the user to land %s (slice %s, commit %s) in to-do %s. Their \"Land it\" starts the lander on %s by itself; do not file a question of your own and do not land it yourself.\n", label, r.Todo.Land.Slice, tip, r.Todo.ID, r.Todo.Land.Via)
	return nil
}

// landVia records a landing through a lander on host: the hub checks it
// (the plan's permission for the slice, the approved commit, one landing
// of a slice at a time), queues it, and starts the lander when its turn
// comes. The worker is not prompted.
func landVia(e *Env, c *client, t target, host, note, base, branch, repo, commit string, asJSON bool) error {
	data, err := c.raw("POST", "/api/landings", nil, map[string]any{"agent_id": t.ID, "note": note, "base": base, "branch": branch,
		"via": host, "repo": strings.TrimSpace(repo), "commit": strings.TrimSpace(commit)})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			return fmt.Errorf("refused (%s): %s", ae.code, ae.message)
		}
		return err
	}
	if asJSON {
		_, err := e.Stdout.Write(append(data, '\n'))
		return err
	}
	var lr struct {
		Entry struct {
			ID       string `json:"id"`
			Approval *struct {
				Tip     string `json:"tip"`
				ViaRepo string `json:"via_repo"`
			} `json:"approval"`
		} `json:"entry"`
		Queue *struct {
			Ahead int  `json:"ahead"`
			Turn  bool `json:"turn"`
		} `json:"queue"`
	}
	_ = json.Unmarshal(data, &lr)
	tip, where := "", host
	if a := lr.Entry.Approval; a != nil {
		tip, where = a.Tip, host+":"+a.ViaRepo
	}
	if len(tip) > 12 {
		tip = tip[:12]
	}
	fmt.Fprintf(e.Stdout, "Landing %s (%s) through a lander on %s: approved commit %s.\n", t.label(), lr.Entry.ID, where, tip)
	if lr.Queue != nil && !lr.Queue.Turn {
		fmt.Fprintf(e.Stdout, "Queued: %d landing(s) ahead on %s. The hub starts the lander when it is up.\n", max(lr.Queue.Ahead, 1), base)
	} else {
		fmt.Fprintln(e.Stdout, "Its turn is now: the hub is starting the lander. Follow it with `comebye ledger` and `comebye land --status`.")
	}
	return nil
}

type apiLandQueue struct {
	Queues []struct {
		Host  string `json:"host"`
		Repo  string `json:"repo"`
		Base  string `json:"base"`
		Items []struct {
			AgentID   string     `json:"agent_id"`
			AgentName string     `json:"agent_name"`
			Branch    string     `json:"branch"`
			Position  int        `json:"position"`
			Turn      bool       `json:"turn"`
			TurnAt    *time.Time `json:"turn_at"`
		} `json:"items"`
	} `json:"queues"`
	TurnTimeoutSeconds int `json:"turn_timeout_seconds"`
}

// landRow is one landing of land --status.
type landRow struct {
	AgentName string     `json:"agent_name"`
	Branch    string     `json:"branch"`
	Repo      string     `json:"repo"`
	Base      string     `json:"base"`
	Position  int        `json:"position"`
	Turn      bool       `json:"turn"`
	AgentID   string     `json:"agent_id"`
	Host      string     `json:"host"`
	TurnAt    *time.Time `json:"turn_at,omitempty"`
}

// landStatus prints the landing queues.
func landStatus(e *Env, o *outOpts) error {
	c, err := newClient(e)
	if err != nil {
		return err
	}
	data, err := c.raw("GET", "/api/landings/queue", nil, nil)
	if err != nil {
		return err
	}
	var q apiLandQueue
	if err := json.Unmarshal(data, &q); err != nil {
		return err
	}
	l := listOut[landRow]{extra: map[string]any{"turn_timeout_seconds": q.TurnTimeoutSeconds}, searched: "are queued or in progress"}
	for _, v := range q.Queues {
		for _, it := range v.Items {
			l.items = append(l.items, landRow{AgentName: it.AgentName, Branch: it.Branch, Repo: v.Repo, Base: v.Base, Position: it.Position,
				Turn: it.Turn, AgentID: it.AgentID, Host: v.Host, TurnAt: it.TurnAt})
		}
	}
	return emitList(e, o, landList, l, func(rows []landRow, total string) error {
		last := ""
		for _, it := range rows {
			if k := it.Host + "\x00" + it.Repo + "\x00" + it.Base; k != last {
				fmt.Fprintf(e.Stdout, "%s %s -> %s\n", it.Host, filepath.Base(it.Repo), it.Base)
				last = k
			}
			who := it.AgentName
			if who == "" {
				who = it.AgentID
			}
			state := fmt.Sprintf("queued #%d", it.Position)
			if it.Turn {
				state = "landing now"
				if it.TurnAt != nil {
					state += " since " + it.TurnAt.Local().Format("15:04")
				}
			}
			fmt.Fprintf(e.Stdout, "  %d. %s  %s  %s\n", it.Position, who, state, o.cell(it.Branch))
		}
		fmt.Fprintln(e.Stdout, total)
		if len(rows) > 0 && q.TurnTimeoutSeconds > 0 {
			fmt.Fprintf(e.Stdout, "A turn is released after %d minutes.\n", q.TurnTimeoutSeconds/60)
		}
		return nil
	})
}

// landQueueEdit moves or skips an agent's landing in its queue.
func landQueueEdit(e *Env, agent string, move int, skip, asJSON bool) error {
	c, err := newClient(e)
	if err != nil {
		return err
	}
	t, err := c.resolve(agent)
	if err != nil {
		return err
	}
	body := map[string]any{"agent_id": t.ID, "action": "skip"}
	if move > 0 {
		body["action"], body["to"] = "move", move
	}
	data, err := c.raw("POST", "/api/landings/queue", nil, body)
	if err != nil {
		return err
	}
	if asJSON {
		return rawJSON(e, data)
	}
	if skip {
		fmt.Fprintf(e.Stdout, "Skipped %s: its landing is at the back of the queue.\n", t.label())
	} else {
		fmt.Fprintf(e.Stdout, "Moved %s to place %d (or as far forward as it may go).\n", t.label(), move)
	}
	return nil
}

type apiQueued struct {
	ID        string     `json:"id"`
	Agent     string     `json:"agent_id"`
	Name      string     `json:"name"`
	Text      string     `json:"text"`
	From      string     `json:"from"`
	At        time.Time  `json:"at"`
	State     string     `json:"state"`
	Tries     int        `json:"tries"`
	SettledAt *time.Time `json:"settled_at"`
	Held      string     `json:"held"`
	ScopeHeld string     `json:"scope_held"`
}

func queuePrompt(e *Env, c *client, t target, text string, asJSON bool, approved string) error {
	body := map[string]string{"agent": t.ID, "name": t.Name, "text": text}
	if approved != "" {
		body["approved"] = approved
	}
	data, err := c.raw("POST", "/api/queue", nil, body)
	if err != nil {
		return err
	}
	if asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Queued    apiQueued `json:"queued"`
		Duplicate bool      `json:"duplicate"`
		Parked    bool      `json:"parked"`
		Note      string    `json:"note"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	if r.Parked {
		fmt.Fprintf(e.Stdout, "Queued %s for %s. %s Withdraw it with `comebye queue --cancel %s`.\n", r.Queued.ID, t.label(), r.Note, r.Queued.ID)
		return nil
	}
	if r.Duplicate {
		fmt.Fprintf(e.Stdout, "Already queued for %s as %s; nothing new added.\n", t.label(), r.Queued.ID)
		return nil
	}
	fmt.Fprintf(e.Stdout, "Queued %s for %s: it is sent when the agent is idle with no question open and nobody is typing in its input box, for up to 2 hours. Withdraw it with `comebye queue --cancel %s`.\n", r.Queued.ID, t.label(), r.Queued.ID)
	return nil
}

// ---- queue ----

// queueOpts are queue's flags (queueSpec.flags binds them).
type queueOpts struct {
	asJSON, all     bool
	cancel, release string
	login           string
	out             outOpts
}

func (o *queueOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.all, "all", false, "include prompts delivered, expired, dropped or withdrawn in the last day")
	fs.StringVar(&o.cancel, "cancel", "", "withdraw the pending prompt with this id")
	fs.StringVar(&o.release, "release", "", "send a prompt the hub holds for scope (its sender was removed, or its target left the sender's scope) anyway: the user's alone")
	fs.StringVar(&o.login, "login", "", "the Tailscale login to act as: with --release (default $COMEBYE_LOGIN, else the first of $COMEBYE_TS_ALLOW_LOGIN), or to list as the user and see both sides (from your own terminal, not an agent's pane; default $COMEBYE_LOGIN outside a herdr pane)")
	o.out.bindOut(fs)
}

// queueList is queue's items: the hub's queued prompts (queuedPrompt in
// internal/server/promptqueue.go), oldest first.
var queueList = &listSpec{
	cmd:      "queue",
	noun:     "queued prompts",
	defaults: []string{"id", "state", "agent_id", "name", "from", "at", "text"},
	fields:   []string{"id", "state", "agent_id", "name", "from", "at", "text", "tries", "settled_at", "held", "scope_held"},
	next:     []string{"`comebye queue --cancel ID` withdraws a pending prompt"},
}

var queueSpec = &cmdSpec{
	name:         "queue",
	flags:        func(fs *flag.FlagSet) { new(queueOpts).bind(fs) },
	summary:      "prompts queued with `prompt --queue`: pending ones (for one AGENT, or all), or withdraw one",
	args:         "[AGENT]",
	list:         queueList,
	placeholders: map[string]string{"cancel": "ID", "release": "ID", "login": "LOGIN", "fields": "a,b|all", "limit": "N"},
	examples: []string{
		`comebye queue --login you@example.com`,
		`comebye queue --cancel q0123456789`,
		`comebye queue --release q0123456789 --login you@example.com`,
	},
}

func cmdQueue(e *Env, args []string) error {
	var o queueOpts
	fs := flag.NewFlagSet("queue", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, queueSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, all, cancel := &o.asJSON, &o.all, &o.cancel
	if len(pos) > 1 {
		return usageErr("want at most one AGENT")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	o.out.asJSON = *asJSON
	if err := o.out.check(); err != nil {
		return err
	}
	if o.release != "" {
		if len(pos) > 0 || *all || *cancel != "" {
			return usageErr("--release takes only an id")
		}
		if c.user = peerLogin(e, o.login); c.user == "" {
			return usageErr("queue --release is the user's alone: pass --login you@example.com (or set COMEBYE_LOGIN)")
		}
		data, err := c.raw("POST", "/api/queue/"+url.PathEscape(o.release)+"/release", nil, map[string]string{})
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		fmt.Fprintf(e.Stdout, "Released %s: it goes when its agent is ready.\n", o.release)
		return nil
	}
	if *cancel != "" {
		if len(pos) > 0 || *all {
			return usageErr("--cancel takes only an id")
		}
		data, err := c.raw("DELETE", "/api/queue/"+url.PathEscape(*cancel), nil, nil)
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		fmt.Fprintf(e.Stdout, "Withdrew %s.\n", *cancel)
		return nil
	}
	c.readAs(e, o.login)
	defer c.workSideNote(e)
	q := url.Values{}
	l := listOut[apiQueued]{searched: "are pending"}
	if len(pos) == 1 {
		t, err := c.resolve(pos[0])
		if err != nil {
			return err
		}
		q.Set("agent", t.ID)
		l.searched = "are pending for " + t.label()
	}
	if *all {
		q.Set("all", "1")
		l.searched = strings.Replace(l.searched, "are pending", "are pending or settled in the last day (--all)", 1)
	} else {
		l.hints = []string{"`comebye queue --all` adds the prompts delivered, expired, dropped or withdrawn in the last day"}
	}
	data, err := c.raw("GET", "/api/queue", q, nil)
	if err != nil {
		return err
	}
	var r struct {
		Queue []apiQueued `json:"queue"`
	}
	var raw struct {
		Queue []json.RawMessage `json:"queue"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	l.items = r.Queue
	if json.Unmarshal(data, &raw) == nil && len(raw.Queue) == len(r.Queue) {
		l.raw = raw.Queue
	}
	return emitList(e, &o.out, queueList, l, func(items []apiQueued, total string) error {
		if len(items) == 0 {
			fmt.Fprintln(e.Stdout, total)
			return nil
		}
		tw := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tSTATE\tTO\tFROM\tQUEUED\tTEXT")
		for _, it := range items {
			text := strings.Join(strings.Fields(it.Text), " ")
			if r := []rune(text); len(r) > 60 && !o.out.full {
				text = string(r[:60]) + "…"
			}
			state := it.State
			if it.Held != "" && it.State == "pending" {
				state = "held (typing)"
			}
			if it.ScopeHeld != "" && it.State == "pending" {
				state = "held (scope)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", it.ID, state, o.out.cell(strings.TrimSpace(it.Name+" "+it.Agent)), it.From, it.At.Local().Format("15:04"), text)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
		fmt.Fprintln(e.Stdout, total)
		return nil
	})
}

// ---- mark / unmark ----

type apiSweepItem struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Branch string `json:"branch"`
	Reason string `json:"reason"`
	Marked bool   `json:"marked"`
	AdHoc  bool   `json:"ad_hoc"`
}

// sweepGroupNote says what happened to a group a flag opts into.
func sweepGroupNote(on, dry bool, hint string) string {
	switch {
	case on && !dry:
		return "marked"
	case on:
		return "would mark"
	}
	return "not marked; " + hint
}

// sweepOpts are sweep's flags (sweepSpec.flags binds them).
type sweepOpts struct {
	asJSON, dry, notify, markDelivered, buildOut, clearBuild bool
	idle, host, login                                        string
}

func (o *sweepOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.dry, "dry-run", false, "list what would be marked, mark nothing")
	fs.StringVar(&o.idle, "idle-after", "", "also count a worker still recorded as running whose agent has been idle this long (default 30m; 0 turns it off)")
	fs.BoolVar(&o.notify, "notify", false, "tell an idle coordinator the outcome (not with --dry-run)")
	fs.BoolVar(&o.markDelivered, "mark-delivered", false, "also mark the report-only workers (research, plan, review, spike, poc, eval, test) that reported, to discard their local commits (the user confirms each)")
	fs.BoolVar(&o.buildOut, "build-output", false, "instead: list this host's worktrees with no live agent whose build output (Cargo target/, node_modules, ...) exceeds 1 GB, with sizes; deletes nothing")
	fs.BoolVar(&o.clearBuild, "clear-build-output", false, "with --build-output: delete that build output (code, commits and untracked source stay)")
	fs.StringVar(&o.host, "host", "", "with --build-output: the host to sweep (default this one)")
	fs.StringVar(&o.login, "login", "", "with --build-output: the Tailscale login to act as (default $COMEBYE_LOGIN, else the first of $COMEBYE_TS_ALLOW_LOGIN)")
}

var sweepSpec = &cmdSpec{
	name:         "sweep",
	flags:        func(fs *flag.FlagSet) { new(sweepOpts).bind(fs) },
	summary:      "find finished workers, check each on its host and mark the ones with nothing to lose as ready to remove; list the rest with why (never removes anything). --build-output instead lists (or clears) big build output in worktrees with no live agent",
	placeholders: map[string]string{"idle-after": "DURATION", "host": "HOST", "login": "LOGIN"},
	examples: []string{
		`comebye sweep --dry-run`,
		`comebye sweep --notify --mark-delivered`,
		`comebye sweep --build-output --host myhost`,
	},
}

func cmdSweep(e *Env, args []string) error {
	var o sweepOpts
	fs := flag.NewFlagSet("sweep", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, sweepSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, dry, idle, notify, markDelivered := &o.asJSON, &o.dry, &o.idle, &o.notify, &o.markDelivered
	buildOut, clearBuild, host, login := &o.buildOut, &o.clearBuild, &o.host, &o.login
	if err := noArgs(pos); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if *clearBuild {
		*buildOut = true
	}
	if *buildOut {
		if err := checkHost(c, *host); err != nil {
			return err
		}
		return cmdBuildSweep(e, c, *host, *login, *clearBuild, *asJSON)
	}
	data, err := c.raw("POST", "/api/sweep", nil, map[string]any{"dry_run": *dry, "idle_after": *idle, "notify": *notify, "mark_delivered": *markDelivered})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		DryRun      bool           `json:"dry_run"`
		Ready       []apiSweepItem `json:"ready"`
		NeedsLook   []apiSweepItem `json:"needs_look"`
		Delivered   []apiSweepItem `json:"delivered"`
		Gone        []apiSweepItem `json:"gone"`
		Skipped     []apiSweepItem `json:"skipped"`
		Notified    string         `json:"notified"`
		NotifyError string         `json:"notify_error"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	verb := "Marked ready to remove"
	if r.DryRun {
		verb = "Would mark ready to remove (dry run)"
	}
	section := func(title string, items []apiSweepItem) {
		fmt.Fprintf(e.Stdout, "%s (%d)\n", title, len(items))
		for _, it := range items {
			tag := ""
			if it.AdHoc {
				tag = "  (no handoff)"
			}
			fmt.Fprintf(e.Stdout, "  %s  %s  %s%s\n    %s\n", it.ID, it.Name, it.Branch, tag, it.Reason)
		}
	}
	section(verb, r.Ready)
	section("Needs a look (not marked)", r.NeedsLook)
	section("Work delivered in the report; branch has local commits ("+sweepGroupNote(*markDelivered, r.DryRun, "mark with --mark-delivered")+")", r.Delivered)
	section("Gone: nothing left to lose or check ("+sweepGroupNote(true, r.DryRun, "")+")", r.Gone)
	// Held workers are listed with what holds them (a to-do waiting on it, a
	// cron, a loop, …: the hub's hold set); the rest of the skipped are counted.
	// So is a branch with no commits of its own (issue #154): it is not
	// merged work, and the user should see why it was not marked.
	var held, empty []apiSweepItem
	other := 0
	for _, it := range r.Skipped {
		switch {
		case strings.HasPrefix(it.Reason, "held: "):
			held = append(held, it)
		case strings.HasPrefix(it.Reason, "no commits of its own"):
			empty = append(empty, it)
		default:
			other++
		}
	}
	if len(held) > 0 {
		section("Skipped, held (not marked)", held)
	}
	if len(empty) > 0 {
		section("Skipped, no commits of its own (not marked)", empty)
	}
	fmt.Fprintf(e.Stdout, "Skipped: %d\n", other)
	if r.Notified != "" {
		fmt.Fprintf(e.Stdout, "Told %s.\n", r.Notified)
	} else if r.NotifyError != "" {
		fmt.Fprintf(e.Stdout, "Could not tell a coordinator: %s\n", r.NotifyError)
	}
	if !r.DryRun && len(r.Ready) > 0 {
		fmt.Fprintln(e.Stdout, "The user confirms removal in the app's removals review.")
	}
	return nil
}

// markOpts are mark's flags (markSpec.flags binds them).
type markOpts struct {
	asJSON, discard, noAsk, wait bool
	reason                       string
	delivered                    stringList
	notCaptured                  multiText
}

func (o *markOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.reason, "reason", "", "why the session can go (required)")
	fs.BoolVar(&o.discard, "discard", false, "propose discarding its work too: the worktree even if dirty or unmerged, and the branch")
	fs.BoolVar(&o.noAsk, "no-ask", false, "do not ask the session what is left to finish")
	fs.BoolVar(&o.wait, "wait", false, "wait (up to about 2 minutes) for the session's answer and print it")
	fs.Var(&o.delivered, "delivered", "with --discard: the Pages (pg_… ids) that capture the work, so its notes and docs are not kept as warnings (repeat or comma-separate)")
	fs.Var(&o.notCaptured, "not-captured", "with --delivered: something the pages do NOT hold (repeatable); it stays a warning")
}

var markSpec = &cmdSpec{
	name:         "mark",
	flags:        func(fs *flag.FlagSet) { new(markOpts).bind(fs) },
	summary:      "propose removing a session, or discarding its work (asks the session first; the user confirms in the app). --delivered records the Pages that capture the work, so its notes and docs are listed as captured, not as warnings",
	args:         "AGENT --reason TEXT",
	placeholders: map[string]string{"reason": "TEXT", "delivered": "pg_ID[,…]", "not-captured": "TEXT"},
	examples: []string{
		`comebye mark feat-x --reason "landed in 05e9603"`,
		`comebye mark research-y --reason "report delivered" --discard --delivered pg_0123456789`,
		`comebye mark feat-x --reason "superseded" --wait`,
	},
}

func cmdMark(e *Env, args []string) error {
	var o markOpts
	fs := flag.NewFlagSet("mark", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, markSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, reason, discard, noAsk, wait := &o.asJSON, &o.reason, &o.discard, &o.noAsk, &o.wait
	delivered, notCaptured := o.delivered, o.notCaptured
	if len(pos) != 1 {
		return usageErr("want exactly one AGENT")
	}
	if strings.TrimSpace(*reason) == "" {
		return usageErr("--reason is required: say why the session can go")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	if len(delivered) > 0 && !*discard {
		return usageErr("--delivered goes with --discard: pages capture work that is thrown away")
	}
	if len(delivered) > 0 {
		// Recorded first, so the session's answer is judged against it.
		if _, err := recordDelivery(c, t.ID, delivered, notCaptured); err != nil {
			return err
		}
	}
	data, err := c.raw("POST", "/api/marks", nil, map[string]any{"agent_id": t.ID, "reason": *reason, "discard": *discard, "no_ask": *noAsk})
	if err != nil {
		return err
	}
	var r struct {
		Mark apiMark `json:"mark"`
	}
	_ = json.Unmarshal(data, &r)
	ask := r.Mark.Ask
	if *wait && ask != nil && ask.State == "asking" {
		if ask, err = waitAsk(e, c, t.ID, r.Mark.At); err != nil {
			return err
		}
	}
	if *asJSON {
		var v map[string]any
		if *wait && json.Unmarshal(data, &v) == nil {
			if m, ok := v["mark"].(map[string]any); ok {
				m["ask"] = ask
				return jsonOut(e, v)
			}
		}
		return rawJSON(e, data)
	}
	if *discard {
		fmt.Fprintf(e.Stdout, "Proposed discarding %s: its session, worktree and branch. The user sees what would be lost and confirms in the app.\n", t.label())
	} else {
		fmt.Fprintf(e.Stdout, "Marked %s ready to remove. The user reviews the checks and confirms in the app.\n", t.label())
	}
	switch {
	case ask == nil:
	case ask.State == "asking":
		fmt.Fprintf(e.Stdout, "Asked the session what is left to finish; its answer shows in the app's review and in comebye ledger (or use --wait).\n")
	default:
		fmt.Fprintf(e.Stdout, "%s.\n", upperFirst(askText(ask)))
	}
	return nil
}

// askWaitFor bounds mark --wait: the hub gives up after 2 minutes.
const askWaitFor = 150 * time.Second

// waitAsk polls the ledger until the mark made at markedAt has an answer.
func waitAsk(e *Env, c *client, agentID string, markedAt time.Time) (*apiAsk, error) {
	sleep := e.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	for waited := time.Duration(0); ; waited += 2 * time.Second {
		var lg ledgerResp
		if err := c.call("GET", "/api/ledger", nil, nil, &lg); err != nil {
			return nil, err
		}
		marks := lg.Marks
		for _, en := range lg.Entries {
			if en.Mark != nil && en.AgentID == agentID {
				marks = append(marks, *en.Mark)
			}
		}
		var m *apiMark
		for i := range marks {
			if marks[i].AgentID == agentID {
				m = &marks[i]
			}
		}
		switch {
		case m == nil || !m.At.Equal(markedAt):
			return nil, errors.New("the mark was cleared or replaced while waiting")
		case m.Ask == nil || m.Ask.State != "asking":
			return m.Ask, nil
		case waited >= askWaitFor:
			return m.Ask, nil
		}
		sleep(2 * time.Second)
	}
}

// askText is a session's answer about its own removal, for people.
func askText(a *apiAsk) string {
	if a == nil {
		return ""
	}
	why := ""
	if a.Reason != "" {
		why = " (" + a.Reason + ")"
	}
	switch a.State {
	case "asking":
		return "asking the session what is left to finish"
	case "safe":
		return "the session says nothing is left to finish" + why
	case "unsafe":
		return "the session says this is left to finish: " + dash(a.Reason)
	case "unclear":
		return "the session answered neither NOTHING LEFT nor what is left: " + dash(a.Reason)
	case "no_answer":
		return "the session did not answer (not the same as safe)" + why
	case "not_asked":
		return "the session was not asked" + why
	}
	return "session answer: " + a.State
}

// printAsks lists the answers whose items the hub re-checked: what each
// "left to finish" answer named, how it stands now, and how old the answer is.
func printAsks(e *Env, lg *ledgerResp) {
	var ids []string
	for id, ar := range lg.Asks {
		if ar != nil && ar.State == "unsafe" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	sort.Strings(ids)
	fmt.Fprintln(e.Stdout, "\nWhat is left to finish, each item re-checked by the hub just now:")
	for _, id := range ids {
		ar := lg.Asks[id]
		verdict := "still holds"
		if ar.Resolved {
			verdict = "every item is done: counts as safe"
		}
		fmt.Fprintf(e.Stdout, "  %s: answered %s; %s\n", id, dash(ago(e, ar.AnsweredAt)), verdict)
		for _, it := range ar.Items {
			line := it.Label + " " + it.Now
			if it.Type == "other" {
				line = dash(it.Text) + " (" + it.Now + ")"
			} else if it.Text != "" {
				line += " (" + it.Text + ")"
			}
			fmt.Fprintf(e.Stdout, "    - %s [%s]\n", line, it.State)
		}
		if ar.Event {
			fmt.Fprintln(e.Stdout, "    an item changed after the answer: the hub will ask the session again")
		}
		if ar.Reasking != nil {
			fmt.Fprintln(e.Stdout, "    asking the session again…")
		}
		if ar.ReaskNote != "" {
			fmt.Fprintf(e.Stdout, "    %s\n", ar.ReaskNote)
		}
	}
}

// reaskOpts are reask's flags (reaskSpec.flags binds them).
type reaskOpts struct {
	asJSON bool
	item   int
}

func (o *reaskOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.IntVar(&o.item, "item", 0, "look again at this item (1-based, as `comebye ledger` lists them under the session)")
}

var reaskSpec = &cmdSpec{
	name:         "reask",
	flags:        func(fs *flag.FlagSet) { new(reaskOpts).bind(fs) },
	summary:      "ask a marked session again what is left to finish",
	args:         "AGENT",
	placeholders: map[string]string{"item": "N"},
	examples: []string{
		`comebye reask feat-x`,
		`comebye reask feat-x --item 2`,
	},
}

func cmdReask(e *Env, args []string) error {
	var o reaskOpts
	fs := flag.NewFlagSet("reask", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, reaskSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, item := &o.asJSON, &o.item
	if len(pos) != 1 {
		return usageErr("want exactly one AGENT")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/marks/reask", nil, map[string]any{"agent_id": t.ID, "item": *item})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	fmt.Fprintf(e.Stdout, "Asked %s again what is left to finish. Its old answer stands until it replies; see comebye ledger.\n", t.label())
	return nil
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

type apiPlan struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Size     int      `json:"size"`
	Phase    string   `json:"phase"`
	State    string   `json:"state"`
	Done     int      `json:"done"`
	Planner  string   `json:"planner"`
	Page     string   `json:"page"`
	Sets     []string `json:"sets"`
	Shepherd string   `json:"shepherd"`
	// ShepherdGone is set while the plan's shepherd is gone and no new one
	// has taken over.
	ShepherdGone *struct {
		Name      string `json:"name"`
		Replacing bool   `json:"replacing"`
	} `json:"shepherd_gone"`
	// ShepherdModel is the model the shepherd runs on.
	ShepherdModel string `json:"shepherd_model"`
	Issue         string `json:"issue"`
	Outcome       string `json:"outcome"`
	// Cancelled is who cancelled the plan; Working and Landing count members
	// of a settled plan still at work.
	Cancelled string `json:"cancelled"`
	Working   int    `json:"working"`
	Landing   int    `json:"landing"`
	// Moved counts members whose slice moved to another plan.
	Moved   int `json:"moved"`
	Members []struct {
		ID       string `json:"id"`
		Host     string `json:"host"`
		RepoName string `json:"repo_name"`
		Branch   string `json:"branch"`
		Status   string `json:"status"`
		Outcome  string `json:"outcome"`
		Reported bool   `json:"reported"`
		// After and Hold: what a waiting member waits for.
		After []string `json:"after"`
		Hold  *apiHold `json:"hold"`
		// MovedTo: where the member's slice moved (Outcome is "moved").
		MovedTo *struct {
			ID        string `json:"id"`
			Host      string `json:"host"`
			Plan      string `json:"plan"`
			PlanTitle string `json:"plan_title"`
			Outcome   string `json:"outcome"`
		} `json:"moved_to"`
		Slice string `json:"slice"`
	} `json:"members"`
	// Replaced are failed handoffs whose work a later one did.
	Replaced []struct {
		ID       string `json:"id"`
		Host     string `json:"host"`
		RepoName string `json:"repo_name"`
		Branch   string `json:"branch"`
		By       string `json:"by"`
		ByBranch string `json:"by_branch"`
		Who      string `json:"who"`
	} `json:"replaced"`
	// Slices is the plan's slice table with each slice's state (none for a
	// plan without one); Approved is its approved list once frozen.
	Slices     []apiSlice `json:"slices"`
	Approved   []string   `json:"approved"`
	ApprovedAt string     `json:"approved_at"`
	// IssueSync is what the hub did about the plan's tracking issue.
	IssueSync *struct {
		Own   bool `json:"own"`
		Notes []struct {
			Text string `json:"text"`
		} `json:"notes"`
		Recorded []struct {
			Args  []string `json:"args"`
			Stdin string   `json:"stdin"`
		} `json:"recorded"`
	} `json:"issue_sync"`
}

// apiSlice is one slice of a plan's table, as the hub shows it.
type apiSlice struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	WaitsFor  []string  `json:"waits_for"`
	Model     string    `json:"model"`
	Hosts     []string  `json:"hosts"`
	Optional  bool      `json:"optional"`
	State     string    `json:"state"`
	WaitsOpen []string  `json:"waits_open"`
	Waits     []apiWait `json:"waits"`
	Members   []string  `json:"members"`
}

// apiWait is one thing a slice waits for, in plain words (Text has the date).
type apiWait struct {
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Met   bool   `json:"met"`
	Never bool   `json:"never"`
}

// sliceStateText is a slice state in words.
func sliceStateText(st string) string {
	if st == "handed_off" {
		return "handed off"
	}
	return st
}

// planOpts are plan's flags (planSpec.flags binds them).
type planOpts struct {
	asJSON bool
	title  string
	size   int
	issue  string
	from   string
	slice  string
	update bool
	by     string
	undo   bool
}

func (o *planOpts) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.from, "from", "", "slices: the slice table as JSON (a file, or - for stdin)")
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.title, "title", "", "create: what the change is, in a few words")
	fs.IntVar(&o.size, "size", 0, "create: how many workers the whole change takes (leave it out while the plan is drafted: it is set when its decision set is submitted, or with `plan size`)")
	fs.StringVar(&o.slice, "slice", "", "sendback: the slice whose worker is sent back (its id on the plan's table, such as P3)")
	fs.BoolVar(&o.update, "update", false, "sendback: only ask the worker to bring its branch up to date (another slice landed first): not a failure, not counted")
	fs.StringVar(&o.by, "by", "", "replaced: the later handoff of the same plan that did the failed one's work")
	fs.BoolVar(&o.undo, "undo", false, "replaced: take the mark off, so the handoff counts as failed again")
	fs.StringVar(&o.issue, "issue", "", "link: the plan's tracking issue (an http(s) URL)")
}

var planSpec = &cmdSpec{
	name:         "plan",
	flags:        func(fs *flag.FlagSet) { new(planOpts).bind(fs) },
	summary:      "group handoffs into one change: the user is told once when all of them are done",
	common:       []string{"json"},
	placeholders: map[string]string{"title": "TEXT", "size": "N", "issue": "URL", "from": "FILE|-", "slice": "ID", "by": "HANDOFF"},
	examples: []string{
		`comebye plan create --title "AXI CLI"`,
		`comebye plan show p0123456789`,
		`comebye plan list --json`,
	},
	verbs: []verbSpec{
		{name: "create", args: "--title TEXT [--size N]", summary: "start a plan; hand the planner off with `comebye handoff --plan ID --role planner`, and each worker with `comebye handoff --plan ID`", flags: []string{"title", "size"},
			examples: []string{`comebye plan create --title "AXI CLI"`, `comebye plan create --title "AXI CLI" --size 6`}},
		{name: "show", args: "ID", summary: "one plan: its phase, planner, Page, decision sets, issue, and each of its handoffs and where it stands",
			examples: []string{`comebye plan show p0123456789`}},
		{name: "slices", args: "ID --from FILE", summary: "file the plan's slice table (the planner runs it, beside the plan's Page): each slice's id, title, waits_for (its own plan's slices, or another plan's as PLAN:SLICE), not_before (a date), hub_runs ({version, days}: the hub has run it that long), model, hosts, intent and spec, as JSON. Submitting the plan's set approves it; the hub then hands off only approved slices whose earlier slices landed", flags: []string{"from"},
			examples: []string{`comebye plan slices p0123456789 --from slices.json`, `comebye plan slices p0123456789 --from - < slices.json`}},
		{name: "sendback", args: "ID --slice X [--from FILE|-] [--update]", summary: "send the slice's worker back, as from the plan's owner (the plan's owner, a coordinator or the user), with the reason from a file or standard input. The hub counts: a slice is sent back once, a second one is refused and the hub asks the user (\"slice X failed twice\"). --update only asks the worker to bring its branch up to date because another slice landed first: not a failure, not counted. A plain `comebye prompt` is not counted", flags: []string{"slice", "update", "from"},
			examples: []string{`comebye plan sendback p0123456789 --slice P3 --from why.txt`, `comebye plan sendback p0123456789 --slice P3 --from - <<'EOF'` + "\n" + `CI is red: TestX fails on main after the rebase.` + "\n" + `EOF`, `comebye plan sendback p0123456789 --slice P3 --update`}},
		{name: "replaced", args: "ID HANDOFF (--by HANDOFF | --undo)", summary: "say that a later handoff of the plan did a failed one's work (a second try under another branch name; a retry on the same host, repository and branch is seen by itself): the failed one is not shown as failed nor counted; --undo takes that back. The user, a coordinator or the plan's owner", flags: []string{"by", "undo"},
			examples: []string{`comebye plan replaced p0123456789 h1111111111 --by h2222222222`, `comebye plan replaced p0123456789 h1111111111 --undo`}},
		{name: "list", summary: "every plan",
			examples: []string{`comebye plan list`, `comebye plan list --json`}},
		{name: "size", args: "ID N", summary: "set how many workers the plan takes (a plan made without --size takes the handoffs queued on it when its set is submitted)",
			examples: []string{`comebye plan size p0123456789 6`}},
		{name: "link", args: "ID", summary: "print the plan's link in the app; --issue sets its tracking issue", flags: []string{"issue"},
			examples: []string{`comebye plan link p0123456789`, `comebye plan link p0123456789 --issue https://github.com/o/r/issues/1`}},
		{name: "cancel", args: "ID", summary: "stop the plan: its queued handoffs fail and it settles as partial for good (running workers keep running); the user, a coordinator or the plan's owner",
			examples: []string{`comebye plan cancel p0123456789`}},
	},
}

// planLink is the address that opens a plan in the app (see todoLink).
func planLink(c *client, id string) (link string, full bool) {
	path := "/#/plan/" + id
	if w, err := c.getWhoami(); err == nil {
		if w.Hub != "" && w.Hub != "self" {
			return strings.TrimRight(w.Hub, "/") + path, true
		}
		if w.PublicURL != "" {
			return strings.TrimRight(w.PublicURL, "/") + path, true
		}
	}
	return path, false
}

func cmdPlan(e *Env, args []string) error {
	var o planOpts
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	o.bind(fs)
	v, rest, err := parseVerb(e, planSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, title, size := &o.asJSON, &o.title, &o.size
	pos := append([]string{v.name}, rest...)
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if pos[0] == "size" || pos[0] == "link" || pos[0] == "cancel" || pos[0] == "slices" || pos[0] == "sendback" || pos[0] == "replaced" {
		c.ownerAs(e)
	}
	decode := func(data []byte) (apiPlan, error) {
		var r struct {
			Plan apiPlan `json:"plan"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return apiPlan{}, fmt.Errorf("unexpected answer: %v", err)
		}
		return r.Plan, nil
	}
	switch pos[0] {
	case "create":
		if len(pos) != 1 || strings.TrimSpace(*title) == "" || *size < 0 {
			return usageErr("want plan create --title T [--size N]")
		}
		body := map[string]any{"title": *title}
		if *size > 0 {
			body["size"] = *size
		}
		data, err := c.raw("POST", "/api/plans", nil, body)
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		p, err := decode(data)
		if err != nil {
			return err
		}
		if p.Size == 0 {
			fmt.Fprintf(e.Stdout, "Plan %s created (drafting). Hand the planner off with `comebye handoff --plan %s --role planner …` and file its decision set with plan %s; the size is set when the set is submitted (or `comebye plan size %s N`).\n", p.ID, p.ID, p.ID, p.ID)
			return nil
		}
		fmt.Fprintf(e.Stdout, "Plan %s created (%d workers). Hand each one off with `comebye handoff --plan %s …`; the user is told once all %d are done.\n", p.ID, p.Size, p.ID, p.Size)
		return nil
	case "size":
		if len(pos) != 3 {
			return usageErr("want plan size ID N")
		}
		n, err := strconv.Atoi(pos[2])
		if err != nil || n < 1 {
			return usageErr("N is how many workers the plan takes (a number from 1)")
		}
		data, err := c.raw("POST", "/api/plans/"+url.PathEscape(pos[1])+"/size", nil, map[string]any{"size": n})
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		p, err := decode(data)
		if err != nil {
			return err
		}
		fmt.Fprintf(e.Stdout, "Plan %s takes %d workers (%s).\n", p.ID, p.Size, p.Phase)
		return nil
	case "slices":
		if len(pos) != 2 || o.from == "" {
			return usageErr("want plan slices ID --from FILE")
		}
		text, err := readInput(e, o.from, ledgerMaxSliceFile)
		if err != nil {
			return err
		}
		table, err := parseSliceTable([]byte(text))
		if err != nil {
			return usageErr("%s: %v", o.from, err)
		}
		reqBody := map[string]any{"slices": table}
		if t, ok := parseIssueText([]byte(text)); ok {
			reqBody["issue_text"] = t
		}
		data, err := c.raw("POST", "/api/plans/"+url.PathEscape(pos[1])+"/slices", nil, reqBody)
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		p, err := decode(data)
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(p.Slices))
		for _, sl := range p.Slices {
			ids = append(ids, sl.ID)
		}
		fmt.Fprintf(e.Stdout, "Plan %s: slice table filed (%d slices: %s).\n", p.ID, len(p.Slices), strings.Join(ids, ", "))
		if p.ApprovedAt == "" {
			fmt.Fprintln(e.Stdout, "Submitting the plan's decision set approves it: every slice not marked optional, and the set's adds=/drops= choices.")
		} else {
			fmt.Fprintf(e.Stdout, "Approved: %s (new slices wait for an answer marked adds=ID).\n", strings.Join(p.Approved, ", "))
		}
		return nil
	case "sendback":
		if len(pos) != 2 || strings.TrimSpace(o.slice) == "" {
			return usageErr("want plan sendback ID --slice X [--from FILE|-] [--update]")
		}
		reason := ""
		switch {
		case o.from != "":
			text, err := readInput(e, o.from, 64<<10)
			if err != nil {
				return err
			}
			reason = strings.TrimSpace(text)
		case !o.update:
			return usageErr("say what is wrong: --from FILE, or --from - for standard input (the reason goes to the worker)")
		}
		data, err := c.raw("POST", "/api/plans/"+url.PathEscape(pos[1])+"/sendback", nil, map[string]any{"slice": strings.TrimSpace(o.slice), "reason": reason, "update": o.update})
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		var r struct {
			Note   string `json:"note"`
			Worker string `json:"worker"`
			Queued bool   `json:"queued"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return fmt.Errorf("unexpected answer: %v", err)
		}
		fmt.Fprintf(e.Stdout, "Slice %s: %s (worker %s%s).\n", o.slice, r.Note, r.Worker, map[bool]string{true: ", queued until it can take it", false: ""}[r.Queued])
		return nil
	case "cancel":
		if len(pos) != 2 {
			return usageErr("want plan cancel ID")
		}
		data, err := c.raw("POST", "/api/plans/"+url.PathEscape(pos[1])+"/cancel", nil, map[string]any{})
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		var r struct {
			Plan    apiPlan  `json:"plan"`
			Stopped []string `json:"stopped"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return fmt.Errorf("unexpected answer: %v", err)
		}
		fmt.Fprintf(e.Stdout, "Plan %s cancelled: it settled as %s, and %d queued handoff(s) were stopped.\n", r.Plan.ID, r.Plan.Outcome, len(r.Stopped))
		if r.Plan.Working > 0 || r.Plan.Landing > 0 {
			fmt.Fprintf(e.Stdout, "Still at work: %d running, %d landing (stop them with `comebye remove` or let them finish).\n", r.Plan.Working, r.Plan.Landing)
		}
		return nil
	case "replaced":
		if len(pos) != 3 || (o.by == "") != o.undo {
			return usageErr("want plan replaced ID HANDOFF --by HANDOFF, or plan replaced ID HANDOFF --undo")
		}
		data, err := c.raw("POST", "/api/plans/"+url.PathEscape(pos[1])+"/replaced", nil, map[string]any{"entry": pos[2], "by": o.by, "undo": o.undo})
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		p, err := decode(data)
		if err != nil {
			return err
		}
		what := "is marked as replaced by " + o.by
		if o.undo {
			what = "counts as failed again"
		}
		fmt.Fprintf(e.Stdout, "Plan %s: %s %s. The plan is %s, %d handed off.\n", p.ID, pos[2], what, p.Phase, len(p.Members))
		return nil
	case "link":
		if len(pos) != 2 {
			return usageErr("want plan link ID [--issue URL]")
		}
		path := "/api/plans/" + url.PathEscape(pos[1])
		var data []byte
		if o.issue != "" {
			data, err = c.raw("POST", path+"/issue", nil, map[string]any{"issue": o.issue})
		} else {
			data, err = c.raw("GET", path, nil, nil)
		}
		if err != nil {
			return err
		}
		p, err := decode(data)
		if err != nil {
			return err
		}
		link, full := planLink(c, p.ID)
		if *asJSON {
			return rawJSONValue(e, map[string]any{"plan": p.ID, "url": link, "full": full, "issue": p.Issue})
		}
		fmt.Fprintln(e.Stdout, link)
		if !full {
			fmt.Fprintln(e.Stderr, "That is a path on the hub: open it in the app, or set the hub's -public-url for a full link.")
		}
		if o.issue != "" {
			fmt.Fprintf(e.Stderr, "Issue: %s\n", p.Issue)
		}
		return nil
	case "show", "list":
		path := "/api/plans"
		if pos[0] == "show" {
			if len(pos) != 2 {
				return usageErr("want plan show ID")
			}
			path += "/" + url.PathEscape(pos[1])
		} else if len(pos) != 1 {
			return usageErr("plan list takes no argument")
		}
		data, err := c.raw("GET", path, nil, nil)
		if err != nil {
			return err
		}
		if *asJSON {
			return rawJSON(e, data)
		}
		var r struct {
			Plan  *apiPlan  `json:"plan"`
			Plans []apiPlan `json:"plans"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return fmt.Errorf("unexpected answer: %v", err)
		}
		if r.Plan != nil {
			r.Plans = []apiPlan{*r.Plan}
		}
		if len(r.Plans) == 0 {
			fmt.Fprintln(e.Stdout, "No plans.")
		}
		for _, p := range r.Plans {
			size := "size not set"
			if p.Size > 0 {
				size = fmt.Sprintf("%d of %d finished", p.Done, p.Size)
			}
			phase := p.Phase
			if phase == "" {
				phase = p.State // a hub from before phases
			}
			moved := ""
			if p.Moved > 0 {
				moved = fmt.Sprintf(", %d moved", p.Moved)
			}
			fmt.Fprintf(e.Stdout, "%s  %s  %s  %s (%d handed off%s)\n", p.ID, dash(phase), p.Title, size, len(p.Members), moved)
			if r.Plan != nil {
				for _, kv := range [][2]string{{"planner", p.Planner}, {"page", p.Page}, {"sets", strings.Join(p.Sets, ", ")}, {"shepherd", p.Shepherd}, {"shepherd model", p.ShepherdModel}, {"issue", p.Issue}, {"cancelled by", p.Cancelled}} {
					if kv[1] != "" {
						fmt.Fprintf(e.Stdout, "  %s: %s\n", kv[0], kv[1])
					}
				}
			}
			if g := p.ShepherdGone; r.Plan != nil && g != nil {
				now := "the plan is back with its coordinator"
				if g.Replacing {
					now = "a new one is starting"
				}
				fmt.Fprintf(e.Stdout, "  shepherd gone: %s; %s\n", g.Name, now)
			}
			if r.Plan != nil && p.IssueSync != nil {
				if p.IssueSync.Own {
					fmt.Fprintln(e.Stdout, "  issue: made and kept by the hub")
				}
				for _, n := range p.IssueSync.Notes {
					fmt.Fprintf(e.Stdout, "  issue note: %s\n", n.Text)
				}
				if len(p.IssueSync.Recorded) > 0 {
					fmt.Fprintf(e.Stdout, "  github dry run: %d command(s) recorded, not run:\n", len(p.IssueSync.Recorded))
					for _, c := range p.IssueSync.Recorded {
						fmt.Fprintf(e.Stdout, "    %s\n", strings.Join(c.Args, " "))
						for _, l := range strings.Split(strings.TrimRight(c.Stdin, "\n"), "\n") {
							if l != "" {
								fmt.Fprintf(e.Stdout, "      | %s\n", l)
							}
						}
					}
				}
			}
			if len(p.Slices) > 0 {
				approved := "not yet (the plan's decision set is not submitted)"
				if p.ApprovedAt != "" {
					approved = strings.Join(p.Approved, ", ")
					if approved == "" {
						approved = "none"
					}
				}
				fmt.Fprintf(e.Stdout, "  slices (approved: %s):\n", approved)
				for _, sl := range p.Slices {
					var more []string
					if len(sl.WaitsFor) > 0 && len(sl.Waits) == 0 { // a hub that does not say it in words
						more = append(more, "waits for "+strings.Join(sl.WaitsFor, ", "))
					}
					if sl.Model != "" {
						more = append(more, sl.Model)
					}
					if len(sl.Hosts) > 0 {
						more = append(more, "on "+strings.Join(sl.Hosts, ", "))
					}
					if sl.Optional {
						more = append(more, "optional")
					}
					if len(sl.Members) > 0 {
						more = append(more, strings.Join(sl.Members, ", "))
					}
					tail := ""
					if len(more) > 0 {
						tail = " (" + strings.Join(more, "; ") + ")"
					}
					fmt.Fprintf(e.Stdout, "    %s  %s  %s%s\n", sl.ID, sliceStateText(sl.State), sl.Title, tail)
					for _, w := range sl.Waits {
						// What it waits for, in words with the date; once it is
						// building, only what is still open matters.
						if w.Met && (sl.State == "waiting" || sl.State == "ready" || sl.State == "proposed") {
							fmt.Fprintf(e.Stdout, "        met: %s\n", w.Text)
						} else if !w.Met {
							fmt.Fprintf(e.Stdout, "        waits for %s\n", w.Text)
						}
					}
				}
			}
			for _, m := range p.Members {
				if t := m.MovedTo; t != nil {
					// The slice was run again in another plan: that plan's
					// handoff is where it stands (`comebye plan show` it).
					there := map[string]string{"ok": "finished there", "pending": "still at work there", "failed": "failed there too"}[t.Outcome]
					if there == "" {
						there = t.Outcome
					}
					fmt.Fprintf(e.Stdout, "  %s  moved  %s/%s on %s: moved → %s %q, %s (%s on %s)\n", m.ID, dash(m.RepoName), m.Branch, m.Host, t.Plan, t.PlanTitle, there, t.ID, t.Host)
					continue
				}
				if m.Hold != nil {
					fmt.Fprintf(e.Stdout, "  %s  %s  %s/%s on %s: %s (%s)\n", m.ID, m.Outcome, dash(m.RepoName), m.Branch, m.Host, m.Status, m.Hold.text(m.After))
					continue
				}
				fmt.Fprintf(e.Stdout, "  %s  %s  %s/%s on %s: %s (%s)\n", m.ID, m.Outcome, dash(m.RepoName), m.Branch, m.Host, m.Status, map[bool]string{true: "report captured", false: "no report yet"}[m.Reported])
			}
			for _, m := range p.Replaced {
				fmt.Fprintf(e.Stdout, "  %s  replaced  %s/%s on %s: replaced by %s (%s), said %s\n", m.ID, dash(m.RepoName), m.Branch, m.Host, m.By, dash(m.ByBranch), m.Who)
			}
		}
		return nil
	}
	return usageErr("want create, show ID, list, size ID N, slices ID --from FILE, link ID, cancel ID or replaced ID HANDOFF")
}

// ledgerMaxSliceFile bounds a slice table file (the hub caps the briefs at
// 128 kB).
const ledgerMaxSliceFile = 256 << 10

// parseSliceTable reads a slice table file: {"slices": [...]} or a bare
// list of slices. The hub checks the slices themselves.
func parseSliceTable(data []byte) ([]map[string]any, error) {
	var wrapped struct {
		Slices []map[string]any `json:"slices"`
	}
	trim := bytes.TrimSpace(data)
	if len(trim) > 0 && trim[0] == '[' {
		if err := json.Unmarshal(trim, &wrapped.Slices); err != nil {
			return nil, fmt.Errorf("not JSON: %v", err)
		}
	} else if err := json.Unmarshal(trim, &wrapped); err != nil {
		return nil, fmt.Errorf("not JSON: %v", err)
	}
	if len(wrapped.Slices) == 0 {
		return nil, fmt.Errorf(`no slices: want {"slices": [{"id": "P1", "title": "...", "waits_for": [], "model": "...", "hosts": [], "intent": "...", "spec": "..."}]}`)
	}
	return wrapped.Slices, nil
}

// parseIssueText reads the planner's text for the plan's tracking issue from
// a slice table file: the "issue_text" beside "slices".
func parseIssueText(data []byte) (string, bool) {
	var wrapped struct {
		IssueText *string `json:"issue_text"`
	}
	if json.Unmarshal(bytes.TrimSpace(data), &wrapped) != nil || wrapped.IssueText == nil {
		return "", false
	}
	return *wrapped.IssueText, true
}

// stringList is a repeatable, comma-separable flag.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*l = append(*l, p)
		}
	}
	return nil
}

// jsonOpts are the flags of a command that takes only --json.
type jsonOpts struct{ asJSON bool }

func (o *jsonOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
}

var handoffStartSpec = &cmdSpec{
	name:    startCmd,
	flags:   func(fs *flag.FlagSet) { new(jsonOpts).bind(fs) },
	summary: "start a handoff that is waiting for earlier steps now (e.g. a step that went idle without reporting)",
	args:    "ID",
	examples: []string{
		`comebye handoff start hd0123456789`,
		`comebye handoff start hd0123456789 --json`,
	},
}

var cancelSpec = &cmdSpec{
	name:    "cancel",
	flags:   func(fs *flag.FlagSet) { new(jsonOpts).bind(fs) },
	summary: "give up on a handoff that is waiting for earlier steps",
	args:    "ID",
	examples: []string{
		`comebye cancel hd0123456789`,
		`comebye cancel hd0123456789 --json`,
	},
}

func cmdHandoffStart(e *Env, args []string) error { return queuedAction(e, handoffStartSpec, args) }
func cmdCancel(e *Env, args []string) error       { return queuedAction(e, cancelSpec, args) }

// queuedAction is handoff start or cancel: both act on a waiting handoff by id.
func queuedAction(e *Env, s *cmdSpec, args []string) error {
	verb := s.name
	if s == handoffStartSpec {
		verb = "release" // the API route keeps its name
	}
	var o jsonOpts
	fs := flag.NewFlagSet(s.name, flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, s, fs, args)
	if err != nil {
		return err
	}
	asJSON := &o.asJSON
	if len(pos) != 1 {
		return usageErr("want exactly one handoff ID (see `comebye ledger`)")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	c.ownerAs(e)
	data, err := c.raw("POST", "/api/handoffs/"+url.PathEscape(pos[0])+"/"+verb, nil, map[string]string{})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Entry apiEntry `json:"entry"`
	}
	_ = json.Unmarshal(data, &r)
	if verb == "cancel" {
		fmt.Fprintf(e.Stdout, "Cancelled %s (%s).\n", r.Entry.Branch, r.Entry.ID)
	} else {
		fmt.Fprintf(e.Stdout, "Started %s on %s (%s, %s).\n", r.Entry.Branch, r.Entry.Host, dash(r.Entry.AgentName), r.Entry.AgentID)
	}
	return nil
}

var standingSpec = &cmdSpec{
	name:    "standing",
	summary: "declare or clear a running worker's standing role (handoff id, worker name or branch): what it stands by to do, such as a PR shepherd or a planner waiting on decisions. A standing worker is held: the hub never marks, parks, archives or removes it by itself, even after it reports. A hub loop is standing too; `comebye loop clear` clears both",
	flags:   func(fs *flag.FlagSet) { fs.Bool("json", false, "machine-readable output") },
	common:  []string{"json"},
	examples: []string{
		`comebye standing set pr-shepherd "drives the open PRs; daily check"`,
		`comebye standing clear pr-shepherd`,
	},
	verbs: []verbSpec{
		{name: "set", args: "WORKER TEXT", summary: "declare the worker's standing role (TEXT: what it stands by to do)",
			examples: []string{`comebye standing set pr-shepherd "drives the open PRs; daily check"`}},
		{name: "clear", args: "WORKER", summary: "clear the role: the worker follows the idle clock again (a loop still holds it until `comebye loop clear`)",
			examples: []string{`comebye standing clear pr-shepherd`}},
	},
}

func cmdStanding(e *Env, args []string) error {
	fs := flag.NewFlagSet("standing", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "machine-readable output")
	v, pos, err := parseVerb(e, standingSpec, fs, args)
	if err != nil {
		return err
	}
	body := map[string]any{}
	switch {
	case v.name == "clear" && len(pos) != 1:
		return usageErr("want exactly one worker: a handoff id, worker name or branch (see `comebye ledger`)")
	case v.name == "clear":
		body["clear"] = true
	case len(pos) < 2 || strings.TrimSpace(strings.Join(pos[1:], " ")) == "":
		return usageErr("want a worker (a handoff id, worker name or branch) and what it stands by to do")
	default:
		body["standing"] = strings.Join(pos[1:], " ")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	c.ownerAs(e)
	data, err := c.raw("POST", "/api/handoffs/"+url.PathEscape(pos[0])+"/standing", nil, body)
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Entry apiEntry `json:"entry"`
	}
	_ = json.Unmarshal(data, &r)
	who := r.Entry.Branch + " (" + r.Entry.ID + ")"
	switch {
	case v.name == "set":
		fmt.Fprintf(e.Stdout, "%s is standing: %s. The hub will not mark, park, archive or remove it by itself; `comebye standing clear %s` ends it.\n", who, r.Entry.Standing, pos[0])
	case r.Entry.Loop != "":
		fmt.Fprintf(e.Stdout, "%s has no declared standing role now, but its hub loop still holds it; `comebye loop clear %s` takes both off.\n", who, pos[0])
	default:
		fmt.Fprintf(e.Stdout, "%s is no longer standing: it follows the idle clock again.\n", who)
	}
	return nil
}

// loopNote is the ledger's note for a loop worker.
func loopNote(e *Env, en apiEntry) string {
	n := "loop"
	if m := en.LoopEveryMinutes; m > 0 {
		every := fmt.Sprintf("%dm", m)
		if m%60 == 0 {
			every = fmt.Sprintf("%dh", m/60)
		}
		n += " every " + every
	}
	if en.LastPassAt != nil && en.Status == "running" {
		n += ", last pass ended " + ago(e, *en.LastPassAt)
	}
	return n + ": " + en.Loop
}

type loopOpts struct {
	json                  bool
	every, text, approved string
}

func (o *loopOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.json, "json", false, "machine-readable output")
	fs.StringVar(&o.every, "every", "", "set: how often the hub sends it a pass, e.g. 1h or 90m (1m to 168h), counted from the end of the last pass; left out, no passes, only the default loop nudge (10 minutes idle)")
	fs.StringVar(&o.text, "text", "", "set: what one pass does, sent as the pass prompt (left out, its handoff's --loop text, else a generic line)")
	fs.StringVar(&o.approved, "approved", "", "set: the to-do the hub filed when it refused this text (needs_approval: it grants a force-push, or a kubectl delete over a filter), once the user answered it ok in the app")
}

var loopSpec = &cmdSpec{
	name:         "loop",
	summary:      "register a running worker (handoff id, worker name or branch) as a standing loop that runs a pass every D (e.g. an hourly steward): the hub sends it the loop text as a prompt each time a pass is due, D after the last pass ended (never while one runs or is still queued), so the worker schedules nothing itself (no ScheduleWakeup or cron; pi workers can loop too). Its pass ends are \"between passes\", not finished, so no finished notice goes out and the sweep leaves it alone. clear takes the loop off and stops the passes",
	flags:        func(fs *flag.FlagSet) { new(loopOpts).bind(fs) },
	common:       []string{"json"},
	placeholders: map[string]string{"every": "DURATION", "text": "TEXT", "approved": "TODO_ID"},
	examples: []string{
		`comebye loop set steward --every 1h --text "run a steward pass"`,
		`comebye loop clear hd0123456789`,
	},
	verbs: []verbSpec{
		{name: "set", args: "WORKER", summary: "make the worker (a handoff id, worker name or branch; see `comebye ledger`) a loop worker", flags: []string{"every", "text", "approved"},
			examples: []string{`comebye loop set steward --every 1h --text "run a steward pass"`, `comebye loop set feat/watch-pr`}},
		{name: "clear", args: "WORKER", summary: "take the loop off: its next pass end finishes it as usual",
			examples: []string{`comebye loop clear steward`}},
	},
}

func cmdLoop(e *Env, args []string) error {
	var o loopOpts
	fs := flag.NewFlagSet("loop", flag.ContinueOnError)
	o.bind(fs)
	v, pos, err := parseVerb(e, loopSpec, fs, args)
	if err != nil {
		return err
	}
	verb, asJSON, every, text := v.name, &o.json, &o.every, &o.text
	if len(pos) != 1 {
		return usageErr("want exactly one worker: a handoff id, worker name or branch (see `comebye ledger`)")
	}
	body := map[string]any{}
	if verb == "clear" {
		body["clear"] = true
	} else {
		if *every != "" {
			d, err := time.ParseDuration(*every)
			if err != nil || d < time.Minute || d > 7*24*time.Hour {
				return usageErr("--every wants a duration from 1m to 168h, such as 1h or 90m")
			}
		}
		body["every"], body["loop"] = *every, *text
		if o.approved != "" {
			body["approved"] = o.approved
		}
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	c.ownerAs(e)
	data, err := c.raw("POST", "/api/handoffs/"+url.PathEscape(pos[0])+"/loop", nil, body)
	if err != nil {
		return err
	}
	var r struct {
		Entry apiEntry `json:"entry"`
	}
	_ = json.Unmarshal(data, &r)
	if verb == "clear" {
		if *asJSON {
			return rawJSON(e, data)
		}
		fmt.Fprintf(e.Stdout, "%s (%s) is no longer a loop worker or standing: its next pass end finishes it as usual.\n", r.Entry.Branch, r.Entry.ID)
		return nil
	}
	status := r.Entry.Live.Status
	if !r.Entry.Live.Present && r.Entry.AgentID != "" {
		if ar, err := c.getAgents(); err == nil {
			for _, a := range ar.Agents {
				if a.ID == r.Entry.AgentID {
					status = a.Status
				}
			}
		}
	}
	np := nextPass(e, r.Entry, status)
	if np.at != nil {
		t := np.at.UTC().Truncate(time.Second)
		np.at = &t
	}
	if *asJSON {
		// The hub's answer, with when the next pass comes and how to send one now.
		var m map[string]json.RawMessage
		if err := json.Unmarshal(data, &m); err != nil {
			return rawJSON(e, data)
		}
		out := ordered{}
		for _, k := range sortedKeys(m) {
			out = append(out, kv{k, m[k]})
		}
		help := []string{"next pass: " + np.line}
		if np.now != "" {
			help = append(help, np.now)
		}
		return jsonOut(e, append(out, kv{"next_pass_at", np.at}, kv{"help", help}))
	}
	fmt.Fprintf(e.Stdout, "%s (%s) is a loop worker: %s. Its pass ends are between passes now, not finished (status %s).\n", r.Entry.Branch, r.Entry.ID, loopNote(e, r.Entry), r.Entry.Status)
	fmt.Fprintf(e.Stdout, "next pass: %s\n", np.line)
	if np.now != "" {
		fmt.Fprintf(e.Stdout, "help: %s\n", np.now)
	}
	return nil
}

// A loopPass says when a loop worker's next pass comes.
type loopPass struct {
	// line: "about 14:05 (1h after the last pass ended)", "due now: …".
	line string
	// at: when, if the hub's clock says (nil before the first pass).
	at *time.Time
	// now: when the next pass is about an interval away, how to run one
	// now ("`comebye prompt …` runs a pass now; …").
	now string
}

// nextPass is when the hub sends en its next pass (internal/server's
// loopPass): an interval after the last pass ended (any turn's end counts),
// or before the first, an interval after the hub first sees it idle.
// status is the agent's own (idle, working, …).
func nextPass(e *Env, en apiEntry, status string) loopPass {
	now := e.Now()
	every := time.Duration(en.LoopEveryMinutes) * time.Minute
	if every <= 0 {
		return loopPass{line: "none scheduled: without --every the hub only nudges it when it sits idle with nothing running (after 10 minutes)"}
	}
	d := shortDur(every)
	who := en.AgentName
	if who == "" {
		who = en.AgentID
	}
	if who == "" {
		who = en.ID
	}
	sendNow := fmt.Sprintf("`comebye prompt %s %s` runs a pass now; the next then comes %s after it ends", shellQuote(who), shellQuote(orStr(en.Loop, "run one pass of your loop")), d)
	if en.LastPassAt != nil {
		due := en.LastPassAt.Add(every)
		if !due.After(now) {
			return loopPass{line: fmt.Sprintf("due now (%s after the last pass ended): the hub sends it once the worker is idle", d), at: &due}
		}
		p := loopPass{line: fmt.Sprintf("about %s (%s after the last pass ended %s)", clock(due, now), d, ago(e, *en.LastPassAt)), at: &due}
		if due.Sub(now) > every*3/4 {
			p.now = sendNow
		}
		return p
	}
	if status == "idle" || status == "done" {
		due := now.Add(every)
		return loopPass{line: fmt.Sprintf("about %s (%s after the hub first sees it idle; it is idle now)", clock(due, now), d), at: &due, now: sendNow}
	}
	return loopPass{line: fmt.Sprintf("%s after its current turn ends (it is %s)", d, orStr(status, "not idle")), now: sendNow}
}

// clock is t as HH:MM today, else with the date.
func clock(t, now time.Time) string {
	return logWhen(t, now)
}

func orStr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

// reportOpts are report's flags (reportSpec.flags binds them).
type reportOpts struct {
	asJSON   bool
	progress bool
	phase    string
	asIs     bool
	fields   string
}

func (o *reportOpts) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.fields, "fields", "", "a JSON file of the report's decisions (in the form of `todo set create`'s) and your own view of the risk (undo, blast_radius, new_dependencies, production, sensitive_data: each a level low, medium or high and one line why); decisions sent here win over the text's Decisions for the user, which may then only refer to them")
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.progress, "progress", false, "send a progress note, not a report: it never finishes or lands anything")
	fs.StringVar(&o.phase, "phase", "", "with --progress, the step of landing you are on: rebase, tests, push or ci")
	fs.BoolVar(&o.asIs, "as-is", false, "send the report unchecked, whatever its format (when you were told to use another one, or cannot fix it): the requester is told it was sent as is, to read it themselves")
}

// reportFieldsSchema is the JSON `report --fields` reads
// (internal/report/fields.go; the hub checks the decisions as a set's).
const reportFieldsSchema = `Fields (--fields FILE): one JSON object; either part may be left out.
{
  "decisions": [   // the form of comebye todo set create's decisions; [] for none
    {"id": "D1", "title": "Land slice P4: decisions as fields?", "question": "...",
     "options": [{"label": "Land it", "detail": "push to main", "lands": ["P4"]},
                 {"label": "Hold it", "starts_work": false}],
     "recommend": 1}
  ],
  "risk": {        // your own view; each item a level and one line why
    "undo":             {"level": "low|medium|high", "why": "..."},
    "blast_radius":     {"level": "...", "why": "..."},
    "new_dependencies": {"level": "...", "why": "..."},
    "production":       {"level": "...", "why": "..."},
    "sensitive_data":   {"level": "...", "why": "..."}
  }
}
Decisions sent here win over the text's Decisions for the user, which then only
refers to them ("Sent as fields."). One decision is filed as one item, two or more as
one set, as the same decisions in Markdown are. The risk part is shown on the question
that asks the user to land, marked as your own view, beside what the hub counts itself.
A file that does not check is refused, and nothing is recorded.`

var reportSpec = &cmdSpec{
	name:         "report",
	flags:        func(fs *flag.FlagSet) { new(reportOpts).bind(fs) },
	summary:      "(workers) declare yourself done and send your final report to whoever handed you the task; a report with a section missing or a decisions section the hub cannot read is refused with the fix (--as-is sends it unchecked); --progress sends a short note on what you are doing instead, which is not a report and finishes nothing; its TEXT is the note itself (a lone - reads it from stdin, never a file name), and a failure prints an error and exits non-zero",
	args:         "FILE|- | --progress TEXT|-",
	schema:       reportFieldsSchema,
	placeholders: map[string]string{"fields": "FILE"},
	enums:        map[string]enum{"phase": oneOf(ledger.ProgressPhases...)},
	examples: []string{
		`comebye report - < report.md`,
		"comebye report --fields fields.json - < report.md",
		`comebye report --progress --phase tests "go test running"`,
	},
}

func cmdReport(e *Env, args []string) error {
	var o reportOpts
	fs := flag.NewFlagSet("report", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, reportSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, progress, phase := &o.asJSON, &o.progress, &o.phase
	if *phase != "" && !*progress {
		return usageErr("--phase goes with --progress")
	}
	if o.asIs && *progress {
		return usageErr("--as-is goes with a report, not with --progress (a note is never checked)")
	}
	if o.fields != "" && *progress {
		return usageErr("--fields goes with a report, not with --progress")
	}
	if o.fields == "-" {
		return usageErr("--fields wants a FILE: stdin carries the report")
	}
	if *progress {
		if len(pos) == 0 {
			return usageErr("--progress wants the note's TEXT (or - for stdin)")
		}
		// The note is literal text; only a lone "-" means stdin. Words
		// left unquoted are joined, never taken for file names.
		return cmdProgress(e, strings.Join(pos, " "), *phase, *asJSON)
	}
	if len(pos) != 1 {
		return usageErr("want report FILE (or - for stdin)")
	}
	text, err := readInput(e, pos[0], 64<<10)
	if err != nil {
		return fmt.Errorf("cannot read the report from %q: %v (nothing was sent; to send text, use `comebye report -` with it on stdin, or `comebye report --progress \"text\"` for a note)", pos[0], err)
	}
	if strings.TrimSpace(text) == "" {
		return usageErr("the report is empty")
	}
	// Checked here first, then by the hub ("check"), which also knows
	// whether this is a landing report: one needs no decisions section, so
	// that one is left to the hub.
	var fields *report.Fields
	var rawFields json.RawMessage
	if o.fields != "" {
		data, err := readInput(e, o.fields, 64<<10)
		if err != nil {
			return fmt.Errorf("cannot read the fields file %q: %v (nothing was sent)", o.fields, err)
		}
		if fields, err = report.ParseFields([]byte(data)); err != nil {
			return fmt.Errorf("the report was not sent: %v (the form: `comebye report --help`; decisions as in `comebye todo set create --help`)", err)
		}
		rawFields = json.RawMessage(data)
	}
	body := map[string]any{"text": text, "check": true}
	if o.asIs {
		body = map[string]any{"text": text, "as_is": true}
	} else if probs := report.RefusalsWith(text, true, fields.HasDecisions()); len(probs) > 0 {
		return errors.New(report.RefusalMessage(probs))
	}
	if rawFields != nil {
		body["fields"] = rawFields
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/report", nil, body)
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Entry apiEntry `json:"entry"`
	}
	_ = json.Unmarshal(data, &r)
	if o.asIs {
		fmt.Fprintf(e.Stdout, "Report recorded for %s (%s) as is: the requester is told to read it themselves. You can stop now.\n", r.Entry.Branch, r.Entry.ID)
		return nil
	}
	if probs := report.Warnings(text); len(probs) > 0 {
		fmt.Fprintf(e.Stderr, "warning: the report is not quite in the handoff's format: %s. It was recorded anyway; unless you were told to use another format, send a corrected one with `comebye report -` now, in this turn: within %d minutes it replaces this one and the requester is not told twice.\n", strings.Join(probs, "; "), int(ledger.ReportRefileWindow/time.Minute))
		fmt.Fprintf(e.Stdout, "Report recorded for %s (%s).\n", r.Entry.Branch, r.Entry.ID)
		return nil
	}
	fmt.Fprintf(e.Stdout, "Report recorded for %s (%s). You can stop now.\n", r.Entry.Branch, r.Entry.ID)
	return nil
}

// cmdProgress sends a progress note: what the worker is doing now. The hub
// keeps it for the card ("landing: tests running") and does not take it as
// a report, so it is the right thing to send while a long step runs.
func cmdProgress(e *Env, src, phase string, asJSON bool) error {
	text := src
	if src == "-" {
		var err error
		if text, err = readInput(e, src, 4<<10); err != nil {
			return fmt.Errorf("cannot read the note from stdin: %v (nothing was sent)", err)
		}
	}
	if len(text) > 4<<10 {
		return fmt.Errorf("the note is larger than %d bytes (nothing was sent)", 4<<10)
	}
	if strings.TrimSpace(text) == "" {
		return usageErr("the note is empty")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/report", nil, map[string]any{"text": text, "progress": true, "phase": phase})
	if err != nil {
		return err
	}
	if asJSON {
		return rawJSON(e, data)
	}
	fmt.Fprintln(e.Stdout, "Progress noted. It is not a report: nothing is finished or landed by it. Keep going, and send your report with `comebye report -` when you are done.")
	return nil
}

// onBoard says whether a ledger status has a session to track and is on
// the board (vocab.BoardStatuses): archived work is left out on purpose,
// as the app's board leaves it out (`comebye shelved` lists it).
func onBoard(s string) bool {
	return slices.Contains(vocab.BoardStatuses, s)
}

func shortSHAs(shas []string) []string {
	out := make([]string, len(shas))
	for i, s := range shas {
		out[i] = s[:min(7, len(s))]
	}
	return out
}

var unmarkSpec = &cmdSpec{
	name:    "unmark",
	flags:   func(fs *flag.FlagSet) { new(jsonOpts).bind(fs) },
	summary: "withdraw a removal proposal and keep the agent",
	args:    "AGENT",
	examples: []string{
		`comebye unmark feat-x`,
		`comebye unmark myhost/w1Q:p1 --json`,
	},
}

func cmdUnmark(e *Env, args []string) error {
	var o jsonOpts
	fs := flag.NewFlagSet("unmark", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, unmarkSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON := &o.asJSON
	if len(pos) != 1 {
		return usageErr("want exactly one AGENT")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/marks/clear", nil, map[string]string{"agent_id": t.ID})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Cleared bool `json:"cleared"`
	}
	_ = json.Unmarshal(data, &r)
	if r.Cleared {
		fmt.Fprintf(e.Stdout, "Unmarked %s: kept, so nothing marks it again until its next round of work ends.\n", t.label())
	} else {
		fmt.Fprintf(e.Stdout, "%s was not marked.\n", t.label())
	}
	return nil
}

// ---- playbook / presets (local, no server) ----

// playbookOpts are playbook's flags (playbookSpec.flags binds them).
type playbookOpts struct{ harness string }

func (o *playbookOpts) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.harness, "harness", "generic", "the harness to write it for: a pi agent definition, a CLAUDE.md for claude, or plain markdown")
}

var playbookSpec = &cmdSpec{
	name:    "playbook",
	flags:   func(fs *flag.FlagSet) { new(playbookOpts).bind(fs) },
	summary: "print the coordinator playbook",
	enums:   map[string]enum{"harness": {values: playbook.Harnesses, fold: true}},
	examples: []string{
		`comebye playbook`,
		`comebye playbook --harness claude > CLAUDE.md`,
	},
}

func cmdPlaybook(e *Env, args []string) error {
	var o playbookOpts
	fs := flag.NewFlagSet("playbook", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, playbookSpec, fs, args)
	if err != nil {
		return err
	}
	harness := &o.harness
	if err := noArgs(pos); err != nil {
		return err
	}
	text, err := playbook.Render(*harness)
	if err != nil {
		return usageErr("%v", err)
	}
	_, err = io.WriteString(e.Stdout, text)
	return err
}

var presetsSpec = &cmdSpec{
	name:    "presets",
	summary: "print how to let a harness run comebye without prompts (codex, opencode and gemini take the generic one; goose has its own note)",
	args:    "claude|pi|goose|generic",
	examples: []string{
		`comebye presets claude`,
		`comebye presets pi`,
	},
}

func cmdPresets(e *Env, args []string) error {
	pos, err := parseCmd(e, presetsSpec, presetsSpec.flagSet(), args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErr("want one harness: claude, pi, goose or generic")
	}
	text, err := playbook.Preset(pos[0])
	if err != nil {
		return usageErr("%v", err)
	}
	if _, err := io.WriteString(e.Stdout, text); err != nil {
		return err
	}
	if note := playbook.PresetNote(pos[0]); note != "" {
		fmt.Fprint(e.Stderr, note)
	}
	return nil
}

// ---- whoami ----

var whoamiSpec = &cmdSpec{
	name:    "whoami",
	flags:   func(fs *flag.FlagSet) { new(jsonOpts).bind(fs) },
	summary: "who this agent is to Comebye: id, host, hub",
	examples: []string{
		`comebye whoami`,
		`comebye whoami --json`,
	},
}

func cmdWhoami(e *Env, args []string) error {
	var o jsonOpts
	fs := flag.NewFlagSet("whoami", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, whoamiSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON := &o.asJSON
	if err := noArgs(pos); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	w, err := c.getWhoami()
	if err != nil {
		return err
	}
	if *asJSON {
		return jsonOut(e, map[string]any{
			"agent": w.Agent, "by": w.By, "host": w.Host, "role": w.Role, "hub": w.Hub, "public_url": w.PublicURL, "ledger": w.Ledger, "version": w.Version,
			"pane": c.pane, "url": c.base, "token_file": c.tokenPath,
		})
	}
	who := w.By
	if who == "" {
		who = "an agent"
	}
	fmt.Fprintf(e.Stdout, "You are %s, with the %s role, on host %s.\n", who, w.Role, w.Host)
	if c.pane == "" && !c.chat {
		fmt.Fprintln(e.Stdout, "Neither HERDR_PANE_ID nor COMEBYE_AGENT_ID is set: you are not in a herdr pane or a holder, so your actions are not attributed to an agent.")
	}
	switch w.Hub {
	case "self":
		fmt.Fprintln(e.Stdout, "This Comebye is the hub: it keeps the ledger.")
	case "":
		fmt.Fprintln(e.Stdout, "This Comebye keeps no ledger and has no hub configured (-hub): handoffs and marks will fail.")
	default:
		fmt.Fprintf(e.Stdout, "The ledger is on the hub at %s; this Comebye forwards to it.\n", w.Hub)
	}
	if c.chat {
		fmt.Fprintf(e.Stdout, "Comebye: %s (this chat's own token, $%s)\n", c.base, chatTokenEnv)
	} else {
		fmt.Fprintf(e.Stdout, "Comebye: %s (token %s)\n", c.base, c.tokenPath)
	}
	if w.Version != "" {
		fmt.Fprintf(e.Stdout, "Version: %s\n", w.Version)
	}
	return nil
}

// ---- models ----

// thinkingLevels are pi's --thinking values (the server checks them).
var thinkingLevels = vocab.ThinkingLevels

// modelLabel is "model", "model (thinking high)" or "" for the defaults.
func modelLabel(model, thinking string) string {
	switch {
	case model != "" && thinking != "":
		return model + " (thinking " + thinking + ")"
	case model != "":
		return model
	case thinking != "":
		return "(thinking " + thinking + ")"
	}
	return ""
}

type apiCatalog struct {
	Kind   string `json:"kind"`
	Models []struct {
		ID       string `json:"id"`
		Thinking bool   `json:"thinking"`
		Note     string `json:"note"`
	} `json:"models"`
	Default         string   `json:"default"`
	DefaultThinking string   `json:"default_thinking"`
	Levels          []string `json:"thinking_levels"`
	Source          string   `json:"source"`
	Exact           bool     `json:"exact"`
	Error           string   `json:"error"`
}

// modelsOpts are models's flags (modelsSpec.flags binds them).
type modelsOpts struct {
	asJSON     bool
	host, kind string
	out        outOpts
}

func (o *modelsOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.host, "host", "", "the host (default: this one)")
	fs.StringVar(&o.kind, "kind", "", "only this agent kind (default: every installed kind that takes a model)")
	o.out.bindOut(fs)
}

// modelsList is models's items: one catalog per agent kind (Catalog in
// internal/models).
var modelsList = &listSpec{
	cmd:      "models",
	noun:     "agent kinds",
	defaults: []string{"kind", "default", "default_thinking", "models", "source"},
	fields:   []string{"kind", "default", "default_thinking", "models", "source", "thinking_levels", "exact", "error"},
	extras:   []string{"host"},
	next:     []string{"`comebye handoff --model M` starts a worker on one; `comebye model AGENT M` switches a running agent"},
}

var modelsSpec = &cmdSpec{
	name:         "models",
	flags:        func(fs *flag.FlagSet) { new(modelsOpts).bind(fs) },
	summary:      "the models an agent kind can be started with on a host (for `handoff --model`)",
	enums:        map[string]enum{"kind": oneOf(vocab.ModelKinds...)},
	list:         modelsList,
	placeholders: map[string]string{"host": "HOST", "fields": "a,b|all", "limit": "N"},
	examples: []string{
		`comebye models`,
		`comebye models --host myhost --kind pi`,
		`comebye models --kind claude --json`,
	},
}

func cmdModels(e *Env, args []string) error {
	var o modelsOpts
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, modelsSpec, fs, args)
	if err != nil {
		return err
	}
	host, kind := &o.host, &o.kind
	if err := noArgs(pos); err != nil {
		return err
	}
	o.out.asJSON = o.asJSON
	if err := o.out.check(); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if err := checkHost(c, *host); err != nil {
		return err
	}
	path := "/api/models"
	if *host != "" {
		path = "/api/hosts/" + url.PathEscape(*host) + "/models"
	}
	q := url.Values{}
	if *kind != "" {
		q.Set("kind", *kind)
	}
	data, err := c.raw("GET", path, q, nil)
	if err != nil {
		return err
	}
	var r struct {
		Host     string       `json:"host"`
		Catalogs []apiCatalog `json:"catalogs"`
	}
	var raw struct {
		Catalogs []json.RawMessage `json:"catalogs"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("unexpected answer: %v", err)
	}
	l := listOut[apiCatalog]{items: r.Catalogs, extra: map[string]any{"host": r.Host}, searched: "that take a model are installed on " + dash(r.Host)}
	if *kind != "" {
		l.searched = "of kind " + *kind + " that take a model are installed on " + dash(r.Host)
		l.hints = []string{"`comebye models` lists every installed kind"}
	}
	if json.Unmarshal(data, &raw) == nil && len(raw.Catalogs) == len(r.Catalogs) {
		l.raw = raw.Catalogs
	}
	return emitList(e, &o.out, modelsList, l, func(cats []apiCatalog, total string) error {
		printModels(e, r.Host, cats)
		if len(cats) == 0 || len(cats) < len(r.Catalogs) {
			fmt.Fprintln(e.Stdout, total)
		}
		return nil
	})
}

// printModels prints each agent kind's catalog.
func printModels(e *Env, host string, cats []apiCatalog) {
	for i, ct := range cats {
		if i > 0 {
			fmt.Fprintln(e.Stdout)
		}
		def := "the agent's own default"
		if ct.Default != "" {
			def = ct.Default
		}
		if ct.DefaultThinking != "" {
			def += ", thinking " + ct.DefaultThinking
		}
		fmt.Fprintf(e.Stdout, "%s on %s (source: %s; default: %s)\n", ct.Kind, dash(host), ct.Source, def)
		if ct.Error != "" {
			fmt.Fprintf(e.Stdout, "  warning: %s\n", ct.Error)
		}
		for _, m := range ct.Models {
			line := "  " + m.ID
			if m.ID == ct.Default {
				line += "  (default)"
			}
			if m.Note != "" {
				line += "  " + m.Note
			}
			fmt.Fprintln(e.Stdout, line)
		}
		if len(ct.Models) == 0 {
			fmt.Fprintln(e.Stdout, "  (no list: any model name the agent accepts may be used)")
		} else if !ct.Exact {
			fmt.Fprintln(e.Stdout, "  (not exhaustive: other names the agent accepts may be used)")
		}
		if len(ct.Levels) > 0 {
			fmt.Fprintf(e.Stdout, "  thinking levels: %s\n", strings.Join(ct.Levels, ", "))
		}
	}
}

// cmdModel switches a running agent's model.
// modelOpts are model's flags (modelSpec.flags binds them).
type modelOpts struct {
	asJSON   bool
	thinking string
}

func (o *modelOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.StringVar(&o.thinking, "thinking", "", "pi's thinking level")
}

var modelSpec = &cmdSpec{
	name:    "model",
	flags:   func(fs *flag.FlagSet) { new(modelOpts).bind(fs) },
	summary: "switch a running agent's model (claude, pi; it must be idle); pi also takes --thinking. `comebye models` lists the names",
	args:    "AGENT [MODEL]",
	enums:   map[string]enum{"thinking": oneOf(thinkingLevels...)},
	examples: []string{
		`comebye model feat-x claude-sonnet-5-6`,
		`comebye model myhost/w1Q:p1 --thinking high`,
	},
}

func cmdModel(e *Env, args []string) error {
	var o modelOpts
	fs := flag.NewFlagSet("model", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, modelSpec, fs, args)
	asJSON, thinking := &o.asJSON, &o.thinking
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 || (len(pos) == 1 && *thinking == "") {
		return usageErr("want AGENT and a MODEL (pi: or just --thinking)")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	body := map[string]string{}
	if len(pos) == 2 {
		body["model"] = pos[1]
	}
	if *thinking != "" {
		body["thinking"] = *thinking
	}
	data, err := c.raw("POST", hostPath(t, "model"), nil, body)
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	how := "sent " + switchSent(data)
	var r struct {
		Runs string `json:"runs"`
	}
	if json.Unmarshal(data, &r) == nil && r.Runs != "" { // a streamed agent says what it runs on
		how = "it says it runs on " + r.Runs
	}
	fmt.Fprintf(e.Stdout, "Switched %s to %s (%s).\n", t.label(), modelLabel(body["model"], body["thinking"]), how)
	return nil
}

func switchSent(data []byte) string {
	var r struct {
		Commands []string `json:"commands"`
	}
	json.Unmarshal(data, &r)
	return strings.Join(r.Commands, ", ")
}

// scratchOpts are scratch's flags (scratchSpec.flags binds them).
type scratchOpts struct{ asJSON, dry bool }

func (o *scratchOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.dry, "dry-run", false, "list what would be removed and how big it is, remove and stop nothing")
}

var scratchSpec = &cmdSpec{
	name:    "scratch",
	flags:   func(fs *flag.FlagSet) { new(scratchOpts).bind(fs) },
	summary: "prune this host's temporary directory: scratchpads whose worktree is gone, and old tmp.* / hl.* directories of yours (never a live agent's; --dry-run lists what would go and its size)",
	examples: []string{
		`comebye scratch --dry-run`,
		`comebye scratch`,
		`comebye scratch --json`,
	},
}

func cmdScratch(e *Env, args []string) error {
	var o scratchOpts
	fs := flag.NewFlagSet("scratch", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, scratchSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, dry := &o.asJSON, &o.dry
	if err := noArgs(pos); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/scratch", nil, map[string]any{"dry_run": *dry})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Report struct {
			DryRun  bool  `json:"dry_run"`
			Bytes   int64 `json:"bytes"`
			Removed []struct {
				Path   string `json:"path"`
				Bytes  int64  `json:"bytes"`
				Reason string `json:"reason"`
			} `json:"removed"`
			Kept []struct {
				Path   string `json:"path"`
				Reason string `json:"reason"`
			} `json:"kept"`
			Stopped []struct {
				PID    int    `json:"pid"`
				Name   string `json:"name"`
				CWD    string `json:"cwd"`
				Reason string `json:"reason"`
			} `json:"stopped"`
			Errors []string `json:"errors"`
		} `json:"report"`
		Usage *struct {
			Path    string `json:"path"`
			Tmpfs   bool   `json:"tmpfs"`
			Total   int64  `json:"total"`
			UsedPct int    `json:"used_pct"`
			Limited bool   `json:"limited"`
			DiskPct int    `json:"disk_pct"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	rep := r.Report
	verb, sv := "Removed", "Stopped"
	if rep.DryRun {
		verb, sv = "Would remove (dry run)", "Would stop (dry run)"
	}
	fmt.Fprintf(e.Stdout, "%s: %d, %s\n", verb, len(rep.Removed), scratch.HumanBytes(rep.Bytes))
	for _, it := range rep.Removed {
		fmt.Fprintf(e.Stdout, "  %9s  %s\n            %s\n", scratch.HumanBytes(it.Bytes), it.Path, it.Reason)
	}
	fmt.Fprintf(e.Stdout, "%s: %d process(es)\n", sv, len(rep.Stopped))
	for _, p := range rep.Stopped {
		fmt.Fprintf(e.Stdout, "  pid %d  %s  %s\n", p.PID, p.Name, p.CWD)
	}
	if len(rep.Kept) > 0 {
		fmt.Fprintf(e.Stdout, "Kept: %d\n", len(rep.Kept))
		for _, k := range rep.Kept {
			fmt.Fprintf(e.Stdout, "  %s  (%s)\n", k.Path, k.Reason)
		}
	}
	for _, m := range rep.Errors {
		fmt.Fprintf(e.Stdout, "Error: %s\n", m)
	}
	if u := r.Usage; u != nil {
		kind := ""
		if u.Tmpfs {
			kind = " (RAM)"
		}
		if u.Limited {
			fmt.Fprintf(e.Stdout, "%s holds %d%% of its %s limit; the disk under it is %d%% full\n", u.Path, u.UsedPct, scratch.HumanBytes(u.Total), u.DiskPct)
		} else {
			fmt.Fprintf(e.Stdout, "%s%s is %d%% full\n", u.Path, kind, u.UsedPct)
		}
	}
	return nil
}

// cmdPark closes an idle agent, keeping its worktree and session.
// parkOpts are park's flags (parkSpec.flags binds them).
type parkOpts struct {
	asJSON, dirty bool
	login         string
}

func (o *parkOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.dirty, "dirty", false, "park even though the worktree has uncommitted edits (they stay in place)")
	fs.StringVar(&o.login, "login", "", "the Tailscale login to act as (default $COMEBYE_LOGIN, else the first of $COMEBYE_TS_ALLOW_LOGIN)")
}

var parkSpec = &cmdSpec{
	name:         "park",
	flags:        func(fs *flag.FlagSet) { new(parkOpts).bind(fs) },
	summary:      "close an idle agent but keep its worktree, branch and session, and write a park record on its host (claude, pi, opencode, goose); --dirty confirms parking a worktree with uncommitted edits, which stay in place. Bring it back with `resume`. The user's alone",
	args:         "AGENT",
	placeholders: map[string]string{"login": "LOGIN"},
	examples: []string{
		`comebye park feat-x --login you@example.com`,
		`comebye park myhost/w1Q:p1 --dirty --login you@example.com`,
	},
}

func cmdPark(e *Env, args []string) error {
	var o parkOpts
	fs := flag.NewFlagSet("park", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, parkSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, dirty, login := &o.asJSON, &o.dirty, &o.login
	if len(pos) != 1 {
		return usageErr("want one AGENT")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	// Closing an agent is the user's alone: the call goes out as the user's login.
	if c.user = peerLogin(e, *login); c.user == "" {
		return usageErr("park needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)")
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/hosts/"+url.PathEscape(t.Host)+"/park", nil, map[string]any{"agent": t.Pane, "name": t.Name, "dirty": *dirty})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Record struct {
			ID, Name, Kind, Worktree, Branch string
			Dirty                            bool
		} `json:"record"`
		Scratch    string `json:"scratch"`
		BuildFreed int64  `json:"build_freed"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "Parked %s (%s) as %s. Worktree and branch %s kept at %s.\n", r.Record.Name, r.Record.Kind, r.Record.ID, r.Record.Branch, r.Record.Worktree)
	if r.BuildFreed > 0 {
		fmt.Fprintf(e.Stdout, "Cleared %s of build output.\n", buildout.Human(r.BuildFreed))
	}
	if r.Scratch != "" {
		fmt.Fprintf(e.Stdout, "Scratchpad: %s.\n", r.Scratch)
	}
	fmt.Fprintf(e.Stdout, "Bring it back with: comebye resume %s --host %s\n", r.Record.ID, t.Host)
	return nil
}

type parkedRow struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	Branch      string     `json:"branch"`
	Worktree    string     `json:"worktree"`
	ParkedAt    time.Time  `json:"parked_at"`
	ResumedAt   *time.Time `json:"resumed_at"`
	Dirty       bool       `json:"dirty"`
	ScratchTo   string     `json:"scratch_to"`
	ScratchByte int64      `json:"scratch_bytes"`
}

// parkedHost is the host a --host flag names, else this agent's own.
func parkedHost(c *client, flag string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	w, err := c.getWhoami()
	if err != nil {
		return "", err
	}
	return w.Host, nil
}

func listParked(c *client, host string, all bool) ([]byte, []parkedRow, error) {
	q := url.Values{}
	if all {
		q.Set("all", "1")
	}
	data, err := c.raw("GET", "/api/hosts/"+url.PathEscape(host)+"/parked", q, nil)
	if err != nil {
		return nil, nil, err
	}
	var r struct {
		Parked []parkedRow `json:"parked"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, nil, err
	}
	return data, r.Parked, nil
}

// parkedOpts are parked's flags (parkedSpec.flags binds them).
type parkedOpts struct {
	outOpts
	all  bool
	host string
}

func (o *parkedOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.all, "all", false, "include agents already resumed (kept 30 days as history)")
	fs.StringVar(&o.host, "host", "", "the host (default: this one)")
	o.bindOut(fs)
}

// parkedList is parked's items: park records (park.Record in
// internal/park), newest first.
var parkedList = &listSpec{
	cmd:      "parked",
	noun:     "parked agents",
	defaults: []string{"id", "name", "kind", "branch", "parked_at", "resumed_at"},
	fields: []string{"id", "name", "kind", "branch", "parked_at", "resumed_at", "host", "session_kind", "session", "cwd",
		"worktree", "launch_args", "pane_id", "why", "by", "last_status", "dirty", "dirty_files", "scratch_from",
		"scratch_to", "scratch_bytes", "worktree_bytes", "session_bytes", "build_freed", "resumed_pane", "pinned"},
	extras: []string{"host"},
	newest: true,
	next:   []string{"`comebye resume ID` starts a parked agent again (the user's alone)"},
}

var parkedSpec = &cmdSpec{
	name:         "parked",
	flags:        func(fs *flag.FlagSet) { new(parkedOpts).bind(fs) },
	summary:      "the agents parked on a host (this one by default); --all includes the resumed ones, kept 30 days as history",
	list:         parkedList,
	placeholders: map[string]string{"host": "HOST", "fields": "a,b|all", "limit": "N"},
	examples: []string{
		`comebye parked`,
		`comebye parked --host myhost --all`,
		`comebye parked --json --fields id,name,why`,
	},
}

func cmdParked(e *Env, args []string) error {
	var o parkedOpts
	fs := flag.NewFlagSet("parked", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, parkedSpec, fs, args)
	if err != nil {
		return err
	}
	if err := noArgs(pos); err != nil {
		return err
	}
	if err := o.check(); err != nil {
		return err
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if err := checkHost(c, o.host); err != nil {
		return err
	}
	h, err := parkedHost(c, o.host)
	if err != nil {
		return err
	}
	data, rows, err := listParked(c, h, o.all)
	if err != nil {
		return err
	}
	var r struct {
		Parked []json.RawMessage `json:"parked"`
	}
	l := listOut[parkedRow]{items: rows, extra: map[string]any{"host": h}, searched: "on " + h}
	if o.all {
		l.searched += ", resumed ones included (--all)"
	} else {
		l.searched += " now"
		l.hints = []string{"`comebye parked --all` includes the agents resumed in the last 30 days"}
	}
	if json.Unmarshal(data, &r) == nil && len(r.Parked) == len(rows) {
		l.raw = r.Parked
	}
	return emitList(e, &o.outOpts, parkedList, l, func(rows []parkedRow, total string) error {
		for _, r := range rows {
			state := "parked " + r.ParkedAt.Local().Format("2006-01-02 15:04")
			if r.ResumedAt != nil {
				state = "resumed " + r.ResumedAt.Local().Format("2006-01-02 15:04")
			}
			extra := ""
			if r.Dirty {
				extra = "  (had uncommitted edits)"
			}
			fmt.Fprintf(e.Stdout, "%s  %-24s %-8s %s  %s%s\n", r.ID, o.cell(r.Name), r.Kind, state, o.cell(r.Branch), extra)
		}
		fmt.Fprintln(e.Stdout, total)
		return nil
	})
}

// resumeOpts are resume's flags (resumeSpec.flags binds them).
type resumeOpts struct {
	asJSON, noNote bool
	host, login    string
}

func (o *resumeOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.noNote, "no-note", false, "do not send the catch-up note")
	fs.StringVar(&o.host, "host", "", "the host (default: this one)")
	fs.StringVar(&o.login, "login", "", "the Tailscale login to act as (default $COMEBYE_LOGIN, else the first of $COMEBYE_TS_ALLOW_LOGIN)")
}

var resumeSpec = &cmdSpec{
	name:         "resume",
	flags:        func(fs *flag.FlagSet) { new(resumeOpts).bind(fs) },
	summary:      "start a parked agent again in the same worktree on its own session (claude --resume, pi --session, opencode -s, goose session -r --session-id), its scratchpad moved back, and a catch-up note. The user's alone",
	args:         "ID|NAME",
	placeholders: map[string]string{"host": "HOST", "login": "LOGIN"},
	examples: []string{
		`comebye resume pk_0123456789 --login you@example.com`,
		`comebye resume feat-x --host myhost --no-note --login you@example.com`,
	},
}

func cmdResume(e *Env, args []string) error {
	var o resumeOpts
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, resumeSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, noNote, host, login := &o.asJSON, &o.noNote, &o.host, &o.login
	if len(pos) != 1 {
		return usageErr("want a park ID (pk_…) or the agent's NAME")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if err := checkHost(c, *host); err != nil {
		return err
	}
	if c.user = peerLogin(e, *login); c.user == "" {
		return usageErr("resume needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)")
	}
	h, err := parkedHost(c, *host)
	if err != nil {
		return err
	}
	id := pos[0]
	if !strings.HasPrefix(id, "pk_") {
		_, rows, err := listParked(c, h, false)
		if err != nil {
			return err
		}
		var hit []parkedRow
		for _, r := range rows {
			if r.Name == id {
				hit = append(hit, r)
			}
		}
		switch len(hit) {
		case 0:
			return fmt.Errorf("nothing parked on %s is called %q; `comebye parked` lists them", h, id)
		case 1:
			id = hit[0].ID
		default:
			return fmt.Errorf("%d parked agents are called %q: use a park ID (see `comebye parked`)", len(hit), id)
		}
	}
	data, err := c.raw("POST", "/api/hosts/"+url.PathEscape(h)+"/resume", nil, map[string]any{"id": id, "no_note": *noNote})
	if err != nil {
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Agent   struct{ ID, Name string } `json:"agent"`
		Note    string                    `json:"note"`
		Scratch string                    `json:"scratch"`
		Warning string                    `json:"warning"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	fmt.Fprintf(e.Stdout, "Resumed %s as %s.\n", r.Agent.Name, r.Agent.ID)
	if r.Scratch != "" {
		fmt.Fprintf(e.Stdout, "Scratchpad: %s.\n", r.Scratch)
	}
	if r.Note != "" {
		fmt.Fprintf(e.Stdout, "Told it: %s\n", r.Note)
	}
	if r.Warning != "" {
		fmt.Fprintf(e.Stdout, "Note: %s\n", r.Warning)
	}
	return nil
}

// parkedTarget finds a parked agent by name or park id across the hosts, as the
// target a queued prompt is addressed to (its pane when it was parked).
func parkedTarget(c *client, arg string) (target, bool) {
	data, err := c.raw("GET", "/api/parked/all", nil, nil)
	if err != nil {
		return target{}, false
	}
	var r struct {
		Hosts []struct {
			Host   string `json:"host"`
			Parked []struct {
				ID, Name string
				PaneID   string `json:"pane_id"`
			} `json:"parked"`
		} `json:"hosts"`
	}
	if json.Unmarshal(data, &r) != nil {
		return target{}, false
	}
	var hit []target
	for _, h := range r.Hosts {
		for _, p := range h.Parked {
			if p.PaneID != "" && (p.ID == arg || p.Name == arg) {
				hit = append(hit, target{ID: h.Host + "/" + p.PaneID, Host: h.Host, Pane: p.PaneID, Name: p.Name})
			}
		}
	}
	if len(hit) != 1 {
		return target{}, false
	}
	return hit[0], true
}

// restartRefusals say, in a plain sentence, why the host would not restart an
// agent; the code is the one POST /api/restart answers with.
var restartRefusals = map[string]string{
	"agent_working":        "it is working or blocked on a question; try again when it is idle",
	"background_task":      "it has a background task running (a shell command, say), which a restart would stop; wait for it or stop it first",
	"exit_dialog_stuck":    "it has a background task and claude's exit dialog is open and would not close; press Esc in its pane",
	"dialog_open":          "a dialog is open in its pane; answer it first",
	"input_busy":           "something is typed at its prompt; clear it first",
	"schedule_pending":     "its session has a loop or wakeup scheduled, which a restart ends; add --force-schedule to restart anyway",
	"no_restart_waiting":   "no restart of it waits",
	"schedule_uncertain":   "its session could not be read for a loop or wakeup; add --force-schedule to restart anyway",
	"no_session":           "it has no known session to come back on",
	"kind_not_restartable": "only claude, pi, opencode and goose agents can be restarted",
	"not_restartable":      "its launch cannot be repeated",
	"args_unknown":         "its command line could not be read, so its flags cannot be kept",
	"agent_changed":        "another agent runs in that pane now",
	"no_such_agent":        "no agent runs in that pane",
	"restart_running":      "a restart of that pane is already under way",
	"exit_not_confirmed":   "it did not leave in time; it is still running (nothing was killed)",
	"exit_failed":          "the exit could not be sent to it",
	"start_failed":         "the old process ended but the new one did not start; send the same restart again to carry on",
	"herdr_error":          "herdr could not be reached to check the pane",
}

// cmdRestart ends an idle agent and starts it again in the same pane.
// restartOpts are restart's flags (restartSpec.flags binds them).
type restartOpts struct {
	asJSON, force, all, dry bool
	now, cancel             bool
	login, kind, host       string
}

func (o *restartOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.asJSON, "json", false, "machine-readable output")
	fs.BoolVar(&o.force, "force-schedule", false, "restart even though the session has a loop or wakeup scheduled (a restart ends it)")
	fs.BoolVar(&o.now, "force", false, "restart a streamed agent now, in the middle of what it does (that is lost); the default waits for it to end")
	fs.BoolVar(&o.cancel, "cancel", false, "call off a streamed agent's waiting restart")
	fs.StringVar(&o.login, "login", "", "the Tailscale login to act as (default $COMEBYE_LOGIN, else the first of $COMEBYE_TS_ALLOW_LOGIN)")
	fs.BoolVar(&o.all, "all", false, "restart every eligible agent of --kind on --host, one at a time")
	fs.StringVar(&o.kind, "kind", "", "with --all: the agent kind")
	fs.StringVar(&o.host, "host", "", "with --all: the host whose agents are restarted")
	fs.BoolVar(&o.dry, "dry-run", false, "with --all: list what would be restarted or refused and change nothing")
}

var restartSpec = &cmdSpec{
	name:         "restart",
	flags:        func(fs *flag.FlagSet) { new(restartOpts).bind(fs) },
	summary:      "restart an idle agent in its own pane on the same session, keeping its flags where they can be read (claude, pi, opencode, goose); use it after a key or config change a running agent does not pick up; a claude agent comes back in herdr or streamed, as its host's claude_stream setting says; a busy streamed agent restarts when what it does ends (--force: now, --cancel: not at all); --all restarts every eligible agent of one kind on one host in turn (coordinators are skipped, a refusal does not stop the rest, --dry-run only lists). The user's alone",
	args:         "AGENT | --all --kind KIND --host HOST",
	enums:        map[string]enum{"kind": oneOf(park.Kinds...)},
	placeholders: map[string]string{"host": "HOST", "login": "LOGIN"},
	examples: []string{
		`comebye restart feat-x --login you@example.com`,
		`comebye restart --all --kind claude --host myhost --dry-run --login you@example.com`,
	},
}

func cmdRestart(e *Env, args []string) error {
	var o restartOpts
	fs := flag.NewFlagSet("restart", flag.ContinueOnError)
	o.bind(fs)
	pos, err := parseCmd(e, restartSpec, fs, args)
	if err != nil {
		return err
	}
	asJSON, force, login, all, kind, host, dry := &o.asJSON, &o.force, &o.login, &o.all, &o.kind, &o.host, &o.dry
	if *all {
		if len(pos) != 0 || *kind == "" || *host == "" || *force || o.now || o.cancel {
			return usageErr("restart --all wants --kind K and --host H, no AGENT and no --force-schedule, --force or --cancel")
		}
		return restartAll(e, *kind, *host, *dry, *asJSON, *login)
	}
	if *kind != "" || *host != "" || *dry {
		return usageErr("--kind, --host and --dry-run go with --all")
	}
	if o.now && o.cancel {
		return usageErr("--force or --cancel, not both")
	}
	if len(pos) != 1 {
		return usageErr("want one AGENT")
	}
	c, err := newClient(e)
	if err != nil {
		return err
	}
	// Restarting an agent is the user's alone: the call goes out as the user's login.
	if c.user = peerLogin(e, *login); c.user == "" {
		return usageErr("restart needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)")
	}
	t, err := c.resolve(pos[0])
	if err != nil {
		return err
	}
	body := map[string]any{"agent": t.Pane, "name": t.Name, "force_schedule": *force}
	if o.now {
		body["force"] = true
	}
	if o.cancel {
		body["cancel"] = true
	}
	data, err := c.raw("POST", "/api/hosts/"+url.PathEscape(t.Host)+"/restart", nil, body)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			if why, ok := restartRefusals[ae.code]; ok {
				return fmt.Errorf("not restarted: %s: %s", pos[0], why)
			}
			if ae.status == http.StatusGatewayTimeout {
				return fmt.Errorf("%s did not leave in time; it was left running (%s)", pos[0], ae.message)
			}
		}
		return err
	}
	if *asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Agent struct {
			ID     string `json:"id"`
			PaneID string `json:"pane_id"`
			Name   string `json:"name"`
		} `json:"agent"`
		Session  string   `json:"session"`
		OldPID   int      `json:"old_pid"`
		NewPID   int      `json:"new_pid"`
		Args     []string `json:"args"`
		ArgsFrom string   `json:"args_from"`
		Warn     string   `json:"warning"`
		Note     string   `json:"note"`
		Moved    string   `json:"moved"`
		Waiting  *struct {
			For   string   `json:"for"`
			Loses []string `json:"loses"`
		} `json:"waiting"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	who := r.Agent.Name
	if who == "" {
		who = r.Agent.PaneID
	}
	switch {
	case o.cancel:
		fmt.Fprintf(e.Stdout, "Called off: %s is not restarted.\n", who)
		return nil
	case r.Waiting != nil:
		fmt.Fprintf(e.Stdout, "%s restarts after %s.\nCall it off with --cancel, or restart it now with --force", who, r.Waiting.For)
		if l := r.Waiting.Loses; len(l) == 1 && l[0] == r.Waiting.For {
			fmt.Fprint(e.Stdout, ", which cuts that off")
		} else if len(l) > 0 {
			fmt.Fprintf(e.Stdout, ", which loses %s", strings.Join(l, "; "))
		}
		fmt.Fprintln(e.Stdout, ".")
		return nil
	}
	where := "in pane " + r.Agent.ID
	switch r.Moved {
	case "stream":
		where = "over comebye's stream, as " + r.Agent.ID + ","
	case "herdr":
		where = "in herdr, in pane " + r.Agent.ID + ","
	}
	fmt.Fprintf(e.Stdout, "Restarted %s %s on session %s", who, where, r.Session)
	if r.OldPID != 0 || r.NewPID != 0 {
		fmt.Fprintf(e.Stdout, " (pid %d -> %d)", r.OldPID, r.NewPID)
	}
	fmt.Fprintln(e.Stdout, ".")
	if r.ArgsFrom == "session" {
		fmt.Fprintln(e.Stdout, "Its launch flags could not be recovered: it came back on the same session alone, so flags such as a model or system prompt may need setting again.")
	}
	if r.Note != "" && o.now {
		fmt.Fprintf(e.Stdout, "Note: %s\n", r.Note)
	}
	if r.Warn != "" {
		fmt.Fprintf(e.Stdout, "Warning: %s\n", r.Warn)
	}
	return nil
}

// restartAll is `restart --kind K --host H --all`: the hub restarts the host's
// eligible agents of that kind one at a time and answers one row each.
func restartAll(e *Env, kind, host string, dry, asJSON bool, login string) error {
	c, err := newClient(e)
	if err != nil {
		return err
	}
	if err := checkHost(c, host); err != nil {
		return err
	}
	if c.user = peerLogin(e, login); c.user == "" {
		return usageErr("restart needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)")
	}
	// One agent can take 20 s or more to leave: allow for a whole fleet.
	if c.http != nil && c.http.Timeout != 0 && c.http.Timeout < 30*time.Minute {
		hc := *c.http
		hc.Timeout = 30 * time.Minute
		c.http = &hc
	}
	data, err := c.raw("POST", "/api/hosts/"+url.PathEscape(host)+"/restart/bulk", nil, map[string]any{"kind": kind, "dry_run": dry})
	if err != nil {
		return err
	}
	if asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Results []struct {
			Agent          string `json:"agent"`
			Name           string `json:"name"`
			Outcome        string `json:"outcome"`
			Code           string `json:"code"`
			Message        string `json:"message"`
			OldPID         int    `json:"old_pid"`
			NewPID         int    `json:"new_pid"`
			FlagsRecovered *bool  `json:"flags_recovered"`
			Warning        string `json:"warning"`
		} `json:"results"`
		Restarted    int `json:"restarted"`
		WouldRestart int `json:"would_restart"`
		Waiting      int `json:"waiting"`
		Refused      int `json:"refused"`
		Failed       int `json:"failed"`
		Skipped      int `json:"skipped"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	for _, a := range r.Results {
		who := a.Agent
		if a.Name != "" {
			who += " (" + a.Name + ")"
		}
		switch a.Outcome {
		case "restarted":
			fmt.Fprintf(e.Stdout, "restarted  %s: pid %d -> %d", who, a.OldPID, a.NewPID)
			if a.FlagsRecovered != nil && !*a.FlagsRecovered {
				fmt.Fprint(e.Stdout, ", flags not recovered (session only)")
			}
			if a.Warning != "" {
				fmt.Fprintf(e.Stdout, " [%s]", a.Warning)
			}
			fmt.Fprintln(e.Stdout)
		case "would_restart":
			fmt.Fprintf(e.Stdout, "would restart  %s: pid %d", who, a.OldPID)
			if a.FlagsRecovered != nil && !*a.FlagsRecovered {
				fmt.Fprint(e.Stdout, ", flags could not be recovered (session only)")
			}
			fmt.Fprintln(e.Stdout)
		default:
			why := a.Message
			if p, ok := restartRefusals[a.Code]; ok && a.Outcome == "refused" {
				why = strings.ReplaceAll(p, "; add --force-schedule to restart anyway", "")
			}
			word := map[string]string{"refused": "refused", "failed": "FAILED", "skipped": "skipped"}[a.Outcome]
			if word == "" {
				word = a.Outcome
			}
			fmt.Fprintf(e.Stdout, "%s  %s: %s\n", word, who, why)
		}
	}
	verb := "restarted"
	n := r.Restarted
	if dry {
		verb, n = "would restart", r.WouldRestart
	}
	if r.Waiting > 0 {
		fmt.Fprintf(e.Stdout, "%d waiting for what they do to end\n", r.Waiting)
	}
	fmt.Fprintf(e.Stdout, "%d %s, %d refused, %d failed, %d skipped (%d %s agents on %s)\n", n, verb, r.Refused, r.Failed, r.Skipped, len(r.Results), kind, host)
	if r.Failed > 0 {
		return fmt.Errorf("%d agents failed to restart", r.Failed)
	}
	return nil
}

// cmdBuildSweep is `sweep --build-output`: the worktrees on a host with no
// live agent whose build output exceeds 1 GB (a dry run unless clear).
func cmdBuildSweep(e *Env, c *client, host, login string, clear, asJSON bool) error {
	// The sweep is the user's alone: the call goes out as the user's login.
	if c.user = peerLogin(e, login); c.user == "" {
		return usageErr("--build-output needs the user's login: pass --login you@example.com (or set COMEBYE_LOGIN)")
	}
	h, err := parkedHost(c, host)
	if err != nil {
		return err
	}
	data, err := c.raw("POST", "/api/hosts/"+url.PathEscape(h)+"/build-sweep", nil, map[string]any{"clear": clear})
	if err != nil {
		return err
	}
	if asJSON {
		return rawJSON(e, data)
	}
	var r struct {
		Rows []struct {
			Worktree string `json:"worktree"`
			Parked   string `json:"parked"`
			Bytes    int64  `json:"bytes"`
			Cleared  bool   `json:"cleared"`
			Error    string `json:"error"`
			Dirs     []struct {
				Rel   string `json:"rel"`
				Bytes int64  `json:"bytes"`
			} `json:"dirs"`
		} `json:"rows"`
		Total   int64 `json:"total_bytes"`
		Freed   int64 `json:"freed_bytes"`
		Skipped int   `json:"skipped_live"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return err
	}
	if len(r.Rows) == 0 {
		fmt.Fprintf(e.Stdout, "No worktree on %s without a live agent holds more than 1 GB of build output (%d with a live agent left alone).\n", h, r.Skipped)
		return nil
	}
	for _, row := range r.Rows {
		note := ""
		switch {
		case row.Error != "":
			note = "  (failed: " + row.Error + ")"
		case row.Cleared:
			note = "  (cleared)"
		case row.Parked != "":
			note = "  (parked: " + row.Parked + ")"
		}
		fmt.Fprintf(e.Stdout, "%9s  %s%s\n", buildout.Human(row.Bytes), row.Worktree, note)
		for _, d := range row.Dirs {
			fmt.Fprintf(e.Stdout, "%9s    %s\n", buildout.Human(d.Bytes), d.Rel)
		}
	}
	if clear {
		fmt.Fprintf(e.Stdout, "Cleared %s of build output on %s.\n", buildout.Human(r.Freed), h)
	} else {
		fmt.Fprintf(e.Stdout, "%s of build output on %s. Dry run: add --clear-build-output to delete it.\n", buildout.Human(r.Total), h)
	}
	return nil
}

// replacedNote says which handoff replaced a failed one, and how to read it.
func replacedNote(e apiEntry) string {
	if e.Replaced == nil {
		return ""
	}
	return fmt.Sprintf("; replaced by %s: `comebye read %s --report`", e.Replaced.By, e.Replaced.By)
}
