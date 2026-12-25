package ledger

import "time"

// A worker that stops without `comebye report` is finished by the hub, which
// takes its last reply for the report: nobody waits for it forever. A worker
// that posted a progress note (`comebye report --progress`) shortly before it
// stopped said it was not done, though, and twice such a turn ("running the
// tests, then I'll report") was told to the coordinator as finished. So that
// worker is given a quiet time first: it stays running until it has been idle
// for noteQuiet, and working again in between starts over.
const (
	// noteRecent is how old the last progress note may be when the worker
	// stops and still count. Workers are told to post one at least hourly.
	noteRecent = time.Hour
	// noteQuiet is how long such a worker must stay idle before the hub takes
	// its last reply. A wait it scheduled for itself is usually shorter.
	noteQuiet = 30 * time.Minute
)

// notStoppedYet says whether the idle worker of a running entry is still to
// be waited for before its last reply is taken.
func notStoppedYet(e *Entry, now time.Time) bool {
	p := e.Progress
	if e.IdleAt != nil {
		since := *e.IdleAt
		if p != nil && p.At.After(since) {
			since = p.At // a note from something it left running
		}
		return now.Sub(since) < noteQuiet
	}
	return p != nil && now.Sub(p.At) < noteRecent && (e.ReportAt == nil || p.At.After(*e.ReportAt))
}

// finishStopped moves a running entry whose worker stopped without a report
// to finished, and queues the requester's notice when notify is set.
func finishStopped(e *Entry, now time.Time, notify bool) {
	t := now.UTC()
	waited := e.IdleAt != nil
	setStatus(e, EvIdle, Finished)
	e.FinishedAt, e.SawWorking, e.ReportTries, e.IdleAt, e.GoneAt = &t, false, 0, nil, nil
	switch {
	case e.FinalReport != "":
		// Finished again without a new report: the report on file is an
		// earlier round's, and this turn's last reply is newer. It goes
		// beside the report, not over it.
		markPass(e, t)
	case waited:
		// The reply is read again, as the report: a capture still waiting
		// from the start of the quiet time would put it beside instead.
		e.PassCaptureAt, e.PassTries = nil, 0
	}
	if notify {
		queueNotice(e, t)
	}
}

// EndLoop takes the loop off a loop worker that has said it is done. Something
// typed into it after its report puts it back to running (a new round, its
// report kept). If that turn is over too, no other turn may ever end it, so it
// is finished again here; one still in the turn finishes when the turn ends.
func (s *Store) EndLoop(id string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		e.Loop, e.LoopEveryMinutes, e.Standing = "", 0, ""
		if e.Status == Running && !e.SawWorking && e.ReportSource == "explicit" {
			finishStopped(e, now, true)
		}
		return s.save()
	}
	return ErrNoEntry
}

// WaitedFor lists the running entries whose worker stopped and is being
// given its quiet time.
func (s *Store) WaitedFor() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.data.Entries {
		if waitedFor(e) {
			out = append(out, copyEntry(e))
		}
	}
	return out
}

// MarkGone records that the agent of a finished worker is gone and that it
// never reported this round (see Entry.GoneAt).
func (s *Store) MarkGone(id string, now time.Time) error {
	_, err := s.edit(id, func(e *Entry) error {
		t := now.UTC()
		e.GoneAt = &t
		return nil
	})
	return err
}

func waitedFor(e *Entry) bool { return e.Status == Running && e.Loop == "" && e.IdleAt != nil }

// FinishGone finishes a waited-for worker whose agent the hub has found to be
// gone (its pane closed, or it crashed), with the reply read when it stopped.
// Observe does not: an agent missing from a list may only be out of sight.
// idleAt is the entry's IdleAt when the hub looked. Nothing changes (false)
// before the quiet time is over, or when the worker worked since. notify is
// false when the requester is told of the loss some other way.
func (s *Store) FinishGone(id string, idleAt, now time.Time, notify bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if !waitedFor(e) || !e.IdleAt.Equal(idleAt) || notStoppedYet(e, now) {
			return false, nil
		}
		finishStopped(e, now, notify)
		gone := now.UTC()
		e.GoneAt = &gone
		if e.FinalReport == "" && e.LastPassReport != "" && e.LastPassReportAt != nil && !e.LastPassReportAt.Before(idleAt) {
			e.FinalReport, e.ReportAt = e.LastPassReport, e.LastPassReportAt
			e.LastPassReport, e.LastPassReportAt = "", nil
		}
		if e.FinalReport == "" {
			e.ReportTries = maxReportTries // nothing left to read: nothing need wait for it
		}
		return true, s.save()
	}
	return false, nil
}
