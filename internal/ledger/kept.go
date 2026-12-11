package ledger

import (
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
)

// Keeping (issue #154). An unmark is the user saying "keep it": the hub
// records Kept where the mark was (Entry.Kept for a ledger worker, the
// ledger's kept list for any other agent), and no automatic marking path (the
// sweep, the auto clean-up, the archive's re-proof, park retention) marks the
// agent again until its next round of work ends: a new report, or the agent
// seen at work since (a delivered prompt, the user's chat) and idle again.
// After that it is a candidate like any other. A deliberate mark takes the
// keep off.

const (
	// keptKeep is how long a standalone keep of an agent never seen at work
	// again is kept.
	keptKeep = 60 * 24 * time.Hour
	// keptMax bounds the standalone keeps whatever their age.
	keptMax = 200
)

// Kept records an agent kept by the user's unmark.
type Kept struct {
	// AgentID and Name are set on a standalone keep (an agent that is not
	// a ledger worker).
	AgentID string    `json:"agent_id,omitempty"`
	Name    string    `json:"name,omitempty"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
	// Busy: the agent was at work when it was kept (answering the mark's
	// "what is left?", say). That turn is not its next round: it ends first,
	// and only work after it counts.
	Busy bool `json:"busy,omitempty"`
	// Worked: the agent was seen at work since; the keep ends when it is
	// idle again.
	Worked bool `json:"worked,omitempty"`
}

// KeepMark unmarks an agent, as ClearMark does, and records k: the agent is
// kept until its next round of work ends. It reports whether there was a
// mark; with none, nothing changes.
func (s *Store) KeepMark(agentID string, k Kept) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if k.At.IsZero() {
		k.At = time.Now().UTC()
	}
	k.AgentID, k.Worked = "", false // Busy is the caller's to say
	found := false
	e := s.byAgent(agentID)
	if e != nil && e.Status == ReadyToRemove {
		clearEntryMarkLocked(e)
		found = true
	}
	for _, m := range s.data.Marks {
		if m.AgentID == agentID {
			found = true
			if k.Name == "" {
				k.Name = m.Name
			}
		}
	}
	if !found {
		return false, nil
	}
	s.dropMarksLocked(agentID)
	s.dropKeptLocked(agentID)
	if e != nil && e.Status != Removed {
		kk := k
		kk.Name = ""
		e.Kept = &kk
	} else {
		k.AgentID = agentID
		s.data.Kept = append(s.data.Kept, &k)
		s.pruneKeptLocked(k.At)
	}
	return found, s.save()
}

// KeptOf is the keep on an agent (its ledger entry's, else a standalone
// one); nil when it is not kept.
func (s *Store) KeptOf(agentID string) *Kept {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.byAgent(agentID); e != nil && e.Kept != nil && e.Status != Removed {
		k := *e.Kept
		return &k
	}
	for _, k := range s.data.Kept {
		if k.AgentID == agentID {
			k := *k
			return &k
		}
	}
	return nil
}

// KeptList returns the standalone keeps (agents that are not ledger
// workers), oldest first.
func (s *Store) KeptList() []Kept {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Kept, len(s.data.Kept))
	for i, k := range s.data.Kept {
		out[i] = *k
	}
	return out
}

// endKeepLocked takes the keep off e (its round of work ended).
func endKeepLocked(e *Entry) bool {
	if e.Kept == nil {
		return false
	}
	e.Kept = nil
	return true
}

// keptStep moves a keep on with its agent's status: the turn it was kept in
// (Busy) ends first; then, seen at work, it is marked Worked; idle again
// after that, it ends (true).
func keptStep(k *Kept, a *herdr.AgentInfo) (changed, ended bool) {
	switch a.Status {
	case herdr.StatusWorking, herdr.StatusBlocked:
		if !k.Busy && !k.Worked {
			k.Worked = true
			return true, false
		}
	case herdr.StatusIdle, herdr.StatusDone:
		if k.Busy {
			k.Busy = false
			return true, false
		}
		if k.Worked {
			return true, true
		}
	}
	return false, false
}

// observeKeptLocked applies an agent list to the keeps; it reports whether
// any changed.
func (s *Store) observeKeptLocked(byID map[string]*herdr.AgentInfo, now time.Time) bool {
	changed := false
	for _, e := range s.data.Entries {
		if e.Kept == nil {
			continue
		}
		if e.Status == Removed {
			e.Kept, changed = nil, true
			continue
		}
		a := byID[e.AgentID]
		if a == nil || (e.AgentName != "" && a.Name != "" && a.Name != e.AgentName) {
			continue
		}
		c, ended := keptStep(e.Kept, a)
		if ended {
			e.Kept = nil
		}
		changed = changed || c
	}
	kept := s.data.Kept[:0]
	for _, k := range s.data.Kept {
		if a := byID[k.AgentID]; a != nil && (k.Name == "" || a.Name == "" || a.Name == k.Name) {
			c, ended := keptStep(k, a)
			changed = changed || c
			if ended {
				continue
			}
		}
		kept = append(kept, k)
	}
	s.data.Kept = kept
	if n := len(s.data.Kept); n > 0 {
		s.pruneKeptLocked(now)
		changed = changed || len(s.data.Kept) != n
	}
	return changed
}

func (s *Store) dropKeptLocked(agentID string) {
	kept := s.data.Kept[:0]
	for _, k := range s.data.Kept {
		if k.AgentID != agentID {
			kept = append(kept, k)
		}
	}
	s.data.Kept = kept
}

func (s *Store) pruneKeptLocked(now time.Time) {
	cut := now.Add(-keptKeep)
	kept := s.data.Kept[:0]
	for _, k := range s.data.Kept {
		if !k.At.Before(cut) {
			kept = append(kept, k)
		}
	}
	if len(kept) > keptMax {
		kept = kept[len(kept)-keptMax:]
	}
	s.data.Kept = kept
}
