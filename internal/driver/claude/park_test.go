package claude

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

func (r *sendRig) starts() (n int) {
	evs, _, _, _ := holder.ReadJournal(holder.JournalPath(r.dir, r.id), 0)
	for _, e := range evs {
		if e.Kind == holder.KindStart {
			n++
		}
	}
	return n
}

// Parked, an agent is not listed, and a new holders' service leaves it be;
// resumed, it is the same agent on the same session.
func TestParkAndResumeKeepTheAgent(t *testing.T) {
	t.Parallel()
	r, d := newSendRig(t)
	ctx := context.Background()
	r.send(d, held.NewMessageID(), "the first task", 10*time.Second)
	was := waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	if err := d.Park(ctx, r.id, false); err != nil {
		t.Fatal(err)
	}
	if as, _ := d.List(ctx); len(as) != 0 || !d.Parked(r.id) || holder.Held(r.dir, r.id) {
		t.Fatalf("parked: listed %v, parked %v, held %v", as, d.Parked(r.id), holder.Held(r.dir, r.id))
	}
	n := r.starts()
	time.Sleep(400 * time.Millisecond) // eight looks of the holders' service
	if r.starts() != n || holder.Held(r.dir, r.id) {
		t.Fatal("the holders' service started a parked agent")
	}
	if _, err := d.Send(ctx, r.id, held.NewMessageID(), "x", 0); !driver.IsCode(err, "agent_not_found") {
		t.Fatalf("a message to a parked agent: %v", err)
	}
	a, err := d.Resume(ctx, r.id)
	if err != nil {
		t.Fatal(err)
	}
	if a.PaneID != was.PaneID || a.Name != was.Name || a.AgentSession.Value != was.AgentSession.Value || a.Status != agent.StatusIdle || a.Cut != nil {
		t.Fatalf("resumed as %+v, was %+v", a, was)
	}
	if _, err := d.Resume(ctx, r.id); !driver.IsCode(err, held.CodeNotParked) {
		t.Fatalf("resumed twice: %v", err)
	}
	if !r.send(d, held.NewMessageID(), "after the resume", 10*time.Second) || r.arrived("the first task") != 1 {
		t.Fatal("it does not go on with its session")
	}
}

// A machine that restarts while an agent is parked: the service that starts
// then leaves it, and it can be resumed.
func TestParkedAcrossAReboot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := holder.Spec{ID: holder.NewID(), Argv: []string{"/bin/true"}, State: holder.StateParked, Labels: map[string]string{held.LabelDriver: DriverLabel}}
	if err := holder.WriteSpec(dir, s); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := holder.Daemon(ctx, holder.DaemonOptions{Dir: dir, Exe: os.Args[0], Every: 20 * time.Millisecond, Logf: t.Logf}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(holder.JournalPath(dir, s.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a parked agent was started at the next boot")
	}
}

// A restart is the same agent on the same session, in a new process.
func TestRestartKeepsTheAgent(t *testing.T) {
	t.Parallel()
	r, d := newSendRig(t)
	was := waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	n := r.starts()
	a, err := d.Restart(context.Background(), r.id, false)
	if err != nil {
		t.Fatal(err)
	}
	if a.PaneID != was.PaneID || a.AgentSession.Value != was.AgentSession.Value || a.Cut != nil || r.starts() != n+1 {
		t.Fatalf("restarted as %+v, was %+v (%d starts, had %d)", a, was, r.starts(), n)
	}
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
}

// Neither stops an agent in a turn, on a permission or with a background task,
// unless it is forced: then the turn shows as cut off.
func TestBusyIsNotStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for word, want := range map[string]string{"[[long]]": "the turn it is in", "[[permission]] make test": "a permission it waits on you for", "[[question]]": "a question", "[[background]]": "a background task"} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			r, d := newSendRig(t)
			r.send(d, held.NewMessageID(), word, 10*time.Second)
			waitUntil(t, "it to be busy with "+want, 10*time.Second, func() bool { return strings.Contains(strings.Join(d.Busy(r.id), "; "), want) })
			n := r.starts()
			for what, err := range map[string]error{"park": d.Park(ctx, r.id, false), "restart": func() error { _, err := d.Restart(ctx, r.id, false); return err }()} {
				if !driver.IsCode(err, held.CodeBusy) || !strings.Contains(err.Error(), want) {
					t.Errorf("%s: %v", what, err)
				}
			}
			if r.starts() != n || !holder.Held(r.dir, r.id) {
				t.Error("it was stopped")
			}
		})
	}
}

func TestForcedRestartIsACut(t *testing.T) {
	t.Parallel()
	r, d := newSendRig(t)
	r.send(d, held.NewMessageID(), "[[long]]", 10*time.Second)
	a, err := d.Restart(context.Background(), r.id, true)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != agent.StatusBlocked || a.Cut == nil || a.Cut.Kind != agent.CutRestart {
		t.Fatalf("%s, cut %+v", a.Status, a.Cut)
	}
	// The next turn that ends makes it good.
	r.send(d, held.NewMessageID(), "go on", 10*time.Second)
	if a = waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle); a.Cut != nil {
		t.Fatalf("still cut: %+v", a.Cut)
	}
}

// The holder killed in the middle of a turn: blocked with the reason. Killed
// while idle: nothing.
func TestHolderKilled(t *testing.T) {
	t.Parallel()
	for _, mid := range []bool{true, false} {
		t.Run(map[bool]string{true: "in a turn", false: "idle"}[mid], func(t *testing.T) {
			t.Parallel()
			r, d := newSendRig(t)
			if mid {
				r.send(d, held.NewMessageID(), "[[long]]", 10*time.Second)
			}
			n := r.starts()
			c, err := holder.Dial(r.dir, r.id, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			pid := c.Status().HolderPID
			c.Close()
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "its next holder", 20*time.Second, func() bool { return r.starts() > n })
			if !mid {
				if a := waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle); a.Cut != nil {
					t.Fatalf("an idle agent shows as cut off: %+v", a.Cut)
				}
				return
			}
			a := waitStatus(t, d, r.id, 10*time.Second, agent.StatusBlocked)
			if a.Cut == nil || a.Cut.Kind != agent.CutHolder || !strings.Contains(a.StatusNote, "its holder was lost") {
				t.Fatalf("cut %+v, note %q", a.Cut, a.StatusNote)
			}
			// A comebye that starts now reads the same from the journal.
			b := waitStatus(t, r.restarted(), r.id, 10*time.Second, agent.StatusBlocked)
			if b.Cut == nil || b.Cut.ID != a.Cut.ID {
				t.Fatalf("after a restart of comebye: %+v, was %+v", b.Cut, a.Cut)
			}
		})
	}
}

// The sign-in expires in a turn: blocked, not idle; each expiry is its own
// cut, and a turn that works clears it.
func TestSignInExpiredInATurn(t *testing.T) {
	t.Parallel()
	r, d := newSendRig(t)
	r.send(d, held.NewMessageID(), "[[expired]]", 10*time.Second)
	a := waitStatus(t, d, r.id, 10*time.Second, agent.StatusBlocked)
	if a.Cut == nil || a.Cut.Kind != agent.CutSignIn || !strings.Contains(a.StatusNote, "sign-in expired") {
		t.Fatalf("cut %+v, note %q", a.Cut, a.StatusNote)
	}
	r.send(d, held.NewMessageID(), "[[expired]]", 10*time.Second)
	waitUntil(t, "the second cut", 10*time.Second, func() bool {
		b, _ := d.Get(context.Background(), r.id)
		return b.Cut != nil && b.Cut.ID != a.Cut.ID
	})
	r.send(d, held.NewMessageID(), "go on", 10*time.Second)
	if a = waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle); a.Cut != nil {
		t.Fatalf("still cut: %+v", a.Cut)
	}
}

// A session begun elsewhere (herdr's claude) goes on over the stream; one
// that does not resume leaves nothing running and nothing listed.
func TestStartOnASession(t *testing.T) {
	t.Parallel()
	d, dir := newFakeDriver(t)
	ctx, repo := context.Background(), gitRepo(t)
	if _, err := d.Start(ctx, driver.StartRequest{Name: "none", Kind: Kind, Dir: repo, Session: held.NewSessionID()}); !driver.IsCode(err, held.CodeNotBack) {
		t.Fatalf("a session that is not there: %v", err)
	}
	if as, _ := d.List(ctx); len(as) != 0 {
		t.Fatalf("listed: %v", as)
	}
	ids, _ := holder.IDs(dir)
	for _, id := range ids {
		if holder.Held(dir, id) {
			t.Fatalf("%s still runs", id)
		}
	}
	// A claude in a terminal, as herdr runs it, and its first task.
	sid := held.NewSessionID()
	cmd := exec.Command(os.Args[0], "--session-id", sid)
	cmd.Dir, cmd.Env = repo, append(append(os.Environ(), "CLAUDE_TEST_FAKE=1"), d.Env...)
	cmd.Stdin = strings.NewReader("remember the lighthouse\n/exit\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	a, err := d.Start(ctx, driver.StartRequest{Name: "moved", Kind: Kind, Dir: repo, Session: sid, Args: []string{"--model", "opus"}})
	if err != nil {
		t.Fatal(err)
	}
	if a.AgentSession.Value != sid {
		t.Fatalf("on session %s, not %s", a.AgentSession.Value, sid)
	}
	if args, ok := d.CallerArgs(a.PaneID); !ok || strings.Join(args[len(args)-2:], " ") != "--model opus" {
		t.Fatalf("caller's arguments: %v %v", args, ok)
	}
	if _, err := d.Send(ctx, a.PaneID, held.NewMessageID(), "[[recall]]", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "its first task", 10*time.Second, func() bool {
		r, _ := d.Read(ctx, a, driver.ReadRequest{})
		return strings.Contains(r.Text, "first: remember the lighthouse")
	})
}

func TestCredentialsAfter(t *testing.T) {
	home := t.TempDir()
	env := []string{"HOME=" + home, "CLAUDE_CONFIG_DIR=" + filepath.Join(home, "c")}
	if _, known := credentialsAfter(env, time.Now()); known {
		t.Fatal("known with no file")
	}
	p := filepath.Join(home, "c", ".credentials.json")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if after, known := credentialsAfter(env, time.Now().Add(-time.Minute)); !after || !known {
		t.Fatal("a file written since")
	}
	if after, _ := credentialsAfter(env, time.Now().Add(time.Minute)); after {
		t.Fatal("a file written before")
	}
}

// The holder of an earlier comebye has neither op: it is parked and restarted
// all the same, and not while busy.
func TestParkAndRestartWithAnOldHolder(t *testing.T) {
	t.Setenv("CLAUDE_TEST_OLD_HOLDER", "1")
	r, d := newSendRig(t)
	ctx := context.Background()
	n := r.starts()
	if a, err := d.Restart(ctx, r.id, false); err != nil || a.PaneID != r.id || r.starts() != n+1 {
		t.Fatalf("restart: %v (%d starts, had %d)", err, r.starts(), n)
	}
	if err := d.Park(ctx, r.id, false); err != nil || !d.Parked(r.id) {
		t.Fatalf("park: %v, parked %v", err, d.Parked(r.id))
	}
	if _, err := d.Resume(ctx, r.id); err != nil {
		t.Fatal(err)
	}
	r.send(d, held.NewMessageID(), "[[long]]", 10*time.Second)
	if err := d.Park(ctx, r.id, false); !driver.IsCode(err, held.CodeBusy) {
		t.Fatalf("parked in a turn: %v", err)
	}
}
