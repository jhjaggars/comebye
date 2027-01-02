package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/jhjaggars/comebye/internal/gitfetch"
	"github.com/jhjaggars/comebye/internal/landed"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/repoconf"
	"github.com/jhjaggars/comebye/internal/worktree"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Git, for workers: comebye runs read-only git commands (rev-parse,
// status, rev-list, cherry, symbolic-ref, log, diff) in checkouts inside
// the launch roots or the worktree root, plus `git fetch`, which writes no
// working tree and no local branch, only remote-tracking refs, so a merge
// check sees origin as it is rather than as it was at this host's last
// fetch. Comebye writes elsewhere only on a removal (the user's, or the
// hub's own: autoremove.go, sweepclean.go): `git worktree remove` without
// --force, which git itself refuses for a dirty worktree, and then
// `git branch -D` of its local branch, which Removable has proven is in the
// base (worker.go). A stale remote branch whose every commit is in
// origin's default branch is deleted with a lease, after keeping its tip
// under refs/comebye/backup/ (stalebranch.go). Only a removal the user
// confirmed as a discard aborts an in-progress rebase or merge, removes the
// worktree with --force and deletes an unmerged branch.

// gitTimeout bounds one git command.
const gitTimeout = 20 * time.Second

// runGit runs git in dir and returns its stdout without trailing line
// breaks (leading spaces are kept: they are meaningful in porcelain
// status and --stat output). Prompts and optional locks are off, so it
// never waits on a terminal or takes the index lock away from an agent
// working in the checkout.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitIn(ctx, dir, "", args...)
}

// runGitIn is runGit with text on git's standard input (git patch-id).
func runGitIn(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0", "LC_ALL=C")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if err := cmd.Run(); err != nil {
		if h := gitHealth; h != nil && gitfetch.IsDamage(errb.String()) {
			if common, cerr := gitfetch.CommonDir(context.Background(), dir); cerr == nil {
				h.GitFailed(common, errb.String())
			}
		}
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

// branchRe is a conservative subset of git's branch names: ASCII letters,
// digits, '.', '_', '-' and '/', starting with a letter or digit. validBranch
// adds git's other rules (check-ref-format) on top.
var branchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)

// validBranch reports whether b is a branch name workers may use.
func validBranch(b string) bool {
	if !branchRe.MatchString(b) || b == "HEAD" || strings.Contains(b, "..") || strings.Contains(b, "//") ||
		strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".") {
		return false
	}
	for _, part := range strings.Split(b, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") || strings.HasPrefix(part, "-") {
			return false
		}
	}
	return true
}

// gitRefFormatOK asks git itself (check-ref-format), for the rules the
// regexp does not spell out.
func gitRefFormatOK(ctx context.Context, b string) bool {
	_, err := runGit(ctx, os.TempDir(), "check-ref-format", "refs/heads/"+b)
	return err == nil
}

// branchDirName is a branch's worktree directory name: slashes become '-'
// (the last segment of every worktree layout; see worktreepath.go).
func branchDirName(b string) string { return worktree.BranchDir(b) }

// gitDirs returns a checkout's top level, git dir and common dir, all
// absolute with symlinks resolved.
func gitDirs(ctx context.Context, dir string) (top, gitDir, common string, err error) {
	out, err := runGit(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		return "", "", "", err
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 3 {
		return "", "", "", errors.New("unexpected git rev-parse output")
	}
	for i, l := range lines {
		if p, err := filepath.EvalSymlinks(l); err == nil {
			lines[i] = p
		}
	}
	return lines[0], lines[1], lines[2], nil
}

// primaryCheckout reports whether dir is the top level of a repository's
// primary (not linked) checkout.
func primaryCheckout(ctx context.Context, dir string) bool {
	top, gitDir, common, err := gitDirs(ctx, dir)
	return err == nil && top == dir && gitDir == common
}

// refExists reports whether ref names a commit in the repository at dir.
func refExists(ctx context.Context, dir, ref string) bool {
	if ref == "" || strings.HasPrefix(ref, "-") {
		return false
	}
	_, err := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
	return err == nil
}

// branchExists reports whether the local branch b exists.
func branchExists(ctx context.Context, dir, b string) bool {
	_, err := runGit(ctx, dir, "show-ref", "--verify", "--quiet", "refs/heads/"+b)
	return err == nil
}

// defaultBranch is the repository's default branch: origin's HEAD when
// known, else main or master if present, else the primary checkout's
// current branch.
func defaultBranch(ctx context.Context, dir string) string {
	if out, err := runGit(ctx, dir, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil {
		if b, ok := strings.CutPrefix(out, "origin/"); ok && branchExists(ctx, dir, b) {
			return b
		}
	}
	for _, b := range []string{"main", "master"} {
		if branchExists(ctx, dir, b) {
			return b
		}
	}
	_, _, common, err := gitDirs(ctx, dir)
	if err == nil {
		if out, err := runGit(ctx, filepath.Dir(common), "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
			return out
		}
	}
	return ""
}

// defaultBranchFast reads a primary checkout's default branch from its .git
// directory without running git (for listing many repositories): origin's
// HEAD, else main or master, else HEAD's branch.
func defaultBranchFast(repo string) string {
	gd := filepath.Join(repo, ".git")
	readRef := func(name string) string {
		b, err := os.ReadFile(filepath.Join(gd, name))
		if err != nil {
			return ""
		}
		s, _ := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: ")
		return s
	}
	packed, _ := os.ReadFile(filepath.Join(gd, "packed-refs"))
	has := func(ref string) bool {
		if _, err := os.Stat(filepath.Join(gd, ref)); err == nil {
			return true
		}
		return bytes.Contains(packed, []byte(" "+ref+"\n"))
	}
	if r, ok := strings.CutPrefix(readRef("refs/remotes/origin/HEAD"), "refs/remotes/origin/"); ok && has("refs/heads/"+r) {
		return r
	}
	for _, b := range []string{"main", "master"} {
		if has("refs/heads/" + b) {
			return b
		}
	}
	if r, ok := strings.CutPrefix(readRef("HEAD"), "refs/heads/"); ok {
		return r
	}
	return ""
}

// worktreeChecks are the safety checks before a worker's worktree is
// removed: it must be clean and have nothing its base lacks.
type worktreeChecks struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
	// Primary: the path is a repository's primary checkout, which is never
	// removed.
	Primary bool   `json:"primary"`
	Branch  string `json:"branch,omitempty"`
	Dirty   bool   `json:"dirty"`
	// DirtyFiles counts `git status --porcelain` lines (untracked included).
	DirtyFiles int `json:"dirty_files"`
	// Unmerged counts the branch's commits with no equivalent in the base
	// (git cherry), -1 when unknown.
	Unmerged int `json:"unmerged_commits"`
	// BaseUsed names the base the Unmerged count was taken against: the
	// base branch, or origin's fresher copy of it ("origin/<base>").
	BaseUsed string `json:"base_used,omitempty"`
	// baseRef is BaseUsed as an unambiguous ref ("refs/remotes/..." for
	// origin's copy): the ref the git commands run against. Not
	// serialized; it travels with the checks in-process only.
	baseRef string
	Repo    string `json:"repo,omitempty"` // the primary checkout
	// Landed lists the branch's commits that are in the base under another
	// SHA (a cherry-pick, a rebase, a squash of one commit: same patch-id),
	// with the base commit they landed as where it was found.
	Landed []landedCommit `json:"landed,omitempty"`
	// Equivalent says why a branch whose commits git cherry could not match
	// still has nothing the base lacks (a squash merge: its files are
	// identical in the base, or a merged PR's head is its tip). Unmerged
	// still counts the commits; "" when not shown (see equivalence).
	Equivalent string `json:"equivalent,omitempty"`
	// How is the proof (from internal/landed) that nothing of the branch is
	// missing from the base: same_commits when Unmerged is 0, else the proof
	// Equivalent words. "" when there is none, or from a host before it.
	How landed.How `json:"landed_how,omitempty"`
	// OwnCommits counts the branch's own commits that are still on it:
	// commits the worker made (its branch's and its worktree's reflogs
	// say so: a commit, a cherry-pick, a rebase's picks) and commits that
	// landed under another SHA (Landed). A branch whose every commit is in
	// the base is merged only when it has one or more of its own (issue
	// #154): an empty branch is not merged work, it follows the idle clock.
	// nil: not counted (no reflog to read, or a host from before the count).
	OwnCommits *int `json:"own_commits,omitempty"`
	// Gone: the worktree does not exist, so the checks fell back to the
	// repository: Records names what was checked (the branch if it is
	// still there, commits the ledger recorded); none means nothing of the
	// worker's exists outside the base.
	Gone    bool     `json:"gone,omitempty"`
	Records []string `json:"records,omitempty"`
	// RepoMissing says why a gone worktree could not be checked against a
	// repository (the recorded one no longer exists); RepoNote says the
	// repository was not the recorded one but found beside the worktree.
	RepoMissing string `json:"repo_missing,omitempty"`
	RepoNote    string `json:"repo_note,omitempty"`
	// GoneInOrigin is, for a gone worktree with records, origin's copy of
	// the base ("origin/main") when every record has all its commits in it:
	// what an automatic removal trusts (a checkout's own main may hold
	// commits nobody pushed). "" when not, or not checked.
	GoneInOrigin string `json:"gone_in_origin,omitempty"`
	// Tip is the commit the checks looked at (the branch, else HEAD); a
	// discard is refused if it moved since the user reviewed it.
	Tip string `json:"tip,omitempty"`
	// OffHead: the worktree's HEAD holds commits that are neither on the
	// branch the checks looked at nor in the default branch. Everything
	// above is counted from that branch, so it says nothing about them. nil:
	// none, or a host from before this field.
	OffHead *offHead `json:"off_head,omitempty"`
	// InProgress names an unfinished git operation in the worktree:
	// rebase, merge, cherry-pick, revert or bisect.
	InProgress string `json:"in_progress,omitempty"`
	Error      string `json:"error,omitempty"`
	// Detail is filled in for an inspection (checks?detail=1).
	Detail *worktreeDetail `json:"detail,omitempty"`
	// CI is the CI state of the commit asked for (checks?ci=SHA).
	CI *ledger.CI `json:"ci,omitempty"`
	// Revert answers checks?reverts=SHA,...: whether each named commit has
	// a revert commit on the base (nil: not asked, or a host too old).
	Revert *revertFact `json:"revert,omitempty"`
	// Verified answers checks?verify=SHA,...: where each named commit is.
	Verified []commitFact `json:"verified,omitempty"`
	// Origin answers checks?origin=1: the strict comparison with origin's
	// default branch that an automatic removal relies on (see autoremove.go).
	Origin *originCheck `json:"origin,omitempty"`
	// InDefault answers checks?landed=SHA,...: "origin/<default>" when each
	// named commit and the branch's tip are on it after a fetch that worked;
	// "" when not shown (also from a host before it).
	InDefault string `json:"in_default,omitempty"`
	// LandCmd answers checks?landcmd=1: the repository's land check, read
	// from .comebye.toml on origin's copy of the base ("" when unset or
	// unreadable); LandCmdErr says why a land_check there was not usable.
	LandCmd    string `json:"land_cmd,omitempty"`
	LandCmdErr string `json:"land_cmd_error,omitempty"`
}

// landCmdOf reads land_check from .comebye.toml on origin/<base> in the
// checkout at dir. A missing file or key is "" with no error; a key that is
// there but unusable is "" with the reason.
func landCmdOf(ctx context.Context, dir, base string) (cmd, why string) {
	if base == "" || !validBranch(base) {
		return "", ""
	}
	ref := "refs/remotes/origin/" + base
	if !refExists(ctx, dir, ref) {
		return "", ""
	}
	data, err := runGit(ctx, dir, "show", ref+":"+repoconf.File)
	if err != nil {
		return "", "" // no file on the base
	}
	cmd, err = repoconf.LandCheck([]byte(data))
	if err != nil {
		return "", err.Error()
	}
	return cmd, ""
}

// worktreeDetail is what a coordinator inspects before proposing to keep
// or discard a worker's work.
type worktreeDetail struct {
	// Status is `git status --porcelain`, at most maxDetailLines lines.
	Status []string `json:"status"`
	// Commits are the branch's commits with no equivalent in the base
	// (git cherry -v), oldest first, at most maxDetailLines.
	Commits []commitInfo `json:"commits"`
	// DiffStat is `git diff --stat` of the branch against its merge base
	// with the base branch.
	DiffStat string `json:"diff_stat,omitempty"`
	// Upstream is the branch's upstream ("" when none); Unpushed counts
	// the branch's commits that are neither in the base nor on any
	// remote-tracking branch: work that exists only here (-1 when unknown).
	Upstream string `json:"upstream,omitempty"`
	Unpushed int    `json:"unpushed"`
	// Diff (checks?diff=1): the branch's committed changes against the
	// merge base, then the uncommitted changes (git diff HEAD), each
	// capped at maxDiffBytes.
	Diff          string `json:"diff,omitempty"`
	WorkDiff      string `json:"work_diff,omitempty"`
	DiffTruncated bool   `json:"diff_truncated,omitempty"`
	// plusSHAs are the unmerged commits' full SHAs (all of them, not just
	// the first maxDetailLines).
	plusSHAs []string
}

// landedCommit is a branch commit whose change is in the base: As is the
// base commit with the same patch-id ("" when it was not found, e.g. it is
// older than the window searched).
type landedCommit struct {
	SHA string `json:"sha"`
	As  string `json:"as,omitempty"`
}

// landedPairs are internal/landed's pairs as landedCommits.
func landedPairs(ps []landed.Pair) []landedCommit {
	var out []landedCommit
	for _, p := range ps {
		out = append(out, landedCommit{SHA: p.SHA, As: p.As})
	}
	return out
}

// landedText says where landed commits went: "landed on main as 64c1774".
func landedText(base string, l []landedCommit) string {
	var as []string
	for _, x := range l {
		if x.As != "" {
			as = append(as, x.As[:min(7, len(x.As))])
		}
	}
	if len(as) == 0 {
		return fmt.Sprintf("landed on %s under other SHAs", base)
	}
	return fmt.Sprintf("landed on %s as %s", base, strings.Join(as, ", "))
}

type commitInfo struct {
	SHA     string `json:"sha"`
	Subject string `json:"subject"`
}

// originCheck compares a branch with origin's copy of the repository's
// default branch only, after a fetch that worked: not with the local branch
// (a checkout's own main may be stale or hold commits nobody pushed).
type originCheck struct {
	// Ref is "origin/<default>"; "" when it could not be compared.
	Ref string `json:"ref,omitempty"`
	// Fetched: a fetch of origin succeeded, so Ref is as fresh as origin.
	Fetched bool `json:"fetched"`
	// Unmerged counts the branch's commits with no equivalent in Ref
	// (git cherry), -1 when unknown. MergedPR is the number of a merged pull
	// request whose head is the branch's tip (0: none or not asked).
	Unmerged int `json:"unmerged_commits"`
	MergedPR int `json:"merged_pr,omitempty"`
	// Rebased says how the commits git cherry could not match are in Ref
	// anyway: each was rebased onto it, and every merge on the branch is clean
	// (rebasedProof). "" when not shown.
	Rebased string `json:"rebased,omitempty"`
	// Why says what stopped the comparison.
	Why string `json:"why,omitempty"`
	// Records: this host leaves a park record when asked to (a removal with
	// record_park); an older host does not, and the hub then removes nothing
	// by itself there.
	Records bool `json:"records,omitempty"`
}

// inDefault is c.InDefault for the recorded commits shas. The local default
// branch does not count, and anything that cannot be read is not proof.
func inDefault(ctx context.Context, c *worktreeChecks, shas []string) string {
	if c.Tip == "" || !fetchOrigin(ctx, c.Path).Fetched {
		return ""
	}
	def := defaultBranch(ctx, c.Path)
	ref := "refs/remotes/origin/" + def
	if def == "" || !refExists(ctx, c.Path, ref) {
		return ""
	}
	for _, sha := range append([]string{c.Tip}, shas...) {
		full, err := runGit(ctx, c.Path, "rev-parse", "--verify", "--quiet", "--end-of-options", sha+"^{commit}")
		if err != nil || full == "" {
			return ""
		}
		v := landedGit.Check(ctx, landed.Ask{Dir: c.Path, Base: ref, BaseName: "origin/" + def, Tip: full, Accept: landed.ForRecord})
		if !landed.ForRecord.Accepts(v) {
			return ""
		}
	}
	return "origin/" + def
}

// checkOrigin fills c.Origin.
func checkOrigin(ctx context.Context, c *worktreeChecks) {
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
	v := landedGit.Check(ctx, landed.Ask{Dir: c.Path, Base: ref, BaseName: "origin/" + def, Tip: c.Tip, Branch: c.Branch, Accept: landed.ForRemoval})
	if v.Answer == landed.Unknown {
		o.Why = "could not compare with origin/" + def
		return
	}
	o.Ref, o.Unmerged = "origin/"+def, len(v.Missing)
	switch v.How {
	case landed.MergedPR:
		o.MergedPR = v.PR
	case landed.Rebased:
		o.Rebased = rebasedSentence(landedPairs(v.Pairs), o.Ref)
	}
}

const (
	maxDetailLines = 100
	maxDiffBytes   = 128 << 10
)

// Removable reports whether the worktree may be removed.
func (c worktreeChecks) Removable() (bool, string) {
	switch {
	case !c.Exists:
		return false, "the worktree does not exist"
	case c.Primary:
		return false, "it is the repository's primary checkout"
	case c.Error != "":
		return false, "the checks failed: " + c.Error
	case c.InProgress != "":
		return false, "a " + c.InProgress + " is in progress in it"
	case c.Dirty:
		return false, fmt.Sprintf("it has uncommitted changes (%d files)", c.DirtyFiles)
	case c.OffHead != nil:
		return false, c.OffHead.text()
	case landed.ForMarking.Accepts(c.work()):
		return true, ""
	case c.Unmerged != 0:
		if c.Unmerged < 0 {
			return false, "could not tell whether its branch is merged"
		}
		return false, fmt.Sprintf("its branch has %d commits not in %s", c.Unmerged, c.BaseUsed)
	}
	return true, ""
}

// work is the checks' answer to whether the branch's work is in the base,
// from the fields a peer sends: a host from before How says only that
// Equivalent holds, which is taken as the weakest proof (the same content),
// so it counts for no caller that trusts less than a mark.
func (c worktreeChecks) work() landed.Verdict {
	switch {
	case c.Unmerged < 0:
		return landed.Verdict{Answer: landed.Unknown, Merges: -1, Why: c.Error}
	case c.Unmerged == 0:
		return landed.Verdict{Answer: landed.Yes, How: landed.SameCommits, Merges: -1}
	case c.Equivalent == "":
		return landed.Verdict{Answer: landed.No, Merges: -1}
	}
	how := c.How
	if how == "" || how == landed.SameCommits {
		how = landed.SameContent
	}
	return landed.Verdict{Answer: landed.Yes, How: how, Merges: -1}
}

// fetchOrigin refreshes the repository's remote-tracking refs before a
// merge check: a fetch writes no working tree and no local branch, only
// refs/remotes and FETCH_HEAD. A failure does not fail the check: no origin,
// or offline, the checks run on the remote-tracking refs they already have.
//
// The checks of several worktrees of one repository share one fetch: they
// arrive together, and two fetches into one object store at once can leave a
// ref pointing at an object that never arrived, after which every fetch fails.
// A failure is logged at most once a day for each repository.
func fetchOrigin(ctx context.Context, path string) gitfetch.Result {
	return originFetcher.Fetch(ctx, path)
}

// originFetcher serves fetchOrigin. A fetch within fetchFresh counts for every
// check of that repository in the same round.
var originFetcher = &gitfetch.Fetcher{
	Fresh:    fetchFresh,
	LogEvery: 24 * time.Hour,
	Wait:     gitTimeout,
	Timeout:  gitfetch.DefaultTimeout,
	Logf:     log.Printf,
}

// gitHealth hears about git commands that find a damaged repository.
var gitHealth *gitfetch.Health

// RunRepoHealth checks the repositories this host's agents work in with a daily
// fsck, and records them so that the check goes on after the agents are gone.
func (s *Server) RunRepoHealth(ctx context.Context) {
	h := gitHealth
	if h == nil {
		return
	}
	commons := map[string]string{} // checkout -> common git directory
	known := func() []string {
		var out []string
		for _, a := range s.fleet.Agents() {
			if a.Host != "" && a.Host != s.fleet.LocalName() {
				continue
			}
			dir := a.CWD
			if a.Worktree != nil && a.Worktree.CheckoutPath != "" {
				dir = a.Worktree.CheckoutPath
			}
			if dir == "" {
				continue
			}
			c, ok := commons[dir]
			if !ok {
				cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
				c, _ = gitfetch.CommonDir(cctx, dir)
				cancel()
				commons[dir] = c
			}
			if c != "" {
				out = append(out, c)
			}
		}
		return out
	}
	h.Run(ctx, 10*time.Minute, known)
}

const fetchFresh = 30 * time.Second

// checkWorktree runs the checks for the checkout at path (resolved), on
// branch (default: its current branch) against base (default: the
// repository's default branch; origin's copy of the base counts too, so a
// branch merged upstream but not pulled yet is merged). It fetches origin
// first — a squash merge is only recognized when the remote-tracking ref
// actually holds the squash — and takes the count, and BaseUsed, from
// whichever of the two bases sees fewer commits: the local branch when it
// is ahead, origin's copy when it is fresher.
func checkWorktree(ctx context.Context, path, branch, base string) worktreeChecks {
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
	best := compareToBase(ctx, path, tip, base)
	if best.n >= 0 {
		c.Unmerged, c.BaseUsed, c.baseRef = best.n, best.name, best.ref
		c.Landed = best.landed
		if best.n == 0 {
			c.How = landed.SameCommits
		} else if v := markingVerdict(ctx, path, branch, c.Tip, best.ref, best.name, best.plus); landed.ForMarking.Accepts(v) {
			c.Equivalent, c.How = proofText(v, best.name), v.How
		}
	}
	logs := []string{"HEAD"} // the worktree's own HEAD reflog
	if strings.HasPrefix(tip, "refs/heads/") {
		logs = append(logs, tip)
	}
	c.OwnCommits = ownCommits(ctx, path, c.Tip, logs, c.Landed)
	if c.InProgress == "" { // an unfinished operation keeps the worktree anyway
		counted := c.Tip
		if tip == "HEAD" && head != branch {
			counted = "" // the recorded branch is not here: HEAD is another's
		}
		c.OffHead = checkOffHead(ctx, path, head, counted)
	}
	return c
}

// offHead is what a worktree has checked out beside the branch the checks
// counted from.
type offHead struct {
	// Branch is the branch HEAD is on; "" when it is detached.
	Branch string `json:"branch,omitempty"`
	// Commits counts those only HEAD leads to; -1: HEAD could not be compared.
	Commits int `json:"commits"`
	// Base is the default branch HEAD was compared with.
	Base string `json:"base,omitempty"`
}

// checkOffHead judges the worktree's HEAD (on branch head, "" detached) when
// it is not at, or behind, tip: the commit the checks counted from. The proof
// is the one a mark accepts, against the default branch. nil: nothing there
// that the checks of tip do not cover.
func checkOffHead(ctx context.Context, path, head, tip string) *offHead {
	o := &offHead{Branch: head, Commits: -1}
	sha, err := runGit(ctx, path, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if err != nil || sha == "" {
		return o
	}
	if sha == tip {
		return nil
	}
	if _, err := runGit(ctx, path, "merge-base", "--is-ancestor", sha, tip); err == nil {
		return nil
	}
	def := defaultBranch(ctx, path)
	if def == "" {
		return o
	}
	best := compareToBase(ctx, path, sha, def)
	if best.n < 0 {
		return o
	}
	o.Base = best.name
	if best.n == 0 || landed.ForMarking.Accepts(markingVerdict(ctx, path, head, sha, best.ref, best.name, best.plus)) {
		return nil
	}
	n := 0
	for _, p := range best.plus {
		if _, err := runGit(ctx, path, "merge-base", "--is-ancestor", p, tip); err != nil {
			n++ // not one of the branch's, which are counted already
		}
	}
	if n == 0 {
		return nil
	}
	o.Commits = n
	return o
}

// text says where the worktree is and what only it holds.
func (o *offHead) text() string {
	where := "on no branch (detached HEAD)"
	if o.Branch != "" {
		where = "on another branch, " + o.Branch
	}
	if o.Commits < 0 {
		return "the worktree is " + where + ", whose commits could not be compared with " + orDefault(o.Base, "the default branch")
	}
	return fmt.Sprintf("the worktree is %s, with %d %s only there (not in %s)", where, o.Commits, plural(o.Commits, "commit", "commits"), o.Base)
}

// maxOwnLooked bounds how many reflog commits are checked against the tip.
const maxOwnLooked = 200

// rebaseOnto reads a branch reflog's rebase end ("rebase (finish):
// refs/heads/x onto SHA"): the commits between SHA and the new tip are
// the branch's own, replayed.
var rebaseOnto = regexp.MustCompile(`^rebase(?: -[a-z]+)? \(finish\): refs/heads/\S+ onto ([0-9a-f]{40})$`)

// rebasePick reads a rebase replaying a commit in a HEAD reflog.
var rebasePick = regexp.MustCompile(`^rebase(?: -[a-z]+)? \((?:pick|reword|edit|squash|fixup|continue)\): `)

// ownMade says a reflog entry's message is a commit the checkout made:
// a commit (also amend, merge, initial), a cherry-pick, a revert, an am,
// or a rebase replaying a commit. A checkout, reset, pull or fast-forward
// moves the ref onto commits that are not its own.
func ownMade(msg string) bool {
	for _, p := range []string{"commit:", "commit (", "cherry-pick", "revert:", "am:"} {
		if strings.HasPrefix(msg, p) {
			return true
		}
	}
	return rebasePick.MatchString(msg)
}

// ownCommits counts the commits of the checkout at dir that are its own
// and still reachable from tip: the reflogs named (the worktree's HEAD,
// its branch) say which commits it made, and landed are its commits the
// base has under another SHA. nil when there is no reflog to read and
// nothing landed: the count is unknown, not zero.
func ownCommits(ctx context.Context, dir, tip string, logs []string, landed []landedCommit) *int {
	if tip == "" {
		return nil
	}
	own := map[string]bool{}
	var order []string
	add := func(sha string) {
		if len(sha) == 40 && !own[sha] {
			own[sha] = true
			order = append(order, sha)
		}
	}
	for _, l := range landed {
		add(l.SHA)
	}
	read := false
	for _, ref := range logs {
		out, err := runGit(ctx, dir, "reflog", "show", "--format=%H %gs", "--end-of-options", ref, "--")
		if err != nil || strings.TrimSpace(out) == "" {
			continue
		}
		read = true
		for _, line := range strings.Split(out, "\n") {
			sha, msg, _ := strings.Cut(line, " ")
			switch {
			case ownMade(msg):
				add(sha)
			case rebaseOnto.MatchString(msg):
				onto := rebaseOnto.FindStringSubmatch(msg)[1]
				if r, err := runGit(ctx, dir, "rev-list", "-n", strconv.Itoa(maxOwnLooked), "--end-of-options", onto+".."+sha); err == nil {
					for _, s := range strings.Fields(r) {
						add(s)
					}
				}
			}
		}
	}
	if !read && len(landed) == 0 {
		return nil
	}
	n := 0
	for i, sha := range order {
		if i >= maxOwnLooked {
			break
		}
		if _, err := runGit(ctx, dir, "merge-base", "--is-ancestor", sha, tip); err == nil {
			n++
		}
	}
	return &n
}

// baseCmp is a branch compared with the better of its two bases.
type baseCmp struct {
	n      int      // commits with no equivalent in the base; -1 unknown
	origin int      // the same against origin's copy of the base; -1 unknown
	name   string   // "main" or "origin/main"
	ref    string   // unambiguous ref for git commands
	plus   []string // those commits, oldest first
	landed []landedCommit
}

// compareToBase runs git cherry of tip against the local base and
// origin's copy of it and keeps whichever sees fewer unmerged commits
// (the local one on a tie). Commits git cherry marks equivalent under
// another SHA are looked up in the winning base for their landed SHA.
func compareToBase(ctx context.Context, dir, tip, base string) baseCmp {
	best := baseCmp{n: -1}
	originN := -1
	var eq []string
	for _, b := range []string{base, "refs/remotes/origin/" + base} {
		if b != base && !refExists(ctx, dir, b) {
			continue
		}
		ch, err := landedGit.Cherry(ctx, dir, b, tip)
		if err != nil {
			continue
		}
		plus, minus := ch.Missing, ch.Equal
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

// checkAlso adds to c the commits of each of also (an approved tip) that
// are not in the base and not already counted from the worktree's tip,
// and where they landed. A SHA that does not resolve is reported as an
// error: what was approved can no longer be found.
func checkAlso(ctx context.Context, c *worktreeChecks, also []string) {
	if !c.Exists || c.Error != "" || c.Unmerged < 0 || len(also) == 0 {
		return
	}
	base, _ := strings.CutPrefix(c.BaseUsed, "origin/")
	seen := map[string]bool{}
	for _, l := range c.Landed {
		seen[l.SHA] = true
	}
	for _, sha := range also {
		full, err := runGit(ctx, c.Path, "rev-parse", "--verify", "--quiet", "--end-of-options", sha+"^{commit}")
		if err != nil || full == "" {
			c.Error = "the approved commit " + shortSHA(sha) + " is not in this repository"
			c.Unmerged = -1
			return
		}
		cmp := compareToBase(ctx, c.Path, full, base)
		if cmp.n < 0 {
			c.Error = "could not compare the approved commit " + shortSHA(sha) + " with " + base
			c.Unmerged = -1
			return
		}
		for _, p := range cmp.plus {
			if c.Tip != "" {
				if _, err := runGit(ctx, c.Path, "merge-base", "--is-ancestor", p, c.Tip); err == nil {
					continue // counted from the tip already
				}
			}
			c.Unmerged++
		}
		for _, l := range cmp.landed {
			if !seen[l.SHA] {
				seen[l.SHA] = true
				c.Landed = append(c.Landed, l)
			}
		}
	}
}

// maxLandedWindow bounds how many base commits are searched for a patch
// match.
const maxLandedWindow = 300

// findLanded finds, for the branch commits git cherry marked equivalent
// to something in the base, the base commit with the same patch-id. A
// commit that is simply an ancestor of the base landed as itself and is
// not listed. A match not found (older than the window) is listed with no
// As: it still landed, as far as git cherry can tell.
func findLanded(ctx context.Context, dir, baseRef, tip string, eq []string) []landedCommit {
	var todo []string
	for _, sha := range eq {
		if _, err := runGit(ctx, dir, "merge-base", "--is-ancestor", sha, baseRef); err != nil {
			todo = append(todo, sha)
		}
	}
	if len(todo) == 0 {
		return nil
	}
	if len(todo) > 50 {
		todo = todo[:50]
	}
	rng := baseRef
	if mb, err := runGit(ctx, dir, "merge-base", "--end-of-options", baseRef, tip); err == nil && mb != "" {
		rng = mb + ".." + baseRef
	}
	baseIDs := patchIDs(ctx, dir, "log", "-p", "--no-ext-diff", "--no-merges", "-n", strconv.Itoa(maxLandedWindow), rng, "--")
	mine := patchIDs(ctx, dir, append([]string{"log", "-p", "--no-ext-diff", "--no-merges", "--no-walk=unsorted", "--end-of-options"}, todo...)...)
	byID := map[string]string{} // patch-id -> base commit
	for sha, id := range baseIDs {
		byID[id] = sha
	}
	out := make([]landedCommit, 0, len(todo))
	for _, sha := range todo {
		out = append(out, landedCommit{SHA: sha, As: byID[mine[sha]]})
	}
	return out
}

// patchIDs maps each commit in the output of a `git log -p` to its stable
// patch-id (which ignores index lines and line numbers).
func patchIDs(ctx context.Context, dir string, logArgs ...string) map[string]string {
	log, err := runGit(ctx, dir, logArgs...)
	if err != nil || log == "" {
		return nil
	}
	out, err := runGitIn(ctx, dir, log+"\n", "patch-id", "--stable")
	if err != nil {
		return nil
	}
	ids := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if id, sha, ok := strings.Cut(l, " "); ok {
			ids[sha] = id
		}
	}
	return ids
}

// checkGone is the check for a worktree that no longer exists, from the
// repository: the worker's branch if it is still there (or on origin),
// else the commits the ledger recorded (hints, SHAs from the worker's
// report or marks that still resolve), each compared with the base. With
// no repository to look in there is nothing to check; with a repository
// but no branch and no recorded commits, nothing of the worker's exists
// outside the base.
func checkGone(ctx context.Context, path, repo, branch string, prev, hints []string, base string) worktreeChecks {
	c := worktreeChecks{Path: path, Unmerged: -1, Branch: branch}
	if repo == "" {
		return c
	}
	top, _, common, err := gitDirs(ctx, repo)
	if err != nil {
		return c
	}
	c.Gone, c.Repo = true, filepath.Dir(common)
	if base == "" || !refExists(ctx, top, base) {
		base = defaultBranch(ctx, top)
	}
	if base == "" || !refExists(ctx, top, base) {
		c.Error = "no base branch to compare with"
		return c
	}
	c.BaseUsed, c.baseRef = base, base
	fetchOrigin(ctx, top)
	type rec struct{ name, tip string }
	var recs []rec
	seen := map[string]bool{}
	add := func(name, tip string) {
		sha, err := runGit(ctx, top, "rev-parse", "--verify", "--quiet", "--end-of-options", tip+"^{commit}")
		if err != nil || sha == "" || seen[name] {
			return
		}
		seen[name] = true
		recs = append(recs, rec{name, sha})
	}
	for _, b := range append([]string{branch}, prev...) {
		if b == "" || !validBranch(b) {
			continue
		}
		if branchExists(ctx, top, b) {
			add("branch "+b, "refs/heads/"+b)
		} else {
			add("origin/"+b, "refs/remotes/origin/"+b)
		}
	}
	for _, h := range hints {
		if len(h) >= 7 && len(h) <= 40 {
			add("recorded commit "+h[:7], h)
		}
	}
	unmerged := map[string]bool{}
	landedBy := map[string]landedCommit{}
	inOrigin := len(recs) > 0
	for _, r := range recs {
		cmp := compareToBase(ctx, top, r.tip, base)
		if cmp.n < 0 {
			c.Error = "could not compare " + r.name + " with " + base
			return c
		}
		for _, sha := range cmp.plus {
			unmerged[sha] = true
		}
		inOrigin = inOrigin && cmp.origin == 0
		for _, l := range cmp.landed {
			landedBy[l.SHA] = l
		}
		c.BaseUsed, c.baseRef = cmp.name, cmp.ref
		c.Records = append(c.Records, r.name)
		if c.Tip == "" {
			c.Tip = r.tip
		}
	}
	if len(recs) > 0 {
		for _, l := range landedBy {
			c.Landed = append(c.Landed, l)
		}
		sort.Slice(c.Landed, func(i, j int) bool { return c.Landed[i].SHA < c.Landed[j].SHA })
	}
	c.Unmerged = len(unmerged)
	if c.Unmerged == 0 {
		c.How = landed.SameCommits
	}
	if inOrigin {
		c.GoneInOrigin = "origin/" + base
	}
	return c
}

// goneVerdict is what to tell the user about a worktree that is gone:
// warn is true when something may be lost or nothing could be checked.
func (c worktreeChecks) goneVerdict() (warn bool, msg string) {
	msg = c.goneMessage()
	if warn = c.goneWarns(); c.RepoNote != "" && !warn {
		msg += " [" + c.RepoNote + "]"
	}
	return warn, msg
}

func (c worktreeChecks) goneWarns() bool {
	return !c.Gone || c.Unmerged != 0
}

func (c worktreeChecks) goneMessage() (msg string) {
	switch {
	case !c.Gone && c.RepoMissing != "":
		return "the worktree is gone and " + c.RepoMissing + ", so its commits cannot be checked"
	case !c.Gone:
		return "the worktree is gone and there is no repository on record to check its commits against"
	case c.Unmerged < 0:
		return "the worktree is gone and its commits could not be checked: " + c.Error
	case c.Unmerged > 0:
		return fmt.Sprintf("the worktree is gone, and %s has %d commits not in %s", strings.Join(c.Records, ", "), c.Unmerged, c.BaseUsed)
	case len(c.Records) == 0:
		return fmt.Sprintf("the worktree and branch were removed; nothing of it exists outside %s", c.BaseUsed)
	}
	msg = fmt.Sprintf("the worktree is gone; every commit of %s is in %s", strings.Join(c.Records, ", "), c.BaseUsed)
	if len(c.Landed) > 0 {
		msg += " (" + landedText(c.BaseUsed, c.Landed) + ")"
	}
	return msg
}

// inProgress names the unfinished operation in a git dir, "" when none.
func inProgress(gitDir string) string {
	for _, op := range []struct{ file, name string }{
		{"rebase-merge", "rebase"}, {"rebase-apply", "rebase"}, {"MERGE_HEAD", "merge"},
		{"CHERRY_PICK_HEAD", "cherry-pick"}, {"REVERT_HEAD", "revert"}, {"BISECT_LOG", "bisect"},
	} {
		if _, err := os.Stat(filepath.Join(gitDir, op.file)); err == nil {
			return op.name
		}
	}
	return ""
}

// rebasingBranch is the branch a rebase in progress is rewriting (HEAD
// is detached meanwhile), "" when unknown.
func rebasingBranch(gitDir string) string {
	for _, d := range []string{"rebase-merge", "rebase-apply"} {
		if b, err := os.ReadFile(filepath.Join(gitDir, d, "head-name")); err == nil {
			if name, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "refs/heads/"); ok && validBranch(name) {
				return name
			}
		}
	}
	return ""
}

// inspectWorktree adds the detail of an inspection to checks that found
// a worktree: its uncommitted files, unmerged commits, diff stat and
// push state, and with diff the diffs themselves.
func inspectWorktree(ctx context.Context, c *worktreeChecks, diff bool) {
	if !c.Exists || c.Tip == "" {
		return
	}
	d := &worktreeDetail{Status: []string{}, Commits: []commitInfo{}, Unpushed: -1}
	c.Detail = d
	base := c.baseRef
	if base == "" {
		base = c.BaseUsed
	}
	if out, err := runGit(ctx, c.Path, "status", "--porcelain"); err == nil && out != "" {
		d.Status = firstLines(out, maxDetailLines)
	}
	tip := c.Tip
	if base != "" {
		if out, err := runGit(ctx, c.Path, "cherry", "-v", "--end-of-options", base, tip); err == nil {
			d.plusSHAs = []string{}
			for _, l := range strings.Split(out, "\n") {
				rest, ok := strings.CutPrefix(l, "+ ")
				if !ok {
					continue
				}
				sha, subject, _ := strings.Cut(rest, " ")
				d.plusSHAs = append(d.plusSHAs, sha)
				if len(d.Commits) < maxDetailLines {
					d.Commits = append(d.Commits, commitInfo{SHA: shortSHA(sha), Subject: subject})
				}
			}
		}
		if mb, err := runGit(ctx, c.Path, "merge-base", "--end-of-options", base, tip); err == nil {
			if out, err := runGit(ctx, c.Path, "diff", "--stat", "--end-of-options", mb, tip); err == nil {
				d.DiffStat, _ = capText(out, 16<<10)
			}
			if diff {
				var cut bool
				if out, err := runGit(ctx, c.Path, "diff", "--end-of-options", mb, tip); err == nil {
					d.Diff, cut = capText(out, maxDiffBytes)
					d.DiffTruncated = d.DiffTruncated || cut
				}
			}
		}
	}
	if diff {
		var cut bool
		if out, err := runGit(ctx, c.Path, "diff", "HEAD"); err == nil {
			d.WorkDiff, cut = capText(out, maxDiffBytes)
			d.DiffTruncated = d.DiffTruncated || cut
		}
	}
	if c.Branch != "" {
		d.Upstream, _ = runGit(ctx, c.Path, "for-each-ref", "--format=%(upstream:short)", "refs/heads/"+c.Branch)
	}
	// The branch's own commits that are neither in the base (either copy
	// of it) nor equivalent to something in it nor on any remote: work
	// that exists only here. A branch equal to, or behind, its base has
	// none, remote branch or not.
	notIn := []string{"rev-list", tip, "--not", "--remotes"}
	if base != "" {
		notIn = append(notIn, base)
		if c.Branch != "" {
			// the local base too, which may be ahead of origin's
			if def := strings.TrimPrefix(c.BaseUsed, "origin/"); def != "" && refExists(ctx, c.Path, "refs/heads/"+def) {
				notIn = append(notIn, "refs/heads/"+def)
			}
		}
	}
	if out, err := runGit(ctx, c.Path, notIn...); err == nil {
		own := map[string]bool{}
		for _, cm := range d.plusSHAs {
			own[cm] = true
		}
		n := 0
		for _, sha := range strings.Fields(out) {
			if d.plusSHAs == nil || own[sha] {
				n++
			}
		}
		d.Unpushed = n
	}
}

func firstLines(s string, n int) []string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = append(lines[:n], fmt.Sprintf("… and %d more", len(lines)-n))
	}
	return lines
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// capText cuts s to at most n bytes at a line boundary, reporting whether
// it did.
func capText(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	s = s[:n]
	if i := strings.LastIndexByte(s, '\n'); i > 0 {
		s = s[:i+1]
	}
	return s, true
}

// removeWorktree removes a linked worktree with git (no --force: git
// refuses a dirty one too). The branch stays.
func removeWorktree(ctx context.Context, repo, path string) error {
	return gitWT.Remove(ctx, repo, path, false)
}

// gitWT is the worktree package's git, run through runGit (which notices a
// damaged repository).
var gitWT = worktree.Git(runGit)

// discardWorktree throws a worker's work away, for a removal the user
// confirmed as a discard: it aborts an unfinished rebase, merge,
// cherry-pick or revert, removes the worktree with its uncommitted changes
// (--force) and deletes its branch (-D, merged or not). The caller has
// checked that the worktree is not a primary checkout and is not in use,
// and that branch is not the repository's default branch.
func discardWorktree(ctx context.Context, c worktreeChecks, branch string) (branchDeleted bool, err error) {
	switch c.InProgress {
	case "rebase", "merge", "cherry-pick", "revert":
		if _, err := runGit(ctx, c.Path, c.InProgress, "--abort"); err != nil {
			return false, err
		}
	case "bisect":
		if _, err := runGit(ctx, c.Path, "bisect", "reset"); err != nil {
			return false, err
		}
	}
	if err := gitWT.Remove(ctx, c.Repo, c.Path, true); err != nil {
		return false, err
	}
	if branch == "" || !branchExists(ctx, c.Repo, branch) {
		return false, nil
	}
	if _, err := runGit(ctx, c.Repo, "branch", "-D", branch); err != nil {
		return false, fmt.Errorf("the worktree was removed, but %w", err)
	}
	return true, nil
}

// itoa is strconv.Itoa, for messages.
func itoa(n int) string { return strconv.Itoa(n) }

// goneRepo finds the repository to check a gone worktree against: the
// recorded one when it still exists inside the roots, else the repository
// of a worktree beside the gone one. Worktrees live one directory per
// repository under the worktree root (see worktreepath.go), so a sibling
// that is still a linked worktree belongs to the same
// project even if the primary checkout was renamed or moved since (the
// ledger records no origin to search for). Failing both, why says what
// is missing.
func goneRepo(ctx context.Context, recorded, path string, roots []string) (repo, note, why string) {
	if recorded != "" {
		if p, lerr := resolveLaunchDir(recorded, roots); lerr == nil {
			if _, _, _, err := gitDirs(ctx, p); err == nil {
				return p, "", ""
			}
		}
	}
	parent := filepath.Dir(path)
	if !slices.Contains(roots, parent) {
		if ents, err := os.ReadDir(parent); err == nil {
			for i, de := range ents {
				if i >= 50 {
					break
				}
				d := filepath.Join(parent, de.Name())
				top, gitDir, common, err := gitDirs(ctx, d)
				if err != nil || !de.IsDir() || gitDir == common {
					continue
				}
				_ = top
				if p, lerr := resolveLaunchDir(filepath.Dir(common), roots); lerr == nil {
					note = "repository " + p + " found from the worktree " + d
					if recorded != "" {
						note = "the recorded repository " + recorded + " no longer exists; " + note
					}
					return p, note, ""
				}
			}
		}
	}
	if recorded != "" {
		return "", "", "the recorded repository " + recorded + " no longer exists (or is not a git checkout inside the launch roots)"
	}
	return "", "", ""
}
