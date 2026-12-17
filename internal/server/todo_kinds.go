package server

import (
	"net/http"

	"github.com/jhjaggars/comebye/internal/todo"
)

// todoHub is the to-do kinds' view of this server (todo.Hub): what closing
// an item of each kind does to the rest of the hub.
type todoHub struct{ s *Server }

func (h todoHub) KickQueued()                 { h.s.kickQueued() }
func (h todoHub) ApprovalNotNow(it todo.Todo) { h.s.approvalClosedByUser(it) }

// refused writes a kind's refusal as the API answers one.
func refused(w http.ResponseWriter, ref *todo.Refusal) {
	writeJSONStatus(w, ref.Status, map[string]string{"code": ref.Code, "message": ref.Message})
}
