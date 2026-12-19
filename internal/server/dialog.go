package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Tap-to-answer for agent dialogs.
//
//	GET  /api/agents/{target}/dialog → {"dialog": Dialog|null}
//	POST /api/agents/{target}/answer   {"action","index","fingerprint"}
//
// A streamed claude asks by request id instead: see requests.go.
//
// The answer is a check-then-send: the server re-reads the screen (and the
// transcript), re-detects the dialog, refuses with 409 dialog_changed if its
// fingerprint differs from the one the phone rendered, computes the keys
// from the *current* highlight, and sends them in one agent.send_keys call.

// paneIO is the slice of the herdr client a dialog is read from and
// answered through (driver.Screen).
type paneIO = driver.Screen

// styledPaneIO is a paneIO that can also read the screen with its styling.
type styledPaneIO = driver.StyledScreen

// answerDedupeWindow rejects a second answer to the same dialog content: the
// screen can still show a just-answered dialog for a moment, and a double tap
// would otherwise answer it (or the next identical one) twice.
const answerDedupeWindow = 3 * time.Second

// answerDedupe remembers recently answered (pane, fingerprint) pairs.
type answerDedupe struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newAnswerDedupe() *answerDedupe { return &answerDedupe{seen: map[string]time.Time{}} }

// claim records key unless it was claimed within the window; it reports
// whether the caller may proceed.
func (d *answerDedupe) claim(key string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, t := range d.seen {
		if now.Sub(t) >= answerDedupeWindow {
			delete(d.seen, k)
		}
	}
	if _, ok := d.seen[key]; ok {
		return false
	}
	d.seen[key] = now
	return true
}

func (d *answerDedupe) release(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.seen, key)
}

// answers is the process-wide dedupe table for the answer endpoint.
var answers = newAnswerDedupe()

// pendingAsk returns the agent's unanswered transcript question, if any.
// Read failures just mean "no ask": the screen is still checked.
// Pi's ask_user_question and Claude Code's AskUserQuestion both arrive here.
func (s *Server) pendingAsk(agent herdr.AgentInfo) *transcript.Ask {
	var peers []herdr.AgentInfo
	if s.manager != nil {
		peers = s.manager.Agents()
	}
	path, err := transcript.SessionPath(agent, peers)
	if err != nil {
		return nil
	}
	t, err := transcript.Read(path, 1, 0)
	if err != nil {
		return nil
	}
	return t.Ask
}

// errDialogOpen refuses free text for an agent that has a dialog on screen
// (driver.ErrDialogOpen).
var errDialogOpen = driver.ErrDialogOpen

// guardPrompt returns errDialogOpen when agent has a dialog on screen. It
// runs on the host that owns the pane, immediately before keys are typed,
// and always looks at the pane itself: the cached agent status lags a
// dialog that just appeared, herdr only refuses while the agent reads as
// blocked, and a permission prompt has no transcript question to find.
func (s *Server) guardPrompt(ctx context.Context, agent herdr.AgentInfo) error {
	return s.guardPromptForce(ctx, agent, false)
}

// guardPromptForce is guardPrompt for a user who chose "Send anyway": the
// half-typed-text hold and a "blocked" status with nothing recognised on
// screen no longer refuse (herdr's own TUI would have typed it). A dialog
// that is recognised on screen still does: the text and Enter would answer it.
// The agent's driver guards (driver.ScreenGuard for a pane; a session with
// no screen has nothing to guard).
func (s *Server) guardPromptForce(ctx context.Context, agent herdr.AgentInfo, force bool) error {
	if err := s.driverFor(&agent).Guard(ctx, agent, s.pendingAsk(agent), force); err != nil {
		return err
	}
	if force {
		return nil
	}
	// Then the user's own half-typed message (typing.go).
	return s.inputGuard(ctx, agent)
}

func (s *Server) handleDialog(w http.ResponseWriter, r *http.Request) {
	agent := s.resolveAgent(r.PathValue("target"))
	if agent == nil {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if drv, ok := s.driverFor(agent).(driver.Asker); ok {
		serveRequests(ctx, w, drv, *agent)
		return
	}
	d, err := s.currentDialogCaptured(ctx, *agent, s.pendingAsk(*agent))
	if err != nil {
		writeError(w, err)
		return
	}
	if d == nil {
		if u := s.signinLink(ctx, *agent); u != "" {
			writeJSON(w, map[string]any{"dialog": d, "signin": map[string]string{"url": u}})
			return
		}
	}
	writeJSON(w, map[string]any{"dialog": d})
}

// handleActivity reports what a working agent's own status line says it is
// doing (GET /api/agents/{target}/activity → {"activity": Activity|null}).
// The phone polls it while it shows a working agent, so "compacting" and
// the current todo show instead of a bare "Thinking". Agents that are not
// working are not read.
func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request) {
	agent := s.resolveAgent(r.PathValue("target"))
	if agent == nil {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	drv := s.driverFor(agent)
	if agent.Status != herdr.StatusWorking || !drv.HasScreen() {
		writeJSON(w, map[string]any{"activity": nil})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	read, err := drv.Read(ctx, *agent, driver.ReadRequest{Source: "visible"})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]any{"activity": dialog.DetectActivity(read.Text, agent.Agent)})
}

// answerBody is the JSON body of an answer request.
type answerBody struct {
	Action      string `json:"action"`
	Index       int    `json:"index"`
	Fingerprint string `json:"fingerprint"`
	// Request, Answers and Text answer a request by its id (requests.go).
	Request string              `json:"request,omitempty"`
	Answers []dialog.PartAnswer `json:"answers,omitempty"`
	Text    string              `json:"text,omitempty"`
}

func (s *Server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	var body answerBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	agent := s.resolveAgent(r.PathValue("target"))
	if agent == nil {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	status, resp := s.answerAgentDialog(ctx, *agent, body)
	if s.manager != nil && status == http.StatusOK {
		// The agent's status was read off the screen: re-read it now that the
		// dialog was answered.
		s.manager.Refresh()
	}
	if status == http.StatusOK {
		s.requestAnswered(body, s.by(r, ""))
	}
	writeJSONStatus(w, status, resp)
}

// answerAgentDialog answers agent's dialog through its driver: keys typed
// into a pane, or a gateway's approval or question resolved.
func (s *Server) answerAgentDialog(ctx context.Context, agent herdr.AgentInfo, body answerBody) (int, any) {
	if drv, ok := s.driverFor(&agent).(driver.Asker); ok {
		return answerRequest(ctx, drv, agent, body)
	}
	return answerWith(ctx, s.driverFor(&agent), agent, s.pendingAsk(agent), body, answers, time.Now())
}

// answerer is the part of a driver that answers a dialog.
type answerer interface {
	CheckAnswer(action string) error
	Dialog(ctx context.Context, a herdr.AgentInfo, req driver.DialogRequest) (*dialog.Dialog, error)
	Answer(ctx context.Context, a herdr.AgentInfo, d *dialog.Dialog, action string, index int) ([]string, error)
}

// answerWith is the answer endpoint's logic. It returns the HTTP status
// and JSON body. The answer is a check-then-send: the dialog is read again,
// an answer to one the phone did not render is refused (dialog_changed),
// and a second answer to the same one within the window is refused
// (duplicate).
func answerWith(ctx context.Context, drv answerer, agent herdr.AgentInfo, ask *transcript.Ask, body answerBody, dd *answerDedupe, now time.Time) (int, any) {
	if err := drv.CheckAnswer(body.Action); err != nil {
		return errorBody(err)
	}
	if body.Fingerprint == "" {
		return http.StatusBadRequest, map[string]string{"code": "bad_answer", "message": "fingerprint is required"}
	}
	d, err := drv.Dialog(ctx, agent, driver.DialogRequest{Ask: ask})
	if err != nil {
		return errorBody(err)
	}
	if d == nil {
		return http.StatusConflict, map[string]any{"code": "no_dialog", "message": "the agent is not waiting on a dialog", "dialog": nil}
	}
	if d.Fingerprint != body.Fingerprint {
		return http.StatusConflict, map[string]any{"code": "dialog_changed", "message": "the question changed", "dialog": d}
	}
	claimKey := agent.PaneID + "\x00" + d.Fingerprint
	if body.Action == dialog.ActionReset {
		// Leaving the text field changes nothing in the fingerprint; keep it
		// from blocking the answer that follows.
		claimKey += "\x00reset"
	}
	if !dd.claim(claimKey, now) {
		return http.StatusConflict, map[string]any{"code": "duplicate", "message": "already answered", "dialog": d}
	}
	keys, err := drv.Answer(ctx, agent, d, body.Action, body.Index)
	if err != nil {
		dd.release(claimKey)
		var de *driver.Error
		if errors.As(err, &de) {
			switch de.Code {
			case "bad_answer", "not_answerable", "dialog_changed":
				return de.Status, map[string]any{"code": de.Code, "message": de.Message, "dialog": d}
			}
		}
		return errorBody(err)
	}
	if keys == nil {
		return http.StatusOK, map[string]any{"ok": true}
	}
	return http.StatusOK, map[string]any{"ok": true, "keys": keys}
}

// errorBody mirrors writeError for handlers that return (status, body).
func errorBody(err error) (int, any) {
	var de *driver.Error
	if errors.As(err, &de) {
		return de.Status, map[string]string{"code": de.Code, "message": de.Message}
	}
	var he *herdr.Error
	if errors.As(err, &he) {
		status := http.StatusBadGateway
		switch he.Code {
		case "agent_blocked", "dialog_open", "input_busy":
			status = http.StatusConflict
		case "pane_not_found", "agent_not_found":
			status = http.StatusNotFound
		}
		return status, map[string]string{"code": he.Code, "message": he.Message}
	}
	return http.StatusBadGateway, map[string]string{"code": "herdr_error", "message": err.Error()}
}
