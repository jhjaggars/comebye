package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The sweep takes Decide's answer by default and the old rules'
// with session_decider: old (decide.go).

// sweepCase is everything the sweep's rules read, all of it in favour of a mark.
type sweepCase struct {
	e      ledger.Entry
	live   *herdr.AgentInfo
	g      sweepGuards
	h      holdFacts
	unread bool
	c      *worktreeChecks
	cerr   string
	idle   time.Duration
}

func markableSweep(now time.Time) *sweepCase {
	long, fin := now.Add(-5*time.Hour), now.Add(-6*time.Hour)
	own := 1
	return &sweepCase{
		e: ledger.Entry{ID: "h1", AgentID: "a1", AgentName: "w1", Host: "h", Status: ledger.Finished, Worktree: "/w", Branch: "fix/x",
			RoundState: ledger.RoundState{ReportSource: "explicit", FinalReport: "done", FinishedAt: &fin, ReportAt: &fin}},
		live: &herdr.AgentInfo{ID: "a1", Name: "w1", Agent: "claude", Status: herdr.StatusIdle, StatusSince: &long},
		g:    sweepGuards{knownHost: true},
		c:    &worktreeChecks{Exists: true, Branch: "fix/x", BaseUsed: "main", OwnCommits: &own, Detail: &worktreeDetail{}},
		idle: 30 * time.Minute,
	}
}

func (c *sweepCase) decide(now time.Time) (class string, d lifecycle.Decision) {
	class, _ = oldSweep(c.e, c.live, c.g, c.h, c.c, c.cerr, c.idle, now)
	f := sweepFacts(c.e, c.live, c.g, c.h, c.unread, c.idle)
	f.Tree = treeFacts(c.c, c.cerr)
	return class, lifecycle.Decide(f, now)
}

// Every guard on the sweep's path, one at a time: with all other facts in
// favour of a mark, both deciders must keep the session, Decide by the rule
// named. A guard Decide lacked would answer "mark" here. oldMarks are the rows
// where the old rules lack the guard (knownDiffs).
func TestSweepGuardsOneByOne(t *testing.T) {
	now := time.Now()
	recent := now.Add(-time.Minute)
	for _, c := range []struct {
		name     string
		set      func(c *sweepCase)
		code     string
		oldMarks bool
	}{
		// sweepPrefilter
		{"a loop worker between passes", func(c *sweepCase) { c.e.Loop, c.e.ReportSource = "watch", "" }, "held", false},
		{"already marked", func(c *sweepCase) { c.e.Status = ledger.ReadyToRemove }, "sweep.marked", false},
		{"already marked, no handoff", func(c *sweepCase) { c.e.ID, c.e.Status, c.e.Mark = "", ledger.Running, &ledger.Mark{} }, "sweep.marked", false},
		{"waiting to start", func(c *sweepCase) { c.e.Status = ledger.Waiting }, "sweep.state", false},
		{"removed", func(c *sweepCase) { c.e.Status = ledger.Removed }, "sweep.state", false},
		{"failed", func(c *sweepCase) { c.e.Status = ledger.Failed }, "sweep.state", false},
		{"archived", func(c *sweepCase) { c.e.Status = ledger.Archived }, "sweep.state", false},
		{"running, idle a moment", func(c *sweepCase) { c.e.Status, c.live.StatusSince = ledger.Running, &recent }, "idle.running", false},
		{"running, idle since unknown", func(c *sweepCase) { c.e.Status, c.live.StatusSince = ledger.Running, nil }, "idle.running", false},
		{"running, its agent gone", func(c *sweepCase) { c.e.Status, c.live = ledger.Running, nil }, "idle.running", false},
		{"running, idle-after off", func(c *sweepCase) { c.e.Status, c.idle = ledger.Running, 0 }, "idle.running", false},
		{"kept by the user", func(c *sweepCase) { c.e.Kept = &ledger.Kept{At: now} }, "held", false},
		{"no agent on record", func(c *sweepCase) { c.e.AgentID = "" }, "agent.none", false},
		{"a coordinator", func(c *sweepCase) { c.g.coordinator = true }, "coordinator", false},
		{"the caller itself", func(c *sweepCase) { c.g.caller = true }, "sweep.caller", false},
		{"no worktree of its own", func(c *sweepCase) { c.e.Worktree = "" }, "tree.none", false},
		// sweepHold: the hold set, then the turn
		{"a standing role", func(c *sweepCase) { c.e.Standing = "on call" }, "held", false},
		{"a background task", func(c *sweepCase) { c.h.Background = []transcript.BackgroundTask{{Tool: "Bash"}} }, "held", false},
		{"a cron", func(c *sweepCase) { c.h.Cron = true }, "held", false},
		{"a to-do", func(c *sweepCase) { c.h.Todo = &todo.Todo{ID: "t1"} }, "held", false},
		{"a queued prompt", func(c *sweepCase) { c.h.Queued = 1 }, "held", false},
		{"its session unread", func(c *sweepCase) { c.unread = true }, "unknown.hold", true},
		{"its host left the fleet, but a to-do waits on it", func(c *sweepCase) { c.g.knownHost, c.live, c.h.Todo = false, nil, &todo.Todo{ID: "t1"} }, "held", true},
		{"its landing report not filed", func(c *sweepCase) {
			c.e.Status, c.e.AwaitLandReport, c.live.StatusSince = ledger.Landed, true, &recent
		}, "idle.landing", false},
		{"its last turn unreported", func(c *sweepCase) { c.e.FinishedAt, c.live.StatusSince = &recent, &recent }, "idle.turn", false},
		// sweepClassify, and the host gate before it
		{"working", func(c *sweepCase) { c.live.Status = herdr.StatusWorking }, "busy", false},
		{"blocked", func(c *sweepCase) { c.live.Status = herdr.StatusBlocked }, "busy", false},
		{"host unreachable", func(c *sweepCase) { c.c, c.cerr = nil, "host unreachable: down; not checked" }, "unknown.tree", false},
		{"checks failed", func(c *sweepCase) { c.cerr = "timeout" }, "unknown.tree", false},
		{"no checks", func(c *sweepCase) { c.c = nil }, "unknown.tree", false},
		{"worktree gone, repository not asked", func(c *sweepCase) { c.c.Exists = false }, "tree.gone.unproven", false},
		{"worktree gone, commits unmerged", func(c *sweepCase) { c.c.Exists, c.c.Gone, c.c.Unmerged = false, true, 1 }, "tree.gone.unproven", false},
		{"worktree gone, merge unknown", func(c *sweepCase) { c.c.Exists, c.c.Gone, c.c.Unmerged = false, true, -1 }, "tree.gone.unproven", false},
		{"primary checkout", func(c *sweepCase) { c.c.Primary = true }, "tree.primary", false},
		{"a rebase in progress", func(c *sweepCase) { c.c.InProgress = "rebase" }, "tree.state", false},
		{"a git error", func(c *sweepCase) { c.c.Error = "boom" }, "unknown.tree", false},
		{"merge unknown", func(c *sweepCase) { c.c.Unmerged = -1 }, "unknown.merged", false},
		{"merge unknown and dirty", func(c *sweepCase) { c.c.Unmerged, c.c.Dirty = -1, true }, "work.dirty", false},
		{"dirty", func(c *sweepCase) { c.c.Dirty = true }, "work.dirty", false},
		{"unmerged", func(c *sweepCase) { c.c.Unmerged = 1 }, "work.unmerged", false},
		{"unpushed", func(c *sweepCase) { c.c.Detail.Unpushed = 1 }, "work.unpushed", false},
		{"no commits of its own", func(c *sweepCase) { *c.c.OwnCommits = 0 }, "work.empty", false},
		{"unpushed unknown", func(c *sweepCase) { c.c.Detail.Unpushed = -1 }, "unknown.unpushed", true},
		{"no detail", func(c *sweepCase) { c.c.Detail = nil }, "unknown.unpushed", true},
	} {
		sc := markableSweep(now)
		if class, d := sc.decide(now); class != SweepReady || d.Do != lifecycle.Mark || d.By != lifecycle.Hub {
			t.Fatalf("the favourable facts do not mark: old %s, Decide %+v", class, d)
		}
		c.set(sc)
		class, d := sc.decide(now)
		if d.Do != lifecycle.Keep || d.Code != c.code || d.Why == "" {
			t.Errorf("%s: Decide %+v, want keep [%s]", c.name, d, c.code)
		}
		old := sweepDecision(class, "")
		if (old.Do == lifecycle.Mark) != c.oldMarks {
			t.Errorf("%s: old rules say %s, want a mark: %v", c.name, class, c.oldMarks)
		}
		if c.oldMarks && explained(lifecycle.StageSweep, old, d) == "" {
			t.Errorf("%s: the difference is not on the written list", c.name)
		}
	}
}

// The answers that mark, and the group each lands in under either decider.
func TestSweepMarksByGroup(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name, class, code string
		by                lifecycle.Who
		set               func(c *sweepCase)
	}{
		{"merged", SweepReady, "mark.merged", lifecycle.Hub, func(*sweepCase) {}},
		{"squashed", SweepReady, "mark.squashed", lifecycle.Hub, func(c *sweepCase) { c.c.Unmerged, c.c.Equivalent = 2, "identical" }},
		{"worktree gone, all in the base", SweepReady, "tree.gone", lifecycle.Hub, func(c *sweepCase) { c.c.Exists, c.c.Gone = false, true }},
		{"worktree and repository gone", SweepGone, "tree.gone.repo", lifecycle.Hub, func(c *sweepCase) { c.c.Exists, c.c.RepoMissing = false, "it is gone" }},
		{"host left the fleet", SweepGone, "host.gone", lifecycle.Hub, func(c *sweepCase) { c.g.knownHost, c.live = false, nil }},
		{"report-only work", SweepDelivered, "mark.delivered", lifecycle.User, func(c *sweepCase) { c.e.Purpose, c.c.Unmerged = "research", 2 }},
	} {
		sc := markableSweep(now)
		c.set(sc)
		class, d := sc.decide(now)
		if class != c.class || d.Do != lifecycle.Mark || d.By != c.by || d.Code != c.code {
			t.Errorf("%s: old %s, Decide %+v; want %s [%s]", c.name, class, d, c.class, c.code)
		}
		// Decide alone (the old rules saying otherwise) finds the same group.
		if got, why := sweepOutcome(sc.e, d, SweepNeedsLook, "other"); got != c.class || why == "other" {
			t.Errorf("%s: Decide's group is %s (%q), want %s", c.name, got, why, c.class)
		}
	}
}

// A claude worker whose session cannot be read is not marked by a sweep, and
// the sweep says so; the old rules mark it.
func TestSweepKeepsAnUnreadableSession(t *testing.T) {
	for _, d := range bothDeciders {
		t.Run(deciderName(d), func(t *testing.T) {
			f := newSweepFixOf(t, "claude")
			withDecider(t, f.s, d)
			f.s.latest = func(context.Context, string, string) *transcript.Latest { return nil }
			id := f.ids["merged"]
			class, why := classOf(sweepOf(t, f.s, `{}`), id)
			if d == DeciderOld {
				if class != SweepReady {
					t.Fatalf("old: %s %q", class, why)
				}
				return
			}
			if class != SweepNeedsLook || !strings.Contains(why, "could not be read") || statusOf(f.s, id) != ledger.Finished {
				t.Fatalf("%s %q, status %s", class, why, statusOf(f.s, id))
			}
		})
	}
}

// A worker whose host left the fleet is marked (the mark clears its record),
// unless something waits on it.
func TestSweepGoneHostAsksTheHold(t *testing.T) {
	for _, d := range bothDeciders {
		t.Run(deciderName(d), func(t *testing.T) {
			f := newSweepFix(t)
			withDecider(t, f.s, d)
			for _, n := range []string{"free", "held"} {
				if _, err := f.s.ledger.Add(ledger.Entry{Host: "arch1", RepoName: "r", Branch: n, AgentID: "arch1/" + n, AgentName: n, Worktree: "/w/" + n, Status: ledger.Finished}); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := f.s.todos.Add(todo.Todo{Question: "which way?", Kind: "decision", State: todo.TodoOpen, CreatedBy: "coord", Waiting: &todo.TodoAgent{ID: "arch1/held"}}); err != nil {
				t.Fatal(err)
			}
			r := sweepOf(t, f.s, `{}`)
			if class, why := classOf(r, "arch1/free"); class != SweepGone || statusOf(f.s, "arch1/free") != ledger.ReadyToRemove {
				t.Errorf("free: %s %q", class, why)
			}
			class, why := classOf(r, "arch1/held")
			st := statusOf(f.s, "arch1/held")
			if d == DeciderOld && st != ledger.ReadyToRemove || d == "" && (st != ledger.Finished || class != SweepSkip || !strings.HasPrefix(why, "held: ")) {
				t.Errorf("held: %s %q, status %s", class, why, st)
			}
		})
	}
}

// Were the old rules to hold a worker Decide does not, the worktree is still
// read before Decide acts: never a mark on an unchecked tree.
func TestProvenTreeIsOnlyAQuestion(t *testing.T) {
	now := time.Now()
	sc := markableSweep(now)
	f := sweepFacts(sc.e, sc.live, sc.g, sc.h, false, sc.idle)
	if d := lifecycle.Decide(f, now); d.Do != lifecycle.Keep || d.Code != "unknown.tree" {
		t.Errorf("the facts before any check: %+v", d)
	}
	f.Tree = provenTree()
	if d := lifecycle.Decide(f, now); d.Do != lifecycle.Mark {
		t.Errorf("the favourable worktree does not mark: %+v", d)
	}
}

// The setting is read at each sweep: flipped while the hub runs, the next
// sweep follows the other decider.
func TestSweepDeciderFlips(t *testing.T) {
	f := newSweepFix(t)
	if _, err := f.s.ledger.Add(ledger.Entry{Host: "arch1", RepoName: "r", Branch: "b", AgentID: "arch1/x", AgentName: "x", Worktree: "/w/x", Status: ledger.Finished}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.pq.add(QueuedPrompt{Agent: "arch1/x", Text: "later"}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"", DeciderOld, ""} {
		withDecider(t, f.s, d)
		want := SweepSkip
		if d == DeciderOld {
			want = SweepGone
		}
		if class, why := classOf(sweepOf(t, f.s, `{"dry_run":true}`), "arch1/x"); class != want {
			t.Errorf("%s: %s %q, want %s", deciderName(d), class, why, want)
		}
	}
}

// A host says when it could not read an idle claude agent's session, and the
// hub takes its word.
func TestHoldUnreadFromAPeer(t *testing.T) {
	latest := &transcript.Latest{BackgroundKnown: true}
	readable := false
	s := &Server{fleet: fleet.New(nil, "desk", nil, fleet.Options{})}
	s.latest = func(context.Context, string, string) *transcript.Latest {
		if readable {
			return latest
		}
		return nil
	}
	a := bgAgent("desk", "w1:p1", herdr.StatusIdle, time.Now().Add(-time.Minute))
	a.Agent = "claude"
	stamp := func(a herdr.AgentInfo) bool { return s.withBackground([]herdr.AgentInfo{a})[0].HoldUnread }
	if !stamp(a) {
		t.Error("not read yet, but said to be read")
	}
	s.waitBackground()
	if !stamp(a) {
		t.Error("unreadable, but said to be read")
	}
	readable = true
	since := time.Now()
	a.StatusSince = &since // a new stretch of idleness reads again
	stamp(a)
	s.waitBackground()
	if stamp(a) {
		t.Error("read, but said not to be")
	}
	pi := a
	pi.Agent, pi.PaneID, pi.ID = "pi", "w2:p1", "desk/w2:p1"
	if stamp(pi) {
		t.Error("a kind that cannot say is not unread")
	}
	peer := bgAgent("kube", "w1:p1", herdr.StatusIdle, since)
	peer.Agent = "claude"
	for _, v := range []bool{true, false} {
		peer.HoldUnread = v
		if got := s.holdUnread(context.Background(), ledger.Entry{Host: "kube"}, &peer); got != v {
			t.Errorf("the hub reads %v for a peer that says %v", got, v)
		}
	}
}
