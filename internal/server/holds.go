package server

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The hold set (issue #154). Something still waits on an agent, or it waits on
// something, so no clock moves it down by itself: the sweep does not mark it,
// the archive clock does not archive it,
// the archive's daily proof does not take it out to mark it, and the
// automatic removal (and the sweep loop's clean-up) does not remove it,
// and the hub does not suggest parking it or park it (parkBlock). Every one
// of those paths asks holdOf, so they all see the same holds:
//
//   - a declared standing role (`comebye handoff --standing`, `comebye
//     standing set`): it stands by for work that comes later;
//   - a hub loop (`comebye loop`): the hub runs it again on its schedule (a
//     loop implies standing);
//   - a background task its session started, or a pending ScheduleWakeup;
//   - an in-session cron (a recurring CronCreate not deleted since: a /loop),
//     read from the whole session file, since a daily cron is far older than
//     the tail the background read looks at;
//   - an open to-do or decision set waiting on it (a follow-up is the
//     user's alone and does not hold), or an open question it filed for the
//     user (the park guard's rule);
//   - a prompt queued for it;
//   - kept by the user: an unmark (ledger.Kept), until the agent's next round
//     of work ends (for an agent with no handoff, the standalone keep:
//     holdEntry).
//
// Background tasks and cron need the agent's session, so they hold only a
// live agent; the rest hold whether the agent is live or not.

// holdFacts is what the holds rest on, gathered once (holdFactsOf).
type holdFacts struct {
	// Background: tasks the session runs in the background, and a pending
	// wakeup (Tool "Wakeup").
	Background []transcript.BackgroundTask
	// Cron: a recurring in-session cron is in force.
	Cron bool
	// Todo: the first open to-do or decision set that waits on the agent.
	Todo *todo.Todo
	// Queued: prompts queued for it.
	Queued int
	// Taken: a terminal has taken the streamed agent over.
	Taken bool
}

// holdReason says what holds e ("" when nothing does). It is pure: the one
// place the hold rules live. Every reason starts "held: ".
func holdReason(e ledger.Entry, f holdFacts) string {
	switch {
	case e.Loop != "":
		return "held: a hub loop runs it (" + loopEveryText(e) + "); `comebye loop clear` takes it off"
	case e.Standing != "":
		return "held: standing (" + clip(e.Standing, 80) + "); `comebye standing clear` ends it"
	case e.Kept != nil:
		return "held: " + keptText(*e.Kept)
	case len(f.Background) > 0:
		return "held: waiting on " + bgWhat(f.Background)
	case f.Cron:
		return "held: an in-session cron is scheduled (a /loop)"
	case f.Todo != nil:
		return "held: " + todoHoldText(*f.Todo)
	case f.Queued > 0:
		return fmt.Sprintf("held: %d %s queued for it", f.Queued, plural(f.Queued, "prompt", "prompts"))
	case f.Taken:
		return "held: it is taken over in a terminal"
	}
	return ""
}

// keptText says who kept the agent, and until when.
func keptText(k ledger.Kept) string {
	by := k.By
	if by == "" {
		by = "the user"
	}
	return "kept by " + by + " (unmarked " + k.At.Local().Format("Jan 2 15:04") + "); a candidate again once its next round of work ends"
}

func todoHoldText(t todo.Todo) string {
	what := "to-do"
	if t.Set != nil {
		what = "decision set"
	}
	if t.Waiting != nil {
		return what + " " + t.ID + " is waiting on it"
	}
	return what + " " + t.ID + " is its open question for the user"
}

// todoHolds: t holds the agent agentID. An open or answered (not yet relayed)
// item that waits on it, unless it is a follow-up (the user's alone; the
// automatic removal's rule, todoNeedsSession), or an open item it filed
// itself that the hub did not file for it (the park guard's "open question").
func todoHolds(t todo.Todo, agentID string) bool {
	if agentID == "" {
		return false
	}
	return todoNeedsSession(t, agentID) ||
		(t.State == todo.TodoOpen && t.CreatedByID == agentID && t.Source != todo.SourceBlocked)
}

// todoHolding is the first to-do that holds agentID (nil: none).
func (s *Server) todoHolding(agentID string) *todo.Todo {
	if s.todos == nil || agentID == "" {
		return nil
	}
	for _, t := range s.todos.List("") {
		if todoHolds(t, agentID) {
			t := t
			return &t
		}
	}
	return nil
}

// todoHoldMap is every agent some to-do holds, from one read of the list.
func (s *Server) todoHoldMap() map[string]*todo.Todo {
	out := map[string]*todo.Todo{}
	if s.todos == nil {
		return out
	}
	for _, t := range s.todos.List("") {
		for _, id := range []string{t.CreatedByID, waitingID(t)} {
			if id != "" && out[id] == nil && todoHolds(t, id) {
				t := t
				out[id] = &t
			}
		}
	}
	return out
}

func waitingID(t todo.Todo) string {
	if t.Waiting == nil {
		return ""
	}
	return t.Waiting.ID
}

// holdOpts says how fresh the session reads must be.
type holdOpts struct {
	// wait reads the session now (a mark or a removal rests on it); without
	// it the last read stands and a fresh one starts in the background.
	wait bool
	// todos, when set, is todoHoldMap read once for many entries.
	todos map[string]*todo.Todo
}

// holdFactsOf gathers the facts for e, whose agent is a (nil: gone).
func (s *Server) holdFactsOf(ctx context.Context, e ledger.Entry, a *herdr.AgentInfo, o holdOpts) holdFacts {
	var f holdFacts
	id := e.AgentID
	if id == "" && a != nil {
		id = a.ID
	}
	if o.todos != nil {
		f.Todo = o.todos[id]
	} else {
		f.Todo = s.todoHolding(id)
	}
	if s.pq != nil && id != "" {
		f.Queued = len(s.pq.list(id, false))
	}
	f.Taken = a != nil && a.Taken != nil
	if a == nil || a.Status == herdr.StatusWorking || a.Status == herdr.StatusBlocked {
		return f // a working agent is held by its work; a gone one has no session
	}
	pane := orDefault(a.PaneID, e.PaneID)
	if o.wait {
		f.Background = s.pendingTasks(ctx, orDefault(e.Host, a.Host), id, pane)
	} else if tasks, known := s.backgroundOf(ctx, ledger.Entry{AgentID: id, PaneID: pane, Host: orDefault(e.Host, a.Host)}, false); known {
		f.Background = tasks
	}
	if len(f.Background) == 0 {
		for _, b := range a.Background { // a peer's own read, passed through
			f.Background = append(f.Background, transcript.BackgroundTask{Tool: b.Kind, Desc: b.Label, Since: b.Since})
		}
	}
	f.Cron = s.cronOf(*a, o.wait)
	return f
}

// holdOf says what holds e, whose agent is a (nil: gone); "" when nothing does.
func (s *Server) holdOf(ctx context.Context, e ledger.Entry, a *herdr.AgentInfo, o holdOpts) string {
	return holdReason(e, s.holdFactsOf(ctx, e, a, o))
}

// holdUnread says that a's session, which alone can say what runs in the
// background or is scheduled, could not be read: "nothing holds it" is then
// not known. Only a claude session can say; a gone or busy agent is not asked.
// A peer's agent carries its owner's answer (AgentInfo.HoldUnread; an older
// peer sends none, and is taken to have read it).
func (s *Server) holdUnread(ctx context.Context, e ledger.Entry, a *herdr.AgentInfo) bool {
	if a == nil || a.Agent != "claude" || a.Status == herdr.StatusWorking || a.Status == herdr.StatusBlocked {
		return false
	}
	host := orDefault(e.Host, a.Host)
	if !s.isLocalHost(host) {
		return a.HoldUnread
	}
	_, known := s.backgroundOf(ctx, ledger.Entry{AgentID: a.ID, PaneID: orDefault(a.PaneID, e.PaneID), Host: host}, true)
	return !known
}

// holdEntry is the entry the holds read for the live agent a: its handoff's,
// else one made from the agent with its standalone keep (an agent started by
// hand, or after its handoffs failed, kept by the user's unmark).
func (s *Server) holdEntry(a herdr.AgentInfo) ledger.Entry {
	if s.ledger == nil || a.ID == "" {
		return ledger.Entry{AgentID: a.ID, PaneID: a.PaneID, Host: a.Host, AgentName: a.Name}
	}
	if e, ok := s.ledger.ByAgent(a.ID); ok {
		return e
	}
	return ledger.Entry{AgentID: a.ID, PaneID: a.PaneID, Host: a.Host, AgentName: a.Name, RemovalState: ledger.RemovalState{Kept: s.ledger.KeptOf(a.ID)}}
}

// ---- in-session cron ----

// cronCache remembers each session file's cron, keyed by its size and mtime,
// so a file is read through again only when it has grown.
type cronCache struct {
	mu sync.Mutex
	m  map[string]cronSeen // session path -> what it said
	// byAgent: agent key -> its last answer, for the agent list (stampCron).
	byAgent map[string]cronAgent
}

type cronSeen struct {
	size  int64
	mtime time.Time
	cron  bool
}

type cronAgent struct {
	at   time.Time
	cron bool
	busy bool
}

// cronAgentTTL is how long an agent-list answer stands before it is read again.
const cronAgentTTL = 2 * time.Minute

// cronOf says whether a's session has an in-session cron in force. A peer's
// agent carries its owner's answer (AgentInfo.Cron); a local one is read from
// its session file (now with wait, else from the last read).
func (s *Server) cronOf(a herdr.AgentInfo, wait bool) bool {
	if !s.isLocalHost(a.Host) {
		return a.Cron
	}
	if wait {
		return s.readCron(a)
	}
	return s.cronStamp(a)
}

// readCron reads a local claude agent's session file for a cron, unless it
// has not changed since the last read.
func (s *Server) readCron(a herdr.AgentInfo) bool {
	if s.cronRead != nil {
		return s.cronRead(a)
	}
	if a.Agent != "claude" {
		return false
	}
	path := s.sessionFileOf(a)
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	c := &s.crons
	c.mu.Lock()
	seen, ok := c.m[path]
	c.mu.Unlock()
	if ok && seen.size == fi.Size() && seen.mtime.Equal(fi.ModTime()) {
		return seen.cron
	}
	cron, _, err := sessionSchedule(path)
	if err != nil {
		return false
	}
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]cronSeen{}
	}
	c.m[path] = cronSeen{size: fi.Size(), mtime: fi.ModTime(), cron: cron}
	c.mu.Unlock()
	return cron
}

// sessionFileOf is a local claude agent's session file ("" when not known).
func (s *Server) sessionFileOf(a herdr.AgentInfo) string {
	if sess := a.AgentSession; sess != nil && sess.Kind == "id" && sess.Value != "" {
		if p := transcript.DefaultResolver.SessionFileByID(sess.Value, a.CWD); p != "" {
			return p
		}
	}
	if s.manager == nil {
		return ""
	}
	p, err := transcript.SessionPath(a, s.manager.Agents())
	if err != nil || !strings.HasSuffix(p, ".jsonl") {
		return ""
	}
	return p
}

// cronStamp is the last answer for a local idle agent; when it is older than
// cronAgentTTL a fresh read starts in the background.
func (s *Server) cronStamp(a herdr.AgentInfo) bool {
	if a.Agent != "claude" && s.cronRead == nil {
		return false
	}
	key := state.AgentKey(&a)
	c := &s.crons
	c.mu.Lock()
	if c.byAgent == nil {
		c.byAgent = map[string]cronAgent{}
	}
	e := c.byAgent[key]
	if !e.busy && time.Since(e.at) > cronAgentTTL {
		e.busy = true
		c.byAgent[key] = e
		s.spawn(func() {
			got := s.readCron(a)
			c.mu.Lock()
			old := c.byAgent[key]
			c.byAgent[key] = cronAgent{at: time.Now(), cron: got}
			c.mu.Unlock()
			if old.cron != got && s.fleet != nil {
				s.fleet.Changed()
			}
		})
	}
	c.mu.Unlock()
	return e.cron
}

// stampCron sets AgentInfo.Cron on this instance's own idle agents, for the
// records a hub reads.
func (s *Server) stampCron(agents []herdr.AgentInfo) {
	for i := range agents {
		a := &agents[i]
		if s.isLocalHost(a.Host) && (a.Status == herdr.StatusIdle || a.Status == herdr.StatusDone) {
			a.Cron = s.cronStamp(*a)
		}
	}
}
