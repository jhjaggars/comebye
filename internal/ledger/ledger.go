// Package ledger keeps the hub's record of handoffs: which worker agent was
// started on which branch, how far it got, and the sessions marked ready to
// remove. It is a small JSON file in the state directory, rewritten
// atomically on every change.
package ledger

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/report"
	"github.com/jhjaggars/comebye/internal/vocab"
)

// Status is a ledger entry's state (docs/lifecycle.md). The legal changes
// are the table in transitions.go; every change goes through setStatus.
//
//	running -> finished (the worker reported, or went idle after
//	working; its final report is captured) -> landing (the user OKed
//	landing; `comebye land`) -> landed (it reported again and the hub's
//	check found its work in the base) -> ready_to_remove (marked) ->
//	removed
//
// archived is finished work put away (archived.go): a finished, landed or
// marked entry leaves the board and the removals review, and comes back to
// finished when it gets more work.
//
// failed is a handoff whose worker never started. A landing whose check
// fails goes back to finished. A finished or landed worker that gets more
// work goes back to running (a new round); unmarking returns to running,
// finished or landed.
type Status string

const (
	Waiting       Status = "waiting" // queued behind earlier steps of its plan; no worker yet
	Running       Status = "running"
	Finished      Status = "finished"
	Landing       Status = "landing" // approved; the worker is landing its own work
	Landed        Status = "landed"  // the hub's check found the landed work in the base
	ReadyToRemove Status = "ready_to_remove"
	Removed       Status = "removed"
	Failed        Status = "failed"
	// Lost: the host the worker ran on was removed or taken over by another
	// machine (a reused worker name) before the work was reported. The branch
	// and brief remain; nothing follows the new host's panes.
	Lost Status = "lost"
	// Archived: finished work put away (see archived.go and Entry.Archive).
	Archived Status = "archived"
)

// MaxReport caps a captured final report (bytes).
const MaxReport = 20000

// reportTurnGrace is how long after an explicit report the agent may still
// be working without that counting as new work: the turn that ran
// `comebye report` ends within moments. Past it, a worker seen working has
// been given more to do.
const reportTurnGrace = 2 * time.Minute

// ReportRefileWindow is how long after an explicit report the worker may
// file a corrected one in the same turn (it has not gone idle, and nothing
// else happened to the entry) without the requester being told twice: the
// new text replaces the old and the report count still goes up, but no
// second "worker finished" notice is queued. A worker whose report drew a
// format warning re-files within seconds.
const ReportRefileWindow = 5 * time.Minute

// landReportWait is how long a landing the hub found done before the
// worker's report is still expected to get one (Observe then treats the
// worker as any reported one again).
const landReportWait = 2 * time.Hour

// maxReportTries bounds how often an empty final report is looked for.
const maxReportTries = 3

// Entry is one handoff. The fields of its groups (the embedded structs)
// are stored and served flat, beside its own.
type Entry struct {
	ID       string `json:"id"`
	Host     string `json:"host"`
	Repo     string `json:"repo"` // the primary checkout on Host
	RepoName string `json:"repo_name"`
	// Origin is the repository's git origin URL, normalised
	// (host/owner/repo; "none" when it has none): with RepoName, the
	// project's identity (coordinator scope). Recorded at the handoff when
	// the host tells it, else from the live worker. Empty: not known.
	Origin string `json:"origin,omitempty"`
	Branch string `json:"branch"`
	// PreviousBranches are earlier names of Branch (the worker renamed it).
	PreviousBranches []string `json:"previous_branches,omitempty"`
	Base             string   `json:"base,omitempty"`
	Kind             string   `json:"kind,omitempty"`
	// Purpose says what the work is for when the branch is not meant to
	// merge: one of DisposablePurposes ("research", "plan", "poc", …). Its
	// output is the worker's report; the board shows it under Reports and
	// the sweep lists it apart once it has reported, instead of "unmerged".
	// Empty: work meant to land. Read it through EffectivePurpose, which
	// falls back to the branch prefix for entries from before PurposeSource.
	Purpose string `json:"purpose,omitempty"`
	// PurposeSource says where Purpose came from: "flag" (the handoff's
	// --purpose), "branch" (inferred from the branch prefix) or "none" (no
	// purpose passed and no prefix matched: work meant to land). Empty: an
	// entry from before it was recorded.
	PurposeSource string `json:"purpose_source,omitempty"`
	LoopState
	// KindSource says where Kind came from: request, setting, flag or auto
	// (empty on entries from before host settings).
	KindSource string `json:"kind_source,omitempty"`
	// Model and Thinking are what the worker was started with: the handoff's
	// request, else its host's default (empty: the agent's own default).
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// ModelSource says where Model came from: request (the handoff named
	// it), pin, purpose (the host's model for the handoff's purpose),
	// setting (the host's default for the kind) or empty (the agent's own
	// default, or an entry from before it was recorded). ModelWhy says it in
	// words, with any fallback.
	ModelSource string `json:"model_source,omitempty"`
	ModelWhy    string `json:"model_why,omitempty"`
	AgentID     string `json:"agent_id,omitempty"` // "<host>/<pane>"
	// HostInstance is the incarnation of Host the worker started on (the
	// hub's peer registry). A host name can be reused by another machine; the
	// entry follows only agents of this instance. Empty: an entry from before
	// instances, or a host without one (the hub's own).
	HostInstance string    `json:"host_instance,omitempty"`
	PaneID       string    `json:"pane_id,omitempty"`
	AgentName    string    `json:"agent_name,omitempty"`
	WorkspaceID  string    `json:"workspace_id,omitempty"`
	Worktree     string    `json:"worktree,omitempty"`
	Reused       bool      `json:"reused,omitempty"`
	Brief        string    `json:"brief"`
	From         string    `json:"from,omitempty"`
	Status       Status    `json:"status"`
	Error        string    `json:"error,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	RoundState
	// After lists the entries (ids) a waiting handoff is queued behind:
	// it starts when all of them have reported. Kept after it starts.
	After []string `json:"after,omitempty"`
	// WaitKind and WaitNote say why a waiting handoff has not started
	// beyond its After steps: "cap" is the host's limit on running workers
	// in the repository (WaitNote is the sentence the app and CLI show).
	WaitKind string `json:"wait_kind,omitempty"`
	WaitNote string `json:"wait_note,omitempty"`
	// Hold is why a waiting handoff is held on purpose, and until when (see
	// Hold). Only a waiting entry has one.
	Hold *Hold `json:"hold,omitempty"`
	// Replaced marks a failed member of a plan whose work a later handoff
	// did (replaced.go); nil for every other entry.
	Replaced *Replaced `json:"replaced,omitempty"`
	// PlanID is the plan this handoff is a member of, if any. Slice is the
	// id of the plan's slice it builds (the Page's "P3"), when the handoff
	// named one: a shepherd's landing permission covers slices by this id.
	PlanID string `json:"plan_id,omitempty"`
	Slice  string `json:"slice,omitempty"`
	// ReplyTo is who asked for the handoff, when it was an agent: the hub
	// tells it when the worker finishes. Callback tracks that message.
	ReplyTo  *Ref      `json:"reply_to,omitempty"`
	Callback *Callback `json:"callback,omitempty"`
	// ReportSeq counts the explicit reports (`comebye report`) the worker
	// filed. Noticed says the requester has been told about the entry, and
	// NoticeSeq is the ReportSeq that notice covered: a worker that goes
	// idle again without filing a new report sends no new notice. Both
	// survive the entry going back to running.
	ReportSeq int  `json:"report_seq,omitempty"`
	Noticed   bool `json:"noticed,omitempty"`
	NoticeSeq int  `json:"notice_seq,omitempty"`
	// ParkHistory is when the worker was parked (its pane closed, worktree and session
	// kept) and resumed (a new pane, which the entry then follows).
	ParkHistory []ParkEvent `json:"park_history,omitempty"`
	RemovalState
	LandingState
	// Progress is the worker's latest progress note (`comebye report
	// --progress`): it says what the worker is doing and is not a report,
	// so it never finishes or lands anything.
	Progress *Progress `json:"progress,omitempty"`
	// NeededAsked is the last word from a standing worker (NeededSince) that
	// the hub's "Is NAME still needed?" to-do asked about (stillneeded.go):
	// it asks once per quiet spell, so a later note starts a new one.
	NeededAsked *time.Time `json:"needed_asked,omitempty"`
	// LostAt is when the entry became Lost (Error says why).
	LostAt *time.Time `json:"lost_at,omitempty"`
	// Archive is the archive record while the entry is archived (nil
	// otherwise); ArchiveHistory lists every archive and unarchive.
	Archive        *Archival      `json:"archive,omitempty"`
	ArchiveHistory []ArchiveEvent `json:"archive_history,omitempty"`
}

// LoopState is the group of fields for a loop or standing worker. It
// stays across rounds.
type LoopState struct {
	// Loop says the worker is meant to keep looping (a PR watcher): a short
	// description of what it keeps doing, from `comebye handoff --loop`. The
	// hub nudges a worker with a loop that goes idle with nothing running
	// (loopnudge.go). Empty: no nudge.
	Loop string `json:"loop,omitempty"`
	// LoopEveryMinutes is how often the hub sends a loop worker a pass (a
	// standing loop that runs a pass on a schedule, such as an hourly
	// steward), from `comebye loop set --every`. Zero: no schedule, the
	// nudge's default clock (a loop that should never sit idle long).
	LoopEveryMinutes int `json:"loop_every_minutes,omitempty"`
	// Standing is a declared standing role: what the worker stands by to do
	// (a PR shepherd, a planner waiting on decisions), from `comebye handoff
	// --standing` or `comebye standing set`. A standing worker is held
	// (issue #154): no clock marks, archives or removes it by itself. A
	// loop implies standing (StandingRole); `comebye loop clear` clears
	// both. Empty: not declared.
	Standing string `json:"standing,omitempty"`
	// LastPassAt is when a loop worker last went idle after working: the end
	// of its last pass. A loop worker's pass end is not a finish: it stays
	// running, between passes, until it files a report (see BetweenPasses).
	LastPassAt *time.Time `json:"last_pass_at,omitempty"`
}

// RoundState is the group of fields that belong to one round of work: how
// the worker's turns went and the report it ended with. A new worker on an
// entry (Restart) starts with all of it zero, so a field added here cannot
// be carried into the next round by mistake.
type RoundState struct {
	// SawWorking: the agent was seen working since it started (or since
	// it last finished), so going idle now means it finished.
	SawWorking bool `json:"saw_working,omitempty"`
	// IdleAt is when a running worker that had just posted a progress note
	// went idle without a report: the hub waits from then before it takes
	// its last reply (stopped.go). Nil while it works.
	IdleAt      *time.Time `json:"idle_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	FinalReport string     `json:"final_report,omitempty"`
	ReportTries int        `json:"report_tries,omitempty"`
	// ReportSource is "explicit" when the worker ran `comebye report`
	// (it declared itself done), else empty (the hub took its last reply
	// when it went idle). AwaitIdle: after an explicit report, the agent
	// still working is the turn that ends with the report, not new work.
	ReportSource string `json:"report_source,omitempty"`
	AwaitIdle    bool   `json:"await_idle,omitempty"`
	// GoneAt is when the hub found the agent of a finished worker gone
	// without a report of its own for the round (MarkGone, FinishGone): its
	// plan's slice is then not built. Its next report or finish clears it.
	GoneAt *time.Time `json:"gone_at,omitempty"`
	// ReportAsIs: the worker sent FinalReport with `comebye report
	// --as-is`, past the format check, so the requester reads it itself.
	ReportAsIs bool `json:"report_as_is,omitempty"`
	// ReportFields are the structured fields the worker sent with
	// FinalReport (`comebye report --fields`): its decisions, which win
	// over the text's decisions section, and its own view of the risk. Nil
	// for a report sent without them.
	ReportFields *report.Fields `json:"report_fields,omitempty"`
	// ReportAt is when FinalReport was written: the worker's `comebye
	// report`, or the reply the hub took when the worker finished (its
	// FinishedAt then). Nil with a report: one from before ReportAt was
	// recorded, whose age is not known.
	ReportAt *time.Time `json:"report_at,omitempty"`
	// LastPassReport is the worker's last reply from a turn that ended
	// without a report of its own, when FinalReport is older: a loop
	// worker's pass end, or a worker that finished again (or ended its
	// landing turn) without `comebye report`. LastPassReportAt is when that
	// turn ended. It is kept apart, not put in FinalReport, because
	// FinalReport is the report the requester was told to read and what
	// landing, the hub's check and the to-dos from its decisions work from:
	// a pass's "nothing new" or a reply after the report would replace that
	// deliverable with a line the worker never filed as one. Readers show
	// it next to the report when it is newer (NewerReply). A new report
	// (explicit, or one the hub takes) clears it.
	LastPassReport   string     `json:"last_pass_report,omitempty"`
	LastPassReportAt *time.Time `json:"last_pass_report_at,omitempty"`
	// PassCaptureAt is the end of the turn whose last reply is still to be
	// captured into LastPassReport (PassTries attempts so far).
	PassCaptureAt *time.Time `json:"pass_capture_at,omitempty"`
	PassTries     int        `json:"pass_tries,omitempty"`
}

// RemovalState is the group of fields about marking the session ready to
// remove, keeping it, and removing it.
type RemovalState struct {
	Mark *Mark `json:"mark,omitempty"`
	// Unmarked is why the hub took the entry's last mark off by itself
	// (the user chatted with the agent); cleared when it is marked again.
	Unmarked *Unmark `json:"unmarked,omitempty"`
	// Kept is the user's unmark: no automatic path marks the entry again
	// until its next round of work ends (kept.go).
	Kept *Kept `json:"kept,omitempty"`
	// MarkedFrom is the status the entry had when it was marked, which
	// unmarking restores.
	MarkedFrom Status     `json:"marked_from,omitempty"`
	RemovedAt  *time.Time `json:"removed_at,omitempty"`
	// Removal is the owning host's account of the removal (what was
	// closed, whether the worktree went and why not).
	Removal json.RawMessage `json:"removal,omitempty"`
	// AutoRemoved is set when the hub removed the worker itself (see the
	// server's autoremove.go): the removals review lists it for a day, with
	// an Undo.
	AutoRemoved *AutoRemoval `json:"auto_removed,omitempty"`
}

// LandingState is the group of fields about landing the entry's work (or,
// on a lander, whose work it lands). It stays across rounds.
type LandingState struct {
	// Lands is set on a lander (comebye land --via): the id of the entry
	// whose work it lands. The hub starts the lander itself; it is not a
	// member of that entry's plan.
	Lands string `json:"lands,omitempty"`
	// Approval is the user's OK to land, as relayed by `comebye land`
	// (kept after it landed, until the next landing replaces it).
	Approval *Approval `json:"approval,omitempty"`
	// LandCheck is the hub's latest check of the landing (see LandCheck).
	LandCheck *LandCheck `json:"land_check,omitempty"`
	// PushFetch is the hub bringing the branch back from a push-less host
	// (one with no GitHub login): fetched over the provisioner's ssh and
	// pushed to origin from there, for the report of round ReportSeq.
	PushFetch *PushFetch `json:"push_fetch,omitempty"`
	// LastPush is the last push the user approved with a passkey (`comebye
	// push request`): what was pushed where, and how it ended.
	LastPush *Push `json:"last_push,omitempty"`
	// AwaitLandReport: the hub found the work on the base before the worker
	// filed its landing report (so the entry is landed already); that report,
	// when it comes, is the landing turn's, not a new round's.
	AwaitLandReport bool `json:"await_land_report,omitempty"`
}

// AutoRemoval records a removal the hub made without the user's tap.
type AutoRemoval struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"` // "landed, clean, SAFE"
	// Landed says how the work was found in the base: "in origin/main" or
	// "merged as PR #N" or "no commits".
	Landed string `json:"landed,omitempty"`
	// WorktreeRemoved: the worktree went, and its local branch with it
	// (every commit was in the base; the remote branch is not touched);
	// false means it was kept, with Kept saying why.
	WorktreeRemoved bool   `json:"worktree_removed"`
	Kept            string `json:"kept,omitempty"`
	// ParkID is the park record the host left (Recently closed), so the
	// session can be resumed; "" when none was made.
	ParkID string `json:"park_id,omitempty"`
	// Followups are what the session's answer left for the user (its
	// "followup" items, and the to-dos that stay in the To do list): they did
	// not keep the session, so the removal keeps them.
	Followups []string `json:"followups,omitempty"`
	// UndoneAt is set once the user undid it (a worker was started on the
	// branch again); UndoNote says how that went.
	UndoneAt *time.Time `json:"undone_at,omitempty"`
	UndoNote string     `json:"undo_note,omitempty"`
}

// Approval records who relayed the user's OK to land, when, and what
// they approved: the branch tip then, landed onto Base.
type Approval struct {
	By   string    `json:"by,omitempty"`
	Note string    `json:"note,omitempty"` // the user's words, as relayed
	At   time.Time `json:"at"`
	Base string    `json:"base,omitempty"`
	Tip  string    `json:"tip,omitempty"`
	// Branch is the branch the work lands from when it is not the entry's
	// own (a follow-on task the worker did on a new branch): the landing
	// check looks at it instead of the entry's branch.
	Branch string `json:"branch,omitempty"`
	// LandCmd is the repository's land check (`land_check` in .comebye.toml
	// on origin/<base>, read when the landing was approved): what the land
	// prompt and the "You're up" message tell the worker to run before
	// pushing. "" when the repository names none.
	LandCmd string `json:"land_cmd,omitempty"`
	// Deploy: the user also asked for a deploy once CI is green (comebye
	// land --deploy). Only the user may set it: deploying is the user's
	// alone (server/deploygate.go).
	Deploy bool `json:"deploy,omitempty"`
	// ReportedAt is when the worker had reported the work being landed
	// (the entry's FinishedAt then), restored if the landing is cancelled.
	ReportedAt *time.Time `json:"reported_at,omitempty"`
	// The landing queue (landqueue.go): Queued says the landing is in its
	// repo+base queue, QueueSeq is its place in the order, and TurnAt is
	// when the hub told the worker "you're up" (nil: still waiting).
	// QueueEnd says why a landing left the queue while still open.
	Queued   bool       `json:"queued,omitempty"`
	QueueSeq int64      `json:"queue_seq,omitempty"`
	TurnAt   *time.Time `json:"turn_at,omitempty"`
	QueueEnd string     `json:"queue_end,omitempty"`
	// Via is the host a lander lands the work from (comebye land --via),
	// for a worker that cannot push: "" when the worker lands its own
	// work. ViaRepo is the repository on that host; the landing queues
	// there (QueueKeyOf). Lander is the lander's entry id once the hub has
	// started it (when the landing's turn came).
	Via     string `json:"via,omitempty"`
	ViaRepo string `json:"via_repo,omitempty"`
	Lander  string `json:"lander,omitempty"`
}

// Progress is a worker's note on what it is doing now.
type Progress struct {
	Text  string    `json:"text"`
	Phase string    `json:"phase,omitempty"` // one of ProgressPhases
	At    time.Time `json:"at"`
}

// ProgressPhases are the steps of landing a worker can name in a progress
// note: the card shows "landing: rebasing", "landing: tests running",
// "landing: pushing", "landing: pushed, CI running".
var ProgressPhases = []string{"rebase", "tests", "push", "ci"}

// ValidPhase reports whether p is empty or one of ProgressPhases.
func ValidPhase(p string) bool {
	if p == "" {
		return true
	}
	for _, x := range ProgressPhases {
		if x == p {
			return true
		}
	}
	return false
}

// MaxProgress caps a progress note (bytes).
const MaxProgress = 500

// Landing check states.
const (
	// LandLanded: every approved commit is in the base.
	LandLanded = "landed"
	// LandPending: not on the base yet, and nothing says the worker has
	// stopped trying (it is still working, or running a background task, or
	// has not said it is done): a neutral state, checked again later.
	LandPending = "pending"
	// LandFailed: the worker said it was done or stopped (nothing running),
	// and the work is still not on the base, or a push or CI failure was
	// reported.
	LandFailed = "failed"
)

// LandCheck is the hub's verdict on a landing: OK when the worktree is
// clean and every approved commit is in the base.
type LandCheck struct {
	At      time.Time `json:"at"`
	OK      bool      `json:"ok"`
	Base    string    `json:"base,omitempty"` // the base checked against ("origin/main")
	Verdict string    `json:"verdict"`
	// Reason says why the check is pending or failed in the worker's terms
	// ("the worker is still working", "the worker said it was done, ...").
	Reason string `json:"reason,omitempty"`
	// State is LandLanded, LandPending or LandFailed (empty on checks from
	// before states: OK says landed, else failed).
	State string `json:"state,omitempty"`
	// Landed lists the base commits the work landed as, where found.
	Landed []string `json:"landed,omitempty"`
	// Unmerged counts the commits not in the base, Unpushed those of them
	// on no remote (-1: not known).
	Unmerged int `json:"unmerged"`
	Unpushed int `json:"unpushed"`
	// Stopped: the hub gave up re-checking (a landing open for too long).
	Stopped bool `json:"stopped,omitempty"`
	// CI is the state of the landed commit's CI runs, once landed.
	CI *CI `json:"ci,omitempty"`
}

// StateOf is the check's state, reading the older shape.
func (c LandCheck) StateOf() string {
	switch {
	case c.State != "":
		return c.State
	case c.OK:
		return LandLanded
	}
	return LandFailed
}

// CI states.
const (
	CIRunning = "running"
	CISuccess = "success"
	CIFailure = "failure"
	// CINone: no run was found for the commit (yet).
	CINone = "none"
)

// CI is the CI state of a landed commit (gh run list --commit).
type CI struct {
	State string    `json:"state"`
	SHA   string    `json:"sha,omitempty"`
	URL   string    `json:"url,omitempty"`
	Runs  int       `json:"runs,omitempty"`
	At    time.Time `json:"at"`
	// Told: the requester was told how CI ended.
	Told bool `json:"told,omitempty"`
	// Revert says, for failed CI, whether the landed commits were reverted
	// on the base since (RevertYes, RevertNo; "" not known), and RevertSHA
	// is the newest revert commit found.
	Revert    string `json:"revert,omitempty"`
	RevertSHA string `json:"revert_sha,omitempty"`
}

// CI revert states.
const (
	RevertYes = "yes"
	RevertNo  = "no"
)

// Settled reports whether CI is over (or there is none to wait for).
func (c *CI) Settled() bool {
	return c != nil && (c.State == CISuccess || c.State == CIFailure)
}

// Ref addresses an agent: its host-qualified id and the name it had then
// (a pane id can be reused by another agent after a restart).
type Ref struct {
	AgentID string `json:"agent_id"`
	Name    string `json:"name,omitempty"`
}

// Callback states.
const (
	CallbackPending   = "pending"   // queued, waiting for an idle target
	CallbackDelivered = "delivered" // the requester was prompted
	CallbackExpired   = "expired"   // never delivered within CallbackTTL
)

// CallbackTTL bounds how long a finished worker's callback is retried.
const CallbackTTL = 2 * time.Hour

// Callback is the hub's "your worker finished" message to ReplyTo.
type Callback struct {
	State string    `json:"state"`
	At    time.Time `json:"at"` // queued
	Tries int       `json:"tries,omitempty"`
	// Seq is the entry's ReportSeq when the notice was queued.
	Seq int `json:"seq,omitempty"`
	// To is who got it (the requester, or the coordinator standing in).
	To          string     `json:"to,omitempty"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
}

// Mark is a "ready to remove" mark, on a ledger entry or on any other
// agent (kept in the ledger's marks, by host-qualified agent id).
type Mark struct {
	AgentID     string `json:"agent_id"`
	Host        string `json:"host,omitempty"`
	PaneID      string `json:"pane_id,omitempty"`
	Name        string `json:"name,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	Worktree    string `json:"worktree,omitempty"`
	CWD         string `json:"cwd,omitempty"`
	By          string `json:"by,omitempty"`
	Reason      string `json:"reason,omitempty"`
	// Discard proposes throwing the work away: removing the worktree
	// even with uncommitted or unmerged work, and deleting the branch.
	// Only the user's confirmation, in the app, does it.
	Discard bool      `json:"discard,omitempty"`
	At      time.Time `json:"at"`
	// Ask is the marked session's own answer to "is it safe to remove
	// you?" (nil: not asked, e.g. marked with --no-ask).
	Ask *Ask `json:"ask,omitempty"`
}

// Unmark records the hub taking a mark off by itself: the user started
// talking to the agent, so it is not ready to remove. It is kept where the
// mark was (Entry.Unmarked, or the ledger's unmarks for another agent) so
// the app and coordinators can say why the mark is gone.
type Unmark struct {
	AgentID string    `json:"agent_id"`
	Name    string    `json:"name,omitempty"`
	By      string    `json:"by"`
	Reason  string    `json:"reason"`
	At      time.Time `json:"at"`
	// The mark that was taken off: who made it, why, and when.
	MarkBy     string    `json:"mark_by,omitempty"`
	MarkReason string    `json:"mark_reason,omitempty"`
	MarkAt     time.Time `json:"mark_at"`
}

// Ask states: the session is being asked; it answered SAFE, UNSAFE (with
// a reason) or something else (unclear, the reply in Reason); it did not
// answer in time; or it was not asked (why in Reason).
const (
	AskAsking   = "asking"
	AskSafe     = "safe"
	AskUnsafe   = "unsafe"
	AskUnclear  = "unclear"
	AskNoAnswer = "no_answer"
	AskNotAsked = "not_asked"
)

// Ask is a marked session's answer about its own removal.
type Ask struct {
	State   string     `json:"state"`
	Reason  string     `json:"reason,omitempty"`
	AskedAt *time.Time `json:"asked_at,omitempty"`
	At      time.Time  `json:"at"`
	// Items are what an UNSAFE answer lists, each typed so the hub can
	// re-check it later (see AskItem). Empty for an answer recorded before
	// items existed: its Reason stands for one "other" item.
	Items []AskItem `json:"items,omitempty"`
	// ReaskedAt is set while a re-ask is in flight: the standing answer
	// stays (and keeps being re-checked) until the new one replaces it.
	ReaskedAt *time.Time `json:"reasked_at,omitempty"`
	// CleaningAt is set while the session has been told to do the cleanup it
	// listed ("Let it clean up"); it is asked again when it reports.
	CleaningAt *time.Time `json:"cleaning_at,omitempty"`
	// AutoCleanFor is the At of the answer the hub sent the scratch
	// go-ahead for by itself, so each answer gets it once.
	AutoCleanFor *time.Time `json:"auto_clean_for,omitempty"`
	// Reasks counts the hub's automatic re-asks of this mark (a person's
	// click is not counted); ReaskNote is how the last re-ask ended when it
	// left the old answer standing ("did not answer").
	Reasks    int    `json:"reasks,omitempty"`
	ReaskNote string `json:"reask_note,omitempty"`
	// Loop is the last thing the sweep loop did about this answer, and when
	// (it deleted a stale branch, or found every item had resolved).
	Loop *LoopNote `json:"loop,omitempty"`
}

// LoopNote says what the sweep loop did and when.
type LoopNote struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// AskItem types.
const (
	ItemPR       = "pr"       // Repo "owner/name", Number
	ItemTodo     = "todo"     // ID, a to-do's id
	ItemCommits  = "commits"  // Branch, Remote when pushed
	ItemResource = "resource" // Kind (pid, k3d-cluster, container, ...), Name or ID, Host
	ItemOther    = "other"    // Text only: nothing the hub can check
	// ItemDecision is work waiting on the user's answer to a to-do (ID).
	ItemDecision = "decision"
	// ItemCleanup is work the session can do itself if told to go ahead
	// (Text says what: delete a branch, stop a process, close a PR).
	ItemCleanup = "cleanup"
	// ItemPath is a file or directory left behind (Name, the absolute
	// path; Host when not the session's): resolved once it is gone.
	ItemPath = "path"
	// ItemBranch is a remote branch (Remote, Branch): resolved once the
	// remote no longer has it.
	ItemBranch = "branch"
	// ItemIssue is an issue (Repo, Number): resolved once it is closed.
	ItemIssue = "issue"
	// ItemFollowup is something the user has to do, not the session
	// (Text says what).
	ItemFollowup = "followup"
)

// AskItem is one thing an answer says is left to finish (an UNSAFE answer,
// "something is left", keeps the session from being removed). Text is the session's own words about it.
type AskItem struct {
	Type   string `json:"type"`
	Repo   string `json:"repo,omitempty"`
	Number int    `json:"number,omitempty"`
	ID     string `json:"id,omitempty"`
	Branch string `json:"branch,omitempty"`
	Remote string `json:"remote,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Name   string `json:"name,omitempty"`
	Host   string `json:"host,omitempty"`
	Text   string `json:"text,omitempty"`
	// Was is the type the session gave an item the hub re-typed when it
	// read the answer (a "cleanup" naming a path becomes a "path"). It is
	// set only on the review's copy, never stored.
	Was string `json:"was,omitempty"`
	// Done is set when the sweep loop finished the item itself (it deleted a
	// remote branch that was provably in the default branch).
	Done *ItemDone `json:"done,omitempty"`
}

// ItemDone records how the sweep loop finished a leftover item.
type ItemDone struct {
	At  time.Time `json:"at"`
	How string    `json:"how"`
}

// PageRef names a published Page that captures an agent's work.
type PageRef struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
}

// Delivery records that an agent's work is captured in Pages: what its
// uncommitted notes and local commits said now lives there. It is the
// ground for treating those files and commits as safe to discard (the user
// still confirms). NotCaptured is what the recorder says the Pages do NOT
// hold (code, say): while it is set the work is not treated as captured.
type Delivery struct {
	AgentID string `json:"agent_id"`
	// EntryID is the ledger worker's entry; Name the agent's name then: a
	// pane id can be reused by another agent, whose work the record must
	// not vouch for.
	EntryID     string    `json:"entry_id,omitempty"`
	Name        string    `json:"name,omitempty"`
	Pages       []PageRef `json:"pages"`
	NotCaptured []string  `json:"not_captured,omitempty"`
	By          string    `json:"by,omitempty"`
	At          time.Time `json:"at"`
}

func copyDelivery(d *Delivery) *Delivery {
	c := *d
	c.Pages = append([]PageRef(nil), d.Pages...)
	c.NotCaptured = append([]string(nil), d.NotCaptured...)
	return &c
}

func copyMark(m *Mark) *Mark {
	c := *m
	if m.Ask != nil {
		a := *m.Ask
		a.Items = append([]AskItem(nil), m.Ask.Items...)
		c.Ask = &a
	}
	return &c
}

// file is the on-disk format.
type file struct {
	Version int      `json:"version"`
	Entries []*Entry `json:"entries"`
	Marks   []*Mark  `json:"marks"`
	// Unmarks are the hub's own unmarks of agents that are not ledger
	// workers (newest last, pruned by unmarkKeep and unmarkMax).
	Unmarks []*Unmark `json:"unmarks,omitempty"`
	// Kept are the user's keeps of agents that are not ledger workers
	// (kept.go).
	Kept []*Kept `json:"kept,omitempty"`
	// Deliveries are the records of work captured in Pages, one per agent.
	Deliveries []*Delivery   `json:"deliveries,omitempty"`
	Plans      []*Plan       `json:"plans,omitempty"`
	Audit      []*AuditEvent `json:"audit,omitempty"`
}

// Store is the ledger. Methods are safe for concurrent use and return
// copies.
type Store struct {
	mu   sync.Mutex
	path string
	data file
	// inst is each live agent's instance as of the last Observe (agent id ->
	// instance), so a lookup by agent id can tell an old entry from a reused
	// name. Not persisted.
	inst map[string]string
	// onSave is told of each write (OnSave).
	onSave func()
}

// Open loads the ledger at path, or starts an empty one if the file does
// not exist yet. A file that does not parse is an error (it is never
// overwritten silently).
func Open(path string) (*Store, error) {
	s := &Store{path: path, data: file{Version: 1}}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &s.data); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	s.data.Version = 1
	return s, nil
}

// save writes the ledger atomically (temp file, fsync, rename), mode 0600.
// Callers hold mu. A store with no path (a test's) is kept in memory.
func (s *Store) save() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(&s.data, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ledger-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}
	if s.onSave != nil {
		s.onSave()
	}
	return nil
}

// OnSave sets fn, called after each write of the ledger (with the store's
// lock held: fn must not call back into the store). The server uses it to
// tell open apps that the ledger changed.
func (s *Store) OnSave(fn func()) {
	s.mu.Lock()
	s.onSave = fn
	s.mu.Unlock()
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return "h" + hex.EncodeToString(b)
}

func copyEntry(e *Entry) Entry {
	c := *e
	c.ParkHistory = append([]ParkEvent(nil), e.ParkHistory...)
	c.ArchiveHistory = append([]ArchiveEvent(nil), e.ArchiveHistory...)
	if e.Archive != nil {
		c.Archive = copyArchival(e.Archive)
	}
	if e.ReplyTo != nil {
		r := *e.ReplyTo
		c.ReplyTo = &r
	}
	if e.Callback != nil {
		cb := *e.Callback
		c.Callback = &cb
	}
	if e.Mark != nil {
		c.Mark = copyMark(e.Mark)
	}
	if e.Unmarked != nil {
		u := *e.Unmarked
		c.Unmarked = &u
	}
	if e.Kept != nil {
		k := *e.Kept
		c.Kept = &k
	}
	if e.NeededAsked != nil {
		t := *e.NeededAsked
		c.NeededAsked = &t
	}
	if e.Approval != nil {
		a := *e.Approval
		if a.TurnAt != nil {
			t := *a.TurnAt
			a.TurnAt = &t
		}
		c.Approval = &a
	}
	if e.IdleAt != nil {
		t := *e.IdleAt
		c.IdleAt = &t
	}
	if e.Progress != nil {
		p := *e.Progress
		c.Progress = &p
	}
	if e.AutoRemoved != nil {
		a := *e.AutoRemoved
		if a.UndoneAt != nil {
			t := *a.UndoneAt
			a.UndoneAt = &t
		}
		c.AutoRemoved = &a
	}
	if e.Replaced != nil {
		r := *e.Replaced
		c.Replaced = &r
	}
	c.Hold = copyHold(e.Hold)
	if e.PushFetch != nil {
		f := *e.PushFetch
		c.PushFetch = &f
	}
	if e.LastPush != nil {
		p := *e.LastPush
		p.Lines = append([]string(nil), e.LastPush.Lines...)
		c.LastPush = &p
	}
	if e.LandCheck != nil {
		l := *e.LandCheck
		if l.CI != nil {
			ci := *l.CI
			l.CI = &ci
		}
		l.Landed = append([]string(nil), l.Landed...)
		c.LandCheck = &l
	}
	return c
}

// ParkEvent is one park or resume of a worker. ID is the park record's id.
type ParkEvent struct {
	ID    string    `json:"id"`
	Event string    `json:"event"` // "parked" or "resumed"
	At    time.Time `json:"at"`
	Pane  string    `json:"pane,omitempty"` // the pane it left, or the one it resumed in
	// Freed is the build output cleared at park, in bytes.
	Freed int64 `json:"freed,omitempty"`
}

// NotePark records a park or resume on the entry that follows agentID (once per
// record and event). For a resume, to is the agent's new identity: the entry
// follows it from then on, so its work is observed and reported as before.
// It returns whether anything changed.
func (s *Store) NotePark(agentID string, ev ParkEvent, to *Where) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byAgent(agentID)
	if e == nil {
		return false, nil
	}
	for _, h := range e.ParkHistory {
		if h.ID == ev.ID && h.Event == ev.Event {
			return false, nil
		}
	}
	e.ParkHistory = append(e.ParkHistory, ev)
	if len(e.ParkHistory) > 40 {
		e.ParkHistory = e.ParkHistory[len(e.ParkHistory)-40:]
	}
	if to != nil {
		e.AgentID, e.PaneID = to.AgentID, to.PaneID
		if to.WorkspaceID != "" {
			e.WorkspaceID = to.WorkspaceID
		}
	}
	if ev.Event == "resumed" && e.Status == Archived && e.Archive != nil && ev.At.After(e.Archive.At) {
		unarchiveLocked(e, EvUnarchive, "", "", "its agent was resumed", ev.At.UTC())
	}
	return true, s.save()
}

// Where is where an agent lives now.
type Where struct {
	AgentID, PaneID, WorkspaceID string
}

// Entries returns every entry, oldest first.
func (s *Store) Entries() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Entry, len(s.data.Entries))
	for i, e := range s.data.Entries {
		out[i] = copyEntry(e)
	}
	return out
}

// Get returns the entry with id.
func (s *Store) Get(id string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID == id {
			return copyEntry(e), true
		}
	}
	return Entry{}, false
}

// Find returns the newest entry match accepts.
func (s *Store) Find(match func(*Entry) bool) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.data.Entries) - 1; i >= 0; i-- {
		if e := s.data.Entries[i]; match(e) {
			return copyEntry(e), true
		}
	}
	return Entry{}, false
}

// Add records a new entry (its ID and CreatedAt are set here).
func (s *Store) Add(e Entry) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.ID = newID()
	to := e.Status
	e.Status = ""
	if !setStatus(&e, EvCreate, to) {
		return Entry{}, ErrIllegal
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now().UTC()
	}
	s.data.Entries = append(s.data.Entries, &e)
	return copyEntry(&e), s.save()
}

// active reports whether an entry still has a session to track.
func active(e *Entry) bool { return e.Active() }

// Active reports whether the entry still has a session to track: it is
// running, finished, landing, landed, marked or archived
// (vocab.ActiveStatuses, the list the CLI, the app and the Python module
// share).
func (e Entry) Active() bool {
	return slices.Contains(vocab.ActiveStatuses, string(e.Status))
}

// BetweenPasses reports whether e is a loop worker that is not in a pass
// now: running with a loop, idle since its last pass ended. It also takes
// an entry recorded as finished by a pass end from before loops stayed
// running (no report of its own). Such a worker is waiting for its next
// pass, not finished: the sweep leaves it alone and no finished notice goes
// out for it.
func (e Entry) BetweenPasses() bool {
	if e.Loop == "" {
		return false
	}
	switch e.Status {
	case Running:
		return !e.SawWorking && e.LastPassAt != nil
	case Finished:
		return e.ReportSource != "explicit"
	}
	return false
}

// StandingRole is what e stands by to do ("" when it is not standing): its
// declared Standing role, else its Loop, since a loop implies standing.
func (e Entry) StandingRole() string {
	if e.Standing != "" {
		return e.Standing
	}
	return e.Loop
}

// LoopEvery is the expected time between a loop worker's passes (zero: none set).
func (e Entry) LoopEvery() time.Duration {
	return time.Duration(e.LoopEveryMinutes) * time.Minute
}

// Reported reports whether the worker is stopped with its work reported:
// finished or landed.
func (e Entry) Reported() bool { return e.Status == Finished || e.Status == Landed }

// SetLoop registers an active handoff as a loop worker (text non-empty) with
// the expected time between its passes (every, zero for none), or takes the
// loop off (text empty). A worker recorded as finished by a pass end, with
// no report of its own, goes back to running between passes, and its
// pending finished notice is dropped: it was a pass end, not a finish.
func (s *Store) SetLoop(id, text string, every time.Duration) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if !active(e) {
			return Entry{}, fmt.Errorf("handoff %s is %s, not active", id, e.Status)
		}
		e.Loop, e.LoopEveryMinutes = text, 0
		if text == "" {
			e.Standing = "" // a loop implies standing: clearing it clears both
		} else {
			e.LoopEveryMinutes = int(every / time.Minute)
			if e.Status == Finished && e.ReportSource != "explicit" {
				at := e.FinishedAt
				if !setStatus(e, EvLoop, Running) {
					return copyEntry(e), ErrIllegal
				}
				e.FinishedAt, e.SawWorking = nil, false
				if e.LastPassAt == nil {
					e.LastPassAt = at
				}
				if e.Callback != nil && e.Callback.State == CallbackPending {
					e.Callback = nil
				}
			}
		}
		return copyEntry(e), s.save()
	}
	return Entry{}, fmt.Errorf("no handoff %s", id)
}

// NeededSince is the last word from the worker: its latest progress note
// or report, else its start. A standing worker silent for a week from here
// is asked about once (the server's stillneeded.go).
func (e Entry) NeededSince() time.Time {
	t := e.CreatedAt
	if e.Progress != nil && e.Progress.At.After(t) {
		t = e.Progress.At
	}
	if e.ReportAt != nil && e.ReportAt.After(t) {
		t = *e.ReportAt
	}
	return t
}

// SetNeededAsked records that the "still needed?" to-do asked about the
// quiet spell that began at since. ok is false when there is no such entry.
func (s *Store) SetNeededAsked(id string, since time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		t := since.UTC()
		e.NeededAsked = &t
		return true, s.save()
	}
	return false, nil
}

// SetStanding declares an active handoff's standing role (text non-empty),
// or clears it (text empty). Clearing leaves a loop in place: a loop still
// implies standing until `comebye loop clear` takes it off.
func (s *Store) SetStanding(id, text string) (Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if !active(e) {
			return Entry{}, fmt.Errorf("handoff %s is %s, not active", id, e.Status)
		}
		e.Standing = text
		return copyEntry(e), s.save()
	}
	return Entry{}, fmt.Errorf("no handoff %s", id)
}

// ByAgent returns the active entry for a host-qualified agent id.
func (s *Store) ByAgent(agentID string) (Entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.byAgent(agentID); e != nil {
		return copyEntry(e), true
	}
	return Entry{}, false
}

func (s *Store) byAgent(agentID string) *Entry {
	for i := len(s.data.Entries) - 1; i >= 0; i-- {
		if e := s.data.Entries[i]; e.AgentID == agentID && active(e) && !s.otherInstance(e, agentID) {
			return e
		}
	}
	return nil
}

// otherInstance reports whether the live agent now named agentID belongs to
// another incarnation of the host than the entry's.
func (s *Store) otherInstance(e *Entry, agentID string) bool {
	live, ok := s.inst[agentID]
	return e.HostInstance != "" && ok && live != "" && live != e.HostInstance
}

// LoseInstance settles the unfinished entries (running or landing) of an
// incarnation of host that ended to Lost, with why. Entries already reported
// keep their status: their work was reported, and they stop following the
// host's panes anyway (their HostInstance no longer matches).
func (s *Store) LoseInstance(host, instance, why string) ([]Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if instance == "" {
		return nil, nil
	}
	var out []Entry
	now := time.Now().UTC()
	for _, e := range s.data.Entries {
		if e.Host != host || e.HostInstance != instance || (e.Status != Running && e.Status != Landing) {
			continue
		}
		if !setStatus(e, EvLose, Lost) {
			continue
		}
		e.Error, e.LostAt = why, &now
		e.Callback = nil
		out = append(out, copyEntry(e))
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, s.save()
}

// Backfill gives the active entries that predate instances the instance their
// host has now (hosts maps host -> instance), assuming the machine there is
// the one that ran them, which is what they have always assumed. It returns
// how many it stamped.
func (s *Store) Backfill(hosts map[string]string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.data.Entries {
		if e.HostInstance != "" || !e.Active() {
			continue
		}
		if in := hosts[e.Host]; in != "" {
			e.HostInstance = in
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	return n, s.save()
}

// Marks returns the marks on agents that are not ledger workers.
func (s *Store) Marks() []Mark {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Mark, len(s.data.Marks))
	for i, m := range s.data.Marks {
		out[i] = *copyMark(m)
	}
	return out
}

// SetMark marks an agent ready to remove: its ledger entry when it is a
// worker, else a standalone mark (replacing an earlier one). It returns
// the entry when there is one.
func (s *Store) SetMark(m Mark) (*Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.At.IsZero() {
		m.At = time.Now().UTC()
	}
	m = *copyMark(&m)
	if e := s.byAgent(m.AgentID); e != nil {
		from := e.Status
		if !setStatus(e, EvMark, ReadyToRemove) {
			return nil, ErrIllegal
		}
		if from == Archived {
			// Proposing the removal of archived work: it leaves the archive
			// for the review, and unmarking returns it to what it was before.
			from = unarchiveTarget(e)
			if from == Finished && e.FinishedAt == nil {
				t := m.At
				e.FinishedAt = &t
			}
			leaveArchiveLocked(e, m.By, "marked: "+Truncate(m.Reason, 200), m.At)
		}
		if from != ReadyToRemove {
			e.MarkedFrom = from
		}
		e.Mark, e.Unmarked, e.Kept = &m, nil, nil
		c := copyEntry(e)
		return &c, s.save()
	}
	s.dropUnmarksLocked(m.AgentID)
	s.dropKeptLocked(m.AgentID)
	for i, old := range s.data.Marks {
		if old.AgentID == m.AgentID {
			s.data.Marks[i] = &m
			return nil, s.save()
		}
	}
	s.data.Marks = append(s.data.Marks, &m)
	return nil, s.save()
}

// SetDelivery records pages as capturing an agent's work. A record for the
// same agent (and entry) adds the pages and replaces NotCaptured; one for
// a different incarnation replaces it. It returns the record.
func (s *Store) SetDelivery(d Delivery) (Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d.At = time.Now().UTC()
	d = *copyDelivery(&d)
	for i, old := range s.data.Deliveries {
		if old.AgentID != d.AgentID {
			continue
		}
		if old.EntryID == d.EntryID && (old.Name == d.Name || old.Name == "" || d.Name == "") {
			seen := map[string]bool{}
			var pages []PageRef
			for _, p := range append(append([]PageRef(nil), old.Pages...), d.Pages...) {
				if !seen[p.ID] {
					seen[p.ID] = true
					pages = append(pages, p)
				}
			}
			d.Pages = pages
		}
		s.data.Deliveries[i] = &d
		return d, s.save()
	}
	s.data.Deliveries = append(s.data.Deliveries, &d)
	return d, s.save()
}

// DeliveryOf returns an agent's delivery record, if any.
func (s *Store) DeliveryOf(agentID string) (Delivery, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.data.Deliveries {
		if d.AgentID == agentID {
			return *copyDelivery(d), true
		}
	}
	return Delivery{}, false
}

// SetAsk changes the answer on the agent's mark made at markedAt; a mark
// replaced or cleared since is left alone. It reports whether it changed.
func (s *Store) SetAsk(agentID string, markedAt time.Time, a Ask) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var m *Mark
	if e := s.byAgent(agentID); e != nil && e.Status == ReadyToRemove && e.Mark != nil {
		m = e.Mark
	}
	for _, sm := range s.data.Marks {
		if sm.AgentID == agentID {
			m = sm
		}
	}
	if m == nil || !m.At.Equal(markedAt) {
		return false, nil
	}
	if a.At.IsZero() {
		a.At = time.Now().UTC()
	}
	m.Ask = &a
	return true, s.save()
}

// UpdateAsk changes the answer on the agent's mark made at markedAt in
// place with fn (given a copy; fn returns false to leave it alone). A mark
// replaced or cleared since, or one with no answer, is left alone. It
// reports whether it changed.
func (s *Store) UpdateAsk(agentID string, markedAt time.Time, fn func(a *Ask) bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var m *Mark
	if e := s.byAgent(agentID); e != nil && e.Status == ReadyToRemove && e.Mark != nil {
		m = e.Mark
	}
	for _, sm := range s.data.Marks {
		if sm.AgentID == agentID {
			m = sm
		}
	}
	if m == nil || m.Ask == nil || !m.At.Equal(markedAt) {
		return false, nil
	}
	a := *m.Ask
	a.Items = append([]AskItem(nil), m.Ask.Items...)
	if !fn(&a) {
		return false, nil
	}
	m.Ask = &a
	return true, s.save()
}

// ClearMark unmarks an agent: a worker goes back to finished (or running
// when it never finished). It reports whether there was a mark.
func (s *Store) ClearMark(agentID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	found := false
	if e := s.byAgent(agentID); e != nil && e.Status == ReadyToRemove {
		clearEntryMarkLocked(e)
		found = true
	}
	kept := s.data.Marks[:0]
	for _, m := range s.data.Marks {
		if m.AgentID == agentID {
			found = true
			continue
		}
		kept = append(kept, m)
	}
	s.data.Marks = kept
	if !found {
		return false, nil
	}
	return true, s.save()
}

// Removed records a confirmed removal: the agent's entry becomes removed
// and its standalone mark (if any) is dropped.
func (s *Store) Removed(agentID string, removal json.RawMessage, now time.Time) (*Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out *Entry
	if e := s.byAgent(agentID); e != nil {
		t := now.UTC()
		if !setStatus(e, EvRemove, Removed) {
			return nil, ErrIllegal
		}
		e.RemovedAt, e.Removal = &t, removal
		c := copyEntry(e)
		out = &c
	}
	s.dropMarksLocked(agentID)
	s.dropUnmarksLocked(agentID)
	s.dropKeptLocked(agentID)
	dk := s.data.Deliveries[:0]
	for _, d := range s.data.Deliveries {
		if d.AgentID != agentID {
			dk = append(dk, d)
		}
	}
	s.data.Deliveries = dk
	return out, s.save()
}

// Observe applies an agent list to the running workers: a worker seen
// working is noted, and one that goes idle or done after working is
// finished (and running again if it gets back to work). It returns the
// entries whose final report should be captured now: those that just
// finished and finished ones still without a report.
func (s *Store) Observe(agents []herdr.AgentInfo, now time.Time) []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	byID := make(map[string]*herdr.AgentInfo, len(agents))
	s.inst = make(map[string]string, len(agents))
	for i := range agents {
		byID[agents[i].ID] = &agents[i]
		s.inst[agents[i].ID] = agents[i].Instance
	}
	changed := s.observeKeptLocked(byID, now)
	var capture []Entry
	for _, e := range s.data.Entries {
		if e.Status != Running && e.Status != Landing && !e.Reported() && e.Status != Archived {
			continue
		}
		a := byID[e.AgentID]
		if a == nil {
			continue // not seen is not gone: the hub decides that (FinishGone)
		}
		if e.Origin == "" && a.Origin != "" && (e.AgentName == "" || a.Name == e.AgentName) &&
			(e.HostInstance == "" || a.Instance == "" || a.Instance == e.HostInstance) {
			e.Origin, changed = a.Origin, true // the project's identity, from the live worker
		}
		if e.Status == Archived {
			// Like a landed entry: new work on it starts a new round. Only
			// its own agent counts (a pane id can be reused once it closed).
			if a.Status == herdr.StatusWorking && (e.AgentName == "" || a.Name == e.AgentName) &&
				(e.HostInstance == "" || a.Instance == "" || a.Instance == e.HostInstance) {
				unarchiveLocked(e, EvWork, Running, "", "its agent is working again", now.UTC())
				e.FinishedAt, e.SawWorking, e.Callback = nil, true, nil
				if e.ReportSource != "explicit" {
					e.FinalReport, e.ReportTries, e.ReportAt = "", 0, nil
				}
				changed = true
			}
			continue
		}
		if e.AwaitLandReport && e.Status == Landed && e.LandCheck != nil && now.Sub(e.LandCheck.At) > landReportWait {
			e.AwaitLandReport, changed = false, true
		}
		if e.HostInstance != "" && a.Instance != "" && a.Instance != e.HostInstance {
			// The host name now belongs to another machine: this agent is not
			// the entry's. An unfinished entry is lost; a reported one stays.
			if e.Status == Running || e.Status == Landing {
				t := now.UTC()
				setStatus(e, EvLose, Lost)
				e.LostAt, e.Callback = &t, nil
				e.Error = "its host " + e.Host + " was replaced by another machine (instance " + a.Instance + ")"
				changed = true
			}
			continue
		}
		if e.Status == Landing && e.Approval != nil && e.Approval.Via != "" {
			// A lander on another host lands this work (comebye land
			// --via): what the worker's own pane does is not the landing.
			continue
		}
		if e.Status == Landing {
			// Landing is the worker's own work: it does not start a new
			// round, and going idle after it is the landing report.
			switch a.Status {
			case herdr.StatusWorking:
				if !e.SawWorking && e.FinishedAt == nil {
					e.SawWorking, changed = true, true
				}
			case herdr.StatusIdle, herdr.StatusDone:
				if e.AwaitIdle {
					e.AwaitIdle, e.SawWorking, changed = false, false, true
				}
				if e.SawWorking && e.FinishedAt == nil {
					t := now.UTC()
					e.FinishedAt, e.SawWorking, e.ReportTries, e.ReportSource = &t, false, 0, ""
					if e.FinalReport != "" {
						// The landing turn ended without a landing report: the
						// report on file is the one the landing was approved on,
						// and the turn's last reply is newer.
						markPass(e, t)
					}
					changed = true
					capture = append(capture, copyEntry(e))
				} else if e.FinishedAt != nil && e.FinalReport == "" && e.ReportTries < maxReportTries {
					capture = append(capture, copyEntry(e))
				} else if e.PassCapturePending() {
					capture = append(capture, copyEntry(e))
				}
			}
			continue
		}
		if e.AwaitLandReport && e.Status == Landed {
			// The work reached the base before the worker said so: it is
			// still on its landing turn (watching CI, writing the report).
			continue
		}
		switch a.Status {
		case herdr.StatusWorking:
			if !e.SawWorking {
				e.SawWorking, changed = true, true
			}
			if e.IdleAt != nil {
				e.IdleAt, changed = nil, true
			}
			if e.Reported() && !(e.AwaitIdle && e.FinishedAt != nil && now.Sub(*e.FinishedAt) < reportTurnGrace) {
				// A new round. The worker's own report stays until it files
				// another: what it says next on going idle is not a report
				// (SetReport leaves an explicit one alone). A guessed report
				// is cleared, to be guessed again.
				if e.ReportSource != "explicit" {
					e.FinalReport, e.ReportTries, e.ReportAt = "", 0, nil
				}
				setStatus(e, EvWork, Running)
				e.FinishedAt, e.Callback = nil, nil
				changed = true
			}
		case herdr.StatusIdle, herdr.StatusDone:
			if e.Reported() && e.AwaitIdle {
				e.AwaitIdle, e.SawWorking, changed = false, false, true
			}
			if e.Status == Running && e.SawWorking && e.Loop != "" {
				// A loop worker's pass ended: it is between passes, not
				// finished. Only its own report finishes it.
				t := now.UTC()
				e.SawWorking, e.LastPassAt = false, &t
				markPass(e, t)
				changed = true
				capture = append(capture, copyEntry(e))
			} else if e.Status == Running && e.SawWorking && notStoppedYet(e, now) {
				// Not finished yet. Its reply is kept beside the report
				// meanwhile, for a reader and in case its pane closes.
				if e.IdleAt == nil {
					t := now.UTC()
					e.IdleAt, changed = &t, true
					markPass(e, t)
				}
				if e.PassCapturePending() {
					capture = append(capture, copyEntry(e))
				}
			} else if e.Status == Running && e.SawWorking {
				finishStopped(e, now, true)
				changed = true
				capture = append(capture, copyEntry(e))
			} else if e.Reported() && e.FinalReport == "" && e.ReportTries < maxReportTries {
				capture = append(capture, copyEntry(e))
			} else if e.PassCapturePending() {
				capture = append(capture, copyEntry(e))
			}
		default:
			if e.IdleAt != nil {
				e.IdleAt, changed = nil, true
			}
		}
	}
	if changed {
		_ = s.save()
	}
	return capture
}

// Queued lists the handoffs waiting for earlier steps, oldest first.
func (s *Store) Queued() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.data.Entries {
		if e.Status == Waiting {
			out = append(out, copyEntry(e))
		}
	}
	return out
}

// PendingCallbacks lists the finished entries whose callback is waiting.
func (s *Store) PendingCallbacks() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.data.Entries {
		if e.Reported() && e.Callback != nil && e.Callback.State == CallbackPending {
			out = append(out, copyEntry(e))
		}
	}
	return out
}

// CallbackTried counts a failed delivery attempt on a pending callback.
func (s *Store) CallbackTried(id string, at time.Time) error {
	return s.setCallback(id, at, func(c *Callback) { c.Tries++ })
}

// CallbackDone settles a pending callback as delivered (to) or expired.
// at is the callback's queue time: a worker that finished again since
// has a newer callback, which this leaves alone.
func (s *Store) CallbackDone(id string, at time.Time, state, to string, now time.Time) error {
	return s.setCallback(id, at, func(c *Callback) { settleCallback(c, state, to, now) })
}

func (s *Store) setCallback(id string, at time.Time, fn func(*Callback)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID == id && e.Callback != nil && e.Callback.State == CallbackPending && e.Callback.At.Equal(at) {
			fn(e.Callback)
			if e.Callback.State != CallbackPending {
				// Told (or given up on): remember what the notice covered.
				e.Noticed, e.NoticeSeq = true, e.Callback.Seq
			}
			return s.save()
		}
	}
	return nil
}

// PushFetch is one fetch-and-push of a push-less host's branch. A failure
// is a note (Note says why); it never fails the handoff or a landing.
type PushFetch struct {
	At        time.Time `json:"at"`
	ReportSeq int       `json:"report_seq"`
	Via       string    `json:"via,omitempty"` // the provisioner node that ran it
	Branch    string    `json:"branch"`
	OK        bool      `json:"ok"`
	Tip       string    `json:"tip,omitempty"`    // the commit now on origin
	Pushed    string    `json:"pushed,omitempty"` // pushed, or same (already there)
	Note      string    `json:"note,omitempty"`
}

// SetPushFetch records a fetch-and-push on the entry. ok is false when
// there is no such entry.
func (s *Store) SetPushFetch(id string, f PushFetch) (Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID == id {
			e.PushFetch = &f
			return copyEntry(e), true, s.save()
		}
	}
	return Entry{}, false, nil
}

// Push is one push the user approved with a passkey: the host ran a plain
// `git push REMOTE TIP:refs/heads/BRANCH` once, never forced or retried.
type Push struct {
	At       time.Time `json:"at"`
	Approval string    `json:"approval,omitempty"` // the passkey approval it spent
	Host     string    `json:"host"`
	Remote   string    `json:"remote"`
	URL      string    `json:"url"`
	Branch   string    `json:"branch"`
	Tip      string    `json:"tip"`
	OK       bool      `json:"ok"`
	// Outcome is pushed (a new branch or a fast-forward), up_to_date,
	// rejected (the remote moved: look again), refused (nothing ran: the
	// URL changed, or the host would not push), timeout (the SSH agent did
	// not sign in time, or the push ran too long) or failed.
	Outcome string `json:"outcome"`
	// Lines are git's last lines of output.
	Lines []string `json:"lines,omitempty"`
}

// SetLastPush records a push on the entry. ok is false when there is no
// such entry.
func (s *Store) SetLastPush(id string, p Push) (Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID == id {
			e.LastPush = &p
			return copyEntry(e), true, s.save()
		}
	}
	return Entry{}, false, nil
}

// Report records a worker's explicit report: the agent's active entry is
// finished now with the report (capped), without waiting to see it go idle.
// A second report while still finished replaces the text and queues no
// second callback; the very same text again changes nothing. ok is false when the agent has no running or finished
// entry.
func (s *Store) Report(agentID, text string, now time.Time) (Entry, bool, error) {
	return s.ReportWith(agentID, text, false, now)
}

// ReportWith is Report, with asIs saying the worker sent the text past the
// format check (Entry.ReportAsIs); a report recorded without it clears
// the mark.
func (s *Store) ReportWith(agentID, text string, asIs bool, now time.Time) (Entry, bool, error) {
	return s.ReportFields(agentID, text, asIs, nil, now)
}

// ReportFields is ReportWith, with the structured fields the worker sent
// beside the text (Entry.ReportFields); nil clears them. The same text
// with other fields is a new report, not the same one again.
func (s *Store) ReportFields(agentID, text string, asIs bool, f *report.Fields, now time.Time) (Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byAgent(agentID)
	if e == nil || (e.Status != Running && e.Status != Landing && e.Status != ReadyToRemove && e.Status != Archived && !e.Reported()) {
		return Entry{}, false, nil
	}
	if e.Status == Archived {
		// An archived worker that reports is at work again: a new round.
		unarchiveLocked(e, EvReport, Finished, "", "it reported", now.UTC())
	}
	// A marked worker (or one that landed) that sends the very same text
	// again has told the requester nothing new: the mark no longer holds,
	// but the round and the notice do not repeat.
	again := (e.Status == Finished || e.Status == ReadyToRemove || e.Status == Landed) && e.ReportSource == "explicit" && e.FinalReport == TruncateReport(text, MaxReport) && sameFields(e.ReportFields, f)
	if !again && e.Kept != nil && now.After(e.Kept.At) {
		// A new report ends the round the user kept it for.
		endKeepLocked(e)
	}
	if e.Status == ReadyToRemove {
		// A marked worker that reports again is at work again: the mark
		// no longer holds, and this is a new round's report.
		setStatus(e, EvReport, Finished)
		e.Mark, e.MarkedFrom = nil, ""
		if e.FinishedAt == nil {
			// Marked while landing: the same report again still finishes
			// it, as of now.
			t := now.UTC()
			e.FinishedAt = &t
		}
	}
	t := now.UTC()
	if e.Status == Landing {
		// The landing report: the hub checks the work before it counts
		// as landed (SetLandCheck), and tells the requester then.
		e.FinishedAt = &t
		e.FinalReport, e.ReportSource, e.ReportTries = TruncateReport(text, MaxReport), "explicit", 0
		freshReport(e, t)
		e.ReportAsIs, e.ReportFields = asIs, f
		e.AwaitIdle, e.SawWorking = true, false
		return copyEntry(e), true, s.save()
	}
	if e.Status == Landed && e.AwaitLandReport {
		// The landing report of a landing the hub already found on the
		// base: it completes that turn, it does not start a new round.
		e.AwaitLandReport, e.AwaitIdle, e.SawWorking = false, true, false
		e.FinishedAt = &t
		e.FinalReport, e.ReportSource, e.ReportTries = TruncateReport(text, MaxReport), "explicit", 0
		freshReport(e, t)
		e.ReportAsIs, e.ReportFields = asIs, f
		return copyEntry(e), true, s.save()
	}
	if again && e.NewerReply() {
		// The same report filed again after a later reply: nothing new to
		// tell the requester, but the worker stands by it now, so it is
		// the current one again.
		freshReport(e, t)
		e.ReportAsIs, e.ReportFields = asIs, f
		return copyEntry(e), true, s.save()
	}
	if e.Status == Landed && again {
		return copyEntry(e), true, nil // the same text: still landed, nothing new
	}
	if e.Status == Landed {
		if e.AwaitIdle {
			// Still the landing turn (a corrected landing report).
			e.FinalReport, e.ReportTries = TruncateReport(text, MaxReport), 0
			freshReport(e, t)
			e.ReportAsIs, e.ReportFields = asIs, f
			return copyEntry(e), true, s.save()
		}
		setStatus(e, EvReport, Finished) // a report after landing is a new round's
	}
	if again {
		// The same report again: nothing new to tell the requester.
		return copyEntry(e), true, nil
	}
	if refile(e, t) {
		// A corrected report in the same turn (say after a format
		// warning): it replaces the one on file, and the notice for that
		// one (pending or delivered) covers it; the requester reads the
		// report on file, which is this one now.
		e.ReportSeq++
		if e.Callback != nil && e.Callback.Seq == e.ReportSeq-1 {
			e.Callback.Seq = e.ReportSeq
		}
		if e.Noticed && e.NoticeSeq == e.ReportSeq-1 {
			e.NoticeSeq = e.ReportSeq
		}
		e.FinalReport, e.ReportTries = TruncateReport(text, MaxReport), 0
		freshReport(e, t)
		e.ReportAsIs, e.ReportFields = asIs, f
		return copyEntry(e), true, s.save()
	}
	e.ReportSeq++
	setStatus(e, EvReport, Finished)
	e.FinishedAt, e.IdleAt = &t, nil
	queueNotice(e, t)
	e.FinalReport, e.ReportSource, e.ReportTries = TruncateReport(text, MaxReport), "explicit", 0
	freshReport(e, t)
	e.ReportAsIs, e.ReportFields = asIs, f
	e.AwaitIdle, e.SawWorking = true, false
	return copyEntry(e), true, s.save()
}

// Note records a worker's progress note: what it is doing now, not a
// report. It never finishes, lands or fails an entry and queues no notice
// (so `comebye report --progress` is safe to use at any point of landing).
// ok is false when the agent has no entry that is running, landing or
// finished.
func (s *Store) Note(agentID, text, phase string, now time.Time) (Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byAgent(agentID)
	if e == nil || (e.Status != Running && e.Status != Landing && e.Status != Finished && e.Status != Landed && e.Status != Archived) {
		return Entry{}, false, nil
	}
	if e.Status == Archived {
		// A progress note is work: it comes back to the board.
		unarchiveLocked(e, EvNote, Running, "", "it sent a progress note", now.UTC())
		e.FinishedAt = nil
	}
	e.Progress = &Progress{Text: Truncate(strings.TrimSpace(text), MaxProgress), Phase: phase, At: now.UTC()}
	return copyEntry(e), true, s.save()
}

// refile says whether a report at t corrects the explicit report on file
// in the same turn: the entry is finished on that report, the worker has
// not gone idle since (AwaitIdle), no reply came after it, and it is less
// than ReportRefileWindow old.
func refile(e *Entry, t time.Time) bool {
	return e.Status == Finished && e.ReportSource == "explicit" && e.AwaitIdle &&
		e.LandCheck == nil && e.ReportAt != nil && !e.NewerReply() &&
		t.Sub(*e.ReportAt) < ReportRefileWindow
}

// queueNotice queues the requester's "your worker finished" notice when
// there is something new for it: the worker filed a report since the last
// notice, or it was never told about this entry at all (a worker that
// forgets to report still surfaces once). A notice already waiting is
// left alone (it points at the newest report). Going idle again without a
// new report queues nothing.
func queueNotice(e *Entry, at time.Time) {
	if e.ReplyTo == nil {
		return
	}
	if e.Callback != nil && e.Callback.State == CallbackPending {
		return
	}
	if e.Noticed && e.ReportSeq <= e.NoticeSeq {
		return
	}
	e.Callback = &Callback{State: CallbackPending, At: at, Seq: e.ReportSeq}
}

// ReportPending reports whether the entry's final report is still being
// looked for (so a message that points at it should wait).
func (e Entry) ReportPending() bool {
	return e.FinalReport == "" && e.ReportTries < maxReportTries
}

// StartLanding records the user's OK to land a finished worker's work
// (relayed by `comebye land`) and moves it to landing. A landing that has
// not reported yet may be started again (a retry); its approval is
// replaced. ok is false when the agent has no finished entry with a
// report, or a landing that already reported.
func (s *Store) StartLanding(agentID string, a Approval) (Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byAgent(agentID)
	switch {
	case e == nil:
		return Entry{}, false, nil
	case e.Status == Finished && e.FinalReport != "":
		a.ReportedAt = e.FinishedAt
	case e.Status == Landing && e.FinishedAt == nil && e.Approval != nil:
		a.ReportedAt = e.Approval.ReportedAt
		if a.Lander == "" && a.Via != "" && a.Via == e.Approval.Via {
			// A second ask for the landing already under way (the user's answer
			// and a shepherd's own `land`) is the same landing: its lander stays.
			a.Lander = e.Approval.Lander
		}
	default:
		return copyEntry(e), false, nil
	}
	if a.At.IsZero() {
		a.At = time.Now().UTC()
	}
	if old := e.Approval; e.Status == Landing && old != nil && old.Queued && old.Base == a.Base {
		a.Queued, a.QueueSeq, a.TurnAt = true, old.QueueSeq, old.TurnAt // a retry keeps its place
	} else {
		a.Queued, a.QueueSeq, a.TurnAt = true, s.nextSeq(), nil
	}
	if !setStatus(e, EvLand, Landing) {
		return copyEntry(e), false, ErrIllegal
	}
	e.Approval, e.FinishedAt = &a, nil
	s.grantLocked(a.Base, e, a.At)
	e.SawWorking, e.AwaitIdle = false, false
	e.LandCheck, e.Progress, e.AwaitLandReport = nil, nil, false
	return copyEntry(e), true, s.save()
}

// SetLander records the lander the hub started for a landing through
// another host (Approval.Via). ok is false when the entry is not landing
// through one, or already names a lander.
func (s *Store) SetLander(id, lander string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if e.Status != Landing || e.Approval == nil || e.Approval.Via == "" || e.Approval.Lander != "" {
			return false, nil
		}
		e.Approval.Lander = lander
		return true, s.save()
	}
	return false, nil
}

// EndLanderTurn ends the landing turn of work a lander landed (the hub
// found it on the base before the lander reported, AwaitLandReport): the
// lander has reported or is gone, so the slot passes on. The worker's own
// report is not waited for: it did not land it.
func (s *Store) EndLanderTurn(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if e.Status != Landed || !e.AwaitLandReport || e.Approval == nil || e.Approval.Via == "" {
			return false, nil
		}
		e.AwaitLandReport = false
		return true, s.save()
	}
	return false, nil
}

// CancelLanding undoes StartLanding when the land prompt could not be
// sent: a landing that has not started working goes back to finished.
func (s *Store) CancelLanding(agentID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.byAgent(agentID)
	if e == nil || e.Status != Landing || e.FinishedAt != nil || e.SawWorking || e.Approval == nil || e.Approval.ReportedAt == nil {
		return false, nil
	}
	if !setStatus(e, EvCancelLanding, Finished) {
		return false, ErrIllegal
	}
	e.FinishedAt = e.Approval.ReportedAt
	e.Approval = nil
	return true, s.save()
}

// LandingsToCheck lists the entries whose landing is still open: landings
// not settled yet (reported or not: the work may reach the base before the
// worker says so), and landed entries whose CI has not ended or whose
// ended CI the requester has yet to be told of (CIUntold).
func (s *Store) LandingsToCheck() []Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Entry
	for _, e := range s.data.Entries {
		switch {
		case e.Status == Landing && e.Approval != nil:
			out = append(out, copyEntry(e))
		case e.Status == Landed && e.LandCheck != nil && e.LandCheck.OK && (!e.LandCheck.CI.Settled() || e.CIUntold()):
			out = append(out, copyEntry(e))
		}
	}
	return out
}

// SetLandCheck applies a check of a landing. sig is the report the check
// was made for (the entry's FinishedAt then; nil: none yet): a check made
// for an older report than the entry's now is dropped.
//
//   - OK: the entry is landed now (even before the worker's own landing
//     report) and the requester is told.
//   - Not OK, and c.State is LandFailed: back to finished with the verdict,
//     and the requester is told.
//   - Not OK otherwise (LandPending): the entry stays landing; the check
//     is recorded for the card, and nothing is sent.
//
// A landing that went back to work or was marked since is left alone.
func (s *Store) SetLandCheck(id string, sig *time.Time, c LandCheck) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if e.Status != Landing || !sameTime(e.FinishedAt, sig) {
			return false, nil
		}
		if c.At.IsZero() {
			c.At = time.Now().UTC()
		}
		c.Landed = append([]string(nil), c.Landed...)
		switch {
		case c.OK:
			c.State = LandLanded
			setStatus(e, EvLandCheck, Landed)
			e.Progress = nil
			e.AwaitLandReport = e.FinishedAt == nil
		case c.StateOf() == LandFailed:
			c.State = LandFailed
			setStatus(e, EvLandCheck, Finished)
			if e.FinishedAt == nil {
				// stopped without ever reporting: the failure is as of now
				t := c.At
				e.FinishedAt = &t
			}
			e.Progress = nil
		default:
			if old := e.LandCheck; old != nil && old.State == LandPending && old.Verdict == c.Verdict && old.Unmerged == c.Unmerged && old.Unpushed == c.Unpushed && old.Stopped == c.Stopped {
				// nothing new: keep the entry as it is, but note the time
				old.At, old.Reason = c.At, c.Reason
				return true, s.save()
			}
		}
		e.LandCheck = &c
		if c.StateOf() != LandPending && e.ReplyTo != nil {
			e.Callback = &Callback{State: CallbackPending, At: c.At, Seq: e.ReportSeq}
		}
		return true, s.save()
	}
	return false, nil
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// CIHeld reports whether the requester's notice of a failed CI waits: the
// worker has not filed its landing report, so it is still on its turn,
// rerunning the failed jobs once and reverting its own commits if they
// fail again. Its report (or the end of AwaitLandReport) lets the notice go,
// and the notice then says whether it reverted.
func CIHeld(e Entry, ci CI) bool {
	return ci.State == CIFailure && e.Status == Landed && e.AwaitLandReport
}

// CIUntold reports whether a landed entry's CI ended in a failure the
// requester has not been told of yet (held while the worker is on its
// turn, CIHeld): the hub keeps reading CI, which a rerun may turn green,
// and whether the worker reverted.
func (e Entry) CIUntold() bool {
	l := e.LandCheck
	return e.ReplyTo != nil && l != nil && l.CI != nil && l.CI.State == CIFailure && !l.CI.Told
}

// SetLandCI records the CI state of a landed entry's commit. When CI has
// just ended (success or failure) the requester is told once more; a
// failure only once the worker is off its turn (CIHeld).
func (s *Store) SetLandCI(id string, ci CI) (Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id || e.Status != Landed || e.LandCheck == nil {
			continue
		}
		if ci.At.IsZero() {
			ci.At = time.Now().UTC()
		}
		old := e.LandCheck.CI
		if old != nil {
			ci.Told = old.Told
		}
		changed := old == nil || old.State != ci.State || old.URL != ci.URL || old.SHA != ci.SHA || old.Revert != ci.Revert || old.RevertSHA != ci.RevertSHA
		if ci.Settled() && !ci.Told && e.ReplyTo != nil && !CIHeld(*e, ci) {
			ci.Told = true
			e.Callback = &Callback{State: CallbackPending, At: ci.At, Seq: e.ReportSeq}
		}
		e.LandCheck.CI = &ci
		if !changed && ci.Told == (old != nil && old.Told) {
			return copyEntry(e), false, nil
		}
		return copyEntry(e), true, s.save()
	}
	return Entry{}, false, nil
}

// SetReport stores a captured final report for an entry that is still
// finished (since finishedAt), counting the attempt.
func (s *Store) SetReport(id string, finishedAt *time.Time, report string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if e.ReportSource == "explicit" {
			return nil // the worker's own report is not replaced by a guess
		}
		if e.FinishedAt == nil || finishedAt == nil || !e.FinishedAt.Equal(*finishedAt) {
			return nil // it went back to work meanwhile
		}
		e.ReportTries++
		e.FinalReport = TruncateReport(report, MaxReport)
		if report != "" {
			freshReport(e, *finishedAt)
		}
		return s.save()
	}
	return nil
}

// SetPassReport stores the last reply of a turn that ended without a report
// (see LastPassReport), for the turn that ended at at, counting the attempt.
// An empty reply keeps the one before.
func (s *Store) SetPassReport(id string, at time.Time, reply string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.data.Entries {
		if e.ID != id {
			continue
		}
		if e.PassCaptureAt == nil || !e.PassCaptureAt.Equal(at) {
			return nil // a newer turn, or a report, since
		}
		e.PassTries++
		if strings.TrimSpace(reply) != "" {
			t := at.UTC()
			e.LastPassReport, e.LastPassReportAt = TruncateReport(reply, MaxReport), &t
			e.PassCaptureAt, e.PassTries = nil, 0
		} else if e.PassTries >= maxReportTries {
			e.PassCaptureAt, e.PassTries = nil, 0
		}
		return s.save()
	}
	return nil
}

// markPass asks for the last reply of the turn that ended at t.
func markPass(e *Entry, t time.Time) {
	e.PassCaptureAt, e.PassTries = &t, 0
}

// sameFields says whether two reports' fields say the same.
func sameFields(a, b *report.Fields) bool {
	if a == nil || b == nil {
		return a == b
	}
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// freshReport stamps a report just written at t: any reply kept beside the
// old one is older now, and a capture still waiting for one is moot.
func freshReport(e *Entry, t time.Time) {
	at := t.UTC()
	e.ReportAsIs = false
	e.ReportFields = nil
	e.ReportAt = &at
	e.GoneAt = nil
	e.LastPassReport, e.LastPassReportAt = "", nil
	e.PassCaptureAt, e.PassTries = nil, 0
}

// PassCapturePending reports whether the last reply of a turn that ended
// without a report is still to be captured.
func (e Entry) PassCapturePending() bool {
	return e.PassCaptureAt != nil && e.PassTries < maxReportTries
}

// NewerReply reports whether the entry holds a reply newer than its report
// (LastPassReport): a reader shows it beside the report.
func (e Entry) NewerReply() bool {
	if e.LastPassReport == "" || e.LastPassReportAt == nil {
		return false
	}
	return e.ReportAt == nil || e.LastPassReportAt.After(*e.ReportAt)
}

// Truncate cuts s to at most n bytes on a rune boundary, marking the cut.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + "\n\n[… truncated]"
}

// reportCut marks the text TruncateReport took out of a report.
const reportCut = "\n\n[… cut]\n\n"

// TruncateReport cuts a report to at most n bytes by taking text out of
// its middle, so its last section (the decisions) survives along with its
// first (the summary). Each kept part ends or starts on a line where one is
// near, and always on a rune boundary.
func TruncateReport(s string, n int) string {
	if len(s) <= n {
		return s
	}
	keep := n - len(reportCut)
	if keep <= 0 {
		return Truncate(s, n)
	}
	head, tail := keep/2, len(s)-(keep-keep/2)
	if i := strings.LastIndexByte(s[:head], '\n'); i >= 0 && head-i < 512 {
		head = i + 1
	}
	if i := strings.IndexByte(s[tail:], '\n'); i >= 0 && i < 512 {
		tail += i + 1
	}
	for head > 0 && (s[head]&0xC0) == 0x80 {
		head--
	}
	for tail < len(s) && (s[tail]&0xC0) == 0x80 {
		tail++
	}
	return s[:head] + reportCut + s[tail:]
}

// DisposablePurposes are the handoff purposes whose branch is not meant to
// merge: the report is the deliverable.
var DisposablePurposes = []string{"research", "plan", "review", "spike", "poc", "eval", "test"}

// purposeAliases are other names accepted for a purpose.
var purposeAliases = map[string]string{"smoke": "test"}

// NormalizePurpose maps an alias ("smoke") to its purpose and trims p;
// anything else is returned as is.
func NormalizePurpose(p string) string {
	p = strings.TrimSpace(p)
	if a, ok := purposeAliases[p]; ok {
		return a
	}
	return p
}

// DisposablePurpose reports whether p is one of them (or an alias of one).
func DisposablePurpose(p string) bool {
	return slices.Contains(DisposablePurposes, NormalizePurpose(p))
}

// Where an entry's purpose came from (Entry.PurposeSource).
const (
	PurposeFromFlag   = "flag"
	PurposeFromBranch = "branch"
	PurposeFromNone   = "none"
)

// purposePrefixes are the branch prefixes that, absent a declared purpose,
// say the branch is not meant to merge, and the purpose each one implies.
// docs/ is work to land, so it is not here.
var purposePrefixes = []struct{ prefix, purpose string }{
	{"research/", "research"}, {"investigate/", "research"},
	{"plan/", "plan"}, {"rfc/", "plan"}, {"rfc-", "plan"}, {"spec/", "plan"},
	{"review/", "review"}, {"audit/", "review"},
	{"spike/", "spike"},
	{"poc/", "poc"}, {"proto/", "poc"},
	{"eval/", "eval"},
	{"test/", "test"}, {"smoke/", "test"},
}

// BranchPurpose is the purpose the branch name implies, or "" for work
// meant to land.
func BranchPurpose(branch string) string {
	for _, p := range purposePrefixes {
		if strings.HasPrefix(branch, p.prefix) {
			return p.purpose
		}
	}
	return ""
}

// InferPurpose is the purpose a handoff records, and its source: the
// declared one when it names one, else what the branch prefix implies.
func InferPurpose(declared, branch string) (purpose, source string) {
	if d := NormalizePurpose(declared); d != "" {
		return d, PurposeFromFlag
	}
	if p := BranchPurpose(branch); p != "" {
		return p, PurposeFromBranch
	}
	return "", PurposeFromNone
}

// PurposeOf is the purpose of work with this recorded purpose and branch:
// the recorded one, else (an entry from before purposes were recorded at
// handoff, or one recorded as "none") the branch prefix's. "" means work
// meant to land.
func PurposeOf(purpose, branch string) string {
	if p := NormalizePurpose(purpose); p != "" {
		return p
	}
	return BranchPurpose(branch)
}

// EffectivePurpose is PurposeOf for an entry. The board, the sweep and
// the land command read it instead of e.Purpose.
func EffectivePurpose(e Entry) string { return PurposeOf(e.Purpose, e.Branch) }
