package outbox

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakePane is a recipient whose transcript is a string: Type appends the
// text with its tag, as the harness writes a prompt into its session file.
type fakePane struct {
	transcript string
	typed      int
	noFile     bool  // the transcript cannot be read
	err        error // what Type answers
	land       bool  // with err: the text lands anyway
}

func (p *fakePane) Size(context.Context) (int64, bool) {
	return int64(len(p.transcript)), !p.noFile
}

func (p *fakePane) Seen(_ context.Context, tag string, off int64) bool {
	if p.noFile || off > int64(len(p.transcript)) {
		return false
	}
	return strings.Contains(p.transcript[off:], "[notice "+tag+"]")
}

func (p *fakePane) Type(_ context.Context, tag string) error {
	if p.err != nil && !p.land {
		return p.err
	}
	p.typed++
	p.transcript += "hello [notice " + tag + "]\n"
	return p.err
}

// stop stands in for a hub that stops: the hook panics at the step.
type stop struct{}

func deliverUntil(t *testing.T, b *Box, sd Send, step string) (stopped bool) {
	t.Helper()
	SetHook(func(key, s string) {
		if s == step {
			panic(stop{})
		}
	})
	defer func() {
		SetHook(nil)
		if r := recover(); r != nil {
			if _, ok := r.(stop); !ok {
				panic(r)
			}
			stopped = true
		}
	}()
	if _, _, err := b.Deliver(context.Background(), sd); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	return false
}

// A hub that stops at any step of a send and starts again delivers the
// notice exactly once: no duplicate, no silence.
func TestStopAtEveryStepThenRestartSendsOnce(t *testing.T) {
	for _, step := range []string{"", "sending", "typed", "sent"} {
		t.Run("stop after "+step, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "outbox.json")
			pane := &fakePane{transcript: "earlier\n"}
			sd := Send{Key: "handoff/h1/finished/1", To: "desk/w1:p1", Tag: "abc123", Pane: pane}

			b := Open(path)
			stopped := deliverUntil(t, b, sd, step)
			if step != "" && !stopped {
				t.Fatalf("the send did not reach step %q", step)
			}
			// The hub starts again: a fresh box from the file, and every
			// later pass tries the notice again.
			for i := 0; i < 3; i++ {
				b = Open(path)
				out, r, err := b.Deliver(context.Background(), sd)
				if err != nil {
					t.Fatal(err)
				}
				if r.State != Sent {
					t.Fatalf("pass %d: %v, state %s, want sent", i, out, r.State)
				}
			}
			if pane.typed != 1 {
				t.Fatalf("typed %d times, want 1; transcript:\n%s", pane.typed, pane.transcript)
			}
		})
	}
}

// Where the transcript cannot be read, a send cut short is unknown: the
// caller decides. With Resend it is sent again.
func TestStopWithoutTranscriptIsUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outbox.json")
	pane := &fakePane{noFile: true}
	sd := Send{Key: "k", To: "a", Tag: "abc123", Pane: pane}
	deliverUntil(t, Open(path), sd, "sending")
	out, _, _ := Open(path).Deliver(context.Background(), sd)
	if out != Unknown || pane.typed != 0 {
		t.Fatalf("outcome %v typed %d, want unknown and nothing typed", out, pane.typed)
	}
	sd.Resend = true
	if out, _, _ := Open(path).Deliver(context.Background(), sd); out != Delivered || pane.typed != 1 {
		t.Fatalf("resend: %v typed %d", out, pane.typed)
	}
}

// An error after the text landed counts as sent; one where it did not is a
// failed try, and the next send carries the first one's tag.
func TestErrorAfterArrivalAndRetry(t *testing.T) {
	ctx := context.Background()
	pane := &fakePane{err: errors.New("socket closed"), land: true}
	b := Open("")
	out, r, err := b.Deliver(ctx, Send{Key: "k", To: "a", Tag: "aaaaaa", Pane: pane})
	if out != Delivered || err != nil || r.Proof != ProofTranscript {
		t.Fatalf("%v %v %+v", out, err, r)
	}

	pane = &fakePane{err: errors.New("nope")}
	out, r, err = b.Deliver(ctx, Send{Key: "k2", To: "a", Tag: "bbbbbb", Pane: pane})
	if out != Failed || err == nil || r.Tries != 1 {
		t.Fatalf("%v %v %+v", out, err, r)
	}
	pane.err = nil
	out, r, _ = b.Deliver(ctx, Send{Key: "k2", To: "a", Tag: "cccccc", Pane: pane, Wait: time.Millisecond})
	if out != Delivered || r.Tag != "bbbbbb" || r.Tries != 2 || pane.typed != 1 {
		t.Fatalf("%v %+v typed %d", out, r, pane.typed)
	}
	if out, _, _ := b.Deliver(ctx, Send{Key: "k2", Pane: pane}); out != Already {
		t.Fatalf("again: %v", out)
	}
}

// A send refused before anything was typed (a dialog, the user typing) is
// not a try.
func TestNotTypedIsNotATry(t *testing.T) {
	busy := errors.New("busy")
	pane := &fakePane{err: busy}
	b := Open("")
	out, r, _ := b.Deliver(context.Background(), Send{Key: "k", Tag: "aaaaaa", Pane: pane, NotTyped: func(err error) bool { return errors.Is(err, busy) }})
	if out != Failed || r.Tries != 0 || r.State != Pending {
		t.Fatalf("%v %+v", out, r)
	}
}

func TestSettleQueueDrop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "outbox.json")
	b := Open(path)
	if !b.Queue("r", "a", "q1") {
		t.Fatal("queue")
	}
	if out, _, _ := b.Deliver(context.Background(), Send{Key: "r", Pane: &fakePane{}}); out != QueuedNow {
		t.Fatalf("deliver on queued: %v", out)
	}
	if !b.Settle("r", "a", ProofQueue) || b.Settle("r", "a", ProofQueue) {
		t.Fatal("settle once")
	}
	b = Open(path)
	if r, ok := b.Get("r"); !ok || r.State != Sent || r.Proof != ProofQueue || r.Ref != "q1" {
		t.Fatalf("%+v", r)
	}
	b.Drop("r")
	if _, ok := Open(path).Get("r"); ok {
		t.Fatal("dropped record is back")
	}
}

func TestPrune(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	b := Open("")
	b.SetClock(func() time.Time { return now })
	b.Settle("old", "a", ProofLog)
	now = now.Add(Keep + time.Hour)
	b.Settle("new", "a", ProofLog)
	if _, ok := b.Get("old"); ok {
		t.Fatal("old record kept")
	}
}

func TestNilBoxSends(t *testing.T) {
	var b *Box
	pane := &fakePane{}
	if out, _, _ := b.Deliver(context.Background(), Send{Key: "k", Pane: pane}); out != Delivered || pane.typed != 1 {
		t.Fatal(out)
	}
	if !b.Settle("k", "a", ProofLog) || !b.Queue("k", "a", "q") {
		t.Fatal("nil box refuses")
	}
}
