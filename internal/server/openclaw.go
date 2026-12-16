package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/openclaw"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// OpenClaw sessions are agents that are not herdr panes: the state manager
// lists them from each gateway (internal/openclaw), and the handlers that
// would talk to herdr about a pane send these to the gateway instead. A
// session's conversation is mirrored as a Pi-format file, so the chat view,
// recall, the archive and usage read it as they read any other.

// openclawGateway is the gateway behind agent a, nil when a is not an
// OpenClaw session on this host.
func (s *Server) openclawGateway(a herdr.AgentInfo) *openclaw.Gateway {
	if a.Agent != openclaw.Kind {
		return nil
	}
	for _, g := range s.cfg.OpenClaw {
		if g.Owns(a.PaneID) {
			return g
		}
	}
	return nil
}

// syncOpenclaw refreshes the mirror of a's session (an OpenClaw session on
// this host).
func (s *Server) syncOpenclaw(ctx context.Context, a herdr.AgentInfo) {
	g := s.openclawGateway(a)
	if g == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	if _, err := g.Sync(ctx, a.PaneID); err != nil {
		log.Printf("openclaw: mirror %s: %v", a.Name, err)
	}
}

// openclawError answers a failed gateway call.
func openclawError(w http.ResponseWriter, err error) {
	var oe *openclaw.Error
	switch {
	case errors.Is(err, openclaw.ErrBlocked):
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": "agent_blocked", "message": err.Error()})
	case errors.Is(err, openclaw.ErrNotConnected):
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"code": "gateway_offline", "message": err.Error()})
	case errors.As(err, &oe):
		writeJSONStatus(w, http.StatusBadGateway, map[string]string{"code": "openclaw_" + strings.ToLower(oe.Code), "message": oe.Error()})
	default:
		writeJSONStatus(w, http.StatusBadGateway, map[string]string{"code": "openclaw", "message": err.Error()})
	}
}

// openclawPrompt sends a prompt to an OpenClaw session. With wait it
// returns once the turn has ended (or the timeout passed), like herdr's
// prompt-and-wait.
func (s *Server) openclawPrompt(ctx context.Context, w http.ResponseWriter, g *openclaw.Gateway, a herdr.AgentInfo, body promptBody) {
	if err := g.Prompt(ctx, a.PaneID, body.Text); err != nil {
		openclawError(w, err)
		return
	}
	s.manager.Refresh()
	if body.Wait {
		timeout := 10 * time.Minute
		if body.TimeoutMs > 0 {
			timeout = time.Duration(body.TimeoutMs) * time.Millisecond
		}
		deadline := time.Now().Add(timeout)
		// The turn starts a moment after chat.send returns.
		time.Sleep(time.Second)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			if cur := s.resolveAgent(a.PaneID); cur == nil || cur.Status != herdr.StatusWorking {
				break
			}
			time.Sleep(time.Second)
		}
	}
	cur := s.resolveAgent(a.PaneID)
	if cur == nil {
		cur = &a
	}
	writeJSON(w, map[string]any{"agent": cur})
}

// openclawOutput is the "terminal" of an OpenClaw session, which has none:
// its newest messages as text, so a reader of /output (the CLI's `comebye
// read`, a coordinator) still sees what it said.
func (s *Server) openclawOutput(ctx context.Context, w http.ResponseWriter, a herdr.AgentInfo) {
	s.syncOpenclaw(ctx, a)
	var b strings.Builder
	if path, err := transcript.SessionPath(a, s.manager.Agents()); err == nil {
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
	writeJSON(w, herdr.ReadResult{Text: b.String(), Format: "text", Source: "openclaw"})
}

// openclawKeys maps the keys that stop an agent (Escape, Ctrl+C) to
// stopping the session's turn; other keys mean nothing to a session.
func (s *Server) openclawKeys(ctx context.Context, w http.ResponseWriter, g *openclaw.Gateway, a herdr.AgentInfo, keys []string) {
	for _, k := range keys {
		switch strings.ToLower(k) {
		case "esc", "ctrl+c":
			if err := g.Abort(ctx, a.PaneID); err != nil {
				openclawError(w, err)
				return
			}
			s.manager.Refresh()
			writeJSON(w, map[string]any{"ok": true})
			return
		}
	}
	writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_key", "message": "an OpenClaw session takes no keys but Escape or Ctrl+C (stop)"})
}

// The kinds of an OpenClaw session's dialog.
const (
	openclawExecDialog     = "openclaw-exec"
	openclawPluginDialog   = "openclaw-plugin"
	openclawQuestionDialog = "openclaw-question"
)

// openclawDialog is what an OpenClaw session waits on, as a dialog the app
// shows like a pane's: an approval (Allow once / Allow always / Deny) or
// the agent's question. Nil when it waits on nothing.
func openclawDialog(ctx context.Context, g *openclaw.Gateway, a herdr.AgentInfo) (*dialog.Dialog, *openclaw.Pending, error) {
	p, err := g.Pending(ctx, a.PaneID)
	if err != nil || p == nil {
		return nil, nil, err
	}
	d := &dialog.Dialog{
		Kind: "openclaw-" + p.Kind, Source: "openclaw", Agent: openclaw.Kind,
		Title: p.Title, Question: p.Question, Detail: p.Detail,
		Selected: -1, Keys: "openclaw", Answerable: p.Answerable, CancelLabel: p.CancelLabel,
	}
	for _, o := range p.Options {
		d.Options = append(d.Options, dialog.Option{Label: o.Label, Description: o.Description})
	}
	d.Finish()
	// The id makes the fingerprint differ between two identical requests.
	sum := sha256.Sum256([]byte(d.Fingerprint + "\x00" + p.ID))
	d.Fingerprint = hex.EncodeToString(sum[:])[:16]
	return d, p, nil
}

// answerOpenclaw answers an OpenClaw session's dialog through its gateway.
func answerOpenclaw(ctx context.Context, g *openclaw.Gateway, a herdr.AgentInfo, body answerBody, dd *answerDedupe, now time.Time) (int, any) {
	switch body.Action {
	case dialog.ActionSelect, dialog.ActionCancel:
	default:
		return http.StatusBadRequest, map[string]string{"code": "bad_answer", "message": "an OpenClaw approval or question takes select or cancel"}
	}
	if body.Fingerprint == "" {
		return http.StatusBadRequest, map[string]string{"code": "bad_answer", "message": "fingerprint is required"}
	}
	d, p, err := openclawDialog(ctx, g, a)
	if err != nil {
		return http.StatusBadGateway, map[string]string{"code": "openclaw", "message": err.Error()}
	}
	if d == nil {
		return http.StatusConflict, map[string]any{"code": "no_dialog", "message": "the session is not waiting on anything", "dialog": nil}
	}
	if d.Fingerprint != body.Fingerprint {
		return http.StatusConflict, map[string]any{"code": "dialog_changed", "message": "the question changed", "dialog": d}
	}
	claimKey := a.PaneID + "\x00" + d.Fingerprint
	if !dd.claim(claimKey, now) {
		return http.StatusConflict, map[string]any{"code": "duplicate", "message": "already answered", "dialog": d}
	}
	if err := g.Answer(ctx, p, body.Index, body.Action == dialog.ActionCancel); err != nil {
		dd.release(claimKey)
		if errors.Is(err, openclaw.ErrNotAnswerable) {
			return http.StatusConflict, map[string]any{"code": "not_answerable", "message": err.Error(), "dialog": d}
		}
		return http.StatusBadGateway, map[string]string{"code": "openclaw", "message": err.Error()}
	}
	return http.StatusOK, map[string]any{"ok": true}
}
