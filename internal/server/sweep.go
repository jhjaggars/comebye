package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The sweep: find the ledger workers that look finished, check each on
// its own host, mark the ones with nothing to lose as ready to remove
// (the normal mark, so the session is asked) and list the rest with why. The
// sweep itself removes nothing: the hub's automatic removal (autoremove.go)
// takes the clean marked ones unless "Clean up automatically" is off, and the
// rest wait in the removals review for the user.

// Sweep classes.
const (
	SweepReady     = "ready"      // marked (or would be, in a dry run)
	SweepNeedsLook = "needs_look" // not marked: a person or the coordinator decides
	// SweepDelivered: a report-only (research, plan, poc, eval, …) worker that has
	// reported; its branch has local work nobody meant to merge. Never
	// marked unless asked (mark_delivered): the user sees it first.
	SweepDelivered = "delivered"
	// SweepGone: nothing is left to lose or to check (an unknown host, a
	// vanished repository). Marked by a plain sweep; removing it clears
	// the record.
	SweepGone = "gone"
	SweepSkip = "skip" // not a candidate (already marked, a coordinator, a primary checkout…)
)

// defaultSweepIdle is how long a running worker's idle agent must have
// been idle to count as finished when it never reported.
const defaultSweepIdle = 30 * time.Minute

// sweepBody is the JSON body of a sweep.
type sweepBody struct {
	// DryRun lists without marking.
	DryRun bool `json:"dry_run"`
	// IdleAfter ("45m"): a worker still recorded as running whose agent
	// has been idle this long also counts. Default 30m; "0" turns it off.
	IdleAfter string `json:"idle_after"`
	// Notify tells a coordinator the outcome (never on a dry run).
	Notify bool `json:"notify"`
	// MarkDelivered also marks the "delivered" group for discarding (the
	// user still confirms each in the removals review: a discard mark is
	// never removed automatically). Off by default: it
	// holds unpushed commits, so it is the user's call.
	MarkDelivered bool `json:"mark_delivered"`
	// keep, when set, is the caller's scope (scopewrites.go): the workers
	// it refuses are skipped, never looked at or marked.
	keep func(project string, a *herdr.AgentInfo) bool
}

// sweepItem is one worker's outcome.
type sweepItem struct {
	ID      string `json:"id"` // the host-qualified agent id
	EntryID string `json:"entry_id,omitempty"`
	Host    string `json:"host"`
	Name    string `json:"name,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Branch  string `json:"branch,omitempty"`
	Class   string `json:"class"`
	// Reason is the mark's reason for ready items, else why it needs a
	// look or was skipped.
	Reason string `json:"reason"`
	Marked bool   `json:"marked,omitempty"`
	// AdHoc: the agent has no live handoff (started by hand, or after its
	// handoffs failed).
	AdHoc bool `json:"ad_hoc,omitempty"`

	// The worker and the pre-filter's facts, for the decision about one whose
	// host is not in the fleet (it is no candidate: nothing can be checked).
	e ledger.Entry
	g sweepGuards
}

// sweepResult is the sweep's answer.
type sweepResult struct {
	DryRun    bool        `json:"dry_run"`
	Ready     []sweepItem `json:"ready"`
	NeedsLook []sweepItem `json:"needs_look"`
	// Delivered: work delivered in the report; the branch has local
	// commits. Gone: nothing left to lose or check.
	Delivered []sweepItem `json:"delivered"`
	Gone      []sweepItem `json:"gone"`
	Skipped   []sweepItem `json:"skipped"`
	// Notified is who got the summary, when asked for and delivered.
	Notified string `json:"notified,omitempty"`
	// NotifyError says why a requested notice was not delivered.
	NotifyError string `json:"notify_error,omitempty"`
}

// sweepCandidate is a worker the sweep looks at.
type sweepCandidate struct {
	e     ledger.Entry
	agent *herdr.AgentInfo // nil: gone
	adHoc bool             // no live handoff: the entry is made from the agent
	g     sweepGuards
}

// sweepGuards are the hub's facts the pre-filter reads.
type sweepGuards struct {
	coordinator, caller, knownHost bool
}

func (s *Server) sweepGuardsOf(id, name, host, self string) sweepGuards {
	return sweepGuards{coordinator: s.isCoordinator(id, name), caller: self != "" && id == self, knownHost: s.knownHost(host)}
}

// sweepPrefilter is the sweep's look at one worker before its hold set and its
// worktree are read: a candidate (ok), else its class and reason; class "" is
// one the sweep does not even list. It is pure. An agent with no handoff is an
// entry with no ID (its Mark and Kept are the standalone ones). It is an old
// rule, which also spares the hosts the checks: lifecycle.Decide has each of
// its guards too (TestSweepGuardsOneByOne).
func sweepPrefilter(e ledger.Entry, a *herdr.AgentInfo, g sweepGuards, idleAfter time.Duration, now time.Time) (class, reason string, ok bool) {
	if e.BetweenPasses() {
		// A loop worker between passes is waiting for its next one, not
		// finished: the loop nudge watches it (loopnudge.go).
		return SweepSkip, "a loop worker between passes (" + loopEveryText(e) + "): it is not finished; take its loop off with `comebye loop clear` to sweep it", false
	}
	switch e.Status {
	case ledger.ReadyToRemove:
		return SweepSkip, "already marked ready to remove", false
	case ledger.Finished, ledger.Landed:
	case ledger.Running:
		// Still recorded as running: only an agent that has sat idle
		// for a while counts.
		if !idleLongEnough(a, idleAfter, now) {
			return "", "", false
		}
	default:
		return "", "", false // waiting, removed, failed, archived
	}
	switch {
	case e.ID == "" && e.Mark != nil:
		return SweepSkip, "already marked ready to remove", false
	case e.Kept != nil:
		return SweepSkip, keptText(*e.Kept), false
	case e.AgentID == "":
		return SweepSkip, "no agent", false
	case g.coordinator:
		return SweepSkip, "a coordinator is never swept", false
	case g.caller:
		return SweepSkip, "the caller itself", false
	case e.Worktree == "":
		return SweepSkip, "no worktree of its own", false
	case !g.knownHost:
		return SweepGone, "host " + e.Host + " is not in this hub's fleet any more: nothing can be checked there; removing clears the record", false
	}
	return "", "", true
}

// sweepDisposable says whether the worker's branch was never meant to
// merge: declared on the handoff, else guessed from the branch name
// (ledger.EffectivePurpose). It puts a worker in the "delivered" group for
// the user to see, never marks it.
func sweepDisposable(e ledger.Entry) bool {
	return ledger.DisposablePurpose(ledger.EffectivePurpose(e))
}

// dirtyFiles names the uncommitted files (porcelain status lines) for a
// reason: at most three.
func dirtyFiles(c *worktreeChecks) string {
	n := c.DirtyFiles
	var names []string
	if c.Detail != nil {
		for _, l := range c.Detail.Status {
			if len(l) > 3 {
				names = append(names, strings.TrimSpace(l[3:]))
			}
		}
	}
	text := fmt.Sprintf("%d %s", n, plural(n, "file", "files"))
	if len(names) == 0 {
		return text
	}
	shown := names[:min(3, len(names))]
	text += ": " + strings.Join(shown, ", ")
	if n > len(shown) {
		text += fmt.Sprintf(" and %d more", n-len(shown))
	}
	return text
}

// sweepClassify decides one worker from its live state and checks. It is
// pure. In the sweep these are the old rules: lifecycle.Decide acts
// (StageSweep), and these act with session_decider: old, are asked beside it
// otherwise, and give the words (sweepOutcome). The archive's daily proof
// (archiveRecheck) still follows them whatever the setting: it is not the
// sweep's stage, and Decide was never compared there.
func sweepClassify(e ledger.Entry, live *herdr.AgentInfo, c *worktreeChecks, checkErr string) (class, reason string) {
	if live != nil && (live.Status == herdr.StatusWorking || live.Status == herdr.StatusBlocked) {
		return SweepNeedsLook, "the agent is " + string(live.Status)
	}
	if checkErr != "" {
		return SweepNeedsLook, "checks failed: " + checkErr
	}
	if c == nil {
		return SweepNeedsLook, "no worktree to check"
	}
	switch {
	case !c.Exists:
		warn, msg := c.goneVerdict()
		if warn && !c.Gone && c.RepoMissing != "" {
			// The worktree and the repository it came from are both gone:
			// nothing is left to lose or to check.
			return SweepGone, msg
		}
		if warn {
			return SweepNeedsLook, msg
		}
		return SweepReady, "Sweep: " + sweepState(e) + "; " + msg
	case c.Primary:
		return SweepSkip, "it works in the repository's primary checkout"
	case c.InProgress != "":
		return SweepNeedsLook, "a " + c.InProgress + " is in progress"
	case c.Error != "":
		return SweepNeedsLook, "checks failed: " + c.Error
	case c.Unmerged < 0 && !c.Dirty:
		return SweepNeedsLook, "could not tell whether its branch is merged"
	case c.OffHead != nil:
		return SweepNeedsLook, c.OffHead.text()
	case sweepDelivered(e, c):
		return SweepDelivered, deliveredReason(c)
	case c.Dirty:
		return SweepNeedsLook, "uncommitted changes (" + dirtyFiles(c) + ")"
	case c.Unmerged < 0:
		return SweepNeedsLook, "could not tell whether its branch is merged"
	case c.Unmerged > 0 && c.Equivalent != "":
		// A squash merge: the base has the branch's content.
		return SweepReady, sweepReason(e, c)
	case c.Unmerged > 0:
		unpushed := -1
		if c.Detail != nil {
			unpushed = c.Detail.Unpushed
		}
		switch {
		case unpushed > 0:
			return SweepNeedsLook, fmt.Sprintf("%d commits not in %s, %d of them on no remote", c.Unmerged, c.BaseUsed, unpushed)
		case unpushed == 0:
			return SweepNeedsLook, fmt.Sprintf("pushed but not merged: %d commits not in %s (an open PR?)", c.Unmerged, c.BaseUsed)
		}
		return SweepNeedsLook, fmt.Sprintf("%d commits not in %s", c.Unmerged, c.BaseUsed)
	}
	if c.Detail != nil && c.Detail.Unpushed > 0 {
		return SweepNeedsLook, fmt.Sprintf("%d commits on no remote", c.Detail.Unpushed)
	}
	// InDefault: the sweep's proof that work recorded as landed, whose
	// commits could not be counted, is on the default branch.
	if noOwnCommits(c) && c.InDefault == "" {
		return SweepSkip, NoOwnCommitsReason
	}
	return SweepReady, sweepReason(e, c)
}

// NoOwnCommitsReason is the sweep's word for a branch with nothing in it.
const NoOwnCommitsReason = "no commits of its own: follows the idle clock"

// noOwnCommits: every commit of the branch is in the base, but none of
// them is the branch's own (an empty branch, or one that only took the
// base's new commits). That is not merged work (issue #154): nothing
// marks it for it; it parks and archives by idle time like any other.
// A count the host could not take (nil) keeps the older rule.
func noOwnCommits(c *worktreeChecks) bool {
	return c != nil && c.OwnCommits != nil && *c.OwnCommits == 0 && c.Unmerged == 0
}

// recordedLanding is the commits the ledger says landed: those the landing
// check found on the base, and the approved tip. None unless the hub
// recorded the landing as done and no revert of it was seen. The record is
// not proof: the host checks each commit (inDefault).
func recordedLanding(e ledger.Entry) []string {
	l := e.LandCheck
	if e.Status != ledger.Landed || l == nil || !l.OK || (l.CI != nil && l.CI.RevertSHA != "") {
		return nil
	}
	shas := append([]string(nil), l.Landed...)
	if e.Approval != nil && e.Approval.Tip != "" {
		shas = append(shas, e.Approval.Tip)
	}
	return hexOnly(shas)
}

// recordProven says the host's proof counts for this entry: every base the
// landing names is the default branch it was proven in (work landed on
// another base is the user's to look at), and nothing is known to be
// unpushed or unknown, as both deciders read it.
func recordProven(e ledger.Entry, c *worktreeChecks) bool {
	def, ok := strings.CutPrefix(c.InDefault, "origin/")
	if !ok || e.LandCheck == nil || c.Detail == nil || c.Detail.Unpushed != 0 {
		return false
	}
	bases := []string{e.Base, strings.TrimPrefix(e.LandCheck.Base, "origin/")}
	if e.Approval != nil {
		bases = append(bases, e.Approval.Base)
	}
	for _, b := range bases {
		if b != "" && b != def {
			return false
		}
	}
	return true
}

// sweepDelivered: a report-only (research, plan, poc, eval, …) worker that
// reported and whose branch holds work the base lacks. Its output is the
// report; the branch is the user's to discard after seeing it.
func sweepDelivered(e ledger.Entry, c *worktreeChecks) bool {
	if !sweepDisposable(e) || strings.TrimSpace(e.FinalReport) == "" || c.Unmerged < 0 {
		return false
	}
	unpushed := 0
	if c.Detail != nil && c.Detail.Unpushed > 0 {
		unpushed = c.Detail.Unpushed
	}
	return c.Dirty || unpushed > 0 || (c.Unmerged > 0 && c.Equivalent == "")
}

func deliveredReason(c *worktreeChecks) string {
	base := orDefault(c.BaseUsed, "its base")
	var r string
	switch {
	case c.Detail != nil && c.Detail.Unpushed > 0:
		r = fmt.Sprintf("work delivered in the report; branch has %d local %s (on no remote)", c.Detail.Unpushed, plural(c.Detail.Unpushed, "commit", "commits"))
	case c.Unmerged > 0:
		r = fmt.Sprintf("work delivered in the report; branch is pushed, %d %s not in %s", c.Unmerged, plural(c.Unmerged, "commit", "commits"), base)
	default:
		r = "work delivered in the report"
	}
	if c.Dirty {
		r += "; uncommitted: " + dirtyFiles(c)
	}
	return r
}

func sweepState(e ledger.Entry) string {
	switch e.Status {
	case ledger.Finished:
		return "finished"
	case ledger.Landed:
		return "landed"
	}
	return "idle"
}

// sweepReason is the mark's reason for a ready worker, from its checks.
func sweepReason(e ledger.Entry, c *worktreeChecks) string {
	base := c.BaseUsed
	if base == "" {
		base = "its base"
	}
	if c.Unmerged > 0 && c.Equivalent != "" {
		return fmt.Sprintf("Sweep: %s; worktree clean; %s has %d commits with no equal in %s, but %s", sweepState(e), c.Branch, c.Unmerged, base, c.Equivalent)
	}
	r := fmt.Sprintf("Sweep: %s; worktree clean; every commit of %s is in %s", sweepState(e), c.Branch, base)
	if c.OwnCommits != nil && *c.OwnCommits > 0 {
		r = fmt.Sprintf("Sweep: %s; worktree clean; every commit of %s is in %s, %d of its own", sweepState(e), c.Branch, base, *c.OwnCommits)
	}
	if noOwnCommits(c) && c.InDefault != "" {
		what := "the landed commits are"
		if e.Approval != nil && e.Approval.Tip != "" {
			what = "the approved work is"
		}
		r = fmt.Sprintf("Sweep: %s; worktree clean; %s in %s", sweepState(e), what, c.InDefault)
	}
	if len(c.Landed) > 0 {
		r += " (" + landedText(base, c.Landed) + ")"
	}
	return r + "; nothing unpushed"
}

// sweepCandidates picks the workers to look at and the ones to skip with
// a reason. self is the caller's own agent id (never swept).
func (s *Server) sweepCandidates(agents []herdr.AgentInfo, idleAfter time.Duration, self string, now time.Time) (cands []sweepCandidate, skipped []sweepItem) {
	live := map[string]*herdr.AgentInfo{}
	for i := range agents {
		live[agents[i].ID] = &agents[i]
	}
	for _, e := range s.ledger.Entries() {
		a := live[e.AgentID]
		name := e.AgentName
		if a != nil {
			name = a.Name
		}
		g := s.sweepGuardsOf(e.AgentID, name, e.Host, self)
		class, reason, ok := sweepPrefilter(e, a, g, idleAfter, now)
		switch {
		case ok:
			cands = append(cands, sweepCandidate{e: e, agent: a, g: g})
		case class != "":
			skipped = append(skipped, sweepItem{ID: e.AgentID, EntryID: e.ID, Host: e.Host, Name: e.AgentName, Repo: e.RepoName, Branch: e.Branch, Class: class, Reason: reason, e: e, g: g})
		}
	}
	// Agents with no live handoff (started by hand, or after their
	// handoffs failed) are not in the ledger as workers: an idle one in a
	// worktree of its own is a candidate too.
	marked := map[string]*ledger.Mark{}
	for _, m := range s.ledger.Marks() {
		m := m
		marked[m.AgentID] = &m
	}
	for i := range agents {
		a := &agents[i]
		if _, ok := s.ledger.ByAgent(a.ID); ok || !idleLongEnough(a, idleAfter, now) {
			continue
		}
		if a.Worktree == nil || !a.Worktree.IsLinked || a.Worktree.CheckoutPath == "" {
			continue // not in a worktree of its own: nothing to remove
		}
		host := a.Host
		if host == "" {
			host = s.fleet.LocalName()
		}
		e := ledger.Entry{Host: host, Repo: "", RepoName: a.Worktree.RepoName, Branch: a.Worktree.Branch, AgentID: a.ID, PaneID: a.PaneID,
			AgentName: a.Name, WorkspaceID: a.WorkspaceID, Worktree: a.Worktree.CheckoutPath, Status: ledger.Running}
		e.Kept, e.Mark = s.ledger.KeptOf(a.ID), marked[a.ID]
		g := s.sweepGuardsOf(a.ID, a.Name, host, self)
		class, reason, ok := sweepPrefilter(e, a, g, idleAfter, now)
		switch {
		case ok:
			cands = append(cands, sweepCandidate{e: e, agent: a, adHoc: true, g: g})
		case class != "":
			skipped = append(skipped, sweepItem{ID: a.ID, Host: host, Name: a.Name, Repo: e.RepoName, Branch: e.Branch, Class: class, Reason: reason, AdHoc: true, e: e, g: g})
		}
	}
	return cands, skipped
}

// sweepHold says why a worker that looks finished is not marked or asked
// ("" when nothing stops it). First the hold set (holds.go: a hub loop, a
// background task or wakeup, an in-session cron, a to-do or set waiting on
// it, a queued prompt), which holds a gone agent too, except for what needs
// its session. Then the turn: an idle pane is not a finished task. Claude
// Code shows idle once a turn ends, though a CI watch it started in the
// background, or a wakeup it scheduled, will wake it to carry on (a lander
// re-running CI, 2026-11-23); and a worker whose last turn ended without a
// report (the turn after its report: a landing, a follow-up) gets the idle
// time a running one needs.
func sweepHold(e ledger.Entry, live *herdr.AgentInfo, h holdFacts, idleAfter time.Duration, now time.Time) string {
	if live == nil {
		h.Background, h.Cron = nil, false // no session to wait on
	}
	if why := holdReason(e, h); why != "" {
		return why
	}
	if live == nil {
		return ""
	}
	if idleAfter <= 0 {
		idleAfter = defaultSweepIdle
	}
	if idleLongEnough(live, idleAfter, now) {
		return ""
	}
	switch {
	case e.Status == ledger.Landed && e.AwaitLandReport:
		return "still on its task: its work landed and its landing report is not filed yet"
	case e.Reported() && unreportedTurn(e):
		return "still on its task: its last turn ended without a report, and it has not been idle " + shortDur(idleAfter) + " yet"
	}
	return ""
}

// sweepHoldOnly is the part of sweepHold that is the hold set.
func sweepHoldOnly(e ledger.Entry, live *herdr.AgentInfo, h holdFacts) string {
	if live == nil {
		h.Background, h.Cron = nil, false
	}
	return holdReason(e, h)
}

// sweepFacts are the sweep's facts about a worker for lifecycle.Decide, which
// acts on them (decide.go); its worktree is filled in when known.
func sweepFacts(e ledger.Entry, live *herdr.AgentInfo, g sweepGuards, h holdFacts, unread bool, idle time.Duration) lifecycle.Facts {
	a := agentFacts(live)
	a.Coordinator = g.coordinator
	return lifecycle.Facts{Stage: lifecycle.StageSweep, Entry: e, Agent: a, Hold: sweepHoldOnly(e, live, h), HoldUnknown: unread,
		KnownHost: g.knownHost, Caller: g.caller, Tree: treeFacts(nil, ""), Switches: lifecycle.Switches{SweepIdle: idle}}
}

// sweepOutcome is the class and reason of the decision d that acts, the old
// rule having said class and reason. The two agree on the step nearly always,
// and then the old words stand: they name the files, the commits and the base,
// which Decide's sentence does not.
func sweepOutcome(e ledger.Entry, d lifecycle.Decision, class, reason string) (string, string) {
	if sameDecision(sweepDecision(class, reason), d) {
		return class, reason
	}
	switch {
	case d.Do == lifecycle.Mark && d.By == lifecycle.User:
		return SweepDelivered, d.Why
	case d.Do == lifecycle.Mark && (d.Code == "host.gone" || d.Code == "tree.gone.repo"):
		return SweepGone, d.Why
	case d.Do == lifecycle.Mark:
		return SweepReady, "Sweep: " + sweepState(e) + "; " + d.Why
	case d.By == lifecycle.User:
		return SweepNeedsLook, d.Why
	}
	return SweepSkip, d.Why
}

// provenTree is a worktree with nothing to lose: what a decision is asked with
// before the real one is read, so that only the other guards can keep it.
// Nothing is marked on it.
func provenTree() lifecycle.Tree {
	return lifecycle.Tree{Checked: true, Exists: true, OwnCommits: 1}
}

// unreportedTurn: the entry was finished by its agent going idle, not by
// its own report (none, or one older than the turn that ended).
func unreportedTurn(e ledger.Entry) bool {
	if e.FinishedAt == nil {
		return false
	}
	if e.ReportSource != "explicit" {
		return true
	}
	return e.ReportAt != nil && e.FinishedAt.After(*e.ReportAt)
}

// bgWhat names what an agent waits on: "a background task (gh run watch)",
// "a scheduled wakeup (watching CI)", "+N more" when there are several.
func bgWhat(bg []transcript.BackgroundTask) string {
	t := bg[0]
	what := "a background task"
	if t.Tool == "Wakeup" {
		what = "a scheduled wakeup"
	}
	if l := bgLabel(t); l != "" {
		what += " (" + l + ")"
	}
	if len(bg) > 1 {
		what += fmt.Sprintf(" and %d more", len(bg)-1)
	}
	return what
}

// pendingTasks is what an agent has running in the background or scheduled
// to wake it, read from its session now: a decision rests on it.
func (s *Server) pendingTasks(ctx context.Context, host, agentID, paneID string) []transcript.BackgroundTask {
	if agentID == "" || paneID == "" {
		return nil
	}
	tasks, _ := s.backgroundOf(ctx, ledger.Entry{AgentID: agentID, PaneID: paneID, Host: host}, true)
	return tasks
}

// idleLongEnough: the agent is idle (or done) and has been for idleAfter.
func idleLongEnough(a *herdr.AgentInfo, idleAfter time.Duration, now time.Time) bool {
	if idleAfter <= 0 || a == nil || (a.Status != herdr.StatusIdle && a.Status != herdr.StatusDone) {
		return false
	}
	since := a.StatusSince
	if since == nil {
		since = a.LastActive
	}
	return since != nil && now.Sub(*since) >= idleAfter
}

// sweep runs a sweep. mark records one ready worker's mark (nil: dry run).
func (s *Server) sweep(ctx context.Context, b sweepBody, self, by string) sweepResult {
	idle := defaultSweepIdle
	if v := strings.TrimSpace(b.IdleAfter); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			idle = d
		}
	}
	res := sweepResult{DryRun: b.DryRun, Ready: []sweepItem{}, NeedsLook: []sweepItem{}, Delivered: []sweepItem{}, Gone: []sweepItem{}, Skipped: []sweepItem{}}
	cands, skipped := s.sweepCandidates(s.fleet.Agents(), idle, self, time.Now())
	cands, skipped = filterSweep(cands, skipped, b.keep, func(c sweepCandidate) string {
		if c.e.RepoName == "" && c.agent != nil {
			return s.agentProject(*c.agent)
		}
		return c.e.RepoName
	})
	res.Skipped = append(res.Skipped, skipped...)
	todos := s.todoHoldMap()
	// A worker whose host left the fleet: the pre-filter's own mark, decided
	// here since there is no worktree to check.
	for i := range res.Skipped {
		it := &res.Skipped[i]
		if it.Class != SweepGone {
			continue
		}
		f := sweepFacts(it.e, nil, it.g, s.holdFactsOf(ctx, it.e, nil, holdOpts{todos: todos}), false, idle)
		d := s.decided(siteSweep, orDefault(it.EntryID, it.ID), it.Name, sweepDecision(it.Class, it.Reason), f, time.Now())
		it.Class, it.Reason = sweepOutcome(it.e, d, it.Class, it.Reason)
	}
	for i := len(res.Skipped) - 1; i >= 0; i-- {
		switch res.Skipped[i].Class {
		case SweepNeedsLook:
			res.NeedsLook = append(res.NeedsLook, res.Skipped[i])
		case SweepGone:
			res.Gone = append(res.Gone, res.Skipped[i])
		default:
			continue
		}
		res.Skipped = append(res.Skipped[:i], res.Skipped[i+1:]...)
	}
	if !b.DryRun {
		for i := range res.Gone {
			g := &res.Gone[i]
			if g.ID == "" {
				continue
			}
			m := ledger.Mark{AgentID: g.ID, By: by, Reason: clip("Sweep: "+g.Reason, 500)}
			if _, _, err := s.applyMark(m, nil, true); err == nil {
				g.Marked = true
			}
		}
	}
	items := make([]sweepItem, len(cands))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	gate := s.newHostGate()
	for i, c := range cands {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			e := c.e
			// Decide acts (decide.go); the old rules, which give class and
			// reason, are asked beside it.
			settle := func(f lifecycle.Facts, class, reason string) {
				d := s.decided(siteSweep, orDefault(e.ID, e.AgentID), e.AgentName, sweepDecision(class, reason), f, time.Now())
				class, reason = sweepOutcome(e, d, class, reason)
				items[i] = sweepItem{ID: e.AgentID, EntryID: e.ID, Host: e.Host, Name: e.AgentName, Repo: e.RepoName, Branch: e.Branch, Class: class, Reason: reason, AdHoc: c.adHoc}
			}
			if why := gate.down(e.Host); why != "" {
				f := sweepFacts(e, c.agent, c.g, holdFacts{}, false, idle)
				f.Tree = treeFacts(nil, why)
				settle(f, SweepNeedsLook, why)
				return
			}
			h := s.holdFactsOf(ctx, e, c.agent, holdOpts{wait: true, todos: todos})
			f := sweepFacts(e, c.agent, c.g, h, s.holdUnread(ctx, e, c.agent), idle)
			held := sweepHold(e, c.agent, h, idle, time.Now())
			if held != "" {
				// The checks are spared when Decide keeps it too, whatever its
				// worktree says. Were it not to, it gets the real worktree.
				f.Tree = provenTree()
				if lifecycle.Decide(f, time.Now()).Do == lifecycle.Keep {
					settle(f, SweepSkip, held)
					return
				}
			}
			// The host's checks fetch origin first, so a branch merged
			// upstream since the last fetch is seen as merged.
			hctx, cancel := gate.ctx(ctx, e.Host)
			chk, lerr := s.checksOn(hctx, e.Host, e.Worktree, e.Branch, e.Base, checkOpts{Detail: true, Landed: recordedLanding(e)}.forEntry(e))
			cancel()
			if chk != nil && !recordProven(e, chk) {
				chk.InDefault = ""
			}
			msg := lerrText(lerr)
			if lerr != nil {
				if why := gate.failed(e.Host, lerr); why != "" {
					f.Tree = treeFacts(nil, why)
					settle(f, SweepNeedsLook, why)
					return
				}
			}
			f.Tree = treeFacts(chk, msg)
			class, reason := SweepSkip, held
			if held == "" {
				class, reason = sweepClassify(e, c.agent, chk, msg)
			}
			settle(f, class, reason)
		}()
	}
	wg.Wait()
	for i, it := range items {
		// Ready always marks; delivered and gone only when asked.
		wanted := it.Class == SweepReady || (it.Class == SweepDelivered && b.MarkDelivered) || it.Class == SweepGone
		if wanted && !b.DryRun {
			why := it.Reason
			if it.AdHoc && it.Class == SweepReady {
				why = strings.Replace(why, "Sweep: ", "Sweep: (no handoff) ", 1)
				it.Reason = why
			}
			if it.Class != SweepReady {
				why = "Sweep: " + why
			}
			m := ledger.Mark{AgentID: it.ID, By: by, Reason: clip(why, 500), Discard: it.Class == SweepDelivered}
			if _, _, err := s.applyMark(m, cands[i].agent, true); err == nil {
				it.Marked = true
			} else {
				it.Class, it.Reason = SweepNeedsLook, "could not mark it: "+err.Error()
			}
		}
		switch it.Class {
		case SweepReady:
			res.Ready = append(res.Ready, it)
		case SweepDelivered:
			res.Delivered = append(res.Delivered, it)
		case SweepGone:
			res.Gone = append(res.Gone, it)
		case SweepNeedsLook:
			res.NeedsLook = append(res.NeedsLook, it)
		default:
			res.Skipped = append(res.Skipped, it)
		}
	}
	for _, l := range []*[]sweepItem{&res.Ready, &res.NeedsLook, &res.Delivered, &res.Gone, &res.Skipped} {
		sort.SliceStable(*l, func(i, j int) bool { return (*l)[i].ID < (*l)[j].ID })
	}
	if b.Notify && !b.DryRun && (len(res.Ready)+len(res.NeedsLook)+len(res.Delivered)+len(res.Gone) > 0) {
		res.Notified, res.NotifyError = s.notifySweep(ctx, res)
	}
	return res
}

// sweepHostWait is how long a sweep waits for one peer's checks. A host that
// does not answer in it, or whose connection is down, is reported as "host
// unreachable" and the sweep's other checks on it are skipped, so one stopped
// machine does not hold up the whole sweep.
var sweepHostWait = 30 * time.Second

// hostUnreachable starts the reason a sweep gives for a host it could not reach.
const hostUnreachable = "host unreachable"

// hostGate remembers, for one sweep, the peers that could not be reached.
type hostGate struct {
	s    *Server
	mu   sync.Mutex
	gone map[string]string
}

func (s *Server) newHostGate() *hostGate { return &hostGate{s: s, gone: map[string]string{}} }

// down says why host is not worth asking in this sweep ("" when it is): its
// connection is down, or an earlier call of this sweep found it unreachable.
func (g *hostGate) down(host string) string {
	if host == "" || host == g.s.fleet.LocalName() {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if why, ok := g.gone[host]; ok {
		return why
	}
	if d := g.s.fleet.PeerDown(host); d != "" {
		g.gone[host] = hostUnreachable + ": " + d + "; not checked"
		return g.gone[host]
	}
	return ""
}

// ctx bounds one call to a peer by sweepHostWait (the local host by ctx alone).
func (g *hostGate) ctx(ctx context.Context, host string) (context.Context, context.CancelFunc) {
	if host == "" || host == g.s.fleet.LocalName() {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, sweepHostWait)
}

// failed records a peer call that did not reach the host, and says so; ""
// when the host answered (with an error of its own, which is not this).
func (g *hostGate) failed(host string, lerr *launchError) string {
	if lerr == nil || lerr.code != "host_unreachable" || host == g.s.fleet.LocalName() {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	why := hostUnreachable + ": " + lerr.message + "; not checked"
	if _, ok := g.gone[host]; !ok {
		g.gone[host] = why
	}
	return why
}

// sweepSummary is the text a coordinator gets.
func sweepSummary(res sweepResult) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "A sweep for finished agents marked %d; the hub removes the clean ones itself unless Clean up automatically is off (the rest wait in the app's removals review for the user).", len(res.Ready))
	for _, it := range res.Ready {
		fmt.Fprintf(&sb, "\n- ready: %s %s: %s", it.ID, it.Branch, it.Reason)
	}
	if len(res.NeedsLook) > 0 {
		sb.WriteString("\nThese need a look (not marked); mark them with `comebye mark` if you judge them done:")
		for _, it := range res.NeedsLook {
			fmt.Fprintf(&sb, "\n- %s %s: %s", it.ID, it.Branch, it.Reason)
		}
	}
	for _, g := range []struct {
		title string
		items []sweepItem
	}{
		{"Work delivered in the report; the branch has local commits (the user can discard these after reading the report; `comebye sweep --mark-delivered` marks them)", res.Delivered},
		{"Gone: nothing left to lose or check (marked; removing clears the record)", res.Gone},
	} {
		if len(g.items) > 0 {
			sb.WriteString("\n" + g.title + ":")
			for _, it := range g.items {
				fmt.Fprintf(&sb, "\n- %s %s: %s", it.ID, it.Branch, it.Reason)
			}
		}
	}
	return sb.String()
}

// notifySweep tells an idle coordinator the outcome.
func (s *Server) notifySweep(ctx context.Context, res sweepResult) (to, errMsg string) {
	rt := s.poolRoute("") // a sweep is about many projects: main
	a, why := rt.Agent, rt.Why
	if a == nil {
		return "", "no idle coordinator to tell (" + why + ")"
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := s.promptHeld(ctx, *a, sweepSummary(res)+goneMainNote(rt.Gone)); err != nil {
		return "", err.Error()
	}
	return a.ID, ""
}

// handleSweep: POST {dry_run?, idle_after?, notify?}. The user and agents
// may sweep, as both may mark; an agent is never swept by itself.
func (s *Server) handleSweep(w http.ResponseWriter, r *http.Request) {
	if s.ledgerOff(w, r) {
		return
	}
	var b sweepBody
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&b); err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
	}
	self := ""
	if c := callerOf(r); c.agent() {
		self = c.agentRef()
		// A read-only coordinator may look (a dry run) but not mark; a
		// scoped one sweeps only its scope.
		if !b.DryRun && !s.scopeWrite(w, r, nil, "") {
			return
		}
		b.keep = s.sweepScope(r, !b.DryRun)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	writeJSON(w, s.sweep(ctx, b, self, s.by(r, "")))
}
