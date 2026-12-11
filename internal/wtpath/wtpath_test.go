package wtpath

import "testing"

func TestParseBothShapes(t *testing.T) {
	type rb struct {
		repo, branch string
		ok           bool
	}
	for _, c := range []struct {
		dir  string
		want rb
	}{
		// name: <root>/<repo>/<branch>
		{"/home/u/.worktrees/proj/fix-a", rb{"proj", "fix-a", true}},
		{"/home/u/.worktrees/proj/fix-a/", rb{"proj", "fix-a", true}},
		{"/home/u/.worktrees/proj/fix-a/sub", rb{"proj", "fix-a", true}},
		{"/home/u/.worktrees/proj/fix-a/sub/deeper/still", rb{"proj", "fix-a", true}},
		{"/home/u/.worktrees/foo.js/fix-a", rb{"foo.js", "fix-a", true}},
		{"/home/u/.worktrees/Some.Repo/fix-a/sub/x", rb{"Some.Repo", "fix-a", true}}, // not host-like: upper case
		// origin: <root>/<host>/<owner>/<repo>/<branch>
		{"/home/u/.worktrees/github.com/acme/widget/fix-a", rb{"widget", "fix-a", true}},
		{"/home/u/.worktrees/github.com/acme/widget/fix-a/", rb{"widget", "fix-a", true}},
		{"/home/u/.worktrees/github.com/acme/widget/fix-a/sub", rb{"widget", "fix-a", true}},
		{"/home/u/.worktrees/git.example.org/team/svc/fix-a/sub/x", rb{"svc", "fix-a", true}},
		// the origin layout's own directories read as the name shape
		{"/home/u/.worktrees/github.com/acme/widget", rb{"github.com", "acme", true}},
		{"/home/u/.worktrees/github.com/acme", rb{"github.com", "acme", true}},
		// not a worktree
		{"/home/u/.worktrees/github.com", rb{}},
		{"/home/u/.worktrees/proj", rb{}},
		{"/home/u/.worktrees", rb{}},
		{"/home/u/.worktrees/", rb{}},
		{"/home/u/code/proj", rb{}},
		{"", rb{}},
	} {
		repo, branch, ok := Parse(c.dir)
		if got := (rb{repo, branch, ok}); got != c.want {
			t.Errorf("Parse(%q) = %+v, want %+v", c.dir, got, c.want)
		}
	}
}

func TestHostLike(t *testing.T) {
	for s, want := range map[string]bool{
		"github.com": true, "git.example.org": true, "a-b.c": true, "10.0.0.1": true,
		"proj": false, "gh": false, "localhost": false, "": false, ".com": false, "com.": false,
		"a..b": false, "GitHub.com": false, "-x.com": false, "x_y.com": false, "[::1]": false,
	} {
		if got := HostLike(s); got != want {
			t.Errorf("HostLike(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestOriginDirs(t *testing.T) {
	type d struct {
		host, owner, repo string
		ok                bool
	}
	for in, want := range map[string]d{
		"github.com/acme/widget":       {"github.com", "acme", "widget", true},
		"github.com/acme":              {},
		"github.com/a/b/c":             {}, // nested owner: the name layout
		"gh/acme/widget":               {}, // an ssh alias
		"file:/srv/git/widget":         {},
		"none":                         {},
		"":                             {},
		"github.com/../widget":         {},
		"github.com/acme/-x":           {},
		"github.com//widget":           {},
		"github.com/acme/widget.d":     {"github.com", "acme", "widget.d", true},
		"git.example.org/team/svc-api": {"git.example.org", "team", "svc-api", true},
	} {
		h, o, r, ok := OriginDirs(in)
		if got := (d{h, o, r, ok}); got != want {
			t.Errorf("OriginDirs(%q) = %+v, want %+v", in, got, want)
		}
	}
}
