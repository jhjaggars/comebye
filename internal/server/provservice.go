package server

import (
	"net/http"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/provision"
)

// provService is the provisioning side of a server: on a provisioner the jobs
// it runs and the hosts it built; on a hub the nodes, price lists, host lists
// and jobs it asks them for, and the to-dos it raises. It talks to the rest of
// the server only through hub.
type provService struct {
	hub provServer

	prov           *provState
	pjobs          *provJobs           // on a provisioner: the jobs it runs
	phosts         *provision.HostBook // on a provisioner: the hosts it built and what they cost
	phostMu        sync.Mutex          // guards phostErr, phostAt
	phostErrs      map[string]string   // per worker config: why the cloud could not be asked last time
	phostAt        time.Time           // when any config's cloud last was
	pseen          *provSeen
	provObserveGap time.Duration // how often the provisioner asks (tests shorten it)
	hjobs          *hubJobs      // on a hub: the jobs it has asked provisioners to run
}

// provConfig is the part of the server's configuration the provisioning side
// reads.
type provConfig struct {
	Provision ProvisionConfig
	HubOnly   bool
}

// provServer is what the provisioning side asks of the server.
type provServer interface {
	// Config is the server's configuration, as it is now.
	Config() provConfig
	Fleet() *fleet.Fleet
	// Ledger is nil on a host that keeps none.
	Ledger() *ledger.Store
	// Audit records an action in the ledger and the journal; By names the
	// caller of r (given, if it is set and allowed).
	Audit(e ledger.AuditEvent)
	By(r *http.Request, given string) string
	// Guard is the common start of the routes that act (user role, the CSRF
	// header); CSRFToken is the page's token for r.
	Guard(w http.ResponseWriter, r *http.Request, needCSRF bool) bool
	CSRFToken(r *http.Request) string
	// WakeViews is the wake book, as the hosts' answer shows it; WakeResume
	// follows the wakes a restart interrupted.
	WakeViews() any
	WakeResume()
	// HasTodos says the server keeps a to-do list; AddAutoTodo files the
	// hub's own item on it.
	HasTodos() bool
	AddAutoTodo(question, context, kind, source string) error
}

// newProvService opens the provisioning side's state under stateDir:
// a provisioner's jobs and host book only when it has a tool.
func newProvService(hub provServer, stateDir string, tool, testMode bool) *provService {
	p := &provService{hub: hub, prov: newProvState()}
	if testMode { // browser tests: a forced refresh may repeat after a moment, not after 20 s
		p.prov.catGap, p.prov.hostsGap = time.Second, 300*time.Millisecond
	}
	if tool {
		p.pjobs = openProvJobs(stateDir)
		p.phosts = provision.OpenHostBook(stateDir)
		p.pjobs.book = p.phosts
		for _, name := range p.pjobs.interruptedDestroy {
			p.phosts.EndDestroy(name, false, false, "the provisioner restarted while this was being destroyed: destroy it again")
		}
	}
	p.hjobs = openHubJobs(stateDir)
	p.pseen = openProvSeen(stateDir)
	return p
}

func (s *provService) cfg() provConfig      { return s.hub.Config() }
func (s *provService) fleet() *fleet.Fleet   { return s.hub.Fleet() }
func (s *provService) ledger() *ledger.Store { return s.hub.Ledger() }

// audit records an action of r's caller.
func (s *provService) audit(r *http.Request, e ledger.AuditEvent) {
	e.By = s.hub.By(r, "")
	s.hub.Audit(e)
}
