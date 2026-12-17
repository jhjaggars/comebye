package server

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agenttoken"
	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/pages"
)

// Agents as callers. The comebye CLI, run by an agent (a coordinator) on
// this host, sends the local agent token (agenttoken, in the state
// directory) instead of a Tailscale identity. Such requests get the
// "agent" role, which may only read (agents, hosts, transcripts and output
// within readGuard's rule, the ledger, inspections of an agent's git state, roles,
// the playbook) and do the workflow's steps: hand off, prompt an agent,
// mark or unmark (proposing a discard included),
// add and read to-do items (answering, finishing and dropping them need a
// recorded coordinator).
// Everything else (keys, answers, images, launching, workers, removals and
// their confirmation, push) is the user's alone: 403.
//
// On a peer with -hub, the agent role's requests are forwarded to the hub
// (which keeps the one ledger), marked X-Comebye-Forwarded; the hub
// authenticates the peer by its Tailscale identity and applies the agent
// role to the forwarded request again.
//
// A tagged node (a spot worker, which WhoIs identified: see capauth.go and
// tagged.go) gets less than that, and it is a real boundary: such a
// node's identity is not something it can claim otherwise. Only
// routes wrapped in authWorker or authAgentLocal admit it, and those it
// reaches are limited to its own host and the recorded coordinators (see
// taggedscope.go). New routes refuse it unless they say otherwise.
//
// A "Chat about this" helper (RoleChat) gets less again: only chatRoutes
// (chatrole.go), whatever its own permission settings let it run.
//
// Other agents' text (output and transcripts) has its own rule: readGuard.
//
// This keeps a well-behaved coordinator inside the workflow and prevents
// accidents. It is not a boundary against a malicious local agent: a
// process with a shell can read the token file, forge the identity header
// on the loopback port, or run git itself. The user's confirmation in the
// app is what guards removals.

const (
	// HeaderAgentToken carries the local agent token.
	HeaderAgentToken = "X-Comebye-Agent-Token"
	// HeaderAgent is the calling agent's herdr pane id ($HERDR_PANE_ID).
	HeaderAgent = "X-Comebye-Agent"
	// HeaderAgentHost is the calling agent's host: set by a peer that
	// forwards to its hub (a local CLI's value is informational; the
	// server's own name is used).
	HeaderAgentHost = "X-Comebye-Agent-Host"
	// HeaderForwarded marks a request a peer forwarded for one of its
	// agents.
	HeaderForwarded = "X-Comebye-Forwarded"
	// HeaderWorkSideOnly marks a read answered for an agent-role caller the
	// hub cannot match to a live agent: it saw only the work side (the
	// user's own terminal without --login).
	HeaderWorkSideOnly = "X-Comebye-Work-Side-Only"
)

type role int

const (
	roleUser role = iota
	roleAgent
)

// caller is who made a request.
type caller struct {
	role role
	// For the agent role: the agent's pane and host ("" when unknown),
	// and whether a peer forwarded the request. tagged: the caller is a
	// tagged node, identified by WhoIs rather than by anything it sent.
	pane, host string
	forwarded  bool
	tagged     bool
	// chat: the Page a chat helper's own token (chattoken.go) binds the
	// caller to; such a caller has only the chat routes, whatever pane it
	// names.
	chat string
}

type callerKey struct{}

// callerOf returns the request's caller (the user when not set).
func callerOf(r *http.Request) caller {
	c, _ := r.Context().Value(callerKey{}).(caller)
	return c
}

func (c caller) agent() bool { return c.role == roleAgent }

// idRE bounds the attribution headers to what herdr's pane ids and host
// names look like.
var idRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9:._-]{0,63}$`)

func cleanID(s string) string {
	s = strings.TrimSpace(s)
	if !idRE.MatchString(s) {
		return ""
	}
	return s
}

// identify authenticates a request: the agent token makes it the agent
// role (an invalid token is refused, never downgraded to anything else);
// otherwise the Tailscale identity, as before, with a peer's forwarded
// agent request turned into the agent role.
func (s *Server) identify(r *http.Request) (caller, bool) {
	// A tagged node was identified by WhoIs (see capPeers);
	// no header, token or login is consulted, and the role can only be the
	// forwarded agent.
	if t, ok := taggedOf(r); ok {
		return caller{role: roleAgent, pane: cleanID(r.Header.Get(HeaderAgent)), host: t.peer, forwarded: true, tagged: true}, true
	}
	if tok := r.Header.Get(HeaderAgentToken); tok != "" {
		if agenttoken.Equal(tok, s.cfg.AgentToken) {
			return caller{role: roleAgent, pane: cleanID(r.Header.Get(HeaderAgent)), host: s.fleet.LocalName()}, true
		}
		// A chat helper's own token: the helper it was issued to, whatever
		// pane the request names.
		if g, ok := s.chatTokens.lookup(tok); ok {
			return caller{role: roleAgent, pane: g.Pane, host: s.fleet.LocalName(), chat: g.Page}, true
		}
		return caller{}, false
	}
	if !s.authorized(r) {
		return caller{}, false
	}
	if r.Header.Get(HeaderForwarded) == "1" {
		return caller{role: roleAgent, pane: cleanID(r.Header.Get(HeaderAgent)), host: s.forwardedHost(r), forwarded: true, chat: chatPageOf(r)}, true
	}
	return caller{role: roleUser}, true
}

// forwardedHost is the host of a peer's forwarded agent request. When
// Tailscale Serve relayed it (X-Forwarded-For, which Serve sets to the real
// source) and WhoIs names the node, the host is the peer registered for that
// node (or the node's own name, which then matches no agent), whatever the
// request claims: a process on one host cannot borrow another host's side.
// Otherwise (a loopback request, no WhoIs) it is the claimed
// X-Comebye-Agent-Host, as the agent role's documented limit allows.
func (s *Server) forwardedHost(r *http.Request) string {
	node, addr, relayed, bad := s.relaySource(r)
	switch {
	case !relayed:
		return strings.ToLower(cleanID(r.Header.Get(HeaderAgentHost)))
	case bad != "":
		return "" // not from Serve, or no node: no host, so no agent and no side
	}
	return s.hostOfNode(node, addr)
}

// access is what a route admits.
type access int

const (
	userOnly access = iota
	// agentOK: the agent role may call it, except a tagged node; on a peer
	// with -hub it is forwarded to the hub.
	agentOK
	// workerOK: as agentOK, and a tagged node may call it too. The handler
	// limits what a tagged node reaches.
	workerOK
	// agentLocal: the agent role may call it, a tagged node included, always
	// answered here.
	agentLocal
)

// guard wraps a handler with the common API headers, authentication and
// the role check for the route.
func (s *Server) guard(a access, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// Every API response (proxied peer calls included) carries this
		// instance's app version, so a stale page notices a deploy.
		h.Set("X-App-Version", s.version)
		// The binary's own version (a tag, or git describe), as opposed to
		// the app-asset hash above.
		if s.cfg.Version != "" {
			h.Set("X-Comebye-Version", s.cfg.Version)
		}
		// A host with no herdr says so, so the hub shows it as a host that
		// hosts no agents by design rather than a broken one with none.
		if s.cfg.HubOnly {
			h.Set("X-Comebye-No-Agents", "1")
		}
		// A provisioner says so, so the hub shows it inside its own entry
		// (it creates and stops the worker VMs) rather than as a host.
		if s.cfg.Provision.Tool != nil {
			h.Set(fleet.RoleHeader, fleet.RoleProvisioner)
		}
		// API responses are never sniffed or stored. A handler that wants
		// revalidation instead (transcripts, with an ETag) overrides
		// Cache-Control.
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		c, ok := s.identify(r)
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if c.agent() {
			if page, ok := s.chatScope(c); ok && !chatAllowed(page, r) {
				chatRoleForbidden(w)
				return
			}
			switch {
			case a == userOnly:
				writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "agent_forbidden", "message": "agents cannot do this through Comebye; it is left to the user in the app"})
				return
			case a == agentOK && c.tagged:
				workerForbidden(w, "")
				return
			case (a == agentOK || a == workerOK) && s.cfg.Upstream != nil && !c.forwarded:
				s.forwardToHub(w, r, c)
				return
			}
			// A read by an agent-role caller the hub cannot match to a live
			// agent (the user's own terminal, paneless) sees only the work
			// side while labels are on: say so, so the CLI can point the
			// user at --login.
			if isRead(r) && !c.tagged && s.labels.get() != nil {
				if _, ok := s.callerAgent(c); !ok {
					h.Set(HeaderWorkSideOnly, "1")
				}
			}
		} else if !s.originGate(w, r) {
			return // a request as the user from an agent's pane (logingate.go)
		}
		next(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, c)))
	}
}

// isRead: r reads and changes nothing: a GET or HEAD, or the recall query
// (a POST for its body).
func isRead(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead || (r.Method == http.MethodPost && r.URL.Path == "/api/recall/query")
}

// auth admits the user only.
func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc { return s.guard(userOnly, next) }

// authAgent admits the user and the agent role (forwarded to the hub on a
// peer with -hub), but not a tagged node.
func (s *Server) authAgent(next http.HandlerFunc) http.HandlerFunc { return s.guard(agentOK, next) }

// authWorker is authAgent that admits a tagged node too.
func (s *Server) authWorker(next http.HandlerFunc) http.HandlerFunc { return s.guard(workerOK, next) }

// authAgentLocal admits the user and the agent role, a tagged node
// included, answered here.
func (s *Server) authAgentLocal(next http.HandlerFunc) http.HandlerFunc {
	return s.guard(agentLocal, next)
}

// forwardToHub sends an agent's request to the hub. Per-agent calls on
// this host's own routes (/api/agents/{target}/...) become host-qualified
// ones, since the hub's bare routes mean its own agents.
func (s *Server) forwardToHub(w http.ResponseWriter, r *http.Request, c caller) {
	segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(segs) >= 3 && segs[0] == "api" && segs[1] == "agents" {
		segs = append([]string{"api", "hosts", s.fleet.LocalName()}, segs[1:]...)
	}
	if len(segs) == 2 && segs[0] == "api" && segs[1] == "settings" { // this host's, not the hub's
		segs = []string{"api", "hosts", s.fleet.LocalName(), "settings"}
	}
	maxBody, timeout := int64(64<<10), 30*time.Second
	switch {
	case r.URL.Path == "/api/handoffs" || strings.HasPrefix(r.URL.Path, "/api/handoffs/"):
		maxBody, timeout = maxLaunchPrompt+64<<10, workerTimeout+30*time.Second
	case strings.HasSuffix(r.URL.Path, "/prompt"):
		maxBody, timeout = 1<<20, 45*time.Second
	case r.URL.Path == "/api/pages" || strings.HasPrefix(r.URL.Path, "/api/pages/"):
		maxBody, timeout = pages.PageMaxRequest, 60*time.Second
	case r.URL.Path == "/api/report":
		maxBody = maxReportBody
	case r.URL.Path == "/api/landings":
		timeout = 75 * time.Second // the hub checks the worktree on its host first
	case r.URL.Path == "/api/push":
		timeout = 190 * time.Second // the read, then the push the user approved (pushgate.go)
	}
	// Only the query parameters the agent role's routes read.
	q := url.Values{}
	for _, k := range []string{"limit", "skip", "from", "lines", "source", "agent", "diff", "all", "kind", "state", "mine", "handoff", "body", "text", "version", "to", "since", "by", "bucket", "tz", "project", "model", "host", "role", "purpose", "session", "path", "list"} {
		if v := r.URL.Query().Get(k); v != "" {
			q.Set(k, v)
		}
	}
	req := fleet.UpstreamRequest{
		Method: r.Method, Segments: segs, Query: q, MaxBody: maxBody, Timeout: timeout,
		Header: forwardHeader(c),
	}
	req.Header.Set(HeaderAgentHost, s.fleet.LocalName())
	if ap := r.Header.Get(HeaderApproval); ap != "" { // the retry of a gated call (gate.go)
		req.Header.Set(HeaderApproval, ap)
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPut { // a PUT carries a body too (the page thumbnails)
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			writeJSONStatus(w, http.StatusRequestEntityTooLarge, map[string]string{"code": "too_large", "message": "the request is too large"})
			return
		}
		req.Body = b
	}
	s.cfg.Upstream.Forward(r.Context(), w, req)
}

// forwardHeader is what a forwarded request says about its caller: that it
// was forwarded, the agent's pane, and the Page a chat helper is bound to.
func forwardHeader(c caller) http.Header {
	h := http.Header{HeaderForwarded: {"1"}}
	if c.pane != "" {
		h.Set(HeaderAgent, c.pane)
	}
	if c.chat != "" {
		h.Set(HeaderChatPage, c.chat)
	}
	return h
}

// agentRef is the calling agent's host-qualified id ("" when unknown).
func (c caller) agentRef() string {
	if c.pane == "" || c.host == "" {
		return ""
	}
	return c.host + "/" + c.pane
}

// by names who made a request, for the ledger's "from" and "by": the
// agent (its name and id) for the agent role, else the body's value or
// the Tailscale login.
func (s *Server) by(r *http.Request, given string) string {
	c := callerOf(r)
	if !c.agent() {
		return requester(r, given)
	}
	ref := c.agentRef()
	if ref == "" {
		host := c.host
		if host == "" {
			host = s.fleet.LocalName()
		}
		return "an agent on " + host
	}
	for _, a := range s.fleet.Agents() {
		if a.ID == ref && a.Name != "" {
			return a.Name + " (" + ref + ")"
		}
	}
	return ref
}

// handleWhoami tells the CLI how this instance sees it.
func (s *Server) handleWhoami(w http.ResponseWriter, r *http.Request) {
	c := callerOf(r)
	resp := whoamiView{Host: s.fleet.LocalName(), Role: "user", Ledger: s.ledger != nil, Version: s.cfg.Version, HubMode: s.fleet.IsHub(), PublicURL: s.cfg.PublicURL}
	switch {
	case s.ledger != nil:
		resp.Hub = "self"
	case s.cfg.Upstream != nil:
		resp.Hub = s.cfg.Upstream.URL()
	}
	if c.agent() {
		resp.Role = "agent"
		resp.Agent = c.agentRef()
		resp.By = s.by(r, "")
	}
	writeJSON(w, resp)
}
