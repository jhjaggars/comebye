package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// The mark over HTTP: who may set it, how each refusal reads, and what the
// plan shows with it and after it is undone.
func TestPlanReplacedRoute(t *testing.T) {
	s, _, _ := coordServer(t)
	p := ownedPlan(t, s, "desk/w1:p1")
	now := time.Now()
	add := func(e ledger.Entry, ago time.Duration) string {
		t.Helper()
		e.PlanID, e.RepoName, e.CreatedAt = p.ID, "proj", now.Add(-ago)
		got, err := s.ledger.Add(e)
		if err != nil {
			t.Fatal(err)
		}
		return got.ID
	}
	// The replacement is on another host than the attempt it replaces.
	failed := add(ledger.Entry{Host: "desk", Branch: "feat/a", Status: ledger.Failed, Error: "no agent"}, time.Hour)
	did := add(ledger.Entry{Host: "lab", Branch: "feat/a-again", Status: ledger.Running, AgentID: "lab/w8:p1"}, time.Minute)
	path := "/api/plans/" + p.ID + "/replaced"
	mark := `{"entry":"` + failed + `","by":"` + did + `"}`

	for name, hdr := range map[string]map[string]string{"another agent": agentHdr("w2:p1"), "no pane": agentHdr("")} {
		if w := do(s, "POST", path, hdr, mark); w.Code != 403 || !strings.Contains(w.Body.String(), "not_plan_owner") {
			t.Fatalf("%s = %d %s", name, w.Code, w.Body)
		}
	}
	for _, c := range []struct {
		body string
		code int
		want string
	}{
		{`{"entry":"` + failed + `"}`, 400, "bad_request"},
		{`{"entry":"` + failed + `","by":"x","undo":true}`, 400, "bad_request"},
		{`{"entry":"h000","by":"` + did + `"}`, 404, "no such handoff in this plan: h000; `comebye plan show "},
		{`{"entry":"` + failed + `","by":"h000"}`, 404, "unknown_handoff"},
		{`{"entry":"` + did + `","by":"` + failed + `"}`, 409, "only a failed handoff can be replaced: "},
		{`{"entry":"` + failed + `","by":"` + failed + `"}`, 400, "replacement_self"},
		{`{"entry":"` + failed + `","undo":true}`, 409, "not_replaced"},
	} {
		if w := do(s, "POST", path, userHdr, c.body); w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s = %d %s, want %d %s", c.body, w.Code, w.Body, c.code, c.want)
		}
	}

	view := func(body string, hdr map[string]string) planView {
		t.Helper()
		w := do(s, "POST", path, hdr, body)
		if w.Code != 200 {
			t.Fatalf("%s = %d %s", body, w.Code, w.Body)
		}
		var r struct {
			Plan planView `json:"plan"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r.Plan
	}
	onBoard := func() bool {
		t.Helper()
		w := do(s, "GET", "/api/board", userHdr, "")
		if w.Code != 200 {
			t.Fatalf("board = %d %s", w.Code, w.Body)
		}
		return strings.Contains(w.Body.String(), failed)
	}
	if !onBoard() {
		t.Fatal("the failed handoff is not on the board before the mark")
	}
	v := view(mark, agentHdr("w1:p1")) // the owner
	if onBoard() {
		t.Fatal("the replaced handoff is still shown as failed on the board")
	}
	if len(v.Members) != 1 || v.Members[0].ID != did || len(v.Replaced) != 1 {
		t.Fatalf("marked = %+v %+v", v.Members, v.Replaced)
	}
	if r := v.Replaced[0]; r.ID != failed || r.By != did || r.ByBranch != "feat/a-again" || r.ByHost != "lab" || r.Who == "" {
		t.Fatalf("replaced = %+v", r)
	}
	v = view(`{"entry":"`+failed+`","undo":true}`, userHdr)
	if len(v.Members) != 2 || len(v.Replaced) != 0 {
		t.Fatalf("undone = %+v %+v", v.Members, v.Replaced)
	}
}
