package server

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// One "changed" event for the app (issue #143, slice 1).
//
// Every store the app shows tells the open apps when it is written, through
// one hook per store, so a screen fetches it again at once instead of polling:
//
//	ledger    the ledger, roles, the ledger's cached worktree checks (and so
//	          Archived, which the ledger holds), and what the hub did (the
//	          Status board's lane)
//	todos     the to-do list, and the approvals its items show
//	pages     pages and their comments
//	parked    this host's park records (a peer's are relayed by the hub)
//	releases  the rollout, the deploy record, a release's to-do item
//	usage     the token counts
//	summaries the activity summaries (summaries.go), the user's alone
//	job:<id>  a provision job (the provisioner's and the hub's copy), a
//	          sign-in, job:wake for the hub's book of host starts, or
//	          job:provision-hosts for a provisioner's book of its hosts
//	transcript:<agent id>  a watched agent's session file (transcriptwatch.go)
//
// The hook is the store's own write, so a new write path needs nothing more.
// changed_test.go lists every store the Server holds and fails for one with
// no kind here (or no reason why the app never shows it).

// wireChanged connects each store's write hook to Changed. New calls it once
// the stores are open; the park and comment stores open on first use and
// are wired there (parkStore, commentsStore).
func (s *Server) wireChanged() {
	if s.ledger != nil {
		s.ledger.OnSave(func() { s.Changed(state.ChangedLedger) })
	}
	if s.roles != nil {
		s.roles.onSave = func() { s.Changed(state.ChangedLedger) } // the ledger carries the roles
	}
	if s.todos != nil {
		t := s.todos
		var relSig string
		t.OnSave = func() { // t.mu is held
			s.Changed(state.ChangedTodos)
			// The Releases tab shows the release's own item: tell it too
			// when a release item is what changed.
			if sig := releaseItemsSig(t.Data.Items); sig != relSig {
				relSig = sig
				s.Changed(state.ChangedReleases)
			}
		}
		relSig = releaseItemsSig(t.Data.Items)
	}
	if s.events != nil {
		s.events.onSave = func() { s.Changed(state.ChangedLedger) } // the board's "the hub did" lane
	}
	if s.approvals != nil {
		s.approvals.OnSave = func() { s.Changed(state.ChangedTodos) } // a to-do shows its approval's state
	}
	if s.pages != nil {
		s.pages.OnSave = func() { s.Changed(state.ChangedPages) }
	}
	if s.ro.Rollout != nil {
		s.ro.Rollout.OnSave = func() { s.Changed(state.ChangedReleases) }
	}
	if s.usage != nil {
		told := func() { s.Changed(state.ChangedUsage) }
		s.usage.store.OnSave(told)
		if s.usage.limits != nil {
			s.usage.limits.OnSave(told) // the Usage screen's Plan limits card
		}
	}
	if s.summaries != nil {
		s.summaries.store.onSave = func() { s.Changed(state.ChangedSummaries) } // only the kind: the app reads them from GET /api/summaries
	}
	job := func(id string) { s.Changed(state.ChangedJobPrefix + id) }
	if s.ph.Pjobs != nil {
		s.ph.Pjobs.OnSave = job
	}
	if s.ph.Hjobs != nil {
		s.ph.Hjobs.OnSave = job
	}
	if s.ph.Phosts != nil {
		s.ph.Phosts.OnSave(func() { job(provHostsJobID) }) // the hosts this provisioner built: the Peers screen's Hosts card
	}
	if s.wake != nil {
		s.wake.onSave = func() { job(wakeJobID) } // the host starts the app follows
	}
	if s.signin != nil {
		s.signin.SetOnChange(job)
	}
	if s.fleet != nil {
		s.fleet.OnPeerChanged(s.peerChanged)
	}
}

// wakeJobID is the job id of the hub's book of host starts: one kind for
// every start the book follows (GET /api/provision/wake reads them all).
const wakeJobID = "wake"

// provHostsJobID is the job id of a provisioner's book of the hosts it built:
// its write (a destroy that ended, a host the cloud reports stopped) tells
// the Peers screen's Hosts card, through the hub, which drops its cached copy.
const provHostsJobID = "provision-hosts"

// wirePark connects the park store's write hook (parkStore opens it late).
func (s *Server) wirePark() {
	if s.parks != nil {
		s.parks.OnSave(func() { s.Changed(state.ChangedParked) })
	}
}

// peerChanged maps a kind a peer relayed onto the hub's own copies: a
// provisioner's job is the hub job that follows it. The hub reads the job
// from the provisioner at once (not when the app next asks), then tells the
// app.
func (s *Server) peerChanged(host, kind string) {
	pid, ok := strings.CutPrefix(kind, state.ChangedJobPrefix)
	if !ok {
		return
	}
	if pid == provHostsJobID && s.ph.Prov != nil {
		s.ph.Prov.Mu.Lock()
		if c := s.ph.Prov.Hosts[host]; c != nil {
			c.At, c.Forced = time.Time{}, time.Time{} // the next read asks the provisioner
		}
		s.ph.Prov.Mu.Unlock()
		return
	}
	if s.ph.Hjobs == nil {
		return
	}
	var ids []string
	s.ph.Hjobs.Mu.Lock()
	for _, j := range s.ph.Hjobs.Jobs {
		if j.Via == host && j.PeerID == pid {
			ids = append(ids, j.ID)
		}
	}
	s.ph.Hjobs.Mu.Unlock()
	for _, id := range ids {
		s.refreshFromPeer(id)
	}
}

// refreshFromPeer reads a hub job from its provisioner now, once more if
// the provisioner said it changed again meanwhile, so the last change of a
// burst is never lost to the read gap.
func (s *Server) refreshFromPeer(id string) {
	h := s.ph.Hjobs
	h.Mu.Lock()
	if h.Refreshing == nil {
		h.Refreshing = map[string]bool{}
	}
	if busy, ok := h.Refreshing[id]; ok {
		if !busy {
			h.Refreshing[id] = true // read again when the one in flight ends
		}
		h.Mu.Unlock()
		return
	}
	h.Refreshing[id] = false
	h.Mu.Unlock()
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		for {
			h.Mu.Lock()
			j := h.Jobs[id]
			if j != nil {
				j.Polled = time.Time{} // past the read gap
			}
			h.Mu.Unlock()
			if j != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				s.ph.RefreshJob(ctx, j)
				cancel()
				s.Changed(state.ChangedJobPrefix + id) // also when only "not answering" changed, which is not written
			}
			h.Mu.Lock()
			again := h.Refreshing[id]
			if !again || j == nil {
				delete(h.Refreshing, id)
				h.Mu.Unlock()
				return
			}
			h.Refreshing[id] = false
			h.Mu.Unlock()
		}
	}()
}

// releaseItemsSig is what the release items look like, to tell a write that
// changed one from the rest.
func releaseItemsSig(items []todo.Todo) string {
	var rel []todo.Todo
	for _, it := range items {
		if it.Release != nil {
			rel = append(rel, it)
		}
	}
	if len(rel) == 0 {
		return ""
	}
	b, _ := json.Marshal(rel)
	return string(b)
}

// sameChecks reports whether two worktree checks would show the same.
func sameChecks(a, b worktreeChecks) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
