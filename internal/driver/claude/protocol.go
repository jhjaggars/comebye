package claude

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// The stream: one JSON object per line, each way. comebye writes user
// messages, control requests (initialize, interrupt) and control responses
// (a permission or a question answered); claude writes everything else.
// What is known here was read from the pinned version's own output
// (recorded/<Version>) and checked against the SDKs' source:
//
//	system/init                  a turn starts: session id, model, cwd, apiKeySource
//	assistant, user              the conversation (user: tool results, replays)
//	result                       the turn ended (subtype success or error_*)
//	control_request can_use_tool claude asks before a tool runs (a permission;
//	                             AskUserQuestion is a question): it waits for a
//	                             control_response with the same request_id
//	control_cancel_request       claude no longer waits for that answer
//	control_response             claude's answer to comebye's control request
//	rate_limit_event             the plan's windows (five_hour, seven_day)
//	system/background_tasks_changed, task_*   background work, which wakes it
//	system/status                compacting; system/compact_boundary
//	system/thinking_tokens, commands_changed  progress and the command list
//	command_lifecycle            where a message sent with a uuid is: queued (claude
//	                             has read it), started, completed or cancelled
//	conversation_reset           a /clear: the session it leaves (its session_id);
//	                             system/init has the new one
//	system/hook_started, hook_response   a hook ran (SessionStart: at a start, a
//	                             resume and a /clear)
//
// A set_model control request moves claude to another model: the answer names
// the model it resolved, or says it does not know it (error_code not_found).
//
// A user message carries a uuid, the message's id. With
// --replay-user-messages claude writes it back (a user line with isReplay and
// that uuid) when it takes it into the conversation: at once when idle, at
// the turn's next step when it works. That echo is the acknowledgement
// (Driver.Send). One claude process takes a uuid once and drops a second
// copy; a claude started again may take it a second time.
//
// Anything else is unknown: Session counts it and the driver logs it once,
// and it changes nothing.

// signInExpired reports whether m is a turn that ended because claude's
// sign-in expired: a result with is_error whose text is claude's own ("Failed
// to authenticate: OAuth session expired and could not be refreshed").
func (m *Message) signInExpired() bool {
	return m.Type == "result" && m.IsError &&
		(strings.Contains(m.Result, "Failed to authenticate") || strings.Contains(m.Result, "OAuth session expired") || strings.Contains(m.Result, "Please run /login"))
}

// localOutput reports whether m is what a command of claude's own printed.
func (m *Message) localOutput() bool {
	bs := m.Message.Blocks()
	return m.Type == "user" && len(bs) > 0 && strings.HasPrefix(bs[0].Text, "<local-command-stdout>")
}

// Message is one line from claude, the parts comebye reads.
type Message struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	// UUID is the line's own id; a user message's is the id it was sent
	// with, in both directions.
	UUID string `json:"uuid,omitempty"`

	// command_lifecycle: the message it is about, and where that is.
	CommandUUID string `json:"command_uuid,omitempty"`
	State       string `json:"state,omitempty"`

	// assistant, user
	Message         *APIMessage `json:"message,omitempty"`
	ParentToolUseID *string     `json:"parent_tool_use_id,omitempty"`
	IsReplay        bool        `json:"isReplay,omitempty"`

	// result
	IsError        bool   `json:"is_error,omitempty"`
	Result         string `json:"result,omitempty"`
	TerminalReason string `json:"terminal_reason,omitempty"`

	// control_request, control_cancel_request, control_response
	RequestID string          `json:"request_id,omitempty"`
	Request   json.RawMessage `json:"request,omitempty"`
	Response  json.RawMessage `json:"response,omitempty"`

	// system/init
	CWD               string `json:"cwd,omitempty"`
	Model             string `json:"model,omitempty"`
	PermissionMode    string `json:"permissionMode,omitempty"`
	APIKeySource      string `json:"apiKeySource,omitempty"`
	ClaudeCodeVersion string `json:"claude_code_version,omitempty"`

	// rate_limit_event
	RateLimitInfo *RateLimitInfo `json:"rate_limit_info,omitempty"`

	// system/background_tasks_changed
	Tasks []Task `json:"tasks,omitempty"`

	// system/status
	Status        *string `json:"status,omitempty"`
	CompactResult string  `json:"compact_result,omitempty"`
}

// APIMessage is the message of an assistant or user line.
type APIMessage struct {
	Role string `json:"role"`
	// Content is a string (a user's text) or a list of blocks.
	Content json.RawMessage `json:"content"`
}

// Block is one content block.
type Block struct {
	Type  string          `json:"type"`
	Text  string          `json:"text,omitempty"`
	Name  string          `json:"name,omitempty"`  // tool_use
	Input json.RawMessage `json:"input,omitempty"` // tool_use
}

// Blocks are the message's content blocks; a string is one text block.
func (m *APIMessage) Blocks() []Block {
	if m == nil || len(m.Content) == 0 {
		return nil
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return []Block{{Type: "text", Text: s}}
	}
	var bs []Block
	_ = json.Unmarshal(m.Content, &bs)
	return bs
}

// RateLimitInfo is a rate_limit_event's.
type RateLimitInfo struct {
	Status         string                `json:"status"`
	ResetsAt       int64                 `json:"resetsAt,omitempty"`
	RateLimitType  string                `json:"rateLimitType,omitempty"`
	UnifiedWindows map[string]RateWindow `json:"unifiedWindows,omitempty"`
}

// RateWindow is one of the plan's windows: Utilization 0 to 1.
type RateWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    int64    `json:"resetsAt,omitempty"`
	Status      string   `json:"status,omitempty"`
}

// Task is one running background task.
type Task struct {
	TaskID      string `json:"task_id"`
	TaskType    string `json:"task_type,omitempty"`
	Description string `json:"description,omitempty"`
	StartTime   int64  `json:"start_time,omitempty"` // unix milliseconds
}

// ToolRequest is a can_use_tool control request's request.
type ToolRequest struct {
	Subtype     string          `json:"subtype"`
	ToolName    string          `json:"tool_name"`
	DisplayName string          `json:"display_name,omitempty"`
	Input       json.RawMessage `json:"input"`
	Description string          `json:"description,omitempty"`
	ToolUseID   string          `json:"tool_use_id,omitempty"`
	BlockedPath string          `json:"blocked_path,omitempty"`
	// AgentID is the subagent that asks ("" for the agent itself).
	AgentID string `json:"agent_id,omitempty"`
	// Suggestions are the standing permissions claude offers with a yes; one
	// sent back (AllowAlwaysLine) takes effect.
	Suggestions []json.RawMessage `json:"permission_suggestions,omitempty"`
}

// Question is one of AskUserQuestion's questions.
type Question struct {
	Question    string `json:"question"`
	Header      string `json:"header,omitempty"`
	MultiSelect bool   `json:"multiSelect,omitempty"`
	Options     []struct {
		Label       string `json:"label"`
		Description string `json:"description,omitempty"`
	} `json:"options"`
}

// AskTool is the tool claude asks the user a question with, and PlanTool the
// one it asks for a plan's approval with (its input's plan, Markdown).
const (
	AskTool  = "AskUserQuestion"
	PlanTool = "ExitPlanMode"
)

// known are the message types and system subtypes this package reads.
var known = map[string]bool{
	"system/init": true, "system/commands_changed": true, "system/thinking_tokens": true,
	"system/status": true, "system/compact_boundary": true, "system/background_tasks_changed": true,
	"system/task_started": true, "system/task_updated": true, "system/task_notification": true,
	"assistant": true, "user": true, "result": true, "rate_limit_event": true,
	"control_request": true, "control_cancel_request": true, "control_response": true,
	"command_lifecycle": true, "conversation_reset": true, "system/hook_started": true, "system/hook_response": true,
}

// Key is m's type, and its subtype for a system message ("system/init").
func (m *Message) Key() string {
	if m.Type == "system" {
		return "system/" + m.Subtype
	}
	return m.Type
}

// Known reports whether this package knows m's type.
func (m *Message) Known() bool { return known[m.Key()] }

// Parse reads one line from claude.
func Parse(line string) (*Message, error) {
	var m Message
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		return nil, err
	}
	if m.Type == "" {
		return nil, fmt.Errorf("a line with no type")
	}
	return &m, nil
}

// NewRequestID is a fresh control request id.
func NewRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "comebye-" + hex.EncodeToString(b)
}

// NewSessionID is a fresh session id (a version 4 UUID, which
// --session-id requires).
func NewSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func line(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only maps and strings
	}
	return string(b)
}

// UserLine is a user message: text from the user (a prompt, a brief).
func UserLine(text string) string {
	return line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}, "parent_tool_use_id": nil})
}

// MessageLine is UserLine with the message's id, which claude echoes when it
// takes the message.
func MessageLine(id, text string) string {
	return line(map[string]any{"type": "user", "uuid": id, "message": map[string]any{"role": "user", "content": text}, "parent_tool_use_id": nil})
}

// NewMessageID is a fresh message id (a version 4 UUID).
func NewMessageID() string { return NewSessionID() }

var messageIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidMessageID reports whether id can be a message's: a UUID in lower case.
func ValidMessageID(id string) bool { return messageIDRE.MatchString(id) }

// ControlLine is a control request with id.
func ControlLine(id, subtype string) string {
	return line(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": subtype}})
}

// SetModelLine is the control request that switches claude to model.
func SetModelLine(id, model string) string {
	return line(map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": "set_model", "model": model}})
}

// AllowLine answers a can_use_tool request: run the tool with input.
func AllowLine(id string, input json.RawMessage) string {
	return line(map[string]any{"type": "control_response", "response": map[string]any{
		"subtype": "success", "request_id": id, "response": map[string]any{"behavior": "allow", "updatedInput": input}}})
}

// AllowAlwaysLine is AllowLine that also grants perms (permission updates,
// as a request's Suggestions) from now on.
func AllowAlwaysLine(id string, input json.RawMessage, perms []json.RawMessage) string {
	return line(map[string]any{"type": "control_response", "response": map[string]any{
		"subtype": "success", "request_id": id, "response": map[string]any{"behavior": "allow", "updatedInput": input, "updatedPermissions": perms}}})
}

// DenyLine answers a can_use_tool request: do not run the tool, and tell
// the model why.
func DenyLine(id, why string) string {
	return line(map[string]any{"type": "control_response", "response": map[string]any{
		"subtype": "success", "request_id": id, "response": map[string]any{"behavior": "deny", "message": why}}})
}

// answerInput is AskUserQuestion's input with the user's answers added
// (question text to the chosen label), as the SDKs answer it.
func answerInput(input json.RawMessage, answers map[string]string) (json.RawMessage, error) {
	var m map[string]any
	if err := json.Unmarshal(input, &m); err != nil {
		return nil, err
	}
	m["answers"] = answers
	b, err := json.Marshal(m)
	return b, err
}

// oneLine is s on one line, cut to n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
