package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/driver/pi"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/state"
)

// The streamed agents of these tests run in real holders: this test binary
// is also their comebye (holder ...) and the fake claude they run.
func init() {
	if os.Getenv("ACK_TEST_FAKE") == "pi" {
		os.Exit(pi.RunFake(pi.FakeOptions{Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}))
	}
	if os.Getenv("ACK_TEST_FAKE") == "1" {
		os.Exit(claude.RunFake(claude.FakeOptions{Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}))
	}
	if os.Getenv("ACK_TEST_HOLDER") == "1" && len(os.Args) > 1 && os.Args[1] == "holder" {
		os.Exit(holder.Main(os.Args[2:], os.Stdout, os.Stderr, os.Getenv))
	}
}

// eachKind runs test with streamed claude agents, and again with pi ones: a rig
// made in it is for the kind the test is named after.
func eachKind(t *testing.T, test func(*testing.T)) {
	t.Run("claude", test)
	t.Run("pi", test)
}

func rigKind(t *testing.T) string {
	if strings.HasSuffix(t.Name(), "/pi") {
		return "pi"
	}
	return "claude"
}

// ackRig is a host with streamed agents. Its holders and agents outlive the
// comebyes of the test (hub), as they outlive a restarted one.
type ackRig struct {
	t    *testing.T
	kind string // of its agents
	dir  string // the holders'
	home string
	repo string
	// roots are the launch roots, and herdr sets up its fake (streampark_test.go).
	roots []string
	herdr func(*fakeLaunchHerdr)
}

func newAckRig(t *testing.T) *ackRig {
	t.Helper()
	t.Setenv("ACK_TEST_HOLDER", "1")
	// The holders and the fake claude are this binary: built with -race, each
	// would sleep a second as it ends, several times in every start.
	t.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0"))
	r := &ackRig{t: t, kind: rigKind(t), home: t.TempDir(), repo: t.TempDir()}
	dir, err := os.MkdirTemp("", "ack") // short: unix socket paths are limited
	if err != nil {
		t.Fatal(err)
	}
	r.dir = dir
	if err := holder.EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = holder.Daemon(ctx, holder.DaemonOptions{Dir: dir, Exe: os.Args[0], Every: 50 * time.Millisecond, Logf: func(string, ...any) {}})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		ids, _ := holder.IDs(dir)
		for _, id := range ids {
			if c, err := holder.Dial(dir, id, time.Second); err == nil {
				_ = c.Stop()
				c.Close()
			}
		}
		os.RemoveAll(dir)
	})
	waitUntil(t, "the holders' service", func() bool { return holder.DaemonRunning(dir) })
	return r
}

// ackHub is one comebye of the rig; stop ends what it runs by itself.
type ackHub struct {
	*Server
	drv  rigDriver      // the one of the rig's kind
	cl   *claude.Driver // claude's
	fh   *fakeLaunchHerdr
	stop func()
}

type rigDriver interface {
	streamDriver
	Session(id string) (held.Session, bool)
	Send(ctx context.Context, target, id, text string, wait time.Duration) (bool, error)
}

// hub starts a comebye on state directory state, with RunMessages running.
func (r *ackRig) hub(stateDir string) *ackHub {
	r.t.Helper()
	d := claude.New(claude.Options{Dir: r.dir, Bin: func() string { return os.Args[0] }, Poll: 20 * time.Millisecond, Logf: r.t.Logf,
		Env: []string{"ACK_TEST_FAKE=1", "HOME=" + r.home, "FAKE_CLAUDE_LONG=20s", "FAKE_CLAUDE_EXPIRED=" + filepath.Join(r.home, "expired")},
		SessionFile: func(a herdr.AgentInfo) (string, error) {
			m, _ := filepath.Glob(filepath.Join(r.home, ".claude", "projects", "*", a.AgentSession.Value+".jsonl"))
			if len(m) == 0 {
				return "", os.ErrNotExist
			}
			return m[0], nil
		}})
	p := pi.New(pi.Options{Dir: r.dir, Bin: func() string { return os.Args[0] }, Poll: 20 * time.Millisecond, Logf: r.t.Logf,
		Env: []string{"ACK_TEST_FAKE=pi", "HOME=" + r.home, "FAKE_PI_LONG=20s"}})
	fh, client := startFakeLaunchHerdr(r.t)
	if r.herdr != nil {
		r.herdr(fh)
	}
	m := state.New(client, nil)
	m.SetDebounce(5 * time.Millisecond)
	m.SetHost("desk")
	m.AddSource(d)
	m.AddSource(p)
	d.OnChange, p.OnChange = m.Refresh, m.Refresh
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	d.Scan(ctx)
	go d.Run(ctx)
	p.Scan(ctx)
	go p.Run(ctx)
	s := newServer(r.t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: stateDir, AgentToken: testToken, LaunchRoots: r.roots,
		Stream: StreamConfig{Driver: d, Pi: p}, Drivers: []driver.Driver{d, p}}, client, m)
	s.ackWait = 5 * time.Second
	// The rig's claude is this binary: none needs to be installed (CI has none).
	s.findExec = func(name string) bool { return name == "claude" || name == "pi" }
	m.Refresh()
	go s.RunMessages(ctx)
	h := &ackHub{Server: s, drv: d, cl: d, fh: fh, stop: cancel}
	if r.kind == "pi" {
		h.drv = p
	}
	return h
}

// start starts a streamed agent through h and waits until it is idle.
func (r *ackRig) start(h *ackHub, name string) herdr.AgentInfo {
	r.t.Helper()
	a, lerr := h.startStreamed(context.Background(), r.kind, name, r.repo, nil, "[[say]] ready")
	if lerr != nil {
		r.t.Fatal(lerr.message)
	}
	return r.idle(h, a.PaneID)
}

func (r *ackRig) idle(h *ackHub, pane string) herdr.AgentInfo {
	r.t.Helper()
	var a herdr.AgentInfo
	waitUntil(r.t, pane+" to be idle", func() bool {
		a, _ = h.drv.Get(context.Background(), pane)
		l := h.resolveAgent(pane) // the list the server goes by
		return a.Status == herdr.StatusIdle && l != nil && l.Status == a.Status
	})
	a.Host, a.ID = "desk", "desk/"+pane
	return a
}

// arrived is how many times the agents were given text.
func (r *ackRig) arrived(text string) (n int) {
	m, _ := filepath.Glob(filepath.Join(r.home, ".claude", "projects", "*", "*.jsonl"))
	pis, _ := filepath.Glob(filepath.Join(r.home, ".pi", "agent", "sessions", "*", "*.jsonl"))
	m = append(m, pis...)
	for _, f := range m {
		b, _ := os.ReadFile(f)
		for _, l := range strings.Split(string(b), "\n") {
			if (strings.Contains(l, `"type":"user"`) || strings.Contains(l, `"role":"user"`)) && strings.Contains(l, text) {
				n++
			}
		}
	}
	return n
}

// once waits for text to arrive and checks that no second copy follows.
func (r *ackRig) once(h *ackHub, pane, text string) {
	r.t.Helper()
	waitUntil(r.t, text+" to arrive", func() bool { return r.arrived(text) > 0 })
	r.idle(h, pane)
	time.Sleep(200 * time.Millisecond)
	if n := r.arrived(text); n != 1 {
		r.t.Errorf("%q arrived %d times", text, n)
	}
}

// killedAt runs send, a send by h, until a message or notice whose key
// starts with prefix reaches step; there h stops for good. It returns the
// state directory h left.
func (r *ackRig) killedAt(h *ackHub, dir, prefix, step string, send func()) string {
	r.t.Helper()
	got := make(chan string, 1)
	var once sync.Once
	outbox.SetHook(func(key, s string) {
		if s != step || !strings.HasPrefix(key, prefix) {
			return
		}
		once.Do(func() { got <- snapState(r.t, dir) })
		runtime.Goexit() // nothing this comebye does after this happened
	})
	defer outbox.SetHook(nil)
	go send()
	select {
	case left := <-got:
		h.stop()
		return left
	case <-time.After(20 * time.Second):
		r.t.Fatalf("no send of %s* reached %q", prefix, step)
		return ""
	}
}

func postPrompt(s *Server, pane, body string) *httptest.ResponseRecorder {
	return do(s, "POST", "/api/agents/"+pane+"/prompt", setUser, body)
}

func messageOf(t *testing.T, w *httptest.ResponseRecorder) messageView {
	t.Helper()
	var v struct {
		Message messageView `json:"message"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != http.StatusOK || v.Message.ID == "" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return v.Message
}

// comebye stops before a message is written, after it, and after its echo.
// The one started next gives it to the agent once: a user's prompt (which
// the app also sends again, having lost the answer), a hub's notice, a
// queued prompt.
func TestStreamedMessageArrivesOnceAcrossRestarts(t *testing.T) {
	eachKind(t, testStreamedMessageArrivesOnceAcrossRestarts)
}

func testStreamedMessageArrivesOnceAcrossRestarts(t *testing.T) {
	r := newAckRig(t)
	for _, step := range stopSteps {
		for _, kind := range []string{"prompt", "notice", "queue"} {
			t.Run(kind+" stopped after "+step, func(t *testing.T) {
				r.t = t
				dir := t.TempDir()
				h := r.hub(dir)
				a := r.start(h, kind+"-"+step)
				text := "text of " + kind + " " + step
				id := held.NewMessageID()
				notice := func(s *Server) (outbox.Outcome, error) {
					out, _, err := s.deliverNotice(context.Background(), "test/"+step, a, text, nil, true)
					return out, err
				}
				var left string
				switch kind {
				case "prompt":
					left = r.killedAt(h, dir, "msg/", step, func() { postPrompt(h.Server, a.PaneID, `{"text":"`+text+`","id":"`+id+`"}`) })
				case "notice":
					left = r.killedAt(h, dir, "test/", step, func() { notice(h.Server) })
				case "queue":
					if _, _, err := h.pq.add(QueuedPrompt{Agent: a.ID, Name: a.Name, Text: text, From: "the user"}); err != nil {
						t.Fatal(err)
					}
					left = r.killedAt(h, dir, "msg/", step, func() { h.deliverQueue([]herdr.AgentInfo{a}) })
				}
				h2 := r.hub(left)
				r.idle(h2, a.PaneID)
				switch kind {
				case "prompt":
					if m := messageOf(t, postPrompt(h2.Server, a.PaneID, `{"text":"`+text+`","id":"`+id+`"}`)); m.ID != id {
						t.Fatalf("%+v", m)
					}
				case "notice":
					waitUntil(t, "the notice to be sent", func() bool {
						out, err := notice(h2.Server)
						return err == nil && (out == outbox.Delivered || out == outbox.Already)
					})
				case "queue":
					waitUntil(t, "the queue to settle", func() bool {
						h2.pq.mu.Lock()
						clear(h2.pq.last) // no 15 s between tries
						h2.pq.mu.Unlock()
						h2.deliverQueue([]herdr.AgentInfo{r.idle(h2, a.PaneID)})
						items := h2.pq.list(a.ID, true)
						return len(items) == 1 && items[0].State == QueueDelivered
					})
				}
				r.once(h2, a.PaneID, text)
			})
		}
	}
}

// comebye stops with a new agent started and its brief not given, or given:
// the next one sees to it, with nobody asking.
func TestStreamedBriefSurvivesARestart(t *testing.T) { eachKind(t, testStreamedBriefSurvivesARestart) }

func testStreamedBriefSurvivesARestart(t *testing.T) {
	r := newAckRig(t)
	for _, step := range []string{"sending", "typed"} {
		t.Run(step, func(t *testing.T) {
			r.t = t
			dir := t.TempDir()
			h := r.hub(dir)
			text := "the brief, " + step
			left := r.killedAt(h, dir, "msg/", step, func() { h.startStreamed(context.Background(), r.kind, "brief-"+step, r.repo, nil, text) })
			h2 := r.hub(left)
			waitUntil(t, "the agent", func() bool { return h2.resolveAgent("brief-"+step) != nil })
			r.once(h2, h2.resolveAgent("brief-"+step).PaneID, text)
			waitUntil(t, "the message to be settled", func() bool {
				for _, m := range h2.messages.List() {
					if m.State != outbox.Sent || m.Text != "" {
						return false
					}
				}
				return true
			})
		})
	}
}

// A message sent while the agent works is not sent until the agent takes
// it, and comebye settles it then by itself. Nothing is held for a typing
// user: there is no input box.
func TestStreamedMessageWhileWorking(t *testing.T) { eachKind(t, testStreamedMessageWhileWorking) }

func testStreamedMessageWhileWorking(t *testing.T) {
	r := newAckRig(t)
	h := r.hub(t.TempDir())
	a := r.start(h, "worker")
	if m := messageOf(t, postPrompt(h.Server, a.PaneID, `{"text":"[[long]]"}`)); m.State != messageSent {
		t.Fatalf("an idle agent: %+v", m)
	}
	m := messageOf(t, postPrompt(h.Server, a.PaneID, `{"text":"while it works"}`))
	if m.State != messageSending || r.arrived("while it works") != 0 {
		t.Fatalf("a working agent: %+v", m)
	}
	ctx := context.Background()
	h.ackWait = 50 * time.Millisecond
	if out, rec, err := h.deliverNotice(ctx, "test/busy", a, "a notice for a busy one", nil, true); out != outbox.Flying || err != nil || rec.State != outbox.Sending {
		t.Fatalf("a notice: %v %+v %v", out, rec, err)
	}
	if err := h.promptAgent(ctx, a, "from the hub, with no record of its own"); err != nil {
		t.Fatalf("a message comebye sees to itself: %v", err)
	}
	if w := do(h.Server, "POST", "/api/agents/"+a.PaneID+"/keys", setUser, `{"keys":["esc"]}`); w.Code != http.StatusOK {
		t.Fatalf("interrupt: %d %s", w.Code, w.Body)
	}
	for _, text := range []string{"while it works", "a notice for a busy one", "from the hub, with no record"} {
		r.once(h, a.PaneID, text)
	}
	waitUntil(t, "the message to be settled", func() bool { rec, _ := h.messages.Get(messageKey(m.ID)); return rec.State == outbox.Sent })
	if out, _, _ := h.deliverNotice(ctx, "test/busy", a, "a notice for a busy one", nil, true); out != outbox.Delivered {
		t.Fatalf("the notice once taken: %v", out)
	}
	if r.arrived("[notice ") != 0 {
		t.Error("a streamed agent's notice carries a transcript tag")
	}
	if len(h.typing.held) != 0 {
		t.Errorf("held for typing: %v", h.typing.held)
	}
}

// A refused message is not kept: the sender is told, and nothing arrives
// later. A bad id is refused.
func TestStreamedMessageRefused(t *testing.T) { eachKind(t, testStreamedMessageRefused) }

func testStreamedMessageRefused(t *testing.T) {
	r := newAckRig(t)
	h := r.hub(t.TempDir())
	a := r.start(h, "asker")
	if w := postPrompt(h.Server, a.PaneID, `{"text":"x","id":"7"}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad_message_id") {
		t.Fatalf("a bad id: %d %s", w.Code, w.Body)
	}
	postPrompt(h.Server, a.PaneID, `{"text":"`+map[string]string{"claude": "[[permission]]", "pi": "[[ask]]"}[r.kind]+` make deploy"}`)
	waitUntil(t, "the permission", func() bool {
		got, _ := h.drv.Get(context.Background(), a.PaneID)
		return got.Status == herdr.StatusBlocked
	})
	w := postPrompt(h.Server, a.PaneID, `{"text":"over the question"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "dialog_open") {
		t.Fatalf("at a question: %d %s", w.Code, w.Body)
	}
	for _, m := range h.messages.List() {
		if m.State != outbox.Sent {
			t.Errorf("kept: %+v", m)
		}
	}
}

// A peer's streamed agent: the hub passes the message's id, and reads from
// the peer's answer whether the agent took it.
func TestStreamedMessageToAPeer(t *testing.T) {
	var mu sync.Mutex
	var bodies []promptBody
	answer := ""
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(q.URL.Path, "/prompt") {
			var b promptBody
			_ = json.NewDecoder(q.Body).Decode(&b)
			bodies = append(bodies, b)
			_, _ = w.Write([]byte(answer))
			return
		}
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(peer.Close)
	rig := newPeerRig(t, t.TempDir(), true)
	if code, body := rig.req("POST", "/api/peers", `{"name":"kube","urls":["`+peer.URL+`"]}`, nil); code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	s := newServer(t, Config{ReadLines: 100, Fleet: rig.fl, Version: "v1.0.0"}, nil, nil)
	a := herdr.AgentInfo{Host: "kube", PaneID: "held-1", ID: "kube/held-1", StateLabels: map[string]string{"runtime": "stream"}}
	id := held.NewMessageID()
	ctx := withMessageID(context.Background(), id)
	for _, tc := range []struct {
		answer string
		want   error
	}{
		{`{"message":{"id":"x","state":"sending"}}`, errUnacked},
		{`{"message":{"id":"x","state":"sent"}}`, nil},
		{`{"agent":{}}`, nil}, // an older peer
	} {
		mu.Lock()
		answer = tc.answer
		mu.Unlock()
		if err := s.promptAgent(ctx, a, "hello"); err != tc.want {
			t.Errorf("%s: %v, want %v", tc.answer, err, tc.want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, b := range bodies {
		if b.ID != id || b.Text != "hello" {
			t.Errorf("the peer got %+v", b)
		}
	}
	if len(bodies) != 3 {
		t.Errorf("%d requests", len(bodies))
	}
}

func TestMessageIDForIsStable(t *testing.T) {
	a, b := messageIDFor("queue", "q1"), messageIDFor("queue", "q2")
	if !held.ValidMessageID(a) || a == b || a != messageIDFor("queue", "q1") {
		t.Fatalf("%s %s", a, b)
	}
}
