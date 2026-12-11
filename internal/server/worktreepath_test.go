package server

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jhjaggars/comebye/internal/usage"
	"github.com/jhjaggars/comebye/internal/wtpath"
)

// TestOriginLayoutFromURL: the origin layout's directories come from the
// hub's normOrigin, so every URL form git accepts for one repository gives
// the same path, and an origin the layout cannot name falls back.
func TestOriginLayoutFromURL(t *testing.T) {
	type dirs struct {
		host, owner, repo string
		ok                bool
	}
	gh := dirs{"github.com", "acme", "widget", true}
	for _, c := range []struct {
		name, url string
		want      dirs
	}{
		{"scp-style", "git@github.com:acme/widget.git", gh},
		{"scp-style, no .git", "git@github.com:acme/widget", gh},
		{"ssh:// with a port", "ssh://git@github.com:2222/acme/widget.git", gh},
		{"ssh:// without a user", "ssh://github.com/acme/widget.git", gh},
		{"https", "https://github.com/acme/widget.git", gh},
		{"https, trailing slash", "https://github.com/acme/widget/", gh},
		{"https with a user and port", "https://me@GitHub.com:8443/acme/widget", gh},
		{"upper-case host", "git@GitHub.COM:acme/widget.git", gh},
		{"owner and repo keep their case", "git@github.com:Acme/Widget.git", dirs{"github.com", "Acme", "Widget", true}},
		{"self-hosted forge", "git@git.example.org:team/svc.git", dirs{"git.example.org", "team", "svc", true}},
		{"local path", "/srv/git/widget.git", dirs{}},
		{"relative path", "../widget", dirs{}},
		{"file://", "file:///srv/git/widget.git", dirs{}},
		{"none", "", dirs{}},
		{"no owner", "git@github.com:widget.git", dirs{}},
		{"bare host", "https://github.com/", dirs{}},
		{"ssh alias for a host", "gh:acme/widget.git", dirs{}},
		{"nested owner (GitLab subgroup)", "git@gitlab.com:group/sub/proj.git", dirs{}},
		{"nested owner over https", "https://gitlab.com/group/sub/deeper/proj", dirs{}},
		{"dot-dot owner", "https://github.com/../widget", dirs{}},
	} {
		host, owner, repo, ok := wtpath.OriginDirs(normOrigin(c.url))
		if got := (dirs{host, owner, repo, ok}); got != c.want {
			t.Errorf("%s: %q gives %+v, want %+v", c.name, c.url, got, c.want)
		}
	}
	if _, _, _, ok := wtpath.OriginDirs(originNone); ok {
		t.Error(`"none" made an origin path`)
	}
}

// TestWorktreeDirLayout covers the one place worktree paths are built:
// the default name layout is unchanged, the origin layout derives
// <root>/<host>/<owner>/<repo> from the checkout's origin URL, and without
// a usable origin it falls back to the name shape.
func TestWorktreeDirLayout(t *testing.T) {
	root, repo, wtRoot := workerTree(t)
	git(t, repo, "remote", "add", "origin", "git@github.com:acme/widget.git")
	s := newServer(t, Config{WorktreeRoot: wtRoot}, nil, nil) // the default
	if got, want := s.worktreeDir(repo, "feat/x"), filepath.Join(wtRoot, "proj", "feat-x"); got != want {
		t.Errorf("default layout: worktreeDir = %q, want %q", got, want)
	}
	git(t, repo, "remote", "remove", "origin")

	for _, c := range []struct{ url, want string }{
		{"git@github.com:acme/widget.git", filepath.Join(wtRoot, "github.com", "acme", "widget", "feat-x")},
		{"ssh://git@github.com:2222/acme/widget.git", filepath.Join(wtRoot, "github.com", "acme", "widget", "feat-x")},
		{"https://github.com/acme/widget.git", filepath.Join(wtRoot, "github.com", "acme", "widget", "feat-x")},
		{"/srv/git/widget.git", filepath.Join(wtRoot, "proj", "feat-x")},
		{"git@gitlab.com:group/sub/widget.git", filepath.Join(wtRoot, "proj", "feat-x")},
		{"gh:acme/widget.git", filepath.Join(wtRoot, "proj", "feat-x")},
	} {
		git(t, repo, "remote", "add", "origin", c.url)
		s = newServer(t, Config{WorktreeRoot: wtRoot, WorktreeLayout: LayoutOrigin}, nil, nil)
		if got := s.worktreeDir(repo, "feat/x"); got != c.want {
			t.Errorf("origin %q: worktreeDir = %q, want %q", c.url, got, c.want)
		}
		git(t, repo, "remote", "remove", "origin")
	}

	s = newServer(t, Config{WorktreeRoot: wtRoot, WorktreeLayout: LayoutOrigin}, nil, nil)
	if got, want := s.worktreeDir(repo, "feat/x"), filepath.Join(wtRoot, "proj", "feat-x"); got != want {
		t.Errorf("origin without a remote: worktreeDir = %q, want %q", got, want)
	}
	if got, want := s.worktreeDir(filepath.Join(root, "missing"), "feat/x"), filepath.Join(wtRoot, "missing", "feat-x"); got != want {
		t.Errorf("origin with no repository: worktreeDir = %q, want %q", got, want)
	}
}

// TestWorkerCreateUnderEachLayout starts a worker under both layouts: the
// worktree lands at the layout's path, on its branch, and reads back as
// the repository and branch whichever layout made it.
func TestWorkerCreateUnderEachLayout(t *testing.T) {
	for _, c := range []struct {
		layout string
		dirs   []string
		repo   string
	}{
		{LayoutName, []string{"proj"}, "proj"},
		{LayoutOrigin, []string{"github.com", "acme", "widget"}, "widget"},
	} {
		t.Run(c.layout, func(t *testing.T) {
			root, repo, wtRoot := workerTree(t)
			// The path readers key on the default root's name.
			wtRoot = filepath.Join(filepath.Dir(wtRoot), ".worktrees")
			if err := os.Mkdir(wtRoot, 0o755); err != nil {
				t.Fatal(err)
			}
			git(t, repo, "remote", "add", "origin", "git@github.com:acme/widget.git")
			fh, client := startFakeLaunchHerdr(t)
			wts := []map[string]any{{"path": repo, "branch": "main", "is_linked_worktree": false, "label": "proj"}}
			fh.set(func(f *fakeLaunchHerdr) { f.hook = worktreeHook(t, &wts, nil) })
			s := newWorkerServer(t, client, root, wtRoot)
			s.cfg.WorktreeLayout = c.layout

			code, r := startWorkerReq(t, s, `{"repo":"`+repo+`","branch":"fix/login","kind":"pi","prompt":"go"}`)
			want := filepath.Join(append(append([]string{wtRoot}, c.dirs...), "fix-login")...)
			if code != 200 || r["worktree"] != want {
				t.Fatalf("worker = %d %v, want worktree %s", code, r, want)
			}
			if p := fh.call("worktree.create").Params; p["path"] != want {
				t.Fatalf("worktree.create path = %v", p["path"])
			}
			if git(t, want, "symbolic-ref", "--short", "HEAD") != "fix/login" {
				t.Fatal("worktree not on its branch")
			}
			if got := projectOfDir(filepath.Join(want, "sub")); got != c.repo {
				t.Errorf("projectOfDir = %q, want %q", got, c.repo)
			}
			if got := linkedWorktrees(wtRoot); !slices.Equal(got, []string{want}) {
				t.Errorf("linkedWorktrees = %v, want [%s]", got, want)
			}
		})
	}
}

// TestLinkedWorktreesAtEitherDepth: the build sweep finds a linked
// worktree by its .git file under both layouts, one level down too, and
// never inside a checkout.
func TestLinkedWorktreesAtEitherDepth(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string, gitDir bool) string {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if gitDir {
			if err := os.MkdirAll(filepath.Join(p, ".git"), 0o755); err != nil {
				t.Fatal(err)
			}
			return p
		}
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, ".git"), []byte("gitdir: x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	want := []string{
		mk("flat", false),
		mk("proj/feat-a", false),
		mk("github.com/acme/widget/feat-b", false),
		mk("git.example.org/team/svc/fix-c", false),
	}
	mk("primary", true)                      // a primary checkout: not listed...
	mk("primary/vendor/x/y", false)          // ...and not walked into
	mk("proj/feat-a/sub/inner", false)       // nor is a worktree
	mk("too/deep/for/the/layouts/wt", false) // five levels down: no layout
	os.MkdirAll(filepath.Join(root, "empty/dir"), 0o755)
	got := linkedWorktrees(root)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("linkedWorktrees =\n %v\nwant\n %v", got, want)
	}
}

// TestUsageLabelsEitherLayout: the usage labeller reads a worker's
// session path under both layouts, whatever this host's own setting.
func TestUsageLabelsEitherLayout(t *testing.T) {
	s := newServer(t, Config{StateDir: t.TempDir()}, nil, nil)
	label := s.usageLabeler()
	for cwd, want := range map[string]usage.Labels{
		"/home/k/.worktrees/proj/fix-a":                       {Project: "proj", Role: "worker", Name: "fix-a", Purpose: "build"},
		"/home/k/.worktrees/github.com/acme/widget/fix-a":     {Project: "widget", Role: "worker", Name: "fix-a", Purpose: "build"},
		"/home/k/.worktrees/github.com/acme/widget/fix-a/sub": {Project: "widget", Role: "worker", Name: "fix-a", Purpose: "build"},
		"/home/k/code/widget":                                 {Project: "widget", Role: "home", Purpose: "ad-hoc"},
	} {
		if got := label("kube", "/home/k", &usage.Session{Cwd: cwd}); got != want {
			t.Errorf("labels for %s = %+v, want %+v", cwd, got, want)
		}
	}
}
