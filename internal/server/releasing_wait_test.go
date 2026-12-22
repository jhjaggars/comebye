package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// A release pass starts a queued worker in the background. waitBackground
// must not return while that worker is still starting, even when the pass
// was held at the point before it counts the worker (the pass is itself
// background work, so the wait covers what it starts).
func TestWaitBackgroundCoversWorkStartedByAReleasePass(t *testing.T) {
	peer := &workerPeer{}
	var inflight atomic.Bool
	entered := make(chan struct{})
	gate := make(chan struct{})
	var once sync.Once
	ps := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/api/worker" {
			inflight.Store(true)
			once.Do(func() { close(entered) })
			<-gate
			defer inflight.Store(false)
		}
		peer.ServeHTTP(w, r)
	}))
	t.Cleanup(ps.Close)
	pu, _ := url.Parse(ps.URL)
	fl := fleet.New(nil, "desk", []fleet.Peer{{Name: "kube", URLs: []*url.URL{pu}}}, fleet.Options{Logf: func(string, ...any) {}})
	s := newServer(t, Config{ReadLines: 100, Fleet: fl, StateDir: t.TempDir()}, nil, nil)
	t.Cleanup(s.waitBackground)
	var open sync.Once
	openGate := func() { open.Do(func() { close(gate) }) }
	t.Cleanup(openGate) // before waitBackground (cleanups run last-in first)

	q, err := s.ledger.Add(ledger.Entry{Host: "kube", Repo: "/home/k/code/proj", RepoName: "proj", Branch: "feat/x", Kind: "claude",
		Brief: "Implement it.", From: "coordinator", Status: ledger.Waiting})
	if err != nil {
		t.Fatal(err)
	}

	// Hold the pass just before it counts the worker it starts.
	s.coord.mu.Lock()
	locked := true
	defer func() {
		if locked {
			s.coord.mu.Unlock()
		}
	}()
	s.kickQueued()
	waitedInflight := make(chan bool, 1)
	go func() {
		s.waitBackground()
		waitedInflight <- inflight.Load()
	}()
	s.coord.mu.Unlock()
	locked = false

	<-entered // the pass started the worker and it is mid-request
	s.releasing.Wait()
	select {
	case in := <-waitedInflight:
		t.Fatalf("waitBackground returned (worker in flight = %v) before the worker a release pass started had finished (entry %s)", in, q.ID)
	case <-time.After(100 * time.Millisecond): // it is still waiting, as it must
	}
	openGate()
	if in := <-waitedInflight; in {
		t.Fatal("waitBackground returned with the worker still in flight")
	}
}
