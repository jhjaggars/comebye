package held

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Parking, resuming and restarting an agent (docs/agents.md, "Parking and
// restarting a streamed agent"). Each stops the program or starts it again on
// its own session under the same id: the spec, the journal and the requests
// file stay, and only the spec's state says whether the agent is wanted.
//
//	Park     the holder stops the program and writes "parked": nothing starts it,
//	         the holders' service of the next boot included
//	Resume   the state is "run" again, and the holders' service starts it
//	Restart  the holder stops the program and ends with the state still "run", so
//	         the holders' service starts both again whatever becomes of comebye
//
// A holder decides for itself that nothing has happened since the look the
// stop rests on (holder's park and restart), as it does for a terminal, so a
// turn that starts meanwhile is not cut off. The program that comes back may
// be a newer copy (claude's pinned one: internal/driver/claude/move.go).

// Codes of the refusals.
const (
	CodeBusy      = "agent_working"
	CodeNotParked = "not_parked"
	CodeNotBack   = "did_not_come_back"
)

const (
	// haltTries is how often a stop looks again when the agent has moved on.
	haltTries = 5
	// UpWait is how long the program has to come back: longer than a newer copy
	// is tried (holder.TrialWait), since the older one starts after it.
	UpWait = 4 * time.Minute
	// AnswerWait is how long a program that runs has to answer.
	AnswerWait = 45 * time.Second
)

// Busy is what id is doing that a stop would lose, one line each; nil when it
// is between turns with nothing running and every message taken.
func (d *Driver) Busy(id string) []string {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	t := d.Agents[id]
	if t == nil {
		return nil
	}
	return t.Sess.Doing()
}

// Doing is Busy of a session.
func (s *Session) Doing() []string {
	var out []string
	switch {
	case s.Taken:
		return []string{"the terminal that has taken it over"}
	case !s.Running:
		return nil
	case len(s.Pending) > 0:
		for _, p := range s.Pending {
			_, loses := s.p.Waits(p)
			out = append(out, loses)
		}
	case s.Compacting:
		out = append(out, "the compaction of its conversation")
	case s.Turn:
		what := "the turn it is in"
		if s.Tool != "" {
			what += " (now: " + OneLine(s.Tool, 100) + ")"
		}
		out = append(out, what)
	case !s.Quiet():
		out = append(out, "a message it has not come to yet")
	}
	for _, b := range s.Background {
		out = append(out, "a background task: "+strings.TrimSpace(b.Kind+" "+b.Label))
	}
	return out
}

// Halt stops id's program with op ("park", "restart"). The caller holds id's
// write lock.
func (d *Driver) Halt(ctx context.Context, id, op string, force bool) error {
	gone := func() bool { return !holder.Held(d.Dir, id) }
	for try := 0; ; try++ {
		c, err := holder.Dial(d.Dir, id, 5*time.Second)
		if err != nil {
			if !gone() {
				return driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s's holder does not answer: %v", id, err)
			}
			return nil // nothing runs
		}
		st := c.Status()
		if st == nil || !d.ReadTo(ctx, id, st.Last) {
			c.Close()
			return driver.Errorf(http.StatusServiceUnavailable, "agent_not_read", "%s's journal is still being read: try again", id)
		}
		d.Mu.Lock()
		t := d.Agents[id]
		if t == nil {
			d.Mu.Unlock()
			c.Close()
			return driver.ErrNotFound(id)
		}
		doing, seq, taken := t.Sess.Doing(), t.Sess.Seq, t.Sess.Taken
		d.Mu.Unlock()
		if taken || len(doing) > 0 && !force {
			c.Close()
			if taken {
				return ErrTaken(id, "it is stopped")
			}
			return driver.Errorf(http.StatusConflict, CodeBusy, "the agent is busy: %s", strings.Join(doing, "; "))
		}
		err = c.Halt(op, seq, force)
		if errors.Is(err, holder.ErrUnsupported) {
			// A holder of an earlier comebye cannot check and stop in one
			// step: the check is just before.
			if h, herr := holder.Dial(d.Dir, id, 5*time.Second); herr == nil {
				if now := h.Status(); now != nil && now.Last != seq && !force {
					err = holder.ErrMoved
				} else if op == "park" {
					err = h.Stop()
				} else {
					err = syscall.Kill(now.HolderPID, syscall.SIGTERM)
				}
				h.Close()
			} else {
				err = herr
			}
		}
		c.Close()
		if errors.Is(err, holder.ErrMoved) {
			if try < haltTries && ctx.Err() == nil {
				Sleep(ctx, 50*time.Millisecond)
				continue
			}
			return driver.Errorf(http.StatusConflict, CodeBusy, "the agent went on working meanwhile")
		}
		if err != nil {
			return driver.Errorf(http.StatusBadGateway, "holder", "%s was not stopped: %v", id, err)
		}
		return nil
	}
}

// WaitGone waits until id has no holder: its lock is let go only once the program
// has ended.
func (d *Driver) WaitGone(ctx context.Context, id string) bool {
	for deadline := time.Now().Add(20 * time.Second); holder.Held(d.Dir, id); Sleep(ctx, 50*time.Millisecond) {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
	}
	return true
}

// Hold takes id's write lock for a stop or a start: until the answer is
// called, messages to it wait with their senders.
func (d *Driver) Hold(id string) func() {
	unlock := d.lockSend(id)
	d.halts.Store(id, true)
	return func() { d.halts.Delete(id); unlock() }
}

// Halting reports whether id is being stopped or started (Hold).
func (d *Driver) Halting(id string) bool { _, ok := d.halts.Load(id); return ok }

// SetState writes the state id is to be in.
func (d *Driver) SetState(id, state string) error {
	return d.EditSpec(id, func(s *holder.Spec) bool {
		changed := s.State != state
		s.State = state
		return changed
	})
}

// Park stops id's program and keeps the agent: Resume brings it back under the
// same id, on the same session. It returns once the program has ended. Unless force,
// it refuses (CodeBusy) an agent that is doing anything.
func (d *Driver) Park(ctx context.Context, id string, force bool) error {
	if _, t := d.Lookup(id); t == nil {
		return driver.ErrNotFound(id)
	}
	defer d.Hold(id)()
	if d.Gated != nil && d.Gated(id) {
		// Which of its two sessions it goes on with is not settled.
		return driver.Errorf(http.StatusConflict, CodeBusy, "a fresh start of the agent is still being finished")
	}
	if err := d.Halt(ctx, id, "park", force); err != nil {
		return err
	}
	// Written before the wait: what has no holder now gets none meanwhile.
	if err := d.SetState(id, holder.StateParked); err != nil {
		return err
	}
	if !d.WaitGone(ctx, id) {
		// Not parked: once that holder does end, the agent comes back.
		_ = d.SetState(id, holder.StateRun)
		return driver.Errorf(http.StatusGatewayTimeout, "still_running", "%s's holder did not end", id)
	}
	// The holder's own last word may have been another state (it was asked by
	// an earlier comebye's op, or the program ended by itself).
	if err := d.SetState(id, holder.StateParked); err != nil {
		return err
	}
	d.scan(context.Background())
	return nil
}

// Parked reports whether id is an agent of this driver that is parked.
func (d *Driver) Parked(id string) bool {
	if !holder.ValidID(id) {
		return false
	}
	s, err := holder.ReadSpec(d.Dir, id)
	return err == nil && s.Labels[LabelDriver] == d.P.Label() && s.State == holder.StateParked
}

// Kept reports whether id can be resumed: its spec and journal are here, and
// nothing runs it. An agent an earlier comebye stopped is stopped, not parked.
func (d *Driver) Kept(id string) bool {
	if !holder.ValidID(id) {
		return false
	}
	s, err := holder.ReadSpec(d.Dir, id)
	return err == nil && s.Labels[LabelDriver] == d.P.Label() && s.State != holder.StateRun && !holder.Held(d.Dir, id)
}

// ToRun reports whether id is to run: the holders' service keeps a program for
// it, whether or not one is up this moment.
func (d *Driver) ToRun(id string) bool {
	if !holder.ValidID(id) {
		return false
	}
	s, err := holder.ReadSpec(d.Dir, id)
	return err == nil && s.Labels[LabelDriver] == d.P.Label() && s.State == holder.StateRun
}

// Repark puts an agent whose start was left halfway where it was: parked.
func (d *Driver) Repark(id string) error { return d.reparked(id) }

// CutOf is where a turn of id was cut off, as its journal says, nil when none
// was: also of an agent that is parked or went on elsewhere.
func (d *Driver) CutOf(id string) *agent.Cut {
	evs, _, _, err := holder.ReadJournal(holder.JournalPath(d.Dir, id), 0)
	if err != nil {
		return nil
	}
	s := NewSession(d.P)
	for _, e := range evs {
		s.Apply(e)
	}
	return s.Cut
}

// Took reports whether the program took message msg (text) while id ran here:
// what its session says, also once the agent is parked or went on elsewhere.
func (d *Driver) Took(id, msg, text string) (bool, error) {
	m, sent := d.message(id, msg)
	if m.Taken {
		return true, nil
	}
	s, err := holder.ReadSpec(d.Dir, id)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !sent { // not followed any more: what its journal says
		if evs, first, _, jerr := holder.ReadJournal(holder.JournalPath(d.Dir, id), 0); jerr == nil {
			j := NewSession(d.P)
			d.readAll(id, evs, first, j.Apply, func(f func(*Session)) { f(&j) })
			if m.SentMsg = j.Msgs[msg]; m.Taken {
				return true, nil
			}
		}
	}
	return d.P.Arrived(s, msg, text, m.SentMsg)
}

// Forget stops id for good where it is: a parked agent that goes on elsewhere
// (herdr has it now) or never came up. It waits for its program to end.
func (d *Driver) Forget(id string) {
	if c, err := holder.Dial(d.Dir, id, 2*time.Second); err == nil {
		_ = c.Stop()
		c.Close()
	}
	if err := d.SetState(id, holder.StateStopped); err != nil {
		d.Log("%s: %v", id, err)
	}
	if !d.WaitGone(context.Background(), id) {
		d.Log("%s: its holder did not end", id)
	}
	d.scan(context.Background())
}

// reparked puts an agent that did not come back where it was: parked, with
// nothing running.
func (d *Driver) reparked(id string) error {
	if c, err := holder.Dial(d.Dir, id, 2*time.Second); err == nil {
		_ = c.Stop()
		c.Close()
	}
	if err := d.SetState(id, holder.StateParked); err != nil {
		return err
	}
	d.WaitGone(context.Background(), id)
	err := d.SetState(id, holder.StateParked)
	d.scan(context.Background())
	return err
}

// journalEnd is the number of id's newest event.
func journalEnd(dir, id string) uint64 {
	evs, _, _, err := holder.ReadJournal(holder.JournalPath(dir, id), 0)
	if err != nil || len(evs) == 0 {
		return 0
	}
	return evs[len(evs)-1].Seq
}

// Restart stops id's program and has it started again, on the same session and
// under the same id, and waits until it is up. Unless force, it refuses
// (CodeBusy) an agent that is doing anything. One whose program had ended is
// started.
func (d *Driver) Restart(ctx context.Context, id string, force bool) (agent.AgentInfo, error) {
	if _, t := d.Lookup(id); t == nil {
		return agent.AgentInfo{}, driver.ErrNotFound(id)
	}
	if err := d.Ready(ctx); err != nil {
		return agent.AgentInfo{}, err
	}
	defer d.Hold(id)()
	last := d.Seq(id)
	if err := d.Halt(ctx, id, "restart", force); err != nil {
		return agent.AgentInfo{}, err
	}
	// Exited: nothing would start it.
	if s, err := holder.ReadSpec(d.Dir, id); err == nil && s.State != holder.StateRun {
		if err := d.SetState(id, holder.StateRun); err != nil {
			return agent.AgentInfo{}, err
		}
	}
	d.Mu.Lock()
	if t := d.Agents[id]; t != nil {
		t.Refused = ""
	}
	d.Mu.Unlock()
	if err := d.Up(ctx, id, last); err != nil {
		d.Changed()
		return agent.AgentInfo{}, err
	}
	d.Changed()
	return d.Get(ctx, id)
}

// Up waits until id's program, started since event last, runs and answers: it
// says nothing by itself, and one that cannot resume its session quits. The
// caller holds id's write lock, so the question goes in before any message.
func (d *Driver) Up(ctx context.Context, id string, last uint64) error {
	deadline := time.Now().Add(UpWait)
	asked, answerBy := "", time.Time{}
	for {
		d.Mu.Lock()
		t := d.Agents[id]
		var s Session
		if t != nil {
			s = t.Sess
		}
		d.Mu.Unlock()
		started := t != nil && s.StartSeq > last
		switch {
		case started && s.Ended != "":
			return driver.Errorf(http.StatusBadGateway, CodeNotBack, "%s did not go on with its session: it %s", d.P.Kind(), s.Ended)
		case asked != "" && s.Replied == asked:
			return nil
		case ctx.Err() != nil || time.Now().After(deadline) || asked != "" && time.Now().After(answerBy):
			return driver.Errorf(http.StatusGatewayTimeout, CodeNotBack, "%s did not come back in time (see %s.log in %s)", d.P.Kind(), id, d.Dir)
		case started && s.Running && asked == "":
			// "starting" while a newer copy is tried.
			c, err := holder.Dial(d.Dir, id, 5*time.Second)
			if err != nil {
				break
			}
			if st := c.Status(); st != nil && st.State == "running" {
				rid := NewRequestID()
				if _, err := WriteLine(c, id, d.P.Probe(rid)); err == nil {
					asked, answerBy = rid, time.Now().Add(AnswerWait)
				}
			}
			c.Close()
		}
		Sleep(ctx, 30*time.Millisecond)
	}
}

// StartedSince reports whether id's program was started after its cut.
func (d *Driver) StartedSince(id string, cut uint64) bool {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	t := d.Agents[id]
	return t != nil && t.Sess.Running && t.Sess.StartSeq > cut
}

// Resume starts the parked agent id again and waits until its program is up.
// One that does not come back stays parked.
func (d *Driver) Resume(ctx context.Context, id string) (agent.AgentInfo, error) {
	s, err := holder.ReadSpec(d.Dir, id)
	if err != nil || s.Labels[LabelDriver] != d.P.Label() {
		return agent.AgentInfo{}, driver.ErrNotFound(id)
	}
	if s.State == holder.StateRun || holder.Held(d.Dir, id) {
		return agent.AgentInfo{}, driver.Errorf(http.StatusConflict, CodeNotParked, "%s is not parked", id)
	}
	if err := d.Ready(ctx); err != nil {
		return agent.AgentInfo{}, err
	}
	if n := s.Labels[LabelName]; n != "" {
		if _, t := d.Lookup(n); t != nil {
			return agent.AgentInfo{}, driver.Errorf(http.StatusConflict, "agent_name_taken", "an agent named %s is already running", n)
		}
	}
	defer d.Hold(id)()
	last := journalEnd(d.Dir, id)
	if err := d.SetState(id, holder.StateRun); err != nil {
		return agent.AgentInfo{}, err
	}
	d.scan(context.Background())
	if err := d.Up(ctx, id, last); err != nil {
		if perr := d.reparked(id); perr != nil {
			d.Log("%s: %v", id, perr)
		}
		return agent.AgentInfo{}, err
	}
	d.Changed()
	return d.Get(ctx, id)
}
