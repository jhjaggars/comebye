package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/driver/pi"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/todo"
)

// moveRig is an ackRig whose agents work in a linked worktree, with a fake
// herdr whose panes hold shells and agents, so an agent can go from one to the
// other.
type moveRig struct {
	*ackRig
	h  *ackHub
	rf *restartFake
	st string // the state directory
	// cwd is where herdr's panes work: the worktree.
	cwd string
	// slow makes herdr's methods take longer, off its lock: what a move does
	// meanwhile can be seen.
	slow map[string]time.Duration
	took []string // the prompts herdr's agents were typed
}

func newMoveRig(t *testing.T) *moveRig {
	t.Helper()
	r := &moveRig{ackRig: newAckRig(t), st: t.TempDir()}
	t.Setenv("HOME", r.home) // where the sessions are read
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	root, repo, wtRoot := workerTree(t)
	wt := filepath.Join(wtRoot, "proj", "w")
	git(t, repo, "worktree", "add", "-q", "-b", "w", wt, "main")
	r.cwd = wt
	r.repo, r.roots = wt, []string{root, wtRoot}
	r.rf = &restartFake{shellPID: 50, procs: map[string][]map[string]any{"w9:p1": {shellProc(50)}}, sessions: map[string]*herdr.AgentSessionInfo{}, nextPID: 1000, exitWorks: true}
	r.herdr = func(fh *fakeLaunchHerdr) {
		fh.set(func(f *fakeLaunchHerdr) {
			r.rf.install(f)
			inner := f.hook
			f.hook = func(method string, p map[string]any) (any, *herdr.Error, bool) {
				if d := r.slow[method]; d > 0 {
					f.mu.Unlock()
					time.Sleep(d)
					f.mu.Lock()
				}
				switch method {
				case "agent.prompt":
					live := false
					for _, a := range f.agents {
						live = live || p["target"] == a.PaneID || a.Name != "" && p["target"] == a.Name
					}
					if !live { // as herdr does
						return nil, &herdr.Error{Code: "agent_not_found", Message: fmt.Sprint(p["target"])}, true
					}
					text, _ := p["text"].(string)
					r.took = append(r.took, text)
				case "workspace.list":
					return map[string]any{"type": "workspace_list", "workspaces": []any{}}, nil, true
				case "workspace.close", "pane.close":
					var kept []herdr.AgentInfo
					for _, a := range f.agents {
						if a.WorkspaceID != p["workspace_id"] && a.PaneID != p["pane_id"] {
							kept = append(kept, a)
						}
					}
					f.agents = kept
					r.rf.procs["w9:p1"] = []map[string]any{shellProc(50)}
					return map[string]any{"type": "ok"}, nil, true
				}
				res, e, ok := inner(method, p)
				if method == "agent.start" && e == nil && len(f.agents) > 0 {
					a := &f.agents[len(f.agents)-1]
					a.WorkspaceID, a.CWD = "w9", r.cwd
				}
				return res, e, ok
			}
		})
	}
	r.h = r.newHub()
	return r
}

func (r *moveRig) newHub() *ackHub {
	h := r.hub(r.st)
	h.restartPoll, h.restartWait = 10*time.Millisecond, 2*time.Second
	r.t.Cleanup(h.waitBackground)
	return h
}

func (r *moveRig) stream(on bool) {
	r.t.Helper()
	set := r.h.settings.get()
	if set.ClaudeStream = &on; r.kind == "pi" {
		set.PiStream = &on
	}
	if _, err := r.h.settings.put(set, nil, "test", time.Now()); err != nil {
		r.t.Fatal(err)
	}
}

// call posts to a route as the user.
func (r *moveRig) call(path, body string) (int, map[string]any) {
	r.t.Helper()
	w := do(r.h.Server, "POST", path, setUser, body)
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		r.t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	return w.Code, m
}

func (r *moveRig) must(path, body string) map[string]any {
	r.t.Helper()
	code, m := r.call(path, body)
	if code != 200 {
		r.t.Fatalf("%s %s = %d %v", path, body, code, m)
	}
	return m
}

// say sends text and waits for the turn to end.
func (r *moveRig) say(pane, text string) string {
	r.t.Helper()
	a, err := r.h.drv.Get(context.Background(), pane)
	if err != nil {
		r.t.Fatal(err)
	}
	a.Host = "desk"
	if _, err := r.h.sendStreamed(context.Background(), a, text); err != nil {
		r.t.Fatal(err)
	}
	r.idle(r.h, pane)
	return r.last(pane)
}

// last is what the agent said last.
func (r *moveRig) last(pane string) string {
	s, _ := r.h.drv.Session(pane)
	b, _ := os.ReadFile(r.session(s.SessionID))
	ls := strings.Split(strings.TrimSpace(string(b)), "\n")
	return ls[len(ls)-1]
}

func (r *moveRig) session(id string) string {
	if filepath.IsAbs(id) { // pi's go by their file
		return id
	}
	m, _ := filepath.Glob(filepath.Join(r.home, ".claude", "projects", "*", id+".jsonl"))
	if r.kind == "pi" {
		m, _ = filepath.Glob(filepath.Join(r.home, ".pi", "agent", "sessions", "*", "*_"+id+".jsonl"))
	}
	if len(m) == 0 {
		return ""
	}
	return m[0]
}

// inHerdr is how herdr knows the session of an agent of the rig's kind.
func (r *moveRig) inHerdr(session string) *herdr.AgentSessionInfo {
	if r.kind == "pi" {
		return &herdr.AgentSessionInfo{Agent: "pi", Kind: "path", Value: session}
	}
	return &herdr.AgentSessionInfo{Agent: "claude", Kind: "id", Value: session}
}

func claudeSession(a herdr.AgentInfo) string { return a.AgentSession.Value }

func paneOfAnswer(m map[string]any) string { return m["agent"].(map[string]any)["pane_id"].(string) }

// kill ends pane's holder and its claude at once, as a power cut would.
func (r *moveRig) kill(pane string) {
	r.t.Helper()
	c, err := holder.Dial(r.dir, pane, 5*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	st := c.Status()
	c.Close()
	if err := exec.Command("kill", "-9", itoa(st.HolderPID), itoa(st.AgentPID)).Run(); err != nil {
		r.t.Fatal(err)
	}
}

func (r *moveRig) working(pane, text string) {
	r.t.Helper()
	if w := postPrompt(r.h.Server, pane, `{"text":"`+text+`"}`); w.Code != 200 {
		r.t.Fatalf("prompt: %d %s", w.Code, w.Body)
	}
	waitUntil(r.t, "the agent to work", func() bool {
		a, _ := r.h.drv.Get(context.Background(), pane)
		return a.Status == herdr.StatusWorking && r.arrived(text) > 0
	})
}

// Park and resume keep the agent's id, session and memory, and what is sent
// to it meanwhile arrives once.
func TestStreamedParkAndResume(t *testing.T) { eachKind(t, testStreamedParkAndResume) }

func testStreamedParkAndResume(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	r.say(a.PaneID, "remember the blue kettle")
	m := r.must("/api/park", `{"agent":"`+a.PaneID+`","name":"w"}`)
	rec := m["record"].(map[string]any)
	if rec["pane_id"] != a.PaneID || rec["session"] != claudeSession(a) || rec["kind"] != r.kind || rec["worktree"] != r.repo {
		t.Fatalf("record %v", rec)
	}
	if as, _ := r.h.drv.List(context.Background()); len(as) != 0 || holder.Held(r.dir, a.PaneID) {
		t.Fatalf("still running: %+v", as)
	}
	// A message kept for it waits, through a restart of comebye too.
	id := held.NewMessageID()
	r.h.messages.Put(outbox.Record{Key: messageKey(id), To: "desk/" + a.PaneID, State: outbox.Pending, Ack: true, Tag: id, Mark: -1, Text: "sent while parked"})
	r.h.stop()
	r.h = r.newHub()
	r.h.followMessages(context.Background(), map[string]time.Time{messageKey(id): time.Now().Add(-time.Hour)})
	if _, ok := r.h.messages.Get(messageKey(id)); !ok {
		t.Fatal("the message to a parked agent was dropped")
	}

	m = r.must("/api/resume", `{"id":"`+rec["id"].(string)+`"}`)
	if paneOfAnswer(m) != a.PaneID {
		t.Fatalf("resumed as %s, was %s", paneOfAnswer(m), a.PaneID)
	}
	b := r.idle(r.h, a.PaneID)
	if claudeSession(b) != claudeSession(a) || b.Cut != nil {
		t.Errorf("resumed %+v", b)
	}
	r.once(r.h, a.PaneID, "sent while parked")
	r.once(r.h, a.PaneID, "you were parked")
	if got := r.say(a.PaneID, "[[recall]]"); !strings.Contains(got, "ready") {
		t.Errorf("it does not remember its first task: %s", got)
	}
	if code, m := r.call("/api/resume", `{"id":"`+rec["id"].(string)+`"}`); code != 409 || m["code"] != "not_parked" {
		t.Errorf("a second resume: %d %v", code, m)
	}
}

// The guards: a working agent is not parked by anyone, and comebye by itself
// leaves one a message waits for.
func TestStreamedParkGuards(t *testing.T) { eachKind(t, testStreamedParkGuards) }

func testStreamedParkGuards(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	id := held.NewMessageID()
	r.h.stop() // nothing hands it over
	r.h.messages.Put(outbox.Record{Key: messageKey(id), To: "desk/" + a.PaneID, State: outbox.Pending, Ack: true, Tag: id, Mark: -1, Text: "waits"})
	if _, lerr := r.h.parkAgent(context.Background(), parkBody{Agent: a.PaneID, Name: "w", Why: "auto"}, "hub"); lerr == nil || !strings.Contains(lerr.message, "a message waits") {
		t.Errorf("with a message waiting: %+v", lerr)
	}
	r.h.messages.Drop(messageKey(id))
	r.h = r.newHub()
	r.working(a.PaneID, "[[long]] build")
	code, m := r.call("/api/park", `{"agent":"`+a.PaneID+`","name":"w"}`)
	if code != 409 || m["code"] != "agent_working" {
		t.Errorf("working: %d %v", code, m)
	}
	if !holder.Held(r.dir, a.PaneID) || len(r.h.parkStore().List(false)) != 0 {
		t.Error("a refused park stopped it or left a record")
	}
}

func TestStreamedRestartKeepsTheID(t *testing.T) { eachKind(t, testStreamedRestartKeepsTheID) }

func testStreamedRestartKeepsTheID(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	m := r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	if paneOfAnswer(m) != a.PaneID || m["session"] != claudeSession(a) || m["moved"] != nil || m["waiting"] != nil || m["old_pid"] == m["new_pid"] {
		t.Fatalf("restart: %v", m)
	}
	r.once(r.h, a.PaneID, "you were restarted just now, on the same session")
	if got := r.say(a.PaneID, "[[recall]]"); !strings.Contains(got, "ready") {
		t.Errorf("it does not remember its first task: %s", got)
	}
}

// A restart asked for while a command runs waits for it, also over a restart
// of comebye; it can be called off, or forced, and says what that loses.
func TestStreamedRestartWaits(t *testing.T) { eachKind(t, testStreamedRestartWaits) }

func testStreamedRestartWaits(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	restart := func(more string) map[string]any {
		return r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"`+more+`}`)
	}
	shown := func() *herdr.RestartWait {
		g, _ := r.h.drv.Get(context.Background(), a.PaneID)
		return g.Restart
	}
	r.working(a.PaneID, "[[long]] build")
	pid := r.h.streamPID(a.PaneID)
	m := restart("")
	w, _ := m["waiting"].(map[string]any)
	if w == nil || !strings.Contains(w["for"].(string), "the turn it is in") || len(w["loses"].([]any)) == 0 {
		t.Fatalf("not waiting: %v", m)
	}
	if s := shown(); s == nil || !strings.Contains(s.For, "the turn it is in") {
		t.Fatalf("the agent's record: %+v", s)
	}
	restart(`,"cancel":true`)
	if shown() != nil {
		t.Error("called off, and still shown")
	}
	if code, m := r.call("/api/restart", `{"agent":"`+a.PaneID+`","cancel":true}`); code != 409 || m["code"] != "no_restart_waiting" {
		t.Errorf("nothing to call off: %d %v", code, m)
	}
	restart("")
	r.h.stop()
	r.h = r.newHub()
	if shown() == nil {
		t.Error("a restart of comebye forgot it")
	}
	time.Sleep(1500 * time.Millisecond) // two looks
	if got := r.h.streamPID(a.PaneID); got != pid {
		t.Fatalf("the command was cut off: pid %d, was %d", got, pid)
	}
	// The turn ends (the user stops it): now it restarts.
	if err := r.h.drv.Interrupt(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the restart", func() bool { p := r.h.streamPID(a.PaneID); return p != 0 && p != pid && shown() == nil })
	r.once(r.h, a.PaneID, "you were restarted just now")
	if r.arrived("cut off in the middle") != 0 {
		t.Error("it was told of a cut that was none")
	}

	r.working(a.PaneID, "[[long]] deploy")
	m = restart(`,"force":true`)
	if m["waiting"] != nil || !strings.Contains(m["note"].(string), "cut off in the middle of a turn") {
		t.Fatalf("forced: %v", m)
	}
	r.once(r.h, a.PaneID, "cut off in the middle of a turn")
}

// With the setting off a restart takes the agent to herdr, on again back to
// the stream: one session, and what waited for it comes along.
func TestRestartMovesBothWays(t *testing.T) { eachKind(t, testRestartMovesBothWays) }

func testRestartMovesBothWays(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	held, sid := a.PaneID, claudeSession(a)
	led := r.h.ledger
	if _, err := led.Add(ledger.Entry{ID: "h1", AgentID: "desk/" + held, PaneID: held, AgentName: "w", Host: "desk", Status: ledger.Running, Worktree: r.repo}); err != nil {
		t.Fatal(err)
	}
	td, _, err := r.h.todos.Add(todo.Todo{Question: "which?", Kind: "decision", Waiting: &todo.TodoAgent{ID: "desk/" + held, Name: "w"}})
	if err != nil {
		t.Fatal(err)
	}
	r.rf.sessions["w9:p1"] = r.inHerdr(sid)
	belongs := func(id string) {
		t.Helper()
		waitUntil(t, "the handoff and the to-do to follow to "+id, func() bool {
			r.h.rebindParked(r.h.fleet.Agents())
			e, ok := led.ByAgent(id)
			it, ok2 := r.h.todos.Get(td.ID)
			return ok && e.Status == ledger.Running && ok2 && it.Waiting.ID == id
		})
	}

	r.stream(false)
	m := r.must("/api/restart", `{"agent":"`+held+`","name":"w"}`)
	if paneOfAnswer(m) != "w9:p1" || m["moved"] != "herdr" || m["session"] != sid || m["warning"] != nil {
		t.Fatalf("to herdr: %v", m)
	}
	if holder.Held(r.dir, held) || r.h.drv.Kept(held) && r.h.drv.Parked(held) {
		t.Error("the streamed side is not over")
	}
	args, _ := json.Marshal(r.rf.starts[0]["args"])
	flag := map[string]string{"claude": "--resume", "pi": "--session"}[r.kind]
	if !strings.HasPrefix(string(args), `["`+flag+`","`+sid+`"`) || strings.Contains(string(args), "stream-json") || strings.Contains(string(args), "rpc") {
		t.Errorf("started with %s", args)
	}
	belongs("desk/w9:p1")

	r.stream(true)
	m = r.must("/api/restart", `{"agent":"w9:p1","name":"w","force_schedule":true}`)
	back := paneOfAnswer(m)
	if !holder.ValidID(back) || back == held || m["moved"] != "stream" || m["session"] != sid {
		t.Fatalf("to the stream: %v", m)
	}
	if live, _ := r.h.drivers.Fallback().List(context.Background()); len(live) != 0 {
		t.Errorf("herdr still has %+v", live)
	}
	r.idle(r.h, back)
	belongs("desk/" + back)
	r.once(r.h, back, "run over comebye's stream")
	if got := r.say(back, "[[recall]]"); !strings.Contains(got, "ready") {
		t.Errorf("it does not remember its first task: %s", got)
	}
}

// A resume follows the setting too, and a message that waited goes along.
func TestResumeMovesBothWays(t *testing.T) { eachKind(t, testResumeMovesBothWays) }

func testResumeMovesBothWays(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	sid := claudeSession(a)
	r.rf.sessions["w9:p1"] = r.inHerdr(sid)
	rec := r.must("/api/park", `{"agent":"`+a.PaneID+`","name":"w"}`)["record"].(map[string]any)
	id := held.NewMessageID()
	r.h.messages.Put(outbox.Record{Key: messageKey(id), To: "desk/" + a.PaneID, State: outbox.Pending, Ack: true, Tag: id, Mark: -1, Text: "sent while parked"})
	r.stream(false)
	m := r.must("/api/resume", `{"id":"`+rec["id"].(string)+`"}`)
	if paneOfAnswer(m) != "w9:p1" || m["record"].(map[string]any)["resumed_pane"] != "w9:p1" {
		t.Fatalf("resume: %v", m)
	}
	waitUntil(t, "the message in the pane", func() bool { return r.typed("sent while parked") > 0 })
	time.Sleep(1200 * time.Millisecond)
	if n := r.typed("sent while parked"); n != 1 {
		t.Errorf("typed %d times", n)
	}
	rec = r.must("/api/park", `{"agent":"w9:p1","name":"w"}`)["record"].(map[string]any)
	r.stream(true)
	m = r.must("/api/resume", `{"id":"`+rec["id"].(string)+`"}`)
	if !holder.ValidID(paneOfAnswer(m)) {
		t.Fatalf("resume: %v", m)
	}
	r.idle(r.h, paneOfAnswer(m))
	r.once(r.h, paneOfAnswer(m), "you were parked")
}

// typed counts the prompts typed into herdr panes that hold text.
func (r *moveRig) typed(text string) (n int) {
	r.h.fh.mu.Lock()
	defer r.h.fh.mu.Unlock()
	for _, s := range r.took {
		if strings.Contains(s, text) {
			n++
		}
	}
	return n
}

// The new side does not start: the agent is back where it was, and the answer
// says so.
func TestMoveThatFailsGoesBack(t *testing.T) { eachKind(t, testMoveThatFailsGoesBack) }

func testMoveThatFailsGoesBack(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	sid := claudeSession(a)
	r.rf.sessions["w9:p1"] = r.inHerdr(sid)
	r.rf.startFail = 1
	r.stream(false)
	m := r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	if paneOfAnswer(m) != a.PaneID || m["moved"] != nil || !strings.Contains(m["warning"].(string), "runs over the stream again") {
		t.Fatalf("to herdr: %v", m)
	}
	r.idle(r.h, a.PaneID)
	if n := len(r.h.parkStore().List(false)); n != 0 {
		t.Errorf("%d park records left", n)
	}

	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	r.stream(true)
	// The session's file is away while the program tries to go on with it.
	defer r.h.loses(r.session(sid))()
	code, m := r.call("/api/restart", `{"agent":"w9:p1","name":"w","force_schedule":true}`)
	if code != 200 || paneOfAnswer(m) != "w9:p1" || !strings.Contains(m["warning"].(string), "it runs in herdr again") {
		t.Fatalf("to the stream: %d %v", code, m)
	}
	if as, _ := r.h.drv.List(context.Background()); len(as) != 0 {
		t.Errorf("something still runs over the stream: %+v", as)
	}
	ids, _ := holder.IDs(r.dir)
	for _, id := range ids {
		if holder.Held(r.dir, id) {
			t.Errorf("%s still has a holder", id)
		}
	}
}

// What cannot work is said before anything stops.
func TestRestartToTheStreamIsRefusedBeforeItStops(t *testing.T) {
	eachKind(t, testRestartToTheStreamIsRefusedBeforeItStops)
}

func testRestartToTheStreamIsRefusedBeforeItStops(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	r.rf.sessions["w9:p1"] = r.inHerdr(claudeSession(a))
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	r.stream(true)
	want, status := "claude_signed_out", 409
	if r.kind == "pi" {
		want, status = "pi_not_installed", 503
		r.h.cfg.Stream.Pi.Bin = func() string { return "" }
	} else {
		r.h.cl.Env = append(r.h.cl.Env, "FAKE_CLAUDE_AUTH=signed_out")
	}
	code, m := r.call("/api/restart", `{"agent":"w9:p1","name":"w","force_schedule":true}`)
	if code != status || m["code"] != want || len(r.rf.exits) != 0 {
		t.Errorf("%d %v, exits %v", code, m, r.rf.exits)
	}
}

// With the setting off an agent in herdr stays there, on a restart and on a
// resume.
func TestHerdrAgentStaysWithTheSettingOff(t *testing.T) {
	eachKind(t, testHerdrAgentStaysWithTheSettingOff)
}

func testHerdrAgentStaysWithTheSettingOff(t *testing.T) {
	r, a := streamedW(t)
	sid := claudeSession(a)
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	m := r.must("/api/restart", `{"agent":"w9:p1","name":"w","force_schedule":true}`)
	if paneOfAnswer(m) != "w9:p1" || m["moved"] != nil || m["session"] != sid {
		t.Fatalf("restart: %v", m)
	}
	rec := r.must("/api/park", `{"agent":"w9:p1","name":"w"}`)["record"].(map[string]any)
	m = r.must("/api/resume", `{"id":"`+rec["id"].(string)+`"}`)
	if paneOfAnswer(m) != "w9:p1" {
		t.Fatalf("resume: %v", m)
	}
	if as, _ := r.h.drv.List(context.Background()); len(as) != 0 {
		t.Errorf("over the stream: %+v", as)
	}
}

// Killed in the middle of a turn: blocked with the reason, its handoff still
// running, and told once when it is back.
func TestCutOffAgent(t *testing.T) { eachKind(t, testCutOffAgent) }

func testCutOffAgent(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	if _, err := r.h.ledger.Add(ledger.Entry{ID: "h1", AgentID: a.ID, PaneID: a.PaneID, AgentName: "w", Host: "desk", Status: ledger.Running, Worktree: r.repo}); err != nil {
		t.Fatal(err)
	}
	r.working(a.PaneID, "[[long]] build")
	waitUntil(t, "the handoff to be seen working", func() bool {
		r.h.ledger.Observe(r.h.fleet.Agents(), time.Now())
		e, _ := r.h.ledger.ByAgent(a.ID)
		return e.SawWorking
	})
	r.h.stop() // comebye is down with it: nobody saw it happen
	r.kill(a.PaneID)
	waitUntil(t, "a new holder", func() bool { return holder.Held(r.dir, a.PaneID) })
	// What the next comebye finds, before it says anything to the agent.
	var d interface {
		rigDriver
		Scan(context.Context)
	} = claude.New(claude.Options{Dir: r.dir, Bin: r.h.cl.Bin, Logf: t.Logf})
	if r.kind == "pi" {
		d = pi.New(pi.Options{Dir: r.dir, Bin: r.h.cl.Bin, Logf: t.Logf})
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.Scan(ctx)
	var g herdr.AgentInfo
	waitUntil(t, "it to show as cut off", func() bool {
		g, _ = d.Get(ctx, a.PaneID)
		return g.Status == herdr.StatusBlocked && g.Cut != nil && g.Cut.ID != 0
	})
	if g.Cut.Kind != herdr.CutHolder || !strings.Contains(g.StatusNote, "cut off in the middle of a turn: its holder was lost") {
		t.Errorf("%+v %q", g.Cut, g.StatusNote)
	}
	g.Host, g.ID = "desk", a.ID
	if got := r.h.ledger.Observe([]herdr.AgentInfo{g}, time.Now()); len(got) != 0 {
		t.Errorf("reports to capture: %+v", got)
	}
	if e, _ := r.h.ledger.ByAgent(a.ID); e.Status != ledger.Running || !e.SawWorking || e.FinalReport != "" {
		t.Errorf("its handoff: %+v", e)
	}
	r.h = r.newHub()
	r.once(r.h, a.PaneID, "cut off in the middle of a turn")
	if n := r.arrived("[[long]] build"); n != 1 {
		t.Errorf("the prompt of the cut turn arrived %d times", n)
	}
	if e, _ := r.h.ledger.ByAgent(a.ID); e.Status == ledger.Lost {
		t.Errorf("its handoff: %+v", e)
	}
}

// Killed while idle: nothing was lost, and nothing is said.
func TestIdleAgentWhoseHolderDiedIsLeftAlone(t *testing.T) {
	eachKind(t, testIdleAgentWhoseHolderDiedIsLeftAlone)
}

func testIdleAgentWhoseHolderDiedIsLeftAlone(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	pid := r.h.streamPID(a.PaneID)
	r.kill(a.PaneID)
	waitUntil(t, "a new claude", func() bool { p := r.h.streamPID(a.PaneID); return p != 0 && p != pid })
	r.idle(r.h, a.PaneID)
	time.Sleep(1200 * time.Millisecond)
	if r.arrived("cut off") != 0 {
		t.Error("an idle agent was told it was cut off")
	}
}

// The sign-in expires in a turn: it needs a look, is not told while claude is
// signed out, and is once after the sign-in.
func TestSignInExpiresInATurn(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	cred := filepath.Join(r.home, ".claude", ".credentials.json")
	if err := os.WriteFile(cred, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(cred, old, old)
	flag := filepath.Join(r.home, "expired")
	if err := os.WriteFile(flag, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	postPrompt(r.h.Server, a.PaneID, `{"text":"go on"}`)
	waitUntil(t, "it to be cut off", func() bool {
		g, _ := r.h.drv.Get(context.Background(), a.PaneID)
		return g.Status == herdr.StatusBlocked && g.Cut != nil && g.Cut.Kind == herdr.CutSignIn
	})
	time.Sleep(1500 * time.Millisecond)
	if r.arrived("cut off in the middle") != 0 {
		t.Fatal("told while signed out")
	}
	os.Remove(flag)
	now := time.Now().Add(time.Second)
	_ = os.Chtimes(cred, now, now)
	r.once(r.h, a.PaneID, "Claude is signed in again")
}

// A bulk restart counts a busy streamed agent as waiting, not as done.
func TestBulkRestartOfBusyStreamedAgent(t *testing.T) {
	eachKind(t, testBulkRestartOfBusyStreamedAgent)
}

func testBulkRestartOfBusyStreamedAgent(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	r.working(a.PaneID, "[[long]] build")
	waitUntil(t, "the list to hold it", func() bool { return len(r.h.bulkTargets("desk", r.kind, true)) == 1 })
	res := r.h.restartBulk(context.Background(), bulkBody{Host: "desk", Kind: r.kind}, true, "test")
	if res.Waiting != 1 || res.Restarted != 0 || res.Results[0].Outcome != bulkWaiting || !strings.Contains(res.Results[0].Message, "the turn it is in") {
		t.Errorf("%+v", res)
	}
}

// A message sent while a restart, or a move to the stream or back, is under
// way arrives once.
func TestMessageDuringARestart(t *testing.T) { eachKind(t, testMessageDuringARestart) }

func testMessageDuringARestart(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	r.rf.sessions["w9:p1"] = r.inHerdr(claudeSession(a))
	// during sends text once the action has begun, and waits for both.
	var begun func(pane string) bool
	during := func(text, pane string) map[string]any {
		t.Helper()
		done := make(chan struct{})
		go func() {
			defer close(done)
			for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && !begun(pane); {
				time.Sleep(time.Millisecond)
			}
			if w := postPrompt(r.h.Server, pane, `{"text":"`+text+`"}`); w.Code != 200 {
				t.Errorf("%s: %d %s", text, w.Code, w.Body)
			}
		}()
		m := r.must("/api/restart", `{"agent":"`+pane+`","name":"w"}`)
		<-done
		return m
	}
	begun = func(pane string) bool { return !r.h.restart.free(pane) }
	during("sent in a restart", a.PaneID)
	r.once(r.h, a.PaneID, "sent in a restart")
	r.idle(r.h, a.PaneID)

	r.stream(false)
	// Not before the move itself: it would start a turn, which a restart waits for.
	begun = func(pane string) bool { return r.h.onMove.left(pane) }
	if m := during("sent in a move", a.PaneID); paneOfAnswer(m) != "w9:p1" {
		t.Fatalf("to herdr: %v", m)
	}
	waitUntil(t, "the message", func() bool { return r.typed("sent in a move")+r.arrived("sent in a move") > 0 })
	time.Sleep(1200 * time.Millisecond)
	if n := r.typed("sent in a move") + r.arrived("sent in a move"); n != 1 {
		t.Errorf("it arrived %d times", n)
	}
}

// claude crashes in a turn while its holder lives: blocked, the handoff still
// running with no report, nothing starts it, and after a restart it is told
// once.
func TestCrashedClaudeIsCutOff(t *testing.T) { eachKind(t, testCrashedClaudeIsCutOff) }

func testCrashedClaudeIsCutOff(t *testing.T) {
	r := newMoveRig(t)
	r.stream(true)
	a := r.start(r.h, "w")
	if _, err := r.h.ledger.Add(ledger.Entry{ID: "h1", AgentID: a.ID, PaneID: a.PaneID, AgentName: "w", Host: "desk", Status: ledger.Running, Worktree: r.repo}); err != nil {
		t.Fatal(err)
	}
	r.working(a.PaneID, "[[long]] build")
	waitUntil(t, "the handoff to be seen working", func() bool {
		r.h.ledger.Observe(r.h.fleet.Agents(), time.Now())
		e, _ := r.h.ledger.ByAgent(a.ID)
		return e.SawWorking
	})
	c, err := holder.Dial(r.dir, a.PaneID, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pid := c.Status().AgentPID
	c.Close()
	if err := exec.Command("kill", "-9", itoa(pid)).Run(); err != nil {
		t.Fatal(err)
	}
	var g herdr.AgentInfo
	waitUntil(t, "it to show as cut off", func() bool {
		g, _ = r.h.drv.Get(context.Background(), a.PaneID)
		return g.Status == herdr.StatusBlocked && g.Cut != nil && !holder.Held(r.dir, a.PaneID)
	})
	if g.Cut.Kind != herdr.CutEnded || !strings.Contains(g.StatusNote, "cut off in the middle of a turn: "+r.kind+" ended by itself") {
		t.Errorf("%+v %q", g.Cut, g.StatusNote)
	}
	g.Host, g.ID = "desk", a.ID
	if got := r.h.ledger.Observe([]herdr.AgentInfo{g}, time.Now()); len(got) != 0 {
		t.Errorf("reports to capture: %+v", got)
	}
	if e, _ := r.h.ledger.ByAgent(a.ID); e.Status != ledger.Running || e.FinalReport != "" {
		t.Errorf("its handoff: %+v", e)
	}
	// Nothing starts it, and it holds no host up.
	time.Sleep(1500 * time.Millisecond)
	if holder.Held(r.dir, a.PaneID) || r.arrived("cut off in the middle") != 0 {
		t.Fatal("it was started again, or told, by itself")
	}
	r.h.syncStreamHolds(time.Now())
	if r.h.streamHolds.held[streamHoldName(a.PaneID)] {
		t.Error("it holds the host up")
	}
	m := r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	if m["waiting"] != nil {
		t.Fatalf("the restart waits: %v", m)
	}
	r.once(r.h, a.PaneID, "cut off in the middle of a turn")
	r.idle(r.h, a.PaneID)
	if n := r.arrived("[[long]] build"); n != 1 {
		t.Errorf("the prompt of the cut turn arrived %d times", n)
	}
}

// loses takes the session's file away once the program is asked for, so that it
// cannot go on with it. back is to be called in the end.
func (h *ackHub) loses(file string) (back func()) {
	claudes, pis := h.cl.Bin, h.cfg.Stream.Pi.Bin
	away := func(bin func() string) func() string {
		return func() string {
			_ = os.Rename(file, file+".away")
			return bin()
		}
	}
	h.cl.Bin, h.cfg.Stream.Pi.Bin = away(claudes), away(pis)
	return func() { h.cl.Bin, h.cfg.Stream.Pi.Bin = claudes, pis }
}
