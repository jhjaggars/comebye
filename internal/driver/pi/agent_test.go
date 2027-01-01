package pi

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// recall is what the agent says the first message of its session was.
func (r *rig) recall() string {
	r.t.Helper()
	r.send(held.NewMessageID(), "[[recall]]", 10*time.Second)
	r.wait(agent.StatusIdle)
	return r.last()
}

// last is the newest line of the conversation.
func (r *rig) last() string {
	r.drv.Mu.Lock()
	defer r.drv.Mu.Unlock()
	l := r.drv.Agents[r.id].Sess.Lines
	return l[len(l)-1]
}

func TestStartKnowsItsSession(t *testing.T) {
	r := newRig(t)
	a := r.wait(agent.StatusIdle)
	as := a.AgentSession
	if as == nil || as.Kind != "path" || !strings.HasSuffix(as.Value, "_"+r.spec().Labels[held.LabelSession]+".jsonl") || a.Agent != "pi" ||
		a.StateLabels["runtime"] != held.Runtime || a.StateLabels["model"] != "fake/one" || a.StateLabels["pi_version"] != MinVersion {
		t.Fatalf("%+v %+v", a, as)
	}
	if args, ok := r.drv.CallerArgs(r.id); !ok || !slices.Equal(args, []string{"--model", "fake/one"}) {
		t.Fatalf("CallerArgs = %q %v", args, ok)
	}
	// What it writes many times over is not in the journal.
	r.send(held.NewMessageID(), "hello", 5*time.Second)
	r.wait(agent.StatusIdle)
	for _, l := range journalLines(t, r.dir, r.id, holder.KindOut) {
		if strings.Contains(l, "message_update") || strings.Contains(l, "message_start") {
			t.Fatalf("journalled: %s", l)
		}
	}
}

func TestVersions(t *testing.T) {
	for v, ok := range map[string]bool{"1.5.0": true, "1.5.1": true, "1.10.0": true, "1.4.9": false, "0.99.0": false, "2.0.0": false, "x": false} {
		if err := Supported(v); (err == nil) != ok {
			t.Errorf("Supported(%s) = %v", v, err)
		}
	}
	t.Setenv("PI_TEST_FAKE", "1")
	t.Setenv("FAKE_PI_VERSION", "0.80.1")
	d := New(Options{Dir: holders(t), Bin: func() string { return os.Args[0] }, Logf: t.Logf})
	if _, err := d.Start(context.Background(), driver.StartRequest{Name: "old", Dir: t.TempDir()}); !driver.IsCode(err, "pi_version") || !strings.Contains(err.Error(), "0.80.1") {
		t.Fatalf("Start with an old pi: %v", err)
	}
	d = New(Options{Dir: d.Dir, Bin: func() string { return "" }})
	if err := d.Ready(context.Background()); !driver.IsCode(err, "pi_not_installed") {
		t.Fatalf("Ready with no pi: %v", err)
	}
}

// Park, resume and restart keep the id and the session.
func TestParkResumeRestart(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	// Nothing said yet: there is no file to go on with.
	if _, err := r.drv.Restart(ctx, r.id, false); err != nil {
		t.Fatal(err)
	}
	was := r.spec().Labels[held.LabelSession]
	r.send(held.NewMessageID(), "the first task", 5*time.Second)
	r.wait(agent.StatusIdle)
	if err := r.drv.Park(ctx, r.id, false); err != nil || !r.drv.Parked(r.id) || holder.Held(r.dir, r.id) {
		t.Fatalf("Park: %v", err)
	}
	a, err := r.drv.Resume(ctx, r.id)
	if err != nil || a.PaneID != r.id {
		t.Fatalf("Resume: %+v %v", a, err)
	}
	if got := r.recall(); got != "the first task" {
		t.Fatalf("after the resume: %q", got)
	}
	if _, err := r.drv.Restart(ctx, r.id, false); err != nil {
		t.Fatal(err)
	}
	if got := r.recall(); got != "the first task" || r.spec().Labels[held.LabelSession] != was {
		t.Fatalf("after the restart: %q", got)
	}
}

// What a restart and a park refuse, and a forced one.
func TestRestartRefuses(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	r.send(held.NewMessageID(), "the first task", 5*time.Second)
	r.wait(agent.StatusIdle)
	// Its session's file is gone: it does not begin an empty one in its place.
	f := r.spec().Labels[LabelFile]
	if err := os.Rename(f, f+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.drv.Restart(ctx, r.id, false); !driver.IsCode(err, "session_gone") || !holder.Held(r.dir, r.id) {
		t.Fatalf("Restart with no session file: %v", err)
	}
	_ = os.Rename(f+".away", f)
	// A turn that runs is not stopped for it.
	r.send(held.NewMessageID(), "[[long]]", 5*time.Second)
	if _, err := r.drv.Restart(ctx, r.id, false); !driver.IsCode(err, held.CodeBusy) {
		t.Fatalf("Restart in a turn: %v", err)
	}
	if err := r.drv.Park(ctx, r.id, false); !driver.IsCode(err, held.CodeBusy) {
		t.Fatalf("Park in a turn: %v", err)
	}
	if _, err := r.drv.Restart(ctx, r.id, true); err != nil {
		t.Fatal(err)
	}
	if a := r.wait(agent.StatusBlocked); a.Cut == nil {
		t.Fatalf("a forced restart in a turn leaves no cut: %+v", a)
	}
}

// A session that another pi had goes on here, by its file.
func TestStartOnASession(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "the first task", 5*time.Second)
	r.wait(agent.StatusIdle)
	f := r.spec().Labels[LabelFile]
	r.drv.Forget(r.id)
	a, err := r.drv.Start(context.Background(), driver.StartRequest{Name: "again", Dir: r.repo, Session: f})
	if err != nil {
		t.Fatal(err)
	}
	if r.id = a.PaneID; r.recall() != "the first task" || r.spec().Labels[LabelFile] != f {
		t.Fatalf("on %s", r.spec().Labels[LabelFile])
	}
	if _, err := r.drv.Start(context.Background(), driver.StartRequest{Name: "x", Dir: r.repo, Session: f + ".gone"}); !driver.IsCode(err, "bad_session") {
		t.Fatalf("a file that is not there: %v", err)
	}
}

func TestSetModel(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if got, err := r.drv.SetModel(ctx, r.id, "fake/two", "high"); err != nil || got != "fake/two" {
		t.Fatalf("SetModel = %q %v", got, err)
	}
	if _, err := r.drv.SetModel(ctx, r.id, "fake/nosuch", ""); !driver.IsCode(err, "unknown_model") {
		t.Fatalf("unknown: %v", err)
	}
	if args, _ := r.drv.CallerArgs(r.id); held.FlagArg(args, "--model") != "fake/two" || held.FlagArg(args, "--thinking") != "high" {
		t.Fatalf("args %q", args)
	}
	a, err := r.drv.Restart(ctx, r.id, false)
	if err != nil || a.StateLabels["model"] != "fake/two" || a.StateLabels["thinking"] != "high" {
		t.Fatalf("after a restart: %v %v", a.StateLabels, err)
	}
	r.send(held.NewMessageID(), "[[long]]", 5*time.Second)
	if _, err := r.drv.SetModel(ctx, r.id, "fake/three", ""); !driver.IsCode(err, held.CodeBusy) {
		t.Fatalf("in a turn: %v", err)
	}
}

// What an extension asks, answered by id.
func TestDialogs(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	for _, c := range []struct {
		mark, kind string
		reply      dialog.Reply
		heard      string
	}{
		{"[[ask]] make", ConfirmDialog, dialog.Reply{Action: dialog.ActionSelect, Index: 0}, "allowed"},
		{"[[ask]] make", ConfirmDialog, dialog.Reply{Action: dialog.ActionSelect, Index: 1}, "denied"},
		{"[[select]]", SelectDialog, dialog.Reply{Action: dialog.ActionSelect, Index: 1}, "answered Green"},
		{"[[select]]", SelectDialog, dialog.Reply{Action: dialog.ActionCancel}, "cancelled"},
		{"[[text]]", TextDialog, dialog.Reply{Action: dialog.ActionAnswers, Answers: []dialog.PartAnswer{{Text: "Ada"}}}, "answered Ada"},
		{"[[editor]]", TextDialog, dialog.Reply{Action: dialog.ActionAnswers, Answers: []dialog.PartAnswer{{Text: "one\nthree"}}}, "answered one\nthree"},
		{"[[screen]]", ScreenDialog, dialog.Reply{Action: dialog.ActionSelect, Index: 0}, "answered Go on without it"},
	} {
		r.send(held.NewMessageID(), c.mark, 5*time.Second)
		a := r.wait(agent.StatusBlocked)
		ds, err := r.drv.Requests(ctx, a)
		if err != nil || len(ds) != 1 || ds[0].Kind != c.kind {
			t.Fatalf("%s: %+v %v", c.mark, ds, err)
		}
		c.reply.Request = ds[0].Request
		if err := r.drv.Reply(ctx, a, dialog.Reply{Request: c.reply.Request, Action: dialog.ActionSelect, Index: 9}); !driver.IsCode(err, "bad_answer") {
			t.Fatalf("%s: an option that is not there: %v", c.mark, err)
		}
		if err := r.drv.Reply(ctx, a, c.reply); err != nil {
			t.Fatalf("%s: %v", c.mark, err)
		}
		r.wait(agent.StatusIdle)
		if got := r.last(); got != c.heard {
			t.Fatalf("%s: heard %q, want %q", c.mark, got, c.heard)
		}
		if err := r.drv.Reply(ctx, a, c.reply); !driver.IsCode(err, "already_answered") {
			t.Fatalf("%s: a second answer: %v", c.mark, err)
		}
	}
}

// One with a time limit goes when pi has gone on without it, which pi does not
// say.
func TestTimedDialogGoes(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "[[timed]]", 5*time.Second)
	a := r.wait(agent.StatusBlocked)
	if ds, _ := r.drv.Requests(context.Background(), a); len(ds) != 1 || ds[0].Note == "" {
		t.Fatalf("%+v", ds)
	}
	r.wait(agent.StatusIdle)
}

func TestAFailedTurnSaysSo(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "[[fail]]", 5*time.Second)
	if a := r.wait(agent.StatusIdle); !strings.Contains(a.StatusNote, "the fake model failed") {
		t.Fatalf("note %q", a.StatusNote)
	}
	r.send(held.NewMessageID(), "again", 5*time.Second)
	if a := r.wait(agent.StatusIdle); a.StatusNote != "" {
		t.Fatalf("note %q", a.StatusNote)
	}
}

// Taken over in a terminal, where the user begins another session: the holder
// comes back on that one.
func TestTakeOver(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "the first task", 5*time.Second)
	r.wait(agent.StatusIdle)
	was := r.spec()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	term, err := holder.LockTerm(r.dir, r.id)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Release()
	env, program, err := held.Take{Dir: r.dir, ID: r.id}.Do(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	argv, extra, err := proto{}.Terminal(r.spec(), r.dir, os.Args[0], program)
	if err != nil || slices.Contains(argv, "rpc") || !slices.Contains(argv, was.Labels[LabelFile]) {
		t.Fatalf("%q %v", argv, err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Dir = append(env, extra...), was.Dir
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := term.Running(cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	say := func(s, want string) {
		t.Helper()
		if s != "" {
			fmt.Fprintln(in, s)
		}
		if !lines.Scan() || !strings.Contains(lines.Text(), want) {
			t.Fatalf("%q: the terminal shows %q, want %q", s, lines.Text(), want)
		}
	}
	say("", was.Labels[held.LabelSession])
	say("[[recall]]", "the first task")
	waitUntil(t, "it to be taken", 5*time.Second, func() bool { return r.drv.IsTaken(r.id) })
	kept := held.NewMessageID()
	if r.send(kept, "sent meanwhile", 0) {
		t.Fatal("a message went in while the terminal has it")
	}
	say("/new", "new session")
	say("in the new one", "echo")
	fmt.Fprintln(in, "/quit")
	_ = cmd.Wait()
	term.Release()
	r.resend([]string{kept}, []string{"sent meanwhile"})
	r.wait(agent.StatusIdle)
	now := r.spec()
	if now.Labels[held.LabelSession] == was.Labels[held.LabelSession] || now.Labels[LabelFile] == was.Labels[LabelFile] || r.recall() != "in the new one" {
		t.Fatalf("back on %v, was on %v", now.Labels, was.Labels)
	}
}
