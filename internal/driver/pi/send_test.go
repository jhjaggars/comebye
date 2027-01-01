package pi

import (
	"context"
	"fmt"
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

func (r *rig) send(id, text string, wait time.Duration) bool {
	r.t.Helper()
	ok, err := r.drv.Send(context.Background(), r.id, id, text, wait)
	if err != nil {
		r.t.Fatalf("Send %q: %v", text, err)
	}
	return ok
}

// resend is the sender that keeps its messages and asks again, oldest first,
// until each is taken (the server's followMessages).
func (r *rig) resend(ids, texts []string) {
	r.t.Helper()
	done := map[string]bool{}
	waitUntil(r.t, "every message to be taken", 30*time.Second, func() bool {
		for i, id := range ids {
			if !done[id] {
				ok, err := r.drv.Send(context.Background(), r.id, id, texts[i], 0)
				if err != nil {
					r.t.Logf("%q: %v", texts[i], err)
				}
				done[id] = ok
			}
		}
		return len(done) == len(ids) && !slices.Contains(vals(done), false)
	})
}

func vals(m map[string]bool) (out []bool) {
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func some(n int, text string) (ids, texts []string) {
	for i := range n {
		ids, texts = append(ids, held.NewMessageID()), append(texts, fmt.Sprintf("%s %d", text, i+1))
	}
	return ids, texts
}

// kill ends pi as a crash does.
func (r *rig) kill() {
	r.t.Helper()
	c, err := holder.Dial(r.dir, r.id, 5*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	pid := c.Status().AgentPID
	c.Close()
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// A message sent while pi works goes into its queue, counts as taken only when
// pi comes to it, and comes once.
func TestSendWhileItWorks(t *testing.T) {
	r := newRig(t, "FAKE_PI_LONG=1500ms")
	if !r.send(held.NewMessageID(), "[[long]] build", 5*time.Second) {
		t.Fatal("the first was not taken")
	}
	id := held.NewMessageID()
	if r.send(id, "next", 100*time.Millisecond) {
		t.Fatal("a queued message counts as taken")
	}
	if a, _ := r.drv.Get(context.Background(), r.id); a.Status != agent.StatusWorking {
		t.Fatalf("status %s", a.Status)
	}
	if !r.send(id, "next", 10*time.Second) {
		t.Fatal("the queued message was never taken")
	}
	r.wait(agent.StatusIdle)
	if got := r.said(); !slices.Equal(got, []string{"[[long]] build", "next"}) {
		t.Fatalf("said %q", got)
	}
}

// pi has no limit of its own: comebye leaves it QueueMax and keeps the rest, in
// order.
func TestQueueFull(t *testing.T) {
	r := newRig(t, "FAKE_PI_LONG=2s")
	r.send(held.NewMessageID(), "[[long]] build", 5*time.Second)
	ids, texts := some(QueueMax+4, "message")
	for i, id := range ids {
		if r.send(id, texts[i], 0) {
			t.Fatalf("%q was taken at once", texts[i])
		}
	}
	r.drv.Mu.Lock()
	n, last := len(more(&r.drv.Agents[r.id].Sess).queue), r.drv.Agents[r.id].Sess.Msgs[ids[QueueMax]]
	r.drv.Mu.Unlock()
	if n > QueueMax || last.Run != 0 {
		t.Fatalf("%d in pi's queue, want at most %d; the one after: %+v", n, QueueMax, last)
	}
	r.resend(ids, texts)
	r.wait(agent.StatusIdle)
	if got := r.said()[1:]; !slices.Equal(got, texts) {
		t.Fatalf("said %q", got)
	}
}

// An abort ends the turn; the messages that waited are not lost in pi's queue,
// nor sent twice: they go in again, in order, as the next turn.
func TestAbortWithMessagesWaiting(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "[[long]] build", 5*time.Second)
	ids, texts := some(3, "waits")
	for i, id := range ids {
		r.send(id, texts[i], 0)
	}
	a, _ := r.drv.Get(context.Background(), r.id)
	if err := r.drv.Interrupt(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	r.wait(agent.StatusIdle)
	r.resend(ids, texts)
	r.wait(agent.StatusIdle)
	if got := r.said()[1:]; !slices.Equal(got, texts) {
		t.Fatalf("said %q", got)
	}
}

// An abort that did not come from comebye leaves messages in pi's queue, where
// nothing runs them: comebye takes them back.
func TestAbortThatLeavesTheQueue(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "[[long]] build", 5*time.Second)
	ids, texts := some(2, "left")
	for i, id := range ids {
		r.send(id, texts[i], 0)
	}
	r.raw(r.id, CommandLine("x", "abort"))
	r.resend(ids, texts)
	r.wait(agent.StatusIdle)
	if got := r.said()[1:]; !slices.Equal(got, texts) {
		t.Fatalf("said %q", got)
	}
}

// An abort at a question: pi finishes it only once the question is answered.
func TestAbortAtAQuestion(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "[[ask]] make deploy", 5*time.Second)
	a := r.wait(agent.StatusBlocked)
	if err := r.drv.Interrupt(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	r.wait(agent.StatusIdle)
	if s, _ := r.drv.Session(r.id); s.LastResult != "aborted" {
		t.Fatalf("the turn ended %q", s.LastResult)
	}
}

// pi dies in a turn with messages in its queue: the agent is cut off, not done,
// and the messages arrive once, after it is back on its session.
func TestCrashInATurn(t *testing.T) {
	r := newRig(t)
	first := held.NewMessageID()
	r.send(first, "[[long]] build", 5*time.Second)
	ids, texts := some(2, "after the crash")
	for i, id := range ids {
		r.send(id, texts[i], 0)
	}
	r.kill()
	a := r.wait(agent.StatusBlocked)
	if a.Cut == nil || a.Cut.Kind != agent.CutEnded || !strings.Contains(a.StatusNote, "pi ended by itself") {
		t.Fatalf("%+v %q", a.Cut, a.StatusNote)
	}
	if a, err := r.drv.Restart(context.Background(), r.id, false); err != nil || a.PaneID != r.id {
		t.Fatalf("Restart: %+v %v", a, err)
	}
	if !r.send(first, "[[long]] build", time.Second) {
		t.Error("the message of the turn is not known to have arrived")
	}
	r.resend(ids, texts)
	r.wait(agent.StatusIdle)
	if got := r.said(); !slices.Equal(got, append([]string{"[[long]] build"}, texts...)) {
		t.Fatalf("said %q", got)
	}
}

// pi took a message and died before the journal had it: its session file says
// so. The same words said earlier are another message.
func TestTakenIsInTheSessionFile(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "go on", 5*time.Second)
	r.wait(agent.StatusIdle)
	id := held.NewMessageID()
	r.send(id, "go on", 5*time.Second)
	r.wait(agent.StatusIdle)
	r.kill()
	r.wait(agent.StatusDone)
	r.drv.Mu.Lock()
	m := r.drv.Agents[r.id].Sess.Msgs[id]
	at := m.At
	m.Taken = false
	r.drv.Agents[r.id].Sess.Msgs[id] = m
	r.drv.Mu.Unlock()
	s := r.spec()
	if in, err := (proto{}).Arrived(s, id, "go on", held.SentMsg{At: at}); !in || err != nil {
		t.Fatalf("Arrived = %v %v", in, err)
	}
	if in, _ := (proto{}).Arrived(s, "x", "go on", held.SentMsg{At: time.Now()}); in {
		t.Fatal("a later message with the same words was taken for the earlier one")
	}
	if in, _ := (proto{}).Arrived(s, "x", "go on", held.SentMsg{}); in {
		t.Fatal("a message never written was taken for an earlier one")
	}
	if _, err := r.drv.Restart(context.Background(), r.id, false); err != nil {
		t.Fatal(err)
	}
	if !r.send(id, "go on", 5*time.Second) || len(r.said()) != 2 {
		t.Fatalf("said %q", r.said())
	}
}

// comebye restarts while messages wait: the journal says what pi has.
func TestSendOverAComebyeRestart(t *testing.T) {
	r := newRig(t, "FAKE_PI_LONG=2s")
	r.send(held.NewMessageID(), "[[long]] build", 5*time.Second)
	ids, texts := some(3, "over the restart")
	for i, id := range ids {
		r.send(id, texts[i], 0)
	}
	r.drv = r.driver()
	r.resend(ids, texts)
	r.wait(agent.StatusIdle)
	if got := r.said()[1:]; !slices.Equal(got, texts) {
		t.Fatalf("said %q", got)
	}
}

// What pi writes out itself (a template), and an extension's command, which is
// no turn.
func TestSlashMessages(t *testing.T) {
	r := newRig(t, "FAKE_PI_LONG=1s")
	if !r.send(held.NewMessageID(), "/skill one", 5*time.Second) {
		t.Fatal("a template was not taken")
	}
	r.wait(agent.StatusIdle)
	r.send(held.NewMessageID(), "[[long]]", 5*time.Second)
	if !r.send(held.NewMessageID(), "/skill two", 10*time.Second) {
		t.Fatal("a queued template was not taken")
	}
	r.wait(agent.StatusIdle)
	if got := r.said(); !slices.Equal(got, []string{"Expanded: one", "[[long]]", "Expanded: two"}) {
		t.Fatalf("said %q", got)
	}
	id := held.NewMessageID()
	if r.send(id, "/ask make", 200*time.Millisecond) {
		t.Fatal("a command that waits for an answer is taken already")
	}
	a := r.wait(agent.StatusBlocked)
	d, err := r.drv.Dialog(context.Background(), a, driver.DialogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.drv.Answer(context.Background(), a, d, "select", 1); err != nil {
		t.Fatal(err)
	}
	r.wait(agent.StatusIdle)
	if !r.send(id, "/ask make", time.Second) {
		t.Fatal("the command ran and is not known to have")
	}
	if got := r.last(); !strings.Contains(got, "denied") {
		t.Fatalf("the extension heard: %s", got)
	}
	if _, err := r.drv.Send(context.Background(), r.id, held.NewMessageID(), "/compact now", 0); !driver.IsCode(err, "terminal_command") {
		t.Fatalf("/compact: %v", err)
	}
}

// pi refuses messages while it compacts: they wait.
func TestSendWhileItCompacts(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "[[compact]] one", 5*time.Second)
	waitUntil(t, "the compaction", 5*time.Second, func() bool { s, _ := r.drv.Session(r.id); return s.Compacting || s.Results > 0 })
	ids, texts := some(1, "after it")
	r.resend(ids, texts)
	r.wait(agent.StatusIdle)
	if got := r.said()[1:]; !slices.Equal(got, texts) {
		t.Fatalf("said %q", got)
	}
}
