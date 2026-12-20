package landed

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func run(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", err
	}
	return strings.TrimRight(out.String(), "\r\n"), nil
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// repo is a repository with a 40-line f.txt on main and a branch w at main.
// The lines all differ: with equal ones a diff can place an edit at more than
// one line, and whether two nearby edits then merge depends on git's version.
func repo(t *testing.T) string {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.com",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@example.com", "GIT_CONFIG_GLOBAL": os.DevNull, "GIT_CONFIG_NOSYSTEM": "1"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	var lines []string
	for i := 1; i <= 40; i++ {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	os.WriteFile(filepath.Join(dir, "f.txt"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "base")
	git(t, dir, "branch", "w")
	return dir
}

// edit sets line n of f.txt on the checked-out branch and commits it.
func edit(t *testing.T, dir string, n int, text string) string {
	t.Helper()
	p := filepath.Join(dir, "f.txt")
	b, _ := os.ReadFile(p)
	ls := strings.Split(string(b), "\n")
	ls[n-1] = text
	os.WriteFile(p, []byte(strings.Join(ls, "\n")), 0o644)
	git(t, dir, "commit", "-q", "-am", text)
	return git(t, dir, "rev-parse", "HEAD")
}

var all = Accept{Tree: true, Content: true, PR: true, Rebased: true}

func TestCheck(t *testing.T) {
	ctx := context.Background()
	k := Checker{Git: run}
	ask := func(dir string, a Accept) Verdict {
		return k.Check(ctx, Ask{Dir: dir, Base: "main", BaseName: "main", Tip: git(t, dir, "rev-parse", "w"), Branch: "w", Accept: a})
	}

	t.Run("not landed", func(t *testing.T) {
		dir := repo(t)
		git(t, dir, "checkout", "-q", "w")
		edit(t, dir, 3, "mine")
		v := ask(dir, all)
		if v.Answer != No || len(v.Missing) != 1 {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("cherry-picked: same commits", func(t *testing.T) {
		dir := repo(t)
		git(t, dir, "checkout", "-q", "w")
		edit(t, dir, 3, "mine")
		git(t, dir, "checkout", "-q", "main")
		edit(t, dir, 38, "theirs")
		git(t, dir, "cherry-pick", "w")
		v := ask(dir, ForLanding)
		if v.Answer != Yes || v.How != SameCommits || len(v.Equal) != 1 || !ForLanding.Accepts(v) {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("squashed: same content, only for a mark", func(t *testing.T) {
		dir := repo(t)
		git(t, dir, "checkout", "-q", "w")
		edit(t, dir, 3, "one")
		edit(t, dir, 4, "two")
		git(t, dir, "checkout", "-q", "main")
		os.WriteFile(filepath.Join(dir, "g.txt"), []byte("theirs\n"), 0o644)
		git(t, dir, "add", "g.txt")
		git(t, dir, "commit", "-q", "-m", "theirs")
		git(t, dir, "merge", "-q", "--squash", "w")
		git(t, dir, "commit", "-q", "-m", "squash")
		v := ask(dir, ForMarking)
		if v.Answer != Yes || v.How != SameContent || v.Files != 1 {
			t.Fatalf("mark: %+v", v)
		}
		if ForRemoval.Accepts(v) || ForLanding.Accepts(v) || ForBranch.Accepts(v) {
			t.Fatal("same content counted beyond a mark")
		}
		if v := ask(dir, ForRemoval); v.Answer != No || len(v.Missing) != 2 {
			t.Fatalf("removal: %+v", v)
		}
	})
	t.Run("same tree", func(t *testing.T) {
		dir := repo(t)
		git(t, dir, "checkout", "-q", "w")
		edit(t, dir, 3, "one")
		edit(t, dir, 3, "two")
		git(t, dir, "checkout", "-q", "main")
		git(t, dir, "merge", "-q", "--squash", "w")
		git(t, dir, "commit", "-q", "-m", "squash")
		if v := ask(dir, ForBranch); v.Answer != Yes || v.How != SameTree {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("merged PR", func(t *testing.T) {
		dir := repo(t)
		git(t, dir, "checkout", "-q", "w")
		edit(t, dir, 3, "one")
		tip := git(t, dir, "rev-parse", "HEAD")
		git(t, dir, "checkout", "-q", "main")
		edit(t, dir, 3, "changed since")
		pk := Checker{Git: run, MergedPRs: func(context.Context, string, string) ([]PR, error) {
			return []PR{{Number: 3, HeadRefOid: "0000000000000000000000000000000000000000"}, {Number: 9, HeadRefOid: tip}}, nil
		}}
		v := pk.Check(ctx, Ask{Dir: dir, Base: "main", BaseName: "main", Tip: tip, Branch: "w", Accept: ForRemoval})
		if v.Answer != Yes || v.How != MergedPR || v.PR != 9 {
			t.Fatalf("%+v", v)
		}
		// No gh: no proof, not an error.
		if v := k.Check(ctx, Ask{Dir: dir, Base: "main", BaseName: "main", Tip: tip, Branch: "w", Accept: ForRemoval}); v.Answer != No {
			t.Fatalf("no gh: %+v", v)
		}
	})
	t.Run("rebased with a conflict", func(t *testing.T) {
		dir := repo(t)
		git(t, dir, "checkout", "-q", "w")
		old := edit(t, dir, 3, "mine")
		git(t, dir, "checkout", "-q", "main")
		edit(t, dir, 5, "theirs, near mine")
		git(t, dir, "checkout", "-q", "w")
		t.Setenv("GIT_COMMITTER_DATE", time.Now().Add(time.Minute).Format(time.RFC3339))
		git(t, dir, "rebase", "-q", "main")
		git(t, dir, "checkout", "-q", "main")
		git(t, dir, "merge", "-q", "--ff-only", "w")
		git(t, dir, "branch", "-f", "w", old)
		v := ask(dir, ForBranch)
		if v.Answer != Yes || v.How != Rebased || len(v.Pairs) != 1 || v.Pairs[0].SHA != old {
			t.Fatalf("%+v", v)
		}
		if v := ask(dir, ForLanding); v.Answer != No {
			t.Fatalf("landing: %+v", v)
		}
	})
	t.Run("a merge voids the same commits only where asked", func(t *testing.T) {
		dir := repo(t)
		git(t, dir, "checkout", "-q", "main")
		edit(t, dir, 30, "theirs")
		git(t, dir, "checkout", "-q", "w")
		edit(t, dir, 3, "mine")
		git(t, dir, "merge", "-q", "--no-edit", "main")
		git(t, dir, "checkout", "-q", "main")
		git(t, dir, "merge", "-q", "--ff-only", "w")
		git(t, dir, "reset", "-q", "--hard", "HEAD^2")
		git(t, dir, "cherry-pick", "w^1")
		if v := ask(dir, ForLanding); v.Answer != Yes || v.How != SameCommits || v.Merges != -1 {
			t.Fatalf("landing: %+v", v)
		}
		if v := ask(dir, Accept{NoMerges: true}); v.Answer != No || v.Merges != 1 {
			t.Fatalf("no merges: %+v", v)
		}
	})
	t.Run("unknown", func(t *testing.T) {
		dir := repo(t)
		for _, a := range []Ask{
			{Dir: dir, Base: "main", BaseName: "main"},
			{Dir: dir, Base: "nosuch", BaseName: "nosuch", Tip: "w"},
			{Dir: filepath.Join(dir, "missing"), Base: "main", BaseName: "main", Tip: "w"},
		} {
			v := k.Check(ctx, a)
			if v.Answer != Unknown || v.Why == "" || all.Accepts(v) {
				t.Fatalf("%+v: %+v", a, v)
			}
		}
	})
}

func TestAcceptsOnlyYes(t *testing.T) {
	var zero Verdict
	if zero.Answer != Unknown || all.Accepts(zero) {
		t.Fatal("the zero verdict is not an unknown that counts as no")
	}
	for _, h := range []How{SameCommits, SameTree, SameContent, MergedPR, Rebased} {
		if all.Accepts(Verdict{Answer: No, How: h}) || all.Accepts(Verdict{Answer: Unknown, How: h}) {
			t.Fatalf("%s: a no or unknown was accepted", h)
		}
		if !all.Accepts(Verdict{Answer: Yes, How: h}) {
			t.Fatalf("%s: not accepted by all", h)
		}
	}
	if !ForLanding.Accepts(Verdict{Answer: Yes, How: SameCommits}) || ForLanding.Accepts(Verdict{Answer: Yes, How: "something new"}) {
		t.Fatal("landing")
	}
}
