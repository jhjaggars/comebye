package state

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/worktree"
)

// An agent's repository and branch are read from git, from its working
// directory: the primary checkout, a linked worktree (on its branch, or
// detached), a subdirectory, and a directory outside any checkout.
func TestCheckoutsFromGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	gitc := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	base, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(base, "proj")
	os.MkdirAll(filepath.Join(repo, "sub"), 0o755)
	gitc(repo, "init", "-q", "-b", "main")
	gitc(repo, "commit", "-q", "--allow-empty", "-m", "first")
	wt := filepath.Join(base, ".worktrees", "proj", "fix-login")
	gitc(repo, "worktree", "add", "-q", "-b", "fix/login", wt, "main")
	det := filepath.Join(base, ".worktrees", "proj", "det")
	gitc(repo, "worktree", "add", "-q", "--detach", det, "main")

	agents := []herdr.AgentInfo{
		{PaneID: "p1", CWD: repo},
		{PaneID: "p2", CWD: wt},
		{PaneID: "p3", CWD: filepath.Join(repo, "sub")},
		{PaneID: "p4", CWD: det},
		{PaneID: "p5", CWD: base},
		{PaneID: "p6"},
	}
	c := newCheckouts(worktree.Exec)
	c.fill(context.Background(), agents)
	want := []*herdr.WorktreeInfo{
		{RepoName: "proj", CheckoutPath: repo},
		{RepoName: "proj", CheckoutPath: wt, IsLinked: true, Branch: "fix/login"},
		{RepoName: "proj", CheckoutPath: repo},
		{RepoName: "proj", CheckoutPath: det, IsLinked: true, Branch: "det"},
		nil,
		nil,
	}
	for i, a := range agents {
		got, w := a.Worktree, want[i]
		if (got == nil) != (w == nil) || (got != nil && *got != *w) {
			t.Errorf("%s (%s): %+v, want %+v", a.PaneID, a.CWD, got, w)
		}
	}
	// Kept a while: a renamed branch shows once the entry is old.
	gitc(wt, "branch", "-m", "fix/login2")
	if got := c.of(context.Background(), wt); got.Branch != "fix/login" {
		t.Errorf("cached = %+v", got)
	}
	c.mu.Lock()
	e := c.m[wt]
	e.at = e.at.Add(-checkoutTTL)
	c.m[wt] = e
	c.mu.Unlock()
	if got := c.of(context.Background(), wt); got.Branch != "fix/login2" {
		t.Errorf("after the TTL = %+v", got)
	}
}
