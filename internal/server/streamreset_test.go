package server

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/digest"
	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/playbook"
)

// writeHook writes the coordinator's hook settings: a clear gets the digest
// (or, without one, nothing), any other start the note.
func (r *moveRig) writeHook(withDigest bool) {
	r.t.Helper()
	group := func(matcher, text string) map[string]any {
		b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "SessionStart", "additionalContext": text}})
		return map[string]any{"matcher": matcher, "hooks": []any{map[string]any{"type": "command", "command": "echo '" + string(b) + "'"}}}
	}
	groups := []any{group("startup|resume|compact", hookMarker+" the hook")}
	if withDigest {
		groups = append(groups, group("clear", digest.Marker+" the digest"))
	}
	b, _ := json.Marshal(map[string]any{"hooks": map[string]any{"SessionStart": groups}})
	p := filepath.Join(r.st, "coordinator", playbook.HookSettingsName)
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// coordinator launches a coordinator on the stream whose context is large.
func (r *moveRig) coordinator() herdr.AgentInfo {
	r.t.Helper()
	r.stream(true)
	m := r.must("/api/launch", `{"coordinator":true,"new_coordinator":true,"name":"lead","kind":"claude","model":"haiku","prompt":"[[say]] first"}`)
	pane := paneOfAnswer(m)
	if !holder.ValidID(pane) || m["coordinator"] != true || m["stream"] != true || m["warnings"] != nil {
		r.t.Fatalf("launched %v", m)
	}
	if !r.h.isCoordinator("desk/"+pane, "lead") {
		r.t.Fatal("no role")
	}
	a := r.idle(r.h, pane)
	r.say(pane, "[[tokens]] 160000")
	return a
}

func (r *moveRig) digests(session string) int {
	b, _ := os.ReadFile(r.session(session))
	return strings.Count(string(b), digest.Marker)
}

func (r *moveRig) sessionNow(pane string) string {
	a, err := r.h.drv.Get(context.Background(), pane)
	if err != nil {
		r.t.Fatal(err)
	}
	return claudeSession(a)
}

// A streamed coordinator is launched, given a fresh start, taken to herdr and
// back: its role and its past fresh starts go with it.
func TestStreamedCoordinator(t *testing.T) {
	r := newMoveRig(t)
	r.writeHook(true)
	a := r.coordinator()
	before := claudeSession(a)
	args, _ := r.h.drv.CallerArgs(a.PaneID)
	if got := strings.Join(args, " "); !strings.Contains(got, "--model haiku --settings ") || strings.Index(got, "--settings") > strings.Index(got, "--allowedTools") {
		t.Errorf("started with %s", got)
	}

	m := r.must("/api/coordinator/reset", `{"agent_id":"`+a.ID+`"}`)
	after := m["session_after"].(string)
	if m["session_before"] != before || after == before || m["digest_landed"] != true || m["tokens"] != 160000.0 {
		t.Fatalf("fresh start: %v", m)
	}
	now := r.idle(r.h, a.PaneID)
	if claudeSession(now) != after || now.Name != "lead" || !r.h.isCoordinator(a.ID, "lead") || r.digests(after) != 1 {
		t.Fatalf("%+v, %d digests", now, r.digests(after))
	}
	if f := r.h.resets.get(); f.Last == nil || !f.Last.DigestLanded || f.Last.SessionAfter != after || f.Last.Trigger != "manual" || len(f.Going) != 0 {
		t.Errorf("kept %+v", f)
	}
	if b, _ := os.ReadFile(r.session(before)); !strings.Contains(string(b), "first") {
		t.Error("the session before cannot be read")
	}
	if st, ci := r.h.contextLocal(a.PaneID); st != 200 || !ci.(contextInfo).HookActive || ci.(contextInfo).Session != after {
		t.Errorf("context: %d %+v", st, ci)
	}

	r.rf.sessions["w9:p1"] = &herdr.AgentSessionInfo{Agent: "claude", Kind: "id", Value: after}
	r.cwd = filepath.Join(r.st, "coordinators", "lead")
	r.stream(false)
	m = r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"lead","force_schedule":true}`)
	if paneOfAnswer(m) != "w9:p1" || m["moved"] != "herdr" || m["session"] != after {
		t.Fatalf("to herdr: %v", m)
	}
	started, _ := json.Marshal(r.rf.starts[0]["args"])
	if !strings.HasPrefix(string(started), `["--resume","`+after+`"`) || !strings.Contains(string(started), "--settings") {
		t.Errorf("started with %s", started)
	}
	follows := func(id string) {
		t.Helper()
		waitUntil(t, "the role to follow to "+id, func() bool {
			r.h.rebindParked(r.h.fleet.Agents())
			return r.h.isCoordinator(id, "lead")
		})
		if f := r.h.resets.get(); f.Last.AgentID != id {
			t.Errorf("the last fresh start is %s's, not %s's", f.Last.AgentID, id)
		}
	}
	follows("desk/w9:p1")

	r.stream(true)
	m = r.must("/api/restart", `{"agent":"w9:p1","name":"lead","force_schedule":true}`)
	back := paneOfAnswer(m)
	if !holder.ValidID(back) || m["moved"] != "stream" || m["session"] != after {
		t.Fatalf("to the stream: %v", m)
	}
	r.idle(r.h, back)
	follows("desk/" + back)
	r.say(back, "[[tokens]] 170000")
	if m = r.must("/api/coordinator/reset", `{}`); m["session_before"] != after || m["digest_landed"] != true {
		t.Errorf("a fresh start after the moves: %v", m)
	}
}

// A coordinator whose claude crashes in a turn is cut off and not finished,
// before and after a fresh start: it takes no fresh start then, and a restart
// goes on with the session it has, as the same coordinator, told once.
func TestCrashedCoordinatorIsCutOff(t *testing.T) {
	r := newMoveRig(t)
	r.writeHook(true)
	r.h.cfg.CoordinatorResetTokens = 150000
	a := r.coordinator()
	crash := func(session, text string) {
		t.Helper()
		r.working(a.PaneID, text)
		c, err := holder.Dial(r.dir, a.PaneID, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		pid := c.Status().AgentPID
		c.Close()
		if err := exec.Command("kill", "-9", strconv.Itoa(pid)).Run(); err != nil {
			t.Fatal(err)
		}
		var g herdr.AgentInfo
		waitUntil(t, "it to show as cut off", func() bool {
			g, _ = r.h.drv.Get(context.Background(), a.PaneID)
			return g.Status == herdr.StatusBlocked && g.Cut != nil && !holder.Held(r.dir, a.PaneID)
		})
		if g.Cut.Kind != herdr.CutEnded || claudeSession(g) != session {
			t.Errorf("cut %+v on %s, not %s", g.Cut, claudeSession(g), session)
		}
		waitUntil(t, "the list to say so", func() bool { l := r.h.resolveAgent(a.PaneID); return l != nil && l.Cut != nil })
		if code, m := r.call("/api/coordinator/reset", `{"agent_id":"`+a.ID+`"}`); code == 200 {
			t.Errorf("a fresh start of a cut-off coordinator: %v", m)
		}
		time.Sleep(1200 * time.Millisecond)
		if g, _ = r.h.drv.Get(context.Background(), a.PaneID); g.Cut == nil || g.Status != herdr.StatusBlocked || holder.Held(r.dir, a.PaneID) {
			t.Errorf("it did not stay cut off: %s %+v", g.Status, g.Cut)
		}
		told := r.arrived("cut off in the middle of a turn")
		if m := r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"lead"}`); m["waiting"] != nil || m["session"] != session || paneOfAnswer(m) != a.PaneID {
			t.Fatalf("the restart: %v", m)
		}
		waitUntil(t, "the note", func() bool { return r.arrived("cut off in the middle of a turn") > told })
		if now := r.idle(r.h, a.PaneID); now.Cut != nil || claudeSession(now) != session || !r.h.isCoordinator(a.ID, "lead") {
			t.Errorf("after the restart: %+v", now)
		}
		if n := r.arrived("cut off in the middle of a turn") - told; n != 1 {
			t.Errorf("told %d times", n)
		}
	}
	crash(claudeSession(a), "[[long]] before")
	r.say(a.PaneID, "[[tokens]] 160000")
	// A fresh start waits for a message on its way, and none stays so.
	waitUntil(t, "the messages to be settled", func() bool {
		return !slices.ContainsFunc(r.h.messages.List(), func(m outbox.Record) bool { return m.State != outbox.Sent })
	})
	m := r.must("/api/coordinator/reset", `{"agent_id":"`+a.ID+`"}`)
	after := m["session_after"].(string)
	if m["digest_landed"] != true || after == claudeSession(a) {
		t.Fatalf("fresh start: %v", m)
	}
	r.idle(r.h, a.PaneID)
	crash(after, "[[long]] after")
	if f := r.h.resets.get(); f.Last == nil || f.Last.SessionAfter != after || len(f.Going) != 0 {
		t.Errorf("kept %+v", f)
	}
}

// Without the digest the coordinator goes on with the session it had, and the
// user is told; the hub does not try at each look.
func TestFreshStartWithoutTheDigestGoesBack(t *testing.T) {
	r := newMoveRig(t)
	r.writeHook(false)
	r.h.resetWait = 500 * time.Millisecond
	r.h.cfg.CoordinatorResetTokens = 150000
	a := r.coordinator()
	before := claudeSession(a)
	code, m := r.call("/api/coordinator/reset", `{"agent_id":"`+a.ID+`"}`)
	if code != 502 || m["code"] != claude.CodeNotCleared || !strings.Contains(m["message"].(string), "back on the session it had") {
		t.Fatalf("%d %v", code, m)
	}
	if n := len(r.h.todos.List("")); n != 0 {
		t.Errorf("%d to-dos about an answer the user got", n)
	}
	r.idle(r.h, a.PaneID)
	tick := func() { r.h.resetTick(context.Background(), time.Now()) }
	tick()
	d := r.h.resets.get().Due[a.ID]
	if d.Failed == nil || !strings.Contains(d.Why, "back on the session") || len(r.h.todos.List("")) != 1 {
		t.Fatalf("due %+v, %d to-dos", d, len(r.h.todos.List("")))
	}
	n := r.arrived("/clear")
	r.idle(r.h, a.PaneID)
	tick()
	if r.arrived("/clear") != n || r.h.resets.get().Due[a.ID].Failed == nil {
		t.Error("tried again at the next look")
	}
	if got := r.sessionNow(a.PaneID); got != before || len(r.h.resets.get().Going) != 0 || r.h.resets.get().Last != nil {
		t.Errorf("on %s, was on %s: %+v", got, before, r.h.resets.get())
	}
	if got := r.say(a.PaneID, "[[recall]]"); !strings.Contains(got, "first") {
		t.Errorf("it does not remember: %s", got)
	}
}

func TestFreshStartWaitsForAMessageOnItsWay(t *testing.T) {
	r := newMoveRig(t)
	r.writeHook(true)
	a := r.coordinator()
	r.h.stop() // nothing sends it meanwhile
	r.h.messages.Put(outbox.Record{Key: messageKey(held.NewMessageID()), To: a.ID, State: outbox.Pending, Ack: true, Mark: -1, Text: "x"})
	if code, m := r.call("/api/coordinator/reset", `{}`); code != 409 || m["code"] != "queued" || len(r.h.resets.get().Going) != 0 {
		t.Errorf("%d %v", code, m)
	}
}

// comebye stops once /clear is with claude: the next one finishes the fresh
// start and records it, once.
func TestFreshStartIsFinishedByTheNextComebye(t *testing.T) {
	r := newMoveRig(t)
	r.writeHook(true)
	a := r.coordinator()
	before := claudeSession(a)
	r.h.stop()
	r.h.waitBackground()
	if err := r.h.resets.update(func(f *resetFile) {
		f.Going[a.ID] = resetGoing{At: time.Now().UTC(), Name: "lead", By: "me", Trigger: "manual", Tokens: 160000, Session: before}
	}); err != nil {
		t.Fatal(err)
	}
	msg := held.NewMessageID()
	sp, err := holder.ReadSpec(r.dir, a.PaneID)
	if err != nil {
		t.Fatal(err)
	}
	sp.Labels[claude.LabelClearing] = before + " " + msg
	if err := holder.WriteSpec(r.dir, sp); err != nil {
		t.Fatal(err)
	}
	c, err := holder.Dial(r.dir, a.PaneID, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.SendLine(claude.MessageLine(msg, "/clear"))
	c.Close()
	if err != nil {
		t.Fatal(err)
	}

	r.h = r.newHub()
	waitUntil(t, "the fresh start to be finished", func() bool {
		return !r.h.drv.IsClearing(a.PaneID) && r.sessionNow(a.PaneID) != before
	})
	now := r.idle(r.h, a.PaneID)
	waitUntil(t, "the record", func() bool {
		r.h.resetTick(context.Background(), time.Now())
		return r.h.resets.get().Last != nil
	})
	r.h.resetTick(context.Background(), time.Now())
	f := r.h.resets.get()
	if f.Last.SessionAfter != claudeSession(now) || !f.Last.DigestLanded || f.Last.By != "me" || len(f.History) != 1 || len(f.Going) != 0 || r.digests(claudeSession(now)) != 1 {
		t.Errorf("%+v", f)
	}
}

// The loops as they run, with the list as far behind as a real one: a fresh
// start whose answer was lost is recorded, and no to-do says it failed.
func TestLostAnswerIsRecordedOnce(t *testing.T) {
	r := newMoveRig(t)
	r.writeHook(true)
	a := r.coordinator()
	before := claudeSession(a)
	g := resetGoing{At: time.Now().UTC(), Name: "lead", By: "me", Trigger: "manual", Session: before}
	if err := r.h.resets.update(func(f *resetFile) { f.Going[a.ID] = g }); err != nil {
		t.Fatal(err)
	}
	r.h.manager.SetDebounce(time.Hour) // it does not hear of the new session
	if _, err := r.h.drv.Clear(context.Background(), a.PaneID, 10*time.Second, r.h.digestLanded); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		r.h.settleGoing(context.Background(), []herdr.AgentInfo{a})
	}
	f := r.h.resets.get()
	if f.Last == nil || f.Last.SessionBefore != before || f.Last.SessionAfter != r.sessionNow(a.PaneID) || len(f.History) != 1 || len(f.Going) != 0 || len(r.h.todos.List("")) != 0 {
		t.Errorf("%+v, %d to-dos", f, len(r.h.todos.List("")))
	}
}

// A move whose two ends both failed leaves a coordinator parked, in a
// directory outside the launch roots: it is resumed from there.
func TestParkedCoordinatorIsResumed(t *testing.T) {
	r := newMoveRig(t)
	r.writeHook(true)
	a := r.coordinator()
	if err := r.h.drv.Park(context.Background(), a.PaneID, false); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.st, "coordinators", "lead")
	if err := r.h.parkStore().Add(park.Record{ID: "pk_coord0001", Name: "lead", Kind: "claude", Host: "desk", SessionKind: "id", Session: claudeSession(a),
		CWD: dir, Worktree: dir, PaneID: a.PaneID, ParkedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if m := r.must("/api/resume", `{"id":"pk_coord0001"}`); paneOfAnswer(m) != a.PaneID {
		t.Errorf("%v", m)
	}
}

// A streamed agent's model is switched on its session, and it keeps the model
// through a restart and through herdr.
func TestSwitchModelOfAStreamedAgent(t *testing.T) {
	r, a := streamedW(t)
	if _, err := r.h.ledger.Add(ledger.Entry{ID: "h1", AgentID: "desk/" + a.PaneID, PaneID: a.PaneID, AgentName: "w", Host: "desk", Status: ledger.Running, Worktree: r.repo}); err != nil {
		t.Fatal(err)
	}
	path := "/api/agents/" + a.PaneID + "/model"
	code, m := r.call(path, `{"model":"claude-nosuch-1"}`)
	if code != 400 || m["code"] != "unknown_model" {
		t.Fatalf("an unknown model: %d %v", code, m)
	}
	m = r.must(path, `{"model":"sonnet"}`)
	if m["runs"] != "claude-sonnet-fake" || m["model"] != "sonnet" {
		t.Fatalf("switched: %v", m)
	}
	if e, _ := r.h.ledger.ByAgent("desk/" + a.PaneID); e.Model != "sonnet" {
		t.Errorf("the handoff has %q", e.Model)
	}
	on := func(pane string) {
		t.Helper()
		r.say(pane, "x")
		if got, _ := r.h.drv.Get(context.Background(), pane); got.StateLabels["model"] != "claude-sonnet-fake" || claudeSession(got) != claudeSession(a) {
			t.Errorf("runs %s on %s", got.StateLabels["model"], claudeSession(got))
		}
	}
	on(a.PaneID)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	r.idle(r.h, a.PaneID)
	on(a.PaneID)
	r.stream(false)
	r.must("/api/restart", `{"agent":"`+a.PaneID+`","name":"w"}`)
	if b, _ := json.Marshal(r.rf.starts[0]["args"]); !strings.Contains(string(b), `"--model","sonnet"`) {
		t.Errorf("in herdr with %s", b)
	}
	r.stream(true)
	back := paneOfAnswer(r.must("/api/restart", `{"agent":"w9:p1","name":"w","force_schedule":true}`))
	r.idle(r.h, back)
	on(back)

	r.working(back, "[[long]] build")
	if code, m = r.call("/api/agents/"+back+"/model", `{"model":"opus"}`); code != 409 || m["code"] != "agent_busy" {
		t.Errorf("while it works: %d %v", code, m)
	}
}
