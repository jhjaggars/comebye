package claude

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Session is what one streamed agent is doing, read from its holder's
// journal: what comebye sent it (in) and what claude wrote (out), plus the
// holder's own start, exit and stop. The journal is the truth: after a
// restart of comebye, Session is rebuilt by reading it again from the start.
type Session struct {
	// SessionID, Model, CWD, Version and APIKeySource are the last
	// system/init's.
	SessionID    string
	Model        string
	CWD          string
	Version      string
	APIKeySource string

	// Running: the holder runs claude now (started and not ended).
	Running bool
	// Taken: a terminal runs claude now, since TakenAt (takeover.go).
	Taken   bool
	TakenAt time.Time
	// Ended says how claude last ended ("" while it runs or before it ran).
	Ended string
	// turn: a turn runs (a user message sent, or claude at work, and no
	// result since).
	turn bool
	// Cut is the turn that was cut off and not made good since: the next turn
	// that ends clears it. halted says that claude was told to stop, so what
	// it still writes is no turn's end; lost that its holder is gone and none
	// has started since.
	Cut    *agent.Cut
	halted bool
	lost   bool
	// Pending are the tool requests claude waits on, oldest first.
	Pending []Pending
	// Background are its running background tasks.
	Background []agent.BackgroundTask
	// Compacting: claude is compacting the conversation.
	Compacting bool
	// Limits is the newest rate_limit_event, and LimitsAt when it came.
	Limits   *RateLimitInfo
	LimitsAt time.Time
	// LastActive is the time of the newest event that was the agent's own
	// work (or a message to it).
	LastActive time.Time
	// LastResult is the newest result's subtype ("success", "error_during_execution"),
	// and Results how many turns have ended.
	LastResult string
	Results    int
	// Interrupts counts the interrupts sent; Answers the tool requests answered.
	Interrupts int
	Answers    int
	// Lines are the conversation as text, newest last, for Read.
	Lines []string
	// Unknown counts the lines of a type this package does not know, by
	// type; Bad the lines that are not JSON.
	Unknown map[string]int
	Bad     int
	// Seq is the newest journal event applied.
	Seq uint64
	// startSeq is the newest start of claude, and replied the request id of
	// its newest answer to a control request (park.go).
	startSeq uint64
	replied  string
	// onSession is the session the claude that runs last said it is on, and
	// modelAsk the newest switch of its model (clear.go).
	onSession string
	modelAsk  modelAsk
	// tool is the tool the turn runs now, as far as claude has said.
	tool string

	answeredIDs []string // the newest requests answered (requests.go)
	// msgs are the messages sent with an id, by id; run counts the starts of
	// claude, and gapped says part of the journal could not be read.
	msgs   map[string]sentMsg
	taken  int // how many of them claude took
	run    int
	gapped bool

	part map[string]string // a line's pieces so far, by kind (out, in)
	// onUnknown is told of the first line of each unknown type.
	onUnknown func(key, line string)
	// onLine is told of each new line of Lines (Watch).
	onLine func(string)
}

// Pending is one tool request claude waits on.
type Pending struct {
	ID      string
	Tool    ToolRequest
	Since   time.Time
	SeqSeen uint64
}

// sentMsg is where one message is.
type sentMsg struct {
	run    int       // the start of claude it was last written to
	at     time.Time // when it was last written
	queued bool      // that claude said it has read it
	taken  bool      // claude took it into the conversation
}

// setMsg changes message id's record; a message not seen yet gets one.
func (s *Session) setMsg(id string, f func(*sentMsg)) {
	if id == "" {
		return
	}
	m := s.msgs[id]
	f(&m)
	if s.msgs == nil {
		s.msgs = map[string]sentMsg{}
	}
	s.msgs[id] = m
}

// take notes that claude took message id.
func (s *Session) take(id string) {
	s.setMsg(id, func(m *sentMsg) {
		if !m.taken {
			m.taken = true
			s.taken++
		}
	})
}

// maxLines is how many lines of conversation Read can show.
const maxLines = 400

// Status is the agent's status: blocked while claude waits on an answer,
// working while a turn runs (or it compacts), idle between turns, done
// once claude has ended and is not coming back, unknown before it ran. One
// whose turn was cut off is blocked, not idle or done: it is not finished.
// That holds too where claude ended by itself in a turn.
func (s *Session) Status() agent.AgentStatus {
	switch {
	case s.Taken:
		return agent.StatusWorking // the user's, so nothing parks, marks or removes it
	case s.cutOff():
		return agent.StatusBlocked
	case !s.Running && s.Ended != "":
		return agent.StatusDone
	case !s.Running:
		return agent.StatusUnknown
	case len(s.Pending) > 0:
		return agent.StatusBlocked
	case s.turn || s.Compacting:
		return agent.StatusWorking
	}
	return agent.StatusIdle
}

// Note says what the status alone does not.
func (s *Session) Note() string {
	switch {
	case s.Taken:
		return "taken over in a terminal"
	case s.cutOff() && s.lost && s.busy():
		return "cut off in the middle of a turn: " + whyHolderLost
	case s.cutOff() && !s.Running && s.Ended != "":
		return "cut off in the middle of a turn: " + s.Cut.Why + ". Restart it to go on"
	case s.cutOff():
		return "cut off in the middle of a turn: " + s.Cut.Why
	case !s.Running && s.Ended != "":
		return "claude ended: " + s.Ended
	case len(s.Pending) > 0 && s.Pending[0].Tool.ToolName == AskTool:
		return "asks the user a question"
	case len(s.Pending) > 0:
		return "asks to use " + toolName(s.Pending[0].Tool)
	case s.Compacting:
		return "compacting its conversation"
	}
	return ""
}

func toolName(t ToolRequest) string {
	if t.DisplayName != "" {
		return t.DisplayName
	}
	return t.ToolName
}

// busy: claude runs, and a turn of it is not over.
func (s *Session) busy() bool {
	return s.Running && (s.turn || s.Compacting || len(s.Pending) > 0)
}

// cutOff: the agent stands where a turn of it was cut off. One whose claude
// ended by itself in that turn (CutEnded) stays so though nothing starts it
// again by itself; one that was stopped on purpose is done.
func (s *Session) cutOff() bool {
	if s.Taken {
		return false
	}
	if s.busy() {
		return s.lost
	}
	return s.Cut != nil && (s.Running || s.Ended == "" || s.Cut.Kind == agent.CutEnded)
}

const whyHolderLost = "its holder was lost (killed, or the machine went down)"

// cutBy notes that e cut off the turn that runs, if one does.
func (s *Session) cutBy(e holder.Event, kind, why string) {
	if s.busy() {
		s.Cut = &agent.Cut{ID: e.Seq, Kind: kind, Why: why, At: e.Time}
	}
}

// Apply reads one journal event.
func (s *Session) Apply(e holder.Event) {
	if e.Seq <= s.Seq && s.Seq != 0 {
		return
	}
	s.Seq, s.lost = e.Seq, false
	switch e.Kind {
	case holder.KindTaken:
		s.Running, s.Ended, s.turn, s.Compacting = false, "", false, false
		s.Taken, s.TakenAt = true, e.Time
		s.Pending, s.Background, s.part = nil, nil, nil
	case holder.KindStart:
		// Nothing said that the claude before it ended: its holder died.
		s.cutBy(e, agent.CutHolder, whyHolderLost)
		s.halted, s.startSeq, s.replied, s.tool = false, e.Seq, "", ""
		s.onSession, s.modelAsk = "", modelAsk{}
		s.Taken = false
		s.Running, s.Ended, s.turn, s.Compacting = true, "", false, false
		s.run++
		s.Version = "" // this claude has not said what it is
		s.Pending, s.Background = nil, nil
		s.part = nil
	case holder.KindExit, holder.KindDown:
		switch {
		case s.halted: // it was stopped, which said why
		case e.Data == holder.RestartText:
			s.cutBy(e, agent.CutRestart, "it was restarted before the turn ended")
		case e.Kind == holder.KindDown:
			s.cutBy(e, agent.CutHolder, "its holder was told to stop (the machine went down, or the holder was stopped)")
		case s.busy() || s.Cut != nil:
			// An earlier cut not made good yet (a claude that could not go on
			// with the session) is no more finished than a turn that runs.
			s.Cut = &agent.Cut{ID: e.Seq, Kind: agent.CutEnded, Why: "claude ended by itself (" + e.Data + ")", At: e.Time}
		}
		s.halted = true
		s.Taken = false
		s.Running, s.Ended, s.turn, s.Compacting = false, e.Data, false, false
		s.Pending, s.Background = nil, nil
		if e.Kind == holder.KindDown {
			s.Ended = "" // it comes back when its holder does
		}
	case holder.KindStop:
		s.cutBy(e, agent.CutRestart, "it was stopped before the turn ended")
		s.halted = true
		s.Ended = "stopped"
	case holder.KindOutPart, holder.KindInPart:
		k := strings.TrimSuffix(e.Kind, "+")
		if s.part == nil {
			s.part = map[string]string{}
		}
		s.part[k] += e.Data
	case holder.KindOut, holder.KindIn:
		text := e.Data
		if p := s.part[e.Kind]; p != "" {
			text = p + text
			delete(s.part, e.Kind)
		}
		if e.Kind == holder.KindIn {
			s.applyIn(text, e)
		} else {
			s.applyOut(text, e)
		}
	}
}

// Gap is told of journal events that cannot be read (rolled over): a line
// in pieces across it is lost.
func (s *Session) Gap() { s.part, s.gapped = nil, true }

func (s *Session) applyIn(text string, e holder.Event) {
	m, err := Parse(text)
	if err != nil {
		return // comebye wrote it: nothing to learn
	}
	switch m.Type {
	case "user":
		prev, again := s.msgs[m.UUID]
		s.setMsg(m.UUID, func(p *sentMsg) {
			p.queued = p.queued && p.run == s.run
			p.run, p.at = s.run, e.Time
		})
		if again && prev.taken && prev.run == s.run {
			return // a second copy: claude drops it, and no turn starts
		}
		s.turn = true
		s.LastActive = e.Time
		if again {
			return // sent again to a claude that lost it: shown already
		}
		for _, b := range m.Message.Blocks() {
			if b.Type == "text" {
				s.addLine(userLine(b.Text))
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
			s.modelAsk = modelAsk{id: m.RequestID, asked: r.Model}
		}
	case "control_response":
		var r struct {
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(m.Response, &r)
		if s.drop(r.RequestID) {
			s.Answers++
			s.noteAnswered(r.RequestID)
		}
	}
}

func (s *Session) drop(id string) bool {
	for i, p := range s.Pending {
		if p.ID == id {
			s.Pending = append(s.Pending[:i:i], s.Pending[i+1:]...)
			return true
		}
	}
	return false
}

func (s *Session) applyOut(text string, e holder.Event) {
	if s.gapped && !s.halted && !s.Running && s.Ended == "" {
		s.Running = true // it writes: its start was among the lost events
	}
	m, err := Parse(text)
	if err != nil {
		s.Bad++
		return
	}
	if !m.Known() {
		if s.Unknown == nil {
			s.Unknown = map[string]int{}
		}
		s.Unknown[m.Key()]++
		if s.Unknown[m.Key()] == 1 && s.onUnknown != nil {
			s.onUnknown(m.Key(), text)
		}
		return
	}
	switch m.Key() {
	case "system/init":
		s.SessionID, s.Model, s.CWD = m.SessionID, m.Model, m.CWD
		s.onSession = m.SessionID
		s.Version, s.APIKeySource = m.ClaudeCodeVersion, m.APIKeySource
		s.turn = true
		s.LastActive = e.Time
	case "assistant":
		s.turn = true
		s.LastActive = e.Time
		if m.ParentToolUseID != nil && *m.ParentToolUseID != "" {
			return // a subagent's: the work shows, its words do not
		}
		for _, b := range m.Message.Blocks() {
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) != "" {
					s.addLine(b.Text)
				}
			case "tool_use":
				s.tool = toolLine(b.Name, b.Input)
				s.addLine(s.tool)
			}
		}
	case "command_lifecycle":
		switch m.State {
		case "queued":
			s.setMsg(m.CommandUUID, func(p *sentMsg) { p.queued = true })
		case "completed", "cancelled":
			// Its turn is over. A claude started without
			// --replay-user-messages (an older comebye's) says only this.
			s.take(m.CommandUUID)
		}
	case "user", "system/thinking_tokens", "system/compact_boundary":
		if m.IsReplay && !s.turn && m.localOutput() {
			return // what set_model prints: no turn, and nothing ends it
		}
		if m.IsReplay && m.UUID != "" {
			if s.msgs[m.UUID].taken {
				return // a second copy, dropped: it starts nothing
			}
			s.take(m.UUID)
		}
		if m.Type == "user" && (m.ParentToolUseID == nil || *m.ParentToolUseID == "") {
			s.tool = "" // its result
		}
		s.turn = true
		s.LastActive = e.Time
	case "control_response":
		var r struct {
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(m.Response, &r)
		s.replied = r.RequestID
		if a := &s.modelAsk; a.id != "" && a.id == r.RequestID {
			a.answered(m.Response)
			if a.err == "" && a.got != "" {
				s.Model = a.got
			}
		}
	case "result":
		switch {
		case s.halted || !s.busy():
			// Not the end of a turn: claude was told to stop, or could not
			// resume the session.
		case m.signInExpired():
			s.Cut = &agent.Cut{ID: e.Seq, Kind: agent.CutSignIn, Why: "claude's sign-in expired", At: e.Time}
		default:
			s.Cut = nil
		}
		s.turn, s.Compacting, s.tool = false, false, ""
		s.LastResult = m.Subtype
		s.Results++
		s.LastActive = e.Time
		s.endTurn()
	case "control_request":
		var r ToolRequest
		if json.Unmarshal(m.Request, &r) != nil || r.Subtype != "can_use_tool" {
			if s.Unknown == nil {
				s.Unknown = map[string]int{}
			}
			key := "control_request/" + r.Subtype
			s.Unknown[key]++
			if s.Unknown[key] == 1 && s.onUnknown != nil {
				s.onUnknown(key, text)
			}
			return
		}
		s.turn = true
		s.LastActive = e.Time
		s.Pending = append(s.Pending, Pending{ID: m.RequestID, Tool: r, Since: e.Time, SeqSeen: e.Seq})
	case "control_cancel_request":
		s.drop(m.RequestID)
	case "rate_limit_event":
		s.Limits, s.LimitsAt = m.RateLimitInfo, e.Time
	case "system/background_tasks_changed":
		s.Background = nil
		for _, t := range m.Tasks {
			bt := agent.BackgroundTask{Kind: taskKind(t.TaskType), Label: oneLine(t.Description, 60)}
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

func (s *Session) addLine(l string) {
	if s.onLine != nil {
		s.onLine(l)
	}
	s.Lines = append(s.Lines, l)
	if len(s.Lines) > maxLines {
		s.Lines = append([]string(nil), s.Lines[len(s.Lines)-maxLines:]...)
	}
}

// Text is the newest n lines of conversation as one text.
func (s *Session) Text(n int) string {
	lines := s.Lines
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l)
		b.WriteString("\n\n")
	}
	if note := s.Note(); note != "" {
		fmt.Fprintf(&b, "(%s)\n", note)
	}
	return b.String()
}
