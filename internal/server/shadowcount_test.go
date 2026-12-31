package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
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
	// ... and explained for a session that cannot be read (knownDiffs "unknown.hold").
	uf := lifecycle.Facts{Stage: lifecycle.StageSweep, Entry: ledger.Entry{ID: "h4", AgentID: "a4", Worktree: "/w", Status: ledger.Finished}, KnownHost: true, HoldUnknown: true}
	s.shadow(siteSweep, "h4", "w4", markHub, uf, now)
	s.shadow(siteSweep, "h4", "w4", markHub, uf, now)

	if r := shadowRowOf(t, s, siteSweep, "keep"); r.Agreed != 4 || r.Explained != 0 || r.Unexplained != 0 || r.Sessions != 2 {
		t.Errorf("sweep keep: %+v", r)
	}
	if r := shadowRowOf(t, s, siteSweep, "mark"); r.Unexplained != 1 || r.Explained != 2 || r.Agreed != 0 || r.Sessions != 2 {
		t.Errorf("sweep mark: %+v", r)
	}
	// Never asked: 0, not missing.
	if r := shadowRowOf(t, s, sitePark, "park"); r.Agreed+r.Explained+r.Unexplained+r.Sessions != 0 {
		t.Errorf("park park: %+v", r)
	}
	// Agreements are no events; the differences are once-only per key.
	if n := len(s.events.query(time.Time{}, nil, 0)); n != 2 {
		t.Errorf("events: %d, want 2 (the unexplained sweep mark and the explained one)", n)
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
	if rows, _ = c2.view(); rows[0].Site != siteSweep || rows[0].Agreed != 1011 {
		t.Errorf("rows[0]: %+v", rows[0])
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
	if v.Decider != DeciderShadow || v.Since.IsZero() || v.Note == "" || len(v.Rows) != 15 {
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

// A counts file saved with rows for a site the hub does not compare loads:
// the other rows and the start time are as they were, and those rows stay in
// the file and are not shown.
func TestShadowCountsDroppedSite(t *testing.T) {
	path := filepath.Join(t.TempDir(), shadowCountsFile)
	const saved = `{"since":"2026-11-30T08:00:00Z","rows":{
		"autoclean\u0000keep":{"agreed":5,"sessions":["aa"]},
		"autoclean\u0000mark":{"explained":2,"sessions":["bb"]},
		"sweep\u0000mark":{"agreed":7,"explained":1,"sessions":["cc","dd"]},
		"park\u0000park":{"unexplained":3,"sessions":["ee"],"sessions_at_least":true}}}`
	if err := os.WriteFile(path, []byte(saved), 0o600); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	c := openShadowCounts(path)
	check := func(c *shadowCounts, sweepAgreed int) {
		t.Helper()
		rows, got := c.view()
		if !got.Equal(since) {
			t.Errorf("since %v, want %v", got, since)
		}
		for _, r := range rows {
			switch {
			case r.Site == "autoclean":
				t.Errorf("a dropped site's row is shown: %+v", r)
			case r.Site == siteSweep && r.Step == "mark" && (r.Agreed != sweepAgreed || r.Explained != 1 || r.Sessions < 2):
				t.Errorf("sweep mark: %+v", r)
			case r.Site == sitePark && r.Step == "park" && (r.Unexplained != 3 || r.Sessions != 1 || !r.AtLeast):
				t.Errorf("park park: %+v", r)
			}
		}
	}
	check(c, 7)
	c.add(siteSweep, "mark", "h1", shadowAgreed)
	c.flush()
	c2 := openShadowCounts(path)
	rows, got := c2.view()
	if !got.Equal(since) || len(rows) != 15 {
		t.Errorf("after a write: since %v, %d rows", got, len(rows))
	}
	if r := c2.rows[shadowKey("autoclean", "keep")]; r == nil || r.Agreed != 5 {
		t.Errorf("the dropped site's row in the file: %+v", r)
	}
}

// testdata/shadow-counts-before-h10a.json was written by the comebye before
// the archive.streamed difference went away: an upgrade keeps each row, that
// one's too, and the time the counting began, and goes on from there.
func TestShadowCountsFromBeforeTheStreamedRulesWentLoadUnchanged(t *testing.T) {
	saved, err := os.ReadFile("testdata/shadow-counts-before-h10a.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), shadowCountsFile)
	if err := os.WriteFile(path, saved, 0o600); err != nil {
		t.Fatal(err)
	}
	c := openShadowCounts(path)
	if want := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC); !c.since.Equal(want) {
		t.Errorf("since %v, want %v", c.since, want)
	}
	var before, after map[string]any
	c.dirty = true
	c.flush()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(saved, &before) != nil || json.Unmarshal(got, &after) != nil || !reflect.DeepEqual(before, after) {
		t.Errorf("saved counts changed:\n%s\nwas\n%s", got, saved)
	}
	rows, _ := c.view()
	n := 0
	for _, r := range rows {
		n += r.Agreed + r.Explained + r.Unexplained
	}
	if n != 41+3+7+900+55+2 { // autoclean's 12 stay in the file and are not shown
		t.Errorf("%d comparisons in the view", n)
	}
	c.add(siteArchive, "archive", "h9", shadowAgreed)
	c.flush()
	c2 := openShadowCounts(path)
	if r := c2.rows[shadowKey(siteArchive, "archive")]; !c2.since.Equal(c.since) || r.Agreed != 4 || r.Explained != 7 || len(r.Sessions) != 3 {
		t.Errorf("after one more: since %v, %+v", c2.since, r)
	}
}
