package outbox

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// fakeAgent acknowledges messages by id, as a streamed claude does: it
// takes an id once, at once or (busy) when it comes to it.
type fakeAgent struct {
	busy  bool
	err   error
	has   map[string]bool // id -> taken
	calls int
}

func (f *fakeAgent) Send(_ context.Context, id string) (bool, error) {
	f.calls++
	if f.err != nil {
		return false, f.err
	}
	if f.has == nil {
		f.has = map[string]bool{}
	}
	f.has[id] = f.has[id] || !f.busy
	return f.has[id], nil
}

func (f *fakeAgent) taken() (n int) {
	for _, t := range f.has {
		if t {
			n++
		}
	}
	return n
}

// A hub that stops before the write, after it, or after the echo, and
// starts again: the same id goes out, so the agent has one message.
func TestAckerStopAtEveryStepThenRestartSendsOnce(t *testing.T) {
	for _, step := range []string{"", "sending", "typed", "sent"} {
		t.Run("stop after "+step, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "outbox.json")
			f := &fakeAgent{}
			send := func(tag string) Send { return Send{Key: "k", To: "a", Tag: tag, Acker: f, Text: "hello"} }
			if stopped := deliverUntil(t, Open(path), send("id-1"), step); stopped != (step != "") {
				t.Fatalf("stopped = %v", stopped)
			}
			b := Open(path) // the hub started again, with a fresh id to offer
			out, r, err := b.Deliver(context.Background(), send("id-2"))
			if err != nil || (out != Delivered && out != Already) {
				t.Fatalf("%v %+v %v", out, r, err)
			}
			if f.taken() != 1 || !f.has["id-1"] {
				t.Fatalf("the agent has %v", f.has)
			}
			if r.State != Sent || r.Proof != ProofEcho || r.Text != "" {
				t.Fatalf("record %+v", r)
			}
		})
	}
}

// A message the agent has not come to is on its way, not sent: asking
// again is not another try, and it is sent once the agent takes it.
func TestAckerNotTakenYet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outbox.json")
	f := &fakeAgent{busy: true}
	sd := Send{Key: "k", To: "a", Tag: "id-1", Acker: f, Text: "hello"}
	for range 3 {
		out, r, err := Open(path).Deliver(context.Background(), sd)
		if out != Flying || err != nil || r.State != Sending || r.Tries != 1 || r.Text != "hello" {
			t.Fatalf("%v %+v %v", out, r, err)
		}
	}
	f.busy = false
	if out, r, _ := Open(path).Deliver(context.Background(), sd); out != Delivered || r.State != Sent || r.Tries != 1 {
		t.Fatalf("%v %+v", out, r)
	}
	if out, _, _ := Open(path).Deliver(context.Background(), sd); out != Already || f.calls != 4 {
		t.Fatalf("sent already: %v, %d calls", out, f.calls)
	}
}

func TestAckerRefusalAndNilBox(t *testing.T) {
	dialog := errors.New("dialog")
	f := &fakeAgent{err: dialog}
	b := Open("")
	sd := Send{Key: "k", To: "a", Tag: "id-1", Acker: f, NotTyped: func(err error) bool { return err == dialog }}
	if out, r, err := b.Deliver(context.Background(), sd); out != Failed || err != dialog || r.State != Pending || r.Tries != 0 {
		t.Fatalf("%v %+v %v", out, r, err)
	}
	f.err = nil
	if out, r, _ := b.Deliver(context.Background(), sd); out != Delivered || r.Tag != "id-1" {
		t.Fatalf("%v %+v", out, r)
	}
	var none *Box
	if out, _, _ := none.Deliver(context.Background(), Send{Key: "k", Tag: "id-3", Acker: f}); out != Delivered {
		t.Fatalf("nil box: %v", out)
	}
	f.busy = true
	if out, _, _ := none.Deliver(context.Background(), Send{Key: "k", Tag: "id-4", Acker: f}); out != Flying {
		t.Fatalf("nil box, not taken: %v", out)
	}
}
