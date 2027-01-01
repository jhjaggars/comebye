package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// testTerminal is a terminal's comebye (comebye attach, without the
// terminal): $CLAUDE_TEST_TERMINAL is "DIR ID", its input is claude's.
func testTerminal() int {
	runtime.LockOSThread()
	var dir, id string
	fmt.Sscan(os.Getenv("CLAUDE_TEST_TERMINAL"), &dir, &id)
	os.Unsetenv("CLAUDE_TEST_TERMINAL")
	fail := func(err error) int { fmt.Println("failed:", err); return 1 }
	term, err := holder.LockTerm(dir, id)
	if err != nil {
		return fail(err)
	}
	defer term.Release()
	env, program, err := held.Take{Dir: dir, ID: id, Now: os.Getenv("CLAUDE_TEST_NOW") == "1"}.Do(context.Background())
	if err != nil {
		return fail(err)
	}
	s, err := holder.ReadSpec(dir, id)
	if err != nil {
		return fail(err)
	}
	argv, err := TerminalArgv(s, program, fmt.Sprintf("CLAUDE_TEST_FAKE= CLAUDE_TEST_MAIN=1 %s claude session --holders %s %s", os.Args[0], dir, id))
	if err != nil {
		return fail(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env, cmd.Dir, cmd.SysProcAttr = env, s.Dir, holder.TermAttr()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	if err := term.Running(cmd.Process.Pid); err != nil {
		return fail(err)
	}
	fmt.Println("pid", cmd.Process.Pid)
	_ = cmd.Wait()
	return 0
}

// lockedBuf is a buffer written by one goroutine and read by another.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type terminal struct {
	t   *testing.T
	cmd *exec.Cmd
	in  io.WriteCloser
	out *lockedBuf
}

func (r *sendRig) terminal(env ...string) *terminal {
	r.t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(append(os.Environ(), "CLAUDE_TEST_TERMINAL="+r.dir+" "+r.id), env...)
	in, err := cmd.StdinPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	x := &terminal{t: r.t, cmd: cmd, in: in, out: &lockedBuf{}}
	cmd.Stdout, cmd.Stderr = x.out, x.out
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = cmd.Process.Kill(); in.Close() })
	return x
}

func (x *terminal) waitFor(text string) {
	x.t.Helper()
	waitUntil(x.t, fmt.Sprintf("the terminal to show %q", text), 20*time.Second, func() bool { return strings.Contains(x.out.String(), text) })
}

func (x *terminal) typeLine(l string) { fmt.Fprintln(x.in, l) }

func (x *terminal) quit() {
	x.t.Helper()
	x.typeLine("/exit")
	_ = x.cmd.Wait()
}

func (r *sendRig) spec() holder.Spec {
	r.t.Helper()
	s, err := holder.ReadSpec(r.dir, r.id)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *sendRig) waitTaken(d *Driver, want bool) agent.AgentInfo {
	r.t.Helper()
	var a agent.AgentInfo
	waitUntil(r.t, fmt.Sprintf("taken=%v", want), 20*time.Second, func() bool {
		a, _ = d.Get(context.Background(), r.id)
		return (a.Taken != nil) == want && (want || a.InteractiveReady)
	})
	return a
}

func wait(t *testing.T, r *sendRig, text string) {
	t.Helper()
	waitUntil(t, text+" to arrive", 20*time.Second, func() bool { return r.arrived(text) > 0 })
}

// The whole of it: taken over, typed in, /clear, handed back; a message sent
// meanwhile arrives once, after the hand-back, in the session the user left.
func TestTakeOverAndHandBack(t *testing.T) {
	r, drv := newSendRig(t)
	was := r.spec().Labels[held.LabelSession]
	x := r.terminal()
	x.waitFor("in a terminal, session " + was)
	a := r.waitTaken(drv, true)
	if a.Status != agent.StatusWorking || a.StatusNote != "taken over in a terminal" || a.Taken.Since.IsZero() {
		t.Fatalf("while taken: %+v", a)
	}
	if err := drv.Interrupt(context.Background(), a); err == nil || !strings.Contains(err.Error(), held.CodeTaken) {
		t.Fatalf("an interrupt from the app: %v", err)
	}
	msg := held.NewMessageID()
	for range 3 { // its sender asks again while it waits
		if r.send(drv, msg, "sent meanwhile", time.Second) {
			t.Fatal("a message was taken while the terminal has the agent")
		}
	}
	x.typeLine("typed by hand")
	x.waitFor("echo: typed by hand")
	x.typeLine("/clear")
	waitUntil(t, "the new session", 10*time.Second, func() bool { return r.spec().Labels[held.LabelSession] != was })
	now := r.spec().Labels[held.LabelSession]
	x.waitFor("session " + now)
	waitUntil(t, "the driver to know it", 10*time.Second, func() bool {
		a, _ := drv.Get(context.Background(), r.id)
		return a.AgentSession.Value == now
	})
	if r.arrived("sent meanwhile") != 0 {
		t.Fatal("the message reached the session behind the terminal's back")
	}
	x.quit()
	r.waitTaken(drv, false)
	if !r.send(drv, msg, "sent meanwhile", 10*time.Second) {
		t.Fatal("the message was not taken after the hand-back")
	}
	r.send(drv, msg, "sent meanwhile", time.Second)
	if n := r.arrived("sent meanwhile"); n != 1 {
		t.Fatalf("the message arrived %d times", n)
	}
	s, _ := drv.Session(r.id)
	if s.SessionID != now {
		t.Fatalf("back on session %s, want %s", s.SessionID, now)
	}
	if got := r.spec().Labels[held.LabelEarlier]; got != was {
		t.Fatalf("earlier sessions %q, want %q", got, was)
	}
}

func TestTwoTerminals(t *testing.T) {
	r, drv := newSendRig(t)
	one := r.terminal()
	one.waitFor("in a terminal")
	two := r.terminal()
	two.waitFor("failed: " + holder.ErrTaken.Error())
	one.quit()
	r.waitTaken(drv, false)
	three := r.terminal()
	three.waitFor("in a terminal")
}

// A terminal that dies (its comebye killed, as a dropped ssh may) gives the
// agent back, and its claude is gone before the holder's runs.
func TestTerminalKilled(t *testing.T) {
	r, drv := newSendRig(t)
	x := r.terminal()
	x.waitFor("pid ")
	var pid int
	_, after, _ := strings.Cut(x.out.String(), "pid ")
	fmt.Sscan(after, &pid)
	x.typeLine("before it died")
	x.waitFor("echo: before it died")
	_ = x.cmd.Process.Signal(syscall.SIGKILL)
	r.waitTaken(drv, false)
	if syscall.Kill(pid, 0) == nil {
		t.Fatalf("the terminal's claude (pid %d) still runs", pid)
	}
	if !r.send(drv, held.NewMessageID(), "after it died", 10*time.Second) {
		t.Fatal("the agent took no message after the terminal died")
	}
}

// A holder that is killed meanwhile leaves the agent with the terminal.
func TestHolderKilledWhileTaken(t *testing.T) {
	r, drv := newSendRig(t)
	x := r.terminal()
	x.waitFor("in a terminal")
	r.waitTaken(drv, true)
	c, err := holder.Dial(r.dir, r.id, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pid := c.Status().HolderPID
	c.Close()
	_ = syscall.Kill(pid, syscall.SIGKILL)
	waitUntil(t, "a new holder that waits", 20*time.Second, func() bool {
		c, err := holder.Dial(r.dir, r.id, time.Second)
		if err != nil {
			return false
		}
		defer c.Close()
		return c.Status().HolderPID != pid && c.Status().State == "taken" && c.Status().AgentPID == 0
	})
	x.typeLine("still mine")
	x.waitFor("echo: still mine")
	x.quit()
	r.waitTaken(drv, false)
}

// Until the turn ends nothing new is written, so that it can end; then the
// agent is the terminal's, and what waited arrives after the hand-back.
func TestTakeWaitsForTheTurn(t *testing.T) {
	r, drv := newSendRig(t, "FAKE_CLAUDE_LONG=3s")
	r.send(drv, held.NewMessageID(), "[[long]]", 5*time.Second)
	x := r.terminal()
	waitUntil(t, "the terminal to ask", 10*time.Second, func() bool { return holder.TermHeld(r.dir, r.id) })
	msg := held.NewMessageID()
	r.send(drv, msg, "while it waits", 100*time.Millisecond)
	if a, _ := drv.Get(context.Background(), r.id); a.Taken != nil || a.Status != agent.StatusWorking {
		t.Fatalf("taken mid-turn: %+v", a)
	}
	x.waitFor("in a terminal")
	if !strings.Contains(r.text(drv), "done thinking") {
		t.Fatal("the turn did not end by itself")
	}
	x.quit()
	r.waitTaken(drv, false)
	if !r.send(drv, msg, "while it waits", 10*time.Second) || r.arrived("while it waits") != 1 {
		t.Fatalf("the message arrived %d times", r.arrived("while it waits"))
	}
}

func (r *sendRig) text(d *Driver) string {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	return d.Agents[r.id].Sess.Text(0)
}

// --now interrupts; a message that waited in claude's queue goes back to its
// sender and arrives once.
func TestTakeNow(t *testing.T) {
	r, drv := newSendRig(t)
	r.send(drv, held.NewMessageID(), "[[long]]", 5*time.Second)
	msg := held.NewMessageID()
	r.send(drv, msg, "in the queue", 100*time.Millisecond)
	x := r.terminal("CLAUDE_TEST_NOW=1")
	x.waitFor("in a terminal")
	r.waitTaken(drv, true)
	x.quit()
	r.waitTaken(drv, false)
	if !r.send(drv, msg, "in the queue", 10*time.Second) || r.arrived("in the queue") != 1 {
		t.Fatalf("the message arrived %d times", r.arrived("in the queue"))
	}
}

// Background work ends with the holder's claude: it is asked about, and a no
// leaves the agent as it was.
func TestTakeAsksAboutBackgroundWork(t *testing.T) {
	r, drv := newSendRig(t, "FAKE_CLAUDE_BACKGROUND=1m")
	r.send(drv, held.NewMessageID(), "[[background]]", 5*time.Second)
	waitUntil(t, "the task", 10*time.Second, func() bool {
		a, _ := drv.Get(context.Background(), r.id)
		return len(a.Background) == 1
	})
	term, err := holder.LockTerm(r.dir, r.id)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Release()
	var asked []agent.BackgroundTask
	_, _, err = held.Take{Dir: r.dir, ID: r.id, OK: func(ts []agent.BackgroundTask) bool { asked = ts; return false }}.Do(context.Background())
	if !errors.Is(err, held.ErrDeclined) || len(asked) != 1 {
		t.Fatalf("%v, asked about %v", err, asked)
	}
	if a, _ := drv.Get(context.Background(), r.id); a.Taken != nil || len(a.Background) != 1 {
		t.Fatalf("after the no: %+v", a)
	}
}

func TestTakeIsRefused(t *testing.T) {
	t.Setenv("CLAUDE_TEST_CALLER", "held-0123456789ab")
	r, drv := newSendRig(t)
	c, err := holder.Dial(r.dir, r.id, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	last := c.Status().Last
	if _, _, err := c.Take(last); err == nil || !strings.Contains(err.Error(), "no terminal holds") {
		t.Fatalf("with no lock: %v", err)
	}
	term, err := holder.LockTerm(r.dir, r.id)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Release()
	if _, _, err := c.Take(last); err == nil || !strings.Contains(err.Error(), "the user's alone") {
		t.Fatalf("from an agent: %v", err)
	}
	if a, _ := drv.Get(context.Background(), r.id); a.Taken != nil {
		t.Fatal("it was taken all the same")
	}
}

func TestTakeAfterItMovedOn(t *testing.T) {
	r, _ := newSendRig(t)
	term, err := holder.LockTerm(r.dir, r.id)
	if err != nil {
		t.Fatal(err)
	}
	defer term.Release()
	c, err := holder.Dial(r.dir, r.id, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, _, err := c.Take(c.Status().Last - 1); !errors.Is(err, holder.ErrMoved) {
		t.Fatalf("got %v, want ErrMoved", err)
	}
}

func TestTerminalArgv(t *testing.T) {
	home, sid := t.TempDir(), held.NewSessionID()
	s := holder.Spec{ID: holder.NewID(), Dir: "/work/proj", Env: []string{"HOME=" + home},
		Labels: map[string]string{held.LabelDriver: DriverLabel, held.LabelSession: sid}}
	s.Argv = append(append([]string{"/pin/claude"}, StartArgs()...), "--session-id", sid, "--model", "haiku", "--allowedTools", "A", "B")
	argv, err := TerminalArgv(s, "", "hook")
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "/pin/claude" || slices.Contains(argv, "-p") || slices.Contains(argv, "stream-json") || argv[1] != "--settings" ||
		!slices.Equal(argv[3:], []string{"--session-id", sid, "--model", "haiku", "--allowedTools", "A", "B"}) {
		t.Fatalf("a session with nothing in it: %q", argv)
	}
	if got := (proto{}).ComeBack(s); !slices.Contains(got, "--session-id") || slices.Contains(got, "--resume") {
		t.Fatalf("back on a session with nothing in it: %q", got)
	}
	p := filepath.Join(home, ".claude", "projects", "-work-proj", sid+".jsonl")
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	_ = os.WriteFile(p, []byte("{}\n"), 0o600)
	if argv, _ = TerminalArgv(s, "", "hook"); argv[3] != "--resume" || argv[4] != sid {
		t.Fatalf("a session with a file: %q", argv)
	}
	if got := (proto{}).ComeBack(s); !slices.Contains(got, "--resume") || got[1] != "-p" {
		t.Fatalf("back: %q", got)
	}
	if holder.ComeBack(holder.Spec{ID: s.ID, Argv: s.Argv}) != nil {
		t.Fatal("another driver's spec")
	}
}

// Only the terminal that has the agent moves it to another session.
func TestSetSessionNeedsTheTerminal(t *testing.T) {
	r, _ := newSendRig(t)
	was := r.spec().Labels[held.LabelSession]
	if err := held.SetSession(r.dir, r.id, held.NewSessionID(), nil); err == nil {
		t.Fatal("moved with no terminal")
	}
	if got := r.spec().Labels[held.LabelSession]; got != was {
		t.Fatalf("session %s, want %s", got, was)
	}
}

func TestTypedText(t *testing.T) {
	for in, want := range map[string]string{
		"<command-name>/clear</command-name>\n   <command-message>clear</command-message>\n   <command-args></command-args>":  "/clear",
		"<command-name>/model</command-name>\n<command-message>model</command-message>\n<command-args>haiku</command-args>\n": "/model haiku",
		"say <command-name>x</command-name>": "say <command-name>x</command-name>",
	} {
		if got := typedText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Watch shows the conversation through a take-over: the stream's, then the
// terminal's, then the stream's again.
func TestWatch(t *testing.T) {
	r, drv := newSendRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var buf lockedBuf
	done := make(chan error, 1)
	go func() { done <- held.Watch(ctx, r.dir, r.id, 10, func(l string) { fmt.Fprintln(&buf, l) }) }()
	see := func(text string) {
		t.Helper()
		waitUntil(t, "watch to show "+text, 20*time.Second, func() bool { return strings.Contains(buf.String(), text) })
	}
	see("ready")
	r.send(drv, held.NewMessageID(), "over the stream", 5*time.Second)
	see("echo: over the stream")
	x := r.terminal()
	see("(taken over in a terminal)")
	x.waitFor("in a terminal")
	x.typeLine("in the terminal")
	see("echo: in the terminal")
	x.quit()
	r.waitTaken(drv, false)
	r.send(drv, held.NewMessageID(), "back on the stream", 5*time.Second)
	see("echo: back on the stream")
	for _, once := range []string{"echo: over the stream", "echo: in the terminal", "echo: back on the stream"} {
		if n := strings.Count(buf.String(), once); n != 1 {
			t.Errorf("%q shown %d times:\n%s", once, n, buf.String())
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
