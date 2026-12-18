package driver

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Screen is the slice of herdr a dialog is read from and answered through.
type Screen interface {
	ReadPane(ctx context.Context, paneID, source string, lines int) (herdr.ReadResult, error)
	SendKeys(ctx context.Context, target string, keys []string) error
}

// StyledScreen is a Screen that can also read with the styling kept.
type StyledScreen interface {
	ReadPaneStyled(ctx context.Context, paneID, source string, lines int) (herdr.ReadResult, error)
}

// HerdrClient is the part of herdr's client the herdr driver uses.
type HerdrClient interface {
	Screen
	StyledScreen
	ListAgents(ctx context.Context) ([]agent.AgentInfo, error)
	GetAgent(ctx context.Context, target string) (agent.AgentInfo, error)
	StartAgent(ctx context.Context, name, kind, paneID string, timeoutMs int64, args ...string) (agent.AgentInfo, error)
	Prompt(ctx context.Context, target, text string, opts herdr.PromptOptions) (agent.AgentInfo, error)
	ClosePane(ctx context.Context, paneID string) error
	SendText(ctx context.Context, paneID, text string) error
}

// Herdr drives agents that run in herdr's panes.
type Herdr struct {
	Client HerdrClient
}

// NewHerdr is the herdr driver over c.
func NewHerdr(c HerdrClient) *Herdr { return &Herdr{Client: c} }

var _ Driver = (*Herdr)(nil)

func (h *Herdr) Name() string { return "herdr" }

// Owns is true for every agent: herdr is the fallback (Set).
func (h *Herdr) Owns(agent.AgentInfo) bool { return true }

func (h *Herdr) HasScreen() bool { return true }

func (h *Herdr) List(ctx context.Context) ([]agent.AgentInfo, error) {
	return h.Client.ListAgents(ctx)
}

func (h *Herdr) Get(ctx context.Context, target string) (agent.AgentInfo, error) {
	return h.Client.GetAgent(ctx, target)
}

func (h *Herdr) Start(ctx context.Context, req StartRequest) (agent.AgentInfo, error) {
	return h.Client.StartAgent(ctx, req.Name, req.Kind, req.Pane, req.TimeoutMs, req.Args...)
}

func (h *Herdr) Guard(ctx context.Context, a agent.AgentInfo, ask *transcript.Ask, force bool) error {
	return ScreenGuard(ctx, h.Client, a, ask, force)
}

func (h *Herdr) Prompt(ctx context.Context, target, text string, opts PromptOptions) (agent.AgentInfo, error) {
	return h.Client.Prompt(ctx, target, text, herdr.PromptOptions{Wait: opts.Wait, Until: opts.Until, TimeoutMs: opts.TimeoutMs})
}

func (h *Herdr) Dialog(ctx context.Context, a agent.AgentInfo, req DialogRequest) (*dialog.Dialog, error) {
	var io Screen = h.Client
	if req.OnRead != nil {
		io = &observedScreen{Screen: h.Client, onRead: req.OnRead}
	}
	return ScreenDialog(ctx, io, a, req.Ask)
}

func (h *Herdr) CheckAnswer(action string) error { return checkScreenAnswer(action) }

func (h *Herdr) Answer(ctx context.Context, a agent.AgentInfo, d *dialog.Dialog, action string, index int) ([]string, error) {
	return ScreenAnswer(ctx, h.Client, a, d, action, index)
}

// Interrupt presses Escape, which stops the turn of every agent kind herdr
// runs.
func (h *Herdr) Interrupt(ctx context.Context, a agent.AgentInfo) error {
	return h.Client.SendKeys(ctx, a.PaneID, []string{"esc"})
}

func (h *Herdr) Keys(ctx context.Context, target string, keys []string) error {
	return h.Client.SendKeys(ctx, target, keys)
}

// Type writes text to the agent's pane (pane.send_text).
func (h *Herdr) Type(ctx context.Context, a agent.AgentInfo, text string) error {
	return h.Client.SendText(ctx, a.PaneID, text)
}

func (h *Herdr) Read(ctx context.Context, a agent.AgentInfo, req ReadRequest) (ReadResult, error) {
	if req.Styled {
		return h.Client.ReadPaneStyled(ctx, a.PaneID, req.Source, req.Lines)
	}
	return h.Client.ReadPane(ctx, a.PaneID, req.Source, req.Lines)
}

// Sync does nothing: herdr's agents write their own session files.
func (h *Herdr) Sync(context.Context, agent.AgentInfo) {}

// Stop closes the agent's pane.
func (h *Herdr) Stop(ctx context.Context, a agent.AgentInfo) error {
	return h.Client.ClosePane(ctx, a.PaneID)
}

// observedScreen tells onRead what each read returned.
type observedScreen struct {
	Screen
	onRead func(text string, err error)
}

func (o *observedScreen) ReadPane(ctx context.Context, paneID, source string, lines int) (herdr.ReadResult, error) {
	res, err := o.Screen.ReadPane(ctx, paneID, source, lines)
	o.onRead(res.Text, err)
	return res, err
}

func (o *observedScreen) ReadPaneStyled(ctx context.Context, paneID, source string, lines int) (herdr.ReadResult, error) {
	sp, ok := o.Screen.(StyledScreen)
	if !ok {
		return o.ReadPane(ctx, paneID, source, lines)
	}
	res, err := sp.ReadPaneStyled(ctx, paneID, source, lines)
	o.onRead(res.Text, err)
	return res, err
}

// ReadDialogScreen reads the screen a dialog is parsed from. OpenCode draws
// its selected button or row only with a background colour, which the text
// screen drops, so its dialogs are read with the styling (the parser takes
// both and gives the same dialog, the same fingerprint).
func ReadDialogScreen(ctx context.Context, io Screen, a agent.AgentInfo) (herdr.ReadResult, error) {
	if sp, ok := io.(StyledScreen); ok && a.Agent == "opencode" {
		return sp.ReadPaneStyled(ctx, a.PaneID, "visible", 0)
	}
	return io.ReadPane(ctx, a.PaneID, "visible", 0)
}

// ScreenDialog detects the dialog the agent is waiting on. Only agents that
// are actually waiting are examined: herdr says blocked, or a transcript
// question is open. Claude Code's AskUserQuestion does not reliably flip
// herdr to blocked (the coordinator showed "done" while stuck on one), so an
// open question counts whatever the status. An idle agent's prompt box must
// never be "answered" with an Enter, so without either signal nothing is read.
func ScreenDialog(ctx context.Context, io Screen, a agent.AgentInfo, ask *transcript.Ask) (*dialog.Dialog, error) {
	if a.Status != agent.StatusBlocked && ask == nil {
		return nil, nil
	}
	read, err := ReadDialogScreen(ctx, io, a)
	if err != nil {
		return nil, err
	}
	d := dialog.Resolve(read.Text, a.Agent, ask)
	// A question the transcript still calls open but that is not on screen
	// is only believable while the agent is working; on a finished agent it
	// is a stale record (the session was killed or restarted).
	if d != nil && d.Kind == dialog.KindAsk && a.Status != agent.StatusWorking && a.Status != agent.StatusBlocked {
		return nil, nil
	}
	return d, nil
}

// ErrDialogOpen refuses free text for an agent that has a dialog on screen:
// the text and Enter would be typed into the dialog (a permission prompt's
// "Yes" row, a multi-select's free-text row) instead of reaching the prompt.
var ErrDialogOpen = &herdr.Error{Code: "dialog_open", Message: "the agent is waiting at a dialog: answer it first (or cancel it), or queue the message with --queue"}

// ScreenGuard fails safe: a screen that cannot be read, or an agent that is
// blocked on something no detector recognises, counts as a dialog. force
// (the user's "Send anyway") lets the unrecognised one through.
func ScreenGuard(ctx context.Context, io Screen, a agent.AgentInfo, ask *transcript.Ask, force bool) error {
	read, err := ReadDialogScreen(ctx, io, a)
	if err != nil {
		return err
	}
	// A login, first-run or trust screen (an agent that is not signed in, or
	// never ran on this host) takes no prompt: typed text is lost in it, or
	// answers it. It is a dialog even when the parser sees no rows in it.
	if dialog.DetectSetup(read.Text, a.Agent) != nil {
		return ErrDialogOpen
	}
	d := dialog.Resolve(read.Text, a.Agent, ask)
	if d != nil && d.Kind != dialog.KindAsk {
		return ErrDialogOpen
	}
	// A transcript question that is not on screen is not typed into; the
	// agent being blocked with nothing recognised is an unknown dialog.
	if a.Status == agent.StatusBlocked && !force {
		log.Printf("prompt guard: %s (%s) is blocked and no dialog is recognised on its screen; refusing", a.PaneID, a.Agent)
		return ErrDialogOpen
	}
	return nil
}

func checkScreenAnswer(action string) error {
	switch action {
	case dialog.ActionSelect, dialog.ActionToggle, dialog.ActionSubmit, dialog.ActionCancel, dialog.ActionReset:
		return nil
	}
	return Errorf(http.StatusBadRequest, "bad_answer", "action must be select, toggle, submit, cancel or reset")
}

// ScreenAnswer types the keys that answer d with action and index. A refusal
// of the keys themselves is an *Error with code bad_answer.
func ScreenAnswer(ctx context.Context, io Screen, a agent.AgentInfo, d *dialog.Dialog, action string, index int) ([]string, error) {
	keys, err := dialog.Keys(d, action, index)
	if err != nil {
		return nil, Errorf(http.StatusBadRequest, "bad_answer", "%s", err.Error())
	}
	err = io.SendKeys(ctx, a.PaneID, keys)
	var he *herdr.Error
	if err != nil && d.Keys == dialog.KeysDigits && action == dialog.ActionSelect && errors.As(err, &he) &&
		he.Code != "pane_not_found" && he.Code != "agent_not_found" {
		// herdr validates every key before writing any, so a structured
		// refusal (e.g. digits unsupported) wrote nothing: use arrows.
		if alt, aerr := dialog.ArrowKeys(d, action, index); aerr == nil {
			keys = alt
			err = io.SendKeys(ctx, a.PaneID, keys)
		}
	}
	if err != nil {
		return nil, err
	}
	return keys, nil
}
