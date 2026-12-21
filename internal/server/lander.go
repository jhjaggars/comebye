package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// Landing through another host (comebye land WORKER --via HOST): a worker
// whose host cannot push (a worker VM with no GitHub login) has its work
// landed by a lander, a handoff the hub makes itself on HOST, which can.
// It goes through the same route as `comebye land` (handleLanding): the
// same callers, the user's OK in --note, the plan's landing permission for
// the slice (for any agent, the coordinator too), the landing queue, and
// the hub's landed check and CI on the worker's entry. What differs:
//
//   - the approved commit (the worker's branch tip when the landing is
//     recorded) must be known, and the landing is refused when the branch
//     has moved past it (--commit names the one the user saw);
//   - one landing of a slice at a time: refused while another of the same
//     slice is landing, or a lander of it is queued or running;
//   - the landing queues with HOST's checkout (ledger.QueueKeyOf), and
//     when its turn comes the hub checks the branch again and starts the
//     lander from landerTemplate, on landerModel; the lander, not the
//     worker, is told of its turn, its timeout and a skip;
//   - whether the landing failed is judged from the lander (its report,
//     its pane), and its report ends the landing turn once the work is on
//     the base.

// The lander's agent and model: the template names them; the caller does
// not choose.
const (
	landerKind  = "claude"
	landerModel = "sonnet"
)

// landerTemplate is the lander's brief (the handoff template wraps it).
// testdata/lander_brief.txt pins it: change both together. The hub fills
// {{what}}, {{worker}}, {{worker_host}}, {{branch}}, {{entry}}, {{tip}},
// {{base}} and {{land_check}}.
const landerTemplate = `# Lander: land {{what}}

You are a lander. The user OKed landing {{what}}, and the hub started you to land it from this host, because the worker that built it cannot push from its own. Do the steps below, in order, and nothing else: do not change the work, and land nothing else.

- Worker: {{worker}} on host {{worker_host}}, branch ` + "`" + `{{branch}}` + "`" + ` (handoff {{entry}}).
- Approved commit: ` + "`" + `{{tip}}` + "`" + `. Land exactly this commit and the commits before it on the branch, nothing newer.
- Base: ` + "`" + `{{base}}` + "`" + ` on origin.
- The landing slot for ` + "`" + `{{base}}` + "`" + ` is yours: nobody else pushes there until you report (the hub releases a slot held too long).

## Steps

1. Fetch the worker's branch from its host: ` + "`" + `go run ./tools/worker fetch {{worker_host}} {{branch}}` + "`" + ` (or the hub's equivalent for that host). Then ` + "`" + `git rev-parse {{branch}}` + "`" + `: if it is not ` + "`" + `{{tip}}` + "`" + `, stop and report that the branch moved past the approved commit.
2. In your worktree: ` + "`" + `git reset --hard {{tip}}` + "`" + `, ` + "`" + `git fetch origin` + "`" + `, and rebase onto ` + "`" + `origin/{{base}}` + "`" + ` as plain commits: no merge commits, none that exist only to carry a signature. Post ` + "`" + `comebye report --progress --phase rebase "rebasing"` + "`" + `.
3. Check that the rebase changed nothing but line positions: ` + "`" + `git range-diff "$(git merge-base {{tip}} origin/{{base}})..{{tip}}" "origin/{{base}}..HEAD"` + "`" + `. Every pair must be marked ` + "`" + `=` + "`" + `. If any commit is marked ` + "`" + `!` + "`" + `, ` + "`" + `<` + "`" + ` or ` + "`" + `>` + "`" + `, or the rebase stopped on a conflict, abort it (` + "`" + `git rebase --abort` + "`" + `) and stop: report what differs, and push nothing.
4. Run the land check on the rebased result: {{land_check}}. Post ` + "`" + `comebye report --progress --phase tests "land check running"` + "`" + `. If it fails, stop and report; push nothing.
5. Push as a fast-forward of ` + "`" + `{{base}}` + "`" + `: ` + "`" + `git push origin HEAD:{{base}}` + "`" + `. Never force, never rewrite pushed history. If the push is rejected, fetch, and do steps 2 to 4 again before you push. Post ` + "`" + `comebye report --progress --phase push "pushed"` + "`" + `.
6. Watch CI for the pushed commit to the end (` + "`" + `gh run list --commit SHA` + "`" + `, ` + "`" + `gh run watch ID` + "`" + `). Post ` + "`" + `comebye report --progress --phase ci "CI running"` + "`" + `. If a job fails, re-run the failed jobs once (` + "`" + `gh run rerun ID --failed` + "`" + `). If CI is still red, revert the commits you landed at once (plain ` + "`" + `git revert` + "`" + `, a fast-forward push, no force).
7. Report with ` + "`" + `comebye report -` + "`" + `: the landed SHAs, the land check's result and CI's (after a revert: what failed and the revert's SHA). The report frees the slot for the next landing. Do not delete the worker's branch.

If a signed commit fails because GPG is locked, run ` + "`" + `comebye gpg unlock` + "`" + `, wait until ` + "`" + `comebye gpg status` + "`" + ` says unlocked, and retry; if it still fails, stop and report. Never push unsigned commits or add merge commits to carry a signature.
`

// landerBrief fills the template for the entry being landed.
func landerBrief(e ledger.Entry) string {
	a := e.Approval
	what := "handoff " + safeText(e.ID) + " (branch " + safeText(landBranch(e)) + ")"
	if e.PlanID != "" && e.Slice != "" {
		what = "slice " + safeText(e.Slice) + " of plan " + safeText(e.PlanID)
	}
	check := "the project's tests (the repository names no land check: run all of them)"
	if a.LandCmd != "" {
		check = "`" + a.LandCmd + "` (CI runs the full suite; run nothing more)"
	}
	return strings.NewReplacer(
		"{{what}}", what, "{{worker}}", plainText(nameOr(e), 80), "{{worker_host}}", safeText(e.Host), "{{branch}}", safeText(landBranch(e)),
		"{{entry}}", safeText(e.ID), "{{tip}}", safeText(a.Tip), "{{base}}", safeText(a.Base), "{{land_check}}", check,
	).Replace(landerTemplate)
}

// landerBranch is the lander's branch: land/<the worker's branch>, or the
// first land/<branch>-N that no handoff on that checkout holds.
func (s *Server) landerBranch(host, repo, branch string) string {
	name := filepath.Base(filepath.Clean(repo))
	for n := 1; ; n++ {
		b := "land/" + branch
		if n > 1 {
			b = fmt.Sprintf("land/%s-%d", branch, n)
		}
		if _, used := s.ledger.Find(func(e *ledger.Entry) bool {
			return e.Host == host && e.RepoName == name && e.Branch == b && (e.Status == ledger.Waiting || e.Active())
		}); !used || n >= 20 {
			return b
		}
	}
}

// viaRefusal checks a landing through another host before it is recorded:
// "" when it may go on, else the error code and why.
func (s *Server) viaRefusal(c caller, e ledger.Entry) (code, why string) {
	if e.Status == ledger.Landing {
		return "already_landing", "it is landing already: one landing at a time (`comebye land --status`; cancel it before you land it another way)"
	}
	// The plan's landing permission holds for any agent that lands a
	// slice this way, the coordinator as well as the shepherd: the user
	// allowed this slice in an answer. The user's own request is the OK.
	if e.PlanID != "" && c.agent() {
		if p, ok := s.ledger.GetPlan(e.PlanID); ok {
			if ok, why := p.LandCovers(e.Slice); !ok {
				return "land_not_covered", why + ": ask the user first (comebye todo add with an option marked lands=" + orDefault(e.Slice, ledger.LandAll) + ")"
			}
		}
	}
	if o, busy := s.sliceLanding(e); busy {
		return "slice_landing", "another landing of " + landingWhat(e) + " is queued or running (" + safeText(o.ID) + ", " + string(o.Status) + "): wait for it to settle"
	}
	return "", ""
}

func landingWhat(e ledger.Entry) string {
	if e.PlanID != "" && e.Slice != "" {
		return "slice " + safeText(e.Slice) + " of plan " + safeText(e.PlanID)
	}
	return "this work"
}

// sliceLanding finds another landing of the same work: an entry of the
// same plan slice that is landing, or a lander of this entry or of that
// slice that is queued or running.
func (s *Server) sliceLanding(e ledger.Entry) (ledger.Entry, bool) {
	same := map[string]bool{e.ID: true}
	if e.PlanID != "" && e.Slice != "" {
		for _, m := range s.ledger.Members(e.PlanID) {
			if m.Slice != e.Slice {
				continue
			}
			same[m.ID] = true
			if m.ID != e.ID && m.Status == ledger.Landing {
				return m, true
			}
		}
	}
	return s.ledger.Find(func(o *ledger.Entry) bool {
		return o.Lands != "" && same[o.Lands] && landerLive(*o)
	})
}

// landerLive: a lander still queued or at work (not reported, not ended).
func landerLive(l ledger.Entry) bool {
	switch l.Status {
	case ledger.Waiting:
		return true
	case ledger.Running:
		return !(l.ReportSource == "explicit" && l.FinishedAt != nil)
	}
	return false
}

// landerRepo is the checkout on host the lander starts in: the worker's
// own when it is the same host, else the host's repository with the same
// origin, else the one with the same name. "" when none is found.
func (s *Server) landerRepo(ctx context.Context, host string, e ledger.Entry) string {
	if host == e.Host {
		return e.Repo
	}
	var repos []repoEntry
	if host == s.fleet.LocalName() {
		if roots := s.launchRoots(); len(roots) > 0 {
			repos = s.localRepos(roots)
		}
	} else {
		var v struct {
			Repos []repoEntry `json:"repos"`
		}
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		lerr := s.callHost(cctx, host, "repos", nil, nil, &v)
		cancel()
		if lerr != nil {
			return ""
		}
		repos = v.Repos
	}
	byName := ""
	for _, r := range repos {
		if o := normOrigin(r.Origin); e.Origin != "" && e.Origin != originNone && o == e.Origin {
			return r.Path
		}
		if r.Name == e.RepoName && byName == "" {
			byName = r.Path
		}
	}
	return byName
}

// landerOf is the entry's lander, when one was started.
func (s *Server) landerOf(e ledger.Entry) (ledger.Entry, bool) {
	if e.Approval == nil || e.Approval.Via == "" || e.Approval.Lander == "" {
		return ledger.Entry{}, false
	}
	return s.ledger.Get(e.Approval.Lander)
}

// landingAgent is who lands the entry's work and is told of its turn: its
// lander when it lands through another host, else the worker itself. The
// id is "" when the lander has no agent yet.
func (s *Server) landingAgent(e ledger.Entry) (id, name string) {
	if e.Approval == nil || e.Approval.Via == "" {
		return e.AgentID, e.AgentName
	}
	if l, ok := s.landerOf(e); ok {
		return l.AgentID, l.AgentName
	}
	return "", ""
}

// startLander starts the lander of a landing through another host whose
// turn has come, once. It runs in the background: it reads the worker's
// branch on its host first.
func (s *Server) startLander(e ledger.Entry) {
	if a := e.Approval; a == nil || a.Via == "" || a.Lander != "" || s.ledger == nil {
		return
	}
	key := "lander/" + e.ID
	s.coord.mu.Lock()
	busy := s.coord.checking[key]
	s.coord.checking[key] = true
	s.coord.mu.Unlock()
	if busy {
		return
	}
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		defer func() {
			s.coord.mu.Lock()
			delete(s.coord.checking, key)
			s.coord.mu.Unlock()
		}()
		s.launchLander(e.ID)
	}()
}

func (s *Server) launchLander(id string) {
	e, ok := s.ledger.Get(id)
	a := e.Approval
	if !ok || e.Status != ledger.Landing || a == nil || a.Via == "" || a.Lander != "" {
		return
	}
	// The branch must still be at the approved commit: the lander lands
	// that, and nothing newer the user has not seen.
	if e.Worktree != "" && s.knownHost(e.Host) {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		c, lerr := s.checksOn(ctx, e.Host, e.Worktree, landBranch(e), a.Base, checkOpts{}.forEntry(e))
		cancel()
		if lerr == nil && c.Exists && !c.Primary && c.Tip != "" && c.Tip != a.Tip {
			s.failViaLanding(e, "the branch moved past the approved commit (approved "+short(a.Tip)+", the branch is at "+short(c.Tip)+"): nothing was landed; ask the user again for the new commit")
			return
		}
	}
	b := handoffBody{
		Host: a.Via, Repo: a.ViaRepo, Branch: s.landerBranch(a.Via, a.ViaRepo, landBranch(e)), Base: a.Base,
		Kind: landerKind, Model: landerModel, Name: "lander-" + e.ID, Brief: landerBrief(e), Lands: e.ID,
	}
	status, payload := s.queueHandoff(b, orDefault(a.By, "the hub"), s.noticeRef(e), nil)
	m, _ := payload.(map[string]any)
	le, ok := m["entry"].(ledger.Entry)
	if status != http.StatusOK || !ok {
		why := fmt.Sprintf("HTTP %d", status)
		if m, ok := payload.(map[string]string); ok && m["message"] != "" {
			why = m["message"]
		} else if mm, ok := payload.(map[string]any); ok {
			if msg, _ := mm["message"].(string); msg != "" {
				why = msg
			}
		}
		s.failViaLanding(e, "its lander could not be started on "+safeText(a.Via)+": "+plainText(why, 200))
		return
	}
	if set, err := s.ledger.SetLander(e.ID, le.ID); err != nil || !set {
		// The landing ended (cancelled, skipped, failed) meanwhile.
		s.failQueued(le.ID, "the landing it was to do ended before it started")
		return
	}
	log.Printf("landing %s: lander %s queued on %s (branch %s)", e.ID, le.ID, a.Via, b.Branch)
}

// failViaLanding ends a landing through another host that cannot go on:
// back to finished with why, the requester told, the slot freed.
func (s *Server) failViaLanding(e ledger.Entry, why string) {
	lc := ledger.LandCheck{State: ledger.LandFailed, At: time.Now().UTC(), Verdict: why, Reason: why, Unmerged: -1, Unpushed: -1}
	if _, err := s.ledger.SetLandCheck(e.ID, e.FinishedAt, lc); err != nil {
		log.Printf("ledger: %v", err)
	}
	log.Printf("landing %s: %s", e.ID, why)
	s.advanceLandQueues()
}

// landerView is the entry as its landing is judged when a lander lands it:
// the lander's report, progress and pane stand for the worker's. ok is
// false for an entry the worker lands itself.
func (s *Server) landerView(e ledger.Entry, now time.Time) (ledger.Entry, bool) {
	if e.Approval == nil || e.Approval.Via == "" {
		return e, false
	}
	v := e
	v.FinishedAt, v.Progress, v.ReportSource = nil, nil, ""
	l, ok := s.landerOf(e)
	if !ok {
		return v, true // not started yet: nothing to judge
	}
	v.AgentID, v.PaneID, v.Host, v.AgentName = l.AgentID, l.PaneID, l.Host, l.AgentName
	v.Progress, v.ReportSource = l.Progress, l.ReportSource
	switch {
	case l.FinishedAt != nil:
		v.FinishedAt = l.FinishedAt
	case l.Status != ledger.Waiting && l.Status != ledger.Running:
		// It ended without a report (it could not start, or it was
		// removed or lost): as good as stopped long ago.
		t := now.Add(-2 * landGrace)
		v.FinishedAt = &t
	}
	return v, true
}

// landSig is what tells a new report on an open landing: the worker's
// FinishedAt, or its lander's when a lander lands it.
func (s *Server) landSig(e ledger.Entry) time.Time {
	if v, ok := s.landerView(e, time.Now()); ok {
		if v.FinishedAt != nil {
			return *v.FinishedAt
		}
		return time.Time{}
	}
	if e.FinishedAt != nil {
		return *e.FinishedAt
	}
	return time.Time{}
}

// endLanderTurns passes on the turn of landings a lander landed once the
// lander has reported or is gone (the worker never files a landing report
// for them).
func (s *Server) endLanderTurns() {
	for _, q := range s.ledger.Queues() {
		for _, it := range q.Items {
			e, ok := s.ledger.Get(it.EntryID)
			if !ok || e.Status != ledger.Landed || !e.AwaitLandReport || e.Approval == nil || e.Approval.Via == "" {
				continue
			}
			if l, ok := s.landerOf(e); ok && landerLive(l) {
				continue
			}
			if _, err := s.ledger.EndLanderTurn(e.ID); err != nil {
				log.Printf("ledger: %v", err)
			}
		}
	}
}
