package claude

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// A fresh start of a streamed claude (docs/coordinator-reset.md): /clear, sent
// as a message, makes the claude that runs leave its session for a new one and
// run the SessionStart hook there (source "clear"). No process ends and none
// starts, so there is never a second claude on either session, and the model
// and the permissions of the process stay.
//
// The spec says what is going on from before /clear is sent until the new
// session is known to be good (LabelClearing), so a comebye that stops in
// between finishes it, or goes back, when it is up again (Clearing, FinishClear).
// Until then no message is given to the agent: one would be lost with the
// session that is left.

// LabelClearing is the fresh start under way: the session it leaves, the id
// of the /clear message, and "back" once it is being undone.
const LabelClearing = "clearing"

type clearing struct {
	old, msg string
	back     bool
}

func clearingOf(s holder.Spec) (c clearing, ok bool) {
	f := strings.Fields(s.Labels[LabelClearing])
	if len(f) < 2 {
		return c, false
	}
	return clearing{f[0], f[1], len(f) > 2}, true
}

// CodeNotCleared: the fresh start did not work, and the agent goes on with the
// session it had.
const CodeNotCleared = "not_cleared"

// Cleared is what a fresh start did.
type Cleared struct{ Before, After string }

// editSpec changes id's spec on disk and the driver's copy; change says
// whether there is anything to write.
func (d *Driver) editSpec(id string, change func(*holder.Spec) bool) error {
	d.specMu.Lock()
	defer d.specMu.Unlock()
	s, err := holder.ReadSpec(d.Dir, id)
	if err == nil && change(&s) {
		err = holder.WriteSpec(d.Dir, s)
	}
	if err != nil {
		return driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
	}
	d.mu.Lock()
	if t := d.agents[id]; t != nil {
		t.spec = s
	}
	d.mu.Unlock()
	return nil
}

// toSession puts s on session sid, the one before it among the earlier ones.
func toSession(s *holder.Spec, sid string) error {
	old := s.Labels[LabelSession]
	argv := sessionArgv(s.Argv, sid, false)
	if argv == nil {
		return errors.New("the agent's command names no session")
	}
	earlier := slices.DeleteFunc(strings.Fields(s.Labels[LabelEarlier]), func(e string) bool { return e == sid || e == old })
	earlier = append(earlier, old)
	s.Labels[LabelEarlier] = strings.Join(earlier[max(0, len(earlier)-maxEarlier):], " ")
	s.Labels[LabelSession] = sid
	s.Argv, s.Resume = argv, sessionArgv(argv, sid, true)
	return nil
}

// follows makes id's spec say what its claude is by now: the session it is on
// (after a /clear, whoever sent it) and the model it was switched to. The spec
// is what it is started from again.
func (d *Driver) follows(id string) {
	d.mu.Lock()
	t := d.agents[id]
	if t == nil || t.replay || !t.sess.Running {
		d.mu.Unlock()
		return
	}
	sid, model := t.sess.onSession, ""
	if a := t.sess.modelAsk; a.done && a.err == "" {
		model = a.asked
	}
	c, isClearing := clearingOf(t.spec)
	if isClearing && c.back {
		sid = "" // it is being taken off that session
	}
	same := (sid == "" || sid == t.spec.Labels[LabelSession]) && (model == "" || modelArg(t.spec.Argv) == model)
	d.mu.Unlock()
	if same {
		return
	}
	err := d.editSpec(id, func(s *holder.Spec) bool {
		changed := false
		if c, ok := clearingOf(*s); sid != "" && sid != s.Labels[LabelSession] && !(ok && c.back) {
			if err := toSession(s, sid); err != nil {
				d.logf("claude %s: went to session %s: %v", id, sid, err)
			} else {
				changed = true
			}
		}
		if model != "" && modelArg(s.Argv) != model {
			s.Argv, s.Resume, changed = withModel(s.Argv, model), withModel(s.Resume, model), true
		}
		return changed
	})
	if err != nil {
		d.logf("claude %s: %v", id, err)
	}
	d.changed()
}

// Clear gives id a fresh start: a new session in the claude that runs. landed
// says whether the new session holds what it must (the digest); without it the
// agent goes back to the session it had, as it does when no new session shows
// up within wait. It refuses (CodeBusy) an agent that is doing anything.
func (d *Driver) Clear(ctx context.Context, id string, wait time.Duration, landed func(agent.AgentInfo) bool) (Cleared, error) {
	if _, t := d.lookup(id); t == nil {
		return Cleared{}, driver.ErrNotFound(id)
	}
	defer d.hold(id)()
	c, err := d.quiet(ctx, id, "its context is cleared")
	if err != nil {
		return Cleared{}, err
	}
	defer c.Close()
	msg := NewMessageID()
	busy := false
	if err := d.editSpec(id, func(s *holder.Spec) bool {
		if _, busy = clearingOf(*s); busy {
			return false
		}
		s.Labels[LabelClearing] = s.Labels[LabelSession] + " " + msg
		return true
	}); err != nil {
		return Cleared{}, err
	}
	if busy {
		return Cleared{}, driver.Errorf(http.StatusConflict, "reset_running", "a fresh start of %s is still being finished: try again in a moment", id)
	}
	if seq, err := writeLine(c, id, MessageLine(msg, "/clear")); err != nil {
		// Its holder journals a line before it writes it.
		sleepCtx(ctx, 300*time.Millisecond)
	} else {
		d.readTo(ctx, id, seq)
	}
	return d.settle(ctx, id, wait, landed)
}

// quiet reaches id's holder once its claude is between turns with nothing to
// do. what names what is refused otherwise. The caller holds id's write lock.
func (d *Driver) quiet(ctx context.Context, id, what string) (*holder.Conn, error) {
	if holder.TermHeld(d.Dir, id) {
		return nil, errTaken(id, what)
	}
	c, err := d.dialNext(ctx, id, comeBackWait)
	if err != nil {
		return nil, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s's holder does not answer: %v", id, err)
	}
	if st := c.Status(); st == nil || !d.readTo(ctx, id, st.Last) {
		c.Close()
		return nil, driver.Errorf(http.StatusServiceUnavailable, "agent_not_read", "%s's journal is still being read: try again", id)
	}
	s, _ := d.Session(id)
	switch doing := d.Busy(id); {
	case s.Taken:
		err = errTaken(id, what)
	case !s.Running:
		err = driver.Errorf(http.StatusConflict, "agent_not_running", "%s is not running", id)
	case len(doing) > 0:
		err = driver.Errorf(http.StatusConflict, CodeBusy, "the agent is busy: %s", strings.Join(doing, "; "))
	default:
		return c, nil
	}
	c.Close()
	return nil, err
}

// Clearing are the agents whose fresh start was begun and not finished: by a
// comebye that stopped, or whose way back did not work. One this comebye is
// at now is not among them.
func (d *Driver) Clearing() (ids []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, t := range d.agents {
		if _, ok := clearingOf(t.spec); ok && !d.halting(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// IsClearing reports whether a fresh start of id is under way.
func (d *Driver) IsClearing(id string) bool {
	_, clearing, _ := d.SessionNow(id)
	return clearing
}

// SessionNow is the session id is on and whether a fresh start of it is under
// way, from one read of its spec: once it is not, the session is the one the
// fresh start ended on.
func (d *Driver) SessionNow(id string) (session string, clearing, ok bool) {
	s, err := holder.ReadSpec(d.Dir, id)
	if err != nil {
		return "", false, false
	}
	_, clearing = clearingOf(s)
	return s.Labels[LabelSession], clearing, true
}

// caughtUp reports whether id's journal was read up to what its holder has.
func (d *Driver) caughtUp(ctx context.Context, id string) bool {
	c, err := holder.Dial(d.Dir, id, 2*time.Second)
	if err != nil {
		return false
	}
	defer c.Close()
	st := c.Status()
	return st != nil && d.readTo(ctx, id, st.Last)
}

// startedOn is the session in the command id's claude was started with, ""
// when none runs. The stream does not tell: a claude says nothing until its
// first turn.
func (d *Driver) startedOn(id string) string {
	c, err := holder.Dial(d.Dir, id, 2*time.Second)
	if err != nil {
		return ""
	}
	defer c.Close()
	st := c.Status()
	if st == nil || st.State != "running" {
		return ""
	}
	for i := 0; i+1 < len(st.Argv); i++ {
		if st.Argv[i] == "--session-id" || st.Argv[i] == "--resume" {
			return st.Argv[i+1]
		}
	}
	return ""
}

// FinishClear finishes the fresh start of id that Clear began, or undoes it.
func (d *Driver) FinishClear(ctx context.Context, id string, wait time.Duration, landed func(agent.AgentInfo) bool) (Cleared, error) {
	defer d.hold(id)()
	return d.settle(ctx, id, wait, landed)
}

// settle waits for the new session and what it must hold. The caller holds
// id's write lock.
func (d *Driver) settle(ctx context.Context, id string, wait time.Duration, landed func(agent.AgentInfo) bool) (Cleared, error) {
	deadline, read := time.Now().Add(wait), false
	over := func() error {
		return d.editSpec(id, func(s *holder.Spec) bool {
			_, ok := s.Labels[LabelClearing]
			delete(s.Labels, LabelClearing)
			return ok
		})
	}
	for ; ; sleepCtx(ctx, 30*time.Millisecond) {
		s, err := holder.ReadSpec(d.Dir, id)
		if err != nil {
			return Cleared{}, driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
		}
		c, ok := clearingOf(s)
		if !ok {
			return Cleared{}, driver.Errorf(http.StatusConflict, CodeNotCleared, "no fresh start of %s is under way", id)
		}
		d.mu.Lock()
		t := d.agents[id]
		if t == nil {
			d.mu.Unlock()
			return Cleared{}, driver.ErrNotFound(id)
		}
		m, sent := t.sess.msgs[c.msg]
		run, running, busy, taken := t.sess.run, t.sess.Running, t.sess.busy(), t.sess.Taken
		ended, on, now := t.sess.Ended != "" && !t.sess.Running, t.sess.onSession, t.info(id)
		d.mu.Unlock()
		out := Cleared{c.old, s.Labels[LabelSession]}
		as := *now.AgentSession
		as.Value, now.AgentSession = out.After, &as
		late := time.Now().After(deadline) || ctx.Err() != nil
		switch {
		case taken:
			// The user has it, on whichever session: theirs to go on with.
			if err := over(); err != nil {
				return out, err
			}
			if !c.back && out.After != c.old && landed(now) {
				return out, nil
			}
			return out, errTaken(id, "its fresh start was left as it is")
		case c.back && !holder.TermHeld(d.Dir, id):
			return Cleared{}, d.goBack(ctx, id, c, "the new session was not good")
		case c.back:
			// A terminal is about to have it: seen above once it does.
			if late {
				return out, errNotYet(id, "a terminal is taking the agent over")
			}
		case out.After == c.old && on != "" && on != c.old && running:
			d.follows(id) // it is written down now
		case out.After != c.old && running && !busy && landed(now):
			return out, over()
		case out.After == c.old && running && !busy && (!sent || m.run != run || m.taken):
			if !read { // what this says may be behind
				if read = d.caughtUp(ctx, id); !read && late {
					return out, errNotYet(id, "its journal is still being read")
				}
				continue
			}
			// /clear never got there, was lost with the claude it was sent to,
			// or did nothing: this claude is on the session it had.
			why := "claude did not take /clear"
			if m.run != run {
				why = "/clear did not reach claude"
			}
			if err := over(); err != nil {
				return out, err
			}
			return out, driver.Errorf(http.StatusBadGateway, CodeNotCleared, "%s: the agent goes on with the session it had", why)
		case (ended || late) && holder.TermHeld(d.Dir, id):
			if late {
				return out, errNotYet(id, "a terminal is taking the agent over")
			}
		case ended || late:
			why := "no new session showed up in time"
			switch {
			case ended:
				why = "claude ended"
			case out.After != c.old:
				why = "the new session did not get what it must start with"
			}
			return out, d.goBack(ctx, id, c, why)
		}
	}
}

// errNotYet leaves a fresh start to be finished later (Clearing).
func errNotYet(id, why string) error {
	return driver.Errorf(http.StatusBadGateway, CodeNotBack, "how the fresh start of %s ended is not known yet (%s): comebye looks again", id, why)
}

// goBack puts id on the session it had before a fresh start, and always
// answers an error: that it did, or that it could not. The claude on the new
// session ends first (the holder starts the next one only then).
func (d *Driver) goBack(ctx context.Context, id string, c clearing, why string) error {
	last := d.seq(id)
	if err := d.editSpec(id, func(s *holder.Spec) bool {
		if left := s.Labels[LabelSession]; left != c.old {
			if err := toSession(s, c.old); err != nil {
				return false
			}
			// Nothing was said in it.
			s.Labels[LabelEarlier] = strings.Join(slices.DeleteFunc(strings.Fields(s.Labels[LabelEarlier]), func(e string) bool { return e == left }), " ")
		}
		s.Labels[LabelClearing] = c.old + " " + c.msg + " back"
		return true
	}); err != nil {
		return err
	}
	started := d.startedOn(id)
	d.mu.Lock()
	t := d.agents[id]
	// Started again since /clear was sent, and on the session it had: a
	// comebye stopped after it had done that.
	back := started == c.old && t != nil && t.sess.Running && t.sess.msgs[c.msg].run != t.sess.run && (t.sess.onSession == "" || t.sess.onSession == c.old)
	d.mu.Unlock()
	if !back {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upWait)
		defer cancel()
		if s, _ := d.Session(id); !s.Running && s.Ended != "" {
			d.waitGone(ctx, id) // claude ended, and its holder is about to
		}
		err := d.halt(ctx, id, "restart", true)
		if err == nil {
			err = d.setState(id, holder.StateRun)
		}
		if err == nil {
			err = d.up(ctx, id, last)
		}
		if err != nil {
			return driver.Errorf(http.StatusBadGateway, CodeNotBack, "the fresh start did not work (%s), and the agent is not back on the session it had yet (%v): comebye tries again", why, err)
		}
	}
	if err := d.editSpec(id, func(s *holder.Spec) bool { delete(s.Labels, LabelClearing); return true }); err != nil {
		return err
	}
	d.changed()
	return driver.Errorf(http.StatusBadGateway, CodeNotCleared, "the fresh start did not work (%s): the agent is back on the session it had", why)
}

// ---- the model ----

// modelAsk is the newest set_model of the claude that runs, and its answer.
type modelAsk struct {
	id, asked string
	done      bool
	got, err  string // the model claude says it runs on now, or why not
	unknown   bool   // it does not know the model
}

// answered reads claude's answer to set_model.
func (a *modelAsk) answered(resp json.RawMessage) {
	var r struct {
		Subtype   string `json:"subtype"`
		Error     string `json:"error"`
		ErrorCode string `json:"error_code"`
		Response  struct {
			Model string `json:"model"`
		} `json:"response"`
	}
	_ = json.Unmarshal(resp, &r)
	a.done, a.got = true, r.Response.Model
	if r.Subtype != "success" {
		a.err, a.unknown = orText(r.Error, "claude refused it"), r.ErrorCode == "not_found"
	}
}

func orText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// modelArg is the model argv names, "" for none.
func modelArg(argv []string) (model string) {
	for i, a := range argv {
		if v, ok := strings.CutPrefix(a, "--model="); ok {
			model = v
		} else if a == "--model" && i+1 < len(argv) {
			model = argv[i+1]
		}
	}
	return model
}

// withModel is argv with --model model, in place of the one it has, else
// right after the session (a list argument such as --allowedTools takes in
// what follows it).
func withModel(argv []string, model string) []string {
	if len(argv) == 0 {
		return argv
	}
	out, had, at := make([]string, 0, len(argv)+2), false, 0
	for i := 0; i < len(argv); i++ {
		switch a := argv[i]; {
		case a == "--model" && i+1 < len(argv):
			i++
			out, had = append(out, a, model), true
		case strings.HasPrefix(a, "--model="):
			out, had = append(out, "--model", model), true
		default:
			out = append(out, a)
			if at == 0 && i > 0 && (argv[i-1] == "--session-id" || argv[i-1] == "--resume") {
				at = len(out)
			}
		}
	}
	if !had && at > 0 {
		out = slices.Insert(out, at, "--model", model)
	}
	return out
}

// SetModel moves id's claude to model, on the session it is on, and answers
// the model claude says it runs on now. The agent is started with it from then
// on. A model claude does not know is refused, and nothing changes.
func (d *Driver) SetModel(ctx context.Context, id, model string) (string, error) {
	if _, t := d.lookup(id); t == nil {
		return "", driver.ErrNotFound(id)
	}
	defer d.hold(id)()
	c, err := d.quiet(ctx, id, "its model is switched")
	if err != nil {
		return "", err
	}
	defer c.Close()
	if d.IsClearing(id) {
		return "", driver.Errorf(http.StatusConflict, "reset_running", "a fresh start of %s is still being finished: try again in a moment", id)
	}
	rid := NewRequestID()
	if _, err := writeLine(c, id, SetModelLine(rid, model)); err != nil {
		return "", err
	}
	for deadline := time.Now().Add(answerWait); ; sleepCtx(ctx, 20*time.Millisecond) {
		s, _ := d.Session(id)
		a := s.modelAsk
		switch {
		case a.id == rid && a.done && a.unknown:
			return "", driver.Errorf(http.StatusBadRequest, "unknown_model", "claude does not know it (%s): the agent stays on the model it had", a.err)
		case a.id == rid && a.done && a.err != "":
			return "", driver.Errorf(http.StatusConflict, "model_refused", "claude did not switch (%s): the agent stays on the model it had", a.err)
		case a.id == rid && a.done:
			d.follows(id)
			if sp, err := holder.ReadSpec(d.Dir, id); err != nil || modelArg(sp.Argv) != model {
				return "", driver.Errorf(http.StatusInternalServerError, "holder_spec", "claude runs on %s now, but that could not be written down, so a restart takes it back to the model it had", orText(a.got, model))
			}
			return orText(a.got, model), nil
		case !s.Running || time.Now().After(deadline) || ctx.Err() != nil:
			return "", driver.Errorf(http.StatusGatewayTimeout, "model_not_confirmed", "claude did not say that it switched: look at the model it shows")
		}
	}
}
