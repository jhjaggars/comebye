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
// to finished, and queues the requester's notice.
func finishStopped(e *Entry, now time.Time) {
	t := now.UTC()
	waited := e.IdleAt != nil
	setStatus(e, EvIdle, Finished)
	e.FinishedAt, e.SawWorking, e.ReportTries, e.IdleAt = &t, false, 0, nil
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
	queueNotice(e, t)
}

// finishGone finishes a waited-for worker whose agent is no longer in the
// list (its pane closed, or it crashed) with the reply read when it stopped.
func finishGone(e *Entry, now time.Time) {
	since := *e.IdleAt
	finishStopped(e, now)
	if e.FinalReport == "" && e.LastPassReport != "" && e.LastPassReportAt != nil && !e.LastPassReportAt.Before(since) {
		e.FinalReport, e.ReportAt = e.LastPassReport, e.LastPassReportAt
		e.LastPassReport, e.LastPassReportAt = "", nil
	}
	if e.FinalReport == "" {
		e.ReportTries = maxReportTries // nothing left to read: the notice need not wait
	}
}
