package cli

import (
	"strings"
	"testing"
)

const heldID = "held-0123456789ab"

// An agent a holder runs ($COMEBYE_AGENT_ID, no HERDR_ variables) is an
// agent to the CLI as a herdr pane's is: its calls name it, and the user's
// terminal defaults (COMEBYE_LOGIN, the allowlist) are not its login.
func TestHeldAgentIsAnAgent(t *testing.T) {
	held := map[string]string{"COMEBYE_AGENT_ID": heldID, "HERDR_PANE_ID": "", "COMEBYE_LOGIN": "me@example.com", "COMEBYE_TS_ALLOW_LOGIN": "me@example.com"}
	e, _, errb, reqs := peerEnv(t, held, map[string]answer{"GET /api/peers": {200, peersJSON}})
	if code := run(e, "peer", "list"); code != 2 || !strings.Contains(errb.String(), "--login") || len(*reqs) != 0 {
		t.Fatalf("peer list in a holder with COMEBYE_LOGIN: exit %d, %d requests, %s", code, len(*reqs), errb)
	}
	// With --login the request names the held agent, for the hub to refuse.
	e, _, errb, reqs = peerEnv(t, held, map[string]answer{"GET /api/peers": {200, peersJSON}})
	if code := run(e, "peer", "list", "--login", "me@example.com"); code != 0 || len(*reqs) == 0 {
		t.Fatalf("peer list --login: exit %d, %s", code, errb)
	}
	if h := (*reqs)[0].hdr; h.Get(headerAgent) != heldID || h.Get("Tailscale-User-Login") != "me@example.com" {
		t.Fatalf("headers: %v", h)
	}
	// A read with COMEBYE_LOGIN set goes with the agent token, naming it.
	h := &loginHub{}
	le, _, lerr := loginEnv(t, h, held)
	if code := run(le, "ledger"); code != 0 {
		t.Fatalf("ledger: exit %d %s", code, lerr)
	}
	if len(h.seen) != 1 || h.seen[0].Get("Tailscale-User-Login") != "" || h.seen[0].Get(headerAgent) != heldID || h.seen[0].Get(headerToken) == "" {
		t.Fatalf("ledger from a holder: %v", h.seen)
	}
	// A child that sets a herdr pane's id is still the held agent.
	both := map[string]string{"COMEBYE_AGENT_ID": heldID, "HERDR_PANE_ID": "w8:p8"}
	if got := AgentID(envWith(t, both)); got != heldID {
		t.Fatalf("AgentID with both = %q", got)
	}
	if !InAgentEnv(envWith(t, map[string]string{"COMEBYE_AGENT_ID": heldID, "HERDR_PANE_ID": ""})) {
		t.Fatal("a holder is not an agent environment")
	}
	if InAgentEnv(envWith(t, map[string]string{"COMEBYE_AGENT_ID": "", "HERDR_PANE_ID": ""})) {
		t.Fatal("the user's terminal is an agent environment")
	}
}

func envWith(t *testing.T, env map[string]string) *Env {
	t.Helper()
	_, e, _, _ := newFake(t)
	base := e.Getenv
	e.Getenv = func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return base(k)
	}
	return e
}
