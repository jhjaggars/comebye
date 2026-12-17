package server

import (
	"context"
	"net/http"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/provhub"
	"github.com/jhjaggars/comebye/internal/todo"
)

// provServerHub is the provisioning side's view of this server
// (Service.Hub).
type provServerHub struct{ s *Server }

func (h provServerHub) Config() provhub.ServiceConfig {
	return provhub.ServiceConfig{Provision: h.s.cfg.Provision, HubOnly: h.s.cfg.HubOnly}
}

func (h provServerHub) Fleet() *fleet.Fleet   { return h.s.fleet }
func (h provServerHub) Ledger() *ledger.Store { return h.s.ledger }

func (h provServerHub) Audit(e ledger.AuditEvent)               { h.s.auditBy(e) }
func (h provServerHub) By(r *http.Request, given string) string { return h.s.by(r, given) }

func (h provServerHub) Guard(w http.ResponseWriter, r *http.Request, needCSRF bool) bool {
	return h.s.relGuard(w, r, needCSRF)
}

func (h provServerHub) CSRFToken(r *http.Request) string { return h.s.csrfToken(r) }

func (h provServerHub) WakeViews() any { return h.s.wake.views() }
func (h provServerHub) WakeResume()    { h.s.wakeResume() }

func (h provServerHub) HasTodos() bool { return h.s.todos != nil }

func (h provServerHub) AddAutoTodo(question, ctx, kind, source string) error {
	_, _, err := h.s.todos.Add(todo.Todo{Question: question, Context: ctx, Kind: kind, CreatedBy: todo.AutoCreator, Source: source})
	return err
}

// RunProvision is the provisioning side's clock (Service.RunProvision).
func (s *Server) RunProvision(ctx context.Context) { s.ph.RunProvision(ctx) }
