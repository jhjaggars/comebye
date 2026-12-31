package server

import (
	"context"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The sweep is what marks landed work ready to remove.

// landedFix is workerFix with the worker's commit landed on origin/main under
// another SHA, its branch still checked out, and the landing on record with
// its report in. The session answers NOTHING LEFT.
func landedFix(t *testing.T) (*Server, landedRepo, ledger.Entry) {
	t.Helper()
	s, r, e := workerFix(t)
	sha := r.landCherryPick(t)
	s.latest = func(context.Context, string, string) *transcript.Latest {
		return &transcript.Latest{Text: "NOTHING LEFT", Time: time.Now().UTC().Format(time.RFC3339Nano), BackgroundKnown: true}
	}
	if _, _, err := s.ledger.Fixture(e.ID, func(x *ledger.Entry) {
		x.Status = ledger.Landed
		x.LandCheck = &ledger.LandCheck{At: time.Now().UTC(), OK: true, Base: "origin/main", Landed: []string{sha}}
	}); err != nil {
		t.Fatal(err)
	}
	e, _ = s.ledger.Get(e.ID)
	return s, r, e
}

// The scheduled sweep marks landed work with "Clean up automatically" on and
// off, whether or not origin still has the branch, and asks the session.
func TestSweepLoopMarksLandedWork(t *testing.T) {
	for _, c := range []struct {
		name string
		prep func(t *testing.T, r landedRepo)
	}{
		{"branch never pushed", func(*testing.T, landedRepo) {}},
		{"branch gone from origin", func(t *testing.T, r landedRepo) {
			git(t, r.wt, "push", "-q", "origin", "w")
			git(t, r.repo, "push", "-q", "origin", "--delete", "w")
		}},
		{"branch still on origin", func(t *testing.T, r landedRepo) { git(t, r.wt, "push", "-q", "origin", "w") }},
	} {
		for _, clean := range []bool{true, false} {
			name := c.name + "/clean-up off"
			if clean {
				name = c.name + "/clean-up on"
			}
			t.Run(name, func(t *testing.T) {
				s, r, e := landedFix(t)
				c.prep(t, r)
				s.sweeps = openSweepLoop("", true)
				s.settings = openSettings(settingsPath(t.TempDir()))
				set := s.settings.get()
				set.SweepLoop = &sweepLoopSettings{Enabled: &clean}
				if _, err := s.settings.put(set, nil, "test", time.Now()); err != nil {
					t.Fatal(err)
				}
				if !s.sweepLoopStep(context.Background(), time.Now()) {
					t.Fatal("no sweep ran")
				}
				g, _ := s.ledger.Get(e.ID)
				if g.Status != ledger.ReadyToRemove || g.Mark == nil || g.Mark.By != todo.AutoCreator || g.Mark.Discard || g.Mark.Ask == nil {
					t.Fatalf("not marked: %s %+v", g.Status, g.Mark)
				}
			})
		}
	}
}

// A session the sweep marked is asked what is left, and on NOTHING LEFT the
// automatic removal takes it.
func TestSweepMarkReachesAutoRemove(t *testing.T) {
	s, _, e := landedFix(t)
	s.sweep(context.Background(), sweepBody{}, "", todo.AutoCreator)
	waitFor(t, func() bool {
		g, _ := s.ledger.Get(e.ID)
		return g.Mark != nil && g.Mark.Ask != nil && g.Mark.Ask.State == ledger.AskSafe
	})
	s.asking.Wait()
	s.autoRemoveStep(context.Background(), time.Now())
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Removed {
		t.Fatalf("not removed: %s %+v", g.Status, g.Mark)
	}
}

// Landed work that something holds is not marked: a standing role, a loop, a
// to-do waiting on it, or the user's Keep.
func TestSweepKeepsHeldLandedWork(t *testing.T) {
	for _, c := range []struct {
		name string
		hold func(s *Server, e ledger.Entry) error
	}{
		{"standing", func(s *Server, e ledger.Entry) error { _, err := s.ledger.SetStanding(e.ID, "on call"); return err }},
		{"loop", func(s *Server, e ledger.Entry) error {
			_, err := s.ledger.SetLoop(e.ID, "watch", time.Hour)
			return err
		}},
		{"to-do", func(s *Server, e ledger.Entry) error {
			_, _, err := s.todos.Add(todo.Todo{Question: "ship it?", Kind: "decision", State: todo.TodoOpen, CreatedBy: "coord", Waiting: &todo.TodoAgent{ID: e.AgentID}})
			return err
		}},
		{"kept", func(s *Server, e ledger.Entry) error {
			_, _, err := s.ledger.Fixture(e.ID, func(x *ledger.Entry) { x.Kept = &ledger.Kept{By: "the user", At: time.Now()} })
			return err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _, e := landedFix(t)
			if err := c.hold(s, e); err != nil {
				t.Fatal(err)
			}
			s.sweep(context.Background(), sweepBody{}, "", todo.AutoCreator)
			if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Landed || g.Mark != nil {
				t.Fatalf("marked: %s %+v", g.Status, g.Mark)
			}
		})
	}
}
