package server

// The checks the hub asks a peer for, through two servers: a hub ("desk")
// and a peer ("kube") that is a real server over real git repositories,
// reached over HTTP as fleet.CallHost reaches one. Stripping keys at the
// peer stands for a peer that does not know them, and for a hub that did
// not send them.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/transcript"
)

type twoHosts struct {
	t    *testing.T
	s    *Server // the hub
	fh   *fakeLaunchHerdr
	peer *Server
	r    landedRepo

	mu      sync.Mutex
	strip   []string     // query keys the peer does not get
	dropped string       // a field the peer's checks answer lacks (see old)
	checks  []url.Values // checks calls as the peer received them
	prompts []string     // "pane: text" typed on the peer
}

// newTwoHosts builds the pair over a new repository; agents are the peer's
// panes (all idle) and hubAgents the hub's own workers' panes, beside its
// coordinator.
func newTwoHosts(t *testing.T, agents, hubAgents []string) *twoHosts {
	t.Helper()
	r := newLandedRepo(t)
	h, _ := twoHostsOver(t, r.repo, ledger.Entry{}, agents, hubAgents)
	h.r = r
	return h
}

// twoHostsOver builds the pair over the repository at repo, which must
// exist: the peer's launch roots are its parent and that of e's worktree.
// When e is not zero it goes into the hub's ledger as the peer's entry (its
// host, agent id, repository and requester are set here, all else is kept),
// and is returned. To run it over real entries: ask for a dry-run sweep
// (sweepOf) or recheck; the checks fetch the repository's origin, which
// writes its remote-tracking refs, and gh is stubbed by TestMain
// (ghRuns = realGhRuns for the real one).
func twoHostsOver(t *testing.T, repo string, e ledger.Entry, agents, hubAgents []string, peerHerdr ...*herdr.Client) (*twoHosts, ledger.Entry) {
	t.Helper()
	h := &twoHosts{t: t}
	root := []string{filepath.Dir(repo)}
	if e.Worktree != "" && filepath.Dir(e.Worktree) != root[0] {
		root = append(root, filepath.Dir(e.Worktree))
	}
	var pc *herdr.Client // without one the peer answers checks, and removes nothing
	if len(peerHerdr) > 0 {
		pc = peerHerdr[0]
	}
	h.peer = newServer(t, Config{ReadLines: 100, HostName: "kube", StateDir: t.TempDir(), LaunchRoots: root}, pc, nil)
	ph := h.peer.Handler()
	ps := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/events":
			var list []string
			for _, p := range agents {
				list = append(list, fmt.Sprintf(`{"pane_id":%q,"name":%q,"agent":"pi","agent_status":"idle"}`, p, p))
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: agents\ndata: {\"type\":\"agents\",\"version\":\"v\",\"agents\":[%s]}\n\n", strings.Join(list, ","))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			b, _ := io.ReadAll(r.Body)
			var p struct{ Text string }
			json.Unmarshal(b, &p)
			h.mu.Lock()
			h.prompts = append(h.prompts, strings.Split(r.URL.Path, "/")[3]+": "+p.Text)
			h.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			io.Copy(w, bytes.NewReader([]byte(`{"ok":true}`)))
		case r.URL.Path == "/api/checks":
			q := r.URL.Query()
			h.mu.Lock()
			for _, k := range h.strip {
				q.Del(k)
			}
			h.checks = append(h.checks, q)
			h.mu.Unlock()
			r.URL.RawQuery = q.Encode()
			h.mu.Lock()
			drop := h.dropped
			h.mu.Unlock()
			if drop == "" {
				ph.ServeHTTP(w, r)
				return
			}
			r.Header.Del("Accept-Encoding")
			rec := httptest.NewRecorder()
			ph.ServeHTTP(rec, r)
			var m map[string]any
			json.Unmarshal(rec.Body.Bytes(), &m)
			delete(m, drop)
			writeJSONStatus(w, rec.Code, m)
		default:
			ph.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(ps.Close)
	pu, _ := url.Parse(ps.URL)

	fh, client := startFakeLaunchHerdr(t)
	h.fh = fh
	list := []herdr.AgentInfo{{Name: "coordinator", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusIdle}}
	for _, p := range hubAgents {
		list = append(list, herdr.AgentInfo{Name: p, PaneID: p, Agent: "pi", Status: herdr.StatusIdle})
	}
	fh.set(func(f *fakeLaunchHerdr) { f.agents = list })
	m := managerWith(t, client, "desk", len(list))
	fl := fleet.New(m, "desk", []fleet.Peer{{Name: "kube", URLs: []*url.URL{pu}}}, fleet.Options{Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go fl.Run(ctx)
	h.s = newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), AgentToken: testToken, Fleet: fl, LaunchRoots: root}, client, m)
	h.s.askPoll, h.s.askWait = 10*time.Millisecond, 100*time.Millisecond
	t.Cleanup(h.s.asking.Wait)
	waitFor(t, func() bool { return len(fl.Agents()) == len(list)+len(agents) })
	if err := h.s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	if e.Worktree == "" && e.Status == "" {
		return h, e
	}
	e.Host, e.AgentID, e.Repo, e.ReplyTo = "kube", "kube/"+e.PaneID, repo, &ledger.Ref{AgentID: "desk/w1:p1"}
	as := e
	as.Status = ledger.Running
	added, err := h.s.ledger.Add(as)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := h.s.ledger.Fixture(added.ID, func(x *ledger.Entry) { *x = e; x.ID = added.ID })
	if err != nil {
		t.Fatal(err)
	}
	return h, got
}

// without makes the peer not get these keys from now on.
func (h *twoHosts) without(keys ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.strip = keys
}

// old makes the peer answer its checks without field from now on, as one
// from before it would.
func (h *twoHosts) old(field string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropped = field
}

// asked lists the values of key in the checks calls the peer received.
func (h *twoHosts) asked(key string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, q := range h.checks {
		if v := q.Get(key); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// worker adds a running worker on host, on branch w of the repository (or
// another branch, with a worktree of its own).
func (h *twoHosts) worker(host, pane, branch string, mod func(*ledger.Entry)) ledger.Entry {
	h.t.Helper()
	wt := h.r.wt
	if branch != "w" {
		wt = filepath.Join(filepath.Dir(h.r.repo), branch)
		git(h.t, h.r.repo, "worktree", "add", "-q", "-b", branch, wt, "main")
	}
	e := ledger.Entry{Host: host, Repo: h.r.repo, RepoName: "proj", Branch: branch, Base: "main", AgentID: host + "/" + pane, PaneID: pane,
		AgentName: pane, Worktree: wt, Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}}
	if mod != nil {
		mod(&e)
	}
	e, err := h.s.ledger.Add(e)
	if err != nil {
		h.t.Fatal(err)
	}
	return e
}

func (h *twoHosts) report(e ledger.Entry, text string, ago time.Duration) {
	h.t.Helper()
	if _, ok, _ := h.s.ledger.Report(e.AgentID, text, time.Now().Add(-ago)); !ok {
		h.t.Fatal("report refused")
	}
}

func (h *twoHosts) land(e ledger.Entry) ledger.Entry {
	h.t.Helper()
	if code, out := land(h.t, h.s, `{"agent_id":"`+e.AgentID+`","note":"ok"}`); code != 200 {
		h.t.Fatalf("land = %d %v", code, out)
	}
	return h.get(e)
}

func (h *twoHosts) get(e ledger.Entry) ledger.Entry {
	g, _ := h.s.ledger.Get(e.ID)
	return g
}

// recheck makes the hub check e's landing now.
func (h *twoHosts) recheck(e ledger.Entry) ledger.Entry {
	h.t.Helper()
	h.s.coord.mu.Lock()
	delete(h.s.coord.landSched, e.ID)
	h.s.coord.mu.Unlock()
	settleOnce(h.t, h.s)
	return h.get(e)
}

// ---- also ----

// Each way an approved tip reaches (or does not reach) the base, for a
// worktree that still holds it and one that moved on to origin/main, with
// and without `also` reaching the peer: the latter is what the hub did
// before it forwarded the key.
func TestPeerLandingAlso(t *testing.T) {
	type shape struct {
		name  string
		land  func(t *testing.T, r landedRepo)
		tip   string // overrides the approved tip ("" keeps it)
		holds string // status when the worktree still holds the tip, both ways
		// status when the worktree moved to origin/main and dropped its branch
		before, after ledger.Status
	}
	const landed, failed = ledger.Landed, ledger.Finished
	shapes := []shape{
		{name: "fast-forwarded", before: landed, after: landed, holds: string(landed),
			land: func(t *testing.T, r landedRepo) {
				git(t, r.repo, "merge", "-q", "--ff-only", "w")
				git(t, r.repo, "push", "-q", "origin", "main")
			}},
		{name: "rebased in another checkout", before: landed, after: landed, holds: string(landed),
			land: func(t *testing.T, r landedRepo) { r.landCherryPick(t) }},
		{name: "squash-merged", before: landed, after: failed, holds: string(failed),
			land: func(t *testing.T, r landedRepo) {
				git(t, r.repo, "merge", "-q", "--squash", "w")
				git(t, r.repo, "commit", "-q", "-m", "squashed")
				git(t, r.repo, "push", "-q", "origin", "main")
			}},
		{name: "rebased, a conflict resolved", before: landed, after: failed, holds: string(failed),
			land: func(t *testing.T, r landedRepo) {
				r.edit(t, r.repo, 3, "someone else's change of the same line")
				r.edit(t, r.repo, 3, "the two changes, resolved by hand")
				r.edit(t, r.repo, 4, "the worker's second change")
				git(t, r.repo, "push", "-q", "origin", "main")
			}},
		{name: "approved tip unknown on the host", before: landed, after: failed, tip: strings.Repeat("ab", 20),
			land: func(t *testing.T, r landedRepo) { r.landCherryPick(t) }},
	}
	for _, sh := range shapes {
		for _, moved := range []bool{false, true} {
			for _, sent := range []bool{false, true} {
				name := fmt.Sprintf("%s/moved=%v/also=%v", sh.name, moved, sent)
				t.Run(name, func(t *testing.T) {
					if !moved && sh.holds == "" {
						t.Skip("only for a worktree that moved on")
					}
					h := newTwoHosts(t, []string{"w2:p1"}, nil)
					e := h.worker("kube", "w2:p1", "w", nil)
					h.r.edit(t, h.r.wt, 3, "the worker's change")
					if sh.name != "rebased in another checkout" && sh.tip == "" {
						h.r.edit(t, h.r.wt, 4, "the worker's second change")
					}
					h.report(e, "## Summary\ndone", time.Hour)
					if !sent {
						h.without("also")
					}
					e = h.land(e)
					if sh.tip != "" {
						h.s.ledger.Fixture(e.ID, func(x *ledger.Entry) { a := *x.Approval; a.Tip = sh.tip; x.Approval = &a })
					}
					sh.land(t, h.r)
					if moved {
						git(t, h.r.wt, "fetch", "-q", "origin")
						git(t, h.r.wt, "switch", "-q", "--detach", "origin/main")
						git(t, h.r.wt, "branch", "-q", "-D", "w")
					}
					h.report(e, "landed", 10*time.Minute)
					g := h.recheck(e)
					want := ledger.Status(sh.holds)
					if moved {
						want = sh.before
						if sent {
							want = sh.after
						}
					}
					lc := g.LandCheck
					if lc == nil || g.Status != want || lc.OK != (want == landed) {
						t.Fatalf("status %s, want %s: %+v", g.Status, want, lc)
					}
					t.Logf("%s: %s, unmerged %d: %s", name, g.Status, lc.Unmerged, lc.Verdict)
					if got := len(h.asked("also")) > 0; got != sent {
						t.Fatalf("also reached the peer: %v, want %v", got, sent)
					}
				})
			}
		}
	}
}

// ---- landcmd, verify, cihead ----

func TestPeerLandCmd(t *testing.T) {
	for _, old := range []bool{false, true} {
		h := newTwoHosts(t, []string{"w2:p1"}, nil)
		h.r.pushConf(t, "land_check = 'tools/ci/prelanding.sh'\n")
		e := h.worker("kube", "w2:p1", "w", nil)
		h.r.edit(t, h.r.wt, 3, "the worker's change")
		h.report(e, "## Summary\ndone", time.Hour)
		want := "tools/ci/prelanding.sh"
		if old {
			h.without("landcmd")
			want = ""
		}
		if g := h.land(e); g.Approval.LandCmd != want {
			t.Errorf("older peer %v: land_cmd = %q, want %q", old, g.Approval.LandCmd, want)
		}
	}
}

func (h *twoHosts) hubCheck(e ledger.Entry) hubCheck {
	h.t.Helper()
	w := do(h.s, "GET", "/api/ledger/"+e.ID+"/hubcheck", userHdr, "")
	var out hubCheck
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		h.t.Fatalf("hubcheck = %d %s", w.Code, w.Body)
	}
	return out
}

func itemsOf(c hubCheck, kind string) string {
	var out []string
	for _, i := range c.Items {
		if i.Kind == kind {
			out = append(out, i.State+": "+i.Text)
		}
	}
	return strings.Join(out, "; ")
}

func TestPeerHubCheckVerifiesCommitsAndCI(t *testing.T) {
	defer func(old func(context.Context, string, string) ([]byte, error)) { ghRuns = old }(ghRuns)
	ghRuns = func(context.Context, string, string) ([]byte, error) {
		return []byte(`[{"status":"completed","conclusion":"failure","url":"https://ci/1","name":"test"}]`), nil
	}
	h := newTwoHosts(t, nil, nil)
	e := h.worker("kube", "w2:p1", "w", nil)
	own := h.r.edit(t, h.r.wt, 3, "the worker's change")
	h.report(e, "## Summary\ncommitted "+own+" and 0123456789abcdef, CI is green", time.Hour)

	c := h.hubCheck(e)
	if got := itemsOf(c, "commit"); !strings.Contains(got, "on the branch, not in") || !strings.Contains(got, "bad: 0123456789ab") {
		t.Errorf("commits = %q", got)
	}
	if got := itemsOf(c, "ci"); !strings.HasPrefix(got, "bad: the report says CI is green, but CI failed") {
		t.Errorf("ci = %q", got)
	}
	h.without("verify", "cihead")
	c = h.hubCheck(e)
	if got := itemsOf(c, "commit"); got != "" {
		t.Errorf("older peer: commits = %q", got)
	}
	if got := itemsOf(c, "ci"); got != "info: the report says CI is green; the hub has no CI result for the head" {
		t.Errorf("older peer: ci = %q", got)
	}
}

// ---- ci, reverts, and the landing slot ----

// ciRun is what one step of a landing left behind.
func (h *twoHosts) ciRun(e ledger.Entry, notices *int) string {
	g := h.get(e)
	if g.Callback != nil && g.Callback.State == ledger.CallbackPending {
		*notices++
		h.s.ledger.CallbackDone(g.ID, g.Callback.At, ledger.CallbackDelivered, "desk/w1:p1", time.Now())
	}
	ci, revert, told := "-", "", false
	if g.LandCheck != nil && g.LandCheck.CI != nil {
		ci, revert, told = string(g.LandCheck.CI.State), string(g.LandCheck.CI.Revert), g.LandCheck.CI.Told
	}
	slot := "free"
	if q := h.s.queueStateOf(e.AgentID); q != nil && q.Turn {
		slot = "held"
	}
	return fmt.Sprintf("%s ci=%s revert=%s told=%v slot=%s notices=%d watched=%d", g.Status, ci, revert, told, slot, *notices, len(h.s.ledger.LandingsToCheck()))
}

// New landings on a peer go as on the hub's own host, step for step: CI
// running, green, red then rerun green, red then reverted, and none; the
// slot is held while the worker is on its turn and freed by its report; the
// next in the queue is told once.
func TestPeerLandingCIAsOnTheHubsHost(t *testing.T) {
	const (
		running = `[{"status":"in_progress","conclusion":"","url":"https://ci/1","name":"test"}]`
		green   = `[{"status":"completed","conclusion":"success","url":"https://ci/1","name":"test"}]`
		red     = `[{"status":"completed","conclusion":"failure","url":"https://ci/1","name":"test"}]`
		none    = `[]`
	)
	var mu sync.Mutex
	runs := ""
	defer func(old func(context.Context, string, string) ([]byte, error)) { ghRuns = old }(ghRuns)
	ghRuns = func(context.Context, string, string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		return []byte(runs), nil
	}
	set := func(v string) { mu.Lock(); runs = v; mu.Unlock() }

	flows := []struct {
		name   string
		during []string // CI while the worker is on its turn
		revert bool     // it then reverts
		after  []string // CI once it has reported
		want   string   // the last step
	}{
		{"running, then green", []string{running, green}, false, []string{green}, "ci=success"},
		{"red, then a rerun green", []string{red, running, green}, false, []string{green}, "ci=success"},
		{"red, then reverted", []string{red, red}, true, []string{red}, "ci=failure revert=yes told=true"},
		{"no CI", []string{none}, false, []string{none}, "ci=none"},
	}
	for _, f := range flows {
		t.Run(f.name, func(t *testing.T) {
			trace := map[string][]string{}
			for _, host := range []string{"desk", "kube"} {
				panes := []string{"w2:p1", "w3:p1"}
				var h *twoHosts
				if host == "kube" {
					h = newTwoHosts(t, panes, nil)
				} else {
					h = newTwoHosts(t, nil, panes)
				}
				e := h.worker(host, "w2:p1", "w", nil)
				next := h.worker(host, "w3:p1", "x", nil)
				h.r.edit(t, h.r.wt, 3, "the worker's change")
				h.r.edit(t, next.Worktree, 20, "the next worker's change")
				h.report(e, "## Summary\ndone", time.Hour)
				h.report(next, "## Summary\ndone", time.Hour)
				set(f.during[0])
				e = h.land(e)
				h.land(next)
				sha := h.r.landCherryPick(t)
				git(t, h.r.wt, "fetch", "-q", "origin")

				notices := 0
				step := func(what string) {
					h.recheck(e)
					h.s.advanceLandQueues()
					trace[host] = append(trace[host], what+": "+h.ciRun(e, &notices))
				}
				step("push seen")
				for _, v := range f.during {
					set(v)
					step("on its turn")
					step("again")
				}
				if f.revert {
					git(t, h.r.repo, "revert", "--no-edit", sha)
					git(t, h.r.repo, "push", "-q", "origin", "main")
					step("reverted")
				}
				h.report(e, "## Summary\nlanded", 0)
				h.s.advanceLandQueues()
				for _, v := range f.after {
					set(v)
					step("reported")
					step("again")
				}
				last := trace[host][len(trace[host])-1]
				if !strings.Contains(last, f.want) || !strings.Contains(last, "slot=free") {
					t.Errorf("%s ends %q, want %q and the slot free", host, last, f.want)
				}
				// "You're up" reaches the next worker once.
				count := func() int {
					h.mu.Lock()
					got := slices.Clone(h.prompts)
					h.mu.Unlock()
					if host == "desk" {
						h.fh.mu.Lock()
						got = nil
						for _, c := range h.fh.calls {
							if c.Method == "agent.prompt" {
								got = append(got, fmt.Sprint(c.Params))
							}
						}
						h.fh.mu.Unlock()
					}
					n := 0
					for _, p := range got {
						if strings.Contains(p, "You're up") {
							n++
						}
					}
					return n
				}
				waitFor(t, func() bool { h.s.deliverQueue(h.s.fleet.Agents()); return count() > 0 })
				h.s.advanceLandQueues()
				h.s.deliverQueue(h.s.fleet.Agents())
				h.s.waitBackground()
				if n := count(); n != 1 {
					t.Errorf("%s: the next worker was told %d times", host, n)
				}
				if host == "kube" && (len(h.asked("ci")) == 0 || len(h.asked("reverts")) == 0) {
					t.Error("ci and reverts did not reach the peer")
				}
			}
			desk, kube := strings.Join(trace["desk"], "\n"), strings.Join(trace["kube"], "\n")
			if desk != kube {
				t.Errorf("the peer's landing goes differently\nhub's own host:\n%s\npeer:\n%s", desk, kube)
			}
			t.Log("\n" + kube)
		})
	}
}

// A peer that does not know ci or reverts: nothing is recorded or told, as
// before.
func TestPeerLandingCIOlderPeer(t *testing.T) {
	defer func(old func(context.Context, string, string) ([]byte, error)) { ghRuns = old }(ghRuns)
	ghRuns = func(context.Context, string, string) ([]byte, error) {
		return []byte(`[{"status":"completed","conclusion":"success"}]`), nil
	}
	h := newTwoHosts(t, []string{"w2:p1"}, nil)
	h.without("ci", "reverts")
	e := h.worker("kube", "w2:p1", "w", nil)
	h.r.edit(t, h.r.wt, 3, "the worker's change")
	h.report(e, "## Summary\ndone", time.Hour)
	e = h.land(e)
	h.r.landCherryPick(t)
	h.report(e, "landed", 10*time.Minute)
	notices := 0
	var last string
	for range 3 {
		h.recheck(e)
		last = h.ciRun(e, &notices)
	}
	if want := "landed ci=- revert= told=false slot=free notices=1 watched=1"; last != want {
		t.Fatalf("got %q, want %q", last, want)
	}
}

// After the upgrade: entries that landed long ago have no CI state, and
// nothing is read or told for them, in a plan still open or not. One that
// landed just before is read once and told once.
func TestPeerOldLandedEntriesStayAsleep(t *testing.T) {
	defer func(old func(context.Context, string, string) ([]byte, error)) { ghRuns = old }(ghRuns)
	var mu sync.Mutex
	var read []string
	ghRuns = func(_ context.Context, _, sha string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		read = append(read, sha)
		return []byte(`[{"status":"completed","conclusion":"failure","url":"https://ci/1"}]`), nil
	}
	h := newTwoHosts(t, []string{"w2:p1", "w3:p1", "w4:p1", "w5:p1"}, nil)
	plan, err := h.s.ledger.AddPlan(ledger.Plan{Title: "p", Size: 2, Lifecycle: true, Approved: []string{"S1", "S2"},
		Slices: []ledger.Slice{{ID: "S1"}, {ID: "S2"}}, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	tip := h.r.edit(t, h.r.wt, 3, "landed work")
	git(t, h.r.repo, "merge", "-q", "--ff-only", "w")
	git(t, h.r.repo, "push", "-q", "origin", "main")
	landedAgo := func(pane, branch string, ago time.Duration, mod func(*ledger.Entry)) ledger.Entry {
		return h.worker("kube", pane, branch, func(e *ledger.Entry) {
			e.Status = ledger.Landed
			e.Origin = "github.com/acme/proj"
			e.Approval = &ledger.Approval{Base: "main", Tip: tip}
			e.LandCheck = &ledger.LandCheck{At: time.Now().Add(-ago), OK: true, State: ledger.LandLanded, Base: "origin/main"}
			e.FinalReport = "## Summary\nlanded"
			if mod != nil {
				mod(e)
			}
		})
	}
	old := landedAgo("w2:p1", "w", 21*24*time.Hour, nil)
	inPlan := landedAgo("w3:p1", "b", 3*24*time.Hour, func(e *ledger.Entry) { e.PlanID, e.Slice = plan.ID, "S1" })
	justPast := landedAgo("w4:p1", "c", ciStopAfter+time.Minute, nil)
	for range 3 {
		for _, e := range []ledger.Entry{old, inPlan, justPast} {
			h.recheck(e)
		}
		h.s.evalPlans()
		h.s.advanceLandQueues()
	}
	for _, e := range []ledger.Entry{old, inPlan, justPast} {
		g := h.get(e)
		if g.LandCheck.CI != nil || g.Callback != nil || g.Status != ledger.Landed {
			t.Errorf("%s woke: %s ci %+v callback %+v", e.AgentID, g.Status, g.LandCheck.CI, g.Callback)
		}
	}
	if p, _ := h.s.ledger.GetPlan(plan.ID); p.Outcome != "" || p.Callback != nil {
		t.Errorf("the plan moved: %q %+v", p.Outcome, p.Callback)
	}
	if got := h.asked("ci"); len(got) != 0 || len(read) != 0 {
		t.Errorf("CI read for old entries: %v %v", got, read)
	}

	fresh := landedAgo("w5:p1", "d", time.Minute, nil)
	notices := 0
	var last string
	for range 3 {
		h.recheck(fresh)
		last = h.ciRun(fresh, &notices)
	}
	if len(read) != 1 || notices != 1 || !strings.Contains(last, "ci=failure") {
		t.Errorf("fresh: %d reads, %d notices: %s", len(read), notices, last)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.prompts) != 0 {
		t.Errorf("a worker was typed to: %v", h.prompts)
	}
}

// ---- landed (the sweep) ----

// A sweep on the hub marks a peer's landed session with no commit of its own
// whose approved tip is on origin's default branch, and leaves one whose tip
// is not there. A peer that does not know `landed` proves nothing.
func TestPeerSweepRecordedLanding(t *testing.T) {
	for _, olderPeer := range []bool{false, true} {
		h := newTwoHosts(t, nil, nil)
		side := filepath.Join(filepath.Dir(h.r.repo), "side")
		git(t, h.r.repo, "worktree", "add", "-q", "--detach", side, "main")
		there := h.r.edit(t, side, 5, "the approved work, pushed")
		git(t, side, "push", "-q", "origin", there+":main")
		notThere := h.r.edit(t, side, 7, "approved work that never left")
		landedWith := func(pane, branch, tip string) ledger.Entry {
			return h.worker("kube", pane, branch, func(e *ledger.Entry) {
				e.Status = ledger.Landed
				e.Approval = &ledger.Approval{Base: "main", Tip: tip}
				e.LandCheck = &ledger.LandCheck{At: time.Now().Add(-48 * time.Hour), OK: true, Base: "origin/main"}
			})
		}
		proven := landedWith("w2:p1", "w", there)
		unproven := landedWith("w3:p1", "x", notThere)
		if olderPeer {
			h.without("landed")
		}
		sweepOf(t, h.s, `{}`)
		want := ledger.ReadyToRemove
		if olderPeer {
			want = ledger.Landed
		}
		if g := h.get(proven); g.Status != want {
			t.Errorf("older peer %v: tip on origin: %s, want %s", olderPeer, g.Status, want)
		}
		if g := h.get(unproven); g.Status != ledger.Landed || g.Mark != nil {
			t.Errorf("older peer %v: tip not on origin: %s %+v", olderPeer, g.Status, g.Mark)
		}
		if got := h.asked("landed"); !olderPeer && len(got) != 2 {
			t.Errorf("landed reached the peer %d times", len(got))
		}
	}
}

// The usual self-landing: the worker rebases its own branch onto a base
// that moved, and pushes it. The approved tip is then the commit before the
// rebase. Where its patch is still the same, the landing holds. Where the
// base changed a line next to it (even with no conflict), or a conflict was
// resolved, no commit on the base is equivalent to what was approved, and
// the landing is not called landed, as on the hub's own host.
func TestPeerLandingAlsoAfterTheWorkerRebased(t *testing.T) {
	for _, c := range []struct {
		name     string
		upstream int // the line the base changed meanwhile
		want     ledger.Status
	}{
		{"a far line", 30, ledger.Landed},
		{"a line two below, no conflict", 5, ledger.Finished},
		{"the same line, resolved", 3, ledger.Finished},
	} {
		for _, host := range []string{"desk", "kube"} {
			for _, sent := range []bool{false, true} {
				if host == "desk" && !sent {
					continue // the hub's own host never lacked the key
				}
				name := fmt.Sprintf("%s/%s/also=%v", c.name, host, sent)
				t.Run(name, func(t *testing.T) {
					var h *twoHosts
					if host == "kube" {
						h = newTwoHosts(t, []string{"w2:p1"}, nil)
					} else {
						h = newTwoHosts(t, nil, []string{"w2:p1"})
					}
					e := h.worker(host, "w2:p1", "w", nil)
					h.r.edit(t, h.r.wt, 3, "the worker's change")
					h.report(e, "## Summary\ndone", time.Hour)
					if !sent {
						h.without("also")
					}
					e = h.land(e)
					h.r.edit(t, h.r.repo, c.upstream, "someone else's change")
					git(t, h.r.repo, "push", "-q", "origin", "main")
					git(t, h.r.wt, "fetch", "-q", "origin")
					if c.upstream == 3 {
						// a conflict: reset, and commit the two changes merged
						git(t, h.r.wt, "reset", "-q", "--hard", "origin/main")
						h.r.edit(t, h.r.wt, 3, "both changes, resolved by hand")
					} else {
						git(t, h.r.wt, "rebase", "-q", "origin/main")
					}
					git(t, h.r.wt, "push", "-q", "origin", "w:main")
					h.report(e, "landed", 10*time.Minute)
					g := h.recheck(e)
					want := c.want
					if !sent {
						want = ledger.Landed
					}
					if g.Status != want {
						t.Errorf("status %s, want %s: %+v", g.Status, want, g.LandCheck)
					}
					t.Logf("%s: %s", name, g.LandCheck.Verdict)
				})
			}
		}
	}
}

// realGhRuns is the real gh call: TestMain stubs it for the whole package.
var realGhRuns = ghRuns

// A slow forge does not make a peer's check unreadable: gh is cut off by the
// peer's own limit, and the rest of the check arrives. The sweep asks for no
// CI at all.
func TestPeerSlowForge(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out gh's 20 s limit")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	defer func(old func(context.Context, string, string) ([]byte, error)) { ghRuns = old }(ghRuns)
	ghRuns = realGhRuns
	h := newTwoHosts(t, nil, nil)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	e := h.worker("kube", "w2:p1", "w", nil)
	own := h.r.edit(t, h.r.wt, 3, "the worker's change")
	h.report(e, "## Summary\ncommitted "+own, time.Hour)

	start := time.Now()
	c := h.hubCheck(e)
	if c.Note != "" || itemsOf(c, "commit") == "" || itemsOf(c, "ci") != "" {
		t.Errorf("slow forge: note %q items %+v", c.Note, c.Items)
	}
	if d := time.Since(start); d < 19*time.Second || d > 35*time.Second {
		t.Errorf("took %s, want about gh's 20 s", d)
	}

	start = time.Now()
	sweepOf(t, h.s, `{"dry_run":true}`)
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the sweep waited on the forge: %s", d)
	}
	if got := h.asked("ci"); len(got) != 0 {
		t.Errorf("the sweep asked for CI: %v", got)
	}
}

// A worktree and branch removed with nothing pushed: the repository's
// fallback looks for the approved tip only when `also` reaches the peer.
func TestPeerLandingAlsoWorktreeRemoved(t *testing.T) {
	for _, sent := range []bool{false, true} {
		h := newTwoHosts(t, []string{"w2:p1"}, nil)
		e := h.worker("kube", "w2:p1", "w", nil)
		h.r.edit(t, h.r.wt, 3, "work that never leaves")
		h.report(e, "## Summary\ndone", time.Hour)
		if !sent {
			h.without("also")
		}
		e = h.land(e)
		git(t, h.r.repo, "worktree", "remove", "--force", h.r.wt)
		git(t, h.r.repo, "branch", "-q", "-D", "w")
		h.report(e, "landed", 10*time.Minute)
		g := h.recheck(e)
		t.Logf("also=%v: %s: %s", sent, g.Status, g.LandCheck.Verdict)
		want := ledger.Landed
		if sent {
			want = ledger.Finished
		}
		if g.Status != want {
			t.Errorf("also=%v: %s, want %s", sent, g.Status, want)
		}
	}
}

// A landing recorded weeks ago, with no CI state, on a peer: what the hub
// does with it. No CI is read, no slot taken, nothing typed and no notice,
// whatever its status since. The one thing that does change is the sweep,
// for a worktree with no commit of its own whose approved tip is on origin:
// it is marked, and its idle session asked what is left. One with commits of
// its own on the base is marked with or without `landed`.
func TestPeerWeeksOldLanding(t *testing.T) {
	defer func(old func(context.Context, string, string) ([]byte, error)) { ghRuns = old }(ghRuns)
	var reads sync.Map
	ghRuns = func(_ context.Context, _, sha string) ([]byte, error) {
		reads.Store(sha, true)
		return []byte(`[{"status":"completed","conclusion":"failure"}]`), nil
	}
	oldEntry := func(wt, branch, tip string, status ledger.Status) ledger.Entry {
		at := time.Now().Add(-21 * 24 * time.Hour)
		return ledger.Entry{RepoName: "proj", Branch: branch, Base: "main", PaneID: "w2:p1", AgentName: "old", Worktree: wt,
			Status: status, Origin: "github.com/acme/proj",
			LandingState: ledger.LandingState{
				Approval:  &ledger.Approval{Base: "main", Tip: tip, At: at},
				LandCheck: &ledger.LandCheck{At: at, OK: true, State: ledger.LandLanded, Base: "origin/main"},
			},
			RoundState: ledger.RoundState{FinalReport: "## Summary\nlanded", FinishedAt: &at, ReportSource: "explicit"}}
	}
	repoWith := func(t *testing.T, own bool) (landedRepo, string) {
		r := newLandedRepo(t)
		if own {
			tip := r.edit(t, r.wt, 3, "the worker's own commit")
			git(t, r.repo, "merge", "-q", "--ff-only", "w")
			git(t, r.repo, "push", "-q", "origin", "main")
			return r, tip
		}
		side := filepath.Join(filepath.Dir(r.repo), "side")
		git(t, r.repo, "worktree", "add", "-q", "--detach", side, "main")
		tip := r.edit(t, side, 5, "work committed elsewhere")
		git(t, side, "push", "-q", "origin", tip+":main")
		return r, tip
	}
	for _, status := range []ledger.Status{ledger.Landed, ledger.ReadyToRemove, ledger.Removed, ledger.Archived} {
		for _, own := range []bool{false, true} {
			r, tip := repoWith(t, own)
			h, e := twoHostsOver(t, r.repo, oldEntry(r.wt, "w", tip, status), []string{"w2:p1"}, nil)
			for range 3 {
				h.recheck(e)
				h.s.evalPlans()
				h.s.advanceLandQueues()
			}
			h.s.waitBackground()
			g := h.get(e)
			h.mu.Lock()
			typed := len(h.prompts)
			h.mu.Unlock()
			n := 0
			reads.Range(func(any, any) bool { n++; return true })
			if g.Status != status || g.LandCheck.CI != nil || g.Callback != nil || h.s.queueStateOf(e.AgentID) != nil || typed != 0 || n != 0 || len(h.asked("ci")) != 0 {
				t.Errorf("%s own=%v: %s ci %+v callback %+v typed %d gh %d", status, own, g.Status, g.LandCheck.CI, g.Callback, typed, n)
			}
		}
	}
	for _, own := range []bool{false, true} {
		for _, sent := range []bool{false, true} {
			r, tip := repoWith(t, own)
			h, e := twoHostsOver(t, r.repo, oldEntry(r.wt, "w", tip, ledger.Landed), []string{"w2:p1"}, nil)
			h.s.latest = func(context.Context, string, string) *transcript.Latest {
				return &transcript.Latest{Text: "NOTHING LEFT", Time: time.Now().UTC().Format(time.RFC3339Nano), BackgroundKnown: true}
			}
			if !sent {
				h.without("landed")
			}
			res := sweepOf(t, h.s, `{}`)
			h.s.asking.Wait()
			h.s.waitBackground()
			g := h.get(e)
			h.mu.Lock()
			typed := slices.Clone(h.prompts)
			h.mu.Unlock()
			class, reason := classOf(res, e.AgentID)
			t.Logf("own=%v landed=%v: %s (%s %q), typed into the session %d", own, sent, g.Status, class, reason, len(typed))
			marked := own || sent
			if (g.Status == ledger.ReadyToRemove) != marked {
				t.Errorf("own=%v landed=%v: %s, marked want %v", own, sent, g.Status, marked)
			}
		}
	}
}
