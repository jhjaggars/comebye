package server

// The "has it landed" code as it was before internal/landed (slice S1),
// kept word for word under a legacy prefix so landed_diff_test.go can run
// the old and the new answers over the same repositories. Delete it with
// the old rules (slice S4).

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// legacyMaxEquivFiles bounds the files one content check passes to git.
const legacyMaxEquivFiles = 1500

// legacyMaxSuperseded bounds the pre-rebase commits paired one by one.
const legacyMaxSuperseded = 20

// legacyMaxSupersededWindow bounds how many base commits are searched for the landed ones.
const legacyMaxSupersededWindow = 2000

// legacyMaxMergesChecked bounds the merge commits legacyCleanMerges looks at.
const legacyMaxMergesChecked = 20

// legacyRangeDiffPairRe is range-diff's line for a pair of single commits: "1: abc = 1: def"
// or "1: abc ! 1: def".
var legacyRangeDiffPairRe = regexp.MustCompile(`(?m)^\s*1:\s+[0-9a-f]+\s+([=!])\s+1:\s+[0-9a-f]+\s`)

type legacyCommitID struct {
	sha, key string // key: author email, author date, subject
	ct       int64  // committer date
}

// legacyCheckWorktree runs the checks for the checkout at path (resolved), on
// branch (default: its current branch) against base (default: the
// repository's default branch; origin's copy of the base counts too, so a
// branch merged upstream but not pulled yet is merged). It fetches origin
// first — a squash merge is only recognized when the remote-tracking ref
// actually holds the squash — and takes the count, and BaseUsed, from
// whichever of the two bases sees fewer commits: the local branch when it
// is ahead, origin's copy when it is fresher.
func legacyCheckWorktree(ctx context.Context, path, branch, base string) worktreeChecks {
	c := worktreeChecks{Path: path, Unmerged: -1}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		return c
	}
	top, gitDir, common, err := gitDirs(ctx, path)
	if err != nil || top != path {
		return c
	}
	c.Exists = true
	c.Primary = gitDir == common
	c.Repo = filepath.Dir(common)
	c.InProgress = inProgress(gitDir)
	head, _ := runGit(ctx, path, "symbolic-ref", "--quiet", "--short", "HEAD")
	if head == "" && c.InProgress == "rebase" {
		head = rebasingBranch(gitDir)
	}
	if branch == "" {
		branch = head
	}
	c.Branch = branch
	out, err := runGit(ctx, path, "status", "--porcelain")
	if err != nil {
		c.Error = err.Error()
		return c
	}
	if out != "" {
		c.Dirty = true
		c.DirtyFiles = strings.Count(out, "\n") + 1
	}
	tip := branch
	if tip == "" || !refExists(ctx, path, "refs/heads/"+tip) {
		tip = "HEAD"
	} else {
		tip = "refs/heads/" + tip
	}
	c.Tip, _ = runGit(ctx, path, "rev-parse", "--verify", "--quiet", "--end-of-options", tip+"^{commit}")
	if base == "" || !refExists(ctx, path, base) {
		base = defaultBranch(ctx, path)
	}
	if base == "" || !refExists(ctx, path, base) {
		c.Error = "no base branch to compare with"
		return c
	}
	c.BaseUsed = base
	c.baseRef = base
	fetchOrigin(ctx, path)
	best := legacyCompareToBase(ctx, path, tip, base)
	if best.n >= 0 {
		c.Unmerged, c.BaseUsed, c.baseRef = best.n, best.name, best.ref
		c.Landed = best.landed
		if best.n > 0 {
			c.Equivalent = legacyEquivalence(ctx, path, branch, c.Tip, best.ref, best.name)
		}
	}
	logs := []string{"HEAD"} // the worktree's own HEAD reflog
	if strings.HasPrefix(tip, "refs/heads/") {
		logs = append(logs, tip)
	}
	c.OwnCommits = ownCommits(ctx, path, c.Tip, logs, c.Landed)
	return c
}

// legacyCheckOrigin fills c.Origin.
func legacyCheckOrigin(ctx context.Context, c *worktreeChecks) {
	o := &originCheck{Unmerged: -1, Records: true}
	c.Origin = o
	if c.Tip == "" {
		o.Why = "the branch's tip is unknown"
		return
	}
	res := fetchOrigin(ctx, c.Path)
	switch {
	case res.NoRepo:
		o.Why = "the repository has no origin"
		return
	case !res.Fetched:
		o.Why = "origin could not be fetched"
		if res.Reason != "" {
			o.Why += " (" + res.Reason + ")"
		}
		return
	}
	o.Fetched = true
	def := defaultBranch(ctx, c.Path)
	if def == "" || !refExists(ctx, c.Path, "refs/remotes/origin/"+def) {
		o.Why = "origin has no default branch to compare with"
		return
	}
	ref := "refs/remotes/origin/" + def
	out, err := runGit(ctx, c.Path, "cherry", "--end-of-options", ref, c.Tip)
	if err != nil {
		o.Why = "could not compare with origin/" + def
		return
	}
	o.Ref, o.Unmerged = "origin/"+def, 0
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "+ ") {
			o.Unmerged++
		}
	}
	if o.Unmerged > 0 {
		if pr := legacyMergedPRAtTip(ctx, c.Path, c.Branch, c.Tip); pr != nil {
			o.MergedPR = pr.Number
		} else {
			o.Rebased = legacyRebasedProof(ctx, c.Path, ref, o.Ref, c.Tip)
		}
	}
}

// legacyCheckBranch is checkStaleBranch for a branch that is the session's own, or
// (listed) one it listed as its own.
func legacyCheckBranch(ctx context.Context, dir, branch, own string, listed, del bool) staleBranchResult {
	refuse := func(why string) staleBranchResult { return staleBranchResult{State: staleRefused, Why: why} }
	unknown := func(why string) staleBranchResult { return staleBranchResult{State: staleUnknown, Why: why} }
	switch {
	case !validBranch(branch):
		return refuse("not a branch name")
	case protectedBranches[branch]:
		return refuse("a default branch is never deleted")
	case own == "" || (branch != own && !listed):
		if del || own == "" {
			return refuse("not the session's own branch")
		}
		// Somebody else's branch is never deleted, but whether origin
		// still has it is a fact the hub may look at.
		return remotePresence(ctx, dir, branch)
	}
	res := fetchOrigin(ctx, dir)
	switch {
	case res.NoRepo:
		return unknown("the repository has no origin")
	case !res.Fetched:
		return unknown("origin could not be fetched")
	}
	def := defaultBranch(ctx, dir)
	if def == "" || !refExists(ctx, dir, "refs/remotes/origin/"+def) {
		return unknown("origin has no default branch to compare with")
	}
	if branch == def {
		return refuse("a default branch is never deleted")
	}
	base := "refs/remotes/origin/" + def
	out, err := runGit(ctx, dir, "ls-remote", "--heads", "--exit-code", "origin", "refs/heads/"+branch)
	switch {
	case err != nil && strings.Contains(err.Error(), "exit status 2"):
		return staleBranchResult{State: staleAbsent, Why: "origin does not have it"}
	case err != nil:
		return unknown("could not ask origin: " + clip(err.Error(), 120))
	}
	tip, _, _ := strings.Cut(strings.TrimSpace(out), "\t")
	if !shaOnlyRe.MatchString(tip) {
		return unknown("origin's answer was not a commit")
	}
	r := staleBranchResult{Tip: tip, Ref: "origin/" + def}
	if _, err := runGit(ctx, dir, "cat-file", "-e", tip+"^{commit}"); err != nil {
		return unknown("its tip " + short(tip) + " is not in the local copy of the repository")
	}
	cherry, err := runGit(ctx, dir, "cherry", "--end-of-options", base, tip)
	if err != nil {
		return unknown("could not compare with " + r.Ref)
	}
	for _, l := range strings.Split(cherry, "\n") {
		if strings.HasPrefix(l, "+ ") {
			r.Ahead++
		}
	}
	merges, err := runGit(ctx, dir, "rev-list", "--merges", "--count", base+".."+tip)
	if err != nil {
		return unknown("could not compare with " + r.Ref)
	}
	switch {
	case r.Ahead == 0 && strings.TrimSpace(merges) == "0":
		r.Proof = "every commit has an equal in " + r.Ref + " (git cherry)"
	case legacyTreeOnBase(ctx, dir, base, tip):
		r.Proof = "its tree is identical to a commit on " + r.Ref
	case strings.TrimSpace(merges) == "0" && legacySupersededOn(ctx, dir, base, tip, &r):
		// r.Proof and r.Superseded say which commits replaced it.
	default:
		r.State = staleNotInMain
		r.Why = fmt.Sprintf("%d %s not in %s", max(r.Ahead, 1), plural(max(r.Ahead, 1), "commit is", "commits are"), r.Ref)
		return r
	}
	prs, err := ghOpenPRs(ctx, dir, branch)
	switch {
	case err != nil:
		r.State, r.Why, r.Proof = staleUnknown, "could not ask GitHub whether a pull request is open: "+clip(err.Error(), 120), ""
		return r
	case len(prs) > 0:
		r.State, r.PR, r.Why, r.Proof = staleOpenPR, prs[0].Number, fmt.Sprintf("pull request #%d from it is open", prs[0].Number), ""
		return r
	}
	r.State = staleInMain
	if del {
		// A local ref keeps the commits on this host first (git gc never
		// collects them), so the branch can be pushed back from it.
		bk, err := backupRef(ctx, dir, branch, tip)
		if err != nil {
			r.State, r.Why = staleUnknown, "no backup ref could be kept, so the branch was not deleted: "+clip(err.Error(), 160)
			return r
		}
		r.Backup = bk
		// A lease on the tip just checked: a branch that moved since is kept.
		if _, err := runGit(ctx, dir, "push", "--no-verify", "--force-with-lease=refs/heads/"+branch+":"+tip, "origin", ":refs/heads/"+branch); err != nil {
			r.State, r.Why = staleUnknown, "the delete was refused: "+clip(err.Error(), 160)
			return r
		}
		r.Deleted = true
	}
	return r
}

// legacyCompareToBase runs git cherry of tip against the local base and
// origin's copy of it and keeps whichever sees fewer unmerged commits
// (the local one on a tie). Commits git cherry marks equivalent under
// another SHA are looked up in the winning base for their landed SHA.
func legacyCompareToBase(ctx context.Context, dir, tip, base string) baseCmp {
	best := baseCmp{n: -1}
	originN := -1
	var eq []string
	for _, b := range []string{base, "refs/remotes/origin/" + base} {
		if b != base && !refExists(ctx, dir, b) {
			continue
		}
		out, err := runGit(ctx, dir, "cherry", "--end-of-options", b, tip)
		if err != nil {
			continue
		}
		var plus, minus []string
		for _, l := range strings.Split(out, "\n") {
			switch {
			case strings.HasPrefix(l, "+ "):
				plus = append(plus, l[2:])
			case strings.HasPrefix(l, "- "):
				minus = append(minus, l[2:])
			}
		}
		if b != base {
			originN = len(plus)
		}
		if best.n < 0 || len(plus) < best.n {
			best = baseCmp{n: len(plus), name: b, ref: b, plus: plus}
			if r, ok := strings.CutPrefix(b, "refs/remotes/"); ok {
				best.name = r
			}
			eq = minus
		}
	}
	if best.n >= 0 && len(eq) > 0 {
		best.landed = findLanded(ctx, dir, best.ref, tip, eq)
	}
	best.origin = originN
	return best
}

// legacyEquivalence says why a branch with commits unknown to the base has
// nothing the base lacks ("" when it cannot be shown).
func legacyEquivalence(ctx context.Context, dir, branch, tip, baseRef, baseName string) string {
	if tip == "" || baseRef == "" {
		return ""
	}
	if n, ok := legacyContentInBase(ctx, dir, tip, baseRef); ok {
		return fmt.Sprintf("its changes to %d %s are identical in %s (squash-merged or rebased)", n, plural(n, "file", "files"), baseName)
	}
	if pr := legacyMergedPRAtTip(ctx, dir, branch, tip); pr != nil {
		return fmt.Sprintf("merged as PR #%d (its head is this branch's tip)", pr.Number)
	}
	return legacyRebasedProof(ctx, dir, baseRef, baseName, tip)
}

// legacyContentInBase reports how many files the branch (tip) changed since its
// merge base with baseRef, and whether every one has the tip's content in
// baseRef (a deletion counts when baseRef lacks the file too).
func legacyContentInBase(ctx context.Context, dir, tip, baseRef string) (files int, ok bool) {
	mb, err := runGit(ctx, dir, "merge-base", "--end-of-options", baseRef, tip)
	if err != nil || mb == "" {
		return 0, false
	}
	out, err := runGit(ctx, dir, "diff", "--name-only", "--no-renames", "-z", mb, tip, "--")
	if err != nil {
		return 0, false
	}
	var names []string
	for _, n := range strings.Split(out, "\x00") {
		if n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 || len(names) > legacyMaxEquivFiles {
		return len(names), false
	}
	args := append([]string{"diff", "--quiet", "--no-renames", baseRef, tip, "--"}, names...)
	if _, err := runGit(ctx, dir, args...); err != nil {
		return len(names), false
	}
	return len(names), true
}

// legacyMergedPRAtTip finds a merged PR whose head is exactly tip.
func legacyMergedPRAtTip(ctx context.Context, dir, branch, tip string) *ghPR {
	if branch == "" || tip == "" {
		return nil
	}
	prs, err := ghMergedPRs(ctx, dir, branch)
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

// legacyRebasedProof says how a session's own commits that git cherry cannot match
// to base are in it anyway: each was rebased onto base (legacyRebasedOnto) and every
// merge on the branch is clean. "" when that is not shown.
func legacyRebasedProof(ctx context.Context, dir, base, baseName, tip string) string {
	if tip == "" || base == "" {
		return ""
	}
	pairs, ok := legacyRebasedOnto(ctx, dir, base, tip)
	if !ok || !legacyCleanMerges(ctx, dir, base, tip) {
		return ""
	}
	return fmt.Sprintf("%s %s rebased onto %s: %s (same author, author date and subject; git range-diff pairs them)",
		itoa(len(pairs)), plural(len(pairs), "commit was", "commits were"), baseName, rebasedText(pairs))
}

// legacyRebasedOnto pairs each commit of tip that git cherry cannot match to base
// with the one commit on base it was rebased as (the rule above); ok is false
// when any of them has no such commit, or there are none.
func legacyRebasedOnto(ctx context.Context, dir, base, tip string) (pairs []landedCommit, ok bool) {
	mb, err := runGit(ctx, dir, "merge-base", "--end-of-options", base, tip)
	if err != nil || mb == "" {
		return nil, false
	}
	cherry, err := runGit(ctx, dir, "cherry", "--end-of-options", base, tip, mb)
	if err != nil {
		return nil, false
	}
	var plus []string
	for _, l := range strings.Split(cherry, "\n") {
		if sha, ok := strings.CutPrefix(l, "+ "); ok {
			plus = append(plus, strings.TrimSpace(sha))
		}
	}
	if len(plus) == 0 || len(plus) > legacyMaxSuperseded {
		return nil, false
	}
	mine, ok := legacyCommitIDs(ctx, dir, append([]string{"--no-walk=unsorted", "--end-of-options"}, plus...)...)
	if !ok || len(mine) != len(plus) {
		return nil, false
	}
	// The recent commits of base, not only those since the merge base: a
	// branch that merged base after the land has its merge base past them.
	landed, ok := legacyCommitIDs(ctx, dir, "--no-merges", "-n", strconv.Itoa(legacyMaxSupersededWindow), "--end-of-options", base)
	if !ok {
		return nil, false
	}
	byKey := map[string][]legacyCommitID{}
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
		out, err := runGit(ctx, dir, "range-diff", "--no-color", c.sha+"^!", m.sha+"^!")
		if err != nil || !legacyRangeDiffPairRe.MatchString(out) {
			return nil, false
		}
		used[m.sha] = true
		pairs = append(pairs, landedCommit{SHA: c.sha, As: m.sha})
	}
	return pairs, true
}

// legacyCleanMerges: every merge commit of tip that base lacks is a plain merge, with
// nothing in it that its parents did not have (git show --remerge-diff prints
// nothing: no conflict resolved by hand, no change slipped in). Such a merge
// carries no work of its own. No merge at all is clean too.
func legacyCleanMerges(ctx context.Context, dir, base, tip string) bool {
	out, err := runGit(ctx, dir, "rev-list", "--merges", "--end-of-options", base+".."+tip)
	if err != nil {
		return false
	}
	merges := strings.Fields(out)
	if len(merges) > legacyMaxMergesChecked {
		return false
	}
	for _, m := range merges {
		d, err := runGit(ctx, dir, "show", "--no-color", "--remerge-diff", "--format=", "--end-of-options", m)
		if err != nil || strings.TrimSpace(d) != "" {
			return false
		}
	}
	return true
}

// legacyCommitIDs reads the identity of each commit git log prints for args.
func legacyCommitIDs(ctx context.Context, dir string, args ...string) ([]legacyCommitID, bool) {
	out, err := runGit(ctx, dir, append([]string{"log", "--date=raw", "--format=%H%x1f%ae%x1f%ad%x1f%ct%x1f%s"}, args...)...)
	if err != nil {
		return nil, false
	}
	var ids []legacyCommitID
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
		ids = append(ids, legacyCommitID{sha: f[0], key: key, ct: ct})
	}
	return ids, true
}

// legacyTreeOnBase: the tip's tree is the tree of one of the last commits of base.
func legacyTreeOnBase(ctx context.Context, dir, base, tip string) bool {
	tree, err := runGit(ctx, dir, "rev-parse", tip+"^{tree}")
	if err != nil || tree == "" {
		return false
	}
	trees, err := runGit(ctx, dir, "log", "--format=%T", "-n", "2000", base)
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

// legacySupersededOn reports whether every commit of tip that git cherry cannot match
// to base was rebased as a commit on base (see above), and fills r's Proof and
// Superseded when so.
func legacySupersededOn(ctx context.Context, dir, base, tip string, r *staleBranchResult) bool {
	pairs, ok := legacyRebasedOnto(ctx, dir, base, tip)
	if !ok {
		return false
	}
	r.Superseded = pairs
	r.Proof = fmt.Sprintf("it is superseded by its rebase on %s: %s (same author, author date and subject, no newer than the land; git range-diff pairs them)",
		r.Ref, rebasedText(pairs))
	return true
}
