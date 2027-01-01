package claude

import (
	"bufio"
	"bytes"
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
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/transcript"
)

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
		AgentSession: &agent.AgentSessionInfo{Source: held.Runtime, Agent: Kind, Kind: "id", Value: s.Labels[held.LabelSession]}}, nil)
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
	argv := sessionArgv(s.Argv, s.Labels[held.LabelSession], exists)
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
			return nil, fmt.Errorf("the settings the agent is started with (%s): %w", held.OneLine(val, 200), err)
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

// sessionHook is `comebye claude session`, the SessionStart hook's body: the
// hook's JSON is on stdin. It prints nothing (claude would read it).
func sessionHook(dir, id string, stdin io.Reader) error {
	var in struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(io.LimitReader(stdin, 1<<20)).Decode(&in); err != nil {
		return err
	}
	return held.SetSession(dir, id, in.SessionID, nil)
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

// Ready refuses a start that cannot work, before anything is stopped for it.
func (d *Driver) Ready(ctx context.Context) error {
	bin := d.bin()
	if bin == "" {
		return driver.Errorf(http.StatusServiceUnavailable, "claude_not_installed",
			"comebye's own claude %s is not installed on this host: turn the claude_stream setting off and on again, or run comebye claude install", Version)
	}
	if !holder.DaemonRunning(d.Dir) {
		return held.ErrNoHolders
	}
	return d.CheckSignIn(ctx, bin, append(Env(), d.Env...))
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
	return s.Labels[held.LabelSession], args, ok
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
