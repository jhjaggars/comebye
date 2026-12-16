package server

import (
	"net/http"
	"strings"
	"testing"
)

// Locking, resetting and removing a passkey from this host's GPG unlock are
// the user's alone: comebye gpg lock, reset and remove-passkey ask the
// server first, and an agent, a recorded coordinator included, is refused.
func TestGPGLocalChangesAreTheUsersAlone(t *testing.T) {
	s, _, _ := coordServer(t)
	recordCoordinator(t, s, "desk/w1:p1", "coordinator")
	for _, verb := range []string{"lock", "reset", "remove-passkey"} {
		body := `{"verb":"` + verb + `"}`
		for name, hdr := range map[string]map[string]string{
			"a coordinator":                  agentHdr("w1:p1"),
			"another agent":                  agentHdr("w2:p1"),
			"an agent with no pane":          agentHdr(""),
			"the login from an agent's pane": {"Tailscale-User-Login": "me@example.com", HeaderAgent: "w2:p1"},
		} {
			w := do(s, "POST", "/api/gpg/permit", hdr, body)
			if w.Code != http.StatusForbidden {
				t.Errorf("gpg %s, %s: %d %s", verb, name, w.Code, w.Body)
			}
			if name == "a coordinator" && !strings.Contains(w.Body.String(), "gpg_user_only") {
				t.Errorf("gpg %s, a coordinator: %s", verb, w.Body)
			}
		}
		if w := do(s, "POST", "/api/gpg/permit", userHdr, body); w.Code != http.StatusOK {
			t.Errorf("gpg %s, the user: %d %s", verb, w.Code, w.Body)
		}
	}
	if w := do(s, "POST", "/api/gpg/permit", userHdr, `{"verb":"unlock"}`); w.Code != http.StatusBadRequest {
		t.Errorf("an unknown verb: %d %s", w.Code, w.Body)
	}
}
