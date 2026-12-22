package server

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// waitRig is a shepherd rig whose plan has a slice table with every kind of
// wait, and a second plan to wait for. The clock is the test's own.
type waitRig struct {
	*shepRig
	other  ledger.Plan // the plan P-slices wait for: slice X1 (and X2)
	now    time.Time
	mu     sync.Mutex
	told   []string          // the notices typed into the shepherd's pane
	usable map[string]string // host → why not ("" usable)
}

func newWaitRig(t *testing.T, mut func(*ledger.Plan)) *waitRig {
	t.Helper()
	r := &waitRig{shepRig: newShepRig(t, 0), now: autoT0, usable: map[string]string{"myhost": "", "lab": ""}}
	s := r.s
	s.sw.now = func() time.Time { return r.now }
	s.sw.send = func(_ context.Context, _ herdr.AgentInfo, text string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.told = append(r.told, text)
		return nil
	}
	s.sw.hostOK = func(_ context.Context, host, _ string) (bool, string) {
		why, known := r.usable[host]
		return known && why == "", why
	}
	s.sw.runs = openHubRuns("", "v0.5.99", autoT0.Add(-10*24*time.Hour))
	other, err := s.ledger.AddPlan(ledger.Plan{Title: "The other plan", Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	r.other = r.freeze(other.ID, []ledger.Slice{{ID: "X1", Title: "First"}, {ID: "X2", Title: "Second", Optional: true}})
	r.freeze(r.plan.ID, []ledger.Slice{
		{ID: "P1", Title: "Plain", Hosts: []string{"myhost"}},
		{ID: "P2", Title: "After the other plan", WaitsFor: []string{other.ID + ":X1"}, Hosts: []string{"myhost", "lab"}},
		{ID: "P3", Title: "After a date", NotBefore: "2026-11-10", Hosts: []string{"lab"}},
		{ID: "P4", Title: "After a release", HubRuns: &ledger.HubRuns{Version: "v0.5.99", Days: 14}, Hosts: []string{"myhost"}},
		{ID: "P5", Title: "All of them", WaitsFor: []string{"P1", other.ID + ":X1"}, NotBefore: "2026-11-10", HubRuns: &ledger.HubRuns{Version: "v0.5.99", Days: 14}, Hosts: []string{"myhost"}},
	})
	// The shepherd is the plan's owner while it builds.
	if _, _, err := s.ledger.UpdatePlan(r.plan.ID, func(p *ledger.Plan) error {
		p.Size = 5
		if mut != nil {
			mut(p)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

// freeze files a table on a plan and approves it, as a submitted set does.
func (r *waitRig) freeze(id string, table []ledger.Slice) ledger.Plan {
	r.t.Helper()
	clean, err := ledger.CleanSlices(table)
	if err != nil {
		r.t.Fatal(err)
	}
	p, _, err := r.s.ledger.UpdatePlan(id, func(p *ledger.Plan) error {
		p.Slices = clean
		p.FreezeSlices(nil, autoT0)
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *waitRig) plan0() ledger.Plan {
	p, _ := r.s.ledger.GetPlan(r.plan.ID)
	return p
}

// state is the state of slice id of the rig's plan now.
func (r *waitRig) state(id string) string {
	p := r.plan0()
	return p.SliceStateIn(r.s.waitEnv(), id, r.s.ledger.Members(p.ID))
}

func (r *waitRig) states() string {
	var out []string
	for _, id := range []string{"P1", "P2", "P3", "P4", "P5"} {
		out = append(out, id+"="+r.state(id))
	}
	return strings.Join(out, " ")
}

// land records that the hub's landing check found slice id of plan on the base.
func (r *waitRig) land(plan, id string) {
	r.t.Helper()
	e, err := r.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/" + plan[:4] + id, Slice: id, PlanID: plan, Status: ledger.Landed})
	if err != nil {
		r.t.Fatal(err)
	}
	r.s.ledger.Fixture(e.ID, func(e *ledger.Entry) {
		e.LandCheck = &ledger.LandCheck{At: autoT0, OK: true, State: ledger.LandLanded}
	})
}

func (r *waitRig) at(d time.Duration) { r.now = autoT0.Add(d) }

// notice runs the hub's notice step at the rig's clock with the shepherd idle.
func (r *waitRig) notice() []string {
	r.t.Helper()
	a := rAgent("w9:p1", "pr-watch", herdr.StatusIdle, r.now)
	r.s.sliceNoticeStep(context.Background(), []herdr.AgentInfo{a}, r.now)
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.told...)
}

// Each kind of wait alone, then combined: a slice is ready when every wait is
// met, and not before.
func TestSliceWaitsEachKindAndCombined(t *testing.T) {
	r := newWaitRig(t, nil)
	x := r.other.ID
	// Nov 8: only the plain slice is ready; the hub has run v0.5.99 for 10 of 14 days.
	if got := r.states(); got != "P1=ready P2=waiting P3=waiting P4=waiting P5=waiting" {
		t.Fatalf("start = %s", got)
	}
	// Another plan's slice lands: P2 only.
	r.land(x, "X1")
	if got := r.states(); got != "P1=ready P2=ready P3=waiting P4=waiting P5=waiting" {
		t.Fatalf("X1 landed = %s", got)
	}
	// The date passes: P3 only (P5 still needs P1 and the version).
	r.at(2 * day)
	if got := r.states(); got != "P1=ready P2=ready P3=ready P4=waiting P5=waiting" {
		t.Fatalf("date passed = %s", got)
	}
	// Four days on, the hub has run the version for 14 days: P4; P5 still needs P1.
	r.at(4 * day)
	if got := r.states(); got != "P1=ready P2=ready P3=ready P4=ready P5=waiting" {
		t.Fatalf("version old enough = %s", got)
	}
	r.land(r.plan.ID, "P1")
	if got := r.states(); got != "P1=landed P2=ready P3=ready P4=ready P5=ready" {
		t.Fatalf("P1 landed = %s", got)
	}
	// A report is not a landing, in another plan either: with X1 not landed a slice of it keeps waiting.
	r2 := newWaitRig(t, nil)
	e, _ := r2.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/x1", Slice: "X1", PlanID: r2.other.ID, Status: ledger.Finished})
	_ = e
	if got := r2.state("P2"); got != ledger.SliceWaiting {
		t.Fatalf("X1 only finished: P2 = %s", got)
	}
}

// The waits are told in words with the date, in the view and in the guard's refusal.
func TestSliceWaitsInWordsAndGuard(t *testing.T) {
	r := newWaitRig(t, nil)
	p := r.plan0()
	var v sliceView
	for _, sv := range slicesViewOf(p, r.s.ledger.Members(p.ID), false, r.s.waitEnv()) {
		if sv.ID == "P5" {
			v = sv
		}
	}
	var texts []string
	for _, w := range v.Waits {
		texts = append(texts, w.Text)
	}
	all := strings.Join(texts, " | ")
	for _, want := range []string{"slice P1 to land", "slice X1 of plan " + r.other.ID + " to land (The other plan)", "the date 10 Nov 2026", "the hub to have run v0.5.99 or newer for 14 days", "12 Nov 2026"} {
		if !strings.Contains(all, want) {
			t.Errorf("P5's waits = %s, want %q", all, want)
		}
	}
	if len(v.WaitsOpen) != 2 {
		t.Errorf("waits_open = %v: the slices it waits for", v.WaitsOpen)
	}
	f := r.s.sliceGuard(p, "P5", false)
	if f == nil || f.code != codeSliceWaiting || !strings.Contains(f.message, "10 Nov 2026") || !strings.Contains(f.message, "slice P1 to land") || !strings.Contains(f.message, "v0.5.99") {
		t.Fatalf("the guard = %+v: it must say what the slice still waits for", f)
	}
	if f := r.s.sliceGuard(p, "P1", false); f != nil {
		t.Fatalf("P1 refused: %+v", f)
	}
	// A queued handoff of P3 waits until the date passes, then goes.
	if st, _ := r.s.queuedSliceState(ledger.Entry{PlanID: p.ID, Slice: "P3"}); st != "wait" {
		t.Fatalf("queued P3 = %s", st)
	}
	r.at(3 * day)
	if st, _ := r.s.queuedSliceState(ledger.Entry{PlanID: p.ID, Slice: "P3"}); st != "go" {
		t.Fatalf("queued P3 after the date = %s", st)
	}
}

// The owner is told once when a slice that waited is ready, also after a restart, and the notice is not a second pass.
func TestSliceReadyNoticeOnceAndNoSecondPass(t *testing.T) {
	r := newWaitRig(t, nil)
	if got := r.notice(); len(got) != 0 {
		t.Fatalf("told before anything is ready: %q", got)
	}
	r.land(r.other.ID, "X1")
	told := r.notice()
	if len(told) != 1 || !strings.Contains(told[0], "slice P2 of plan "+r.plan.ID) || !strings.Contains(told[0], "is ready") {
		t.Fatalf("told = %q", told)
	}
	if !strings.Contains(told[0], "Host myhost is up") {
		t.Fatalf("no host named: %q", told[0])
	}
	for i := 0; i < 3; i++ {
		if got := r.notice(); len(got) != 1 {
			t.Fatalf("again: %d notices, want 1", len(got))
		}
	}
	// A hub restart: its memory is gone, the plan's record and the outbox are not.
	r.s.sw.send, r.told = func(_ context.Context, _ herdr.AgentInfo, text string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.told = append(r.told, text)
		return nil
	}, nil
	if got := r.notice(); len(got) != 0 {
		t.Fatalf("after a restart: %q", got)
	}
	// The record on the plan lost (a crash between the send and the record): the outbox still holds it.
	if _, _, err := r.s.ledger.UpdatePlan(r.plan.ID, func(p *ledger.Plan) error { p.SliceNoticed = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := r.notice(); len(got) != 0 {
		t.Fatalf("after the record was lost: %q", got)
	}
	if p := r.plan0(); len(p.SliceNoticed) != 1 || p.SliceNoticed[0] != "ready/P2" {
		t.Fatalf("recorded = %v", p.SliceNoticed)
	}
	// The date passes: P3 is the next notice (P2's is not repeated).
	r.at(2 * day)
	if got := r.notice(); len(got) != 1 || !strings.Contains(got[0], "slice P3") {
		t.Fatalf("P3's notice = %q", got)
	}
	// The shepherd's own wake rules see no event in it: no pass follows
	// before the daily one (a pass ended a minute after the notice).
	r.at(0)
	r.passEnd(2)
	if _, ok := r.s.planEventOf(r.plan0(), mustGet(t, r.s, r.id), autoT0.Add(day)); ok {
		t.Fatal("the ready notice is an event for the shepherd's wake rules")
	}
	if sent := r.shepRig.run(3, dayMin-30); len(sent) != 0 {
		t.Fatalf("passes after the notices: %v", sent)
	}
}

func mustGet(t *testing.T, s *Server, id string) ledger.Entry {
	t.Helper()
	e, ok := s.ledger.Get(id)
	if !ok {
		t.Fatal("no entry " + id)
	}
	return e
}

// Which host the notice names, and what it says when none can take the slice.
func TestSliceReadyNoticeNamesAUsableHost(t *testing.T) {
	r := newWaitRig(t, nil)
	r.usable["myhost"] = "Claude is not signed in on myhost"
	r.usable["lab"] = "" // up and signed in
	r.land(r.other.ID, "X1")
	told := r.notice()
	if len(told) != 1 || !strings.Contains(told[0], "Host lab is up") || strings.Contains(told[0], "Host myhost is up") {
		t.Fatalf("told = %q: the second host is the usable one", told)
	}
	// P4's only host is down.
	r.at(4 * day)
	told = r.notice()
	var p4 string
	for _, x := range told {
		if strings.Contains(x, "slice P4") {
			p4 = x
		}
	}
	if !strings.Contains(p4, "None of its hosts can take it") || !strings.Contains(p4, "myhost: Claude is not signed in on myhost") {
		t.Fatalf("P4's notice = %q", p4)
	}
	// A host the hub does not know is not usable either.
	delete(r.usable, "lab")
	r.s.sw.hostOK = nil
	if ok, why := r.s.hostUsableFor(context.Background(), "nohost", "claude"); ok || why == "" {
		t.Fatalf("an unknown host = %v %q", ok, why)
	}
}

// A cancelled plan, or a dropped slice, cannot be waited for: the owner is told once, and the wait is not met.
func TestSliceWaitNeverMet(t *testing.T) {
	r := newWaitRig(t, nil)
	if _, _, err := r.s.ledger.UpdatePlan(r.other.ID, func(p *ledger.Plan) error { p.Cancelled = "the user"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := r.state("P2"); got != ledger.SliceWaiting {
		t.Fatalf("P2 = %s: a cancelled plan's wait is not met", got)
	}
	ws := r.plan0().SliceWaits("P2", nil, r.s.waitEnv())
	if len(ws) != 1 || ws[0].Met || !ws[0].Never || !strings.Contains(ws[0].Text, "was cancelled") {
		t.Fatalf("waits = %+v", ws)
	}
	if f := r.s.sliceGuard(r.plan0(), "P2", false); f == nil || !strings.Contains(f.message, "never land") {
		t.Fatalf("guard = %+v", f)
	}
	for i := 0; i < 3; i++ {
		r.at(time.Duration(i) * time.Hour)
		r.notice()
	}
	// P2 and P5 both wait for X1: each is told once.
	if len(r.told) != 2 || !strings.Contains(r.told[0], "slice P2") || !strings.Contains(r.told[1], "slice P5") || !strings.Contains(r.told[0], "can never become ready") || !strings.Contains(r.told[0], "was cancelled") {
		t.Fatalf("told = %q", r.told)
	}

	// A dropped slice of another plan: the same.
	r = newWaitRig(t, nil)
	if _, _, err := r.s.ledger.UpdatePlan(r.other.ID, func(p *ledger.Plan) error {
		p.ApplySliceChanges([]ledger.SliceChange{{Slice: "X1", Drop: true, Todo: "t1", At: autoT0}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := r.state("P2"); got != ledger.SliceWaiting {
		t.Fatalf("a dropped slice's wait: P2 = %s", got)
	}
	r.notice()
	r.notice()
	if len(r.told) != 2 || !strings.Contains(r.told[0], "was dropped") {
		t.Fatalf("told = %q", r.told)
	}
	// But a slice that landed before its plan was cancelled still counts.
	r = newWaitRig(t, nil)
	r.land(r.other.ID, "X1")
	if _, _, err := r.s.ledger.UpdatePlan(r.other.ID, func(p *ledger.Plan) error { p.Cancelled = "the user"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := r.state("P2"); got != ledger.SliceReady {
		t.Fatalf("landed, then cancelled: P2 = %s", got)
	}
}

// Plans approved before M7 and plans without a table keep their rules: no notice, the same guard.
func TestSliceWaitsOldPlansKeepRules(t *testing.T) {
	r := newWaitRig(t, func(p *ledger.Plan) { p.ReadyNotices = false })
	r.land(r.other.ID, "X1")
	if got := r.notice(); len(got) != 0 {
		t.Fatalf("a plan approved before: told %q", got)
	}
	// The plan has no table at all: nothing is judged.
	plain, _ := r.s.ledger.AddPlan(ledger.Plan{Title: "No table", Size: 1})
	if f := r.s.sliceGuard(plain, "", false); f != nil {
		t.Fatalf("a plan without a table is refused: %+v", f)
	}
	// An old table (waits_for of its own slices only) loads and means what it did.
	old, err := ledger.CleanSlices([]ledger.Slice{{ID: "A", Title: "a"}, {ID: "B", Title: "b", WaitsFor: []string{"A"}}})
	if err != nil || old[1].NotBefore != "" || old[1].HubRuns != nil {
		t.Fatalf("old table: %v %+v", err, old)
	}
}

// The hub's record of the versions it ran: first-run times survive a restart, a downgrade does not count, the order is numeric, a development build never satisfies a wait.
func TestHubRunsRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hubversions.json")
	t0 := autoT0
	h := openHubRuns(path, "v0.5.99", t0)
	// A restart on the same version keeps the first time.
	h = openHubRuns(path, "v0.5.99", t0.Add(3*day))
	if since, ok := h.Since("v0.5.99"); !ok || !since.Equal(t0) {
		t.Fatalf("since = %v %v", since, ok)
	}
	// v0.5.100 is newer than v0.5.99.
	if _, ok := h.Since("v0.5.100"); ok {
		t.Fatal("v0.5.99 satisfies v0.5.100")
	}
	h = openHubRuns(path, "v0.5.100", t0.Add(5*day))
	if since, ok := h.Since("v0.5.100"); !ok || !since.Equal(t0.Add(5*day)) {
		t.Fatalf("v0.5.100 since = %v %v", since, ok)
	}
	// Running v0.5.100 counts as running v0.5.99 or newer since the first run of v0.5.99.
	if since, ok := h.Since("v0.5.99"); !ok || !since.Equal(t0) {
		t.Fatalf("v0.5.99 or newer since = %v %v", since, ok)
	}
	if _, ok := h.Since("v0.5.101"); ok {
		t.Fatal("v0.5.100 satisfies v0.5.101")
	}
	// A downgrade to a version never run is not recorded, and the hub does not run v0.5.100 then.
	h = openHubRuns(path, "v0.5.50", t0.Add(9*day))
	for _, r := range h.List() {
		if r.Version == "v0.5.50" {
			t.Fatalf("a downgrade was recorded: %+v", h.List())
		}
	}
	if _, ok := h.Since("v0.5.100"); ok {
		t.Fatal("after a downgrade the hub counts as running v0.5.100")
	}
	// A development build never satisfies a wait, and is not recorded.
	for _, cur := range []string{"", "dev", "(devel)", "v0.9.9-0.20261222113227-6f5793a6e969+dirty", "v0.9.9-dirty"} {
		d := openHubRuns(path, cur, t0.Add(10*day))
		if _, ok := d.Since("v0.0.1"); ok {
			t.Fatalf("build %q satisfies a wait", cur)
		}
		if n := len(d.List()); n != 2 {
			t.Fatalf("build %q recorded: %+v", cur, d.List())
		}
	}
	// A build after a tag orders by its commit count.
	h = openHubRuns(path, "v0.5.100-3-gabc1234", t0.Add(11*day))
	if _, ok := h.Since("v0.5.100"); !ok {
		t.Fatal("a build after v0.5.100 does not satisfy v0.5.100")
	}
}

// The version wait through the whole check: it is met after N days of the run.
func TestSliceVersionWaitDays(t *testing.T) {
	r := newWaitRig(t, nil)
	r.s.sw.runs = openHubRuns("", "v0.5.100", autoT0) // first run now: 14 days to go
	if got := r.state("P4"); got != ledger.SliceWaiting {
		t.Fatalf("P4 = %s", got)
	}
	r.at(13 * day)
	if got := r.state("P4"); got != ledger.SliceWaiting {
		t.Fatalf("P4 on day 13 = %s", got)
	}
	r.at(14 * day)
	if got := r.state("P4"); got != ledger.SliceReady {
		t.Fatalf("P4 on day 14 = %s", got)
	}
	r.s.sw.runs = openHubRuns("", "dev", autoT0.Add(-30*day))
	if got := r.state("P4"); got != ledger.SliceWaiting {
		t.Fatalf("P4 on a development build = %s", got)
	}
}

// Filing refuses a wait on an unknown plan or slice, on the plan itself written as another, and a circle across plans, each with the reason.
func TestPlanSlicesRefusesBadCrossPlanWaits(t *testing.T) {
	sp := newSlicePlan(t)
	s := sp.s
	planner, _ := s.ledger.Get(getPlan(t, s, sp.plan).Planner)
	ph, pp, _ := strings.Cut(planner.AgentID, "/")
	h := agentHdrOn(ph, pp)
	file := func(id, body string) (int, string) {
		w := do(s, "POST", "/api/plans/"+id+"/slices", h, body)
		return w.Code, w.Body.String()
	}
	if code, body := file(sp.plan, `{"slices":[{"id":"P1","title":"a","waits_for":["nope:Q1"]}]}`); code != 400 || !strings.Contains(body, "there is no plan nope") {
		t.Fatalf("unknown plan = %d %s", code, body)
	}
	if code, body := file(sp.plan, `{"slices":[{"id":"P1","title":"a","waits_for":["`+sp.plan+`:P2"]},{"id":"P2","title":"b"}]}`); code != 400 || !strings.Contains(body, "without the plan") {
		t.Fatalf("own plan = %d %s", code, body)
	}
	other, err := s.ledger.AddPlan(ledger.Plan{Title: "B", Slices: []ledger.Slice{{ID: "Q1", Title: "q", WaitsFor: []string{sp.plan + ":P1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if code, body := file(sp.plan, `{"slices":[{"id":"P1","title":"a","waits_for":["`+other.ID+`:Q9"]}]}`); code != 400 || !strings.Contains(body, "has no slice Q9") {
		t.Fatalf("unknown slice = %d %s", code, body)
	}
	if code, body := file(sp.plan, `{"slices":[{"id":"P1","title":"a","waits_for":["`+other.ID+`:Q1"]}]}`); code != 400 || !strings.Contains(body, "circle across plans") {
		t.Fatalf("cycle = %d %s", code, body)
	}
	// A good one is filed, and its view says what it waits for.
	if code, body := file(sp.plan, `{"slices":[{"id":"P1","title":"a","not_before":"2026-12-30","waits_for":[]},{"id":"P2","title":"b","hub_runs":{"version":"v0.5.99","days":7}}]}`); code != 200 || !strings.Contains(body, "30 Dec 2026") || !strings.Contains(body, "v0.5.99 or newer for 7 days") {
		t.Fatalf("good = %d %s", code, body)
	}
}

// An agent's table filed again cannot loosen the waits of an approved slice that is not handed off; the user's can; an optional slice an answer added is held too.
func TestRefiledTableCannotLoosenApprovedWaits(t *testing.T) {
	sp := newSlicePlan(t)
	s := sp.s
	planner, _ := s.ledger.Get(getPlan(t, s, sp.plan).Planner)
	ph, pp, _ := strings.Cut(planner.AgentID, "/")
	h := agentHdrOn(ph, pp)
	other, _ := s.ledger.AddPlan(ledger.Plan{Title: "B", Slices: []ledger.Slice{{ID: "Q1", Title: "q"}}})
	row := func(id, extra string) string {
		return `{"id":"` + id + `","title":"T ` + id + `",` + extra + `"model":"opus"}`
	}
	waits := `"waits_for":["P1","` + other.ID + `:Q1"],"not_before":"2026-12-30","hub_runs":{"version":"v0.5.99","days":7},`
	file := func(who map[string]string, rows ...string) (int, string) {
		w := do(s, "POST", "/api/plans/"+sp.plan+"/slices", who, `{"slices":[`+strings.Join(rows, ",")+`]}`)
		return w.Code, w.Body.String()
	}
	p1 := row("P1", "")
	if c, b := file(h, p1, row("P2", waits), row("P3", waits)); c != 200 {
		t.Fatalf("first table = %d %s", c, b)
	}
	// P3 is optional in effect: approve P1 and P2 only, then an answer adds P3.
	if _, _, err := s.ledger.UpdatePlan(sp.plan, func(p *ledger.Plan) error {
		p.Slices[2].Optional = true
		p.FreezeSlices(nil, autoT0)
		p.ApplySliceChanges([]ledger.SliceChange{{Slice: "P3", Todo: "t1", At: autoT0}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, loose := range map[string]string{
		"a wait removed":   strings.Replace(waits, `"P1","`+other.ID+`:Q1"`, `"P1"`, 1),
		"the other plan":   strings.Replace(waits, `"P1",`, ``, 1),
		"an earlier date":  strings.Replace(waits, "2026-12-30", "2026-12-01", 1),
		"no date":          strings.Replace(waits, `"not_before":"2026-12-30",`, "", 1),
		"an older version": strings.Replace(waits, "v0.5.99", "v0.5.98", 1),
		"fewer days":       strings.Replace(waits, `"days":7`, `"days":3`, 1),
		"no hub_runs":      strings.Replace(waits, `"hub_runs":{"version":"v0.5.99","days":7},`, "", 1),
	} {
		for _, id := range []string{"P2", "P3"} { // P3 was added by an answer
			rows := []string{p1, row("P2", waits), row("P3", waits)}
			rows[map[string]int{"P2": 1, "P3": 2}[id]] = row(id, loose)
			c, b := file(h, rows...)
			if c != 403 || !strings.Contains(b, "waits_loosened") || !strings.Contains(b, "slice "+id) || !strings.Contains(b, "ask the user") && !strings.Contains(b, "Ask the user") {
				t.Errorf("%s on %s = %d %s", name, id, c, b)
			}
		}
	}
	// A new title is another slice.
	if c, b := file(h, p1, strings.Replace(row("P2", waits), "T P2", "Another", 1), row("P3", waits)); c != 403 || !strings.Contains(b, "title changed") {
		t.Errorf("title = %d %s", c, b)
	}
	// Adding and tightening, and the brief, model and hosts, may change.
	tight := strings.Replace(strings.Replace(waits, "2026-12-30", "2027-01-30", 1), `"days":7`, `"days":14`, 1)
	if c, b := file(h, p1, `{"id":"P2","title":"T P2",`+tight+`"model":"sonnet","hosts":["lab"],"intent":"new brief"}`, row("P3", waits), row("P9", `"waits_for":["P2"],`)); c != 200 {
		t.Errorf("tightening = %d %s", c, b)
	}
	// A slice handed off is not held any more.
	if _, err := s.ledger.Add(ledger.Entry{Host: "kube", RepoName: "proj", Branch: "feat/p2", Slice: "P2", PlanID: sp.plan, Status: ledger.Running}); err != nil {
		t.Fatal(err)
	}
	if c, b := file(h, p1, row("P2", ""), row("P3", waits), row("P9", "")); c != 200 {
		t.Errorf("a handed-off slice = %d %s", c, b)
	}
	// The user may loosen: P3 without its waits.
	if c, b := file(userHdr, p1, row("P2", ""), row("P3", ""), row("P9", "")); c != 200 {
		t.Errorf("the user = %d %s", c, b)
	}
}

// A plan approved before the waits (a table of waits_for only) is held by the same rule, and refiling it as it was works.
func TestRefiledOldTableStillWorks(t *testing.T) {
	old := ledger.Plan{ID: "pl", Slices: []ledger.Slice{{ID: "A", Title: "a"}, {ID: "B", Title: "b", WaitsFor: []string{"A"}}}}
	old.FreezeSlices(nil, autoT0)
	old.ReadyNotices = false // approved before M7
	none := func(string) bool { return false }
	same := []ledger.Slice{{ID: "A", Title: "a", Model: "x"}, {ID: "B", Title: "b", WaitsFor: []string{"A"}}}
	if got := old.LoosenedTable(same, none); len(got) != 0 {
		t.Fatalf("same table: %v", got)
	}
	loose := []ledger.Slice{{ID: "A", Title: "a"}, {ID: "B", Title: "b"}}
	if got := old.LoosenedTable(loose, none); len(got) != 1 || !strings.Contains(got[0], "no longer waits for A") {
		t.Fatalf("loosened: %v", got)
	}
}
