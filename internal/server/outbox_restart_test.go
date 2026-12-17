package server

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/todo"
)

// A hub can stop at any step of a send: after it wrote that the send is
// starting, after the text was typed, after it recorded the send. The
// tests here stop it by copying its state directory at that moment (what
// a hub killed then leaves on disk), start a new hub on the copy, and
// count the notices in the recipient's transcript: exactly one.

// restartRig is a fake herdr whose coordinator has a session transcript,
// and the send every hub of the test types with: it appends the text to
// that transcript, as the harness does.
type restartRig struct {
	fh         *fakeLaunchHerdr
	client     *herdr.Client
	transcript string
	mu         sync.Mutex
	// before and after, when set, are called around each text typed.
	before, after func()
}

func newRestartRig(t *testing.T) *restartRig {
	t.Helper()
	fh, client := startFakeLaunchHerdr(t)
	r := &restartRig{fh: fh, client: client, transcript: filepath.Join(t.TempDir(), "coord.jsonl")}
	os.WriteFile(r.transcript, []byte(`{"type":"user","message":{"content":"earlier"}}`+"\n"), 0o600)
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{
			{Name: "coordinator", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusIdle, AgentSession: &herdr.AgentSessionInfo{Kind: "path", Value: r.transcript}},
			{Name: "home", PaneID: "w2:p1", Agent: "claude", Status: herdr.StatusIdle, AgentSession: &herdr.AgentSessionInfo{Kind: "path", Value: r.transcript}},
		}
		// herdr types the prompt: the harness writes it to the session
		// transcript, and the agent stays idle.
		f.hook = func(method string, p map[string]any) (any, *herdr.Error, bool) {
			if method != "agent.prompt" {
				return nil, nil, false
			}
			text, _ := p["text"].(string)
			r.typeText(text)
			return map[string]any{"type": "agent_prompted", "agent": f.agents[0]}, nil, true
		}
	})
	return r
}

// hub starts a hub on dir.
func (r *restartRig) hub(t *testing.T, dir string) *Server {
	t.Helper()
	m := managerWith(t, r.client, "desk", 2)
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: dir, AgentToken: testToken, LaunchRoots: []string{t.TempDir()}}, r.client, m)
	s.findExec = func(name string) bool { return name == "pi" || name == "claude" }
	s.askPoll, s.askWait = 10*time.Millisecond, 100*time.Millisecond
	s.noticeArriveWait = 20 * time.Millisecond
	t.Cleanup(s.asking.Wait)
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	return s
}

// typeText is the pane taking a prompt: before and after are the moments
// just before and just after the text is in the transcript.
func (r *restartRig) typeText(text string) {
	r.mu.Lock()
	before, after := r.before, r.after
	r.mu.Unlock()
	if before != nil {
		before()
	}
	defer func() {
		if after != nil {
			after()
		}
	}()
	r.mu.Lock()
	fp, _ := os.OpenFile(r.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	fp.WriteString(`{"type":"user","message":{"content":` + quoteJSON(text) + `}}` + "\n")
	fp.Close()
	r.mu.Unlock()
}

func quoteJSON(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s) + `"`
}

// count is how many lines of the transcript hold want.
func (r *restartRig) count(want string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, _ := os.ReadFile(r.transcript)
	return strings.Count(string(b), want)
}

// snapState copies the files of dir (not recursive) into a new directory.
func snapState(t *testing.T, dir string) string {
	t.Helper()
	out := t.TempDir()
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if e.IsDir() || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		os.WriteFile(filepath.Join(out, e.Name()), b, 0o600)
	}
	return out
}

// stopSteps are where a hub can stop in a send: after it wrote that the
// send is starting (nothing typed), after the text was typed (nothing
// recorded), after it recorded the send.
var stopSteps = []string{"sending", "typed", "sent"}

// stopAt copies dir the first time a send reaches step: the state a hub
// killed there leaves. "sending" and "typed" are taken around the rig's
// send, "sent" when the outbox recorded it. It returns the copy's
// directory once taken.
func (r *restartRig) stopAt(t *testing.T, dir, step string) func() string {
	t.Helper()
	var mu sync.Mutex
	var once sync.Once
	got := ""
	take := func() {
		once.Do(func() {
			d := snapState(t, dir)
			mu.Lock()
			got = d
			mu.Unlock()
		})
	}
	r.mu.Lock()
	switch step {
	case "sending":
		r.before = take
	case "typed":
		r.after = take
	}
	r.mu.Unlock()
	if step == "sent" {
		outbox.SetHook(func(_, s string) {
			if s == "sent" {
				take()
			}
		})
	}
	t.Cleanup(func() { outbox.SetHook(nil) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return got
	}
}

// stopped ends the first hub's part: the hooks go, and for a stop before
// typing, the text it typed afterwards is taken out of the transcript
// again (that hub never got to type it).
func (r *restartRig) stopped(step string) {
	outbox.SetHook(nil)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.before, r.after = nil, nil
	if step == "sending" {
		b, _ := os.ReadFile(r.transcript)
		os.WriteFile(r.transcript, []byte(strings.SplitN(string(b), "\n", 2)[0]+"\n"), 0o600)
	}
}

// The coordinator's "the user answered" notice: wherever the hub stops in
// the send, the hub started again does not send it twice, nor forget it.
func TestTodoNoticeStopAtEveryStepSendsOnce(t *testing.T) {
	for _, step := range stopSteps {
		t.Run(step, func(t *testing.T) {
			r := newRestartRig(t)
			dir := t.TempDir()
			s := r.hub(t, dir)
			stopped := r.stopAt(t, dir, step)
			it := todoOf(t, do(s, "POST", "/api/todos", agentHdr("w2:p1"), `{"question":"which way?"}`).Body.Bytes())
			do(s, "POST", "/api/todos/"+it.ID+"/answer", userHdr, `{"text":"merge it"}`)
			waitFor(t, func() bool { return stopped() != "" })
			s.waitBackground()
			r.stopped(step)
			before := r.count("the user answered")

			s2 := r.hub(t, stopped())
			for i := 0; i < 3; i++ {
				s2.todos.Mu.Lock()
				s2.todos.Last = time.Time{}
				s2.todos.Mu.Unlock()
				s2.deliverTodoNotices(s2.fleet.Agents())
				s2.waitBackground()
			}
			if n := r.count("the user answered"); n != 1 {
				t.Fatalf("notices in the transcript = %d (before the restart %d), want 1", n, before)
			}
			if g, _ := s2.todos.Get(it.ID); g.Notice == nil || g.Notice.State != todo.TodoNoticeSent {
				t.Fatalf("notice after restart = %+v", g.Notice)
			}
		})
	}
}

// The "your worker finished" notice: wherever the hub stops in the send,
// the hub started again neither sends it twice nor forgets it.
func TestCallbackStopAtEveryStepSendsOnce(t *testing.T) {
	for _, step := range stopSteps {
		t.Run(step, func(t *testing.T) {
			r := newRestartRig(t)
			dir := t.TempDir()
			s := r.hub(t, dir)
			coord := func(s *Server) []herdr.AgentInfo {
				for _, a := range s.fleet.Agents() {
					if a.Name == "coordinator" {
						return []herdr.AgentInfo{a}
					}
				}
				t.Fatal("no coordinator in the fleet")
				return nil
			}
			e := cbFinished(t, s, &ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}, coord(s)...)
			stopped := r.stopAt(t, dir, step)
			s.deliverCallbacks(coord(s))
			waitFor(t, func() bool { return stopped() != "" })
			s.waitBackground()
			r.stopped(step)
			before := r.count("finished. Read its report")

			s2 := r.hub(t, stopped())
			for i := 0; i < 3; i++ {
				s2.coord.mu.Lock()
				s2.coord.calling = map[string]time.Time{}
				s2.coord.mu.Unlock()
				s2.deliverCallbacks(coord(s2))
				s2.waitBackground()
			}
			if n := r.count("finished. Read its report"); n != 1 {
				t.Fatalf("notices in the transcript = %d (before the restart %d), want 1", n, before)
			}
			if g, _ := s2.ledger.Get(e.ID); g.Callback == nil || g.Callback.State != ledger.CallbackDelivered {
				t.Fatalf("callback after restart = %+v", g.Callback)
			}
		})
	}
}

// The relay of the user's answer to the agent waiting on it: wherever the
// hub stops in the send, the hub started again types the answer once and
// closes the item (it does not hand it to the coordinator to relay again).
func TestRelayStopAtEveryStepSendsOnce(t *testing.T) {
	for _, step := range stopSteps {
		t.Run(step, func(t *testing.T) {
			r := newRestartRig(t)
			dir := t.TempDir()
			s := r.hub(t, dir)
			stopped := r.stopAt(t, dir, step)
			it := todoOf(t, do(s, "POST", "/api/todos", agentHdr("w2:p1"), `{"question":"which colour?"}`).Body.Bytes())
			do(s, "POST", "/api/todos/"+it.ID+"/answer", userHdr, `{"text":"the blue one"}`)
			waitFor(t, func() bool { return stopped() != "" })
			s.waitBackground()
			r.stopped(step)
			before := r.count("Comebye (hub relay)")

			s2 := r.hub(t, stopped())
			for i := 0; i < 3; i++ {
				s2.todos.Mu.Lock()
				s2.todos.RelayFail = map[string]time.Time{}
				s2.todos.Last = time.Time{}
				s2.todos.Mu.Unlock()
				s2.deliverTodoNotices(s2.fleet.Agents())
				s2.waitBackground()
			}
			if n := r.count("Comebye (hub relay)"); n != 1 {
				t.Fatalf("relays in the transcript = %d (before the restart %d), want 1", n, before)
			}
			if n := r.count("the user answered to-do item"); n != 0 {
				t.Fatalf("the coordinator was told to relay it by hand (%d notes)", n)
			}
			if g, _ := s2.todos.Get(it.ID); g.State != todo.TodoDone || g.Relay == nil || g.Relay.State != relayDelivered {
				t.Fatalf("item after restart = %s %+v", g.State, g.Relay)
			}
		})
	}
}
