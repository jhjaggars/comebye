package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// hangingPeer accepts every request and never answers, counting the checks
// and probes it was asked for.
func hangingPeer(t *testing.T) (*url.URL, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/checks") || strings.HasPrefix(r.URL.Path, "/api/probe") {
			calls.Add(1)
		}
		<-r.Context().Done()
	}))
	t.Cleanup(hang.Close)
	u, _ := url.Parse(hang.URL)
	return u, &calls
}

// markOn adds a finished worker on host whose session answered SAFE, and
// marks it ready to remove: nothing but its host's checks stands between
// it and a safe row.
func markOn(t *testing.T, s *Server, host, pane string) string {
	t.Helper()
	id := host + "/" + pane
	if _, err := s.ledger.Add(ledger.Entry{Host: host, Repo: "/r", RepoName: "proj", Branch: "b-" + pane, Base: "main", AgentID: id, PaneID: pane, AgentName: pane, Worktree: "/wt/" + pane, Status: ledger.Finished}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ledger.SetMark(ledger.Mark{AgentID: id, Host: host, PaneID: pane, Reason: "done", Ask: &ledger.Ask{State: ledger.AskSafe, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	return id
}

type removalRow struct {
	ID          string   `json:"id"`
	Safe        bool     `json:"safe"`
	Warnings    []string `json:"warnings"`
	ChecksError string   `json:"checks_error"`
	AutoVerdict *struct {
		OK  bool   `json:"ok"`
		Why string `json:"why"`
	} `json:"auto_verdict"`
}

func getRemovals(t *testing.T, s *Server, path string) ([]removalRow, time.Duration) {
	t.Helper()
	start := time.Now()
	w := do(s, "GET", path, nil, "")
	d := time.Since(start)
	if w.Code != 200 {
		t.Fatalf("%s = %d %s", path, w.Code, w.Body)
	}
	var v struct {
		Removals []removalRow `json:"removals"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v.Removals, d
}

func hasWarning(r removalRow, sub string) bool {
	for _, w := range r.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

// downFleet runs a fleet with one peer, "kv1", that never answers, and
// waits until its connection is down.
func downFleet(t *testing.T) (*fleet.Fleet, *atomic.Int32) {
	t.Helper()
	u, calls := hangingPeer(t)
	fl := fleet.New(nil, "desk", []fleet.Peer{{Name: "kv1", URLs: []*url.URL{u}}}, fleet.Options{
		ConnectTimeout: 200 * time.Millisecond, StaleAfter: 300 * time.Millisecond, ProbeEvery: time.Hour,
		ProbeTimeout: 200 * time.Millisecond, MinBackoff: 50 * time.Millisecond, MaxBackoff: 100 * time.Millisecond,
		Logf: func(string, ...any) {},
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go fl.Run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for fl.PeerDown("kv1") == "" {
		if time.Now().After(deadline) {
			t.Fatal("kv1 never went down")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fl, calls
}

// A marked worker on a peer that is down does not hold up the review: the
// hub answers at once, without calling the peer, with the row "not checked"
// and unsafe, even though the session answered SAFE.
func TestRemovalsSkipADownPeer(t *testing.T) {
	fl, calls := downFleet(t)
	s := newServer(t, Config{ReadLines: 100, Fleet: fl, StateDir: t.TempDir(), HostName: "desk"}, nil, nil)
	id := markOn(t, s, "kv1", "wC:p1")
	for _, path := range []string{"/api/removals", "/api/removals?dry=1"} {
		rows, d := getRemovals(t, s, path)
		if d > 2*time.Second {
			t.Fatalf("%s took %s", path, d)
		}
		if len(rows) != 1 || rows[0].ID != id {
			t.Fatalf("%s rows = %+v", path, rows)
		}
		r := rows[0]
		if r.Safe || !hasWarning(r, "not checked") || !strings.Contains(r.ChecksError, "kv1 is down") {
			t.Fatalf("%s row = %+v", path, r)
		}
		if strings.HasSuffix(path, "dry=1") && (r.AutoVerdict == nil || r.AutoVerdict.OK) {
			t.Fatalf("%s: the automatic removal would take it: %+v", path, r.AutoVerdict)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the down peer was asked %d times", n)
	}
}

// A peer that is up but does not answer is cut off at the per-peer wait;
// the request does not ask it again for its other rows.
func TestRemovalsCutOffASlowPeer(t *testing.T) {
	u, calls := hangingPeer(t)
	fl := fleet.New(nil, "desk", []fleet.Peer{{Name: "slow", URLs: []*url.URL{u}}}, fleet.Options{Logf: func(string, ...any) {}})
	s := newServer(t, Config{ReadLines: 100, Fleet: fl, StateDir: t.TempDir(), HostName: "desk"}, nil, nil)
	oldPeer, oldAll := removalsPeerWait, removalsWait
	removalsPeerWait, removalsWait = 300*time.Millisecond, 10*time.Second
	t.Cleanup(func() { removalsPeerWait, removalsWait = oldPeer, oldAll })
	for _, p := range []string{"w1:p1", "w2:p1", "w3:p1", "w4:p1", "w5:p1", "w6:p1"} {
		markOn(t, s, "slow", p)
	}
	rows, d := getRemovals(t, s, "/api/removals")
	if d > 3*time.Second {
		t.Fatalf("the review took %s", d)
	}
	if len(rows) != 6 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, r := range rows {
		if r.Safe || !hasWarning(r, "checks failed") {
			t.Errorf("row = %+v", r)
		}
	}
	// At most the first four, in flight together, reach the peer.
	if n := calls.Load(); n < 1 || n > 4 {
		t.Fatalf("the slow peer was asked %d times", n)
	}
}

// The review answers by its own deadline with what it has: rows whose
// checks have not finished are "not checked" and unsafe.
func TestRemovalsAnswerByTheDeadline(t *testing.T) {
	u, _ := hangingPeer(t)
	fl := fleet.New(nil, "desk", []fleet.Peer{{Name: "slow", URLs: []*url.URL{u}}}, fleet.Options{Logf: func(string, ...any) {}})
	s := newServer(t, Config{ReadLines: 100, Fleet: fl, StateDir: t.TempDir(), HostName: "desk"}, nil, nil)
	oldPeer, oldAll := removalsPeerWait, removalsWait
	removalsPeerWait, removalsWait = time.Minute, 400*time.Millisecond
	t.Cleanup(func() { removalsPeerWait, removalsWait = oldPeer, oldAll })
	id := markOn(t, s, "slow", "w1:p1")
	for _, path := range []string{"/api/removals", "/api/removals?dry=1"} {
		rows, d := getRemovals(t, s, path)
		if d > 3*time.Second {
			t.Fatalf("%s took %s", path, d)
		}
		if len(rows) != 1 || rows[0].ID != id || rows[0].Safe || !hasWarning(rows[0], "not checked") {
			t.Fatalf("%s rows = %+v", path, rows)
		}
		if strings.HasSuffix(path, "dry=1") && (rows[0].AutoVerdict == nil || rows[0].AutoVerdict.OK) {
			t.Fatalf("%s verdict = %+v", path, rows[0].AutoVerdict)
		}
	}
}

// Inspecting an agent on a peer that is down fails at once.
func TestInspectOnADownPeerFailsFast(t *testing.T) {
	fl, calls := downFleet(t)
	s := newServer(t, Config{ReadLines: 100, Fleet: fl, StateDir: t.TempDir(), HostName: "desk"}, nil, nil)
	markOn(t, s, "kv1", "wC:p1")
	start := time.Now()
	w := do(s, "GET", "/api/inspect?agent=kv1/wC:p1", nil, "")
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("inspect took %s", d)
	}
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "host_unreachable") || !strings.Contains(w.Body.String(), "not checked") {
		t.Fatalf("inspect = %d %s", w.Code, w.Body)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the down peer was asked %d times", n)
	}
}
