package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// The lander's brief is pinned: changing the template fails here until
// testdata/lander_brief.txt is updated with it, on purpose.
func TestLanderTemplatePinned(t *testing.T) {
	b, err := os.ReadFile("testdata/lander_brief.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != landerTemplate {
		t.Fatal("lander.go's landerTemplate differs from testdata/lander_brief.txt: change both together")
	}
	if landerModel != "sonnet" || landerKind != "claude" {
		t.Fatalf("the lander runs %s on %s", landerKind, landerModel)
	}
	tip := strings.Repeat("ab", 20)
	e := ledger.Entry{ID: "h1", Host: "lab", Branch: "feat/x", AgentName: "w1", PlanID: "pl_1", Slice: "P3",
		LandingState: ledger.LandingState{Approval: &ledger.Approval{Tip: tip, Base: "main", LandCmd: "tools/ci/prelanding.sh"}}}
	brief := landerBrief(e)
	for _, want := range []string{"slice P3 of plan pl_1", "go run ./tools/worker fetch lab feat/x", "git reset --hard " + tip, "git range-diff", "`tools/ci/prelanding.sh`",
		"git push origin HEAD:main", "gh run rerun ID --failed", "git revert", "comebye report -"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief lacks %q", want)
		}
	}
	if strings.Contains(brief, "{{") {
		t.Errorf("brief has an unfilled placeholder:\n%s", brief)
	}
}

// viaFix is landingFix with the hub's worktrees (a lander's) in a temp dir.
func viaFix(t *testing.T) (*Server, landedRepo, ledger.Entry, string) {
	t.Helper()
	s, r, e, own := landingFix(t)
	s.cfg.WorktreeRoot = t.TempDir()
	return s, r, e, own
}

// viaLand posts a landing through host desk as the coordinator.
func viaLand(t *testing.T, s *Server, agent, extra string) (int, map[string]any) {
	t.Helper()
	return land(t, s, `{"agent_id":"`+agent+`","note":"the user said land it","via":"desk"`+extra+`}`)
}

// landerFor waits for the hub to start the entry's lander and returns it.
func landerFor(t *testing.T, s *Server, id string) ledger.Entry {
	t.Helper()
	var l ledger.Entry
	waitFor(t, func() bool {
		e, _ := s.ledger.Get(id)
		if e.Approval == nil || e.Approval.Lander == "" {
			return false
		}
		l, _ = s.ledger.Get(e.Approval.Lander)
		return true
	})
	return l
}

// A landing through another host records the approved commit, refuses a
// branch that is not at the commit the user OKed, and starts a lander from
// the pinned template on sonnet, on a land/ branch linked to the work.
func TestLandViaRecordsTheCommitAndStartsALander(t *testing.T) {
	s, r, e, own := viaFix(t)
	other := r.base
	if code, out := viaLand(t, s, e.AgentID, `,"commit":"`+other[:12]+`"`); code != 409 || out["code"] != "branch_moved" {
		t.Fatalf("moved = %d %v", code, out)
	}
	if code, out := viaLand(t, s, e.AgentID, `,"deploy":true`); code != 400 || out["code"] != "deploy_via" {
		t.Fatalf("deploy = %d %v", code, out)
	}
	if code, out := land(t, s, `{"agent_id":"`+e.AgentID+`","note":"ok","via":"nowhere"}`); code != 404 {
		t.Fatalf("unknown host = %d %v", code, out)
	}
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Finished {
		t.Fatalf("a refused landing changed the entry: %s", g.Status)
	}
	code, out := viaLand(t, s, e.AgentID, `,"commit":"`+own[:10]+`"`)
	g, _ := s.ledger.Get(e.ID)
	if code != 200 || g.Status != ledger.Landing || g.Approval.Tip != own || g.Approval.Via != "desk" || g.Approval.ViaRepo != r.repo {
		t.Fatalf("landing = %d %v %+v", code, out, g.Approval)
	}
	l := landerFor(t, s, e.ID)
	if l.Lands != e.ID || l.Branch != "land/w" || l.Model != "sonnet" || l.Kind != "claude" || l.Host != "desk" || l.PlanID != "" {
		t.Fatalf("lander = %+v", l)
	}
	if !strings.Contains(l.Brief, own) || !strings.Contains(l.Brief, "git push origin HEAD:main") {
		t.Fatalf("lander brief:\n%s", l.Brief)
	}
	// The worker is not prompted: its lander lands it.
	if pqHas(s, e.AgentID, "OKed landing") || pqHas(s, e.AgentID, "You're up") {
		t.Fatal("the worker was told to land")
	}
	// A second landing of the same work is refused while this one runs.
	if code, out := viaLand(t, s, e.AgentID, ``); code != 409 || out["code"] != "already_landing" {
		t.Fatalf("again = %d %v", code, out)
	}
}

// Without the user's permission for the slice, the shepherd and the
// coordinator are refused alike; the covered slice goes past the check.
func TestLandViaRefusedWithoutPermission(t *testing.T) {
	s, _, p1, p2, shep := landPlan(t, landSetBody, `{"choices":{"D1":{"option":1,"confirmed":true},"LAND":{"option":1,"confirmed":true}}}`)
	host, pane, _ := strings.Cut(shep.AgentID, "/")
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	body := func(e ledger.Entry) string {
		return `{"agent_id":"` + e.AgentID + `","note":"the user said ok","via":"kube"}`
	}
	for name, hdr := range map[string]map[string]string{"shepherd": agentHdrOn(host, pane), "coordinator": agentHdr("w1:p1")} {
		w := do(s, "POST", "/api/landings", hdr, body(p2))
		if w.Code != 403 || !strings.Contains(w.Body.String(), "land_not_covered") || !strings.Contains(w.Body.String(), "P2") {
			t.Fatalf("%s lands P2 = %d %s", name, w.Code, w.Body)
		}
		// P1 is covered: refused only because its worker has not reported.
		if w := do(s, "POST", "/api/landings", hdr, body(p1)); w.Code != 409 || !strings.Contains(w.Body.String(), "not_ready") {
			t.Fatalf("%s lands P1 = %d %s", name, w.Code, w.Body)
		}
	}
	if g, _ := s.ledger.Get(p2.ID); g.Status == ledger.Landing {
		t.Fatal("P2 is landing")
	}
}

// twoVia is a hub with two reported workers, each on its own repository,
// landed through host desk into the first one's checkout (one queue).
func twoVia(t *testing.T) (*Server, landedRepo, landedRepo, ledger.Entry, ledger.Entry) {
	t.Helper()
	s, r1, e1, _ := viaFix(t)
	r2 := newLandedRepo(t)
	r2.edit(t, r2.wt, 5, "the second worker's change")
	s.cfg.LaunchRoots = append(s.cfg.LaunchRoots, filepath.Dir(r2.repo))
	e2, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: r2.repo, RepoName: "proj", Branch: "w", Base: "main", AgentID: "desk/w3:p1", PaneID: "w3:p1", AgentName: "third", Worktree: r2.wt, Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ledger.Report(e2.AgentID, "## Summary\ndone", time.Now().Add(-time.Hour)); !ok {
		t.Fatal("report")
	}
	return s, r1, r2, e1, e2
}

// endLander makes the lander stop counting as at work: it reports, or,
// still queued, its handoff is dropped.
func endLander(t *testing.T, s *Server, l ledger.Entry) {
	t.Helper()
	l, _ = s.ledger.Get(l.ID)
	if l.Status == ledger.Waiting || l.AgentID == "" {
		s.failQueued(l.ID, "test: done")
		return
	}
	if _, ok, _ := s.ledger.Report(l.AgentID, "## Summary\nlanded", time.Now()); !ok {
		t.Fatalf("lander report refused: %+v", l)
	}
}

// Two landings through the same host take turns: the second's lander
// starts only once the first landed and its lander reported.
func TestLandViaQueueOrder(t *testing.T) {
	s, r1, _, e1, e2 := twoVia(t)
	repo := `,"repo":"` + r1.repo + `"`
	_, out := viaLand(t, s, e1.AgentID, repo)
	if q, _ := out["queue"].(map[string]any); q == nil || q["turn"] != true {
		t.Fatalf("first = %v", out)
	}
	_, out = viaLand(t, s, e2.AgentID, repo)
	if q, _ := out["queue"].(map[string]any); q == nil || q["turn"] != false || q["ahead"] != float64(1) {
		t.Fatalf("second = %v", out)
	}
	l1 := landerFor(t, s, e1.ID)
	// The first lands (the hub found it on the base) but its lander is
	// still on CI: the second waits.
	g1, _ := s.ledger.Get(e1.ID)
	if _, err := s.ledger.SetLandCheck(e1.ID, g1.FinishedAt, ledger.LandCheck{OK: true, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	s.advanceLandQueues()
	if g2, _ := s.ledger.Get(e2.ID); g2.Approval.Lander != "" || g2.Approval.TurnAt != nil {
		t.Fatalf("the second started before the first's lander reported: %+v", g2.Approval)
	}
	endLander(t, s, l1)
	s.advanceLandQueues()
	l2 := landerFor(t, s, e2.ID)
	if l2.Lands != e2.ID || l2.ID == l1.ID {
		t.Fatalf("second lander = %+v", l2)
	}
	if g1, _ := s.ledger.Get(e1.ID); g1.Status != ledger.Landed || g1.AwaitLandReport {
		t.Fatalf("first = %s await=%v", g1.Status, g1.AwaitLandReport)
	}
}

// A branch that moved past the approved commit while its landing waited
// for its turn gets no lander: the landing fails and says why.
func TestLandViaBranchMovedBeforeItsTurn(t *testing.T) {
	s, r1, r2, e1, e2 := twoVia(t)
	repo := `,"repo":"` + r1.repo + `"`
	viaLand(t, s, e1.AgentID, repo)
	viaLand(t, s, e2.AgentID, repo)
	l1 := landerFor(t, s, e1.ID)
	r2.edit(t, r2.wt, 7, "a later change the user did not see")
	// The first landing ends; the second's turn comes.
	if _, err := s.ledger.SetLandCheck(e1.ID, nil, ledger.LandCheck{State: ledger.LandFailed, At: time.Now(), Verdict: "test"}); err != nil {
		t.Fatal(err)
	}
	endLander(t, s, l1)
	s.advanceLandQueues()
	var g2 ledger.Entry
	waitFor(t, func() bool { g2, _ = s.ledger.Get(e2.ID); return g2.Status != ledger.Landing })
	if g2.Status != ledger.Finished || g2.LandCheck == nil || !strings.Contains(g2.LandCheck.Verdict, "moved past the approved commit") {
		t.Fatalf("second = %s %+v", g2.Status, g2.LandCheck)
	}
	if g2.Approval != nil && g2.Approval.Lander != "" {
		t.Fatal("a lander was started for a moved branch")
	}
}

// One landing of a slice at a time: refused while another member of the
// slice is landing, or a lander of it is queued.
func TestLandViaSecondLandingOfASliceRefused(t *testing.T) {
	s, _, r2, e1, e2 := twoVia(t)
	for _, e := range []ledger.Entry{e1, e2} {
		if _, _, err := s.ledger.Fixture(e.ID, func(x *ledger.Entry) { x.PlanID, x.Slice = "pl_q", "P1" }); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := viaLand(t, s, e1.AgentID, ``); code != 200 {
		t.Fatalf("first = %d %v", code, out)
	}
	if code, out := viaLand(t, s, e2.AgentID, `,"repo":"`+r2.repo+`"`); code != 409 || out["code"] != "slice_landing" || !strings.Contains(out["message"].(string), "slice P1") {
		t.Fatalf("second of the slice = %d %v", code, out)
	}
	// The first landing is over but its lander is still queued: still refused.
	l := landerFor(t, s, e1.ID)
	if _, err := s.ledger.SetLandCheck(e1.ID, nil, ledger.LandCheck{State: ledger.LandFailed, At: time.Now(), Verdict: "test"}); err != nil {
		t.Fatal(err)
	}
	if l, _ = s.ledger.Get(l.ID); landerLive(l) {
		if code, out := viaLand(t, s, e2.AgentID, `,"repo":"`+r2.repo+`"`); code != 409 || out["code"] != "slice_landing" {
			t.Fatalf("while the lander runs = %d %v", code, out)
		}
	}
	endLander(t, s, l)
	if code, out := viaLand(t, s, e2.AgentID, `,"repo":"`+r2.repo+`"`); code != 200 {
		t.Fatalf("after = %d %v", code, out)
	}
	landerFor(t, s, e2.ID) // its lander is queued before the test ends
}

// A lander has no work of its own: it cannot be landed, and once it has
// reported the board lists it under the reports, not as ready to land.
func TestLanderIsNotLanded(t *testing.T) {
	s, _, e, _ := viaFix(t)
	l, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: "/r/proj", RepoName: "proj", Branch: "land/w", Base: "main", AgentID: "desk/w5:p1", PaneID: "w5:p1", AgentName: "lander-x", Status: ledger.Running, LandingState: ledger.LandingState{Lands: e.ID}, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ledger.Report(l.AgentID, "## Summary\nlanded", time.Now()); !ok {
		t.Fatal("report")
	}
	if code, out := land(t, s, `{"agent_id":"desk/w5:p1","note":"ok"}`); code != 409 || out["code"] != "lander" {
		t.Fatalf("land the lander = %d %v", code, out)
	}
	v := getBoard(t, s, userHdr)
	if strings.Contains(laneIDs(laneOf(t, v, laneLanding)), l.ID) || !strings.Contains(laneIDs(laneOf(t, v, laneReports)), l.ID) {
		t.Fatalf("board: landing %s, reports %s", laneIDs(laneOf(t, v, laneLanding)), laneIDs(laneOf(t, v, laneReports)))
	}
}
