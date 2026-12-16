package server

import (
	"context"
	"fmt"
	"strings"
)

// A superseded pre-rebase branch. A worker that rebases before it lands often
// pushes its branch first as a backup, then lands the rebased commits. The
// backup on origin keeps the pre-rebase commits. When the rebase had to resolve
// a conflict, their patches changed, so `git cherry` cannot match them to main
// and the tree check cannot either (main has moved on). The branch is still
// nothing but the work that landed, and git can show it:
//
//   - the branch has no merge commit since its merge base with origin/<default>,
//     and few commits git cherry cannot match;
//   - each of those commits has exactly one commit among the recent ones of
//     origin/<default> with the same author (email), the same author date (with
//     its zone) and the same subject. A rebase keeps all three and nothing else
//     does by chance; two branch commits never share one landed commit;
//   - each pre-rebase commit is no newer than its landed commit (committer
//     date): nothing on the branch came after the land;
//   - `git range-diff` pairs the two (= or !): the patch is the same change,
//     perhaps adjusted to the newer main, and not something else under the same
//     subject.
//
// The proof itself is landed.Rebased (internal/landed); this file keeps its
// words and the backup.
//
// What this does not prove is that the adjustments lost nothing. That is why a
// deletion first keeps the tip under refs/comebye/backup/<branch> on the
// session's host (backupRef): the remote copy goes, the commits do not.

// rebasedText names the pairs: "abc1234 was rebased as def5678, …".
func rebasedText(pairs []landedCommit) string {
	var parts []string
	for _, p := range pairs[:min(len(pairs), 3)] {
		parts = append(parts, short(p.SHA)+" was rebased as "+short(p.As))
	}
	if len(pairs) > len(parts) {
		parts = append(parts, fmt.Sprintf("%d more", len(pairs)-len(parts)))
	}
	return strings.Join(parts, ", ")
}

// supersededText is a branch's proof that it is superseded by its rebase
// on ref (landed.Rebased under landed.ForBranch).
func supersededText(pairs []landedCommit, ref string) string {
	return fmt.Sprintf("it is superseded by its rebase on %s: %s (same author, author date and subject, no newer than the land; git range-diff pairs them)",
		ref, rebasedText(pairs))
}

// rebasedSentence says how a session's own commits that git cherry cannot
// match to the base are in it anyway: each was rebased onto it and every
// merge on the branch is clean (landed.Rebased).
func rebasedSentence(pairs []landedCommit, baseName string) string {
	return fmt.Sprintf("%s %s rebased onto %s: %s (same author, author date and subject; git range-diff pairs them)",
		itoa(len(pairs)), plural(len(pairs), "commit was", "commits were"), baseName, rebasedText(pairs))
}

// backupRefPrefix holds the tips of remote branches the hub deleted.
const backupRefPrefix = "refs/comebye/backup/"

// backupRef keeps tip under refs/comebye/backup/<branch> in dir's repository
// (shared by all its worktrees) and returns the ref. A ref already there at tip
// is kept; one at another commit is never moved: the tip goes under
// <branch>-<short tip> instead, and an error is returned when that is taken too.
func backupRef(ctx context.Context, dir, branch, tip string) (string, error) {
	for _, ref := range []string{backupRefPrefix + branch, backupRefPrefix + branch + "-" + tip[:12]} {
		cur, _ := runGit(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", ref)
		switch cur = strings.TrimSpace(cur); {
		case cur == tip:
			return ref, nil
		case cur != "":
			continue
		}
		// The empty old value: create it only if it does not exist.
		if _, err := runGit(ctx, dir, "update-ref", "-m", "comebye: backup of origin/"+branch+" before deleting it", ref, tip, ""); err != nil {
			return "", err
		}
		return ref, nil
	}
	return "", fmt.Errorf("%s already holds other commits", backupRefPrefix+branch)
}

// restoreFromBackupCmd puts a deleted remote branch back from its backup ref
// (run in the repository on the session's host).
func restoreFromBackupCmd(ref, branch string) string {
	return "git push origin " + ref + ":refs/heads/" + branch
}
