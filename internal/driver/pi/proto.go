package pi

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Kind is the agent kind of a streamed pi: the same as a herdr one's.
const Kind = "pi"

// The spec labels of a streamed pi, besides held's.
const (
	// DriverLabel is its "driver".
	DriverLabel = "pi-rpc"
	// LabelFile is its session's file: pi names it, with the time it began.
	LabelFile = "session_file"
	// LabelVersion is the version of pi it was last started with by comebye.
	LabelVersion = "pi_version"
	// LabelSaid is the session in which the user has said something: pi has
	// written its file.
	LabelSaid = "session_said"
)

// The kinds of a streamed pi's dialogs: what an extension asks.
const (
	SelectDialog  = "pi-stream-select"
	ConfirmDialog = "pi-stream-confirm"
	TextDialog    = "pi-stream-text"
	// ScreenDialog: an extension wanted to draw a screen of its own, which only
	// a terminal shows.
	ScreenDialog = "pi-stream-screen"
)

// QueueMax is how many messages comebye leaves in pi at a time. pi sets no
// limit itself; what is over it waits in comebye, in order, and goes in as pi
// takes the others.
const QueueMax = 20

// proto is pi's RPC mode, as held drives it.
type proto struct{}

func init() { held.Register(proto{}) }

func (proto) Kind() string  { return Kind }
func (proto) Label() string { return DriverLabel }

func (proto) Message(id, text string) string { return PromptLine(id, text) }

// Again: pi runs a message it is given twice, twice.
func (proto) Again() bool { return false }

// Hold keeps a message back while pi compacts (it refuses it then) and while
// its queue is full or being taken back.
func (proto) Hold(s *held.Session, _ string) error {
	x := more(s)
	switch {
	case s.Compacting:
		return driver.Errorf(http.StatusConflict, "agent_compacting", "the agent is compacting its conversation: try again in a moment")
	case x.clearing || x.waiting() >= QueueMax:
		return driver.Errorf(http.StatusConflict, "queue_full", "%d messages wait in pi's queue already: try again when it has come to some", x.waiting())
	}
	return nil
}

// terminalOnly are pi's own slash commands. Over RPC pi does not know them and
// gives them to the model as words.
var terminalOnly = strings.Fields("settings model tree thinking scoped-models export import share bug copy name session changelog hotkeys fork clone trust login logout new compact resume reload quit")

func (proto) Refuse(_ *held.Session, text string) error {
	if f := strings.Fields(text); len(f) > 0 && strings.HasPrefix(text, "/") && slices.Contains(terminalOnly, f[0][1:]) {
		return driver.Errorf(http.StatusBadRequest, "terminal_command", "pi takes %s only in its terminal: take the agent over (comebye attach) to use it", f[0])
	}
	return nil
}

func (proto) Probe(id string) string { return CommandLine(id, "get_state") }

// Stop takes the queue back, so that its messages are the next turn and not
// stuck behind the abort (pi leaves them there), aborts, and cancels what
// extensions ask: pi does not finish an abort while one of them waits.
func (proto) Stop(s *held.Session) []string {
	out := []string{CommandLine(held.NewRequestID(), "clear_queue"), CommandLine(held.NewRequestID(), "abort")}
	for _, p := range s.Pending {
		out = append(out, cancelLine(p.ID))
	}
	return out
}

// ---- what extensions ask ----

func (proto) Dialog(p held.Pending) *dialog.Dialog {
	l, _ := Parse(string(p.Tool))
	if l == nil {
		l = &Line{}
	}
	var message string
	if l.Method == "confirm" {
		message = l.words()
	}
	d := &dialog.Dialog{Source: held.Runtime, Agent: Kind, Selected: -1, Keys: held.Runtime, Answerable: true, Request: p.ID, CancelLabel: "Cancel"}
	switch {
	case l.Method == "select" && l.Title == screenTitle:
		d.Kind, d.Title, d.CancelLabel = ScreenDialog, "An extension wants its own screen", ""
		d.Question = "Only a terminal can show it. Take the agent over (comebye attach --now AGENT) and ask for it again there, or let the agent go on without it."
	case l.Method == "select":
		d.Kind, d.Title = SelectDialog, held.OrText(l.Title, "An extension asks")
	case l.Method == "confirm":
		d.Kind, d.Title, d.Question, d.CancelLabel = ConfirmDialog, held.OrText(l.Title, "An extension asks"), message, "No"
		d.Options = []dialog.Option{{Label: "Yes"}, {Label: "No"}}
	default: // input, editor
		d.Kind, d.Title = TextDialog, "An extension asks"
		part := dialog.Part{Question: held.OrText(l.Title, "An extension asks for a text"), Hint: l.Placeholder, Text: l.Prefill, Long: l.Method == "editor"}
		d.Question, d.Parts = part.Question, []dialog.Part{part}
	}
	if l.Method == "select" {
		for _, o := range l.Options {
			d.Options = append(d.Options, dialog.Option{Label: o})
		}
	}
	if p.Until != nil {
		d.Note = "The extension goes on without an answer at " + p.Until.UTC().Format("15:04:05") + " UTC."
	}
	if len(l.Prefill) > dialog.MaxReplyText {
		d.Note = strings.TrimSpace(d.Note + " The text is longer than can be sent from here: answer in a terminal (comebye attach --now AGENT).")
	}
	d.Finish()
	sum := sha256.Sum256([]byte(d.Fingerprint + "\x00" + p.ID))
	d.Fingerprint = hex.EncodeToString(sum[:])[:16]
	return d
}

func (pr proto) Reply(p held.Pending, r dialog.Reply) (string, error) {
	d := pr.Dialog(p)
	if p.Until != nil && time.Now().After(*p.Until) {
		return "", held.BadAnswer("the extension went on without an answer")
	}
	if strings.TrimSpace(r.Text) != "" {
		return "", held.BadAnswer("an extension of pi's takes no note with an answer")
	}
	if r.Action == dialog.ActionCancel {
		return cancelLine(p.ID), nil
	}
	if d.Kind == TextDialog {
		if r.Action != dialog.ActionAnswers || len(r.Answers) != 1 || len(r.Answers[0].Picks) > 0 {
			return "", held.BadAnswer("this takes a text (action answers)")
		}
		if len(r.Answers[0].Text) > dialog.MaxReplyText {
			return "", held.BadAnswer("the answer is too long (at most %d bytes)", dialog.MaxReplyText)
		}
		return valueLine(p.ID, r.Answers[0].Text), nil
	}
	if r.Action != dialog.ActionSelect || r.Index < 0 || r.Index >= len(d.Options) {
		return "", held.BadAnswer("choose one of the %d options", len(d.Options))
	}
	if d.Kind == ConfirmDialog {
		return confirmLine(p.ID, r.Index == 0), nil
	}
	return valueLine(p.ID, d.Options[r.Index].Label), nil
}

func (pr proto) Waits(p held.Pending) (note, loses string) {
	d := pr.Dialog(p)
	if d.Kind == ScreenDialog {
		return "an extension wants its own screen: take the agent over to see it", "an extension's screen it waits on you for"
	}
	what := held.OneLine(held.OrText(d.Question, d.Title), 100)
	if d.Kind == ConfirmDialog {
		what = held.OneLine(d.Title, 100)
	}
	return "asks: " + what, "a question of an extension it waits on you for: " + what
}

// ---- the session ----

func (proto) Info(spec holder.Spec, s *held.Session, a *agent.AgentInfo) {
	a.DisplayAgent = "Pi"
	if v := spec.Labels[LabelVersion]; v != "" {
		a.StateLabels["pi_version"] = v
	}
	if x := more(s); x.Thinking != "" {
		a.StateLabels["thinking"] = x.Thinking
	}
	if s.Model == "" {
		if m := held.FlagArg(spec.Argv, "--model"); m != "" {
			a.StateLabels["model"] = m
		}
	}
	if x := more(s); x.failed != "" && !s.Busy() && a.StatusNote == "" {
		a.StatusNote = "its last turn failed: " + x.failed
	}
	if f := spec.Labels[LabelFile]; f != "" {
		a.AgentSession = &agent.AgentSessionInfo{Source: held.Runtime, Agent: Kind, Kind: "path", Value: f}
	}
}

// ValidSession: pi's own are UUIDs, in version 7 form too, and a name of the
// user's (--session-id) is any word.
func (proto) ValidSession(sid string) bool {
	if sid == "" || len(sid) > 128 {
		return false
	}
	for i, r := range sid {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || i > 0 && (r == '-' || r == '_' || r == '.')) {
			return false
		}
	}
	return true
}

func (proto) ToSession(s *holder.Spec, sid string) error {
	argv := sessionArgv(s.Argv, sid, "")
	if argv == nil {
		return errors.New("the agent's command names no session")
	}
	s.Argv, s.Resume = argv, nil
	delete(s.Labels, LabelFile)
	return nil
}

// Resume and ComeBack are the same: pi names the file before it writes it, so
// whether there is one is looked up each time.
func (pr proto) Resume(s holder.Spec) []string { return pr.ComeBack(s) }

// ComeBack is the command that brings s's pi back on its session: by its file
// once there is one (pi writes it with the first message), else by its id,
// which starts it. By the path of a file that is not there, pi would begin
// another session.
func (pr proto) ComeBack(s holder.Spec) []string {
	sid := s.Labels[held.LabelSession]
	if sid == "" {
		return nil
	}
	f, _ := pr.SessionFile(s)
	if fi, err := os.Stat(f); f == "" || err != nil || fi.Size() == 0 {
		f = ""
	}
	if f == "" && goneFile(s) != "" {
		exe, err := os.Executable()
		if err != nil {
			exe = os.Args[0]
		}
		return []string{exe, "pi", "gone", goneFile(s)}
	}
	if p := extensionIn(s.Argv); p != "" {
		_ = writeExtension(p) // pi does not start without it
	}
	return sessionArgv(s.Argv, sid, f)
}

// goneFile is the file of s's session when it was there and is not any more, ""
// otherwise: pi would begin an empty session in its place and not say so.
func goneFile(s holder.Spec) string {
	f, _ := proto{}.SessionFile(s)
	sid := s.Labels[held.LabelSession]
	if sid == "" || s.Labels[LabelSaid] != sid {
		return ""
	}
	if f == "" {
		f = "of " + sid
	} else if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
		return ""
	}
	return f
}

// sessionArgv is argv on session sid, which is in file when that is not "".
func sessionArgv(argv []string, sid, file string) []string {
	out := slices.Clone(argv)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "--session-id" || out[i] == "--session" {
			if out[i], out[i+1] = "--session-id", sid; file != "" {
				out[i], out[i+1] = "--session", file
			}
			return out
		}
	}
	return nil
}

// SessionFile is where s's session is, or will be: what pi said, else the file
// with the session's id where pi keeps them.
func (proto) SessionFile(s holder.Spec) (string, error) {
	if f := s.Labels[LabelFile]; f != "" {
		return f, nil
	}
	return findSession(s, s.Labels[held.LabelSession]), nil
}

// findSession looks for the file of session sid of s's pi.
func findSession(s holder.Spec, sid string) string {
	if !(proto{}).ValidSession(sid) {
		return ""
	}
	dir := held.FlagArg(s.Argv, "--session-dir")
	if dir == "" {
		dir = held.EnvOf(s, "PI_CODING_AGENT_SESSION_DIR")
	}
	pat := filepath.Join(dir, "*_"+sid+".jsonl")
	if dir == "" {
		agentDir := held.EnvOf(s, "PI_CODING_AGENT_DIR")
		if agentDir == "" {
			agentDir = filepath.Join(held.EnvOf(s, "HOME"), ".pi", "agent")
		}
		pat = filepath.Join(agentDir, "sessions", "*", "*_"+sid+".jsonl")
	}
	m, _ := filepath.Glob(pat)
	if len(m) == 0 {
		return ""
	}
	return m[len(m)-1]
}

// Arrived looks for the message in the session's file, and in those of the
// sessions before it. pi keeps no id of it, but the time it read it: the text,
// at or after the moment it was last written to pi. Without that moment nothing
// is found, for the same words may have been said before.
func (proto) Arrived(s holder.Spec, _, text string, m held.SentMsg) (bool, error) {
	if m.At.IsZero() {
		return false, nil
	}
	files := []string{s.Labels[LabelFile]}
	for _, sid := range append(strings.Fields(s.Labels[held.LabelEarlier]), s.Labels[held.LabelSession]) {
		files = append(files, findSession(s, sid))
	}
	slices.Sort(files)
	for _, f := range slices.Compact(files) {
		if f == "" {
			continue
		}
		in, err := says(f, text, m.At)
		if in || err != nil {
			return in, err
		}
	}
	return false, nil
}

// says reports whether the session in file has text as a message of the user,
// read by pi at since or later. One that pi writes out (a skill, a template:
// "/name ...") is any message of that moment.
func says(file, text string, since time.Time) (bool, error) {
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	from := float64(since.UnixMilli())
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		var row struct {
			Message *Message `json:"message"`
		}
		if json.Unmarshal(line, &row) == nil && row.Message != nil && row.Message.Role == "user" && row.Message.Timestamp >= from {
			if row.Message.text() == text || strings.HasPrefix(text, "/") && row.Message.Timestamp < from+5000 {
				return true, nil
			}
		}
		if err != nil {
			return false, nil
		}
	}
}

// Row is what a row of pi's session file says.
func (proto) Row(line []byte) []string {
	var row struct {
		Type    string   `json:"type"`
		Message *Message `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil || row.Message == nil {
		return nil
	}
	switch row.Message.Role {
	case "user":
		return []string{held.UserText(row.Message.text())}
	case "assistant":
		return row.Message.lines()
	}
	return nil
}

// Terminal is the same pi, without --mode rpc. comebye's extension tells exe of
// each session it opens.
func (pr proto) Terminal(s holder.Spec, dir, exe, _ string) (argv, env []string, err error) {
	if f := goneFile(s); f != "" {
		return nil, nil, errors.New(goneText(f))
	}
	argv = pr.ComeBack(s)
	start := StartArgs()
	if len(argv) <= len(start) || !slices.Equal(argv[1:1+len(start)], start) {
		return nil, nil, errors.New("the agent's command is not one this comebye started")
	}
	hook, _ := json.Marshal([]string{exe, "pi", "session", "--holders", dir, s.ID})
	return slices.Delete(argv, 1, 1+len(start)), []string{"COMEBYE_PI_SESSION=" + string(hook)}, nil
}
