package server

import (
	"net/http"
)

// The hub, not the helper's own permission settings, bounds what a "Chat
// about this" helper may do. An agent whose recorded role is RoleChat gets
// only the routes in chatRoutes (matched by the route's registered pattern,
// so a new route is refused to it until it is listed here); every other route
// answers 403 chat_role. Settings the user keeps for claude (allow rules, a
// hook, a mod) can widen what the helper may run in its shell, but not what
// the hub does for it.
//
// The role is looked up by the calling agent's host-qualified pane id, which
// the CLI sends from $HERDR_PANE_ID: like the rest of the agent role, it
// keeps a well-behaved helper inside its job; it is not a boundary against a
// process that withholds or forges that header (see agentauth.go).

// chatRoutes are the registered patterns a chat helper may call. The value
// says whether the route is tied to the helper's own Page (the {id} in the
// path must be that Page).
//
// Since slice 4 of issue #164 a helper has the web (WebSearch, WebFetch), so
// it reads nothing it could send elsewhere that it did not get from the
// user or its Page: the ledger, the agent list and other agents'
// transcripts and output are not listed (`comebye read` and `comebye
// ledger` answer 403 chat_role), for every chat helper.
var chatRoutes = map[string]bool{
	"GET /api/whoami":             false,
	"GET /api/pages/{id}":         true, // `comebye pages show`
	"POST /api/pages/{id}/note":   true, // `comebye pages note`
	"POST /api/pages/{id}/edit":   true, // `comebye pages edit`, only while the user's grant is on (pageedit.go)
	"POST /api/pages/{id}/images": true, // `comebye pages image`, the same grant (pageimage.go)
}

// chatRoleOf returns the caller's chat role, if the caller is an agent whose
// recorded role is RoleChat.
func (s *Server) chatRoleOf(c caller) (Role, bool) {
	if !c.agent() || c.tagged {
		return Role{}, false
	}
	ref := c.agentRef()
	if ref == "" || s.roles == nil {
		return Role{}, false
	}
	r, ok := s.liveRoles()[ref]
	if !ok || r.Role != RoleChat {
		return Role{}, false
	}
	return r, true
}

// chatAllowed reports whether a chat helper with role may call the route.
func chatAllowed(role Role, r *http.Request) bool {
	own, ok := chatRoutes[r.Pattern]
	if !ok {
		return false
	}
	return !own || (role.Page != "" && r.PathValue("id") == role.Page)
}

func chatRoleForbidden(w http.ResponseWriter) {
	writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "chat_role", "message": "a chat helper can only read its Page, file a note about it, and edit it when the user allows"})
}
