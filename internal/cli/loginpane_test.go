package cli

import (
	"strings"
	"testing"
)

// Inside a herdr pane the CLI acts as the user only on an explicit --login:
// COMEBYE_LOGIN (and the allowlist's first login) is the user's own
// terminal's default, not an agent's.
func TestUserOnlyCommandsIgnoreCOMEBYELOGINInAPane(t *testing.T) {
	env := map[string]string{"COMEBYE_LOGIN": "me@example.com", "COMEBYE_TS_ALLOW_LOGIN": "me@example.com", "HERDR_PANE_ID": "w1:p1"}
	e, _, errb, reqs := peerEnv(t, env, map[string]answer{"GET /api/peers": {200, peersJSON}})
	if code := run(e, "peer", "list"); code != 2 || !strings.Contains(errb.String(), "--login") || len(*reqs) != 0 {
		t.Fatalf("peer list in a pane with COMEBYE_LOGIN: exit %d, %d requests, %s", code, len(*reqs), errb)
	}
	// Outside a pane it is the user's terminal: COMEBYE_LOGIN is the login.
	e, _, errb, reqs = peerEnv(t, map[string]string{"COMEBYE_LOGIN": "me@example.com"}, map[string]answer{"GET /api/peers": {200, peersJSON}})
	if code := run(e, "peer", "list"); code != 0 || len(*reqs) == 0 || (*reqs)[0].hdr.Get("Tailscale-User-Login") != "me@example.com" {
		t.Fatalf("peer list from the user's terminal: exit %d, %s", code, errb)
	}
}

// A request as the user says which host and pane it runs in, so the hub can
// look the pane up on that host.
func TestLoginRequestsCarryTheirHost(t *testing.T) {
	e, _, errb, reqs := peerEnv(t, map[string]string{"HERDR_PANE_ID": "w1:p1"}, map[string]answer{"GET /api/peers": {200, peersJSON}})
	if code := run(e, "peer", "list", "--login", "me@example.com"); code != 0 || len(*reqs) == 0 {
		t.Fatalf("peer list --login: exit %d, %s", code, errb)
	}
	h := (*reqs)[0].hdr
	if h.Get("Tailscale-User-Login") != "me@example.com" || h.Get(headerAgent) != "w1:p1" || h.Get(headerAgentHost) != "lab" || h.Get(headerToken) != "" {
		t.Fatalf("headers: %v", h)
	}
}
