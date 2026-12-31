package server

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/park"
)

// An agent that goes between herdr and the stream gets a new id (a streamed
// agent's is never a pane id: internal/holder/id.go). Its host records the
// move as a park record that says where the agent went, and the hub, which
// knows agents by id, takes everything it keeps for the old id to the new one.
//
// Each move is applied once: the pane it left may hold another agent by the
// next look, and that one's things are its own.

// movesKept is how long a move is remembered, and movesMaxAge how old one may
// be to still be applied. The first is longer, so none is applied twice.
const (
	movesKept   = 90 * 24 * time.Hour
	movesMaxAge = 30 * 24 * time.Hour
)

// agentMoves keeps agent-moves.json: the record of each move that was
// applied, with when.
type agentMoves struct {
	mu   sync.Mutex
	path string // "" keeps it in memory
	done map[string]time.Time
	// broken: the file could not be read, so what was applied is not known:
	// nothing is, rather than twice.
	broken bool
}

func agentMovesPath(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "agent-moves.json")
}

func openAgentMoves(path string) *agentMoves {
	m := &agentMoves{path: path, done: map[string]time.Time{}}
	if path == "" {
		return m
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return m
	}
	if err == nil {
		err = json.Unmarshal(b, &m.done)
	}
	if err != nil {
		log.Printf("agent moves: %s: %v (what is kept for an agent that moves stays at its old id until this is mended)", path, err)
		m.broken = true
	}
	if m.done == nil {
		m.done = map[string]time.Time{}
	}
	return m
}

// agentMove is one move: from and to are fleet ids on one host.
type agentMove struct {
	key, name string
	from, to  string
	rec       parkedRecord
	at        time.Time
}

// movesIn are the moves in recs, oldest first: resumed records with a held id
// on exactly one side.
func movesIn(recs []parkedRecord, now time.Time) []agentMove {
	var out []agentMove
	for _, pr := range recs {
		r := pr.Rec
		if r.Parked() || r.ResumedPane == "" || r.ResumedAt == nil || now.Sub(*r.ResumedAt) > movesMaxAge ||
			holder.ValidID(r.PaneID) == holder.ValidID(r.ResumedPane) {
			continue
		}
		out = append(out, agentMove{key: pr.Host + "/" + r.ID, name: r.Name, from: pr.Host + "/" + r.PaneID, to: pr.Host + "/" + r.ResumedPane, rec: pr, at: *r.ResumedAt})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

// wentOn reports whether the agent that had the fleet id from has to now, by
// moves and resumes on its host.
func (s *Server) wentOn(from, to string) bool {
	host := idHost(from)
	if host != idHost(to) {
		return false
	}
	recs := s.parkSnapshot()
	cur, name := paneOf(from), ""
	var since time.Time // a pane's older records are another agent's
	for range recs {
		var last *park.Record
		for i := range recs {
			r := &recs[i].Rec
			if recs[i].Host == host && r.PaneID == cur && !r.ParkedAt.Before(since) && (name == "" || r.Name == name) && (last == nil || r.ParkedAt.After(last.ParkedAt)) {
				last = r
			}
		}
		if last == nil || last.Parked() || last.ResumedPane == "" || last.ResumedPane == cur {
			return false
		}
		if last.ResumedPane == paneOf(to) {
			return true
		}
		cur, name, since = last.ResumedPane, last.Name, *last.ResumedAt
	}
	return false
}

// followMoves applies the moves in recs that were not applied yet.
func (s *Server) followMoves(recs []parkedRecord, agents []herdr.AgentInfo) {
	moves := movesIn(recs, time.Now())
	if len(moves) == 0 || s.moves == nil {
		return
	}
	m := s.moves
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.broken {
		return
	}
	changed := false
	for i, mv := range moves {
		if _, ok := m.done[mv.key]; ok {
			continue
		}
		// Seen at its new place, or known to have gone on from there.
		_, live := resumedID(mv.rec, agents)
		for _, later := range moves[i+1:] {
			live = live || later.from == mv.to
		}
		if !live {
			continue
		}
		if err := s.agentMoved(mv, agents); err != nil {
			log.Printf("agent moves: %s went to %s: %v (tried again)", mv.from, mv.to, err)
			continue // each part may be done again
		}
		m.done[mv.key], changed = time.Now().UTC(), true
	}
	if !changed || m.path == "" {
		return
	}
	for k, at := range m.done {
		if time.Since(at) > movesKept {
			delete(m.done, k)
		}
	}
	if err := writeFileAtomic(m.path, m.done); err != nil {
		log.Printf("agent moves: %v", err)
	}
}

// agentMoved takes what the hub keeps for mv.from to mv.to.
func (s *Server) agentMoved(mv agentMove, agents []herdr.AgentInfo) error {
	var errs []error
	fail := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	from, to, r := mv.from, mv.to, mv.rec.Rec
	if s.ledger != nil {
		where := ledger.Where{AgentID: to, PaneID: r.ResumedPane}
		for _, a := range agents {
			if a.ID == to {
				where.WorkspaceID = a.WorkspaceID
			}
		}
		if e, ok := s.ledger.ByAgent(from); ok && (e.AgentName == "" || e.AgentName == mv.name) {
			_, err := s.ledger.NotePark(from, ledger.ParkEvent{ID: r.ID, Event: "parked", At: r.ParkedAt, Pane: r.PaneID, Freed: r.BuildFreed}, nil)
			fail(err)
			_, err = s.ledger.NotePark(from, ledger.ParkEvent{ID: r.ID, Event: "resumed", At: mv.at, Pane: r.ResumedPane}, nil)
			fail(err)
		}
		_, err := s.ledger.AgentMoved(from, where, mv.name, mv.at)
		fail(err)
	}
	if s.todos != nil {
		fail(s.todos.AgentMoved(from, to, mv.name, mv.at))
	}
	if s.pages != nil {
		_, err := s.pages.AgentMoved(from, to, mv.name+" ("+from+")", mv.at)
		fail(err)
	}
	if s.pq != nil {
		fail(s.pq.agentMoved(from, to, mv.name, mv.at))
	}
	fail(s.roles.agentMoved(from, to, mv.name))
	fail(s.askers.agentMoved(from, to, mv.name, mv.at))
	fail(s.chats.agentMoved(from, to))
	fail(s.pins.agentMoved(from, to, mv.at))
	fail(s.resets.agentMoved(from, to, mv.name, mv.at))
	s.relay.agentMoved(from, to, mv.name)
	s.typed.agentMoved(from, to, mv.at)
	if s.summaries != nil {
		s.summaries.store.agentMoved(from, to)
	}
	return errors.Join(errs...)
}

// agentMoved: what waits for the agent, and what it sent and is told about.
func (q *promptQueue) agentMoved(from, to, name string, at time.Time) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	changed := false
	for i := range q.data.Items {
		it := &q.data.Items[i]
		if it.State == QueuePending && it.Agent == from && (it.Name == "" || it.Name == name) {
			now := q.now()
			it.Agent, it.Parked, it.Resumed, changed = to, false, &now, true
		}
		if it.FromID == from && !it.At.After(at) {
			it.FromID, it.From, changed = to, strings.ReplaceAll(it.From, "("+from+")", "("+to+")"), true
		}
	}
	if !changed {
		return nil
	}
	return q.save()
}

// agentMoved: a role, and the scope a removed coordinator is held to, go
// where the agent goes: it must not lose a limit by moving.
func (s *roleStore) agentMoved(from, to, name string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadRetiredLocked()
	var errs []error
	if r, ok := s.data[from]; ok && (r.Name == "" || r.Name == name) {
		delete(s.data, from)
		s.data[to] = r
		errs = append(errs, s.saveLocked())
	}
	if rc, ok := s.retired[from]; ok && (rc.Name == "" || rc.Name == name) {
		delete(s.retired, from)
		s.retired[to] = rc
		if s.path != "" {
			errs = append(errs, writeFileAtomic(retiredPath(s.path), s.retired))
		}
	}
	return errors.Join(errs...)
}

func (s *askerStore) agentMoved(from, to, name string, at time.Time) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	if a, ok := s.data[from]; ok && (a.Name == "" || a.Name == name) && !a.At.After(at) {
		delete(s.data, from)
		s.data[to], changed = a, true
	}
	for k, a := range s.data {
		if a.Coord.AgentID == from && (a.Coord.Name == "" || a.Coord.Name == name) && !a.At.After(at) {
			a.Coord.AgentID = to
			s.data[k], changed = a, true
		}
	}
	if !changed || s.path == "" {
		return nil
	}
	return writeFileAtomic(s.path, s.data)
}

func (s *chatStore) agentMoved(from, to string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for page, r := range s.data {
		if r.Agent == from {
			r.Agent = to
			s.data[page], changed = r, true
		}
	}
	if !changed {
		return nil
	}
	return writeFileAtomic(s.path, s.data)
}

func (s *pinStore) agentMoved(from, to string, at time.Time) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.data[from]
	if !ok || p.At.After(at) {
		return nil
	}
	delete(s.data, from)
	s.data[to] = p
	if s.path == "" {
		return nil
	}
	return writeFileAtomic(s.path, s.data)
}

func (s *typedStore) agentMoved(from, to string, at time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for i := range s.recs {
		if r := &s.recs[i]; r.To == from && !r.At.After(at) {
			r.To, changed = to, true
		}
	}
	if changed {
		s.saveLocked()
	}
}

func (st *summaryStore) agentMoved(from, to string) {
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.doc.Results {
		if r := &st.doc.Results[i]; r.Agent == from {
			r.Agent, st.dirty, st.shown = to, true, true
		}
	}
	if c := st.doc.Agents[from]; c != nil {
		delete(st.doc.Agents, from)
		st.doc.Agents[to], st.dirty = c, true
	}
}
