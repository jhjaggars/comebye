package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"time"

	"github.com/jhjaggars/comebye/internal/digest"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// The fresh start of a streamed coordinator (docs/coordinator-reset.md, "Over
// the stream"). Its host sends /clear as a message and the claude that runs
// goes on in a new session, where the SessionStart hook puts the digest
// (internal/driver/claude/clear.go). Without the digest there the agent is put
// back on the session it had: a coordinator that knows nothing is worse than
// one with a full context.
//
// The hub writes down that a fresh start is under way before it asks the host
// (resetFile.Going). A hub that stopped, or lost the host, before the answer
// looks afterwards at which session the coordinator is on, and records the
// fresh start or tells the user that there was none.

// onSessionNow puts the streamed agent a on the session it is on by now, as the
// cached list may be behind, and reports whether a fresh start is under way.
func (s *Server) onSessionNow(a *herdr.AgentInfo) (clearing bool) {
	if !isStreamed(*a) || a.Agent != "claude" || s.cfg.Stream.Driver == nil || a.AgentSession == nil {
		return false
	}
	sid, clearing, ok := s.cfg.Stream.Driver.SessionNow(a.PaneID)
	if ok {
		as := *a.AgentSession
		as.Value, a.AgentSession = sid, &as
	}
	return clearing
}

// digestLanded reports whether a's session holds the digest.
func (s *Server) digestLanded(a herdr.AgentInfo) bool {
	p, err := transcript.SessionPath(a, nil)
	if err != nil {
		return false
	}
	ok, _ := transcript.FileContains(p, []byte(digest.Marker))
	return ok
}

// resetStreamed is resetLocal for the streamed agent a, whose session passed
// the checks; tokens is its context.
func (s *Server) resetStreamed(ctx context.Context, a herdr.AgentInfo, tokens int) (int, any) {
	if !s.restart.begin(a.PaneID) {
		return failJSON(http.StatusConflict, "restart_running", "a restart of the agent is under way")
	}
	defer s.restart.end(a.PaneID)
	if s.sendingTo(a.PaneID) {
		return failJSON(http.StatusConflict, "queued", "a message is on its way to the agent: a fresh start waits until it is delivered")
	}
	ctx, cancel := driveCtx(ctx)
	defer cancel()
	s.recordTyped(ctx, a, "/clear")
	got, err := s.cfg.Stream.Driver.Clear(ctx, a.PaneID, s.resetWait, s.digestLanded)
	if s.manager != nil {
		s.manager.Refresh()
	}
	if err != nil {
		return driverFail(err)
	}
	return http.StatusOK, map[string]any{
		"agent": map[string]string{"pane_id": a.PaneID, "name": a.Name}, "tokens": tokens,
		"session_before": got.Before, "session_after": got.After, "renamed": false, "digest_landed": true,
	}
}

// driverFail is a driver's error as a JSON answer; busy is what the same
// refusal is called for a herdr agent.
func driverFail(err error) (int, any) {
	var de *driver.Error
	if !errors.As(err, &de) {
		return failJSON(http.StatusBadGateway, "stream_failed", errMessage(err))
	}
	code := de.Code
	if code == held.CodeBusy {
		code = "agent_busy"
	}
	return failJSON(de.Status, code, de.Message)
}

// clearAgain spaces the tries to finish one fresh start.
const clearAgain = time.Minute

// followClears finishes the fresh starts an earlier comebye began. tried is
// when each was last tried.
func (s *Server) followClears(tried map[string]time.Time) {
	d := s.cfg.Stream.Driver
	for _, id := range d.Clearing() {
		if time.Since(tried[id]) < clearAgain {
			continue
		}
		if !s.restart.begin(id) {
			continue
		}
		tried[id] = time.Now()
		s.spawn(func() {
			defer s.restart.end(id)
			ctx, cancel := driveCtx(context.Background())
			defer cancel()
			got, err := d.FinishClear(ctx, id, s.resetWait, s.digestLanded)
			if err != nil {
				log.Printf("coordinator reset: %s, whose fresh start was cut short: %v", id, err)
			} else {
				log.Printf("coordinator reset: %s went on as session %s: its fresh start was finished", id, shortID(got.After))
			}
			if s.manager != nil {
				s.manager.Refresh()
			}
			s.fleet.Changed()
		})
	}
}

// ---- on the hub ----

// resetGoing is a fresh start whose end is not known yet.
type resetGoing struct {
	At      time.Time `json:"at"`
	Name    string    `json:"name,omitempty"`
	By      string    `json:"by"`
	Trigger string    `json:"trigger"`
	Tokens  int       `json:"tokens,omitempty"`
	Session string    `json:"session"` // the one it leaves
}

// notKnown reports whether a host's answer to a reset leaves open what became
// of it.
func notKnown(status int, code string) bool {
	return status == http.StatusGatewayTimeout || code == held.CodeNotBack || code == "reset_running"
}

// settleGoing finds out what became of the fresh starts whose answer the hub
// did not get.
func (s *Server) settleGoing(ctx context.Context, agents []herdr.AgentInfo) {
	if s.resets == nil {
		return
	}
	for id, g := range s.resets.get().Going {
		var a *herdr.AgentInfo
		for i := range agents {
			if agents[i].ID == id {
				a = &agents[i]
			}
		}
		if a == nil {
			if time.Since(g.At) > resetDueTTL {
				_ = s.resets.update(func(f *resetFile) { delete(f.Going, id) }) // gone
			}
			continue
		}
		if !s.resets.begin(id) {
			continue // asked just now
		}
		// It may have ended since the copy was made.
		if now, ok := s.resets.get().Going[id]; ok && now == g {
			s.settleOne(ctx, *a, g)
		}
		s.resets.end(id)
	}
}

func (s *Server) settleOne(ctx context.Context, a herdr.AgentInfo, g resetGoing) {
	ci, err := s.coordinatorContext(ctx, a)
	if err != nil || ci.Clearing || ci.Session == "" {
		return // looked at again
	}
	if ci.Session != g.Session && ci.Digest {
		s.recordReset(a, ResetRecord{At: g.At, AgentID: a.ID, Name: a.Name, By: g.By, Trigger: g.Trigger, Tokens: g.Tokens,
			SessionBefore: g.Session, SessionAfter: ci.Session, DigestLanded: true})
		return
	}
	s.resetFailed(a, g, "comebye was stopped, or did not reach the agent's host, while it was under way", true)
}

// resetFailed notes a fresh start that did not happen; the agent goes on with
// the session it had. tell files it for the user: nobody waits for the answer.
func (s *Server) resetFailed(a herdr.AgentInfo, g resetGoing, why string, tell bool) {
	if err := s.resets.update(func(f *resetFile) {
		delete(f.Going, a.ID)
		if d, ok := f.Due[a.ID]; ok {
			now := time.Now().UTC()
			d.Why, d.Failed = why, &now
			f.Due[a.ID] = d
		}
	}); err != nil {
		log.Printf("coordinator reset: %v", err)
	}
	s.auditBy(ledger.AuditEvent{By: g.By, Action: "coordinator.reset", Host: a.Host, OK: false,
		Detail: fmt.Sprintf("%s (%s) was not cleared (%s): %s", a.Name, a.ID, g.Trigger, why)})
	if !tell || s.todos == nil {
		return
	}
	it := todo.Todo{
		Question: oneLine("The fresh start of "+orDefault(a.Name, a.ID)+" did not work: it goes on with its old conversation", todo.TodoMaxQuestion),
		Context:  clip(why+".\n\nNothing is lost. Try it again from its menu (Fresh start), or with `comebye coordinator reset`. `comebye coordinator status --refresh` shows the size of its context.", todo.TodoMaxContext),
		Kind:     "fix", CreatedBy: todo.AutoCreator, Source: "coordinator-reset",
		Links: []todo.TodoLink{{Label: "Open " + orDefault(a.Name, a.ID), URL: "/#/agent/" + a.ID}},
	}
	if _, _, err := s.todos.Add(it); err != nil {
		log.Printf("coordinator reset: the to-do about %s: %v", a.ID, err)
	}
}

// agentMoved: what is due and under way, and the past fresh starts.
func (s *resetStore) agentMoved(from, to, name string, at time.Time) error {
	if s == nil {
		return nil
	}
	f := s.get()
	d, due := f.Due[from]
	g, going := f.Going[from]
	due = due && (d.Name == "" || d.Name == name)
	going = going && (g.Name == "" || g.Name == name) && !g.At.After(at)
	mine := func(r ResetRecord) bool {
		return r.AgentID == from && (r.Name == "" || r.Name == name) && !r.At.After(at)
	}
	past := f.Last != nil && mine(*f.Last)
	for _, r := range f.History {
		past = past || mine(r)
	}
	if !due && !going && !past {
		return nil
	}
	return s.update(func(f *resetFile) {
		if due {
			delete(f.Due, from)
			f.Due[to] = d
		}
		if going {
			delete(f.Going, from)
			f.Going[to] = g
		}
		if f.Last != nil && mine(*f.Last) {
			l := *f.Last
			l.AgentID = to
			f.Last = &l
		}
		h := append([]ResetRecord(nil), f.History...)
		for i := range h {
			if mine(h[i]) {
				h[i].AgentID = to
			}
		}
		f.History = h
	})
}

// agentMoved: the notices owed to a coordinator go where it went.
func (r *blockedRelay) agentMoved(from, to, name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ep := range r.eps {
		if ep.to.AgentID == from && (ep.to.Name == "" || ep.to.Name == name) {
			ep.to.AgentID = to
		}
	}
}

// coordDirOf is p when it is a directory comebye itself starts coordinators
// in, which lies outside the launch roots.
func (s *Server) coordDirOf(p string) (string, bool) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil || p == "" {
		return "", false
	}
	if real == s.coordinatorDir() {
		return real, true
	}
	if s.cfg.StateDir == "" {
		return "", false
	}
	base, err := filepath.EvalSymlinks(filepath.Join(s.cfg.StateDir, "coordinators"))
	return real, err == nil && filepath.Dir(real) == base
}
