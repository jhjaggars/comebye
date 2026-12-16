package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// Deploying is the user's alone.
//
// Two commands deploy: comebye upgrade installs a new comebye over a host's
// and restarts it, and comebye land --deploy tells a worker to deploy what it
// lands once CI is green. Neither is an agent's to start, a recorded
// coordinator's included: the user asks for a deploy and runs it, from their
// own terminal (--login, or COMEBYE_LOGIN outside a herdr pane) or the app.
// deployUserOnly is the one check; the hub asks it
//
//   - for a landing that carries deploy (POST /api/landings), which records
//     it on the approval, so the CLI tells the worker to deploy only when the
//     hub recorded it;
//   - for the upgrade permit (POST /api/upgrade/permit) that comebye upgrade
//     asks this host's server for before it installs anything.
//
// A user-role request has passed originGate (agentauth.go) already: the
// login sent from an agent's pane, or by a process started in one, is
// refused there (agent_origin). An upgrade the server starts itself (the
// app's Upgrade button, a hub upgrading its peer, both user-only routes)
// runs with a one-time permit instead of a login: it is good once, for a
// short while, and lives only in this server's memory and that run's
// environment.
//
// As everywhere in the agent role, this stops a well-meaning agent, not a
// hostile one: a process with a shell can download and install a binary
// itself.

// HeaderUpgradePermit carries the one-time permit of an upgrade run the
// server started itself.
const HeaderUpgradePermit = "X-Comebye-Upgrade-Permit"

// permitTTL is how long a minted permit may be spent.
const permitTTL = 15 * time.Minute

// deployUserOnly reports whether the caller may deploy (what names the
// deploy, for the refusal): only the user. It answers the refusal itself.
func (s *Server) deployUserOnly(w http.ResponseWriter, r *http.Request, what string) bool {
	c := callerOf(r)
	if !c.agent() {
		return true
	}
	if c.tagged {
		workerForbidden(w, "")
		return false
	}
	writeJSONStatus(w, http.StatusForbidden, apiErr("deploy_user_only", what+" is the user's alone, a coordinator's request included: ask the user (comebye todo add). The user runs it from their own terminal (--login, or COMEBYE_LOGIN outside a herdr pane) or in the app."))
	return false
}

// handleUpgradePermit answers comebye upgrade's question, may this host be
// upgraded now: for the user, or for a run this server started with its
// one-time permit. Anyone else is refused before anything is installed.
func (s *Server) handleUpgradePermit(w http.ResponseWriter, r *http.Request) {
	if p := r.Header.Get(HeaderUpgradePermit); p != "" {
		w.Header().Set("Cache-Control", "no-store")
		if !s.upgradePermits.spend(p) {
			writeJSONStatus(w, http.StatusForbidden, apiErr("deploy_user_only", "this upgrade permit is unknown, spent or expired: upgrading comebye is the user's alone"))
			return
		}
		s.auditBy(ledger.AuditEvent{By: "the app", Action: "upgrade.permit", Host: s.fleet.LocalName(), OK: true, Detail: "a run the server started"})
		writeJSON(w, map[string]any{"ok": true})
		return
	}
	s.guard(agentLocal, func(w http.ResponseWriter, r *http.Request) {
		if !s.deployUserOnly(w, r, "upgrading comebye") {
			return
		}
		s.auditBy(ledger.AuditEvent{By: s.by(r, ""), Action: "upgrade.permit", Host: s.fleet.LocalName(), OK: true, Detail: "comebye upgrade"})
		writeJSON(w, map[string]any{"ok": true})
	})(w, r)
}

// permitStore holds the one-time upgrade permits.
type permitStore struct {
	mu sync.Mutex
	m  map[string]time.Time // permit -> when it was minted
}

// mint makes a new permit.
func (p *permitStore) mint() string {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	tok := hex.EncodeToString(b[:])
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.m == nil {
		p.m = map[string]time.Time{}
	}
	now := time.Now()
	for k, at := range p.m {
		if now.Sub(at) > permitTTL {
			delete(p.m, k)
		}
	}
	p.m[tok] = now
	return tok
}

// spend reports whether tok is a live permit, and spends it.
func (p *permitStore) spend(tok string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, at := range p.m {
		if subtle.ConstantTimeCompare([]byte(k), []byte(tok)) == 1 {
			delete(p.m, k)
			return time.Since(at) <= permitTTL
		}
	}
	return false
}
