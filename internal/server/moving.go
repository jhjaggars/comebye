package server

import (
	"net/http"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/claude"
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
type moving struct{ ID, Pane, Name string }

// leaves notes that the agent in pane is being moved, until the func it
// returns is called: where the agent runs is settled by then.
func (s *Server) leaves(id, pane, name string) (settled func()) {
	s.onMove.Store(pane, moving{id, pane, name})
	return func() { s.onMove.Delete(pane) }
}

// moveOf is the move under way of the agent target names (its name, or the id
// it leaves), also one an earlier comebye began.
func (s *Server) moveOf(target string) (mv moving, ok bool) {
	if target == "" {
		return mv, false
	}
	s.onMove.Range(func(_, v any) bool {
		m := v.(moving)
		if ok = m.Pane == target || m.Name == target; ok {
			mv = m
		}
		return !ok
	})
	if ps := s.parkStore(); !ok && ps != nil {
		for _, r := range ps.List(true) {
			if r.Why == park.WhyMoved && (r.PaneID == target || r.Name == target) {
				return moving{r.ID, r.PaneID, r.Name}, true
			}
		}
	}
	return mv, ok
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
		if r.Why != park.WhyMoved || a != nil && a.Name != r.Name || a == nil && r.PaneID != pane {
			continue
		}
		if r.PaneID != pane || r.ResumedAt == nil || time.Since(*r.ResumedAt) > movedJust {
			return mv, false // it came back since, or that is long ago
		}
		return moving{r.ID, r.PaneID, r.Name}, true
	}
	return mv, false
}

// movingAway is the move that keeps a message to target from being sent now. a
// is who target names in the list, nil for nobody: the agent as it was, or the
// side it is being started on, which may not come up.
func (s *Server) movingAway(target string, a *herdr.AgentInfo) (moving, bool) {
	mv, ok := s.moveOf(target)
	if a != nil {
		if !s.isLocalAgent(*a) {
			return mv, false
		}
		if !ok {
			if mv, ok = s.moveOf(a.PaneID); !ok {
				mv, ok = s.moveOf(a.Name)
			}
		}
		if ok && a.PaneID == mv.Pane && isStreamed(*a) {
			// Begun by an earlier comebye: the stream's own send sees to it.
			// One begun just now stops it, and no message gets in between.
			_, ok = s.onMove.Load(mv.Pane)
		}
	}
	if !ok && (a == nil || !isStreamed(*a)) {
		pane := target
		if a != nil {
			pane = a.PaneID
		}
		mv, ok = s.leftJust(pane, a)
	}
	return mv, ok && s.messages != nil && s.cfg.Stream.Driver != nil
}

// promptMoving is handlePrompt for an agent on the move: the message is kept.
func (s *Server) promptMoving(w http.ResponseWriter, mv moving, a *herdr.AgentInfo, body promptBody, from string) {
	id := body.ID
	if id == "" {
		id = claude.NewMessageID()
	}
	to := state.QualifiedID(s.fleet.LocalName(), mv.Pane)
	if _, known := s.messages.Get(messageKey(id)); !known {
		if from != "" {
			s.typed.recordID(id, originAgent, from, to, body.Text)
		}
		s.messages.Put(outbox.Record{Key: messageKey(id), To: to, State: outbox.Pending, Ack: true, Tag: id, Mark: -1, Text: body.Text, Move: mv.ID})
	}
	if a == nil {
		a = &herdr.AgentInfo{PaneID: mv.Pane, Name: mv.Name, Agent: claude.Kind, Status: herdr.StatusUnknown}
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
	to, _ := s.movedTo(id)
	return to != nil
}

// whereNow is where the agent runs that message r was sent to and that this
// host's stream does not have: nil when it is nowhere, and waits when it is on
// its way, or parked.
func (s *Server) whereNow(r outbox.Record, pane string) (to *herdr.AgentInfo, waits bool) {
	if r.Move == "" {
		return s.movedTo(pane)
	}
	// Asked first: once it is over, the record says how it ended.
	if _, ok := s.onMove.Load(pane); ok {
		return nil, true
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
	// The move did not work: the agent is in its pane again, or at its shell
	// until the restart is asked for again.
	if a := s.resolveAgent(pane); a != nil {
		return a, false
	}
	return nil, s.restart.pendingFor(pane) != nil
}

// errOnTheMove holds what comebye itself types for an agent that is leaving its
// pane, as while the user types: the sender keeps it and asks again.
var errOnTheMove = &herdr.Error{Code: "input_busy", Message: "the agent is being moved to the stream"}

// leavingPane reports whether the herdr agent a is on its way to the stream.
func (s *Server) leavingPane(a herdr.AgentInfo) bool {
	_, ok := s.onMove.Load(a.PaneID)
	return ok
}
