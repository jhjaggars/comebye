package driver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/openclaw"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// OpenClaw drives the sessions of OpenClaw gateways. A session is not a
// pane: there is no screen to read or type into. Its conversation is
// mirrored as a Pi-format file, so the chat view, recall, the archive and
// usage read it as they read any other.
type OpenClaw struct {
	Gateways []*openclaw.Gateway
	// Cached is the host's agent list as last read (the state manager's,
	// with Host and ID stamped): a prompt's wait watches it, and a read
	// resolves session files with it. Nil: the gateways' own lists.
	Cached func() []agent.AgentInfo
	// Refresh asks for the agent list to be read again. Nil: nothing.
	Refresh func()
	// Poll is how often a prompt's wait looks at the status (1 s).
	Poll time.Duration

	mu sync.Mutex
	// pending is the request behind the dialog Dialog last returned, per
	// pane, so Answer answers that one without asking the gateway again.
	pending map[string]pendingDialog
}

type pendingDialog struct {
	fingerprint string
	p           *openclaw.Pending
}

// NewOpenClaw is the OpenClaw driver over gateways.
func NewOpenClaw(gateways []*openclaw.Gateway, cached func() []agent.AgentInfo, refresh func()) *OpenClaw {
	return &OpenClaw{Gateways: gateways, Cached: cached, Refresh: refresh}
}

var _ Driver = (*OpenClaw)(nil)

func (o *OpenClaw) Name() string { return "openclaw" }

// Owns is true for an OpenClaw session of one of o's gateways.
func (o *OpenClaw) Owns(a agent.AgentInfo) bool {
	return o.gateway(a.PaneID) != nil && a.Agent == openclaw.Kind
}

func (o *OpenClaw) HasScreen() bool { return false }

func (o *OpenClaw) gateway(paneID string) *openclaw.Gateway {
	for _, g := range o.Gateways {
		if g.Owns(paneID) {
			return g
		}
	}
	return nil
}

func (o *OpenClaw) refresh() {
	if o.Refresh != nil {
		o.Refresh()
	}
}

// List is every visible session of every gateway (a gateway that is down
// lists one card saying so).
func (o *OpenClaw) List(context.Context) ([]agent.AgentInfo, error) {
	var out []agent.AgentInfo
	for _, g := range o.Gateways {
		out = append(out, g.Agents()...)
	}
	return out, nil
}

// cached is the agent list a wait or a lookup reads.
func (o *OpenClaw) cached() []agent.AgentInfo {
	if o.Cached != nil {
		return o.Cached()
	}
	out, _ := o.List(context.Background())
	return out
}

func find(agents []agent.AgentInfo, target string) (agent.AgentInfo, bool) {
	for _, a := range agents {
		if a.PaneID == target || (a.Name != "" && a.Name == target) {
			return a, true
		}
	}
	return agent.AgentInfo{}, false
}

func (o *OpenClaw) Get(ctx context.Context, target string) (agent.AgentInfo, error) {
	if a, ok := find(o.cached(), target); ok && o.Owns(a) {
		return a, nil
	}
	all, _ := o.List(ctx)
	if a, ok := find(all, target); ok {
		return a, nil
	}
	return agent.AgentInfo{}, ErrNotFound(target)
}

// Start creates a session on the gateway req.Pane names ("" for the first)
// for the OpenClaw agent req.Kind ("" or "openclaw": the gateway's default
// agent), labelled req.Name, with req.Prompt as its first message.
func (o *OpenClaw) Start(ctx context.Context, req StartRequest) (agent.AgentInfo, error) {
	var g *openclaw.Gateway
	for _, x := range o.Gateways {
		if req.Pane == "" || x.Name == req.Pane {
			g = x
			break
		}
	}
	if g == nil {
		return agent.AgentInfo{}, Errorf(http.StatusNotFound, "no_gateway", "no OpenClaw gateway %q", req.Pane)
	}
	agentID := req.Kind
	if agentID == openclaw.Kind {
		agentID = ""
	}
	pane, err := g.CreateSession(ctx, agentID, req.Name, req.Prompt)
	if err != nil {
		return agent.AgentInfo{}, gatewayError(err)
	}
	o.refresh()
	status := agent.StatusIdle
	if req.Prompt != "" {
		status = agent.StatusWorking
	}
	return agent.AgentInfo{Name: req.Name, PaneID: pane, Agent: openclaw.Kind, DisplayAgent: "OpenClaw", Status: status}, nil
}

// Guard has nothing to guard: a session has no screen, and a gateway
// refuses a message while the session waits on an approval (agent_blocked).
func (o *OpenClaw) Guard(context.Context, agent.AgentInfo, *transcript.Ask, bool) error { return nil }

// gatewayError is a failed gateway call as the server answers it.
func gatewayError(err error) error {
	var oe *openclaw.Error
	switch {
	case errors.Is(err, openclaw.ErrBlocked):
		return Errorf(http.StatusConflict, "agent_blocked", "%s", err.Error())
	case errors.Is(err, openclaw.ErrNotConnected):
		return Errorf(http.StatusServiceUnavailable, "gateway_offline", "%s", err.Error())
	case errors.As(err, &oe):
		return Errorf(http.StatusBadGateway, "openclaw_"+strings.ToLower(oe.Code), "%s", oe.Error())
	default:
		return Errorf(http.StatusBadGateway, "openclaw", "%s", err.Error())
	}
}

// Prompt sends text to the session as a new user message. With a wait it
// returns once the turn has ended (or the timeout passed, 10 minutes by
// default), like herdr's prompt-and-wait.
func (o *OpenClaw) Prompt(ctx context.Context, target, text string, opts PromptOptions) (agent.AgentInfo, error) {
	a, err := o.Get(ctx, target)
	if err != nil {
		return agent.AgentInfo{}, err
	}
	g := o.gateway(a.PaneID)
	if g == nil {
		return agent.AgentInfo{}, ErrNotFound(target)
	}
	if err := g.Prompt(ctx, a.PaneID, text); err != nil {
		return agent.AgentInfo{}, gatewayError(err)
	}
	o.refresh()
	if opts.Wait {
		timeout := 10 * time.Minute
		if opts.TimeoutMs > 0 {
			timeout = time.Duration(opts.TimeoutMs) * time.Millisecond
		}
		poll := o.Poll
		if poll <= 0 {
			poll = time.Second
		}
		deadline := time.Now().Add(timeout)
		// The turn starts a moment after chat.send returns.
		sleepCtx(ctx, poll)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			if cur, ok := find(o.cached(), a.PaneID); !ok || cur.Status != agent.StatusWorking {
				break
			}
			sleepCtx(ctx, poll)
		}
	}
	if cur, ok := find(o.cached(), a.PaneID); ok {
		return cur, nil
	}
	return a, nil
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// The kinds of an OpenClaw session's dialog.
const (
	ExecDialog     = "openclaw-exec"
	PluginDialog   = "openclaw-plugin"
	QuestionDialog = "openclaw-question"
)

// OpenClawDialog is what an OpenClaw session waits on, as a dialog the app
// shows like a pane's: an approval (Allow once / Allow always / Deny) or
// the agent's question. Nil when it waits on nothing.
func OpenClawDialog(ctx context.Context, g *openclaw.Gateway, a agent.AgentInfo) (*dialog.Dialog, *openclaw.Pending, error) {
	p, err := g.Pending(ctx, a.PaneID)
	if err != nil || p == nil {
		return nil, nil, err
	}
	d := &dialog.Dialog{
		Kind: "openclaw-" + p.Kind, Source: "openclaw", Agent: openclaw.Kind,
		Title: p.Title, Question: p.Question, Detail: p.Detail,
		Selected: -1, Keys: "openclaw", Answerable: p.Answerable, CancelLabel: p.CancelLabel,
	}
	for _, opt := range p.Options {
		d.Options = append(d.Options, dialog.Option{Label: opt.Label, Description: opt.Description})
	}
	d.Finish()
	// The id makes the fingerprint differ between two identical requests.
	sum := sha256.Sum256([]byte(d.Fingerprint + "\x00" + p.ID))
	d.Fingerprint = hex.EncodeToString(sum[:])[:16]
	return d, p, nil
}

func (o *OpenClaw) Dialog(ctx context.Context, a agent.AgentInfo, _ DialogRequest) (*dialog.Dialog, error) {
	g := o.gateway(a.PaneID)
	if g == nil {
		return nil, ErrNotFound(a.PaneID)
	}
	d, p, err := OpenClawDialog(ctx, g, a)
	if err != nil {
		return nil, Errorf(http.StatusBadGateway, "openclaw", "%s", err.Error())
	}
	o.mu.Lock()
	if o.pending == nil {
		o.pending = map[string]pendingDialog{}
	}
	if d == nil {
		delete(o.pending, a.PaneID)
	} else {
		o.pending[a.PaneID] = pendingDialog{fingerprint: d.Fingerprint, p: p}
	}
	o.mu.Unlock()
	return d, nil
}

func (o *OpenClaw) CheckAnswer(action string) error {
	switch action {
	case dialog.ActionSelect, dialog.ActionCancel:
		return nil
	}
	return Errorf(http.StatusBadRequest, "bad_answer", "an OpenClaw approval or question takes select or cancel")
}

// Answer resolves the approval or question behind d through the gateway.
func (o *OpenClaw) Answer(ctx context.Context, a agent.AgentInfo, d *dialog.Dialog, action string, index int) ([]string, error) {
	if err := o.CheckAnswer(action); err != nil {
		return nil, err
	}
	g := o.gateway(a.PaneID)
	if g == nil {
		return nil, ErrNotFound(a.PaneID)
	}
	o.mu.Lock()
	pd, ok := o.pending[a.PaneID]
	o.mu.Unlock()
	p := pd.p
	if !ok || pd.fingerprint != d.Fingerprint {
		cur, cp, err := OpenClawDialog(ctx, g, a)
		if err != nil {
			return nil, Errorf(http.StatusBadGateway, "openclaw", "%s", err.Error())
		}
		if cur == nil || cur.Fingerprint != d.Fingerprint {
			return nil, Errorf(http.StatusConflict, "dialog_changed", "the question changed")
		}
		p = cp
	}
	if err := g.Answer(ctx, p, index, action == dialog.ActionCancel); err != nil {
		if errors.Is(err, openclaw.ErrNotAnswerable) {
			return nil, Errorf(http.StatusConflict, "not_answerable", "%s", err.Error())
		}
		return nil, Errorf(http.StatusBadGateway, "openclaw", "%s", err.Error())
	}
	o.mu.Lock()
	delete(o.pending, a.PaneID)
	o.mu.Unlock()
	return nil, nil
}

// Interrupt stops the session's running turn.
func (o *OpenClaw) Interrupt(ctx context.Context, a agent.AgentInfo) error {
	g := o.gateway(a.PaneID)
	if g == nil {
		return ErrNotFound(a.PaneID)
	}
	if err := g.Abort(ctx, a.PaneID); err != nil {
		return gatewayError(err)
	}
	o.refresh()
	return nil
}

// Keys maps the keys that stop an agent (Escape, Ctrl+C) to stopping the
// session's turn; other keys mean nothing to a session.
func (o *OpenClaw) Keys(ctx context.Context, target string, keys []string) error {
	a, err := o.Get(ctx, target)
	if err != nil {
		return err
	}
	for _, k := range keys {
		switch strings.ToLower(k) {
		case "esc", "ctrl+c":
			return o.Interrupt(ctx, a)
		}
	}
	return Errorf(http.StatusBadRequest, "bad_key", "an OpenClaw session takes no keys but Escape or Ctrl+C (stop)")
}

// Type is refused: a session has no screen to type into.
func (o *OpenClaw) Type(context.Context, agent.AgentInfo, string) error {
	return Errorf(http.StatusConflict, "no_screen", "an OpenClaw session has no screen to type into")
}

// Read is the "terminal" of an OpenClaw session, which has none: its
// newest messages as text, so a reader of /output (the CLI's `comebye
// read`, a coordinator) still sees what it said.
func (o *OpenClaw) Read(ctx context.Context, a agent.AgentInfo, _ ReadRequest) (ReadResult, error) {
	o.Sync(ctx, a)
	var b strings.Builder
	if path, err := transcript.SessionPath(a, o.cached()); err == nil {
		if t, err := transcript.Read(path, 20, 0); err == nil {
			for _, m := range t.Messages {
				switch m.Kind {
				case "user":
					b.WriteString("> " + strings.ReplaceAll(m.Text, "\n", "\n> ") + "\n\n")
				case "assistant":
					b.WriteString(m.Text + "\n\n")
				case "tool":
					b.WriteString("[" + m.Tool + "] " + m.Args + "\n\n")
				}
			}
		}
	}
	if a.StatusNote != "" {
		b.WriteString("(" + a.StatusNote + ")\n")
	}
	return ReadResult{Text: b.String(), Format: "text", Source: "openclaw"}, nil
}

// Sync refreshes the mirror of a's session.
func (o *OpenClaw) Sync(ctx context.Context, a agent.AgentInfo) {
	g := o.gateway(a.PaneID)
	if g == nil || a.Agent != openclaw.Kind {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if _, err := g.Sync(ctx, a.PaneID); err != nil {
		log.Printf("openclaw: mirror %s: %v", a.Name, err)
	}
}

// Stop stops the session's turn. The gateway owns the session's life: it
// stays listed, as it does in OpenClaw itself.
func (o *OpenClaw) Stop(ctx context.Context, a agent.AgentInfo) error {
	return o.Interrupt(ctx, a)
}
