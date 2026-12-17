package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/upgrade"
)

// ---- the release item closes itself; hosts behind catch up (issue #141 slice 4) ----

// sweepHosts is a fleet answer with a hub on v0.5.9 and the given peers.
func sweepHosts(peers ...rollout.RelHost) []rollout.RelHost {
	return append([]rollout.RelHost{{Name: "hub", Local: true, Hub: true, Status: "ok", Version: "v0.5.9", Enabled: true}}, peers...)
}

func itemOf(t *testing.T, s *Server, id string) todo.Todo {
	t.Helper()
	it, ok := s.todos.Get(id)
	if !ok {
		t.Fatal("no item")
	}
	return it
}

func TestSweepClosesTheItemNamingTheHostsBehind(t *testing.T) {
	s, _, _, it, _ := rolloutRouteRig(t, "a")
	s.ro.SweepReleasesWith(sweepHosts(
		rollout.RelHost{Name: "a", Status: "ok", Version: "v0.5.9", Enabled: true},
		rollout.RelHost{Name: "wk1", Status: "down", Version: "v0.5.8", Stopped: true},
		rollout.RelHost{Name: "mac", Status: "down", Version: "v0.5.8"},
	))
	got := itemOf(t, s, it.ID)
	if got.State != todo.TodoDone || got.ClosedBy != "comebye" {
		t.Fatalf("state %s by %q", got.State, got.ClosedBy)
	}
	if n := got.Release.RolloutNote; !strings.Contains(n, "behind: wk1 (stopped), mac (offline)") {
		t.Fatalf("note %q", n)
	}
	found := false
	for _, ev := range s.ledger.AuditLog(it.ID) {
		found = found || (ev.Action == "release.complete" && strings.Contains(ev.Detail, "behind: wk1 (stopped), mac (offline)"))
	}
	if !found {
		t.Fatal("no release.complete audit naming them")
	}
}

func TestSweepKeepsTheItemOpen(t *testing.T) {
	cases := []struct {
		name  string
		hosts []rollout.RelHost
		setup func(s *Server)
	}{
		{"a reachable host behind", sweepHosts(
			rollout.RelHost{Name: "a", Status: "ok", Version: "v0.5.8", Enabled: true},
			rollout.RelHost{Name: "wk1", Status: "down", Version: "v0.5.8", Stopped: true}), nil},
		{"the hub behind", []rollout.RelHost{
			{Name: "hub", Local: true, Hub: true, Status: "ok", Version: "v0.5.8"},
			{Name: "a", Status: "ok", Version: "v0.5.9", Enabled: true}}, nil},
		{"the provisioner offline behind", sweepHosts(
			rollout.RelHost{Name: "prov", Status: "down", Version: "v0.5.8", WithHub: true}), nil},
		{"the automatic rollout off", sweepHosts(
			rollout.RelHost{Name: "wk1", Status: "down", Version: "v0.5.8", Stopped: true}),
			func(s *Server) { do(s, "PUT", "/api/settings", userHdr, `{"auto_rollout":false}`) }},
		{"a rollout still live", sweepHosts(
			rollout.RelHost{Name: "wk1", Status: "down", Version: "v0.5.8", Stopped: true}),
			func(s *Server) {
				if _, err := s.ro.Rollout.Start("tx", "v0.5.9", "", "jesse", []rollout.RolloutStep{{Host: "a", Wave: rollout.WavePeers, Phase: rollout.RoPending}}); err != nil {
					t.Fatal(err)
				}
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _, _, it, _ := rolloutRouteRig(t, "a")
			if c.setup != nil {
				c.setup(s)
			}
			s.ro.SweepReleasesWith(c.hosts)
			if got := itemOf(t, s, it.ID); !got.Active() {
				t.Fatalf("closed: %s", got.State)
			}
		})
	}
}

// v0.5.58: every running host was current, so the automatic rollout had
// nothing to do and made no job. A stopped host started later, more than a
// week on, is still caught up.
func TestCatchUpWithNoRolloutJobAfterMoreThanAWeek(t *testing.T) {
	s, f, _, it, _ := rolloutRouteRig(t, "a", "wk1")
	ctx := context.Background()
	f.set("a", func(h *rollout.RelHost) { h.Version = "v0.5.9" })
	f.set("wk1", func(h *rollout.RelHost) { h.Status, h.Stopped = "down", true })
	if got := s.ro.AutoRolloutTick(ctx); got != "nothing to do" {
		t.Fatalf("auto tick = %q", got)
	}
	if _, ok := s.ro.Rollout.Get(); ok {
		t.Fatal("a job was saved")
	}
	if got := s.ro.Rollout.CatchUpTick(ctx); got != "current" {
		t.Fatalf("catch-up while stopped = %q", got)
	}
	// The item closed (all reachable current), and eight days pass.
	s.ro.SweepReleasesWith(sweepHosts(rollout.RelHost{Name: "a", Status: "ok", Version: "v0.5.9"}, rollout.RelHost{Name: "wk1", Status: "down", Version: "v0.5.8", Stopped: true}))
	if itemOf(t, s, it.ID).Active() {
		t.Fatal("the item is still open")
	}
	_, _ = s.todos.Mutate(it.ID, func(t *todo.Todo) error {
		rel := *t.Release
		old := rel.TaggedAt.Add(-8 * 24 * time.Hour)
		rel.TaggedAt = &old
		t.Release = &rel
		return nil
	})
	f.advance(8 * 24 * time.Hour)
	// wk1 starts, on the old version.
	f.set("wk1", func(h *rollout.RelHost) { h.Status, h.Stopped = "ok", false })
	s.ro.Rollout.LastCatchUp = f.clock() // as if it had just looked
	if got := s.ro.Rollout.CatchUpTick(ctx); got != "wait" {
		t.Fatalf("within the interval = %q", got)
	}
	s.ro.Rollout.LastCatchUp = time.Time{}
	got := s.ro.Rollout.CatchUpTick(ctx)
	if !strings.HasPrefix(got, "started r") {
		t.Fatalf("catch-up tick = %q", got)
	}
	j, _ := s.ro.Rollout.Get()
	if !j.Auto || j.Todo != it.ID || len(j.Plan) != 1 || j.Plan[0].Host != "wk1" {
		t.Fatalf("job %+v", j)
	}
	s.ro.Rollout.Tick(ctx)
	if len(f.starts) != 1 || f.starts[0] != "wk1" {
		t.Fatalf("starts %v", f.starts)
	}
	f.finish("wk1", upgrade.RecOK, "v0.5.9")
	s.ro.Rollout.Tick(ctx)
	s.ro.Rollout.Tick(ctx)
	if j, _ := s.ro.Rollout.Get(); j.State != rollout.RoDone {
		t.Fatalf("job %s %s", j.State, j.Note)
	}
	// Caught up: nothing more, and never a second job.
	s.ro.Rollout.LastCatchUp = time.Time{}
	if got := s.ro.Rollout.CatchUpTick(ctx); got != "current" || autoStarts(s) != 1 {
		t.Fatalf("after = %q starts=%d", got, autoStarts(s))
	}
}

// A stopped host skipped by the automatic rollout is caught up by its job
// when it starts, also more than a week after the job finished; a worker
// that came up on the old version, not in the plan at all, is too.
func TestCatchUpOfTheJobHasNoWeekLimitWhileAutoIsOn(t *testing.T) {
	s, f, _, _, _ := rolloutRouteRig(t, "a", "wk1")
	s.ro.Rollout.CatchUpAlways = s.ro.AutoRolloutOn
	s.ro.Rollout.CatchUpEvery = 0
	ctx := context.Background()
	f.set("wk1", func(h *rollout.RelHost) { h.Status, h.Stopped = "down", true })
	if got := s.ro.AutoRolloutTick(ctx); !strings.HasPrefix(got, "started ") {
		t.Fatalf("auto tick = %q", got)
	}
	s.ro.Rollout.Tick(ctx)
	f.finish("a", upgrade.RecOK, "v0.5.9")
	for range 3 {
		s.ro.Rollout.Tick(ctx)
	}
	j, _ := s.ro.Rollout.Get()
	if j.State != rollout.RoDone || j.Plan[1].Phase != rollout.RoSkipped || !j.Plan[1].CatchUp {
		t.Fatalf("job %s %+v", j.State, j.Plan)
	}
	// Stopped-only skips finish ok.
	var fin bool
	for _, ev := range s.ledger.AuditLog("") {
		if ev.Action == "rollout.finish" {
			fin = ev.OK && strings.Contains(ev.Detail, "ok: 1 of 2 hosts upgraded, 1 behind until they are back (wk1)")
		}
	}
	if !fin {
		t.Fatal("the finish is not ok, or does not name wk1")
	}
	f.advance(rollout.RolloutCatchUpFor + 24*time.Hour)
	f.set("wk1", func(h *rollout.RelHost) { h.Status, h.Stopped = "ok", false })
	s.ro.Rollout.Tick(ctx) // the engine's own catch-up
	if j, _ := s.ro.Rollout.Get(); j.State != rollout.RoRunning || j.Plan[1].Phase != rollout.RoPending {
		t.Fatalf("not reopened after 8 days: %s %+v", j.State, j.Plan[1])
	}
	s.ro.Rollout.Tick(ctx)
	f.finish("wk1", upgrade.RecOK, "v0.5.9")
	for range 3 {
		s.ro.Rollout.Tick(ctx)
	}
	if j, _ := s.ro.Rollout.Get(); j.State != rollout.RoDone || j.Plan[1].Phase != rollout.RoOK {
		t.Fatalf("wk1 not caught up: %s %+v", j.State, j.Plan[1])
	}
	// A new worker, made on the old version.
	f.hosts["wk"] = &rollout.RelHost{Name: "wk", Status: "ok", Version: "v0.5.8", Enabled: true}
	f.order = append(f.order, "wk")
	s.ro.Rollout.LastCatchUp = time.Time{}
	if got := s.ro.Rollout.CatchUpTick(ctx); got != "caught up wk" {
		t.Fatalf("new worker tick = %q", got)
	}
	s.ro.Rollout.Tick(ctx)
	if f.starts[len(f.starts)-1] != "wk" {
		t.Fatalf("starts %v", f.starts)
	}
}

// With the automatic rollout off, the week's limit stands.
func TestCatchUpKeepsTheWeekLimitWhenAutoIsOff(t *testing.T) {
	r := newRolloutRig(t, "a", "b")
	r.canary = ""
	r.e.CatchUpAlways = func() bool { return false }
	r.e.CatchUpEvery = 0
	r.f.set("b", func(h *rollout.RelHost) { h.Status = "down" })
	r.start()
	r.tick()
	r.f.finish("a", upgrade.RecOK, "v0.6.4")
	r.tick()
	r.tick()
	r.f.advance(r.e.OfflineGrace)
	r.tick()
	r.tick()
	r.want("done a=ok b=skipped")
	r.f.advance(rollout.RolloutCatchUpFor + time.Hour)
	r.f.set("b", func(h *rollout.RelHost) { h.Status = "ok" })
	r.tick()
	r.want("done a=ok b=skipped")
	r.e.CatchUpAlways = func() bool { return true }
	r.tick()
	r.want("running a=ok b=pending")
}

// A skip for a real reason (the hub) is still not ok, beside an expected one.
func TestFinishWithAHubSkipIsStillNotOk(t *testing.T) {
	j := rollout.Rollout{Plan: []rollout.RolloutStep{
		{Host: "wk1", Wave: rollout.WavePeers, Phase: rollout.RoSkipped, CatchUp: true},
		{Host: "hub", Wave: rollout.WaveHub, Mode: rollout.StepModeDeploy, Phase: rollout.RoSkipped},
	}}
	if rollout.BehindOnly(j) != nil {
		t.Fatal("a hub skip read as expected")
	}
	j.Plan[1] = rollout.RolloutStep{Host: "b", Wave: rollout.WavePeers, Phase: rollout.RoSkipped, Detail: "the app is not allowed to upgrade it"}
	if rollout.BehindOnly(j) != nil {
		t.Fatal("a not-allowed skip read as expected")
	}
	j.Plan = j.Plan[:1]
	if got := rollout.BehindOnly(j); len(got) != 1 || got[0] != "wk1" {
		t.Fatalf("behind %v", got)
	}
	if n := rollout.RolloutNoteOf(rollout.Rollout{Version: "v1.0.0", State: rollout.RoDone, Plan: j.Plan}); !strings.Contains(n, "behind until they're back: wk1") {
		t.Fatalf("note %q", n)
	}
}

// The newest tagged release item outlives the retention: the catch-up
// upgrades against it.
func TestPruneKeepsTheNewestTaggedRelease(t *testing.T) {
	s, _, _, it, _ := rolloutRouteRig(t, "a")
	if _, err := s.todos.Close(it.ID, todo.TodoDone, "comebye", ""); err != nil {
		t.Fatal(err)
	}
	s.todos.Now = func() time.Time { return time.Now().Add(todo.TodoRetention + 24*time.Hour) }
	s.todos.Mu.Lock()
	s.todos.PruneLocked()
	s.todos.Mu.Unlock()
	if _, ok := s.todos.Get(it.ID); !ok {
		t.Fatal("pruned")
	}
}
