package cli

import "testing"

func TestWorktreeParts(t *testing.T) {
	for cwd, want := range map[string]struct{ repo, branch string }{
		"/home/u/.worktrees/proj/fix-a":                         {"proj", "fix-a"},
		"/home/u/.worktrees/proj/fix-a/sub":                     {"proj", "fix-a"},
		"/home/u/.worktrees/github.com/jhjaggars/comebye/fix-a": {"comebye", "fix-a"},
		// deeper than a worktree path: not told apart from the name layout
		"/home/u/.worktrees/gitlab.com/grp/proj/fix-a/sub":       {"gitlab.com", "grp"},
		"/home/u/.worktrees/proj":                                {"", ""},
		"/home/u/.worktrees/github.com/jhjaggars":                {"github.com", "jhjaggars"},
		"/home/u/.worktrees/github.com/jhjaggars/comebye/fix-a/": {"comebye", "fix-a"},
		"/home/u/code/proj":                                      {"", ""},
	} {
		repo, branch, ok := worktreeParts(cwd)
		if repo != want.repo || branch != want.branch {
			t.Errorf("worktreeParts(%q) = (%q, %q, %v), want (%q, %q)", cwd, repo, branch, ok, want.repo, want.branch)
		}
	}
}
