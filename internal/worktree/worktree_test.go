package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repo makes a repository "proj" with one commit on main, in a fresh,
// symlink-resolved directory, with git isolated from the user's settings.
// It has no origin.
func repo(t *testing.T) (base, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com",
	} {
		t.Setenv(k, v)
	}
	base, _ = filepath.EvalSymlinks(t.TempDir())
	dir = filepath.Join(base, "code", "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "first")
	return base, dir
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

var g = Git(Exec)

func valid(b string) bool { return b != "" && !strings.Contains(b, " ") }

func TestNewBranch(t *testing.T) {
	base, r := repo(t)
	ctx := context.Background()
	path := Dir(filepath.Join(base, "wt"), LayoutName, r, "", "fix/login")
	if want := filepath.Join(base, "wt", "proj", "fix-login"); path != want {
		t.Fatalf("Dir = %s, want %s", path, want)
	}
	wts, err := g.List(ctx, r)
	if err != nil || len(wts) != 1 || wts[0].Linked || wts[0].Path != r || wts[0].Branch != "main" {
		t.Fatalf("List = %+v %v", wts, err)
	}
	if Find(wts, "fix/login", path, "") != nil {
		t.Fatal("found a worktree for a branch that has none")
	}
	if err := g.Add(ctx, r, path, "fix/login", "main"); err != nil {
		t.Fatal(err)
	}
	if run(t, path, "symbolic-ref", "--short", "HEAD") != "fix/login" {
		t.Fatal("the worktree is not on its new branch")
	}
	wts, _ = g.List(ctx, r)
	w := Find(wts, "fix/login", path, "")
	if w == nil || !w.Linked || w.Path != path || w.Branch != "fix/login" || w.Head == "" {
		t.Fatalf("Find = %+v in %+v", w, wts)
	}
	if b, err := Reuse(*w, "fix/login", false, valid); err != nil || b != "fix/login" {
		t.Fatalf("Reuse = %q %v", b, err)
	}
	in, err := g.Of(ctx, filepath.Join(path))
	if err != nil || in.Top != path || in.RepoRoot != r || in.RepoName != "proj" || !in.Linked || in.Branch != "fix/login" {
		t.Fatalf("Of = %+v %v", in, err)
	}
	// Removed with git; the branch stays.
	if err := g.Remove(ctx, r, path, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) || run(t, r, "branch", "--list", "fix/login") == "" {
		t.Fatal("Remove left the worktree, or took the branch")
	}
}

func TestExistingBranch(t *testing.T) {
	base, r := repo(t)
	ctx := context.Background()
	run(t, r, "branch", "feat")
	os.WriteFile(filepath.Join(r, "b.txt"), []byte("b\n"), 0o644)
	run(t, r, "add", ".")
	run(t, r, "commit", "-q", "-m", "main moves on")
	path := filepath.Join(base, "wt", "proj", "feat")
	if err := g.Add(ctx, r, path, "feat", ""); err != nil {
		t.Fatal(err)
	}
	if run(t, path, "rev-parse", "HEAD") != run(t, r, "rev-parse", "feat") {
		t.Fatal("the worktree is not at the existing branch's tip")
	}
	if _, err := os.Stat(filepath.Join(path, "b.txt")); !os.IsNotExist(err) {
		t.Fatal("the existing branch was moved to main")
	}
	// A dirty worktree is refused without force, and removed with it.
	os.WriteFile(filepath.Join(path, "c.txt"), []byte("c\n"), 0o644)
	if err := g.Remove(ctx, r, path, false); err == nil {
		t.Fatal("removed a dirty worktree without force")
	}
	if err := g.Remove(ctx, r, path, true); err != nil {
		t.Fatal(err)
	}
}

// A worker found by its worktree's path (a handoff restart) that renamed
// its branch keeps the new name; one comebye cannot manage is refused.
func TestRenamedBranch(t *testing.T) {
	base, r := repo(t)
	ctx := context.Background()
	path := filepath.Join(base, "wt", "proj", "feat-a")
	if err := g.Add(ctx, r, path, "feat/a", "main"); err != nil {
		t.Fatal(err)
	}
	run(t, path, "branch", "-m", "feat/a-better")
	wts, _ := g.List(ctx, r)
	if Find(wts, "feat/a", Dir(filepath.Join(base, "wt"), LayoutName, r, "", "feat/a"), "") == nil {
		t.Fatal("not found by its path")
	}
	w := Find(wts, "feat/a", "", path)
	if w == nil {
		t.Fatalf("hinted Find found nothing in %+v", wts)
	}
	if b, err := Reuse(*w, "feat/a", true, valid); err != nil || b != "feat/a-better" {
		t.Fatalf("Reuse = %q %v, want the renamed branch", b, err)
	}
	// Without the hint the old name is another branch's worktree.
	if _, err := Reuse(*w, "feat/a", false, valid); code(err) != "path_taken" {
		t.Fatalf("unhinted Reuse = %v, want path_taken", err)
	}
	if _, err := Reuse(*w, "feat/a", true, func(string) bool { return false }); code(err) != "path_taken" || !strings.Contains(err.Error(), "cannot manage") {
		t.Fatalf("Reuse with an unmanageable name = %v", err)
	}
	// The hint wins over a branch match elsewhere.
	if w := Find(wts, "main", "", path); w == nil || w.Path != path {
		t.Fatalf("hinted Find = %+v", w)
	}
	in, err := g.Of(ctx, path)
	if err != nil || in.Branch != "feat/a-better" {
		t.Fatalf("Of = %+v %v", in, err)
	}
}

func TestBranchOpenInPrimary(t *testing.T) {
	base, r := repo(t)
	ctx := context.Background()
	wts, _ := g.List(ctx, r)
	w := Find(wts, "main", filepath.Join(base, "wt", "proj", "main"), "")
	if w == nil || w.Linked {
		t.Fatalf("Find = %+v", w)
	}
	if _, err := Reuse(*w, "main", false, valid); code(err) != "branch_in_primary" {
		t.Fatalf("Reuse = %v, want branch_in_primary", err)
	}
	// git agrees: it will not check main out twice.
	if err := g.Add(ctx, r, filepath.Join(base, "wt", "proj", "main"), "main", ""); err == nil {
		t.Fatal("main was checked out a second time")
	}
	in, err := g.Of(ctx, filepath.Join(r))
	if err != nil || in.Linked || in.Top != r || in.Branch != "main" || in.RepoName != "proj" {
		t.Fatalf("Of = %+v %v", in, err)
	}
}

func TestPathTaken(t *testing.T) {
	base, r := repo(t)
	ctx := context.Background()
	// A worktree for another branch at the path the new one wants.
	path := filepath.Join(base, "wt", "proj", "x")
	if err := g.Add(ctx, r, path, "other", "main"); err != nil {
		t.Fatal(err)
	}
	wts, _ := g.List(ctx, r)
	w := Find(wts, "x", path, "")
	if w == nil {
		t.Fatal("the worktree at the path was not found")
	}
	if _, err := Reuse(*w, "x", false, valid); code(err) != "path_taken" {
		t.Fatalf("Reuse = %v, want path_taken", err)
	}
	// A plain directory (or a file, or a dangling link) there: left alone.
	for _, mk := range []func(p string) error{
		func(p string) error { return os.MkdirAll(p, 0o755) },
		func(p string) error { return os.WriteFile(p, nil, 0o644) },
		func(p string) error { return os.Symlink(filepath.Join(base, "nowhere"), p) },
	} {
		p := filepath.Join(base, "wt", "proj", "squat")
		os.RemoveAll(p)
		if err := mk(p); err != nil {
			t.Fatal(err)
		}
		if err := g.Add(ctx, r, p, "squat", "main"); !errors.Is(err, ErrPathExists) {
			t.Fatalf("Add over %s = %v, want ErrPathExists", p, err)
		}
		if run(t, r, "branch", "--list", "squat") != "" {
			t.Fatal("a refused Add made the branch")
		}
	}
}

func TestBothLayouts(t *testing.T) {
	base, r := repo(t)
	ctx := context.Background()
	root := filepath.Join(base, ".worktrees")
	for _, c := range []struct {
		layout, origin, want string
	}{
		{LayoutName, "", filepath.Join(root, "proj", "fix-login")},
		{LayoutName, "github.com/acme/widget", filepath.Join(root, "proj", "fix-login")},
		{LayoutOrigin, "github.com/acme/widget", filepath.Join(root, "github.com", "acme", "widget", "fix-login")},
		// No usable origin: the name shape.
		{LayoutOrigin, "", filepath.Join(root, "proj", "fix-login")},
		{LayoutOrigin, "none", filepath.Join(root, "proj", "fix-login")},
		{LayoutOrigin, "gitlab.com/group/sub/proj", filepath.Join(root, "proj", "fix-login")},
	} {
		if got := Dir(root, c.layout, r, c.origin, "fix/login"); got != c.want {
			t.Errorf("Dir(%s, %q) = %s, want %s", c.layout, c.origin, got, c.want)
		}
	}
	// A worktree made under either layout is found and read back alike.
	for i, layout := range []string{LayoutName, LayoutOrigin} {
		branch := []string{"n/one", "o/two"}[i]
		path := Dir(root, layout, r, "github.com/acme/widget", branch)
		if err := g.Add(ctx, r, path, branch, "main"); err != nil {
			t.Fatal(err)
		}
		wts, _ := g.List(ctx, r)
		if w := Find(wts, branch, path, ""); w == nil || w.Path != path || !w.Linked {
			t.Fatalf("%s: Find = %+v", layout, w)
		}
		if in, err := g.Of(ctx, path); err != nil || in.RepoName != "proj" || in.Branch != branch || !in.Linked {
			t.Fatalf("%s: Of = %+v %v", layout, in, err)
		}
	}
}

// A repository with no origin: worktrees are made from the local base, and
// listed, found and read the same.
func TestNoOrigin(t *testing.T) {
	base, r := repo(t)
	ctx := context.Background()
	if out, err := g(ctx, r, "remote"); err != nil || out != "" {
		t.Fatalf("remotes = %q %v", out, err)
	}
	path := Dir(filepath.Join(base, "wt"), LayoutOrigin, r, "", "w")
	if err := g.Add(ctx, r, path, "w", "main"); err != nil {
		t.Fatal(err)
	}
	wts, err := g.List(ctx, r)
	if err != nil || len(wts) != 2 || Find(wts, "w", path, "") == nil {
		t.Fatalf("List = %+v %v", wts, err)
	}
	if in, err := g.Of(ctx, path); err != nil || in.RepoRoot != r {
		t.Fatalf("Of = %+v %v", in, err)
	}
}

func TestOfOutsideGit(t *testing.T) {
	base, _ := repo(t)
	if _, err := g.Of(context.Background(), base); err == nil {
		t.Fatal("a directory outside any checkout read as one")
	}
}

func TestParseList(t *testing.T) {
	out := "worktree /r\nHEAD aaa\nbranch refs/heads/main\n\nworktree /w/x\nHEAD bbb\ndetached\nlocked reason\n\nworktree /w/y\nHEAD ccc\nbranch refs/heads/feat/y\nprunable gitdir file points to non-existent location\n"
	wts := parseList(out)
	if len(wts) != 3 {
		t.Fatalf("%+v", wts)
	}
	if w := wts[0]; w.Path != "/r" || w.Linked || w.Branch != "main" || w.Head != "aaa" {
		t.Errorf("primary = %+v", w)
	}
	if w := wts[1]; !w.Linked || !w.Detached || !w.Locked || w.Branch != "" {
		t.Errorf("detached = %+v", w)
	}
	if w := wts[2]; !w.Linked || !w.Prunable || w.Branch != "feat/y" {
		t.Errorf("prunable = %+v", w)
	}
}

func code(err error) string {
	var we *Error
	if errors.As(err, &we) {
		return we.Code
	}
	return ""
}
