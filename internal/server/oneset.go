package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/vocab"
)

// One rule for an agent's questions to the user: two or more related
// decisions reach the user as one decision set, whichever way they come.
// The report path is in reportdecisions.go. Here:
//
//   - `todo add --kind decision` by an agent that is not a coordinator is
//     refused when the agent already has an open decision for the user (in
//     this handoff, or for an agent outside a handoff in the last
//     oneSetWindow), and when its context is a numbered list of several
//     questions. The refusal points at `todo set create` and, for an open
//     set, at `todo set add`.
//   - `todo set add ID` adds a decision to an open set, before it is
//     submitted.
//   - A set filed by an agent takes in the agent's own open loose decision
//     whose question is one of the set's decisions (it is dropped, with a
//     pointer to the set).

// oneSetWindow is how far back an agent outside a handoff has "an open
// decision already".
const oneSetWindow = 15 * time.Minute

// openDecisionOf is the agent's open decision for the user that a new one
// would sit next to: one it filed itself (or the hub filed from its report)
// since since, or linked to its handoff. q is the new question: an item
// that asks the same is not counted (the add finds it as a duplicate).
func (t *todoStore) openDecisionOf(agentID, handoff string, since time.Time, q string) (Todo, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.data.Items) - 1; i >= 0; i-- {
		it := t.data.Items[i]
		if it.Kind != "decision" || it.State != TodoOpen || it.Approval != nil || it.Release != nil {
			continue
		}
		mine := it.Source == SourceAgent && it.CreatedByID == agentID && (!it.CreatedAt.Before(since) || (handoff != "" && linksHandoff(it, handoff)))
		report := it.Source == SourceReport && handoff != "" && linksHandoff(it, handoff)
		if !mine && !report {
			continue
		}
		if sameQuestion(it.Question, q) {
			continue
		}
		return it, true
	}
	return Todo{}, false
}

// ctxQuestionRE is a numbered line that asks something: "2. Which port?".
var ctxQuestionRE = regexp.MustCompile(`^ {0,3}\d{1,2}[.)]\s+\S.*\?`)

// contextQuestions counts the top-level numbered lines of ctx that end a
// sentence with a question mark, outside code fences. Three or more is a
// list of questions, not a list of choices.
func contextQuestions(ctx string) int {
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

// contextQuestionsMin is how many numbered questions in one decision's
// context make it several decisions.
const contextQuestionsMin = 3

// oneSetRefusal is why an agent's new decision is refused, "" to file it.
// it is the item about to be filed (CreatedByID set), ctx its context and
// hasOpts whether it carries choices.
func (s *Server) oneSetRefusal(it Todo, ctx string, hasOpts bool) string {
	if it.Kind != "decision" || it.Set != nil || it.CreatedByID == "" || s.todos == nil {
		return ""
	}
	if !hasOpts {
		if n := contextQuestions(ctx); n >= contextQuestionsMin {
			return fmt.Sprintf("the context lists %d questions: that is %d decisions for the user, and they go to the user as one decision set, one decision per question, each with its own choices. File them with `comebye todo set create --from FILE` (`comebye todo set create --help` shows the JSON)", n, n)
		}
	}
	handoff, since := "", s.todos.now().Add(-oneSetWindow)
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(it.CreatedByID); ok {
			handoff, since = e.ID, e.CreatedAt
		}
	}
	prev, ok := s.todos.openDecisionOf(it.CreatedByID, handoff, since, it.Question)
	if !ok {
		return ""
	}
	if prev.Set != nil {
		return fmt.Sprintf("you already have an open decision set for the user, %s (%q): related decisions go in one set. Add this one to it with `comebye todo set add %s \"QUESTION\" --option \"label|detail\" ... --recommend N`, or list it in your report's \"Decisions for the user\"", prev.ID, oneLine(prev.Question, 80), prev.ID)
	}
	return fmt.Sprintf("you already have an open decision for the user, %s (%q): two or more decisions go to the user as one decision set, not as separate items. File them all, that one too, with `comebye todo set create --from FILE` (`--help` shows the JSON): a decision whose title is %s's question takes %s's place, and the hub drops %s", prev.ID, oneLine(prev.Question, 80), prev.ID, prev.ID, prev.ID)
}

// absorbIntoSet drops the agent's open loose decisions that the new set
// asks again (a decision's title or question is the item's question): the
// set now carries them.
func (t *todoStore) absorbIntoSet(set Todo) {
	if set.Set == nil || set.CreatedByID == "" {
		return
	}
	t.mu.Lock()
	var ids []string
	for _, it := range t.data.Items {
		if it.ID == set.ID || it.Set != nil || it.Kind != "decision" || it.State != TodoOpen || it.Source != SourceAgent || it.CreatedByID != set.CreatedByID {
			continue
		}
		for _, d := range set.Set.Decisions {
			if sameQuestion(it.Question, d.Title) || sameQuestion(it.Question, d.Question) || sameQuestion(oneLine(it.Question, 120), d.Title) {
				ids = append(ids, it.ID)
				break
			}
		}
	}
	t.mu.Unlock()
	for _, id := range ids {
		_, _ = t.close(id, TodoDropped, "hub", "Asked again in decision set "+set.ID+"; answer it there.")
	}
}

// handleSetAddDecision: POST /api/todos/{id}/decisions {question, context,
// options, recommend} adds a decision to an open set that is not yet
// submitted. An agent may add only to a set it filed (or the hub filed from
// its report); a coordinator and the user to any.
func (s *Server) handleSetAddDecision(w http.ResponseWriter, r *http.Request) {
	if s.todoOff(w, r) {
		return
	}
	var b struct {
		Question  string       `json:"question"`
		Context   string       `json:"context"`
		Options   []TodoOption `json:"options"`
		Recommend []int        `json:"recommend"`
		OneWay    bool         `json:"one_way"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	bad := func(code, msg string) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": code, "message": msg})
	}
	q := strings.TrimSpace(strings.ReplaceAll(oneLine(b.Question, 300), "**", ""))
	if q == "" {
		bad("bad_question", "a question is required")
		return
	}
	if vocab.IsJSONObject(b.Context) {
		bad("context_json", vocab.JSONContextMessage)
		return
	}
	opts, recs, err := cleanOptions(b.Options, b.Recommend)
	if err != nil {
		bad("bad_options", err.Error())
		return
	}
	if len(recs) > 1 {
		bad("bad_options", "a decision in a set recommends one option")
		return
	}
	id := r.PathValue("id")
	cur, ok := s.todos.get(id)
	if c := callerOf(r); !ok || (c.tagged && !todoVisible(cur, c.host)) || !s.readScopeOf(r).todo(cur) {
		todoErr(w, errTodoNotFound)
		return
	}
	if c := callerOf(r); c.agent() && !s.callerIsCoordinator(c) {
		me := s.replyID(c)
		owner := cur.CreatedByID == me || (cur.Source == SourceReport && cur.Waiting != nil && cur.Waiting.ID == me)
		if !owner {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "not_your_set", "message": "an agent adds decisions only to a set it filed"})
			return
		}
	}
	out, err := s.todos.mutate(id, func(it *Todo) error {
		switch {
		case it.Set == nil:
			return reqErr(http.StatusConflict, "not_a_set", "that item is not a decision set: file a set with `comebye todo set create`")
		case it.State != TodoOpen || it.Set.SubmittedAt != nil:
			return reqErr(http.StatusConflict, "set_closed", "that set is answered or closed: file a new item")
		}
		for _, d := range it.Set.Decisions {
			if sameQuestion(d.Title, q) || sameQuestion(d.Question, q) {
				return reqErr(http.StatusConflict, "already_asked", fmt.Sprintf("decision %s of the set asks that already", d.ID))
			}
		}
		next := fmt.Sprintf("D%d", len(it.Set.Decisions)+1)
		for n := len(it.Set.Decisions) + 1; it.Set.decision(next) != nil; n++ {
			next = fmt.Sprintf("D%d", n+1)
		}
		dec := SetDecision{ID: next, Title: oneLine(q, 120), Question: q, OneWay: b.OneWay, Options: []SetOption{}}
		if ctx := strings.TrimSpace(oneLine(b.Context, 300)); ctx != "" && len(q) < 300 {
			dec.Question = oneLine(q+" "+ctx, 300)
		}
		if dec.Question == dec.Title {
			dec.Question = ""
		}
		for _, o := range opts {
			dec.Options = append(dec.Options, SetOption{Label: o.Label, Detail: o.Detail})
		}
		if len(recs) == 1 {
			dec.Recommend = recs[0]
		}
		ns := it.Set.clone()
		ns.Decisions = append(append([]SetDecision{}, it.Set.Decisions...), dec)
		chk, err := cleanSet(&TodoSet{Decided: ns.Decided, Risks: ns.Risks, Decisions: ns.Decisions, Facts: ns.Facts, Rules: ns.Rules, Plan: ns.Plan})
		if err != nil {
			return reqErr(http.StatusBadRequest, "bad_set", err.Error())
		}
		ns.Decisions = chk.Decisions
		it.Set = ns
		line := "- **" + dec.ID + " " + dec.Title + "**"
		if one := (&TodoSet{Decisions: []SetDecision{chk.Decisions[len(chk.Decisions)-1]}}).setMarkdown(false); strings.HasPrefix(one, "Decisions:\n") {
			line = strings.TrimPrefix(one, "Decisions:\n")
		}
		it.Context = block(strings.TrimRight(it.Context, "\n")+"\n"+line, todoMaxContext)
		return nil
	})
	if err != nil {
		todoSetErr(w, err)
		return
	}
	writeJSONStatus(w, http.StatusCreated, map[string]any{"todo": s.todoGone(out)})
}
