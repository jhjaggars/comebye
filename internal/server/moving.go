package server

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/state"
)

// While an agent goes from herdr to the stream or back there are seconds in
// which it runs nowhere and no list has it. A message sent then is accepted
// and kept (messages.json) under the id the agent left; followMessages gives
// it to the agent where it runs next, or where it came back when the move did
// not work. For one that leaves a pane the record names the move too
// (outbox.Record.Move), as a pane's id can be another agent's afterwards.

// moving is a move under way: ID is its park record's, which is written once
// the agent has stopped and deleted when the move did not work.
type moving struct{ ID, Pane, Name, Session string }

// is reports whether a is the agent of the move: by its name, or, as herdr can
// clear a name, by its pane and session. An unnamed one is started under a name
// of the restart's for a moment.
func (m moving) is(a herdr.AgentInfo) bool {
	if m.Name != "" && a.Name == m.Name {
		return true
	}
	return a.PaneID == m.Pane && (a.Name == "" || m.Name == "" && strings.HasPrefix(a.Name, restartTempName)) &&
		(a.AgentSession == nil || m.Session == "" || a.AgentSession.Value == m.Session)
}

// movingPanes is the agents on the move, and the panes a prompt is being typed
// into. One lock: a prompt is typed before the move begins, or kept.
type movingPanes struct {
	mu     sync.Mutex
	moves  map[string]moving // by the id the agent leaves
	typing map[string]int
}

// leaves notes that the agent of mv is being moved, until the func it returns
// is called: where the agent runs is settled by then. ok is false, and nothing
// is noted, while a prompt is being typed into its pane or a move of it is
// noted already.
func (m *movingPanes) leaves(mv moving) (settled func(), ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, moves := m.moves[mv.Pane]; moves || m.typing[mv.Pane] > 0 {
		return func() {}, false
	}
	if m.moves == nil {
		m.moves = map[string]moving{}
	}
	m.moves[mv.Pane] = mv
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.moves, mv.Pane)
	}, true
}

// find is the first move under way that match takes.
func (m *movingPanes) find(match func(moving) bool) (moving, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mv := range m.moves {
		if match(mv) {
			return mv, true
		}
	}
	return moving{}, false
}

func (m *movingPanes) left(pane string) bool {
	_, ok := m.find(func(mv moving) bool { return mv.Pane == pane })
	return ok
}

// types claims the pane of the herdr agent a for a prompt, until done is
// called. ok is false when the agent is on the move: nothing is to be typed.
// The mover's own note (withOwnNote) goes in.
func (m *movingPanes) types(ctx context.Context, a herdr.AgentInfo) (done func(), ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if own, _ := ctx.Value(ownNoteKey{}).(bool); !own {
		for _, mv := range m.moves {
			if mv.is(a) {
				return func() {}, false
			}
		}
	}
	if m.typing == nil {
		m.typing = map[string]int{}
	}
	m.typing[a.PaneID]++
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.typing[a.PaneID]--; m.typing[a.PaneID] <= 0 {
			delete(m.typing, a.PaneID)
		}
	}, true
}

type ownNoteKey struct{}

// withOwnNote is the context of the move itself, whose note about it is typed
// before anything else is.
func withOwnNote(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownNoteKey{}, true)
}

// findMove is the move under way that match takes, also one an earlier comebye
// began.
func (s *Server) findMove(match func(moving) bool) (moving, bool) {
	if mv, ok := s.onMove.find(match); ok {
		return mv, true
	}
	if ps := s.parkStore(); ps != nil {
		for _, r := range ps.List(true) {
			if mv := (moving{r.ID, r.PaneID, r.Name, r.Session}); r.Why == park.WhyMoved && match(mv) {
				return mv, true
			}
		}
	}
	// followStarts takes one from the records into onMove: it may have done so
	// between the two looks.
	return s.onMove.find(match)
}

// moveOf is findMove for an agent's name, or the id it leaves.
func (s *Server) moveOf(target string) (moving, bool) {
	return s.findMove(func(mv moving) bool { return target != "" && (mv.Pane == target || mv.Name == target) })
}

// movedJust is how long after a move a message to the id the agent left still
// follows it: the sender may not have heard of the new one.
const movedJust = time.Minute

// leftJust is the move by which the agent left the id pane a moment ago. a is
// who the list still has there.
func (s *Server) leftJust(pane string, a *herdr.AgentInfo) (mv moving, ok bool) {
	ps := s.parkStore()
	if ps == nil {
		return mv, false
	}
	for _, r := range ps.List(false) { // newest first
		if r.Why != park.WhyMoved && !r.Moved || a != nil && a.Name != r.Name || a == nil && r.PaneID != pane {
			continue
		}
		if r.PaneID != pane || r.ResumedAt == nil || time.Since(*r.ResumedAt) > movedJust {
			return mv, false // it came back since, or that is long ago
		}
		return moving{r.ID, r.PaneID, r.Name, r.Session}, true
	}
	return mv, false
}

// movingAway is the move that keeps a message to target from being sent now. a
// is who target names in the list, nil for nobody: the agent as it was, or the
// side it is being started on, which may not come up.
func (s *Server) movingAway(target string, a *herdr.AgentInfo) (mv moving, ok bool) {
	pane := target
	switch {
	case s.messages == nil || s.cfg.Stream.Driver == nil || a != nil && !s.isLocalAgent(*a):
		return mv, false
	case a == nil:
		mv, ok = s.moveOf(target)
	default:
		pane = a.PaneID
		// Its pane can be another agent's by now.
		if mv, ok = s.findMove(func(mv moving) bool { return mv.is(*a) }); ok && pane == mv.Pane && isStreamed(*a) {
			// Begun by an earlier comebye: the stream's own send sees to it.
			// One begun just now stops it, and no message gets in between.
			ok = s.onMove.left(pane)
		}
	}
	if !ok && (a == nil || !isStreamed(*a)) {
		mv, ok = s.leftJust(pane, a)
	}
	return mv, ok
}

// promptMoving is handlePrompt for an agent on the move: the message is kept.
func (s *Server) promptMoving(w http.ResponseWriter, mv moving, a *herdr.AgentInfo, body promptBody, from string) {
	id := body.ID
	if id == "" {
		id = held.NewMessageID()
	}
	to := state.QualifiedID(s.fleet.LocalName(), mv.Pane)
	rec, known := s.messages.PutNew(outbox.Record{Key: messageKey(id), To: to, State: outbox.Pending, Ack: true, Tag: id, Mark: -1, Text: body.Text,
		Move: mv.ID, Name: mv.Name, Session: mv.Session})
	if known && rec.To != to && !s.wentOn(rec.To, to) {
		writeError(w, driver.Errorf(http.StatusConflict, "message_id_used", "message %s went to another agent", id))
		return
	}
	if !known && from != "" {
		s.typed.recordID(id, originAgent, from, to, body.Text)
	}
	if a == nil {
		a = &herdr.AgentInfo{PaneID: mv.Pane, Name: mv.Name, Agent: s.moveKind(mv), Status: herdr.StatusUnknown}
	}
	v, _ := s.messageHere(id)
	writeJSON(w, map[string]any{"agent": *a, "message": v})
}

// leftBehind reports whether the streamed agent id, which just refused a
// message with err, is on the move or has gone: the message is kept for it.
func (s *Server) leftBehind(id string, err error) bool {
	if !driver.IsCode(err, "agent_not_running") && !driver.IsCode(err, "agent_not_read") && !driver.IsCode(err, "agent_not_found") {
		return false
	}
	if _, ok := s.moveOf(id); ok {
		return true
	}
	if _, ok := s.leftJust(id, nil); ok {
		return true
	}
	to, _ := s.movedTo(id)
	return to != nil
}

// whereNow is where the agent runs that message r was sent to and that this
// host's stream does not have: nil when it is nowhere, and waits when it is on
// its way, or parked.
func (s *Server) whereNow(r outbox.Record, pane string) (to *herdr.AgentInfo, waits bool) {
	// Asked first: once it is over, the record says how it ended.
	if s.onMove.left(pane) {
		return nil, true
	}
	if r.Move == "" {
		return s.movedTo(pane)
	}
	ps := s.parkStore()
	if ps == nil {
		return nil, false
	}
	switch rec, ok := ps.Get(r.Move); {
	case ok && rec.Parked():
		return nil, true
	case ok && rec.ResumedPane == "":
		return nil, false
	case ok:
		if a := s.resolveAgent(rec.ResumedPane); a != nil && (a.Name == "" || a.Name == rec.Name) {
			return a, false
		}
		return s.movedTo(rec.ResumedPane) // and on from there
	}
	// The move did not work: the agent is in its pane again, or it went with a
	// later move, or it is at its shell until the restart is asked for again.
	// Another agent in that pane does not get it.
	mv := moving{r.Move, pane, r.Name, r.Session}
	if a := s.resolveAgent(pane); a != nil && mv.is(*a) {
		return a, false
	}
	if to, waits := s.movedFrom(pane, func(p park.Record) bool { return p.Name == r.Name && (r.Name != "" || p.Session == r.Session) }); to != nil || waits {
		return to, waits
	}
	return nil, s.restart.pendingFor(pane) != nil
}

// errOnTheMove holds what comebye itself types for an agent that is on the
// move, as while the user types: the sender keeps it and asks again.
var errOnTheMove = &herdr.Error{Code: "input_busy", Message: "the agent is being moved between herdr and the stream"}

// moveKind is the kind of the agent of a move, for one that is listed nowhere.
func (s *Server) moveKind(mv moving) string {
	if ps := s.parkStore(); ps != nil {
		if rec, ok := ps.Get(mv.ID); ok && rec.Kind != "" {
			return rec.Kind
		}
	}
	if k := streamKind(s.cfg.Stream.Driver.Dir, mv.Pane); k != "" {
		return k
	}
	return claude.Kind
}
