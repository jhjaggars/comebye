// Package vocab holds the hub's fixed vocabularies that the server and the
// CLI share: event kinds, to-do kinds and states, review note kinds and
// thinking levels. The CLI checks a flag's value against these lists before
// it reaches the hub, so a value the hub knows is never refused for being
// missing from a copy.
package vocab

import (
	"regexp"
	"slices"
)

// Event kinds: what the hub's log (GET /api/log, `comebye log --kind`)
// records. Every one is in EventKinds (vocab_test.go holds it).
const (
	EventLanded       = "landed"        // work landed (CI not failed)
	EventPark         = "park"          // an idle agent parked automatically
	EventAutoremove   = "autoremove"    // a session removed (or its record cleared) automatically
	EventCleanup      = "cleanup"       // in older logs: the hub marked landed work
	EventSweep        = "sweep"         // a sweep marked, removed or deleted something
	EventBlocked      = "blocked"       // an agent is waiting on the user at a dialog
	EventUnblocked    = "unblocked"     // that dialog cleared
	EventHeld         = "held"          // a queued prompt still held for typing
	EventRelay        = "relay"         // an answer relayed to the waiting agent
	EventRelayFailed  = "relay-failed"  // the hub could not; the coordinator was told
	EventArchive      = "archive"       // work archived, restored or left the archive
	EventPushFetch    = "push-fetch"    // the hub brought a push-less host's branch back, or could not
	EventDecisionDiff = "decision-diff" // the new session decider (internal/lifecycle) disagreed with the rule in force
)

// EventKinds are every event kind, in the order the CLI lists them.
var EventKinds = []string{
	EventLanded, EventPark, EventAutoremove, EventCleanup, EventSweep, EventBlocked, EventUnblocked,
	EventHeld, EventRelay, EventRelayFailed, EventArchive, EventPushFetch, EventDecisionDiff,
}

// To-do states.
const (
	TodoOpen     = "open"     // waiting for the user (or for someone to do it)
	TodoAnswered = "answered" // the answer is in; it has still to reach whoever waits
	TodoDone     = "done"     // the answer was relayed / the action happened
	TodoDropped  = "dropped"
	// TodoSuperseded is a decision set a newer set replaced (todo set create --replaces).
	TodoSuperseded = "superseded"
)

// TodoStates are every to-do state.
var TodoStates = []string{TodoOpen, TodoAnswered, TodoDone, TodoDropped, TodoSuperseded}

// TodoApproval is the kind of an approval item, which POST /api/approvals
// makes; it is never filed with `todo add`.
const TodoApproval = "approval"

// TodoAddKinds are the kinds `todo add` (POST /api/todos) files.
var TodoAddKinds = []string{"decision", "action", "followup", "review", "release"}

// ReviewNoteKinds are the kinds of note a review verdict carries.
var ReviewNoteKinds = []string{"fix", "idea", "looks_off"}

// ThinkingLevels are pi's --thinking values.
var ThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// ModelKinds are the agent kinds that take a model at launch, in the order
// they are shown (`comebye models --kind`).
var ModelKinds = []string{"pi", "claude", "codex", "gemini", "opencode", "goose"}

// ModelRequiredKinds are the kinds a handoff must name a model for (the
// empty kind, the host's default, is one: it is claude unless the host says
// otherwise). Every other kind starts on its own default.
var ModelRequiredKinds = []string{"claude", "pi"}

// ModelRequired says whether a handoff of this kind must name its model.
func ModelRequired(kind string) bool {
	return kind == "" || slices.Contains(ModelRequiredKinds, kind)
}

// ModelRequiredMessage is what a handoff without a model is told: how to
// pick one. The hub and the CLI both say it.
func ModelRequiredMessage(kind string) string {
	const pick = "pass --model sonnet for ordinary fixes, landers, docs, tests and research; " +
		"--model opus for hard design, a cross-cutting refactor, or debugging a Sonnet worker has already failed at"
	if kind == "pi" {
		return "a handoff to pi must choose a model: pass --model with the cheapest one in `comebye models --host H --kind pi` that can do the task (a stronger one for hard design or debugging)"
	}
	return "a handoff must choose a model: " + pick + " (the names `comebye models` lists; pi takes one from its own list)"
}

// Handoff statuses. The ledger (internal/ledger) owns the statuses
// themselves; these are the two groups of them that the hub, the CLI, the
// app (web/app.js) and the Python module (internal/apipy) all use. Each copy
// sits in a marked block (vocab:begin NAME ... vocab:end NAME) that
// blocks_test.go compares with these lists.
//
// ActiveStatuses have a session to track: running, finished, landing,
// landed, marked (ready_to_remove) or archived.
var ActiveStatuses = []string{"running", "finished", "landing", "landed", "ready_to_remove", "archived"}

// BoardStatuses are the active ones that are on the board: every active
// status but archived. The app's board and the CLI's lists leave archived
// work out on purpose (`comebye shelved` and the Shelved view show it).
var BoardStatuses = []string{"running", "finished", "landing", "landed", "ready_to_remove"}

// Id patterns, unanchored: a Page id and a to-do id. Anchor them (^…$) to
// check a whole argument, or use them bare to find one in text.
const (
	PageIDPattern = `pg_[0-9a-f]{10}`
	TodoIDPattern = `t[0-9a-f]{10}`
)

// ModelName is what a model name may look like. The name is typed into an
// agent's pane by a shell, so it stays within characters no shell treats
// specially. The server checks launch requests with it, and the pi model
// refresh (internal/pimodels) keeps only gateway ids that pass it.
var ModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
