package server

import (
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/todo"
)

// The rule under test: an approval item is the user's to approve or turn
// down. A coordinator's done or drop is refused and the host's request stays
// pending; the user's "Not now" (drop) still denies it.
func TestOnlyTheUserClosesAnApprovalItem(t *testing.T) {
	s, _, _ := passkeyServer(t)
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	_, o := fileApproval(t, s, agentHdr("w2:p1"), `{"action":"gpg-unlock","subject":"k"}`)
	if o.Todo == nil {
		t.Fatal("no item")
	}
	state := func() string {
		s.approvals.Mu.Lock()
		defer s.approvals.Mu.Unlock()
		return s.approvals.Find(o.Approval.ID).State
	}
	for _, verb := range []string{"drop", "done"} {
		w := do(s, "POST", "/api/todos/"+o.Todo.ID+"/"+verb, agentHdr("w1:p1"), ``)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "approval_user_only") {
			t.Fatalf("coordinator %s = %d %s", verb, w.Code, w.Body)
		}
		if st := state(); st != todo.ApPending {
			t.Fatalf("after the coordinator's %s the request is %s", verb, st)
		}
		if it, _ := s.todos.Get(o.Todo.ID); it.State != todo.TodoOpen {
			t.Fatalf("after the coordinator's %s the item is %s", verb, it.State)
		}
	}
	if w := do(s, "POST", "/api/todos/"+o.Todo.ID+"/drop", userHdr, ``); w.Code != 200 {
		t.Fatalf("user drop = %d %s", w.Code, w.Body)
	}
	if st := state(); st != todo.ApDenied {
		t.Fatalf("after the user's Not now the request is %s", st)
	}
}
