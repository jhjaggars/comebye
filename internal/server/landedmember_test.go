package server

// A plan whose landed member's session was cleaned up, through two servers: a
// worker on a peer, landed by a lander on the hub, then marked and removed by
// the sweep. The worker never reports again, so nothing sets its FinishedAt.

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

func TestLandedAndSweptMemberKeepsThePlanAlive(t *testing.T) {
	h := newTwoHosts(t, nil, []string{"w5:p1"})
	// The peer closes the session itself when the sweep removes it.
	pfh, pc := startFakeLaunchHerdr(t)
	var wts []map[string]any
	wh := worktreeHook(t, &wts, nil)
	pfh.set(func(f *fakeLaunchHerdr) {
		f.hook = func(method string, m map[string]any) (any, *herdr.Error, bool) {
			if method == "workspace.list" {
				return map[string]any{"type": "workspace_list", "workspaces": []any{}}, nil, true
			}
			return wh(method, m)
		}
	})
	h.peer.client, h.peer.drivers = pc, driver.NewSet(driver.NewHerdr(pc))
	s := h.s
	s.cfg.WorktreeRoot = t.TempDir()
	pu := &pushed{}
	s.planPush = pu.fn

	p, err := s.ledger.AddPlan(ledger.Plan{Title: "Two slices", Size: 2, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	table, err := ledger.CleanSlices([]ledger.Slice{{ID: "P1", Title: "The store"}, {ID: "P2", Title: "The card", WaitsFor: []string{"P1"}}})
	if err != nil {
		t.Fatal(err)
	}
	shep, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "shepherd/" + p.ID, AgentID: "desk/w5:p1", PaneID: "w5:p1", AgentName: "shep", Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
		q.Slices, q.Shepherd = table, shep.ID
		q.FreezeSlices(nil, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The worker on the peer builds P1 and reports; the user OKs the landing.
	w := h.worker("kube", "w2:p1", "w", func(e *ledger.Entry) { e.PlanID, e.Slice = p.ID, "P1" })
	h.r.edit(t, h.r.wt, 3, "the worker's change")
	h.report(w, "## Summary\ndone", time.Hour)
	if code, out := land(t, s, `{"agent_id":"`+w.AgentID+`","note":"the user said land it","via":"desk","repo":"`+h.r.repo+`"}`); code != 200 {
		t.Fatalf("land = %d %v", code, out)
	}
	lander := landerFor(t, s, w.ID)

	// The lander lands it from a clone of its own, rebased on a newer main.
	dir := t.TempDir()
	clone := filepath.Join(dir, "lander")
	git(t, dir, "clone", "-q", h.r.origin, clone)
	h.r.edit(t, clone, 30, "someone else's change")
	git(t, clone, "fetch", "-q", h.r.repo, "w")
	git(t, clone, "cherry-pick", "FETCH_HEAD")
	git(t, clone, "push", "-q", "origin", "HEAD:main")
	git(t, h.r.repo, "fetch", "-q", "origin") // the peer's own next fetch (it fetches at most once a minute)
	g := h.recheck(w)
	if g.Status != ledger.Landed || g.FinishedAt != nil {
		t.Fatalf("after the lander: %s, finished %v: %+v", g.Status, g.FinishedAt, g.LandCheck)
	}
	endLander(t, s, waitEntry(t, s, lander.ID, func(e ledger.Entry) bool { return e.AgentID != "" }))

	// The sweep marks the landed work and removes the session.
	s.sweeps = openSweepLoop("", true)
	if !s.sweepLoopStep(context.Background(), time.Now()) {
		t.Fatal("no sweep ran")
	}
	if g = h.get(w); g.Status != ledger.ReadyToRemove {
		t.Fatalf("not marked: %s", g.Status)
	}
	s.evalPlans()
	if o := ledger.MemberOutcome(g); o != ledger.MemberOK {
		t.Fatalf("marked member is %s", o)
	}
	if done := s.sweepCleanStep(context.Background(), time.Now().Add(2*time.Hour), true); len(done) != 1 {
		t.Fatalf("swept %+v, entry %s", done, h.get(w).Status)
	}
	g = h.get(w)
	if g.Status != ledger.Removed || g.FinishedAt != nil || g.AutoRemoved == nil {
		t.Fatalf("removed = %s finished %v auto %+v", g.Status, g.FinishedAt, g.AutoRemoved)
	}

	s.evalPlans()
	q := getPlan(t, s, p.ID)
	v := s.planViewOf(q)
	if q.Outcome != "" || v.State != ledger.PlanOpen || v.Done != 1 || len(pu.get()) != 0 {
		t.Fatalf("after the removal: outcome %q, done %d, pushes %v", q.Outcome, v.Done, pu.get())
	}
	if st := viewStates(v); st != "P1=landed P2=ready" {
		t.Fatalf("slices = %s", st)
	}

	// A step queued now, after the removed worker's: it starts.
	resp := do(s, "POST", "/api/handoffs", agentHdr("w5:p1"), fmt.Sprintf(
		`{"host":"desk","repo":%q,"branch":"feat/p2","brief":"b","plan":%q,"slice":"P2","after":[%q]}`, h.r.repo, p.ID, w.ID))
	if resp.Code != 200 {
		t.Fatalf("queue P2 = %d %s", resp.Code, resp.Body)
	}
	var second ledger.Entry
	waitFor(t, func() bool {
		s.releaseQueued()
		for _, e := range s.ledger.Members(p.ID) {
			if e.Branch == "feat/p2" {
				second = e
			}
		}
		return second.Status == ledger.Running || second.Status == ledger.Failed
	})
	if second.Status != ledger.Running {
		t.Fatalf("the next step: %s %s", second.Status, second.Error)
	}

	// The shepherd asks about landing, and the user's answer is recorded.
	it := todoOf(t, do(s, "POST", "/api/todos", agentHdr("w5:p1"),
		`{"question":"Land P2?","options":[{"label":"Land it","lands":["P2"]},{"label":"Not yet"}]}`).Body.Bytes())
	if resp := do(s, "POST", "/api/todos/"+it.ID+"/answer", userHdr, `{"choice":[1]}`); resp.Code != 200 {
		t.Fatalf("answer = %d %s", resp.Code, resp.Body)
	}
	if perms := getPlan(t, s, p.ID).LandPerms; len(perms) != 1 || strings.Join(perms[0].Slices, ",") != "P2" {
		t.Fatalf("landing permissions = %+v", perms)
	}

	// The last slice lands: the plan is done, and the user is told once.
	if _, _, err := s.ledger.Fixture(second.ID, func(e *ledger.Entry) {
		e.Status, e.LandCheck = ledger.Landed, &ledger.LandCheck{At: time.Now(), OK: true, State: ledger.LandLanded}
	}); err != nil {
		t.Fatal(err)
	}
	s.evalPlans()
	s.evalPlans()
	got := pu.get()
	if q := getPlan(t, s, p.ID); q.Outcome != ledger.PlanDone || len(got) != 1 || got[0][1] != "Plan done: Two slices" {
		t.Fatalf("outcome %q, pushes %v", q.Outcome, got)
	}
}

func viewStates(v planView) string {
	var out []string
	for _, sl := range v.Slices {
		out = append(out, sl.ID+"="+sl.State)
	}
	return strings.Join(out, " ")
}

// What the automatic removal records as how the work is in the base
// (inBaseHow) is read by the ledger as proof, or not.
func TestRemovalProofTexts(t *testing.T) {
	origin := func(o originCheck) *worktreeChecks {
		o.Ref = "origin/main"
		return &worktreeChecks{Exists: true, Origin: &o}
	}
	landed := origin(originCheck{})
	landed.Landed = []landedCommit{{SHA: "a1", As: "b2"}}
	for _, c := range []struct {
		checks *worktreeChecks
		proof  bool
	}{
		{landed, true},
		{origin(originCheck{Unmerged: 2, MergedPR: 7}), true},
		{origin(originCheck{Unmerged: 1, Rebased: rebasedSentence([]landedCommit{{SHA: "a1", As: "b2"}}, "origin/main")}), true},
		{&worktreeChecks{Gone: true, Records: []string{"w"}, GoneInOrigin: "origin/main"}, true},
		{origin(originCheck{}), false},       // no commits beyond the base
		{&worktreeChecks{Gone: true}, false}, // already removed, nothing recorded
		{origin(originCheck{Unmerged: 1}), false},
	} {
		how := inBaseHow(c.checks)
		e := ledger.Entry{Status: ledger.Removed}
		e.AutoRemoved = &ledger.AutoRemoval{At: time.Now(), Landed: how}
		if got := ledger.InBase(e); got != c.proof {
			t.Errorf("%q: proof %v, want %v", how, got, c.proof)
		}
	}
}
