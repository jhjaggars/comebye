package holder

import (
	"slices"
	"strings"
	"testing"
)

func TestIDs(t *testing.T) {
	seen := map[string]bool{}
	for range 100 {
		id := NewID()
		if !ValidID(id) || strings.Contains(id, ":") || seen[id] {
			t.Fatalf("NewID = %q", id)
		}
		seen[id] = true
	}
	for _, bad := range []string{"", "w1:p1", "wVS:p1", "held-", "held-12345678901", "held-0123456789ab:", "held-0123456789AB", "xheld-0123456789ab"} {
		if ValidID(bad) {
			t.Errorf("ValidID(%q) = true", bad)
		}
	}
}

// The agent's environment has no HERDR_ variable and exactly one id.
func TestAgentEnv(t *testing.T) {
	env := AgentEnv([]string{"PATH=/bin", "HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH=/s", EnvAgentID + "=held-000000000000", "HOME=/h"}, "held-0123456789ab")
	want := []string{"PATH=/bin", "HOME=/h", EnvAgentID + "=held-0123456789ab"}
	if !slices.Equal(env, want) {
		t.Fatalf("env = %v, want %v", env, want)
	}
}
