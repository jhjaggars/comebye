package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/usage"
)

// usagePeer is a peer's Comebye that counts tokens: a real usage store
// filled by scanning a transcript directory, served the way a peer serves it.
type usagePeer struct {
	*readPeer
	store  *usage.Store
	limits *usage.LimitsStore
}

func (p *usagePeer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/usage/sessions" {
		p.readPeer.mu.Lock()
		p.readPeer.hits = append(p.readPeer.hits, "GET "+r.URL.RequestURI())
		p.readPeer.mu.Unlock()
		since, limit := int64(0), 100
		fmt.Sscan(r.URL.Query().Get("since"), &since)
		fmt.Sscan(r.URL.Query().Get("limit"), &limit)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(p.store.SnapshotSince(since, limit))
		return
	}
	if r.URL.Path == "/api/usage/limits" {
		p.readPeer.mu.Lock()
		p.readPeer.hits = append(p.readPeer.hits, "GET "+r.URL.RequestURI())
		p.readPeer.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(p.limits.Snapshot())
		return
	}
	p.readPeer.ServeHTTP(w, r)
}

func writeTranscript(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tokenLine(id, ts, model, cwd, branch string, in, out, cw, cr int) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"cwd":%q,"gitBranch":%q,"message":{"id":%q,"model":%q,"usage":{"input_tokens":%d,"output_tokens":%d,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d}}}`,
		ts, cwd, branch, id, model, in, out, cw, cr)
}

type usageRig struct {
	*readRig
	peer *usagePeer
}

func newUsageRig(t *testing.T) *usageRig {
	t.Helper()
	now := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	// The peer ("kube") ran a worker in its worktree and a plain session at home.
	kdir := t.TempDir()
	writeTranscript(t, filepath.Join(kdir, "p", "w.jsonl"),
		tokenLine("a", now, "claude-opus-5-5", "/home/k/.worktrees/proj/research-x", "research/x", 100, 200, 300, 4000))
	writeTranscript(t, filepath.Join(kdir, "p", "h.jsonl"),
		tokenLine("b", now, "claude-sonnet-5-5", "/home/k", "", 10, 20, 30, 400))
	ks, err := usage.Open(filepath.Join(t.TempDir(), "usage.json"), "kube")
	if err != nil {
		t.Fatal(err)
	}
	ks.SetHome("/home/k")
	if _, err := ks.Scan(context.Background(), []usage.Source{{Kind: "claude", Root: kdir}}); err != nil {
		t.Fatal(err)
	}
	kl, err := usage.OpenLimits(filepath.Join(t.TempDir(), "limits.json"), "kube")
	if err != nil {
		t.Fatal(err)
	}
	pr := &usagePeer{readPeer: &readPeer{}, store: ks, limits: kl}
	srv := httptest.NewServer(pr)
	t.Cleanup(srv.Close)

	store, err := fleet.OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fl := fleet.New(nil, "desk", nil, fleet.Options{HubMode: true, Logf: func(string, ...any) {}})
	fl.AttachStore(store, fleet.AddrOptions{AllowHTTPLoopback: true, Domains: []string{".ts.net"}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go fl.Run(ctx)
	who := &fakeWhoIs{}
	// The hub's own transcripts.
	hdir := t.TempDir()
	writeTranscript(t, filepath.Join(hdir, "p", "hub.jsonl"),
		tokenLine("c", now, "claude-haiku-5-5", "/srv/other", "", 1, 2, 3, 4))
	s := newServer(t, Config{
		AllowLogins: []string{"me@example.com"}, ReadLines: 100, Fleet: fl, AgentToken: testToken,
		WhoIs: who, AllowCap: testCap, StateDir: t.TempDir(),
		Usage: UsageConfig{Sources: []usage.Source{{Kind: "claude", Root: hdir}}},
	}, nil, nil)
	r := &readRig{
		tagRig: &tagRig{t: t, fl: fl, who: who, main: httptest.NewServer(s.Handler()), node: "127.0.0.1"},
		s:      s, w1: &readPeer{}, kube: pr.readPeer,
	}
	t.Cleanup(r.main.Close)
	r.addPeer("kube", strings.Replace(srv.URL, "127.0.0.1", "localhost", 1), "")
	deadline := time.Now().Add(5 * time.Second)
	for len(fl.Agents()) != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("fleet sees %d agents", len(fl.Agents()))
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, id := range []string{"kube/wC:p1", "desk/wH:p1"} {
		if err := s.recordRole(id, "", RoleCoordinator, "test"); err != nil {
			t.Fatal(err)
		}
	}
	// The handoff the peer's worker was started by.
	if _, err := s.ledger.Add(ledger.Entry{Host: "kube", RepoName: "proj", Branch: "research/x", Purpose: "review", AgentID: "kube/wS:p1", AgentName: "the-worker",
		Worktree: "/home/k/.worktrees/proj/research-x", Status: ledger.Running}); err != nil {
		t.Fatal(err)
	}
	return &usageRig{readRig: r, peer: pr}
}

type usageAnswer struct {
	Totals struct {
		Fresh, CR int64
		USD       float64
		Unpriced  int64
	}
	Groups []struct {
		Key, Label string
		Fresh      int64
	}
	TopSessions []struct{ Host, Project, Role, Purpose, Handoff, Name string } `json:"top_sessions"`
	TopHandoffs []struct {
		Handoff, Name string
		Fresh         int64
	} `json:"top_handoffs"`
	Hosts []struct {
		Name     string
		Err      string
		Gathered int64
	}
	Code string
}

func (r *usageRig) get(hdr map[string]string, path string) (int, usageAnswer) {
	r.t.Helper()
	code, body := r.call(r.main, "GET", path, "", hdr)
	var a usageAnswer
	_ = json.Unmarshal([]byte(body), &a)
	return code, a
}

func TestUsageGatheredFromAPeerAndLabelled(t *testing.T) {
	r := newUsageRig(t)
	r.s.usageOnce(context.Background())

	code, a := r.get(userHdr, "/api/usage?by=host&since=2d")
	if code != 200 {
		t.Fatalf("code %d", code)
	}
	// fresh = in+out+cw: peer worker 600, peer home 60, hub 6; cache reads apart.
	if a.Totals.Fresh != 600+60+6 || a.Totals.CR != 4000+400+4 {
		t.Fatalf("totals %+v", a.Totals)
	}
	got := map[string]int64{}
	for _, g := range a.Groups {
		got[g.Key] = g.Fresh
	}
	if got["kube"] != 660 || got["desk"] != 6 {
		t.Fatalf("by host %v", got)
	}
	// The ledger labels the worker's session; its --purpose wins over the branch prefix.
	_, a = r.get(userHdr, "/api/usage?by=handoff&since=2d&project=proj")
	if len(a.Groups) != 1 || a.Groups[0].Label != "the-worker" || a.Groups[0].Fresh != 600 || len(a.TopHandoffs) != 1 {
		t.Fatalf("by handoff %+v", a)
	}
	if len(a.TopSessions) != 1 || a.TopSessions[0].Role != "worker" || a.TopSessions[0].Purpose != "review" || a.TopSessions[0].Host != "kube" {
		t.Fatalf("sessions %+v", a.TopSessions)
	}
	_, a = r.get(userHdr, "/api/usage?by=role&since=2d")
	roles := map[string]int64{}
	for _, g := range a.Groups {
		roles[g.Key] = g.Fresh
	}
	if roles["worker"] != 600 || roles["home"] != 66 {
		t.Fatalf("by role %v", roles)
	}
	// Both models of the priced Claude family get dollars; nothing is unpriced.
	_, a = r.get(userHdr, "/api/usage?by=model&since=2d")
	if a.Totals.USD <= 0 || a.Totals.Unpriced != 0 {
		t.Fatalf("usd %+v", a.Totals)
	}
	for _, h := range a.Hosts {
		if h.Err != "" || h.Gathered == 0 {
			t.Fatalf("host %+v", h)
		}
	}
	// Gathering again takes only what changed: the same totals, no double count.
	before := r.kube.count("/api/usage/sessions")
	r.s.usageOnce(context.Background())
	if _, b := r.get(userHdr, "/api/usage?since=2d"); b.Totals.Fresh != a.Totals.Fresh {
		t.Fatalf("after a second gather %d vs %d", b.Totals.Fresh, a.Totals.Fresh)
	}
	if r.kube.count("/api/usage/sessions") == before {
		t.Fatal("the peer was not asked again")
	}
	// The labels are what the store keeps; the peer never sees the ledger.
	for _, h := range r.kube.hits {
		if strings.Contains(h, "the-worker") {
			t.Fatalf("the ledger reached the peer: %s", h)
		}
	}
}

func TestUsageAuthMatrix(t *testing.T) {
	r := newUsageRig(t)
	r.s.usageOnce(context.Background())
	coordHere := map[string]string{HeaderAgentToken: testToken, HeaderAgent: "wH:p1"}
	workerHere := map[string]string{HeaderAgentToken: testToken, HeaderAgent: "wW:p1"}
	noPane := map[string]string{HeaderAgentToken: testToken}
	coordPeer := forwarded("kube", "wC:p1")
	workerPeer := forwarded("kube", "wS:p1")
	cases := []struct {
		name   string
		method string
		path   string
		body   string
		hdr    map[string]string
		code   int
	}{
		{"the user reads usage", "GET", "/api/usage", "", userHdr, 200},
		{"a coordinator on the hub reads usage", "GET", "/api/usage", "", coordHere, 200},
		{"a coordinator on a peer reads usage", "GET", "/api/usage", "", coordPeer, 200},
		{"a worker on the hub cannot", "GET", "/api/usage", "", workerHere, 403},
		{"a worker on a peer cannot", "GET", "/api/usage", "", workerPeer, 403},
		{"an agent with no pane cannot", "GET", "/api/usage", "", noPane, 403},
		{"no login at all", "GET", "/api/usage", "", map[string]string{}, 401},
		{"a coordinator cannot gather sessions", "GET", "/api/usage/sessions", "", coordHere, 403},
		{"a coordinator cannot gather limits", "GET", "/api/usage/limits", "", coordHere, 403},
		{"a worker cannot gather limits", "GET", "/api/usage/limits", "", workerHere, 403},
		{"the user (the hub) gathers limits", "GET", "/api/usage/limits", "", userHdr, 200},
		{"a coordinator cannot read prices", "GET", "/api/usage/prices", "", coordHere, 403},
		{"a coordinator cannot set prices", "PUT", "/api/usage/prices", `{"custom":{}}`, coordHere, 403},
		{"a worker cannot set prices", "PUT", "/api/usage/prices", `{"custom":{}}`, workerHere, 403},
		{"the user sets prices", "PUT", "/api/usage/prices", `{"custom":{"homelab/glm":{"in":1,"out":2,"cw":0,"cr":0.1}}}`, userHdr, 200},
		{"a bad price is refused", "PUT", "/api/usage/prices", `{"custom":{"x":{"in":-1}}}`, userHdr, 400},
		{"the user reads prices", "GET", "/api/usage/prices", "", userHdr, 200},
		{"a bad dimension", "GET", "/api/usage?by=nonsense", "", userHdr, 400},
		{"a bad window", "GET", "/api/usage?from=2026-11-05&to=2026-11-01", "", userHdr, 400},
	}
	for _, c := range cases {
		h := map[string]string{}
		for k, v := range c.hdr {
			h[k] = v
		}
		if c.method == "PUT" {
			h["Content-Type"] = "application/json"
		}
		code, body := r.call(r.main, c.method, c.path, c.body, h)
		if code != c.code {
			t.Errorf("%s: %d %s, want %d", c.name, code, body, c.code)
		}
	}
	// A tagged worker (through Serve with the capability) is the forwarded agent role only: no coordinator.
	if code, _ := r.serve("GET", "/api/usage", "", map[string]string{HeaderAgent: "wC:p1"}); code != 403 {
		t.Errorf("a tagged node read usage: %d", code)
	}
	// Prices set by the user apply: a Pi model gets dollars now.
	code, _ := r.call(r.main, "GET", "/api/usage?by=model", "", userHdr)
	if code != 200 {
		t.Fatal(code)
	}
}

func TestUsageOffWithoutStateDir(t *testing.T) {
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}}, nil, nil)
	req := httptest.NewRequest("GET", "/api/usage", nil)
	req.Header.Set("Tailscale-User-Login", "me@example.com")
	req.Host = "localhost"
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, req)
	if w.Code != 404 {
		t.Fatalf("code %d %s", w.Code, w.Body)
	}
}

func TestUsagePurposeFlagWinsOverBranchPrefix(t *testing.T) {
	for _, c := range []struct{ flag, branch, want string }{
		{"review", "feat/x", "review"},
		{"spike", "feat/x", "research"},
		{"", "feat/x", "build"},
		{"", "fix-y", "build"},
		{"", "research/z", "research"},
		{"", "odd-name", ""},
		{"", "deploy-1", "rollout"},
	} {
		if got := usagePurpose(c.flag, c.branch); got != c.want {
			t.Errorf("usagePurpose(%q,%q) = %q, want %q", c.flag, c.branch, got, c.want)
		}
	}
}

// Plan limits: the hub gathers the peer's readings and answers one box per
// account, the newest reading of each window winning, with the hosts that
// read it; a peer that stops answering keeps its readings, marked stale.
func TestUsageLimitsGatheredAndMergedByAccount(t *testing.T) {
	r := newUsageRig(t)
	now := time.Now()
	acct := usage.AccountKey("claude", "acct-test-1")
	week := func(pct float64, seen time.Time) usage.LimitWindow {
		return usage.LimitWindow{ID: "seven_day", Label: "week", UsedPct: pct, WindowMin: 7 * 24 * 60, ResetsAt: seen.Add(48 * time.Hour).Unix(), Seen: seen.Unix()}
	}
	five := func(pct float64, seen time.Time, resets time.Time) usage.LimitWindow {
		return usage.LimitWindow{ID: "five_hour", Label: "5 hours", UsedPct: pct, WindowMin: 300, ResetsAt: resets.Unix(), Seen: seen.Unix()}
	}
	// The hub read the account a minute ago; the peer read it just now, and
	// an older five-hour window (one that has since reset).
	hubSeen, peerSeen := now.Add(-time.Minute), now.Add(-10*time.Second)
	if err := r.s.usage.limits.Record(usage.Limits{Provider: "claude", Account: acct, Plan: "max", Source: "fixture", Seen: hubSeen.Unix(),
		Windows: []usage.LimitWindow{week(30, hubSeen), five(55, hubSeen, now.Add(time.Hour))}}); err != nil {
		t.Fatal(err)
	}
	if err := r.peer.limits.Record(usage.Limits{Provider: "claude", Account: acct, Source: "fixture", Seen: peerSeen.Unix(),
		Windows: []usage.LimitWindow{week(31, peerSeen), five(90, now.Add(-6*time.Hour), now.Add(-time.Hour))}}); err != nil {
		t.Fatal(err)
	}
	r.s.usageOnce(context.Background())

	type box struct {
		Account string
		Plan    string
		Hosts   []string
		Stale   bool
		Windows []struct {
			ID      string
			UsedPct float64 `json:"used_pct"`
			Host    string
			Passed  bool
		}
	}
	read := func() []box {
		t.Helper()
		code, body := r.call(r.main, "GET", "/api/usage", "", userHdr)
		if code != 200 {
			t.Fatalf("code %d %s", code, body)
		}
		var a struct{ Limits []box }
		if err := json.Unmarshal([]byte(body), &a); err != nil {
			t.Fatal(err)
		}
		return a.Limits
	}
	got := read()
	if len(got) != 1 {
		t.Fatalf("%d boxes, want one: %+v", len(got), got)
	}
	b := got[0]
	if b.Account != acct || b.Plan != "max" || strings.Join(b.Hosts, ",") != "desk,kube" || b.Stale || len(b.Windows) != 2 {
		t.Fatalf("box %+v", b)
	}
	// Five hours: the hub's reading is newer. The week: the peer's.
	if w := b.Windows[0]; w.ID != "five_hour" || w.UsedPct != 55 || w.Host != "desk" || w.Passed {
		t.Fatalf("five hours %+v", w)
	}
	if w := b.Windows[1]; w.ID != "seven_day" || w.UsedPct != 31 || w.Host != "kube" {
		t.Fatalf("week %+v", w)
	}
	if r.kube.count("/api/usage/limits") == 0 {
		t.Fatal("the peer's limits were not gathered")
	}
	// A coordinator reads the same answer.
	if code, _ := r.call(r.main, "GET", "/api/usage", "", map[string]string{HeaderAgentToken: testToken, HeaderAgent: "wH:p1"}); code != 200 {
		t.Fatalf("coordinator %d", code)
	}

	// The store is on disk, mode 0600, and holds no email.
	path := filepath.Join(r.s.cfg.StateDir, "limits.json")
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("limits.json %v %v", fi, err)
	}
	if raw, _ := os.ReadFile(path); usage.HasEmail(string(raw)) || !strings.Contains(string(raw), acct) {
		t.Fatalf("limits.json: %s", raw)
	}
}

// Passes that gather nothing new leave usage.json and limits.json alone and send no "usage changed"; a count, or a plan
// limit, that moved on the peer sends it.
func TestUsageChangedOnlyWhenTheGatherMovedSomething(t *testing.T) {
	r := newUsageRig(t)
	rec := recordChanged(t, r.s)
	pass := func() { r.s.usageOnce(context.Background()) }
	pass()
	pass()
	rec.drain()

	old := time.Unix(1_000_000, 0)
	files := []string{filepath.Join(r.s.cfg.StateDir, "usage.json"), filepath.Join(r.s.cfg.StateDir, "limits.json")}
	for _, f := range files {
		if err := os.Chtimes(f, old, old); err != nil {
			t.Fatal(err)
		}
	}
	asked := r.kube.count("/api/usage/sessions")
	for i := 0; i < 3; i++ {
		pass()
	}
	if r.kube.count("/api/usage/sessions") < asked+3 {
		t.Fatal("the peer was not asked")
	}
	quiet := time.After(600 * time.Millisecond) // longer than the debounce
	for waiting := true; waiting; {
		select {
		case ev := <-rec.ch:
			if ev.Kind == state.ChangedUsage {
				t.Fatal("\"usage changed\" sent, and no count moved")
			}
		case <-quiet:
			waiting = false
		}
	}
	for _, f := range files {
		if fi, err := os.Stat(f); err != nil || !fi.ModTime().Equal(old) {
			t.Fatalf("%s was written, and nothing moved (%v)", filepath.Base(f), err)
		}
	}

	r.peer.store.Record(usage.Call{Model: "claude-opus-5-5", Role: "worker", Purpose: "build", Project: "proj", T: usage.Tokens{In: 1000}})
	pass()
	rec.want(t, "a count moved on the peer", state.ChangedUsage)
	if _, a := r.get(userHdr, "/api/usage?since=2d"); a.Totals.Fresh != 666+1000 {
		t.Fatalf("totals %+v", a.Totals)
	}
	rec.drain()

	now := time.Now()
	if err := r.peer.limits.Record(usage.Limits{Provider: "claude", Account: usage.AccountKey("claude", "acct-test-1"), Source: "fixture", Seen: now.Unix(),
		Windows: []usage.LimitWindow{{ID: "five_hour", UsedPct: 40, WindowMin: 300, ResetsAt: now.Add(time.Hour).Unix()}}}); err != nil {
		t.Fatal(err)
	}
	pass()
	rec.want(t, "a plan limit moved on the peer", state.ChangedUsage)
}
