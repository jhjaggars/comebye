package archive

import "testing"

func TestRepoFromCwd(t *testing.T) {
	for cwd, want := range map[string]string{
		"/home/u/.worktrees/proj/fix-a":                         "proj",
		"/home/u/.worktrees/proj/fix-a/sub":                     "proj",
		"/home/u/.worktrees/github.com/jhjaggars/comebye/fix-a": "comebye",
		"/home/u/.worktrees/x":                                  "x",
		"/home/u/code/proj":                                     "proj",
		"":                                                      "",
	} {
		if got := RepoFromCwd(cwd); got != want {
			t.Errorf("RepoFromCwd(%q) = %q, want %q", cwd, got, want)
		}
	}
}
