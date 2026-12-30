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
)

// ownFixture: a worktree on branch b, started from main.
func ownFixture(t *testing.T) (repo, wt string) {
	t.Helper()
	_, repo, wtRoot := workerTree(t)
	wt = filepath.Join(wtRoot, "proj", "b")
	git(t, repo, "worktree", "add", "-q", "-b", "b", wt, "main")
	return repo, wt
}

func commitIn(t *testing.T, dir, file, msg string) {
	t.Helper()
	os.WriteFile(filepath.Join(dir, file), []byte(msg+"\n"), 0o644)
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", msg)
}

func ownOf(c worktreeChecks) int {
	if c.OwnCommits == nil {
		return -1
	}
	return *c.OwnCommits
}

func TestOwnCommits(t *testing.T) {
	ctx := context.Background()
	t.Run("an empty branch has none", func(t *testing.T) {
		_, wt := ownFixture(t)
		c := checkWorktree(ctx, wt, "b", "main")
		if c.Unmerged != 0 || ownOf(c) != 0 {
			t.Fatalf("unmerged=%d own=%d", c.Unmerged, ownOf(c))
		}
	})
	t.Run("an empty branch that took main's new commits has none", func(t *testing.T) {
		repo, wt := ownFixture(t)
		commitIn(t, repo, "m.txt", "someone else")
		git(t, wt, "rebase", "-q", "main")
		git(t, wt, "merge", "-q", "--ff-only", "main")
		c := checkWorktree(ctx, wt, "b", "main")
		if c.Unmerged != 0 || ownOf(c) != 0 {
			t.Fatalf("unmerged=%d own=%d", c.Unmerged, ownOf(c))
		}
	})
	t.Run("a fast-forward merge", func(t *testing.T) {
		repo, wt := ownFixture(t)
		commitIn(t, wt, "x.txt", "one")
		commitIn(t, wt, "y.txt", "two")
		git(t, repo, "merge", "-q", "--ff-only", "b")
		c := checkWorktree(ctx, wt, "b", "main")
		if c.Unmerged != 0 || ownOf(c) != 2 {
			t.Fatalf("unmerged=%d own=%d", c.Unmerged, ownOf(c))
		}
	})
	t.Run("rebased and landed, branch deleted", func(t *testing.T) {
		repo, wt := ownFixture(t)
		commitIn(t, wt, "x.txt", "one")
		commitIn(t, repo, "m.txt", "someone else")
		git(t, wt, "rebase", "-q", "main")
		git(t, repo, "merge", "-q", "--ff-only", "b")
		git(t, wt, "checkout", "-q", "--detach")
		git(t, repo, "branch", "-q", "-D", "b")
		c := checkWorktree(ctx, wt, "b", "main")
		if c.Unmerged != 0 || ownOf(c) != 1 {
			t.Fatalf("unmerged=%d own=%d", c.Unmerged, ownOf(c))
		}
	})
	t.Run("rebased on the branch only (no HEAD log)", func(t *testing.T) {
		repo, wt := ownFixture(t)
		commitIn(t, wt, "x.txt", "one")
		commitIn(t, repo, "m.txt", "someone else")
		git(t, wt, "rebase", "-q", "main")
		git(t, repo, "merge", "-q", "--ff-only", "b")
		n := ownCommits(ctx, wt, git(t, wt, "rev-parse", "b"), []string{"refs/heads/b"}, nil)
		if n == nil || *n != 1 {
			t.Fatalf("own = %v", n)
		}
	})
	t.Run("cherry-picked onto main under another SHA", func(t *testing.T) {
		repo, wt := ownFixture(t)
		commitIn(t, wt, "x.txt", "one")
		commitIn(t, repo, "m.txt", "someone else")
		git(t, repo, "cherry-pick", "b")
		c := checkWorktree(ctx, wt, "b", "main")
		if c.Unmerged != 0 || len(c.Landed) != 1 || ownOf(c) != 1 {
			t.Fatalf("unmerged=%d landed=%d own=%d", c.Unmerged, len(c.Landed), ownOf(c))
		}
	})
	t.Run("an amended-away commit does not count", func(t *testing.T) {
		repo, wt := ownFixture(t)
		commitIn(t, wt, "x.txt", "one")
		git(t, wt, "reset", "-q", "--hard", "main")
		_ = repo
		c := checkWorktree(ctx, wt, "b", "main")
		if ownOf(c) != 0 {
			t.Fatalf("own=%d", ownOf(c))
		}
	})
	t.Run("no reflog: not counted", func(t *testing.T) {
		_, wt := ownFixture(t)
		if n := ownCommits(ctx, wt, git(t, wt, "rev-parse", "HEAD"), []string{"refs/heads/nope"}, nil); n != nil {
			t.Fatalf("own = %d, want unknown", *n)
		}
	})
}

func TestOwnMade(t *testing.T) {
	for msg, want := range map[string]bool{
		"commit: one":                        true,
		"commit (amend): one":                true,
		"commit (initial): one":              true,
		"cherry-pick: one":                   true,
		"revert: Revert \"one\"":             true,
		"rebase (pick): one":                 true,
		"rebase -i (pick): one":              true,
		"rebase (continue): one":             true,
		"rebase (start): checkout main":      false,
		"rebase (finish): returning to x":    false,
		"branch: Created from origin/main":   false,
		"reset: moving to HEAD":              false,
		"pull: Fast-forward":                 false,
		"merge origin/main: Fast-forward":    false,
		"checkout: moving from main to feat": false,
	} {
		if got := ownMade(msg); got != want {
			t.Errorf("ownMade(%q) = %v", msg, got)
		}
	}
}

func TestSweepEmptyBranchFollowsTheIdleClock(t *testing.T) {
	idle := &herdr.AgentInfo{Status: herdr.StatusIdle}
	n := func(i int) *int { return &i }
	fin := ledger.Entry{Status: ledger.Finished, Branch: "feat/x", RoundState: ledger.RoundState{FinalReport: "nothing to do"}}
	c := &worktreeChecks{Exists: true, Branch: "feat/x", BaseUsed: "origin/main", Detail: &worktreeDetail{}, OwnCommits: n(0)}
	if class, why := sweepClassify(fin, idle, c, ""); class != SweepSkip || why != NoOwnCommitsReason {
		t.Fatalf("empty branch: %s %q", class, why)
	}
	c.OwnCommits = n(2)
	if class, why := sweepClassify(fin, idle, c, ""); class != SweepReady || !strings.Contains(why, "2 of its own") {
		t.Fatalf("two own commits: %s %q", class, why)
	}
	// A host that could not count keeps the older rule.
	c.OwnCommits = nil
	if class, _ := sweepClassify(fin, idle, c, ""); class != SweepReady {
		t.Fatalf("uncounted: %s", class)
	}
	// A squash merge has commits of its own by definition.
	c.OwnCommits, c.Unmerged, c.Equivalent = n(0), 2, "its changes are identical in origin/main"
	if class, _ := sweepClassify(fin, idle, c, ""); class != SweepReady {
		t.Fatalf("squash: %s", class)
	}
}

func TestAutoCleanNeedsOwnCommits(t *testing.T) {
	n := func(i int) *int { return &i }
	c := &worktreeChecks{Exists: true, OwnCommits: n(1)}
	e := ledger.Entry{LandingState: ledger.LandingState{LandCheck: &ledger.LandCheck{OK: true}}}
	if !autoCleanOwn(e, c) {
		t.Fatal("landed with a commit of its own: not OK")
	}
	c.OwnCommits = n(0)
	if autoCleanOwn(e, c) {
		t.Fatal("an empty branch was cleaned up")
	}
	// The hub's landing check found the work under other SHAs (a cherry-pick
	// from another checkout the worktree's reflogs cannot see).
	e.LandCheck.Landed = []string{"0123456789abcdef0123456789abcdef01234567"}
	if !autoCleanOwn(e, c) {
		t.Fatal("work the landing check found was not counted")
	}
}

// The archive re-proof: an archived worker whose empty branch is "in"
// main does not leave the archive as landed work; one whose commit landed
// does (TestArchiveRecheck).
func TestArchiveRecheckLeavesAnEmptyBranchArchived(t *testing.T) {
	r := newArchiveRig(t, "feat/empty")
	git(t, r.wt, "reset", "-q", "--hard", "main") // its one commit undone: nothing of its own
	git(t, r.repo, "update-ref", "refs/remotes/origin/main", "main")
	fin := time.Now().Add(-8 * day)
	e := r.add(t, ledger.Entry{Branch: "feat/empty", AgentID: "desk/w9:p1", AgentName: "empty", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &fin, FinalReport: "r"}})
	if _, err := r.s.archiveOne(context.Background(), e, nil, todo.AutoCreator, "idle", true); err != nil {
		t.Fatal(err)
	}
	r.s.ledger.UpdateArchive(e.ID, func(a *ledger.Archival) { a.CheckedAt = nil })
	r.s.archiveRecheckAll(context.Background(), time.Now())
	r.s.asking.Wait()
	g, _ := r.s.ledger.Get(e.ID)
	if g.Status != ledger.Archived || g.Mark != nil {
		t.Fatalf("an empty branch left the archive: %s %+v", g.Status, g.Mark)
	}
}
