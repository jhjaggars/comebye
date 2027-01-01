package pi

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Reading pi's side of the conversation.
//
// A message has an id only in pi's answer to it: "started" (it began a turn),
// "queued" (it is in pi's follow-up queue) or "handled" (an extension's command
// took it). Afterwards it is told by its text. A queued one is a place in the
// queue (queue_update lists the queue whenever it changes), and is taken when
// that place empties and the user message shows; a message that started a turn
// is the next user message that did not come from the queue. Only then is it in
// pi's session file, and counted as taken.

// extra is what only a pi's session has (held.Session.X).
type extra struct {
	// File is the session's file, Thinking the thinking level.
	File     string
	Thinking string

	run       int       // the start of pi the rest is of
	streaming bool      // between agent_start and agent_settled
	sent      []*prompt // not answered yet
	started   []*prompt // answered "started", its user message not seen yet
	queue     []*prompt // pi's follow-up queue, as it last was; id "" until the answer names it
	leaving   []*prompt // out of the queue, its user message not seen yet
	aborted   []*prompt // not answered when an abort was: pi may still run it
	failed    string    // why the newest answer of the model failed
	clearing  bool      // comebye asked for the queue back (Driver.applied)
	thinkErr  map[string]string
}

// prompt is one message on its way through pi.
type prompt struct {
	id, text string
	taken    bool
	aborted  bool // an abort was sent after it
}

// more is s's extra for the pi that runs.
func more(s *held.Session) *extra {
	x, _ := s.X.(*extra)
	if x == nil {
		x = &extra{}
	}
	if x.run != s.Runs {
		x = &extra{File: x.File, run: s.Runs}
	}
	s.X = x
	return x
}

// stands sets s.Turn: a turn runs, or a message is about to start one.
func (x *extra) stands(s *held.Session) {
	s.Turn = x.streaming || len(x.sent) > 0 || len(x.started) > 0
}

// waiting is how many messages pi has and has not come to.
func (x *extra) waiting() int { return len(x.sent) + len(x.queue) }

func (proto) In(s *held.Session, text string, e holder.Event) {
	l, err := Parse(text)
	if err != nil {
		return // comebye wrote it: nothing to learn
	}
	x := more(s)
	switch l.Type {
	case "prompt":
		_, again := s.Wrote(l.ID, e.Time)
		x.sent = append(x.sent, &prompt{id: l.ID, text: l.words()})
		x.stands(s)
		s.LastActive = e.Time
		if !again {
			s.AddLine(held.UserText(l.words()))
		}
	case "abort":
		s.Interrupts++
		for _, p := range x.sent {
			p.aborted = true
		}
	case "set_model":
		s.Switch = held.ModelSwitch{ID: l.ID, Asked: l.Provider + "/" + l.ModelID}
	case "extension_ui_response":
		if s.Drop(l.ID) {
			s.Answers++
			s.NoteAnswered(l.ID)
		}
	}
}

// Skip are the beginnings of the lines pi writes that the journal leaves out:
// every piece of a message or of a tool's output while it grows, and events that
// say again what others said.
var Skip = []string{`{"type":"message_update"`, `{"type":"message_start"`, `{"type":"tool_execution_update"`, `{"type":"turn_end"`, `{"type":"agent_end"`}

// known are the events that change nothing here.
var known = map[string]bool{"message_start": true, "message_update": true, "tool_execution_update": true, "turn_start": true, "turn_end": true,
	"agent_end": true, "auto_retry_start": true, "auto_retry_end": true, "entry_appended": true, "session_info_changed": true,
	"session": true, "summarization_retry_scheduled": true, "summarization_retry_attempt_start": true, "summarization_retry_finished": true}

func (proto) Out(s *held.Session, text string, e holder.Event) {
	l, err := Parse(text)
	if err != nil {
		s.Bad++
		return
	}
	x := more(s)
	switch l.Type {
	case "response":
		x.response(s, l, e.Time)
	case "queue_update":
		x.queueIs(l.FollowUp)
	case "agent_start":
		x.streaming, x.failed = true, ""
		s.LastActive = e.Time
	case "message_end":
		var m Message
		_ = json.Unmarshal(l.Message, &m)
		s.LastActive = e.Time
		switch m.Role {
		case "user":
			x.user(s, m.text())
		case "assistant":
			x.streaming = true // also where the start of the turn is out of the journal
			if m.Model != "" {
				s.Model = m.Provider + "/" + m.Model
			}
			if x.failed = ""; m.StopReason == "error" {
				x.failed = held.OneLine(held.OrText(m.ErrorMessage, "the model failed"), 300)
			}
			for _, line := range m.lines() {
				s.AddLine(line)
			}
		}
	case "tool_execution_start":
		x.streaming, s.Tool, s.LastActive = true, toolLine(l.ToolName, l.Args), e.Time
	case "tool_execution_end":
		s.Tool, s.LastActive = "", e.Time
	case "compaction_start":
		s.Compacting, s.LastActive = true, e.Time
	case "compaction_end":
		s.Compacting, s.LastActive = false, e.Time
	case "agent_settled":
		if !s.Halted && s.Busy() {
			s.Cut = nil
		}
		for _, p := range x.started {
			s.Take(p.id) // its turn is over, whatever its message became
		}
		x.streaming, x.started = false, nil
		s.Compacting, s.Tool, s.LastActive = false, "", e.Time
		s.Results++
		switch {
		case l.Aborted:
			s.LastResult = "aborted"
		case x.failed != "":
			s.LastResult = "error"
		default:
			s.LastResult = "success"
		}
	case "thinking_level_changed":
		x.Thinking = l.Level
	case "extension_ui_request":
		x.ui(s, l, text, e)
	case "comebye_error": // `comebye pi gone`, in the place of pi
		s.AddLine("(" + l.Error + ")")
	case "extension_error":
		s.AddLine("(an extension failed: " + held.OneLine(l.Error, 300) + ")")
	default:
		if !known[l.Type] {
			s.NoteUnknown(l.Type, text)
		}
	}
	x.stands(s)
}

// response reads the answer to a command.
func (x *extra) response(s *held.Session, l *Line, at time.Time) {
	s.Replied = l.ID
	switch l.Command {
	case "prompt":
		p := take(&x.sent, l.ID)
		if p == nil {
			p = take(&x.aborted, l.ID)
		}
		if p == nil {
			return
		}
		var d struct {
			Disposition string `json:"disposition"`
		}
		_ = json.Unmarshal(l.Data, &d)
		switch {
		case !l.Success:
			s.SetMsg(p.id, func(m *held.SentMsg) {
				m.Back, m.BackAt, m.Why = true, at, held.OneLine(held.OrText(l.Error, "no reason given"), 300)
				if strings.Contains(l.Error, "compact") {
					m.Why = "" // it takes it afterwards
				}
			})
		case d.Disposition == "queued":
			s.SetMsg(p.id, func(m *held.SentMsg) { m.Queued = true })
			x.place(s, p)
		case d.Disposition == "handled":
			s.Take(p.id)
		default:
			s.SetMsg(p.id, func(m *held.SentMsg) { m.Queued = true })
			x.started = append(x.started, p)
		}
	case "get_state":
		var st state
		if !l.Success || json.Unmarshal(l.Data, &st) != nil {
			return
		}
		x.on(s, st.SessionID, st.SessionFile)
		x.Thinking, x.streaming, s.Compacting = st.ThinkingLevel, st.IsStreaming, st.IsCompacting
		if n := st.Model.name(); n != "" {
			s.Model = n
		}
	case "set_model":
		if a := &s.Switch; a.ID != "" && a.ID == l.ID {
			var m model
			_ = json.Unmarshal(l.Data, &m)
			a.Done, a.Got = true, m.name()
			if !l.Success {
				a.Err, a.Got = held.OrText(l.Error, "pi refused it"), ""
				a.Unknown = strings.HasPrefix(l.Error, "Model not found")
			} else if a.Got != "" {
				s.Model = a.Got
			}
		}
	case "set_thinking_level":
		if !l.Success {
			if x.thinkErr == nil {
				x.thinkErr = map[string]string{}
			}
			x.thinkErr[l.ID] = held.OrText(l.Error, "pi refused it")
		}
	case "clear_queue":
		// What it lists came out of the queue and nobody runs it. Another that
		// left the queue just before is on its way into the conversation.
		x.clearing = false
		var d struct {
			FollowUp []string `json:"followUp"`
		}
		_ = json.Unmarshal(l.Data, &d)
		for i := len(x.leaving) - 1; i >= 0; i-- {
			p := x.leaving[i]
			j := slices.Index(d.FollowUp, p.text)
			if j < 0 || p.taken {
				continue
			}
			d.FollowUp = slices.Delete(d.FollowUp, j, j+1)
			x.leaving = slices.Delete(x.leaving, i, i+1)
			if p.id != "" {
				s.SetMsg(p.id, func(m *held.SentMsg) { m.Back, m.BackAt = true, at })
			}
		}
	case "abort":
		x.sent = slices.DeleteFunc(x.sent, func(p *prompt) bool {
			// A command of an extension's was running, and runs no more as far
			// as anyone can tell. Another message pi was still getting ready
			// (an extension looks at it first), and its answer comes later.
			switch {
			case p.aborted && strings.HasPrefix(p.text, "/"):
				s.Take(p.id)
			case p.aborted:
				x.aborted = append(x.aborted, p)
			}
			return p.aborted
		})
	}
}

// take takes the prompt id out of ps, nil when it is not in it.
func take(ps *[]*prompt, id string) *prompt {
	i := slices.IndexFunc(*ps, func(p *prompt) bool { return p.id == id })
	if i < 0 {
		return nil
	}
	p := (*ps)[i]
	*ps = slices.Delete(*ps, i, i+1)
	return p
}

// keptExtra is what held keeps of it beside the journal (held.Keeper).
type keptExtra struct {
	Streaming                              bool         `json:"streaming,omitempty"`
	Sent, Started, Queue, Leaving, Aborted []keptPrompt `json:",omitempty"`
}

type keptPrompt struct {
	ID, Text string
	Taken    bool `json:",omitempty"`
}

func (proto) Keep(s *held.Session) any {
	x := more(s)
	of := func(ps []*prompt) (out []keptPrompt) {
		for _, p := range ps {
			out = append(out, keptPrompt{p.id, p.text, p.taken})
		}
		return out
	}
	return keptExtra{x.streaming, of(x.sent), of(x.started), of(x.queue), of(x.leaving), of(x.aborted)}
}

func (proto) Kept(s *held.Session, b []byte) {
	var k keptExtra
	if json.Unmarshal(b, &k) != nil {
		return
	}
	of := func(ps []keptPrompt) (out []*prompt) {
		for _, p := range ps {
			out = append(out, &prompt{id: p.ID, text: p.Text, taken: p.Taken})
		}
		return out
	}
	x := more(s)
	x.streaming, x.sent, x.started, x.queue, x.leaving, x.aborted = k.Streaming, of(k.Sent), of(k.Started), of(k.Queue), of(k.Leaving), of(k.Aborted)
	x.stands(s)
}

// Lost: what pi was given may have been answered, run or given back meanwhile.
// Its messages are still told by their text when they show, but none makes a
// turn.
func (proto) Lost(s *held.Session) {
	x := more(s)
	for _, ps := range [][]*prompt{x.started, x.sent, x.aborted} {
		x.leaving = append(x.leaving, ps...)
	}
	x.streaming, x.clearing, x.sent, x.started, x.aborted = false, false, nil, nil, nil
	x.stands(s)
}

// on notes the session pi is on.
func (x *extra) on(s *held.Session, id, file string) {
	if id != "" {
		s.SessionID, s.OnSession, x.File = id, id, file
	}
}

// queueIs reads pi's follow-up queue: what it lost was taken out at the front,
// what it gained came at the end.
func (x *extra) queueIs(now []string) {
	gone := 0
	for ; gone < len(x.queue); gone++ {
		rest := x.queue[gone:]
		if len(rest) <= len(now) && slices.EqualFunc(rest, now[:len(rest)], func(p *prompt, t string) bool { return p.text == t }) {
			break
		}
	}
	x.leaving = append(x.leaving, x.queue[:gone]...)
	x.queue = append([]*prompt(nil), x.queue[gone:]...)
	for _, t := range now[len(x.queue):] {
		x.queue = append(x.queue, &prompt{text: t})
	}
}

// place finds the place in the queue that p, answered "queued", got: the one
// with its text, else (pi writes a skill or a template out) the newest that no
// answer named.
func (x *extra) place(s *held.Session, p *prompt) {
	all, found := append(slices.Clone(x.leaving), x.queue...), (*prompt)(nil)
	for _, q := range all {
		if q.id == "" && q.text == p.text {
			found = q
			break
		}
	}
	for i := len(all) - 1; i >= 0 && found == nil; i-- {
		if all[i].id == "" {
			found = all[i]
		}
	}
	if found == nil {
		// Out of the queue and in the conversation before the answer came.
		s.Take(p.id)
		return
	}
	found.id = p.id
	x.settle(s)
}

// user reads a user message in the conversation.
func (x *extra) user(s *held.Session, text string) {
	for _, p := range x.leaving {
		if !p.taken && p.text == text {
			p.taken = true
			x.settle(s)
			return
		}
	}
	for i, p := range x.started {
		if p.text == text || strings.HasPrefix(p.text, "/") {
			s.Take(p.id)
			x.started = slices.Delete(x.started, i, i+1)
			return
		}
	}
	for _, p := range append(slices.Clone(x.sent), x.aborted...) { // the answer is still to come
		if p.text == text {
			s.Take(p.id)
			return
		}
	}
	if len(x.started) > 0 { // an extension rewrote it
		s.Take(x.started[0].id)
		x.started = x.started[1:]
		return
	}
	s.AddLine(held.UserText(text)) // an extension's own
}

// settle takes the messages that left the queue and have shown, once it is known
// whose they are.
func (x *extra) settle(s *held.Session) {
	x.leaving = slices.DeleteFunc(x.leaving, func(p *prompt) bool {
		if p.taken && p.id != "" {
			s.Take(p.id)
		}
		// One with no id yet stays for the answer that names it.
		return p.taken && (p.id != "" || len(x.sent) == 0)
	})
}

// Keys of the status comebye's own extension sets, and the title of the
// question it asks for a screen pi cannot draw (comebye.ts).
const (
	sessionStatus = "comebye.session"
	screenTitle   = "comebye.screen"
)

func (x *extra) ui(s *held.Session, l *Line, text string, e holder.Event) {
	switch l.Method {
	case "select", "confirm", "input", "editor":
		p := held.Pending{ID: l.ID, Tool: json.RawMessage(text), Since: e.Time, SeqSeen: e.Seq}
		if l.Timeout > 0 {
			t := e.Time.Add(time.Duration(l.Timeout) * time.Millisecond)
			p.Until = &t
		}
		s.Pending = append(s.Pending, p)
		s.LastActive = e.Time
	case "setStatus":
		if l.StatusKey == sessionStatus {
			var on struct{ ID, File string }
			if json.Unmarshal([]byte(l.StatusText), &on) == nil {
				x.on(s, on.ID, on.File)
			}
		}
	case "notify":
		if t := strings.TrimSpace(l.words()); t != "" {
			s.AddLine("(an extension: " + held.OneLine(t, 400) + ")")
		}
	case "setWidget", "setTitle", "set_editor_text": // for a terminal
	default:
		s.NoteUnknown("extension_ui_request/"+l.Method, text)
	}
}

// headerID is the session id in the first row of file.
func headerID(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	var h struct{ Type, ID string }
	if err := json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&h); err != nil || h.Type != "session" {
		return "", errors.New(file + " is no session of pi's")
	}
	return h.ID, nil
}
