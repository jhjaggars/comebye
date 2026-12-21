// Package worktree makes, finds, lists and removes the git worktrees
// workers run in, and reads a directory's repository and branch, all with
// git itself. herdr only opens a plain workspace in a worktree that is
// already there (issue 166).
package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/wtpath"
)

// Git runs git in dir with args and answers its standard output without
// trailing line breaks, or an error carrying git's message. The server
// passes its own runner (which notices a damaged repository); Exec is the
// plain one.
type Git func(ctx context.Context, dir string, args ...string) (string, error)

// Exec runs git with prompts and optional locks off, so it never waits on
// a terminal or takes the index lock from an agent working in the checkout.
func Exec(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 300 {
			msg = msg[:300]
		}
		if msg == "" {
			return "", fmt.Errorf("git %s: %w", args[0], err)
		}
		return "", fmt.Errorf("git %s: %s", args[0], msg)
	}
	return strings.TrimRight(out.String(), "\r\n"), nil
}

// Worktree is one checkout of a repository, as git worktree list says.
type Worktree struct {
	Path string
	// Branch is the short name of the branch checked out ("" when
	// detached or bare).
	Branch string
	Head   string
	// Linked: not the repository's primary checkout (git lists that first).
	Linked   bool
	Bare     bool
	Detached bool
	Prunable bool
	Locked   bool
}

// List lists the worktrees of the repository containing dir, the primary
// checkout first.
func (g Git) List(ctx context.Context, dir string) ([]Worktree, error) {
	out, err := g(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseList(out), nil
}

// parseList reads git worktree list --porcelain.
func parseList(out string) []Worktree {
	var wts []Worktree
	var cur *Worktree
	for _, line := range strings.Split(out, "\n") {
		key, val, _ := strings.Cut(line, " ")
		if key == "worktree" {
			wts = append(wts, Worktree{Path: filepath.Clean(val), Linked: len(wts) > 0})
			cur = &wts[len(wts)-1]
			continue
		}
		if cur == nil {
			continue
		}
		switch key {
		case "HEAD":
			cur.Head = val
		case "branch":
			cur.Branch = strings.TrimPrefix(val, "refs/heads/")
		case "bare":
			cur.Bare = true
		case "detached":
			cur.Detached = true
		case "prunable":
			cur.Prunable = true
		case "locked":
			cur.Locked = true
		}
	}
	return wts
}

// Error is a worktree comebye will not use or make; Code is the API's
// error code.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Find picks a worker's worktree from wts: with hint (the path of the
// worktree a worker already has), the one at that path, whatever branch it
// is on; else the one on branch, or the one at path. nil: none.
func Find(wts []Worktree, branch, path, hint string) *Worktree {
	for i, wt := range wts {
		if hint != "" {
			if samePath(wt.Path, hint) {
				return &wts[i]
			}
			continue
		}
		if wt.Branch == branch || samePath(wt.Path, path) {
			return &wts[i]
		}
	}
	return nil
}

// samePath compares two paths, symlinks resolved when both exist.
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// Reuse says whether a worker may work in the existing worktree wt that
// Find picked for branch, and on which branch: a worker found by its path
// (hinted) that renamed its branch keeps the new name, when valid says
// comebye can manage it. A primary checkout, or a worktree on another
// branch, is refused.
func Reuse(wt Worktree, branch string, hinted bool, valid func(string) bool) (string, error) {
	if hinted && wt.Linked && wt.Branch != "" && wt.Branch != branch {
		// The worker renamed its branch: it is the same worker.
		if !valid(wt.Branch) {
			return "", &Error{"path_taken", wt.Path + " is on branch " + wt.Branch + ", which comebye cannot manage"}
		}
		branch = wt.Branch
	}
	switch {
	case !wt.Linked:
		return "", &Error{"branch_in_primary", "branch " + branch + " is checked out in the primary checkout; a worker needs its own branch"}
	case wt.Branch != branch:
		return "", &Error{"path_taken", wt.Path + " is a worktree for another branch"}
	}
	return branch, nil
}

// ErrPathExists is Add's answer when something is already at the path.
var ErrPathExists = errors.New("the path exists")

// Add makes a worktree of repo at path: on the existing branch when start
// is "", else on a new branch of that name at start. A path that exists
// already (a directory, a file, a dangling link) is refused with
// ErrPathExists and left alone.
func (g Git) Add(ctx context.Context, repo, path, branch, start string) error {
	if _, err := os.Lstat(path); err == nil {
		return ErrPathExists
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var err error
	if start == "" {
		_, err = g(ctx, repo, "worktree", "add", "--", path, branch)
	} else {
		_, err = g(ctx, repo, "worktree", "add", "--no-track", "-b", branch, "--", path, start)
	}
	return err
}

// Remove removes a linked worktree; without force git refuses a dirty one.
// The branch stays.
func (g Git) Remove(ctx context.Context, repo, path string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	_, err := g(ctx, repo, append(args, "--end-of-options", path)...)
	return err
}

// Info is the checkout a directory is in.
type Info struct {
	// Top is the checkout's top level, RepoRoot the primary checkout's (the
	// directory holding the shared .git), RepoName its base name.
	Top      string
	RepoRoot string
	RepoName string
	// Linked: Top is a linked worktree, not the primary checkout.
	Linked bool
	// Branch is the branch checked out, "" when detached.
	Branch string
}

// Of reads the checkout dir is in from git; an error when dir is not in
// one (or is inside a .git directory).
func (g Git) Of(ctx context.Context, dir string) (Info, error) {
	out, err := g(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		return Info{}, err
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 3 || lines[0] == "" {
		return Info{}, errors.New("not in a git checkout")
	}
	for i, l := range lines {
		if p, err := filepath.EvalSymlinks(l); err == nil {
			lines[i] = p
		}
	}
	top, gitDir, common := lines[0], lines[1], lines[2]
	root := common
	if filepath.Base(common) == ".git" {
		root = filepath.Dir(common)
	}
	in := Info{Top: top, RepoRoot: root, RepoName: strings.TrimSuffix(filepath.Base(root), ".git"), Linked: gitDir != common}
	if b, err := g(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		in.Branch = b
	}
	return in, nil
}

// Layouts (-worktree-layout); see the wtpath package.
const (
	// LayoutName puts worktrees at <root>/<repo>/<branch> (the default).
	LayoutName = wtpath.Name
	// LayoutOrigin puts them at <root>/<host>/<owner>/<repo>/<branch>, from
	// the primary checkout's origin.
	LayoutOrigin = wtpath.Origin
)

// BranchDir is a branch's worktree directory name: slashes become '-'.
func BranchDir(branch string) string { return strings.ReplaceAll(branch, "/", "-") }

// Dir is where a worker's worktree for branch goes: <root>/<repo>/<branch>
// with the "name" layout, or <root>/<host>/<owner>/<repo>/<branch> with
// "origin", from origin (the primary checkout's origin URL as the server
// normalises it). Without a usable origin (none, a local path, a nested
// owner) "origin" falls back to the "name" shape.
func Dir(root, layout, repo, origin, branch string) string {
	name := BranchDir(branch)
	if layout == LayoutOrigin {
		if host, owner, r, ok := wtpath.OriginDirs(origin); ok {
			return filepath.Join(root, host, owner, r, name)
		}
	}
	return filepath.Join(root, filepath.Base(repo), name)
}
