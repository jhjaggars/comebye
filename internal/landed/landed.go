// Package landed answers one question for every part of comebye that needs
// it: is a branch's work in the base? It runs on the host that has the
// repository and returns yes, no or unknown, how it knows and what is
// missing.
//
// The proofs, in the order they are tried:
//
//   - same commits: `git cherry` matches every commit of the branch to one in
//     the base (merged, fast-forwarded, cherry-picked, rebased cleanly);
//   - same tree: the tip's tree is the tree of a recent commit of the base;
//   - same content: every file the branch changed has, in the base, exactly
//     the tip's content (a squash merge; works offline);
//   - merged PR: a merged pull request's head is the tip;
//   - rebased: each commit git cherry cannot match was rebased onto the base
//     (the same author, author date and subject, no newer than the land,
//     paired by git range-diff), and every merge on the branch is clean.
//
// Callers do not all trust the same proofs. Each one states which it
// accepts (Accept): marking a session finished accepts the same content,
// removing it does not. A proof a caller does not accept is not tried.
//
// Unknown always counts as no: Answer's zero value is Unknown, and only Yes
// lets a caller go on.
package landed

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Answer is whether the work is in the base.
type Answer int

const (
	Unknown Answer = iota // could not tell: counts as no
	No
	Yes
)

func (a Answer) String() string {
	switch a {
	case Yes:
		return "yes"
	case No:
		return "no"
	}
	return "unknown"
}

// How names the proof behind a Yes.
type How string

const (
	SameCommits How = "same_commits"
	SameTree    How = "same_tree"
	SameContent How = "same_content"
	MergedPR    How = "merged_pr"
	Rebased     How = "rebased"
)

// Accept is the proofs beyond the same commits a caller trusts. The same
// commits are always accepted.
type Accept struct {
	Tree    bool // the tip's tree is on the base
	Content bool // the branch's files are identical in the base
	PR      bool // a merged pull request's head is the tip
	Rebased bool // the commits were rebased onto the base
	// NoMerges: a merge commit the base lacks voids the same commits and
	// the rebase (instead of being checked for a clean merge): git cherry
	// does not look at merges, and a merge can carry a change of its own.
	NoMerges bool
}

// What each caller accepts. These keep the differences there were before
// this package on purpose: a removal trusts less than a mark.
var (
	// ForMarking: a session's worktree may be marked finished (and, on its
	// host, removed: worktreeChecks.Removable).
	ForMarking = Accept{Content: true, PR: true, Rebased: true}
	// ForRemoval: the hub removes a worktree by itself only on this proof,
	// against origin's default branch.
	ForRemoval = Accept{PR: true, Rebased: true}
	// ForRecord: the sweep takes the commits a landing recorded as the
	// branch's own only when they are on origin's default branch. Stricter
	// than a mark: no merged PR, which does not say what it merged into.
	ForRecord = Accept{Content: true, Rebased: true, NoMerges: true}
	// ForBranch: a session's remote branch may be deleted.
	ForBranch = Accept{Tree: true, Rebased: true, NoMerges: true}
	// ForLanding: an approved landing is on the base only when every
	// commit is.
	ForLanding = Accept{}
)

// Accepts reports whether v is a Yes on a proof a accepts.
func (a Accept) Accepts(v Verdict) bool {
	if v.Answer != Yes {
		return false
	}
	switch v.How {
	case SameCommits:
		return true
	case SameTree:
		return a.Tree
	case SameContent:
		return a.Content
	case MergedPR:
		return a.PR
	case Rebased:
		return a.Rebased
	}
	return false
}

// Pair is a branch commit and the base commit it landed as ("" when it
// was not found).
type Pair struct {
	SHA string `json:"sha"`
	As  string `json:"as,omitempty"`
}

// PR is a pull request as `gh pr list` reports it.
type PR struct {
	Number     int    `json:"number"`
	URL        string `json:"url"`
	HeadRefOid string `json:"headRefOid"`
}

// Git runs git in dir and returns its standard output without trailing
// line breaks.
type Git func(ctx context.Context, dir string, args ...string) (string, error)

// Checker runs the checks. Git is required; MergedPRs lists the merged
// pull requests from a branch (nil: no PR proof).
type Checker struct {
	Git       Git
	MergedPRs func(ctx context.Context, dir, branch string) ([]PR, error)
}

// Cherry is `git cherry base tip`: Missing are the "+" commits (no
// equivalent in the base), Equal the "-" ones, oldest first.
type Cherry struct {
	Missing, Equal []string
}

// Ask is one question.
type Ask struct {
	Dir      string // a checkout of the repository
	Base     string // the base as an unambiguous ref (refs/remotes/origin/main)
	BaseName string // the base as people read it (origin/main)
	Tip      string // the branch's tip commit
	Branch   string // the branch's name, for the PR proof
	Accept   Accept
	// Cherry is git cherry of Tip against Base when the caller ran it
	// already; nil: Check runs it.
	Cherry *Cherry
}

// Verdict is the answer and what it rests on.
type Verdict struct {
	Answer Answer
	How    How // the proof of a Yes
	// Missing are the commits git cherry could not match (also under a
	// Yes that rests on another proof); Equal the ones it matched.
	Missing, Equal []string
	// Merges counts the merge commits of the tip the base lacks; -1 when
	// not counted (only Accept.NoMerges counts them).
	Merges int
	Files  int    // SameContent: the files compared
	PR     int    // MergedPR: its number
	Pairs  []Pair // Rebased: each commit and the one it was rebased as
	// Why says what stopped an Unknown.
	Why string
}

// Check answers ask.
func (k Checker) Check(ctx context.Context, ask Ask) Verdict {
	v := Verdict{Merges: -1}
	if ask.Tip == "" || ask.Base == "" {
		v.Why = "nothing to compare"
		return v
	}
	ch := ask.Cherry
	if ch == nil {
		c, err := k.Cherry(ctx, ask.Dir, ask.Base, ask.Tip)
		if err != nil {
			v.Why = "could not compare with " + ask.BaseName
			return v
		}
		ch = &c
	}
	v.Missing, v.Equal = ch.Missing, ch.Equal
	a := ask.Accept
	if a.NoMerges {
		out, err := k.Git(ctx, ask.Dir, "rev-list", "--merges", "--count", ask.Base+".."+ask.Tip)
		n, perr := strconv.Atoi(strings.TrimSpace(out))
		if err != nil || perr != nil {
			v.Missing, v.Equal = nil, nil
			v.Why = "could not compare with " + ask.BaseName
			return v
		}
		v.Merges = n
	}
	yes := func(h How) Verdict { v.Answer, v.How = Yes, h; return v }
	if len(v.Missing) == 0 && v.Merges <= 0 {
		return yes(SameCommits)
	}
	if a.Tree && k.TreeOnBase(ctx, ask.Dir, ask.Base, ask.Tip) {
		return yes(SameTree)
	}
	if a.Content {
		if n, ok := k.contentInBase(ctx, ask.Dir, ask.Tip, ask.Base); ok {
			v.Files = n
			return yes(SameContent)
		}
	}
	if a.PR {
		if pr := k.mergedPRAtTip(ctx, ask.Dir, ask.Branch, ask.Tip); pr != nil {
			v.PR = pr.Number
			return yes(MergedPR)
		}
	}
	if a.Rebased && (!a.NoMerges || v.Merges == 0) {
		if pairs, ok := k.rebasedOnto(ctx, ask.Dir, ask.Base, ask.Tip); ok && (a.NoMerges || k.cleanMerges(ctx, ask.Dir, ask.Base, ask.Tip)) {
			v.Pairs = pairs
			return yes(Rebased)
		}
	}
	v.Answer = No
	return v
}

// Cherry runs `git cherry base tip`.
func (k Checker) Cherry(ctx context.Context, dir, base, tip string) (Cherry, error) {
	out, err := k.Git(ctx, dir, "cherry", "--end-of-options", base, tip)
	if err != nil {
		return Cherry{}, err
	}
	var c Cherry
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "+ "):
			c.Missing = append(c.Missing, l[2:])
		case strings.HasPrefix(l, "- "):
			c.Equal = append(c.Equal, l[2:])
		}
	}
	return c, nil
}

// maxTrees bounds how many base commits TreeOnBase looks at.
const maxTrees = 2000

// TreeOnBase reports whether the tip's tree is the tree of one of the last
// commits of base.
func (k Checker) TreeOnBase(ctx context.Context, dir, base, tip string) bool {
	tree, err := k.Git(ctx, dir, "rev-parse", tip+"^{tree}")
	if err != nil || tree == "" {
		return false
	}
	trees, err := k.Git(ctx, dir, "log", "--format=%T", "-n", strconv.Itoa(maxTrees), base)
	if err != nil {
		return false
	}
	for _, t := range strings.Fields(trees) {
		if t == tree {
			return true
		}
	}
	return false
}

// maxEquivFiles bounds the files one content check passes to git.
const maxEquivFiles = 1500

// contentInBase reports how many files the branch (tip) changed since its
// merge base with baseRef, and whether every one has the tip's content in
// baseRef (a deletion counts when baseRef lacks the file too).
func (k Checker) contentInBase(ctx context.Context, dir, tip, baseRef string) (files int, ok bool) {
	mb, err := k.Git(ctx, dir, "merge-base", "--end-of-options", baseRef, tip)
	if err != nil || mb == "" {
		return 0, false
	}
	out, err := k.Git(ctx, dir, "diff", "--name-only", "--no-renames", "-z", mb, tip, "--")
	if err != nil {
		return 0, false
	}
	var names []string
	for _, n := range strings.Split(out, "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 || len(names) > maxEquivFiles {
		return len(names), false
	}
	args := append([]string{"diff", "--quiet", "--no-renames", baseRef, tip, "--"}, names...)
	if _, err := k.Git(ctx, dir, args...); err != nil {
		return len(names), false
	}
	return len(names), true
}

// mergedPRAtTip finds a merged PR whose head is exactly tip.
func (k Checker) mergedPRAtTip(ctx context.Context, dir, branch, tip string) *PR {
	if branch == "" || tip == "" || k.MergedPRs == nil {
		return nil
	}
	prs, err := k.MergedPRs(ctx, dir, branch)
	if err != nil {
		return nil
	}
	for i := range prs {
		if strings.EqualFold(prs[i].HeadRefOid, tip) {
			return &prs[i]
		}
	}
	return nil
}

// maxRebased bounds the commits paired one by one.
const maxRebased = 20

// maxRebasedWindow bounds how many base commits are searched for the
// landed ones.
const maxRebasedWindow = 2000

// rangeDiffPairRe is range-diff's line for a pair of single commits: "1: abc = 1: def"
// or "1: abc ! 1: def".
var rangeDiffPairRe = regexp.MustCompile(`(?m)^\s*1:\s+[0-9a-f]+\s+([=!])\s+1:\s+[0-9a-f]+\s`)

type commitID struct {
	sha, key string // key: author email, author date, subject
	ct       int64  // committer date
}

// commitIDs reads the identity of each commit git log prints for args.
func (k Checker) commitIDs(ctx context.Context, dir string, args ...string) ([]commitID, bool) {
	out, err := k.Git(ctx, dir, append([]string{"log", "--date=raw", "--format=%H%x1f%ae%x1f%ad%x1f%ct%x1f%s"}, args...)...)
	if err != nil {
		return nil, false
	}
	var ids []commitID
	for _, l := range strings.Split(out, "\n") {
		if l == "" {
			continue
		}
		f := strings.Split(l, "\x1f")
		if len(f) != 5 {
			return nil, false
		}
		ct, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil {
			return nil, false
		}
		key := ""
		if f[1] != "" && strings.TrimSpace(f[4]) != "" {
			key = f[1] + "\x1f" + f[2] + "\x1f" + f[4]
		}
		ids = append(ids, commitID{sha: f[0], key: key, ct: ct})
	}
	return ids, true
}

// rebasedOnto pairs each commit of tip that git cherry cannot match to base
// with the one commit on base it was rebased as: the same author, author
// date and subject (a rebase keeps all three and nothing else does by
// chance), no newer than the land, and git range-diff pairs the two (= or
// !). Two branch commits never share one landed commit. ok is false when
// any of them has no such commit, or there are none.
func (k Checker) rebasedOnto(ctx context.Context, dir, base, tip string) (pairs []Pair, ok bool) {
	mb, err := k.Git(ctx, dir, "merge-base", "--end-of-options", base, tip)
	if err != nil || mb == "" {
		return nil, false
	}
	cherry, err := k.Git(ctx, dir, "cherry", "--end-of-options", base, tip, mb)
	if err != nil {
		return nil, false
	}
	var plus []string
	for _, l := range strings.Split(cherry, "\n") {
		if sha, ok := strings.CutPrefix(l, "+ "); ok {
			plus = append(plus, strings.TrimSpace(sha))
		}
	}
	if len(plus) == 0 || len(plus) > maxRebased {
		return nil, false
	}
	mine, ok := k.commitIDs(ctx, dir, append([]string{"--no-walk=unsorted", "--end-of-options"}, plus...)...)
	if !ok || len(mine) != len(plus) {
		return nil, false
	}
	// The recent commits of base, not only those since the merge base: a
	// branch that merged base after the land has its merge base past them.
	landed, ok := k.commitIDs(ctx, dir, "--no-merges", "-n", strconv.Itoa(maxRebasedWindow), "--end-of-options", base)
	if !ok {
		return nil, false
	}
	byKey := map[string][]commitID{}
	for _, c := range landed {
		if c.key != "" {
			byKey[c.key] = append(byKey[c.key], c)
		}
	}
	used := map[string]bool{}
	for _, c := range mine {
		got := byKey[c.key]
		if c.key == "" || len(got) != 1 || used[got[0].sha] || c.ct > got[0].ct {
			return nil, false
		}
		m := got[0]
		out, err := k.Git(ctx, dir, "range-diff", "--no-color", c.sha+"^!", m.sha+"^!")
		if err != nil || !rangeDiffPairRe.MatchString(out) {
			return nil, false
		}
		used[m.sha] = true
		pairs = append(pairs, Pair{SHA: c.sha, As: m.sha})
	}
	return pairs, true
}

// maxMergesChecked bounds the merge commits cleanMerges looks at.
const maxMergesChecked = 20

// cleanMerges: every merge commit of tip that base lacks is a plain merge, with
// nothing in it that its parents did not have (git show --remerge-diff prints
// nothing: no conflict resolved by hand, no change slipped in). Such a merge
// carries no work of its own. No merge at all is clean too.
func (k Checker) cleanMerges(ctx context.Context, dir, base, tip string) bool {
	out, err := k.Git(ctx, dir, "rev-list", "--merges", "--end-of-options", base+".."+tip)
	if err != nil {
		return false
	}
	merges := strings.Fields(out)
	if len(merges) > maxMergesChecked {
		return false
	}
	for _, m := range merges {
		d, err := k.Git(ctx, dir, "show", "--no-color", "--remerge-diff", "--format=", "--end-of-options", m)
		if err != nil || strings.TrimSpace(d) != "" {
			return false
		}
	}
	return true
}

// String is the verdict in a few words, for logs.
func (v Verdict) String() string {
	switch v.Answer {
	case Yes:
		return "yes (" + string(v.How) + ")"
	case No:
		return fmt.Sprintf("no (%d commits missing)", max(len(v.Missing), 1))
	}
	return "unknown (" + v.Why + ")"
}
