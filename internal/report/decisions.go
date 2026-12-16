package report

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/jhjaggars/comebye/internal/vocab"
)

// A report's "Decisions for the user" section lists what only the user can
// decide, one top-level bullet (or numbered line, "1. Question?" at the
// left margin) each:
//
//	## Decisions for the user
//	1. Which key should the service use?
//	   1. Mint a key - fresh, rotates
//	   2. Reuse the old key
//	   Recommend: 2
//
// or the single word "None.". The section ends at the next heading of any
// level. A question asked in prose and followed by a plain numbered list of
// its choices is one decision, not one per choice. A section whose prose
// says the worker filed its questions itself ("Filed as decision set t….")
// lists those ids in FiledIDs and no decisions.
//
// A decision that mentions a to-do id is returned with the id in ItemIDs,
// never dropped here: only the hub knows whether that item is the worker's
// own open question (skip it) or one it asks about ("Should we reopen
// t0123456789?", file it).

// Option is one choice of a decision.
type Option struct{ Label, Detail string }

// Decision is one parsed decision.
type Decision struct {
	Question string
	Notes    []string // nested lines that are neither choices nor a recommendation
	Options  []Option
	Rec      []int
	RawNest  []string // the nested lines as written
	// ItemIDs are the to-do ids the decision mentions, in order.
	ItemIDs []string

	num      int    // the number of a numbered item ("2." is 2); 0 for a bullet
	lead     string // the prose just before the item, since the last item
	afterRec []int  // a "Recommend: N" line at the margin after the item
}

// DecisionSection is what Decisions found.
type DecisionSection struct {
	// Found: the report has the section.
	Found bool
	// None: it says there is nothing to decide ("None.", or nothing but
	// "None"-like lines).
	None bool
	// Unparsed: it has content (or is empty) but no readable decision.
	Unparsed bool
	// Items are the decisions, in order.
	Items []Decision
	// FiledIDs are the ids the section's prose says the worker filed
	// itself ("Filed as decision set t…."); Items is empty then.
	FiledIDs []string
	// Raw is the section's text (to its first nested heading), trimmed.
	Raw string
	// At is the line of the section's heading, counted from 0.
	At int
}

// Asks says whether the section asks the user something: it has content
// that is not "None.". The hub files it (or points the coordinator at it),
// so nobody else needs to.
func (d DecisionSection) Asks() bool { return d.Found && !d.None && d.Raw != "" }

// nonePhrase is the opening words of a section that says there is nothing
// to decide: "None", "None needed", "Nothing to decide", "No decisions
// needed", "N/A".
const nonePhrase = `(none(?:\s+(?:needed|required|new))?|nothing(?:\s+(?:to\s+decide|needed|required|for\s+you(?:\s+to\s+decide)?))?|no\s+decisions?(?:\s+(?:needed|required|for\s+(?:the\s+)?user))?|n/a)`

var (
	bulletRE = regexp.MustCompile(`^(?:[-*+]|\d{1,2}[.)])\s+(.*\S.*)$`)
	nestedRE = regexp.MustCompile(`^(?:\s{2,}|\t)(\S.*)$`)
	optionRE = regexp.MustCompile(`^(\d{1,2})[.)]\s+(.*\S.*)$`)
	// RecRE reads a recommendation line: "Recommend: 2", "My
	// recommendation: ok 1+3".
	recRE  = regexp.MustCompile(`(?i)^(?:my\s+)?recommend(?:ation|ed)?\s*[:=-]?\s*(?:is\s+)?(?:ok\s+|option\s+)?(\d+(?:\s*(?:\+|,|&|and)\s*\d+)*)\s*\.?\s*$`)
	noneRE = regexp.MustCompile(`(?i)^` + nonePhrase + `\b[\s.!]*$`)
	// noneLeadRE matches a line whose first sentence says there is nothing
	// to decide, whatever follows ("None. All are decided (t8fa20f7215).").
	noneLeadRE  = regexp.MustCompile(`(?i)^` + nonePhrase + `\s*(?:[.!]|[,;:\x{2013}\x{2014}-]\s|$)`)
	itemIDRE    = regexp.MustCompile(`\b` + vocab.TodoIDPattern + `\b`)
	boldLabelRE = regexp.MustCompile(`^\*\*([^*]+)\*\*\s*[-–—:]?\s*(.*)$`)
	filedRE     = regexp.MustCompile(`(?i)\bfiled\b`)
	leadRecRE   = regexp.MustCompile(`(?i)\b(?:my\s+)?recommend(?:ation|ed)?\s*[:=]\s*([^)\n;]+)`)
	numRE       = regexp.MustCompile(`\d+`)
)

// ItemIDs are the to-do ids (t + 10 hex digits) in s.
func ItemIDs(s string) []string { return itemIDRE.FindAllString(s, -1) }

// SaysNone says whether a section's first line opens with "None" (or the
// like) as its first sentence, whatever follows.
func SaysNone(body string) bool {
	for _, l := range strings.Split(body, "\n") {
		if t := noneText(l); t != "" {
			return !isFence(l) && noneLeadRE.MatchString(t)
		}
	}
	return false
}

// noneText is a line as the none check reads it: without a bullet or
// number marker and without bold or italic marks.
func noneText(l string) string {
	t := strings.TrimSpace(l)
	if m := bulletRE.FindStringSubmatch(t); m != nil {
		t = m[1]
	}
	return strings.Trim(strings.TrimSpace(t), "*_ ")
}

// Decisions reads the text's "Decisions for the user" section (the first,
// at any heading level).
func Decisions(text string) DecisionSection {
	s, ok := Parse(text).Find(DecisionsFor)
	if !ok {
		return DecisionSection{}
	}
	sec := s.Own()
	out := DecisionSection{Found: true, At: s.At, Raw: strings.TrimSpace(strings.Join(sec, "\n"))}
	if out.Raw == "" {
		out.Unparsed = true
		return out
	}
	if SaysNone(out.Raw) {
		out.None = true
		return out
	}
	if ids := sectionFiledIDs(sec); len(ids) > 0 {
		out.FiledIDs = ids
		return out
	}
	var ds []Decision
	var cur *Decision
	var prose []string // unindented lines that are not bullets, since the last bullet
	flush := func() {
		if cur != nil {
			ds = append(ds, *cur)
			cur = nil
		}
	}
	fence := false
	other := 0 // lines outside any bullet, besides "None."
	for _, l := range sec {
		if isFence(l) || fence {
			if isFence(l) {
				fence = !fence
			}
			if cur != nil {
				cur.Notes = append(cur.Notes, l)
				cur.RawNest = append(cur.RawNest, l)
			}
			continue
		}
		if strings.TrimSpace(l) == "" {
			continue
		}
		top := !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t")
		if m := bulletRE.FindStringSubmatch(l); m != nil && top && strings.TrimSpace(m[1]) != "" {
			flush()
			if noneRE.MatchString(noneText(l)) {
				continue // "- None." is no decision
			}
			cur = &Decision{Question: strings.TrimSpace(m[1]), lead: strings.Join(prose, " ")}
			if o := optionRE.FindStringSubmatch(strings.TrimSpace(l)); o != nil {
				cur.num, _ = strconv.Atoi(o[1])
			}
			prose = nil
			continue
		}
		if cur != nil {
			if m := nestedRE.FindStringSubmatch(l); m != nil {
				t := strings.TrimSpace(m[1])
				cur.RawNest = append(cur.RawNest, t)
				if o := optionRE.FindStringSubmatch(t); o != nil {
					cur.Options = append(cur.Options, SplitOption(o[2]))
				} else if r := recRE.FindStringSubmatch(strings.Trim(t, "*_ ")); r != nil {
					cur.Rec = recNumbers(r[1])
				} else {
					cur.Notes = append(cur.Notes, t)
				}
				continue
			}
			if r := recRE.FindStringSubmatch(strings.Trim(strings.TrimSpace(l), "*_ ")); r != nil {
				// "Recommend: 2" at the margin, after a list of choices.
				cur.afterRec = recNumbers(r[1])
				continue
			}
		}
		if top {
			prose = append(prose, strings.TrimSpace(l))
		}
		if !noneRE.MatchString(noneText(l)) {
			other++
		}
	}
	flush()
	ds = mergeQuestionOptions(ds)
	for i := range ds {
		ds[i].ItemIDs = ItemIDs(ds[i].Question + " " + strings.Join(ds[i].RawNest, " "))
	}
	switch {
	case len(ds) == 0 && other == 0:
		out.None = true
	case len(ds) == 0:
		out.Unparsed = true
	}
	out.Items = ds
	return out
}

func recNumbers(s string) []int {
	var out []int
	for _, f := range numRE.FindAllString(s, -1) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

// SplitOption makes a label and detail of "**Label** - detail", "Label -
// detail", "Label: detail" or plain "Label".
func SplitOption(s string) Option {
	s = strings.TrimSpace(s)
	if m := boldLabelRE.FindStringSubmatch(s); m != nil {
		return Option{Label: m[1], Detail: m[2]}
	}
	for _, sep := range []string{" - ", " – ", " — ", ": "} {
		if a, b, ok := strings.Cut(s, sep); ok && strings.TrimSpace(a) != "" {
			return Option{Label: strings.TrimSpace(a), Detail: strings.TrimSpace(b)}
		}
	}
	return Option{Label: s}
}

// sectionFiledIDs are the item ids a paragraph of the section's prose (at
// the margin, outside bullets and code) says the worker already filed: the
// documented "Filed as decision set ID." and its kin. A paragraph that names
// an id without saying it filed it (an answered item, say) does not count.
func sectionFiledIDs(sec []string) []string {
	var ids []string
	seen := map[string]bool{}
	var para []string
	end := func() {
		p := strings.Join(para, " ")
		para = nil
		if !filedRE.MatchString(p) {
			return
		}
		for _, id := range ItemIDs(p) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	fence := false
	for _, l := range sec {
		tl := strings.TrimSpace(l)
		if isFence(l) {
			fence = !fence
			end()
			continue
		}
		top := !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t")
		if fence || tl == "" || !top || bulletRE.MatchString(tl) {
			end()
			continue
		}
		para = append(para, tl)
	}
	end()
	return ids
}

// mergeQuestionOptions makes one decision of a question asked in prose
// followed by a plain numbered list of its choices:
//
//	Push the fixture fix to the PR?
//
//	1. Push it - re-runs the checks
//	2. Hold
//	Recommend: 1
//
// The list's items are the choices, not decisions: they start at 1, count
// up, carry no choices of their own and are not questions.
func mergeQuestionOptions(ds []Decision) []Decision {
	var out []Decision
	for i := 0; i < len(ds); {
		q := questionFromLead(ds[i].lead)
		j := i
		for q != "" && j < len(ds) && ds[j].num == j-i+1 && len(ds[j].Options) == 0 && !strings.HasSuffix(strings.TrimSpace(ds[j].Question), "?") && (j == i || ds[j].lead == "") {
			j++
		}
		if j-i < 2 {
			out = append(out, ds[i])
			i++
			continue
		}
		d := Decision{Question: q}
		for _, o := range ds[i:j] {
			text := strings.Join(append([]string{o.Question}, o.Notes...), " ")
			d.Options = append(d.Options, SplitOption(text))
			d.RawNest = append(d.RawNest, fmt.Sprintf("%d. %s", o.num, text))
			if len(o.Rec) > 0 {
				d.Rec = o.Rec
			}
			if len(o.afterRec) > 0 {
				d.Rec = o.afterRec
			}
		}
		if len(d.Rec) == 0 {
			d.Rec = recFromLead(ds[i].lead, d.Options)
		}
		out = append(out, d)
		i = j
	}
	return out
}

// questionFromLead is the last question in a paragraph: the sentence that
// ends at its last "?", without quotes. "" when it asks nothing.
func questionFromLead(lead string) string {
	end := strings.LastIndex(lead, "?")
	if end < 0 {
		return ""
	}
	head := lead[:end]
	start := 0
	for _, sep := range []string{". ", "! ", "? ", ": ", "— ", "– ", " - "} {
		if k := strings.LastIndex(head, sep); k >= 0 && k+len(sep) > start {
			start = k + len(sep)
		}
	}
	q := strings.TrimSpace(lead[start : end+1])
	q = strings.TrimLeft(q, "\"'“‘*_ ")
	if strings.TrimSpace(strings.TrimSuffix(q, "?")) == "" {
		return ""
	}
	return q
}

// recFromLead is the pick the question's paragraph recommends: a number,
// or words that start exactly one choice's label ("push it" for "Push
// `af4cdecd`").
func recFromLead(lead string, opts []Option) []int {
	m := leadRecRE.FindStringSubmatch(lead)
	if m == nil {
		return nil
	}
	r := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(m[1]), ".!"))
	if n := recRE.FindStringSubmatch("Recommend: " + r); n != nil {
		return recNumbers(n[1])
	}
	word := func(s string) string {
		f := strings.Fields(strings.ToLower(s))
		if len(f) == 0 {
			return ""
		}
		return strings.Trim(f[0], "`*_\"'.,:;!?")
	}
	w := word(r)
	if w == "" {
		return nil
	}
	pick := 0
	for i, o := range opts {
		if word(o.Label) == w {
			if pick != 0 {
				return nil
			}
			pick = i + 1
		}
	}
	if pick == 0 {
		return nil
	}
	return []int{pick}
}
