package server

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Landed work whose own commits cannot be counted is marked on the record of
// its landing, once that is proven on origin's default branch.

// recordedShape is a landed worker as the sweep finds it: count 0, the check
// ok against origin/main with no landed list, an approval with a tip.
func recordedShape() (ledger.Entry, worktreeChecks) {
	zero := 0
	e := ledger.Entry{Status: ledger.Landed, Base: "main", Branch: "w", AgentID: "desk/w2:p1", Worktree: "/wt"}
	e.Approval = &ledger.Approval{Base: "main", Tip: "0123456789abcdef0123456789abcdef01234567"}
	e.LandCheck = &ledger.LandCheck{OK: true, Base: "origin/main"}
	return e, worktreeChecks{Exists: true, Branch: "w", BaseUsed: "origin/main", OwnCommits: &zero, Detail: &worktreeDetail{}}
}

// decideRecord is both deciders on what the sweep has after the host answered:
// proven is what the host said of the recorded commits.
func decideRecord(t *testing.T, e ledger.Entry, c worktreeChecks, proven string) (string, string) {
	t.Helper()
	if len(recordedLanding(e)) > 0 {
		c.InDefault = proven
	}
	if !recordProven(e, &c) {
		c.InDefault = ""
	}
	class, reason := sweepClassify(e, nil, &c, "")
	d := lifecycle.Decide(lifecycle.Facts{Stage: lifecycle.StageSweep, Entry: e, KnownHost: true, Tree: treeFacts(&c, "")}, time.Now())
	if !sameDecision(sweepDecision(class, reason), d) {
		t.Errorf("the deciders differ: old %s %q, new %+v", class, reason, d)
	}
	return class, reason
}

func TestSweepRecordedLandingDecision(t *testing.T) {
	// The hub as seen: five landed like this, fourteen finished with no
	// approval and no land check.
	marked := 0
	for i := range 19 {
		e, c := recordedShape()
		if i >= 5 {
			e.Status, e.Approval, e.LandCheck = ledger.Finished, nil, nil
		}
		class, reason := decideRecord(t, e, c, "origin/main")
		switch {
		case i < 5 && (class != SweepReady || reason != "Sweep: landed; worktree clean; the approved work is in origin/main; nothing unpushed"):
			t.Errorf("landed %d: %s %q", i, class, reason)
		case i >= 5 && (class != SweepSkip || reason != NoOwnCommitsReason):
			t.Errorf("finished %d: %s %q", i, class, reason)
		}
		if class == SweepReady {
			marked++
		}
	}
	if marked != 5 {
		t.Errorf("marked %d, want 5", marked)
	}

	for _, tc := range []struct {
		name string
		mod  func(e *ledger.Entry, c *worktreeChecks, proven *string)
	}{
		{"not on the default branch", func(_ *ledger.Entry, _ *worktreeChecks, p *string) { *p = "" }},
		{"finished with an approval", func(e *ledger.Entry, _ *worktreeChecks, _ *string) { e.Status = ledger.Finished }},
		{"no land check", func(e *ledger.Entry, _ *worktreeChecks, _ *string) { e.LandCheck = nil }},
		{"check not ok", func(e *ledger.Entry, _ *worktreeChecks, _ *string) { e.LandCheck.OK = false }},
		{"no tip, nothing landed", func(e *ledger.Entry, _ *worktreeChecks, _ *string) { e.Approval.Tip = "" }},
		{"a revert seen", func(e *ledger.Entry, _ *worktreeChecks, _ *string) {
			e.LandCheck.CI = &ledger.CI{RevertSHA: "abcdef0"}
		}},
		{"approved onto another base", func(e *ledger.Entry, _ *worktreeChecks, _ *string) { e.Approval.Base = "release" }},
		{"checked on another base", func(e *ledger.Entry, _ *worktreeChecks, _ *string) { e.LandCheck.Base = "origin/release" }},
		{"handed off from another base", func(e *ledger.Entry, _ *worktreeChecks, _ *string) { e.Base = "release" }},
		{"unpushed unknown", func(_ *ledger.Entry, c *worktreeChecks, _ *string) { c.Detail.Unpushed = -1 }},
		{"dirty", func(_ *ledger.Entry, c *worktreeChecks, _ *string) { c.Dirty, c.DirtyFiles = true, 1 }},
		{"unmerged", func(_ *ledger.Entry, c *worktreeChecks, _ *string) { c.Unmerged = 1 }},
		{"unpushed", func(_ *ledger.Entry, c *worktreeChecks, _ *string) { c.Detail.Unpushed = 1 }},
	} {
		e, c := recordedShape()
		proven := "origin/main"
		tc.mod(&e, &c, &proven)
		if class, reason := decideRecord(t, e, c, proven); class == SweepReady {
			t.Errorf("%s: marked: %q", tc.name, reason)
		}
	}
}

// The same with real repositories: the worker's worktree holds no commit of
// its own, and the work its landing names was made elsewhere.
func TestSweepRecordedLandingGit(t *testing.T) {
	type rec struct {
		s    *Server
		r    landedRepo
		e    *ledger.Entry
		side string // another checkout, where the landed work was committed
		sha  string // that commit
	}
	push := func(t *testing.T, x rec) { git(t, x.side, "push", "-q", "origin", x.sha+":main") }
	take := func(t *testing.T, x rec) { git(t, x.r.wt, "merge", "-q", "--ff-only", x.sha) }
	approved := func(x rec) { x.e.Approval = &ledger.Approval{Base: "main", Tip: x.sha} }
	onlyLanded := func(shas ...string) func(x rec) {
		return func(x rec) { x.e.Approval, x.e.LandCheck.Landed = nil, shas }
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, x rec)
		class string
	}{
		{"on origin's main", func(t *testing.T, x rec) { push(t, x); take(t, x); approved(x) }, SweepReady},
		{"on origin's main, the worktree left behind", func(t *testing.T, x rec) { push(t, x); approved(x) }, SweepReady},
		{"squashed onto origin's main", func(t *testing.T, x rec) {
			approved(x)
			x.r.edit(t, x.r.repo, 30, "someone else's")
			git(t, x.r.repo, "merge", "-q", "--squash", x.sha)
			git(t, x.r.repo, "commit", "-q", "-m", "squashed")
			git(t, x.r.repo, "push", "-q", "origin", "main")
		}, SweepReady},
		{"landed commits, no approval", func(t *testing.T, x rec) { push(t, x); onlyLanded(x.sha)(x) }, SweepReady},
		{"only on a local main", func(t *testing.T, x rec) {
			git(t, x.r.repo, "merge", "-q", "--ff-only", x.sha)
			take(t, x)
			approved(x)
		}, SweepSkip},
		{"only on origin's feature branch", func(t *testing.T, x rec) {
			git(t, x.side, "push", "-q", "origin", x.sha+":refs/heads/w")
			approved(x)
		}, SweepSkip},
		{"nowhere but here", func(t *testing.T, x rec) { approved(x) }, SweepSkip},
		{"no tip, nothing landed", func(t *testing.T, x rec) {
			push(t, x)
			x.e.Approval = &ledger.Approval{Base: "main"}
		}, SweepSkip},
		{"finished with an approval", func(t *testing.T, x rec) { push(t, x); approved(x); x.e.Status = ledger.Finished }, SweepSkip},
		{"check not ok", func(t *testing.T, x rec) { push(t, x); approved(x); x.e.LandCheck.OK = false }, SweepSkip},
		{"some landed commits missing", func(t *testing.T, x rec) {
			push(t, x)
			onlyLanded(x.sha, x.r.edit(t, x.side, 7, "not pushed"))(x)
		}, SweepSkip},
		{"an unknown commit", func(t *testing.T, x rec) {
			push(t, x)
			onlyLanded(x.sha, strings.Repeat("ab", 20))(x)
		}, SweepSkip},
		{"the fetch fails", func(t *testing.T, x rec) {
			push(t, x)
			approved(x)
			git(t, x.r.repo, "remote", "set-url", "origin", filepath.Join(x.side, "no-such-repo"))
		}, SweepSkip},
		{"uncommitted changes", func(t *testing.T, x rec) {
			push(t, x)
			approved(x)
			writeN(t, filepath.Join(x.r.wt, "wip.txt"), 3)
		}, SweepNeedsLook},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defaultIsNew(t)
			s, r, e := workerFix(t)
			s.shadowN = openShadowCounts("")
			git(t, r.wt, "reset", "-q", "--hard", "main") // nothing of its own left
			side := filepath.Join(filepath.Dir(r.repo), "side")
			git(t, r.repo, "worktree", "add", "-q", "--detach", side, "main")
			x := rec{s: s, r: r, side: side, sha: r.edit(t, side, 5, "the approved work")}
			if _, _, err := s.ledger.Fixture(e.ID, func(en *ledger.Entry) {
				x.e = en
				en.Status = ledger.Landed
				en.LandCheck = &ledger.LandCheck{At: time.Now().UTC(), OK: true, Base: "origin/main"}
				tc.setup(t, x)
			}); err != nil {
				t.Fatal(err)
			}
			for _, decider := range bothDeciders {
				withDecider(t, s, decider)
				res := s.sweep(context.Background(), sweepBody{DryRun: true}, "", todo.AutoCreator)
				class, reason := classOf(res, e.AgentID)
				if class != tc.class {
					t.Errorf("%s: %s %q, want %s", deciderName(decider), class, reason, tc.class)
				}
				if class == SweepReady && !strings.Contains(reason, "in origin/main") || strings.Contains(reason, "of its own,") {
					t.Errorf("%s: reason %q", deciderName(decider), reason)
				}
			}
			rows, _ := s.shadowN.view()
			for _, row := range rows {
				if row.Unexplained != 0 {
					t.Errorf("unexplained: %+v", row)
				}
			}
		})
	}
}

// The archive's daily proof does not take the record: it is as before.
func TestArchiveRecheckIgnoresARecordedLanding(t *testing.T) {
	r := newArchiveRig(t, "feat/rec")
	origin := filepath.Join(t.TempDir(), "origin.git")
	git(t, r.repo, "init", "-q", "--bare", "-b", "main", origin)
	git(t, r.repo, "remote", "add", "origin", origin)
	git(t, r.wt, "reset", "-q", "--hard", "main") // its one commit undone
	git(t, r.repo, "push", "-q", "origin", "main")
	tip := git(t, r.wt, "rev-parse", "HEAD")
	fin := time.Now().Add(-8 * day)
	e := r.add(t, ledger.Entry{Branch: "feat/rec", AgentID: "desk/w9:p1", AgentName: "rec", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &fin, FinalReport: "r"}})
	if _, err := r.s.archiveOne(context.Background(), e, nil, todo.AutoCreator, "idle", true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.s.ledger.Fixture(e.ID, func(x *ledger.Entry) {
		x.Approval = &ledger.Approval{Base: "main", Tip: tip}
		x.LandCheck = &ledger.LandCheck{OK: true, Base: "origin/main"}
		x.Archive.CheckedAt = nil
	}); err != nil {
		t.Fatal(err)
	}
	r.s.archiveRecheckAll(context.Background(), time.Now())
	r.s.asking.Wait()
	if g, _ := r.s.ledger.Get(e.ID); g.Status != ledger.Archived || g.Mark != nil {
		t.Fatalf("left the archive: %s %+v", g.Status, g.Mark)
	}
}

// A mark made on the record goes the usual way: the session is asked, the
// removal's own proof passes and the automatic removal takes it.
func TestSweepRecordedLandingReachesAutoRemove(t *testing.T) {
	s, r, e := workerFix(t)
	git(t, r.wt, "reset", "-q", "--hard", "main")
	side := filepath.Join(filepath.Dir(r.repo), "side")
	git(t, r.repo, "worktree", "add", "-q", "--detach", side, "main")
	sha := r.edit(t, side, 5, "the approved work")
	git(t, side, "push", "-q", "origin", sha+":main")
	git(t, r.wt, "merge", "-q", "--ff-only", sha)
	s.latest = func(context.Context, string, string) *transcript.Latest {
		return &transcript.Latest{Text: "NOTHING LEFT", Time: time.Now().UTC().Format(time.RFC3339Nano), BackgroundKnown: true}
	}
	if _, _, err := s.ledger.Fixture(e.ID, func(x *ledger.Entry) {
		x.Status = ledger.Landed
		x.Approval = &ledger.Approval{Base: "main", Tip: sha}
		x.LandCheck = &ledger.LandCheck{At: time.Now().UTC(), OK: true, Base: "origin/main"}
	}); err != nil {
		t.Fatal(err)
	}
	// A peer is asked over the checks route.
	q := checkOpts{Landed: []string{sha}}.query()
	q.Set("path", r.wt)
	q.Set("base", "main")
	if w := do(s, "GET", "/api/checks?"+q.Encode(), userHdr, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"in_default":"origin/main"`) {
		t.Fatalf("checks = %d %s", w.Code, w.Body)
	}
	s.sweep(context.Background(), sweepBody{}, "", todo.AutoCreator)
	waitFor(t, func() bool {
		g, _ := s.ledger.Get(e.ID)
		return g.Mark != nil && g.Mark.Ask != nil && g.Mark.Ask.State == ledger.AskSafe
	})
	s.asking.Wait()
	s.autoRemoveStep(context.Background(), time.Now())
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Removed {
		t.Fatalf("not removed: %s %+v", g.Status, g.Mark)
	}
}
