package provhub

import (
	"net/http"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/provision"
)

// Service is the provisioning side of a server: on a provisioner the jobs
// it runs and the hosts it built; on a hub the nodes, price lists, host lists
// and jobs it asks them for, and the to-dos it raises. It talks to the rest of
// the server only through hub.
type Service struct {
	hub Hub

	Prov           *provState
	Pjobs          *provJobs           // on a provisioner: the jobs it runs
	Phosts         *provision.HostBook // on a provisioner: the hosts it built and what they cost
	phostMu        sync.Mutex          // guards phostErr, phostAt
	phostErrs      map[string]string   // per worker config: why the cloud could not be asked last time
	phostAt        time.Time           // when any config's cloud last was
	pseen          *provSeen
	provObserveGap time.Duration // how often the provisioner asks (tests shorten it)
	Hjobs          *hubJobs      // on a hub: the jobs it has asked provisioners to run
}

// ServiceConfig is the part of the server's configuration the provisioning side
// reads.
type ServiceConfig struct {
	Provision ProvisionConfig
	HubOnly   bool
}

// Hub is what the provisioning side asks of the server.
type Hub interface {
	// Config is the server's configuration, as it is now.
	Config() ServiceConfig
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

// NewService opens the provisioning side's state under stateDir:
// a provisioner's jobs and host book only when it has a tool.
func NewService(hub Hub, stateDir string, tool, testMode bool) *Service {
	p := &Service{hub: hub, Prov: newProvState()}
	if testMode { // browser tests: a forced refresh may repeat after a moment, not after 20 s
		p.Prov.catGap, p.Prov.hostsGap = time.Second, 300*time.Millisecond
	}
	if tool {
		p.Pjobs = OpenProvJobs(stateDir)
		p.Phosts = provision.OpenHostBook(stateDir)
		p.Pjobs.book = p.Phosts
		for _, name := range p.Pjobs.interruptedDestroy {
			p.Phosts.EndDestroy(name, false, false, "the provisioner restarted while this was being destroyed: destroy it again")
		}
	}
	p.Hjobs = OpenHubJobs(stateDir)
	p.pseen = openProvSeen(stateDir)
	return p
}

func (s *Service) cfg() ServiceConfig    { return s.hub.Config() }
func (s *Service) fleet() *fleet.Fleet   { return s.hub.Fleet() }
func (s *Service) ledger() *ledger.Store { return s.hub.Ledger() }

// audit records an action of r's caller.
func (s *Service) audit(r *http.Request, e ledger.AuditEvent) {
	e.By = s.hub.By(r, "")
	s.hub.Audit(e)
}
