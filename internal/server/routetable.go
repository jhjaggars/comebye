package server

import (
	"net/http"
	"strings"
)

// The server keeps its routes in a table (routeTable in server.go, and the
// per-area tables it gathers) so that the routes it registers can also be
// listed: docs/api.md's route list is generated from Routes by
// go generate ./docs (tools/docgen).

// route is one entry of the route table: the ServeMux pattern and the
// handler without its guard. Who may call it is the pattern's entry in the
// policy table (policy.go).
type route struct {
	pattern string
	h       http.HandlerFunc
}

// gpgNotedRoutes wake the GPG watcher after the guarded route has run
// (gpgNoted).
var gpgNotedRoutes = map[string]bool{
	"POST /api/approvals":               true,
	"POST /api/approvals/{id}/withdraw": true,
}

// guarded is the route's handler behind its guard.
func (s *Server) guarded(rt route) http.HandlerFunc {
	h := rt.h
	if !policyOf(rt.pattern).open {
		h = s.guard(h)
	}
	if gpgNotedRoutes[rt.pattern] {
		h = s.gpgNoted(h)
	}
	return h
}

// RouteDoc is a route as the docs list it.
type RouteDoc struct {
	Method, Path, Who string
}

// whoLabel says in words who a route admits (see access in agentauth.go).
func whoLabel(a access) string {
	switch a {
	case userOnly:
		return "user"
	case agentOK:
		return "user, agent"
	case workerOK:
		return "user, agent, tagged node"
	case agentLocal:
		return "user, agent, tagged node (answered here)"
	case selfChecked:
		return "no guard (the handler decides)"
	}
	return "unknown"
}

// Routes lists the main listener's routes in the order they are
// registered. It builds the table on an empty server: the table's entries
// only name their handlers, so nothing runs.
func Routes() []RouteDoc {
	var out []RouteDoc
	for _, rt := range (&Server{}).routeTable(nil) {
		method, path, _ := strings.Cut(rt.pattern, " ")
		out = append(out, RouteDoc{Method: method, Path: path, Who: whoLabel(policyOf(rt.pattern).access())})
	}
	return out
}

// TaggedRouteDoc is a route a tagged worker reaches, as docs/security.md
// lists it: how far it gets, and how the handler keeps it there.
type TaggedRouteDoc struct {
	Method, Path, Reach, Why string
}

// TaggedRoutes lists, from the policy table, every route a tagged worker
// reaches past the guard, in the order they are registered.
func TaggedRoutes() []TaggedRouteDoc {
	var out []TaggedRouteDoc
	for _, rt := range (&Server{}).routeTable(nil) {
		p := policyOf(rt.pattern)
		if p.tagged == reachNone || p.tagged == reachRefused {
			continue
		}
		method, path, _ := strings.Cut(rt.pattern, " ")
		out = append(out, TaggedRouteDoc{Method: method, Path: path, Reach: taggedReachLabel[p.tagged], Why: p.why})
	}
	return out
}

// taggedReachLabel says in words how far a tagged worker gets.
var taggedReachLabel = map[reach]string{
	reachAny:                  "no other host's work in the answer",
	reachOwnHost:              "its own host's",
	reachOwnHostOrCoordTarget: "its own host's agents and the coordinators",
}
