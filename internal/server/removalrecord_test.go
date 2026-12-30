package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/park"
)

// parkedFor adds the record a park left for the fixture's session, whose pane
// is gone and whose worktree is still there.
func (f *goneFix) parkedFor(t *testing.T, id, name, why string, at time.Time) park.Record {
	t.Helper()
	session := filepath.Join(t.TempDir(), id+".jsonl")
	if err := os.WriteFile(session, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec := park.Record{ID: id, Name: name, Kind: "pi", Host: "desk", SessionKind: "path", Session: session,
		CWD: f.r.wt, Worktree: f.r.wt, Branch: "w", PaneID: "w9:p9", Why: why, By: "someone", ParkedAt: at}
	if err := f.s.parkStore().Add(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// The archive parks an open session; when its work has landed the sweep removes
// it. The park record stays, as an automatic removal's record, so Undo and
// Recently closed resume the old conversation.
func TestSweepCleanKeepsTheParkRecord(t *testing.T) {
	f := newGoneFix(t, true, "")
	f.s.cfg.StateDir = t.TempDir()
	f.answeredNothing(t)
	rec := f.parkedFor(t, "pk_archive", "gone", "archive", time.Now().Add(-40*day))
	now := time.Now()
	if done := f.s.sweepCleanStep(ctx(), now, true); len(done) != 1 {
		t.Fatalf("done = %+v", done)
	}
	got, ok := f.s.parkStore().Get(rec.ID)
	if !ok {
		t.Fatal("the park record was dropped with the worktree")
	}
	if got.Why != park.WhyAutoRemoved || !got.WorktreeGone || got.BaseRef != "origin/main" || got.Landed == "" || got.Repo == "" {
		t.Fatalf("record = %+v", got)
	}
	e, _ := f.s.ledger.Get(f.e.ID)
	if e.AutoRemoved == nil || e.AutoRemoved.ParkID != rec.ID {
		t.Fatalf("auto removal = %+v", e.AutoRemoved)
	}
	if r := f.s.recentAutoRemovals(now); len(r) != 1 || !r[0].InRecent {
		t.Fatalf("recent = %+v", r)
	}
	// It is kept as long as any automatic removal's record, counted from the
	// removal, not from the park 40 days before.
	f.s.parkStore().Prune(parkHistory, now.Add(parkHistory-time.Hour))
	if _, ok := f.s.parkStore().Get(rec.ID); !ok {
		t.Fatal("pruned early")
	}
	// Resume recreates the worktree where the work landed.
	res, lerr := f.s.resumeAgent(ctx(), resumeBody{ID: rec.ID, NoNote: true})
	if lerr != nil {
		t.Fatalf("resume: %+v", lerr)
	}
	if res.Recreated == "" || !dirExists(f.r.wt) || !hasLocalBranch(t, f.r, "w") {
		t.Fatalf("resume = %+v", res)
	}
	f.s.parkStore().Prune(parkHistory, time.Now().Add(parkHistory+time.Hour))
	if _, ok := f.s.parkStore().Get(rec.ID); ok {
		t.Fatal("kept past the history window")
	}
}

// Of several records of one worktree the removed session's newest park is
// kept, however it was parked; the others go, as before.
func TestKeptRecordIsTheSessionsNewestPark(t *testing.T) {
	f := newGoneFix(t, true, "")
	f.s.cfg.StateDir = t.TempDir()
	f.answeredNothing(t)
	now := time.Now()
	old := f.parkedFor(t, "pk_old", "gone", "archive", now.Add(-3*day))
	kept := f.parkedFor(t, "pk_new", "gone", "auto", now.Add(-2*day))
	other := f.parkedFor(t, "pk_other", "helper", "manual", now.Add(-day))
	earlier := f.parkedFor(t, "pk_removed", "gone", park.WhyAutoRemoved, now.Add(-time.Hour))
	f.s.sweepCleanStep(ctx(), now, true)
	all := f.s.parkStore().List(false)
	if len(all) != 1 || all[0].ID != kept.ID || all[0].Why != park.WhyAutoRemoved {
		t.Fatalf("records = %+v (dropped: %s %s %s)", all, old.ID, other.ID, earlier.ID)
	}
}

// A session with no record of its own is removed as before.
func TestKeptRecordNeverTakesAnotherSessions(t *testing.T) {
	f := newGoneFix(t, true, "")
	f.s.cfg.StateDir = t.TempDir()
	f.answeredNothing(t)
	f.parkedFor(t, "pk_other", "helper", "manual", time.Now())
	if done := f.s.sweepCleanStep(ctx(), time.Now(), true); len(done) != 1 {
		t.Fatalf("done = %+v", done)
	}
	e, _ := f.s.ledger.Get(f.e.ID)
	if f.status(t) != ledger.Removed || e.AutoRemoved.ParkID != "" || len(f.s.parkStore().List(false)) != 0 {
		t.Fatalf("auto removal = %+v, records = %+v", e.AutoRemoved, f.s.parkStore().List(false))
	}
}

// A removal that keeps the worktree, or fails at removing it, or finds it
// already gone, leaves the record as it was; a discard drops it.
func TestKeptRecordOnlyWhenTheWorktreeGoes(t *testing.T) {
	for name, c := range map[string]struct {
		prep func(t *testing.T, f *goneFix, b *removeBody)
		want string // "unchanged", "dropped"
	}{
		"git refuses to remove it": {func(t *testing.T, f *goneFix, _ *removeBody) { git(t, f.r.repo, "worktree", "lock", f.r.wt) }, "unchanged"},
		"it is dirty": {func(t *testing.T, f *goneFix, _ *removeBody) {
			os.WriteFile(filepath.Join(f.r.wt, "new.txt"), []byte("x\n"), 0o644)
		}, "unchanged"},
		"it is already gone":          {func(t *testing.T, f *goneFix, _ *removeBody) { git(t, f.r.repo, "worktree", "remove", f.r.wt) }, "unchanged"},
		"the removal is refused":      {func(_ *testing.T, _ *goneFix, b *removeBody) { b.Branch = "bad branch" }, "unchanged"},
		"a removal the user confirms": {func(_ *testing.T, _ *goneFix, b *removeBody) { b.KeepRecord = false }, "dropped"},
		"a discard": {func(t *testing.T, f *goneFix, b *removeBody) {
			b.Discard, b.DiscardTip = true, git(t, f.r.wt, "rev-parse", "HEAD")
		}, "dropped"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newGoneFix(t, true, "")
			f.s.cfg.StateDir = t.TempDir()
			rec := f.parkedFor(t, "pk_archive", "gone", "archive", time.Now().Add(-day).UTC().Round(0))
			b := removeBody{Name: "gone", Worktree: f.r.wt, Branch: "w", Base: "main", RemoveWorktree: true, KeepRecord: true}
			c.prep(t, f, &b)
			res, lerr := f.s.removeSession(ctx(), b)
			if lerr == nil && res.ParkID != "" {
				t.Fatalf("park id = %s", res.ParkID)
			}
			got, ok := f.s.parkStore().Get(rec.ID)
			switch {
			case c.want == "dropped" && ok:
				t.Fatalf("kept: %+v (%+v %+v)", got, res, lerr)
			case c.want == "unchanged" && (!ok || got.Why != "archive" || got.WorktreeGone || !got.ParkedAt.Equal(rec.ParkedAt)):
				t.Fatalf("record = %+v %v (%+v %+v)", got, ok, res, lerr)
			}
		})
	}
}

// The kept record holds nothing of what the park held on disk: the parked
// scratchpad goes, as it did when the whole record was dropped.
func TestKeptRecordDropsTheParkedScratchpad(t *testing.T) {
	f := newGoneFix(t, true, "")
	f.s.cfg.StateDir = t.TempDir()
	rec := f.parkedFor(t, "pk_archive", "gone", "archive", time.Now())
	to := filepath.Join(f.s.cfg.StateDir, "parked-scratch", rec.ID)
	if err := os.MkdirAll(to, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.parkStore().Update(rec.ID, func(r *park.Record) { r.ScratchFrom, r.ScratchTo = "/nowhere", to }); err != nil {
		t.Fatal(err)
	}
	res, lerr := f.s.removeSession(ctx(), removeBody{Worktree: f.r.wt, Branch: "w", Base: "main", RemoveWorktree: true, KeepRecord: true, Agent: rec.PaneID})
	if lerr != nil || res.ParkID != rec.ID {
		t.Fatalf("remove = %+v %+v", res, lerr)
	}
	if got, _ := f.s.parkStore().Get(rec.ID); got.ScratchTo != "" || dirExists(to) {
		t.Fatalf("record = %+v", got)
	}
}
