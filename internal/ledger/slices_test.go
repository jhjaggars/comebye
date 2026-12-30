package ledger

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func sl(id string, waits ...string) Slice {
	return Slice{ID: id, Title: "Slice " + id, WaitsFor: waits}
}

// The table's checks: ids, duplicates, unknown waits, cycles, bounds.
func TestCleanSlices(t *testing.T) {
	ok, err := CleanSlices([]Slice{
		{ID: " P1 ", Title: "  First\n slice ", Hosts: []string{"lab", "lab"}, Intent: " why\x1b[31m ", Spec: " how\r\n\tthis "},
		sl("P2", "P1", "P1"),
		sl("P3", "P1", "P2"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if ok[0].ID != "P1" || ok[0].Title != "First slice" || !slices.Equal(ok[0].Hosts, []string{"lab"}) || ok[0].Intent != "why[31m" || ok[0].Spec != "how\n\tthis" || !slices.Equal(ok[1].WaitsFor, []string{"P1"}) {
		t.Fatalf("cleaned = %+v", ok)
	}
	many := make([]Slice, MaxSlices+1)
	for i := range many {
		many[i] = sl("S" + string(rune('a'+i)))
	}
	for name, c := range map[string]struct {
		in   []Slice
		want string
	}{
		"empty":     {nil, "no slices"},
		"too many":  {many, "at most"},
		"bad id":    {[]Slice{sl("3P")}, "an id is a letter"},
		"all":       {[]Slice{sl("all")}, "kept for landing"},
		"duplicate": {[]Slice{sl("P1"), sl("P1")}, "used twice"},
		"no title":  {[]Slice{{ID: "P1"}}, "title is required"},
		"unknown":   {[]Slice{sl("P1", "P9")}, "P9, which is not a slice"},
		"self":      {[]Slice{sl("P1", "P1")}, "waits for itself"},
		"cycle":     {[]Slice{sl("P1", "P3"), sl("P2", "P1"), sl("P3", "P2")}, "circle: P1 → P3 → P2 → P1"},
		"model":     {[]Slice{{ID: "P1", Title: "t", Model: "two words"}}, "model is one word"},
		"host":      {[]Slice{{ID: "P1", Title: "t", Hosts: []string{"a b"}}}, "not a host name"},
		"spec":      {[]Slice{{ID: "P1", Title: "t", Spec: strings.Repeat("x", MaxSliceSpec+1)}}, "the spec is"},
	} {
		if _, err := CleanSlices(c.in); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
	// The briefs of a whole table are bounded too.
	big := []Slice{}
	for i := 0; i < 9; i++ {
		big = append(big, Slice{ID: "P" + string(rune('1'+i)), Title: "t", Spec: strings.Repeat("x", MaxSliceSpec)})
	}
	if _, err := CleanSlices(big); err == nil || !strings.Contains(err.Error(), "for a table") {
		t.Errorf("big table: %v", err)
	}
}

// Freezing approves every slice that is not optional, then the set's
// changes; later changes add and drop; the size follows the list.
func TestFreezeAndChangeSlices(t *testing.T) {
	p := Plan{Slices: []Slice{sl("P1"), sl("P2", "P1"), {ID: "P3", Title: "x", Optional: true}, sl("P4")}}
	if p.SlicesFrozen() || p.SliceState("P1", nil) != SliceProposed {
		t.Fatal("frozen before the set")
	}
	now := time.Now()
	p.FreezeSlices([]SliceChange{{Slice: "P4", Drop: true, Todo: "t1/D1"}, {Slice: "P9", Todo: "t1/D2"}}, now)
	if !p.SlicesFrozen() || !slices.Equal(p.Approved, []string{"P1", "P2"}) || p.Size != 2 {
		t.Fatalf("frozen = %+v", p)
	}
	if len(p.SliceChanges) != 1 {
		t.Fatalf("an unknown slice's change was recorded: %+v", p.SliceChanges)
	}
	// Frozen once: a second freeze changes nothing.
	p.FreezeSlices([]SliceChange{{Slice: "P4"}}, now)
	if len(p.Approved) != 2 {
		t.Fatalf("frozen twice: %v", p.Approved)
	}
	if !p.ApplySliceChanges([]SliceChange{{Slice: "P3"}, {Slice: "P1", Drop: true}}) || !slices.Equal(p.Approved, []string{"P2", "P3"}) || p.Size != 2 {
		t.Fatalf("after changes = %v size %d", p.Approved, p.Size)
	}
	if p.ApplySliceChanges([]SliceChange{{Slice: "P3"}}) {
		t.Fatal("adding an approved slice changed the list")
	}
	if !p.ApplySliceChanges([]SliceChange{{Slice: "P4"}}) || !slices.Equal(p.Approved, []string{"P2", "P3", "P4"}) || p.Size != 3 {
		t.Fatalf("table order = %v size %d", p.Approved, p.Size)
	}
	// A plan without a table is never touched.
	old := Plan{Size: 3}
	old.FreezeSlices([]SliceChange{{Slice: "P1"}}, now)
	if old.ApplySliceChanges([]SliceChange{{Slice: "P1"}}) || old.SlicesFrozen() || old.Size != 3 || old.Approved != nil {
		t.Fatalf("old plan = %+v", old)
	}
}

// A slice's state follows its members; "landed" is the hub's landing
// check, not a report.
func TestSliceStates(t *testing.T) {
	p := Plan{Slices: []Slice{sl("P1"), sl("P2", "P1"), sl("P3", "P2"), sl("P4")}}
	p.FreezeSlices([]SliceChange{{Slice: "P4", Drop: true}}, time.Now())
	at := time.Now()
	st := func(id string, ms ...Entry) string { return p.SliceState(id, ms) }
	if st("P1") != SliceReady || st("P2") != SliceWaiting || st("P4") != SliceDropped {
		t.Fatalf("start: %s %s %s", st("P1"), st("P2"), st("P4"))
	}
	run := Entry{ID: "h1", Slice: "P1", Status: Running}
	if st("P1", run) != SliceHandedOff {
		t.Fatal(st("P1", run))
	}
	rep := Entry{ID: "h1", Slice: "P1", Status: Finished, RoundState: RoundState{FinishedAt: &at}}
	if st("P1", rep) != SliceReported || st("P2", rep) != SliceWaiting {
		t.Fatalf("a report is not a landing: %s %s", st("P1", rep), st("P2", rep))
	}
	landed := rep
	landed.Status, landed.LandCheck = Landed, &LandCheck{OK: true, State: LandLanded}
	if st("P1", landed) != SliceLanded || st("P2", landed) != SliceReady || st("P3", landed) != SliceWaiting {
		t.Fatalf("landed: %s %s %s", st("P1", landed), st("P2", landed), st("P3", landed))
	}
	// Removed after it landed: still landed.
	gone := landed
	gone.Status = Removed
	if st("P1", gone) != SliceLanded {
		t.Fatal(st("P1", gone))
	}
	// A failed member does not count; a pending land check is not landed.
	failed := Entry{ID: "h2", Slice: "P1", Status: Failed}
	pend := rep
	pend.Status, pend.LandCheck = Landing, &LandCheck{State: LandPending}
	if st("P1", failed) != SliceReady || st("P1", pend) != SliceReported || st("P2", pend) != SliceWaiting {
		t.Fatalf("failed %s pending %s/%s", st("P1", failed), st("P1", pend), st("P2", pend))
	}
	// A dropped earlier slice is nothing to wait for.
	p.ApplySliceChanges([]SliceChange{{Slice: "P1", Drop: true}})
	if st("P2") != SliceReady || st("P1") != SliceDropped {
		t.Fatalf("dropped wait: %s %s", st("P2"), st("P1"))
	}
}

// copyPlan copies the table, so a caller cannot change the store's plan.
func TestCopyPlanSlices(t *testing.T) {
	now := time.Now()
	p := &Plan{Slices: []Slice{{ID: "P1", WaitsFor: []string{"P0"}, Hosts: []string{"a"}}}, Approved: []string{"P1"}, ApprovedAt: &now}
	c := copyPlan(p)
	c.Slices[0].WaitsFor[0], c.Slices[0].Hosts[0], c.Approved[0] = "x", "x", "x"
	if p.Slices[0].WaitsFor[0] != "P0" || p.Slices[0].Hosts[0] != "a" || p.Approved[0] != "P1" {
		t.Fatalf("shared: %+v", p)
	}
}
