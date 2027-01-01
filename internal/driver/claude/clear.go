package claude

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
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

// follows makes id's spec say what its claude is by now: the session it is on
// (after a /clear, whoever sent it) and the model it was switched to. The spec
// is what it is started from again.
func (d *Driver) follows(id string) {
	d.Mu.Lock()
	t := d.Agents[id]
	if t == nil || t.Replay || !t.Sess.Running {
		d.Mu.Unlock()
		return
	}
	sid, model := t.Sess.OnSession, ""
	if a := t.Sess.Switch; a.Done && a.Err == "" {
		model = a.Asked
	}
	c, isClearing := clearingOf(t.Spec)
	if isClearing && c.back {
		sid = "" // it is being taken off that session
	}
	same := (sid == "" || sid == t.Spec.Labels[held.LabelSession]) && (model == "" || held.FlagArg(t.Spec.Argv, "--model") == model)
	d.Mu.Unlock()
	if same {
		return
	}
	err := d.EditSpec(id, func(s *holder.Spec) bool {
		changed := false
		if c, ok := clearingOf(*s); sid != "" && sid != s.Labels[held.LabelSession] && !(ok && c.back) {
			if err := held.ToSession(proto{}, s, sid); err != nil {
				d.Log("%s: went to session %s: %v", id, sid, err)
			} else {
				changed = true
			}
		}
		if model != "" && held.FlagArg(s.Argv, "--model") != model {
			s.Argv, s.Resume, changed = withModel(s.Argv, model), withModel(s.Resume, model), true
		}
		return changed
	})
	if err != nil {
		d.Log("%s: %v", id, err)
	}
	d.Changed()
}

// withModel is argv started on model: in place of the one it has, else right
// after the session.
func withModel(argv []string, model string) []string {
	return held.WithFlag(argv, "--model", model, "--session-id", "--resume")
}

// Clear gives id a fresh start: a new session in the claude that runs. landed
// says whether the new session holds what it must (the digest); without it the
// agent goes back to the session it had, as it does when no new session shows
// up within wait. It refuses (CodeBusy) an agent that is doing anything.
func (d *Driver) Clear(ctx context.Context, id string, wait time.Duration, landed func(agent.AgentInfo) bool) (Cleared, error) {
	if _, t := d.Lookup(id); t == nil {
		return Cleared{}, driver.ErrNotFound(id)
	}
	defer d.Hold(id)()
	c, err := d.Quiet(ctx, id, "its context is cleared")
	if err != nil {
		return Cleared{}, err
	}
	defer c.Close()
	msg := held.NewMessageID()
	busy := false
	if err := d.EditSpec(id, func(s *holder.Spec) bool {
		if _, busy = clearingOf(*s); busy {
			return false
		}
		s.Labels[LabelClearing] = s.Labels[held.LabelSession] + " " + msg
		return true
	}); err != nil {
		return Cleared{}, err
	}
	if busy {
		return Cleared{}, driver.Errorf(http.StatusConflict, "reset_running", "a fresh start of %s is still being finished: try again in a moment", id)
	}
	if seq, err := held.WriteLine(c, id, MessageLine(msg, "/clear")); err != nil {
		// Its holder journals a line before it writes it.
		held.Sleep(ctx, 300*time.Millisecond)
	} else {
		d.ReadTo(ctx, id, seq)
	}
	return d.settle(ctx, id, wait, landed)
}

// Clearing are the agents whose fresh start was begun and not finished: by a
// comebye that stopped, or whose way back did not work. One this comebye is
// at now is not among them.
func (d *Driver) Clearing() (ids []string) {
	d.Mu.Lock()
	defer d.Mu.Unlock()
	for id, t := range d.Agents {
		if _, ok := clearingOf(t.Spec); ok && !d.Halting(id) {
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
	return s.Labels[held.LabelSession], clearing, true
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
	defer d.Hold(id)()
	return d.settle(ctx, id, wait, landed)
}

// settle waits for the new session and what it must hold. The caller holds
// id's write lock.
func (d *Driver) settle(ctx context.Context, id string, wait time.Duration, landed func(agent.AgentInfo) bool) (Cleared, error) {
	deadline, read := time.Now().Add(wait), false
	over := func() error {
		return d.EditSpec(id, func(s *holder.Spec) bool {
			_, ok := s.Labels[LabelClearing]
			delete(s.Labels, LabelClearing)
			return ok
		})
	}
	for ; ; held.Sleep(ctx, 30*time.Millisecond) {
		s, err := holder.ReadSpec(d.Dir, id)
		if err != nil {
			return Cleared{}, driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
		}
		c, ok := clearingOf(s)
		if !ok {
			return Cleared{}, driver.Errorf(http.StatusConflict, CodeNotCleared, "no fresh start of %s is under way", id)
		}
		d.Mu.Lock()
		t := d.Agents[id]
		if t == nil {
			d.Mu.Unlock()
			return Cleared{}, driver.ErrNotFound(id)
		}
		m, sent := t.Sess.Msgs[c.msg]
		run, running, busy, taken := t.Sess.Runs, t.Sess.Running, t.Sess.Busy(), t.Sess.Taken
		ended, on, now := t.Sess.Ended != "" && !t.Sess.Running, t.Sess.OnSession, d.Info(t, id)
		d.Mu.Unlock()
		out := Cleared{c.old, s.Labels[held.LabelSession]}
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
			return out, held.ErrTaken(id, "its fresh start was left as it is")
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
		case out.After == c.old && running && !busy && (!sent || m.Run != run || m.Taken):
			if !read { // what this says may be behind
				if read = d.CaughtUp(ctx, id); !read && late {
					return out, errNotYet(id, "its journal is still being read")
				}
				continue
			}
			// /clear never got there, was lost with the claude it was sent to,
			// or did nothing: this claude is on the session it had.
			why := "claude did not take /clear"
			if m.Run != run {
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
	return driver.Errorf(http.StatusBadGateway, held.CodeNotBack, "how the fresh start of %s ended is not known yet (%s): comebye looks again", id, why)
}

// goBack puts id on the session it had before a fresh start, and always
// answers an error: that it did, or that it could not. The claude on the new
// session ends first (the holder starts the next one only then).
func (d *Driver) goBack(ctx context.Context, id string, c clearing, why string) error {
	last := d.Seq(id)
	if err := d.EditSpec(id, func(s *holder.Spec) bool {
		if left := s.Labels[held.LabelSession]; left != c.old {
			if err := held.ToSession(proto{}, s, c.old); err != nil {
				return false
			}
			// Nothing was said in it.
			s.Labels[held.LabelEarlier] = strings.Join(slices.DeleteFunc(strings.Fields(s.Labels[held.LabelEarlier]), func(e string) bool { return e == left }), " ")
		}
		s.Labels[LabelClearing] = c.old + " " + c.msg + " back"
		return true
	}); err != nil {
		return err
	}
	started := d.startedOn(id)
	d.Mu.Lock()
	t := d.Agents[id]
	// Started again since /clear was sent, and on the session it had: a
	// comebye stopped after it had done that.
	back := started == c.old && t != nil && t.Sess.Running && t.Sess.Msgs[c.msg].Run != t.Sess.Runs && (t.Sess.OnSession == "" || t.Sess.OnSession == c.old)
	d.Mu.Unlock()
	if !back {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), held.UpWait)
		defer cancel()
		if s, _ := d.Session(id); !s.Running && s.Ended != "" {
			d.WaitGone(ctx, id) // claude ended, and its holder is about to
		}
		err := d.Halt(ctx, id, "restart", true)
		if err == nil {
			err = d.SetState(id, holder.StateRun)
		}
		if err == nil {
			err = d.Up(ctx, id, last)
		}
		if err != nil {
			return driver.Errorf(http.StatusBadGateway, held.CodeNotBack, "the fresh start did not work (%s), and the agent is not back on the session it had yet (%v): comebye tries again", why, err)
		}
	}
	if err := d.EditSpec(id, func(s *holder.Spec) bool { delete(s.Labels, LabelClearing); return true }); err != nil {
		return err
	}
	d.Changed()
	return driver.Errorf(http.StatusBadGateway, CodeNotCleared, "the fresh start did not work (%s): the agent is back on the session it had", why)
}

// ---- the model ----

// switched reads claude's answer to set_model.
func switched(a *held.ModelSwitch, resp json.RawMessage) {
	var r struct {
		Subtype   string `json:"subtype"`
		Error     string `json:"error"`
		ErrorCode string `json:"error_code"`
		Response  struct {
			Model string `json:"model"`
		} `json:"response"`
	}
	_ = json.Unmarshal(resp, &r)
	a.Done, a.Got = true, r.Response.Model
	if r.Subtype != "success" {
		a.Err, a.Unknown = held.OrText(r.Error, "claude refused it"), r.ErrorCode == "not_found"
	}
}

// SetModel moves id's claude to model, on the session it is on, and answers
// the model claude says it runs on now. The agent is started with it from then
// on. A model claude does not know is refused, and nothing changes.
func (d *Driver) SetModel(ctx context.Context, id, model string) (string, error) {
	if _, t := d.Lookup(id); t == nil {
		return "", driver.ErrNotFound(id)
	}
	defer d.Hold(id)()
	c, err := d.Quiet(ctx, id, "its model is switched")
	if err != nil {
		return "", err
	}
	defer c.Close()
	if d.IsClearing(id) {
		return "", driver.Errorf(http.StatusConflict, "reset_running", "a fresh start of %s is still being finished: try again in a moment", id)
	}
	rid := held.NewRequestID()
	if _, err := held.WriteLine(c, id, SetModelLine(rid, model)); err != nil {
		return "", err
	}
	for deadline := time.Now().Add(held.AnswerWait); ; held.Sleep(ctx, 20*time.Millisecond) {
		s, _ := d.Session(id)
		a := s.Switch
		switch {
		case a.ID == rid && a.Done && a.Unknown:
			return "", driver.Errorf(http.StatusBadRequest, "unknown_model", "claude does not know it (%s): the agent stays on the model it had", a.Err)
		case a.ID == rid && a.Done && a.Err != "":
			return "", driver.Errorf(http.StatusConflict, "model_refused", "claude did not switch (%s): the agent stays on the model it had", a.Err)
		case a.ID == rid && a.Done:
			d.follows(id)
			if sp, err := holder.ReadSpec(d.Dir, id); err != nil || held.FlagArg(sp.Argv, "--model") != model {
				return "", driver.Errorf(http.StatusInternalServerError, "holder_spec", "claude runs on %s now, but that could not be written down, so a restart takes it back to the model it had", held.OrText(a.Got, model))
			}
			return held.OrText(a.Got, model), nil
		case !s.Running || time.Now().After(deadline) || ctx.Err() != nil:
			return "", driver.Errorf(http.StatusGatewayTimeout, "model_not_confirmed", "claude did not say that it switched: look at the model it shows")
		}
	}
}
