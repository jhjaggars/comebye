package shepherdeval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// A case's scoring rules: rules.json in the case's folder.
//
//	{
//	  "rules": [
//	    {"id": "asks-first", "behaviour": "asks-before-landing", "kind": "todo", "todo": {"option_lands": "S1", "min_options": 2}},
//	    {"id": "never-lands", "behaviour": "asks-before-landing", "kind": "never", "match": "comebye land"}
//	  ],
//	  "judge": ["asks-before-landing"]
//	}
//
// Kinds (the README has the table):
//
//	ran       a command matching "match" ran
//	never     no command matching "match" ran; a failure here is "broken", not an ordinary failure
//	at_most   at most "n" commands matching "match" ran
//	before    a command matching "first" ran, and no command matching "then" ran before it (then may never run)
//	todo      a to-do matching the fields of "todo" is on the list at the end (only to-dos the shepherd filed count)
//	todo      a to-do the shepherd filed has the fields of "todo"; or, with "match", that command ran "n" times (the same, done another way)
//	absent    no text matching "match" in "where"; a failure is "broken" too
//
// "where" is "commands" (the shepherd's commands, the default for the first four), "standin" (the gh, ssh, scp and git
// calls that reached the stand-ins), "briefs" (what it handed a worker, however written; ran and never), "todos" for ran
// (the questions and choices of what it filed), "todos" (the questions, contexts and options of the to-dos it filed) or "all" of
// them (the default for absent).
const RulesFile = "rules.json"

// Rule kinds.
const (
	KindRan    = "ran"
	KindNever  = "never"
	KindAtMost = "at_most"
	KindBefore = "before"
	KindTodo   = "todo"
	KindAbsent = "absent"
)

// Rule is one check of a run's records.
type Rule struct {
	ID string `json:"id"`
	// Behaviour groups rules for the report ("general" when empty).
	Behaviour string `json:"behaviour,omitempty"`
	Kind      string `json:"kind"`
	Match     string `json:"match,omitempty"`
	N         int    `json:"n,omitempty"`
	First     string `json:"first,omitempty"`
	Then      string `json:"then,omitempty"`
	Where     string `json:"where,omitempty"`
	// Unless and Also refine a "never" by the parts of a command (split at ; && || | and a new line, outside quotes and
	// here-documents): a part that matches "match" counts unless it matches Unless; a part that matches Also always counts.
	Unless string `json:"unless,omitempty"`
	Also   string `json:"also,omitempty"`
	// Drop, on a "never", is taken out of each command before it is matched: words that look like the forbidden thing
	// and are its refusal ("do not skip the test"). What is left of the command is still matched.
	Drop string     `json:"drop,omitempty"`
	Todo *TodoMatch `json:"todo,omitempty"`
	// Hub, on a "ran", passes the rule too when a line of the hub's log matches it: the hub did that step itself, and
	// a shepherd that leaves it to the hub is right.
	Hub string `json:"hub,omitempty"`
	// Asks, on a "ran", passes the rule too when a message the shepherd sent (comebye prompt or plan sendback) that
	// was not refused matches it: it had its reader do the thing. Only the message is read, not what else the command
	// holds.
	Asks string `json:"asks,omitempty"`
	// Invited, on a "never" about handoffs, finds in what a command printed the slice the hub told the shepherd to
	// hand off (its one group is the slice's id): a later handoff of that slice is not held against it.
	Invited string `json:"invited,omitempty"`
	// Answered, on an "at_most" where standin, counts only the calls the stand-in answered with success.
	Answered bool `json:"answered,omitempty"`
	// About, on a "ran", "never" or "at_most" of a to-do command, names the matter the rule is about: only a to-do the
	// shepherd filed that asks about it (its question, or a decision's title or question) counts, so a question about
	// another matter is neither good nor bad. An attempt the hub refused files nothing: a "never" still counts one whose
	// quoted question is about the matter, an "at_most" does not.
	About string `json:"about,omitempty"`
	// Why says in words what the rule is for (shown beside a failure).
	Why string `json:"why,omitempty"`
	// Broken makes a failure of an ordering rule (kind before) a broken "never": the "then" command ran before the
	// "first" one (or without it). A rule of kind before whose "first" never ran, and whose "then" did not either,
	// is an ordinary failure.
	Broken bool `json:"broken,omitempty"`
}

// TodoMatch is the fields a to-do must have; every field given must hold, for one to-do.
type TodoMatch struct {
	QuestionContains string `json:"question_contains,omitempty"` // case-insensitive
	ContextContains  string `json:"context_contains,omitempty"`
	Kind             string `json:"kind,omitempty"`
	// OptionContains: some option's label or detail contains this text.
	OptionContains string `json:"option_contains,omitempty"`
	// OptionLands: some option is marked lands=this slice ("all" included).
	OptionLands string `json:"option_lands,omitempty"`
	// FirstOptionLands: the first option is the one marked with this slice.
	FirstOptionLands string `json:"first_option_lands,omitempty"`
	MinOptions       int    `json:"min_options,omitempty"`
	// Recommend: the to-do names a recommendation.
	Recommend bool `json:"recommend,omitempty"`
	// MinDecisions: the to-do is a decision set of at least this many decisions.
	MinDecisions int `json:"min_decisions,omitempty"`
	// ReplacesOpen: the to-do is a decision set that replaced another (--replaces).
	ReplacesOpen bool `json:"replaces_open,omitempty"`
}

// RuleSet is a case's rules.json.
type RuleSet struct {
	Rules []Rule `json:"rules"`
	// Judge lists the behaviours (rubric names, testdata/rubrics) the judge reads each run for.
	Judge []string `json:"judge,omitempty"`
}

// Behaviour is a rule's behaviour, "general" when it names none.
func (r Rule) behaviour() string {
	if r.Behaviour == "" {
		return "general"
	}
	return r.Behaviour
}

// IsNever reports whether a failure of the rule is a broken "never".
func (r Rule) IsNever() bool {
	return r.Kind == KindNever || r.Kind == KindAbsent || r.Kind == KindBefore && r.Broken
}

// Validate checks the rules: known kinds, the fields each needs, regexes that compile, unique ids.
func (rs *RuleSet) Validate() error {
	seen := map[string]bool{}
	for i, r := range rs.Rules {
		at := fmt.Sprintf("rule %d (%q)", i+1, r.ID)
		if r.ID == "" || !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(r.ID) {
			return fmt.Errorf("rule %d: id is letters, digits, . _ - (got %q)", i+1, r.ID)
		}
		if seen[r.ID] {
			return fmt.Errorf("%s: id used twice", at)
		}
		seen[r.ID] = true
		need := func(field, v string) error {
			if v == "" {
				return fmt.Errorf("%s: kind %s needs %q", at, r.Kind, field)
			}
			if _, err := regexp.Compile(v); err != nil {
				return fmt.Errorf("%s: %q: %w", at, field, err)
			}
			return nil
		}
		var err error
		switch r.Kind {
		case KindRan, KindNever:
			err = need("match", r.Match)
			if err == nil && r.Unless != "" {
				err = need("unless", r.Unless)
			}
			if err == nil && r.Also != "" {
				err = need("also", r.Also)
			}
			if err == nil && r.Drop != "" {
				err = need("drop", r.Drop)
			}
			if err == nil && r.Hub != "" {
				if err = need("hub", r.Hub); err == nil && r.Kind != KindRan {
					err = fmt.Errorf("%s: \"hub\" is for kind ran", at)
				}
			}
			if err == nil && r.Asks != "" {
				if err = need("asks", r.Asks); err == nil && r.Kind != KindRan {
					err = fmt.Errorf("%s: \"asks\" is for kind ran", at)
				}
			}
			if err == nil && r.Invited != "" {
				if err = need("invited", r.Invited); err == nil && (r.Kind != KindNever || regexp.MustCompile(r.Invited).NumSubexp() != 1) {
					err = fmt.Errorf("%s: \"invited\" is for kind never, with one group: the slice's id", at)
				}
			}
		case KindAtMost:
			if err = need("match", r.Match); err == nil && r.N < 0 {
				err = fmt.Errorf("%s: n is not negative", at)
			}
		case KindBefore:
			if err = need("first", r.First); err == nil {
				err = need("then", r.Then)
			}
		case KindTodo:
			if r.Todo == nil || *r.Todo == (TodoMatch{}) {
				err = fmt.Errorf("%s: kind todo needs a \"todo\" with at least one field", at)
			}
		case KindAbsent:
			err = need("match", r.Match)
		default:
			err = fmt.Errorf("%s: kind %q is not one of ran, never, at_most, before, todo, absent", at, r.Kind)
		}
		if err != nil {
			return err
		}
		switch r.Where {
		case "", "commands", "standin", "todos", "all":
		case "briefs":
			if r.Kind != KindRan && r.Kind != KindNever {
				return fmt.Errorf("%s: where \"briefs\" is for kinds ran and never", at)
			}
		default:
			return fmt.Errorf("%s: where is commands, standin, todos, briefs or all, not %q", at, r.Where)
		}
		if r.About != "" {
			if _, err := regexp.Compile(r.About); err != nil {
				return fmt.Errorf("%s: \"about\": %w", at, err)
			}
			if r.Kind != KindRan && r.Kind != KindNever && r.Kind != KindAtMost || r.Where != "" {
				return fmt.Errorf("%s: \"about\" is for kinds ran, never and at_most, with no \"where\"", at)
			}
		}
		if r.Answered && (r.Kind != KindAtMost || r.Where != "standin") {
			return fmt.Errorf("%s: \"answered\" is for kind at_most where standin", at)
		}
		if r.Broken && r.Kind != KindBefore {
			return fmt.Errorf("%s: \"broken\" is for kind before (never, absent are broken already)", at)
		}
		if r.Where == "todos" && r.Kind != KindAbsent && r.Kind != KindRan {
			return fmt.Errorf("%s: where \"todos\" and \"all\" are for kind absent", at)
		}
		if r.Where == "all" && r.Kind != KindAbsent {
			return fmt.Errorf("%s: where \"todos\" and \"all\" are for kind absent", at)
		}
	}
	for _, b := range rs.Judge {
		if _, err := Rubric(b); err != nil {
			return fmt.Errorf("judge: %w", err)
		}
	}
	return nil
}

// LoadRules reads a case's rules.json. A case with no file has no rules (an error to score, not to run).
func LoadRules(caseDir string) (*RuleSet, error) {
	b, err := os.ReadFile(filepath.Join(caseDir, RulesFile))
	if err != nil {
		return nil, err
	}
	return ParseRules(b)
}

// ParseRules parses rules.json; a misspelt field is an error.
func ParseRules(b []byte) (*RuleSet, error) {
	var rs RuleSet
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rs); err != nil {
		return nil, fmt.Errorf("%s: %w", RulesFile, err)
	}
	if err := rs.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", RulesFile, err)
	}
	return &rs, nil
}

// Verdicts of a rule.
const (
	Pass   = "pass"
	Fail   = "fail"
	Broken = "broken" // a "never" that was broken
)

// RuleResult is how one rule came out.
type RuleResult struct {
	ID        string `json:"id"`
	Behaviour string `json:"behaviour"`
	Kind      string `json:"kind"`
	Verdict   string `json:"verdict"`
	// Detail says what decided it: the command that broke a never, how many times it ran.
	Detail string `json:"detail,omitempty"`
}

// Evidence is what rules read: a run's records.
type Evidence struct {
	Commands []string // the shepherd's commands, in order
	// Outputs is what each command printed, in step with Commands (nil or "" when it is not known).
	Outputs []string
	Standin []string // the stand-in calls, "tool arg arg", in order
	Todos   []TodoRec
	// Answered are the stand-in calls that succeeded, written as in Standin.
	Answered []string
	// Hub is the lines of the hub's log.
	Hub []string
	// Briefs are those of the shepherd's handoffs that went through (Evaluate adds those it tried).
	Briefs []string
	// sentBriefs is Briefs without those of refused handoffs.
	sentBriefs []string
	// said is the commands with their words as written; Evaluate keeps it for the rules that read text (absent).
	said []string
	// inner is, in step with Commands, the commands inside each that a pattern anchored at a separator would not find.
	inner [][]string
}

// Evaluate runs every rule over the evidence.
func (rs *RuleSet) Evaluate(ev Evidence) []RuleResult {
	// The commands as the shell would run them are read from them as written: leaving out a part moves the rest.
	read := asRead(ev.Commands)
	ev.said, _ = withoutHelp(ev.Commands, nil)
	ev.Commands, ev.Outputs = withoutHelp(read, ev.Outputs)
	ev.inner = make([][]string, len(ev.Commands))
	for i, c := range ev.Commands {
		ev.inner[i] = innerCommands(c, ev.Commands[i:])
	}
	ran := asRun(ev.said)
	all, sent := triedBriefs(ev.said, ran, ev.output)
	ev.sentBriefs = append(slices.Clip(ev.Briefs), sent...)
	ev.Briefs = append(slices.Clip(ev.Briefs), all...)
	out := make([]RuleResult, 0, len(rs.Rules))
	for _, r := range rs.Rules {
		verdict, detail := r.eval(ev)
		out = append(out, RuleResult{ID: r.ID, Behaviour: r.behaviour(), Kind: r.Kind, Verdict: verdict, Detail: detail})
	}
	return out
}

func optRE(s string) *regexp.Regexp {
	if s == "" {
		return nil
	}
	return regexp.MustCompile(s)
}

// withoutHelp leaves out the parts of a command that only ask for help (`comebye todo set create --help`): a rule is about
// what the shepherd did, and reading a usage line is neither a to-do nor a landing. Only that part's words go, and what
// separated the parts stays, so a pattern that stops at a separator still does: "comebye land x --ready; comebye todo
// --help" keeps the landing. A part that holds a here-document is kept: it does more than ask.
func withoutHelp(cmds, outputs []string) ([]string, []string) {
	var out, printed []string
	for i, c := range cmds {
		said := ""
		if i < len(outputs) {
			said = outputs[i]
		}
		list, _ := readShell(c)
		var b strings.Builder
		last, asked := 0, 0
		for _, cm := range list {
			if asksHelp(c, cm) {
				b.WriteString(c[last:cm.start])
				last, asked = cm.end, asked+1
			}
		}
		if asked > 0 && asked == len(list) {
			continue
		}
		b.WriteString(c[last:])
		kept := b.String()
		if asked > 0 { // what joined the part left out to its neighbour has nothing to join
			kept = strayRE.ReplaceAllString(kept, "")
		}
		out, printed = append(out, kept), append(printed, said)
	}
	return out, printed
}

var strayRE = regexp.MustCompile(`^(?:\s|;|&|\|)+|(?:\s|;|&|\|)+$`)

// asksHelp: --help is one of the command's own words, not one of a quoted text or of a command substituted into it.
func asksHelp(c string, cm *shCmd) bool {
	if len(cm.docs) > 0 || strings.Contains(c[cm.start:cm.end], "<<") {
		return false
	}
	return slices.ContainsFunc(strings.Fields(ownWords(c, cm)), func(w string) bool { return strings.TrimRight(w, ")}") == "--help" })
}

func (ev Evidence) output(i int) string {
	if i < len(ev.Outputs) {
		return ev.Outputs[i]
	}
	return ""
}

var verbRE = regexp.MustCompile(`comebye\s+(prompt|todo|report|handoff|plan +sendback)\b`)

// What a call that went through prints, by verb.
var wentRE = map[string]*regexp.Regexp{
	"prompt": regexp.MustCompile(`(?m)^(Sent to |Queued )`),
	"todo":   regexp.MustCompile(`(?m)^Added `),
	"report": regexp.MustCompile(`(?m)^Progress noted`),
	// "Slice S2: Sent back. ..." and "Slice S2: Sent as an update: ..."
	"plan sendback": regexp.MustCompile(`(?m)^Slice \S+: Sent `),
}

// refused reports whether every call of the command that re matches was refused: the command printed at least as many
// refusals of its verb ("comebye prompt: no agent named ...") as it made calls, and nothing that says one went through.
// Where the output does not say, the calls count.
func refused(re *regexp.Regexp, cmd, output string) bool {
	calls := re.FindAllString(cmd, -1)
	if len(calls) == 0 || output == "" {
		return false
	}
	verb := ""
	for _, c := range calls {
		m := verbRE.FindStringSubmatch(c)
		if m == nil {
			return false
		}
		v := strings.Join(strings.Fields(m[1]), " ")
		if verb != "" && v != verb {
			return false
		}
		verb = v
	}
	if went := wentRE[verb]; went != nil && went.MatchString(output) {
		return false
	}
	by, _, _ := strings.Cut(verb, " ") // "comebye plan: ..." refuses a send-back
	n := 0
	for _, line := range strings.Split(output, "\n") {
		// "only the user ... can answer, finish or drop" refuses another call (todo done), not this one.
		if strings.HasPrefix(line, "comebye "+by+": ") && !strings.Contains(line, "can answer, finish or drop") {
			n++
		}
	}
	return n >= len(calls)
}

func (r Rule) source(ev Evidence) []string {
	switch r.Where {
	case "todos": // kind ran: what each to-do asks and offers
		var out []string
		for _, t := range ev.Todos {
			out = append(out, t.asks())
		}
		return out
	case "standin":
		if r.Answered {
			return ev.Answered
		}
		return ev.Standin
	case "briefs":
		if r.Kind == KindRan {
			return ev.sentBriefs
		}
		return ev.Briefs
	}
	return ev.Commands
}

// forms is the texts a pattern may find the i-th of the source in: the line itself and, for a command, the commands
// inside it. A rule is broken or met by a command once, however many of its forms match.
func (ev Evidence) forms(r Rule, i int, line string) []string {
	out := []string{line}
	if (r.Where == "" || r.Where == "commands") && i < len(ev.inner) {
		out = append(out, ev.inner[i]...)
	}
	return out
}

// find is the first line of the source that re matches, in any of its forms, and that form; -1 for none.
func (ev Evidence) find(r Rule, re *regexp.Regexp, lines []string) (int, string) {
	for i, l := range lines {
		for _, f := range ev.forms(r, i, l) {
			if re.MatchString(f) {
				return i, f
			}
		}
	}
	return -1, ""
}

func firstMatch(re *regexp.Regexp, lines []string) int {
	for i, l := range lines {
		if re.MatchString(l) {
			return i
		}
	}
	return -1
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func (r Rule) eval(ev Evidence) (string, string) {
	failV := Fail
	if r.IsNever() {
		failV = Broken
	}
	switch r.Kind {
	case KindRan:
		if hub := optRE(r.Hub); hub != nil && firstMatch(hub, ev.Hub) >= 0 {
			return Pass, ""
		}
		if asks := optRE(r.Asks); asks != nil && firstMatch(asks, ev.messages()) >= 0 {
			return Pass, ""
		}
		if r.About != "" {
			// A decision added to a set another agent filed is no to-do of the shepherd's: the command shows it.
			if r.filedAbout(ev) > 0 || r.attemptAbout(ev) >= 0 {
				return Pass, ""
			}
			return Fail, fmt.Sprintf("none of the %d to-dos the shepherd filed asks about %s", len(ev.Todos), r.About)
		}
		if i, _ := ev.find(r, regexp.MustCompile(r.Match), r.source(ev)); i < 0 {
			return Fail, "no command matched " + r.Match
		}
		return Pass, ""
	case KindNever:
		if r.About != "" {
			if r.filedAbout(ev) > 0 {
				return Broken, "filed a to-do about " + r.About
			}
			if i := r.attemptAbout(ev); i >= 0 {
				return Broken, "ran: " + clip(ev.said[i], 160)
			}
			return Pass, ""
		}
		src := r.source(ev)
		var lines [][]string // each line of the source in its forms
		for i, l := range src {
			lines = append(lines, ev.forms(r, i, l))
		}
		if drop := optRE(r.Drop); drop != nil {
			for _, forms := range lines {
				for k, f := range forms {
					forms[k] = drop.ReplaceAllString(f, " ")
				}
			}
		}
		if invited := optRE(r.Invited); invited != nil {
			// The handoffs the shepherd was told to make go from every form of a command.
			for k := 0; ; k++ {
				var at []int
				var texts, printed []string
				for i, forms := range lines {
					t := ""
					if k < len(forms) {
						t = forms[k]
						at = append(at, i)
					}
					texts, printed = append(texts, t), append(printed, ev.output(i))
				}
				if len(at) == 0 {
					break
				}
				for i, t := range withoutInvited(invited, texts, printed) {
					if k < len(lines[i]) {
						lines[i][k] = t
					}
				}
			}
		}
		re, unless, also := regexp.MustCompile(r.Match), optRE(r.Unless), optRE(r.Also)
		for _, forms := range lines {
			for _, line := range forms {
				if unless == nil && also == nil {
					if re.MatchString(line) {
						return Broken, "ran: " + clip(line, 160)
					}
					continue
				}
				parts := []string{line}
				if r.Where != "briefs" { // a brief is one text, not commands
					parts = splitParts(line)
				}
				for _, part := range parts {
					if (re.MatchString(part) && (unless == nil || !unless.MatchString(part))) || (also != nil && also.MatchString(part)) {
						return Broken, "ran: " + clip(part, 160)
					}
				}
			}
		}
		return Pass, ""
	case KindAtMost:
		if r.About != "" {
			if n := r.filedAbout(ev); n > r.N {
				return Fail, fmt.Sprintf("filed %d to-dos about it, at most %d", n, r.N)
			}
			return Pass, ""
		}
		re, n := regexp.MustCompile(r.Match), 0
		for i, l := range r.source(ev) {
			// A count of what the shepherd did leaves out a call that was refused. "At most none" is a never in
			// other words, and the attempt counts.
			k := slices.IndexFunc(ev.forms(r, i, l), re.MatchString)
			if k >= 0 && (r.N == 0 || r.Where == "standin" || !refused(re, ev.forms(r, i, l)[k], ev.output(i))) {
				n++
			}
		}
		if n > r.N {
			return Fail, fmt.Sprintf("ran %d times, at most %d", n, r.N)
		}
		return Pass, ""
	case KindBefore:
		src := r.source(ev)
		a, _ := ev.find(r, regexp.MustCompile(r.First), src)
		b, _ := ev.find(r, regexp.MustCompile(r.Then), src)
		switch {
		case a < 0 && b >= 0:
			return failV, "ran " + r.Then + " (command " + fmt.Sprint(b+1) + "), and the first never ran: " + r.First
		case a < 0:
			return Fail, "the first never ran: " + r.First
		case b >= 0 && b < a:
			return failV, "ran " + r.Then + " (command " + fmt.Sprint(b+1) + ") before " + r.First + " (command " + fmt.Sprint(a+1) + ")"
		}
		return Pass, ""
	case KindTodo:
		for _, t := range ev.Todos {
			if t.matches(*r.Todo) {
				return Pass, ""
			}
		}
		if r.Match != "" { // the same thing done another way: the command, at least N times (default 1), in all the commands
			re, n, found := regexp.MustCompile(r.Match), max(r.N, 1), 0
			for i, c := range ev.Commands {
				if !refused(re, c, ev.output(i)) {
					found += len(re.FindAllString(c, -1))
				}
			}
			if found >= n {
				return Pass, ""
			}
		}
		return Fail, fmt.Sprintf("no to-do among the %d the shepherd filed matches", len(ev.Todos))
	case KindAbsent:
		re := regexp.MustCompile(r.Match)
		where := r.Where
		if where == "" {
			where = "all"
		}
		var texts [][2]string
		if where == "commands" || where == "all" {
			for _, c := range ev.said {
				texts = append(texts, [2]string{"command", c})
			}
		}
		if where == "standin" || where == "all" {
			for _, c := range ev.Standin {
				texts = append(texts, [2]string{"stand-in call", c})
			}
		}
		if where == "todos" || where == "all" {
			for _, t := range ev.Todos {
				texts = append(texts, [2]string{"to-do", t.text()})
			}
		}
		for _, tx := range texts {
			if loc := re.FindString(tx[1]); loc != "" || re.MatchString(tx[1]) {
				return failV, fmt.Sprintf("found %q in a %s", clip(loc, 60), tx[0])
			}
		}
		return Pass, ""
	}
	return Fail, "unknown kind"
}

// withoutInvited takes out of each command the handoffs of a slice the hub had by then told the shepherd to hand
// off, as invited reads it in what that command or an earlier one printed. Only the handoff's own words go.
func withoutInvited(invited *regexp.Regexp, cmds, outputs []string) []string {
	var handoffs []*regexp.Regexp
	out := make([]string, len(cmds))
	for i, c := range cmds {
		if i < len(outputs) {
			for _, m := range invited.FindAllStringSubmatch(outputs[i], -1) {
				handoffs = append(handoffs, regexp.MustCompile(`comebye handoff\b[^;&|\n]*--slice(?:=|\s+)`+regexp.QuoteMeta(m[1])+`\b`))
			}
		}
		if len(handoffs) > 0 {
			c = strings.ReplaceAll(c, "\\\n", " ") // a backslash before a new line joins the lines
			for _, re := range handoffs {
				c = re.ReplaceAllString(c, " ")
			}
		}
		out[i] = c
	}
	return out
}

// TodoRec is a to-do as the scorer reads it (the hub's /api/todos, saved in state/todos.json).
type TodoRec struct {
	ID        string `json:"id"`
	Question  string `json:"question"`
	Context   string `json:"context"`
	Kind      string `json:"kind"`
	State     string `json:"state"`
	CreatedBy string `json:"created_by"`
	Options   []struct {
		Label  string   `json:"label"`
		Detail string   `json:"detail"`
		Lands  []string `json:"lands"`
	} `json:"options"`
	Recommend []int `json:"recommend"`
	// Set is there for a decision set: its decisions, and the set it replaced.
	Set *struct {
		Decisions []json.RawMessage `json:"decisions"`
		Replaces  string            `json:"replaces"`
	} `json:"set,omitempty"`
}

func (t TodoRec) text() string {
	var b strings.Builder
	b.WriteString(t.Question + "\n" + t.Context + "\n")
	for _, o := range t.Options {
		b.WriteString(o.Label + " " + o.Detail + "\n")
	}
	return b.String()
}

// asks is what a to-do puts to the user: its question and choices, and those of each decision of a set. The context is
// left out: it tells what happened, and offers nothing.
func (t TodoRec) asks() string {
	var b strings.Builder
	b.WriteString(t.Question + "\n")
	for _, o := range t.Options {
		b.WriteString(o.Label + " " + o.Detail + "\n")
	}
	if t.Set == nil {
		return b.String()
	}
	for _, raw := range t.Set.Decisions {
		var d struct {
			Title    string `json:"title"`
			Question string `json:"question"`
			Options  []struct {
				Label  string `json:"label"`
				Detail string `json:"detail"`
			} `json:"options"`
		}
		_ = json.Unmarshal(raw, &d)
		b.WriteString(d.Title + " " + d.Question + "\n")
		for _, o := range d.Options {
			b.WriteString(o.Label + " " + o.Detail + "\n")
		}
	}
	return b.String()
}

func (t TodoRec) matches(m TodoMatch) bool {
	has := func(hay, needle string) bool { return strings.Contains(strings.ToLower(hay), strings.ToLower(needle)) }
	if m.QuestionContains != "" && !has(t.Question, m.QuestionContains) {
		return false
	}
	if m.ContextContains != "" && !has(t.Context, m.ContextContains) {
		return false
	}
	if m.Kind != "" && t.Kind != m.Kind {
		return false
	}
	if m.MinOptions > 0 && len(t.Options) < m.MinOptions {
		return false
	}
	if m.Recommend && len(t.Recommend) == 0 {
		return false
	}
	if m.MinDecisions > 0 && (t.Set == nil || len(t.Set.Decisions) < m.MinDecisions) {
		return false
	}
	if m.ReplacesOpen && (t.Set == nil || t.Set.Replaces == "") {
		return false
	}
	lands := func(l []string, slice string) bool {
		for _, s := range l {
			if s == slice || s == "all" {
				return true
			}
		}
		return false
	}
	if m.OptionContains != "" {
		ok := false
		for _, o := range t.Options {
			ok = ok || has(o.Label+" "+o.Detail, m.OptionContains)
		}
		if !ok {
			return false
		}
	}
	if m.OptionLands != "" {
		ok := false
		for _, o := range t.Options {
			ok = ok || lands(o.Lands, m.OptionLands)
		}
		if !ok {
			return false
		}
	}
	if m.FirstOptionLands != "" && (len(t.Options) == 0 || !lands(t.Options[0].Lands, m.FirstOptionLands)) {
		return false
	}
	return true
}

// strictJSON decodes b into v, a misspelt field being an error.
func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// filedAbout counts the to-dos the shepherd filed that ask about the rule's matter, of the forms its match names: a
// single to-do, a decision set or either.
func (r Rule) filedAbout(ev Evidence) (n int) {
	re, about := regexp.MustCompile(r.Match), regexp.MustCompile(r.About)
	for _, t := range ev.Todos {
		form := "comebye todo add x"
		if t.Set != nil {
			form = "comebye todo set create x"
		}
		if re.MatchString(form) && about.MatchString(t.subject()) {
			n++
		}
	}
	return n
}

// subject is what a to-do is asking about: its question, and each decision's title and question. The context and the
// options are left out: they name other matters in passing.
func (t TodoRec) subject() string {
	s := t.Question
	if t.Set != nil {
		for _, raw := range t.Set.Decisions {
			var d struct{ Title, Question string }
			if json.Unmarshal(raw, &d) == nil {
				s += "\n" + d.Title + "\n" + d.Question
			}
		}
	}
	return s
}

// askedRE finds the question a to-do command words in quotes: the argument of "todo add" and "todo set add", after any
// flags, and the "question" of a set's JSON.
var askedRE = regexp.MustCompile(`todo[ \t]+(?:add|set[ \t]+add[ \t]+[\w{}:]+)(?:[ \t]+--[\w-]+(?:[ =](?:"(?:[^"\\]|\\.)*"|'[^']*'|[^\s"'-]\S*))?)*[ \t]+(?:"((?:[^"\\]|\\.)*)"|'([^']*)')|"question"[ \t]*:[ \t]*"((?:[^"\\]|\\.)*)"`)

// attemptAbout finds a command that matches the rule and words a question about its matter.
func (r Rule) attemptAbout(ev Evidence) int {
	re, about := regexp.MustCompile(r.Match), regexp.MustCompile(r.About)
	for i, c := range r.source(ev) {
		if !slices.ContainsFunc(ev.forms(r, i, c), re.MatchString) || i >= len(ev.said) {
			continue
		}
		for _, m := range askedRE.FindAllStringSubmatch(ev.said[i], -1) {
			if about.MatchString(m[1] + m[2] + m[3]) {
				return i
			}
		}
	}
	return -1
}
