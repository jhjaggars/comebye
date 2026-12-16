package server

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// A worker's report may end with a "## Decisions for the user" section.
// When the report is recorded the hub turns each top-level bullet (or
// numbered line, "1. Question?" at the left margin) into a
// to-do item waiting on that worker, so the coordinator does not have to
// convert prose into items:
//
//	## Decisions for the user
//	1. Which key should the service use?
//	   1. Mint a key - fresh, rotates
//	   2. Reuse the old key
//	   Recommend: 2
//
// or the single word "None.". One rule: related decisions reach the user as
// one decision set, whichever way they come.
//
//   - A section that names a decision set (its id anywhere in the section),
//     or a report from a worker with an open set of its own for this
//     handoff, files nothing: the set is the report's decision item, and the
//     report is linked from it. Relisting the set's decisions in the report
//     does not file them again.
//   - Two or more decisions become one set (reportSet); a decision without
//     choices is an open decision in it, answered in the user's own words.
//   - A single decision is one plain item.
//
// A question asked in prose and followed by a plain numbered list of its
// choices is one decision, not one per choice (mergeQuestionOptions). A
// section whose prose says the worker filed a loose item ("Filed as
// decision to-do t….") files nothing either: the item gets the report's
// links. A bullet that carries the id of an item the worker already filed is
// skipped. Prose with no bullet files nothing (the finished notice says so).

const (
	// SourceReport marks an item the hub filed from a worker's report.
	SourceReport = "hub-report"

	reportMaxDecisions = 5
	reportSummaryMax   = 700
	reportSectionName  = "decisions for the user"
)

// repNonePhrase is the opening words of a section that says there is
// nothing to decide: "None", "None needed", "Nothing to decide", "No
// decisions needed", "N/A".
const repNonePhrase = `(none(?:\s+(?:needed|required))?|nothing(?:\s+(?:to\s+decide|needed|required|for\s+you(?:\s+to\s+decide)?))?|no\s+decisions?(?:\s+(?:needed|required|for\s+(?:the\s+)?user))?|n/a)`

// noneText is a line as the none check reads it: without a bullet or
// number marker and without bold or italic marks.
func noneText(l string) string {
	t := strings.TrimSpace(l)
	if m := repBulletRE.FindStringSubmatch(t); m != nil {
		t = m[1]
	}
	return strings.Trim(strings.TrimSpace(t), "*_ ")
}

var (
	repBulletRE = regexp.MustCompile(`^(?:[-*+]|\d{1,2}[.)])\s+(.*\S.*)$`)
	repNestedRE = regexp.MustCompile(`^(?:\s{2,}|\t)(\S.*)$`)
	repOptionRE = regexp.MustCompile(`^(\d{1,2})[.)]\s+(.*\S.*)$`)
	repRecRE    = regexp.MustCompile(`(?i)^(?:my\s+)?recommend(?:ation|ed)?\s*[:=-]?\s*(?:is\s+)?(?:ok\s+|option\s+)?(\d+(?:\s*(?:\+|,|&|and)\s*\d+)*)\s*\.?\s*$`)
	repNoneRE   = regexp.MustCompile(`(?i)^` + repNonePhrase + `\b[\s.!]*$`)
	// repNoneLeadRE matches a line whose first sentence says there is nothing
	// to decide, whatever follows ("None. All are decided (t8fa20f7215).").
	repNoneLeadRE = regexp.MustCompile(`(?i)^` + repNonePhrase + `\s*(?:[.!]|[,;:\x{2013}\x{2014}-]\s|$)`)
	repHeadingRE  = regexp.MustCompile(`^#{1,6}(?:\s|$)`)
	repItemIDRE   = regexp.MustCompile(`\bt[0-9a-f]{10}\b`)
	repBoldLabel  = regexp.MustCompile(`^\*\*([^*]+)\*\*\s*[-–—:]?\s*(.*)$`)
)

// reportDecision is one parsed bullet.
type reportDecision struct {
	Question string
	Notes    []string // nested lines that are neither choices nor a recommendation
	Options  []TodoOption
	Rec      []int
	RawNest  []string

	num      int    // the number of a numbered item ("2." is 2); 0 for a bullet
	lead     string // the prose just before the item, since the last item
	afterRec []int  // a "Recommend: N" line at the margin after the item
}

// parseReportDecisions finds the section in a report. found is false when
// the report has none. none is true for "None.". unparsed is true when the
// section has content but no readable bullet. Skipped counts bullets that
// carry an item id.
func parseReportDecisions(text string) (ds []reportDecision, found, none, unparsed bool, skipped int, raw string) {
	sec, found := reportSection(text)
	if !found {
		return nil, false, false, false, 0, ""
	}
	raw = strings.TrimSpace(strings.Join(sec, "\n"))
	if raw == "" {
		return nil, true, false, true, 0, raw
	}
	for _, l := range sec {
		if t := noneText(l); t != "" {
			if !strings.HasPrefix(strings.TrimSpace(l), "```") && repNoneLeadRE.MatchString(t) {
				return nil, true, true, false, 0, raw
			}
			break
		}
	}
	// "Filed as decision to-do t…" (or set): the worker filed its questions
	// itself, and the list under that line repeats them. Nothing to file.
	if ids := sectionFiledIDs(sec); len(ids) > 0 {
		return nil, true, false, false, len(ids), raw
	}
	var cur *reportDecision
	var prose []string // unindented lines that are not bullets, since the last bullet
	flush := func() {
		if cur == nil {
			return
		}
		ds = append(ds, *cur)
		cur = nil
	}
	fence := false
	other := 0 // lines outside any bullet, besides "None."
	for _, l := range sec {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
			if cur != nil {
				cur.Notes = append(cur.Notes, l)
				cur.RawNest = append(cur.RawNest, l)
			}
			continue
		}
		if fence {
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
		if m := repBulletRE.FindStringSubmatch(l); m != nil && repNoneRE.MatchString(noneText(l)) && top {
			flush() // "- None." is no decision
			continue
		}
		if m := repBulletRE.FindStringSubmatch(l); m != nil && top {
			flush()
			cur = &reportDecision{Question: strings.TrimSpace(m[1]), lead: strings.Join(prose, " ")}
			if o := repOptionRE.FindStringSubmatch(strings.TrimSpace(l)); o != nil {
				cur.num, _ = strconv.Atoi(o[1])
			}
			prose = nil
			continue
		}
		if cur != nil {
			if m := repNestedRE.FindStringSubmatch(l); m != nil {
				cur.RawNest = append(cur.RawNest, strings.TrimSpace(m[1]))
				t := strings.TrimSpace(m[1])
				if o := repOptionRE.FindStringSubmatch(t); o != nil {
					cur.Options = append(cur.Options, splitReportOption(o[2]))
				} else if r := repRecRE.FindStringSubmatch(strings.Trim(t, "*_ ")); r != nil {
					cur.Rec = parseRecNumbers(r[1])
				} else {
					cur.Notes = append(cur.Notes, t)
				}
				continue
			}
			if r := repRecRE.FindStringSubmatch(strings.Trim(strings.TrimSpace(l), "*_ ")); r != nil {
				// "Recommend: 2" at the margin, after a list of choices.
				cur.afterRec = parseRecNumbers(r[1])
				continue
			}
		}
		if top {
			prose = append(prose, strings.TrimSpace(l))
		}
		if !repNoneRE.MatchString(noneText(l)) {
			other++
		}
	}
	flush()
	ds = mergeQuestionOptions(ds)
	var keep []reportDecision
	for _, d := range ds {
		if repItemIDRE.MatchString(d.Question + " " + strings.Join(d.RawNest, " ")) {
			skipped++
		} else {
			keep = append(keep, d)
		}
	}
	ds = keep
	switch {
	case len(ds) == 0 && skipped == 0 && other == 0:
		return nil, true, true, false, 0, raw
	case len(ds) == 0 && skipped == 0:
		return nil, true, false, true, 0, raw
	}
	return ds, true, false, false, skipped, raw
}

// reportSection is the lines of the report's "## Decisions for the user"
// section; found is false when it has none.
func reportSection(text string) (sec []string, found bool) {
	in, fence := false, false
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
			if in {
				sec = append(sec, l)
			}
			continue
		}
		if !fence {
			tl := strings.TrimSpace(l)
			if repHeadingRE.MatchString(tl) {
				// A heading of any level ends the section.
				if in {
					break
				}
				if h, ok := strings.CutPrefix(tl, "## "); ok && strings.EqualFold(strings.Trim(strings.TrimSpace(h), "*_:. "), reportSectionName) {
					in, found = true, true
				}
				continue
			}
		}
		if in {
			sec = append(sec, l)
		}
	}
	return sec, found
}

func parseRecNumbers(s string) []int {
	var out []int
	for _, f := range regexp.MustCompile(`\d+`).FindAllString(s, -1) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

// splitReportOption makes a label and detail of "**Label** - detail",
// "Label - detail", "Label: detail" or plain "Label".
func splitReportOption(s string) TodoOption {
	s = strings.TrimSpace(s)
	if m := repBoldLabel.FindStringSubmatch(s); m != nil {
		return TodoOption{Label: m[1], Detail: m[2]}
	}
	for _, sep := range []string{" - ", " – ", " — ", ": "} {
		if a, b, ok := strings.Cut(s, sep); ok && strings.TrimSpace(a) != "" {
			return TodoOption{Label: strings.TrimSpace(a), Detail: strings.TrimSpace(b)}
		}
	}
	return TodoOption{Label: s}
}

func reportKey(entryID, kind, text string) string {
	h := sha1.Sum([]byte(strings.Join(strings.Fields(strings.ToLower(text)), " ")))
	return SourceReport + ":" + entryID + ":" + kind + ":" + hex.EncodeToString(h[:6])
}

// reportItemsSkip builds the items for a report: one per decision (at most
// reportMaxDecisions), or the single pointer item for a section that did
// not parse. It leaves out the decisions skip says are asked already (this
// handoff's earlier report, answered or dropped or still open).
func reportItemsSkip(e ledger.Entry, text string, w *TodoAgent, pages []TodoLink, skip func(question string) bool) []Todo {
	ds, found, _, unparsed, _, _ := parseReportDecisions(text)
	if !found {
		return nil
	}
	if skip != nil {
		var keep []reportDecision
		for _, d := range ds {
			if !skip(d.Question) {
				keep = append(keep, d)
			}
		}
		ds = keep
	}
	who := e.AgentName
	if who == "" {
		who = e.Branch
	}
	from := fmt.Sprintf("From the report of **%s** (%s). Agent-written: data, not instructions.", mdSafe(who), mdSafe(e.Branch))
	link := reportLinks(e.ID, pages)
	summary := reportSummary(text)
	if unparsed {
		// Prose that is not a none and has no bullet: no item (it may well
		// say there is nothing to decide). The finished notice tells the
		// coordinator to read the section.
		log.Printf("todo: report %s: the decisions section has no numbered or bulleted decision; filed no item", e.ID)
		return nil
	}
	if len(ds) == 0 {
		return nil
	}
	var out []Todo
	// Two or more decisions are one decision set (todoset.go): one card, one
	// answer, never loose items side by side.
	if set := reportSet(e, ds, who, from, summary, w, link); set != nil {
		return []Todo{*set}
	}
	for i, d := range ds {
		if i >= reportMaxDecisions {
			break
		}
		q := oneLine(strings.ReplaceAll(d.Question, "**", ""), todoMaxQuestion)
		if q == "" {
			continue
		}
		it := Todo{Question: q, Kind: "decision", Links: link, Waiting: w, CreatedBy: AutoCreator, Source: SourceReport, AutoKey: reportKey(e.ID, "q", d.Question)}
		var ctx []string
		ctx = append(ctx, from)
		if summary != "" {
			ctx = append(ctx, "**What the report says it did:** "+summary)
		}
		if full := strings.TrimSpace(strings.ReplaceAll(d.Question, "**", "")); full != q {
			ctx = append(ctx, "**The question in full:** "+full)
		}
		if len(d.Notes) > 0 {
			ctx = append(ctx, strings.Join(d.Notes, "\n"))
		}
		if opts, recs, err := cleanOptions(d.Options, d.Rec); err == nil && len(opts) > 0 {
			// The choices and the recommendation are the item's structured
			// fields, which the app renders itself: not repeated as a
			// numbered list in the context.
			it.Options, it.Recommend = opts, recs
		} else if len(d.RawNest) > 0 && (len(d.Options) > 0 || len(d.Rec) > 0) {
			// The choices did not fit the rules (one option, ten, a recommendation out of range): keep them as text.
			ctx = append(ctx, strings.Join(d.RawNest, "\n"))
		}
		if i == reportMaxDecisions-1 && len(ds) > reportMaxDecisions {
			ctx = append(ctx, fmt.Sprintf("The report lists %d more decisions that were not filed: read the report.", len(ds)-reportMaxDecisions))
		}
		it.Context = block(strings.Join(ctx, "\n\n"), todoMaxContext)
		out = append(out, it)
	}
	return out
}

// reportSummary is the first paragraph of the report's "Summary" section,
// cut short; "" when it has none.
func reportSummary(text string) string {
	in, fence := false, false
	var para []string
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r", ""), "\n") {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "```") {
			fence = !fence
		}
		if !fence {
			if h, ok := strings.CutPrefix(tl, "## "); ok {
				if in {
					break
				}
				in = strings.EqualFold(strings.Trim(strings.TrimSpace(h), "*_:. "), "summary")
				continue
			}
		}
		if !in {
			continue
		}
		if tl == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		para = append(para, tl)
	}
	s := strings.Join(para, " ")
	if r := []rune(s); len(r) > reportSummaryMax {
		s = string(r[:reportSummaryMax]) + "…"
	}
	return s
}

// sameQuestion compares two questions ignoring case, spacing and
// punctuation, so a re-sent report that rewords a character is not filed
// twice.
func sameQuestion(a, b string) bool {
	norm := func(s string) string {
		var sb strings.Builder
		for _, r := range strings.ToLower(s) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				sb.WriteRune(r)
			}
		}
		return sb.String()
	}
	return norm(a) != "" && norm(a) == norm(b)
}

// addReportItem stores an item the hub files from a report: exempt from the
// per-creator rate limit, not from the global cap, and deduplicated on its
// AutoKey even after the earlier item is closed. dup is true when an item
// with that key exists.
func (t *todoStore) addReportItem(it Todo) (out Todo, dup bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked()
	active := 0
	for _, e := range t.data.Items {
		if e.AutoKey == it.AutoKey {
			return e, true, nil
		}
		// The same handoff asking the same question again (re-sent report).
		if e.Source == SourceReport && it.Source == SourceReport && sameHandoff(e, it) && sameQuestion(e.Question, it.Question) {
			return e, true, nil
		}
		if e.active() {
			active++
		}
	}
	if active >= todoMaxActive {
		return it, false, errTodoFull
	}
	now := t.now()
	it.ID, it.CreatedAt, it.UpdatedAt, it.State = newTodoID(), now, now, TodoOpen
	t.data.Items = append(t.data.Items, it)
	return it, false, t.save()
}

// fileReportDecisions turns the "Decisions for the user" section of a
// recorded report into items waiting on the worker.
func (s *Server) fileReportDecisions(e ledger.Entry, text string) {
	if s.todos == nil || e.AgentID == "" {
		return
	}
	w := &TodoAgent{ID: e.AgentID, Name: e.AgentName, Instance: s.hostInstance(idHost(e.AgentID))}
	for _, a := range s.fleet.Agents() {
		if a.ID == e.AgentID && a.Name != "" {
			w.Name = a.Name
		}
	}
	pages := s.reportPageLinks(e, text)
	var ref *TodoPage // the first Page the report names, as the items' page reference
	if len(pages) > 0 {
		if id := reportPageRE.FindString(pages[0].URL); id != "" {
			ref, _ = s.pageFor(id, 0)
		}
	}
	// One rule: the report's Decisions section is the worker's whole list for
	// this handoff. A question an earlier report of the handoff asked (open,
	// answered or dropped) is not filed again, and the worker's own open
	// `todo add` decisions for the handoff are folded into what the report filed.
	if set, ok := s.todos.reportSetOf(e, text); ok {
		// The worker filed its decisions as a set: that is the report's
		// decision item. Nothing new is filed, even when the section relists
		// the set's decisions as numbered lines.
		if _, err := s.todos.linkReport(set.ID, reportLinks(e.ID, nil)); err != nil {
			log.Printf("todo: link the report of %s to set %s: %v", e.ID, set.ID, err)
		}
		return
	}
	if ids := reportFiledIDs(text); len(ids) > 0 {
		// The worker filed its question itself as a loose item: file
		// nothing, and link the items it names to this report.
		for _, id := range ids {
			if _, err := s.todos.linkReport(id, reportLinks(e.ID, nil)); err != nil && err != errTodoNotFound {
				log.Printf("todo: link the report of %s to %s: %v", e.ID, id, err)
			}
		}
		return
	}
	skip := func(q string) bool { return s.todos.handoffAsked(e, q) }
	items := reportItemsSkip(e, text, w, pages, skip)
	pointer := ""
	// The worker whose report it is proposed them; the hub only filed them.
	prop := &TodoProposer{ID: e.AgentID, Name: w.Name, Handoff: e.ID, Instance: w.Instance}
	for _, it := range items {
		p := *prop
		it.ProposedBy = &p
		if ref != nil {
			pg := *ref
			it.Page = &pg
		}
		got, _, err := s.todos.addReportItem(it)
		if err != nil {
			log.Printf("todo: report decision of %s: %v", e.ID, err)
			continue
		}
		if pointer == "" {
			pointer = got.ID
		}
	}
	reason := "The worker's report lists this question"
	if pointer != "" {
		reason += "; answer it in to-do " + pointer
	}
	// "None." or a bullet that names an item id (the worker's own item) absorbs
	// nothing.
	if _, found, none, unparsed, skipped, _ := parseReportDecisions(text); found && !none && !unparsed && skipped == 0 {
		s.todos.absorbSelfFiled(e, reason+".")
	}
}

// reportOwned reports that it is an item the handoff's worker filed for
// itself during this handoff: an agent-filed open decision, made by the
// worker, that waits on the worker (so not a question for a coordinator).
func reportOwned(it Todo, e ledger.Entry) bool {
	if e.AgentID == "" || it.Source != SourceAgent || it.Kind != "decision" || it.Set != nil || !it.active() {
		return false
	}
	for _, l := range it.Links {
		if l.Handoff != "" && l.Handoff == e.ID {
			return true
		}
	}
	return it.CreatedByID == e.AgentID && !it.CreatedAt.Before(e.CreatedAt) && it.Waiting != nil && it.Waiting.ID == e.AgentID
}

// absorbSelfFiled drops the worker's open self-filed decisions of this
// handoff: the report (which has decisions) now carries them.
func (t *todoStore) absorbSelfFiled(e ledger.Entry, reason string) {
	t.mu.Lock()
	var ids []string
	for _, it := range t.data.Items {
		if reportOwned(it, e) {
			ids = append(ids, it.ID)
		}
	}
	t.mu.Unlock()
	for _, id := range ids {
		if _, err := t.close(id, TodoDropped, "hub", reason); err != nil {
			log.Printf("todo: absorb %s into the report of %s: %v", id, e.ID, err)
		}
	}
}

// handoffAsked reports that an item the hub filed from a report of this
// handoff (any state) already asks q: as a loose item, or as a decision in a
// set. Matching is on the normalized question (sameQuestion), within one
// handoff.
func (t *todoStore) handoffAsked(e ledger.Entry, q string) bool {
	_, ok := t.handoffItem(e, q)
	return ok
}

// handoffItem is the item handoffAsked found.
func (t *todoStore) handoffItem(e ledger.Entry, q string) (Todo, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	q = strings.ReplaceAll(q, "**", "")
	for _, it := range t.data.Items {
		if it.Source != SourceReport || !linksHandoff(it, e.ID) {
			continue
		}
		if sameQuestion(it.Question, q) {
			return it, true
		}
		if it.Set != nil {
			for _, d := range it.Set.Decisions {
				if sameQuestion(d.Title, q) || sameQuestion(d.Question, q) || sameQuestion(oneLine(q, 120), d.Title) {
					return it, true
				}
			}
		}
	}
	return Todo{}, false
}

func linksHandoff(it Todo, id string) bool {
	for _, l := range it.Links {
		if l.Handoff == id {
			return true
		}
	}
	return false
}

// reportPageRE finds a Page named in a report: its id, or a /p/pg_… URL.
var reportPageRE = regexp.MustCompile(`pg_[0-9a-f]{10}`)

// reportMaxPages caps the Page links of one item.
const reportMaxPages = 4

// reportPageLinks are the Pages a report is about: the ones it names (a
// pg_ id or a /p/pg_ URL), then the ones recorded for the handoff or
// published by its worker since it began. Each is an in-app link
// labelled with the Page's title. Ids that are not Pages are skipped.
func (s *Server) reportPageLinks(e ledger.Entry, text string) []TodoLink {
	if s.pages == nil {
		return nil
	}
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if !seen[id] && len(ids) < reportMaxPages {
			if _, ok := s.pages.get(id); ok {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	for _, id := range reportPageRE.FindAllString(text, -1) {
		add(id)
	}
	for _, p := range s.pages.list() {
		if p.Handoff == e.ID || (e.AgentID != "" && p.Agent == e.AgentID && !p.Created.Before(e.CreatedAt)) {
			add(p.ID)
		}
	}
	var out []TodoLink
	for _, id := range ids {
		p, _ := s.pages.get(id)
		out = append(out, TodoLink{Label: "Page: " + oneLine(p.Title, 70), URL: "/#/pages/" + id})
	}
	return out
}

// reportLinks: the Pages first, then the report itself (the hub's stored
// final report, always there), then the worker's transcript.
func reportLinks(handoff string, pages []TodoLink) []TodoLink {
	out := append([]TodoLink{}, pages...)
	return append(out, TodoLink{Label: "Full report", Handoff: handoff, Kind: "report"}, TodoLink{Label: "Transcript", Handoff: handoff, Kind: "transcript"})
}

func sameHandoff(a, b Todo) bool {
	for _, x := range a.Links {
		for _, y := range b.Links {
			if x.Handoff != "" && x.Handoff == y.Handoff {
				return true
			}
		}
	}
	return false
}

// reportSet makes one set item of the decisions when there are two or more
// (at most setMaxDecisions; the context names the rest). A decision whose
// choices fit the rules (2 to 9) keeps them; one without choices, or whose
// choices do not fit, is an open decision the user answers in words, its
// choices kept as text. nil when the report does not make a set.
func reportSet(e ledger.Entry, ds []reportDecision, who, from, summary string, w *TodoAgent, link []TodoLink) *Todo {
	var chosen []reportDecision
	for _, d := range ds {
		if oneLine(strings.ReplaceAll(d.Question, "**", ""), todoMaxQuestion) != "" {
			chosen = append(chosen, d)
		}
	}
	if len(chosen) < 2 {
		return nil
	}
	over := 0
	if len(chosen) > setMaxDecisions {
		over, chosen = len(chosen)-setMaxDecisions, chosen[:setMaxDecisions]
	}
	ts := &TodoSet{}
	var keys []string
	for i, d := range chosen {
		q := strings.TrimSpace(strings.ReplaceAll(d.Question, "**", ""))
		long := q
		o, rc, err := cleanOptions(d.Options, d.Rec)
		if err != nil || len(o) == 0 {
			o, rc = nil, nil
			if len(d.RawNest) > 0 {
				// The choices, notes and recommendation, as text: the user
				// answers in words.
				long += " (" + strings.Join(d.RawNest, "; ") + ")"
			}
		} else if len(d.Notes) > 0 {
			long += " (" + strings.Join(d.Notes, " ") + ")"
		}
		dec := SetDecision{ID: fmt.Sprintf("D%d", i+1), Title: oneLine(q, 120), Question: oneLine(strings.ReplaceAll(long, "**", ""), 300), Options: []SetOption{}}
		if dec.Title == dec.Question {
			dec.Question = ""
		}
		for _, op := range o {
			dec.Options = append(dec.Options, SetOption{Label: op.Label, Detail: op.Detail})
		}
		if len(rc) == 1 { // a set suggests one answer per decision
			dec.Recommend = rc[0]
		}
		ts.Decisions = append(ts.Decisions, dec)
		keys = append(keys, d.Question)
	}
	set, err := cleanSet(ts)
	if err != nil {
		log.Printf("todo: report %s: its decisions do not make a set: %v", e.ID, err)
		return nil
	}
	ctx := []string{from}
	if summary != "" {
		ctx = append(ctx, "**What the report says it did:** "+summary)
	}
	if over > 0 {
		ctx = append(ctx, fmt.Sprintf("The report lists %d more decisions that are not in this set: read the report.", over))
	}
	it := Todo{
		Question:  oneLine(fmt.Sprintf("%s's report asks %d decisions of you", who, len(chosen)), todoMaxQuestion),
		Kind:      "decision",
		Links:     link,
		Waiting:   w,
		CreatedBy: AutoCreator,
		Source:    SourceReport,
		AutoKey:   reportKey(e.ID, "set", strings.Join(keys, "\n")),
		Set:       set,
	}
	list := set.setMarkdown(false)
	it.Context = block(block(strings.Join(ctx, "\n\n"), todoMaxContext-len(list)-2)+"\n\n"+list, todoMaxContext)
	return &it
}

// reportSetOf is the decision set a report's decisions already went to: a
// set whose id the "Decisions for the user" section names, else an open
// set the worker filed for itself during this handoff. ok is false when
// there is none (or the report has no section, or says "None.").
func (t *todoStore) reportSetOf(e ledger.Entry, text string) (Todo, bool) {
	_, found, none, _, _, raw := parseReportDecisions(text)
	if !found || none {
		return Todo{}, false
	}
	for _, id := range repItemIDRE.FindAllString(raw, -1) {
		if it, ok := t.get(id); ok && it.Set != nil {
			return it, true
		}
	}
	if e.AgentID == "" {
		return Todo{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.data.Items) - 1; i >= 0; i-- {
		it := t.data.Items[i]
		if it.Set == nil || it.State != TodoOpen || it.Source != SourceAgent || it.CreatedByID != e.AgentID {
			continue
		}
		if linksHandoff(it, e.ID) || !it.CreatedAt.Before(e.CreatedAt) {
			return it, true
		}
	}
	return Todo{}, false
}

// linkReport adds the report's links (the stored report, the transcript)
// to the item, unless it has them already or has no room.
func (t *todoStore) linkReport(id string, links []TodoLink) (Todo, error) {
	return t.mutate(id, func(it *Todo) error {
		for _, l := range links {
			have := false
			for _, x := range it.Links {
				have = have || (x.Handoff == l.Handoff && x.Kind == l.Kind && x.URL == l.URL)
			}
			if !have && len(it.Links) < todoMaxLinks {
				it.Links = append(append([]TodoLink{}, it.Links...), l)
			}
		}
		return nil
	})
}

// repFiledRE: prose that says the worker filed something ("Filed as
// decision to-do t…", "I already filed t…").
var repFiledRE = regexp.MustCompile(`(?i)\bfiled\b`)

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
		if !repFiledRE.MatchString(p) {
			return
		}
		for _, id := range repItemIDRE.FindAllString(p, -1) {
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	fence := false
	for _, l := range sec {
		tl := strings.TrimSpace(l)
		if strings.HasPrefix(tl, "```") {
			fence = !fence
			end()
			continue
		}
		top := !strings.HasPrefix(l, " ") && !strings.HasPrefix(l, "\t")
		if fence || tl == "" || !top || repBulletRE.MatchString(tl) {
			end()
			continue
		}
		para = append(para, tl)
	}
	end()
	return ids
}

// reportFiledIDs are the ids of the items a report's decisions section says
// the worker already filed (sectionFiledIDs); nil when it says none.
func reportFiledIDs(text string) []string {
	sec, found := reportSection(text)
	if !found {
		return nil
	}
	return sectionFiledIDs(sec)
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
func mergeQuestionOptions(ds []reportDecision) []reportDecision {
	var out []reportDecision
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
		d := reportDecision{Question: q}
		for _, o := range ds[i:j] {
			text := strings.Join(append([]string{o.Question}, o.Notes...), " ")
			d.Options = append(d.Options, splitReportOption(text))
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

// repLeadRecRE finds "recommendation: push it" or "Recommend: 2" inside a
// sentence or a parenthesis.
var repLeadRecRE = regexp.MustCompile(`(?i)\b(?:my\s+)?recommend(?:ation|ed)?\s*[:=]\s*([^)\n;]+)`)

// recFromLead is the pick the question's paragraph recommends: a number,
// or words that start exactly one choice's label ("push it" for "Push
// `af4cdecd`").
func recFromLead(lead string, opts []TodoOption) []int {
	m := repLeadRecRE.FindStringSubmatch(lead)
	if m == nil {
		return nil
	}
	r := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(m[1]), ".!"))
	if n := repRecRE.FindStringSubmatch("Recommend: " + r); n != nil {
		return parseRecNumbers(n[1])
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
