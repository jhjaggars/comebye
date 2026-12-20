package server

import (
	"context"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/throwaway"
)

// The user gate on labels, scopes and settings.
//
// Labels (labels.go) and coordinator scopes (scope.go) are what stop a
// work-side agent, so a work-side agent must not be able to change them.
// Their routes are userOnly, but the user role is the Tailscale login header,
// and on the loopback port any local process can send it: an agent's own
// shell could run `comebye labels set … --login` and pass. userGate closes
// that for the label and scope writes, and keeps the user's own CLI working
// (from a plain shell, a herdr pane that runs no agent, or the app):
//
//  1. The CLI says where it runs: with --login it still sends the pane it
//     runs in (HERDR_PANE_ID) and its host, or the id of the held agent it
//     runs for (COMEBYE_AGENT_ID, internal/holder). A held agent's id is
//     always refused: a holder runs nothing but an agent (a throwaway hub
//     alone ignores other hubs' held agents: heldCounts). A pane that runs
//     a live agent is refused, looked up on every host the request may come from: this
//     one, the node Tailscale Serve relayed it from (WhoIs, which the
//     request cannot choose), and the host the CLI names (originHosts). A
//     pane id is only a host's own, so the same id on another host is not
//     the agent's.
//  2. The hub looks for itself: for a loopback connection it finds the
//     process at the other end (Linux: /proc/net/tcp and the processes'
//     sockets) and walks up its parents. If any of them was started in a
//     pane that runs a live agent here (HERDR_PANE_ID in its environment,
//     which a child cannot change), or by a holder (any held agent's
//     COMEBYE_AGENT_ID), it is refused. An agent that drops the variable
//     from its own environment is still found by its parents'.
//     A process the hub cannot see (another user's, such as tailscaled
//     relaying the app) is not an agent's.
//  3. A request Tailscale Serve relayed from another node (X-Forwarded-For,
//     resolved with WhoIs) is refused when that node's host is labelled
//     work: a work machine does not relabel the fleet. Serve writes exactly
//     one address there (it drops what the client sent), so a request with
//     any other X-Forwarded-For, or one WhoIs cannot name, is refused too.
//     An unlabelled node (the user's phone or laptop running the app) may.
//
// Refusals are 403 agent_origin. As everywhere in the agent role
// (agentauth.go), this stops a well-meaning agent, not a hostile one: a
// process that detaches from its parents (setsid) and clears its environment,
// or edits the hub's files, is not stopped by it. The app is where the user
// changes labels and scopes when in doubt.

// userGate reports whether a user-role write of what may go ahead; it answers
// the refusal itself.
func (s *Server) userGate(w http.ResponseWriter, r *http.Request, what string) bool {
	why := s.agentOrigin(r)
	if why == "" {
		return true
	}
	writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "agent_origin", "message": "refused: " + what + " is the user's alone to change, and this request " + why +
		". Agents must not change labels, scopes or settings, even with --login: ask the user (comebye todo add). The user can run the command from a shell that is not an agent's, or use the app."})
	return false
}

// userGated is userGate as a route wrapper, for a user-only write of what.
func (s *Server) userGated(what string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.userGate(w, r, what) {
			next(w, r)
		}
	}
}

// agentOrigin says why a request comes from an agent ("" when it does not
// seem to).
func (s *Server) agentOrigin(r *http.Request) string {
	c := callerOf(r)
	if c.agent() {
		return "was made with the agent token"
	}
	if why := s.paneOrigin(r); why != "" {
		return why
	}
	host, bad := s.serveSource(r)
	if bad != "" {
		return bad
	}
	if host != "" {
		if l := s.labels.get(); l != nil && l.Hosts[host] == SideWork {
			return "was relayed from host " + host + ", which is labelled work"
		}
	}
	return ""
}

// paneOrigin says why a request comes from an agent's pane on this host:
// the pane it says it runs in (1 above), or the pane its process or one of
// its parents was started in (2). "" when neither.
func (s *Server) paneOrigin(r *http.Request) string {
	return s.paneOriginOf(r, true)
}

// paneOriginOf is paneOrigin; scanBrowser false skips the look at the
// process (2) for a request a browser or fetch made (Sec-Fetch-Mode): the
// app on this host's loopback opens many connections, and the scan of every
// process for each one costs more than a page can wait. The CLI and curl do
// not send it; an agent that forges a browser's headers sets out to escape
// the check, which (as above) it is not built to stop.
func (s *Server) paneOriginOf(r *http.Request, scanBrowser bool) string {
	if p := cleanID(r.Header.Get(HeaderAgent)); p != "" {
		if s.heldCounts(p) {
			return "was made for held agent " + p
		}
		for _, h := range s.originHosts(r) {
			if s.agentPaneOn(p, h) {
				return "was made from agent pane " + p + " on " + h
			}
		}
	}
	if !scanBrowser && r.Header.Get("Sec-Fetch-Mode") != "" {
		return ""
	}
	find := s.connPane
	if find == nil {
		find = procConnPane
	}
	panes, pid := find(r)
	for _, p := range panes {
		if s.heldCounts(p) {
			return fmt.Sprintf("comes from a process (pid %d) started for held agent %s", pid, p)
		}
		if s.agentPaneOn(p, s.fleet.LocalName()) {
			return fmt.Sprintf("comes from a process (pid %d) started in agent pane %s on %s", pid, p, s.fleet.LocalName())
		}
	}
	return ""
}

// heldCounts reports whether id is a held agent that must not act as the
// user here. On a real hub that is every held agent, known or not. Only a
// throwaway hub (-throwaway ROOT, which main refuses to start unless its
// HOME, state, address and credentials are all its own) with its holders
// directory, if it has one, under ROOT lets another hub's held agent through: a test or
// browser suite that a held agent runs is the user of the hub it started,
// and has nothing of the real user's to reach there. The throwaway hub's own
// held agents, and its peers', are refused as on a real hub. -test-mode alone
// changes nothing here: nothing stops a hub on real state from having it.
func (s *Server) heldCounts(id string) bool {
	if !holder.ValidID(id) {
		return false
	}
	if s.cfg.Throwaway == "" {
		return true
	}
	if d := s.cfg.Stream.Driver; d != nil { // nil: a hub-only one, which holds none
		if !throwaway.Under(s.cfg.Throwaway, d.Dir) {
			return true
		}
		if _, err := holder.ReadSpec(d.Dir, id); !os.IsNotExist(err) {
			return true // its own, or a spec it cannot read
		}
	}
	return slices.ContainsFunc(s.fleet.Agents(), func(a herdr.AgentInfo) bool { return a.PaneID == id })
}

// Every request as the user. The user role is the Tailscale login header,
// which any local process can send, so a request made as the user from an
// agent's pane, or by a process started in one, is refused (agent_origin):
// an agent must not get the user's reach by adding --login, to read (the
// read commands' --login, which shows both sides) or to act (park, resume,
// restart, queue --release, peer, sign-in, launch, and every other route
// that is the user's alone). userGate adds the work-host rule for labels,
// scopes and settings; this gate does not refuse what Serve relays from a
// work-labelled host: that is the user's app on that device.
//
// originGate reports whether a user-role request may go ahead; it answers
// the refusal itself.
func (s *Server) originGate(w http.ResponseWriter, r *http.Request) bool {
	why := s.paneOriginOf(r, false)
	if why == "" {
		return true
	}
	writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "agent_origin", "message": "refused: acting as the user (--login) is the user's alone, reads included, and this request " + why +
		". Agents use their own token (drop --login): they must not act as the user, nor change labels, scopes or settings. Ask the user (comebye todo add). The user can run the command from a shell that is not an agent's, or use the app."})
	return false
}

// agentPaneOn: pane runs a live agent on host (this host's agents carry no
// host or this host's name).
func (s *Server) agentPaneOn(pane, host string) bool {
	local := s.fleet.LocalName()
	for _, a := range s.fleet.Agents() {
		h := a.Host
		if h == "" {
			h = local
		}
		if a.PaneID == pane && sameHost(h, host) {
			return true
		}
	}
	return false
}

// originHosts are the hosts a request may come from, for the pane it names:
// this host; the host of the node Tailscale Serve relayed it from, when it
// did (relayedHost); and the host the CLI says it runs on
// (X-Comebye-Agent-Host). Each only adds a refusal, so a claimed host
// cannot take one away.
func (s *Server) originHosts(r *http.Request) []string {
	out := []string{s.fleet.LocalName()}
	add := func(h string) {
		if h != "" && !slices.ContainsFunc(out, func(o string) bool { return sameHost(o, h) }) {
			out = append(out, h)
		}
	}
	if node, addr, relayed, bad := s.relaySource(r); relayed && bad == "" {
		add(s.hostOfNode(node, addr))
	}
	add(strings.ToLower(cleanID(r.Header.Get(HeaderAgentHost))))
	return out
}

// relaySource is the node (its MagicDNS name, from WhoIs) and address
// Tailscale Serve relayed r from. relayed is false when r carries no
// X-Forwarded-For or the hub has no WhoIs to ask; bad says why the source
// cannot be told: Serve replaces any X-Forwarded-For a client sends with
// exactly one address, the real source (ipnlocal's reverse proxy strips the
// client's copy), so anything else did not come from Serve.
func (s *Server) relaySource(r *http.Request) (node, addr string, relayed bool, bad string) {
	src := r.Header.Values("X-Forwarded-For")
	if s.cfg.WhoIs == nil || len(src) == 0 {
		return "", "", false, ""
	}
	if len(src) != 1 || !validAddr(src[0]) {
		return "", "", true, "carries an X-Forwarded-For that Tailscale Serve did not write"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	id, err := s.cfg.WhoIs.WhoIs(ctx, src[0])
	if err != nil || id.Node == "" {
		return "", src[0], true, "was relayed from a node the hub cannot identify (WhoIs " + src[0] + ")"
	}
	return id.Node, src[0], true, ""
}

// hostOfNode is the fleet host of a node Serve relayed from: the peer
// registered for it (by name or by address), else the node's own first
// label, which then matches no agent.
func (s *Server) hostOfNode(node, addr string) string {
	for _, h := range []string{node, addr} {
		if name, _, ok := s.fleet.FindByHost(h); ok {
			return strings.ToLower(name)
		}
	}
	first, _, _ := strings.Cut(node, ".")
	return strings.ToLower(first)
}

// serveSource is the host (the first label of the node's MagicDNS name) of a
// request Tailscale Serve relayed from another node ("" when there is none,
// or the hub has no WhoIs to tell), and why the request must be refused when
// its source cannot be told (relaySource): a source WhoIs cannot name is not
// trusted to change labels.
func (s *Server) serveSource(r *http.Request) (host, bad string) {
	node, _, _, bad := s.relaySource(r)
	if bad != "" {
		return "", bad
	}
	host, _, _ = strings.Cut(node, ".")
	return strings.ToLower(host), ""
}

// ---- the connecting process (Linux) ----

// procRoot is /proc (tests point it elsewhere).
var procRoot = "/proc"

// procConnPane finds the process at the other end of a loopback request and
// the herdr panes it and its parents were started in (each one's
// HERDR_PANE_ID, and a held agent's COMEBYE_AGENT_ID: every ancestor counts,
// so a child that sets another pane's id, or drops its own, does not hide
// its parents'). None when the connection is not loopback, the
// process cannot be seen, or no pane is found.
func procConnPane(r *http.Request) ([]string, int) {
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !remote.Addr().Unmap().IsLoopback() {
		return nil, 0
	}
	la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return nil, 0
	}
	local, err := netip.ParseAddrPort(la.String())
	if err != nil {
		return nil, 0
	}
	inode := socketInode(remote, local)
	if inode == "" {
		return nil, 0
	}
	if c, ok := connCache.get(inode); ok {
		return c.panes, c.pid
	}
	var c connOrigin
	if c.pid = socketOwner(inode); c.pid != 0 {
		c.panes = panesOfProcess(c.pid)
	}
	connCache.put(inode, c)
	return c.panes, c.pid
}

// connOrigin is what procConnPane found for one socket.
type connOrigin struct {
	panes []string
	pid   int
}

// connCache keeps procConnPane's answer per socket inode for a minute: a
// kept-alive connection (the app in a browser on this host) sends many
// requests over one socket, and the scan of every process's descriptors is
// the costly part. An inode names one socket for as long as it is open, and
// the processes that hold it and their environments do not change.
var connCache = &originCache{m: map[string]cachedOrigin{}}

type cachedOrigin struct {
	connOrigin
	at time.Time
}

type originCache struct {
	mu sync.Mutex
	m  map[string]cachedOrigin
}

const (
	connOriginTTL = time.Minute
	connOriginMax = 1024
)

func (c *originCache) get(inode string) (connOrigin, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[inode]
	if !ok || time.Since(e.at) > connOriginTTL {
		return connOrigin{}, false
	}
	return e.connOrigin, true
}

func (c *originCache) put(inode string, o connOrigin) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= connOriginMax {
		now := time.Now()
		for k, e := range c.m {
			if now.Sub(e.at) > connOriginTTL {
				delete(c.m, k)
			}
		}
		if len(c.m) >= connOriginMax {
			c.m = map[string]cachedOrigin{}
		}
	}
	c.m[inode] = cachedOrigin{o, time.Now()}
}

// procHex is an address as /proc/net/tcp{,6} writes it: the address in host
// (little-endian) 32-bit words, then the port, in hex.
func procHex(ap netip.AddrPort) string {
	a := ap.Addr()
	var b []byte
	if a.Is4() {
		v := a.As4()
		b = []byte{v[3], v[2], v[1], v[0]}
	} else {
		v := a.As16()
		for i := 0; i < 16; i += 4 {
			b = append(b, v[i+3], v[i+2], v[i+1], v[i])
		}
	}
	return strings.ToUpper(hex.EncodeToString(b)) + ":" + fmt.Sprintf("%04X", ap.Port())
}

// socketInode is the inode of the client's end of the connection from
// remote (the client) to local (this server).
func socketInode(remote, local netip.AddrPort) string {
	for _, f := range []string{"net/tcp", "net/tcp6"} {
		b, err := os.ReadFile(filepath.Join(procRoot, f))
		if err != nil {
			continue
		}
		forms := [][2]string{{procHex(remote), procHex(local)}}
		if remote.Addr().Is4() && f == "net/tcp6" { // a v4 socket on a v6 listener
			m := func(ap netip.AddrPort) netip.AddrPort {
				return netip.AddrPortFrom(netip.AddrFrom16(ap.Addr().As16()), ap.Port())
			}
			forms = append(forms, [2]string{procHex(m(remote)), procHex(m(local))})
		}
		for _, line := range strings.Split(string(b), "\n") {
			fs := strings.Fields(line)
			if len(fs) < 10 {
				continue
			}
			for _, fm := range forms {
				if fs[1] == fm[0] && fs[2] == fm[1] && fs[9] != "0" {
					// Another user's socket (tailscaled relaying the app,
					// root): its process cannot be seen, so it is not an
					// agent's, and the scan of every process is skipped.
					if uid, err := strconv.Atoi(fs[7]); err == nil && uid != os.Getuid() {
						return ""
					}
					return fs[9]
				}
			}
		}
	}
	return ""
}

// socketOwner is a process that holds the socket inode open (0: none seen).
func socketOwner(inode string) int {
	want := "socket:[" + inode + "]"
	// The hub's own connection (a call it makes to itself, or to a peer on
	// the same host) is no agent's: answer that before scanning every
	// process, which never finds it (this process is skipped).
	if holdsFD(filepath.Join(procRoot, strconv.Itoa(os.Getpid()), "fd"), want) {
		return 0
	}
	procs, err := os.ReadDir(procRoot)
	if err != nil {
		return 0
	}
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		if holdsFD(filepath.Join(procRoot, p.Name(), "fd"), want) {
			return pid
		}
	}
	return 0
}

// holdsFD: a file descriptor in dir (/proc/PID/fd) links to want.
func holdsFD(dir, want string) bool {
	fds, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, fd := range fds {
		if t, err := os.Readlink(filepath.Join(dir, fd.Name())); err == nil && t == want {
			return true
		}
	}
	return false
}

// panesOfProcess are the HERDR_PANE_IDs and COMEBYE_AGENT_IDs of pid and
// its parents (at most 64 steps up), nearest first.
func panesOfProcess(pid int) []string {
	return slices.DeleteFunc(holder.AgentsAbove(procRoot, pid), func(v string) bool { return cleanID(v) == "" })
}

// parentPID reads a process's parent from /proc/PID/stat (0 when unknown).
func parentPID(pid int) int { return holder.ParentPID(procRoot, pid) }
