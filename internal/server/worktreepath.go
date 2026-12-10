package server

import (
	"context"
	"path/filepath"
	"strings"
)

// Worktree layouts (-worktree-layout).
const (
	// LayoutName is the default: worktrees under <root>/<repo>/<branch>.
	LayoutName = "name"
	// LayoutOrigin puts worktrees under <root>/<host>/<owner>/<repo>/
	// <branch>, from the primary checkout's origin URL.
	LayoutOrigin = "origin"
)

// originPath splits a git origin URL into its host, owner and repository
// segments: git@host:path.git, ssh://host/path.git and https://host/path.git
// all count (user and port stripped, .git suffix dropped). It fails for
// anything else: a bare host, a local path.
func originPath(raw string) (host, owner, repo string, ok bool) {
	rest := strings.TrimSpace(raw)
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	} else if i := strings.Index(rest, ":"); i > 0 && !strings.Contains(rest[:i], "/") {
		// scp-like: [user@]host:path
		rest = rest[:i] + "/" + strings.TrimLeft(rest[i+1:], "/")
	}
	h, p, _ := strings.Cut(rest, "/")
	if at := strings.LastIndex(h, "@"); at >= 0 {
		h = h[at+1:]
	}
	if i := strings.Index(h, ":"); i >= 0 { // ssh://host:port/path
		h = h[:i]
	}
	h = strings.ToLower(h)
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	parts := strings.Split(p, "/")
	if h == "" || len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", "", false
	}
	return h, parts[0], parts[1], true
}

// worktreeDir is the directory a worker's worktree goes in, the one place
// the shape is decided: <root>/<repo>/<branch> with the default "name"
// layout, or <root>/<host>/<owner>/<repo>/<branch> with "origin", from the
// primary checkout's origin. Without a usable origin, "origin" falls back
// to the "name" shape.
func (s *Server) worktreeDir(ctx context.Context, repo, branch string) string {
	name := branchDirName(branch)
	if s.cfg.WorktreeLayout != LayoutOrigin {
		return filepath.Join(s.worktreeRoot(), filepath.Base(repo), name)
	}
	url, err := runGit(ctx, repo, "config", "--get", "remote.origin.url")
	if err == nil {
		if host, owner, r, ok := originPath(url); ok {
			return filepath.Join(s.worktreeRoot(), host, owner, r, name)
		}
	}
	return filepath.Join(s.worktreeRoot(), filepath.Base(repo), name)
}

// worktreeOfDir reports the repository and branch a directory under the
// default-named worktree root holds, per the layout: "name" paths are
// <...>/.worktrees/<repo>/<branch>[/<subdir>...] and "origin" paths
// <...>/.worktrees/<host>/<owner>/<repo>/<branch>[/<subdir>...]. Nothing
// matches a directory that is not under such a root, or is too shallow.
func worktreeOfDir(dir, layout string) (repo, branch string, ok bool) {
	i := strings.Index(strings.TrimRight(dir, "/"), "/.worktrees/")
	if i < 0 {
		return "", "", false
	}
	parts := strings.Split(dir[i+len("/.worktrees/"):], "/")
	n := 2 // name: <repo>/<branch>
	if layout == LayoutOrigin {
		n = 4 // origin: <host>/<owner>/<repo>/<branch>
	}
	if len(parts) < n || parts[n-2] == "" || parts[n-1] == "" {
		return "", "", false
	}
	return parts[n-2], parts[n-1], true
}
