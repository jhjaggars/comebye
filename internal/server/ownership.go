package server

import (
	"net/http"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Who may act on a plan or a handoff.
//
// A plan's Page is what the user approves and its workers build from; a
// plan's size, issue and cancelling, and a handoff's release, cancelling,
// loop and standing role, decide what other agents are told and when their
// work starts. Each of these acts only for the user, a recorded
// coordinator, or the agent the work belongs to:
//
//   - a plan's owner (planOwner: its creator, or its shepherd from the
//     set's submit), and for its Page also its planner;
//   - a handoff's requester (ReplyTo), the owner of the plan it belongs
//     to, or the handoff's own worker.
//
// An agent-role caller with no pane is nobody's owner and no coordinator
// (the user's own terminal acts as the user with COMEBYE_LOGIN: see
// ownerAs in internal/cli), and a tagged worker never is
// either. ownerOrCoord is the one check; the handlers below ask it, and so
// does every route that is the user's or a coordinator's alone (with no
// owner: reachCoordinator in the policy table).

// ownerOrCoord: the caller is the user, a recorded coordinator, or one of
// the given owners.
func (s *Server) ownerOrCoord(c caller, owners ...*ledger.Ref) bool {
	if !c.agent() {
		return true
	}
	if c.tagged || c.pane == "" {
		return false
	}
	if s.callerIsCoordinator(c) {
		return true
	}
	me := s.replyID(c)
	for _, o := range owners {
		if o != nil && o.AgentID != "" && o.AgentID == me {
			return true
		}
	}
	return false
}

// selfOrCoord: the caller is the user, a recorded coordinator, or the agent
// with one of the given host-qualified ids. Unlike ownerOrCoord it counts a
// tagged worker and an agent with no pane as themselves: what an agent filed,
// or waits on, is its own to name.
func (s *Server) selfOrCoord(c caller, ids ...string) bool {
	if !c.agent() || s.callerIsCoordinator(c) {
		return true
	}
	me := s.replyID(c)
	for _, id := range ids {
		if id != "" && id == me {
			return true
		}
	}
	return false
}

// setFilers are the agents a decision set is their own to change: the agent
// that filed it, and for a set filed from a report the agent it waits on.
func setFilers(it todo.Todo) []string {
	out := []string{it.CreatedByID}
	if it.Source == todo.SourceReport && it.Waiting != nil {
		out = append(out, it.Waiting.ID)
	}
	return out
}

// planOwners are the agents that own the plan: its owner (planOwner), and
// with planner also the agent of its planner handoff.
func (s *Server) planOwners(p ledger.Plan, planner bool) []*ledger.Ref {
	owner, _ := s.planOwner(p)
	out := []*ledger.Ref{owner}
	if planner && p.Planner != "" {
		if e, ok := s.ledger.Get(p.Planner); ok && e.AgentID != "" {
			out = append(out, &ledger.Ref{AgentID: e.AgentID})
		}
	}
	return out
}

// mayActOnPlan writes 403 not_plan_owner unless the caller may change the
// plan (what says what only they may do).
func (s *Server) mayActOnPlan(w http.ResponseWriter, r *http.Request, p ledger.Plan, planner bool, what string) bool {
	if s.ownerOrCoord(callerOf(r), s.planOwners(p, planner)...) {
		return true
	}
	why := s.planOwnerRefusalTo(r, p, what)
	if why == "" { // no agent owns it
		why = "plan " + safeText(p.ID) + " has no owning agent: " + what
	}
	writeJSONStatus(w, http.StatusForbidden, apiErr("not_plan_owner", why))
	return false
}

// mayActOnHandoff writes 403 not_handoff_owner unless the caller may act on
// the handoff: the user, a coordinator, its requester, its plan's owner or
// its own worker.
func (s *Server) mayActOnHandoff(w http.ResponseWriter, r *http.Request, e ledger.Entry) bool {
	owners := []*ledger.Ref{e.ReplyTo}
	if e.AgentID != "" {
		owners = append(owners, &ledger.Ref{AgentID: e.AgentID})
	}
	if e.PlanID != "" {
		if p, ok := s.ledger.GetPlan(e.PlanID); ok {
			owners = append(owners, s.planOwners(p, false)...)
		}
	}
	if s.ownerOrCoord(callerOf(r), owners...) {
		return true
	}
	writeJSONStatus(w, http.StatusForbidden, apiErr("not_handoff_owner", "handoff "+safeText(e.ID)+" is not yours: only whoever asked for it, its plan's owner, a coordinator or the user releases, cancels, holds, loops or changes its standing role (send them a message with `comebye prompt`)"))
	return false
}
