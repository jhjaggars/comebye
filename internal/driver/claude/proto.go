package claude

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// proto is claude's stream-json, as held drives it.
type proto struct {
	// find is an agent's session file; default transcript.SessionPath.
	find func(a agent.AgentInfo) (string, error)
}

func init() { held.Register(proto{}) }

func (proto) Kind() string  { return Kind }
func (proto) Label() string { return DriverLabel }

func (proto) Message(id, text string) string { return MessageLine(id, text) }

// Again: claude drops a second message of the same uuid.
func (proto) Again() bool { return true }

// Hold: claude takes a message at any time.
func (proto) Hold(*held.Session, string) error   { return nil }
func (proto) Refuse(*held.Session, string) error { return nil }

// Probe is an interrupt: nothing runs, so it ends nothing, and claude answers
// it once it has read its session.
func (proto) Probe(id string) string { return ControlLine(id, "interrupt") }
func (proto) Stop(*held.Session) []string {
	return []string{ControlLine(held.NewRequestID(), "interrupt")}
}

func (proto) ValidSession(sid string) bool { return held.ValidMessageID(sid) } // it is a UUID too

func (proto) ToSession(s *holder.Spec, sid string) error {
	argv := sessionArgv(s.Argv, sid, false)
	if argv == nil {
		return errors.New("the agent's command names no session")
	}
	s.Argv, s.Resume = argv, sessionArgv(s.Argv, sid, true)
	return nil
}

// Resume is the command with --resume in place of --session-id.
func (proto) Resume(s holder.Spec) []string {
	sid := s.Labels[held.LabelSession]
	for i := 0; i+1 < len(s.Argv); i++ {
		if s.Argv[i] == "--session-id" && s.Argv[i+1] == sid {
			out := slices.Clone(s.Argv)
			out[i] = "--resume"
			return out
		}
	}
	return nil
}

// ComeBack is the command that brings s's claude back on its session:
// --resume once the session has a file, else --session-id (claude refuses
// to resume a session with nothing in it, and to start one that exists).
// nil when that cannot be told.
func (proto) ComeBack(s holder.Spec) []string {
	sid := s.Labels[held.LabelSession]
	if sid == "" {
		return nil
	}
	exists, err := sessionExists(s)
	if err != nil {
		return nil
	}
	return sessionArgv(s.Argv, sid, exists)
}

// Info adds the version and the session. The version is what this claude said
// it is: a holder started before an upgrade runs the earlier pin. Until it has
// spoken, it is the copy the spec names, else the pin.
func (proto) Info(spec holder.Spec, s *held.Session, a *agent.AgentInfo) {
	version := s.Version
	if version == "" && len(spec.Argv) > 0 {
		version = copyVersion(spec.Argv[0], os.Getenv)
	}
	a.DisplayAgent = "Claude Code"
	a.StateLabels["claude_version"] = held.OrText(version, Version)
	a.AgentSession = &agent.AgentSessionInfo{Source: held.Runtime, Agent: Kind, Kind: "id", Value: spec.Labels[held.LabelSession]}
}

// Arrived reports whether one of the agent's sessions, this one or those
// before it, names message id: as a message's uuid, or as the source_uuid of
// one taken while claude worked.
func (p proto) Arrived(s holder.Spec, id, _ string, _ held.SentMsg) (bool, error) {
	in, err := p.inSession(s, s.Labels[held.LabelSession], id)
	earlier := strings.Fields(s.Labels[held.LabelEarlier])
	for i := len(earlier) - 1; i >= 0 && !in && err == nil; i-- {
		in, err = p.inSession(s, earlier[i], id)
	}
	return in, err
}

func (p proto) inSession(s holder.Spec, sid, id string) (bool, error) {
	find := p.find
	if find == nil {
		find = func(a agent.AgentInfo) (string, error) { return transcript.SessionPath(a, nil) }
	}
	path, err := find(agent.AgentInfo{PaneID: s.ID, Name: s.Labels[held.LabelName], Agent: Kind, CWD: s.Dir,
		AgentSession: &agent.AgentSessionInfo{Source: held.Runtime, Agent: Kind, Kind: "id", Value: sid}})
	if errors.Is(err, transcript.ErrNoSession) {
		return false, nil // claude ended before it wrote one
	}
	if err != nil {
		return false, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	return holds(f, []byte(id))
}

// Terminal is TerminalArgv, with `comebye claude session` as the hook.
func (proto) Terminal(s holder.Spec, dir, exe, program string) (argv, env []string, err error) {
	argv, err = TerminalArgv(s, program, held.ShellWords(exe, "claude", "session", "--holders", dir, s.ID))
	return argv, nil, err
}

func (proto) SessionFile(s holder.Spec) (string, error) { return sessionPath(s) }

// Row is what a row of claude's session file says.
func (proto) Row(line []byte) (out []string) {
	var row struct {
		Type      string      `json:"type"`
		Meta      bool        `json:"isMeta"`
		Sidechain bool        `json:"isSidechain"`
		Message   *APIMessage `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil || row.Meta || row.Sidechain || row.Message == nil {
		return nil
	}
	for _, b := range row.Message.Blocks() {
		switch {
		case b.Type == "text" && row.Type == "user":
			out = append(out, held.UserText(typedText(b.Text)))
		case b.Type == "text" && row.Type == "assistant" && strings.TrimSpace(b.Text) != "":
			out = append(out, b.Text)
		case b.Type == "tool_use" && row.Type == "assistant":
			out = append(out, toolLine(b.Name, b.Input))
		}
	}
	return out
}
