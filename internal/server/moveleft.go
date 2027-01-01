package server

import (
	"context"
	"log"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/state"
)

// A comebye that stops while it resumes or moves an agent leaves it halfway:
// the new side may have started, and no record says so. The record says where
// the agent was being started (park.Record.Going), and the next comebye looks
// there and finishes: until then nothing else starts that session.

// setGoing writes where the record id's agent is being started, "" for
// nowhere (any more).
func (s *Server) setGoing(id, where string) {
	if _, err := s.parkStore().Update(id, func(r *park.Record) { r.Going = where }); err != nil {
		log.Printf("park: record %s: %v", id, err)
	}
}

// followStarts finishes what an earlier comebye began. seen is since when
// this one has looked for the agent of a record.
func (s *Server) followStarts(ctx context.Context, seen map[string]time.Time) {
	ps := s.parkStore()
	if ps == nil {
		return
	}
	for _, rec := range ps.List(true) {
		moved := rec.Why == park.WhyMoved
		if ctx.Err() != nil || rec.Going == "" && !moved {
			continue
		}
		if _, busy := s.starting.LoadOrStore(rec.ID, true); busy {
			continue
		}
		settled := func() {}
		if moved { // messages to it wait for the end of this, as in any move
			settled, _ = s.onMove.leaves(moving{rec.ID, rec.PaneID, rec.Name, rec.Session})
		}
		done, resume := s.followStart(ctx, rec.ID, seen)
		if done {
			delete(seen, rec.ID)
		}
		s.starting.Delete(rec.ID)
		if !resume {
			settled()
		} else { // it claims the start itself
			s.spawn(func() {
				defer settled()
				ctx, cancel := driveCtx(withOwnNote(context.Background()))
				defer cancel()
				if _, lerr := s.resumeAgent(ctx, resumeBody{ID: rec.ID}); lerr != nil {
					log.Printf("park: %s, whose restart was cut short, stays parked: %s", rec.Name, lerr.message)
				}
			})
		}
	}
}

// followStart does one record, whose start the caller has claimed. done is
// false to be asked again; resume says that the agent is parked and is to be
// resumed.
func (s *Server) followStart(ctx context.Context, id string, seen map[string]time.Time) (done, resume bool) {
	ps := s.parkStore()
	// Read again: it was listed before the claim.
	rec, ok := ps.Get(id)
	moved := rec.Why == park.WhyMoved
	if !ok || !rec.Parked() || rec.Going == "" && !moved {
		return true, false
	}
	switch d := s.streamerOf(rec.Going); {
	case holder.ValidID(rec.Going):
		if d.ToRun(rec.Going) {
			s.finishStart(ctx, rec, rec.Going, moved)
			return true, false
		}
		if holder.Held(s.cfg.Stream.Driver.Dir, rec.Going) {
			return false, false // it is ending
		}
		if rec.Going == rec.PaneID {
			if err := d.Repark(rec.PaneID); err != nil {
				log.Printf("park: record %s: %v", rec.ID, err)
				return false, false
			}
		} else {
			d.Forget(rec.Going)
		}
	case rec.Going == park.GoingHerdr:
		live, err := s.drivers.Fallback().List(ctx)
		if err != nil {
			return false, false
		}
		for _, a := range live {
			if a.Name == rec.Name && a.Agent == rec.Kind && (a.AgentSession == nil || a.AgentSession.Value == rec.Session) {
				s.parkStore().NoteLaunch(rec.Name, rec.Kind, rec.LaunchArgs, time.Now())
				s.finishStart(ctx, rec, a.PaneID, moved)
				return true, false
			}
		}
		// herdr may still be starting it, or itself.
		if seen[rec.ID].IsZero() {
			seen[rec.ID] = time.Now()
		}
		if time.Since(seen[rec.ID]) < s.startLost {
			return false, false
		}
	}
	if moved && s.streamerOf(rec.PaneID).ToRun(rec.PaneID) {
		_ = ps.Delete(rec.ID) // it was never stopped
		return true, false
	}
	// Nothing was started: it is parked. One that was only to be restarted is
	// not left so.
	if _, err := ps.Update(rec.ID, func(r *park.Record) {
		if r.Going = ""; moved {
			r.Why, r.Moved = "", true
		}
	}); err != nil {
		log.Printf("park: record %s: %v", rec.ID, err)
		return false, false
	}
	log.Printf("park: the start of %s was cut short by a restart of comebye; it is parked%s", rec.Name, map[bool]string{true: ", and resumed now"}[moved])
	return true, moved
}

// finishStart writes down that rec's agent runs as pane, and tells it.
func (s *Server) finishStart(ctx context.Context, rec park.Record, pane string, moved bool) {
	log.Printf("park: %s runs as %s: its start was finished after a restart of comebye", rec.Name, pane)
	s.chatTokens.movePane(rec.PaneID, pane)
	s.wentTo(rec, pane)
	note := ""
	if holder.ValidID(rec.PaneID) && !holder.ValidID(pane) {
		note = s.leaveCut(rec.PaneID)
	}
	switch {
	case note != "":
	case moved && holder.ValidID(pane):
		note = streamRestartNote(movedToStream)
	case moved:
		note = streamRestartNote(movedToHerdr)
	default:
		note = s.catchUpNote(ctx, rec, rec.Worktree, time.Now().UTC())
	}
	if moved && !holder.ValidID(rec.PaneID) {
		s.closeLeftPane(ctx, rec.PaneID)
	}
	s.fleet.Changed()
	s.spawn(func() {
		ctx, cancel := context.WithTimeout(withOwnNote(context.Background()), driveWait)
		defer cancel()
		// Listed first: a message goes to an agent the hub knows.
		id := state.QualifiedID(s.fleet.LocalName(), pane)
		for i := 0; i < 50 && s.resolveAgent(pane) == nil && ctx.Err() == nil; i++ {
			time.Sleep(200 * time.Millisecond)
		}
		if _, err := s.deliverOrQueue(ctx, id, orDefault(rec.Name, pane), note); err != nil {
			log.Printf("park: %s was not told that it was restarted: %v", rec.Name, err)
		}
	})
}

// closeLeftPane closes the pane an agent left for the stream, unless one runs
// in it.
func (s *Server) closeLeftPane(ctx context.Context, pane string) {
	live, err := s.drivers.Fallback().List(ctx)
	if err != nil {
		return
	}
	for _, a := range live {
		if a.PaneID == pane {
			return
		}
	}
	if err := s.drivers.Fallback().Stop(ctx, herdr.AgentInfo{PaneID: pane}); err != nil {
		log.Printf("restart: closing %s, which its agent left for the stream: %v", pane, err)
	}
}

// leaveCut is what to tell the agent that ran as id over the stream and runs
// in herdr now, when a turn of it was cut off there; "" when none was. In herdr
// its record cannot carry the cut, so this is the one time it is told.
func (s *Server) leaveCut(id string) string {
	c := s.streamerOf(id).CutOf(id)
	if c == nil {
		return ""
	}
	key := messageKey(cutMessageID(herdr.AgentInfo{PaneID: id, Cut: c}))
	s.messages.Drop(key) // else it would follow the agent and say it again
	return cutNoteHerdr(streamKind(s.cfg.Stream.Driver.Dir, id), *c)
}
