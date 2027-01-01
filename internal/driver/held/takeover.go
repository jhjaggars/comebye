package held

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Taking an agent over from a terminal (comebye attach; docs/agents.md,
// "Taking over from a terminal"). It is a switch: the holder's program stops
// between two turns, the terminal runs the program's normal interface on the
// same session, with the same arguments and environment, and when it ends the
// holder resumes the session (holder/term.go has who holds the agent).
//
// The session may change under it (claude's /clear, pi's /new). The program in
// the terminal tells a hook of comebye's, and SetSession writes the new id into
// the spec at once: whatever happens to the terminal afterwards, the holder
// comes back on the session the user left.

// LabelEarlier is the sessions the agent had before this one, oldest first
// (a message it took before a /clear is in that one's file).
const LabelEarlier = "earlier_sessions"

// maxEarlier is how many of them are kept.
const maxEarlier = 20

// CodeTaken refuses what needs the holder's program while a terminal has it.
const CodeTaken = "taken_over"

// ErrTaken refuses something the agent target cannot do while a terminal has
// it; what says so ("it cannot be parked").
func ErrTaken(target, what string) *driver.Error {
	return driver.Errorf(http.StatusConflict, CodeTaken, "%s is taken over in a terminal (comebye attach), so %s there: comebye has it back when that terminal is done", target, what)
}

// IsTaken reports whether a terminal has id now.
func (d *Driver) IsTaken(id string) bool {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	t := d.Agents[id]
	return t != nil && t.Sess.Taken
}

// SetSession records that id's program, in a terminal, is on session sid now;
// more, when set, changes what else of the spec goes with it.
func SetSession(dir, id, sid string, more func(*holder.Spec)) error {
	if !holder.TermHeld(dir, id) {
		return errors.New("no terminal has this agent")
	}
	s, err := holder.ReadSpec(dir, id)
	if err != nil {
		return err
	}
	p := ProtoOf(s)
	switch {
	case p == nil || !p.ValidSession(sid):
		return errors.New("not a session id")
	case s.Labels[LabelSession] == sid && more == nil:
		return nil
	case s.Labels[LabelSession] != sid:
		if err := ToSession(p, &s, sid); err != nil {
			return err
		}
	}
	if more != nil {
		more(&s)
	}
	return holder.WriteSpec(dir, s)
}

// Quiet reports that the program is between turns with nothing left to do: no
// turn runs, it waits on no answer, and it has taken every message sent to it.
func (s *Session) Quiet() bool {
	if !s.Running || s.Turn || s.Compacting || len(s.Pending) > 0 {
		return false
	}
	for _, m := range s.Msgs {
		if s.has(m, s.p.Again()) {
			return false
		}
	}
	return true
}

// Take is one taking over of an agent: Wait for its turn to end and
// stop it. The caller holds the agent's terminal lock (holder.LockTerm).
type Take struct {
	Dir, ID string
	// Now interrupts the turn instead of waiting for it.
	Now bool
	// OnWait is told what it waits for, when that changes ("" when it
	// works).
	OnWait func(note string)
	// OK, when set, is asked before the agent is stopped, with its running
	// background tasks: they end with the holder's program. Not asked when
	// there are none.
	OK func(tasks []agent.BackgroundTask) bool
}

// ErrDeclined: OK said no.
var ErrDeclined = errors.New("not taken over")

// Do waits and stops the agent; env is what it ran in, and program the copy
// its holder will start it on again, where that is another one (TerminalArgv).
func (t Take) Do(ctx context.Context) (env []string, program string, err error) {
	spec, err := holder.ReadSpec(t.Dir, t.ID)
	if err != nil {
		return nil, "", err
	}
	p := ProtoOf(spec)
	if p == nil {
		return nil, "", errors.New("the agent is not one this comebye started")
	}
	s := NewSession(p)
	note, asked := "\x00", ""
	interrupted, at := -1, time.Time{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		c, err := holder.Dial(t.Dir, t.ID, 5*time.Second)
		if err != nil {
			return nil, "", err
		}
		if err := c.Read(s.Seq, false, func(a holder.Answer) error {
			if a.Gap != nil {
				s.Gap()
				s.restore((&Driver{Dir: t.Dir, P: p}).readAsks(t.ID), a.Gap.To)
				s.Seq = a.Gap.To
			} else if a.Ev != nil {
				s.Apply(*a.Ev)
			}
			return nil
		}); err != nil {
			c.Close()
			return nil, "", err
		}
		s.expire(time.Now())
		switch {
		case !s.Running && s.Ended != "":
			c.Close()
			return nil, "", errors.New(p.Kind() + " has ended: " + s.Ended)
		case s.Quiet() || t.Now && s.Running && !s.Turn && !s.Compacting:
			// With Now, what waits in the program's queue goes back to comebye,
			// which sends it after the hand-back.
			if tasks := taskNames(s.Background); tasks != "" && tasks != asked && t.OK != nil {
				if !t.OK(s.Background) {
					c.Close()
					return nil, "", ErrDeclined
				}
				asked = tasks
				c.Close()
				continue // it may have gone on meanwhile
			}
			env, program, err = c.Take(s.Seq)
			if !errors.Is(err, holder.ErrMoved) {
				c.Close()
				return env, program, err
			}
		case t.Now && s.Running && (interrupted != s.Results || time.Since(at) > confirmWait):
			interrupted, at = s.Results, time.Now()
			for _, line := range p.Stop(&s) {
				if _, err := c.SendLine(line); err != nil {
					c.Close()
					return nil, "", err
				}
			}
		}
		c.Close()
		if n := s.Note(); n != note && !s.Quiet() && t.OnWait != nil {
			note = n
			t.OnWait(n)
		}
		Sleep(ctx, 150*time.Millisecond)
	}
}

func taskNames(ts []agent.BackgroundTask) string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Kind+" "+t.Label+" "+t.Since)
	}
	return strings.Join(out, "\n")
}
