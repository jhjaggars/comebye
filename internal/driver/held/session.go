package held

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Session is what one agent is doing, read from its holder's journal: what
// comebye sent it (in) and what its program wrote (out), plus the holder's
// own start, exit and stop. The journal is the truth: after a restart of
// comebye, Session is rebuilt by reading it again from the start. Proto reads
// the lines; the fields it sets are those below.
type Session struct {
	// SessionID, Model and Version are what the program last said of itself.
	SessionID string
	Model     string
	Version   string

	// Running: the holder runs the program now (started and not ended).
	Running bool
	// Taken: a terminal runs it now, since TakenAt (takeover.go).
	Taken   bool
	TakenAt time.Time
	// Ended says how the program last ended ("" while it runs or before it ran).
	Ended string
	// Turn: a turn runs.
	Turn bool
	// Cut is the turn that was cut off and not made good since: the next turn
	// that ends clears it. Halted says that the program was told to stop, so
	// what it still writes is no turn's end; Lost that its holder is gone and
	// none has started since.
	Cut    *agent.Cut
	Halted bool
	Lost   bool
	// Pending are the requests the program waits on, oldest first.
	Pending []Pending
	// Background are its running background tasks.
	Background []agent.BackgroundTask
	// Compacting: the program is compacting the conversation.
	Compacting bool
	// LastActive is the time of the newest event that was the agent's own
	// work (or a message to it).
	LastActive time.Time
	// LastResult says how the newest turn ended ("success", else the
	// program's word for it), and Results how many turns have ended.
	LastResult string
	Results    int
	// Interrupts counts the interrupts sent; Answers the requests answered.
	Interrupts int
	Answers    int
	// Lines are the conversation as text, newest last, for Read.
	Lines []string
	// Unknown counts the lines of a type Proto does not know, by type; Bad
	// the lines that are not JSON.
	Unknown map[string]int
	Bad     int
	// Seq is the newest journal event applied.
	Seq uint64
	// StartSeq is the newest start of the program, and Replied the id of the
	// newest request of comebye's it answered (Proto.Probe).
	StartSeq uint64
	Replied  string
	// OnSession is the session the program that runs last said it is on, and
	// Switch the newest switch of its model.
	OnSession string
	Switch    ModelSwitch
	// Tool is the tool the turn runs now, as far as the program has said.
	Tool string
	// Msgs are the messages sent with an id, by id; Took how many of them the
	// program took, Runs the starts of it, and Gapped says part of the journal
	// could not be read.
	Msgs   map[string]SentMsg
	Took   int
	Runs   int
	Gapped bool
	// Unsure: events of the program that runs were missed, so a message it
	// was given and has not taken may be gone (Keeper.Lost).
	Unsure bool
	// X is Proto's own. It is kept over a start of the program (Runs).
	X any

	p           Proto
	answeredIDs []string          // the newest requests answered (requests.go)
	part        map[string]string // a line's pieces so far, by kind (out, in)
	// OnUnknown is told of the first line of each unknown type.
	OnUnknown func(key, line string)
	// onLine is told of each new line of Lines (Watch).
	onLine func(string)
}

// Pending is one request the program waits on.
type Pending struct {
	ID string
	// Tool is the request as the program sent it, Proto's to read. (The name
	// is that of claude's, which are in files of earlier releases.)
	Tool    json.RawMessage
	Since   time.Time
	SeqSeen uint64
	// Until, when set, is when the program goes on without an answer.
	Until *time.Time `json:",omitempty"`
}

// ModelSwitch is the newest switch of the model that was asked of the program
// that runs, and its answer.
type ModelSwitch struct {
	ID, Asked string
	Done      bool
	Got, Err  string // the model it says it runs on now, or why not
	Unknown   bool   // it does not know the model
}

// SentMsg is where one message is.
type SentMsg struct {
	Run    int       // the start of the program it was last written to
	At     time.Time // when it was last written
	Queued bool      // that program said it has read it
	Taken  bool      // the program took it into the conversation
	// Back: the program gave it back untaken at BackAt. Why is set when it can
	// never take it: the reason.
	Back   bool
	BackAt time.Time
	Why    string
}

// SetMsg changes message id's record; a message not seen yet gets one.
func (s *Session) SetMsg(id string, f func(*SentMsg)) {
	if id == "" {
		return
	}
	m := s.Msgs[id]
	f(&m)
	if s.Msgs == nil {
		s.Msgs = map[string]SentMsg{}
	}
	s.Msgs[id] = m
}

// Take notes that the program took message id.
func (s *Session) Take(id string) {
	s.SetMsg(id, func(m *SentMsg) {
		if !m.Taken {
			m.Taken, m.Back = true, false
			s.Took++
		}
	})
}

// Wrote notes that message id was written to the program that runs, and
// returns its record from before.
func (s *Session) Wrote(id string, at time.Time) (prev SentMsg, again bool) {
	prev, again = s.Msgs[id]
	s.SetMsg(id, func(p *SentMsg) {
		p.Queued = p.Queued && p.Run == s.Runs && !p.Back
		p.Back, p.Why = false, ""
		p.Run, p.At = s.Runs, at
	})
	return prev, again
}

// NoteUnknown counts a line Proto does not know, and tells the log once.
func (s *Session) NoteUnknown(key, line string) {
	if s.Unknown == nil {
		s.Unknown = map[string]int{}
	}
	s.Unknown[key]++
	if s.Unknown[key] == 1 && s.OnUnknown != nil {
		s.OnUnknown(key, line)
	}
}

// name is the program's name.
func (s *Session) name() string {
	if s.p == nil {
		return "the agent"
	}
	return s.p.Kind()
}

// maxLines is how many lines of conversation Read can show.
const maxLines = 400

// Status is the agent's status: blocked while the program waits on an answer,
// working while a turn runs (or it compacts), idle between turns, done
// once the program has ended and is not coming back, unknown before it ran. One
// whose turn was cut off is blocked, not idle or done: it is not finished.
// That holds too where the program ended by itself in a turn.
func (s *Session) Status() agent.AgentStatus {
	switch {
	case s.Taken:
		return agent.StatusWorking // the user's, so nothing parks, marks or removes it
	case s.CutOff():
		return agent.StatusBlocked
	case !s.Running && s.Ended != "":
		return agent.StatusDone
	case !s.Running:
		return agent.StatusUnknown
	case len(s.Pending) > 0:
		return agent.StatusBlocked
	case s.Turn || s.Compacting:
		return agent.StatusWorking
	}
	return agent.StatusIdle
}

// Note says what the status alone does not.
func (s *Session) Note() string {
	switch {
	case s.Taken:
		return "taken over in a terminal"
	case s.CutOff() && s.Lost && s.Busy():
		return "cut off in the middle of a turn: " + whyHolderLost
	case s.CutOff() && !s.Running && s.Ended != "":
		return "cut off in the middle of a turn: " + s.Cut.Why + ". Restart it to go on"
	case s.CutOff():
		return "cut off in the middle of a turn: " + s.Cut.Why
	case !s.Running && s.Ended != "":
		return s.name() + " ended: " + s.Ended
	case len(s.Pending) > 0:
		note, _ := s.p.Waits(s.Pending[0])
		return note
	case s.Compacting:
		return "compacting its conversation"
	}
	return ""
}

// Busy: the program runs, and a turn of it is not over.
func (s *Session) Busy() bool {
	return s.Running && (s.Turn || s.Compacting || len(s.Pending) > 0)
}

// CutOff: the agent stands where a turn of it was cut off. One whose program
// ended by itself in that turn (CutEnded) stays so though nothing starts it
// again by itself; one that was stopped on purpose is done.
func (s *Session) CutOff() bool {
	if s.Taken {
		return false
	}
	if s.Busy() {
		return s.Lost
	}
	return s.Cut != nil && (s.Running || s.Ended == "" || s.Cut.Kind == agent.CutEnded)
}

const whyHolderLost = "its holder was lost (killed, or the machine went down)"

// cutBy notes that e cut off the turn that runs, if one does.
func (s *Session) cutBy(e holder.Event, kind, why string) {
	if s.Busy() {
		s.Cut = &agent.Cut{ID: e.Seq, Kind: kind, Why: why, At: e.Time}
	}
}

// Apply reads one journal event.
func (s *Session) Apply(e holder.Event) {
	if e.Seq <= s.Seq && s.Seq != 0 {
		return
	}
	s.Seq, s.Lost = e.Seq, false
	s.expire(e.Time)
	if s.p == nil {
		panic("held: a Session with no Proto")
	}
	switch e.Kind {
	case holder.KindTaken:
		s.Running, s.Ended, s.Turn, s.Compacting = false, "", false, false
		s.Taken, s.TakenAt = true, e.Time
		s.Pending, s.Background, s.part = nil, nil, nil
	case holder.KindStart:
		// Nothing said that the program before it ended: its holder died.
		s.cutBy(e, agent.CutHolder, whyHolderLost)
		s.Halted, s.StartSeq, s.Replied, s.Tool = false, e.Seq, "", ""
		s.OnSession, s.Switch = "", ModelSwitch{}
		s.Taken, s.Unsure = false, false
		s.Running, s.Ended, s.Turn, s.Compacting = true, "", false, false
		s.Runs++
		s.Version = "" // this program has not said what it is
		s.Pending, s.Background = nil, nil
		s.part = nil
	case holder.KindExit, holder.KindDown:
		switch {
		case s.Halted: // it was stopped, which said why
		case e.Data == holder.RestartText:
			s.cutBy(e, agent.CutRestart, "it was restarted before the turn ended")
		case e.Kind == holder.KindDown:
			s.cutBy(e, agent.CutHolder, "its holder was told to stop (the machine went down, or the holder was stopped)")
		case s.Busy() || s.Cut != nil:
			// An earlier cut not made good yet (a program that could not go on
			// with the session) is no more finished than a turn that runs.
			s.Cut = &agent.Cut{ID: e.Seq, Kind: agent.CutEnded, Why: s.name() + " ended by itself (" + e.Data + ")", At: e.Time}
		}
		s.Halted = true
		s.Taken = false
		s.Running, s.Ended, s.Turn, s.Compacting = false, e.Data, false, false
		s.Pending, s.Background = nil, nil
		if e.Kind == holder.KindDown {
			s.Ended = "" // it comes back when its holder does
		}
	case holder.KindStop:
		s.cutBy(e, agent.CutRestart, "it was stopped before the turn ended")
		s.Halted = true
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
			s.p.In(s, text, e)
		} else {
			if s.Gapped && !s.Halted && !s.Running && s.Ended == "" {
				s.Running = true // it writes: its start was among the lost events
			}
			s.p.Out(s, text, e)
		}
	}
}

// Gap is told of journal events that cannot be read (rolled over): a line
// in pieces across it is lost.
func (s *Session) Gap() { s.part, s.Gapped = nil, true }

// Drop takes the request id off those the program waits on.
func (s *Session) Drop(id string) bool {
	for i, p := range s.Pending {
		if p.ID == id {
			s.Pending = append(s.Pending[:i:i], s.Pending[i+1:]...)
			return true
		}
	}
	return false
}

// AddLine adds l to the conversation.
func (s *Session) AddLine(l string) {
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

// NewSession is an empty session of an agent of p.
func NewSession(p Proto) Session { return Session{p: p} }
