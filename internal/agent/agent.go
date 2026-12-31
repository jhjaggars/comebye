// Package agent holds the records that describe an agent: who it is, what
// it is doing and where it works. They were herdr's; they live here so that
// comebye's own code can use them without the herdr client (plan "Drop
// herdr", issue 166). The JSON is the same as before the move.
package agent

import "time"

// AgentStatus is an agent's lifecycle state (herdr's values, kept as they are).
type AgentStatus string

const (
	StatusIdle    AgentStatus = "idle"
	StatusWorking AgentStatus = "working"
	StatusBlocked AgentStatus = "blocked"
	StatusDone    AgentStatus = "done"
	StatusUnknown AgentStatus = "unknown"
)

// AgentSessionInfo references the agent's own session (e.g. a Pi JSONL file).
type AgentSessionInfo struct {
	Source string `json:"source"`
	Agent  string `json:"agent"`
	Kind   string `json:"kind"` // "id" | "path"
	Value  string `json:"value"`
}

// AgentInfo is one recognized agent occupying a pane. Only the fields the
// phone app uses are typed; the rest are dropped. Worktree is not reported
// by herdr's agent.list — the state manager joins it in from the session
// snapshot's workspace data before broadcasting.
type AgentInfo struct {
	Name             string            `json:"name"`
	PaneID           string            `json:"pane_id"`
	WorkspaceID      string            `json:"workspace_id"`
	TabID            string            `json:"tab_id"`
	TerminalID       string            `json:"terminal_id"`
	Agent            string            `json:"agent"`
	DisplayAgent     string            `json:"display_agent"`
	Status           AgentStatus       `json:"agent_status"`
	Title            string            `json:"terminal_title"`
	TitleStripped    string            `json:"terminal_title_stripped"`
	CWD              string            `json:"cwd"`
	Focused          bool              `json:"focused"`
	StateLabels      map[string]string `json:"state_labels"`
	AgentSession     *AgentSessionInfo `json:"agent_session"`
	Revision         uint64            `json:"revision"`
	InteractiveReady bool              `json:"interactive_ready"`
	Worktree         *WorktreeInfo     `json:"worktree,omitempty"`
	// Origin is the git origin URL of the repository the agent works in
	// (its worktree, else its directory), normalised (host/owner/repo);
	// "none" when the repository has no origin, "" when not known. Not from
	// herdr: the host that owns the agent stamps it (a project's identity,
	// coordinator scope).
	Origin string `json:"origin,omitempty"`
	// LastActive is when the agent last did something: the Pi session
	// file's mtime when there is one, else when this server first saw the
	// agent in its current status. herdr itself reports no timestamps.
	LastActive *time.Time `json:"last_active,omitempty"`
	// Instance identifies the host's incarnation: it changes when a host
	// name is taken over by another machine (a reused spot worker name). The
	// hub sets it from its peer registry and never believes a peer's own.
	Instance string `json:"instance,omitempty"`
	// StatusSince is when comebye saw the agent enter its current
	// status (so the app can show "working for 2m"); unknown after a
	// restart until the next change, when it is the restart time.
	StatusSince *time.Time `json:"status_since,omitempty"`
	// StatusNote is set when comebye overrode herdr's status because the
	// screen disagreed: herdr said blocked, no dialog is on screen and the
	// agent's spinner is running, so it is working ("running a long
	// command"). Empty otherwise.
	StatusNote string `json:"status_note,omitempty"`
	// Setup is set when the agent is blocked on a setup screen: "sign_in"
	// (its login screens), "first_run" (its first-run setup), "trust" (it asks
	// whether to trust the folder) or "auto_mode" (it asks whether to make auto
	// mode its default), from dialog.DetectSetup; StatusNote
	// then says which screen. Not from herdr: the host that owns the agent
	// stamps it, and the hub holds work for that host while it is set.
	Setup string `json:"setup,omitempty"`
	// Background lists the running background tasks of an idle or done
	// agent (a test run, a CI watch, a Monitor), read from its session by the
	// host that owns it. Not from herdr: comebye stamps it on the full
	// records a hub reads, and the hub passes a peer's through.
	Background []BackgroundTask `json:"background,omitempty"`
	// Requests are the ids of the permissions, questions and plan approvals
	// a streamed agent waits on, oldest first. Not from herdr: the driver
	// reads them from the stream.
	Requests []string `json:"requests,omitempty"`
	// Taken is set while the user has taken a streamed agent over in a
	// terminal (comebye attach). Not from herdr: the driver stamps it.
	Taken *Taken `json:"taken,omitempty"`
	// Cut is set while a streamed agent stands where a turn of it was cut off
	// (its holder died, its sign-in expired): it is blocked, not finished.
	// Not from herdr: the driver stamps it.
	Cut *Cut `json:"cut,omitempty"`
	// Restart is set while a restart of a streamed agent waits for what it is
	// doing to end. Not from herdr: the host that owns the agent stamps it.
	Restart *RestartWait `json:"restart_waiting,omitempty"`
	// Cron is set when the agent's session has a recurring in-session cron
	// in force (a Claude Code CronCreate not deleted since: a /loop), read
	// from its session by the host that owns it, like Background. It holds
	// the agent: nothing marks, archives or removes it by itself.
	Cron bool `json:"cron,omitempty"`
	// HoldUnread is set on an idle or done claude agent whose session its host
	// has not read, or could not: Background and Cron then do not say that
	// nothing holds it, and the hub marks nothing on them. Stamped like Cron.
	HoldUnread bool `json:"hold_unread,omitempty"`
	// QuietSince is set when a working handoff worker has written nothing to
	// its session file since then and runs no background task the hub knows
	// of (quiet.go). The hub stamps it; herdr does not report it.
	QuietSince *time.Time `json:"quiet_since,omitempty"`
	// ParkHint is set when the hub suggests parking this agent: idle for long
	// enough and every guard passes (see the server's parksuggest.go).
	ParkHint *ParkHint `json:"park_hint,omitempty"`
	// Host names the comebye instance that owns the agent and ID is the
	// host-qualified "<host>/<pane_id>". Pane IDs are only unique per host.
	// Neither comes from herdr: comebye stamps them before broadcasting.
	Host string `json:"host,omitempty"`
	ID   string `json:"id,omitempty"`
}

// BackgroundTask is one running background task: its kind (bash, monitor
// or agent), a short harmless label and when it started.
type BackgroundTask struct {
	Kind  string `json:"kind"`
	Label string `json:"label,omitempty"`
	Since string `json:"since,omitempty"`
}

// Taken says since when a terminal has the agent.
type Taken struct {
	Since time.Time `json:"since"`
}

// The kinds of a Cut.
const (
	CutHolder  = "holder"  // the holder died, or the machine went down
	CutSignIn  = "sign_in" // claude's sign-in expired
	CutRestart = "restart" // a restart (or a park) was forced
	CutEnded   = "ended"   // claude itself ended
)

// Cut is a turn that was cut off: what ended it, and when.
type Cut struct {
	// ID is the cut's own (its event in the journal): the agent is told of
	// each once.
	ID   uint64    `json:"id"`
	Kind string    `json:"kind"`
	Why  string    `json:"why"`
	At   time.Time `json:"at"`
}

// RestartWait is a restart that waits: since when, for what, and what
// forcing it now would lose.
type RestartWait struct {
	Since time.Time `json:"since"`
	By    string    `json:"by,omitempty"`
	For   string    `json:"for"`
	Loses []string  `json:"loses,omitempty"`
	// Failed: it was tried and did not work, and nothing waits any more; the
	// agent runs as it did.
	Failed string `json:"failed,omitempty"`
}

// ParkHint says an agent can be parked: it has been idle since Since and nothing
// stands in the way (no open question, background task, half-typed text or
// uncommitted edits).
type ParkHint struct {
	Since time.Time `json:"since"`
}

// WorktreeInfo describes the repository checkout an agent works in, as
// git reads it from the agent's directory. Branch is a linked worktree's
// branch (its directory's name when detached); it is empty for the main
// checkout.
type WorktreeInfo struct {
	RepoName     string `json:"repo"`
	CheckoutPath string `json:"checkout"`
	IsLinked     bool   `json:"linked"`
	Branch       string `json:"branch,omitempty"`
}

// DisplayName picks the best human label for an agent.
func (a AgentInfo) DisplayName() string {
	switch {
	case a.Name != "":
		return a.Name
	case a.TitleStripped != "":
		return a.TitleStripped
	case a.DisplayAgent != "":
		return a.DisplayAgent
	case a.Agent != "":
		return a.Agent
	default:
		return a.PaneID
	}
}
