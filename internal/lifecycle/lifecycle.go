// Package lifecycle decides what happens to a session: keep it, park it,
// archive it, mark it ready to remove, or remove it. Decide is pure: it never
// reads a clock, a disk or the network; the caller gathers the facts. A fact
// that could not be read is unknown, and unknown always means keep.
//
// Each place in the hub that moves a session asks one Stage of the question
// ("may the hub park this agent?", "may the sweep mark it?", …). Decide
// answers every stage in the same order: who is never moved, then working or
// blocked, then the holds, then unknown facts, then the idle clocks, then the
// proof that the work landed, then the switches.
//
// Decide acts for StagePark, StageArchive, StageMarkLanded and StageSweep
// (session_decider "shadow", the default); the hub still asks its older
// functions beside it and logs any difference, and session_decider "old" lets
// them act again. The two removal stages are in shadow only: the older
// functions act, Decide is asked beside them (internal/server, shadow.go and
// decide.go).
package lifecycle

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// Step is what happens to the session.
type Step int

const (
	Keep    Step = iota // nothing changes
	Park                // close the pane; resume brings it back
	Archive             // put away: parked, build output cleared, off the board
	Mark                // ready to remove: the removal path takes it from here
	Remove              // close it and remove its worktree
)

func (s Step) String() string {
	switch s {
	case Park:
		return "park"
	case Archive:
		return "archive"
	case Mark:
		return "mark"
	case Remove:
		return "remove"
	}
	return "keep"
}

// Who may take the step.
type Who int

const (
	Hub  Who = iota // the hub, alone
	User            // a person: the hub proposes or lists it
)

func (w Who) String() string {
	if w == User {
		return "user"
	}
	return "hub"
}

// Stage is the question a place in the hub asks.
type Stage string

const (
	// StagePark: may the hub park (or suggest parking) this idle agent?
	StagePark Stage = "park"
	// StageArchive: may the sweep loop archive this finished session?
	StageArchive Stage = "archive"
	// StageMarkLanded: may the hub mark this landed handoff ready to remove?
	StageMarkLanded Stage = "mark.landed"
	// StageSweep: what does a sweep do with a worker that looks finished?
	StageSweep Stage = "sweep"
	// StageRemove: may the hub remove this marked session that said SAFE?
	StageRemove Stage = "remove"
	// StageRemoveSweep: may the sweep loop's clean-up remove this marked
	// session (its agent live or gone)?
	StageRemoveSweep Stage = "remove.sweep"
)

// Stages are every stage, in the order a session usually meets them.
var Stages = []Stage{StagePark, StageArchive, StageMarkLanded, StageSweep, StageRemove, StageRemoveSweep}

// Agent is what the fleet says about the session's agent.
type Agent struct {
	// Present: the agent is in the fleet. Not present, the rest is zero.
	Present bool
	Status  herdr.AgentStatus
	// Since is when it went idle (its status time, else its last activity);
	// nil when unknown.
	Since       *time.Time
	Coordinator bool
	// Named: it has a name to resume it under.
	Named bool
	// Parkable: its kind can be parked.
	Parkable bool
	// OwnTree: it runs in a linked worktree of its own.
	OwnTree bool
	// ChatHelper: a "Chat about this" helper: no checkout of its own.
	ChatHelper bool
	// Typing: someone typed in its input box lately.
	Typing bool
	// Streamed: it runs over the stream (comebye's own claude, not a herdr
	// pane); nothing parks it yet, and so nothing archives it while it is live.
	Streamed bool
}

// Origin is the host's comparison with origin's default branch.
type Origin struct {
	Ref      string // "" when it could not compare
	Fetched  bool
	Why      string
	Unmerged int // -1 unknown
	MergedPR int
	Rebased  bool
	// Records: the host can keep a park record to resume the session from.
	Records bool
}

// Tree is what the session's host found in its worktree.
type Tree struct {
	// Checked: the host's checks answered. Not checked, CheckErr may say why.
	Checked  bool
	CheckErr string

	Exists  bool
	Primary bool
	// Gone: the worktree is gone and its repository could be asked about
	// the commits it recorded (Records of them).
	Gone         bool
	Records      int
	GoneInOrigin bool
	// RepoMissing: the repository it came from is gone too.
	RepoMissing bool

	InProgress string // a rebase, merge, … in progress
	Error      string
	Dirty      bool
	DirtyFiles int
	// Unmerged counts the branch's commits not in the base (-1 unknown).
	Unmerged int
	// Equivalent: the base has the branch's content (a squash merge).
	Equivalent bool
	// Unpushed counts commits on no remote (-1 unknown).
	Unpushed int
	// OwnCommits counts the branch's own commits (-1 unknown).
	OwnCommits int
	// RemoteGone: origin no longer has the branch (nil: unknown).
	RemoteGone *bool
	// Warning is the removal review's first warning ("" none).
	Warning string
	Origin  *Origin
}

// Answer is what the session said when it was asked what is left.
type Answer struct {
	// HubSettled: the hub itself settled every item it listed.
	HubSettled bool
	// DeliveredDiscard: the work is captured in Pages and the review offers
	// to discard what is left.
	DeliveredDiscard bool
	// ReasksOut: the hub's re-asks are used up and only items nobody but the
	// user can settle are left.
	ReasksOut bool
	// Left counts those items.
	Left int
}

// Switches are the settings and clocks in force.
type Switches struct {
	// CleanUp is "Clean up automatically".
	CleanUp bool
	// AutoRemove is the host's -auto-remove: off, every removal is the user's.
	AutoRemove bool
	// AnswerTTL: an older NOTHING LEFT answer is not trusted (0: any age).
	AnswerTTL time.Duration
	// CleanGrace: how long a mark waits before the sweep's clean-up looks.
	CleanGrace time.Duration
	// SweepIdle: how long a worker still on record as running must be idle
	// (0: such a worker is never swept).
	SweepIdle time.Duration
	// ParkAfter: how long an agent is idle before it may be parked.
	ParkAfter time.Duration
	// ArchivePlain, ArchiveDelivered: the archive clocks.
	ArchivePlain, ArchiveDelivered time.Duration
}

// Facts are everything a decision rests on.
type Facts struct {
	Stage Stage
	// Entry is the session's handoff (ID "" when it has none; a marked agent
	// with no handoff carries only its Mark).
	Entry ledger.Entry
	Agent Agent
	// Hold is the hold set's answer (holds.go): "" when nothing holds it.
	Hold string
	// HoldUnknown: the hold set could not be read for it (its session was not
	// read), so "nothing holds it" is not known. The park stage and the two
	// marking stages ask.
	HoldUnknown bool
	// Caller: it is the agent that asked for this sweep.
	Caller bool
	// KnownHost: its host is in the fleet.
	KnownHost bool
	// Pinned: its park record is pinned. PlanWaiting: its plan has steps
	// waiting.
	Pinned, PlanWaiting bool
	Tree                Tree
	Answer              Answer
	Switches            Switches
}

// Decision is the answer.
type Decision struct {
	Do Step
	By Who
	// Code names the rule: "held", "work.unpushed", …
	Code string
	// Why is the one sentence a screen shows.
	Why string
}

// DefaultSweepIdle is the sweep's idle time when none is given.
const DefaultSweepIdle = 30 * time.Minute

// LandedWindow is how long after its landing a handoff may be marked by the
// hub as landed and clean.
const LandedWindow = 6 * time.Hour

func keep(code, why string) Decision { return Decision{Do: Keep, By: Hub, Code: code, Why: why} }
func look(code, why string) Decision { return Decision{Do: Keep, By: User, Code: code, Why: why} }

// Decide decides one session at one stage.
func Decide(f Facts, now time.Time) Decision {
	if d, ok := never(f); ok {
		return d
	}
	if busy(f.Agent) {
		d := keep("busy", "the agent is "+string(f.Agent.Status))
		if f.Stage == StageSweep {
			d.By = User
		}
		return d
	}
	if d, ok := held(f); ok {
		return d
	}
	switch f.Stage {
	case StagePark:
		return decidePark(f, now)
	case StageArchive:
		return decideArchive(f, now)
	case StageMarkLanded:
		return decideMarkLanded(f, now)
	case StageSweep:
		return decideSweep(f, now)
	case StageRemove:
		return decideRemove(f, now)
	case StageRemoveSweep:
		return decideRemoveSweep(f, now)
	}
	return keep("stage.unknown", "no rule for stage "+string(f.Stage))
}

// never: who is never moved at this stage.
func never(f Facts) (Decision, bool) {
	e := f.Entry
	if f.Agent.Coordinator {
		return keep("coordinator", "it is a coordinator"), true
	}
	switch f.Stage {
	case StagePark:
		a := f.Agent
		switch {
		case a.Streamed:
			return keep("park.streamed", "it runs over the stream, and nothing parks a streamed agent yet"), true
		case !a.Parkable:
			return keep("park.kind", "its kind cannot be parked"), true
		case !a.Named:
			return keep("park.name", "no name to resume it under"), true
		case !a.ChatHelper && !a.OwnTree:
			return keep("park.home", "not in its own worktree (a home session)"), true
		}
	case StageArchive:
		switch {
		case e.Status == ledger.Finished:
		case e.Status == ledger.ReadyToRemove && markUnsettled(e.Mark):
		default:
			return keep("archive.state", "not finished, or marked with nothing unsettled"), true
		}
		switch {
		case e.Worktree == "":
			return keep("tree.none", "no worktree of its own"), true
		case !f.KnownHost:
			return keep("host.unknown", "its host is not in the fleet"), true
		case f.Agent.Present && f.Agent.Streamed:
			return keep("archive.streamed", "it is running over the stream, and nothing parks a streamed agent yet"), true
		}
	case StageMarkLanded:
		if !landedCandidate(e) {
			return keep("landed.not", "not landed with CI green and its landing report in"), true
		}
		if !f.KnownHost {
			return keep("host.unknown", "its host is not in the fleet"), true
		}
	case StageSweep:
		switch {
		case f.Caller:
			return keep("sweep.caller", "it is the caller itself"), true
		case e.Status == ledger.ReadyToRemove, e.ID == "" && e.Mark != nil:
			return keep("sweep.marked", "already marked ready to remove"), true
		case e.Status != ledger.Finished && e.Status != ledger.Landed && e.Status != ledger.Running:
			return keep("sweep.state", "not finished, landed or running"), true
		case e.AgentID == "":
			return keep("agent.none", "no agent on record"), true
		case e.Worktree == "":
			return keep("tree.none", "no worktree of its own"), true
		}
	case StageRemove, StageRemoveSweep:
		if e.ID == "" {
			return keep("not.worker", "not a handoff worker"), true
		}
		if e.Mark == nil {
			return keep("not.marked", "it is not marked ready to remove"), true
		}
		if e.Mark.Discard || (f.Stage == StageRemoveSweep && f.Answer.DeliveredDiscard) {
			return look("mark.discard", "the mark proposes discarding the work"), true
		}
	}
	return Decision{}, false
}

func busy(a Agent) bool {
	return a.Present && (a.Status == herdr.StatusWorking || a.Status == herdr.StatusBlocked)
}

// held: the hold set, and the holds only the archive asks about.
func held(f Facts) (Decision, bool) {
	switch {
	case f.Hold != "":
		return keep("held", f.Hold), true
	case f.Stage == StageArchive && f.Pinned:
		return keep("held.pinned", "its park record is pinned"), true
	case f.Stage == StageArchive && f.PlanWaiting:
		return keep("held.plan", "its plan still has steps waiting"), true
	case f.Stage == StagePark && f.Agent.Typing:
		return keep("held.typing", "someone is typing in its input box"), true
	}
	return Decision{}, false
}

// idleFor: the agent is idle (or done) and has been for d.
func idleFor(a Agent, d time.Duration, now time.Time) bool {
	if d <= 0 || !a.Present || (a.Status != herdr.StatusIdle && a.Status != herdr.StatusDone) {
		return false
	}
	return a.Since != nil && now.Sub(*a.Since) >= d
}

const holdUnknownWhy = "what holds it (a background task, a cron) could not be read"

func decidePark(f Facts, now time.Time) Decision {
	if f.HoldUnknown {
		return keep("unknown.hold", holdUnknownWhy)
	}
	if !f.Agent.ChatHelper && (!f.Tree.Checked || !f.Tree.Exists) {
		return keep("unknown.tree", "its worktree could not be checked")
	}
	if !idleFor(f.Agent, f.Switches.ParkAfter, now) {
		return keep("idle.short", "not idle for long enough")
	}
	if !f.Agent.ChatHelper && f.Tree.Dirty {
		return keep("work.dirty", "its worktree has uncommitted changes")
	}
	why := "idle for " + parkAgeText(f.Switches.ParkAfter) + " or more, worktree clean"
	if f.Agent.ChatHelper {
		why = "a chat helper idle for " + parkAgeText(f.Switches.ParkAfter) + " or more"
	}
	return Decision{Do: Park, By: Hub, Code: "park.idle", Why: why}
}

// parkAgeText says an idle time in days or hours.
func parkAgeText(d time.Duration) string {
	switch {
	case d >= 24*time.Hour && d%(24*time.Hour) == 0:
		return ageText(d)
	case d >= time.Hour && d%time.Hour == 0:
		if n := int(d / time.Hour); n > 1 {
			return strconv.Itoa(n) + " hours"
		}
		return "1 hour"
	}
	return d.String()
}

func decideArchive(f Facts, now time.Time) Decision {
	age := f.Switches.ArchivePlain
	if ledger.DisposablePurpose(ledger.EffectivePurpose(f.Entry)) {
		age = f.Switches.ArchiveDelivered
	}
	if !f.Answer.ReasksOut && now.Sub(LastActivity(f.Entry)) < age {
		return keep("idle.short", "it moved within "+ageText(age))
	}
	if f.Answer.ReasksOut {
		n := 0
		if m := f.Entry.Mark; m != nil && m.Ask != nil {
			n = m.Ask.Reasks
		}
		return Decision{Do: Archive, By: Hub, Code: "archive.reasks", Why: reasksOutWhy(n, f.Answer.Left)}
	}
	return Decision{Do: Archive, By: Hub, Code: "archive.idle", Why: archiveWhy(f.Entry, f.Switches.ArchivePlain, f.Switches.ArchiveDelivered)}
}

// reasksOutWhy is the record's reason for an archive when the re-asks ran out.
func reasksOutWhy(n, left int) string {
	return fmt.Sprintf("re-asked %d %s and its answer still lists %d %s left that the hub cannot settle", n, plural(n, "time", "times"), left, plural(left, "thing", "things"))
}

// archiveWhy is the record's reason for an archive by the clock: what the
// user reads under "archived because".
func archiveWhy(e ledger.Entry, plain, delivered time.Duration) string {
	if e.Status == ledger.ReadyToRemove {
		if e.Mark != nil && e.Mark.Discard {
			return "marked as delivered, and no progress for " + ageText(delivered)
		}
		return "what is left is still unsettled, and no progress for " + ageText(plain)
	}
	if k := ledger.EffectivePurpose(e); ledger.DisposablePurpose(k) {
		return k + " work, reported; no progress for " + ageText(delivered)
	}
	return "finished, not merged; no progress for " + ageText(plain)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func decideMarkLanded(f Facts, now time.Time) Decision {
	e, t := f.Entry, f.Tree
	if now.Sub(e.LandCheck.At) >= LandedWindow {
		return keep("landed.old", "landed too long ago for the hub to mark it")
	}
	if f.HoldUnknown {
		return keep("unknown.hold", holdUnknownWhy)
	}
	switch {
	case !t.Checked:
		return keep("unknown.tree", "its worktree could not be checked")
	case !t.Exists || t.Primary || t.InProgress != "" || t.Error != "":
		return keep("tree.state", "its worktree is not in a state to remove")
	case t.Dirty:
		return keep("work.dirty", "its worktree has uncommitted changes")
	case t.Unmerged != 0:
		return keep("work.unmerged", "its branch has commits not in the base")
	case t.RemoteGone == nil:
		return keep("unknown.remote", "could not tell whether origin still has the branch")
	case !*t.RemoteGone:
		return keep("work.remote", "origin still has the branch")
	case len(e.LandCheck.Landed) == 0 && t.OwnCommits == 0:
		return keep("work.empty", "no commits of its own: follows the idle clock")
	}
	return Decision{Do: Mark, By: Hub, Code: "mark.landed", Why: "landed, CI green, remote branch deleted, worktree clean"}
}

func decideSweep(f Facts, now time.Time) Decision {
	e, t := f.Entry, f.Tree
	if e.Status == ledger.Running && !idleFor(f.Agent, f.Switches.SweepIdle, now) {
		return keep("idle.running", "still on record as running, and not idle for long enough")
	}
	if !f.KnownHost {
		// The host was taken out of the fleet (one that only does not answer is
		// still known, and is kept below): the mark clears a record.
		return Decision{Do: Mark, By: Hub, Code: "host.gone", Why: "its host is not in the fleet any more: nothing can be checked there, and removing clears the record"}
	}
	if f.Agent.Present {
		idle := f.Switches.SweepIdle
		if idle <= 0 {
			idle = DefaultSweepIdle
		}
		if !idleFor(f.Agent, idle, now) {
			switch {
			case e.Status == ledger.Landed && e.AwaitLandReport:
				return keep("idle.landing", "still on its task: its landing report is not filed yet")
			case e.Reported() && unreportedTurn(e):
				return keep("idle.turn", "still on its task: its last turn ended without a report")
			}
		}
	}
	if f.HoldUnknown {
		return look("unknown.hold", holdUnknownWhy)
	}
	switch {
	case t.CheckErr != "":
		return look("unknown.tree", "checks failed: "+t.CheckErr)
	case !t.Checked:
		return look("unknown.tree", "no worktree to check")
	case !t.Exists:
		warn := !t.Gone || t.Unmerged != 0
		switch {
		case warn && !t.Gone && t.RepoMissing:
			return Decision{Do: Mark, By: Hub, Code: "tree.gone.repo", Why: "the worktree and its repository are gone: nothing is left to lose"}
		case warn:
			return look("tree.gone.unproven", "the worktree is gone and its commits are not proven in the base")
		}
		return Decision{Do: Mark, By: Hub, Code: "tree.gone", Why: "the worktree is gone; every commit it recorded is in the base"}
	case t.Primary:
		return keep("tree.primary", "it works in the repository's primary checkout")
	case t.InProgress != "":
		return look("tree.state", "a "+t.InProgress+" is in progress")
	case t.Error != "":
		return look("unknown.tree", "checks failed: "+t.Error)
	case t.Unmerged < 0 && !t.Dirty:
		return look("unknown.merged", "could not tell whether its branch is merged")
	case sweepDelivered(e, t):
		return Decision{Do: Mark, By: User, Code: "mark.delivered", Why: "work delivered in the report; the branch is the user's to discard"}
	case t.Dirty:
		return look("work.dirty", "uncommitted changes")
	case t.Unmerged < 0:
		return look("unknown.merged", "could not tell whether its branch is merged")
	case t.Unmerged > 0 && t.Equivalent:
		return Decision{Do: Mark, By: Hub, Code: "mark.squashed", Why: "the base has the branch's content"}
	case t.Unmerged > 0:
		return look("work.unmerged", "commits not in the base")
	case t.Unpushed > 0:
		return look("work.unpushed", "commits on no remote")
	case t.OwnCommits == 0:
		return keep("work.empty", "no commits of its own: follows the idle clock")
	case t.Unpushed < 0:
		return look("unknown.unpushed", "could not tell whether anything is unpushed")
	}
	return Decision{Do: Mark, By: Hub, Code: "mark.merged", Why: "worktree clean; every commit is in the base; nothing unpushed"}
}

// sweepDelivered: a report-only worker that reported, whose branch holds
// work the base lacks.
func sweepDelivered(e ledger.Entry, t Tree) bool {
	if !ledger.DisposablePurpose(ledger.EffectivePurpose(e)) || strings.TrimSpace(e.FinalReport) == "" || t.Unmerged < 0 {
		return false
	}
	return t.Dirty || t.Unpushed > 0 || (t.Unmerged > 0 && !t.Equivalent)
}

func decideRemove(f Facts, now time.Time) Decision {
	if !f.Agent.Present {
		return look("agent.gone", "the session is not running: there is nothing to keep a record of for a resume")
	}
	if d, ok := answerSafe(f, now); !ok {
		return d
	}
	if d, ok := workProven(f.Tree); !ok {
		return d
	}
	return removeSwitch(f, "removed: landed, clean, SAFE")
}

func decideRemoveSweep(f Facts, now time.Time) Decision {
	m := f.Entry.Mark
	if now.Sub(m.At) < f.Switches.CleanGrace {
		return look("idle.mark", "marked too recently: the ask and the automatic removal go first")
	}
	if f.Agent.Present {
		if d, ok := answerSafe(f, now); !ok {
			return d
		}
	} else if a := m.Ask; a != nil {
		switch {
		case a.State == ledger.AskAsking || a.ReaskedAt != nil || a.CleaningAt != nil:
			return look("answer.asking", "the session is being asked")
		case a.State == ledger.AskUnsafe:
			return look("answer.left", "the session listed something left that is not settled")
		}
	}
	if d, ok := workProven(f.Tree); !ok {
		return d
	}
	return removeSwitch(f, "nothing to lose: clean, every commit in the default branch, nothing unpushed")
}

// removeSwitch is the last word on a removal: the switches.
func removeSwitch(f Facts, why string) Decision {
	switch {
	case !f.Switches.CleanUp:
		return look("switch.cleanup", "Clean up automatically is off: the user removes it")
	case !f.Switches.AutoRemove:
		return look("switch.host", "this hub runs with -auto-remove=false: the user removes it")
	}
	return Decision{Do: Remove, By: Hub, Code: "remove.proven", Why: why}
}

// answerSafe: the session said NOTHING LEFT, recently enough, and is not
// being asked again.
func answerSafe(f Facts, now time.Time) (Decision, bool) {
	a := f.Entry.Mark.Ask
	switch {
	case a == nil || a.State != ledger.AskSafe:
		return look("answer.none", "the session has not said nothing is left"), false
	case f.Switches.AnswerTTL > 0 && !a.At.IsZero() && now.Sub(a.At) >= f.Switches.AnswerTTL && !f.Answer.HubSettled:
		return look("answer.old", "the NOTHING LEFT answer is too old to trust"), false
	case a.ReaskedAt != nil:
		return look("answer.asking", "the session is being asked again"), false
	}
	return Decision{}, true
}

// workProven: the host's checks prove nothing of the work is lost.
func workProven(t Tree) (Decision, bool) {
	switch {
	case !t.Checked:
		return look("unknown.tree", "its worktree could not be checked"), false
	case !t.Exists && t.Gone:
		switch {
		case t.Unmerged != 0:
			return look("tree.gone.unproven", "the worktree is gone and its commits are not proven in the base"), false
		case t.Warning != "":
			return look("review.warning", t.Warning), false
		case t.Records > 0 && !t.GoneInOrigin:
			return look("tree.gone.origin", "the worktree is gone and its commits are not all in origin's copy of the base"), false
		}
		return Decision{}, true
	case !t.Exists || t.Primary || t.Error != "" || t.InProgress != "":
		return look("tree.state", "its worktree is not in a state to remove"), false
	case t.Dirty || t.DirtyFiles > 0:
		return look("work.dirty", "the worktree has uncommitted or untracked files"), false
	case t.Warning != "":
		return look("review.warning", t.Warning), false
	}
	o := t.Origin
	switch {
	case o == nil:
		return look("unknown.origin", "the host did not compare with origin"), false
	case !o.Records:
		return look("origin.records", "the host cannot keep a record to resume the session from"), false
	case !o.Fetched || o.Ref == "":
		return look("unknown.origin", "not compared with origin: "+o.Why), false
	case o.Unmerged < 0:
		return look("unknown.merged", "could not tell whether its commits are in "+o.Ref), false
	case o.Unmerged > 0 && o.MergedPR == 0 && !o.Rebased:
		return look("work.unmerged", "commits not in "+o.Ref), false
	case t.Unpushed < 0:
		return look("unknown.unpushed", "could not tell whether anything is unpushed"), false
	case t.Unpushed > 0 && o.MergedPR == 0 && !o.Rebased:
		return look("work.unpushed", "commits on no remote"), false
	}
	return Decision{}, true
}

// landedCandidate: landed, its landing report in, CI green, not marked.
func landedCandidate(e ledger.Entry) bool {
	l := e.LandCheck
	return e.Status == ledger.Landed && e.Mark == nil && !e.AwaitLandReport && e.ReportSource == "explicit" &&
		l != nil && l.OK && l.CI != nil && l.CI.State == ledger.CISuccess && e.Worktree != "" && e.AgentID != ""
}

// markUnsettled: a mark the removal path will not settle by itself.
func markUnsettled(m *ledger.Mark) bool {
	if m == nil {
		return false
	}
	if m.Discard {
		return true
	}
	a := m.Ask
	if a == nil || a.ReaskedAt != nil || a.CleaningAt != nil {
		return false
	}
	switch a.State {
	case ledger.AskUnsafe, ledger.AskUnclear, ledger.AskNoAnswer:
		return true
	}
	return false
}

// unreportedTurn: the entry was finished by its agent going idle, not by its
// own report.
func unreportedTurn(e ledger.Entry) bool {
	if e.FinishedAt == nil {
		return false
	}
	if e.ReportSource != "explicit" {
		return true
	}
	return e.ReportAt != nil && e.FinishedAt.After(*e.ReportAt)
}

// LastActivity is when the entry last moved: the report, the latest progress
// note, the mark and its answer, a landing, a resume or a restore.
func LastActivity(e ledger.Entry) time.Time {
	t := e.CreatedAt
	bump := func(x *time.Time) {
		if x != nil && x.After(t) {
			t = *x
		}
	}
	bump(e.FinishedAt)
	if e.Progress != nil {
		bump(&e.Progress.At)
	}
	if m := e.Mark; m != nil {
		bump(&m.At)
		if m.Ask != nil {
			bump(&m.Ask.At)
			bump(m.Ask.AskedAt)
		}
	}
	if e.Approval != nil {
		bump(&e.Approval.At)
	}
	if e.LandCheck != nil {
		bump(&e.LandCheck.At)
	}
	for i := range e.ParkHistory {
		if e.ParkHistory[i].Event == "resumed" {
			bump(&e.ParkHistory[i].At)
		}
	}
	for i := range e.ArchiveHistory {
		bump(&e.ArchiveHistory[i].At)
	}
	return t
}

func ageText(d time.Duration) string {
	if d >= 24*time.Hour {
		n := int(d / (24 * time.Hour))
		if n == 1 {
			return "1 day"
		}
		return strconv.Itoa(n) + " days"
	}
	return d.String()
}
