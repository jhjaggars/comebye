// Package wtpath reads a worker's worktree path back into its repository
// and branch, whichever layout made it (issue 152). A host lays its
// workers' worktrees out by name, <root>/<repo>/<branch>, or by origin,
// <root>/<host>/<owner>/<repo>/<branch>. Every reader understands both,
// whatever its own host's setting: a hub reads its peers' paths without
// knowing their layout, and a host that switched layout still has older
// worktrees.
//
// Telling the shapes apart by the path alone is a heuristic: a path is
// origin-shaped when it has at least four segments under the worktree root
// and the first looks like a host name (it has a dot). Under the name
// layout, a repository with a dot in its name (foo.js) seen from two or
// more subdirectories down its worktree reads wrong. Git's own record of a
// worktree wins wherever it is known; the path is only the fallback.
package wtpath

import (
	"path/filepath"
	"strings"
)

// Layouts (-worktree-layout).
const (
	// Name is the default: <root>/<repo>/<branch>.
	Name = "name"
	// Origin is <root>/<host>/<owner>/<repo>/<branch>, from the repository's
	// origin URL.
	Origin = "origin"
)

// marker is the default worktree root's name, which every path reader keys
// on (a peer's root is not known to the hub).
const marker = "/.worktrees/"

// Parse reports the repository and branch directory a directory at or
// under a worker's worktree holds: <...>/.worktrees/<repo>/<branch>[/...]
// or <...>/.worktrees/<host>/<owner>/<repo>/<branch>[/...]. ok is false
// for a directory that is not under a .worktrees root, or is too shallow
// to name a worktree.
func Parse(dir string) (repo, branch string, ok bool) {
	dir = filepath.ToSlash(strings.TrimSpace(dir))
	i := strings.Index(dir, marker)
	if i < 0 {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(dir[i+len(marker):], "/"), "/")
	if len(parts) >= 4 && HostLike(parts[0]) && parts[1] != "" && parts[2] != "" && parts[3] != "" {
		return parts[2], parts[3], true
	}
	if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
		return parts[0], parts[1], true
	}
	return "", "", false
}

// HostLike: s looks like a forge's host name, lower-case letters, digits,
// dots and dashes with at least one dot inside it (github.com, git.example.org).
// A worktree directory is made origin-shaped only for such a host, so the
// readers can tell it apart.
func HostLike(s string) bool {
	if len(s) < 3 || len(s) > 253 || !strings.Contains(s, ".") || s[0] == '.' || s[len(s)-1] == '.' || s[0] == '-' || strings.Contains(s, "..") {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// OriginDirs splits a normalised origin (host/owner/repo, as the hub's
// origin.go makes it) into the three directories of the origin layout. It
// fails for anything else: no origin, a local path (file:...), a host that
// is not HostLike (an ssh alias such as "gh"), a nested owner such as a
// GitLab subgroup (host/group/sub/repo), or a segment that is not a plain
// directory name. A failure means the name layout is used.
func OriginDirs(norm string) (host, owner, repo string, ok bool) {
	if strings.HasPrefix(norm, "file:") {
		return "", "", "", false
	}
	parts := strings.Split(norm, "/")
	if len(parts) != 3 || !HostLike(parts[0]) {
		return "", "", "", false
	}
	for _, p := range parts[1:] {
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, "\\:\x00") || strings.HasPrefix(p, "-") {
			return "", "", "", false
		}
	}
	return parts[0], parts[1], parts[2], true
}
