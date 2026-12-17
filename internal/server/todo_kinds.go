package server

import (
	"context"
	"net/http"

	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/todo"
)

// todoHub is the to-do kinds' view of this server (todo.Hub): what closing
// an item of each kind does to the rest of the hub.
type todoHub struct{ s *Server }

var _ todo.Hub = todoHub{}

func (h todoHub) KickQueued()                 { h.s.kickQueued() }
func (h todoHub) ApprovalNotNow(it todo.Todo) { h.s.approvalClosedByUser(it) }
func (h todoHub) TagInFlight(id string) bool  { return h.s.ro.TagInFlight(id) }

func (h todoHub) ReleaseBehind(ctx context.Context, it todo.Todo) []rollout.RelHost {
	return h.s.ro.ReleaseBehind(ctx, asItem(it))
}

func (h todoHub) PendingLines(hosts []rollout.RelHost) []string { return h.s.ro.PendingLines(hosts) }

func (h todoHub) AnswerDialog(ctx context.Context, it todo.Todo, text, by string) (todo.Todo, *todo.Refusal) {
	return h.s.answerDialog(ctx, it, text, by)
}

func (h todoHub) NoteSkippedOffline(it todo.Todo, hosts, by string) todo.Todo {
	if got := h.s.ro.NoteSkippedOffline(asItem(it), hosts, by); got.ID != "" {
		if t, ok := h.s.todos.Get(got.ID); ok {
			return t
		}
	}
	return it
}

// refused writes a kind's refusal as the API answers one.
func refused(w http.ResponseWriter, ref *todo.Refusal) {
	writeJSONStatus(w, ref.Status, map[string]string{"code": ref.Code, "message": ref.Message})
}
