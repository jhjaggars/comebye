package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agenttoken"
)

// gateHub is a hub that gates one route: 428 with an approval until the
// call carries it approved, then the route's answer, once.
type gateHub struct {
	mu     sync.Mutex
	states []string // the approval's state on each read, the last repeating
	reads  int
	spent  bool
	calls  []string // "METHOD path approval"
}

func (g *gateHub) serve(t *testing.T, route string, ok answer) *Env {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		g.mu.Lock()
		defer g.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method+" "+r.URL.Path == "GET /api/approvals/ap_g1" {
			st := g.states[min(g.reads, len(g.states)-1)]
			g.reads++
			io.WriteString(w, `{"approval":{"id":"ap_g1","state":"`+st+`"}}`)
			return
		}
		g.calls = append(g.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get(headerApproval))
		if r.Method+" "+r.URL.Path != route {
			w.WriteHeader(404)
			return
		}
		if r.Header.Get(headerApproval) == "ap_g1" && !g.spent && g.states[min(g.reads, len(g.states))-1] == "approved" {
			g.spent = true
			w.WriteHeader(ok.code)
			io.WriteString(w, ok.body)
			return
		}
		if r.Header.Get(headerApproval) != "" {
			w.WriteHeader(403)
			io.WriteString(w, `{"code":"approval_refused","message":"that approval was already used"}`)
			return
		}
		w.WriteHeader(428)
		io.WriteString(w, `{"code":"approval_required","message":"this action needs your passkey","text":"peer-remove w1","approval":{"id":"ap_g1","state":"pending","expires_at":"2026-11-03T09:02:00Z"},"todo":{"id":"t0123456789"}}`)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	agenttoken.LoadOrCreate(dir)
	m := map[string]string{"COMEBYE_URL": srv.URL, "COMEBYE_STATE_DIR": dir, "COMEBYE_LOGIN": "me@example.com"}
	var out, errb strings.Builder
	return &Env{Stdout: &out, Stderr: &errb, Stdin: strings.NewReader(""),
		Getenv: func(k string) string { return m[k] }, Hostname: func() (string, error) { return "laharl", nil },
		Now: func() time.Time { return time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC) }, Sleep: func(time.Duration) {}}
}

// TestPeerRemoveWaitsForPasskey: a gated peer remove says what to approve,
// waits while the approval is pending, and sends the call again with it.
func TestPeerRemoveWaitsForPasskey(t *testing.T) {
	g := &gateHub{states: []string{"pending", "pending", "approved"}}
	e := g.serve(t, "DELETE /api/peers/w1", answer{204, ``})
	if code := run(e, "peer", "remove", "w1"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.Stderr)
	}
	errs := e.Stderr.(*strings.Builder).String()
	if !strings.Contains(errs, `approve "peer-remove w1"`) || !strings.Contains(errs, "t0123456789") || !strings.Contains(e.Stdout.(*strings.Builder).String(), "Peer w1 removed.") {
		t.Fatalf("stderr %q stdout %q", errs, e.Stdout)
	}
	if want := []string{"DELETE /api/peers/w1 ", "DELETE /api/peers/w1 ap_g1"}; strings.Join(g.calls, "|") != strings.Join(want, "|") || g.reads != 3 {
		t.Fatalf("calls %q, %d reads", g.calls, g.reads)
	}
}

// TestPeerAddGateRefused: a declined or expired approval does nothing more.
func TestPeerAddGateRefused(t *testing.T) {
	for _, st := range []string{"denied", "expired"} {
		g := &gateHub{states: []string{"pending", st}}
		e := g.serve(t, "POST /api/peers", answer{201, `{"name":"w1"}`})
		if code := run(e, "peer", "add", "w1", "https://w1.example"); code == 0 {
			t.Fatalf("%s: exit 0", st)
		}
		if len(g.calls) != 1 || !strings.Contains(e.Stderr.(*strings.Builder).String(), "nothing was done") {
			t.Fatalf("%s: calls %q stderr %q", st, g.calls, e.Stderr)
		}
	}
	// Never answered: it gives up after the approval's life.
	g := &gateHub{states: []string{"pending"}}
	e := g.serve(t, "POST /api/peers", answer{201, `{"name":"w1"}`})
	if code := run(e, "peer", "add", "w1", "https://w1.example"); code == 0 || len(g.calls) != 1 || g.reads > int(gateWaitMax/gatePoll)+2 {
		t.Fatalf("unanswered: exit %d, calls %q, %d reads", code, g.calls, g.reads)
	}
}
