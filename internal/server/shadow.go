package server

import (
	"fmt"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
)

// The session decision, in shadow. internal/lifecycle.Decide is the one
// function that is to decide what happens to a session. Until it does, each
// place that decides today asks it too, on the same facts, and logs any
// difference as a decision-diff event (`comebye log --kind decision-diff`):
// the session, the old answer, the new one and the new one's reason. The rule
// in force still decides. A difference on the written list (knownDiffs) is
// logged as explained; any other is unexplained, and is a bug in one of the
// two. The setting session_decider: old stops the asking. Every comparison,
// agreed or not, is also counted (shadowcount.go, `comebye shadow`).
//
// Since slices S3 and S4a (decide.go) Decide acts for parking, archiving and
// the two marking stages; the two removal stages follow the rules in force, as
// described here.

// The session_decider values.
const (
	// DeciderShadow is the default. Decide acts for parking, archiving and
	// marking (the old rules are asked beside it and a difference is logged);
	// for removing (autoremove, sweepclean, review) the rules in force act and
	// Decide is asked beside them. The name is from when it only watched; a
	// stored "shadow" must keep working.
	DeciderShadow = "shadow"
	// DeciderOld: the rules in force act everywhere and Decide is not asked.
	DeciderOld = "old"
)

// sessionDeciders are the values PUT /api/settings takes ("" is the default).
var sessionDeciders = []string{"", DeciderShadow, DeciderOld}

// decisionDiffMax caps the decision-diff events the log keeps (events.go).
const decisionDiffMax = 300

// The places that decide, as the log names them.
const (
	siteAutoclean  = "autoclean"  // autoclean.go: mark a landed handoff
	siteSweep      = "sweep"      // sweep.go: mark, list or skip a finished worker
	siteAutoremove = "autoremove" // autoremove.go: remove a SAFE session
	siteSweepclean = "sweepclean" // sweepclean.go: the sweep loop's clean-up
	siteArchive    = "archive"    // archived.go: the archive clock
	sitePark       = "park"       // parksuggest.go: suggest an idle agent for parking
	siteAutopark   = "autopark"   // parksuggest.go: the look just before the hub parks it
	siteReview     = "review"     // handoff.go: the removals review's dry verdict
)

// knownDiff is a difference between the old rules and Decide that is meant:
// Decide is right and the old rule is not, or they ask about different facts.
type knownDiff struct {
	Stage    lifecycle.Stage
	Old, New lifecycle.Step
	Code     string // the new decision's code
	Why      string
}

// knownDiffs is the written list of allowed differences. The differential
// test (shadow_test.go) fails on any other.
var knownDiffs = []knownDiff{
	{lifecycle.StageRemoveSweep, lifecycle.Remove, lifecycle.Keep, "switch.host",
		"the sweep loop's clean-up removes on a hub run with -auto-remove=false, whose help says every removal is then the user's; Decide leaves it to the user. Decided: the user's (t3c4d31c2f9): S4 makes it the behaviour"},
	{lifecycle.StageArchive, lifecycle.Archive, lifecycle.Keep, "archive.streamed",
		"the archive clock tries to archive a live streamed agent, and parking its pane is refused every time (park.go); Decide keeps it until the agent is gone"},
	{lifecycle.StagePark, lifecycle.Park, lifecycle.Keep, "unknown.hold",
		"the old park rules take an unreadable session for one with nothing scheduled, and leave the refusal to the host (auto_uncertain); Decide keeps it"},
	{lifecycle.StageMarkLanded, lifecycle.Mark, lifecycle.Keep, "coordinator",
		"the automatic clean-up does not ask whether the agent is a coordinator; every other stage keeps one"},
	{lifecycle.StageMarkLanded, lifecycle.Mark, lifecycle.Keep, "busy",
		"the automatic clean-up marks a landed handoff whose agent is working or blocked, and its ask interrupts it; every other stage waits"},
	{lifecycle.StageMarkLanded, lifecycle.Mark, lifecycle.Keep, "unknown.hold",
		"the automatic clean-up takes an unreadable session for one with nothing running or scheduled; Decide keeps it"},
	{lifecycle.StageSweep, lifecycle.Mark, lifecycle.Keep, "unknown.hold",
		"the sweep takes an unreadable session for one with nothing running or scheduled; Decide keeps it for a look"},
	{lifecycle.StageSweep, lifecycle.Mark, lifecycle.Keep, "unknown.unpushed",
		"the sweep takes an unknown count of unpushed commits for none; Decide keeps it for a look"},
	{lifecycle.StageSweep, lifecycle.Mark, lifecycle.Keep, "held",
		"the sweep marks a worker whose host left the fleet without asking the hold set (a standing role, a loop, a to-do or a prompt waiting on it); Decide asks it"},
}

// explained finds the written reason for a difference ("" when none).
func explained(st lifecycle.Stage, old, d lifecycle.Decision) string {
	for _, k := range knownDiffs {
		if k.Stage == st && k.Old == old.Do && k.New == d.Do && k.Code == d.Code {
			return k.Why
		}
	}
	return ""
}

// sameDecision: the two agree on the step, and on who takes a mark (the
// sweep's "delivered" group is a mark only the user confirms).
func sameDecision(old, d lifecycle.Decision) bool {
	return old.Do == d.Do && (old.Do != lifecycle.Mark || old.By == d.By)
}

// shadowOn: the hub asks Decide beside the rules in force.
func (s *Server) shadowOn() bool {
	return s.deciderSetting() != DeciderOld
}

// shadow asks Decide what the rule in force just decided (old) at site,
// about subject (an entry or agent id) named who, and logs a difference.
func (s *Server) shadow(site, subject, who string, old lifecycle.Decision, f lifecycle.Facts, now time.Time) {
	if s.events == nil || !s.shadowOn() {
		return
	}
	d := lifecycle.Decide(f, now)
	if sameDecision(old, d) {
		s.countShadow(site, subject, old, shadowAgreed)
		return
	}
	note := "unexplained"
	outcome := shadowUnexplained
	if why := explained(f.Stage, old, d); why != "" {
		note = "explained: " + why
		outcome = shadowExplained
	}
	s.countShadow(site, subject, old, outcome)
	label := orDefault(who, subject)
	text := fmt.Sprintf("%s: %s: old %s (%s), new %s [%s] (%s); %s",
		site, safeText(label), stepText(old), oneLine(orDefault(old.Why, "-"), 80), stepText(d), d.Code, oneLine(d.Why, 80), note)
	key := strings.Join([]string{site, subject, old.Do.String(), d.Do.String(), d.Code}, "/")
	s.logEvent(evDecisionDiff, subject, who, key, text)
}

func stepText(d lifecycle.Decision) string {
	if d.Do == lifecycle.Mark && d.By == lifecycle.User {
		return "mark for the user"
	}
	return d.Do.String()
}

// stepIf is the old answer of a yes-or-no rule: step when it said yes.
func stepIf(ok bool, step lifecycle.Step, why string) lifecycle.Decision {
	if ok {
		return lifecycle.Decision{Do: step, By: lifecycle.Hub}
	}
	return lifecycle.Decision{Do: lifecycle.Keep, By: lifecycle.User, Why: why}
}

// sweepDecision is a sweep class as a decision.
func sweepDecision(class, reason string) lifecycle.Decision {
	switch class {
	case SweepReady, SweepGone:
		return lifecycle.Decision{Do: lifecycle.Mark, By: lifecycle.Hub, Why: reason}
	case SweepDelivered:
		return lifecycle.Decision{Do: lifecycle.Mark, By: lifecycle.User, Why: reason}
	case SweepNeedsLook:
		return lifecycle.Decision{Do: lifecycle.Keep, By: lifecycle.User, Why: reason}
	}
	return lifecycle.Decision{Do: lifecycle.Keep, By: lifecycle.Hub, Why: reason}
}

// agentFacts are the fleet's facts about a (nil: gone).
func agentFacts(a *herdr.AgentInfo) lifecycle.Agent {
	if a == nil {
		return lifecycle.Agent{}
	}
	since := a.StatusSince
	if since == nil {
		since = a.LastActive
	}
	return lifecycle.Agent{Present: true, Status: a.Status, Since: since}
}

// treeFacts are a host's checks (nil, or checkErr: not checked).
func treeFacts(c *worktreeChecks, checkErr string) lifecycle.Tree {
	t := lifecycle.Tree{CheckErr: checkErr, Unmerged: -1, Unpushed: -1, OwnCommits: -1}
	if c == nil {
		return t
	}
	t.Checked = checkErr == ""
	t.Exists, t.Primary, t.Gone = c.Exists, c.Primary, c.Gone
	t.Records, t.GoneInOrigin, t.RepoMissing = len(c.Records), c.GoneInOrigin != "", c.RepoMissing != ""
	t.InProgress, t.Error = c.InProgress, c.Error
	t.Dirty, t.DirtyFiles = c.Dirty, c.DirtyFiles
	t.Unmerged, t.Equivalent = c.Unmerged, c.Equivalent != ""
	if c.Detail != nil {
		t.Unpushed = c.Detail.Unpushed
	}
	if c.OwnCommits != nil {
		t.OwnCommits = *c.OwnCommits
	}
	t.RemoteGone = c.RemoteGone
	if o := c.Origin; o != nil {
		t.Origin = &lifecycle.Origin{Ref: o.Ref, Fetched: o.Fetched, Why: o.Why, Unmerged: o.Unmerged, MergedPR: o.MergedPR, Rebased: o.Rebased != "", Records: o.Records}
	}
	return t
}

// removalFacts are a reviewed removal's facts at a removal stage.
func removalFacts(st lifecycle.Stage, it *removal, f autoFacts, sw lifecycle.Switches) lifecycle.Facts {
	m := it.Mark
	t := treeFacts(it.Checks, it.ChecksError)
	if it.Worktree == "" {
		t.Checked = false
	}
	if len(it.Warnings) > 0 {
		t.Warning = it.Warnings[0]
	}
	sw.AnswerTTL = f.AnswerTTL
	return lifecycle.Facts{
		Stage:     st,
		Entry:     ledger.Entry{ID: it.EntryID, Status: ledger.ReadyToRemove, RemovalState: ledger.RemovalState{Mark: &m}, Worktree: it.Worktree, AgentID: it.ID},
		Agent:     lifecycle.Agent{Present: it.Live.Present, Status: it.Live.Status, Coordinator: it.Coordinator},
		Hold:      f.Hold,
		KnownHost: true,
		Tree:      t,
		Answer:    lifecycle.Answer{HubSettled: hubSettled(m.Ask), DeliveredDiscard: it.DeliveredDiscard},
		Switches:  sw,
	}
}

// removalSwitches are the switches the automatic removal and the clean-up read.
func (s *Server) removalSwitches() lifecycle.Switches {
	sw := lifecycle.Switches{CleanUp: s.sweepLoopConf().On, AutoRemove: s.autoRemove}
	if s.sweeps != nil {
		sw.CleanGrace = s.sweeps.grace
	}
	return sw
}

// lerrText is a failed call's message ("" when it did not fail).
func lerrText(lerr *launchError) string {
	if lerr == nil {
		return ""
	}
	return orDefault(lerr.message, "the host did not answer")
}
