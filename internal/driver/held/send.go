package held

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// A message sent once. Each message has an id, chosen and kept by its
// sender before it is sent, and the program says when it takes the message
// (the program echoes the id; pi's answer and its queue tell). Whatever stopped in
// between, what happened to an id can be read back:
//
//   - the journal says that it was taken: it arrived;
//   - the journal has it written to the program that runs now, not taken yet:
//     the program has it, and comes to it. Written again (when it never said
//     it read it) only where the same program drops the second copy
//     (Proto.Again);
//   - the program gave it back (a refusal, a queue that was cleared): it is
//     written again;
//   - it was written to a program that has ended: it was lost with that
//     process, unless it is in the session file (that it was taken was not
//     journalled). That is looked up (Proto.Arrived);
//   - the journal does not have it: it was never sent.
//
// While a terminal has the agent, or waits for its turn to end to take it
// (takeover.go), nothing is written: the message waits with its sender, who
// asks again, and is written once the holder has the agent back. The same
// goes for what the program must not get just now (Proto.Hold).
//
// Only a message that did not arrive is written, so a sender may ask as
// often as it likes.

// confirmWait is how long the program has to say it read a message before the
// message is written again.
const confirmWait = 10 * time.Second

// Send gives the agent message id with text, unless it has it, and waits up to
// wait for it to be taken. An error means
// it did not arrive and is not on its way; not taken and no error, that
// the agent has it but has not come to it (it works), or lost it when it ended:
// call Send again with the same id.
func (d *Driver) Send(ctx context.Context, target, id, text string, wait time.Duration) (taken bool, err error) {
	if !ValidMessageID(id) {
		return false, driver.Errorf(http.StatusBadRequest, "bad_message_id", "a message's id is a UUID in lower case")
	}
	pane, t := d.Lookup(target)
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
			if m.Taken {
				return true, nil
			}
			if !time.Now().Before(deadline) || ctx.Err() != nil {
				return false, nil
			}
			if m.Back && m.Why != "" {
				return false, driver.Errorf(http.StatusConflict, "message_refused", "%s did not take the message: %s", d.P.Kind(), m.Why)
			}
			if !m.waiting {
				break // the program ended, or never said it read it: look again
			}
			Sleep(ctx, 20*time.Millisecond)
		}
	}
}

// msgView is a message as Send sees it now.
type msgView struct {
	SentMsg
	waiting bool // the the program that runs has it, as far as is known
}

func (d *Driver) message(pane, id string) (v msgView, sent bool) {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	t := d.Agents[pane]
	if t == nil {
		return v, false
	}
	m, ok := t.Sess.Msgs[id]
	return msgView{m, t.Sess.Running && t.Sess.has(m, d.P.Again())}, ok
}

// has reports whether the program that runs has m and has not taken it, as
// far as is known. again is Proto.Again.
func (s *Session) has(m SentMsg, again bool) bool {
	return m.Run == s.Runs && !m.Taken && !m.Back && (m.Queued || !again || time.Since(m.At) < confirmWait)
}

// givenBack reports whether the program gave back a message other than id a
// moment ago that was not written again yet: it goes in first.
func (s *Session) givenBack(id string) bool {
	for k, m := range s.Msgs {
		if k != id && m.Back && !m.Taken && m.Run == s.Runs && time.Since(m.BackAt) < confirmWait {
			return true
		}
	}
	return false
}

// errWithTerminal: a terminal has the agent, or waits to take it; or it is
// being stopped or started just now (park.go), or given a fresh start (Gated).
// The message waits.
var errWithTerminal = errors.New("a terminal has the agent")

// hand writes message id to the program unless it arrived or is on its way. One
// writer at a time, and only once the journal has been read to its end:
// what it says of id is then all there is. wait is how long the sender has.
func (d *Driver) hand(ctx context.Context, pane, id, text string, wait time.Duration) (taken bool, err error) {
	if d.Halting(pane) {
		return false, errWithTerminal
	}
	defer d.lockSend(pane)()
	if holder.TermHeld(d.Dir, pane) || d.Gated != nil && d.Gated(pane) {
		return false, errWithTerminal
	}
	c, err := d.dialNext(ctx, pane, min(wait, comeBackWait))
	if err != nil {
		return false, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s's holder does not answer: %v", pane, err)
	}
	defer c.Close()
	if st := c.Status(); st == nil || !d.ReadTo(ctx, pane, st.Last) {
		return false, driver.Errorf(http.StatusServiceUnavailable, "agent_not_read", "%s's journal is still being read: try again", pane)
	}
	m, sent := d.message(pane, id)
	if m.Taken || m.waiting {
		return m.Taken, nil
	}
	d.Mu.Lock()
	t := d.Agents[pane]
	if t == nil {
		d.Mu.Unlock()
		return false, driver.ErrNotFound(pane)
	}
	spec, blocked, running := t.Spec, len(t.Sess.Pending) > 0, t.Sess.Running
	lost := sent && m.Run != t.Sess.Runs || !sent && t.Sess.Gapped
	refused, hold := d.P.Refuse(&t.Sess, text), d.P.Hold(&t.Sess, text)
	if hold == nil && !m.Back && t.Sess.givenBack(id) {
		hold = errWithTerminal
	}
	d.Mu.Unlock()
	if lost {
		in, err := d.P.Arrived(spec, id, text, m.SentMsg)
		if err != nil {
			return false, driver.Errorf(http.StatusServiceUnavailable, "session_unreadable", "%s's session file cannot be read, so whether the message arrived is not known: %v", pane, err)
		}
		if in {
			d.Mu.Lock()
			t.Sess.Take(id)
			d.Mu.Unlock()
			return true, nil
		}
	}
	switch {
	case refused != nil:
		return false, refused
	case blocked:
		return false, driver.ErrDialogOpen
	case !running && c.Status().State == "starting":
		// Its holder starts the program, and the journal does not say so yet. A
		// holder from before this was seen to answer in that gap does.
		return false, errWithTerminal
	case !running:
		return false, driver.Errorf(http.StatusConflict, "agent_not_running", "%s is not running", pane)
	case hold != nil:
		return false, errWithTerminal // it waits with its sender
	}
	seq, err := WriteLine(c, pane, d.P.Message(id, text))
	if err != nil {
		// The holder journals a line before it writes it: give the journal a
		// moment to say whether the program may have it.
		Sleep(ctx, 300*time.Millisecond)
		return false, err
	}
	d.ReadTo(ctx, pane, seq)
	return false, nil
}

// comeBackWait is how long a sender waits for the holder of an agent that is
// to run: between two holders (the holders' service looks once a second)
// nothing answers, and the message is not refused for that.
const comeBackWait = 5 * time.Second

// dialNext reaches pane's holder, or the one that follows it within wait.
func (d *Driver) dialNext(ctx context.Context, pane string, wait time.Duration) (*holder.Conn, error) {
	for deadline := time.Now().Add(wait); ; Sleep(ctx, 50*time.Millisecond) {
		c, err := holder.Dial(d.Dir, pane, 5*time.Second)
		if err == nil || ctx.Err() != nil || !time.Now().Before(deadline) {
			return c, err
		}
		if s, serr := holder.ReadSpec(d.Dir, pane); serr != nil || s.State != holder.StateRun {
			return c, err // stopped, parked or ended: none follows
		}
	}
}

// ReadTo waits a little for the follower to have read the journal to seq.
func (d *Driver) ReadTo(ctx context.Context, pane string, seq uint64) bool {
	deadline := time.Now().Add(5 * time.Second)
	for d.Seq(pane) < seq {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
	return true
}
