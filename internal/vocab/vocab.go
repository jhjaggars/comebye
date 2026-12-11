// Package vocab holds the hub's fixed vocabularies that the server and the
// CLI share: event kinds, to-do kinds and states, review note kinds and
// thinking levels. The CLI checks a flag's value against these lists before
// it reaches the hub, so a value the hub knows is never refused for being
// missing from a copy.
package vocab

import "regexp"

// Event kinds: what the hub's log (GET /api/log, `comebye log --kind`)
// records. Every one is in EventKinds (vocab_test.go holds it).
const (
	EventLanded      = "landed"       // work landed (CI not failed)
	EventPark        = "park"         // an idle agent parked automatically
	EventAutoremove  = "autoremove"   // a session removed (or its record cleared) automatically
	EventCleanup     = "cleanup"      // finished work cleaned up automatically
	EventSweep       = "sweep"        // a sweep marked, removed or deleted something
	EventBlocked     = "blocked"      // an agent is waiting on the user at a dialog
	EventUnblocked   = "unblocked"    // that dialog cleared
	EventHeld        = "held"         // a queued prompt still held for typing
	EventRelay       = "relay"        // an answer relayed to the waiting agent
	EventRelayFailed = "relay-failed" // the hub could not; the coordinator was told
	EventArchive     = "archive"      // work archived, restored or left the archive
	EventPushFetch   = "push-fetch"   // the hub brought a push-less host's branch back, or could not
)

// EventKinds are every event kind, in the order the CLI lists them.
var EventKinds = []string{
	EventLanded, EventPark, EventAutoremove, EventCleanup, EventSweep, EventBlocked, EventUnblocked,
	EventHeld, EventRelay, EventRelayFailed, EventArchive, EventPushFetch,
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

// ModelName is what a model name may look like. The name is typed into an
// agent's pane by a shell, so it stays within characters no shell treats
// specially. The server checks launch requests with it, and the pi model
// refresh (internal/pimodels) keeps only gateway ids that pass it.
var ModelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
