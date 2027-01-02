package ledger

import "strings"

// A member whose work is on the base counts as finished however its session
// ended. A landing clears FinishedAt until the worker reports again, which it
// never does when a lander lands its work, so the clean-up that later removes
// it must not read as "removed unfinished". Nothing here is stored: entries
// from before are read the same way.

// InBase reports whether e's work is proved to be on the base: the hub's
// landing check found it there, or the automatic removal of its worker did.
// Status alone is no proof, and a landing known to be reverted is none.
func InBase(e Entry) bool {
	l := e.LandCheck
	if l != nil && l.CI != nil && l.CI.Revert == RevertYes {
		return false
	}
	if l != nil && l.OK && l.StateOf() == LandLanded {
		return true
	}
	a := e.AutoRemoved
	// A check made after the removal's says otherwise wins.
	return a != nil && removalProves(a.Landed) && (l == nil || l.At.Before(a.At))
}

// removalProves says whether AutoRemoval.Landed (the server's inBaseHow)
// says that commits of the work are in the base. "no commits beyond ..." and
// "already removed" say only that nothing was left to lose.
func removalProves(how string) bool {
	return strings.HasPrefix(how, "every commit is in ") ||
		strings.HasPrefix(how, "merged as PR #") ||
		strings.Contains(how, " rebased onto ") ||
		strings.Contains(how, "; every commit of ")
}

// skippedForLandedLocked: e is a queued handoff that the hub failed only
// because a step before it read as removed unfinished, though its work had
// landed (or that step was itself skipped so). It never ran and stays failed,
// for someone to hand off again, but does not count against its plan.
func (s *Store) skippedForLandedLocked(e *Entry) bool {
	// The server's stepsState words the reason.
	if e.Status != Failed || !strings.HasPrefix(e.Error, "skipped: ") || !strings.HasSuffix(e.Error, "failed or was removed unfinished") {
		return false
	}
	saved := false
	for _, id := range e.After {
		p := s.entryLocked(id)
		switch {
		case p == nil:
			return false
		case savedByProof(*p) || s.skippedForLandedLocked(p):
			saved = true
		case MemberOutcome(*p) == MemberFailed:
			return false
		}
	}
	return saved
}

// savedByProof: e would read as removed unfinished but for InBase.
func savedByProof(e Entry) bool { return e.Status == Removed && e.FinishedAt == nil && InBase(e) }

// uncountedLocked: e does not count toward its plan's outcome.
func (s *Store) uncountedLocked(e *Entry) bool {
	return s.droppedLocked(e) || s.skippedForLandedLocked(e)
}

// rejudgeLocked takes back a partial settling that only landed work read as
// failed had caused: the plan is done, or open again. Done is recorded without
// a notice or a push (the user was told of this settling already), and keeps
// its time; one open again tells when it settles. It reports a change.
func (s *Store) rejudgeLocked(p *Plan, green func(Entry) bool) bool {
	if p.Outcome != PlanPartial || p.Cancelled != "" {
		return false
	}
	saved := false
	for _, e := range s.data.Entries {
		saved = saved || e.PlanID == p.ID && savedByProof(*e)
	}
	if !saved {
		return false
	}
	switch outcome, moved := s.planOutcomeLocked(p, green); {
	case outcome == PlanDone:
		p.Outcome = PlanDone
	case outcome == "" && moved == 0:
		reopenLocked(p)
	default:
		return false // partial for a real reason too
	}
	return true
}
