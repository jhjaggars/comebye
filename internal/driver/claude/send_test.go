package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// sendRig is one streamed agent on the fake claude, and the comebyes that
// drive it: each newDriver is a comebye started again, which knows only the
// holder's journal and the session file.
type sendRig struct {
	t    *testing.T
	dir  string
	home string
	id   string
}

func newSendRig(t *testing.T, env ...string) (*sendRig, *Driver) {
	t.Helper()
	drv, dir := newFakeDriver(t, env...)
	r := &sendRig{t: t, dir: dir}
	for _, e := range drv.Env {
		if h, ok := strings.CutPrefix(e, "HOME="); ok {
			r.home = h
		}
	}
	drv.P.(*proto).find = r.sessionFile
	a, err := drv.Start(context.Background(), driver.StartRequest{Name: "send", Kind: Kind, Dir: gitRepo(t), Prompt: "[[say]] ready"})
	if err != nil {
		t.Fatal(err)
	}
	r.id = a.PaneID
	waitStatus(t, drv, r.id, 10*time.Second, agent.StatusIdle)
	return r, drv
}

func (r *sendRig) sessionFile(a agent.AgentInfo) (string, error) {
	m, _ := filepath.Glob(filepath.Join(r.home, ".claude", "projects", "*", a.AgentSession.Value+".jsonl"))
	if len(m) == 0 {
		return "", os.ErrNotExist
	}
	return m[0], nil
}

// restarted is a comebye started again on the same holders.
func (r *sendRig) restarted() *Driver {
	r.t.Helper()
	d := New(Options{Dir: r.dir, Bin: func() string { return os.Args[0] }, Poll: 20 * time.Millisecond, Logf: r.t.Logf, SessionFile: r.sessionFile})
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	d.Scan(ctx)
	go d.Run(ctx)
	return d
}

// arrived is how many times the conversation has text: what the session
// file says the agent was given.
func (r *sendRig) arrived(text string) int {
	r.t.Helper()
	m, _ := filepath.Glob(filepath.Join(r.home, ".claude", "projects", "*", "*.jsonl"))
	n := 0
	for _, f := range m {
		b, _ := os.ReadFile(f)
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, `"type":"user"`) && strings.Contains(l, text) {
				n++
			}
		}
	}
	return n
}

func (r *sendRig) send(d *Driver, id, text string, wait time.Duration) bool {
	r.t.Helper()
	taken, err := d.Send(context.Background(), r.id, id, text, wait)
	if err != nil {
		r.t.Fatalf("Send: %v", err)
	}
	return taken
}

// raw writes a line past the driver: what a comebye that then stopped did.
func (r *sendRig) raw(line string) {
	r.t.Helper()
	c, err := holder.Dial(r.dir, r.id, 5*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.SendLine(line); err != nil {
		r.t.Fatal(err)
	}
}

// killAgent ends the holder (and claude with it); the service starts both
// again, and claude resumes its session.
func (r *sendRig) killAgent() {
	r.t.Helper()
	c, err := holder.Dial(r.dir, r.id, 5*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	pid := c.Status().HolderPID
	c.Close()
	p, _ := os.FindProcess(pid)
	if err := p.Signal(os.Interrupt); err != nil {
		r.t.Fatal(err)
	}
	waitUntil(r.t, "a new holder", 20*time.Second, func() bool {
		c, err := holder.Dial(r.dir, r.id, time.Second)
		if err != nil {
			return false
		}
		defer c.Close()
		return c.Status().HolderPID != pid && c.Status().State == "running"
	})
}

// comebye stops before the write, after it, and after the echo; the next
// one sends the same message again. It arrives once.
func TestSendOnceAcrossRestarts(t *testing.T) {
	r, first := newSendRig(t)
	for _, tc := range []struct {
		name string
		stop func(id, text string)
	}{
		{"before the write", func(string, string) {}},
		{"after the write", func(id, text string) { r.raw(MessageLine(id, text)) }},
		{"after the echo", func(id, text string) {
			if !r.send(first, id, text, 10*time.Second) {
				t.Fatal("not echoed")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, text := held.NewMessageID(), "once: "+tc.name
			tc.stop(id, text)
			d := r.restarted()
			if !r.send(d, id, text, 10*time.Second) {
				t.Fatal("never echoed")
			}
			r.send(r.restarted(), id, text, 10*time.Second) // and once more
			waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
			if n := r.arrived(text); n != 1 {
				t.Fatalf("arrived %d times", n)
			}
		})
	}
}

// A message sent while claude works waits in claude's queue: it is not
// sent yet, is not written again, and counts once claude takes it.
func TestSendWhileWorking(t *testing.T) {
	r, d := newSendRig(t)
	r.send(d, held.NewMessageID(), "[[long]]", 10*time.Second)
	id := held.NewMessageID()
	for range 3 {
		if r.send(d, id, "while working", 50*time.Millisecond) {
			t.Fatal("echoed while the turn still ran")
		}
	}
	if r.send(r.restarted(), id, "while working", 0) || r.arrived("while working") != 0 {
		t.Fatal("taken before the turn ended")
	}
	a, _ := d.Get(context.Background(), r.id)
	if a.Status != agent.StatusWorking {
		t.Fatalf("status %s", a.Status)
	}
	if err := d.Interrupt(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if !r.send(d, id, "while working", 10*time.Second) {
		t.Fatal("never echoed")
	}
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	if n := r.arrived("while working"); n != 1 {
		t.Fatalf("arrived %d times", n)
	}
}

// claude ends with a message in its queue: the message is lost with it, and
// is sent to the claude that comes back. One it had taken is not, also when
// its echo never reached the journal.
func TestSendAfterClaudeEnded(t *testing.T) {
	r, d := newSendRig(t)
	r.send(d, held.NewMessageID(), "[[long]]", 10*time.Second)
	queued := held.NewMessageID()
	if r.send(d, queued, "queued when it ended", 0) {
		t.Fatal("echoed while the turn still ran")
	}
	r.killAgent()
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusBlocked) // cut off in a turn: not idle
	if !r.send(d, queued, "queued when it ended", 10*time.Second) {
		t.Fatal("never echoed")
	}
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	if n := r.arrived("queued when it ended"); n != 1 {
		t.Fatalf("arrived %d times", n)
	}

	// Taken (it is in the session file), the echo lost: as after a holder
	// killed between claude's write and the journal's.
	taken := held.NewMessageID()
	if !r.send(d, taken, "taken, echo lost", 10*time.Second) {
		t.Fatal("never echoed")
	}
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	r.killAgent()
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusIdle)
	d.Mu.Lock()
	m := d.Agents[r.id].Sess.Msgs[taken]
	m.Taken = false
	d.Agents[r.id].Sess.Msgs[taken] = m
	d.Mu.Unlock()
	if !r.send(d, taken, "taken, echo lost", time.Second) {
		t.Fatal("the session file was not looked at")
	}
	if n := r.arrived("taken, echo lost"); n != 1 {
		t.Fatalf("arrived %d times", n)
	}
}

// A refused message did not arrive and is not on its way.
func TestSendRefused(t *testing.T) {
	r, d := newSendRig(t)
	if _, err := d.Send(context.Background(), r.id, "nope", "x", 0); !driver.IsCode(err, "bad_message_id") {
		t.Fatalf("a bad id: %v", err)
	}
	r.send(d, held.NewMessageID(), "[[permission]] make", 10*time.Second)
	waitStatus(t, d, r.id, 10*time.Second, agent.StatusBlocked)
	id := held.NewMessageID()
	if taken, err := d.Send(context.Background(), r.id, id, "refused", 0); taken || err != driver.ErrDialogOpen {
		t.Fatalf("blocked: %v %v", taken, err)
	}
	if s, _ := d.Session(r.id); s.Msgs[id].Run != 0 {
		t.Fatal("a refused message was written")
	}
}

// What the pinned claude wrote about the ids (recorded/ack.jsonl): every
// message sent is taken once, and a second copy starts no turn.
func TestAckRecording(t *testing.T) {
	s, _ := replay(t, "ack")
	if len(s.Msgs) != 3 || s.Took != 3 || s.Status() != agent.StatusIdle {
		t.Fatalf("messages %+v, taken %d, status %s", s.Msgs, s.Took, s.Status())
	}
	for id := range s.Msgs {
		seq := s.Seq
		s.Apply(holder.Event{Seq: seq + 1, Time: time.Now(), Kind: holder.KindIn, Data: MessageLine(id, "again")})
		s.Apply(holder.Event{Seq: seq + 2, Time: time.Now(), Kind: holder.KindOut, Data: `{"type":"user","isReplay":true,"uuid":"` + id + `","message":{"role":"user","content":"again"}}`})
		if s.Status() != agent.StatusIdle || s.Took != 3 {
			t.Fatalf("a second copy: status %s, taken %d", s.Status(), s.Took)
		}
	}
}
