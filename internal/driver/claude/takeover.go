package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Taking a streamed claude over from a terminal (comebye attach; docs/agents.md,
// "Taking over from a terminal"). It is a switch: the holder's claude stops
// between two turns, the terminal runs claude's normal interface on the same
// session, with the same arguments and environment and the copy of claude the
// agent comes back on (move.go), and when it ends the holder resumes the
// session over the stream (holder/term.go has who holds the agent).
//
// The session may change under it (/clear, /resume). Claude tells a
// SessionStart hook, which comebye adds to the terminal's claude, and
// SetSession writes the new id into the spec at once: whatever happens to the
// terminal afterwards, the holder comes back on the session the user left.

// LabelEarlier is the sessions the agent had before this one, oldest first
// (a message it took before a /clear is in that one's file).
const LabelEarlier = "earlier_sessions"

// maxEarlier is how many of them are kept.
const maxEarlier = 20

// CodeTaken refuses what needs the holder's claude while a terminal has it.
const CodeTaken = "taken_over"

// errTaken is the refusal of what for the agent target.
func errTaken(target, what string) *driver.Error {
	return driver.Errorf(http.StatusConflict, CodeTaken, "%s is taken over in a terminal (comebye attach), so %s there: comebye has it back when that claude is quit", target, what)
}

// isTaken reports whether a terminal has id now.
func (d *Driver) isTaken(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := d.agents[id]
	return t != nil && t.sess.Taken
}

func init() { holder.ComeBack = comeBackArgv }

// comeBackArgv is the command that brings s's claude back on its session:
// --resume once the session has a file, else --session-id (claude refuses
// to resume a session with nothing in it, and to start one that exists).
// nil when s is not this driver's, or that cannot be told.
func comeBackArgv(s holder.Spec) []string {
	sid := s.Labels[LabelSession]
	if s.Labels[LabelDriver] != DriverLabel || sid == "" {
		return nil
	}
	exists, err := sessionExists(s)
	if err != nil {
		return nil
	}
	return sessionArgv(s.Argv, sid, exists)
}

// sessionExists reports whether s's session has a file.
func sessionExists(s holder.Spec) (bool, error) {
	p, err := sessionPath(s)
	if errors.Is(err, transcript.ErrNoSession) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func sessionPath(s holder.Spec) (string, error) {
	// Where the agent's claude keeps its files, not where this process would.
	r := &transcript.Resolver{}
	for _, kv := range s.Env {
		if h, ok := strings.CutPrefix(kv, "HOME="); ok && r.ProjectsDir == "" {
			r.ProjectsDir = filepath.Join(h, ".claude", "projects")
		} else if c, ok := strings.CutPrefix(kv, "CLAUDE_CONFIG_DIR="); ok {
			r.ProjectsDir = filepath.Join(c, "projects")
		}
	}
	return r.SessionPath(agent.AgentInfo{PaneID: s.ID, Agent: Kind, CWD: s.Dir,
		AgentSession: &agent.AgentSessionInfo{Source: "stream", Agent: Kind, Kind: "id", Value: s.Labels[LabelSession]}}, nil)
}

// sessionArgv is argv on session sid: resumed, or started when nothing is
// in it yet.
func sessionArgv(argv []string, sid string, resume bool) []string {
	out := slices.Clone(argv)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "--session-id" || out[i] == "--resume" {
			out[i], out[i+1] = "--session-id", sid
			if resume {
				out[i] = "--resume"
			}
			return out
		}
	}
	return nil
}

// TerminalArgv is the command of s's claude in a terminal: the holder's own
// (the same copy, the caller's arguments) without the stream, on the
// same session. program, when set, is the copy the holder will start it on
// again (Take), so that the terminal runs that one. hook, a shell command, is
// run with each session claude starts or moves to.
func TerminalArgv(s holder.Spec, program, hook string) ([]string, error) {
	exists, err := sessionExists(s)
	if err != nil {
		return nil, err
	}
	argv := sessionArgv(s.Argv, s.Labels[LabelSession], exists)
	start := StartArgs()
	if len(argv) <= len(start) || !slices.Equal(argv[1:1+len(start)], start) {
		return nil, errors.New("the agent's command is not one this comebye started")
	}
	if program == "" {
		program = argv[0]
	}
	argv = append([]string{program}, argv[1+len(start):]...)
	return withSessionHook(argv, hook)
}

// withSessionHook is argv with hook run at every session start. claude goes by
// one --settings, the last, so the hook is added to the one a coordinator is
// started with (its digest's hook).
func withSessionHook(argv []string, hook string) ([]string, error) {
	at, val := -1, ""
	for i, a := range argv {
		if v, ok := strings.CutPrefix(a, "--settings="); ok {
			at, val = i, v
		} else if a == "--settings" && i+1 < len(argv) {
			at, val = i, argv[i+1]
		}
	}
	base, hooks, starts := map[string]json.RawMessage{}, map[string]json.RawMessage{}, []json.RawMessage{}
	if at >= 0 {
		b := []byte(strings.TrimSpace(val))
		if len(b) == 0 || b[0] != '{' {
			var err error
			if b, err = os.ReadFile(val); err != nil {
				return nil, fmt.Errorf("the settings the agent is started with: %w", err)
			}
		}
		err := json.Unmarshal(b, &base)
		if err == nil && len(base["hooks"]) > 0 {
			err = json.Unmarshal(base["hooks"], &hooks)
		}
		if err == nil && len(hooks["SessionStart"]) > 0 {
			err = json.Unmarshal(hooks["SessionStart"], &starts)
		}
		if err != nil {
			return nil, fmt.Errorf("the settings the agent is started with (%s): %w", oneLine(val, 200), err)
		}
	}
	mine, err := json.Marshal(map[string]any{"hooks": []any{map[string]any{"type": "command", "command": hook}}})
	if err != nil {
		return nil, err
	}
	if base == nil || hooks == nil { // "null"
		return nil, errors.New("the settings the agent is started with are empty")
	}
	hooks["SessionStart"], _ = json.Marshal(append(starts, mine))
	base["hooks"], _ = json.Marshal(hooks)
	settings, err := json.Marshal(base)
	if err != nil {
		return nil, err
	}
	switch {
	case at < 0:
		// Before the session's words, so that a caller's list argument
		// (--allowedTools A B C) does not take it in.
		return slices.Insert(argv, 1, "--settings", string(settings)), nil
	case argv[at] == "--settings":
		argv[at+1] = string(settings)
	default:
		argv[at] = "--settings=" + string(settings)
	}
	return argv, nil
}

// SetSession records that id's claude, in a terminal, is on session sid now.
func SetSession(dir, id, sid string) error {
	if !ValidMessageID(sid) { // a session's id is a UUID too
		return errors.New("not a session id")
	}
	if !holder.TermHeld(dir, id) {
		return errors.New("no terminal has this agent")
	}
	s, err := holder.ReadSpec(dir, id)
	if err != nil {
		return err
	}
	old := s.Labels[LabelSession]
	if s.Labels[LabelDriver] != DriverLabel || old == sid {
		return nil
	}
	if err := toSession(&s, sid); err != nil {
		return err
	}
	return holder.WriteSpec(dir, s)
}

// sessionHook is `comebye claude session`, the SessionStart hook's body: the
// hook's JSON is on stdin. It prints nothing (claude would read it).
func sessionHook(dir, id string, stdin io.Reader) error {
	var in struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&in); err != nil {
		return err
	}
	return SetSession(dir, id, in.SessionID)
}

// Quiet reports that claude is between turns with nothing left to do: no
// turn runs, it waits on no answer, and it has taken every message sent to it.
func (s *Session) Quiet() bool {
	if !s.Running || s.turn || s.Compacting || len(s.Pending) > 0 {
		return false
	}
	for _, m := range s.msgs {
		if m.run == s.run && !m.taken && (m.queued || time.Since(m.at) < confirmWait) {
			return false
		}
	}
	return true
}

// Take is one taking over of a streamed claude: Wait for its turn to end and
// stop it. The caller holds the agent's terminal lock (holder.LockTerm).
type Take struct {
	Dir, ID string
	// Now interrupts the turn instead of waiting for it.
	Now bool
	// OnWait is told what it waits for, when that changes ("" when it
	// works).
	OnWait func(note string)
	// OK, when set, is asked before the agent is stopped, with its running
	// background tasks: they end with the holder's claude. Not asked when
	// there are none.
	OK func(tasks []agent.BackgroundTask) bool
}

// ErrDeclined: OK said no.
var ErrDeclined = errors.New("not taken over")

// Do waits and stops the agent; env is what it ran in, and program the copy
// its holder will start it on again, where that is another one (TerminalArgv).
func (t Take) Do(ctx context.Context) (env []string, program string, err error) {
	var s Session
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
				s.restore((&Driver{Dir: t.Dir}).readAsks(t.ID), a.Gap.To)
				s.Seq = a.Gap.To
			} else if a.Ev != nil {
				s.Apply(*a.Ev)
			}
			return nil
		}); err != nil {
			c.Close()
			return nil, "", err
		}
		switch {
		case !s.Running && s.Ended != "":
			c.Close()
			return nil, "", errors.New("claude has ended: " + s.Ended)
		case s.Quiet() || t.Now && s.Running && !s.turn && !s.Compacting:
			// With Now, what waits in claude's queue goes back to comebye,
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
			if _, err := c.SendLine(ControlLine(NewRequestID(), "interrupt")); err != nil {
				c.Close()
				return nil, "", err
			}
		}
		c.Close()
		if n := s.Note(); n != note && !s.Quiet() && t.OnWait != nil {
			note = n
			t.OnWait(n)
		}
		sleepCtx(ctx, 150*time.Millisecond)
	}
}

func taskNames(ts []agent.BackgroundTask) string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Kind+" "+t.Label+" "+t.Since)
	}
	return strings.Join(out, "\n")
}
