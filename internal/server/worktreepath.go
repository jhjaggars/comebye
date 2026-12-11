package server

import (
	"path/filepath"

	"github.com/jhjaggars/comebye/internal/wtpath"
)

// Worktree layouts (-worktree-layout); see the wtpath package.
const (
	// LayoutName is the default: worktrees under <root>/<repo>/<branch>.
	LayoutName = wtpath.Name
	// LayoutOrigin puts worktrees under <root>/<host>/<owner>/<repo>/
	// <branch>, from the primary checkout's origin URL.
	LayoutOrigin = wtpath.Origin
)

// worktreeDir is the directory a worker's worktree goes in, the one place
// the shape is decided: <root>/<repo>/<branch> with the default "name"
// layout, or <root>/<host>/<owner>/<repo>/<branch> with "origin", from the
// primary checkout's origin as normOrigin reads it (so the path and the
// project's identity cannot disagree). Without a usable origin (none, a
// local path, an ssh alias for a host, a nested owner such as a GitLab
// subgroup) "origin" falls back to the "name" shape.
func (s *Server) worktreeDir(repo, branch string) string {
	name := branchDirName(branch)
	if s.cfg.WorktreeLayout == LayoutOrigin {
		if host, owner, r, ok := wtpath.OriginDirs(gitOrigin(repo)); ok {
			return filepath.Join(s.worktreeRoot(), host, owner, r, name)
		}
	}
	return filepath.Join(s.worktreeRoot(), filepath.Base(repo), name)
}

// worktreeOfDir reports the repository and branch a directory in a
// worker's worktree holds, whichever layout made it (wtpath.Parse).
func worktreeOfDir(dir string) (repo, branch string, ok bool) {
	return wtpath.Parse(dir)
}
