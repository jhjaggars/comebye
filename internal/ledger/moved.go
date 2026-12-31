package ledger

import "time"

// AgentMoved follows a worker that went from agent id from to to on its host
// (between herdr and the stream, which changes the id): its own entry, and
// what else names it, as the shepherd others report to, a mark, a keep or a
// record that its work is captured. name is the agent's: an entry of another
// agent at the same id stays. What was written after at is another agent's
// that has the id now. It reports whether anything changed.
func (s *Store) AgentMoved(from string, to Where, name string, at time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	is := func(id, n string, t time.Time) bool {
		return id == from && (n == "" || name == "" || n == name) && !t.After(at)
	}
	changed := false
	mark := func(m *Mark) {
		m.AgentID, m.PaneID, m.WorkspaceID, changed = to.AgentID, to.PaneID, to.WorkspaceID, true
	}
	for _, e := range s.data.Entries {
		if is(e.AgentID, e.AgentName, e.CreatedAt) {
			e.AgentID, e.PaneID, e.WorkspaceID, changed = to.AgentID, to.PaneID, to.WorkspaceID, true
		}
		if e.Mark != nil && is(e.Mark.AgentID, e.Mark.Name, e.Mark.At) {
			m := *e.Mark
			mark(&m)
			e.Mark = &m
		}
		if r := e.ReplyTo; r != nil && is(r.AgentID, r.Name, e.CreatedAt) {
			e.ReplyTo, changed = &Ref{AgentID: to.AgentID, Name: r.Name}, true
		}
	}
	for _, p := range s.data.Plans {
		if r := p.ReplyTo; r != nil && is(r.AgentID, r.Name, time.Time{}) {
			p.ReplyTo, changed = &Ref{AgentID: to.AgentID, Name: r.Name}, true
		}
	}
	for _, m := range s.data.Marks {
		if is(m.AgentID, m.Name, m.At) {
			mark(m)
		}
	}
	for _, k := range s.data.Kept {
		if is(k.AgentID, k.Name, k.At) {
			k.AgentID, changed = to.AgentID, true
		}
	}
	for _, u := range s.data.Unmarks {
		if is(u.AgentID, u.Name, u.At) {
			u.AgentID, changed = to.AgentID, true
		}
	}
	for i := range s.data.Deliveries {
		if d := s.data.Deliveries[i]; is(d.AgentID, d.Name, d.At) {
			d.AgentID, changed = to.AgentID, true
		}
	}
	if !changed {
		return false, nil
	}
	return true, s.save()
}
