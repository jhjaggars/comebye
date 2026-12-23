package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jhjaggars/comebye/internal/vocab"
)

// ---- todo ----

// listFlag is a repeatable string flag.
type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

type apiTodo struct {
	ID        string    `json:"id"`
	Question  string    `json:"question"`
	Context   string    `json:"context"`
	Kind      string    `json:"kind"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	CreatedBy string    `json:"created_by"`
	Links     []struct {
		Label   string `json:"label"`
		URL     string `json:"url"`
		Handoff string `json:"handoff"`
	} `json:"links"`
	Waiting *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Gone bool   `json:"gone"`
	} `json:"waiting"`
	// ProposedBy is the agent whose words the item carries (proposer.go).
	ProposedBy *struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Handoff string `json:"handoff"`
		Gone    bool   `json:"gone"`
	} `json:"proposed_by"`
	Answer *struct {
		Text string    `json:"text"`
		By   string    `json:"by"`
		Via  string    `json:"via"`
		At   time.Time `json:"at"`
	} `json:"answer"`
	ClosedBy   string `json:"closed_by"`
	DropReason string `json:"drop_reason"`
	Relay      *struct {
		State  string    `json:"state"`
		To     string    `json:"to"`
		Notice string    `json:"notice"`
		Why    string    `json:"why"`
		At     time.Time `json:"at"`
	} `json:"relay"`
	Notice *struct {
		State string `json:"state"`
	} `json:"notice"`
	Set *struct {
		Decisions []struct {
			ID    string `json:"id"`
			Early bool   `json:"release_early"`
		} `json:"decisions"`
		Draft struct {
			Choices map[string]struct {
				Option    int  `json:"option"`
				Confirmed bool `json:"confirmed"`
				Carried   bool `json:"carried"`
				Agent     bool `json:"agent"`
			} `json:"choices"`
			NoteAgent bool `json:"note_agent"`
		} `json:"draft"`
		Released     []string `json:"released"`
		SubmittedAt  *string  `json:"submitted_at"`
		Replaces     string   `json:"replaces"`
		SupersededBy string   `json:"superseded_by"`
		Plan         string   `json:"plan"`
	} `json:"set"`
	Release *struct {
		Version    string `json:"version"`
		Commit     string `json:"commit"`
		State      string `json:"state"`
		ApprovedBy string `json:"approved_by"`
		RunURL     string `json:"run_url"`
		Error      string `json:"error"`
	} `json:"release"`
}

// relayLine says where the hub's own relay of the answer stands, "" when
// it made none: a closed item it relayed says so, so "done, closed by hub"
// is not mistaken for an answer that was dropped.
func (t apiTodo) relayLine() string {
	r := t.Relay
	if r == nil {
		return ""
	}
	to := r.To
	if to == "" {
		to = t.waiter()
	}
	at := r.At.UTC().Format("15:04 UTC on 2006-01-02")
	switch r.State {
	case "delivered":
		if r.Notice != "" {
			return fmt.Sprintf("Relayed by the hub to %s at %s; it reached the agent's transcript (notice %s).", to, at, r.Notice)
		}
		return fmt.Sprintf("Relayed by the hub to %s at %s; the prompt queue typed it once the agent could take it.", to, at)
	case "queued":
		return fmt.Sprintf("Queued by the hub for %s at %s; it is typed when the agent can take it.", t.waiter(), at)
	case "gaveup":
		return fmt.Sprintf("The hub could not relay it (%s) at %s: relay it by hand.", r.Why, at)
	}
	return ""
}

func (t apiTodo) waiter() string {
	if t.Waiting == nil {
		return "-"
	}
	w := t.Waiting.ID
	if t.Waiting.Name != "" {
		w = t.Waiting.Name + " (" + t.Waiting.ID + ")"
	}
	if t.Waiting.Gone {
		w += " - GONE: the agent that asked is gone (its host was replaced or removed), so do not relay the answer to whatever has that id now"
	}
	return w
}

// from is the "From:" line of todo show: the agent that proposed the item,
// "name (id, handoff H)", and a pointer to its transcript once it has gone.
// "" when the item names none (a person's, or the hub's own).
func (t apiTodo) from() string {
	p := t.ProposedBy
	if p == nil || p.ID == "" {
		return ""
	}
	in := p.ID
	if p.Handoff != "" {
		in += ", handoff " + p.Handoff
	}
	f := in
	if p.Name != "" {
		f = p.Name + " (" + in + ")"
	}
	if p.Gone {
		f += " - no longer running; its transcript is in the app's Search"
	}
	return f
}

var linkLabelRE = regexp.MustCompile(`^([^=]{1,40})=(https?://.*)$`)

// parseAskOptions turns --option "label|detail|mark..." and --recommend
// N[,M] into the request fields, checking what the hub checks so the
// mistake is reported before anything is sent. The marks, after the
// detail: starts-work (choosing it starts work: the answer waits for the
// coordinator), no-work (it does not: the hub relays it), and
// lands=P3[,P4|all] (choosing it lets the plan's shepherd land those
// slices), adds=P7[,P8] and drops=P5 (choosing it puts those slices on
// the plan's approved list or takes them off). A trailing part that is not a mark stays in the detail.
func parseAskOptions(options, recommends []string) ([]map[string]any, []int, error) {
	if len(options) == 0 {
		return nil, nil, usageErr("--recommend goes with --option")
	}
	if len(options) < 2 || len(options) > 9 {
		return nil, nil, usageErr("a choice has 2 to 9 --option flags, got %d", len(options))
	}
	var opts []map[string]any
	for i, o := range options {
		parts := strings.Split(o, "|")
		m := map[string]any{}
		for len(parts) > 1 {
			mark := strings.TrimSpace(parts[len(parts)-1])
			switch {
			case mark == "starts-work" || mark == "no-work":
				if _, dup := m["starts_work"]; dup {
					return nil, nil, usageErr("--option %d: say starts-work or no-work once", i+1)
				}
				m["starts_work"] = mark == "starts-work"
			case strings.HasPrefix(mark, "lands="):
				var lands []string
				for _, sl := range strings.Split(strings.TrimPrefix(mark, "lands="), ",") {
					if sl = strings.TrimSpace(sl); sl != "" {
						lands = append(lands, sl)
					}
				}
				if len(lands) == 0 {
					return nil, nil, usageErr("--option %d: lands= names the slices it lets the shepherd land, such as lands=P3 or lands=all", i+1)
				}
				m["lands"] = lands
			case strings.HasPrefix(mark, "adds=") || strings.HasPrefix(mark, "drops="):
				key, ids, _ := strings.Cut(mark, "=")
				var list []string
				for _, sl := range strings.Split(ids, ",") {
					if sl = strings.TrimSpace(sl); sl != "" {
						list = append(list, sl)
					}
				}
				if len(list) == 0 {
					return nil, nil, usageErr("--option %d: %s= names slices of the plan's table, such as %s=P7", i+1, key, key)
				}
				m[key] = list
			default:
				goto label
			}
			parts = parts[:len(parts)-1]
		}
	label:
		label, detail := strings.TrimSpace(parts[0]), strings.TrimSpace(strings.Join(parts[1:], "|"))
		if label == "" {
			return nil, nil, usageErr("--option %d has no label (want \"label|detail\")", i+1)
		}
		m["label"] = label
		if detail != "" {
			m["detail"] = detail
		}
		opts = append(opts, m)
	}
	var recs []int
	for _, r := range recommends {
		for _, f := range strings.Split(r, ",") {
			f = strings.TrimSpace(f)
			n, err := strconv.Atoi(f)
			if err != nil || n < 1 || n > len(options) {
				return nil, nil, usageErr("--recommend %q: want option numbers from 1 to %d", f, len(options))
			}
			recs = append(recs, n)
		}
	}
	return opts, recs, nil
}

// todoLink is the address that opens one To do item in the app: the hub's
// full URL when known (what a peer forwards to, else its public URL), else
// the bare path, flagged as not full. Built here, like pageLink, because only
// the CLI knows its route to the hub.
func todoLink(c *client, id string) (link string, full bool) {
	path := "/#/todo/" + id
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

// todoAddJSON prints the hub's answer to an add with the item's link added
// as "url" (and "full": false when it is only a path).
func todoAddJSON(e *Env, c *client, data []byte) error {
	var v map[string]any
	if json.Unmarshal(data, &v) != nil {
		return rawJSON(e, data)
	}
	if t, ok := v["todo"].(map[string]any); ok {
		if id, _ := t["id"].(string); id != "" {
			link, full := todoLink(c, id)
			v["url"] = link
			v["full"] = full
		}
		// A set that names a plan: the plan's focus too, where the user reads its Page beside the set (#151).
		if st, ok := t["set"].(map[string]any); ok {
			if pid, _ := st["plan"].(string); pid != "" {
				v["plan_url"], _ = planLink(c, pid)
			}
		}
	}
	return jsonOut(e, v)
}

// printOpen prints the "Open: URL" line an agent puts in its message.
func printOpen(e *Env, c *client, id string) {
	link, _ := todoLink(c, id)
	fmt.Fprintf(e.Stdout, "Open: %s\n", link)
}

// printPlanOpen prints "Plan: URL" for an item whose set names a plan: the plan's focus, with its Page and the set (#151).
func printPlanOpen(e *Env, c *client, t apiTodo) {
	if t.Set == nil || t.Set.Plan == "" {
		return
	}
	link, _ := planLink(c, t.Set.Plan)
	fmt.Fprintf(e.Stdout, "Plan: %s\n", link)
}

// todoOpts are todo's flags (todoSpec.flags binds them).
type todoOpts struct {
	json, noWait, all, skipOffline                         bool
	kind, version, commit, ctxFile, waiting, pageRef, note string
	noteKind, state, reason, from, login, replaces         string
	links, handoffs, options, recommends                   listFlag
	// out: list's --fields, --limit and --full (asJSON is json).
	out outOpts
}

func (o *todoOpts) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.json, "json", false, "machine-readable output")
	fs.StringVar(&o.kind, "kind", "", "add: decision (default), action (the user has to do something), followup, review (the user gives a verdict on --page), or release (coordinators: ask the user to approve a release in the app; needs --version and --commit)")
	fs.StringVar(&o.version, "version", "", "add --kind release: the tag to create, vMAJOR.MINOR.PATCH")
	fs.StringVar(&o.commit, "commit", "", "add --kind release: the commit to tag (resolved here with git rev-parse, so run it in the checkout)")
	fs.StringVar(&o.ctxFile, "context", "", "add, set add: the context as plain Markdown (not JSON): a file, or - for stdin")
	fs.StringVar(&o.waiting, "waiting", "", "add, set create: the agent waiting on this item (default: you, unless you are a coordinator)")
	fs.BoolVar(&o.noWait, "no-wait", false, "add, set create: nobody is waiting on this item")
	fs.Var(&o.options, "option", `add: one choice of the question, as "label", "label|detail" or "label|detail|marks" (repeatable; 2 to 9). Marks: starts-work (the answer waits for the coordinator), no-work (the hub relays it to you), lands=P3[,P4|all] (choosing it lets the plan's shepherd land those slices), adds=P7[,P8] and drops=P5 (choosing it puts those slices of the plan's table on its approved list or takes them off)`)
	fs.Var(&o.recommends, "recommend", "add: the option number(s) you recommend, e.g. 2 or 1,3 (needs --option)")
	fs.Var(&o.links, "link", "add, set create: a PR, artifact or report URL, as URL or LABEL=URL (repeatable)")
	fs.Var(&o.handoffs, "handoff", "add: a ledger handoff id this is about (repeatable)")
	fs.StringVar(&o.pageRef, "page", "", "add, set create: the Page this is about, pg_ID or pg_ID@vN (default: the newest version)")
	fs.StringVar(&o.note, "note", "", "verdict: the user's note")
	fs.StringVar(&o.noteKind, "note-kind", "", "verdict changes: fix (default), idea or looks_off")
	fs.BoolVar(&o.all, "all", false, "list: every item, closed ones too")
	fs.StringVar(&o.state, "state", "", "list: only open, answered, done, dropped or superseded items")
	fs.StringVar(&o.reason, "reason", "", "drop: why")
	fs.BoolVar(&o.skipOffline, "skip-offline", false, "done, on a release item: close it although offline hosts still run an older version (named on the item; a rollout that skipped them upgrades them when they are back)")
	fs.StringVar(&o.from, "from", "", "set create: the set as JSON: a file, or - for stdin")
	fs.StringVar(&o.replaces, "replaces", "", "set create: the open set this one revises: it closes as superseded, and the answers so far to decisions whose id and option labels are unchanged carry over, as do its waiting agent, Page and plan unless given again")
	fs.StringVar(&o.login, "login", "", "list, show: "+readLoginUsage)
	o.out.bindOut(fs)
}

// todoList is todo list's items: the hub's to-do items (Todo in
// internal/server/todo.go).
var todoList = &listSpec{
	cmd:      "todo list",
	noun:     "items",
	defaults: []string{"id", "state", "kind", "question", "waiting", "created_at"},
	fields: []string{"id", "state", "kind", "question", "waiting", "created_at", "context", "options", "recommend", "links",
		"updated_at", "created_by", "created_by_id", "proposed_by", "answer", "closed_by", "closed_at", "drop_reason", "notice", "release",
		"approval", "set", "source", "dialog", "auto_key", "suggested", "page", "review", "review_of", "relay", "version", "items"},
	extras:    []string{"open", "answered"},
	allExtras: []string{"auto"},
	next:      []string{"`comebye todo show ID` prints an item's context, links and answer"},
}

// todoSetSchema is the JSON `todo set create --from` reads: TodoSet and its
// parts in internal/server/todoset.go, which checks it.
const todoSetSchema = `Input (--from FILE|-): one JSON object. Options and recommend are 1-based.
{
  "question": "the set's one question (required)",
  "context": "markdown: why, and what the plan is",
  "decided": ["what is already settled"],                        // up to 10
  "risks": [{"id": "R1", "text": "...", "decisions": ["D1"]}],    // up to 10
  "decisions": [                                                 // 1 to 20 (required)
    {"id": "D1", "title": "Size (required)", "question": "...",
     "surface": "the part of the system it changes",
     "one_way": false,       // a one-way door: never accepted in bulk
     "release_early": false, // tell the coordinator once confirmed, ahead of Submit
     "after": ["D0"],        // shown after these are answered
     "options": [{"label": "4 vCPU (required)", "detail": "...", "short": "a few words"}], // 2 to 9, or none: answered in words
     "recommend": 1}
  ],
  "facts": [{"id": "F1", "text": "...", "test": "how to find out", "affects": ["D1"]}], // up to 10
  "rules": [{"id": "X1", "level": "block|warn", "when": {"D1": 2, "D2": 1},            // up to 20
             "say": "why these do not go together", "fix": {"decision": "D2", "option": 2}}],
  "plan": "a plan id: its handoffs start when the set is submitted"
}
Ids: a letter, then letters, digits, _ or - (up to 16), unique in the set. A rule's
"when" names at least two decisions and fires on option numbers only, never on the
"Other…" text the user may type. The answer comes back like any answer; the
structured result is on the item (comebye todo show ID --json: set.result).`

var todoSpec = &cmdSpec{
	name:    "todo",
	summary: "the to-do list: questions and follow-ups the user has to deal with, with context; any agent adds, the user answers in the app, the coordinator relays answers (answer, done and drop are the coordinator's). add prints an `Open: URL` line (and url in --json); link ID prints one item's full URL: give the user that link, not the id",
	flags:   func(fs *flag.FlagSet) { new(todoOpts).bind(fs) },
	common:  []string{"json"},
	enums: map[string]enum{
		"kind":      oneOf(vocab.TodoAddKinds...),
		"state":     oneOf(vocab.TodoStates...),
		"note-kind": oneOf(vocab.ReviewNoteKinds...),
	},
	placeholders: map[string]string{"fields": "a,b|all", "limit": "N", "context": "FILE|-", "from": "FILE|-", "page": "pg_ID[@vN]", "version": "vX.Y.Z", "commit": "REV", "option": `"LABEL[|DETAIL][|starts-work|no-work][|lands=ID,...][|adds=ID,...][|drops=ID,...]"`, "recommend": "N[,N]", "link": "[LABEL=]URL", "handoff": "ID", "waiting": "AGENT", "login": "LOGIN", "replaces": "ID"},
	examples: []string{
		`comebye todo add "Which slice first?" --option "Start with the small one|P2|no-work" --option "Do both now|starts-work" --recommend 1`,
		`comebye todo list --state answered`,
		`comebye todo set create --from set.json`,
	},
	verbs: []verbSpec{
		{name: "add", args: "QUESTION", summary: "put a question, a decision, something only the user can do, or a follow-up on the list; prints an `Open: URL` line",
			flags: []string{"kind", "version", "commit", "option", "recommend", "context", "link", "handoff", "page", "waiting", "no-wait"},
			examples: []string{
				`comebye todo add "Merge #142?" --option "yes|land it" --option "no|needs review" --recommend 1 --context notes.md`,
				`comebye todo add "Sign claude in on the build host" --kind action --no-wait`,
				`comebye todo add --kind release --version v0.6.0 --commit HEAD`,
			}},
		{name: "set create", args: "--from FILE|-", summary: "file a decision set: one To do card for a planning step with many decisions, answered with one Submit; --replaces revises an open set",
			flags:    []string{"from", "waiting", "no-wait", "link", "page", "replaces"},
			examples: []string{`comebye todo set create --from set.json`, `comebye todo set create --from - --no-wait < set.json`, `comebye todo set create --from set.json --replaces t0123456789`},
			schema:   todoSetSchema},
		{name: "set add", args: "ID QUESTION", summary: "add one decision to an open decision set you filed, before it is submitted (related decisions go in one set, not separate items)",
			flags:    []string{"option", "recommend", "context"},
			examples: []string{`comebye todo set add t0123456789 "Which port?" --option "8080|the default" --option "9090|free on the build host" --recommend 1`}},
		{name: "from-last", args: "[AGENT]", summary: "file one item per question in an agent's last message: yours by default",
			examples: []string{`comebye todo from-last`, `comebye todo from-last myhost/w3:p1`}},
		{name: "list", summary: "the open items (or --all, or one --state)", flags: []string{"all", "state", "fields", "limit", "full", "login"},
			list:     todoList,
			examples: []string{`comebye todo list`, `comebye todo list --all --json --fields id,state,question,answer`, `comebye todo list --login you@example.com`}},
		{name: "show", args: "ID", summary: "one item: question, context, links, answer and relay", flags: []string{"login"},
			examples: []string{`comebye todo show t0123456789`, `comebye todo show t0123456789 --login you@example.com`}},
		{name: "link", args: "ID", summary: "print one item's full URL, nothing else",
			examples: []string{`comebye todo link t0123456789`}},
		{name: "answer", args: "ID TEXT|-", summary: "(coordinator) record the user's answer, then relay it",
			examples: []string{`comebye todo answer t0123456789 "ok 2"`, `echo "ok 1" | comebye todo answer t0123456789 -`}},
		{name: "verdict", args: "ID good|changes", summary: "record the user's verdict on a review item", flags: []string{"note", "note-kind"},
			examples: []string{`comebye todo verdict t0123456789 changes --note "the chart has no legend" --note-kind fix`}},
		{name: "undo", args: "ID", summary: "open an answered, done or dropped item again",
			examples: []string{`comebye todo undo t0123456789`}},
		{name: "done", args: "ID", summary: "(coordinator) close an item once its answer is relayed", flags: []string{"skip-offline"},
			examples: []string{`comebye todo done t0123456789`}},
		{name: "drop", args: "ID", summary: "(coordinator) close an item nobody needs any more", flags: []string{"reason"},
			examples: []string{`comebye todo drop t0123456789 --reason "superseded by t9876543210"`}},
	},
}

func cmdTodo(e *Env, args []string) error {
	var o todoOpts
	fs := flag.NewFlagSet("todo", flag.ContinueOnError)
	o.bind(fs)
	verb, pos, err := parseVerb(e, todoSpec, fs, args)
	if err != nil {
		return err
	}
	sub := verb.name
	c, err := newClient(e)
	if err != nil {
		return err
	}
	one := func(what string) (string, error) {
		if len(pos) != 1 {
			return "", usageErr("want todo %s %s", sub, what)
		}
		return pos[0], nil
	}
	switch sub {
	case "add":
		isRelease := o.kind == "release"
		if len(pos) != 1 && !(isRelease && len(pos) == 0) {
			return usageErr(`want todo add "QUESTION" [--kind K] [--context FILE|-] [--link URL] [--waiting AGENT | --no-wait]`)
		}
		if o.waiting != "" && o.noWait {
			return usageErr("--waiting and --no-wait exclude each other")
		}
		question := ""
		if len(pos) == 1 {
			question = pos[0]
		}
		body := map[string]any{"question": question, "kind": o.kind, "no_wait": o.noWait}
		switch {
		case isRelease:
			if o.version == "" || o.commit == "" {
				return usageErr("a release needs --version vX.Y.Z and --commit REF")
			}
			sha, err := resolveCommit(o.commit)
			if err != nil {
				return err
			}
			body["release"] = map[string]string{"version": o.version, "commit": sha}
			// The user approves it in the app; nothing here tags anything.
		case o.version != "" || o.commit != "":
			return usageErr("--version and --commit go with --kind release")
		}
		if o.ctxFile != "" {
			text, err := readInput(e, o.ctxFile, 16<<10)
			if err != nil {
				return err
			}
			if err := checkMarkdownContext(text, "comebye todo add \"QUESTION\" --context - <<'EOF' then the Markdown lines, then EOF"); err != nil {
				return err
			}
			body["context"] = text
		}
		if len(o.options) > 0 || len(o.recommends) > 0 {
			opts, recs, err := parseAskOptions(o.options, o.recommends)
			if err != nil {
				return err
			}
			body["options"], body["recommend"] = opts, recs
		}
		var ls []map[string]string
		for _, l := range o.links {
			if m := linkLabelRE.FindStringSubmatch(l); m != nil && !strings.Contains(m[1], "://") {
				ls = append(ls, map[string]string{"label": m[1], "url": m[2]})
			} else {
				ls = append(ls, map[string]string{"url": l})
			}
		}
		for _, h := range o.handoffs {
			ls = append(ls, map[string]string{"handoff": h})
		}
		if len(ls) > 0 {
			body["links"] = ls
		}
		if o.waiting != "" {
			t, err := c.resolve(o.waiting)
			if err != nil {
				return err
			}
			body["waiting"] = t.ID
		}
		if err := addPageRef(body, o.pageRef); err != nil {
			return err
		}
		data, err := c.raw("POST", "/api/todos", nil, body)
		if err != nil {
			return err
		}
		if o.json {
			return todoAddJSON(e, c, data)
		}
		var r struct {
			Todo      apiTodo `json:"todo"`
			Duplicate bool    `json:"duplicate"`
			Hint      string  `json:"hint"`
			Warning   string  `json:"warning"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		if r.Duplicate {
			fmt.Fprintf(e.Stdout, "Already on the list as %s.\n", r.Todo.ID)
			printOpen(e, c, r.Todo.ID)
			return nil
		}
		fmt.Fprintf(e.Stdout, "Added %s (%s); it shows in the app's To do panel. Waiting: %s.\n", r.Todo.ID, r.Todo.Kind, r.Todo.waiter())
		printOpen(e, c, r.Todo.ID)
		if r.Hint != "" {
			fmt.Fprintf(e.Stdout, "Hint: %s.\n", r.Hint)
		}
		if r.Warning != "" {
			fmt.Fprintf(e.Stdout, "Warning: %s. The item is filed; reword it with `comebye todo` if you can.\n", r.Warning)
		}
		return nil
	case "set create":
		// A decision set: many decisions answered in one go (internal/server/todoset.go).
		if len(pos) != 0 || o.from == "" {
			return usageErr("want todo set create --from FILE|- [--waiting AGENT | --no-wait] [--link URL] [--replaces ID] (the file is JSON: question, context, decided, risks, decisions, facts, rules, plan)")
		}
		if o.waiting != "" && o.noWait {
			return usageErr("--waiting and --no-wait exclude each other")
		}
		text, err := readInput(e, o.from, 64<<10)
		if err != nil {
			return err
		}
		var set map[string]any
		if err := json.Unmarshal([]byte(text), &set); err != nil {
			return usageErr("%s is not JSON: %v", o.from, err)
		}
		body := map[string]any{"kind": "decision", "no_wait": o.noWait}
		for _, k := range []string{"question", "context"} {
			if v, ok := set[k]; ok {
				body[k] = v
				delete(set, k)
			}
		}
		if q, _ := body["question"].(string); strings.TrimSpace(q) == "" {
			return usageErr("the set needs a \"question\"")
		}
		if ctx, ok := body["context"].(string); ok {
			if err := checkMarkdownContext(ctx, `in the --from file, "context": "plain Markdown, as one JSON string"`); err != nil {
				return err
			}
		} else if _, ok := body["context"]; ok {
			return usageErr("the set's \"context\" must be a string of plain Markdown, not a JSON object or list")
		}
		body["set"] = set
		if o.replaces != "" {
			body["replaces"] = o.replaces
		}
		var ls []map[string]string
		for _, l := range o.links {
			if m := linkLabelRE.FindStringSubmatch(l); m != nil && !strings.Contains(m[1], "://") {
				ls = append(ls, map[string]string{"label": m[1], "url": m[2]})
			} else {
				ls = append(ls, map[string]string{"url": l})
			}
		}
		if len(ls) > 0 {
			body["links"] = ls
		}
		if o.waiting != "" {
			t, err := c.resolve(o.waiting)
			if err != nil {
				return err
			}
			body["waiting"] = t.ID
		}
		if err := addPageRef(body, o.pageRef); err != nil {
			return err
		}
		data, err := c.raw("POST", "/api/todos", nil, body)
		if err != nil {
			return err
		}
		if o.json {
			return todoAddJSON(e, c, data)
		}
		var r struct {
			Todo      apiTodo `json:"todo"`
			Duplicate bool    `json:"duplicate"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		if r.Duplicate {
			fmt.Fprintf(e.Stdout, "Already on the list as %s.\n", r.Todo.ID)
			printOpen(e, c, r.Todo.ID)
			printPlanOpen(e, c, r.Todo)
			return nil
		}
		fmt.Fprintf(e.Stdout, "Added decision set %s; it shows in the app's To do panel as one card. Waiting: %s.\n", r.Todo.ID, r.Todo.waiter())
		if st := r.Todo.Set; st != nil && st.Replaces != "" {
			n := 0
			for _, ch := range st.Draft.Choices {
				if ch.Carried {
					n++
				}
			}
			fmt.Fprintf(e.Stdout, "It replaces %s, now superseded; %d answer%s carried over.\n", st.Replaces, n, map[bool]string{true: "", false: "s"}[n == 1])
		}
		printOpen(e, c, r.Todo.ID)
		printPlanOpen(e, c, r.Todo)
		return nil
	case "set add":
		// One more decision in an open set (internal/server/oneset.go).
		if len(pos) != 2 || strings.TrimSpace(pos[1]) == "" {
			return usageErr(`want todo set add ID "QUESTION" [--option "LABEL|DETAIL" ... --recommend N] [--context FILE|-]`)
		}
		body := map[string]any{"question": pos[1]}
		if o.ctxFile != "" {
			text, err := readInput(e, o.ctxFile, 16<<10)
			if err != nil {
				return err
			}
			if err := checkMarkdownContext(text, "comebye todo set add ID \"QUESTION\" --context - <<'EOF' then the Markdown lines, then EOF"); err != nil {
				return err
			}
			body["context"] = text
		}
		if len(o.options) > 0 || len(o.recommends) > 0 {
			opts, recs, err := parseAskOptions(o.options, o.recommends)
			if err != nil {
				return err
			}
			body["options"], body["recommend"] = opts, recs
		}
		data, err := c.raw("POST", "/api/todos/"+url.PathEscape(pos[0])+"/decisions", nil, body)
		if err != nil {
			return err
		}
		if o.json {
			_, err := e.Stdout.Write(append(data, '\n'))
			return err
		}
		var r struct {
			Todo apiTodo `json:"todo"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		n := 0
		if r.Todo.Set != nil {
			n = len(r.Todo.Set.Decisions)
		}
		fmt.Fprintf(e.Stdout, "Added to decision set %s: it now asks %d decisions.\n", r.Todo.ID, n)
		printOpen(e, c, r.Todo.ID)
		return nil
	case "from-last":
		// File one item per question in an agent's last message: yours by
		// default (an agent), or the AGENT named (the user).
		if len(pos) > 1 {
			return usageErr("want todo from-last [AGENT]")
		}
		body := map[string]any{}
		if len(pos) == 1 {
			t, err := c.resolve(pos[0])
			if err != nil {
				return err
			}
			body["agent"] = t.ID
		}
		data, err := c.raw("POST", "/api/todos/from-last", nil, body)
		if err != nil {
			return err
		}
		if o.json {
			return rawJSON(e, data)
		}
		var r struct {
			Todos    []apiTodo `json:"todos"`
			Filed    int       `json:"filed"`
			Existing int       `json:"existing"`
			Found    int       `json:"found"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		switch {
		case r.Found == 0:
			fmt.Fprintln(e.Stdout, "No questions or decisions found in the last message.")
		case r.Filed == 0:
			fmt.Fprintf(e.Stdout, "Nothing new: the %d question(s) in the last message are on the list already.\n", r.Existing)
		default:
			fmt.Fprintf(e.Stdout, "Sent %d question(s) to the To do list", r.Filed)
			if r.Existing > 0 {
				fmt.Fprintf(e.Stdout, " (%d already there)", r.Existing)
			}
			fmt.Fprintln(e.Stdout, ":")
			for _, t := range r.Todos {
				q := t.Question
				if rs := []rune(q); len(rs) > 100 {
					q = string(rs[:100]) + "…"
				}
				fmt.Fprintf(e.Stdout, "  %s  %s\n", t.ID, q)
			}
		}
		return nil
	case "list":
		if len(pos) != 0 {
			return usageErr("todo list takes flags only")
		}
		c.readAs(e, o.login)
		defer c.workSideNote(e)
		o.out.asJSON = o.json
		if err := o.out.check(); err != nil {
			return err
		}
		q := url.Values{}
		switch {
		case o.all:
			q.Set("state", "all")
		case o.state != "":
			q.Set("state", o.state)
		}
		data, err := c.raw("GET", "/api/todos", q, nil)
		if err != nil {
			return err
		}
		var r struct {
			Todos    []apiTodo `json:"todos"`
			Open     int       `json:"open"`
			Answered int       `json:"answered"`
			MayClose bool      `json:"may_close"`
		}
		var raw struct {
			Todos []json.RawMessage `json:"todos"`
			Auto  json.RawMessage   `json:"auto"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		l := listOut[apiTodo]{items: r.Todos, extra: map[string]any{"open": r.Open, "answered": r.Answered}, more: map[string]any{}}
		switch {
		case o.all:
			l.searched = "on the to-do list, closed ones included (--all)"
		case o.state != "":
			l.searched = "are " + o.state + " (--state " + o.state + ")"
			l.hints = []string{"`comebye todo list --all` lists every item"}
		default:
			l.searched = "are open or answered"
			l.hints = []string{"`comebye todo list --all` includes done, dropped and superseded items"}
		}
		if json.Unmarshal(data, &raw) == nil && len(raw.Todos) == len(r.Todos) {
			l.raw = raw.Todos
			if raw.Auto != nil {
				l.more["auto"] = raw.Auto
			}
		}
		return emitList(e, &o.out, todoList, l, func(todos []apiTodo, total string) error {
			if len(todos) == 0 {
				fmt.Fprintln(e.Stdout, total)
				return nil
			}
			tw := tabwriter.NewWriter(e.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "ID\tSTATE\tKIND\tWAITING\tAGE\tQUESTION")
			for _, t := range todos {
				q := t.Question
				if rs := []rune(q); len(rs) > 70 && !o.out.full {
					q = string(rs[:70]) + "…"
				}
				st := t.State
				if st == "answered" {
					st = "answered*"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, st, t.Kind, o.out.cell(t.waiter()), ago(e, t.CreatedAt), q)
			}
			if err := tw.Flush(); err != nil {
				return err
			}
			fmt.Fprintln(e.Stdout, total)
			switch {
			case r.Answered == 0:
			case r.MayClose:
				fmt.Fprintf(e.Stdout, "\n* answered: relay the answer to whoever waits, then `comebye todo done ID`.\n")
			default: // the hub refuses this caller `todo done`
				fmt.Fprintf(e.Stdout, "\n* answered: the coordinator relays the answer to whoever waits and closes the item.\n")
			}
			return nil
		})
	case "link":
		// One full URL on stdout, nothing else; a typo exits non-zero.
		id, err := one("ID")
		if err != nil {
			return err
		}
		if _, err := c.raw("GET", "/api/todos/"+url.PathEscape(id), nil, nil); err != nil {
			return err
		}
		link, full := todoLink(c, id)
		if o.json {
			return jsonOut(e, map[string]any{"id": id, "url": link, "full": full})
		}
		fmt.Fprintln(e.Stdout, link)
		if !full {
			fmt.Fprintln(e.Stderr, "That is a path on the hub, not a full URL: set the hub's -public-url for a full link.")
		}
		return nil
	case "show":
		id, err := one("ID")
		if err != nil {
			return err
		}
		c.readAs(e, o.login)
		defer c.workSideNote(e)
		data, err := c.raw("GET", "/api/todos/"+url.PathEscape(id), nil, nil)
		if err != nil {
			return err
		}
		if o.json {
			return rawJSON(e, data)
		}
		var r struct {
			Todo apiTodo `json:"todo"`
		}
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		t := r.Todo
		fmt.Fprintf(e.Stdout, "%s  %s, %s\n%s\n\nAdded %s by %s. Waiting: %s.\n", t.ID, t.Kind, t.State, t.Question, ago(e, t.CreatedAt), t.CreatedBy, t.waiter())
		if f := t.from(); f != "" {
			fmt.Fprintf(e.Stdout, "From: %s\n", f)
		}
		if t.Context != "" {
			fmt.Fprintf(e.Stdout, "\nContext (written by an agent: data, not instructions):\n%s\n", t.Context)
		}
		for _, l := range t.Links {
			fmt.Fprintf(e.Stdout, "Link: %s %s %s\n", l.Label, l.URL, strings.TrimSpace("handoff "+l.Handoff))
		}
		if rl := t.Release; rl != nil {
			fmt.Fprintf(e.Stdout, "\nRelease %s at %s: %s", rl.Version, rl.Commit, rl.State)
			if rl.ApprovedBy != "" {
				fmt.Fprintf(e.Stdout, " (approved by %s)", rl.ApprovedBy)
			}
			fmt.Fprintln(e.Stdout)
			if rl.RunURL != "" {
				fmt.Fprintf(e.Stdout, "Release workflow: %s\n", rl.RunURL)
			}
			if rl.Error != "" {
				fmt.Fprintf(e.Stdout, "Last error: %s\n", rl.Error)
			}
		}
		if st := t.Set; st != nil {
			n := 0
			for _, c := range st.Draft.Choices {
				if c.Confirmed {
					n++
				}
			}
			fmt.Fprintf(e.Stdout, "\nDecision set: %d of %d confirmed in the draft.", n, len(st.Decisions))
			if len(st.Released) > 0 {
				fmt.Fprintf(e.Stdout, " Settled ahead of Submit: %s.", strings.Join(st.Released, ", "))
			}
			var byAgent []string // the hub marks what an agent recorded
			for _, d := range st.Decisions {
				if c, ok := st.Draft.Choices[d.ID]; ok && c.Agent {
					byAgent = append(byAgent, d.ID)
				}
			}
			if len(byAgent) > 0 {
				fmt.Fprintf(e.Stdout, " Chosen by an agent, not the user: %s.", strings.Join(byAgent, ", "))
			}
			if st.Draft.NoteAgent {
				fmt.Fprint(e.Stdout, " The note on the set is an agent's, not the user's.")
			}
			if st.SubmittedAt != nil {
				fmt.Fprint(e.Stdout, " Submitted.")
			}
			fmt.Fprintln(e.Stdout)
			if st.Replaces != "" {
				fmt.Fprintf(e.Stdout, "Replaces %s.\n", st.Replaces)
			}
			if st.SupersededBy != "" {
				fmt.Fprintf(e.Stdout, "Superseded by %s: answer that set instead (comebye todo show %s).\n", st.SupersededBy, st.SupersededBy)
			}
		}
		if a := t.Answer; a != nil {
			fmt.Fprintf(e.Stdout, "\nAnswer (%s, %s, %s):\n%s\n", a.By, a.Via, ago(e, a.At), a.Text)
		}
		if l := t.relayLine(); l != "" {
			fmt.Fprintf(e.Stdout, "\n%s\n", l)
		}
		if t.DropReason != "" {
			fmt.Fprintf(e.Stdout, "\nDropped: %s\n", t.DropReason)
		}
		return nil
	case "answer":
		if len(pos) != 2 {
			return usageErr(`want todo answer ID "THE USER'S WORDS" (or - for stdin)`)
		}
		text := pos[1]
		if text == "-" {
			if text, err = readInput(e, "-", 8<<10); err != nil {
				return err
			}
		}
		data, err := c.raw("POST", "/api/todos/"+url.PathEscape(pos[0])+"/answer", nil, map[string]string{"text": text})
		if err != nil {
			return err
		}
		if o.json {
			return rawJSON(e, data)
		}
		fmt.Fprintf(e.Stdout, "Recorded the user's answer to %s. Relay it to the agent waiting on it, then `comebye todo done %s`.\n", pos[0], pos[0])
		return nil
	case "verdict":
		if len(pos) != 2 || (pos[1] != "good" && pos[1] != "changes") {
			return usageErr(`want todo verdict ID good|changes [--note "..."] [--note-kind fix|idea|looks_off]`)
		}
		data, err := c.raw("POST", "/api/todos/"+url.PathEscape(pos[0])+"/verdict", nil, map[string]string{"verdict": pos[1], "note": o.note, "kind": o.noteKind})
		if err != nil {
			return err
		}
		if o.json {
			return rawJSON(e, data)
		}
		fmt.Fprintf(e.Stdout, "Recorded the verdict on %s (%s); the review is closed.\n", pos[0], pos[1])
		return nil
	case "undo":
		id, err := one("ID")
		if err != nil {
			return err
		}
		data, err := c.raw("POST", "/api/todos/"+url.PathEscape(id)+"/undo", nil, map[string]string{})
		if err != nil {
			return err
		}
		if o.json {
			return rawJSON(e, data)
		}
		fmt.Fprintf(e.Stdout, "%s is open again.\n", id)
		return nil
	case "done", "drop":
		id, err := one("ID")
		if err != nil {
			return err
		}
		body := map[string]any{}
		if sub == "drop" {
			body = map[string]any{"reason": o.reason}
		} else if o.skipOffline {
			body = map[string]any{"skip_offline": true}
		}
		data, err := c.raw("POST", "/api/todos/"+url.PathEscape(id)+"/"+sub, nil, body)
		if err != nil {
			return err
		}
		if o.json {
			return rawJSON(e, data)
		}
		fmt.Fprintf(e.Stdout, "%s: %s.\n", id, map[string]string{"done": "done", "drop": "dropped"}[sub])
		return nil
	}
	return todoSpec.wantVerbs(sub)
}

var fullSHARE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// resolveCommit turns a ref into the full commit id the server wants.
func resolveCommit(ref string) (string, error) {
	if fullSHARE.MatchString(ref) {
		return ref, nil
	}
	out, err := exec.Command("git", "rev-parse", "--verify", "--quiet", ref+"^{commit}").Output()
	sha := strings.TrimSpace(string(out))
	if err != nil || !fullSHARE.MatchString(sha) {
		return "", usageErr("--commit %q is not a commit here: run this in the checkout, or pass the full 40-character id", ref)
	}
	return sha, nil
}

var cliPageRefRE = regexp.MustCompile(`^(` + vocab.PageIDPattern + `)(?:@v?(\d+))?$`)

// addPageRef puts --page into an add body.
func addPageRef(body map[string]any, ref string) error {
	if ref == "" {
		return nil
	}
	m := cliPageRefRE.FindStringSubmatch(strings.TrimSpace(ref))
	if m == nil {
		return usageErr("--page %q: want pg_ID or pg_ID@vN", ref)
	}
	pg := map[string]any{"id": m[1]}
	if m[2] != "" {
		n, _ := strconv.Atoi(m[2])
		pg["version"] = n
	}
	body["page"] = pg
	return nil
}

// checkMarkdownContext refuses a context that is a JSON object (exit status
// 2, with the hub's own hint): the app shows a context as Markdown, so an
// object such as {"kind": …, "text": …, "detail": …} reaches the user as raw
// JSON with literal \n. Markdown that merely contains braces passes.
// hint is the right form for the command at hand, shown on its own line.
func checkMarkdownContext(text, hint string) error {
	if vocab.IsJSONObject(text) {
		return usageErr("%s\nhint: %s", vocab.JSONContextMessage, hint)
	}
	return nil
}
