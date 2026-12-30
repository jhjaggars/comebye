package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/lifecycle"
)

// The shadow counts every comparison (shadowcount.go): agreed, explained and
// unexplained, by site and step; they survive a restart, cost few writes,
// leave the event log alone, and are not made with session_decider: old.

var (
	coordFacts = lifecycle.Facts{Stage: lifecycle.StageSweep, Agent: lifecycle.Agent{Coordinator: true}}
	keepHub    = lifecycle.Decision{Do: lifecycle.Keep, By: lifecycle.Hub}
	markHub    = lifecycle.Decision{Do: lifecycle.Mark, By: lifecycle.Hub, Why: "Sweep: x"}
)

func shadowRowOf(t *testing.T, s *Server, site, step string) shadowRow {
	t.Helper()
	rows, _ := s.shadowN.view()
	for _, r := range rows {
		if r.Site == site && r.Step == step {
			return r
		}
	}
	t.Fatalf("no row %s/%s", site, step)
	return shadowRow{}
}

func TestShadowCountsOutcomes(t *testing.T) {
	defaultIsNew(t)
	s, _, _ := coordServer(t)
	s.events = openEvents("")
	s.shadowN = openShadowCounts("")
	now := time.Now()
	for range 3 { // one session asked three times: three agreements
		s.shadow(siteSweep, "h1", "w1", keepHub, coordFacts, now)
	}
	s.shadow(siteSweep, "h2", "w2", keepHub, coordFacts, now)
	// A mark Decide keeps for a coordinator: unexplained on the sweep ...
	s.shadow(siteSweep, "h3", "w3", markHub, coordFacts, now)
	// ... and explained at the automatic clean-up (knownDiffs "coordinator").
	cf := lifecycle.Facts{Stage: lifecycle.StageMarkLanded, Agent: lifecycle.Agent{Coordinator: true}}
	s.shadow(siteAutoclean, "h4", "w4", markHub, cf, now)
	s.shadow(siteAutoclean, "h4", "w4", markHub, cf, now)

	if r := shadowRowOf(t, s, siteSweep, "keep"); r.Agreed != 4 || r.Explained != 0 || r.Unexplained != 0 || r.Sessions != 2 {
		t.Errorf("sweep keep: %+v", r)
	}
	if r := shadowRowOf(t, s, siteSweep, "mark"); r.Unexplained != 1 || r.Agreed != 0 || r.Sessions != 1 {
		t.Errorf("sweep mark: %+v", r)
	}
	if r := shadowRowOf(t, s, siteAutoclean, "mark"); r.Explained != 2 || r.Sessions != 1 {
		t.Errorf("autoclean mark: %+v", r)
	}
	// Never asked: 0, not missing.
	if r := shadowRowOf(t, s, sitePark, "park"); r.Agreed+r.Explained+r.Unexplained+r.Sessions != 0 {
		t.Errorf("park park: %+v", r)
	}
	// Agreements are no events; the differences are once-only per key.
	if n := len(s.events.query(time.Time{}, nil, 0)); n != 2 {
		t.Errorf("events: %d, want 2 (the unexplained sweep mark and the explained autoclean mark)", n)
	}
}

func TestShadowCountsOldDeciderCountsNothing(t *testing.T) {
	defaultIsNew(t)
	s, _, _ := coordServer(t)
	s.events = openEvents("")
	s.shadowN = openShadowCounts("")
	s.settings = openSettings(settingsPath(t.TempDir()))
	set := s.settings.get()
	set.SessionDecider = DeciderOld
	if _, err := s.settings.put(set, nil, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	s.shadow(siteSweep, "h1", "w1", keepHub, coordFacts, time.Now())
	s.shadow(siteSweep, "h2", "w2", markHub, coordFacts, time.Now())
	rows, _ := s.shadowN.view()
	for _, r := range rows {
		if r.Agreed+r.Explained+r.Unexplained != 0 {
			t.Errorf("counted with session_decider: old: %+v", r)
		}
	}
}

func TestShadowCountsSurviveRestartAndBatchWrites(t *testing.T) {
	defaultIsNew(t)
	path := filepath.Join(t.TempDir(), shadowCountsFile)
	clock := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c := openShadowCounts(path)
	c.now = func() time.Time { return clock }
	started := c.since
	for i := range 1000 { // a site that asks every tick
		clock = clock.Add(time.Second)
		c.add(siteSweep, "keep", "h1", shadowAgreed)
		if i%100 == 0 {
			c.add(siteSweep, "keep", "h"+string(rune('a'+i/100)), shadowAgreed)
		}
	}
	// 1000 s of counting at one write per five minutes: the first comparison,
	// then every 300 s: four or five files, not a thousand.
	if c.writes < 2 || c.writes > 5 {
		t.Errorf("writes: %d", c.writes)
	}
	c.flush() // a clean stop
	c2 := openShadowCounts(path)
	rows, since := c2.view()
	if !since.Equal(started) {
		t.Errorf("since %v, want %v", since, started)
	}
	for _, r := range rows {
		if r.Site == siteSweep && r.Step == "keep" && (r.Agreed != 1010 || r.Sessions != 11) {
			t.Errorf("after a restart: %+v", r)
		}
	}
	// And the count goes on from there.
	c2.add(siteSweep, "keep", "h1", shadowAgreed)
	if rows, _ = c2.view(); rows[2].Site != siteSweep || rows[2].Agreed != 1011 {
		t.Errorf("rows[2]: %+v", rows[2])
	}
}

func TestShadowCountsSessionsAreBounded(t *testing.T) {
	defaultIsNew(t)
	path := filepath.Join(t.TempDir(), shadowCountsFile)
	c := openShadowCounts(path)
	for i := range shadowSessionsMax + 50 {
		c.add(sitePark, "keep", "h"+time.Duration(i).String(), shadowAgreed)
	}
	c.flush()
	r := shadowRow{}
	rows, _ := c.view()
	for _, x := range rows {
		if x.Site == sitePark && x.Step == "keep" {
			r = x
		}
	}
	if r.Agreed != shadowSessionsMax+50 || r.Sessions != shadowSessionsMax || !r.AtLeast {
		t.Errorf("row: %+v", r)
	}
	b, _ := os.ReadFile(path)
	var f struct {
		Rows map[string]shadowRec `json:"rows"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	for _, rec := range f.Rows {
		if len(rec.Sessions) > shadowSessionsMax {
			t.Errorf("%d sessions on disk", len(rec.Sessions))
		}
	}
}

func TestShadowCountsRoute(t *testing.T) {
	defaultIsNew(t)
	s, _, _ := coordServer(t)
	s.events = openEvents("")
	s.shadowN = openShadowCounts("")
	s.shadow(siteSweep, "h1", "w1", keepHub, coordFacts, time.Now())
	w := httptest.NewRecorder()
	s.handleShadow(w, httptest.NewRequest(http.MethodGet, "/api/shadow", nil))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var v shadowView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Decider != DeciderShadow || v.Since.IsZero() || v.Note == "" || len(v.Rows) != 17 {
		t.Errorf("view: %+v", v)
	}
}

// On a host that forwards to a hub, the answer names the hub's address; on one
// with no hub it stays the plain "keeps no ledger".
func TestShadowNamesTheHub(t *testing.T) {
	up, err := fleet.NewUpstream("https://hub.example.ts.net", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		up   *fleet.Upstream
		want string
	}{{up, "https://hub.example.ts.net/api/shadow"}, {nil, "this instance keeps no handoff ledger"}} {
		s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, HostName: "kube", StateDir: t.TempDir(), Upstream: c.up, NoLedger: c.up == nil, AgentToken: testToken}, nil, nil)
		w := do(s, "GET", "/api/shadow", userHdr, "")
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), c.want) || !strings.Contains(w.Body.String(), "ledger_disabled") {
			t.Errorf("%d %s, want %q", w.Code, w.Body, c.want)
		}
	}
}
