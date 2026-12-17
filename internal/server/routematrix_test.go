package server

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
)

var updateRouteMatrix = flag.Bool("update-route-matrix", false, "rewrite testdata/routematrix.golden")

// The route × caller matrix: every registered route, called as every kind
// of caller, with what it answers. The golden file is the record of who may
// call what; a change to it is a change of who may do what, so it is
// reviewed as one (go test ./internal/server -run TestRouteMatrix
// -update-route-matrix rewrites it).
//
// Each cell is the guard's answer: "in" when the guard lets the request
// through to the handler, "fwd" when it sends it on to the hub, else its
// refusal. For a caller other than the user, a request let in is also run
// through the real handler with a dummy body, and a refusal that names a
// caller (401, or 403 with its code) is added: "in>403 worker_forbidden".

// matrixCaller is one kind of caller: the headers it sends, and for a
// tagged worker the identity Serve and WhoIs gave it.
type matrixCaller struct {
	name   string
	header map[string]string
	tagged bool
	user   bool // the user's requests: the guard's answer only
}

const matrixLogin = "me@example.com"

func hubCallers(chatOwn, chatOther string) []matrixCaller {
	tok := func(pane string) map[string]string {
		h := map[string]string{HeaderAgentToken: testToken}
		if pane != "" {
			h[HeaderAgent] = pane
		}
		return h
	}
	return []matrixCaller{
		{name: "none", header: map[string]string{}},
		{name: "user", header: map[string]string{"Tailscale-User-Login": matrixLogin}, user: true},
		// --login from an agent's pane: the CLI sends the pane and its host.
		{name: "login-in-pane", header: map[string]string{"Tailscale-User-Login": matrixLogin, HeaderAgent: "wS:p1", HeaderAgentHost: "kube"}, user: true},
		{name: "agent", header: tok("wA:p1")},
		{name: "agent-nopane", header: tok("")},
		{name: "coordinator", header: tok("wH:p1")},
		{name: "peer-agent", header: forwarded("kube", "wS:p1")},
		{name: "peer-coord", header: forwarded("kube", "wC:p1")},
		{name: "chat-own", header: map[string]string{HeaderAgentToken: chatOwn, HeaderAgent: "w9:p1"}},
		{name: "chat-other", header: map[string]string{HeaderAgentToken: chatOther, HeaderAgent: "w9:p2"}},
		{name: "tagged", header: map[string]string{HeaderAgent: "wS:p1"}, tagged: true},
	}
}

func peerCallers(chatOwn string) []matrixCaller {
	return []matrixCaller{
		{name: "none", header: map[string]string{}},
		{name: "user", header: map[string]string{"Tailscale-User-Login": matrixLogin}, user: true},
		{name: "agent", header: map[string]string{HeaderAgentToken: testToken, HeaderAgent: "wA:p1"}},
		{name: "agent-nopane", header: map[string]string{HeaderAgentToken: testToken}},
		{name: "chat-own", header: map[string]string{HeaderAgentToken: chatOwn, HeaderAgent: "w9:p1"}},
	}
}

// matrixPattern is the route as the matrix calls it: every path value "x".
var matrixSubst = regexp.MustCompile(`\{[^}]*\}`)

// matrixRoutes are the routes the matrix calls: every registered one but
// the app's files at GET /.
func matrixRoutes(s *Server) []route {
	var out []route
	for _, rt := range s.routeTable(nil) {
		if rt.pattern != "GET /" {
			out = append(out, rt)
		}
	}
	return out
}

type reachedKey struct{}

// guardMux is the server's routes behind their guards, each handler
// replaced by one that only says it was reached.
func guardMux(s *Server) *http.ServeMux {
	mux := http.NewServeMux()
	for _, rt := range matrixRoutes(s) {
		rt.h = func(w http.ResponseWriter, r *http.Request) {
			if p, ok := r.Context().Value(reachedKey{}).(*bool); ok {
				*p = true
			}
			w.WriteHeader(299)
		}
		mux.HandleFunc(rt.pattern, s.guarded(rt))
	}
	return mux
}

func matrixRequest(c matrixCaller, method, path string, timeout time.Duration) (*http.Request, context.CancelFunc) {
	q := httptest.NewRequest(method, path, strings.NewReader("{}"))
	q.Header.Set("Content-Type", "application/json")
	for k, v := range c.header {
		q.Header.Set(k, v)
	}
	ctx := q.Context()
	if c.tagged {
		ctx = context.WithValue(ctx, taggedKey{}, tagged{node: "w1.tail.ts.net", tag: "tag:worker", peer: "w1"})
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	return q.WithContext(ctx), cancel
}

// refusalOf is a refusal's status and code ("" when the answer is none).
func refusalOf(code int, body string) string {
	if code != http.StatusUnauthorized && code != http.StatusForbidden {
		return ""
	}
	var v struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(body), &v)
	return strings.TrimSpace(fmt.Sprintf("%d %s", code, v.Code))
}

// matrixCell is one caller's answer from one route.
func matrixCell(s *Server, guards *http.ServeMux, c matrixCaller, method, path string) (cell string) {
	reached := false
	q, cancel := matrixRequest(c, method, path, 5*time.Second)
	q = q.WithContext(context.WithValue(q.Context(), reachedKey{}, &reached))
	w := httptest.NewRecorder()
	guards.ServeHTTP(w, q)
	cancel()
	switch {
	case w.Code == http.StatusTeapot && strings.Contains(w.Body.String(), matrixHubMark):
		return "fwd"
	case !reached:
		if r := refusalOf(w.Code, w.Body.String()); r != "" {
			return r
		}
		return fmt.Sprint(w.Code)
	case c.user:
		return "in"
	}
	// The handler's own answer to this caller.
	defer func() {
		if p := recover(); p != nil {
			cell = "in>panic"
		}
	}()
	q, cancel = matrixRequest(c, method, path, 2*time.Second)
	defer cancel()
	w = httptest.NewRecorder()
	s.mux.ServeHTTP(w, q)
	if r := refusalOf(w.Code, w.Body.String()); r != "" {
		return "in>" + r
	}
	return "in"
}

// matrixHubMark is what the hub stub of a peer answers a forwarded request.
const matrixHubMark = "forwarded-to-the-hub"

func matrixTable(t *testing.T, s *Server, callers []matrixCaller) []string {
	guards := guardMux(s)
	var out []string
	head := "route"
	for _, c := range callers {
		head += " | " + c.name
	}
	out = append(out, head)
	for _, rt := range matrixRoutes(s) {
		method, path, _ := strings.Cut(rt.pattern, " ")
		path = matrixSubst.ReplaceAllString(path, "x")
		line := rt.pattern
		for _, c := range callers {
			line += " | " + matrixCell(s, guards, c, method, path)
		}
		out = append(out, line)
	}
	return out
}

// routeMatrix is the whole matrix: the hub's routes, and a peer's (whose
// agent requests the guard sends on to its hub).
func routeMatrix(t *testing.T) string {
	r := newReadRig(t)
	own, err := r.s.chatTokens.mint("x", "w9:p1")
	if err != nil {
		t.Fatal(err)
	}
	other, err := r.s.chatTokens.mint("y", "w9:p2")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("# Who may call what: see routematrix_test.go. A hub, then a peer with a hub.\n\n## hub\n\n")
	for _, l := range matrixTable(t, r.s, hubCallers(own, other)) {
		b.WriteString(l + "\n")
	}

	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		fmt.Fprint(w, matrixHubMark)
	}))
	t.Cleanup(hub.Close)
	up, err := fleet.NewUpstream(hub.URL, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	peer := newServer(t, Config{AllowLogins: []string{matrixLogin}, HostName: "kube", StateDir: t.TempDir(), Upstream: up, AgentToken: testToken}, nil, nil)
	pown, err := peer.chatTokens.mint("x", "w9:p1")
	if err != nil {
		t.Fatal(err)
	}
	b.WriteString("\n## peer\n\n")
	for _, l := range matrixTable(t, peer, peerCallers(pown)) {
		b.WriteString(l + "\n")
	}
	return b.String()
}

// The answers of every route to every kind of caller are the recorded ones.
func TestRouteMatrix(t *testing.T) {
	got := routeMatrix(t)
	const golden = "testdata/routematrix.golden"
	if *updateRouteMatrix {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (go test ./internal/server -run TestRouteMatrix -update-route-matrix writes it)", err)
	}
	if got == string(want) {
		return
	}
	gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
	wantByRoute := map[string]string{}
	for _, l := range wl {
		k, _, _ := strings.Cut(l, " | ")
		wantByRoute[k] = l
	}
	n := 0
	for _, l := range gl {
		k, _, _ := strings.Cut(l, " | ")
		if w, ok := wantByRoute[k]; !ok || w != l {
			t.Errorf("route matrix differs:\n got  %s\n want %s", l, w)
			if n++; n > 20 {
				break
			}
		}
	}
	if n == 0 {
		t.Errorf("route matrix differs (order or routes removed): rerun with -update-route-matrix and review the diff")
	}
}
