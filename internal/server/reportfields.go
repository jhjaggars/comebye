package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"strings"

	"github.com/jhjaggars/comebye/internal/ledger"
	reportpkg "github.com/jhjaggars/comebye/internal/report"
)

// A report's structured fields (`comebye report --fields FILE`, "fields"
// in POST /api/report; internal/report/fields.go has the file's form). The
// hub checks them before it records anything: a bad file is refused (422
// bad_fields) and the handoff stays as it was. Decisions sent as fields win
// over the text's decisions section and are filed the way the same
// decisions written in Markdown are (one plain item, or two or more as one
// set), keeping what only fields can say: ids, marks (starts_work, lands),
// one-way doors. The risk part goes on the question that asks the user to
// land the work (withLandRisk, TodoRisk).

// parseReportFields reads and checks the request's fields: the file's
// form, then its decisions as a set's. nil, nil when there are none.
func parseReportFields(raw json.RawMessage) (*reportpkg.Fields, []SetDecision, error) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return nil, nil, nil
	}
	f, err := reportpkg.ParseFields(raw)
	if err != nil {
		return nil, nil, err
	}
	ds, err := fieldDecisions(f)
	if err != nil {
		return nil, nil, err
	}
	return f, ds, nil
}

// fieldDecisions are the fields' decisions, checked and cleaned as
// `comebye todo set create`'s; none for "decisions": [] or no decisions.
func fieldDecisions(f *reportpkg.Fields) ([]SetDecision, error) {
	if !f.HasDecisions() {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(f.Decisions))
	dec.DisallowUnknownFields()
	var ds []SetDecision
	if err := dec.Decode(&ds); err != nil {
		return nil, fmt.Errorf("the decisions are not in the form of comebye todo set create's: %v", err)
	}
	if len(ds) == 0 {
		return nil, nil
	}
	set, err := cleanSet(&TodoSet{Decisions: ds})
	if err != nil {
		return nil, fmt.Errorf("the decisions: %v", err)
	}
	return set.Decisions, nil
}

// fieldReportDecisions are the entry's report's decisions sent as fields
// (ok false when they were not: the text's section is read then).
func fieldReportDecisions(e ledger.Entry) (ds []SetDecision, ok bool) {
	if !e.ReportFields.HasDecisions() {
		return nil, false
	}
	ds, err := fieldDecisions(e.ReportFields)
	if err != nil {
		// Checked when it was sent; a ledger written by another version
		// may not pass now.
		log.Printf("todo: report %s: its decision fields no longer check: %v", e.ID, err)
		return nil, true
	}
	return ds, true
}

// reportFieldItems builds the items for decisions sent as fields, as
// reportItemsSkip does for the same decisions in Markdown: two or more are
// one set, one is a plain item.
func reportFieldItems(e ledger.Entry, text string, ds []SetDecision, w *TodoAgent, pages []TodoLink, skip func(title string, ids []string) bool) []Todo {
	var keep []SetDecision
	for _, d := range ds {
		if skip == nil || !skip(d.Title, reportpkg.ItemIDs(d.Title+" "+d.Question)) {
			keep = append(keep, d)
		}
	}
	if len(keep) == 0 {
		return nil
	}
	who, from := reportWho(e)
	link := reportLinks(e.ID, pages)
	summary := reportpkg.SummaryText(text, reportSummaryMax)
	if len(keep) >= 2 {
		set, err := cleanSet(&TodoSet{Decisions: keep})
		if err != nil {
			log.Printf("todo: report %s: its decision fields do not make a set: %v", e.ID, err)
			return nil
		}
		var keys []string
		for _, d := range keep {
			keys = append(keys, d.Title)
		}
		it := reportSetItem(e, set, keys, 0, who, from, summary, w, link)
		return []Todo{it}
	}
	d := keep[0]
	q := oneLine(d.Title, todoMaxQuestion)
	it := Todo{Question: q, Kind: "decision", Links: link, Waiting: w, CreatedBy: AutoCreator, Source: SourceReport, AutoKey: reportKey(e.ID, "q", d.Title)}
	ctx := []string{from}
	if summary != "" {
		ctx = append(ctx, "**What the report says it did:** "+summary)
	}
	if d.Question != "" && d.Question != q {
		ctx = append(ctx, "**The question in full:** "+d.Question)
	}
	var opts []TodoOption
	for _, o := range d.Options {
		opts = append(opts, TodoOption{Label: o.Label, Detail: o.Detail, OptionMarks: o.OptionMarks})
	}
	var rec []int
	if d.Recommend > 0 {
		rec = []int{d.Recommend}
	}
	if o, r, err := cleanOptions(opts, rec); err == nil && len(o) > 0 {
		it.Options, it.Recommend = o, r
	}
	it.Context = block(strings.Join(ctx, "\n\n"), todoMaxContext)
	return []Todo{it}
}

// landWordRE: a question or option that asks to land ("Land slice P4?",
// "Land it").
var landWordRE = regexp.MustCompile(`(?i)^\W*land\b`)

// asksToLand says whether an item filed from a report asks the user to
// land the work: an option marked lands, or a question or option that
// starts with "Land".
func asksToLand(it Todo) bool {
	opt := func(label string, m OptionMarks) bool { return len(m.Lands) > 0 || landWordRE.MatchString(label) }
	if landWordRE.MatchString(it.Question) && it.Set == nil {
		return true
	}
	for _, o := range it.Options {
		if opt(o.Label, o.OptionMarks) {
			return true
		}
	}
	if it.Set != nil {
		for _, d := range it.Set.Decisions {
			if landWordRE.MatchString(d.Title) {
				return true
			}
			for _, o := range d.Options {
				if opt(o.Label, o.OptionMarks) {
					return true
				}
			}
		}
	}
	return false
}

// withLandRisk puts the report's risk view on an item that asks to land.
func withLandRisk(it *Todo, e ledger.Entry) {
	if !asksToLand(*it) {
		return
	}
	r := &TodoRisk{Handoff: e.ID}
	if e.ReportFields != nil {
		r.Stated = e.ReportFields.Risk
	}
	it.Risk = r
}

// TodoRisk is on an item the hub filed from a report that asks the user to
// land the work: the worker's own view of the risk, and the handoff whose
// work it is, for what the hub counts itself.
type TodoRisk struct {
	// Handoff is the ledger entry whose work the question lands; the app
	// asks its hub check (GET /api/ledger/{id}/hubcheck) for the counts.
	Handoff string `json:"handoff"`
	// Stated is the risk part of the worker's fields: its own view, never
	// the hub's. Nil when the report had none ("risk not stated").
	Stated *reportpkg.Risk `json:"stated,omitempty"`
}
