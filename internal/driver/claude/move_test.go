package claude

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

const earlier = "2.1.0" // the pin the test agents were started on

// What a copy that cannot resume a session does, as claude 2.1.355 does.
const noResume = `echo "No conversation found with session ID" >&2
echo '{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0}'
exit 1`

// moveRig is a streamed agent started on comebye's copy of an earlier pin.
// The copies are scripts that run the fake claude as their version, after
// whatever behave last told them to do.
type moveRig struct {
	*sendRig
	drv      *Driver
	copies   string
	old, new string
	session  string
}

func newMoveRig(t *testing.T) *moveRig {
	t.Helper()
	copies := t.TempDir()
	t.Setenv("COMEBYE_CLAUDE_DIR", copies)
	m := &moveRig{copies: copies, old: filepath.Join(copies, earlier, "claude"), new: PathIn(copies)}
	m.install(t, earlier)
	drv, dir := newFakeDriver(t)
	drv.Bin = func() string { return m.old }
	m.drv = drv
	m.sendRig = &sendRig{t: t, dir: dir}
	for _, e := range drv.Env {
		if h, ok := strings.CutPrefix(e, "HOME="); ok {
			m.home = h
		}
	}
	drv.P.(*proto).find = m.sessionFile
	a, err := drv.Start(context.Background(), driver.StartRequest{Name: "move", Kind: Kind, Dir: gitRepo(t), Prompt: "[[say]] ready"})
	if err != nil {
		t.Fatal(err)
	}
	m.id = a.PaneID
	m.turns(1)
	m.session = m.spec().Labels[held.LabelSession]
	return m
}

func (m *moveRig) install(t *testing.T, version string) {
	t.Helper()
	d := filepath.Join(m.copies, version)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nexport FAKE_CLAUDE_VERSION=%s\necho \"$@\" >>'%s/runs'\n[ -f '%s/behave' ] && . '%s/behave'\nexec '%s' \"$@\"\n",
		version, d, d, d, os.Args[0])
	if err := os.WriteFile(filepath.Join(d, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func (m *moveRig) behave(version, script string) {
	m.t.Helper()
	p := filepath.Join(m.copies, version, "behave")
	if script == "" {
		_ = os.Remove(p)
	} else if err := os.WriteFile(p, []byte(script+"\n"), 0o644); err != nil {
		m.t.Fatal(err)
	}
}

// runs is how often version's copy was run on the stream.
func (m *moveRig) runs(version string) int {
	b, _ := os.ReadFile(filepath.Join(m.copies, version, "runs"))
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "-p ") && strings.Contains(l, "--resume") {
			n++
		}
	}
	return n
}

// turns waits until n turns have ended and the agent is idle.
func (m *moveRig) turns(n int) {
	m.t.Helper()
	waitUntil(m.t, fmt.Sprintf("%d turns", n), 20*time.Second, func() bool {
		s, ok := m.drv.Session(m.id)
		return ok && s.Results >= n && s.Status() == agent.StatusIdle
	})
}

func (m *moveRig) hello() *holder.Status {
	c, err := holder.Dial(m.dir, m.id, time.Second)
	if err != nil {
		return nil
	}
	defer c.Close()
	return c.Status()
}

// signalHolder ends the holder (SIGTERM: stopped; SIGKILL: lost), and
// answers its pid: the holders' service starts another.
func (m *moveRig) signalHolder(sig syscall.Signal) int {
	m.t.Helper()
	st := m.hello()
	if st == nil {
		m.t.Fatal("no holder")
	}
	if err := syscall.Kill(st.HolderPID, sig); err != nil {
		m.t.Fatal(err)
	}
	return st.HolderPID
}

// comeBack has the holder started again, and waits until its claude is up.
func (m *moveRig) comeBack() {
	m.t.Helper()
	was := m.signalHolder(syscall.SIGTERM)
	m.up(was)
}

func (m *moveRig) up(was int) {
	m.t.Helper()
	waitUntil(m.t, "claude to be back", 30*time.Second, func() bool {
		st := m.hello()
		return st != nil && st.HolderPID != was && st.State == "running"
	})
}

// say sends text and checks that it arrived once, in the agent's session.
func (m *moveRig) say(text string) {
	m.t.Helper()
	msg := held.NewMessageID()
	waitUntil(m.t, text+" to be taken", 30*time.Second, func() bool { return m.send(m.drv, msg, text, 5*time.Second) })
	if n := m.arrived(text); n != 1 {
		m.t.Fatalf("%q arrived %d times", text, n)
	}
	if s := m.spec(); s.Labels[held.LabelSession] != m.session {
		m.t.Fatalf("another session: %s", s.Labels[held.LabelSession])
	}
}

// on checks the copy the spec names, whole.
func (m *moveRig) on(program, heldBack string) {
	m.t.Helper()
	s := m.spec()
	if s.Argv[0] != program || len(s.Resume) > 0 && s.Resume[0] != program {
		m.t.Fatalf("the spec runs %s / %v, want %s", s.Argv[0], s.Resume, program)
	}
	if got := s.Labels[LabelHeldBack]; got != heldBack {
		m.t.Fatalf("held back %q, want %q", got, heldBack)
	}
}

func (m *moveRig) logged(text string) int {
	b, _ := os.ReadFile(filepath.Join(m.dir, m.id+".log"))
	return strings.Count(string(b), text)
}

func (m *moveRig) version(want string) {
	m.t.Helper()
	waitUntil(m.t, "claude_version "+want, 10*time.Second, func() bool {
		a, _ := m.drv.Get(context.Background(), m.id)
		return a.StateLabels["claude_version"] == want
	})
}

func (m *moveRig) running(program string) {
	m.t.Helper()
	if st := m.hello(); st == nil || len(st.Argv) == 0 || st.Argv[0] != program {
		m.t.Fatalf("running %+v, want %s", st, program)
	}
}

func TestMovesAtAComeBack(t *testing.T) {
	m := newMoveRig(t)
	args := m.spec().Argv[1:]
	m.install(t, Version)
	m.comeBack()
	m.on(m.new, "")
	m.running(m.new)
	m.version(Version) // before it has said anything
	if got := m.spec().Argv[1:]; !slices.Equal(got, args) {
		t.Fatalf("the command changed: %v, was %v", got, args)
	}
	m.say("after the move")
	m.comeBack()
	m.say("and after another")
	if n := m.logged("moved to claude " + Version); n != 1 {
		t.Fatalf("the move was logged %d times", n)
	}
}

// A newer copy moves nothing whose claude runs: idle, mid-turn, or through
// a comebye started again.
func TestLeftAloneWhileRunning(t *testing.T) {
	m := newMoveRig(t)
	m.version(earlier)
	pid := m.hello().AgentPID
	m.install(t, Version)
	d := m.restarted() // comebye upgraded
	d.Scan(context.Background())
	m.say("while idle")
	m.send(m.drv, held.NewMessageID(), "[[long]] busy", time.Second)
	time.Sleep(500 * time.Millisecond)
	if st := m.hello(); st.AgentPID != pid || m.runs(Version) != 0 {
		t.Fatalf("claude was started again: %+v", st)
	}
	m.on(m.old, "")
}

func TestStaysUntilTheCopyIsWhole(t *testing.T) {
	m := newMoveRig(t)
	m.comeBack() // not there
	m.on(m.old, "")
	m.say("with no newer copy")
	m.install(t, Version)
	f, err := os.OpenFile(m.new, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(f, "# partial")
	f.Close()
	m.comeBack()
	m.on(m.old, "")
	if m.runs(Version) != 0 {
		t.Fatal("a partial copy was run")
	}
	m.say("with half a copy")
	m.install(t, Version)
	m.comeBack()
	m.on(m.new, "")
}

func TestTheOldCopyIsGone(t *testing.T) {
	m := newMoveRig(t)
	m.install(t, Version)
	if err := os.Remove(m.old); err != nil {
		t.Fatal(err)
	}
	m.comeBack()
	m.on(m.new, "")
	m.say("on the only copy there is")
}

func TestFallsBackWhenTheSessionDoesNotResume(t *testing.T) {
	m := newMoveRig(t)
	m.install(t, Version)
	m.behave(Version, "sleep 1\n"+noResume)
	was := m.signalHolder(syscall.SIGTERM)
	waitUntil(t, "the newer copy to be tried", 20*time.Second, func() bool { return m.runs(Version) == 1 })
	m.say("sent while it was tried")
	m.up(was)
	m.on(m.old, Version)
	m.running(m.old)
	m.version(earlier)
	m.say("on the earlier copy again")
	m.comeBack()
	m.say("and not tried again")
	if n := m.runs(Version); n != 1 {
		t.Fatalf("the newer copy was run %d times", n)
	}
	if n := m.logged("did not resume the session"); n != 1 {
		t.Fatalf("the fall-back was logged %d times", n)
	}
	// A later pin is another question, and a gone copy leaves no choice.
	if err := os.Remove(m.old); err != nil {
		t.Fatal(err)
	}
	m.behave(Version, "")
	m.comeBack()
	m.on(m.new, "")
}

// A message sent while a newer copy starts, before the journal says that it
// did: it is not refused as if nothing ran, and arrives once.
func TestSentBeforeTheTrialIsJournalled(t *testing.T) {
	for name, script := range map[string]string{"it resumes": "", "it does not": "sleep 1\n" + noResume} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CLAUDE_TEST_TRIAL_START", "700ms")
			m := newMoveRig(t)
			m.install(t, Version)
			m.behave(Version, script)
			was := m.signalHolder(syscall.SIGTERM)
			waitUntil(t, "the newer copy to be tried", 20*time.Second, func() bool { return m.runs(Version) == 1 })
			m.say("sent before the journal had it")
			m.up(was)
			m.say("and the next")
		})
	}
}

// A message sent when the old holder is gone and the next does not answer yet.
func TestSentBetweenTwoHolders(t *testing.T) {
	m := newMoveRig(t)
	was := m.signalHolder(syscall.SIGTERM)
	waitUntil(t, "the holder to be gone", 10*time.Second, func() bool { return syscall.Kill(was, 0) != nil })
	m.say("sent between two holders")
}

func TestASilentCopyIsGivenUp(t *testing.T) {
	t.Setenv("CLAUDE_TEST_TRIAL_WAIT", "2s")
	m := newMoveRig(t)
	m.install(t, Version)
	m.behave(Version, "exec sleep 60")
	m.comeBack()
	m.on(m.old, Version)
	m.say("after the silent one")
}

// What is no fault of the newer copy's session: a kill, and a failure that
// the earlier copy has too (a sign-in, say).
func TestNoFallBack(t *testing.T) {
	for name, script := range map[string]string{"killed": "kill -9 $$", "terminated": "exit 143"} {
		t.Run(name, func(t *testing.T) {
			m := newMoveRig(t)
			m.install(t, Version)
			m.behave(Version, script)
			m.signalHolder(syscall.SIGTERM)
			// As any claude that is killed: the agent ends.
			waitUntil(t, "the agent to end", 20*time.Second, func() bool { return m.spec().State == holder.StateExited })
			m.on(m.old, "")
			if m.runs(earlier) != 0 {
				t.Fatal("the earlier copy was started")
			}
		})
	}
	t.Run("both copies fail", func(t *testing.T) {
		m := newMoveRig(t)
		m.install(t, Version)
		m.behave(Version, "echo 'Please run /login' >&2\nexit 1")
		m.behave(earlier, "echo 'Please run /login' >&2\nexit 1")
		m.signalHolder(syscall.SIGTERM)
		waitUntil(t, "the agent to end", 20*time.Second, func() bool { return m.spec().State == holder.StateExited })
		m.on(m.old, "")
	})
	// A claude that is signed out or past its limit starts, and says so of a
	// turn: it has resumed.
	t.Run("usage limit", func(t *testing.T) {
		m := newMoveRig(t)
		m.install(t, Version)
		m.behave(Version, `echo '{"type":"result","subtype":"success","is_error":true,"result":"You have hit your usage limit"}'`)
		m.comeBack()
		m.on(m.new, "")
		m.running(m.new)
	})
}

func TestStopWhileTheNewCopyIsTried(t *testing.T) {
	m := newMoveRig(t)
	m.install(t, Version)
	m.behave(Version, "exec sleep 60")
	m.signalHolder(syscall.SIGTERM)
	waitUntil(t, "the newer copy to be tried", 20*time.Second, func() bool { return m.runs(Version) == 1 })
	waitUntil(t, "its holder", 10*time.Second, func() bool { st := m.hello(); return st != nil && st.State == "starting" })
	c, err := holder.Dial(m.dir, m.id, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the holder to end", 20*time.Second, func() bool { return !holder.Held(m.dir, m.id) })
	if m.spec().State != holder.StateStopped || m.runs(earlier) != 0 {
		t.Fatalf("state %s, the earlier copy run %d times", m.spec().State, m.runs(earlier))
	}
	m.on(m.old, "")
}

// The holder is killed between the steps: the spec is startable, and the
// next one does it all again.
func TestKilledBetweenTheSteps(t *testing.T) {
	t.Run("while the newer copy is tried", func(t *testing.T) {
		m := newMoveRig(t)
		m.install(t, Version)
		m.behave(Version, "exec sleep 60")
		m.signalHolder(syscall.SIGTERM)
		waitUntil(t, "the trial", 20*time.Second, func() bool { st := m.hello(); return st != nil && st.State == "starting" && m.runs(Version) == 1 })
		m.on(m.old, "")
		m.behave(Version, "")
		m.up(m.signalHolder(syscall.SIGKILL))
		m.on(m.new, "")
		m.say("after the kill")
	})
	t.Run("while falling back", func(t *testing.T) {
		m := newMoveRig(t)
		m.install(t, Version)
		m.behave(Version, noResume)
		m.behave(earlier, "exec sleep 60")
		m.signalHolder(syscall.SIGTERM)
		waitUntil(t, "the fall-back", 20*time.Second, func() bool { st := m.hello(); return st != nil && st.State == "starting" && m.runs(earlier) == 1 })
		m.on(m.old, "")
		m.behave(earlier, "")
		m.up(m.signalHolder(syscall.SIGKILL))
		m.on(m.old, Version)
		m.say("after that kill")
	})
}

func TestAnotherCommandIsLeft(t *testing.T) {
	m := newMoveRig(t)
	m.install(t, Version)
	s := m.spec()
	other := filepath.Join(t.TempDir(), earlier, "claude") // the same shape, not comebye's
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(m.old)
	if err := os.WriteFile(other, b, 0o755); err != nil {
		t.Fatal(err)
	}
	s.Argv[0] = other
	s.Resume = nil
	if err := holder.WriteSpec(m.dir, s); err != nil {
		t.Fatal(err)
	}
	m.comeBack()
	m.on(other, "")
	if m.runs(Version) != 0 {
		t.Fatal("moved a command that was not comebye's copy")
	}
}

func TestCopyVersion(t *testing.T) {
	env := func(k string) string { return map[string]string{"HOME": "/home/u"}[k] }
	for program, want := range map[string]string{
		"/home/u/.local/share/comebye/claude/2.1.0/claude": "2.1.0",
		SystemDir + "/2.1.0/claude":                        "2.1.0",
		"/home/u/.local/bin/claude":                        "",
		"/home/u/.local/share/claude/versions/2.1.0":       "",
		"/home/u/.local/share/comebye/claude/new/claude":   "",
		"/elsewhere/2.1.0/claude":                          "",
		"claude":                                           "",
	} {
		if got := copyVersion(program, env); got != want {
			t.Errorf("copyVersion(%q) = %q, want %q", program, got, want)
		}
	}
}

// A take-over opens the copy the agent comes back on.
func TestTakeOverOpensTheCopyItComesBackOn(t *testing.T) {
	m := newMoveRig(t)
	m.install(t, Version)
	x := m.terminal()
	x.waitFor("in a terminal, session " + m.session)
	b, _ := os.ReadFile(filepath.Join(m.copies, Version, "runs"))
	if !strings.Contains(string(b), "--settings") {
		t.Fatalf("the terminal did not run the newer copy: %q", b)
	}
	m.on(m.old, "") // the holder moves it, at the hand-back
	x.quit()
	m.waitTaken(m.drv, false)
	waitUntil(t, "the newer copy to be up", 20*time.Second, func() bool { st := m.hello(); return st != nil && st.State == "running" })
	m.on(m.new, "")
	m.say("handed back")
}
