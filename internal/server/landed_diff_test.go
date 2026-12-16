package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/jhjaggars/comebye/internal/landed"
)

// landedCase is one way a worker's branch can stand against main. setup
// leaves the worktree's branch w at the tip to judge, with origin/w pushed
// where the branch check has something to look at.
type landedCase struct {
	name  string
	setup func(t *testing.T, r landedRepo)
	pr    bool // gh finds a merged PR whose head is w's tip
	// What the new code must answer: marking (checkWorktree), removal
	// (checkOrigin), the branch check's state, and the landing.
	mark, remove bool
	branch       string
	land         bool
}

func landedCases() []landedCase {
	push := func(t *testing.T, r landedRepo) { git(t, r.wt, "push", "-q", "origin", "w") }
	return []landedCase{
		{name: "unlanded", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			push(t, r)
		}, branch: staleNotInMain},
		{name: "empty branch", setup: func(t *testing.T, r landedRepo) { push(t, r) },
			mark: true, remove: true, branch: staleInMain, land: true},
		{name: "fast-forwarded", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			push(t, r)
			git(t, r.repo, "merge", "-q", "--ff-only", "w")
			git(t, r.repo, "push", "-q", "origin", "main")
		}, mark: true, remove: true, branch: staleInMain, land: true},
		{name: "merged", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			push(t, r)
			r.edit(t, r.repo, 38, "someone else's work")
			git(t, r.repo, "merge", "-q", "--no-ff", "-m", "merge w", "w")
			git(t, r.repo, "push", "-q", "origin", "main")
		}, mark: true, remove: true, branch: staleInMain, land: true},
		{name: "squashed", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "one")
			r.edit(t, r.wt, 4, "two")
			r.edit(t, r.wt, 3, "one, again")
			push(t, r)
			git(t, r.repo, "merge", "-q", "--squash", "w")
			git(t, r.repo, "commit", "-q", "-m", "squash of w")
			git(t, r.repo, "push", "-q", "origin", "main")
		}, mark: true, branch: staleInMain},
		{name: "squashed, then main moved", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "one")
			r.edit(t, r.wt, 4, "two")
			r.edit(t, r.wt, 3, "one, again")
			push(t, r)
			git(t, r.repo, "merge", "-q", "--squash", "w")
			git(t, r.repo, "commit", "-q", "-m", "squash of w")
			os.WriteFile(filepath.Join(r.repo, "g.txt"), []byte("other\n"), 0o644)
			git(t, r.repo, "add", "g.txt")
			git(t, r.repo, "commit", "-q", "-m", "other file")
			git(t, r.repo, "push", "-q", "origin", "main")
		}, mark: true, branch: staleInMain},
		{name: "merged PR, content changed after", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "one")
			r.edit(t, r.wt, 4, "two")
			push(t, r)
			git(t, r.repo, "merge", "-q", "--squash", "w")
			git(t, r.repo, "commit", "-q", "-m", "squash of w")
			r.edit(t, r.repo, 3, "someone changed it later")
			git(t, r.repo, "push", "-q", "origin", "main")
		}, pr: true, mark: true, remove: true, branch: staleInMain},
		{name: "cherry-picked", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			push(t, r)
			r.landCherryPick(t)
		}, mark: true, remove: true, branch: staleInMain, land: true},
		{name: "rebased with a conflict", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			push(t, r)
			old := git(t, r.wt, "rev-parse", "HEAD")
			landRebased(t, r)
			// The worktree keeps the pre-rebase commit, as origin/w does.
			git(t, r.wt, "reset", "-q", "--hard", old)
		}, mark: true, remove: true, branch: staleInMain},
		{name: "rebased, with a clean merge of main", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			r.edit(t, r.repo, 30, "unrelated on main")
			git(t, r.wt, "merge", "-q", "--no-edit", "main")
			push(t, r)
			old := git(t, r.wt, "rev-parse", "HEAD")
			git(t, r.wt, "reset", "-q", "--hard", "HEAD^1")
			landRebased(t, r)
			git(t, r.wt, "reset", "-q", "--hard", old)
		}, mark: true, remove: true, branch: staleNotInMain},
		{name: "reverted", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			push(t, r)
			git(t, r.repo, "merge", "-q", "--ff-only", "w")
			git(t, r.repo, "revert", "--no-edit", "HEAD")
			git(t, r.repo, "push", "-q", "origin", "main")
		}, mark: true, remove: true, branch: staleInMain, land: true},
		{name: "partly landed", setup: func(t *testing.T, r landedRepo) {
			first := r.edit(t, r.wt, 3, "first")
			r.edit(t, r.wt, 20, "second")
			push(t, r)
			git(t, r.repo, "cherry-pick", first)
			git(t, r.repo, "push", "-q", "origin", "main")
		}, branch: staleNotInMain},
		{name: "merge commit on the branch, landed", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			r.edit(t, r.repo, 30, "unrelated on main")
			git(t, r.repo, "push", "-q", "origin", "main")
			git(t, r.wt, "merge", "-q", "--no-edit", "main")
			push(t, r)
			git(t, r.repo, "merge", "-q", "--ff-only", "w")
			git(t, r.repo, "push", "-q", "origin", "main")
		}, mark: true, remove: true, branch: staleInMain, land: true},
		{name: "no origin", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			git(t, r.repo, "merge", "-q", "--ff-only", "w")
			git(t, r.repo, "remote", "remove", "origin")
		}, mark: true, land: true, branch: staleUnknown},
		{name: "offline", setup: func(t *testing.T, r landedRepo) {
			r.edit(t, r.wt, 3, "the worker's change")
			push(t, r)
			r.landCherryPick(t)
			if err := os.Rename(r.origin, r.origin+".away"); err != nil {
				t.Fatal(err)
			}
		}, mark: true, land: true, branch: staleUnknown},
	}
}

// TestLandedOldAndNewAgree runs every case through the code from before
// internal/landed (landed_legacy_test.go) and through today's, and the two
// must give the same verdicts, word for word, and the expected ones.
func TestLandedOldAndNewAgree(t *testing.T) {
	stubOpenPRs(t, nil, nil)
	saved := ghMergedPRs
	t.Cleanup(func() { ghMergedPRs = saved })
	for _, tc := range landedCases() {
		t.Run(tc.name, func(t *testing.T) {
			r := newLandedRepo(t)
			tc.setup(t, r)
			tip := git(t, r.wt, "rev-parse", "w")
			ghMergedPRs = func(context.Context, string, string) ([]ghPR, error) {
				if tc.pr {
					return []ghPR{{Number: 7, HeadRefOid: tip}}, nil
				}
				return nil, nil
			}

			// Marking: checkWorktree, and Removable on it.
			oldC := legacyCheckWorktree(ctx(), r.wt, "w", "main")
			newC := checkWorktree(ctx(), r.wt, "w", "main")
			if newC.Unmerged >= 0 && (newC.How != "") != (newC.Unmerged == 0 || newC.Equivalent != "") {
				t.Errorf("How %q does not match Unmerged %d, Equivalent %q", newC.How, newC.Unmerged, newC.Equivalent)
			}
			newNoHow := newC
			newNoHow.How = ""
			if o, n := landedJSON(t, oldC), landedJSON(t, newNoHow); o != n {
				t.Errorf("checkWorktree differs:\nold %s\nnew %s", o, n)
			}
			oldOK, _ := legacyRemovable(oldC)
			newOK, _ := newC.Removable()
			if oldOK != newOK {
				t.Errorf("Removable: old %v, new %v", oldOK, newOK)
			}
			if newOK != tc.mark {
				t.Errorf("marking = %v, want %v (checks %s)", newOK, tc.mark, landedJSON(t, newC))
			}

			// Removal: checkOrigin, on the same checks.
			oldO, newO := oldC, newC
			legacyCheckOrigin(ctx(), &oldO)
			checkOrigin(ctx(), &newO)
			if o, n := landedJSON(t, oldO.Origin), landedJSON(t, newO.Origin); o != n {
				t.Errorf("checkOrigin differs:\nold %s\nnew %s", o, n)
			}
			o := newO.Origin
			removes := o.Fetched && (o.Unmerged == 0 || o.MergedPR > 0 || o.Rebased != "")
			if removes != tc.remove {
				t.Errorf("removal = %v, want %v (origin %s)", removes, tc.remove, landedJSON(t, o))
			}

			// The landing: every commit in the base, nothing else.
			oldLand := oldC.Error == "" && oldC.Unmerged == 0
			newLand := newC.Error == "" && landed.ForLanding.Accepts(newC.work())
			if oldLand != newLand || newLand != tc.land {
				t.Errorf("landing: old %v, new %v, want %v", oldLand, newLand, tc.land)
			}
			// What a discard reports lost.
			if old, new := oldC.Unmerged > 0 && oldC.Equivalent == "", newC.Unmerged > 0 && !landed.ForMarking.Accepts(newC.work()); old != new {
				t.Errorf("lost commits: old %v, new %v", old, new)
			}

			// The remote branch.
			oldB := legacyCheckBranch(ctx(), r.repo, "w", "w", false, false)
			newB := checkBranch(ctx(), r.repo, "w", "w", false, false)
			if o, n := landedJSON(t, oldB), landedJSON(t, newB); o != n {
				t.Errorf("checkBranch differs:\nold %s\nnew %s", o, n)
			}
			if newB.State != tc.branch {
				t.Errorf("branch = %s, want %s (%s)", newB.State, tc.branch, landedJSON(t, newB))
			}
		})
	}
}

// TestLandedOldPeersStillRead: checks from a host before How (no
// landed_how in its JSON) read the same as before, and a proof the hub
// cannot name counts only for a mark.
func TestLandedOldPeersStillRead(t *testing.T) {
	for _, c := range []worktreeChecks{
		{Exists: true, Unmerged: 0},
		{Exists: true, Unmerged: 2},
		{Exists: true, Unmerged: 2, Equivalent: "merged as PR #7 (its head is this branch's tip)"},
		{Exists: true, Unmerged: -1},
	} {
		v := c.work()
		legacyOK, _ := legacyRemovable(c)
		newOK, _ := c.Removable()
		if legacyOK != newOK {
			t.Errorf("%+v: Removable old %v, new %v", c, legacyOK, newOK)
		}
		if got := landed.ForLanding.Accepts(v); got != (c.Unmerged == 0) {
			t.Errorf("%+v: landing = %v", c, got)
		}
		if c.Equivalent != "" && landed.ForRemoval.Accepts(v) {
			t.Errorf("%+v: an unnamed proof counted for a removal", c)
		}
	}
}

// legacyRemovable is worktreeChecks.Removable as it was before
// internal/landed.
func legacyRemovable(c worktreeChecks) (bool, string) {
	switch {
	case !c.Exists, c.Primary, c.Error != "", c.InProgress != "", c.Dirty:
		return false, "kept"
	case c.Unmerged > 0 && c.Equivalent != "":
		return true, ""
	case c.Unmerged != 0:
		return false, "unmerged"
	}
	return true, ""
}

func landedJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestLandedOldAndNewOnRealWorktrees is the live side-by-side check: with
// COMEBYE_LANDED_COMPARE set to a folder of worktrees (<root>/<repo>/<wt>),
// it runs the old and the new answers over each, read-only (the checks
// fetch origin and ask gh, as the hub does; it deletes nothing), and fails
// on any difference. Skipped otherwise.
func TestLandedOldAndNewOnRealWorktrees(t *testing.T) {
	root := os.Getenv("COMEBYE_LANDED_COMPARE")
	if root == "" {
		t.Skip("COMEBYE_LANDED_COMPARE is not set")
	}
	dirs, _ := filepath.Glob(filepath.Join(root, "*", "*"))
	n := 0
	for _, dir := range dirs {
		if fi, err := os.Stat(filepath.Join(dir, ".git")); err != nil || fi.IsDir() {
			continue // a worktree has a .git file
		}
		n++
		oldC := legacyCheckWorktree(ctx(), dir, "", "")
		newC := checkWorktree(ctx(), dir, "", "")
		newNoHow := newC
		newNoHow.How = ""
		if o, nw := landedJSON(t, oldC), landedJSON(t, newNoHow); o != nw {
			t.Errorf("%s: checkWorktree differs:\nold %s\nnew %s", dir, o, nw)
		}
		oldO, newO := oldC, newC
		legacyCheckOrigin(ctx(), &oldO)
		checkOrigin(ctx(), &newO)
		if o, nw := landedJSON(t, oldO.Origin), landedJSON(t, newO.Origin); o != nw {
			t.Errorf("%s: checkOrigin differs:\nold %s\nnew %s", dir, o, nw)
		}
		var oldB, newB staleBranchResult
		if newC.Branch != "" {
			oldB = legacyCheckBranch(ctx(), dir, newC.Branch, newC.Branch, false, false)
			newB = checkBranch(ctx(), dir, newC.Branch, newC.Branch, false, false)
			if o, nw := landedJSON(t, oldB), landedJSON(t, newB); o != nw {
				t.Errorf("%s: checkBranch differs:\nold %s\nnew %s", dir, o, nw)
			}
		}
		ok, _ := newC.Removable()
		o := newO.Origin
		t.Logf("%-60s unmerged=%d how=%-12s mark=%-5v origin=%d/pr%d/rebased=%v branch=%s",
			filepath.Base(filepath.Dir(dir))+"/"+filepath.Base(dir), newC.Unmerged, newC.How, ok, o.Unmerged, o.MergedPR, o.Rebased != "", newB.State)
	}
	t.Logf("%d worktrees compared", n)
}
