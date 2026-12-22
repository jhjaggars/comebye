package ledger

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// Event is what moves an entry from one status to another. Each change of
// status the store makes names its event, and the table below says which
// (from, event, to) changes are legal.
type Event string

const (
	EvCreate        Event = "create"         // a new entry (Add)
	EvStartQueued   Event = "start_queued"   // a waiting step's worker starts (or fails to)
	EvFailQueued    Event = "fail_queued"    // a waiting step is cancelled or skipped
	EvIdle          Event = "idle"           // the worker went idle after working
	EvReport        Event = "report"         // comebye report
	EvWork          Event = "work"           // the worker is seen working again
	EvNote          Event = "note"           // comebye report --progress
	EvLoop          Event = "loop"           // it became a loop worker
	EvRestart       Event = "restart"        // a new handoff took the entry over
	EvLand          Event = "land"           // comebye land
	EvCancelLanding Event = "cancel_landing" // the land prompt could not be sent
	EvLandCheck     Event = "land_check"     // the hub's check of a landing
	EvMark          Event = "mark"           // marked ready to remove
	EvUnmark        Event = "unmark"
	EvArchive       Event = "archive"
	EvUnarchive     Event = "unarchive"
	EvRemove        Event = "remove" // the removal is confirmed
	EvLose          Event = "lose"   // its host went away or became another machine
)

// Events lists every event, in the table's order.
var Events = []Event{EvCreate, EvStartQueued, EvFailQueued, EvIdle, EvReport, EvWork, EvNote, EvLoop,
	EvRestart, EvLand, EvCancelLanding, EvLandCheck, EvMark, EvUnmark, EvArchive, EvUnarchive, EvRemove, EvLose}

// Statuses lists every status.
var Statuses = []Status{Waiting, Running, Finished, Landing, Landed, ReadyToRemove, Removed, Failed, Lost, Archived}

// Transition is one legal change: From (empty: a new entry) on Event to To.
// Why labels it in the lifecycle diagram.
type Transition struct {
	From  Status
	Event Event
	To    Status
	Why   string
}

// Transitions is the table of legal status changes. docs/lifecycle.md's
// state diagram is generated from it (go test ./internal/ledger -run
// TestLifecycleDiagram -update).
var Transitions = []Transition{
	{"", EvCreate, Waiting, "handoff --after (plan step)"},
	{"", EvCreate, Running, "handoff"},
	{"", EvCreate, Failed, "worker did not start"},
	{Waiting, EvStartQueued, Running, "earlier steps reported / release"},
	{Waiting, EvStartQueued, Failed, "its worker did not start"},
	{Waiting, EvFailQueued, Failed, "an earlier step failed / cancel"},

	{Running, EvReport, Finished, "comebye report"},
	{Running, EvIdle, Finished, "idle after working"},
	{Finished, EvWork, Running, "more work (follow-up)"},
	{Finished, EvLoop, Running, "made a loop worker"},
	{Finished, EvRestart, Running, "a new handoff"},

	{Finished, EvLand, Landing, "comebye land (user OKed)"},
	{Landing, EvLandCheck, Landed, "hub check (polled, or after the landing report): every commit in origin/main"},
	{Landing, EvLandCheck, Finished, "the worker said it was done or stopped, nothing running, commits still not in origin/main"},
	{Landing, EvCancelLanding, Finished, "the land prompt could not be sent"},
	{Landing, EvRestart, Running, "a new handoff"},
	{Landed, EvWork, Running, "more work (follow-up round)"},
	{Landed, EvReport, Finished, "a report after landing (a new round)"},
	{Landed, EvRestart, Running, "a new handoff"},

	{Running, EvMark, ReadyToRemove, "mark"},
	{Finished, EvMark, ReadyToRemove, "mark / sweep"},
	{Landing, EvMark, ReadyToRemove, "mark"},
	{Landed, EvMark, ReadyToRemove, "mark / sweep"},
	{ReadyToRemove, EvUnmark, Running, "unmark (never finished)"},
	{ReadyToRemove, EvUnmark, Finished, "unmark"},
	{ReadyToRemove, EvUnmark, Landing, "unmark (was landing)"},
	{ReadyToRemove, EvUnmark, Landed, "unmark (had landed)"},
	{ReadyToRemove, EvReport, Finished, "it reported again"},
	{ReadyToRemove, EvRestart, Running, "a new handoff"},

	{Finished, EvArchive, Archived, "no progress for 7 days (3 for delivered kinds) / archived add"},
	{Landed, EvArchive, Archived, "no progress for 7 days / archived add"},
	{ReadyToRemove, EvArchive, Archived, "what is left still unsettled, or delivered; at once when the re-asks run out"},
	{Archived, EvUnarchive, Finished, "archived restore / new commit / resumed"},
	{Archived, EvUnarchive, Landed, "archived restore (had landed)"},
	{Archived, EvReport, Finished, "it reported"},
	{Archived, EvWork, Running, "its agent works again (a new round)"},
	{Archived, EvNote, Running, "a progress note"},
	{Archived, EvRestart, Running, "a new handoff"},
	{Archived, EvMark, ReadyToRemove, "the daily proof finds its work landed"},

	{ReadyToRemove, EvRemove, Removed, "user confirms in the app"},
	{Running, EvRemove, Removed, "removed"},
	{Finished, EvRemove, Removed, "removed (automatic removal: landed, 24 h Undo)"},
	{Landing, EvRemove, Removed, "removed"},
	{Landed, EvRemove, Removed, "removed (automatic removal: landed, 24 h Undo)"},
	{Archived, EvRemove, Removed, "the user removes it"},

	{Running, EvLose, Lost, "its host was removed or taken over by another machine"},
	{Landing, EvLose, Lost, "same"},
}

// Legal reports whether the table allows from on ev to to. Staying in the
// same status is always legal: it is not a change.
func Legal(from Status, ev Event, to Status) bool {
	if from == to {
		return true
	}
	for _, t := range Transitions {
		if t.From == from && t.Event == ev && t.To == to {
			return true
		}
	}
	return false
}

// Strict refuses an illegal change of status. Off, an illegal change is
// logged and still made: for one release, so that a legal change the table
// forgot shows in the log instead of breaking a worker.
var Strict = false

// logf logs an illegal change (a variable for tests).
var logf = log.Printf

// ErrIllegal is a named operation the entry's status does not allow.
var ErrIllegal = errors.New("not a legal change of status")

// ErrNotWaiting is StartQueued on an entry that is no longer waiting.
var ErrNotWaiting = fmt.Errorf("%w: the entry is not waiting any more", ErrIllegal)

// setStatus moves e to to on ev, when the table allows it. An illegal change
// is logged, and refused (false) when Strict is on.
func setStatus(e *Entry, ev Event, to Status) bool {
	if Legal(e.Status, ev, to) {
		e.Status = to
		return true
	}
	from := e.Status
	if from == "" {
		from = "(new)"
	}
	if Strict {
		logf("ledger: refused illegal status change of %s: %s on %s to %s", e.ID, from, ev, to)
		return false
	}
	logf("ledger: illegal status change of %s: %s on %s to %s (made: Strict is off)", e.ID, from, ev, to)
	e.Status = to
	return true
}

// edit applies fn to the entry with id under the lock and saves. fn returns
// an error to refuse (nothing is saved then).
func (s *Store) edit(id string, fn func(*Entry) error) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID == id {
			if err := fn(e); err != nil {
				return copyEntry(e), err
			}
			return copyEntry(e), s.save()
		}
	}
	return Entry{}, ErrNoEntry
}

// Fixture changes the entry with id in place, past the table: it sets up a
// state for a test. Only tests call it (TestNoFreeFormEditsOutsideTheLedger).
func (s *Store) Fixture(id string, fn func(*Entry)) (Entry, bool, error) {
	e, err := s.edit(id, func(e *Entry) error { fn(e); return nil })
	if errors.Is(err, ErrNoEntry) {
		return Entry{}, false, nil
	}
	return e, true, err
}

// Restart gives an active entry to a new worker: a new handoff took it over
// (the earlier agent is gone). The entry leaves the archive, goes back to
// running and starts a new round (no report, no mark); apply then sets the
// new worker's own fields. apply cannot change the status.
func (s *Store) Restart(id string, apply func(*Entry)) (Entry, error) {
	return s.edit(id, func(e *Entry) error {
		if !e.Active() {
			return fmt.Errorf("%w: restart of a %s entry", ErrIllegal, e.Status)
		}
		now := time.Now().UTC()
		if e.Status == Archived {
			leaveArchiveLocked(e, "", "a new handoff took it over", now)
		}
		if !setStatus(e, EvRestart, Running) {
			return ErrIllegal
		}
		e.LostAt = nil
		e.Callback = nil
		e.SawWorking, e.FinishedAt, e.FinalReport, e.ReportTries = false, nil, "", 0
		e.IdleAt = nil
		e.Mark, e.MarkedFrom = nil, ""
		e.ReportSource, e.AwaitIdle, e.ReportAt = "", false, nil
		e.LastPassReport, e.LastPassReportAt, e.PassCaptureAt, e.PassTries = "", nil, nil, 0
		if apply != nil {
			apply(e)
			if e.Status != Running {
				logf("ledger: restart of %s tried to set status %s; kept running", e.ID, e.Status)
				e.Status = Running
			}
		}
		return nil
	})
}

// StartQueued replaces a waiting step with its started handoff e (running,
// or failed when its worker did not start). The entry keeps its ID,
// CreatedAt and After. ErrNotWaiting: it was cancelled or started meanwhile.
func (s *Store) StartQueued(id string, e Entry) (Entry, error) {
	if e.Status != Running && e.Status != Failed {
		return Entry{}, fmt.Errorf("%w: a queued step starts running or failed, not %s", ErrIllegal, e.Status)
	}
	return s.edit(id, func(x *Entry) error {
		if x.Status != Waiting {
			return ErrNotWaiting
		}
		to := e.Status
		e.ID, e.CreatedAt, e.After, e.Status = x.ID, x.CreatedAt, x.After, x.Status
		*x = e
		if !setStatus(x, EvStartQueued, to) {
			return ErrIllegal
		}
		return nil
	})
}

// FailQueued fails a waiting step with why (cancelled, or an earlier step
// failed). ok is false when it is not waiting.
func (s *Store) FailQueued(id, why string) (Entry, bool, error) {
	ok := false
	e, err := s.edit(id, func(e *Entry) error {
		if e.Status != Waiting {
			return errNoChange
		}
		ok = setStatus(e, EvFailQueued, Failed)
		e.Error, e.Hold = why, nil
		return nil
	})
	if errors.Is(err, errNoChange) {
		err = nil
	}
	return e, ok, err
}

// errNoChange refuses an edit that has nothing to do (not an error to callers).
var errNoChange = errors.New("no change")

// JoinPlan makes the entry a step of plan.
func (s *Store) JoinPlan(id, plan string) (Entry, error) {
	return s.edit(id, func(e *Entry) error { e.PlanID = plan; return nil })
}

// SetWait records why a waiting step waits (kind "": no cap reason). An
// entry that is not waiting is left alone.
func (s *Store) SetWait(id, kind, note string) (Entry, error) {
	e, err := s.edit(id, func(e *Entry) error {
		if e.Status != Waiting {
			return errNoChange
		}
		e.WaitKind, e.WaitNote = kind, note
		return nil
	})
	if errors.Is(err, errNoChange) {
		err = nil
	}
	return e, err
}

// SetHold holds a waiting step, replacing an earlier hold, or lets go of it
// (nil). What it waited for besides its steps (the cap, a sign-in) is
// dropped: a held step is in no such queue, and is asked again once it is let
// go. ErrNotWaiting: it started or was cancelled.
func (s *Store) SetHold(id string, h *Hold) (Entry, error) {
	return s.edit(id, func(e *Entry) error {
		if e.Status != Waiting {
			return ErrNotWaiting
		}
		e.Hold = copyHold(h)
		if h != nil {
			e.WaitKind, e.WaitNote = "", ""
		}
		return nil
	})
}

// SwitchModel records the model and thinking the worker switched to (an
// empty one is unchanged).
func (s *Store) SwitchModel(id, model, thinking string) (Entry, error) {
	return s.edit(id, func(e *Entry) error {
		if m := strings.TrimSpace(model); m != "" {
			e.Model = m
		}
		if t := strings.TrimSpace(thinking); t != "" {
			e.Thinking = t
		}
		return nil
	})
}

// MoveReply sends the entry's notices to another coordinator.
func (s *Store) MoveReply(id string, to Ref) (Entry, error) {
	return s.edit(id, func(e *Entry) error { e.ReplyTo = &to; return nil })
}

// RecordRemoval records an automatic removal of the entry's worker.
func (s *Store) RecordRemoval(id string, rec AutoRemoval) (Entry, error) {
	return s.edit(id, func(e *Entry) error { e.AutoRemoved = &rec; return nil })
}

// UndoRemoval records that an automatic removal was undone, with what the
// undo did. An entry with no automatic removal is left alone.
func (s *Store) UndoRemoval(id string, at time.Time, note string) (Entry, error) {
	return s.edit(id, func(e *Entry) error {
		if e.AutoRemoved != nil {
			t := at.UTC()
			e.AutoRemoved.UndoneAt, e.AutoRemoved.UndoNote = &t, note
		}
		return nil
	})
}

// Diagram is the lifecycle's Mermaid state diagram, drawn from the table:
// one arrow for each pair of statuses, its label the events' labels.
func Diagram() string {
	type pair struct{ from, to Status }
	var order []pair
	labels := map[pair][]string{}
	for _, t := range Transitions {
		p := pair{t.From, t.To}
		if _, ok := labels[p]; !ok {
			order = append(order, p)
		}
		if !contains(labels[p], t.Why) {
			labels[p] = append(labels[p], t.Why)
		}
	}
	name := func(s Status) string {
		if s == "" {
			return "[*]"
		}
		return string(s)
	}
	var b strings.Builder
	b.WriteString("stateDiagram-v2\n")
	for _, p := range order {
		fmt.Fprintf(&b, "    %s --> %s: %s\n", name(p.from), name(p.to), strings.Join(labels[p], " / "))
	}
	for _, st := range Statuses {
		left := false
		for _, t := range Transitions {
			left = left || t.From == st
		}
		if !left {
			fmt.Fprintf(&b, "    %s --> [*]\n", st)
		}
	}
	return b.String()
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
