package ledger

import (
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
)

// stoppedWorker is a running worker that posted a progress note at t0 and
// went idle ten seconds later without a report.
func stoppedWorker(t *testing.T) (*Store, Entry, time.Time) {
	t.Helper()
	s, e := newWorker(t, Entry{ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusWorking)}, t0.Add(-time.Minute))
	if _, ok, err := s.Note(wk, "running the tests, then I report", "", t0); !ok || err != nil {
		t.Fatal(ok, err)
	}
	idle := t0.Add(10 * time.Second)
	c := s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusIdle)}, idle)
	if len(c) != 1 || c[0].PassCaptureAt == nil {
		t.Fatalf("capture at the stop = %+v", c)
	}
	if err := s.SetPassReport(e.ID, *c[0].PassCaptureAt, "I will report later"); err != nil {
		t.Fatal(err)
	}
	return s, e, idle
}

func stillRunning(t *testing.T, s *Store, id string) {
	t.Helper()
	if g := get(t, s, id); g.Status != Running || g.Callback != nil || g.FinalReport != "" {
		t.Fatalf("taken too early: status %s, callback %+v, report %q", g.Status, g.Callback, g.FinalReport)
	}
}

// A worker that really ends without a report is still finished, after the
// quiet time.
func TestNotedWorkerFinishedAfterQuietTime(t *testing.T) {
	s, e, idle := stoppedWorker(t)
	stillRunning(t, s, e.ID)
	s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusIdle)}, idle.Add(noteQuiet-time.Second))
	stillRunning(t, s, e.ID)
	c := s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusDone)}, idle.Add(noteQuiet))
	g := get(t, s, e.ID)
	if g.Status != Finished || g.Callback == nil || g.IdleAt != nil || g.PassCaptureAt != nil || len(c) != 1 || c[0].PassCaptureAt != nil {
		t.Fatalf("after the quiet time: %+v, capture %+v", g, c)
	}
	if err := s.SetReport(e.ID, g.FinishedAt, "I will report later"); err != nil {
		t.Fatal(err)
	}
	if g = get(t, s, e.ID); g.FinalReport == "" || g.ReportSource != "" || g.LastPassReport != "" {
		t.Fatalf("report = %+v", g)
	}
}

// Working again (a queued prompt, a wakeup) starts the quiet time over.
func TestNotedWorkerThatResumesStaysRunning(t *testing.T) {
	s, e, idle := stoppedWorker(t)
	s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusWorking)}, idle.Add(25*time.Minute))
	next := idle.Add(26 * time.Minute)
	s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusIdle)}, next)
	s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusIdle)}, idle.Add(noteQuiet+time.Minute))
	stillRunning(t, s, e.ID)
	// Its report ends the wait at once.
	s.Report(wk, "done", next.Add(10*time.Minute))
	if g := get(t, s, e.ID); g.Status != Finished || g.ReportSource != "explicit" || g.IdleAt != nil || g.LastPassReport != "" {
		t.Fatalf("after the report: %+v", g)
	}
}

// A worker whose pane closes or crashes during the quiet time is not waited
// for forever: the reply read when it stopped is its report.
func TestNotedWorkerGoneIsStillFinished(t *testing.T) {
	s, e, idle := stoppedWorker(t)
	// A list without it says nothing by itself.
	s.Observe(nil, idle.Add(2*noteQuiet))
	stillRunning(t, s, e.ID)
	at := *get(t, s, e.ID).IdleAt
	if ok, err := s.FinishGone(e.ID, at, idle.Add(noteQuiet-time.Second), true); ok || err != nil {
		t.Fatal("finished inside the quiet time", err)
	}
	if ok, err := s.FinishGone(e.ID, at, idle.Add(noteQuiet), true); !ok || err != nil {
		t.Fatal(ok, err)
	}
	g := get(t, s, e.ID)
	if g.Status != Finished || g.FinalReport != "I will report later" || g.LastPassReport != "" || g.Callback == nil || g.ReportPending() {
		t.Fatalf("gone worker: %+v", g)
	}
}

func TestRemovedDuringQuietTimeStaysRemoved(t *testing.T) {
	s, e, idle := stoppedWorker(t)
	if _, err := s.Removed(wk, nil, idle.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.FinishGone(e.ID, idle, idle.Add(2*noteQuiet), true); ok {
		t.Fatal("finished a removed entry")
	}
	if g := get(t, s, e.ID); g.Status != Removed || g.Callback != nil {
		t.Fatalf("removed worker: %+v", g)
	}
}

// A new worker taking the entry over starts with no quiet time behind it.
func TestRestartDropsTheQuietTime(t *testing.T) {
	s, e, idle := stoppedWorker(t)
	if _, err := s.Restart(e.ID, nil); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.FinishGone(e.ID, idle, idle.Add(2*noteQuiet), true); ok {
		t.Fatal("finished the new worker's entry")
	}
	stillRunning(t, s, e.ID)
}

// Without a recent note nothing is delayed.
func TestNoRecentNoteFinishesAtOnce(t *testing.T) {
	s, e := newWorker(t, Entry{})
	t0 := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	s.Note(wk, "starting", "", t0)
	s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusWorking)}, t0)
	s.Observe([]herdr.AgentInfo{agent(wk, herdr.StatusIdle)}, t0.Add(noteRecent))
	if g := get(t, s, e.ID); g.Status != Finished {
		t.Fatalf("status = %s", g.Status)
	}
}
