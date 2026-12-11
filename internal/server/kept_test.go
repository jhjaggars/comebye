package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/park"
)

// unmarkOf posts the user's unmark (the review's Keep).
func unmarkOf(t *testing.T, s *Server, id string) {
	t.Helper()
	w := do(s, "POST", "/api/marks/clear", userHdr, `{"agent_id":"`+id+`"}`)
	var r struct {
		Cleared bool         `json:"cleared"`
		Kept    *ledger.Kept `json:"kept"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &r) != nil || !r.Cleared || r.Kept == nil || r.Kept.By != "me@example.com" {
		t.Fatalf("unmark = %d %s", w.Code, w.Body)
	}
}

// Issue #154: an unmark keeps. Marked by a sweep, kept by the user, it is not
// marked by the next sweeps; once it has worked and is idle again, it is a
// candidate as before.
func TestSweepHonoursKeep(t *testing.T) {
	f := newSweepFix(t)
	id := f.ids["merged"]
	e, _ := f.s.ledger.ByAgent(id)
	fin := time.Now().Add(-time.Hour)
	f.s.ledger.Update(e.ID, func(x *ledger.Entry) {
		x.FinishedAt, x.FinalReport, x.ReportSource, x.ReportAt = &fin, "done", "explicit", &fin
	})
	if cl, why := classOf(sweepOf(t, f.s, `{}`), id); cl != SweepReady {
		t.Fatalf("first sweep: %s %q", cl, why)
	}
	f.s.asking.Wait()
	unmarkOf(t, f.s, id)
	if st := statusOf(f.s, id); st != ledger.Finished {
		t.Fatalf("after keep: %s", st)
	}
	for i := 0; i < 2; i++ {
		if cl, why := classOf(sweepOf(t, f.s, `{}`), id); cl != SweepSkip || !strings.Contains(why, "kept by me@example.com") {
			t.Fatalf("sweep %d after keep: %s %q", i+2, cl, why)
		}
		if st := statusOf(f.s, id); st != ledger.Finished {
			t.Fatalf("sweep %d marked it: %s", i+2, st)
		}
	}
	// Its next round of work: a prompt sets it working, it reports, and it
	// is idle again.
	agents := f.s.fleet.Agents()
	for _, st := range []herdr.AgentStatus{herdr.StatusWorking, herdr.StatusIdle} {
		for i := range agents {
			if agents[i].ID == id {
				agents[i].Status = st
			}
		}
		f.s.ledger.Observe(agents, time.Now())
		if st == herdr.StatusWorking {
			if k := f.s.ledger.KeptOf(id); k == nil || !k.Worked {
				t.Fatalf("working: %+v", k)
			}
			f.s.ledger.Report(id, "did one more thing", time.Now())
		}
	}
	if k := f.s.ledger.KeptOf(id); k != nil {
		t.Fatalf("still kept after its work: %+v", k)
	}
	if cl, why := classOf(sweepOf(t, f.s, `{}`), id); cl != SweepReady {
		t.Fatalf("after work: %s %q", cl, why)
	}
}

// An agent with no handoff that the user kept is skipped too.
func TestSweepSkipsAKeptAdHocAgent(t *testing.T) {
	f := newSweepFix(t)
	long := time.Now().Add(-2 * time.Hour)
	a := herdr.AgentInfo{ID: "desk/w9:p1", Host: "desk", Name: "byhand", PaneID: "w9:p1", Status: herdr.StatusIdle, StatusSince: &long,
		Worktree: &herdr.WorktreeInfo{RepoName: "proj", CheckoutPath: "/wt/byhand", IsLinked: true, Branch: "byhand"}}
	f.s.ledger.SetMark(ledger.Mark{AgentID: a.ID, Name: a.Name, By: "hub"})
	if ok, err := f.s.ledger.KeepMark(a.ID, ledger.Kept{By: "the user"}); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	cands, skipped := f.s.sweepCandidates([]herdr.AgentInfo{a}, defaultSweepIdle, "", time.Now())
	if hasCand(cands, a.ID) {
		t.Fatal("a kept agent is a candidate")
	}
	found := false
	for _, it := range skipped {
		found = found || (it.ID == a.ID && strings.Contains(it.Reason, "kept by the user"))
	}
	if !found {
		t.Fatalf("skipped = %+v", skipped)
	}
}

// The auto clean-up does not mark a kept landed entry.
func TestAutoCleanupHonoursKeep(t *testing.T) {
	s, _, e := landedGreen(t)
	if _, _, err := s.ledger.Update(e.ID, func(x *ledger.Entry) { x.Kept = &ledger.Kept{By: "the user", At: time.Now()} }); err != nil {
		t.Fatal(err)
	}
	e, _ = s.ledger.Get(e.ID)
	s.autoCleanOne(e)
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Landed || g.Mark != nil {
		t.Fatalf("kept, it was marked: %s", g.Status)
	}
}

// The archive neither archives kept work nor, on its daily proof, takes kept
// archived work out to mark it.
func TestArchiveHonoursKeep(t *testing.T) {
	fin := time.Now().Add(-30 * day)
	e := ledger.Entry{Status: ledger.Finished, FinishedAt: &fin, Worktree: "/wt", Kept: &ledger.Kept{By: "the user", At: time.Now()}}
	if why := archiveBlock(e, archiveFacts{knownHost: true}, time.Now(), 7*day, 3*day); !strings.Contains(why, "kept by the user") {
		t.Fatalf("archive block = %q", why)
	}
	r := newArchiveRig(t, "feat/landed")
	e = r.add(t, ledger.Entry{Branch: "feat/landed", AgentID: "desk/w9:p1", AgentName: "landed", Status: ledger.Finished, FinishedAt: &fin, FinalReport: "r"})
	if _, err := r.s.archiveOne(context.Background(), e, nil, AutoCreator, "idle", true); err != nil {
		t.Fatal(err)
	}
	git(t, r.repo, "merge", "-q", "--no-edit", "feat/landed")
	git(t, r.repo, "update-ref", "refs/remotes/origin/main", "main")
	git(t, r.repo, "update-ref", "refs/remotes/origin/feat/landed", "feat/landed")
	r.s.ledger.Update(e.ID, func(x *ledger.Entry) { x.Kept = &ledger.Kept{By: "the user", At: time.Now()} })
	r.s.ledger.UpdateArchive(e.ID, func(a *ledger.Archival) { a.CheckedAt = nil })
	r.s.archiveRecheckAll(context.Background(), time.Now())
	if g, _ := r.s.ledger.Get(e.ID); g.Status != ledger.Archived || g.Mark != nil {
		t.Fatalf("kept, it left the archive: %s %+v", g.Status, g.Mark)
	}
}

// Park retention does not propose a parked agent the user kept.
func TestParkRetentionHonoursKeep(t *testing.T) {
	r, _ := newPQRig(t)
	r.s.cfg.ParkRetention = 14 * 24 * time.Hour
	now := time.Now()
	if err := r.s.parkStore().Add(park.Record{ID: "pk_kept000001", Name: "kept", Kind: "claude", Host: "desk", PaneID: "w5:p1", Worktree: "/wt/kept", ParkedAt: now.Add(-20 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	r.s.ledger.SetMark(ledger.Mark{AgentID: "desk/pk_kept000001", Name: "kept", By: "hub"})
	r.s.ledger.KeepMark("desk/pk_kept000001", ledger.Kept{By: "the user"})
	if n := r.s.parkRetentionStep(now); n != 0 || len(r.s.ledger.Marks()) != 0 {
		t.Fatalf("proposed a kept agent: %d", n)
	}
}
