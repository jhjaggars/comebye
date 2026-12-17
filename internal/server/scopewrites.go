package server

import (
	"net/http"
	"strings"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

// Coordinator scope, slice 3: the write routes. Slice 2 put checkSend (scope,
// then side, then the send guard) on handoffs, prompts, the prompt queue,
// model switches, releases, cancels and loops. These are the other routes an
// agent changes another agent's work with:
//
//   - landings (POST /api/landings, its cancel, and the landing queue's move
//     and skip): the entry being landed;
//   - marks (POST /api/marks, clear, reask, cleanup) and the sweep: the marked
//     agent's project; a sweep by a scoped coordinator only looks at, and
//     marks, the workers in its scope;
//   - to-do actions (answer, done, drop, draft, submit, verdict, undo, keep,
//     dismiss): the project of the agent the item waits on; and a to-do an
//     agent adds that waits on another agent;
//   - plans (POST /api/plans): a plan has no project until handoffs join it
//     (each is checked then), so only a read-only coordinator is refused;
//   - archive and restore: the entry.
//
// A read-only coordinator is refused on all of them (they are writes). The
// user is never refused, and like the rest of checkSend it is off while there
// are no labels (the send guard has no text to look at here).

// scopeWrite is checkSend for a write about project (target the live agent
// concerned, nil when none); it answers the refusal itself.
func (s *Server) scopeWrite(w http.ResponseWriter, r *http.Request, target *herdr.AgentInfo, project string) bool {
	if f := s.checkSend(r.Context(), callerOf(r), target, project, "", "", true); f != nil {
		writeSideRefusal(w, f)
		return false
	}
	return true
}

// scopeWriteAgent is scopeWrite about the agent with fleet id: its live
// project, else its ledger entry's, else fallback.
func (s *Server) scopeWriteAgent(w http.ResponseWriter, r *http.Request, id, fallback string) bool {
	if !callerOf(r).agent() {
		return true
	}
	project, target := s.projectOfID(id)
	if project == "" {
		project = fallback
	}
	return s.scopeWrite(w, r, target, project)
}

// scopeWriteEntry is scopeWrite about a ledger entry: its live agent's
// project when it runs, else the entry's.
func (s *Server) scopeWriteEntry(w http.ResponseWriter, r *http.Request, e ledger.Entry) bool {
	if !callerOf(r).agent() {
		return true
	}
	for _, a := range s.fleet.Agents() {
		if a.ID == e.AgentID && (e.AgentName == "" || a.Name == "" || a.Name == e.AgentName) {
			return s.scopeWrite(w, r, &a, orDefault(s.entryProject(e), s.agentProject(a)))
		}
	}
	return s.scopeWrite(w, r, nil, s.entryProject(e))
}

// scopeWriteTodo is the check on a to-do action (the {id} in the path): the
// project of the agent the item waits on. An item that waits on nobody, or
// on the caller itself, is not about a project (a read-only coordinator is
// still refused: it is a write); one that waits on another coordinator needs
// a reach that contains that coordinator's (checkScope). An unknown id
// passes (the handler answers it).
func (s *Server) scopeWriteTodo(w http.ResponseWriter, r *http.Request) bool {
	c := callerOf(r)
	if !c.agent() || s.todos == nil {
		return true
	}
	it, ok := s.todos.Get(r.PathValue("id"))
	if !ok {
		return true
	}
	if it.Waiting == nil || it.Waiting.ID == "" || it.Waiting.ID == s.replyID(c) {
		return s.scopeWrite(w, r, nil, "")
	}
	if _, retired := s.roles.retiredOf(it.Waiting.ID, it.Waiting.Name); retired {
		// An item waiting on a coordinator the user removed (held: no
		// coordinator in its scope took it): only a coordinator whose reach
		// contains the removed one's may act on it (scopechange.go).
		if rs := s.readScopeOf(r); rs != nil && !rs.coordReads(it.Waiting.ID) {
			writeSideRefusal(w, &sideRefusal{code: "out_of_scope", message: "refused by the scope check: this to-do waits on coordinator " + orDefault(it.Waiting.Name, it.Waiting.ID) + ", whose scope is not inside yours" + scopeAsk})
			return false
		}
		return s.scopeWrite(w, r, nil, "")
	}
	project, target := s.projectOfID(it.Waiting.ID)
	if target == nil && s.waitingIsCoordinator(it.Waiting.ID) {
		project = "" // a coordinator the hub does not see now: still no project
	}
	return s.scopeWrite(w, r, target, project)
}

// scopeWriteWaiting checks a to-do an agent adds that waits on another agent
// (waiting, a host-qualified id; never the caller itself).
func (s *Server) scopeWriteWaiting(w http.ResponseWriter, r *http.Request, waiting string) bool {
	c := callerOf(r)
	if !c.agent() || waiting == "" || waiting == s.replyID(c) {
		return true
	}
	project, target := s.projectOfID(waiting)
	if target == nil && s.waitingIsCoordinator(waiting) {
		project = ""
	}
	return s.scopeWrite(w, r, target, project)
}

// sweepScope is what an agent's sweep may look at: nil when every worker
// (the user, or scope and side are off for this caller). write is false for
// a dry run (a read).
func (s *Server) sweepScope(r *http.Request, write bool) func(project string, a *herdr.AgentInfo) bool {
	c := callerOf(r)
	if !c.agent() || s.labels.get() == nil {
		return nil
	}
	return func(project string, a *herdr.AgentInfo) bool {
		return s.checkSend(r.Context(), c, a, project, "", "", write) == nil
	}
}

// outOfScopeReason is the sweep's reason for a worker it left alone.
const outOfScopeReason = "outside your scope (or side): left for a coordinator whose scope covers it"

// filterSweep moves the candidates and items keep refuses to skipped.
func filterSweep(cands []sweepCandidate, skipped []sweepItem, keep func(string, *herdr.AgentInfo) bool, project func(sweepCandidate) string) ([]sweepCandidate, []sweepItem) {
	if keep == nil {
		return cands, skipped
	}
	var outC []sweepCandidate
	var outS []sweepItem
	for _, c := range cands {
		if keep(project(c), c.agent) {
			outC = append(outC, c)
			continue
		}
		e := c.e
		outS = append(outS, sweepItem{ID: e.AgentID, EntryID: e.ID, Host: e.Host, Name: e.AgentName, Repo: e.RepoName, Branch: e.Branch, Class: SweepSkip, Reason: outOfScopeReason, AdHoc: c.adHoc})
	}
	for _, it := range skipped {
		if keep(it.Repo, nil) {
			outS = append(outS, it)
			continue
		}
		it.Class, it.Reason = SweepSkip, outOfScopeReason
		outS = append(outS, it)
	}
	return outC, outS
}

// scopeVerbs names what a read-only coordinator may not do, for its refusal.
var scopeVerbs = strings.Join([]string{
	"hand off", "prompt", "queue", "switch models", "release, cancel or loop",
	"land or reorder landings", "mark, unmark or sweep", "answer, finish or drop to-dos (or file one that waits on another agent)",
	"make plans", "archive or restore",
}, ", ")
