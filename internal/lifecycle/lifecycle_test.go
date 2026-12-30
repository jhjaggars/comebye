package lifecycle

import (
	"math/rand"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// randFacts draws facts at any stage: every combination, sensible or not.
func randFacts(r *rand.Rand, now time.Time) Facts {
	one := func(n int) bool { return r.Intn(n) == 0 }
	ago := func(max time.Duration) time.Time { return now.Add(-time.Duration(r.Int63n(int64(max)))) }
	agoP := func(max time.Duration) *time.Time {
		if one(3) {
			return nil
		}
		t := ago(max)
		return &t
	}
	n := func(lo, hi int) int { return lo + r.Intn(hi-lo+1) }
	statuses := []herdr.AgentStatus{herdr.StatusIdle, herdr.StatusDone, herdr.StatusWorking, herdr.StatusBlocked, herdr.StatusUnknown}
	f := Facts{Stage: Stages[r.Intn(len(Stages))], HoldUnknown: one(10), KnownHost: !one(8), Pinned: one(10), PlanWaiting: one(10)}
	if one(4) {
		f.Hold = "held: something"
	}
	f.Agent = Agent{Present: !one(4), Status: statuses[r.Intn(len(statuses))], Since: agoP(72 * time.Hour), Coordinator: one(10),
		Named: !one(8), Parkable: !one(8), OwnTree: !one(6), ChatHelper: one(8), Typing: one(10), Streamed: one(8)}
	if !f.Agent.Present {
		f.Agent = Agent{Coordinator: f.Agent.Coordinator}
	}
	st := []ledger.Status{ledger.Running, ledger.Finished, ledger.Landed, ledger.ReadyToRemove, ledger.Removed}
	e := ledger.Entry{ID: []string{"h1", ""}[r.Intn(2)], AgentID: "a1", Worktree: []string{"/w", ""}[r.Intn(2)], Status: st[r.Intn(len(st))],
		CreatedAt: ago(10 * 24 * time.Hour), RoundState: ledger.RoundState{
			FinishedAt:   agoP(10 * 24 * time.Hour),
			ReportAt:     agoP(10 * 24 * time.Hour),
			ReportSource: []string{"explicit", "idle"}[r.Intn(2)],
			FinalReport:  []string{"", "r"}[r.Intn(2)],
		},
		LandingState: ledger.LandingState{AwaitLandReport: one(5)},
		Purpose:      []string{"", "research"}[r.Intn(2)]}
	e.LandCheck = &ledger.LandCheck{At: ago(8 * time.Hour), OK: !one(4), CI: &ledger.CI{State: ledger.CISuccess}}
	if one(3) {
		e.LandCheck.Landed = []string{"abc"}
	}
	if !one(3) {
		e.Mark = &ledger.Mark{At: ago(4 * 24 * time.Hour), Discard: one(8)}
		if !one(4) {
			states := []string{ledger.AskSafe, ledger.AskUnsafe, ledger.AskAsking, ledger.AskNoAnswer}
			e.Mark.Ask = &ledger.Ask{State: states[r.Intn(len(states))], At: ago(4 * 24 * time.Hour)}
			if one(6) {
				e.Mark.Ask.ReaskedAt = agoP(time.Hour)
			}
		}
	}
	f.Entry = e
	rg := !one(3)
	f.Tree = Tree{Checked: !one(5), Exists: !one(5), Primary: one(15), Gone: one(3), Records: n(0, 2), GoneInOrigin: one(2), RepoMissing: one(6),
		InProgress: []string{"", "", "", "rebase"}[r.Intn(4)], Error: []string{"", "", "", "", "boom"}[r.Intn(5)], Dirty: one(3), DirtyFiles: n(0, 1),
		Unmerged: n(-1, 2), Equivalent: one(4), Unpushed: n(-1, 2), OwnCommits: n(-1, 2), RemoteGone: &rg}
	if one(4) {
		f.Tree.RemoteGone = nil
	}
	if !one(4) {
		f.Tree.Origin = &Origin{Ref: "origin/main", Fetched: !one(4), Unmerged: n(-1, 2), MergedPR: n(0, 1), Rebased: one(4), Records: !one(6)}
	}
	f.Answer = Answer{HubSettled: one(6), DeliveredDiscard: one(8), ReasksOut: one(6)}
	f.Switches = Switches{CleanUp: !one(3), AutoRemove: !one(3), AnswerTTL: time.Duration(r.Intn(2)) * time.Hour,
		CleanGrace: time.Duration(r.Intn(2)) * time.Hour, SweepIdle: 30 * time.Minute, ParkAfter: 24 * time.Hour,
		ArchivePlain: 7 * 24 * time.Hour, ArchiveDelivered: 3 * 24 * time.Hour}
	return f
}

// The invariants: held or busy never moves down; an unknown or dirty
// worktree is never marked by the hub alone, removed or parked; with the
// switches off nothing is removed; each stage takes only its own step.
func TestDecideInvariants(t *testing.T) {
	r := rand.New(rand.NewSource(165))
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	moved := map[Step]int{}
	for range 100_000 {
		f := randFacts(r, now)
		d := Decide(f, now)
		moved[d.Do]++
		down := d.Do != Keep
		hubDown := d.Do == Park || d.Do == Remove || (d.Do == Mark && d.By == Hub)
		t2 := f.Tree
		switch {
		case f.Hold != "" && down:
			t.Fatalf("held, but %v: %+v", d, f)
		case busy(f.Agent) && down:
			t.Fatalf("busy, but %v: %+v", d, f)
		case f.Agent.Coordinator && down:
			t.Fatalf("a coordinator, but %v: %+v", d, f)
		case f.HoldUnknown && (d.Do == Park || d.Do == Mark && d.Code != "host.gone"):
			t.Fatalf("what holds it is unknown, but %v: %+v", d, f)
		case d.Code == "mark.merged" && f.Tree.Unpushed != 0:
			t.Fatalf("unpushed or unknown, but marked as merged: %+v", f)
		case f.Agent.Streamed && d.Do == Park:
			t.Fatalf("streamed, but parked: %+v", f)
		case f.Agent.Streamed && f.Agent.Present && d.Do == Archive:
			t.Fatalf("live and streamed, but archived: %+v", f)
		case d.Do == Remove && (!f.Switches.CleanUp || !f.Switches.AutoRemove):
			t.Fatalf("switch off, but removed: %+v", f)
		case d.Do == Remove && f.Stage != StageRemove && f.Stage != StageRemoveSweep,
			d.Do == Park && f.Stage != StagePark,
			d.Do == Archive && f.Stage != StageArchive,
			d.Do == Mark && f.Stage != StageSweep && f.Stage != StageMarkLanded:
			t.Fatalf("stage %s took step %v", f.Stage, d.Do)
		}
		if f.Stage == StagePark && f.Agent.ChatHelper {
			continue // no checkout: no worktree to know or to be dirty
		}
		switch {
		case d.Code == "host.gone" && !f.KnownHost && f.Stage == StageSweep:
			// The one mark with no worktree read: the host is out of the fleet.
		case !t2.Checked && t2.CheckErr == "" && hubDown && !(f.Stage == StageArchive):
			t.Fatalf("worktree unknown, but %v: %+v", d, f)
		case t2.Checked && t2.Exists && t2.Dirty && hubDown:
			t.Fatalf("dirty, but %v: %+v", d, f)
		case t2.Checked && t2.Exists && t2.Unmerged < 0 && d.Do == Mark && d.By == Hub:
			t.Fatalf("merged unknown, but %v: %+v", d, f)
		case t2.Exists && d.Do == Remove && t2.Origin != nil && t2.Origin.Unmerged < 0:
			t.Fatalf("merged into origin unknown, but removed: %+v", f)
		case d.Do == Remove && t2.Exists && (t2.Origin == nil || t2.Unpushed < 0):
			t.Fatalf("origin or unpushed unknown, but removed: %+v", f)
		case d.Do == Mark && f.Stage == StageMarkLanded && t2.RemoteGone == nil:
			t.Fatalf("remote unknown, but marked: %+v", f)
		}
	}
	for _, s := range []Step{Keep, Park, Archive, Mark, Remove} {
		if moved[s] == 0 {
			t.Errorf("no random facts led to %v: the generator does not reach it (%v)", s, moved)
		}
	}
}

func TestDecideUnknownStage(t *testing.T) {
	if d := Decide(Facts{Stage: "nope"}, time.Now()); d.Do != Keep || d.Code != "stage.unknown" {
		t.Errorf("got %+v", d)
	}
}

// A streamed agent is kept at the park stage with its own code and sentence,
// whatever else is true of it; a gone one may still be archived.
func TestDecideStreamed(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	since := now.Add(-48 * time.Hour)
	f := Facts{Stage: StagePark, KnownHost: true, Switches: Switches{ParkAfter: 24 * time.Hour},
		Agent: Agent{Present: true, Status: herdr.StatusIdle, Since: &since, Named: true, Parkable: true, OwnTree: true},
		Tree:  Tree{Checked: true, Exists: true}}
	if d := Decide(f, now); d.Do != Park {
		t.Fatalf("not streamed: %+v", d)
	}
	f.Agent.Streamed = true
	d := Decide(f, now)
	if d.Do != Keep || d.Code != "park.streamed" || d.Why != "it runs over the stream, and nothing parks a streamed agent yet" {
		t.Errorf("streamed: %+v", d)
	}
	e := ledger.Entry{Status: ledger.Finished, Worktree: "/w", CreatedAt: now.Add(-30 * 24 * time.Hour)}
	a := Facts{Stage: StageArchive, Entry: e, KnownHost: true, Agent: Agent{Present: true, Status: herdr.StatusIdle, Streamed: true},
		Switches: Switches{ArchivePlain: 7 * 24 * time.Hour, ArchiveDelivered: 3 * 24 * time.Hour}}
	if d := Decide(a, now); d.Do != Keep || d.Code != "archive.streamed" {
		t.Errorf("live streamed archive: %+v", d)
	}
	a.Agent = Agent{}
	if d := Decide(a, now); d.Do != Archive {
		t.Errorf("gone streamed archive: %+v", d)
	}
}
