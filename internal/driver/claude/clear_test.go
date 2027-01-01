package claude

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

const theDigest = "the digest of the work"

// hookFile is a coordinator's settings file: a digest after a clear, a note at
// any other start.
func hookFile(t *testing.T) string {
	t.Helper()
	say := func(text string) map[string]any {
		b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "SessionStart", "additionalContext": text}})
		return map[string]any{"type": "command", "command": "echo '" + string(b) + "'"}
	}
	b, _ := json.Marshal(map[string]any{"hooks": map[string]any{"SessionStart": []any{
		map[string]any{"matcher": "clear", "hooks": []any{say(theDigest)}},
		map[string]any{"matcher": "startup|resume|compact", "hooks": []any{say("the note")}},
	}}})
	p := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// coordRig is a sendRig whose agent was started with the hook, --model haiku
// and a list argument.
func coordRig(t *testing.T, env ...string) (*sendRig, *Driver) {
	t.Helper()
	drv, dir := newFakeDriver(t, env...)
	r := &sendRig{t: t, dir: dir}
	for _, e := range drv.Env {
		if h, ok := strings.CutPrefix(e, "HOME="); ok {
			r.home = h
		}
	}
	drv.P.(*proto).find = r.sessionFile
	a, err := drv.Start(context.Background(), driver.StartRequest{Name: "coord", Kind: Kind, Dir: gitRepo(t), Prompt: "[[say]] ready",
		Args: []string{"--model", "haiku", "--settings", hookFile(t), "--allowedTools", "A", "B"}})
	if err != nil {
		t.Fatal(err)
	}
	r.id = a.PaneID
	waitStatus(t, drv, r.id, 10*time.Second, agent.StatusIdle)
	return r, drv
}

func (r *sendRig) file(sid string) string {
	m, _ := filepath.Glob(filepath.Join(r.home, ".claude", "projects", "*", sid+".jsonl"))
	if len(m) == 0 {
		return ""
	}
	b, _ := os.ReadFile(m[0])
	return string(b)
}

func (r *sendRig) landed(a agent.AgentInfo) bool {
	return strings.Contains(r.file(a.AgentSession.Value), theDigest)
}

func (r *sendRig) session() string { return r.spec().Labels[held.LabelSession] }

func TestClearGivesANewSessionToTheSameAgent(t *testing.T) {
	t.Parallel()
	r, d := coordRig(t)
	ctx := context.Background()
	was, n := r.session(), r.starts()
	if _, err := d.SetModel(ctx, r.id, "sonnet"); err != nil {
		t.Fatal(err)
	}
	got, err := d.Clear(ctx, r.id, 10*time.Second, r.landed)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := d.Get(ctx, r.id)
	if got.Before != was || got.After == was || got.After != r.session() || a.AgentSession.Value != got.After || a.Name != "coord" || a.Status != agent.StatusIdle {
		t.Fatalf("cleared %+v, was on %s, the agent is %+v", got, was, a)
	}
	if r.starts() != n {
		t.Errorf("claude was started again")
	}
	sp := r.spec()
	if _, ok := sp.Labels[LabelClearing]; ok || sp.Labels[held.LabelEarlier] != was || held.FlagArg(sp.Argv, "--model") != "sonnet" || a.StateLabels["model"] != "claude-sonnet-fake" {
		t.Errorf("spec %v %q, model %s", sp.Labels, sp.Argv, a.StateLabels["model"])
	}
	if c := strings.Count(r.file(got.After), theDigest); c != 1 {
		t.Errorf("the digest is in the new session %d times", c)
	}
	if !strings.Contains(r.file(was), "ready") {
		t.Error("the session before is not there to read")
	}
	// It goes on from there, also when it is started again: with no digest.
	if _, err := d.Restart(ctx, r.id, false); err != nil {
		t.Fatal(err)
	}
	r.send(d, held.NewMessageID(), "after the restart", 10*time.Second)
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	f := r.file(got.After)
	if r.session() != got.After || strings.Count(f, theDigest) != 1 || !strings.Contains(f, "after the restart") {
		t.Errorf("on %s after the restart: %s", r.session(), f)
	}
	if a, _ = d.Get(ctx, r.id); a.StateLabels["model"] != "claude-sonnet-fake" {
		t.Errorf("model %s after the restart", a.StateLabels["model"])
	}
}

// What cannot be cleared is refused, and nothing is sent to it.
func TestClearIsRefusedWhileBusy(t *testing.T) {
	t.Parallel()
	r, d := coordRig(t)
	ctx := context.Background()
	r.send(d, held.NewMessageID(), "[[long]] build", 10*time.Second)
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusWorking)
	if _, err := d.Clear(ctx, r.id, time.Second, r.landed); !driver.IsCode(err, held.CodeBusy) {
		t.Fatalf("while it works: %v", err)
	}
	if _, err := d.SetModel(ctx, r.id, "opus"); !driver.IsCode(err, held.CodeBusy) {
		t.Fatalf("while it works: %v", err)
	}
	if err := d.StopTurn(r.id); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	term, err := holder.LockTerm(r.dir, r.id)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Release()
	if _, err := d.Clear(ctx, r.id, time.Second, r.landed); !driver.IsCode(err, held.CodeTaken) {
		t.Fatalf("with a terminal: %v", err)
	}
	if _, err := d.SetModel(ctx, r.id, "opus"); !driver.IsCode(err, held.CodeTaken) {
		t.Fatalf("with a terminal: %v", err)
	}
	if n := r.arrived("/clear"); n != 0 || r.spec().Labels[LabelClearing] != "" {
		t.Errorf("/clear arrived %d times, %v", n, r.spec().Labels)
	}
}

// No new session, claude ends, or the new session has no digest: the agent is
// back on the session it had, which still knows its first message.
func TestClearThatFailsGoesBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, env string
		landed    bool
		starts    int
	}{{"no new session", "never", true, 0}, {"claude ends", "dies", true, 1}, {"no digest", "", false, 1}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, d := coordRig(t, "FAKE_CLAUDE_CLEAR="+c.env)
			ctx := context.Background()
			was, n := r.session(), r.starts()
			_, err := d.Clear(ctx, r.id, 1500*time.Millisecond, func(a agent.AgentInfo) bool { return c.landed && r.landed(a) })
			if !driver.IsCode(err, CodeNotCleared) {
				t.Fatalf("got %v", err)
			}
			if sp := r.spec(); sp.Labels[held.LabelSession] != was || sp.Labels[LabelClearing] != "" || sp.Labels[held.LabelEarlier] != "" || !slices.Contains(sp.Argv, was) {
				t.Errorf("spec %v %q", sp.Labels, sp.Argv)
			}
			if got := r.starts() - n; got != c.starts {
				t.Errorf("%d starts, want %d", got, c.starts)
			}
			r.send(d, held.NewMessageID(), "[[recall]]", 10*time.Second)
			a := waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
			if a.AgentSession.Value != was || a.Cut != nil || !strings.Contains(r.text(d), "first: [[say]] ready") {
				t.Errorf("%+v: %s", a, r.text(d))
			}
		})
	}
}

// comebye stops at each point of a fresh start: the next one finishes it, or
// the agent is on the session it had. A message sent meanwhile waits.
func TestClearLeftHalfway(t *testing.T) {
	t.Parallel()
	begin := func(r *sendRig, send bool) string {
		msg := held.NewMessageID()
		sp := r.spec()
		sp.Labels[LabelClearing] = sp.Labels[held.LabelSession] + " " + msg
		if err := holder.WriteSpec(r.dir, sp); err != nil {
			r.t.Fatal(err)
		}
		if send {
			r.raw(MessageLine(msg, "/clear"))
		}
		return msg
	}
	t.Run("before it was sent", func(t *testing.T) {
		t.Parallel()
		r, _ := coordRig(t)
		was, n := r.session(), r.starts()
		begin(r, false)
		d := r.restarted()
		if ids := d.Clearing(); !slices.Equal(ids, []string{r.id}) {
			t.Fatalf("clearing %v", ids)
		}
		msg := held.NewMessageID()
		if r.send(d, msg, "waits", 300*time.Millisecond) || r.arrived("waits") != 0 {
			t.Error("a message was given to it meanwhile")
		}
		if _, err := d.FinishClear(context.Background(), r.id, 5*time.Second, r.landed); !driver.IsCode(err, CodeNotCleared) {
			t.Fatalf("got %v", err)
		}
		if r.session() != was || r.starts() != n || d.IsClearing(r.id) || !r.send(d, msg, "waits", 10*time.Second) {
			t.Errorf("on %s, %d starts", r.session(), r.starts()-n)
		}
	})
	t.Run("after it was sent", func(t *testing.T) {
		t.Parallel()
		r, _ := coordRig(t)
		was := r.session()
		begin(r, true)
		d := r.restarted()
		got, err := d.FinishClear(context.Background(), r.id, 10*time.Second, r.landed)
		if err != nil || got.Before != was || got.After == was || r.session() != got.After || d.IsClearing(r.id) {
			t.Fatalf("%+v %v, on %s", got, err, r.session())
		}
	})
	t.Run("on the way back", func(t *testing.T) {
		t.Parallel()
		r, _ := coordRig(t)
		was := r.session()
		begin(r, true)
		d := r.restarted()
		waitUntil(t, "the new session", 10*time.Second, func() bool { return r.session() != was })
		left := r.session()
		sp := r.spec()
		sp.Labels[LabelClearing] += " back"
		if err := held.ToSession(proto{}, &sp, was); err != nil {
			t.Fatal(err)
		}
		if err := holder.WriteSpec(r.dir, sp); err != nil {
			t.Fatal(err)
		}
		if _, err := d.FinishClear(context.Background(), r.id, 10*time.Second, r.landed); !driver.IsCode(err, CodeNotCleared) {
			t.Fatalf("got %v", err)
		}
		r.send(d, held.NewMessageID(), "back again", 10*time.Second)
		if r.session() != was || strings.Contains(r.file(left), "back again") || !strings.Contains(r.file(was), "back again") {
			t.Errorf("on %s, left %s", r.session(), left)
		}
	})
	t.Run("its holder was lost too", func(t *testing.T) {
		t.Parallel()
		r, d0 := coordRig(t)
		was := r.session()
		begin(r, true)
		waitUntil(t, "the new session", 10*time.Second, func() bool { return r.session() != was })
		waitStatus(t, d0, r.id, 10*time.Second, agent.StatusIdle)
		r.killAgent()
		d := r.restarted()
		got, err := d.FinishClear(context.Background(), r.id, 20*time.Second, r.landed)
		if err != nil || got.After == was || r.session() != got.After {
			t.Fatalf("%+v %v", got, err)
		}
		if n := strings.Count(r.file(got.After), theDigest); n != 1 {
			t.Errorf("the digest %d times", n)
		}
	})
}

// A /clear the user types in the chat moves the agent to its new session too.
func TestClearSentByTheUserIsFollowed(t *testing.T) {
	t.Parallel()
	r, d := coordRig(t)
	was := r.session()
	r.send(d, held.NewMessageID(), "/clear", 10*time.Second)
	waitUntil(t, "the new session", 10*time.Second, func() bool { return r.session() != was })
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	now := r.session()
	if _, err := d.Restart(context.Background(), r.id, false); err != nil {
		t.Fatal(err)
	}
	r.send(d, held.NewMessageID(), "in the new one", 10*time.Second)
	if r.session() != now || !strings.Contains(r.file(now), "in the new one") {
		t.Errorf("on %s, want %s", r.session(), now)
	}
}

func TestSetModel(t *testing.T) {
	t.Parallel()
	r, d := coordRig(t)
	ctx := context.Background()
	was := r.session()
	_, err := d.SetModel(ctx, r.id, "nosuch-model")
	a, _ := d.Get(ctx, r.id)
	if !driver.IsCode(err, "unknown_model") || held.FlagArg(r.spec().Argv, "--model") != "haiku" || a.Status != agent.StatusIdle || a.StateLabels["model"] != "claude-haiku-fake" {
		t.Fatalf("an unknown model: %v, %q, %+v", err, r.spec().Argv, a)
	}
	got, err := d.SetModel(ctx, r.id, "opus")
	a, _ = d.Get(ctx, r.id)
	if err != nil || got != "claude-opus-fake" || a.StateLabels["model"] != got || a.Status != agent.StatusIdle || a.AgentSession.Value != was {
		t.Fatalf("got %q %v, %+v", got, err, a)
	}
	time.Sleep(200 * time.Millisecond) // what claude prints about it comes after its answer
	if a, _ = d.Get(ctx, r.id); a.Status != agent.StatusIdle {
		t.Fatalf("%s after the switch", a.Status)
	}
	args, _ := d.CallerArgs(r.id)
	if held.FlagArg(args, "--model") != "opus" || !slices.Equal(args[len(args)-3:], []string{"--allowedTools", "A", "B"}) {
		t.Errorf("it is started with %q", args)
	}
	if err := d.Park(ctx, r.id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resume(ctx, r.id); err != nil {
		t.Fatal(err)
	}
	r.send(d, held.NewMessageID(), "x", 10*time.Second)
	if a = waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle); a.StateLabels["model"] != "claude-opus-fake" {
		t.Errorf("%s after a park", a.StateLabels["model"])
	}
}

// comebye stopped between claude's answer and the spec: the next one writes it.
func TestSetModelLeftHalfway(t *testing.T) {
	t.Parallel()
	r, d := coordRig(t)
	spec := r.spec()
	if _, err := d.SetModel(context.Background(), r.id, "opus"); err != nil {
		t.Fatal(err)
	}
	if err := holder.WriteSpec(r.dir, spec); err != nil {
		t.Fatal(err)
	}
	r.restarted()
	waitUntil(t, "the model in the spec", 5*time.Second, func() bool { return held.FlagArg(r.spec().Argv, "--model") == "opus" })
}

func TestWithModel(t *testing.T) {
	for _, c := range [][2]string{
		{"claude -p --session-id S --allowedTools A B", "claude -p --session-id S --model m --allowedTools A B"},
		{"claude -p --resume S --model=x --y", "claude -p --resume S --model m --y"},
		{"claude -p --resume S --y --model x", "claude -p --resume S --y --model m"},
	} {
		if got := strings.Join(withModel(strings.Fields(c[0]), "m"), " "); got != c[1] {
			t.Errorf("%s: %s", c[0], got)
		}
	}
	if withModel(nil, "m") != nil {
		t.Error("a command from nothing")
	}
}

// The terminal's claude runs the coordinator's hooks and comebye's: it goes by
// one --settings.
func TestTerminalKeepsTheAgentsSettings(t *testing.T) {
	file := hookFile(t)
	out := filepath.Join(t.TempDir(), "ran")
	for _, set := range [][]string{{"--settings", file}, {"--settings=" + file}} {
		argv, err := withSessionHook(append(append([]string{"claude", "--resume", "S"}, set...), "--allowedTools", "A"), "echo mine >>"+out)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, a := range argv {
			if strings.HasPrefix(a, "--settings") {
				n++
			}
		}
		if n != 1 || argv[len(argv)-1] != "A" {
			t.Fatalf("%q", argv)
		}
		f := &fake{o: FakeOptions{Args: argv}}
		cmds := f.sessionHooks("clear")
		if len(cmds) != 2 || !strings.Contains(cmds[0], theDigest) {
			t.Fatalf("hooks %q", cmds)
		}
		if err := exec.Command("sh", "-c", cmds[1]).Run(); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(out); string(b) != "mine\nmine\n" {
		t.Errorf("ran %q", b)
	}
	if _, err := withSessionHook([]string{"claude", "--settings", file + ".gone"}, "x"); err == nil {
		t.Error("settings that cannot be read are dropped silently")
	}
}

// The holder was lost once claude was on the new session, which has no digest:
// the claude that runs is on the new one, and says nothing of it.
func TestClearHolderLostWithoutDigestGoesBack(t *testing.T) {
	r, d0 := coordRig(t)
	was := r.session()
	msg := held.NewMessageID()
	sp := r.spec()
	sp.Labels[LabelClearing] = was + " " + msg
	if err := holder.WriteSpec(r.dir, sp); err != nil {
		t.Fatal(err)
	}
	r.raw(MessageLine(msg, "/clear"))
	waitUntil(t, "the new session", 10*time.Second, func() bool { return r.session() != was })
	waitStatus(t, d0, r.id, 10*time.Second, agent.StatusIdle)
	left := r.session()
	r.killAgent()
	d := r.restarted()
	_, err := d.FinishClear(context.Background(), r.id, time.Second, func(agent.AgentInfo) bool { return false })
	if err == nil || !strings.Contains(err.Error(), "back on the session it had") || d.startedOn(r.id) != was {
		t.Fatalf("%v; claude runs on %s, had %s", err, d.startedOn(r.id), was)
	}
	r.send(d, held.NewMessageID(), "after going back", 10*time.Second)
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	if !strings.Contains(r.file(was), "after going back") || strings.Contains(r.file(left), "after going back") || r.session() != was {
		t.Errorf("the message went to the wrong session; the spec has %s", r.session())
	}
}

// The user has it in a terminal while the way back is unfinished: the session
// they went to stays.
func TestClearBackLeavesATerminalsSession(t *testing.T) {
	r, d := coordRig(t)
	was := r.session()
	term, err := holder.LockTerm(r.dir, r.id)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Release()
	if _, _, err := (held.Take{Dir: r.dir, ID: r.id}).Do(context.Background()); err != nil {
		t.Fatal(err)
	}
	sp := r.spec()
	sp.Labels[LabelClearing] = was + " " + held.NewMessageID() + " back"
	if err := holder.WriteSpec(r.dir, sp); err != nil {
		t.Fatal(err)
	}
	user := held.NewSessionID()
	if err := held.SetSession(r.dir, r.id, user, nil); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "it to be taken", 5*time.Second, func() bool { return d.IsTaken(r.id) })
	if _, err = d.FinishClear(context.Background(), r.id, time.Second, r.landed); err == nil || r.session() != user || d.IsClearing(r.id) {
		t.Errorf("%v; on %s, the user went to %s", err, r.session(), user)
	}
}
