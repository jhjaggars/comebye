package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Parking and archiving take Decide's answer by default and the old rules'
// with session_decider: old (decide.go). These tests run both, by the setting.

// defaultIsNew pins what an unset session_decider means, whatever the suite's
// COMEBYE_TEST_DECIDER says, for a test about the default.
func defaultIsNew(t *testing.T) {
	t.Helper()
	was := deciderDefault
	deciderDefault = DeciderShadow
	t.Cleanup(func() { deciderDefault = was })
}

// withDecider sets session_decider on s ("" is the default).
func withDecider(t *testing.T, s *Server, v string) {
	t.Helper()
	if v == "" {
		defaultIsNew(t)
	}
	if s.settings == nil {
		s.settings = openSettings(settingsPath(t.TempDir()))
	}
	set := s.settings.get()
	set.SessionDecider = v
	if _, err := s.settings.put(set, nil, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
}

var bothDeciders = []string{"", DeciderOld}

func deciderName(v string) string {
	if v == "" {
		return "default"
	}
	return v
}

// A streamed agent is parked as a herdr one is, with the same guards: not one
// a terminal has taken over, that was cut off, or that runs something.
func TestStreamedAgentIsParkedByItself(t *testing.T) {
	for _, d := range bothDeciders {
		t.Run(deciderName(d), func(t *testing.T) {
			r := newSugRig(t)
			withDecider(t, r.s, d)
			r.s.parkSug.auto = true
			var parked []string
			r.s.parkSug.parkOne = func(_ context.Context, a herdr.AgentInfo) (string, error) {
				parked = append(parked, a.Name)
				return "x", nil
			}
			streamed := func(id, name string) herdr.AgentInfo {
				a := r.idleFor(id, name, 30*time.Hour)
				a.StateLabels = map[string]string{"runtime": claude.Runtime}
				return a
			}
			taken, cut, busy := streamed("w1:p1", "taken"), streamed("w2:p1", "cut"), streamed("w3:p1", "busy")
			taken.Taken = &herdr.Taken{Since: time.Now()}
			cut.Status, cut.Cut = herdr.StatusBlocked, &herdr.Cut{ID: 3, Kind: herdr.CutHolder}
			busy.Background = []herdr.BackgroundTask{{Kind: "Bash", Label: "a test run"}}
			got := r.hinted(taken, cut, busy, streamed("w4:p1", "streamy"))
			if len(got) != 4 || got["taken"] || got["cut"] || got["busy"] || len(parked) != 1 || parked[0] != "streamy" {
				t.Errorf("suggested %v, parked %v: want only streamy parked", got, parked)
			}
		})
	}
}

// The automatic park looks again just before it parks, and reads the hold
// then: a prompt queued after the suggestion stops the park.
func TestAutoParkReadsTheHoldAgain(t *testing.T) {
	for _, d := range bothDeciders {
		t.Run(deciderName(d), func(t *testing.T) {
			r := newSugRig(t)
			withDecider(t, r.s, d)
			r.s.parkSug.auto = true
			var parked []string
			r.s.parkSug.parkOne = func(_ context.Context, a herdr.AgentInfo) (string, error) {
				parked = append(parked, a.Name)
				return "pk", nil
			}
			a := r.idleFor("w1:p1", "late", 30*time.Hour)
			b := r.idleFor("w2:p1", "free", 30*time.Hour)
			agents := []herdr.AgentInfo{a, b}
			r.s.parkSuggestStep(context.Background(), agents, r.now) // suggested, both
			if _, _, err := r.s.pq.add(QueuedPrompt{Agent: a.ID, Text: "later"}); err != nil {
				t.Fatal(err)
			}
			r.s.autoParkStep(context.Background(), agents, r.now)
			if len(parked) != 1 || parked[0] != "free" {
				t.Errorf("parked %v, want only free", parked)
			}
		})
	}
}

// The setting is read each time: flipping it while the hub runs changes who
// acts at the next step, with no restart.
func TestDeciderFlipsWithoutRestart(t *testing.T) {
	defaultIsNew(t)
	r := newSugRig(t)
	a := r.idleFor("w1:p1", "ok", 30*time.Hour)
	for _, d := range []string{"", DeciderOld, "", DeciderOld} {
		withDecider(t, r.s, d)
		if got := r.s.deciderActs(); got != (d == "") {
			t.Fatalf("setting %q: deciderActs=%v", d, got)
		}
		r.now = r.now.Add(time.Minute)
		if !r.hinted(a)["ok"] {
			t.Errorf("setting %q: not suggested", deciderName(d))
		}
	}
}

// decided returns Decide's answer by default and logs a difference, saying
// which one acted; with old it returns the old answer and asks nothing.
func TestDecidedSaysWhichActed(t *testing.T) {
	defaultIsNew(t)
	s, _, _ := coordServer(t)
	s.events = openEvents("")
	now := time.Now()
	since := now.Add(-48 * time.Hour)
	f := lifecycle.Facts{Stage: lifecycle.StagePark, KnownHost: true, Switches: lifecycle.Switches{ParkAfter: 24 * time.Hour},
		Agent: lifecycle.Agent{Present: true, Status: herdr.StatusIdle, Since: &since, Named: true, Parkable: true, OwnTree: true},
		Tree:  lifecycle.Tree{Checked: true, Exists: true}}
	oldKeep := stepIf(false, lifecycle.Park, "an old guard")
	withDecider(t, s, "")
	if d := s.decided(sitePark, "a1", "w1", oldKeep, f, now); d.Do != lifecycle.Park {
		t.Fatalf("default: %+v", d)
	}
	evs := s.events.query(now.Add(-time.Hour), []string{evDecisionDiff}, 0)
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "the new decider acted") || !strings.Contains(evs[0].Text, "old keep") {
		t.Fatalf("events: %+v", evs)
	}
	withDecider(t, s, DeciderOld)
	if d := s.decided(sitePark, "a2", "w2", oldKeep, f, now); d.Do != lifecycle.Keep || d.Why != "an old guard" {
		t.Fatalf("old: %+v", d)
	}
	if evs = s.events.query(now.Add(-time.Hour), []string{evDecisionDiff}, 0); len(evs) != 1 {
		t.Fatalf("old asked Decide: %+v", evs)
	}
}

// The archive loop's reason is Decide's sentence, the same one the old rules
// wrote, and it is archived under both.
func TestArchiveStepReasonIsDecides(t *testing.T) {
	for _, d := range bothDeciders {
		t.Run(deciderName(d), func(t *testing.T) {
			r := newArchiveRig(t, "poc/rust")
			withDecider(t, r.s, d)
			fin := time.Now().Add(-8 * day)
			e := r.add(t, ledger.Entry{AgentID: "desk/w9:p1", PaneID: "w9:p1", AgentName: "kv", Branch: "feat/x", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &fin, FinalReport: "done", ReportSource: "explicit"}})
			done := r.s.archiveStep(context.Background(), time.Now())
			if len(done) != 1 {
				t.Fatalf("archived %d", len(done))
			}
			got, _ := r.s.ledger.Get(e.ID)
			if got.Status != ledger.Archived || got.Archive == nil || got.Archive.Why != "finished, not merged; no progress for 7 days" {
				t.Errorf("archive = %+v", got.Archive)
			}
		})
	}
}

// An unreadable session is an unknown hold: the automatic park is not made on
// it (the host would refuse it, too), where the old rules went on to ask.
func TestAutoParkKeepsAnUnreadableSession(t *testing.T) {
	r := newSugRig(t)
	withDecider(t, r.s, "")
	r.s.parkSug.auto = true
	var parked []string
	r.s.parkSug.parkOne = func(_ context.Context, a herdr.AgentInfo) (string, error) {
		parked = append(parked, a.Name)
		return "pk", nil
	}
	r.s.latest = func(context.Context, string, string) *transcript.Latest { return nil }
	a := r.idleFor("w1:p1", "blind", 30*time.Hour)
	r.hinted(a)
	if len(parked) != 0 {
		t.Fatalf("parked %v on a session it could not read", parked)
	}
	withDecider(t, r.s, DeciderOld)
	r.now = r.now.Add(2 * time.Hour)
	r.hinted(a)
	if len(parked) != 1 {
		t.Errorf("old rules: parked %v", parked)
	}
}
