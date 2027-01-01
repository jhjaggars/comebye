package held

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/holder"
)

// Watch follows streamed agent id of the holders directory dir and hands out
// its conversation as text, an item at a time: the newest lines items of it,
// then what it says and is told, until it ends or ctx does. It only reads:
// the holder's journal, and while a terminal has the agent (takeover.go)
// the program's own session file, where that conversation goes.
func Watch(ctx context.Context, dir, id string, lines int, out func(string)) error {
	spec, err := holder.ReadSpec(dir, id)
	if err != nil {
		return err
	}
	p := ProtoOf(spec)
	if p == nil {
		return errors.New("the agent is not one this comebye started")
	}
	w := &watcher{dir: dir, id: id, p: p, s: NewSession(p), out: out, note: "\x00"}
	evs, first, _, err := holder.ReadJournal(holder.JournalPath(dir, id), 0)
	if err != nil {
		return err
	}
	if first > 1 {
		w.s.Gap()
	}
	for _, e := range evs {
		w.s.Apply(e)
	}
	for _, l := range w.s.Lines[max(0, len(w.s.Lines)-lines):] {
		out(l)
	}
	w.s.onLine = w.say
	w.state()
	defer w.tail(nil)
	for {
		if w.s.Taken {
			w.tail(ctx)
		}
		c, err := holder.Dial(dir, id, 2*time.Second)
		if err == nil {
			stop := context.AfterFunc(ctx, func() { c.Close() })
			err = c.Read(w.s.Seq, true, func(a holder.Answer) error {
				if a.Gap != nil {
					w.s.Gap()
					w.s.Seq = a.Gap.To
				} else if a.Ev != nil {
					w.apply(ctx, *a.Ev)
				}
				return ctx.Err()
			})
			stop()
			c.Close()
			if err != nil && !errors.Is(err, holder.ErrBehind) && ctx.Err() == nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		// No holder, or it let this reader go. An agent that is to run has
		// one again in a moment.
		if s, err := holder.ReadSpec(dir, id); err != nil || s.State != holder.StateRun {
			return nil
		}
		Sleep(ctx, 300*time.Millisecond)
	}
}

type watcher struct {
	dir, id string
	p       Proto
	s       Session
	note    string // the state last told

	mu       sync.Mutex
	out      func(string)
	stopTail func()
}

func (w *watcher) say(l string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.out(l)
}

func (w *watcher) apply(ctx context.Context, e holder.Event) {
	w.s.Apply(e)
	switch e.Kind {
	case holder.KindTaken:
		w.tail(ctx)
	case holder.KindStart:
		w.tail(nil)
	}
	w.state()
}

// state tells what the agent does now, when that changed.
func (w *watcher) state() {
	w.s.expire(time.Now())
	n := w.s.Note()
	if n == "" {
		n = string(w.s.Status())
	}
	if n != w.note {
		w.note = n
		w.say("(" + n + ")")
	}
}

// tail follows the session file from its end on, beside the journal; a nil
// ctx stops it, once it has read what is there.
func (w *watcher) tail(ctx context.Context) {
	if w.stopTail != nil {
		if ctx != nil {
			return
		}
		w.stopTail()
		w.stopTail = nil
		return
	}
	if ctx == nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.stopTail = func() { cancel(); <-done }
	go func() {
		defer close(done)
		path, at := "", int64(0)
		for {
			last := ctx.Err() != nil
			if s, err := holder.ReadSpec(w.dir, w.id); err == nil {
				if p, err := w.p.SessionFile(s); err == nil && p != path {
					first := path == ""
					path, at = p, 0
					if fi, err := os.Stat(p); err == nil && first {
						at = fi.Size()
					}
				}
			}
			at = w.readSession(path, at)
			if last {
				return
			}
			Sleep(ctx, 300*time.Millisecond)
		}
	}()
}

// readSession tells the whole rows of the session file after at, and
// answers where it got to.
func (w *watcher) readSession(path string, at int64) int64 {
	f, err := os.Open(path)
	if err != nil {
		return at
	}
	defer f.Close()
	if _, err := f.Seek(at, io.SeekStart); err != nil {
		return at
	}
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return at // nothing more, or a row still being written
		}
		at += int64(len(line))
		for _, l := range w.p.Row([]byte(line)) {
			w.say(l)
		}
	}
}

// UserText is a message to the agent, as the conversation shows it.
func UserText(text string) string { return "> " + strings.ReplaceAll(text, "\n", "\n> ") }
