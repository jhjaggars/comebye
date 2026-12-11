package cli

import "testing"

func TestWorktreeParts(t *testing.T) {
	for cwd, want := range map[string]struct{ repo, branch string }{
		"/home/u/.worktrees/proj/fix-a":                            {"proj", "fix-a"},
		"/home/u/.worktrees/proj/fix-a/sub":                        {"proj", "fix-a"},
		"/home/u/.worktrees/github.com/acme/widget/fix-a":          {"widget", "fix-a"},
		"/home/u/.worktrees/github.com/acme/widget/fix-a/":         {"widget", "fix-a"},
		"/home/u/.worktrees/gitlab.example.org/grp/proj/fix-a/sub": {"proj", "fix-a"},
		"/home/u/.worktrees/proj":                                  {"", ""},
		"/home/u/code/proj":                                        {"", ""},
	} {
		repo, branch, ok := worktreeParts(cwd)
		if repo != want.repo || branch != want.branch || ok != (want.repo != "") {
			t.Errorf("worktreeParts(%q) = (%q, %q, %v), want (%q, %q)", cwd, repo, branch, ok, want.repo, want.branch)
		}
	}
}
