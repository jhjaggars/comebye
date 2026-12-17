package server

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/todo"
)

// kindRow is one row of the table of kinds, as the server keeps it: an
// item of the kind, what a coordinator's drop of it answers, and what
// closing it did.
type kindRow struct {
	kind string
	// server makes the server (nil: todoServer's).
	server func(t *testing.T) *Server
	// file makes an item of the kind.
	file func(t *testing.T, s *Server) todo.Todo
	// answer, when set, is the status of a coordinator's answer (ok 1),
	// which a kind the user alone answers refuses.
	answer int
	// coordinator is the status of a coordinator's drop; when it is
	// refused, the user drops the item.
	coordinator int
	// closed checks what closing did (nil: nothing to see).
	closed func(t *testing.T, s *Server, it todo.Todo)
}

// kindRows is the table, one row per kind in todo.Kinds.
var kindRows = []kindRow{
	{kind: "plain", coordinator: 200,
		file: func(t *testing.T, s *Server) todo.Todo {
			return addItem(t, s, todo.Todo{Question: "q", Kind: "decision"})
		}},
	// What a dropped set of a plan does to the plan's waiting handoffs:
	// TestSetPlanDropFailsHandoffs.
	{kind: "set", coordinator: 200,
		file: func(t *testing.T, s *Server) todo.Todo {
			return addItem(t, s, todo.Todo{Question: "q", Kind: "decision", Set: &todo.TodoSet{Decisions: []todo.SetDecision{{ID: "a", Title: "a?"}}}})
		}},
	// Done only once every host runs it: TestReleaseCannotBeClosedBeforeEveryHostRunsIt;
	// done with the offline hosts left behind: TestReleasesAnOfflineHostBlocksAllUpgraded.
	{kind: "release", coordinator: 200,
		file: func(t *testing.T, s *Server) todo.Todo {
			return addItem(t, s, todo.Todo{Question: "Release v0.5.9?", Kind: "release", Release: &rollout.TodoRelease{Version: "v0.5.9", Commit: relSHA, State: rollout.RelPending}})
		}},
	// A verdict closes it done and files a Fix on Needs changes:
	// TestReviewNeedsChangesFilesLinkedFix, TestReviewLooksGoodClosesAndTellsPublisherAfterUndoWindow.
	{kind: "review", coordinator: 200,
		file: func(t *testing.T, s *Server) todo.Todo {
			return addItem(t, s, todo.Todo{Question: "Review the plan", Kind: "review", Page: &todo.TodoPage{ID: "pg_1", Version: 1}})
		}},
	// The user's choice answers the dialog and closes it done; a gone or
	// changed dialog drops it: TestTodoAnswerDrivesBlockedDialog,
	// TestTodoAnswerDialogGone, TestTodoAnswerDialogChanged.
	{kind: "dialog", coordinator: 200,
		file: func(t *testing.T, s *Server) todo.Todo {
			return addItem(t, s, todo.Todo{Question: "home is blocked", Kind: "action", Source: todo.SourceBlocked, CreatedBy: todo.AutoCreator,
				Dialog: &todo.TodoDialog{Fingerprint: "f", Rows: []int{0, 1}}, Waiting: &todo.TodoAgent{ID: "desk/w2:p1"}})
		}},
	// The user's own answer in the app, and one from an agent's pane:
	// TestHardenH4ApprovalBound.
	{kind: "guard", answer: 403, coordinator: 200,
		file: func(t *testing.T, s *Server) todo.Todo {
			return addItem(t, s, todo.Todo{Question: "Allow it?", Kind: "decision", CreatedBy: "hub", CreatedByID: "hub:sendguard",
				Options: []todo.TodoOption{{Label: "Allow it once"}, {Label: "Do not allow it"}},
				Guard:   &todo.TodoGuard{Hash: "h", Sender: "desk/w2:p1", Target: "desk/w3:p1", Hit: "landing"}})
		}},
	{kind: "approval", server: approvalServer, answer: 409, coordinator: 403, file: fileApprovalItem(`{"action":"gpg-unlock","subject":"k"}`),
		closed: func(t *testing.T, s *Server, it todo.Todo) {
			if st := approvalState(s, it.Approval.ID); st != todo.ApDenied {
				t.Fatalf("the user's Not now left the request %s", st)
			}
		}},
	{kind: "push", server: pushServer, answer: 409, coordinator: 403, file: filePushItem,
		closed: func(t *testing.T, s *Server, it todo.Todo) {
			if st := approvalState(s, it.Approval.ID); st != todo.ApDenied {
				t.Fatalf("the user's Not now left the push's approval %s", st)
			}
		}},
}

// approvalServer is a hub with passkeys, and a coordinator.
func approvalServer(t *testing.T) *Server {
	s, _, _ := passkeyServer(t)
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	return s
}

// fileApprovalItem has a host's agent ask for an approval with body.
func fileApprovalItem(body string) func(t *testing.T, s *Server) todo.Todo {
	return func(t *testing.T, s *Server) todo.Todo {
		_, o := fileApproval(t, s, agentHdr("w2:p1"), body)
		if o.Todo == nil {
			t.Fatal("no item")
		}
		it, _ := s.todos.Get(o.Todo.ID)
		return it
	}
}

// pushServer is a hub whose pushes wait for the passkey, a worker with a
// branch to push, and a coordinator.
func pushServer(t *testing.T) *Server {
	s := newPushFix(t).s
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	return s
}

// filePushItem is the worker's `comebye push request`, which files the
// push's approval item.
func filePushItem(t *testing.T, s *Server) todo.Todo {
	var out gateResp
	w := do(s, "POST", "/api/push", agentHdr("w2:p1"), `{}`)
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Code != "approval_required" {
		t.Fatalf("push request = %d %s", w.Code, w.Body)
	}
	s.approvals.Mu.Lock()
	id := s.approvals.Find(out.Approval.ID).TodoID
	s.approvals.Mu.Unlock()
	it, _ := s.todos.Get(id)
	return it
}

// approvalState is where approval id stands.
func approvalState(s *Server, id string) string {
	s.approvals.Mu.Lock()
	defer s.approvals.Mu.Unlock()
	return s.approvals.Find(id).State
}

// addItem files it straight into the store.
func addItem(t *testing.T, s *Server, it todo.Todo) todo.Todo {
	t.Helper()
	out, _, err := s.todos.Add(it)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestTodoKindsTable: for each kind, who may close an item of it (a
// coordinator, or the user only) and what closing it does.
func TestTodoKindsTable(t *testing.T) {
	var names []string
	for _, k := range todo.Kinds {
		names = append(names, k.Rule().Kind)
	}
	for _, row := range kindRows {
		if !slices.Contains(names, row.kind) {
			t.Errorf("row %q is not a kind of todo.Kinds %v", row.kind, names)
		}
		names = slices.DeleteFunc(names, func(n string) bool { return n == row.kind })
	}
	if len(names) > 0 {
		t.Errorf("kinds with no row: %v", names)
	}
	for _, row := range kindRows {
		t.Run(row.kind, func(t *testing.T) {
			var s *Server
			if row.server != nil {
				s = row.server(t)
			} else {
				s, _, _ = todoServer(t)
			}
			it := row.file(t, s)
			if k := todo.KindOf(it).Rule().Kind; k != row.kind {
				t.Fatalf("KindOf = %s", k)
			}
			if row.answer != 0 {
				if w := do(s, "POST", "/api/todos/"+it.ID+"/answer", agentHdr("w1:p1"), `{"text":"ok 1"}`); w.Code != row.answer {
					t.Fatalf("coordinator's answer = %d %s", w.Code, w.Body)
				}
				if got, _ := s.todos.Get(it.ID); got.State != todo.TodoOpen {
					t.Fatalf("refused answer left %s", got.State)
				}
			}
			w := do(s, "POST", "/api/todos/"+it.ID+"/drop", agentHdr("w1:p1"), `{}`)
			if w.Code != row.coordinator {
				t.Fatalf("coordinator's drop = %d %s", w.Code, w.Body)
			}
			if w.Code != 200 {
				if got, _ := s.todos.Get(it.ID); got.State != todo.TodoOpen {
					t.Fatalf("refused drop left %s", got.State)
				}
				if w = do(s, "POST", "/api/todos/"+it.ID+"/drop", userHdr, `{}`); w.Code != 200 {
					t.Fatalf("user's drop = %d %s", w.Code, w.Body)
				}
			}
			got, _ := s.todos.Get(it.ID)
			if got.State != todo.TodoDropped {
				t.Fatalf("state = %s", got.State)
			}
			if row.closed != nil {
				row.closed(t, s, got)
			}
		})
	}
}
