package server

import (
	"context"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/lifecycle"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The comparisons made through decided() are counted once, under the old
// rule's step, and the two known differences of S3 count as explained.

func countOf(s *Server, site, step string) shadowRow {
	rows, _ := s.shadowN.view()
	for _, r := range rows {
		if r.Site == site && r.Step == step {
			return r
		}
	}
	return shadowRow{}
}

func countRig(t *testing.T) *sugRig {
	r := newSugRig(t)
	defaultIsNew(t)
	r.s.events = openEvents("")
	r.s.shadowN = openShadowCounts("")
	return r
}

func TestDecidedCountsParkAndAutopark(t *testing.T) {
	r := countRig(t)
	r.s.parkSug.auto = true
	r.s.parkSug.parkOne = func(context.Context, herdr.AgentInfo) (string, error) { return "pk", nil }
	streamed := r.idleFor("w1:p1", "streamy", 30*time.Hour)
	streamed.StateLabels, streamed.Taken = map[string]string{"runtime": claude.Runtime}, &herdr.Taken{Since: time.Now()}
	plain := r.idleFor("w2:p1", "plain", 30*time.Hour)
	r.hinted(streamed, plain)
	// One taken over in a terminal is held, for both sides: an agreement (keep).
	if c := countOf(r.s, sitePark, "keep"); c.Agreed != 1 || c.Explained+c.Unexplained != 0 || c.Sessions != 1 {
		t.Errorf("park/keep = %+v", c)
	}
	if c := countOf(r.s, sitePark, "park"); c.Agreed < 1 || c.Explained+c.Unexplained != 0 {
		t.Errorf("park/park = %+v", c)
	}
	if c := countOf(r.s, siteAutopark, "park"); c.Agreed != 1 || c.Explained+c.Unexplained != 0 {
		t.Errorf("autopark/park = %+v", c)
	}
	if evs := r.s.events.query(time.Now().Add(-time.Hour), []string{evDecisionDiff}, 0); len(evs) != 0 {
		t.Errorf("events: %+v", evs)
	}
	// The grid always lists autopark.
	if rows, _ := r.s.shadowN.view(); countOf(r.s, siteAutopark, "keep").Site != siteAutopark || len(rows) < 12 {
		t.Errorf("rows: %+v", rows)
	}
}

// An unreadable session: the old rules go on, Decide keeps: explained.
func TestDecidedCountsUnknownHoldAsExplained(t *testing.T) {
	r := countRig(t)
	r.s.parkSug.auto = true
	parked := 0
	r.s.parkSug.parkOne = func(context.Context, herdr.AgentInfo) (string, error) { parked++; return "pk", nil }
	r.s.latest = func(context.Context, string, string) *transcript.Latest { return nil }
	r.hinted(r.idleFor("w1:p1", "blind", 30*time.Hour))
	if c := countOf(r.s, siteAutopark, "park"); c.Explained != 1 || c.Unexplained != 0 || c.Agreed != 0 {
		t.Errorf("autopark/park = %+v", c)
	}
	evs := r.s.events.query(time.Now().Add(-time.Hour), []string{evDecisionDiff}, 0)
	if len(evs) != 1 || !strings.Contains(evs[0].Text, "[unknown.hold]") || !strings.Contains(evs[0].Text, "the new decider acted") || !strings.Contains(evs[0].Text, "explained: ") {
		t.Fatalf("events: %+v", evs)
	}
	if parked != 0 {
		t.Fatalf("parked %d on an unreadable session", parked)
	}
	// With old: nothing asked, nothing counted.
	withDecider(t, r.s, DeciderOld)
	before, _ := r.s.shadowN.view()
	r.now = r.now.Add(2 * time.Hour)
	r.hinted(r.idleFor("w1:p1", "blind", 30*time.Hour))
	after, _ := r.s.shadowN.view()
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("old counted: %+v -> %+v", before[i], after[i])
		}
	}
}

// A live streamed agent that is idle is archived as a herdr one is: both
// deciders say so, and it counts as an agreement.
func TestDecidedArchivesAStreamedAgent(t *testing.T) {
	s, _, _ := coordServer(t)
	defaultIsNew(t)
	s.events = openEvents("")
	s.shadowN = openShadowCounts("")
	now := time.Now()
	fin := now.Add(-30 * 24 * time.Hour)
	e := ledger.Entry{ID: "h1", AgentName: "w", Status: ledger.Finished, Worktree: "/w", CreatedAt: fin, RoundState: ledger.RoundState{FinishedAt: &fin}}
	live := &herdr.AgentInfo{ID: "a1", Status: herdr.StatusIdle, StateLabels: map[string]string{"runtime": claude.Runtime}}
	plain, delivered := 7*24*time.Hour, 3*24*time.Hour
	ask := func(f archiveFacts) lifecycle.Decision {
		block := archiveBlock(e, f, now, plain, delivered)
		return s.decided(siteArchive, e.ID, e.AgentName, stepIf(block == "", lifecycle.Archive, block), archiveShadowFacts(e, f, plain, delivered), now)
	}
	if d := ask(archiveFacts{knownHost: true, live: live}); d.Do != lifecycle.Archive {
		t.Fatalf("decision %+v", d)
	}
	if c := countOf(s, siteArchive, "archive"); c.Agreed != 1 || c.Explained != 0 || c.Unexplained != 0 {
		t.Errorf("archive/archive = %+v", c)
	}
	// Taken over in a terminal: the hold keeps it, for both.
	if d := ask(archiveFacts{knownHost: true, live: live, holds: holdFacts{Taken: true}}); d.Do != lifecycle.Keep {
		t.Errorf("taken over: %+v", d)
	}
	if c := countOf(s, siteArchive, "keep"); c.Agreed != 1 || c.Unexplained != 0 {
		t.Errorf("archive/keep = %+v", c)
	}
}

// Counting changes no decision: for random park and archive facts, decided()
// answers what Decide answers whether or not the comparisons are counted, and
// what the old rule said under session_decider: old.
func TestDecidedAnswersTheSameWithAndWithoutCounting(t *testing.T) {
	defaultIsNew(t)
	counted, bare := newTestServerForDecided(t), newTestServerForDecided(t)
	counted.shadowN = openShadowCounts("")
	oldS := newTestServerForDecided(t)
	oldS.shadowN = openShadowCounts("")
	withDecider(t, oldS, DeciderOld)
	g := gen{r: newRand(99), now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	for i := range 20000 {
		st := []lifecycle.Stage{lifecycle.StagePark, lifecycle.StageArchive}[i%2]
		old, f := g.oneCase(st)
		want := lifecycle.Decide(f, g.now)
		a := counted.decided("x", "s", "w", old, f, g.now)
		b := bare.decided("x", "s", "w", old, f, g.now)
		if a != want || b != want {
			t.Fatalf("%s: counted %+v, bare %+v, Decide %+v", st, a, b, want)
		}
		if c := oldS.decided("x", "s", "w", old, f, g.now); c != old {
			t.Fatalf("%s: old setting answered %+v, old rule %+v", st, c, old)
		}
	}
	if rows, _ := oldS.shadowN.view(); func() bool {
		for _, r := range rows {
			if r.Agreed+r.Explained+r.Unexplained != 0 {
				return true
			}
		}
		return false
	}() {
		t.Errorf("the old setting counted: %+v", rows)
	}
}

func newTestServerForDecided(t *testing.T) *Server {
	s, _, _ := coordServer(t)
	s.events = openEvents("")
	return s
}

func newRand(seed int64) *rand.Rand { return rand.New(rand.NewSource(seed)) }
