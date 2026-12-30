package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// One row per hold (issue #154): each alone holds, and its reason says which.
func TestHoldReason(t *testing.T) {
	agent := "desk/w1:p1"
	loop := ledger.Entry{LoopState: ledger.LoopState{Loop: "watch the PRs", LoopEveryMinutes: 120}}
	for _, c := range []struct {
		name string
		e    ledger.Entry
		f    holdFacts
		want string // "" or a part of the reason
	}{
		{"nothing", ledger.Entry{}, holdFacts{}, ""},
		{"a hub loop", loop, holdFacts{}, "held: a hub loop runs it (every 2h)"},
		{"a standing role", ledger.Entry{LoopState: ledger.LoopState{Standing: "drives the open PRs"}}, holdFacts{}, "held: standing (drives the open PRs)"},
		{"a background task", ledger.Entry{}, holdFacts{Background: []transcript.BackgroundTask{{Tool: "Bash", Desc: "watch CI"}}}, "held: waiting on a background task (watch CI)"},
		{"a wakeup", ledger.Entry{}, holdFacts{Background: []transcript.BackgroundTask{{Tool: "Wakeup", Desc: "check again"}}}, "held: waiting on a scheduled wakeup (check again)"},
		{"an in-session cron", ledger.Entry{}, holdFacts{Cron: true}, "held: an in-session cron"},
		{"a to-do waiting on it", ledger.Entry{}, holdFacts{Todo: &todo.Todo{ID: "t0123456789", Waiting: &todo.TodoAgent{ID: agent}}}, "held: to-do t0123456789 is waiting on it"},
		{"a decision set waiting on it", ledger.Entry{}, holdFacts{Todo: &todo.Todo{ID: "t0123456789", Set: &todo.TodoSet{}, Waiting: &todo.TodoAgent{ID: agent}}}, "held: decision set t0123456789 is waiting on it"},
		{"its own open question", ledger.Entry{}, holdFacts{Todo: &todo.Todo{ID: "t0123456789", CreatedByID: agent}}, "held: to-do t0123456789 is its open question"},
		{"a queued prompt", ledger.Entry{}, holdFacts{Queued: 2}, "held: 2 prompts queued for it"},
		{"kept by the user", ledger.Entry{RemovalState: ledger.RemovalState{Kept: &ledger.Kept{By: "the user", At: time.Now()}}}, holdFacts{}, "held: kept by the user"},
	} {
		got := holdReason(c.e, c.f)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

// Which to-dos hold an agent: the automatic removal's rule (open or answered,
// waiting on it, not a follow-up) and the park guard's (its own open question,
// not one the hub filed for it).
func TestTodoHolds(t *testing.T) {
	me, other := "desk/w1:p1", "desk/w2:p1"
	w := &todo.TodoAgent{ID: me}
	for _, c := range []struct {
		name string
		t    todo.Todo
		want bool
	}{
		{"open decision waiting on it", todo.Todo{Kind: "decision", State: todo.TodoOpen, Waiting: w}, true},
		{"open action waiting on it", todo.Todo{Kind: "action", State: todo.TodoOpen, Waiting: w}, true},
		{"answered, not yet relayed", todo.Todo{Kind: "decision", State: todo.TodoAnswered, Waiting: w}, true},
		{"a decision set waiting on it", todo.Todo{Kind: "decision", State: todo.TodoOpen, Set: &todo.TodoSet{}, Waiting: w}, true},
		{"a follow-up waiting on it", todo.Todo{Kind: "followup", State: todo.TodoOpen, Waiting: w}, false},
		{"closed", todo.Todo{Kind: "decision", State: todo.TodoDone, Waiting: w}, false},
		{"waiting on another", todo.Todo{Kind: "decision", State: todo.TodoOpen, Waiting: &todo.TodoAgent{ID: other}}, false},
		{"its own open question", todo.Todo{Kind: "decision", State: todo.TodoOpen, CreatedByID: me}, true},
		{"one the hub filed for it", todo.Todo{Kind: "decision", State: todo.TodoOpen, CreatedByID: me, Source: todo.SourceBlocked}, false},
		{"its own, closed", todo.Todo{Kind: "decision", State: todo.TodoDone, CreatedByID: me}, false},
	} {
		if got := todoHolds(c.t, me); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// sessionSchedule reads a cron from anywhere in the file, and a CronDelete
// after it ends it.
func TestSessionScheduleCron(t *testing.T) {
	dir := t.TempDir()
	line := func(ts, name, input string) string {
		return `{"type":"assistant","timestamp":"` + ts + `","message":{"content":[{"type":"tool_use","id":"x","name":"` + name + `","input":` + input + `}]}}` + "\n"
	}
	pad := strings.Repeat(`{"type":"user","message":{"content":"filler"}}`+"\n", 5000)
	for _, c := range []struct {
		name, body string
		want       bool
	}{
		{"none", pad, false},
		{"a daily cron long ago", line("2026-12-01T09:00:00Z", "CronCreate", `{"cron":"0 9 * * *","prompt":"/loop check PRs"}`) + pad, true},
		{"a one-shot cron", line("2026-12-01T09:00:00Z", "CronCreate", `{"cron":"0 9 * * *","recurring":false}`) + pad, false},
		{"deleted since", line("2026-12-01T09:00:00Z", "CronCreate", `{"cron":"0 9 * * *"}`) + pad + line("2026-12-02T09:00:00Z", "CronDelete", `{"id":"c1"}`), false},
	} {
		p := filepath.Join(dir, strings.ReplaceAll(c.name, " ", "-")+".jsonl")
		if err := os.WriteFile(p, []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		got, _, err := sessionSchedule(p)
		if err != nil || got != c.want {
			t.Errorf("%s: cron = %v (%v), want %v", c.name, got, err, c.want)
		}
	}
}

// The sweep, end to end: each hold keeps a finished, merged, clean worker from
// being marked, and says why; with the hold gone it is marked as before.
func TestSweepHoldSet(t *testing.T) {
	for _, c := range []struct {
		name string
		hold func(f *sweepFix, id string) (release func())
		want string
	}{
		{"a to-do waiting on it", func(f *sweepFix, id string) func() {
			it, _, err := f.s.todos.Add(todo.Todo{Question: "which way?", Kind: "decision", State: todo.TodoOpen, CreatedBy: "coord", Waiting: &todo.TodoAgent{ID: id, Name: "merged"}})
			if err != nil {
				t.Fatal(err)
			}
			return func() { f.s.todos.Close(it.ID, todo.TodoDone, "me", "") }
		}, "held: to-do t"},
		{"a queued prompt", func(f *sweepFix, id string) func() {
			q, _, err := f.s.pq.add(QueuedPrompt{Agent: id, Name: "merged", Text: "one more thing", From: "user"})
			if err != nil {
				t.Fatal(err)
			}
			return func() { f.s.pq.settle(q.ID, QueueCancelled, false) }
		}, "held: 1 prompt queued for it"},
		{"an in-session cron", func(f *sweepFix, id string) func() {
			on := true
			f.s.cronRead = func(a herdr.AgentInfo) bool { return on && a.Name == "merged" }
			return func() { on = false }
		}, "held: an in-session cron"},
		{"a hub loop, after an explicit report", func(f *sweepFix, id string) func() {
			// Not between passes (that has its own skip): the loop worker
			// reported, which today makes it an ordinary finished entry.
			e, _ := f.s.ledger.ByAgent(id)
			at := time.Now().Add(-time.Hour)
			if _, _, err := f.s.ledger.Fixture(e.ID, func(x *ledger.Entry) {
				x.Loop, x.LoopEveryMinutes = "watch PR 7", 60
				x.ReportSource, x.FinalReport, x.ReportAt = "explicit", "pass done", &at
			}); err != nil {
				t.Fatal(err)
			}
			return func() { f.s.ledger.Fixture(e.ID, func(x *ledger.Entry) { x.Loop, x.LoopEveryMinutes = "", 0 }) }
		}, "held: a hub loop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newSweepFix(t)
			id := f.ids["merged"]
			release := c.hold(f, id)
			r := sweepOf(t, f.s, `{}`)
			if cl, why := classOf(r, id); cl != SweepSkip || !strings.Contains(why, c.want) {
				t.Fatalf("held: %s %q, want skip %q", cl, why, c.want)
			}
			if st := statusOf(f.s, id); st != ledger.Finished {
				t.Fatalf("it was marked: %s", st)
			}
			release()
			r = sweepOf(t, f.s, `{}`)
			if cl, why := classOf(r, id); cl != SweepReady {
				t.Fatalf("released: %s %q", cl, why)
			}
		})
	}
}

// The automatic removal and the sweep's clean-up ask the same hold set: a
// cron alone keeps a SAFE, clean session.
func TestAutoRemoveHeldByCron(t *testing.T) {
	s, _, _ := coordServer(t)
	s.cronRead = func(herdr.AgentInfo) bool { return true }
	it := &removal{ID: "desk/w2:p1", Host: "desk", PaneID: "w2:p1", Live: liveInfo{Present: true, Status: herdr.StatusIdle}}
	f := s.autoFactsOf(context.Background(), it)
	if !strings.Contains(f.Hold, "in-session cron") {
		t.Fatalf("hold = %q", f.Hold)
	}
	clean := &removal{ID: "desk/w2:p1", EntryID: "e1", Worktree: "/wt", Live: liveInfo{Present: true, Status: herdr.StatusIdle},
		Mark:   ledger.Mark{Ask: &ledger.Ask{State: ledger.AskSafe}},
		Checks: &worktreeChecks{Exists: true, Detail: &worktreeDetail{}, Origin: &originCheck{Ref: "origin/main", Fetched: true, Records: true}}}
	if ok, why := autoRemoveVerdict(clean, f); ok || !strings.Contains(why, "in-session cron") {
		t.Fatalf("auto-remove: %v %q", ok, why)
	}
	if ok, why := sweepCleanVerdict(clean, f); ok || !strings.Contains(why, "in-session cron") {
		t.Fatalf("sweep clean: %v %q", ok, why)
	}
}

// A gone agent has no session: background tasks and cron do not hold it in
// the sweep, a to-do still does.
func TestSweepHoldGoneAgent(t *testing.T) {
	now := time.Now()
	e := ledger.Entry{Status: ledger.Finished}
	if why := sweepHold(e, nil, holdFacts{Cron: true, Background: []transcript.BackgroundTask{{Tool: "Bash"}}}, defaultSweepIdle, now); why != "" {
		t.Fatalf("gone, session holds: %q", why)
	}
	if why := sweepHold(e, nil, holdFacts{Todo: &todo.Todo{ID: "t0123456789", Waiting: &todo.TodoAgent{ID: "x"}}}, defaultSweepIdle, now); !strings.Contains(why, "to-do t0123456789") {
		t.Fatalf("gone, to-do: %q", why)
	}
}

// The archive's daily proof does not take held work out to mark it: a to-do
// waiting on the archived agent keeps it archived until the next proof.
func TestArchiveRecheckHeld(t *testing.T) {
	r := newArchiveRig(t, "feat/landed")
	fin := time.Now().Add(-8 * day)
	e := r.add(t, ledger.Entry{Branch: "feat/landed", AgentID: "desk/w9:p1", AgentName: "landed", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &fin, FinalReport: "r"}})
	if _, err := r.s.archiveOne(context.Background(), e, nil, todo.AutoCreator, "idle", true); err != nil {
		t.Fatal(err)
	}
	git(t, r.repo, "merge", "-q", "--no-edit", "feat/landed")
	git(t, r.repo, "update-ref", "refs/remotes/origin/main", "main")
	git(t, r.repo, "update-ref", "refs/remotes/origin/feat/landed", "feat/landed")
	it, _, err := r.s.todos.Add(todo.Todo{Question: "which way?", Kind: "decision", State: todo.TodoOpen, CreatedBy: "coord", Waiting: &todo.TodoAgent{ID: "desk/w9:p1", Name: "landed"}})
	if err != nil {
		t.Fatal(err)
	}
	r.s.ledger.UpdateArchive(e.ID, func(a *ledger.Archival) { a.CheckedAt = nil })
	r.s.archiveRecheckAll(context.Background(), time.Now())
	if g, _ := r.s.ledger.Get(e.ID); g.Status != ledger.Archived || g.Mark != nil {
		t.Fatalf("held, it left the archive: %s %+v", g.Status, g.Mark)
	}
	// The to-do is closed: the next proof marks it, as before.
	r.s.todos.Close(it.ID, todo.TodoDone, "me", "")
	r.s.ledger.UpdateArchive(e.ID, func(a *ledger.Archival) { a.CheckedAt = nil })
	r.s.archiveRecheckAll(context.Background(), time.Now())
	r.s.asking.Wait()
	if g, _ := r.s.ledger.Get(e.ID); g.Status != ledger.ReadyToRemove {
		t.Fatalf("released = %s", g.Status)
	}
}

// The auto clean-up does not mark a landed entry a to-do waits on.
func TestAutoCleanupHeld(t *testing.T) {
	s, _, e := landedGreen(t)
	if _, _, err := s.todos.Add(todo.Todo{Question: "ship it?", Kind: "decision", State: todo.TodoOpen, CreatedBy: "coord", Waiting: &todo.TodoAgent{ID: e.AgentID}}); err != nil {
		t.Fatal(err)
	}
	s.autoCleanOne(e)
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Landed || g.Mark != nil {
		t.Fatalf("held, it was marked: %s", g.Status)
	}
}

// One row per hold, for parking (slice U5): each alone keeps an agent idle
// for 30 hours in a clean worktree from being suggested or parked
// automatically, and parkBlock names the hold. Rows that need a handoff add
// one; the rest hold an agent with none.
var parkHoldRows = []struct {
	name string
	hold func(t *testing.T, s *Server, a *herdr.AgentInfo)
	want string
}{
	{"kept by the user (a handoff)", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		parkHoldEntry(t, s, *a, ledger.Entry{})
		keepAgent(t, s, a.ID)
	}, "held: kept by the user"},
	{"kept by the user (no handoff)", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		keepAgent(t, s, a.ID)
	}, "held: kept by the user"},
	{"a standing role", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		parkHoldEntry(t, s, *a, ledger.Entry{LoopState: ledger.LoopState{Standing: "watches the PRs"}})
	}, "held: standing (watches the PRs)"},
	{"a hub loop", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		parkHoldEntry(t, s, *a, ledger.Entry{LoopState: ledger.LoopState{Loop: "watch PR 7", LoopEveryMinutes: 60}})
	}, "held: a hub loop"},
	{"a background task", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		a.Background = []herdr.BackgroundTask{{Kind: "bash", Label: "tests"}}
	}, "held: waiting on"},
	{"an in-session cron", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		s.cronRead = func(x herdr.AgentInfo) bool { return x.ID == a.ID }
		s.cronStamp(*a) // the agent list's read, in the background
		s.waitBackground()
	}, "held: an in-session cron"},
	{"a to-do waiting on it", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		if _, _, err := s.todos.Add(todo.Todo{Question: "which way?", Kind: "decision", State: todo.TodoOpen, CreatedBy: "coord", Waiting: &todo.TodoAgent{ID: a.ID, Name: a.Name}}); err != nil {
			t.Fatal(err)
		}
	}, "held: to-do t"},
	{"its own open question", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		if _, _, err := s.todos.Add(todo.Todo{Question: "Which one?", Kind: "decision", CreatedBy: a.Name, CreatedByID: a.ID, Source: "agent"}); err != nil {
			t.Fatal(err)
		}
	}, "is its open question"},
	{"a queued prompt", func(t *testing.T, s *Server, a *herdr.AgentInfo) {
		if _, _, err := s.pq.add(QueuedPrompt{Agent: a.ID, Text: "later"}); err != nil {
			t.Fatal(err)
		}
	}, "held: 1 prompt queued for it"},
}

// parkHoldEntry gives a a handoff, finished, with x's holds.
func parkHoldEntry(t *testing.T, s *Server, a herdr.AgentInfo, x ledger.Entry) {
	t.Helper()
	x.Host, x.Branch, x.AgentID, x.PaneID, x.AgentName, x.Status = "desk", "feat/"+a.Name, a.ID, a.PaneID, a.Name, ledger.Finished
	if _, err := s.ledger.Add(x); err != nil {
		t.Fatal(err)
	}
}

// keepAgent marks a and then unmarks it: the user's Keep.
func keepAgent(t *testing.T, s *Server, id string) {
	t.Helper()
	if _, err := s.ledger.SetMark(ledger.Mark{AgentID: id, By: "hub", Reason: "idle"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ledger.KeepMark(id, ledger.Kept{By: "the user"}); err != nil || !ok {
		t.Fatalf("keep: %v %v", ok, err)
	}
}

func TestParkObeysHolds(t *testing.T) {
	for _, c := range parkHoldRows {
		t.Run(c.name, func(t *testing.T) {
			r := newSugRig(t)
			r.s.parkSug.auto = true
			var parked []string
			r.s.parkSug.parkOne = func(_ context.Context, a herdr.AgentInfo) (string, error) {
				parked = append(parked, a.Name)
				return "pk_" + a.Name, nil
			}
			a := r.idleFor("w8:p1", "held", 30*time.Hour)
			free := r.idleFor("w9:p1", "free", 30*time.Hour)
			c.hold(t, r.s, &a)
			if why := r.s.parkBlock(context.Background(), a, r.s.parkSug.after, r.now, holdOpts{}); !strings.Contains(why, c.want) {
				t.Fatalf("parkBlock = %q, want %q", why, c.want)
			}
			got := r.hinted(a, free)
			if got["held"] || len(parked) != 1 || parked[0] != "free" {
				t.Fatalf("suggested=%v parked=%v, want only free parked", got, parked)
			}
		})
	}
}
