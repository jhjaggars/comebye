// Package held drives agents that run in holders (internal/holder): each is
// an agent program on a line protocol over its standard input and output,
// with no screen. What is the same for every such program is here: following
// the journal, the agent list, a message sent once, parking and restarting,
// the requests an agent waits on, taking over from a terminal and watching.
// What one program says, and how it is started, is its Proto: claude's
// stream-json (internal/driver/claude) and pi's RPC (internal/driver/pi).
package held

import (
	"context"
	"log"
	"os"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Runtime is the runtime label (AgentInfo.StateLabels["runtime"]) of an agent
// that runs in a holder.
const Runtime = "stream"

// Proto is what one agent program says and is told.
type Proto interface {
	// Kind is the agent kind ("claude"), which is also the program's name in
	// what the user reads, and Label its specs' LabelDriver.
	Kind() string
	Label() string

	// In and Out read one whole line comebye sent and one the program wrote.
	In(s *Session, line string, e holder.Event)
	Out(s *Session, line string, e holder.Event)

	// Message is the line that gives the program message id with text.
	Message(id, text string) string
	// Again reports whether the program drops a second copy of a message it
	// has: one it has not acknowledged may then be written to it again.
	Again() bool
	// Hold says why text must not be written to an agent in state s just now
	// (nil: it may): the message waits with its sender. Refuse is the error of
	// a text the program can never take.
	Hold(s *Session, text string) error
	Refuse(s *Session, text string) error
	// Arrived reports whether message id, last written as m says, is in the
	// conversation the program keeps itself. text is "" when not known.
	Arrived(s holder.Spec, id, text string, m SentMsg) (bool, error)

	// Probe is a line that a program which has read its session answers with
	// id (Session.Replied); it changes nothing between turns.
	Probe(id string) string
	// Stop are the lines that end the turn that runs.
	Stop(s *Session) []string

	// Dialog is a request as the app shows it, Reply the line that answers it
	// with r, and Waits what it is in words: as the agent's note ("asks to use
	// Bash"), and as what a stop would lose.
	Dialog(p Pending) *dialog.Dialog
	Reply(p Pending, r dialog.Reply) (string, error)
	Waits(p Pending) (note, loses string)

	// Info adds to a what only the program knows: its name and version, and
	// its session.
	Info(spec holder.Spec, s *Session, a *agent.AgentInfo)
	// Resume is the command that resumes the session of s, which exists: the
	// program has said that it is on it. ComeBack is the command for an agent
	// whose holder was gone, resumed or started as its session is found. nil
	// leaves the command as it is.
	Resume(s holder.Spec) []string
	ComeBack(s holder.Spec) []string
	// ToSession changes the command of s to session sid.
	ToSession(s *holder.Spec, sid string) error
	// ValidSession reports whether sid can be a session's.
	ValidSession(sid string) bool

	// Terminal is the command, and what its environment has besides, of the
	// agent of s in a terminal: the program's own interface on the same
	// session, which tells exe (this comebye) when it goes to another one
	// (SetSession). dir is the holders directory; program, when set, is the
	// copy the holder will start it on again.
	Terminal(s holder.Spec, dir, exe, program string) (argv, env []string, err error)

	// SessionFile is the file the program keeps its session in, and Row what
	// one line of it says, as Session.Lines has it.
	SessionFile(s holder.Spec) (string, error)
	Row(line []byte) []string
}

// Driver drives the agents of one Proto. The package of the Proto embeds it
// and adds Start, Ready and what only its program can do.
type Driver struct {
	P Proto
	// Dir is the holders directory.
	Dir string
	// Env is added to each agent's environment: what the agent's own comebye
	// CLI needs to find this host's comebye.
	Env []string
	// OnChange is told when an agent's status, dialog or list changes
	// (the state manager's Refresh). Nil: nothing.
	OnChange func()
	// Logf logs; default log.Printf.
	Logf func(format string, args ...any)
	// Poll is how often Run looks for new specs and holders (1 s).
	Poll time.Duration

	// Ready refuses a start that cannot work, before anything is stopped for
	// it.
	Ready func(ctx context.Context) error
	// Applied is called after each journal event of id was read, with no lock
	// held (while the journal is read again from its start: once, after it).
	Applied func(id string)
	// Gated reports whether messages to id wait for something only its
	// driver knows (a fresh start). Nil: never.
	Gated func(id string) bool

	specMu sync.Mutex // held over a change of a spec: read, changed, written
	Mu     sync.Mutex // guards Agents and what is in them
	Agents map[string]*Tracked
	sendMu sync.Map                      // id -> *sync.Mutex: one writer per agent
	halts  sync.Map                      // id -> true while it is parked, resumed or restarted (park.go)
	waits  map[string]*agent.RestartWait // under Mu; SetWaiting
	queued map[string][]queued           // under Mu; messages that wait for their turn to be written (hand)
}

var (
	_ driver.Acknowledger = (*Driver)(nil)
	_ driver.Asker        = (*Driver)(nil)
)

// Log is Logf, with the kind of the agents in front.
func (d *Driver) Log(format string, args ...any) {
	if d.Logf != nil {
		d.Logf(d.P.Kind()+" "+format, args...)
		return
	}
	log.Printf(d.P.Kind()+" "+format, args...)
}

// protos are the protocols of this binary, by their specs' label: who has
// only a spec (a terminal, comebye watch) finds the right one.
var protos = map[string]Proto{}

// Register makes p known, and brings its agents back with its ComeBack after
// their holder was gone.
func Register(p Proto) {
	protos[p.Label()] = p
	holder.ComeBack = func(s holder.Spec) []string {
		if p := ProtoOf(s); p != nil {
			return p.ComeBack(s)
		}
		return nil
	}
}

// ProtoOf is the protocol of the spec's agent, nil when none has it.
func ProtoOf(s holder.Spec) Proto { return protos[s.Labels[LabelDriver]] }

// EnvOf is the value of key in an agent's environment: its spec's, else this
// process's.
func EnvOf(s holder.Spec, key string) string {
	v := os.Getenv(key)
	for _, kv := range s.Env {
		if len(kv) > len(key) && kv[:len(key)] == key && kv[len(key)] == '=' {
			v = kv[len(key)+1:]
		}
	}
	return v
}
