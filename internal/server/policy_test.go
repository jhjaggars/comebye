package server

import (
	"sort"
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
		if p.open && (p.agent != reachNone || p.tagged != reachNone || p.chat != reachNone || p.local || p.gate != gateNone) {
			t.Errorf("%s: an open route has no guard to read the rest", pat)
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

// The table and the route table agree on each route's guard.
func TestPolicyAgreesWithTheRouteTable(t *testing.T) {
	for _, rt := range (&Server{}).routeTable(nil) {
		if got, want := policyOf(rt.pattern).access(), rt.who&^notesGPG; got != want {
			t.Errorf("%s: the policy table says %s, the route table %s", rt.pattern, whoLabel(got), whoLabel(want))
		}
	}
}

// The chat helper's routes are the table's.
func TestPolicyAgreesWithTheChatRoutes(t *testing.T) {
	for pat, p := range policies {
		own, listed := chatRoutes[pat]
		if (p.chat != reachNone) != listed || (p.chat == reachOwnPage) != (listed && own) {
			t.Errorf("%s: the policy table's chat reach and chatRoutes differ", pat)
		}
	}
}

// The routes a tagged worker reaches are the table's.
func TestPolicyAgreesWithTheTaggedRoutes(t *testing.T) {
	var reached []string
	for pat, p := range policies {
		if p.tagged != reachNone && p.tagged != reachRefused {
			reached = append(reached, pat)
			if _, ok := taggedRoutes[pat]; !ok {
				t.Errorf("%s: the table lets a tagged worker reach it, taggedRoutes does not list it", pat)
			}
		}
	}
	if len(reached) != len(taggedRoutes) {
		sort.Strings(reached)
		t.Errorf("the table lets a tagged worker reach %d routes, taggedRoutes lists %d:\n%s", len(reached), len(taggedRoutes), strings.Join(reached, "\n"))
	}
}
