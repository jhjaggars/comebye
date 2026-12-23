package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// phaseIs checks what the plan reads now.
func (r *goneRig) phaseIs(want string) {
	r.t.Helper()
	if got := r.s.planViewOf(r.get()).Phase; got != want {
		r.t.Fatalf("phase = %q, want %q", got, want)
	}
}

// stoppedAfterANote: the worker posted a progress note and went idle, so the
// hub is giving it its quiet time.
func (r *goneRig) stoppedAfterANote() {
	at := autoT0
	r.s.ledger.Fixture(r.worker.ID, func(e *ledger.Entry) {
		e.Status, e.SawWorking, e.IdleAt = ledger.Running, true, &at
		e.Progress = &ledger.Progress{Text: "running the tests", At: at}
	})
}

// A worker that stopped mid-task and whose pane was closed: the hub finishes
// it, but it never reported.
func TestPlanNotBuiltWhenAWaitedForWorkerIsClosed(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.stoppedAfterANote()
	r.alive(true, false)
	r.step(31, 34, 37, 40)
	if e, _ := r.s.ledger.Get(r.worker.ID); e.Status != ledger.Finished {
		t.Fatalf("status = %s", e.Status)
	}
	r.phaseIs(phaseBuilding)
}

// A worker whose last reply the hub took counts while its agent is there, and
// no longer once the hub finds it gone.
func TestPlanNotBuiltWhenATakenReplyWorkerIsGone(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	at := autoT0
	r.s.ledger.Fixture(r.worker.ID, func(e *ledger.Entry) {
		e.Status, e.FinishedAt, e.FinalReport, e.ReportAt = ledger.Finished, &at, "my last reply", &at
	})
	r.step(0, 3, 6, 9)
	r.phaseIs(phaseBuilt)
	r.alive(true, false)
	r.step(12, 15, 18, 21)
	r.phaseIs(phaseBuilding)
}

// A fresh worker takes over a slice whose first worker had reported: the plan
// is building until the fresh one reports.
func TestPlanNotBuiltWhileAFreshWorkerRuns(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.reported()
	r.phaseIs(phaseBuilt)
	_, err := r.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/p1-again", PlanID: r.plan, Slice: "P1", AgentID: "desk/w7:p1", PaneID: "w7:p1", Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	r.phaseIs(phaseBuilding)
}

// report is the worker's own `comebye report`, min minutes after the start.
func (r *goneRig) report(agent string, min int) {
	r.t.Helper()
	if _, ok, err := r.s.ledger.Report(agent, "## Summary\ndone", autoT0.Add(time.Duration(min)*time.Minute)); !ok || err != nil {
		r.t.Fatal(ok, err)
	}
}

// observe moves the ledger on with the worker in this state.
func (r *goneRig) observe(min int, status herdr.AgentStatus) {
	r.s.ledger.Observe([]herdr.AgentInfo{rAgent("w9:p1", "w1", status, autoT0)}, autoT0.Add(time.Duration(min)*time.Minute))
}

// restart is the hub starting again: the ledger read from disk, the gone
// counts forgotten.
func (r *goneRig) restartHub() {
	r.t.Helper()
	l, err := ledger.Open(r.s.cfg.StateDir + "/ledger.json")
	if err != nil {
		r.t.Fatal(err)
	}
	r.s.ledger = l
	r.s.gone.mu.Lock()
	r.s.gone.m = nil
	r.s.gone.mu.Unlock()
}

func (r *goneRig) slice(want string) sliceView {
	r.t.Helper()
	v := r.s.planViewOf(r.get()).Slices[0]
	if v.State != want {
		r.t.Fatalf("slice P1 = %s, want %s", v.State, want)
	}
	return v
}

func TestPlanBuildingFromAGoneWorkerUntilAFreshOneReports(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.alive(true, false) // closed while running: no report
	r.step(0, 3, 6, 9)
	r.phaseIs(phaseBuilding)
	fresh, err := r.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/p1-again", PlanID: r.plan, Slice: "P1", AgentID: "desk/w7:p1", PaneID: "w7:p1", Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	r.phaseIs(phaseBuilding)
	r.report(fresh.AgentID, 12)
	r.phaseIs(phaseBuilt)
	r.slice(ledger.SliceReported)
}

func TestPlanStaysBuiltWhenAReportedWorkerIsGone(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.report(rigWorker, 1)
	r.alive(true, false)
	r.step(2, 5, 8, 11)
	r.restartHub()
	r.step(20, 23, 26, 29)
	r.phaseIs(phaseBuilt)
	if r.said("the worker of slice") != 0 {
		t.Fatalf("told: %q", r.ownerSaid)
	}
}

// A taken reply counts while the worker is there; gone, the slice reads
// handed off with no worker, also after a restart.
func TestPlanGoneTakenReplyAcrossARestart(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.observe(1, herdr.StatusWorking)
	r.observe(2, herdr.StatusIdle)
	r.phaseIs(phaseBuilt)
	r.alive(true, false)
	r.step(3, 6, 9, 12)
	r.restartHub()
	r.phaseIs(phaseBuilding)
	if v := r.slice(ledger.SliceHandedOff); !v.WorkerGone {
		t.Fatal("not marked as having no worker")
	}
	r.step(20, 23, 26, 29)
	r.phaseIs(phaseBuilding)
	if n := r.said("the worker of slice P1"); n != 1 {
		t.Fatalf("told %d times: %q", n, r.ownerSaid)
	}
}

// The owner cannot be told yet (no agent takes the notice): the plan reads
// building all the same.
func TestPlanBuildingBeforeTheOwnerIsTold(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.observe(1, herdr.StatusWorking)
	r.observe(2, herdr.StatusIdle)
	r.s.gone.notify = func(context.Context, herdr.AgentInfo, string) error { return errors.New("busy") }
	r.alive(true, false)
	r.step(3, 6, 9, 12)
	if len(r.get().GoneTold) != 0 {
		t.Fatal("told after all")
	}
	r.phaseIs(phaseBuilding)
}

func TestPlanSentBackWorkerHasNotReported(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.report(rigWorker, 1)
	r.observe(2, herdr.StatusIdle)
	r.phaseIs(phaseBuilt)
	r.observe(20, herdr.StatusWorking)
	r.phaseIs(phaseBuilding)
	r.report(rigWorker, 30)
	r.phaseIs(phaseBuilt)
	// Sent back again, it stops without a report: still there, its turn is
	// taken as before; gone, it has not reported this round, and as it
	// reported once nobody is sent a new notice.
	r.observe(31, herdr.StatusIdle)
	r.observe(40, herdr.StatusWorking)
	r.observe(41, herdr.StatusIdle)
	r.phaseIs(phaseBuilt)
	r.alive(true, false)
	r.step(42, 45, 48, 51)
	r.phaseIs(phaseBuilding)
	if r.said("the worker of slice") != 0 {
		t.Fatalf("told: %q", r.ownerSaid)
	}
}

// A sent-back worker that posted a note, stopped and was closed.
func TestPlanSentBackThenClosedInItsQuietTime(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.report(rigWorker, 1)
	r.observe(2, herdr.StatusIdle)
	r.observe(10, herdr.StatusWorking)
	r.s.ledger.Note(rigWorker, "fixing it", "", autoT0.Add(11*time.Minute))
	r.observe(12, herdr.StatusIdle)
	r.alive(true, false)
	r.step(43, 46, 49, 52)
	if e, _ := r.s.ledger.Get(r.worker.ID); e.Status != ledger.Finished {
		t.Fatalf("status = %s", e.Status)
	}
	r.phaseIs(phaseBuilding)
}

func TestPlanLandedSliceStaysCountedWithAFreshWorker(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.landSlice(r.worker.ID, ledger.CISuccess)
	if _, err := r.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/p1-more", PlanID: r.plan, Slice: "P1", AgentID: "desk/w7:p1", PaneID: "w7:p1", Status: ledger.Running}); err != nil {
		t.Fatal(err)
	}
	r.phaseIs(phaseBuilt)
	r.slice(ledger.SliceLanded)
}

// A queued or failed replacement has no worker: the one before it stands. A
// removed one that never reported had one.
func TestPlanReplacements(t *testing.T) {
	for _, c := range []struct {
		status ledger.Status
		want   string
	}{{ledger.Waiting, phaseBuilt}, {ledger.Failed, phaseBuilt}, {ledger.Removed, phaseBuilding}} {
		r := newGoneRig(t)
		r.second()
		r.report(rigWorker, 1)
		e, err := r.s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/p1-again", PlanID: r.plan, Slice: "P1", Status: ledger.Running})
		if err != nil {
			t.Fatal(err)
		}
		r.s.ledger.Fixture(e.ID, func(e *ledger.Entry) { e.Status = c.status })
		r.phaseIs(c.want)
	}
}

func TestPlanDroppedSliceNeedsNoReport(t *testing.T) {
	r := newGoneRig(t)
	r.second()
	r.alive(true, false)
	r.step(0, 3, 6, 9)
	r.phaseIs(phaseBuilding)
	r.update(func(p *ledger.Plan) { p.Approved = []string{"P2"} })
	r.phaseIs(phaseBuilt)
}
