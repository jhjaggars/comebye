package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// "Is NAME still needed?" (#154, the ladder's last step for standing work).
//
// A standing worker (a declared --standing role, or a loop) is held: no
// clock parks, archives or removes it. That is right while it shepherds a
// PR or waits on a decision, and wrong once the reason is gone and nobody
// noticed. So the janitor's stillneeded stage (hourly) asks the user once:
// a standing worker whose last word (a progress note or a report, else its
// start: ledger.Entry.NeededSince) is DefaultStillNeededAfter (7 days) old
// gets exactly one to-do, waiting on it, so the user's answer reaches the
// worker. It closes itself when the worker writes a note or a report, stops
// standing, or ends. The ledger records the quiet spell it asked about
// (Entry.NeededAsked), so the question is not asked again, after the user
// answers or after the to-do is pruned, until the worker speaks and then
// goes quiet for another week.
//
// Nothing is marked or removed: the user decides (Remove, or tell it to
// stop standing).

const (
	// DefaultStillNeededAfter is how long a standing worker may go without a
	// progress note or a report before the hub asks whether it is still needed.
	DefaultStillNeededAfter = 7 * 24 * time.Hour

	// SourceStillNeeded marks the "Is NAME still needed?" item.
	SourceStillNeeded = "hub-still-needed"

	stillNeededTick = time.Hour
)

func stillNeededKey(id string, since time.Time) string {
	return SourceStillNeeded + ":" + id + "@" + since.UTC().Format(time.RFC3339)
}

// stillNeededAfter is the quiet time that files the to-do.
func (s *Server) stillNeededAfter() time.Duration {
	if s.cfg.TestMode && s.cfg.TestStillNeededAfter > 0 {
		return s.cfg.TestStillNeededAfter
	}
	return DefaultStillNeededAfter
}

// stillNeededStep files the one to-do for each standing worker quiet past
// the threshold, and closes the ones that no longer apply. It returns how
// many it filed.
func (s *Server) stillNeededStep(_ context.Context, agents []herdr.AgentInfo, now time.Time) int {
	if s.ledger == nil || s.todos == nil {
		return 0
	}
	after := s.stillNeededAfter()
	fleet := map[string]herdr.AgentInfo{}
	for _, a := range agents {
		fleet[state.AgentKey(&a)] = a
	}
	n := 0
	for _, e := range s.ledger.Entries() {
		if !stillNeededCandidate(e) {
			continue
		}
		since := e.NeededSince()
		if now.Sub(since) < after {
			continue
		}
		if e.NeededAsked != nil && !since.After(*e.NeededAsked) {
			continue // asked about this quiet spell already
		}
		a, ok := fleet[e.AgentID]
		if !ok {
			continue // not in the fleet now (its host is down): the next pass decides
		}
		if s.stillNeededFile(a, e, since, now) {
			n++
		}
	}
	s.stillNeededClose()
	return n
}

// stillNeededCandidate: a standing worker with a session, not marked.
func stillNeededCandidate(e ledger.Entry) bool {
	if e.StandingRole() == "" || e.AgentID == "" || e.Mark != nil {
		return false
	}
	switch e.Status {
	case ledger.Running, ledger.Finished:
		return true
	}
	return false
}

// stillNeededFile files the item and records the quiet spell it asks about.
func (s *Server) stillNeededFile(a herdr.AgentInfo, e ledger.Entry, since, now time.Time) bool {
	id := e.AgentID
	key := stillNeededKey(id, since)
	if !s.todos.WantsAuto(key, id) {
		if s.todos.HasAutoKey(key) {
			_, _ = s.ledger.SetNeededAsked(e.ID, since) // filed before the ledger said so
		}
		return false // filed already, or an item already waits on this agent
	}
	name := autoName(a)
	days := int(now.Sub(since).Hours() / 24)
	var b strings.Builder
	fmt.Fprintf(&b, "**%s** is standing by (_%s_) and has sent no progress note or report for %s, since %s.",
		mdSafe(name), mdSafe(oneLine(e.StandingRole(), 200)), stillNeededAge(now.Sub(since), days), since.Local().Format("Jan 2 15:04"))
	b.WriteString(" A standing agent is held: nothing parks, archives or removes it by itself.\n\n")
	b.WriteString("If it is still needed, say so (your answer is sent to it) and it stays as it is. If not, tell it to stop standing (`comebye standing clear`), or remove it from its menu. This item closes when it sends a note or a report, stops standing, or ends. It is asked once: not again until it has spoken and then been quiet for another week.")
	if e.Branch != "" {
		fmt.Fprintf(&b, "\n\nHandoff %s on `%s`.", e.ID, mdSafe(e.Branch))
	}
	it := todo.Todo{
		Question:  oneLine("Is "+name+" still needed? A standing agent with no progress note for "+stillNeededAge(now.Sub(since), days), todo.TodoMaxQuestion),
		Context:   block(b.String(), todo.TodoMaxContext),
		Kind:      "decision",
		Links:     []todo.TodoLink{{Label: "Open " + oneLine(name, 60), URL: s.autoAgentLink(a)}},
		Waiting:   &todo.TodoAgent{ID: id, Name: a.Name, Instance: s.hostInstance(a.Host)},
		CreatedBy: todo.AutoCreator,
		Source:    SourceStillNeeded,
		AutoKey:   key,
	}
	out, err := s.todos.AddAuto(it)
	switch {
	case err == nil:
		log.Printf("still needed: %s for %s (no note since %s)", out.ID, id, since.Format(time.RFC3339))
	case errors.Is(err, todo.ErrAutoDup):
	case errors.Is(err, todo.ErrAutoCap), errors.Is(err, todo.ErrAutoHuman), errors.Is(err, todo.ErrTodoFull):
		return false // try again on a later pass
	default:
		log.Printf("still needed: %s: %v", id, err)
		return false
	}
	if _, err := s.ledger.SetNeededAsked(e.ID, since); err != nil {
		log.Printf("still needed: record %s: %v", e.ID, err)
	}
	return err == nil
}

func stillNeededAge(d time.Duration, days int) string {
	switch {
	case days == 1:
		return "1 day"
	case days > 1:
		return fmt.Sprintf("%d days", days)
	}
	return roundMinutes(d) // the dev harness's short clock
}

// stillNeededClose closes the open items whose agent spoke, stopped standing
// or ended.
func (s *Server) stillNeededClose() {
	for _, it := range s.todos.List("") {
		if it.State != todo.TodoOpen || it.Source != SourceStillNeeded || it.Waiting == nil {
			continue
		}
		reason := ""
		e, ok := s.ledger.ByAgent(it.Waiting.ID)
		switch {
		case !ok || !e.Active():
			reason = "the agent has ended"
		case e.Mark != nil:
			reason = "the agent is marked ready to remove"
		case e.StandingRole() == "":
			reason = "the agent is no longer standing"
		case e.NeededAsked != nil && e.NeededSince().After(*e.NeededAsked):
			reason = "the agent sent a progress note or a report"
		}
		if reason != "" {
			if _, err := s.todos.Close(it.ID, todo.TodoDropped, todo.AutoCreator, reason); err != nil && !errors.Is(err, todo.ErrTodoClosed) {
				log.Printf("still needed: close %s: %v", it.ID, err)
			}
		}
	}
}
