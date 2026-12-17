package provhub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/provision"
)

// Adding a host, slice 3: the hosts a provisioner built, what they have cost
// and removing one.
//
// On the provisioner (a peer), for its hub only:
//
//	GET  /api/provisioner/hosts?refresh=1        its hosts with spend so far, caps and state
//	POST /api/provisioner/host/destroy           {name, delete_data_disk, lose_sessions}
//
// On the hub, for the user alone (the CSRF token on the POST):
//
//	GET  /api/provision/hosts?refresh=1
//	POST /api/provision/hosts/{name}/destroy     {via?, confirm, delete_data_disk, lose_sessions}
//
// Spend is the provisioner's estimate (the cloud's launch and stop times times
// the price recorded at launch, plus the disks), never the cloud's bill. The
// hub keeps the last answer from each node and shows it with its age, so a
// provisioner that is asleep leaves the figures on screen, marked old.

const (
	provHostsTTL   = 5 * time.Minute
	provHostsBusy  = 4 * time.Second // while a destroy runs
	provObserveGap = 5 * time.Minute // the provisioner looks at the cloud this often
)

// ---- the provisioner's side ----

// ObserveHosts folds the cloud's view of the hosts into the book, one worker
// config at a time. A config whose cloud cannot be asked (the login expired)
// leaves its own hosts as they were and says why, for that config only; the
// others are read all the same. It returns the configs that were read.
func (s *Service) ObserveHosts(ctx context.Context) map[string]bool {
	if s.Phosts == nil {
		return nil
	}
	tools := s.cfg().Provision.Tools()
	ok := map[string]bool{}
	var wg sync.WaitGroup
	var mu sync.Mutex
	for i, t := range tools {
		wg.Add(1)
		go func(i int, t *provision.Tool) {
			defer wg.Done()
			if s.observeTool(ctx, t, i == 0) {
				mu.Lock()
				ok[t.Name] = true
				mu.Unlock()
			}
		}(i, t)
	}
	wg.Wait()
	return ok
}

// observeTool reads one config's cloud into the book.
func (s *Service) observeTool(ctx context.Context, t *provision.Tool, first bool) bool {
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ws, err := t.Status(cctx)
	s.phostMu.Lock()
	defer s.phostMu.Unlock()
	if s.phostErrs == nil {
		s.phostErrs = map[string]string{}
	}
	if err != nil {
		msg := oneLine(provision.Text(err.Error(), 160), 160)
		if s.phostErrs[t.Name] != msg { // said once per distinct failure, not every look
			log.Printf("provision: the worker config %q could not be read: %s", t.Label(), msg)
		}
		s.phostErrs[t.Name] = msg
		return false
	}
	s.Phosts.ObserveFor(t.Name, first, ws)
	delete(s.phostErrs, t.Name)
	s.phostAt = s.Phosts.Now()
	return true
}

// phostStale is the per-config failures as one line. With one config it is the
// bare reason (as it always was); with several each is named by its config.
// The caller holds phostMu.
func (s *Service) phostStale() string {
	tools := s.cfg().Provision.Tools()
	var parts []string
	for _, t := range tools {
		if e := s.phostErrs[t.Name]; e != "" {
			if len(tools) > 1 {
				e = t.Name + ": " + e
			}
			parts = append(parts, e)
		}
	}
	return strings.Join(parts, "; ")
}

type PeerHostsAnswer struct {
	provision.HostsView
	ObservedAt string `json:"observed_at,omitempty"`
	Stale      string `json:"stale,omitempty"`
}

// HandlePeerHosts: GET /api/provisioner/hosts.
func (s *Service) HandlePeerHosts(w http.ResponseWriter, r *http.Request) {
	if !s.PeerProvGuard(w, r) {
		return
	}
	s.phostMu.Lock()
	never := s.phostAt.IsZero() && len(s.phostErrs) == 0
	s.phostMu.Unlock()
	if r.URL.Query().Get("refresh") == "1" || never { // never looked yet: adopt what the tool reports now, not in five minutes
		s.ObserveHosts(r.Context())
	}
	views, total := s.Phosts.Views()
	s.phostMu.Lock()
	a := PeerHostsAnswer{HostsView: provision.HostsView{V: 1, Hosts: views, Total: total}, Stale: s.phostStale()}
	if !s.phostAt.IsZero() {
		a.ObservedAt = s.phostAt.UTC().Format(time.RFC3339)
	}
	s.phostMu.Unlock()
	writeJSON(w, a)
}

// ToolOfHost is the worker config that owns a host: the one that made it or
// reported it. os.ErrNotExist when the book does not know the host; a host
// whose config is no longer set here is an error too, never another config.
func (s *Service) ToolOfHost(name string) (*provision.Tool, error) {
	h, ok := s.Phosts.Get(name)
	if !ok {
		return nil, os.ErrNotExist
	}
	if t := s.cfg().Provision.toolNamed(h.Owner); t != nil {
		return t, nil
	}
	return nil, provision.ErrNoTool
}

type peerDestroyReq struct {
	Name           string `json:"name"`
	DeleteDataDisk bool   `json:"delete_data_disk"`
	LoseSessions   bool   `json:"lose_sessions"`
}

// HandlePeerHostDestroy: POST /api/provisioner/host/destroy.
func (s *Service) HandlePeerHostDestroy(w http.ResponseWriter, r *http.Request) {
	if !s.PeerProvGuard(w, r) {
		return
	}
	var q peerDestroyReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil || !provision.ValidName(q.Name) {
		relErr(w, http.StatusBadRequest, "bad_request", "give the host's name")
		return
	}
	tool, terr := s.ToolOfHost(q.Name)
	if terr != nil {
		relErr(w, http.StatusNotFound, "no_host", "this provisioner did not build "+q.Name+", so it will not destroy it")
		return
	}
	j, err := s.Pjobs.Destroy(tool, q.Name, DestroyReq{DeleteDataDisk: q.DeleteDataDisk, LoseSessions: q.LoseSessions})
	switch {
	case errors.Is(err, os.ErrNotExist):
		relErr(w, http.StatusNotFound, "no_host", "this provisioner did not build "+q.Name+", so it will not destroy it")
		return
	case errors.Is(err, errBusy):
		relErr(w, http.StatusConflict, "busy", "this provisioner is busy with another job: wait for it to finish")
		return
	case err != nil:
		relErr(w, http.StatusConflict, "bad_state", oneLine(err.Error(), 200))
		return
	}
	s.audit(r, ledger.AuditEvent{Action: "provision.destroy", OK: true, Host: q.Name, Detail: "job " + j.ID + dataWord(q.DeleteDataDisk) + sessionsWord(q.LoseSessions)})
	v, _ := s.Pjobs.view(j.ID, 0)
	writeJSONStatus(w, http.StatusAccepted, v)
}

type peerHoldReq struct {
	Name  string `json:"name"`
	Why   string `json:"why"`
	Hours int    `json:"hours"`
}

// HandlePeerHostHold: POST /api/provisioner/host/hold. The hub holds a host's
// destroy-after-stopped timer back (archive.go): an archived worktree there has
// commits on no remote. Hours 0 lifts the hold.
func (s *Service) HandlePeerHostHold(w http.ResponseWriter, r *http.Request) {
	if !s.PeerProvGuard(w, r) {
		return
	}
	var q peerHoldReq
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&q); err != nil || !provision.ValidName(q.Name) || q.Hours < 0 {
		relErr(w, http.StatusBadRequest, "bad_request", "give the host's name and the hours to hold")
		return
	}
	if s.Phosts == nil || !s.Phosts.Hold(q.Name, q.Why, time.Duration(q.Hours)*time.Hour) {
		relErr(w, http.StatusNotFound, "no_host", "this provisioner did not build "+q.Name)
		return
	}
	h, _ := s.Phosts.Get(q.Name)
	writeJSON(w, map[string]any{"name": q.Name, "hold_until": h.HoldUntil, "why": h.HoldWhy})
}

func dataWord(del bool) string {
	if del {
		return " (data disk deleted)"
	}
	return " (data disk kept)"
}

func sessionsWord(lose bool) string {
	if lose {
		return " (sessions not saved)"
	}
	return ""
}

// RunProvision is the clock of both roles. On a provisioner, every few minutes
// it asks the cloud how its hosts are doing (so the ledger of what they cost
// keeps up) and does what the safety timers say is due. On a hub it reads what
// the provisioners recorded and raises to-dos (provwatch.go).
func (s *Service) RunProvision(ctx context.Context) {
	gap := s.provObserveGap
	if gap <= 0 {
		gap = provObserveGap
	}
	t := time.NewTicker(gap)
	defer t.Stop()
	s.hub.WakeResume() // a hub restarted mid-wake follows its start job again
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if s.Phosts != nil { // a provisioner: look at the cloud, then do what is due
				s.WatchHosts(ctx, s.ObserveHosts(ctx))
			}
			s.hubProvisionStep(ctx) // a hub: raise the to-dos
		}
	}
}

// ---- the hub's side ----

type ProvHostsCache struct {
	At     time.Time
	View   *provision.HostsView
	Stale  string
	Err    string
	Forced time.Time
}

// hostsNodes are the nodes the hub asks about hosts: the default provisioner,
// and every node that has been asked to build one.
// provisionerPeers lists the reachable peers that are provisioners. Each is
// probed at most once per provTTL (a peer that is not one is remembered too),
// and a peer that is down is not probed at all.
func (s *Service) provisionerPeers() []string {
	if s.fleet() == nil {
		return nil
	}
	var up []string
	for _, h := range s.fleet().Hosts() {
		if !h.Local && h.Status == fleet.StatusOK && fleet.ValidName(h.Name) {
			up = append(up, h.Name)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	roles := make([]bool, len(up))
	var wg sync.WaitGroup
	for i, n := range up {
		wg.Add(1)
		go func(i int, n string) {
			defer wg.Done()
			roles[i] = s.ProbeNode(ctx, n, false).Role
		}(i, n)
	}
	wg.Wait()
	var out []string
	for i, n := range up {
		if roles[i] {
			out = append(out, n)
		}
	}
	return out
}

func (s *Service) HostsNodes() []string {
	set := map[string]bool{}
	if d := s.cfg().Provision.Host; d != "" {
		set[d] = true
	}
	s.Hjobs.Mu.Lock()
	for _, j := range s.Hjobs.Jobs {
		set[j.Via] = true
	}
	s.Hjobs.Mu.Unlock()
	s.Prov.Mu.Lock()
	for n, c := range s.Prov.Hosts {
		if c.View != nil {
			set[n] = true
		}
	}
	s.Prov.Mu.Unlock()
	// Every peer that answers as a provisioner is asked for its hosts too, not
	// only the default or one that ran a job: with no default (or lab as the
	// default and off), an in-cluster provisioner's stopped worker must still
	// be found, so that the Peers page can offer its Start.
	for _, n := range s.provisionerPeers() {
		set[n] = true
	}
	var out []string
	for n := range set {
		if fleet.ValidName(n) && s.fleet().HasPeer(n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// AskHosts refreshes one node's hosts if its copy is old (or force).
func (s *Service) AskHosts(ctx context.Context, node string, force bool) {
	now := s.Prov.Now()
	s.Prov.Mu.Lock()
	c := s.Prov.Hosts[node]
	if c == nil {
		c = &ProvHostsCache{}
		if len(s.Prov.Hosts) > provMaxEntries {
			s.Prov.Hosts = map[string]*ProvHostsCache{}
		}
		s.Prov.Hosts[node] = c
	}
	ttl := provHostsTTL
	if c.View != nil {
		for _, h := range c.View.Hosts {
			if h.State == "destroying" {
				ttl = provHostsBusy
			}
		}
	}
	fresh := c.View != nil && now.Sub(c.At) < ttl
	if fresh && !force || force && !c.Forced.IsZero() && now.Sub(c.Forced) < s.Prov.hostsGap {
		s.Prov.Mu.Unlock()
		return
	}
	if force {
		c.Forced = now
	}
	s.Prov.Mu.Unlock()
	q := url.Values{}
	if force {
		q.Set("refresh", "1")
	}
	code, body, err := s.fleet().CallHost(ctx, node, "provision-hosts", q, nil)
	s.Prov.Mu.Lock()
	defer s.Prov.Mu.Unlock()
	switch {
	case err != nil:
		c.Err = oneLine(provision.Text(node+" did not answer: "+err.Error(), 200), 200)
	case code == http.StatusNotFound:
		c.Err = node + " is not a provisioner"
		c.View = nil
	case code != http.StatusOK:
		c.Err = PeerMessage(body, code)
	default:
		v, perr := provision.ParseHosts(body)
		if perr != nil {
			c.Err = oneLine(provision.Text(perr.Error(), 200), 200)
			return
		}
		var extra struct {
			Stale      string `json:"stale"`
			ObservedAt string `json:"observed_at"`
		}
		_ = json.Unmarshal(body, &extra)
		c.View, c.At, c.Err, c.Stale = v, now, "", provision.Text(extra.Stale, 160)
	}
}

type hubHostView struct {
	provision.HostView
	Via  string `json:"via"`
	AgeS int    `json:"age_s"`
}

type HostsNodeView struct {
	Name  string `json:"name"`
	AgeS  int    `json:"age_s"`
	Error string `json:"error,omitempty"`
	Stale string `json:"stale,omitempty"`
}

// hostsAnswer is what the app reads: every node's hosts, newest first, and the
// totals across them.
func (s *Service) hostsAnswer(r *http.Request) map[string]any {
	now := s.Prov.Now()
	var hosts []hubHostView
	var nodes []HostsNodeView
	var tot provision.Total
	s.Prov.Mu.Lock()
	names := make([]string, 0, len(s.Prov.Hosts))
	for n := range s.Prov.Hosts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		c := s.Prov.Hosts[n]
		nv := HostsNodeView{Name: n, Error: c.Err, Stale: c.Stale}
		if c.View != nil {
			nv.AgeS = int(now.Sub(c.At).Seconds())
			for _, h := range c.View.Hosts {
				hosts = append(hosts, hubHostView{HostView: h, Via: n, AgeS: nv.AgeS})
			}
			tot.USD += c.View.Total.USD
			tot.USDHour += c.View.Total.USDHour
			tot.Live += c.View.Total.Live
		}
		nodes = append(nodes, nv)
	}
	s.Prov.Mu.Unlock()
	sort.SliceStable(hosts, func(i, j int) bool { return hosts[i].Created > hosts[j].Created })
	if hosts == nil {
		hosts = []hubHostView{}
	}
	return map[string]any{"hosts": hosts, "nodes": nodes, "total": tot, "wakes": s.hub.WakeViews(), "csrf": s.hub.CSRFToken(r)}
}

// HandleProvisionHosts: GET /api/provision/hosts.
func (s *Service) HandleProvisionHosts(w http.ResponseWriter, r *http.Request) {
	if !s.hub.Guard(w, r, false) {
		return
	}
	force := r.URL.Query().Get("refresh") == "1"
	var wg sync.WaitGroup
	for _, n := range s.HostsNodes() {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			s.AskHosts(r.Context(), n, force)
		}(n)
	}
	wg.Wait()
	writeJSON(w, s.hostsAnswer(r))
}

type destroyBody struct {
	Via            string `json:"via"`
	Confirm        string `json:"confirm"`
	DeleteDataDisk bool   `json:"delete_data_disk"`
	LoseSessions   bool   `json:"lose_sessions"`
}

// HandleProvisionHostDestroy: POST /api/provision/hosts/{name}/destroy. The
// name typed in the confirm box must be the host's name; the node that built
// the host does the work, saves the worker's sessions first and refuses if it
// cannot (unless the user chose to lose them).
func (s *Service) HandleProvisionHostDestroy(w http.ResponseWriter, r *http.Request) {
	if !s.hub.Guard(w, r, true) {
		return
	}
	name := r.PathValue("name")
	var b destroyBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		relErr(w, http.StatusBadRequest, "bad_request", "invalid body")
		return
	}
	if !provision.ValidName(name) {
		relErr(w, http.StatusNotFound, "no_host", "no such host")
		return
	}
	if b.Confirm != name {
		relErr(w, http.StatusUnprocessableEntity, "confirm_mismatch", "type the host's name to confirm: nothing was changed")
		return
	}
	// The owner is the node that reports the host, found with a fresh look.
	for _, n := range s.HostsNodes() {
		if b.Via == "" || b.Via == n {
			s.AskHosts(r.Context(), n, true)
		}
	}
	var owner string
	var hv *provision.HostView
	s.Prov.Mu.Lock()
	for n, c := range s.Prov.Hosts {
		if c.View == nil || (b.Via != "" && b.Via != n) {
			continue
		}
		for i := range c.View.Hosts {
			if c.View.Hosts[i].Name == name && c.View.Hosts[i].State != "destroyed" {
				if owner != "" {
					s.Prov.Mu.Unlock()
					relErr(w, http.StatusConflict, "ambiguous", "more than one node reports a host with this name: say which")
					return
				}
				owner, hv = n, &c.View.Hosts[i]
			}
		}
	}
	var state string
	if hv != nil {
		state = hv.State
	}
	s.Prov.Mu.Unlock()
	switch {
	case owner == "":
		relErr(w, http.StatusNotFound, "no_host", "no provisioner reports a host called "+name)
		return
	case state == "destroying":
		relErr(w, http.StatusConflict, "bad_state", name+" is already being destroyed")
		return
	}
	code, body, err := s.CallBody(r.Context(), owner, "provision-host-destroy", map[string]any{"name": name, "delete_data_disk": b.DeleteDataDisk, "lose_sessions": b.LoseSessions})
	if err != nil {
		relErr(w, http.StatusBadGateway, "node_unreachable", oneLine(provision.Text(owner+" did not answer: "+err.Error(), 200), 200))
		return
	}
	if code != http.StatusAccepted && code != http.StatusOK {
		RelayPeerError(w, code, body)
		return
	}
	pv, ok := ParsePeerJob(body)
	if !ok {
		relErr(w, http.StatusBadGateway, "bad_answer", "the node's job was not understood")
		return
	}
	var idb [8]byte
	rand.Read(idb[:])
	j := &HubJob{ID: "hj_" + hex.EncodeToString(idb[:]), Key: "d" + hex.EncodeToString(idb[:]), Via: owner, PeerID: pv.ID, Spec: pv.Spec, Region: pv.Spec.Zone, Op: opDestroy,
		Created: s.Hjobs.Now(), By: s.hub.By(r, "")}
	ApplyPeerJob(j, pv)
	s.Hjobs.Mu.Lock()
	s.Hjobs.Jobs[j.ID] = j
	s.Hjobs.SaveLocked()
	s.Hjobs.Mu.Unlock()
	s.Prov.Mu.Lock()
	if c := s.Prov.Hosts[owner]; c != nil {
		c.At = time.Time{} // look again at once: it is "destroying" now
	}
	s.Prov.Mu.Unlock()
	s.audit(r, ledger.AuditEvent{Action: "provision.destroy", OK: true, Host: owner, Detail: name + " " + j.ID + dataWord(b.DeleteDataDisk) + sessionsWord(b.LoseSessions)})
	s.Hjobs.Mu.Lock()
	v := s.HubView(j, 0, r)
	s.Hjobs.Mu.Unlock()
	writeJSONStatus(w, http.StatusAccepted, v)
}
