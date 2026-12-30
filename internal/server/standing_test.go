package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// A standing worker that reported is held by every sweep, and says why; once
// its role is cleared (or never was), the sweep marks it as before (#154).
func TestSweepHeldByStanding(t *testing.T) {
	f := newSweepFix(t)
	id := f.ids["merged"]
	e, _ := f.s.ledger.ByAgent(id)
	at := time.Now().Add(-time.Hour)
	if _, _, err := f.s.ledger.Fixture(e.ID, func(x *ledger.Entry) {
		x.ReportSource, x.FinalReport, x.ReportAt = "explicit", "standing by", &at
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.ledger.SetStanding(e.ID, "drives the open PRs; daily check"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		r := sweepOf(t, f.s, `{}`)
		if cl, why := classOf(r, id); cl != SweepSkip || !strings.Contains(why, "held: standing (drives the open PRs; daily check)") {
			t.Fatalf("sweep %d: %s %q", i+1, cl, why)
		}
		if st := statusOf(f.s, id); st != ledger.Finished {
			t.Fatalf("sweep %d marked it: %s", i+1, st)
		}
	}
	if _, err := f.s.ledger.SetStanding(e.ID, ""); err != nil {
		t.Fatal(err)
	}
	if cl, why := classOf(sweepOf(t, f.s, `{}`), id); cl != SweepReady {
		t.Fatalf("cleared: %s %q", cl, why)
	}
}

// The route sets and clears a role, by name; it needs the agent token and a
// role to set. A loop implies standing, and `loop clear` clears both.
func TestStandingRoute(t *testing.T) {
	r := newLoopRig(t, "")
	hdr := agentHdr("w1:p1")
	if w := do(r.s, "POST", "/api/handoffs/pr-watch/standing", nil, `{"standing":"x"}`); w.Code == 200 {
		t.Fatal("unauthenticated standing set allowed")
	}
	if w := do(r.s, "POST", "/api/handoffs/pr-watch/standing", hdr, `{"standing":"  "}`); w.Code != 400 {
		t.Fatalf("empty role: %d %s", w.Code, w.Body)
	}
	if w := do(r.s, "POST", "/api/handoffs/nobody/standing", hdr, `{"standing":"x"}`); w.Code != 404 {
		t.Fatalf("unknown name: %d %s", w.Code, w.Body)
	}
	w := do(r.s, "POST", "/api/handoffs/pr-watch/standing", hdr, `{"standing":"drives the\nopen PRs"}`)
	if w.Code != 200 {
		t.Fatalf("set: %d %s", w.Code, w.Body)
	}
	var got struct {
		Entry ledger.Entry `json:"entry"`
	}
	json.Unmarshal(w.Body.Bytes(), &got)
	if got.Entry.Standing != "drives the open PRs" {
		t.Fatalf("answer: %s", w.Body)
	}
	if e, _ := r.s.ledger.Get(r.id); e.Standing != "drives the open PRs" || e.StandingRole() != "drives the open PRs" {
		t.Fatalf("after set: %+v", e)
	}
	if w := do(r.s, "POST", "/api/handoffs/pr-watch/standing", hdr, `{"clear":true}`); w.Code != 200 {
		t.Fatalf("clear: %d %s", w.Code, w.Body)
	}
	if e, _ := r.s.ledger.Get(r.id); e.Standing != "" || e.StandingRole() != "" {
		t.Fatalf("after clear: %+v", e)
	}

	// A loop is standing; clearing the declared role leaves the loop's.
	do(r.s, "POST", "/api/handoffs/pr-watch/standing", hdr, `{"standing":"shepherd"}`)
	if w := do(r.s, "POST", "/api/handoffs/pr-watch/loop", hdr, `{"every":"2h","loop":"run a shepherd pass"}`); w.Code != 200 {
		t.Fatalf("loop set: %d %s", w.Code, w.Body)
	}
	do(r.s, "POST", "/api/handoffs/pr-watch/standing", hdr, `{"clear":true}`)
	if e, _ := r.s.ledger.Get(r.id); e.StandingRole() != "run a shepherd pass" {
		t.Fatalf("a loop no longer implies standing: %+v", e)
	}
	do(r.s, "POST", "/api/handoffs/pr-watch/standing", hdr, `{"standing":"shepherd"}`)
	if w := do(r.s, "POST", "/api/handoffs/pr-watch/loop", hdr, `{"clear":true}`); w.Code != 200 {
		t.Fatalf("loop clear: %d %s", w.Code, w.Body)
	}
	if e, _ := r.s.ledger.Get(r.id); e.Standing != "" || e.Loop != "" || e.StandingRole() != "" {
		t.Fatalf("loop clear left a role: %+v", e)
	}
}

// The handoff records a standing role; a queued step carries it to its start.
func TestHandoffStanding(t *testing.T) {
	if got := cleanStanding("  drives\tthe\n open PRs  "); got != "drives the open PRs" {
		t.Fatalf("clean = %q", got)
	}
	if got := []rune(cleanStanding(strings.Repeat("x", 500))); len(got) != standingMax {
		t.Fatalf("clipped to %d runes", len(got))
	}
	b := handoffBody{Standing: "x"}
	if raw, _ := json.Marshal(b); !strings.Contains(string(raw), `"standing":"x"`) {
		t.Fatalf("body: %s", raw)
	}
}

// The hub does not park a standing worker (nor a loop worker, which is
// standing too).
func TestParkBlockStanding(t *testing.T) {
	s, _, page, _ := chatHub(t)
	s.initParkMode(24*time.Hour, ParkModeAuto)
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	a := chatAgent(t, s, page, 30*time.Hour, now)
	if why := s.parkBlock(context.Background(), a, 24*time.Hour, now, holdOpts{}); why != "" {
		t.Fatalf("blocked before: %s", why)
	}
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", Branch: "ops/shepherd", AgentID: a.ID, PaneID: a.PaneID, AgentName: a.Name, Status: ledger.Finished, LoopState: ledger.LoopState{Standing: "watches the PRs"}})
	if err != nil {
		t.Fatal(err)
	}
	if why := s.parkBlock(context.Background(), a, 24*time.Hour, now, holdOpts{}); !strings.Contains(why, "held: standing (watches the PRs)") {
		t.Fatalf("standing: %q", why)
	}
	s.ledger.Fixture(e.ID, func(x *ledger.Entry) { x.Standing, x.Loop = "", "watch PR 7" })
	if why := s.parkBlock(context.Background(), a, 24*time.Hour, now, holdOpts{}); !strings.Contains(why, "held: a hub loop") {
		t.Fatalf("loop: %q", why)
	}
	s.ledger.Fixture(e.ID, func(x *ledger.Entry) { x.Loop = "" })
	if why := s.parkBlock(context.Background(), a, 24*time.Hour, now, holdOpts{}); why != "" {
		t.Fatalf("cleared, still blocked: %s", why)
	}
}

// The board names a handoff's standing role (declared, or its loop) for the
// "standing" chip.
func TestBoardStanding(t *testing.T) {
	s, _, _ := todoServer(t)
	add := func(name, standing, loop string) string {
		e, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: "/r/proj", RepoName: "proj", Branch: "ops/" + name, AgentName: name, Status: ledger.Running, LoopState: ledger.LoopState{Standing: standing, Loop: loop}})
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	want := map[string]string{
		add("declared", "drives the PRs", ""): "drives the PRs",
		add("looping", "", "watch PR 7"):      "watch PR 7",
		add("plain", "", ""):                  "",
	}
	v := getBoard(t, s, userHdr)
	seen := 0
	for _, l := range v.Lanes {
		for _, it := range l.Items {
			if w, ok := want[it.ID]; ok {
				seen++
				if it.Standing != w {
					t.Errorf("%s: standing %q, want %q", it.Title, it.Standing, w)
				}
			}
		}
	}
	if seen != len(want) {
		t.Fatalf("saw %d of %d handoffs", seen, len(want))
	}
}
