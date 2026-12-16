package ledger

import "time"

const (
	// unmarkKeep is how long a standalone unmark record is kept.
	unmarkKeep = 7 * 24 * time.Hour
	// unmarkMax bounds the standalone records whatever their age.
	unmarkMax = 200
)

// ClearMarkFor takes the agent's mark off for the reason in u, as
// ClearMark does, but only the mark made at markedAt (one replaced since is
// left alone), and records u where the mark was. It reports whether it took
// a mark off.
func (s *Store) ClearMarkFor(agentID string, markedAt time.Time, u Unmark) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u.At.IsZero() {
		u.At = time.Now().UTC()
	}
	u.AgentID = agentID
	if e := s.byAgent(agentID); e != nil && e.Status == ReadyToRemove && e.Mark != nil {
		if !e.Mark.At.Equal(markedAt) {
			return false, nil
		}
		u.MarkBy, u.MarkReason, u.MarkAt = e.Mark.By, e.Mark.Reason, e.Mark.At
		if u.Name == "" {
			u.Name = e.AgentName
		}
		clearEntryMarkLocked(e)
		e.Unmarked = &u
		s.dropMarksLocked(agentID)
		return true, s.save()
	}
	for _, m := range s.data.Marks {
		if m.AgentID != agentID {
			continue
		}
		if !m.At.Equal(markedAt) {
			return false, nil
		}
		u.MarkBy, u.MarkReason, u.MarkAt = m.By, m.Reason, m.At
		if u.Name == "" {
			u.Name = m.Name
		}
		s.dropMarksLocked(agentID)
		s.dropUnmarksLocked(agentID)
		s.data.Unmarks = append(s.data.Unmarks, &u)
		s.pruneUnmarksLocked(u.At)
		return true, s.save()
	}
	return false, nil
}

// Unmarks returns the hub's own unmarks of agents that are not ledger
// workers, oldest first.
func (s *Store) Unmarks() []Unmark {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneUnmarksLocked(time.Now())
	out := make([]Unmark, len(s.data.Unmarks))
	for i, u := range s.data.Unmarks {
		out[i] = *u
	}
	return out
}

// clearEntryMarkLocked returns a marked entry to the status it had (see
// ClearMark).
func clearEntryMarkLocked(e *Entry) {
	to := Running
	if e.FinishedAt != nil {
		to = Finished
	}
	if e.MarkedFrom == Landed || (e.MarkedFrom == Landing && e.Approval != nil) {
		to = e.MarkedFrom
	}
	if !setStatus(e, EvUnmark, to) {
		return
	}
	e.Mark, e.MarkedFrom = nil, ""
}

func (s *Store) dropMarksLocked(agentID string) {
	kept := s.data.Marks[:0]
	for _, m := range s.data.Marks {
		if m.AgentID != agentID {
			kept = append(kept, m)
		}
	}
	s.data.Marks = kept
}

func (s *Store) dropUnmarksLocked(agentID string) {
	kept := s.data.Unmarks[:0]
	for _, u := range s.data.Unmarks {
		if u.AgentID != agentID {
			kept = append(kept, u)
		}
	}
	s.data.Unmarks = kept
}

func (s *Store) pruneUnmarksLocked(now time.Time) {
	cut := now.Add(-unmarkKeep)
	kept := s.data.Unmarks[:0]
	for _, u := range s.data.Unmarks {
		if !u.At.Before(cut) {
			kept = append(kept, u)
		}
	}
	if len(kept) > unmarkMax {
		kept = kept[len(kept)-unmarkMax:]
	}
	s.data.Unmarks = kept
}
