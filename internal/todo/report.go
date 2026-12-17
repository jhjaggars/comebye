package todo

import (
	"log"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jhjaggars/comebye/internal/ledger"
	reportpkg "github.com/jhjaggars/comebye/internal/report"
)

const (
	// SourceReport marks an item the hub filed from a worker's report.
	SourceReport = "hub-report"
)

// SameQuestion compares two questions ignoring case, spacing and
// punctuation, so a re-sent report that rewords a character is not filed
// twice.
func SameQuestion(a, b string) bool {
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

// AddReportItem stores an item the hub files from a report: exempt from the
// per-creator rate limit, not from the global cap, and deduplicated on its
// AutoKey even after the earlier item is closed. dup is true when an item
// with that key exists.
func (t *TodoStore) AddReportItem(it Todo) (out Todo, dup bool, err error) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	t.PruneLocked()
	active := 0
	for _, e := range t.Data.Items {
		if e.AutoKey == it.AutoKey {
			return e, true, nil
		}
		// The same handoff asking the same question again (re-sent report).
		if e.Source == SourceReport && it.Source == SourceReport && sameHandoff(e, it) && SameQuestion(e.Question, it.Question) {
			return e, true, nil
		}
		if e.Active() {
			active++
		}
	}
	if active >= TodoMaxActive {
		return it, false, ErrTodoFull
	}
	now := t.Now()
	it.ID, it.CreatedAt, it.UpdatedAt, it.State = newTodoID(), now, now, TodoOpen
	t.Data.Items = append(t.Data.Items, it)
	return it, false, t.save()
}

// reportOwned reports that it is an item the handoff's worker filed for
// itself during this handoff: an agent-filed open decision, made by the
// worker, that waits on the worker (so not a question for a coordinator).
func reportOwned(it Todo, e ledger.Entry) bool {
	if e.AgentID == "" || it.Source != SourceAgent || it.Kind != "decision" || it.Set != nil || !it.Active() {
		return false
	}
	for _, l := range it.Links {
		if l.Handoff != "" && l.Handoff == e.ID {
			return true
		}
	}
	return it.CreatedByID == e.AgentID && !it.CreatedAt.Before(e.CreatedAt) && it.Waiting != nil && it.Waiting.ID == e.AgentID
}

// OwnsOpen reports that one of ids is the handoff's worker's own open
// question for this handoff: one it filed itself (reportOwned), or one the
// hub filed from an earlier report of the handoff that still waits on it.
func (t *TodoStore) OwnsOpen(e ledger.Entry, ids []string) bool {
	for _, id := range ids {
		it, ok := t.Get(id)
		if !ok {
			continue
		}
		if reportOwned(it, e) || (it.Source == SourceReport && it.Active() && LinksHandoff(it, e.ID)) {
			return true
		}
	}
	return false
}

// AbsorbSelfFiled drops the worker's open self-filed decisions of this
// handoff: the report (which has decisions) now carries them.
func (t *TodoStore) AbsorbSelfFiled(e ledger.Entry, reason string) {
	t.Mu.Lock()
	var ids []string
	for _, it := range t.Data.Items {
		if reportOwned(it, e) {
			ids = append(ids, it.ID)
		}
	}
	t.Mu.Unlock()
	for _, id := range ids {
		if _, err := t.Close(id, TodoDropped, "hub", reason); err != nil {
			log.Printf("todo: absorb %s into the report of %s: %v", id, e.ID, err)
		}
	}
}

// HandoffAsked reports that an item the hub filed from a report of this
// handoff (any state) already asks q: as a loose item, or as a decision in a
// set. Matching is on the normalized question (SameQuestion), within one
// handoff.
func (t *TodoStore) HandoffAsked(e ledger.Entry, q string) bool {
	_, ok := t.HandoffItem(e, q)
	return ok
}

// HandoffItem is the item HandoffAsked found.
func (t *TodoStore) HandoffItem(e ledger.Entry, q string) (Todo, bool) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	q = strings.ReplaceAll(q, "**", "")
	for _, it := range t.Data.Items {
		if it.Source != SourceReport || !LinksHandoff(it, e.ID) {
			continue
		}
		if SameQuestion(it.Question, q) {
			return it, true
		}
		if it.Set != nil {
			for _, d := range it.Set.Decisions {
				if SameQuestion(d.Title, q) || SameQuestion(d.Question, q) || SameQuestion(oneLine(q, 120), d.Title) {
					return it, true
				}
			}
		}
	}
	return Todo{}, false
}

func LinksHandoff(it Todo, id string) bool {
	for _, l := range it.Links {
		if l.Handoff == id {
			return true
		}
	}
	return false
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

// ReportSetOf is the decision set a report's decisions already went to: a
// set whose id the "Decisions for the user" section names, else an open
// set the worker filed for itself during this handoff. ok is false when
// there is none (or the report has no section, or says "None.").
func (t *TodoStore) ReportSetOf(e ledger.Entry, text string) (Todo, bool) {
	sec := reportpkg.Decisions(text)
	if !sec.Found || sec.None {
		return Todo{}, false
	}
	for _, id := range reportpkg.ItemIDs(sec.Raw) {
		if it, ok := t.Get(id); ok && it.Set != nil {
			return it, true
		}
	}
	if e.AgentID == "" {
		return Todo{}, false
	}
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for i := len(t.Data.Items) - 1; i >= 0; i-- {
		it := t.Data.Items[i]
		if it.Set == nil || it.State != TodoOpen || it.Source != SourceAgent || it.CreatedByID != e.AgentID {
			continue
		}
		if LinksHandoff(it, e.ID) || !it.CreatedAt.Before(e.CreatedAt) {
			return it, true
		}
	}
	return Todo{}, false
}

// LinkReport adds the report's links (the stored report, the transcript)
// to the item, unless it has them already or has no room.
func (t *TodoStore) LinkReport(id string, links []TodoLink) (Todo, error) {
	return t.Mutate(id, func(it *Todo) error {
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

// OneSetWindow is how far back an agent outside a handoff has "an open
// decision already".
const OneSetWindow = 15 * time.Minute

// OpenDecisionOf is the agent's open decision for the user that a new one
// would sit next to: one it filed itself (or the hub filed from its report)
// since since, or linked to its handoff. q is the new question: an item
// that asks the same is not counted (the add finds it as a duplicate).
func (t *TodoStore) OpenDecisionOf(agentID, handoff string, since time.Time, q string) (Todo, bool) {
	t.Mu.Lock()
	defer t.Mu.Unlock()
	for i := len(t.Data.Items) - 1; i >= 0; i-- {
		it := t.Data.Items[i]
		if it.Kind != "decision" || it.State != TodoOpen || it.Approval != nil || it.Release != nil {
			continue
		}
		mine := it.Source == SourceAgent && it.CreatedByID == agentID && (!it.CreatedAt.Before(since) || (handoff != "" && LinksHandoff(it, handoff)))
		report := it.Source == SourceReport && handoff != "" && LinksHandoff(it, handoff)
		if !mine && !report {
			continue
		}
		if SameQuestion(it.Question, q) {
			continue
		}
		return it, true
	}
	return Todo{}, false
}

// ctxQuestionRE is a numbered line that asks something: "2. Which port?".
var ctxQuestionRE = regexp.MustCompile(`^ {0,3}\d{1,2}[.)]\s+\S.*\?`)

// ContextQuestions counts the top-level numbered lines of ctx that end a
// sentence with a question mark, outside code fences. Three or more is a
// list of questions, not a list of choices.
func ContextQuestions(ctx string) int {
	n, fence := 0, false
	for _, l := range strings.Split(ctx, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
			continue
		}
		if !fence && ctxQuestionRE.MatchString(l) {
			n++
		}
	}
	return n
}

// ContextQuestionsMin is how many numbered questions in one decision's
// context make it several decisions.
const ContextQuestionsMin = 3

// AbsorbIntoSet drops the agent's open loose decisions that the new set
// asks again (a decision's title or question is the item's question): the
// set now carries them.
func (t *TodoStore) AbsorbIntoSet(set Todo) {
	if set.Set == nil || set.CreatedByID == "" {
		return
	}
	t.Mu.Lock()
	var ids []string
	for _, it := range t.Data.Items {
		if it.ID == set.ID || it.Set != nil || it.Kind != "decision" || it.State != TodoOpen || it.Source != SourceAgent || it.CreatedByID != set.CreatedByID {
			continue
		}
		for _, d := range set.Set.Decisions {
			if SameQuestion(it.Question, d.Title) || SameQuestion(it.Question, d.Question) || SameQuestion(oneLine(it.Question, 120), d.Title) {
				ids = append(ids, it.ID)
				break
			}
		}
	}
	t.Mu.Unlock()
	for _, id := range ids {
		_, _ = t.Close(id, TodoDropped, "hub", "Asked again in decision set "+set.ID+"; answer it there.")
	}
}
