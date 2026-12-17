package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every registered route has an entry in the policy table, and every entry
// is a registered route: a route added without saying who may reach it fails
// here.
func TestEveryRouteHasAPolicy(t *testing.T) {
	registered := map[string]bool{}
	for _, rt := range (&Server{}).routeTable(nil) {
		registered[rt.pattern] = true
		if _, ok := policies[rt.pattern]; !ok {
			t.Errorf("%s has no entry in the policy table (policy.go): say who may reach it", rt.pattern)
		}
	}
	for pat := range policies {
		if !registered[pat] {
			t.Errorf("the policy table lists %q, which no route registers", pat)
		}
	}
}

// The entries are well-formed: each kind of caller gets only the reaches
// that mean something for it, and a route open to no agent gives the others
// nothing either.
func TestPolicyEntriesAreWellFormed(t *testing.T) {
	agentOnly := map[reach]bool{reachCoordinator: true, reachOwnerOrCoord: true, reachSelfOrCoord: true, reachOwnHostOrCoord: true}
	for pat, p := range policies {
		if agentOnly[p.tagged] || agentOnly[p.chat] {
			t.Errorf("%s: a tagged worker or a chat helper is never a coordinator or an owner", pat)
		}
		if p.agent == reachOwnHost || p.agent == reachOwnHostOrCoordTarget || p.agent == reachOwnPage || p.chat == reachOwnHost || p.chat == reachOwnHostOrCoordTarget {
			t.Errorf("%s: a reach that is not the agent's (or the chat helper's)", pat)
		}
		if p.tagged == reachOwnPage {
			t.Errorf("%s: a tagged worker has no Page of its own", pat)
		}
		if p.open && p.gate != gateNone {
			t.Errorf("%s: an open route has no guard to apply the user's gate", pat)
		}
		if !p.open && p.agent == reachNone && (p.tagged != reachNone || p.chat != reachNone || p.local) {
			t.Errorf("%s: the user's alone, yet it lets in a tagged worker or a chat helper", pat)
		}
		if p.gate != gateNone && p.agent != reachNone {
			t.Errorf("%s: a user-gated write is the user's alone", pat)
		}
		if (p.tagged != reachNone && p.tagged != reachRefused) != (p.why != "") {
			t.Errorf("%s: a route a tagged worker reaches says why it stays on its own host (why), and only such a route", pat)
		}
	}
}

// The agent role's header comment (agentauth.go) points at the policy table
// and lists no routes of its own, so it cannot drift from the table: the
// table is the list, and docs/security.md's tagged block is generated from
// it (go generate ./docs).
func TestAgentAuthHeaderPointsAtThePolicyTable(t *testing.T) {
	b, err := os.ReadFile("agentauth.go")
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(b), "\nconst (")
	if !strings.Contains(head, "policy table (policy.go)") {
		t.Error("agentauth.go's header comment does not point at the policy table")
	}
	if m := regexp.MustCompile(`/api/\S+|\bauth(Agent|Worker|AgentLocal)\b`).FindString(head); m != "" {
		t.Errorf("agentauth.go's header comment names %q: say who may call what in the policy table, not here", m)
	}
}

// Every body field a route's entry lists is one nameRefusal checks.
func TestPolicyFieldsAreKnown(t *testing.T) {
	for pat, p := range policies {
		for _, f := range p.fields {
			if f.String() == "" {
				t.Errorf("%s lists an unknown body field %d", pat, f)
			}
		}
	}
}

// A handler that asks about a body field its route's entry does not list is
// refused: the table must say what a route's body may reach.
func TestAnUnlistedBodyFieldIsRefused(t *testing.T) {
	s := &Server{}
	r := httptest.NewRequest("POST", "/api/queue", nil)
	r.Pattern = "POST /api/queue"
	if ref := s.nameRefusal(r, fieldPlan, "p1", "queue on a plan"); ref == nil || ref.Status != http.StatusInternalServerError || ref.Code != "unlisted_field" {
		t.Errorf("an unlisted field: %+v", ref)
	}
	r.Pattern = "POST /api/pages"
	if ref := s.nameRefusal(r, fieldPlan, "p1", "file a Page on a plan"); ref != nil {
		t.Errorf("the user names a listed field: %+v", ref)
	}
}
