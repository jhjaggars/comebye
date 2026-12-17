package server

import (
	"net/http"
)

// The hub, not the helper's own permission settings, bounds what a "Chat
// about this" helper may do. An agent whose recorded role is RoleChat gets
// only the routes the policy table opens to it (matched by the route's
// registered pattern, so a new route is refused to it until its entry says
// otherwise); every other route answers 403 chat_role. Settings the user keeps for claude (allow rules, a
// hook, a mod) can widen what the helper may run in its shell, but not what
// the hub does for it.
//
// A claude helper is started with a token of its own (chattoken.go) that
// binds it to its Page, so these limits hold whatever pane id it sends or
// leaves out. A helper with no such token (a kind with no read-only mode,
// started anyway) is recognised by its recorded role, looked up by the
// host-qualified pane id the CLI sends from $HERDR_PANE_ID.

// The routes a chat helper may call are those whose entry in the policy
// table (policy.go) gives the chat helper a reach: whoami, and its own Page
// (show, note, and edit and images while the user's grant is on).
//
// Since slice 4 of issue #164 a helper has the web (WebSearch, WebFetch), so
// it reads nothing it could send elsewhere that it did not get from the
// user or its Page: the ledger, the agent list and other agents'
// transcripts and output are not open to it (`comebye read` and `comebye
// ledger` answer 403 chat_role), for every chat helper.

// chatScope reports whether the caller is a chat helper, and the Page it
// is bound to: by its chat token (on this host, or named by the peer that
// forwarded it), else by its recorded role. The one check the guard asks.
func (s *Server) chatScope(c caller) (string, bool) {
	if !c.agent() || c.tagged {
		return "", false
	}
	if c.chat != "" {
		return c.chat, true
	}
	if r, ok := s.chatRoleOf(c); ok {
		return r.Page, true
	}
	return "", false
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

// chatAllowed reports whether a chat helper bound to page may call the
// route whose policy is p.
func chatAllowed(p policy, page string, r *http.Request) bool {
	switch p.chat {
	case reachAny:
		return true
	case reachOwnPage:
		return page != "" && page != chatNoPage && r.PathValue("id") == page
	}
	return false
}

func chatRoleForbidden(w http.ResponseWriter) {
	writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "chat_role", "message": "a chat helper can only read its Page, file a note about it, and edit it when the user allows"})
}
