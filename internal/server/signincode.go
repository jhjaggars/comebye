package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/signin"
)

// Signing an agent back in from its chat. The user runs /login on a Claude
// agent (its login expired), and Claude shows its sign-in code screen: a
// link, and "Paste code here if prompted". The prompt guard refuses any text
// at a setup screen (typed text is lost in it, or answers it), so the code
// the user pasted into the chat box never reached the pane (2026-12-18).
//
// On that screen alone, a text from the user (not an agent) that has the
// shape of a code (signin.ValidCode, after trimming the spaces and newline a
// paste brings) is typed into the pane with Enter, through the agent's
// driver (driver.Type), not as a prompt: herdr's agent.prompt refuses an
// agent it sees as blocked. Any other text is refused with signin_code, saying what the
// screen wants. The code is not logged, kept or echoed. The app's answer card
// shows the screen's link, whole and clickable (GET /dialog: signin.url).

const codeSigninCode = "signin_code"

var errSigninCodeOnly = &herdr.Error{Code: codeSigninCode, Message: "Claude is waiting for its sign-in code: send only the code from the sign-in page (letters, digits and _ # . ~ -), or press Esc to go back"}

// onSigninCodeScreen reports whether the agent's pane shows Claude's sign-in
// code screen, and returns the screen read.
func (s *Server) onSigninCodeScreen(ctx context.Context, a herdr.AgentInfo) (string, bool) {
	if a.Agent != "claude" || a.PaneID == "" {
		return "", false
	}
	d := s.driverFor(&a)
	if !d.HasScreen() {
		return "", false
	}
	read, err := d.Read(ctx, a, driver.ReadRequest{Source: "visible"})
	if err != nil {
		return "", false
	}
	su := dialog.DetectSetup(read.Text, a.Agent)
	return read.Text, su != nil && su.Screen == dialog.ScreenSigninCode
}

// typeSigninCode handles a user's prompt to an agent on the sign-in code
// screen: handled is false when the pane shows another screen (the usual
// guard decides). The code goes to the pane with Enter; another text is
// refused.
func (s *Server) typeSigninCode(ctx context.Context, w http.ResponseWriter, a herdr.AgentInfo, text string) (handled bool) {
	if _, ok := s.onSigninCodeScreen(ctx, a); !ok {
		return false
	}
	code := strings.TrimSpace(text)
	if !signin.ValidCode(code) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"code": errSigninCodeOnly.Code, "message": errSigninCodeOnly.Message})
		return true
	}
	d := s.driverFor(&a)
	if err := d.Type(ctx, a, code); err != nil {
		writeError(w, err)
		return true
	}
	if err := d.Keys(ctx, a.PaneID, []string{"enter"}); err != nil {
		writeError(w, err)
		return true
	}
	if s.manager != nil {
		s.manager.Refresh() // the screen changes: read its status again
	}
	writeJSON(w, map[string]any{"agent": a, "signin_code": true})
	return true
}

// signinLink is the sign-in code screen's link, when the pane shows that
// screen and the link points at Claude's own sign-in hosts.
func (s *Server) signinLink(ctx context.Context, a herdr.AgentInfo) string {
	screen, ok := s.onSigninCodeScreen(ctx, a)
	if !ok {
		return ""
	}
	u := dialog.SigninURL(screen)
	if !signin.Claude.URLAllowed(u) {
		return ""
	}
	return u
}
