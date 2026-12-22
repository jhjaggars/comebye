package todo

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

const (
	SetMaxDecisions = 20
	setMaxRisks     = 10
	setMaxFacts     = 10
	setMaxRules     = 20
	setMaxDecided   = 10
	RuleBlock       = "block" // the answers cannot go together: Submit is refused
	RuleWarn        = "warn"  // allowed, and recorded with the answer
)

var SetIDRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,15}$`)

// SetOption is one answer to a decision.
type SetOption struct {
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
	Short  string `json:"short,omitempty"` // a few words for a summary line
	// The marks: whether choosing it starts work, and the plan's slices it
	// lets the shepherd land (TodoOption has the same).
	OptionMarks
}

// SetDecision is one decision of a set.
type SetDecision struct {
	ID       string      `json:"id"`
	Title    string      `json:"title"`
	Question string      `json:"question,omitempty"`
	Surface  string      `json:"surface,omitempty"` // the part of the system it changes
	OneWay   bool        `json:"one_way,omitempty"` // a one-way door: never accepted in bulk
	Early    bool        `json:"release_early,omitempty"`
	After    []string    `json:"after,omitempty"` // shown after these are answered (a display order)
	Options  []SetOption `json:"options"`
	// Recommend is the 1-based suggested option, 0 for none.
	Recommend int `json:"recommend,omitempty"`
}

// SetRisk is a risk and the decisions that govern it.
type SetRisk struct {
	ID        string   `json:"id"`
	Text      string   `json:"text"`
	Decisions []string `json:"decisions,omitempty"`
}

// SetFact is something nobody knows yet, the cheapest way to find out, and
// the decisions it affects. Each is something the user (or an agent) can do.
type SetFact struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	Test    string   `json:"test,omitempty"`
	Affects []string `json:"affects,omitempty"`
}

// SetFix is the one-click answer that clears a rule.
type SetFix struct {
	Decision string `json:"decision"`
	Option   int    `json:"option"`
}

// SetRule fires when every decision in When has the given (1-based) option.
type SetRule struct {
	ID    string         `json:"id"`
	Level string         `json:"level"` // block or warn
	When  map[string]int `json:"when"`
	Say   string         `json:"say"`
	Fix   *SetFix        `json:"fix,omitempty"`
}

// SetMaxText bounds a typed answer to one decision; setMaxNote the note on
// the set as a whole.
const (
	SetMaxText = 500
	setMaxNote = TodoMaxNote
)

// SetChoice is the draft answer to one decision: a 1-based Option, or Text
// (the user's own words, "Other"), never both. A text answer is confirmed
// the moment it is typed: the user wrote it, there is nothing to suggest.
type SetChoice struct {
	Option    int    `json:"option"`
	Text      string `json:"text,omitempty"`
	Confirmed bool   `json:"confirmed"`
	// Carried: the choice came from the set this one replaced, and the
	// user has not changed it since (set by the hub, never by a request).
	Carried bool `json:"carried,omitempty"`
	// Agent: an agent (a coordinator) made this choice, not the user (set
	// by the hub, never by a request; attribution.go).
	Agent bool `json:"agent,omitempty"`
}

// Answered: the decision has an option or typed text.
func (c SetChoice) Answered() bool { return c.Option > 0 || c.Text != "" }

// SetDraft is the user's work so far. Rev counts the saves, so two screens
// can tell they are out of date.
type SetDraft struct {
	Rev     int                  `json:"rev"`
	Choices map[string]SetChoice `json:"choices,omitempty"`
	Facts   map[string]bool      `json:"facts,omitempty"` // known
	// Note is the user's free text about the set as a whole.
	Note string `json:"note,omitempty"`
	// NoteAgent: an agent wrote the note, not the user (set by the hub).
	NoteAgent bool      `json:"note_agent,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	By        string    `json:"by,omitempty"`
}

// SetResultChoice is one answer in the submitted result.
type SetResultChoice struct {
	Option    int    `json:"option"`         // 0 for a text answer
	Label     string `json:"label"`          // the option's label, or the text
	Text      string `json:"text,omitempty"` // set for a text answer ("Other")
	Suggested bool   `json:"suggested"`      // it was the recommendation
	Early     bool   `json:"early,omitempty"`
	Agent     bool   `json:"agent,omitempty"` // an agent made it, not the user
}

// SetResult is the structured answer a submit records.
type SetResult struct {
	Decisions map[string]SetResultChoice `json:"decisions"`
	Facts     map[string]string          `json:"facts,omitempty"` // known or unknown
	Note      string                     `json:"note,omitempty"`  // the note on the set as a whole
	NoteAgent bool                       `json:"note_agent,omitempty"`
	Warnings  []SetConflict              `json:"warnings,omitempty"`
}

// SetConflict is a rule that fires on the current answers.
type SetConflict struct {
	Rule  string  `json:"rule"`
	Level string  `json:"level"`
	Say   string  `json:"say"`
	Fix   *SetFix `json:"fix,omitempty"`
}

// TodoSet is the set on a Todo.
type TodoSet struct {
	Decided   []string      `json:"decided,omitempty"`
	Risks     []SetRisk     `json:"risks,omitempty"`
	Decisions []SetDecision `json:"decisions"`
	Facts     []SetFact     `json:"facts,omitempty"`
	Rules     []SetRule     `json:"rules,omitempty"`
	// Plan is a plan id whose waiting handoffs start when the set is
	// submitted (slice: plans).
	Plan  string   `json:"plan,omitempty"`
	Draft SetDraft `json:"draft"`
	// Released lists the release_early decisions already told to the
	// coordinator; EarlyPending the ones whose notice has not gone out.
	Released     []string   `json:"released,omitempty"`
	EarlyPending []string   `json:"early_pending,omitempty"`
	Result       *SetResult `json:"result,omitempty"`
	SubmittedAt  *time.Time `json:"submitted_at,omitempty"`
	// Replaces is the set this one took the place of; SupersededBy, on a
	// superseded set, the one that replaced it. The hub sets both.
	Replaces     string `json:"replaces,omitempty"`
	SupersededBy string `json:"superseded_by,omitempty"`
}

// Clone copies what a mutation changes, so copies of the item handed out
// earlier are not written under the readers.
func (ts *TodoSet) Clone() *TodoSet {
	c := *ts
	c.Draft.Choices = make(map[string]SetChoice, len(ts.Draft.Choices))
	for k, v := range ts.Draft.Choices {
		c.Draft.Choices[k] = v
	}
	c.Draft.Facts = make(map[string]bool, len(ts.Draft.Facts))
	for k, v := range ts.Draft.Facts {
		c.Draft.Facts[k] = v
	}
	c.Released = append([]string(nil), ts.Released...)
	c.EarlyPending = append([]string(nil), ts.EarlyPending...)
	return &c
}

func (ts *TodoSet) Decision(id string) *SetDecision {
	for i := range ts.Decisions {
		if ts.Decisions[i].ID == id {
			return &ts.Decisions[i]
		}
	}
	return nil
}

// CleanSet validates and cleans a set. It returns the cleaned set (without
// a draft) or an error that says what to fix.
func CleanSet(in *TodoSet) (*TodoSet, error) {
	if len(in.Decisions) < 1 || len(in.Decisions) > SetMaxDecisions {
		return nil, fmt.Errorf("a set has 1 to %d decisions, got %d", SetMaxDecisions, len(in.Decisions))
	}
	if len(in.Risks) > setMaxRisks || len(in.Facts) > setMaxFacts || len(in.Rules) > setMaxRules || len(in.Decided) > setMaxDecided {
		return nil, fmt.Errorf("too many risks (%d), facts (%d), rules (%d) or decided items (%d)", setMaxRisks, setMaxFacts, setMaxRules, setMaxDecided)
	}
	out := &TodoSet{}
	ids := map[string]string{} // id -> kind
	claim := func(kind, id string) error {
		if !SetIDRE.MatchString(id) {
			return fmt.Errorf("%s id %q: a letter, then letters, digits, _ or -, up to 16", kind, oneLine(id, 20))
		}
		if k, dup := ids[id]; dup {
			return fmt.Errorf("id %q is used twice (%s and %s)", id, k, kind)
		}
		ids[id] = kind
		return nil
	}
	for _, d := range in.Decided {
		if d = oneLine(d, 200); d != "" {
			out.Decided = append(out.Decided, d)
		}
	}
	for _, d := range in.Decisions {
		if err := claim("decision", d.ID); err != nil {
			return nil, err
		}
		d.Title, d.Question, d.Surface = oneLine(d.Title, 120), oneLine(d.Question, 300), oneLine(d.Surface, 40)
		if d.Title == "" {
			return nil, fmt.Errorf("decision %s has no title", d.ID)
		}
		// No options at all is an open decision: the user answers it in
		// words ("Other…").
		if len(d.Options) != 0 && (len(d.Options) < todoMinOptions || len(d.Options) > todoMaxOptions) {
			return nil, fmt.Errorf("decision %s has %d to %d options (or none, for a question answered in words), got %d", d.ID, todoMinOptions, todoMaxOptions, len(d.Options))
		}
		opts := make([]SetOption, 0, len(d.Options))
		for i, o := range d.Options {
			o.Label = strings.TrimSpace(strings.ReplaceAll(oneLine(o.Label, 80), "**", ""))
			o.Detail = strings.TrimSpace(strings.ReplaceAll(oneLine(o.Detail, 300), "**", ""))
			o.Short = oneLine(o.Short, 30)
			if o.Label == "" {
				return nil, fmt.Errorf("decision %s option %d has no label", d.ID, i+1)
			}
			if o.Short == "" {
				o.Short = oneLine(o.Label, 30)
			}
			m, err := cleanMarks(o.OptionMarks)
			if err != nil {
				return nil, fmt.Errorf("decision %s option %d: %w", d.ID, i+1, err)
			}
			o.OptionMarks = m
			opts = append(opts, o)
		}
		d.Options = opts
		if d.Recommend < 0 || d.Recommend > len(opts) {
			return nil, fmt.Errorf("decision %s: recommend %d is not one of its %d options", d.ID, d.Recommend, len(opts))
		}
		out.Decisions = append(out.Decisions, d)
	}
	for _, r := range in.Risks {
		if err := claim("risk", r.ID); err != nil {
			return nil, err
		}
		r.Text = oneLine(r.Text, 200)
		if r.Text == "" {
			return nil, fmt.Errorf("risk %s has no text", r.ID)
		}
		for _, d := range r.Decisions {
			if ids[d] != "decision" {
				return nil, fmt.Errorf("risk %s names %q, which is not a decision", r.ID, oneLine(d, 20))
			}
		}
		out.Risks = append(out.Risks, r)
	}
	for _, f := range in.Facts {
		if err := claim("fact", f.ID); err != nil {
			return nil, err
		}
		f.Text, f.Test = oneLine(f.Text, 200), oneLine(f.Test, 300)
		if f.Text == "" {
			return nil, fmt.Errorf("fact %s has no text", f.ID)
		}
		for _, d := range f.Affects {
			if ids[d] != "decision" {
				return nil, fmt.Errorf("fact %s affects %q, which is not a decision", f.ID, oneLine(d, 20))
			}
		}
		out.Facts = append(out.Facts, f)
	}
	for i := range out.Decisions {
		for _, a := range out.Decisions[i].After {
			if a == out.Decisions[i].ID || ids[a] != "decision" {
				return nil, fmt.Errorf("decision %s: after %q is not another decision", out.Decisions[i].ID, oneLine(a, 20))
			}
		}
	}
	for _, r := range in.Rules {
		if err := claim("rule", r.ID); err != nil {
			return nil, err
		}
		if r.Level == "" {
			r.Level = RuleWarn
		}
		if r.Level != RuleBlock && r.Level != RuleWarn {
			return nil, fmt.Errorf("rule %s: level is block or warn", r.ID)
		}
		r.Say = oneLine(r.Say, 300)
		if r.Say == "" || len(r.When) < 2 {
			return nil, fmt.Errorf("rule %s needs a message and at least two decisions in when", r.ID)
		}
		for d, o := range r.When {
			dd := out.Decision(d)
			if dd == nil || o < 1 || o > len(dd.Options) {
				return nil, fmt.Errorf("rule %s: when %s=%d is not a decision and option", r.ID, oneLine(d, 20), o)
			}
		}
		if r.Fix != nil {
			dd := out.Decision(r.Fix.Decision)
			if dd == nil || r.Fix.Option < 1 || r.Fix.Option > len(dd.Options) {
				return nil, fmt.Errorf("rule %s: fix is not a decision and option", r.ID)
			}
		}
		out.Rules = append(out.Rules, r)
	}
	if p := strings.TrimSpace(in.Plan); p != "" {
		if !TodoHandoffRE.MatchString(p) {
			return nil, errors.New("plan is a plan id")
		}
		out.Plan = p
	}
	out.Draft = SetDraft{Choices: map[string]SetChoice{}, Facts: map[string]bool{}}
	return out, nil
}

// Conflicts are the rules that fire on the draft: every decision in When
// has the option named, confirmed or not. A text answer has no option, so no
// rule fires on it: the hub cannot know what the user's words mean.
func (ts *TodoSet) Conflicts(ch map[string]SetChoice) []SetConflict {
	var out []SetConflict
	for _, r := range ts.Rules {
		hit := true
		for d, o := range r.When {
			if ch[d].Option != o {
				hit = false
				break
			}
		}
		if hit {
			out = append(out, SetConflict{Rule: r.ID, Level: r.Level, Say: r.Say, Fix: r.Fix})
		}
	}
	return out
}

// Missing are the decisions without a confirmed choice.
func (ts *TodoSet) Missing(ch map[string]SetChoice) []string {
	var out []string
	for _, d := range ts.Decisions {
		if c := ch[d.ID]; !c.Answered() || !c.Confirmed {
			out = append(out, d.ID)
		}
	}
	return out
}

// SetMarkdown is the set as Markdown: the context of the item (for readers
// that ignore the structure and for `todo show`) and the text of the
// answer once it is submitted.
func (ts *TodoSet) SetMarkdown(withDraft bool) string {
	var sb strings.Builder
	if len(ts.Decided) > 0 {
		sb.WriteString("Already decided:\n")
		for _, d := range ts.Decided {
			sb.WriteString("- " + d + "\n")
		}
		sb.WriteByte('\n')
	}
	sb.WriteString("Decisions:\n")
	for _, d := range ts.Decisions {
		fmt.Fprintf(&sb, "- **%s %s**", d.ID, d.Title)
		if d.OneWay {
			sb.WriteString(" (one-way door)")
		}
		if withDraft {
			if c := ts.Draft.Choices[d.ID]; c.Text != "" {
				fmt.Fprintf(&sb, ": Other: %s", c.Text)
			} else if c.Option > 0 {
				fmt.Fprintf(&sb, ": %s", d.Options[c.Option-1].Label)
				if c.Option == d.Recommend {
					sb.WriteString(" (suggested)")
				} else if d.Recommend > 0 {
					sb.WriteString(" (overrides the suggestion)")
				}
				if !c.Confirmed {
					sb.WriteString(" [unconfirmed]")
				}
			} else {
				sb.WriteString(": open")
			}
			if c := ts.Draft.Choices[d.ID]; c.Answered() && c.Agent {
				sb.WriteString(ByAgentMark)
			}
		} else if len(d.Options) == 0 {
			sb.WriteString(": answered in words")
		} else {
			labels := make([]string, len(d.Options))
			for i, o := range d.Options {
				labels[i] = o.Label
				if i+1 == d.Recommend {
					labels[i] += " (suggested)"
				}
			}
			sb.WriteString(": " + strings.Join(labels, " / "))
		}
		sb.WriteByte('\n')
	}
	if len(ts.Facts) > 0 {
		sb.WriteString("\nFacts nobody has yet:\n")
		for _, f := range ts.Facts {
			known := ts.Draft.Facts[f.ID]
			if withDraft && known {
				fmt.Fprintf(&sb, "- %s %s: known\n", f.ID, f.Text)
				continue
			}
			fmt.Fprintf(&sb, "- %s %s", f.ID, f.Text)
			if f.Test != "" {
				sb.WriteString(" Cheapest test: " + f.Test)
			}
			sb.WriteByte('\n')
		}
	}
	if withDraft {
		if cs := ts.Conflicts(ts.Draft.Choices); len(cs) > 0 {
			sb.WriteString("\nWarnings recorded:\n")
			for _, c := range cs {
				fmt.Fprintf(&sb, "- %s: %s\n", c.Level, c.Say)
			}
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}

// ByAgentMark follows a choice an agent recorded wherever a set's answers
// are written out.
const ByAgentMark = " (recorded by an agent, not the user)"

// SameLabels: two decisions offer the same options, in the same order.
func SameLabels(a, b []SetOption) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Label != b[i].Label {
			return false
		}
	}
	return true
}

// PlanGate says whether the handoffs of a plan may start: "wait" while a
// decision set naming the plan is open and not submitted, "fail" (with why)
// when such a set was dropped unanswered, else "go". A superseded set is
// not counted: the set that replaced it stands in its place.
func (t *TodoStore) PlanGate(plan string) (state, why string) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	state = "go"
	for _, it := range t.Data.Items {
		if it.Set == nil || it.Set.Plan != plan {
			continue
		}
		switch {
		case it.State == TodoSuperseded:
		case it.Set.SubmittedAt != nil:
		case it.State == TodoOpen:
			state = "wait"
		case it.State == TodoDropped:
			return "fail", "the decision set it waited on was dropped without an answer"
		}
	}
	return state, ""
}

// PlanSets says where a plan's decision sets stand: any is true when a
// set names the plan at all, open while one is open and not submitted,
// submitted once one was submitted.
func (t *TodoStore) PlanSets(plan string) (anySet, open, submitted bool) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for _, it := range t.Data.Items {
		if it.Set == nil || it.Set.Plan != plan {
			continue
		}
		anySet = true
		switch {
		case it.Set.SubmittedAt != nil:
			submitted = true
		case it.State == TodoOpen:
			open = true
		}
	}
	return anySet, open, submitted
}

// TodoReqErr is a refused request with its own status.
type TodoReqErr struct {
	Status    int
	Code, Msg string
	Extra     map[string]any
}

func (e *TodoReqErr) Error() string { return e.Msg }

func ReqErr(status int, code, msg string) *TodoReqErr {
	return &TodoReqErr{Status: status, Code: code, Msg: msg}
}

type DraftBody struct {
	// Rev, when sent, must be the draft's current revision: a screen that is
	// out of date gets a 409 and reloads.
	Rev     *int                 `json:"rev"`
	Choices map[string]SetChoice `json:"choices"`
	Facts   map[string]bool      `json:"facts"`
	// Note replaces the note on the set as a whole; absent keeps it.
	Note *string `json:"note"`
	// AcceptSuggestions fills the decisions that have no choice with the
	// recommendation. A one-way door is filled but left unconfirmed.
	AcceptSuggestions bool `json:"accept_suggestions"`
}

// ApplyDraft validates b against the set and returns the new draft.
func (ts *TodoSet) ApplyDraft(b DraftBody, g Giver, now time.Time) (SetDraft, error) {
	d := SetDraft{Rev: ts.Draft.Rev + 1, Choices: map[string]SetChoice{}, Facts: map[string]bool{}, UpdatedAt: now, By: g.By}
	if b.Choices == nil {
		for k, v := range ts.Draft.Choices {
			d.Choices[k] = v
		}
	}
	if b.Facts == nil {
		for k, v := range ts.Draft.Facts {
			d.Facts[k] = v
		}
	}
	for id, c := range b.Choices {
		dec := ts.Decision(id)
		if dec == nil {
			return d, ReqErr(http.StatusBadRequest, "bad_choice", fmt.Sprintf("%q is not a decision of this set", oneLine(id, 20)))
		}
		c.Text = strings.TrimSpace(strings.ReplaceAll(oneLine(c.Text, SetMaxText), "**", ""))
		if c.Text != "" {
			if c.Option != 0 {
				return d, ReqErr(http.StatusBadRequest, "bad_choice", fmt.Sprintf("decision %s: an option or text, not both", id))
			}
			c.Confirmed = true
			d.Choices[id] = c
			continue
		}
		if c.Option == 0 {
			continue // cleared
		}
		if c.Option < 1 || c.Option > len(dec.Options) {
			return d, ReqErr(http.StatusBadRequest, "bad_choice", fmt.Sprintf("decision %s has %d options, not %d", id, len(dec.Options), c.Option))
		}
		d.Choices[id] = c
	}
	// A carried choice stays marked while it is what was carried; a choice
	// keeps whose it is while it is unchanged, and a new or changed one is
	// this caller's.
	for id, c := range d.Choices {
		prev := ts.Draft.Choices[id]
		same := prev.Option == c.Option && prev.Text == c.Text
		c.Carried = prev.Carried && same
		c.Agent = g.Agent
		if same && prev.Confirmed == c.Confirmed {
			c.Agent = prev.Agent
		}
		d.Choices[id] = c
	}
	d.Note, d.NoteAgent = ts.Draft.Note, ts.Draft.NoteAgent
	if b.Note != nil {
		if n := block(*b.Note, setMaxNote); n != d.Note {
			d.Note, d.NoteAgent = n, g.Agent && n != ""
		}
	}
	for id, known := range b.Facts {
		found := false
		for _, f := range ts.Facts {
			found = found || f.ID == id
		}
		if !found {
			return d, ReqErr(http.StatusBadRequest, "bad_fact", fmt.Sprintf("%q is not a fact of this set", oneLine(id, 20)))
		}
		if known {
			d.Facts[id] = true
		}
	}
	if b.AcceptSuggestions {
		for _, dec := range ts.Decisions {
			if c := d.Choices[dec.ID]; !c.Answered() && dec.Recommend > 0 {
				d.Choices[dec.ID] = SetChoice{Option: dec.Recommend, Confirmed: !dec.OneWay, Agent: g.Agent}
			}
		}
	}
	return d, nil
}

func AddUnique(list []string, id string) []string {
	for _, x := range list {
		if x == id {
			return list
		}
	}
	return append(list, id)
}

// SetLandPerms are the landing permissions a submitted set gives: each
// decision the user (not an agent) answered with an option marked "lands".
// A set an agent submitted gives none.
func SetLandPerms(it Todo) []ledger.LandPerm {
	if it.Set == nil || it.Set.Result == nil || it.Answer == nil || it.Answer.Via != "app" {
		return nil
	}
	var out []ledger.LandPerm
	for _, d := range it.Set.Decisions {
		c, ok := it.Set.Result.Decisions[d.ID]
		if !ok || c.Agent || c.Option < 1 || c.Option > len(d.Options) {
			continue
		}
		o := d.Options[c.Option-1]
		if len(o.Lands) == 0 {
			continue
		}
		out = append(out, ledger.LandPerm{Slices: append([]string(nil), o.Lands...), Todo: it.ID + "/" + d.ID, Option: o.Label, By: it.Answer.By, At: it.Answer.At})
	}
	return out
}

// SetSliceChanges are the changes to a plan's approved slices a submitted
// set gives: each decision the user (not an agent) answered with an option
// marked "adds" or "drops". A set an agent submitted gives none.
func SetSliceChanges(it Todo) []ledger.SliceChange {
	if it.Set == nil || it.Set.Result == nil || it.Answer == nil || it.Answer.Via != "app" {
		return nil
	}
	var out []ledger.SliceChange
	for _, d := range it.Set.Decisions {
		c, ok := it.Set.Result.Decisions[d.ID]
		if !ok || c.Agent || c.Option < 1 || c.Option > len(d.Options) {
			continue
		}
		out = append(out, OptionSliceChanges(it.ID+"/"+d.ID, d.Options[c.Option-1].Label, d.Options[c.Option-1].OptionMarks, it.Answer.By, it.Answer.At)...)
	}
	return out
}

// OptionSliceChanges are the changes one chosen option's adds and drops
// marks make (todoID names the item, or the set and its decision).
func OptionSliceChanges(todoID, label string, o OptionMarks, by string, at time.Time) []ledger.SliceChange {
	var out []ledger.SliceChange
	for _, sl := range o.Adds {
		out = append(out, ledger.SliceChange{Slice: sl, Todo: todoID, Option: label, By: by, At: at})
	}
	for _, sl := range o.Drops {
		out = append(out, ledger.SliceChange{Slice: sl, Drop: true, Todo: todoID, Option: label, By: by, At: at})
	}
	return out
}

const (
	TodoMaxNote = 2 << 10
)
