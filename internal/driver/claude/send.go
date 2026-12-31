package claude

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// A message sent once. Each message has an id, chosen and kept by its
// sender before it is sent, and claude echoes it when it takes the message.
// Whatever stopped in between, what happened to an id can be read back:
//
//   - claude's echo is in the journal: it arrived;
//   - the journal has it written to the claude that runs now, with no echo:
//     claude has it, and takes it at its next step. Written again (when
//     claude never said it read it), the same process drops the second copy;
//   - it was written to a claude that has ended: it was lost with that
//     process, unless it is in the session file (the echo was not
//     journalled). claude does not know every id again once it is resumed,
//     so this is looked up, never left to it;
//   - the journal does not have it: it was never sent.
//
// While a terminal has the agent, or waits for its turn to end to take it
// (takeover.go), nothing is written: the message waits with its sender, who
// asks again, and is written once the holder has the agent back.
//
// Only a message that did not arrive is written, so a sender may ask as
// often as it likes.

// confirmWait is how long claude has to say it read a message before the
// message is written again.
const confirmWait = 10 * time.Second

// Send gives claude message id with text, unless it has it, and waits up to
// wait for its echo: taken reports whether claude took it. An error means
// it did not arrive and is not on its way; not taken and no error, that
// claude has it but has not come to it (it works), or lost it when it ended:
// call Send again with the same id.
func (d *Driver) Send(ctx context.Context, target, id, text string, wait time.Duration) (taken bool, err error) {
	if !ValidMessageID(id) {
		return false, driver.Errorf(http.StatusBadRequest, "bad_message_id", "a message's id is a UUID in lower case")
	}
	pane, t := d.lookup(target)
	if t == nil {
		return false, driver.ErrNotFound(target)
	}
	deadline := time.Now().Add(wait)
	for {
		taken, err := d.hand(ctx, pane, id, text, time.Until(deadline))
		if taken {
			return true, nil
		}
		if errors.Is(err, errWithTerminal) {
			return false, nil // sent when the terminal is done
		}
		if err != nil {
			if _, sent := d.message(pane, id); sent {
				return false, nil // written before: it is sent again later if it was lost
			}
			return false, err
		}
		for {
			m, _ := d.message(pane, id)
			if m.taken {
				return true, nil
			}
			if !time.Now().Before(deadline) || ctx.Err() != nil {
				return false, nil
			}
			if !m.waiting {
				break // claude ended, or never said it read it: look again
			}
			sleepCtx(ctx, 20*time.Millisecond)
		}
	}
}

// msgView is a message as Send sees it now.
type msgView struct {
	sentMsg
	waiting bool // the claude that runs has it, as far as is known
}

func (d *Driver) message(pane, id string) (v msgView, sent bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.agents[pane]
	if t == nil {
		return v, false
	}
	m, ok := t.sess.msgs[id]
	return msgView{m, t.sess.Running && m.run == t.sess.run && (m.queued || time.Since(m.at) < confirmWait)}, ok
}

// errWithTerminal: a terminal has the agent, or waits to take it; or it is
// being stopped or started just now (park.go), or given a fresh start (clear.go).
// The message waits.
var errWithTerminal = errors.New("a terminal has the agent")

// hand writes message id to claude unless it arrived or is on its way. One
// writer at a time, and only once the journal has been read to its end:
// what it says of id is then all there is. wait is how long the sender has.
func (d *Driver) hand(ctx context.Context, pane, id, text string, wait time.Duration) (taken bool, err error) {
	if d.halting(pane) {
		return false, errWithTerminal
	}
	defer d.lockSend(pane)()
	if holder.TermHeld(d.Dir, pane) || d.IsClearing(pane) {
		return false, errWithTerminal
	}
	c, err := d.dialNext(ctx, pane, min(wait, comeBackWait))
	if err != nil {
		return false, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s's holder does not answer: %v", pane, err)
	}
	defer c.Close()
	if st := c.Status(); st == nil || !d.readTo(ctx, pane, st.Last) {
		return false, driver.Errorf(http.StatusServiceUnavailable, "agent_not_read", "%s's journal is still being read: try again", pane)
	}
	m, sent := d.message(pane, id)
	if m.taken || m.waiting {
		return m.taken, nil
	}
	d.mu.Lock()
	t := d.agents[pane]
	if t == nil {
		d.mu.Unlock()
		return false, driver.ErrNotFound(pane)
	}
	a, blocked, running := t.info(pane), len(t.sess.Pending) > 0, t.sess.Running
	lost := sent && m.run != t.sess.run || !sent && t.sess.gapped
	earlier := strings.Fields(t.spec.Labels[LabelEarlier])
	d.mu.Unlock()
	if lost {
		in, err := d.inSessions(a, earlier, id)
		if err != nil {
			return false, driver.Errorf(http.StatusServiceUnavailable, "session_unreadable", "%s's session file cannot be read, so whether the message arrived is not known: %v", pane, err)
		}
		if in {
			d.mu.Lock()
			t.sess.take(id)
			d.mu.Unlock()
			return true, nil
		}
	}
	switch {
	case blocked:
		return false, driver.ErrDialogOpen
	case !running && c.Status().State == "starting":
		// Its holder starts claude, and the journal does not say so yet. A
		// holder from before this was seen to answer in that gap does.
		return false, errWithTerminal
	case !running:
		return false, driver.Errorf(http.StatusConflict, "agent_not_running", "%s is not running", pane)
	}
	seq, err := writeLine(c, pane, MessageLine(id, text))
	if err != nil {
		// The holder journals a line before it writes it: give the journal a
		// moment to say whether claude may have it.
		sleepCtx(ctx, 300*time.Millisecond)
		return false, err
	}
	d.readTo(ctx, pane, seq)
	return false, nil
}

// comeBackWait is how long a sender waits for the holder of an agent that is
// to run: between two holders (the holders' service looks once a second)
// nothing answers, and the message is not refused for that.
const comeBackWait = 5 * time.Second

// dialNext reaches pane's holder, or the one that follows it within wait.
func (d *Driver) dialNext(ctx context.Context, pane string, wait time.Duration) (*holder.Conn, error) {
	for deadline := time.Now().Add(wait); ; sleepCtx(ctx, 50*time.Millisecond) {
		c, err := holder.Dial(d.Dir, pane, 5*time.Second)
		if err == nil || ctx.Err() != nil || !time.Now().Before(deadline) {
			return c, err
		}
		if s, serr := holder.ReadSpec(d.Dir, pane); serr != nil || s.State != holder.StateRun {
			return c, err // stopped, parked or ended: none follows
		}
	}
}

// readTo waits a little for the follower to have read the journal to seq.
func (d *Driver) readTo(ctx context.Context, pane string, seq uint64) bool {
	deadline := time.Now().Add(5 * time.Second)
	for d.seq(pane) < seq {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}

// inSessions is inSession for a's session and those it had before it.
func (d *Driver) inSessions(a agent.AgentInfo, earlier []string, id string) (bool, error) {
	in, err := d.inSession(a, id)
	for i := len(earlier) - 1; i >= 0 && !in && err == nil; i-- {
		s := *a.AgentSession
		s.Value = earlier[i]
		a.AgentSession = &s
		in, err = d.inSession(a, id)
	}
	return in, err
}

// inSession reports whether claude's session file names message id: as a
// message's uuid, or as the source_uuid of one taken while it worked.
func (d *Driver) inSession(a agent.AgentInfo, id string) (bool, error) {
	find := d.SessionFile
	if find == nil {
		find = func(a agent.AgentInfo) (string, error) { return transcript.SessionPath(a, nil) }
	}
	p, err := find(a)
	if errors.Is(err, transcript.ErrNoSession) {
		return false, nil // claude ended before it wrote one
	}
	if err != nil {
		return false, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	return holds(f, []byte(id))
}

// holds reports whether r contains want, reading a piece at a time (a
// session file can be large).
func holds(r io.Reader, want []byte) (bool, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	var tail []byte
	buf := make([]byte, 1<<20)
	for {
		n, err := br.Read(buf)
		chunk := append(tail, buf[:n]...)
		if bytes.Contains(chunk, want) {
			return true, nil
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		tail = append([]byte(nil), chunk[max(0, len(chunk)-len(want)+1):]...)
	}
}
