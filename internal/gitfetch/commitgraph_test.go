package gitfetch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// What `git fsck --connectivity-only` printed on laharl's comebye and on
// openclaw-enterprise: commits the split commit-graph still lists that the
// store pruned. Nothing is missing.
const staleGraphOut = `error: Could not read 01a4d69644990d813f4eef1cdc9fd5619799a05e
failed to parse commit 01a4d69644990d813f4eef1cdc9fd5619799a05e from object database for commit-graph
error: Could not read 046dcee7d6bee39e1c948e8984b8e902a87e17b8
failed to parse commit 046dcee7d6bee39e1c948e8984b8e902a87e17b8 from object database for commit-graph
`

func TestAStaleCommitGraphIsNotDamage(t *testing.T) {
	if IsDamage(staleGraphOut) {
		t.Errorf("a stale commit-graph taken for damage")
	}
	if n := StaleGraphCommits(staleGraphOut); n != 2 {
		t.Errorf("stale commits: %d", n)
	}
	// "Could not read" alone, with no commit-graph line for it, is still damage.
	if !IsDamage("error: Could not read 0e059f9c3e55aea29d14cccb19c72d27ea0f1426\n") {
		t.Errorf("a commit that cannot be read, outside the commit-graph, not taken for damage")
	}
	// Real damage beside a stale index is still damage, and only it counts.
	mixed := staleGraphOut + "broken link from  commit 5d4cbd45496dcf82050697fd2fde41009ccb0963\n              to    tree 9b2f1f0d4b54a6f0f6a1f4c4c6b0c1c4b8a4d8e1\nmissing tree 9b2f1f0d4b54a6f0f6a1f4c4c6b0c1c4b8a4d8e1\n"
	if !IsDamage(mixed) || len(damageLines(mixed)) != 2 {
		t.Errorf("mixed: %v %q", IsDamage(mixed), damageLines(mixed))
	}
	// Another git command failing on a stale index does not mark the repository.
	h := &Health{}
	h.GitFailed("/nowhere/.git", staleGraphOut)
	if l := h.List(); len(l) != 0 {
		t.Errorf("%+v", l)
	}
}

// staleGraphRepo makes, in a repository of its own, what maintenance left in
// the two repos: a split commit-graph whose older layer lists commits the store
// has since pruned. It returns the repository's common git directory.
func staleGraphRepo(t *testing.T) (dir, common string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir = filepath.Join(t.TempDir(), "r")
	gitDo(t, filepath.Dir(dir), "init", "-q", "-b", "main", dir)
	gitDo(t, dir, "config", "gc.auto", "0")
	gitDo(t, dir, "config", "maintenance.auto", "false")
	for i := 0; i < 20; i++ {
		gitDo(t, dir, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("m%d", i))
	}
	gitDo(t, dir, "checkout", "-q", "-b", "topic")
	gitDo(t, dir, "commit", "-q", "--allow-empty", "-m", "on topic")
	gitDo(t, dir, "checkout", "-q", "main")
	// The older layer, written while topic was a branch.
	gitDo(t, dir, "commit-graph", "write", "--split", "--reachable", "--no-progress")
	gitDo(t, dir, "repack", "-d", "-l", "-q")
	// topic goes, and maintenance's cruft repack expires its commit (here at
	// once, where maintenance waits two weeks).
	gitDo(t, dir, "branch", "-q", "-D", "topic")
	gitDo(t, dir, "reflog", "expire", "--expire-unreachable=now", "--all")
	gitDo(t, dir, "commit", "-q", "--allow-empty", "-m", "n1")
	gitDo(t, dir, "repack", "-d", "-l", "-q", "--cruft", "--cruft-expiration=now", "--write-midx")
	// maintenance's commit-graph task adds a layer and keeps the older one.
	gitDo(t, dir, "commit-graph", "write", "--split", "--reachable", "--no-progress")
	common = filepath.Join(dir, ".git")
	out, err := exec.Command("git", "-C", dir, "fsck", "--connectivity-only", "--no-dangling", "--no-progress").CombinedOutput()
	if err == nil || StaleGraphCommits(string(out)) == 0 {
		t.Skipf("this git did not leave a stale commit-graph: %v %s", err, out)
	}
	return dir, common
}

// fsck on a repository whose commit-graph lists pruned commits finds no
// damage, and the host rebuilds the index, after which plain fsck is clean.
func TestFsckRebuildsAStaleCommitGraph(t *testing.T) {
	dir, common := staleGraphRepo(t)
	var logs []string
	var mu sync.Mutex
	h := &Health{Logf: func(f string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); mu.Unlock() }}
	h.Known(common)
	if err := h.Fsck(context.Background(), common); err != nil {
		t.Fatal(err)
	}
	if l := h.List(); len(l) != 0 {
		t.Fatalf("a stale commit-graph reported as damage: %+v", l)
	}
	out, err := exec.Command("git", "-C", dir, "fsck", "--connectivity-only", "--no-dangling", "--no-progress").CombinedOutput()
	if err != nil {
		t.Errorf("fsck after the rebuild: %v %s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logs) != 1 || !strings.Contains(logs[0], "rebuilt its stale commit-graph index") {
		t.Errorf("logs: %q", logs)
	}
}

// A commit that is really missing, and that the commit-graph still lists, is
// damage, with the refetch hint; and no rebuild hides it.
func TestFsckReportsAMissingCommitThatTheCommitGraphLists(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := filepath.Join(t.TempDir(), "r")
	gitDo(t, filepath.Dir(dir), "init", "-q", "-b", "main", dir)
	gitDo(t, dir, "config", "gc.auto", "0")
	for i := 0; i < 3; i++ {
		gitDo(t, dir, "commit", "-q", "--allow-empty", "-m", fmt.Sprintf("m%d", i))
	}
	gitDo(t, dir, "commit-graph", "write", "--split", "--reachable", "--no-progress")
	parent := gitDo(t, dir, "rev-parse", "HEAD~1")
	common := filepath.Join(dir, ".git")
	if err := os.Remove(filepath.Join(common, "objects", parent[:2], parent[2:])); err != nil {
		t.Fatal(err)
	}
	h := &Health{}
	h.Known(common)
	if err := h.Fsck(context.Background(), common); err != nil {
		t.Fatal(err)
	}
	l := h.List()
	if len(l) != 1 || l[0].Source != "fsck" || !strings.Contains(l[0].Reason, "problems with missing or damaged objects") || !strings.Contains(l[0].Hint, "fetch --refetch") {
		t.Fatalf("%+v", l)
	}
}
