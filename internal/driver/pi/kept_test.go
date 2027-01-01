package pi

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// smallJournal has the agent's journal roll over after a few lines, and rolls
// rolls it past everything in it.
func (r *rig) smallJournal() (rolls func()) {
	r.t.Helper()
	if err := r.drv.EditSpec(r.id, func(s *holder.Spec) bool { s.JournalLimit = 6000; return true }); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.drv.Restart(context.Background(), r.id, false); err != nil {
		r.t.Fatal(err)
	}
	r.wait(agent.StatusIdle)
	return func() {
		for range 60 {
			r.raw(r.id, CommandLine(held.NewRequestID(), "get_state"))
		}
	}
}

func (r *rig) times(text string) (n int) {
	for _, s := range r.said() {
		if s == text {
			n++
		}
	}
	return n
}

// The journal rolled past the start of pi, and comebye restarted: a message
// still reaches the agent, once.
func TestMessageAfterTheJournalRolled(t *testing.T) {
	r := newRig(t)
	roll := r.smallJournal()
	one, two := held.NewMessageID(), held.NewMessageID()
	r.send(one, "one", 5*time.Second)
	r.wait(agent.StatusIdle)
	roll()
	r.drv = r.driver()
	r.wait(agent.StatusIdle)
	if !r.send(two, "two", 8*time.Second) {
		t.Error("a message to an idle agent was not taken")
	}
	if !r.send(one, "one", time.Second) { // its sender had not heard
		t.Error("one that arrived long ago is not known to have")
	}
	r.wait(agent.StatusIdle)
	if got := r.said(); !slices.Equal(got, []string{"one", "two"}) {
		t.Errorf("said %q", got)
	}
}

// The same with a message in pi's queue: it comes once, and given back by an
// abort it is known to have been.
func TestQueuedMessageAfterTheJournalRolled(t *testing.T) {
	for _, abort := range []bool{false, true} {
		t.Run(map[bool]string{false: "turn ends", true: "abort"}[abort], func(t *testing.T) {
			long := "FAKE_PI_LONG=4s"
			if abort {
				long = "FAKE_PI_LONG=20s"
			}
			r := newRig(t, long)
			roll := r.smallJournal()
			r.send(held.NewMessageID(), "[[long]] build", 5*time.Second)
			ids, texts := []string{held.NewMessageID(), held.NewMessageID()}, []string{"queued one", "queued two"}
			r.send(ids[0], texts[0], 0)
			r.send(ids[1], texts[1], 0)
			roll()
			r.drv = r.driver()
			if r.send(ids[0], texts[0], 0) {
				t.Error("taken while it waits in the queue")
			}
			if abort {
				if err := r.drv.Interrupt(context.Background(), agent.AgentInfo{PaneID: r.id}); err != nil {
					t.Fatal(err)
				}
			}
			r.resend(ids, texts)
			r.wait(agent.StatusIdle)
			if got := r.said(); !slices.Equal(got, append([]string{"[[long]] build"}, texts...)) {
				t.Errorf("said %q", got)
			}
		})
	}
}

// Events were missed altogether (comebye was away while the journal rolled
// twice): what pi did with a message meanwhile is looked up in its session.
func TestMessageWhoseFateWasMissed(t *testing.T) {
	r := newRig(t, "FAKE_PI_LONG=1500ms")
	roll := r.smallJournal()
	ctx, cancel := context.WithCancel(context.Background())
	away := New(Options{Dir: r.dir, Bin: func() string { return os.Args[0] }, Poll: 20 * time.Millisecond, Logf: t.Logf, Env: r.env})
	away.Scan(ctx)
	id := held.NewMessageID()
	if _, err := away.Send(ctx, r.id, held.NewMessageID(), "[[long]] build", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := away.Send(ctx, r.id, id, "queued", 0); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(held.MsgsFile(r.dir, r.id))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	waitUntil(t, "pi to take it", 10*time.Second, func() bool { return r.times("queued") == 1 })
	r.wait(agent.StatusIdle)
	roll()
	r.drv = nil
	if err := os.WriteFile(held.MsgsFile(r.dir, r.id), old, 0o600); err != nil { // as the one that stopped left it
		t.Fatal(err)
	}
	r.drv = r.driver()
	r.resend([]string{id}, []string{"queued"})
	r.wait(agent.StatusIdle)
	if n := r.times("queued"); n != 1 {
		t.Errorf("arrived %d times: %q", n, r.said())
	}
}

// j is a session fed by hand, 10 ms from event to event.
type j struct {
	s  held.Session
	n  uint64
	at time.Time
}

func (x *j) ev(kind string, data ...string) {
	for _, d := range data {
		x.n++
		x.at = x.at.Add(10 * time.Millisecond)
		x.s.Apply(holder.Event{Seq: x.n, Kind: kind, Data: d, Time: x.at})
	}
}

func began() *j {
	x := &j{s: held.NewSession(proto{}), at: time.Now().Add(-time.Hour)}
	x.ev(holder.KindStart, "")
	return x
}

// An extension stopped waiting for its question, and pi says nothing of it:
// whoever reads the journal later does not take the agent for cut off.
func TestQuestionThatRanOutIsNoCut(t *testing.T) {
	x := began()
	x.ev(holder.KindIn, PromptLine("a", "hi"))
	x.ev(holder.KindOut, `{"type":"response","command":"prompt","id":"a","success":true,"data":{"disposition":"started"}}`, `{"type":"agent_start"}`,
		`{"type":"message_end","message":{"role":"user","content":"hi"}}`,
		`{"type":"extension_ui_request","id":"q","method":"confirm","title":"t","message":"m","timeout":1000}`)
	if x.s.Status() != agent.StatusBlocked {
		t.Fatalf("asks: %s", x.s.Status())
	}
	x.at = x.at.Add(5 * time.Second)
	x.ev(holder.KindOut, `{"type":"agent_settled","aborted":false}`)
	if !x.s.Quiet() {
		t.Errorf("after it: %s, %q", x.s.Status(), x.s.Doing())
	}
	x.ev(holder.KindDown, "")
	x.ev(holder.KindStart, "")
	if x.s.Cut != nil {
		t.Errorf("cut: %+v", x.s.Cut)
	}
}

// An agent whose extension's question ran out can be taken over and parked.
func TestTakeOverAfterAQuestionThatRanOut(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "[[timed]] x", 5*time.Second)
	r.wait(agent.StatusBlocked)
	r.wait(agent.StatusIdle)
	if err := r.drv.Park(context.Background(), r.id, false); err != nil {
		t.Fatal(err)
	}
	if c := r.drv.CutOf(r.id); c != nil {
		t.Errorf("parked between turns, and cut: %+v", c)
	}
}

// Esc while an extension still looks at the message: pi answers the abort
// first, and runs the message all the same.
func TestAbortBeforeTheMessageBegan(t *testing.T) {
	for _, x := range []struct{ name, data, want string }{
		{"started", `"success":true,"data":{"disposition":"started"}`, "taken"},
		{"refused", `"success":false,"error":"Agent is compacting"`, "back"},
	} {
		t.Run(x.name, func(t *testing.T) {
			s := began()
			s.ev(holder.KindIn, PromptLine("a", "hi"), CommandLine("ab", "abort"))
			s.ev(holder.KindOut, `{"type":"response","command":"abort","id":"ab","success":true}`, `{"type":"response","command":"prompt","id":"a",`+x.data+`}`)
			if x.want == "taken" {
				s.ev(holder.KindOut, `{"type":"agent_start"}`, `{"type":"message_end","message":{"role":"user","content":"hi"}}`, `{"type":"agent_settled","aborted":false}`)
			}
			if m := s.s.Msgs["a"]; m.Taken != (x.want == "taken") || m.Back != (x.want == "back") || !s.s.Quiet() {
				t.Errorf("%+v, quiet %v", m, s.s.Quiet())
			}
		})
	}
}

// What an abort gave back goes in before a message sent after it.
func TestGivenBackGoesFirst(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "[[long]] build", 5*time.Second)
	a, b, c := held.NewMessageID(), held.NewMessageID(), held.NewMessageID()
	r.send(a, "A", 0)
	r.send(b, "B", 0)
	if err := r.drv.Interrupt(context.Background(), agent.AgentInfo{PaneID: r.id}); err != nil {
		t.Fatal(err)
	}
	r.wait(agent.StatusIdle)
	r.send(c, "C", 0)
	r.send(b, "B", 0) // its sender comes to it before A's does
	r.resend([]string{a, b, c}, []string{"A", "B", "C"})
	r.wait(agent.StatusIdle)
	if got := r.said(); !slices.Equal(got, []string{"[[long]] build", "A", "B", "C"}) {
		t.Errorf("said %q", got)
	}
}

// The session's file is gone when a holder brings pi back by itself: no empty
// session takes its place.
func TestHolderDoesNotBeginAnEmptySession(t *testing.T) {
	r := newRig(t)
	r.send(held.NewMessageID(), "hello", 5*time.Second)
	r.wait(agent.StatusIdle)
	waitUntil(t, "the spec to know it", 5*time.Second, func() bool { return r.spec().Labels[LabelSaid] != "" })
	f := r.spec().Labels[LabelFile]
	if err := os.Rename(f, f+".away"); err != nil {
		t.Fatal(err)
	}
	c, err := holder.Dial(r.dir, r.id, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pid := c.Status().HolderPID
	c.Close()
	p, _ := os.FindProcess(pid)
	_ = p.Kill()
	a := r.wait(agent.StatusDone)
	if got := r.last(); !strings.Contains(got, "is gone") {
		t.Errorf("%s %q, says %q", a.Status, a.StatusNote, got)
	}
	if n := len(r.said()); n != 0 {
		t.Errorf("another session was begun: %q", r.said())
	}
	if _, err := r.drv.Restart(context.Background(), r.id, false); !driver.IsCode(err, "session_gone") {
		t.Errorf("a restart: %v", err)
	}
	if err := os.Rename(f+".away", f); err != nil {
		t.Fatal(err)
	}
	if _, err := r.drv.Restart(context.Background(), r.id, false); err != nil {
		t.Errorf("once it is back: %v", err)
	}
	r.wait(agent.StatusIdle)
}
