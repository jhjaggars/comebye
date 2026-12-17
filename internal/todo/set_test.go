package todo

import (
	"testing"
	"time"
)

// A set's decision may have no options (answered in words), never one.
func TestCleanSetOpenDecision(t *testing.T) {
	if _, err := CleanSet(&TodoSet{Decisions: []SetDecision{{ID: "D1", Title: "Why?"}}}); err != nil {
		t.Fatalf("open decision: %v", err)
	}
	if _, err := CleanSet(&TodoSet{Decisions: []SetDecision{{ID: "D1", Title: "Why?", Options: []SetOption{{Label: "a"}}}}}); err == nil {
		t.Fatal("one option accepted")
	}
	if _, err := CleanSet(&TodoSet{Decisions: []SetDecision{{ID: "D1", Title: "Why?", Recommend: 1}}}); err == nil {
		t.Fatal("a recommendation without options accepted")
	}
}

// The plan gate over a plan's sets: an open set waits, a submitted one
// goes, a dropped one fails the plan, and a superseded one is not counted
// (#151 slice 2).
func TestPlanGateStates(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	set := func(state string, submitted bool) Todo {
		ts := &TodoSet{Plan: "p1"}
		if submitted {
			ts.SubmittedAt = &at
		}
		return Todo{ID: "t" + state, State: state, Set: ts}
	}
	for _, c := range []struct {
		name  string
		items []Todo
		want  string
	}{
		{"no set", nil, "go"},
		{"open", []Todo{set(TodoOpen, false)}, "wait"},
		{"submitted", []Todo{set(TodoAnswered, true)}, "go"},
		{"dropped", []Todo{set(TodoDropped, false)}, "fail"},
		{"superseded alone", []Todo{set(TodoSuperseded, false)}, "go"},
		{"superseded, new open", []Todo{set(TodoSuperseded, false), set(TodoOpen, false)}, "wait"},
		{"superseded, new submitted", []Todo{set(TodoSuperseded, false), set(TodoAnswered, true)}, "go"},
	} {
		ts := NewTodoStore("")
		ts.Data.Items = c.items
		if got, _ := ts.PlanGate("p1"); got != c.want {
			t.Errorf("%s: gate = %s, want %s", c.name, got, c.want)
		}
	}
}
