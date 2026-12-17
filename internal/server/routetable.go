package server

import (
	"net/http"
	"strings"
)

// The server keeps its routes in a table (routeTable in server.go, and the
// per-area tables it gathers) so that the routes it registers can also be
// listed: docs/api.md's route list is generated from Routes by
// go generate ./docs (tools/docgen).

// route is one entry of the route table: the ServeMux pattern, who may call
// it, and the handler without its guard.
type route struct {
	pattern string
	who     access
	h       http.HandlerFunc
}

const (
	// selfChecked: no guard; the handler decides who it answers (the app's
	// files, the page library, a permit that checks its caller itself).
	selfChecked access = 100
	// notesGPG, or'ed into who, wakes the GPG watcher after the guarded
	// route has run (gpgNoted).
	notesGPG access = 1 << 8
)

// guarded is the route's handler behind its guard.
func (s *Server) guarded(rt route) http.HandlerFunc {
	who := rt.who &^ notesGPG
	h := rt.h
	if who != selfChecked {
		h = s.guard(who, h)
	}
	if rt.who&notesGPG != 0 {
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
	switch a &^ notesGPG {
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
		out = append(out, RouteDoc{Method: method, Path: path, Who: whoLabel(rt.who)})
	}
	return out
}
