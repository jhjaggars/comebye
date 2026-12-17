package provhub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/provision"
)

// The hub's side of adding a host (slice 2), all for the user alone with the
// CSRF token on every POST:
//
//	POST /api/provision/plan   {via, region, spec}        what a create would do and cost; changes nothing
//	POST /api/provision        {via, region, spec, key}   start a job (the key makes a double click return the same job)
//	GET  /api/provision/jobs/{id}?after=N                 its stages and log after a cursor
//	POST /api/provision/jobs/{id}/retry | /cleanup | /change {zone|type|spot}
//
// The hub validates the spec, re-checks the node's credentials, and forwards
// it to the provisioner, which validates it again, holds it to its own
// ceilings and runs the worker tool. The hub keeps its copy of the journal in
// its state directory and refreshes it from the node while a job is open.

const (
	hjMax      = 50
	hjPollGap  = 700 * time.Millisecond
	hjMaxItems = 900
)

var HubJobIDRe = regexp.MustCompile(`^hj_[0-9a-f]{16}$`)

type HubJob struct {
	ID         string           `json:"id"`
	Key        string           `json:"key"`
	Via        string           `json:"via"`
	PeerID     string           `json:"peer_id"`
	Spec       provision.Spec   `json:"spec"`
	Region     string           `json:"region"`
	Op         string           `json:"op,omitempty"` // create (empty) or destroy
	Dry        bool             `json:"dry_run"`
	State      string           `json:"state"`
	Attempt    int              `json:"attempt"`
	Class      string           `json:"class,omitempty"`
	Zone       string           `json:"zone,omitempty"`
	Msg        string           `json:"msg,omitempty"`
	Items      []provision.Item `json:"items"`
	Next       int              `json:"next"`
	Created    time.Time        `json:"created"`
	By         string           `json:"by"`
	Superseded string           `json:"superseded,omitempty"`

	Polled  time.Time `json:"-"`
	Offline string    `json:"-"`
}

type hubJobs struct {
	Mu   sync.Mutex
	path string
	Jobs map[string]*HubJob
	Now  func() time.Time
	// OnSave is told, by id, of each job a write changed, with the lock
	// held (changed.go); sigs is what each job looked like at the last one.
	OnSave func(id string)
	sigs   map[string]string
	// Refreshing holds the jobs being read from their provisioner because
	// it said they changed; true when it said so again meanwhile.
	Refreshing map[string]bool
}

func OpenHubJobs(stateDir string) *hubJobs {
	h := &hubJobs{Jobs: map[string]*HubJob{}, Now: time.Now}
	if stateDir == "" {
		return h
	}
	h.path = filepath.Join(stateDir, "provision-jobs.json")
	b, err := os.ReadFile(h.path)
	if err != nil {
		return h
	}
	var list []*HubJob
	if json.Unmarshal(b, &list) != nil {
		return h
	}
	for _, j := range list {
		if HubJobIDRe.MatchString(j.ID) && JobIDRe.MatchString(j.PeerID) && j.Spec.Validate() == nil && fleet.ValidName(j.Via) {
			h.Jobs[j.ID] = j
		}
	}
	return h
}

func (h *hubJobs) SaveLocked() {
	h.notifyLocked()
	if h.path == "" {
		return
	}
	list := make([]*HubJob, 0, len(h.Jobs))
	for _, j := range h.Jobs {
		list = append(list, j)
	}
	sort.Slice(list, func(a, b int) bool { return list[a].Created.Before(list[b].Created) })
	if len(list) > hjMax {
		for _, j := range list[:len(list)-hjMax] {
			delete(h.Jobs, j.ID)
		}
		list = list[len(list)-hjMax:]
	}
	b, err := json.Marshal(list)
	if err != nil {
		return
	}
	tmp := h.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		os.Rename(tmp, h.path)
	}
}

// notifyLocked tells onSave of each job that changed since the last write.
func (h *hubJobs) notifyLocked() {
	if h.OnSave == nil {
		return
	}
	if h.sigs == nil {
		h.sigs = map[string]string{}
	}
	for id, j := range h.Jobs {
		sig := fmt.Sprintf("%s|%d|%d|%s|%s|%s", j.State, j.Next, j.Attempt, j.Msg, j.Class, j.Superseded)
		if h.sigs[id] != sig {
			h.sigs[id] = sig
			h.OnSave(id)
		}
	}
	for id := range h.sigs {
		if _, ok := h.Jobs[id]; !ok {
			delete(h.sigs, id)
		}
	}
}

func (h *hubJobs) byKey(key string) *HubJob {
	for _, j := range h.Jobs {
		if j.Key == key {
			return j
		}
	}
	return nil
}

func Open(state string) bool { return state == JobRunning || state == jobCleaning }

// ---- the request bodies ----

type provPlanBody struct {
	Via    string          `json:"via"`
	Region string          `json:"region"`
	Spec   json.RawMessage `json:"spec"`
	Key    string          `json:"key"`
	Ack    bool            `json:"ack"`
}

func (s *Service) decodeProvBody(w http.ResponseWriter, r *http.Request, needKey bool) (provPlanBody, provision.Spec, bool) {
	var b provPlanBody
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		relErr(w, http.StatusBadRequest, "bad_request", "invalid body")
		return b, provision.Spec{}, false
	}
	if b.Via == "" {
		b.Via = s.cfg().Provision.Host
	}
	switch {
	case b.Via == "" || !fleet.ValidName(b.Via) || !s.fleet().HasPeer(b.Via):
		relErr(w, http.StatusNotFound, "unknown_node", "no such provisioner")
		return b, provision.Spec{}, false
	case b.Region != "" && !provRegionRE.MatchString(b.Region):
		relErr(w, http.StatusBadRequest, "bad_region", "the region is like us-east-1")
		return b, provision.Spec{}, false
	case needKey && !keyRe.MatchString(b.Key):
		relErr(w, http.StatusBadRequest, "bad_key", "the request needs an idempotency key of 8 to 64 letters, digits, - or _")
		return b, provision.Spec{}, false
	}
	spec, err := provision.ParseSpec(b.Spec)
	if err != nil {
		specErr(w, err)
		return b, spec, false
	}
	// A host is built in the node's own region: a request for another is
	// refused rather than priced for one region and built in a different one.
	if n := s.ProbeNode(r.Context(), b.Via, false); !provision.FromNodeConfig(spec.Kind) && n.Role && n.Preflight != nil {
		if own := nodeRegion(n.Preflight, spec.Kind); own != "" {
			if b.Region != "" && b.Region != own {
				relErr(w, http.StatusUnprocessableEntity, "bad_region", b.Via+" builds only in "+own)
				return b, spec, false
			}
			b.Region = own
		}
	}
	return b, spec, true
}

// RelayPeerError turns a peer's refusal into the hub's answer.
func RelayPeerError(w http.ResponseWriter, code int, body []byte) {
	var e struct{ Code, Field, Message string }
	_ = json.Unmarshal(body, &e)
	cls := e.Code
	if !regexp.MustCompile(`^[a-z_]{2,32}$`).MatchString(cls) {
		cls = "peer_error"
	}
	status := code
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	}
	out := map[string]string{"code": cls, "message": PeerMessage(body, code)}
	if f := provision.Text(e.Field, 30); f != "" {
		out["field"] = f
	}
	writeJSONStatus(w, status, out)
}

func (s *Service) CallBody(ctx context.Context, via, op string, v any) (int, []byte, error) {
	b, _ := json.Marshal(v)
	return s.fleet().CallHost(ctx, via, op, nil, b)
}

// credsOK reports whether the node holds what a real create of this kind needs:
// the kind's own cloud login, the tailnet client, and (a VM is reached over ssh)
// an ssh key.
func credsOK(pf *provision.Preflight, kind string) (bool, []string) {
	if pf == nil {
		return false, []string{"no preflight"}
	}
	var miss []string
	need := []struct {
		n string
		c provision.Check
	}{{"aws", pf.AWS}, {"tailnet", pf.Tailnet}, {"ssh", pf.SSH}}
	if kind == provision.KindGCP {
		need[0] = struct {
			n string
			c provision.Check
		}{"gcp", pf.GCP}
	}
	if kind == provision.KindKubeVirt {
		kv := pf.KubeVirt
		if kv == nil {
			return false, []string{"kubevirt not configured"}
		}
		need = []struct {
			n string
			c provision.Check
		}{{"kubevirt", *kv}, {"tailnet", pf.Tailnet}, {"ssh", pf.SSH}}
	}
	if kind == provision.KindOpenShell {
		need = []struct {
			n string
			c provision.Check
		}{{"openshell", pf.OpenShell}, {"tailnet", pf.Tailnet}}
	}
	for _, c := range need {
		if c.c.State != provision.StateOK {
			miss = append(miss, c.n+" "+c.c.State)
		}
	}
	return len(miss) == 0, miss
}

// ---- plan ----

type planAnswer struct {
	OK          bool            `json:"ok"`
	DryRun      bool            `json:"dry_run"`
	Plan        *provision.Plan `json:"plan"`
	Cost        *provision.Cost `json:"cost"`
	Warnings    []string        `json:"warnings"`
	Refused     string          `json:"refused,omitempty"`
	RefusedCode string          `json:"refused_code,omitempty"`
}

// HandleProvisionPlan: POST /api/provision/plan.
func (s *Service) HandleProvisionPlan(w http.ResponseWriter, r *http.Request) {
	if !s.hub.Guard(w, r, true) {
		return
	}
	b, spec, ok := s.decodeProvBody(w, r, false)
	if !ok {
		return
	}
	code, body, err := s.CallBody(r.Context(), b.Via, "provision-plan", map[string]any{"spec": spec, "region": b.Region})
	switch {
	case err != nil:
		relErr(w, http.StatusBadGateway, "node_unreachable", oneLine(provision.Text(b.Via+" did not answer: "+err.Error(), 200), 200))
		return
	case code != http.StatusOK:
		RelayPeerError(w, code, body)
		return
	}
	var a planAnswer
	if json.Unmarshal(body, &a) != nil || a.Plan == nil {
		relErr(w, http.StatusBadGateway, "bad_answer", "the node's plan was not understood")
		return
	}
	a.Plan.Text = provision.MultiLine(a.Plan.Text, 24<<10)
	for i, st := range a.Plan.Stages {
		a.Plan.Stages[i] = provision.Text(st, 20)
	}
	if spotPriced(spec) {
		a.Plan.SpotNow = spotNowOf(a.Plan, spec)
	} else {
		a.Plan.SpotNow = nil
	}
	for i, wn := range a.Warnings {
		a.Warnings[i] = provision.Text(wn, 200)
	}
	if a.Cost != nil {
		a.Cost.Basis, a.Cost.Mode = provision.Text(a.Cost.Basis, 200), provision.Text(a.Cost.Mode, 12)
	}
	a.Refused, a.RefusedCode = provision.Text(a.Refused, 200), provision.Text(a.RefusedCode, 30)
	n := s.ProbeNode(r.Context(), b.Via, false)
	ready, missing := credsOK(n.Preflight, spec.Kind)
	s.audit(r, ledger.AuditEvent{Action: "provision.plan", OK: a.OK, Host: b.Via, Detail: spec.Name + " " + spec.Type})
	writeJSON(w, map[string]any{
		"ok": a.OK, "dry_run": a.DryRun, "via": b.Via, "region": b.Region, "plan": a.Plan, "cost": a.Cost, "spot_now": a.Plan.SpotNow, "warnings": a.Warnings,
		"refused": a.Refused, "refused_code": a.RefusedCode, "spec": spec,
		"ready": ready || a.DryRun, "missing": missing, "csrf": s.hub.CSRFToken(r),
	})
}

// spotPriced: only an AWS spot request is quoted live.
func spotPriced(spec provision.Spec) bool { return spec.Kind == provision.KindAWS && spec.Spot }

// spotNowOf is the node's live spot price in a plan, cleaned again; when the
// node sent none (an older tool, or one that could not run the read), it says
// the price is unavailable rather than nothing.
func spotNowOf(p *provision.Plan, spec provision.Spec) *provision.SpotNow {
	if q := p.SpotNow.Clean(); q != nil {
		return q
	}
	return &provision.SpotNow{Type: spec.Type, Zone: spec.Zone, Unavailable: "the provisioner did not report it"}
}

// ---- create ----

type HubJobView struct {
	ID      string           `json:"id"`
	Via     string           `json:"via"`
	Name    string           `json:"name"`
	Op      string           `json:"op,omitempty"`
	State   string           `json:"state"`
	Dry     bool             `json:"dry_run"`
	Attempt int              `json:"attempt"`
	Class   string           `json:"class,omitempty"`
	Zone    string           `json:"zone,omitempty"`
	Msg     string           `json:"msg,omitempty"`
	Spec    provision.Spec   `json:"spec"`
	Items   []provision.Item `json:"items"`
	Next    int              `json:"next"`
	Stages  []string         `json:"stages"`
	// SpotNow is the spot price the tool read just before this attempt's
	// launch (AWS spot only; absent until it is read).
	SpotNow     *provision.SpotNow `json:"spot_now,omitempty"`
	Alt         *JobAlternatives   `json:"alternatives,omitempty"`
	Offline     string             `json:"offline,omitempty"`
	Created     string             `json:"created"`
	Superseded  string             `json:"superseded,omitempty"`
	CanRetry    bool               `json:"can_retry"`
	CanCleanup  bool               `json:"can_cleanup"`
	CSRFRefresh string             `json:"csrf,omitempty"`
}

type JobAlternatives struct {
	Zones    []string `json:"zones,omitempty"`
	OnDemand bool     `json:"on_demand,omitempty"`
}

func (s *Service) HubView(j *HubJob, after int, r *http.Request) HubJobView {
	v := HubJobView{ID: j.ID, Via: j.Via, Name: j.Spec.Name, Op: j.Op, State: j.State, Dry: j.Dry, Attempt: j.Attempt, Class: j.Class, Zone: j.Zone, Msg: j.Msg,
		Spec: j.Spec, Items: []provision.Item{}, Next: j.Next, Stages: provision.StagesFor(j.Spec.Kind), Offline: j.Offline,
		Created: j.Created.UTC().Format(time.RFC3339), Superseded: j.Superseded, CSRFRefresh: s.hub.CSRFToken(r)}
	for _, it := range j.Items {
		if it.Kind == "price" {
			if it.Attempt == j.Attempt && spotPriced(j.Spec) {
				v.SpotNow = it.Price
			}
			continue // said once, as spot_now, not as a journal line
		}
		if it.Seq > after {
			v.Items = append(v.Items, it)
		}
	}
	failed := j.State == JobFailed || j.State == JobInterrupted
	v.CanRetry = failed && j.Superseded == "" && !hostOp(j.Op)
	v.CanCleanup = failed && j.Superseded == "" && !hostOp(j.Op)
	if failed && j.Class == provision.ClassSpotCapacity {
		alt := &JobAlternatives{OnDemand: j.Spec.Spot}
		s.Prov.Mu.Lock()
		c := s.Prov.cats[catKey(j.Via, j.Spec.Kind, j.Region)]
		s.Prov.Mu.Unlock()
		if c != nil && c.Cat != nil {
			for _, row := range c.Cat.Rows {
				if row.Type != j.Spec.Type {
					continue
				}
				for z := range row.Spot {
					if z != j.Zone && z != j.Spec.Zone {
						alt.Zones = append(alt.Zones, z)
					}
				}
			}
			sort.Strings(alt.Zones)
		}
		v.Alt = alt
	}
	return v
}

// HandleProvisionCreate: POST /api/provision.
func (s *Service) HandleProvisionCreate(w http.ResponseWriter, r *http.Request) {
	if !s.hub.Guard(w, r, true) {
		return
	}
	b, spec, ok := s.decodeProvBody(w, r, true)
	if !ok {
		return
	}
	if n := s.ProbeNode(r.Context(), b.Via, false); n.Preflight != nil && !n.Preflight.DryRun && !b.Ack {
		relErr(w, http.StatusConflict, "ack_required", "a real create needs the review step's acknowledgement of the cost")
		return
	}
	s.Hjobs.Mu.Lock()
	old := s.Hjobs.byKey(b.Key)
	s.Hjobs.Mu.Unlock()
	if old != nil {
		s.RefreshJob(r.Context(), old)
		s.Hjobs.Mu.Lock()
		v := s.HubView(old, 0, r)
		s.Hjobs.Mu.Unlock()
		writeJSON(w, v)
		return
	}
	j, status, ok := s.submitJob(w, r, b.Via, b.Region, b.Key, spec)
	if !ok {
		return
	}
	s.Hjobs.Mu.Lock()
	v := s.HubView(j, 0, r)
	s.Hjobs.Mu.Unlock()
	writeJSONStatus(w, status, v)
}

// submitJob re-checks the node, asks it to start the job and records it. It
// has written the error response when ok is false.
func (s *Service) submitJob(w http.ResponseWriter, r *http.Request, via, region, key string, spec provision.Spec) (*HubJob, int, bool) {
	n := s.ProbeNode(r.Context(), via, true)
	if !n.Role || n.Preflight == nil {
		relErr(w, http.StatusConflict, "node_unavailable", via+" is not answering as a provisioner: "+oneLine(provision.Text(n.Err, 120), 120))
		return nil, 0, false
	}
	if !n.Preflight.DryRun {
		if good, missing := credsOK(n.Preflight, spec.Kind); !good {
			relErr(w, http.StatusConflict, "creds_missing", via+" cannot build now: "+strings.Join(missing, ", "))
			return nil, 0, false
		}
	}
	code, body, err := s.CallBody(r.Context(), via, "provision-job-create", map[string]any{"spec": spec, "region": region, "key": key})
	if err != nil {
		relErr(w, http.StatusBadGateway, "node_unreachable", oneLine(provision.Text(via+" did not answer: "+err.Error(), 200), 200))
		return nil, 0, false
	}
	if code != http.StatusAccepted && code != http.StatusOK {
		RelayPeerError(w, code, body)
		return nil, 0, false
	}
	pv, ok := ParsePeerJob(body)
	if !ok {
		relErr(w, http.StatusBadGateway, "bad_answer", "the node's job was not understood")
		return nil, 0, false
	}
	var idb [8]byte
	rand.Read(idb[:])
	j := &HubJob{ID: "hj_" + hex.EncodeToString(idb[:]), Key: key, Via: via, PeerID: pv.ID, Spec: spec, Region: region, Dry: pv.Dry, Created: s.Hjobs.Now(), By: s.hub.By(r, "")}
	ApplyPeerJob(j, pv)
	s.Hjobs.Mu.Lock()
	s.Hjobs.Jobs[j.ID] = j
	s.Hjobs.SaveLocked()
	s.Hjobs.Mu.Unlock()
	s.audit(r, ledger.AuditEvent{Action: "provision.request", OK: true, Host: via, Detail: spec.Name + " " + spec.Type + " " + j.ID + dryWord(j.Dry)})
	return j, code, true
}

func ParsePeerJob(b []byte) (*PjobView, bool) {
	var v PjobView
	if json.Unmarshal(b, &v) != nil || !JobIDRe.MatchString(v.ID) {
		return nil, false
	}
	switch v.State {
	case JobRunning, JobOK, JobFailed, JobInterrupted, jobCleaning, JobCleaned:
	default:
		return nil, false
	}
	return &v, true
}

// ApplyPeerJob merges the node's view of a job into the hub's copy. The items
// the node sends are decoded into the Item type only and cleaned again.
func ApplyPeerJob(j *HubJob, v *PjobView) {
	j.State, j.Attempt, j.Dry = v.State, v.Attempt, v.Dry
	if hostOp(v.Op) {
		j.Op = v.Op
	}
	j.Class, j.Zone, j.Msg = v.Class, v.Zone, provision.Text(v.Msg, 300)
	switch j.Class {
	case "", provision.ClassSpotCapacity, provision.ClassCredsExpired, provision.ClassQuota, provision.ClassBootstrap, provision.ClassNeedsInput, provision.ClassOther:
	default:
		j.Class = provision.ClassOther
	}
	for _, it := range v.Items {
		if it.Seq <= j.Next {
			continue
		}
		it.Msg, it.Stage, it.Step = provision.Text(it.Msg, 300), provision.Text(it.Stage, 20), provision.Text(it.Step, 8)
		if it.Kind == "price" {
			if it.Price = it.Price.Clean(); it.Price == nil {
				continue
			}
			it.Msg, it.Stage, it.Step, it.State, it.Class, it.Zone = "", "", "", "", "", ""
		} else if it.Kind != "event" && it.Kind != "log" {
			continue
		} else {
			it.Price = nil
		}
		switch it.State {
		case "", "running", "ok", "failed", "planned":
		default:
			continue
		}
		j.Items = append(j.Items, it)
	}
	if v.Next > j.Next {
		j.Next = v.Next
	}
	if len(j.Items) > hjMaxItems {
		j.Items = append([]provision.Item(nil), j.Items[len(j.Items)-hjMaxItems+100:]...)
	}
}

// RefreshJob asks the node for what is new while the job is open.
func (s *Service) RefreshJob(ctx context.Context, j *HubJob) {
	s.Hjobs.Mu.Lock()
	if !Open(j.State) || s.Hjobs.Now().Sub(j.Polled) < hjPollGap {
		s.Hjobs.Mu.Unlock()
		return
	}
	j.Polled = s.Hjobs.Now()
	after, via, pid := j.Next, j.Via, j.PeerID
	s.Hjobs.Mu.Unlock()
	code, body, err := s.fleet().CallHost(ctx, via, "provision-job", map[string][]string{"id": {pid}, "after": {strconv.Itoa(after)}}, nil)
	s.Hjobs.Mu.Lock()
	defer s.Hjobs.Mu.Unlock()
	switch {
	case err != nil:
		j.Offline = via + " is not answering: the job goes on there"
	case code == http.StatusNotFound:
		j.Offline = ""
		j.State, j.Msg = JobInterrupted, via+" no longer has this job"
		s.Hjobs.SaveLocked()
	case code != http.StatusOK:
		j.Offline = oneLine(PeerMessage(body, code), 160)
	default:
		if pv, ok := ParsePeerJob(body); ok {
			j.Offline = ""
			ApplyPeerJob(j, pv)
			s.Hjobs.SaveLocked()
			if hostOp(j.Op) && !Open(j.State) {
				s.Prov.Mu.Lock()
				if c := s.Prov.Hosts[via]; c != nil {
					c.At = time.Time{} // the host is gone (or still here): look again
				}
				s.Prov.Mu.Unlock()
			}
		}
	}
}

func (s *Service) jobFromPath(w http.ResponseWriter, r *http.Request) (*HubJob, bool) {
	id := r.PathValue("id")
	s.Hjobs.Mu.Lock()
	j := s.Hjobs.Jobs[id]
	s.Hjobs.Mu.Unlock()
	if !HubJobIDRe.MatchString(id) || j == nil {
		relErr(w, http.StatusNotFound, "no_job", "no such job")
		return nil, false
	}
	return j, true
}

// HandleProvisionJob: GET /api/provision/jobs/{id}?after=N.
func (s *Service) HandleProvisionJob(w http.ResponseWriter, r *http.Request) {
	if !s.hub.Guard(w, r, false) {
		return
	}
	j, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	s.RefreshJob(r.Context(), j)
	s.Hjobs.Mu.Lock()
	v := s.HubView(j, after, r)
	s.Hjobs.Mu.Unlock()
	writeJSON(w, v)
}

func (s *Service) jobAct(w http.ResponseWriter, r *http.Request, act string) {
	if !s.hub.Guard(w, r, true) {
		return
	}
	j, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	s.Hjobs.Mu.Lock()
	failed := (j.State == JobFailed || j.State == JobInterrupted) && !hostOp(j.Op)
	via, pid := j.Via, j.PeerID
	s.Hjobs.Mu.Unlock()
	if !failed {
		relErr(w, http.StatusConflict, "bad_state", "only a failed or interrupted job can be retried or cleaned up")
		return
	}
	code, body, err := s.CallBody(r.Context(), via, "provision-job-"+act, map[string]string{"id": pid})
	if err != nil {
		relErr(w, http.StatusBadGateway, "node_unreachable", oneLine(provision.Text(via+" did not answer: "+err.Error(), 200), 200))
		return
	}
	if code != http.StatusOK {
		RelayPeerError(w, code, body)
		return
	}
	if pv, ok := ParsePeerJob(body); ok {
		s.Hjobs.Mu.Lock()
		ApplyPeerJob(j, pv)
		j.Offline, j.Polled = "", time.Time{}
		s.Hjobs.SaveLocked()
		s.Hjobs.Mu.Unlock()
	}
	s.audit(r, ledger.AuditEvent{Action: "provision." + act, OK: true, Host: via, Detail: j.ID})
	s.Hjobs.Mu.Lock()
	v := s.HubView(j, 0, r)
	s.Hjobs.Mu.Unlock()
	writeJSON(w, v)
}

func (s *Service) HandleProvisionJobRetry(w http.ResponseWriter, r *http.Request) {
	s.jobAct(w, r, "retry")
}
func (s *Service) HandleProvisionJobCleanup(w http.ResponseWriter, r *http.Request) {
	s.jobAct(w, r, "cleanup")
}

// HandleProvisionJobChange: POST /api/provision/jobs/{id}/change {zone|type|spot}
// starts a new job from a failed one with exactly one of those changed.
func (s *Service) HandleProvisionJobChange(w http.ResponseWriter, r *http.Request) {
	if !s.hub.Guard(w, r, true) {
		return
	}
	j, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	var c struct {
		Zone *string `json:"zone"`
		Type *string `json:"type"`
		Spot *bool   `json:"spot"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		relErr(w, http.StatusBadRequest, "bad_request", "invalid body")
		return
	}
	n := 0
	for _, set := range []bool{c.Zone != nil, c.Type != nil, c.Spot != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		relErr(w, http.StatusBadRequest, "bad_request", "change exactly one of zone, type or spot")
		return
	}
	s.Hjobs.Mu.Lock()
	state, spec, via, region, super := j.State, j.Spec, j.Via, j.Region, j.Superseded
	dry, isDestroy := j.Dry, hostOp(j.Op)
	s.Hjobs.Mu.Unlock()
	if (state != JobFailed && state != JobInterrupted && state != JobCleaned) || super != "" || isDestroy {
		relErr(w, http.StatusConflict, "bad_state", "only a failed job can be changed")
		return
	}
	switch {
	case c.Zone != nil:
		if !dry && state != JobCleaned && spec.Zone != *c.Zone {
			relErr(w, http.StatusConflict, "cleanup_first", "clean up what the failed attempt made before moving to another zone")
			return
		}
		spec.Zone = *c.Zone
	case c.Type != nil:
		spec.Type = *c.Type
	default:
		spec.Spot = *c.Spot
	}
	if err := spec.Validate(); err != nil {
		specErr(w, err)
		return
	}
	var kb [10]byte
	rand.Read(kb[:])
	nj, status, ok := s.submitJob(w, r, via, region, "c"+hex.EncodeToString(kb[:]), spec)
	if !ok {
		return
	}
	s.Hjobs.Mu.Lock()
	j.Superseded = nj.ID
	s.Hjobs.SaveLocked()
	v := s.HubView(nj, 0, r)
	s.Hjobs.Mu.Unlock()
	writeJSONStatus(w, status, v)
}
