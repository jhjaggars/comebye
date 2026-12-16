package fleet

import (
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/state"
)

// The hub's entry says which way a part of it differs.
func TestPartIssueVersion(t *testing.T) {
	for skew, want := range map[string]string{
		"newer":   "the provisioner prov runs v1.3.0, newer than the hub's v1.2.0",
		"older":   "the provisioner prov runs v1.3.0, older than the hub's v1.2.0",
		"differs": "the provisioner prov runs v1.3.0, the hub v1.2.0",
	} {
		hs := state.HostStatus{Name: "prov", Role: RoleProvisioner, Status: StatusOK, Version: "v1.3.0", VersionMismatch: true, VersionSkew: skew}
		if got := partIssue(hs, "v1.2.0"); got != want {
			t.Errorf("%s: %q, want %q", skew, got, want)
		}
	}
	if got := partIssue(state.HostStatus{Name: "prov", Status: StatusOK}, "v1.2.0"); !strings.EqualFold(got, "") {
		t.Errorf("no skew: %q", got)
	}
}
