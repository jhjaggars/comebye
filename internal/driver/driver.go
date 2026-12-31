// Package driver is how comebye drives an agent, whatever runs it. The
// server lists, starts, prompts, answers, interrupts, reads and stops an
// agent through one Driver, chosen by the agent (plan "Drop herdr", issue
// 166, slice H3). herdr is one driver: its agents are panes in a terminal
// multiplexer. OpenClaw is another: its agents are a gateway's sessions,
// with no screen at all.
//
// Work that is about a terminal screen and nothing else (restart, park,
// reset, model switch, goose) still calls herdr directly; a test in the
// server lists those calls, and the list may only get shorter.
//
// Every driver must pass the conformance suite in drivertest.
package driver

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Driver drives the agents of one runtime.
type Driver interface {
	// Name names the driver ("herdr", "openclaw").
	Name() string
	// Owns says whether a is one of this driver's agents.
	Owns(a agent.AgentInfo) bool
	// HasScreen says whether the driver's agents draw on a terminal screen
	// that the status line, input box and dialog detectors can read.
	HasScreen() bool

	// List is every agent the driver runs now (not the cached list).
	List(ctx context.Context) ([]agent.AgentInfo, error)
	// Get is one agent by name or pane id.
	Get(ctx context.Context, target string) (agent.AgentInfo, error)
	// Start starts an agent.
	Start(ctx context.Context, req StartRequest) (agent.AgentInfo, error)

	// Guard refuses a prompt that would land in a dialog (a permission
	// prompt, a setup screen) instead of the agent's prompt; force is the
	// user's "Send anyway". A driver whose agents have no screen to type
	// into has nothing to guard.
	Guard(ctx context.Context, a agent.AgentInfo, ask *transcript.Ask, force bool) error
	// Prompt sends text to the agent named by target (a name or pane id);
	// with opts.Wait it returns once the agent has settled (or the wait
	// timed out), else as soon as the text is accepted.
	Prompt(ctx context.Context, target, text string, opts PromptOptions) (agent.AgentInfo, error)

	// Dialog is what the agent waits on (an approval, a question), nil when
	// nothing. ask is the agent's open transcript question, if any.
	Dialog(ctx context.Context, a agent.AgentInfo, req DialogRequest) (*dialog.Dialog, error)
	// CheckAnswer refuses an answer action the driver cannot take (an
	// *Error with code bad_answer).
	CheckAnswer(action string) error
	// Answer answers d, the dialog Dialog returned, with action and index.
	// It returns the keys typed, if the answer was typed. A refusal of the
	// answer itself is an *Error with code bad_answer or not_answerable.
	Answer(ctx context.Context, a agent.AgentInfo, d *dialog.Dialog, action string, index int) ([]string, error)

	// Interrupt stops the agent's current turn; the agent stays.
	Interrupt(ctx context.Context, a agent.AgentInfo) error
	// Keys sends the named keys (herdr.ValidKey) to the agent named by
	// target. A driver with no keyboard maps the keys that stop an agent
	// (Escape, Ctrl+C) to Interrupt and refuses the rest (code bad_key).
	Keys(ctx context.Context, target string, keys []string) error
	// Type types text into the agent's screen as it is, with no Enter, and
	// not as a prompt (herdr's agent.prompt refuses a blocked agent): what
	// a setup screen's field takes, such as Claude's sign-in code. A driver
	// whose agents have no screen refuses it (code no_screen).
	Type(ctx context.Context, a agent.AgentInfo, text string) error

	// Read is what the agent shows: its screen, or for an agent with none
	// its newest messages as text.
	Read(ctx context.Context, a agent.AgentInfo, req ReadRequest) (ReadResult, error)
	// Sync brings the agent's session file up to date where the driver
	// keeps it itself (a gateway session's mirror). Best effort.
	Sync(ctx context.Context, a agent.AgentInfo)

	// Stop ends the agent: afterwards it no longer runs a turn. herdr closes
	// its pane; a gateway, which owns its sessions' lives, stops the turn.
	Stop(ctx context.Context, a agent.AgentInfo) error
}

// Asker is a driver whose agents ask by request id (a streamed claude): what
// an agent waits on is data, several may wait at once, and an answer goes to
// the request it names or to none.
type Asker interface {
	// Requests is every request a waits on, oldest first; each has its
	// Request id.
	Requests(ctx context.Context, a agent.AgentInfo) ([]*dialog.Dialog, error)
	// Reply answers the request r names. A request that is no longer waited
	// on is refused (codes already_answered, request_gone), and nothing is
	// sent; so is an answer that does not fit it (bad_answer).
	Reply(ctx context.Context, a agent.AgentInfo, r dialog.Reply) error
}

// Acknowledger is a driver whose agents acknowledge each message by the id
// it was sent with (a streamed claude echoes it). Its messages are not
// looked for in a transcript, and need no free input box.
type Acknowledger interface {
	// Send gives the agent message id (a UUID its sender keeps) with text,
	// unless it has it already, and waits up to wait for the
	// acknowledgement. taken reports it. An error means the message did not
	// arrive and is not on its way; neither, that the agent has it and has
	// not come to it yet, or has to be asked again: Send with the same id
	// never makes a second message.
	Send(ctx context.Context, target, id, text string, wait time.Duration) (taken bool, err error)
	// Settle is the agent, with opts.Wait once it has settled.
	Settle(ctx context.Context, target string, opts PromptOptions) (agent.AgentInfo, error)
}

// StartRequest is what Start needs. Pane is where the agent starts: a
// herdr pane id, or for OpenClaw the gateway's name ("" for the first).
type StartRequest struct {
	Name      string
	Kind      string
	Pane      string
	TimeoutMs int64
	Args      []string
	// Prompt is the first message, for a driver that takes it with the
	// start (OpenClaw, a streamed claude); herdr's caller sends it after the
	// start.
	Prompt string
	// ID is the new agent's id, for a driver whose caller may choose it
	// before the start (a streamed claude); "" for a fresh one.
	ID string
	// Session, when set, is the session the agent goes on with, for a driver
	// that starts the agent's own program (a streamed claude): the start fails
	// when it does not resume. herdr's caller puts it in Args.
	Session string
	// Dir is the agent's working directory, for a driver whose agents have
	// no pane to start in (a streamed claude).
	Dir string
}

// PromptOptions is the optional wait of a prompt.
type PromptOptions struct {
	Wait bool
	// Until is the statuses that end the wait (herdr's); a driver that
	// cannot wait on statuses waits for the turn to end.
	Until     []agent.AgentStatus
	TimeoutMs int64
}

// DialogRequest is what Dialog needs.
type DialogRequest struct {
	// Ask is the agent's open transcript question, if any.
	Ask *transcript.Ask
	// OnRead, when set, is told what a screen read returned (the capture of
	// screens no dialog is recognised on).
	OnRead func(text string, err error)
}

// ReadRequest says what to read. Source is "recent_unwrapped" (the
// scrollback, Lines of it) or "visible" (the screen). Styled keeps the
// terminal's styling (ANSI escapes) where there is any.
type ReadRequest struct {
	Source string
	Lines  int
	Styled bool
}

// ReadResult is what Read returns (the JSON of GET /api/agents/{t}/output).
type ReadResult = herdr.ReadResult

// Error is a driver's refusal with the HTTP status and code the server
// answers with. A herdr error (*herdr.Error) passes through as it is.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Errorf is an *Error.
func Errorf(status int, code, format string, args ...any) *Error {
	return &Error{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// IsCode reports whether err is a driver *Error with code.
func IsCode(err error, code string) bool {
	var de *Error
	return errors.As(err, &de) && de.Code == code
}

// ErrNotFound is the error of a target no driver knows.
func ErrNotFound(target string) *Error {
	return Errorf(http.StatusNotFound, "agent_not_found", "%s", target)
}

// Set is the drivers of a host: the first that owns an agent drives it, and
// the fallback (herdr) drives the rest, an agent not known yet included.
type Set struct {
	others   []Driver
	fallback Driver
}

// NewSet is a Set of fallback and others.
func NewSet(fallback Driver, others ...Driver) *Set {
	return &Set{fallback: fallback, others: others}
}

// For is the driver of a (nil: an agent not known yet).
func (s *Set) For(a *agent.AgentInfo) Driver {
	if a != nil {
		for _, d := range s.others {
			if d.Owns(*a) {
				return d
			}
		}
	}
	return s.fallback
}

// Fallback is the driver of agents no other driver owns (herdr), and of
// new agents.
func (s *Set) Fallback() Driver { return s.fallback }

// Others is every driver but the fallback.
func (s *Set) Others() []Driver { return s.others }
