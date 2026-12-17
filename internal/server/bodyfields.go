package server

import (
	"log"
	"net/http"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Fields of a request body that name work beyond the caller's own host: a
// plan, a Page, a handoff, the agent an item waits on. A route whose body
// takes one lists it in its entry in the policy table (policy.fields), and
// its handler asks nameRefusal about the value: the rule for each field is
// here, once.

// bodyField is one such field.
type bodyField uint8

const (
	// fieldPlan: plans span hosts, so a tagged worker never names one. For
	// anyone else, acting on the plan is its owner's or a coordinator's
	// (mayActOnPlan), which the handler asks once it has the plan.
	fieldPlan bodyField = iota + 1
	// fieldPage: a caller names only a Page it sees (pageWho.sees).
	fieldPage
	// fieldHandoff: a tagged worker names only its own host's handoffs.
	fieldHandoff
	// fieldWaiting: an agent may have an item wait on itself or on a
	// coordinator; the user and a coordinator, on anyone.
	fieldWaiting
)

var fieldNames = map[bodyField]string{fieldPlan: "plan", fieldPage: "page", fieldHandoff: "handoff", fieldWaiting: "waiting"}

func (f bodyField) String() string { return fieldNames[f] }

// names reports whether the route's body may name f.
func (p policy) names(f bodyField) bool {
	for _, g := range p.fields {
		if g == f {
			return true
		}
	}
	return false
}

// nameRefusal is why the caller of r may not name value in field f of the
// request's body (what says what it is doing, for the refusal's words), or
// nil when it may. A field the route's entry does not list is refused: the
// table must say what a route's body may reach.
func (s *Server) nameRefusal(r *http.Request, f bodyField, value, what string) *todo.Refusal {
	if !policyOfRequest(r).names(f) {
		log.Printf("policy: %s names %s, which its entry in the policy table does not list", r.Pattern, f)
		return &todo.Refusal{Status: http.StatusInternalServerError, Code: "unlisted_field", Message: "this route's entry in the policy table does not list the field " + f.String()}
	}
	c := callerOf(r)
	switch f {
	case fieldPlan:
		if value != "" && c.tagged {
			return &todo.Refusal{Status: http.StatusForbidden, Code: "worker_forbidden", Message: "a tagged worker cannot " + what + "; ask the coordinator"}
		}
	case fieldHandoff:
		if value != "" && c.tagged {
			var e ledger.Entry
			ok := s.ledger != nil
			if ok {
				e, ok = s.ledger.Get(value)
			}
			if !ok || !c.mayTouch(e.Host) {
				return &todo.Refusal{Status: http.StatusForbidden, Code: "worker_forbidden", Message: "a tagged worker " + what + " only on its own host's handoffs"}
			}
		}
	case fieldPage:
		if p, ok := s.pageOf(value); ok && !s.pageCaller(r).sees(p) {
			// As if there were none: the answer would echo its title.
			return &todo.Refusal{Status: http.StatusBadRequest, Code: "bad_page", Message: "no such Page " + value}
		}
	case fieldWaiting:
		if !s.selfOrCoord(c, value) && !s.waitingIsCoordinator(value) {
			return &todo.Refusal{Status: http.StatusForbidden, Code: "waiting_forbidden", Message: "an agent can have a to-do wait on itself or on the coordinator only"}
		}
	}
	return nil
}

// mayName answers nameRefusal's refusal itself, and reports whether the
// request may go on.
func (s *Server) mayName(w http.ResponseWriter, r *http.Request, f bodyField, value, what string) bool {
	if ref := s.nameRefusal(r, f, value, what); ref != nil {
		refused(w, ref)
		return false
	}
	return true
}
