package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
)

// peerHubWithAgent is a hub ("desk") with one peer, "kube", whose agent runs in
// pane wS:p1 (hubPeer), and a WhoIs that names the node a relayed request
// comes from.
func peerHubWithAgent(t *testing.T) (*Server, *fakeWhoIs) {
	t.Helper()
	return peerHubWith(t, &hubPeer{})
}

func peerHubWith(t *testing.T, peer *hubPeer) (*Server, *fakeWhoIs) {
	t.Helper()
	ps := httptest.NewServer(peer)
	t.Cleanup(ps.Close)
	pu, _ := url.Parse(ps.URL)
	fl := fleet.New(nil, "desk", []fleet.Peer{{Name: "kube", URLs: []*url.URL{pu}}}, fleet.Options{Logf: func(string, ...any) {}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go fl.Run(ctx)
	who := &fakeWhoIs{}
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, Fleet: fl, AgentToken: "tok", WhoIs: who}, nil, nil)
	s.connPane = func(*http.Request) ([]string, int) { return nil, 0 }
	deadline := time.Now().Add(5 * time.Second)
	for !peerAgentArrived(s) {
		if time.Now().After(deadline) {
			t.Fatal("the peer's agent never arrived")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return s, who
}

// Acting as the user is refused from an agent's pane on any host, not only
// the hub's own: the pane is looked up on the host the request comes from,
// which is the node Tailscale Serve relayed it from (WhoIs) and the host the
// CLI says it runs on.
func TestLoginFromAnotherHostsAgentPaneIsRefused(t *testing.T) {
	s, who := peerHubWithAgent(t)
	routes := []struct{ m, p, body string }{
		{"GET", "/api/agents", ""},                      // a read as the user
		{"POST", "/api/park", `{"agent":"kube/wS:p1"}`}, // a user-only write
		{"PUT", "/api/labels", `{}`},                    // a label write (the user gate)
	}
	as := func(kv ...string) map[string]string {
		h := map[string]string{"Tailscale-User-Login": "me@example.com"}
		for i := 0; i+1 < len(kv); i += 2 {
			h[kv[i]] = kv[i+1]
		}
		return h
	}
	refused := func(w *httptest.ResponseRecorder) bool {
		return w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), "agent_origin")
	}
	for _, rt := range routes {
		// Relayed by Serve from kube, from its agent's pane.
		who.set("kube.tail.example.ts.net")
		if w := do(s, rt.m, rt.p, as("X-Forwarded-For", "100.64.0.9", HeaderAgent, "wS:p1"), rt.body); !refused(w) || !strings.Contains(w.Body.String(), "agent pane wS:p1 on kube") {
			t.Errorf("%s %s relayed from kube's agent pane = %d %s", rt.m, rt.p, w.Code, w.Body)
		}
		// Naming another host does not hide where Serve relayed it from.
		if w := do(s, rt.m, rt.p, as("X-Forwarded-For", "100.64.0.9", HeaderAgent, "wS:p1", HeaderAgentHost, "laptop"), rt.body); !refused(w) {
			t.Errorf("%s %s relayed from kube claiming laptop = %d %s", rt.m, rt.p, w.Code, w.Body)
		}
		// The host the CLI says it runs on counts, relayed or not.
		if w := do(s, rt.m, rt.p, as(HeaderAgent, "wS:p1", HeaderAgentHost, "kube"), rt.body); !refused(w) {
			t.Errorf("%s %s from kube's agent pane (its host named) = %d %s", rt.m, rt.p, w.Code, w.Body)
		}
		// The user's own shell on kube (a pane with no agent) is the user.
		if w := do(s, rt.m, rt.p, as("X-Forwarded-For", "100.64.0.9", HeaderAgent, "wZ:p9", HeaderAgentHost, "kube"), rt.body); refused(w) {
			t.Errorf("%s %s from a plain pane on kube = %d %s", rt.m, rt.p, w.Code, w.Body)
		}
		// So is a pane on a host that runs no agent in it.
		who.set("laptop.tail.example.ts.net")
		if w := do(s, rt.m, rt.p, as("X-Forwarded-For", "100.64.0.9", HeaderAgent, "wS:p1"), rt.body); refused(w) {
			t.Errorf("%s %s from the same pane id on laptop = %d %s", rt.m, rt.p, w.Code, w.Body)
		}
	}
}

func peerAgentArrived(s *Server) bool {
	for _, a := range s.fleet.Agents() {
		if a.PaneID == "wS:p1" && a.Host == "kube" {
			return true
		}
	}
	return false
}
