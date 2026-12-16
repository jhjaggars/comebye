package server

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// A restart applies --standing, --loop and --purpose when they are given.
func TestHandoffRestartAppliesOptions(t *testing.T) {
	s, fh, repo, _, _ := handoffOnce(t)
	w := do(s, "POST", "/api/handoffs", nil, `{"repo":"`+repo+`","branch":"feat/a","kind":"pi","brief":"A again",`+
		`"standing":"watches PR 7","loop":"watch PR 7 until merged","purpose":"research"}`)
	var r struct{ Entry ledger.Entry }
	json.Unmarshal(w.Body.Bytes(), &r)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"restarted":true`) {
		t.Fatalf("restart = %d %s", w.Code, w.Body)
	}
	e, _ := s.ledger.Get(r.Entry.ID)
	if e.Standing != "watches PR 7" || e.Loop != "watch PR 7 until merged" || e.Purpose != "research" || e.PurposeSource != ledger.PurposeFromFlag {
		t.Fatalf("restarted entry: standing %q, loop %q, purpose %q (%s)", e.Standing, e.Loop, e.Purpose, e.PurposeSource)
	}

	// A second restart with none of them keeps what the first one set.
	s.coord.mu.Lock()
	s.coord.started = map[string]time.Time{}
	s.coord.mu.Unlock()
	fh.set(func(f *fakeLaunchHerdr) { f.agents = nil })
	w = do(s, "POST", "/api/handoffs", nil, `{"repo":"`+repo+`","branch":"feat/a","kind":"pi","brief":"A a third time"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"restarted":true`) {
		t.Fatalf("second restart = %d %s", w.Code, w.Body)
	}
	e, _ = s.ledger.Get(r.Entry.ID)
	if e.Standing != "watches PR 7" || e.Loop != "watch PR 7 until merged" || e.Purpose != "research" || e.Brief != "A a third time" {
		t.Fatalf("kept: standing %q, loop %q, purpose %q, brief %q", e.Standing, e.Loop, e.Purpose, e.Brief)
	}
}

// A handoff to a worker that is still running starts nothing, and says
// which of the options it did not apply.
func TestHandoffExistingListsIgnoredOptions(t *testing.T) {
	s, _, repo, _, _ := handoffOnce(t)
	s.coord.mu.Lock()
	for _, e := range s.ledger.Entries() {
		s.coord.started[e.ID] = time.Now() // still in its start grace: present
	}
	s.coord.mu.Unlock()
	w := do(s, "POST", "/api/handoffs", nil, `{"repo":"`+repo+`","branch":"feat/a","kind":"pi","brief":"A again","standing":"watches PR 7","purpose":"research"}`)
	var r struct {
		Existing  bool
		Restarted bool
		Ignored   []string
	}
	json.Unmarshal(w.Body.Bytes(), &r)
	if w.Code != 200 || !r.Existing || r.Restarted || !slices.Equal(r.Ignored, []string{"--standing", "--purpose"}) {
		t.Fatalf("existing = %d %s", w.Code, w.Body)
	}
	// Nothing given: nothing ignored.
	w = do(s, "POST", "/api/handoffs", nil, `{"repo":"`+repo+`","branch":"feat/a","kind":"pi","brief":"A again"}`)
	if strings.Contains(w.Body.String(), `"ignored"`) {
		t.Fatalf("nothing given = %s", w.Body)
	}
}

// Every field of a handoff request is either applied to the entry by
// applyRequest or named in requestNotOnEntry with the reason: a new field
// cannot be missed by one of the paths (new, queued, restarted).
func TestApplyRequestCoversHandoffBody(t *testing.T) {
	ty := reflect.TypeOf(handoffBody{})
	for i := 0; i < ty.NumField(); i++ {
		name := ty.Field(i).Name
		_, applied := requestApplied[name]
		_, skipped := requestNotOnEntry[name]
		if applied == skipped {
			t.Errorf("handoffBody.%s: add it to requestApplied (and applyRequest) or to requestNotOnEntry", name)
		}
	}
	for name := range requestApplied {
		if _, ok := ty.FieldByName(name); !ok {
			t.Errorf("requestApplied names %s, which handoffBody does not have", name)
		}
	}
	for name := range requestNotOnEntry {
		if _, ok := ty.FieldByName(name); !ok {
			t.Errorf("requestNotOnEntry names %s, which handoffBody does not have", name)
		}
	}
	// Each applied field reaches the entry, on a new entry and on a restart.
	b := handoffBody{Branch: "feat/a", Purpose: "research", Loop: "watch it", LoopEvery: 5, Standing: "watches it",
		Name: "nm", Model: "m", Thinking: "high", Brief: "do it", Plan: "pl_1"}
	for _, restart := range []bool{false, true} {
		var e ledger.Entry
		applyRequest(&e, b, restart)
		if e.Purpose != "research" || e.PurposeSource != ledger.PurposeFromFlag || e.Loop != "watch it" || e.LoopEveryMinutes != 5 ||
			e.Standing != "watches it" || e.Model != "m" || e.Thinking != "high" || e.Brief != "do it" || e.PlanID != "pl_1" {
			t.Fatalf("restart=%v: %+v", restart, e)
		}
	}
}
