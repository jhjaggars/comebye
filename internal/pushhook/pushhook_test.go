package pushhook

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// repo is a primary checkout with a bare origin and one linked worktree on
// branch "work", all in a temp directory, with real git.
type repo struct {
	t                    *testing.T
	origin, primary, wt  string
	base, workTip, other string
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cleanEnv(os.Environ()), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	d := t.TempDir()
	r := &repo{t: t, origin: filepath.Join(d, "origin.git"), primary: filepath.Join(d, "primary"), wt: filepath.Join(d, "wt")}
	run(t, d, "init", "-q", "--bare", "-b", "main", r.origin)
	run(t, d, "clone", "-q", r.origin, r.primary)
	run(t, r.primary, "commit", "-q", "--allow-empty", "-m", "base")
	run(t, r.primary, "push", "-q", "origin", "main")
	run(t, r.primary, "remote", "set-head", "origin", "main")
	r.base = run(t, r.primary, "rev-parse", "HEAD")
	run(t, r.primary, "worktree", "add", "-q", "-b", "work", r.wt, "main")
	run(t, r.wt, "commit", "-q", "--allow-empty", "-m", "work 1")
	run(t, r.wt, "push", "-q", "origin", "work")
	r.workTip = run(t, r.wt, "rev-parse", "HEAD")
	run(t, r.primary, "branch", "other", "main")
	run(t, r.primary, "push", "-q", "origin", "other")
	return r
}

const zero = "0000000000000000000000000000000000000000"

func TestCheckRefusesForceDeleteAndDefault(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	// A rewritten tip: a commit beside work's pushed one.
	run(t, r.wt, "reset", "-q", "--hard", r.base)
	run(t, r.wt, "commit", "-q", "--allow-empty", "-m", "rewritten")
	rewritten := run(t, r.wt, "rev-parse", "HEAD")
	run(t, r.wt, "commit", "-q", "--allow-empty", "-m", "ahead")
	ahead := run(t, r.wt, "rev-parse", "HEAD")
	p := Policy{Own: []string{"work"}, Default: DefaultBranches(ctx, r.wt, "origin")}
	if got := p.Default; len(got) != 1 || got[0] != "main" {
		t.Fatalf("default branches = %v, want [main]", got)
	}
	cases := []struct {
		name    string
		u       Update
		landing bool
		refused string
	}{
		{"forced update of own branch", Update{"refs/heads/work", rewritten, "refs/heads/work", r.workTip}, false, "forced update"},
		{"fast-forward of own branch", Update{"refs/heads/work", run(t, r.primary, "rev-parse", "main"), "refs/heads/work", r.base}, false, ""},
		{"new branch", Update{"refs/heads/work", ahead, "refs/heads/work-2", zero}, false, ""},
		{"delete own branch", Update{"(delete)", zero, "refs/heads/work", r.workTip}, false, ""},
		{"delete another branch", Update{"(delete)", zero, "refs/heads/other", r.base}, false, "only its own branch"},
		{"delete a tag", Update{"(delete)", zero, "refs/tags/v1", r.base}, false, "only its own branch"},
		{"delete the default branch, even landing", Update{"(delete)", zero, "refs/heads/main", r.base}, true, "default branch"},
		{"fast-forward to the default branch", Update{"refs/heads/work", r.workTip, "refs/heads/main", r.base}, false, "only for a landing"},
		{"fast-forward to the default branch while landing", Update{"refs/heads/work", r.workTip, "refs/heads/main", r.base}, true, ""},
		{"forced update of the default branch while landing", Update{"refs/heads/work", rewritten, "refs/heads/main", r.workTip}, true, "forced update"},
		{"remote commit we do not have", Update{"refs/heads/work", ahead, "refs/heads/work", strings.Repeat("ab", 20)}, false, "forced update"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := p
			p.Landing = c.landing
			got := Check(ctx, r.wt, p, []Update{c.u})
			switch {
			case c.refused == "" && len(got) != 0:
				t.Fatalf("refused: %v", got)
			case c.refused != "" && (len(got) != 1 || !strings.Contains(got[0].Reason, c.refused)):
				t.Fatalf("got %v, want one refusal saying %q", got, c.refused)
			}
		})
	}
}

func TestDefaultBranchesFallBack(t *testing.T) {
	r := newRepo(t)
	run(t, r.primary, "remote", "set-head", "origin", "--delete")
	if got := DefaultBranches(context.Background(), r.wt, "origin"); strings.Join(got, ",") != "main,master" {
		t.Fatalf("no origin/HEAD: %v", got)
	}
	if got := DefaultBranches(context.Background(), r.wt, r.origin); strings.Join(got, ",") != "main,master" {
		t.Fatalf("a URL: %v", got)
	}
}

func TestParseUpdates(t *testing.T) {
	in := "refs/heads/a 1111 refs/heads/a 2222\n\n(delete) " + zero + " refs/heads/b 3333\n"
	got, err := ParseUpdates(strings.NewReader(in))
	if err != nil || len(got) != 2 || !got[1].Delete() || got[0].Delete() || got[0].RemoteSHA != "2222" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := ParseUpdates(strings.NewReader("one two\n")); err == nil {
		t.Fatal("a short line parsed")
	}
}

// The hook goes into the linked worktree only: the primary checkout keeps
// the repository's hooks, and the repository's own hook is still found.
func TestInstallIsPerWorktree(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	if err := Install(ctx, r.primary, "/bin/true"); err != ErrPrimary {
		t.Fatalf("install in the primary checkout: %v", err)
	}
	// The repository's own hook, in the common hooks directory.
	common := filepath.Join(r.primary, ".git", "hooks")
	if err := os.WriteFile(filepath.Join(common, "pre-push"), []byte("#!/bin/sh\necho repo-hook \"$@\"; cat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Install(ctx, r.wt, "/opt/it's/comebye"); err != nil {
		t.Fatal(err)
	}
	if !Installed(ctx, r.wt) || Installed(ctx, r.primary) {
		t.Fatalf("installed: worktree %v, primary %v", Installed(ctx, r.wt), Installed(ctx, r.primary))
	}
	wtHooks := run(t, r.wt, "rev-parse", "--git-path", "hooks")
	if !strings.HasSuffix(wtHooks, HookDir) {
		t.Fatalf("worktree hooks = %s", wtHooks)
	}
	if got := run(t, r.primary, "rev-parse", "--path-format=absolute", "--git-path", "hooks"); got != common {
		t.Fatalf("primary hooks = %s, want %s", got, common)
	}
	body, _ := os.ReadFile(filepath.Join(wtHooks, "pre-push"))
	if !strings.Contains(string(body), `exe='/opt/it'\''s/comebye'`) {
		t.Fatalf("hook script:\n%s", body)
	}
	if got := RepoHook(ctx, r.wt); got != filepath.Join(common, "pre-push") {
		t.Fatalf("repo hook = %q", got)
	}
	var out bytes.Buffer
	if err := RunRepoHook(ctx, r.wt, []string{"origin", "url"}, []byte("lines\n"), &out, &out); err != nil || out.String() != "repo-hook origin url\nlines\n" {
		t.Fatalf("repo hook ran: %q, %v", out.String(), err)
	}
	// A repository core.hooksPath (relative: from the worktree's top) wins
	// over .git/hooks, but never over to ours.
	if err := os.MkdirAll(filepath.Join(r.wt, "githooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(r.wt, "githooks", "pre-push"), []byte("#!/bin/sh\nexit 3\n"), 0o755)
	run(t, r.primary, "config", "core.hooksPath", "githooks")
	if got := RepoHook(ctx, r.wt); got != filepath.Join(r.wt, "githooks", "pre-push") {
		t.Fatalf("repo hook with core.hooksPath = %q", got)
	}
	if err := RunRepoHook(ctx, r.wt, nil, nil, &out, &out); err == nil {
		t.Fatal("a failing repo hook passed")
	}
	if !Installed(ctx, r.wt) {
		t.Fatal("a repository core.hooksPath displaced the worktree's")
	}
	run(t, r.primary, "config", "--unset", "core.hooksPath")

	if err := Uninstall(ctx, r.wt); err != nil {
		t.Fatal(err)
	}
	if Installed(ctx, r.wt) {
		t.Fatal("still installed")
	}
	if _, err := os.Stat(wtHooks); !os.IsNotExist(err) {
		t.Fatalf("hook dir left: %v", err)
	}
	if got := run(t, r.wt, "rev-parse", "--path-format=absolute", "--git-path", "hooks"); got != common {
		t.Fatalf("after uninstall the worktree's hooks = %s", got)
	}
}

// With the hook in place, git really runs it for a push from the worktree
// and not for one from the primary checkout; its refusal stops the push.
func TestGitRunsTheHookOnlyInTheWorktree(t *testing.T) {
	r := newRepo(t)
	ctx := context.Background()
	// A stand-in comebye that logs and refuses everything.
	log := filepath.Join(t.TempDir(), "calls")
	fake := filepath.Join(t.TempDir(), "comebye")
	os.WriteFile(fake, []byte("#!/bin/sh\necho \"$@\" >> "+shellQuote(log)+"\necho refused by test >&2\nexit 1\n"), 0o755)
	if err := Install(ctx, r.wt, fake); err != nil {
		t.Fatal(err)
	}
	run(t, r.wt, "commit", "-q", "--allow-empty", "-m", "work 2")
	cmd := exec.Command("git", "-C", r.wt, "push", "-q", "origin", "work")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "refused by test") {
		t.Fatalf("push from the worktree went through the hook? %v\n%s", err, out)
	}
	calls, _ := os.ReadFile(log)
	if !strings.HasPrefix(string(calls), "pushhook pre-push origin ") {
		t.Fatalf("hook called with %q", calls)
	}
	run(t, r.primary, "commit", "-q", "--allow-empty", "-m", "main 2")
	run(t, r.primary, "push", "-q", "origin", "main")
	if after, _ := os.ReadFile(log); string(after) != string(calls) {
		t.Fatalf("the primary checkout's push ran the hook: %q", after)
	}
}
