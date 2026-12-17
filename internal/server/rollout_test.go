package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/upgrade"
)

// fakeFleet is the engine's world: hosts with versions and upgrade records,
// and a clock the test moves.
type fakeFleet struct {
	mu       sync.Mutex
	now      time.Time
	hosts    map[string]*rollout.RelHost
	order    []string
	starts   []string // hosts asked to start, in order
	startErr map[string]error
	nextID   int
	// the hub wave
	deploy    *rollout.DeployRecord
	deploys   int
	deployErr error
	statusErr error
	// the provisioner: what Wake answers for a host (default none: not a
	// stopped provisioned worker), what WakeStatus answers, and the hosts
	// Wake was asked about
	wakeAs   map[string]rollout.WakeVerdict
	wakeNow  map[string]rollout.WakeVerdict
	wakeAsks []string
}

func (f *fakeFleet) Wake(_ context.Context, _ rollout.Rollout, host string) rollout.WakeVerdict {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.wakeAsks = append(f.wakeAsks, host)
	if v, ok := f.wakeAs[host]; ok {
		return v
	}
	return rollout.WakeVerdict{Kind: rollout.WakeNone}
}

func (f *fakeFleet) WakeStatus(_ context.Context, host string) rollout.WakeVerdict {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.wakeNow[host]; ok {
		return v
	}
	return rollout.WakeVerdict{Kind: rollout.WakeNone}
}

// stopped makes host a stopped provisioned worker: down, and the fake
// provisioner starts it when asked.
func (f *fakeFleet) stopped(host string) {
	f.wakeAs = map[string]rollout.WakeVerdict{host: {Kind: rollout.WakeStarting, Step: "asking prov to start it"}}
	f.wakeNow = map[string]rollout.WakeVerdict{host: {Kind: rollout.WakeStarting, Step: "starting " + host}}
	f.set(host, func(h *rollout.RelHost) { h.Status = "down" })
}

func newFakeFleet(target string, names ...string) *fakeFleet {
	f := &fakeFleet{now: time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC), hosts: map[string]*rollout.RelHost{}, startErr: map[string]error{}}
	for _, n := range names {
		f.hosts[n] = &rollout.RelHost{Name: n, Status: "ok", Version: "v0.6.3", Enabled: true}
		f.order = append(f.order, n)
	}
	return f
}

func (f *fakeFleet) clock() time.Time        { f.mu.Lock(); defer f.mu.Unlock(); return f.now }
func (f *fakeFleet) advance(d time.Duration) { f.mu.Lock(); f.now = f.now.Add(d); f.mu.Unlock() }

func (f *fakeFleet) Hosts(_ context.Context, version string) []rollout.RelHost {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []rollout.RelHost
	for _, n := range f.order {
		h := *f.hosts[n]
		out = append(out, h)
	}
	rollout.MarkRollout(out, version)
	return out
}

func (f *fakeFleet) StartUpgrade(_ context.Context, job rollout.Rollout, host string) (upgrade.Record, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.startErr[host]; err != nil {
		return upgrade.Record{}, err
	}
	f.nextID++
	rec := upgrade.Record{ID: "run" + string(rune('a'+f.nextID)), Version: job.Version, State: upgrade.RecRunning, From: f.hosts[host].Version, Started: f.now}
	f.hosts[host].Record = &rec
	f.starts = append(f.starts, host)
	return rec, nil
}

// finish ends the host's run with a state; ok also moves its version.
func (f *fakeFleet) finish(host, state, version string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h := f.hosts[host]
	r := *h.Record
	r.State, r.Finished = state, f.now
	if state == upgrade.RecFailed || state == upgrade.RecRolledBack {
		r.Error, r.Output = "smoke: journal has errors", "smoke output"
	}
	h.Record = &r
	if version != "" {
		h.Version = version
	}
}

func (f *fakeFleet) StartDeploy(_ context.Context, job rollout.Rollout) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deployErr != nil {
		return "", f.deployErr
	}
	f.deploy = &rollout.DeployRecord{Version: job.Version, State: rollout.DepRunning, Started: f.now.UTC()}
	f.deploys++
	return f.now.UTC().Format(time.RFC3339Nano), nil
}

func (f *fakeFleet) DeployStatus(context.Context) (rollout.DeployStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil {
		return rollout.DeployStatus{}, f.statusErr
	}
	st := rollout.DeployStatus{Enabled: true}
	if f.deploy != nil {
		c := *f.deploy
		st.Record = &c
	}
	return st, nil
}

// endDeploy finishes the deploy; hubVersion moves the hub's version (the new pod is up).
func (f *fakeFleet) endDeploy(state, errText, hubVersion string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := f.now
	f.deploy.State, f.deploy.Finished, f.deploy.Error = state, &t, errText
	if state == rollout.DepFailed {
		f.deploy.Output = "bump: FAILED phase=reconcile"
		f.deploy.Headline = "bump: FAILED phase=reconcile"
	}
	if hubVersion != "" {
		f.hosts["hub"].Version = hubVersion
	}
}

func (f *fakeFleet) set(host string, fn func(h *rollout.RelHost)) {
	f.mu.Lock()
	fn(f.hosts[host])
	f.mu.Unlock()
}

type rolloutRig struct {
	t      *testing.T
	f      *fakeFleet
	e      *rollout.RolloutEngine
	path   string
	audit  []ledger.AuditEvent
	states []rollout.Rollout
	canary string // the -release-canary opt-in; most tests here run the canary + soak path, so it is host a
}

func newRolloutRig(t *testing.T, names ...string) *rolloutRig {
	t.Helper()
	r := &rolloutRig{t: t, f: newFakeFleet("v0.6.4", names...), path: filepath.Join(t.TempDir(), "release", "rollout.json"), canary: "a"}
	r.e = r.engine()
	return r
}

// engine is a fresh engine on the same file: what a restarted hub has.
func (r *rolloutRig) engine() *rollout.RolloutEngine {
	e := rollout.NewRolloutEngine(r.path, r.f, func(ev ledger.AuditEvent) { r.audit = append(r.audit, ev) })
	e.Now = r.f.clock
	e.Soak = 2 * time.Minute // most tests here were written for a 2-minute soak; TestRolloutHappyPath runs the 10-minute default
	e.OnState = func(j rollout.Rollout) { r.states = append(r.states, j) }
	return e
}

func (r *rolloutRig) start(order ...string) rollout.Rollout {
	r.t.Helper()
	plan, err := rollout.PlanRollout(r.f.Hosts(context.Background(), "v0.6.4"), order, r.canary)
	if err != nil {
		r.t.Fatal(err)
	}
	j, err := r.e.Start("t1", "v0.6.4", strings.Repeat("a", 40), "jesse", plan)
	if err != nil {
		r.t.Fatal(err)
	}
	return j
}

func (r *rolloutRig) tick() rollout.Rollout {
	r.e.Tick(context.Background())
	j, _ := r.e.Get()
	return j
}

func (r *rolloutRig) phases() string {
	j, _ := r.e.Get()
	var p []string
	for _, st := range j.Plan {
		p = append(p, st.Host+"="+st.Phase)
	}
	return j.State + " " + strings.Join(p, " ")
}

func (r *rolloutRig) want(s string) {
	r.t.Helper()
	if got := r.phases(); got != s {
		r.t.Fatalf("got  %s\nwant %s", got, s)
	}
}

func (r *rolloutRig) stateSeq() string {
	var a []string
	for _, j := range r.states {
		a = append(a, j.State)
	}
	return strings.Join(a, ",")
}

func (r *rolloutRig) actions() string {
	var a []string
	for _, ev := range r.audit {
		if ev.Host != "" {
			a = append(a, ev.Action+":"+ev.Host)
		} else {
			a = append(a, ev.Action)
		}
	}
	return strings.Join(a, " ")
}

func TestRolloutHappyPath(t *testing.T) {
	r := newRolloutRig(t, "a", "b", "c")
	r.e.Soak = rollout.RolloutSoak
	r.start()
	r.tick()
	r.want("running a=upgrading b=pending c=pending")
	// nothing else is touched while a runs
	r.f.advance(10 * time.Second)
	r.tick()
	if len(r.f.starts) != 1 {
		t.Fatalf("starts = %v", r.f.starts)
	}
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=soaking b=pending c=pending")
	// The soak is 10 minutes by default; nothing else starts meanwhile.
	r.f.advance(9 * time.Minute)
	r.tick()
	r.want("running a=soaking b=pending c=pending")
	if len(r.f.starts) != 1 {
		t.Fatalf("a host started during the soak: %v", r.f.starts)
	}
	r.f.advance(70 * time.Second)
	r.tick()
	r.want("running a=ok b=upgrading c=pending")
	r.f.finish("b", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=ok b=ok c=upgrading")
	r.f.finish("c", upgrade.RecOK, "v0.6.4")
	j := r.tick()
	r.want("done a=ok b=ok c=ok")
	if j.Finished == nil || r.stateSeq() != "running,done" {
		t.Fatalf("finish not reported: %+v %v", j.Finished, r.stateSeq())
	}
	if got, want := strings.Join(r.f.starts, ","), "a,b,c"; got != want {
		t.Fatalf("order %s", got)
	}
	for _, ev := range r.audit {
		if !strings.Contains(ev.Detail, "id="+j.ID) || ev.Todo != "t1" {
			t.Fatalf("audit entry without the rollout id or item: %+v", ev)
		}
	}
	a := r.actions()
	for _, w := range []string{"rollout.start", "rollout.step:a", "rollout.gate:a", "rollout.step:c", "rollout.finish"} {
		if !strings.Contains(a, w) {
			t.Errorf("audit lacks %s: %s", w, a)
		}
	}
	// a finished job is left alone by later ticks
	n := len(r.audit)
	r.tick()
	if len(r.audit) != n {
		t.Fatal("a done rollout wrote more audit")
	}
}

// With no canary to prove the release, any failure stops the rollout (after
// a canary, a peer's failure is skipped: rollout_skipfail_test.go).
func TestRolloutStopsAtFirstFailureAndRetries(t *testing.T) {
	for _, state := range []string{upgrade.RecRolledBack, upgrade.RecFailed} {
		r := newRolloutRig(t, "a", "b", "c")
		r.canary = ""
		r.start()
		r.tick()
		r.f.finish("a", upgrade.RecOK, "v0.6.4")
		r.tick()
		r.f.advance(3 * time.Minute)
		r.tick()
		r.f.finish("b", state, "")
		// b started on this tick; a later tick sees the verdict
		r.tick()
		r.tick()
		r.want("stopped a=ok b=failed c=pending")
		j, _ := r.e.Get()
		if j.Stop == nil || j.Stop.Host != "b" || !strings.Contains(j.Stop.Reason, state) || j.Plan[1].Output != "smoke output" {
			t.Fatalf("stop = %+v, step = %+v", j.Stop, j.Plan[1])
		}
		for i := 0; i < 3; i++ { // stopped is stable: c is never started
			r.f.advance(time.Minute)
			r.tick()
		}
		if len(r.f.starts) != 2 {
			t.Fatalf("a stopped rollout started more: %v", r.f.starts)
		}
		if r.stateSeq() != "running,stopped" {
			t.Fatalf("stop not reported: %s", r.stateSeq())
		}
		// Resume retries b, not a
		if _, err := r.e.Resume("jesse"); err != nil {
			t.Fatal(err)
		}
		r.want("running a=ok b=pending c=pending")
		r.tick()
		r.want("running a=ok b=upgrading c=pending")
		if got := r.f.starts; got[len(got)-1] != "b" || len(got) != 3 {
			t.Fatalf("starts %v", got)
		}
	}
}

func TestRolloutSkipsOfflineHostAndFinishesDoneWithSkip(t *testing.T) {
	r := newRolloutRig(t, "a", "b", "c")
	r.f.set("b", func(h *rollout.RelHost) { h.Status = "down" })
	r.start()
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick() // a: soaking
	r.f.advance(3 * time.Minute)
	r.tick() // a ok; b offline: waits
	r.want("running a=ok b=pending c=pending")
	if len(r.f.starts) != 1 {
		t.Fatal("an offline host was started")
	}
	r.f.advance(90 * time.Second)
	r.tick()
	r.want("running a=ok b=pending c=pending") // still within the grace
	r.f.advance(40 * time.Second)
	r.tick()
	r.want("running a=ok b=skipped c=upgrading")
	r.f.finish("c", upgrade.RecOK, "v0.6.4")
	j := r.tick()
	r.want("done a=ok b=skipped c=ok")
	if !strings.Contains(j.Plan[1].Detail, "offline for") {
		t.Fatalf("detail %q", j.Plan[1].Detail)
	}
	// An offline skip is expected (it is caught up when it is back): the
	// rollout finishes ok, naming it.
	if a, last := r.actions(), r.audit[len(r.audit)-1]; !strings.Contains(a, "rollout.skip:b") || !last.OK || !strings.Contains(last.Detail, "ok: 2 of 3 hosts upgraded, 1 behind until they are back (b)") {
		t.Fatalf("audit %s / %+v", a, r.audit[len(r.audit)-1])
	}
}

func TestRolloutOfflineHostThatComesBackIsUpgraded(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.f.set("a", func(h *rollout.RelHost) { h.Status = "down" })
	r.start()
	r.tick()
	r.f.advance(time.Minute)
	r.tick()
	r.want("running a=pending b=pending")
	r.f.set("a", func(h *rollout.RelHost) { h.Status = "ok" })
	r.tick()
	r.want("running a=upgrading b=pending")
}

func TestRolloutAlreadyCurrentHostIsPassedWithoutSoak(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.f.set("a", func(h *rollout.RelHost) { h.Version = "v0.6.4" })
	r.start("a", "b") // explicit order keeps the current host
	r.tick()
	r.want("running a=ok b=upgrading")
	if len(r.f.starts) != 1 || r.f.starts[0] != "b" {
		t.Fatalf("starts %v", r.f.starts)
	}
}

func TestRolloutAdoptsALiveRunInsteadOfStartingAnother(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.start()
	// The hub died after the peer started its run but before the job was saved.
	rec := upgrade.Record{ID: "orphan", Version: "v0.6.4", State: upgrade.RecRunning, Started: r.f.clock().Add(-20 * time.Second)}
	r.f.set("a", func(h *rollout.RelHost) { h.Record = &rec })
	r.tick()
	r.want("running a=upgrading b=pending")
	j, _ := r.e.Get()
	if j.Plan[0].Run != "orphan" || len(r.f.starts) != 0 {
		t.Fatalf("run %q starts %v", j.Plan[0].Run, r.f.starts)
	}
	// A live record for another version is not adopted: the start is tried (and the host says busy).
	r2 := newRolloutRig(t, "a")
	r2.start()
	other := upgrade.Record{ID: "x", Version: "v0.6.2", State: upgrade.RecRunning, Started: r2.f.clock()}
	r2.f.set("a", func(h *rollout.RelHost) { h.Record = &other })
	r2.f.startErr["a"] = &rollout.PeerFault{Host: "a", Code: "upgrade_running", Msg: "busy"}
	r2.tick()
	r2.want("running a=pending")
	r2.f.advance(6 * time.Minute)
	r2.tick()
	r2.want("stopped a=failed")
}

func TestRolloutResumesAfterARestartInEveryState(t *testing.T) {
	// Each tick is done by a brand-new engine on the same file, and the
	// outcome is the same as with one engine.
	r := newRolloutRig(t, "a", "b")
	r.start()
	step := func() { r.e = r.engine(); r.tick() }
	step()
	r.want("running a=upgrading b=pending")
	r.e = r.engine()
	r.e.ResumeAfterRestart()
	if !strings.Contains(r.actions(), "rollout.resume-after-restart") {
		t.Fatalf("no resume entry: %s", r.actions())
	}
	r.f.finish("a", upgrade.RecOK, "v0.6.3") // restarted, still the old version
	step()
	r.want("running a=verifying b=pending")
	r.f.set("a", func(h *rollout.RelHost) { h.Version = "v0.6.4" })
	step()
	r.want("running a=soaking b=pending")
	r.f.advance(3 * time.Minute)
	step()
	r.want("running a=ok b=upgrading")
	r.f.finish("b", upgrade.RecOK, "v0.6.4")
	step()
	r.want("done a=ok b=ok")
	if len(r.f.starts) != 2 {
		t.Fatalf("starts %v", r.f.starts)
	}
}

func TestRolloutVerifyTimesOutWhenTheVersionNeverShows(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.start()
	r.tick()
	r.f.finish("a", upgrade.RecOK, "") // ok, but the hub still sees the old version
	r.tick()
	r.want("running a=verifying b=pending")
	r.f.advance(4 * time.Minute)
	r.tick()
	r.want("running a=verifying b=pending")
	r.f.advance(70 * time.Second)
	r.tick()
	r.want("stopped a=failed b=pending")
	j, _ := r.e.Get()
	if !strings.Contains(j.Stop.Reason, "not back online on v0.6.4") || !strings.Contains(j.Stop.Reason, "v0.6.3") {
		t.Fatalf("reason %q", j.Stop.Reason)
	}
}

func TestRolloutRunWithNoVerdictStops(t *testing.T) {
	r := newRolloutRig(t, "a")
	r.start()
	r.tick()
	r.f.advance(10 * time.Minute)
	r.tick()
	r.want("running a=upgrading")
	r.f.advance(6 * time.Minute)
	r.tick()
	r.want("stopped a=failed")
}

func TestRolloutSoakWatchesTheCanary(t *testing.T) {
	for name, breakIt := range map[string]func(h *rollout.RelHost){
		"offline": func(h *rollout.RelHost) { h.Status = "down" },
		"version": func(h *rollout.RelHost) { h.Version = "v0.6.3" },
		"new failed run": func(h *rollout.RelHost) {
			h.Record = &upgrade.Record{ID: "zz", State: upgrade.RecFailed, Error: "boom"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRolloutRig(t, "a", "b")
			r.start()
			r.tick()
			r.f.finish("a", upgrade.RecOK, "v0.6.4")
			r.tick()
			r.want("running a=soaking b=pending")
			r.f.set("a", breakIt)
			r.f.advance(30 * time.Second)
			r.tick()
			r.want("stopped a=failed b=pending")
			if len(r.f.starts) != 1 {
				t.Fatalf("starts %v", r.f.starts)
			}
		})
	}
}

func TestRolloutPauseWaitsForTheStepInFlight(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.start()
	r.tick()
	j, err := r.e.Pause("jesse")
	if err != nil || !j.PauseRequested || j.State != rollout.RoRunning || !strings.Contains(j.Note, "pausing after a") {
		t.Fatalf("pause: %+v %v", j, err)
	}
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.f.advance(3 * time.Minute)
	r.tick()
	r.want("paused a=ok b=pending")
	for i := 0; i < 3; i++ {
		r.f.advance(time.Minute)
		r.tick()
	}
	if len(r.f.starts) != 1 {
		t.Fatalf("a paused rollout started %v", r.f.starts)
	}
	if _, err := r.e.Pause("jesse"); err == nil {
		t.Fatal("pausing a paused rollout")
	}
	if _, err := r.e.Resume("jesse"); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.want("running a=ok b=upgrading")
	// no step in flight: pause is immediate
	r2 := newRolloutRig(t, "a")
	r2.start()
	if j, err := r2.e.Pause("jesse"); err != nil || j.State != rollout.RoPaused {
		t.Fatalf("%+v %v", j, err)
	}
}

func TestRolloutCancelLeavesHostsAlone(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.start()
	r.tick()
	j, err := r.e.Cancel("jesse")
	if err != nil || j.State != rollout.RoCancelled || j.Finished == nil {
		t.Fatalf("%+v %v", j, err)
	}
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("cancelled a=upgrading b=pending")
	if _, err := r.e.Cancel("jesse"); err == nil {
		t.Fatal("cancelling twice")
	}
	if r.stateSeq() != "running,cancelled" {
		t.Fatalf("states %s", r.stateSeq())
	}
	// a cancelled rollout is not live: a new one may start
	r.start()
}

func TestRolloutStartRefusedWhileOneIsLive(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.start()
	plan, _ := rollout.PlanRollout(r.f.Hosts(context.Background(), "v0.6.4"), nil, "")
	if _, err := r.e.Start("t1", "v0.6.4", "", "jesse", plan); err != rollout.ErrRolloutActive {
		t.Fatalf("err %v", err)
	}
	if _, err := rollout.NewRolloutEngine("", r.f, nil).Start("t", "v", "", "x", plan); err == nil {
		t.Fatal("no state dir must fail")
	}
}

func TestRolloutTwoTicksAtOnceStartOneUpgrade(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.start()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.e.Tick(context.Background()) }()
	}
	wg.Wait()
	if len(r.f.starts) != 1 {
		t.Fatalf("starts %v", r.f.starts)
	}
	r.want("running a=upgrading b=pending")
}

func TestRolloutStartRefusalStopsButTransientFailureWaits(t *testing.T) {
	r := newRolloutRig(t, "a")
	r.start()
	r.f.startErr["a"] = context.DeadlineExceeded
	r.tick()
	r.want("running a=pending")
	j, _ := r.e.Get()
	if !strings.Contains(j.Plan[0].Detail, "could not start yet") {
		t.Fatalf("detail %q", j.Plan[0].Detail)
	}
	r.f.startErr["a"] = &rollout.PeerFault{Host: "a", Code: "build_not_green", Msg: "the release build is failure"}
	r.tick()
	r.want("stopped a=failed")
}

func TestPlanRollout(t *testing.T) {
	hosts := []rollout.RelHost{
		{Name: "hubhost", Status: "ok", Hub: true, Enabled: true},
		{Name: "a", Status: "ok", Enabled: true},
		{Name: "b", Status: "ok", Enabled: true},
		{Name: "c", Status: "ok", Enabled: true, Current: true},
		{Name: "d", Status: "down"},
	}
	names := func(p []rollout.RolloutStep) string {
		var s []string
		for _, st := range p {
			s = append(s, st.Host+"/"+st.Wave)
		}
		return strings.Join(s, " ")
	}
	p, err := rollout.PlanRollout(hosts, nil, "") // the default: no canary, no soak
	if err != nil || names(p) != "a/peers b/peers d/peers" {
		t.Fatalf("default: %s %v", names(p), err)
	}
	p, _ = rollout.PlanRollout(hosts, nil, "b") // the opt-in
	if names(p) != "b/canary a/peers d/peers" {
		t.Fatalf("canary b: %s", names(p))
	}
	p, _ = rollout.PlanRollout(hosts, nil, "nobody") // an unknown canary is ignored
	if names(p) != "a/peers b/peers d/peers" {
		t.Fatalf("%s", names(p))
	}
	p, err = rollout.PlanRollout(hosts, []string{"b", "a"}, "")
	if err != nil || names(p) != "b/peers a/peers" {
		t.Fatalf("explicit: %s %v", names(p), err)
	}
	p, _ = rollout.PlanRollout(hosts, []string{"b", "a"}, "b")
	if names(p) != "b/canary a/peers" {
		t.Fatalf("explicit canary: %s", names(p))
	}
	p, _ = rollout.PlanRollout(hosts, []string{"b"}, "b") // one host is no canary: no soak for it
	if names(p) != "b/peers" {
		t.Fatalf("lone host: %s", names(p))
	}
	for _, bad := range [][]string{{"zz"}, {"a", "a"}, {"hubhost"}} {
		if _, err := rollout.PlanRollout(hosts, bad, ""); err == nil {
			t.Errorf("%v must be refused", bad)
		}
	}
	// A reachable host the app may not upgrade is listed, already skipped
	// with the reason: it does not refuse the plan or hold up the others.
	hosts[2].Enabled = false
	p, err = rollout.PlanRollout(hosts, nil, "")
	if err != nil || names(p) != "a/peers b/peers d/peers" || p[1].Phase != rollout.RoSkipped || !strings.Contains(p[1].Detail, "-release-upgrade") || p[0].Phase != rollout.RoPending {
		t.Fatalf("not enabled: %+v %v", p, err)
	}
	// A peer upgraded with the hub is not an ordinary step, even when named.
	hosts[1].WithHub, hosts[1].Enabled = true, false
	if p, err = rollout.PlanRollout(hosts, []string{"a", "b"}, ""); err != nil || names(p) != "b/peers" {
		t.Fatalf("with_hub: %s %v", names(p), err)
	}
}

// ---- the hub wave ----

func newHubRig(t *testing.T, peers ...string) *rolloutRig {
	r := newRolloutRig(t, append(append([]string{}, peers...), "hub")...)
	r.f.set("hub", func(h *rollout.RelHost) { h.Hub = true; h.Local = true })
	return r
}

func (r *rolloutRig) startWithHub(order ...string) {
	r.t.Helper()
	hosts := r.f.Hosts(context.Background(), "v0.6.4")
	plan, err := rollout.PlanRollout(hosts, order, "")
	if err != nil {
		r.t.Fatal(err)
	}
	hub, err := rollout.HubWave(hosts, true)
	if err != nil || hub == nil {
		r.t.Fatal(hub, err)
	}
	if _, err := r.e.Start("t1", "v0.6.4", "", "jesse", append(plan, *hub)); err != nil {
		r.t.Fatal(err)
	}
}

// peersDone runs the peers of the rig through their steps, with no soak.
func (r *rolloutRig) peersDone(peers ...string) {
	r.e.Soak = 0
	for _, p := range peers {
		r.tick()
		r.f.finish(p, upgrade.RecOK, "v0.6.4")
		r.tick()
	}
}

func TestHubWaveRunsLastAndFinishes(t *testing.T) {
	r := newHubRig(t, "a", "b")
	r.startWithHub("a", "b")
	r.peersDone("a", "b")
	r.want("running a=ok b=ok hub=upgrading") // the hub wave starts the moment the last peer is ok
	if r.f.deploys != 1 || len(r.f.starts) != 2 {
		t.Fatalf("deploys %d starts %v", r.f.deploys, r.f.starts)
	}
	r.tick() // the deploy is still running: nothing else happens
	r.want("running a=ok b=ok hub=upgrading")
	r.f.endDeploy(rollout.DepOK, "", "")
	r.tick()
	r.want("running a=ok b=ok hub=verifying")
	// the hub is not yet reporting the version: it waits
	r.f.advance(time.Minute)
	r.tick()
	r.want("running a=ok b=ok hub=verifying")
	r.f.set("hub", func(h *rollout.RelHost) { h.Version = "v0.6.4" })
	r.tick()
	r.want("done a=ok b=ok hub=ok")
	if r.f.deploys != 1 {
		t.Fatal("deployed twice")
	}
}

func TestHubWaveSurvivesTheHubRestartingInsideIt(t *testing.T) {
	r := newHubRig(t, "a")
	r.startWithHub("a")
	r.peersDone("a")
	r.want("running a=ok hub=upgrading")
	// The deploy ends and the hub pod is replaced: a new process, the same file.
	r.f.endDeploy(rollout.DepOK, "", "v0.6.4")
	r.e = r.engine()
	r.e.ResumeAfterRestart()
	r.tick()
	r.want("done a=ok hub=ok")
	if r.f.deploys != 1 {
		t.Fatalf("deploys %d", r.f.deploys)
	}
	if !strings.Contains(r.actions(), "rollout.resume-after-restart") {
		t.Fatal(r.actions())
	}
	// And a restart before the deploy record has an answer (the release host
	// is asked again) does not start a second deploy.
	r2 := newHubRig(t, "a")
	r2.startWithHub("a")
	r2.peersDone("a")
	r2.e = r2.engine()
	r2.f.statusErr = context.DeadlineExceeded
	r2.tick()
	r2.want("running a=ok hub=upgrading")
	r2.f.statusErr = nil
	r2.tick()
	if r2.f.deploys != 1 {
		t.Fatalf("deploys %d", r2.f.deploys)
	}
}

func TestHubWaveAdoptsARunningDeploy(t *testing.T) {
	r := newHubRig(t, "a")
	r.startWithHub("a")
	r.e.Soak = 0
	r.tick()
	r.f.deploy = &rollout.DeployRecord{Version: "v0.6.4", State: rollout.DepRunning, Started: r.f.clock().Add(-10 * time.Second)}
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=ok hub=upgrading")
	if r.f.deploys != 0 {
		t.Fatal("started a second deploy")
	}
}

func TestHubWaveFailureStopsWithTheDeployOutput(t *testing.T) {
	r := newHubRig(t, "a")
	r.startWithHub("a")
	r.peersDone("a")
	r.f.endDeploy(rollout.DepFailed, "exit status 1", "")
	r.tick()
	r.want("stopped a=ok hub=failed")
	j, _ := r.e.Get()
	if !strings.Contains(j.Stop.Reason, "the deploy failed: bump: FAILED") || j.Plan[1].Output == "" {
		t.Fatalf("stop %+v / %q", j.Stop, j.Plan[1].Output)
	}
	// Retry runs the deploy again
	if _, err := r.e.Resume("jesse"); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.want("running a=ok hub=upgrading")
	if r.f.deploys != 2 {
		t.Fatalf("deploys %d", r.f.deploys)
	}
}

func TestHubWaveStopsWhenTheHubComesBackOnTheOldVersion(t *testing.T) {
	r := newHubRig(t, "a")
	r.startWithHub("a")
	r.peersDone("a")
	r.f.endDeploy(rollout.DepOK, "", "")
	r.tick()
	r.f.advance(6 * time.Minute)
	r.tick()
	r.want("stopped a=ok hub=failed")
	j, _ := r.e.Get()
	if !strings.Contains(j.Stop.Reason, "not back online on v0.6.4") {
		t.Fatalf("%q", j.Stop.Reason)
	}
}

// A peer of an earlier wave that is unreachable before the deploy (a
// worker that powered off when idle) does not hold the hub: it was proven on
// the version when its step finished (issue #141). One that is reachable on
// an older version went back: the hub waits for it, then stops.
func TestHubWaveGoesOnOverAPeerThatWentAwayButWaitsForOneThatWentBack(t *testing.T) {
	r := newHubRig(t, "a", "b")
	r.startWithHub("a", "b")
	r.e.Soak = 0
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.f.set("a", func(h *rollout.RelHost) { h.Status = "down" })
	r.f.finish("b", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=ok b=ok hub=upgrading")
	j, _ := r.e.Get()
	if d := j.Plan[2].Detail; !strings.Contains(d, "not reachable now") || !strings.Contains(d, "a") {
		t.Fatalf("hub detail = %q", d)
	}

	r2 := newHubRig(t, "a", "b")
	r2.startWithHub("a", "b")
	r2.e.Soak = 0
	r2.tick()
	r2.f.finish("a", upgrade.RecOK, "v0.6.4")
	r2.tick()
	r2.f.set("a", func(h *rollout.RelHost) { h.Version = "v0.6.3" })
	r2.f.finish("b", upgrade.RecOK, "v0.6.4")
	r2.tick()
	r2.want("running a=ok b=ok hub=pending")
	if r2.f.deploys != 0 {
		t.Fatal("deployed over a peer that went back")
	}
	r2.f.advance(6 * time.Minute)
	r2.tick()
	r2.want("stopped a=ok b=ok hub=failed")
	j2, _ := r2.e.Get()
	if !strings.Contains(j2.Stop.Reason, "went back to an older version: a (v0.6.3)") {
		t.Fatalf("reason = %q", j2.Stop.Reason)
	}
}

func TestHubWaveStillRunsWhenAPeerWasSkipped(t *testing.T) {
	r := newHubRig(t, "a", "b")
	r.f.set("b", func(h *rollout.RelHost) { h.Status = "down" })
	r.startWithHub("a", "b")
	r.e.Soak = 0
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.f.advance(3 * time.Minute)
	r.tick()
	r.want("running a=ok b=skipped hub=upgrading")
}

func TestHubWaveRestartedDeployOnTheHubItselfDoesNotFailIt(t *testing.T) {
	r := newHubRig(t, "a")
	r.startWithHub("a")
	r.peersDone("a")
	r.f.endDeploy(rollout.DepFailed, "the deploy stopped without a verdict (this server restarted while it ran)", "v0.6.4")
	r.tick()
	r.want("done a=ok hub=ok")
}

func TestHubWaveOnlyAndNoWave(t *testing.T) {
	r := newHubRig(t, "a")
	r.f.set("a", func(h *rollout.RelHost) { h.Version = "v0.6.4" }) // the peer is there already
	hosts := r.f.Hosts(context.Background(), "v0.6.4")
	plan, _ := rollout.PlanRollout(hosts, []string{}, "")
	hub, err := rollout.HubWave(hosts, true)
	if len(plan) != 0 || err != nil || hub == nil || hub.Mode != rollout.StepModeDeploy || hub.Wave != rollout.WaveHub {
		t.Fatalf("%v %v %v", plan, hub, err)
	}
	// a hub already on the version has no wave
	r.f.set("hub", func(h *rollout.RelHost) { h.Version = "v0.6.4" })
	if hub, err := rollout.HubWave(r.f.Hosts(context.Background(), "v0.6.4"), true); hub != nil || err != nil {
		t.Fatalf("%v %v", hub, err)
	}
	// no deploy command and no -release-upgrade: refused, with the reason
	r.f.set("hub", func(h *rollout.RelHost) { h.Version = "v0.6.3"; h.Enabled = false })
	if _, err := rollout.HubWave(r.f.Hosts(context.Background(), "v0.6.4"), false); err == nil {
		t.Fatal("a hub that cannot be upgraded was planned")
	}
}

func TestHubWaveAsAnOrdinaryHostUpgrade(t *testing.T) {
	// A single-host hub with -release-upgrade: its step is an upgrade like any
	// other, last, and survives its restart through the upgrade record.
	r := newHubRig(t, "a")
	hosts := r.f.Hosts(context.Background(), "v0.6.4")
	plan, _ := rollout.PlanRollout(hosts, []string{"a"}, "")
	hub, _ := rollout.HubWave(hosts, false)
	if hub.Mode != "" {
		t.Fatal(hub.Mode)
	}
	if _, err := r.e.Start("t1", "v0.6.4", "", "jesse", append(plan, *hub)); err != nil {
		t.Fatal(err)
	}
	r.peersDone("a")
	r.tick()
	r.want("running a=ok hub=upgrading")
	r.e = r.engine() // the hub restarted by its own upgrade
	r.f.finish("hub", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.tick()
	r.want("done a=ok hub=ok")
}

func TestRolloutWakesAStoppedWorkerAndUpgradesIt(t *testing.T) {
	r := newRolloutRig(t, "a", "kv1", "c")
	r.f.stopped("kv1")
	r.start("a", "kv1", "c")
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick() // a soaking
	r.f.advance(3 * time.Minute)
	r.tick() // a ok; kv1 is stopped: it is woken, not waited for
	r.want("running a=ok kv1=waking c=pending")
	j, _ := r.e.Get()
	if !j.Plan[1].Woke || !strings.Contains(j.Plan[1].Detail, "starting kv1") || !strings.Contains(j.Note, "starting kv1") {
		t.Fatalf("waking step: %+v note %q", j.Plan[1], j.Note)
	}
	if got := strings.Join(r.f.wakeAsks, ","); got != "kv1" {
		t.Fatalf("wake asked %q", got)
	}
	// the boot takes longer than the offline grace and is not skipped, nor started on, nor counted as offline
	for i := 0; i < 4; i++ {
		r.f.advance(90 * time.Second)
		r.tick()
		r.want("running a=ok kv1=waking c=pending")
	}
	if len(r.f.starts) != 1 || len(r.f.wakeAsks) != 1 {
		t.Fatalf("starts %v, wake asks %v", r.f.starts, r.f.wakeAsks)
	}
	if j, _ := r.e.Get(); j.Plan[1].OfflineSince != nil || rollout.InFlight(j) != -1 {
		t.Fatalf("a waking host counts as offline or in flight: %+v", j.Plan[1])
	}
	// it joins the hub: the step goes on as an ordinary one
	r.f.set("kv1", func(h *rollout.RelHost) { h.Status = "ok" })
	r.tick()
	r.want("running a=ok kv1=upgrading c=pending")
	r.f.finish("kv1", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=ok kv1=ok c=upgrading")
	j, _ = r.e.Get()
	if !j.Plan[1].Woke || !strings.Contains(j.Plan[1].Detail, "woke it") {
		t.Fatalf("ok step does not say it woke the host: %+v", j.Plan[1])
	}
	if got := strings.Join(r.f.starts, ","); got != "a,kv1,c" {
		t.Fatalf("starts %s", got)
	}
	a := r.actions()
	if strings.Count(a, "rollout.wake:kv1") != 2 {
		t.Errorf("audit: %s", a)
	}
	r.f.finish("c", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("done a=ok kv1=ok c=ok")
}

func TestRolloutSkipsAHostWhoseWakeFailsWithTheReason(t *testing.T) {
	r := newRolloutRig(t, "a", "kv1", "c")
	r.f.stopped("kv1")
	r.start("a", "kv1", "c")
	r.f.set("a", func(h *rollout.RelHost) { h.Version = "v0.6.4" }) // a is already current
	r.tick()
	r.want("running a=ok kv1=waking c=pending")
	r.f.mu.Lock()
	r.f.wakeNow["kv1"] = rollout.WakeVerdict{Kind: rollout.WakeFailed, Reason: "prov is offline"}
	r.f.mu.Unlock()
	r.tick()
	r.want("running a=ok kv1=skipped c=upgrading")
	j, _ := r.e.Get()
	if got := j.Plan[1].Detail; got != "could not wake kv1: prov is offline" {
		t.Fatalf("detail %q", got)
	}
	r.f.finish("c", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("done a=ok kv1=skipped c=ok")
	if a := r.actions(); !strings.Contains(a, "rollout.wake:kv1") || !strings.Contains(a, "rollout.skip:kv1") {
		t.Fatalf("audit %s", a)
	}
}

func TestRolloutSkipsAWakeThatNeverJoins(t *testing.T) {
	r := newRolloutRig(t, "kv1", "c")
	r.f.stopped("kv1")
	r.start("kv1", "c")
	r.tick()
	r.want("running kv1=waking c=pending")
	r.f.advance(rollout.RolloutWakeWait + time.Second)
	r.tick()
	r.want("running kv1=skipped c=upgrading")
	if j, _ := r.e.Get(); !strings.Contains(j.Plan[0].Detail, "did not join the hub") {
		t.Fatalf("detail %q", j.Plan[0].Detail)
	}
}

func TestRolloutSkipsAHostTheWakeRefusesRateLimitOrBudgetCap(t *testing.T) {
	for name, why := range map[string]string{
		"rate":   "not started: kv1 woke 3 times this hour; tap Start to start it anyway",
		"budget": "not started: kv1 was stopped by its budget cap: start it from Peers",
	} {
		r := newRolloutRig(t, "kv1", "c")
		r.f.stopped("kv1")
		r.f.wakeAs["kv1"] = rollout.WakeVerdict{Kind: rollout.WakeRefused, Reason: why}
		r.start("kv1", "c")
		r.tick()
		r.want("running kv1=skipped c=upgrading")
		j, _ := r.e.Get()
		if j.Plan[0].Detail != why {
			t.Fatalf("%s: detail %q", name, j.Plan[0].Detail)
		}
		if a := r.actions(); !strings.Contains(a, "rollout.skip:kv1") {
			t.Fatalf("%s: audit %s", name, a)
		}
	}
}

func TestRolloutKeepsTheOfflineGraceForAHostThatIsNotAStoppedWorker(t *testing.T) {
	r := newRolloutRig(t, "b", "c")
	r.f.set("b", func(h *rollout.RelHost) { h.Status = "down" }) // the provisioner does not know it
	r.start("b", "c")
	r.tick()
	r.want("running b=pending c=pending")
	r.f.advance(90 * time.Second)
	r.tick()
	r.want("running b=pending c=pending")
	r.f.advance(40 * time.Second)
	r.tick()
	r.want("running b=skipped c=upgrading")
	if j, _ := r.e.Get(); !strings.Contains(j.Plan[0].Detail, "offline for") {
		t.Fatalf("detail %q", j.Plan[0].Detail)
	}
	if got := strings.Join(r.f.wakeAsks, ","); got != "b" {
		t.Fatalf("the wake was asked %q: once, not every tick", got)
	}
}

// ---- no canary by default ----

func TestRolloutDefaultHasNoCanaryAndNoSoak(t *testing.T) {
	r := newRolloutRig(t, "a", "b", "c")
	r.canary = ""
	j := r.start()
	if j.Canary != "" {
		t.Fatalf("canary = %q", j.Canary)
	}
	for _, st := range j.Plan {
		if st.Wave != rollout.WavePeers {
			t.Fatalf("%s is in wave %s", st.Host, st.Wave)
		}
	}
	r.tick()
	r.want("running a=upgrading b=pending c=pending")
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick() // the gates (record ok, back online on the version) pass: no soak, the step is done
	r.want("running a=ok b=upgrading c=pending")
	r.f.finish("b", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=ok b=ok c=upgrading")
	r.f.finish("c", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("done a=ok b=ok c=ok")
	if len(r.f.starts) != 3 {
		t.Fatalf("starts %v", r.f.starts)
	}
}

func TestRolloutWithoutCanaryStillStopsOnAFailure(t *testing.T) {
	r := newRolloutRig(t, "a", "b", "c")
	r.canary = ""
	r.start()
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.f.finish("b", upgrade.RecRolledBack, "")
	r.tick()
	r.tick()
	r.want("stopped a=ok b=failed c=pending")
	for i := 0; i < 3; i++ {
		r.f.advance(time.Minute)
		r.tick()
	}
	if len(r.f.starts) != 2 {
		t.Fatalf("a stopped rollout started more: %v", r.f.starts)
	}
}

func TestRolloutSavedWithACanaryStepStillResumesAndFinishes(t *testing.T) {
	// A rollout saved by the build that had a canary by default: the file
	// says wave "canary" and "canary":"a". Resuming must still soak a, then go on.
	r := newRolloutRig(t, "a", "b")
	r.canary = ""
	saved := `{"id":"rold","todo":"t1","version":"v0.6.4","commit":"` + strings.Repeat("a", 40) + `","state":"running","by":"jesse","canary":"a",` +
		`"plan":[{"host":"a","wave":"canary","phase":"pending"},{"host":"b","wave":"peers","phase":"pending"}],"started":"2026-11-12T09:00:00Z","updated":"2026-11-12T09:00:00Z","rev":1}`
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.path, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	r.e = r.engine()
	r.e.ResumeAfterRestart()
	r.tick()
	r.want("running a=upgrading b=pending")
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=soaking b=pending")
	r.f.advance(3 * time.Minute)
	r.tick()
	r.want("running a=ok b=upgrading")
	r.f.finish("b", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("done a=ok b=ok")
}

// ---- the peers upgraded with the hub, skipped hosts, catching up ----

// newProvRig is a hub with a deploy command, peers a and b, and prov: a
// -hub-only peer the deploy upgrades with the hub (it reports with_hub).
func newProvRig(t *testing.T) *rolloutRig {
	r := newHubRig(t, "a", "b")
	r.f.hosts["prov"] = &rollout.RelHost{Name: "prov", Status: "ok", Version: "v0.6.3", WithHub: true}
	r.f.order = append(r.f.order, "prov")
	r.e.Soak = 0
	return r
}

func (r *rolloutRig) startAll() rollout.Rollout {
	r.t.Helper()
	plan, err := rollout.RolloutPlan(r.f.Hosts(context.Background(), "v0.6.4"), nil, "", true, true)
	if err != nil {
		r.t.Fatal(err)
	}
	j, err := r.e.Start("t1", "v0.6.4", "", "jesse", plan)
	if err != nil {
		r.t.Fatal(err)
	}
	return j
}

func TestRolloutPlanCoversThePeerUpgradedWithTheHub(t *testing.T) {
	r := newProvRig(t)
	hosts := r.f.Hosts(context.Background(), "v0.6.4")
	plan, err := rollout.RolloutPlan(hosts, nil, "", true, true)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, st := range plan {
		got = append(got, st.Host+"/"+st.Wave+"/"+st.Mode+"/"+st.Phase)
	}
	if strings.Join(got, " ") != "a/peers//pending b/peers//pending hub/hub/deploy/pending prov/hub/with_hub/pending" {
		t.Fatal(got)
	}
	// No deploy command: the hub cannot be upgraded from the app, and nor
	// can prov; both are listed, skipped with the reason, and the peers go.
	r.f.set("hub", func(h *rollout.RelHost) { h.Enabled = false })
	plan, err = rollout.RolloutPlan(r.f.Hosts(context.Background(), "v0.6.4"), nil, "", true, false)
	got = nil
	for _, st := range plan {
		got = append(got, st.Host+"/"+st.Phase)
	}
	if err != nil || strings.Join(got, " ") != "a/pending b/pending hub/skipped prov/skipped" || !rollout.Actionable(plan) || !strings.Contains(plan[3].Detail, "with the hub") {
		t.Fatal(got, err)
	}
	// The hub already runs the version, but prov does not: the deploy runs
	// again for it.
	r.f.set("hub", func(h *rollout.RelHost) { h.Version = "v0.6.4"; h.Enabled = true })
	if hub, err := rollout.HubWave(r.f.Hosts(context.Background(), "v0.6.4"), true); err != nil || hub == nil || hub.Mode != rollout.StepModeDeploy {
		t.Fatal(hub, err)
	}
	r.f.set("prov", func(h *rollout.RelHost) { h.Version = "v0.6.4" })
	if hub, err := rollout.HubWave(r.f.Hosts(context.Background(), "v0.6.4"), true); err != nil || hub != nil {
		t.Fatal(hub, err)
	}
}

func TestRolloutUpgradesThePeerWithTheHubAcrossTheHubRestart(t *testing.T) {
	r := newProvRig(t)
	r.startAll()
	r.peersDone("a", "b")
	r.want("running a=ok b=ok hub=upgrading prov=pending")
	if len(r.f.starts) != 2 {
		t.Fatalf("prov was started as a host: %v", r.f.starts)
	}
	// The deploy rolls the hub (this process ends) and then prov.
	r.f.endDeploy(rollout.DepOK, "", "v0.6.4")
	r.e = r.engine()
	r.e.ResumeAfterRestart()
	r.tick()
	r.want("running a=ok b=ok hub=ok prov=verifying")
	r.f.set("prov", func(h *rollout.RelHost) { h.Version = "v0.6.4" })
	r.tick()
	r.want("done a=ok b=ok hub=ok prov=ok")
	j, _ := r.e.Get()
	if j.Plan[3].Detail != "upgraded with the hub" || len(r.f.starts) != 2 || r.f.deploys != 1 {
		t.Fatalf("%+v starts=%v deploys=%d", j.Plan[3], r.f.starts, r.f.deploys)
	}
}

func TestRolloutPeerWithTheHubThatDoesNotComeBackIsSkippedNotStopped(t *testing.T) {
	r := newProvRig(t)
	r.startAll()
	r.peersDone("a", "b")
	r.f.endDeploy(rollout.DepOK, "", "v0.6.4")
	r.tick()
	r.want("running a=ok b=ok hub=ok prov=verifying")
	r.f.advance(r.e.BackWait)
	r.tick()
	r.want("done a=ok b=ok hub=ok prov=skipped")
	j, _ := r.e.Get()
	if !strings.Contains(j.Plan[3].Detail, "it runs v0.6.3") || j.Plan[3].CatchUp {
		t.Fatalf("%+v", j.Plan[3])
	}
}

func TestRolloutSkipsAHostTheAppMayNotUpgrade(t *testing.T) {
	r := newRolloutRig(t, "a", "b", "c")
	r.canary = ""
	r.e.Soak = 0
	r.f.set("b", func(h *rollout.RelHost) { h.Enabled = false })
	r.start()
	r.want("running a=pending b=skipped c=pending")
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=ok b=skipped c=upgrading")
	// One that changes its mind while the rollout runs is skipped, too.
	r.f.finish("c", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("done a=ok b=skipped c=ok")
	if strings.Contains(r.actions(), "rollout.stop") {
		t.Fatal(r.actions())
	}
}

func TestRolloutCatchesUpAnOfflineHostWhenItIsBack(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.canary = ""
	r.e.Soak = 0
	r.e.CatchUpEvery = time.Minute
	r.f.set("b", func(h *rollout.RelHost) { h.Status = "down" })
	r.start()
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("running a=ok b=pending")
	r.f.advance(r.e.OfflineGrace)
	r.tick()
	r.want("done a=ok b=skipped")
	j, _ := r.e.Get()
	if !j.Plan[1].CatchUp {
		t.Fatalf("%+v", j.Plan[1])
	}
	// Still offline: nothing happens, and the fleet is asked at most once a minute.
	r.f.advance(time.Minute)
	r.tick()
	r.want("done a=ok b=skipped")
	// Back: the loop picks it up by itself.
	r.f.set("b", func(h *rollout.RelHost) { h.Status = "ok" })
	r.tick()
	r.want("done a=ok b=skipped") // within the minute
	r.f.advance(time.Minute)
	r.tick()
	r.want("running a=ok b=pending")
	r.tick()
	r.want("running a=ok b=upgrading")
	r.f.finish("b", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("done a=ok b=ok")
	if !strings.Contains(r.actions(), "rollout.catchup:b") || r.stateSeq() != "running,done,running,done" {
		t.Fatal(r.actions(), r.stateSeq())
	}
	// A host that is back already on the version (upgraded by hand) is
	// marked done; a week after the job finished nothing is looked at.
	r2 := newRolloutRig(t, "a", "b", "c")
	r2.canary = ""
	r2.e.Soak, r2.e.CatchUpEvery = 0, 0
	r2.f.set("b", func(h *rollout.RelHost) { h.Status = "down" })
	r2.f.set("c", func(h *rollout.RelHost) { h.Status = "down" })
	r2.start()
	r2.tick()
	r2.f.finish("a", upgrade.RecOK, "v0.6.4")
	r2.tick()
	r2.f.advance(r2.e.OfflineGrace)
	r2.tick()
	r2.f.advance(r2.e.OfflineGrace) // c's own grace starts at its turn
	r2.tick()
	r2.want("done a=ok b=skipped c=skipped")
	r2.f.set("b", func(h *rollout.RelHost) { h.Status = "ok"; h.Version = "v0.6.4" })
	r2.tick()
	r2.want("done a=ok b=ok c=skipped")
	r2.f.advance(rollout.RolloutCatchUpFor + time.Hour)
	r2.f.set("c", func(h *rollout.RelHost) { h.Status = "ok" })
	r2.tick()
	r2.want("done a=ok b=ok c=skipped")
}

// A stopped KubeVirt worker the rollout could not start (the wake rate
// limit) comes up later on the old version, when someone starts it: a woken
// VM does not pick up a release by itself, so the loop upgrades it then.
func TestRolloutCatchesUpAStoppedWorkerWokenLater(t *testing.T) {
	r := newRolloutRig(t, "a", "kv1")
	r.canary = ""
	r.e.Soak, r.e.CatchUpEvery = 0, 0
	r.f.set("kv1", func(h *rollout.RelHost) { h.Status = "down" })
	r.f.wakeAs = map[string]rollout.WakeVerdict{"kv1": {Kind: rollout.WakeRefused, Reason: "kv1 woke 3 times this hour"}}
	r.start()
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("done a=ok kv1=skipped")
	if j, _ := r.e.Get(); !j.Plan[1].CatchUp {
		t.Fatalf("%+v", j.Plan[1])
	}
	r.f.set("kv1", func(h *rollout.RelHost) { h.Status = "ok" }) // started from Peers, still on v0.6.3
	r.tick()
	r.tick()
	r.want("running a=ok kv1=upgrading")
	r.f.finish("kv1", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.want("done a=ok kv1=ok")
}
