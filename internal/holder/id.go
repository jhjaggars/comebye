package holder

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
)

// An agent a holder runs is named by its own id, as an agent in a herdr pane
// is named by its pane id. The holder sets it in the agent's environment as
// $COMEBYE_AGENT_ID and removes every HERDR_ variable, so the agent's CLI
// calls, the hub's login gate (internal/server/logingate.go) and everything
// else that knows an agent by $HERDR_PANE_ID know it by this instead.
//
// An id is "held-" and twelve lowercase hex digits. It stays the same for as
// long as the agent is kept (its spec, journal and socket are named by it),
// across restarts of the holder, of comebye and of the machine. It never
// contains a colon, and every herdr pane id does (w1:p2), so a held id can
// never equal a herdr pane id: a held agent can never pass for a pane that
// runs no agent, which is how the user's own shell looks.

// EnvAgentID is the variable that carries a held agent's id.
const EnvAgentID = "COMEBYE_AGENT_ID"

const idPrefix = "held-"

var idRE = regexp.MustCompile(`^held-[0-9a-f]{12}$`)

// NewID is a fresh agent id.
func NewID() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		panic("holder: no randomness: " + err.Error())
	}
	return idPrefix + hex.EncodeToString(b)
}

// ValidID reports whether s is a held agent's id.
func ValidID(s string) bool { return idRE.MatchString(s) }

// AgentEnv is env for an agent held as id: without its HERDR_ variables
// (the agent runs in no herdr pane, and must not pass for one) or any other
// $COMEBYE_AGENT_ID, and with $COMEBYE_AGENT_ID set to id.
func AgentEnv(env []string, id string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, "HERDR_") || strings.HasPrefix(kv, EnvAgentID+"=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, EnvAgentID+"="+id)
}
