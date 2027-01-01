package ledger

import (
	"errors"
	"fmt"
	"time"
)

// Replaced says which handoff did the work of a failed plan member. The
// hub finds that by itself only for a retry on the same host, repository
// and branch (supersededLocked); this is said by hand for the others.
type Replaced struct {
	By  string    `json:"by"`  // the replacement's handoff id
	Who string    `json:"who"` // who said so
	At  time.Time `json:"at"`
}

// Why a replacement is refused (ReplaceMember); the error names the ids.
var (
	ErrNoMember            = errors.New("no such handoff in this plan")
	ErrNotFailed           = errors.New("only a failed handoff can be replaced")
	ErrReplacementSelf     = errors.New("a handoff cannot replace itself")
	ErrReplacementPlan     = errors.New("the replacement is not in this plan")
	ErrReplacementFailed   = errors.New("the replacement failed too")
	ErrReplacementCycle    = errors.New("that would make a cycle")
	ErrReplacementNotLater = errors.New("the replacement is not a later handoff")
	ErrNotReplaced         = errors.New("the handoff is not marked as replaced")
)

// replacedMember: e is marked as replaced and still failed (one that came
// back to work counts again).
func replacedMember(e *Entry) bool {
	return e.Replaced != nil && MemberOutcome(*e) == MemberFailed
}

// droppedLocked: e is not a member of its plan any more: a later handoff
// took its place, by a retry the hub sees or by the replaced mark.
func (s *Store) droppedLocked(e *Entry) bool {
	return replacedMember(e) || e.Status == Failed && s.supersededLocked(e)
}

// ReplacedMembers returns a plan's entries marked as replaced, oldest first.
func (s *Store) ReplacedMembers(planID string) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.data.Entries {
		if e.PlanID == planID && replacedMember(e) {
			out = append(out, copyEntry(e))
		}
	}
	return out
}

// ReplaceMember marks the failed member id of a plan as replaced by the
// later handoff by of the same plan. A partial plan that no longer stands
// as settled without the entry is open again, so that it settles (and the
// user is told) when the rest is done. landed is EvalPlans'.
func (s *Store) ReplaceMember(planID, id, by, who string, now time.Time, landed func(Entry) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.planLocked(planID)
	e := s.entryLocked(id)
	if p == nil || e == nil || e.PlanID != planID {
		return fmt.Errorf("%w: %s", ErrNoMember, id)
	}
	r := s.entryLocked(by)
	switch {
	case r == nil:
		return fmt.Errorf("%w: %s", ErrNoMember, by)
	case r == e:
		return ErrReplacementSelf
	case r.PlanID != planID:
		return fmt.Errorf("%w: %s", ErrReplacementPlan, by)
	}
	for next, n := r, 0; next != nil && next.Replaced != nil && n < len(s.data.Entries); n++ {
		if next.Replaced.By == id {
			return fmt.Errorf("%w: %s is itself replaced by %s", ErrReplacementCycle, by, id)
		}
		next = s.entryLocked(next.Replaced.By)
	}
	switch {
	case MemberOutcome(*e) != MemberFailed:
		return fmt.Errorf("%w: %s is %s", ErrNotFailed, id, e.Status)
	case MemberOutcome(*r) == MemberFailed:
		return fmt.Errorf("%w: %s", ErrReplacementFailed, by)
	case !r.CreatedAt.After(e.CreatedAt):
		return fmt.Errorf("%w: %s was handed off before %s", ErrReplacementNotLater, by, id)
	}
	e.Replaced = &Replaced{By: by, Who: who, At: now.UTC()}
	if p.Outcome == PlanPartial && p.Cancelled == "" {
		if outcome, _ := s.planOutcomeLocked(p, greenOr(landed)); outcome == "" {
			reopenLocked(p)
		}
	}
	return s.save()
}

// UnreplaceMember takes the replaced mark off: the entry is a failed member
// again. A plan that settled while the mark was on is open again, for
// EvalPlans to settle by what is true now.
func (s *Store) UnreplaceMember(planID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.planLocked(planID)
	e := s.entryLocked(id)
	if p == nil || e == nil || e.PlanID != planID {
		return fmt.Errorf("%w: %s", ErrNoMember, id)
	}
	if e.Replaced == nil {
		return fmt.Errorf("%w: %s", ErrNotReplaced, id)
	}
	at := e.Replaced.At
	e.Replaced = nil
	if p.Outcome != "" && p.Cancelled == "" && p.SettledAt != nil && !p.SettledAt.Before(at) {
		reopenLocked(p)
	}
	return s.save()
}

// reopenLocked takes a plan's settling back, and the notice of it that has
// not gone out.
func reopenLocked(p *Plan) {
	p.Outcome, p.SettledAt, p.Notified, p.Callback = "", nil, false, nil
}

func greenOr(landed func(Entry) bool) func(Entry) bool {
	if landed != nil {
		return landed
	}
	return ciSucceeded
}

func (s *Store) entryLocked(id string) *Entry {
	for _, e := range s.data.Entries {
		if e.ID == id {
			return e
		}
	}
	return nil
}
