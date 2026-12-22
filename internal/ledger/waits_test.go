package ledger

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func planWith(id string, table ...Slice) Plan {
	return Plan{ID: id, Title: "plan " + id, Slices: table}
}

func refs(plans ...Plan) func(string) (Plan, bool) {
	return func(id string) (Plan, bool) {
		for _, p := range plans {
			if p.ID == id {
				return p, true
			}
		}
		return Plan{}, false
	}
}

// Another plan's slice is written PLAN:SLICE; the table is refused with the reason for an unknown plan or slice, the plan's own id, a cancelled plan, a dropped slice and a circle across plans.
func TestCheckSliceRefs(t *testing.T) {
	b := planWith("b1", Slice{ID: "Q1", Title: "q1", WaitsFor: []string{"a1:P1"}}, Slice{ID: "Q2", Title: "q2"})
	cancelled := planWith("c1", Slice{ID: "Z", Title: "z"})
	cancelled.Cancelled = "the user"
	dropped := planWith("d1", Slice{ID: "Y1", Title: "y1"}, Slice{ID: "Y2", Title: "y2", Optional: true})
	dropped.FreezeSlices(nil, time.Now())
	get := refs(b, cancelled, dropped)
	table := func(waits ...string) []Slice {
		return []Slice{{ID: "P1", Title: "p1", WaitsFor: waits}, {ID: "P2", Title: "p2"}}
	}
	for _, c := range []struct {
		waits []string
		want  string // "" ok
	}{
		{[]string{"b1:Q2"}, ""},
		{[]string{"P2", "b1:Q2"}, ""},
		{[]string{"nope:Q1"}, "there is no plan nope"},
		{[]string{"b1:Q9"}, "has no slice Q9"},
		{[]string{"a1:P2"}, "write P2, without the plan"},
		{[]string{"c1:Z"}, "was cancelled"},
		{[]string{"d1:Y2"}, "is dropped"},
		{[]string{"b1:Q1"}, "in a circle across plans: a1:P1 → b1:Q1 → a1:P1"},
		{[]string{"b1:"}, "PLAN:SLICE"},
	} {
		err := CheckSliceRefs("a1", table(c.waits...), get)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%v: %v", c.waits, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%v: err = %v, want %q", c.waits, err, c.want)
		}
	}
}

// Dates and versions are checked when the table is filed; an old table loads as it was.
func TestCleanSlicesNewWaits(t *testing.T) {
	for _, bad := range []string{
		`{"id":"P1","title":"a","not_before":"next week"}`,
		`{"id":"P1","title":"a","hub_runs":{"version":"dev","days":3}}`,
		`{"id":"P1","title":"a","hub_runs":{"version":"v0.5.99","days":-1}}`,
	} {
		var s Slice
		if err := json.Unmarshal([]byte(bad), &s); err != nil {
			t.Fatal(err)
		}
		if _, err := CleanSlices([]Slice{s}); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
	var s Slice
	json.Unmarshal([]byte(`{"id":"P1","title":"a","not_before":"2026-12-30","hub_runs":{"version":"v0.5.99","days":7},"waits_for":["h123:P9"]}`), &s)
	out, err := CleanSlices([]Slice{s})
	if err != nil || out[0].HubRuns.Days != 7 || out[0].WaitsFor[0] != "h123:P9" {
		t.Fatalf("%v %+v", err, out)
	}
	var old Slice
	json.Unmarshal([]byte(`{"id":"P1","title":"a"}`), &old)
	if _, err := CleanSlices([]Slice{old, {ID: "P2", Title: "b", WaitsFor: []string{"P1"}}}); err != nil {
		t.Fatal(err)
	}
	// A circle inside the table is still found when other plans are in the lists.
	_, err = CleanSlices([]Slice{{ID: "P1", Title: "a", WaitsFor: []string{"P2", "x:Y"}}, {ID: "P2", Title: "b", WaitsFor: []string{"P1"}}})
	if err == nil || !strings.Contains(err.Error(), "circle") {
		t.Fatalf("err = %v", err)
	}
}
