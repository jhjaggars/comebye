// Package pushhook checks a worker's pushes where they happen: a pre-push
// hook in the worktrees the hub creates.
//
// The hook refuses three pushes: a forced update (one that is not a
// fast-forward of what the remote has), the delete of a branch that is not
// the worker's own, and a push to the default branch unless the worker's
// handoff is landing. It runs the repository's own pre-push hook first, so
// a repository's checks still run.
//
// It is installed per worktree: core.hooksPath in the worktree's own
// config.worktree (extensions.worktreeConfig), pointing at a directory in
// the worktree's git directory. The primary checkout and other worktrees
// keep the repository's hooks. Uninstall takes it out again.
//
// It is a guard against well-meaning mistakes, like the send guard: `git
// push --no-verify` skips it. The enforcement that cannot be skipped is
// branch protection on the remote (docs/setup.md).
package pushhook

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// HookDir is the directory, inside a worktree's git directory, that holds
// the hook; core.hooksPath names it.
const HookDir = "comebye-hooks"

// zeroSHA is git's all-zero object name (a delete, or a new ref): 40
// zeros for SHA-1, 64 for SHA-256.
func zeroSHA(s string) bool { return s != "" && strings.Trim(s, "0") == "" }

// Update is one line of a pre-push hook's standard input.
type Update struct {
	LocalRef, LocalSHA, RemoteRef, RemoteSHA string
}

// Delete: the push deletes RemoteRef.
func (u Update) Delete() bool { return zeroSHA(u.LocalSHA) }

// Create: RemoteRef is new on the remote.
func (u Update) Create() bool { return zeroSHA(u.RemoteSHA) }

// ParseUpdates reads a pre-push hook's standard input.
func ParseUpdates(r io.Reader) ([]Update, error) {
	var out []Update
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		if len(f) != 4 {
			return nil, fmt.Errorf("unexpected pre-push line %q", sc.Text())
		}
		out = append(out, Update{f[0], f[1], f[2], f[3]})
	}
	return out, sc.Err()
}

// Policy is what a push from one worktree may do.
type Policy struct {
	// Own are the branches the worker owns (short names): the worktree's
	// branch and its handoff's.
	Own []string
	// Default are the remote's default branch names (short); a push to one
	// is refused unless Landing.
	Default []string
	// Landing: the worktree's handoff is landing (the user OKed it).
	Landing bool
	// LandingUnknown: the hub could not be asked, so a push to the default
	// branch is refused with that reason.
	LandingUnknown string
}

// Refusal is one refused update and why.
type Refusal struct {
	Ref    string
	Reason string
}

func (r Refusal) String() string { return r.Ref + ": " + r.Reason }

// Check returns the updates the policy refuses (none: the push may go).
// dir is the worktree, whose object store tells a fast-forward from a
// forced update.
func Check(ctx context.Context, dir string, p Policy, ups []Update) []Refusal {
	var out []Refusal
	for _, u := range ups {
		branch, isBranch := strings.CutPrefix(u.RemoteRef, "refs/heads/")
		isDefault := isBranch && slices.Contains(p.Default, branch)
		switch {
		case u.Delete():
			switch {
			case isDefault:
				out = append(out, Refusal{u.RemoteRef, "deleting the default branch is never a worker's to do"})
			case !isBranch || !slices.Contains(p.Own, branch):
				out = append(out, Refusal{u.RemoteRef, "a worker deletes only its own branch (" + ownList(p.Own) + ")"})
			}
			continue
		case !u.Create() && !FastForward(ctx, dir, u.RemoteSHA, u.LocalSHA):
			out = append(out, Refusal{u.RemoteRef, "a forced update: it would drop commits the remote has. Never force-push: fetch, put your commits on top of the remote's (rebase or merge locally, on a new branch if it was already pushed), and push a fast-forward"})
			continue
		}
		if isDefault && !p.Landing {
			why := "a push to the default branch is only for a landing the user has OKed (the coordinator runs `comebye land`); push your own branch instead"
			if p.LandingUnknown != "" {
				why += " (could not tell whether this handoff is landing: " + p.LandingUnknown + ")"
			}
			out = append(out, Refusal{u.RemoteRef, why})
		}
	}
	return out
}

func ownList(own []string) string {
	if len(own) == 0 {
		return "none known"
	}
	return strings.Join(own, ", ")
}

// FastForward: new contains old, so moving a ref from old to new is a
// fast-forward. An old commit this repository does not have counts as not
// (git itself refuses that push without --force).
func FastForward(ctx context.Context, dir, old, new string) bool {
	if err := git(ctx, dir, "cat-file", "-e", old+"^{commit}").Run(); err != nil {
		return false
	}
	return git(ctx, dir, "merge-base", "--is-ancestor", old, new).Run() == nil
}

// DefaultBranches are the remote's default branch: what
// refs/remotes/<remote>/HEAD names, else main and master. remote may be a
// URL (a push to one names no remote).
func DefaultBranches(ctx context.Context, dir, remote string) []string {
	if remote != "" && !strings.ContainsAny(remote, ":/") {
		if out, err := git(ctx, dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/"+remote+"/HEAD").Output(); err == nil {
			if b, ok := strings.CutPrefix(strings.TrimSpace(string(out)), remote+"/"); ok && b != "" {
				return []string{b}
			}
		}
	}
	return []string{"main", "master"}
}

// CurrentBranch is the worktree's branch (short), "" when detached.
func CurrentBranch(ctx context.Context, dir string) string {
	out, err := git(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// Toplevel is the worktree's top directory.
func Toplevel(ctx context.Context, dir string) (string, error) {
	out, err := git(ctx, dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("not in a git worktree: %v", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// gitDirs are a worktree's own git directory and the repository's common
// one, both absolute.
func gitDirs(ctx context.Context, dir string) (own, common string, err error) {
	out, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir").Output()
	if err != nil {
		return "", "", fmt.Errorf("not in a git worktree: %v", err)
	}
	f := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(f) != 2 {
		return "", "", fmt.Errorf("unexpected git rev-parse answer %q", out)
	}
	return filepath.Clean(f[0]), filepath.Clean(f[1]), nil
}

// ErrPrimary: the directory is a repository's primary checkout, which
// the hook never goes into.
var ErrPrimary = errors.New("the primary checkout gets no push hook: only the worktrees the hub creates")

// script is the hook. It finds comebye where it was installed from, else on
// PATH, and hands it the push.
func script(exe string) string {
	return `#!/bin/sh
# comebye's pre-push hook, for this worktree only (core.hooksPath in its
# config.worktree). ` + "`comebye pushhook pre-push`" + ` runs the repository's
# own pre-push hook, then refuses a forced update, the delete of a branch
# that is not this worker's, and a push to the default branch unless the
# handoff is landing. With the host's push_hook setting off, it removes
# itself at the next push. By hand:
#   git config --worktree --unset core.hooksPath
exe=` + shellQuote(exe) + `
if [ ! -x "$exe" ]; then
	exe=$(command -v comebye) || {
		echo "comebye pre-push: comebye is not installed, so this push cannot be checked: refused. Remove the hook with: git config --worktree --unset core.hooksPath" >&2
		exit 1
	}
fi
exec "$exe" pushhook pre-push "$@"
`
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Install puts the hook into the linked worktree at dir. exe is the
// comebye binary the hook runs (falls back to PATH). Installing again
// rewrites the hook.
func Install(ctx context.Context, dir, exe string) error {
	own, common, err := gitDirs(ctx, dir)
	if err != nil {
		return err
	}
	if own == common {
		return ErrPrimary
	}
	hooks := filepath.Join(own, HookDir)
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(hooks, "pre-push"), []byte(script(exe)), 0o755); err != nil {
		return err
	}
	// extensions.worktreeConfig is repository-wide, but only makes git read
	// each worktree's own config.worktree too: the primary checkout has
	// none, so nothing changes for it.
	if err := gitRun(ctx, dir, "config", "extensions.worktreeConfig", "true"); err != nil {
		return err
	}
	return gitRun(ctx, dir, "config", "--worktree", "core.hooksPath", hooks)
}

// Installed: dir's worktree has the hook (its core.hooksPath is ours).
func Installed(ctx context.Context, dir string) bool {
	own, _, err := gitDirs(ctx, dir)
	if err != nil {
		return false
	}
	out, err := git(ctx, dir, "config", "--worktree", "--get", "core.hooksPath").Output()
	return err == nil && filepath.Clean(strings.TrimSpace(string(out))) == filepath.Join(own, HookDir)
}

// Uninstall takes the hook out of dir's worktree, if it is there.
func Uninstall(ctx context.Context, dir string) error {
	own, _, err := gitDirs(ctx, dir)
	if err != nil {
		return err
	}
	if Installed(ctx, dir) {
		if err := gitRun(ctx, dir, "config", "--worktree", "--unset", "core.hooksPath"); err != nil {
			return err
		}
	}
	return os.RemoveAll(filepath.Join(own, HookDir))
}

// RepoHook is the repository's own pre-push hook as seen from dir, leaving
// ours out: core.hooksPath from any config but the worktree's, else the
// common git directory's hooks. "" when there is none to run.
func RepoHook(ctx context.Context, dir string) string {
	own, common, err := gitDirs(ctx, dir)
	if err != nil {
		return ""
	}
	top, _ := Toplevel(ctx, dir)
	hooks := filepath.Join(common, "hooks")
	if out, err := git(ctx, dir, "config", "--show-scope", "--get-all", "core.hooksPath").Output(); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			scope, val, ok := strings.Cut(line, "\t")
			if !ok || scope == "worktree" || val == "" {
				continue
			}
			if rest, ok := strings.CutPrefix(val, "~/"); ok {
				if home, err := os.UserHomeDir(); err == nil {
					val = filepath.Join(home, rest)
				}
			}
			if !filepath.IsAbs(val) {
				val = filepath.Join(top, val)
			}
			hooks = val // the last one wins, as in git
		}
	}
	if filepath.Clean(hooks) == filepath.Join(own, HookDir) {
		return ""
	}
	p := filepath.Join(hooks, "pre-push")
	if fi, err := os.Stat(p); err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
		return ""
	}
	return p
}

// RunRepoHook runs the repository's own pre-push hook, if it has one, as
// git would: in the worktree's top directory, with the push's arguments
// and standard input. Its error is the hook's refusal.
func RunRepoHook(ctx context.Context, dir string, args []string, stdin []byte, stdout, stderr io.Writer) error {
	hook := RepoHook(ctx, dir)
	if hook == "" {
		return nil
	}
	top, err := Toplevel(ctx, dir)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, hook, args...)
	cmd.Dir = top
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd.Run()
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func git(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	// The hook runs under git, which sets GIT_DIR and friends for the
	// worktree being pushed from; the -C dir decides here instead.
	cmd.Env = cleanEnv(os.Environ())
	return cmd
}

func gitRun(ctx context.Context, dir string, args ...string) error {
	cmd := git(ctx, dir, args...)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return nil
}

func cleanEnv(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		switch k {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX":
			continue
		}
		out = append(out, kv)
	}
	return out
}
