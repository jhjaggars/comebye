package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/vocab"
)

// One rule for an agent's questions to the user: two or more related
// decisions reach the user as one decision set, whichever way they come.
// The report path is in reportdecisions.go. Here:
//
//   - `todo add --kind decision` by an agent that is not a coordinator is
//     refused when the agent already has an open decision for the user (in
//     this handoff, or for an agent outside a handoff in the last
//     OneSetWindow), and when its context is a numbered list of several
//     questions. The refusal points at `todo set create` and, for an open
//     set, at `todo set add`.
//   - `todo set add ID` adds a decision to an open set, before it is
//     submitted.
//   - A set filed by an agent takes in the agent's own open loose decision
//     whose question is one of the set's decisions (it is dropped, with a
//     pointer to the set).

// oneSetRefusal is why an agent's new decision is refused, "" to file it.
// it is the item about to be filed (CreatedByID set), ctx its context and
// hasOpts whether it carries choices.
func (s *Server) oneSetRefusal(it todo.Todo, ctx string, hasOpts bool) string {
	if it.Kind != "decision" || it.Set != nil || it.CreatedByID == "" || s.todos == nil {
		return ""
	}
	if !hasOpts {
		if n := todo.ContextQuestions(ctx); n >= todo.ContextQuestionsMin {
			return fmt.Sprintf("the context lists %d questions: that is %d decisions for the user, and they go to the user as one decision set, one decision per question, each with its own choices. File them with `comebye todo set create --from FILE` (`comebye todo set create --help` shows the JSON)", n, n)
		}
	}
	handoff, since := "", s.todos.Now().Add(-todo.OneSetWindow)
	if s.ledger != nil {
		if e, ok := s.ledger.ByAgent(it.CreatedByID); ok {
			handoff, since = e.ID, e.CreatedAt
		}
	}
	prev, ok := s.todos.OpenDecisionOf(it.CreatedByID, handoff, since, it.Question)
	if !ok {
		return ""
	}
	if prev.Set != nil {
		return fmt.Sprintf("you already have an open decision set for the user, %s (%q): related decisions go in one set. Add this one to it with `comebye todo set add %s \"QUESTION\" --option \"label|detail\" ... --recommend N`, or list it in your report's \"Decisions for the user\"", prev.ID, oneLine(prev.Question, 80), prev.ID)
	}
	return fmt.Sprintf("you already have an open decision for the user, %s (%q): two or more decisions go to the user as one decision set, not as separate items. File them all, that one too, with `comebye todo set create --from FILE` (`--help` shows the JSON): a decision whose title is %s's question takes %s's place, and the hub drops %s", prev.ID, oneLine(prev.Question, 80), prev.ID, prev.ID, prev.ID)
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
		Question  string            `json:"question"`
		Context   string            `json:"context"`
		Options   []todo.TodoOption `json:"options"`
		Recommend []int             `json:"recommend"`
		OneWay    bool              `json:"one_way"`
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
	opts, recs, err := todo.CleanOptions(b.Options, b.Recommend)
	if err != nil {
		bad("bad_options", err.Error())
		return
	}
	if len(recs) > 1 {
		bad("bad_options", "a decision in a set recommends one option")
		return
	}
	id := r.PathValue("id")
	cur, ok := s.todos.Get(id)
	if c := callerOf(r); !ok || (c.tagged && !todoVisible(cur, c.host)) || !s.readScopeOf(r).todo(cur) {
		todoErr(w, todo.ErrTodoNotFound)
		return
	}
	if c := callerOf(r); c.agent() && !s.callerIsCoordinator(c) {
		me := s.replyID(c)
		owner := cur.CreatedByID == me || (cur.Source == todo.SourceReport && cur.Waiting != nil && cur.Waiting.ID == me)
		if !owner {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "not_your_set", "message": "an agent adds decisions only to a set it filed"})
			return
		}
	}
	out, err := s.todos.Mutate(id, func(it *todo.Todo) error {
		switch {
		case it.Set == nil:
			return todo.ReqErr(http.StatusConflict, "not_a_set", "that item is not a decision set: file a set with `comebye todo set create`")
		case it.State != todo.TodoOpen || it.Set.SubmittedAt != nil:
			return todo.ReqErr(http.StatusConflict, "set_closed", "that set is answered or closed: file a new item")
		}
		for _, d := range it.Set.Decisions {
			if todo.SameQuestion(d.Title, q) || todo.SameQuestion(d.Question, q) {
				return todo.ReqErr(http.StatusConflict, "already_asked", fmt.Sprintf("decision %s of the set asks that already", d.ID))
			}
		}
		next := fmt.Sprintf("D%d", len(it.Set.Decisions)+1)
		for n := len(it.Set.Decisions) + 1; it.Set.Decision(next) != nil; n++ {
			next = fmt.Sprintf("D%d", n+1)
		}
		dec := todo.SetDecision{ID: next, Title: oneLine(q, 120), Question: q, OneWay: b.OneWay, Options: []todo.SetOption{}}
		if ctx := strings.TrimSpace(oneLine(b.Context, 300)); ctx != "" && len(q) < 300 {
			dec.Question = oneLine(q+" "+ctx, 300)
		}
		if dec.Question == dec.Title {
			dec.Question = ""
		}
		for _, o := range opts {
			dec.Options = append(dec.Options, todo.SetOption{Label: o.Label, Detail: o.Detail})
		}
		if len(recs) == 1 {
			dec.Recommend = recs[0]
		}
		ns := it.Set.Clone()
		ns.Decisions = append(append([]todo.SetDecision{}, it.Set.Decisions...), dec)
		chk, err := todo.CleanSet(&todo.TodoSet{Decided: ns.Decided, Risks: ns.Risks, Decisions: ns.Decisions, Facts: ns.Facts, Rules: ns.Rules, Plan: ns.Plan})
		if err != nil {
			return todo.ReqErr(http.StatusBadRequest, "bad_set", err.Error())
		}
		ns.Decisions = chk.Decisions
		it.Set = ns
		line := "- **" + dec.ID + " " + dec.Title + "**"
		if one := (&todo.TodoSet{Decisions: []todo.SetDecision{chk.Decisions[len(chk.Decisions)-1]}}).SetMarkdown(false); strings.HasPrefix(one, "Decisions:\n") {
			line = strings.TrimPrefix(one, "Decisions:\n")
		}
		it.Context = block(strings.TrimRight(it.Context, "\n")+"\n"+line, todo.TodoMaxContext)
		return nil
	})
	if err != nil {
		todoSetErr(w, err)
		return
	}
	writeJSONStatus(w, http.StatusCreated, map[string]any{"todo": s.todoGone(out)})
}
