package pi

import (
	"encoding/json"
	"strings"

	"github.com/jhjaggars/comebye/internal/driver/held"
)

// The lines of `pi --mode rpc`: JSON objects, one to a line (pi's docs/rpc.md).
// What is read of them is here; what was seen of a real pi is in recorded/.

// Line is one line either way.
type Line struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Command string          `json:"command"` // a response's
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`

	// A message event's is an object, a prompt's a string.
	Message json.RawMessage `json:"message"`

	Steering []string `json:"steering"` // queue_update
	FollowUp []string `json:"followUp"`
	Aborted  bool     `json:"aborted"` // agent_settled

	ToolName string          `json:"toolName"` // tool_execution_start
	Args     json.RawMessage `json:"args"`

	Level    string `json:"level"`    // thinking_level_changed
	Provider string `json:"provider"` // set_model
	ModelID  string `json:"modelId"`

	UI
}

// UI is an extension's request (extension_ui_request).
type UI struct {
	Method      string   `json:"method"`
	Title       string   `json:"title"`
	Options     []string `json:"options"`
	Placeholder string   `json:"placeholder"`
	Prefill     string   `json:"prefill"`
	Timeout     int64    `json:"timeout"` // ms
	StatusKey   string   `json:"statusKey"`
	StatusText  string   `json:"statusText"`
	NotifyType  string   `json:"notifyType"`
}

// Parse reads one line.
func Parse(line string) (*Line, error) {
	var l Line
	if err := json.Unmarshal([]byte(line), &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// words is Message where it is a string.
func (l *Line) words() (s string) {
	_ = json.Unmarshal(l.Message, &s)
	return s
}

// Message is a message of the conversation, in an event or the session file.
type Message struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	Provider     string          `json:"provider"`
	Model        string          `json:"model"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	Timestamp    float64         `json:"timestamp"` // ms
}

// Block is one piece of a message's content.
type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Blocks are the message's content; a string is one text block.
func (m *Message) Blocks() []Block {
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return []Block{{Type: "text", Text: s}}
	}
	var bs []Block
	_ = json.Unmarshal(m.Content, &bs)
	return bs
}

// text is the message's text.
func (m *Message) text() string {
	var out []string
	for _, b := range m.Blocks() {
		if b.Type == "text" {
			out = append(out, b.Text)
		}
	}
	return strings.Join(out, "\n")
}

// lines is what the conversation shows of a message of the agent.
func (m *Message) lines() (out []string) {
	for _, b := range m.Blocks() {
		switch {
		case b.Type == "text" && strings.TrimSpace(b.Text) != "":
			out = append(out, b.Text)
		case b.Type == "toolCall":
			out = append(out, toolLine(b.Name, b.Arguments))
		}
	}
	if m.StopReason == "error" {
		out = append(out, "(error: "+held.OneLine(held.OrText(m.ErrorMessage, "the model failed"), 400)+")")
	}
	return out
}

func toolLine(name string, args json.RawMessage) string {
	var m map[string]any
	_ = json.Unmarshal(args, &m)
	for _, k := range []string{"command", "path", "file_path", "pattern", "url", "query", "description", "prompt"} {
		if v, ok := m[k].(string); ok && v != "" {
			return "[" + name + "] " + held.OneLine(v, 200)
		}
	}
	return "[" + name + "]"
}

// state is get_state's answer.
type state struct {
	SessionID     string `json:"sessionId"`
	SessionFile   string `json:"sessionFile"`
	ThinkingLevel string `json:"thinkingLevel"`
	IsStreaming   bool   `json:"isStreaming"`
	IsCompacting  bool   `json:"isCompacting"`
	Model         *model `json:"model"`
}

type model struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
}

func (m *model) name() string {
	if m == nil || m.ID == "" {
		return ""
	}
	return m.Provider + "/" + m.ID
}

// PromptLine gives pi message id: with followUp it starts a turn, or goes into
// pi's queue while one runs (a plain prompt is refused then).
func PromptLine(id, text string) string {
	return held.Line(map[string]any{"id": id, "type": "prompt", "message": text, "streamingBehavior": "followUp"})
}

// CommandLine is a command with nothing but its type.
func CommandLine(id, typ string) string { return held.Line(map[string]any{"id": id, "type": typ}) }

// SetModelLine switches the model (provider/id), SetThinkingLine the level.
func SetModelLine(id, name string) string {
	p, m, _ := strings.Cut(name, "/")
	return held.Line(map[string]any{"id": id, "type": "set_model", "provider": p, "modelId": m})
}

func SetThinkingLine(id, level string) string {
	return held.Line(map[string]any{"id": id, "type": "set_thinking_level", "level": level})
}

// The answers to an extension's request.
func valueLine(id, v string) string {
	return held.Line(map[string]any{"type": "extension_ui_response", "id": id, "value": v})
}

func confirmLine(id string, yes bool) string {
	return held.Line(map[string]any{"type": "extension_ui_response", "id": id, "confirmed": yes})
}

func cancelLine(id string) string {
	return held.Line(map[string]any{"type": "extension_ui_response", "id": id, "cancelled": true})
}
