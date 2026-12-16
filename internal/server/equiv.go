package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/jhjaggars/comebye/internal/landed"
	"os"
	"os/exec"
	"time"
)

// A squash-merged (or rebased-and-merged) branch has commits `git cherry`
// cannot match to the base: the squash is one commit with a different
// patch. internal/landed recognises it anyway (the same content, a merged
// PR at the tip, or a rebase), so the sweep does not send a merged branch
// to "needs a look". This file holds the server's side: gh, and the words.

// ghPR is a pull request as `gh pr list` reports it.
type ghPR = landed.PR

// ghMergedPRs lists the merged pull requests whose head branch is branch.
// A variable so tests can stand in for gh.
var ghMergedPRs = func(ctx context.Context, dir, branch string) ([]ghPR, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "pr", "list", "--state", "merged", "--head", branch, "--limit", "10", "--json", "number,url,headRefOid")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	var prs []ghPR
	if err := json.Unmarshal(out.Bytes(), &prs); err != nil {
		return nil, err
	}
	return prs, nil
}

// landedGit is internal/landed on this host's git and gh.
var landedGit = landed.Checker{
	Git: runGit,
	// Through the variable at call time, so tests can stand in for gh.
	MergedPRs: func(ctx context.Context, dir, branch string) ([]landed.PR, error) {
		return ghMergedPRs(ctx, dir, branch)
	},
}

// markingVerdict is whether a branch with commits unknown to the base
// (plus, from git cherry) has nothing the base lacks, on the proofs a mark
// accepts (landed.ForMarking).
func markingVerdict(ctx context.Context, dir, branch, tip, baseRef, baseName string, plus []string) landed.Verdict {
	return landedGit.Check(ctx, landed.Ask{Dir: dir, Base: baseRef, BaseName: baseName, Tip: tip, Branch: branch,
		Accept: landed.ForMarking, Cherry: &landed.Cherry{Missing: plus}})
}

// proofText says in words how the work is in the base, for a Yes on a proof
// other than the same commits.
func proofText(v landed.Verdict, baseName string) string {
	switch v.How {
	case landed.SameContent:
		return fmt.Sprintf("its changes to %d %s are identical in %s (squash-merged or rebased)", v.Files, plural(v.Files, "file", "files"), baseName)
	case landed.MergedPR:
		return fmt.Sprintf("merged as PR #%d (its head is this branch's tip)", v.PR)
	case landed.Rebased:
		return rebasedSentence(landedPairs(v.Pairs), baseName)
	}
	return ""
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
