package server

import (
	"path/filepath"
	"testing"
)

func TestOriginPath(t *testing.T) {
	for raw, want := range map[string]struct {
		host, owner, repo string
		ok                bool
	}{
		"git@github.com:jhjaggars/comebye.git":            {"github.com", "jhjaggars", "comebye", true},
		"ssh://git@github.com:2222/jhjaggars/comebye.git": {"github.com", "jhjaggars", "comebye", true},
		"https://github.com/jhjaggars/comebye.git":        {"github.com", "jhjaggars", "comebye", true},
		"https://github.com/jhjaggars/comebye":            {"github.com", "jhjaggars", "comebye", true},
		"ssh://git@gitlab.com/group/proj.git":             {"gitlab.com", "group", "proj", true},
		"git@GitHub.com:Foo/Bar.git":                      {"github.com", "Foo", "Bar", true},
		"git@host:proj":                                   {"", "", "", false}, // no owner
		"https://host/":                                   {"", "", "", false},
		"/local/path/origin.git":                          {"", "", "", false},
		"":                                                {"", "", "", false},
		"none":                                            {"", "", "", false},
		"user@barehost.example.com":                       {"", "", "", false},
	} {
		host, owner, repo, ok := originPath(raw)
		if host != want.host || owner != want.owner || repo != want.repo || ok != want.ok {
			t.Errorf("originPath(%q) = (%q, %q, %q, %v), want (%q, %q, %q, %v)",
				raw, host, owner, repo, ok, want.host, want.owner, want.repo, want.ok)
		}
	}
}

func TestWorktreeOfDir(t *testing.T) {
	for dir, want := range map[string]struct{ repo, branch string }{
		"/home/u/.worktrees/proj/fix-a":     {"proj", "fix-a"},
		"/home/u/.worktrees/proj/fix-a/sub": {"proj", "fix-a"},
		"/home/u/.code/proj":                {"", ""},
		"/home/u/.worktrees/proj":           {"", ""},
		"/home/u/.worktrees/proj/fix-a/":    {"proj", "fix-a"},
	} {
		repo, branch, ok := worktreeOfDir(dir, LayoutName)
		if (repo != "" || branch != "") != (want.repo != "") {
			t.Errorf("worktreeOfDir(%q, name) = (%q, %q, %v), want %q/%q", dir, repo, branch, ok, want.repo, want.branch)
		}
		if repo != want.repo || branch != want.branch {
			t.Errorf("worktreeOfDir(%q, name) = (%q, %q, %v), want (%q, %q)", dir, repo, branch, ok, want.repo, want.branch)
		}
	}
	for dir, want := range map[string]struct{ repo, branch string }{
		"/home/u/.worktrees/github.com/jhjaggars/comebye/fix-scratch":     {"comebye", "fix-scratch"},
		"/home/u/.worktrees/github.com/jhjaggars/comebye/fix-scratch/sub": {"comebye", "fix-scratch"},
		"/home/u/.worktrees/comebye/fix-a":                                {"", ""},
		"/home/u/.worktrees/github.com":                                   {"", ""},
	} {
		repo, branch, ok := worktreeOfDir(dir, LayoutOrigin)
		if (repo != "" || branch != "") != (want.repo != "") {
			t.Errorf("worktreeOfDir(%q, origin) = (%q, %q, %v), want %q/%q", dir, repo, branch, ok, want.repo, want.branch)
		}
		if repo != want.repo || branch != want.branch {
			t.Errorf("worktreeOfDir(%q, origin) = (%q, %q, %v), want (%q, %q)", dir, repo, branch, ok, want.repo, want.branch)
		}
	}
}

// TestWorktreeDirLayout covers the one place worktree paths are built:
// the default name layout is unchanged, the origin layout derives
// <root>/<host>/<owner>/<repo> from the checkout's origin URL, and without
// a usable origin it falls back to the name shape.
func TestWorktreeDirLayout(t *testing.T) {
	root, repo, wtRoot := workerTree(t)
	s := newServer(t, Config{WorktreeRoot: wtRoot, WorktreeLayout: LayoutName}, nil, nil)
	if got, want := s.worktreeDir(t.Context(), repo, "feat/x"), filepath.Join(wtRoot, "proj", "feat-x"); got != want {
		t.Errorf("name layout: worktreeDir = %q, want %q", got, want)
	}

	for _, raw := range []string{"git@github.com:jhjaggars/comebye.git", "ssh://git@github.com/jhjaggars/comebye.git", "https://github.com/jhjaggars/comebye.git"} {
		git(t, repo, "remote", "add", "origin", raw)
		s = newServer(t, Config{WorktreeRoot: wtRoot, WorktreeLayout: LayoutOrigin}, nil, nil)
		want := filepath.Join(wtRoot, "github.com", "jhjaggars", "comebye", "feat-x")
		if got := s.worktreeDir(t.Context(), repo, "feat/x"); got != want {
			t.Errorf("origin %q: worktreeDir = %q, want %q", raw, got, want)
		}
		git(t, repo, "remote", "remove", "origin")
	}

	s = newServer(t, Config{WorktreeRoot: wtRoot, WorktreeLayout: LayoutOrigin}, nil, nil)
	got := s.worktreeDir(t.Context(), repo, "feat/x") // no origin remote
	if want := filepath.Join(wtRoot, "proj", "feat-x"); got != want {
		t.Errorf("origin without a remote: worktreeDir = %q, want %q", got, want)
	}
	got = s.worktreeDir(t.Context(), filepath.Join(root, "missing"), "feat/x")
	if want := filepath.Join(wtRoot, "missing", "feat-x"); got != want {
		t.Errorf("origin with no repository: worktreeDir = %q, want %q", got, want)
	}
}
