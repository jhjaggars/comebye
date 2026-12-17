package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/outbox"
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
}

func newRestartRig(t *testing.T) *restartRig {
	t.Helper()
	fh, client := startFakeLaunchHerdr(t)
	r := &restartRig{fh: fh, client: client, transcript: filepath.Join(t.TempDir(), "coord.jsonl")}
	os.WriteFile(r.transcript, []byte(`{"type":"user","message":{"content":"earlier"}}`+"\n"), 0o600)
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{
			{Name: "coordinator", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusIdle, AgentSession: &herdr.AgentSessionInfo{Kind: "path", Value: r.transcript}},
			{Name: "home", PaneID: "w2:p1", Agent: "pi", Status: herdr.StatusIdle},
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
	s.todos.send = r.send
	s.todos.relaySend = r.send
	return s
}

func (r *restartRig) send(ctx context.Context, a herdr.AgentInfo, text string) error {
	r.mu.Lock()
	fp, _ := os.OpenFile(r.transcript, os.O_APPEND|os.O_WRONLY, 0o600)
	fp.WriteString(`{"type":"user","message":{"content":` + quoteJSON(a.ID+": "+text) + `}}` + "\n")
	fp.Close()
	r.mu.Unlock()
	return nil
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
// killed there leaves. It returns the copy's directory once taken.
func stopAt(t *testing.T, dir, step string) func() string {
	t.Helper()
	var mu sync.Mutex
	var once sync.Once
	got := ""
	outbox.SetHook(func(_, s string) {
		if s != step {
			return
		}
		once.Do(func() {
			d := snapState(t, dir)
			mu.Lock()
			got = d
			mu.Unlock()
		})
	})
	t.Cleanup(func() { outbox.SetHook(nil) })
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		return got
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
			stopped := stopAt(t, dir, step)
			it := todoOf(t, do(s, "POST", "/api/todos", agentHdr("w2:p1"), `{"question":"which way?"}`).Body.Bytes())
			do(s, "POST", "/api/todos/"+it.ID+"/answer", userHdr, `{"text":"merge it"}`)
			waitFor(t, func() bool { return stopped() != "" })
			s.waitBackground()
			outbox.SetHook(nil)
			// The hub stopped there: what it typed is in the transcript,
			// what it wrote is in the copy.
			before := r.count("the user answered")
			if step == "sending" {
				// Stopped before typing: the text never reached the pane.
				r.mu.Lock()
				b, _ := os.ReadFile(r.transcript)
				os.WriteFile(r.transcript, []byte(strings.Split(string(b), "\n")[0]+"\n"), 0o600)
				r.mu.Unlock()
				before = 0
			}

			s2 := r.hub(t, stopped())
			for i := 0; i < 3; i++ {
				s2.todos.mu.Lock()
				s2.todos.last = time.Time{}
				s2.todos.mu.Unlock()
				s2.deliverTodoNotices(s2.fleet.Agents())
				s2.waitBackground()
			}
			if n := r.count("the user answered"); n != 1 {
				t.Fatalf("notices in the transcript = %d (before the restart %d), want 1", n, before)
			}
			if g, _ := s2.todos.get(it.ID); g.Notice == nil || g.Notice.State != todoNoticeSent {
				t.Fatalf("notice after restart = %+v", g.Notice)
			}
		})
	}
}
