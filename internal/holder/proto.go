package holder

import "time"

// The holder's protocol: JSON lines over the holder's unix socket
// (<dir>/<id>.sock, mode 0600 in a 0700 directory: this user only).
//
// A holder outlives the comebye that started it: after an upgrade, the new
// comebye talks to holders still running the old binary, and may talk to
// them for as long as their agents run. So the protocol carries a version,
// and these rules hold in every version:
//
//   - Each request is one JSON object on one line, with "v" (the client's
//     version) and "op"; each answer is one JSON object on one line.
//   - Either side ignores fields it does not know.
//   - "hello" exists in every version and answers the holder's version
//     ("proto") and the ops it serves ("ops"). A client uses only ops the
//     holder lists; one it lacks is ErrUnsupported, never a guess.
//   - An op the holder does not know is answered {"ok":false,
//     "code":"unsupported"} and the connection stays open.
//   - An op keeps its meaning and its fields: a later version adds fields
//     and ops, and changes none. A holder also answers clients older than
//     itself, so a downgrade works too.
//
// Version 1 (this one) has:
//
//	hello                       -> {"ok":true,"proto":1,"ops":[...],"status":{...}}
//	read {"after":N,"follow":b} -> {"ok":true,"first":F,"last":L}, then one line per
//	                               event {"ev":{...}}, with {"gap":{"from":A,"to":B}}
//	                               where numbers cannot be had (rolled over or damaged);
//	                               without follow it ends with {"end":true} and the
//	                               connection takes the next request; with follow it
//	                               streams until the agent ends or the client hangs up
//	send {"text":"..."}         -> {"ok":true,"seq":N}: the text and a newline to the
//	                               agent's standard input
//	stop                        -> {"ok":true}: the agent is stopped and not started again
//
// and, listed in hello's ops by holders that have it (a client checks the
// list, so the version stays 1):
//
//	write {"text":"...","more":b} -> {"ok":true,"seq":N}: send's, for a line longer than
//	                               one event: with more, the text is a piece written as
//	                               it is (journalled in+), and the line goes on in the
//	                               next write; without, it is the last piece, and a
//	                               newline follows it. One client writes a line's pieces
//	                               one after the other (the claude driver serialises its
//	                               writes to an agent).
//
//	take {"after":N}            -> {"ok":true,"env":[...]}: the agent is stopped for a
//	                               terminal that holds its lock (term.go), and env is
//	                               the environment it ran in ("program", when set, is
//	                               what it will be started on again: move.go). "moved" when the journal
//	                               has an event after N (the caller decided on what it
//	                               had read: it reads on and asks again), "not_yours"
//	                               when no terminal holds the lock or the caller is an
//	                               agent. The holder starts the agent again when the
//	                               lock is let go
//
//	park {"after":N,"force":b}  -> {"ok":true}: the agent is stopped and kept: its spec
//	                               says parked, so nothing starts it until its state is
//	                               run again. "moved" when the journal has an event
//	                               after N, unless force
//	restart {"after":N,"force":b} -> {"ok":true}: the agent is stopped and the holder
//	                               ends; the spec still says run, so the holders'
//	                               service starts both again, with the comebye that is
//	                               installed then. "moved" as park's
//
// and journals an output line longer than one event as out+ (err+) pieces
// before its last piece (journal.go), so a reader joins them exactly.

// Proto is the protocol version this binary speaks.
const Proto = 1

// MinProto is the oldest holder version this binary can talk to.
const MinProto = 1

// Ops are the ops a holder of this version serves.
var Ops = []string{"hello", "read", "send", "stop", "take", "write", "park", "restart"}

// Request is one request to a holder.
type Request struct {
	V      int    `json:"v"`
	Op     string `json:"op"`
	After  uint64 `json:"after,omitempty"`
	Follow bool   `json:"follow,omitempty"`
	Text   string `json:"text,omitempty"`
	More   bool   `json:"more,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

// Gap is a run of event numbers a reader cannot have: rolled out of the
// journal by its size limit, or damaged.
type Gap struct {
	From uint64 `json:"from"`
	To   uint64 `json:"to"`
}

// Status is what a holder says about itself and its agent.
type Status struct {
	ID        string    `json:"id"`
	Version   string    `json:"version,omitempty"` // the holder's comebye version
	HolderPID int       `json:"holder_pid"`
	AgentPID  int       `json:"agent_pid,omitempty"`
	State     string    `json:"state"` // running, exited, stopping, taken (a terminal runs it)
	Started   time.Time `json:"started"`
	Argv      []string  `json:"argv,omitempty"`
	Last      uint64    `json:"last"`    // the last event's number
	Damaged   int       `json:"damaged"` // damaged records found at start
}

// Answer is one line from a holder; which fields are set depends on the op.
type Answer struct {
	V     int      `json:"v,omitempty"`
	OK    bool     `json:"ok,omitempty"`
	Code  string   `json:"code,omitempty"`
	Error string   `json:"error,omitempty"`
	Proto int      `json:"proto,omitempty"`
	Ops   []string `json:"ops,omitempty"`
	// Status answers hello.
	Status *Status `json:"status,omitempty"`
	// First and Last head a read: the oldest and newest numbers kept.
	First uint64 `json:"first,omitempty"`
	Last  uint64 `json:"last,omitempty"`
	Seq   uint64 `json:"seq,omitempty"`
	// Env answers take, and Program, when set, the program the holder will
	// start the agent on again, where that is not the spec's (move.go).
	Env     []string `json:"env,omitempty"`
	Program string   `json:"program,omitempty"`
	Ev      *Event   `json:"ev,omitempty"`
	Gap     *Gap     `json:"gap,omitempty"`
	End     bool     `json:"end,omitempty"`
}
