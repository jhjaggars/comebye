package claude

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Parking, resuming and restarting a streamed claude (docs/agents.md, "Parking
// and restarting a streamed agent"). Each stops claude and starts it again on
// its own session under the same id: the spec, the journal and the requests
// file stay, and only the spec's state says whether the agent is wanted.
//
//	Park     the holder stops claude and writes "parked": nothing starts it,
//	         the holders' service of the next boot included
//	Resume   the state is "run" again, and the holders' service starts it
//	Restart  the holder stops claude and ends with the state still "run", so
//	         the holders' service starts both again whatever becomes of comebye
//
// A holder decides for itself that nothing has happened since the look the
// stop rests on (holder's park and restart), as it does for a terminal, so a
// turn that starts meanwhile is not cut off. A come-back takes the pinned
// claude (move.go).

// Codes of the refusals.
const (
	CodeBusy      = "agent_working"
	CodeNotParked = "not_parked"
	CodeNotBack   = "did_not_come_back"
)

const (
	// haltTries is how often a stop looks again when the agent has moved on.
	haltTries = 5
	// upWait is how long claude has to come back: longer than a newer copy
	// is tried (holder.TrialWait), since the older one starts after it.
	upWait = 4 * time.Minute
	// answerWait is how long a claude that runs has to answer.
	answerWait = 45 * time.Second
)

// Busy is what id is doing that a stop would lose, one line each; nil when it
// is between turns with nothing running and every message taken.
func (d *Driver) Busy(id string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.agents[id]
	if t == nil {
		return nil
	}
	return t.sess.Doing()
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
			if p.Tool.ToolName == AskTool {
				out = append(out, "a question it waits on you for")
			} else {
				out = append(out, "a permission it waits on you for: "+oneLine(toolLine(p.Tool.ToolName, p.Tool.Input), 100))
			}
		}
	case s.Compacting:
		out = append(out, "the compaction of its conversation")
	case s.turn:
		what := "the turn it is in"
		if s.tool != "" {
			what += " (now: " + oneLine(s.tool, 100) + ")"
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

// halt stops id's claude with op ("park", "restart"). The caller holds id's
// write lock.
func (d *Driver) halt(ctx context.Context, id, op string, force bool) error {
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
		if st == nil || !d.readTo(ctx, id, st.Last) {
			c.Close()
			return driver.Errorf(http.StatusServiceUnavailable, "agent_not_read", "%s's journal is still being read: try again", id)
		}
		d.mu.Lock()
		t := d.agents[id]
		if t == nil {
			d.mu.Unlock()
			c.Close()
			return driver.ErrNotFound(id)
		}
		doing, seq, taken := t.sess.Doing(), t.sess.Seq, t.sess.Taken
		d.mu.Unlock()
		if taken || len(doing) > 0 && !force {
			c.Close()
			if taken {
				return errTaken(id, "it is stopped")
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
				sleepCtx(ctx, 50*time.Millisecond)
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

// waitGone waits until id has no holder: its lock is let go only once claude
// has ended.
func (d *Driver) waitGone(ctx context.Context, id string) bool {
	for deadline := time.Now().Add(20 * time.Second); holder.Held(d.Dir, id); sleepCtx(ctx, 50*time.Millisecond) {
		if time.Now().After(deadline) || ctx.Err() != nil {
			return false
		}
	}
	return true
}

// hold takes id's write lock for a stop or a start: until the answer is
// called, messages to it wait with their senders.
func (d *Driver) hold(id string) func() {
	unlock := d.lockSend(id)
	d.halts.Store(id, true)
	return func() { d.halts.Delete(id); unlock() }
}

func (d *Driver) halting(id string) bool { _, ok := d.halts.Load(id); return ok }

func (d *Driver) setState(id, state string) error {
	return d.editSpec(id, func(s *holder.Spec) bool {
		changed := s.State != state
		s.State = state
		return changed
	})
}

// Park stops id's claude and keeps the agent: Resume brings it back under the
// same id, on the same session. It returns once claude has ended. Unless force,
// it refuses (CodeBusy) an agent that is doing anything.
func (d *Driver) Park(ctx context.Context, id string, force bool) error {
	if _, t := d.lookup(id); t == nil {
		return driver.ErrNotFound(id)
	}
	defer d.hold(id)()
	if s, err := holder.ReadSpec(d.Dir, id); err == nil {
		if c, ok := clearingOf(s); ok && !c.back {
			// Which of its two sessions it goes on with is not settled.
			return driver.Errorf(http.StatusConflict, CodeBusy, "a fresh start of the agent is still being finished")
		}
	}
	if err := d.halt(ctx, id, "park", force); err != nil {
		return err
	}
	// Written before the wait: what has no holder now gets none meanwhile.
	if err := d.setState(id, holder.StateParked); err != nil {
		return err
	}
	if !d.waitGone(ctx, id) {
		// Not parked: once that holder does end, the agent comes back.
		_ = d.setState(id, holder.StateRun)
		return driver.Errorf(http.StatusGatewayTimeout, "still_running", "%s's holder did not end", id)
	}
	// The holder's own last word may have been another state (it was asked by
	// an earlier comebye's op, or claude ended by itself).
	if err := d.setState(id, holder.StateParked); err != nil {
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
	return err == nil && s.Labels[LabelDriver] == DriverLabel && s.State == holder.StateParked
}

// Kept reports whether id can be resumed: its spec and journal are here, and
// nothing runs it. An agent an earlier comebye stopped is stopped, not parked.
func (d *Driver) Kept(id string) bool {
	if !holder.ValidID(id) {
		return false
	}
	s, err := holder.ReadSpec(d.Dir, id)
	return err == nil && s.Labels[LabelDriver] == DriverLabel && s.State != holder.StateRun && !holder.Held(d.Dir, id)
}

// ToRun reports whether id is to run: the holders' service keeps a claude for
// it, whether or not one is up this moment.
func (d *Driver) ToRun(id string) bool {
	if !holder.ValidID(id) {
		return false
	}
	s, err := holder.ReadSpec(d.Dir, id)
	return err == nil && s.Labels[LabelDriver] == DriverLabel && s.State == holder.StateRun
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
	var s Session
	for _, e := range evs {
		s.Apply(e)
	}
	return s.Cut
}

// Took reports whether claude took message msg while id ran here: what its
// session file says, also once the agent is parked or went on elsewhere.
func (d *Driver) Took(id, msg string) (bool, error) {
	if m, _ := d.message(id, msg); m.taken {
		return true, nil
	}
	s, err := holder.ReadSpec(d.Dir, id)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	a := agent.AgentInfo{Agent: Kind, PaneID: id, CWD: s.Dir, AgentSession: &agent.AgentSessionInfo{Agent: Kind, Kind: "id", Value: s.Labels[LabelSession]}}
	return d.inSessions(a, strings.Fields(s.Labels[LabelEarlier]), msg)
}

// Forget stops id for good where it is: a parked agent that goes on elsewhere
// (herdr has it now) or never came up. It waits for its claude to end.
func (d *Driver) Forget(id string) {
	if c, err := holder.Dial(d.Dir, id, 2*time.Second); err == nil {
		_ = c.Stop()
		c.Close()
	}
	if err := d.setState(id, holder.StateStopped); err != nil {
		d.logf("claude %s: %v", id, err)
	}
	if !d.waitGone(context.Background(), id) {
		d.logf("claude %s: its holder did not end", id)
	}
	d.scan(context.Background())
}

// ready refuses a start that cannot work, before anything is stopped for it.
func (d *Driver) ready(ctx context.Context) error {
	bin := d.bin()
	if bin == "" {
		return driver.Errorf(http.StatusServiceUnavailable, "claude_not_installed",
			"comebye's own claude %s is not installed on this host: turn the claude_stream setting off and on again, or run comebye claude install", Version)
	}
	if !holder.DaemonRunning(d.Dir) {
		return driver.Errorf(http.StatusServiceUnavailable, "holders_not_running",
			"the holders' service is not running on this host (systemctl --user start comebye-agents)")
	}
	return d.CheckSignIn(ctx, bin, append(Env(), d.Env...))
}

// Ready is ready, for a caller that stops something else first.
func (d *Driver) Ready(ctx context.Context) error { return d.ready(ctx) }

// Resume starts the parked agent id again and waits until its claude is up.
// One that does not come back stays parked.
func (d *Driver) Resume(ctx context.Context, id string) (agent.AgentInfo, error) {
	s, err := holder.ReadSpec(d.Dir, id)
	if err != nil || s.Labels[LabelDriver] != DriverLabel {
		return agent.AgentInfo{}, driver.ErrNotFound(id)
	}
	if s.State == holder.StateRun || holder.Held(d.Dir, id) {
		return agent.AgentInfo{}, driver.Errorf(http.StatusConflict, CodeNotParked, "%s is not parked", id)
	}
	if err := d.ready(ctx); err != nil {
		return agent.AgentInfo{}, err
	}
	if n := s.Labels[LabelName]; n != "" {
		if _, t := d.lookup(n); t != nil {
			return agent.AgentInfo{}, driver.Errorf(http.StatusConflict, "agent_name_taken", "an agent named %s is already running", n)
		}
	}
	defer d.hold(id)()
	last := journalEnd(d.Dir, id)
	if err := d.setState(id, holder.StateRun); err != nil {
		return agent.AgentInfo{}, err
	}
	d.scan(context.Background())
	if err := d.up(ctx, id, last); err != nil {
		if perr := d.reparked(id); perr != nil {
			d.logf("claude %s: %v", id, perr)
		}
		return agent.AgentInfo{}, err
	}
	d.changed()
	return d.Get(ctx, id)
}

// reparked puts an agent that did not come back where it was: parked, with
// nothing running.
func (d *Driver) reparked(id string) error {
	if c, err := holder.Dial(d.Dir, id, 2*time.Second); err == nil {
		_ = c.Stop()
		c.Close()
	}
	if err := d.setState(id, holder.StateParked); err != nil {
		return err
	}
	d.waitGone(context.Background(), id)
	err := d.setState(id, holder.StateParked)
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

// Restart stops id's claude and has it started again, on the same session and
// under the same id, and waits until it is up. Unless force, it refuses
// (CodeBusy) an agent that is doing anything. One whose claude had ended is
// started.
func (d *Driver) Restart(ctx context.Context, id string, force bool) (agent.AgentInfo, error) {
	if _, t := d.lookup(id); t == nil {
		return agent.AgentInfo{}, driver.ErrNotFound(id)
	}
	if err := d.ready(ctx); err != nil {
		return agent.AgentInfo{}, err
	}
	defer d.hold(id)()
	last := d.seq(id)
	if err := d.halt(ctx, id, "restart", force); err != nil {
		return agent.AgentInfo{}, err
	}
	// Exited: nothing would start it.
	if s, err := holder.ReadSpec(d.Dir, id); err == nil && s.State != holder.StateRun {
		if err := d.setState(id, holder.StateRun); err != nil {
			return agent.AgentInfo{}, err
		}
	}
	d.mu.Lock()
	if t := d.agents[id]; t != nil {
		t.refused = ""
	}
	d.mu.Unlock()
	if err := d.up(ctx, id, last); err != nil {
		d.changed()
		return agent.AgentInfo{}, err
	}
	d.changed()
	return d.Get(ctx, id)
}

// up waits until id's claude, started since event last, runs and answers: it
// says nothing by itself, and one that cannot resume its session quits. The
// caller holds id's write lock, so the question goes in before any message.
func (d *Driver) up(ctx context.Context, id string, last uint64) error {
	deadline := time.Now().Add(upWait)
	asked, answerBy := "", time.Time{}
	for {
		d.mu.Lock()
		t := d.agents[id]
		var s Session
		if t != nil {
			s = t.sess
		}
		d.mu.Unlock()
		started := t != nil && s.startSeq > last
		switch {
		case started && s.Ended != "":
			return driver.Errorf(http.StatusBadGateway, CodeNotBack, "claude did not go on with its session: it %s", s.Ended)
		case asked != "" && s.replied == asked:
			return nil
		case ctx.Err() != nil || time.Now().After(deadline) || asked != "" && time.Now().After(answerBy):
			return driver.Errorf(http.StatusGatewayTimeout, CodeNotBack, "claude did not come back in time (see %s.log in %s)", id, d.Dir)
		case started && s.Running && asked == "":
			// "starting" while a newer copy is tried.
			c, err := holder.Dial(d.Dir, id, 5*time.Second)
			if err != nil {
				break
			}
			if st := c.Status(); st != nil && st.State == "running" {
				rid := NewRequestID()
				if _, err := writeLine(c, id, ControlLine(rid, "interrupt")); err == nil {
					asked, answerBy = rid, time.Now().Add(answerWait)
				}
			}
			c.Close()
		}
		sleepCtx(ctx, 30*time.Millisecond)
	}
}

// CallerArgs are the arguments the agent id was started with: its command
// without the stream's and the session's. ok is false when it has no spec.
func (d *Driver) CallerArgs(id string) (args []string, ok bool) {
	s, err := holder.ReadSpec(d.Dir, id)
	if err != nil {
		return nil, false
	}
	n := 1 + len(StartArgs())
	if len(s.Argv) < n+2 || !slices.Equal(s.Argv[1:n], StartArgs()) {
		return nil, false
	}
	return slices.Clone(s.Argv[n+2:]), true
}

// RunsWith is the session the agent id is on and the arguments it is started
// with, as its spec says them now.
func (d *Driver) RunsWith(id string) (session string, args []string, ok bool) {
	s, err := holder.ReadSpec(d.Dir, id)
	if err != nil {
		return "", nil, false
	}
	args, ok = d.CallerArgs(id)
	return s.Labels[LabelSession], args, ok
}

// SignedInSince reports whether claude's sign-in changed after t, by the time
// its credentials file was written; known is false where it keeps none
// (macOS has them in the keychain).
func (d *Driver) SignedInSince(t time.Time) (since, known bool) {
	return credentialsAfter(append(Env(), d.Env...), t)
}

func credentialsAfter(env []string, t time.Time) (after, known bool) {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	home, _ := os.UserHomeDir()
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "HOME="); ok {
			home = v
		} else if v, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok {
			dir = v
		}
	}
	if dir == "" {
		dir = filepath.Join(home, ".claude")
	}
	fi, err := os.Stat(filepath.Join(dir, ".credentials.json"))
	if err != nil {
		return false, false
	}
	return fi.ModTime().After(t), true
}

// StartedSince reports whether id's claude was started after its cut.
func (d *Driver) StartedSince(id string, cut uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.agents[id]
	return t != nil && t.sess.Running && t.sess.startSeq > cut
}
