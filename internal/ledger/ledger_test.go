package ledger

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jhjaggars/comebye/internal/herdr"
)

func agent(id string, st herdr.AgentStatus) herdr.AgentInfo {
	return herdr.AgentInfo{ID: id, Status: st}
}

func TestPersistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "ledger.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.Add(Entry{Host: "desk", AgentID: "desk/w9:p1", Branch: "fix", Brief: "do it", Status: Running})
	if err != nil || !strings.HasPrefix(e.ID, "h") || e.CreatedAt.IsZero() {
		t.Fatalf("add = %+v %v", e, err)
	}
	if _, err := s.SetMark(Mark{AgentID: "desk/w1:p1", Reason: "old"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("ledger file: %v %v", fi, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".ledger-*")); len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if es := again.Entries(); len(es) != 1 || es[0].ID != e.ID || es[0].Brief != "do it" {
		t.Fatalf("reloaded = %+v", es)
	}
	if ms := again.Marks(); len(ms) != 1 || ms[0].Reason != "old" {
		t.Fatalf("marks = %+v", ms)
	}
	// A corrupt file is an error, never silently replaced.
	os.WriteFile(path, []byte("{nope"), 0o600)
	if _, err := Open(path); err == nil {
		t.Fatal("corrupt ledger opened")
	}
}

func TestObserveFinishes(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	e, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running})
	now := time.Now()
	// Idle before it ever worked (the brief is still being submitted): not
	// finished.
	if c := s.Observe([]herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusIdle)}, now); len(c) != 0 {
		t.Fatalf("capture = %+v", c)
	}
	s.Observe([]herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusWorking)}, now)
	s.Observe([]herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusBlocked)}, now)
	if got, _ := s.Get(e.ID); got.Status != Running || !got.SawWorking {
		t.Fatalf("working = %+v", got)
	}
	c := s.Observe([]herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusDone)}, now)
	got, _ := s.Get(e.ID)
	if len(c) != 1 || got.Status != Finished || got.FinishedAt == nil {
		t.Fatalf("finished = %+v %+v", got, c)
	}
	if err := s.SetReport(e.ID, c[0].FinishedAt, "## Summary\nok"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(e.ID); got.FinalReport != "## Summary\nok" {
		t.Fatalf("report = %q", got.FinalReport)
	}
	// Back to work: running again, and a stale report capture is dropped.
	s.Observe([]herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusWorking)}, now)
	if got, _ := s.Get(e.ID); got.Status != Running || got.FinalReport != "" {
		t.Fatalf("rerun = %+v", got)
	}
	s.SetReport(e.ID, c[0].FinishedAt, "late")
	if got, _ := s.Get(e.ID); got.FinalReport != "" {
		t.Fatal("stale report stored")
	}
	// An empty report is looked for again, a bounded number of times.
	c = s.Observe([]herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusIdle)}, now)
	for i := 0; i < maxReportTries; i++ {
		s.SetReport(e.ID, c[0].FinishedAt, "")
		c2 := s.Observe([]herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusIdle)}, now)
		if want := i < maxReportTries-1; (len(c2) == 1) != want {
			t.Fatalf("try %d: capture %v", i, c2)
		}
	}
	// Gone agents leave entries alone.
	if c := s.Observe(nil, now); len(c) != 0 {
		t.Fatal("capture without an agent")
	}
}

func TestMarks(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	e, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running})
	got, err := s.SetMark(Mark{AgentID: "desk/w9:p1", By: "me", Reason: "done"})
	if err != nil || got == nil || got.Status != ReadyToRemove || got.Mark.By != "me" || got.Mark.At.IsZero() {
		t.Fatalf("mark worker = %+v %v", got, err)
	}
	if len(s.Marks()) != 0 {
		t.Fatal("a worker's mark went to the standalone marks")
	}
	// Unmarking a worker that never finished: running again.
	if ok, _ := s.ClearMark("desk/w9:p1"); !ok {
		t.Fatal("unmark")
	}
	if g, _ := s.Get(e.ID); g.Status != Running || g.Mark != nil {
		t.Fatalf("unmarked = %+v", g)
	}
	// A finished one goes back to finished.
	t0 := time.Now()
	s.Fixture(e.ID, func(e *Entry) { e.Status, e.FinishedAt = Finished, &t0 })
	s.SetMark(Mark{AgentID: "desk/w9:p1"})
	s.ClearMark("desk/w9:p1")
	if g, _ := s.Get(e.ID); g.Status != Finished {
		t.Fatalf("unmarked finished = %+v", g)
	}
	// Any other agent: a standalone mark, replaced when marked again.
	s.SetMark(Mark{AgentID: "kube/w1:p1", Reason: "a"})
	s.SetMark(Mark{AgentID: "kube/w1:p1", Reason: "b"})
	if ms := s.Marks(); len(ms) != 1 || ms[0].Reason != "b" {
		t.Fatalf("marks = %+v", ms)
	}
	if ok, _ := s.ClearMark("nobody/x"); ok {
		t.Fatal("cleared a mark that was not there")
	}
	// Removal: the entry is removed, the standalone mark dropped.
	s.SetMark(Mark{AgentID: "desk/w9:p1"})
	if r, err := s.Removed("desk/w9:p1", json.RawMessage(`{"closed":"workspace"}`), time.Now()); err != nil || r == nil || r.Status != Removed || r.RemovedAt == nil {
		t.Fatalf("removed = %+v %v", r, err)
	}
	s.Removed("kube/w1:p1", nil, time.Now())
	if len(s.Marks()) != 0 {
		t.Fatal("mark kept after removal")
	}
	// A removed worker is no longer the agent's entry.
	if _, ok := s.ByAgent("desk/w9:p1"); ok {
		t.Fatal("removed entry still active")
	}
}

func TestTruncate(t *testing.T) {
	if Truncate("abc", 5) != "abc" {
		t.Fatal("short")
	}
	got := Truncate("aé", 2) // é is two bytes: cut before it
	if !strings.HasPrefix(got, "a\n") {
		t.Fatalf("got %q", got)
	}
}

// A report is cut in its middle: the first and last sections survive,
// within the cap and on rune boundaries.
func TestTruncateReport(t *testing.T) {
	if TruncateReport("abc", 5) != "abc" {
		t.Fatal("short")
	}
	text := "## Summary\nfirst\n" + strings.Repeat("é line of the middle\n", 2000) + "## Decisions for the user\n- Last?\n"
	got := TruncateReport(text, 10000)
	if len(got) > 10000 || !strings.HasPrefix(got, "## Summary\nfirst\n") || !strings.HasSuffix(got, "## Decisions for the user\n- Last?\n") ||
		!strings.Contains(got, "\n\n[… cut]\n\né line") || !utf8.ValidString(got) {
		t.Fatalf("got %d bytes: %q … %q", len(got), got[:60], got[len(got)-60:])
	}
	if got := TruncateReport(strings.Repeat("é", 3000), 999); len(got) > 999 || !utf8.ValidString(got) {
		t.Fatalf("no newlines: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
}

// A session's answer lands on the mark it was asked for, and copies do
// not share it.
func TestSetAsk(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 23, 9, 0, 0, 0, time.UTC)
	s.SetMark(Mark{AgentID: "desk/w5:p1", At: at, Ask: &Ask{State: AskAsking}})
	if ok, err := s.SetAsk("desk/w5:p1", at.Add(time.Second), Ask{State: AskSafe}); ok || err != nil {
		t.Fatalf("another mark's answer applied: %v %v", ok, err)
	}
	if ok, _ := s.SetAsk("desk/w5:p1", at, Ask{State: AskUnsafe, Reason: "PR open"}); !ok {
		t.Fatal("answer not applied")
	}
	m := s.Marks()[0]
	if m.Ask.State != AskUnsafe || m.Ask.At.IsZero() {
		t.Fatalf("ask = %+v", m.Ask)
	}
	m.Ask.State = "changed"
	if s.Marks()[0].Ask.State != AskUnsafe {
		t.Fatal("Marks shares the ask")
	}
	// A worker's mark too, and not after it is cleared.
	e, _ := s.Add(Entry{Host: "desk", AgentID: "desk/w9:p1", Branch: "fix", Status: Finished})
	s.SetMark(Mark{AgentID: e.AgentID, At: at})
	if ok, _ := s.SetAsk(e.AgentID, at, Ask{State: AskSafe}); !ok {
		t.Fatal("worker answer not applied")
	}
	s.ClearMark(e.AgentID)
	if ok, _ := s.SetAsk(e.AgentID, at, Ask{State: AskSafe}); ok {
		t.Fatal("answer applied to a cleared mark")
	}
}

func TestCallbackQueue(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	asked, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running, ReplyTo: &Ref{AgentID: "desk/w1:p1", Name: "coordinator"}})
	plain, _ := s.Add(Entry{AgentID: "desk/w9:p2", Status: Running}) // started by the user
	now := time.Now()
	work := []herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusWorking), agent("desk/w9:p2", herdr.StatusWorking)}
	idle := []herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusIdle), agent("desk/w9:p2", herdr.StatusIdle)}
	s.Observe(work, now)
	if len(s.PendingCallbacks()) != 0 {
		t.Fatal("callback before finishing")
	}
	s.Observe(idle, now)
	p := s.PendingCallbacks()
	if len(p) != 1 || p[0].ID != asked.ID || p[0].Callback.State != CallbackPending || p[0].ReplyTo.Name != "coordinator" {
		t.Fatalf("pending = %+v", p)
	}
	if got, _ := s.Get(plain.ID); got.Callback != nil {
		t.Fatal("callback for a handoff nobody asked for")
	}

	// Back to work drops it; finishing again queues a new one, and a
	// settle with the old queue time is ignored.
	old := p[0].Callback.At
	s.Observe(work, now)
	if got, _ := s.Get(asked.ID); got.Callback != nil {
		t.Fatalf("callback kept: %+v", got.Callback)
	}
	later := now.Add(time.Minute)
	s.Observe(idle, later)
	if err := s.CallbackDone(asked.ID, old, CallbackDelivered, "desk/w1:p1", later); err != nil {
		t.Fatal(err)
	}
	if len(s.PendingCallbacks()) != 1 {
		t.Fatal("stale settle applied")
	}
	cur := s.PendingCallbacks()[0].Callback.At
	s.CallbackTried(asked.ID, cur)
	s.CallbackDone(asked.ID, cur, CallbackDelivered, "desk/w1:p1", later)
	got, _ := s.Get(asked.ID)
	if got.Callback.State != CallbackDelivered || got.Callback.To != "desk/w1:p1" || got.Callback.Tries != 2 || len(s.PendingCallbacks()) != 0 {
		t.Fatalf("delivered = %+v", got.Callback)
	}
	// It survives a reload.
	s2, _ := Open(s.path)
	if got, _ := s2.Get(asked.ID); got.Callback == nil || got.ReplyTo == nil {
		t.Fatalf("reload = %+v", got)
	}
}

func TestExplicitReport(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	asked, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	now := time.Now()
	work := []herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusWorking)}
	idle := []herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusIdle)}
	if _, ok, _ := s.Report("desk/nobody", "x", now); ok {
		t.Fatal("report for an agent without an entry")
	}
	// Reporting needs no earlier sighting of the worker working.
	e, ok, err := s.Report(asked.AgentID, "## Summary\nexplicit", now)
	if !ok || err != nil || e.Status != Finished || e.ReportSource != "explicit" || e.Callback == nil || e.Callback.State != CallbackPending {
		t.Fatalf("report = %+v %v %v", e, ok, err)
	}
	// The turn that ran the report is still working: it stays finished.
	if c := s.Observe(work, now); len(c) != 0 {
		t.Fatalf("capture = %+v", c)
	}
	if got, _ := s.Get(asked.ID); got.Status != Finished || got.FinalReport != "## Summary\nexplicit" {
		t.Fatalf("working after report = %+v", got)
	}
	// Idle: no guess replaces the report.
	if c := s.Observe(idle, now); len(c) != 0 {
		t.Fatalf("capture at idle = %+v", c)
	}
	s.SetReport(asked.ID, e.FinishedAt, "a guess")
	if got, _ := s.Get(asked.ID); got.FinalReport != "## Summary\nexplicit" || got.AwaitIdle {
		t.Fatalf("idle = %+v", got)
	}
	// A second report while finished replaces the text, not the callback.
	at := e.Callback.At
	e2, _, _ := s.Report(asked.AgentID, "second", now.Add(time.Minute))
	if e2.FinalReport != "second" || !e2.Callback.At.Equal(at) {
		t.Fatalf("second = %+v", e2)
	}
	s.Observe(idle, now)
	// New work after that is new work; the worker's own report stays.
	s.Observe(work, now)
	if got, _ := s.Get(asked.ID); got.Status != Running || got.FinalReport != "second" || got.ReportSource != "explicit" || got.Callback != nil {
		t.Fatalf("rerun = %+v", got)
	}
}

// The turn that ran `comebye report` is absorbed only briefly: a worker
// seen working long after it reported has been given more to do.
func TestExplicitReportGrace(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	e, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running})
	now := time.Now()
	s.Report(e.AgentID, "done", now)
	work := []herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusWorking)}
	s.Observe(work, now.Add(30*time.Second))
	if g, _ := s.Get(e.ID); g.Status != Finished {
		t.Fatalf("reopened inside the grace: %+v", g)
	}
	s.Observe(work, now.Add(reportTurnGrace+time.Second))
	if g, _ := s.Get(e.ID); g.Status != Running || g.FinalReport != "done" || g.ReportSource != "explicit" {
		t.Fatalf("not reopened after the grace: %+v", g)
	}
}

// Only `comebye report` replaces a worker's own report: a later round that
// ends idle, and the capture of its last message, leave it alone. A guessed
// report is still cleared and guessed again.
func TestExplicitReportSurvivesLaterRounds(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	e, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running})
	now := time.Now()
	work := []herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusWorking)}
	idle := []herdr.AgentInfo{agent("desk/w9:p1", herdr.StatusIdle)}
	s.Report(e.AgentID, "## Summary\nthe report", now)
	later := now.Add(reportTurnGrace + time.Minute)
	s.Observe(work, later) // asked to do more
	if c := s.Observe(idle, later.Add(time.Minute)); len(c) != 0 {
		// A capture would be harmless only if SetReport refuses it.
		for _, en := range c {
			s.SetReport(en.ID, en.FinishedAt, "Done, anything else?")
		}
	}
	got, _ := s.Get(e.ID)
	s.SetReport(e.ID, got.FinishedAt, "Done, anything else?")
	if got, _ = s.Get(e.ID); got.Status != Finished || got.FinalReport != "## Summary\nthe report" || got.ReportSource != "explicit" {
		t.Fatalf("after a later round = %+v", got)
	}
	// A new explicit report does replace it.
	s.Report(e.AgentID, "newer", later.Add(2*time.Minute))
	if got, _ = s.Get(e.ID); got.FinalReport != "newer" {
		t.Fatalf("newer = %+v", got)
	}
	// A guess is cleared by the next round.
	g, _ := s.Add(Entry{AgentID: "desk/w8:p1", Status: Running})
	gwork := []herdr.AgentInfo{agent("desk/w8:p1", herdr.StatusWorking)}
	gidle := []herdr.AgentInfo{agent("desk/w8:p1", herdr.StatusIdle)}
	s.Observe(gwork, now)
	s.Observe(gidle, now)
	gg, _ := s.Get(g.ID)
	s.SetReport(g.ID, gg.FinishedAt, "a guess")
	s.Observe(gwork, now)
	if gg, _ = s.Get(g.ID); gg.Status != Running || gg.FinalReport != "" {
		t.Fatalf("guess kept: %+v", gg)
	}
}

// A worker whose handoff is landed or marked ready to remove can still
// report: that is a new round's report, and the mark no longer holds.
func TestReportAfterLandedOrMarked(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	now := time.Now()
	l, _ := s.Add(Entry{AgentID: "desk/w1:p1", Status: Landed, FinalReport: "old"})
	if e, ok, err := s.Report(l.AgentID, "after landing", now); !ok || err != nil || e.Status != Finished || e.FinalReport != "after landing" {
		t.Fatalf("landed: %+v %v %v", e, ok, err)
	}
	m, _ := s.Add(Entry{AgentID: "desk/w2:p1", Status: Finished, FinalReport: "old"})
	if _, err := s.SetMark(Mark{AgentID: m.AgentID, Reason: "done"}); err != nil {
		t.Fatal(err)
	}
	if g, _ := s.Get(m.ID); g.Status != ReadyToRemove {
		t.Fatalf("not marked: %+v", g)
	}
	e, ok, err := s.Report(m.AgentID, "after the mark", now)
	if !ok || err != nil || e.Status != Finished || e.FinalReport != "after the mark" || e.Mark != nil || e.MarkedFrom != "" {
		t.Fatalf("marked: %+v %v %v", e, ok, err)
	}
}

// A failed handoff handed off again is replaced in its plan, not counted
// twice.
func TestPlanSupersedesFailedMember(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	now := time.Now()
	p, _ := s.AddPlan(Plan{Title: "x", Size: 1})
	s.Add(Entry{Host: "desk", RepoName: "r", Branch: "b", Status: Failed, PlanID: p.ID, CreatedAt: now.Add(-time.Minute)})
	if got := s.EvalPlans(now, nil); len(got) != 1 || got[0].Outcome != PlanPartial {
		t.Fatalf("failed alone = %+v", got)
	}
	again, _ := s.Add(Entry{Host: "desk", RepoName: "r", Branch: "b", AgentID: "desk/w1:p1", Status: Running, PlanID: p.ID, CreatedAt: now})
	if m := s.Members(p.ID); len(m) != 1 || m[0].ID != again.ID {
		t.Fatalf("members = %+v", m)
	}
	s.Observe([]herdr.AgentInfo{agent(again.AgentID, herdr.StatusWorking)}, now)
	s.Observe([]herdr.AgentInfo{agent(again.AgentID, herdr.StatusIdle)}, now)
	if got := s.EvalPlans(now, nil); len(got) != 1 || got[0].Outcome != PlanDone {
		t.Fatalf("after the retry = %+v", got)
	}
}

func inst(id, instance string, st herdr.AgentStatus) herdr.AgentInfo {
	return herdr.AgentInfo{ID: id, Status: st, Instance: instance}
}

// A spot worker's name is reused: its old VM is destroyed and a new one gets
// the same name, so the agent id "w1/w2:p1" names two different agents. An
// unfinished entry of the first must not follow the second's status.
func TestReusedWorkerNameDoesNotFollowNewInstance(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	old, _ := s.Add(Entry{Host: "w1", HostInstance: "i-old", AgentID: "w1/w2:p1", Branch: "old", Brief: "first VM's job", Status: Running, SawWorking: true})
	// The first w1 is destroyed: its agent disappears. The entry stays as it was.
	s.Observe(nil, time.Now())
	if e, _ := s.Get(old.ID); e.Status != Running {
		t.Fatalf("entry moved while its agent was gone: %v", e.Status)
	}
	// A new VM is created under the same name and its pane has the same id.
	// It is idle: it has not been given anything.
	if caps := s.Observe([]herdr.AgentInfo{inst("w1/w2:p1", "i-new", herdr.StatusIdle)}, time.Now()); len(caps) != 0 {
		t.Fatalf("captured a report from the wrong machine: %+v", caps)
	}
	e, _ := s.Get(old.ID)
	if e.Status != Lost || e.FinishedAt != nil || e.LostAt == nil || !strings.Contains(e.Error, "i-new") {
		t.Fatalf("old entry = %v finished=%v lost=%v err=%q; want lost, not finished", e.Status, e.FinishedAt, e.LostAt, e.Error)
	}
	if _, ok := s.ByAgent("w1/w2:p1"); ok {
		t.Fatal("a lost entry still answers for the new w1's pane")
	}
}

func TestReportedEntryDoesNotRestartOnNewInstance(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	old, _ := s.Add(Entry{Host: "w1", HostInstance: "i-old", AgentID: "w1/w2:p1", Branch: "b", Status: Finished, FinalReport: "done"})
	s.Observe([]herdr.AgentInfo{inst("w1/w2:p1", "i-new", herdr.StatusWorking)}, time.Now())
	e, _ := s.Get(old.ID)
	if e.Status != Finished || e.FinalReport != "done" {
		t.Fatalf("a new machine's work restarted the old report: %+v", e)
	}
	// The pane id now belongs to the new machine: the old entry no longer answers for it.
	if _, ok := s.ByAgent("w1/w2:p1"); ok {
		t.Fatal("ByAgent found the old instance's entry for the new instance's pane")
	}
}

func TestSameInstanceKeepsFollowing(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	old, _ := s.Add(Entry{Host: "w1", HostInstance: "i-1", AgentID: "w1/w2:p1", Status: Running, SawWorking: true})
	s.Observe([]herdr.AgentInfo{inst("w1/w2:p1", "i-1", herdr.StatusIdle)}, time.Now()) // a stop/start keeps the id
	if e, _ := s.Get(old.ID); e.Status != Finished {
		t.Fatalf("status %v, want finished", e.Status)
	}
}

func TestLoseInstance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	s, _ := Open(path)
	run, _ := s.Add(Entry{Host: "w1", HostInstance: "i-1", AgentID: "w1/w2:p1", Status: Running, Callback: &Callback{State: CallbackPending}})
	fin, _ := s.Add(Entry{Host: "w1", HostInstance: "i-1", AgentID: "w1/w3:p1", Status: Finished})
	other, _ := s.Add(Entry{Host: "w1", HostInstance: "i-2", AgentID: "w1/w4:p1", Status: Running})
	legacy, _ := s.Add(Entry{Host: "w1", AgentID: "w1/w5:p1", Status: Running})
	lost, err := s.LoseInstance("w1", "i-1", "its host w1 was removed")
	if err != nil || len(lost) != 1 || lost[0].ID != run.ID {
		t.Fatalf("lost = %+v, %v", lost, err)
	}
	if s2, _ := Open(path); true {
		if e, _ := s2.Get(run.ID); e.Status != Lost || e.Error == "" || e.Callback != nil {
			t.Fatalf("not saved as lost: %+v", e)
		}
	}
	for id, want := range map[string]Status{fin.ID: Finished, other.ID: Running, legacy.ID: Running} {
		if e, _ := s.Get(id); e.Status != want {
			t.Fatalf("%s = %v, want %v", id, e.Status, want)
		}
	}
	if n, _ := s.LoseInstance("w1", "", "x"); n != nil {
		t.Fatal("an empty instance must lose nothing")
	}
}

func TestBackfill(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	a, _ := s.Add(Entry{Host: "w1", AgentID: "w1/w2:p1", Status: Running})
	b, _ := s.Add(Entry{Host: "desk", AgentID: "desk/w2:p1", Status: Running})
	c, _ := s.Add(Entry{Host: "w1", AgentID: "w1/w9:p1", Status: Removed})
	d, _ := s.Add(Entry{Host: "w1", HostInstance: "i-keep", AgentID: "w1/w3:p1", Status: Running})
	n, err := s.Backfill(map[string]string{"w1": "i-now"})
	if err != nil || n != 1 {
		t.Fatalf("backfilled %d, %v", n, err)
	}
	for id, want := range map[string]string{a.ID: "i-now", b.ID: "", c.ID: "", d.ID: "i-keep"} {
		if e, _ := s.Get(id); e.HostInstance != want {
			t.Fatalf("%s instance = %q, want %q", id, e.HostInstance, want)
		}
	}
}

// A ledger file from before instances loads unchanged and behaves as it did.
func TestOldLedgerFileLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	old := `{"version":1,"entries":[{"id":"h1","host":"w1","agent_id":"w1/w2:p1","branch":"b","brief":"x","status":"running","saw_working":true,"created_at":"2026-01-01T00:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	e, _ := s.Get("h1")
	if e.HostInstance != "" || e.Status != Running {
		t.Fatalf("%+v", e)
	}
	s.Observe([]herdr.AgentInfo{inst("w1/w2:p1", "i-any", herdr.StatusIdle)}, time.Now())
	if e, _ := s.Get("h1"); e.Status != Finished {
		t.Fatalf("an entry without an instance should follow its agent as before: %v", e.Status)
	}
}

// settle delivers the entry's pending callback, as the server does.
func settle(t *testing.T, s *Store, id string) {
	t.Helper()
	e, _ := s.Get(id)
	if e.Callback == nil || e.Callback.State != CallbackPending {
		t.Fatalf("no pending callback: %+v", e.Callback)
	}
	s.CallbackDone(id, e.Callback.At, CallbackDelivered, "desk/w1:p1", time.Now())
}

// A watcher goes idle after every round: the requester hears once, then
// again only when the worker files a new report.
func TestNoticeOnlyForNewReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	s, _ := Open(path)
	e, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	work := []herdr.AgentInfo{agent(e.AgentID, herdr.StatusWorking)}
	idle := []herdr.AgentInfo{agent(e.AgentID, herdr.StatusIdle)}
	now := time.Now()
	round := func() {
		now = now.Add(time.Minute)
		s.Observe(work, now)
		now = now.Add(time.Minute)
		s.Observe(idle, now)
	}
	notices := 0
	count := func() {
		if len(s.PendingCallbacks()) == 1 {
			settle(t, s, e.ID)
			notices++
		}
	}
	// Never reported: the first idle surfaces it once.
	round()
	count()
	for i := 0; i < 5; i++ {
		round()
		count()
	}
	if notices != 1 {
		t.Fatalf("watcher with no report: %d notices", notices)
	}
	// A restart in between neither resends nor loses.
	s, _ = Open(path)
	round()
	count()
	if notices != 1 {
		t.Fatalf("after restart: %d notices", notices)
	}
	// A new report is one more notice, however many idle rounds follow.
	s.Observe(work, now.Add(time.Minute))
	now = now.Add(time.Minute)
	if _, ok, _ := s.Report(e.AgentID, "found something", now); !ok {
		t.Fatal("report refused")
	}
	count()
	s.Observe(idle, now)
	round()
	round()
	count()
	if notices != 2 {
		t.Fatalf("after a new report: %d notices", notices)
	}
	s, _ = Open(path)
	round()
	count()
	if notices != 2 {
		t.Fatalf("after second restart: %d notices", notices)
	}
}

// A notice that was queued but never delivered before the worker resumed
// is not counted as sent.
func TestUndeliveredNoticeIsNotLost(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	e, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	now := time.Now()
	for i := 0; i < 2; i++ {
		s.Observe([]herdr.AgentInfo{agent(e.AgentID, herdr.StatusWorking)}, now)
		s.Observe([]herdr.AgentInfo{agent(e.AgentID, herdr.StatusIdle)}, now)
	}
	if len(s.PendingCallbacks()) != 1 {
		t.Fatal("undelivered notice dropped")
	}
}

func TestUpdateAskKeepsTheMarkAndItsItems(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	m := Mark{AgentID: "desk/w1:p1", At: at, Ask: &Ask{State: AskUnsafe, At: at, Items: []AskItem{{Type: ItemPR, Repo: "o/r", Number: 3}}}}
	if _, err := s.SetMark(m); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if ok, err := s.UpdateAsk(m.AgentID, at, func(a *Ask) bool { a.ReaskedAt = &now; a.Items[0].Number = 9; return true }); !ok || err != nil {
		t.Fatal(ok, err)
	}
	got := s.Marks()[0].Ask
	if got.ReaskedAt == nil || got.State != AskUnsafe || got.Items[0].Number != 9 {
		t.Fatalf("ask = %+v", got)
	}
	// A different mark, an fn that declines, and a mark with no answer are left alone.
	if ok, _ := s.UpdateAsk(m.AgentID, at.Add(time.Second), func(a *Ask) bool { a.State = AskSafe; return true }); ok {
		t.Error("changed another mark's answer")
	}
	if ok, _ := s.UpdateAsk(m.AgentID, at, func(a *Ask) bool { a.State = AskSafe; return false }); ok || s.Marks()[0].Ask.State != AskUnsafe {
		t.Error("declined update applied")
	}
	if _, err := s.SetMark(Mark{AgentID: "desk/w2:p1", At: at}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := s.UpdateAsk("desk/w2:p1", at, func(a *Ask) bool { return true }); ok {
		t.Error("updated a mark with no answer")
	}
	// Copies: editing a returned mark does not reach the store.
	s.Marks()[0].Ask.Items[0].Number = 77
	if s.Marks()[0].Ask.Items[0].Number != 9 {
		t.Error("Marks() shares items with the store")
	}
}

// A worker that files the very same report again (a retried command, a
// second `comebye report` for one turn) has said nothing new: the
// requester is not told twice. A changed report is a new notice.
func TestResentSameReportIsNotANewNotice(t *testing.T) {
	s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
	e, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
	now := time.Now()
	if _, ok, _ := s.Report(e.AgentID, "done: all green", now); !ok {
		t.Fatal("report refused")
	}
	settle(t, s, e.ID)
	for i := 0; i < 2; i++ {
		now = now.Add(time.Minute)
		if _, ok, _ := s.Report(e.AgentID, "done: all green", now); !ok {
			t.Fatal("re-report refused")
		}
	}
	if n := len(s.PendingCallbacks()); n != 0 {
		t.Fatalf("same report again queued %d notices", n)
	}
	now = now.Add(ReportRefileWindow) // past a same-turn correction
	s.Report(e.AgentID, "done: all green, plus a follow-up", now)
	if n := len(s.PendingCallbacks()); n != 1 {
		t.Fatalf("a changed report queued %d notices, want 1", n)
	}
}

func TestNoticeKeysSurviveRestartAndAreBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	s, _ := Open(path)
	e, err := s.Add(Entry{Host: "h", Branch: "b", AgentID: "h/w1:p1", Status: Running})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxNoticeKeys+3; i++ {
		if err := s.AddNoticeKey(e.ID, fmt.Sprintf("k%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !again.HasNoticeKey(e.ID, fmt.Sprintf("k%d", maxNoticeKeys+2)) || again.HasNoticeKey(e.ID, "k0") {
		t.Fatal("keys after a restart: the newest must be kept and the oldest dropped")
	}
}

// The same report sent again after the entry landed, or was marked ready
// to remove, is not a new round: the requester was told about this very
// text already (a repeat finished notice reached the coordinator twice).
func TestResentSameReportAfterLandedOrMarkedIsNotANewRound(t *testing.T) {
	for _, st := range []Status{Landed, ReadyToRemove} {
		s, _ := Open(filepath.Join(t.TempDir(), "ledger.json"))
		e, _ := s.Add(Entry{AgentID: "desk/w9:p1", Status: Running, ReplyTo: &Ref{AgentID: "desk/w1:p1"}})
		now := time.Now()
		s.Report(e.AgentID, "done: all green", now)
		settle(t, s, e.ID)
		s.mu.Lock()
		s.byAgent(e.AgentID).Status = st
		s.mu.Unlock()
		got, ok, err := s.Report(e.AgentID, "done: all green", now.Add(time.Minute))
		if !ok || err != nil {
			t.Fatalf("%s: %v %v", st, ok, err)
		}
		if n := len(s.PendingCallbacks()); n != 0 || got.ReportSeq != 1 {
			t.Fatalf("%s: same report again queued %d notices, ReportSeq %d; want 0 and 1", st, n, got.ReportSeq)
		}
	}
}
