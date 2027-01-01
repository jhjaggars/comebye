package claude

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// extra is what only a claude's session has (held.Session.X).
type extra struct {
	// CWD and APIKeySource are the last system/init's.
	CWD          string
	APIKeySource string
	// Limits is the newest rate_limit_event, and LimitsAt when it came.
	Limits   *RateLimitInfo
	LimitsAt time.Time
}

// more is s's extra, made when it has none.
func more(s *held.Session) *extra {
	x, _ := s.X.(*extra)
	if x == nil {
		x = &extra{}
		s.X = x
	}
	return x
}

// toolOf is the tool request p is.
func toolOf(p held.Pending) (t ToolRequest) {
	_ = json.Unmarshal(p.Tool, &t)
	return t
}

func toolName(t ToolRequest) string {
	if t.DisplayName != "" {
		return t.DisplayName
	}
	return t.ToolName
}

// In reads a line comebye sent.
func (proto) In(s *held.Session, text string, e holder.Event) {
	m, err := Parse(text)
	if err != nil {
		return // comebye wrote it: nothing to learn
	}
	switch m.Type {
	case "user":
		prev, again := s.Wrote(m.UUID, e.Time)
		if again && prev.Taken && prev.Run == s.Runs {
			return // a second copy: claude drops it, and no turn starts
		}
		s.Turn = true
		s.LastActive = e.Time
		if again {
			return // sent again to a claude that lost it: shown already
		}
		for _, b := range m.Message.Blocks() {
			if b.Type == "text" {
				s.AddLine(held.UserText(b.Text))
			}
		}
	case "control_request":
		var r struct {
			Subtype string `json:"subtype"`
			Model   string `json:"model"`
		}
		_ = json.Unmarshal(m.Request, &r)
		switch r.Subtype {
		case "interrupt":
			s.Interrupts++
		case "set_model":
			s.Switch = held.ModelSwitch{ID: m.RequestID, Asked: r.Model}
		}
	case "control_response":
		var r struct {
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(m.Response, &r)
		if s.Drop(r.RequestID) {
			s.Answers++
			s.NoteAnswered(r.RequestID)
		}
	}
}

// Out reads a line claude wrote.
func (proto) Out(s *held.Session, text string, e holder.Event) {
	m, err := Parse(text)
	if err != nil {
		s.Bad++
		return
	}
	if !m.Known() {
		s.NoteUnknown(m.Key(), text)
		return
	}
	x := more(s)
	switch m.Key() {
	case "system/init":
		s.SessionID, s.Model = m.SessionID, m.Model
		s.OnSession = m.SessionID
		s.Version, x.CWD, x.APIKeySource = m.ClaudeCodeVersion, m.CWD, m.APIKeySource
		s.Turn = true
		s.LastActive = e.Time
	case "assistant":
		s.Turn = true
		s.LastActive = e.Time
		if m.ParentToolUseID != nil && *m.ParentToolUseID != "" {
			return // a subagent's: the work shows, its words do not
		}
		for _, b := range m.Message.Blocks() {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					s.AddLine(b.Text)
				}
			case "tool_use":
				s.Tool = toolLine(b.Name, b.Input)
				s.AddLine(s.Tool)
			}
		}
	case "command_lifecycle":
		switch m.State {
		case "queued":
			s.SetMsg(m.CommandUUID, func(p *held.SentMsg) { p.Queued = true })
		case "completed", "cancelled":
			// Its turn is over. A claude started without
			// --replay-user-messages (an older comebye's) says only this.
			s.Take(m.CommandUUID)
		}
	case "user", "system/thinking_tokens", "system/compact_boundary":
		if m.IsReplay && !s.Turn && m.localOutput() {
			return // what set_model prints: no turn, and nothing ends it
		}
		if m.IsReplay && m.UUID != "" {
			if s.Msgs[m.UUID].Taken {
				return // a second copy, dropped: it starts nothing
			}
			s.Take(m.UUID)
		}
		if m.Type == "user" && (m.ParentToolUseID == nil || *m.ParentToolUseID == "") {
			s.Tool = "" // its result
		}
		s.Turn = true
		s.LastActive = e.Time
	case "control_response":
		var r struct {
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(m.Response, &r)
		s.Replied = r.RequestID
		if a := &s.Switch; a.ID != "" && a.ID == r.RequestID {
			switched(a, m.Response)
			if a.Err == "" && a.Got != "" {
				s.Model = a.Got
			}
		}
	case "result":
		switch {
		case s.Halted || !s.Busy():
			// Not the end of a turn: claude was told to stop, or could not
			// resume the session.
		case m.signInExpired():
			s.Cut = &agent.Cut{ID: e.Seq, Kind: agent.CutSignIn, Why: "claude's sign-in expired", At: e.Time}
		default:
			s.Cut = nil
		}
		s.Turn, s.Compacting, s.Tool = false, false, ""
		s.LastResult = m.Subtype
		s.Results++
		s.LastActive = e.Time
		// A background subagent goes on, and its question still waits.
		s.EndTurn(func(p held.Pending) bool { return toolOf(p).AgentID != "" })
	case "control_request":
		var r ToolRequest
		if json.Unmarshal(m.Request, &r) != nil || r.Subtype != "can_use_tool" {
			s.NoteUnknown("control_request/"+r.Subtype, text)
			return
		}
		s.Turn = true
		s.LastActive = e.Time
		s.Pending = append(s.Pending, held.Pending{ID: m.RequestID, Tool: m.Request, Since: e.Time, SeqSeen: e.Seq})
	case "control_cancel_request":
		s.Drop(m.RequestID)
	case "rate_limit_event":
		x.Limits, x.LimitsAt = m.RateLimitInfo, e.Time
	case "system/background_tasks_changed":
		s.Background = nil
		for _, t := range m.Tasks {
			bt := agent.BackgroundTask{Kind: taskKind(t.TaskType), Label: held.OneLine(t.Description, 60)}
			if t.StartTime > 0 {
				bt.Since = time.UnixMilli(t.StartTime).UTC().Format(time.RFC3339)
			}
			s.Background = append(s.Background, bt)
		}
	case "system/status":
		s.Compacting = m.Status != nil && *m.Status == "compacting"
		if s.Compacting {
			s.LastActive = e.Time
		}
	}
}

// taskKind names a background task's kind as the session reader does
// (bash, monitor, agent).
func taskKind(t string) string {
	switch {
	case strings.Contains(t, "bash"):
		return "bash"
	case strings.Contains(t, "agent"):
		return "agent"
	case strings.Contains(t, "monitor"):
		return "monitor"
	}
	return t
}

func toolSummary(name string, input json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "pattern", "url", "description", "prompt"} {
		if v, ok := m[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// A slash command is recorded in tags: what was typed is shown.
var commandRow = regexp.MustCompile(`(?s)^\s*<command-name>(.*?)</command-name>.*?(?:<command-args>(.*?)</command-args>.*)?$`)

func typedText(text string) string {
	if m := commandRow.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(m[1] + " " + m[2])
	}
	return text
}

func toolLine(name string, input json.RawMessage) string {
	return fmt.Sprintf("[%s] %s", name, held.OneLine(toolSummary(name, input), 200))
}
