package server

import (
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// notReadyTodos is the hub's open sign-in to-dos.
func notReadyTodos(s *Server) []todo.Todo {
	var out []todo.Todo
	for _, t := range s.todos.List(todo.TodoOpen) {
		if t.CreatedByID == notReadyCreator {
			out = append(out, t)
		}
	}
	return out
}

// retryNow lets the hub ask the host again at once (the retry is paced).
func retryNow(s *Server) {
	s.coord.mu.Lock()
	s.coord.notReadyAt = nil
	s.coord.mu.Unlock()
}

// 2026-12-16: four handoffs to a host whose Claude was never signed in.
// Now each is refused by the host before a worktree or pane exists, held as
// a waiting entry, and the user gets ONE to-do with the steps. Signing in
// releases them, one per host per pass, and the to-do closes.
func TestHandoffsHeldUntilSignedIn(t *testing.T) {
	s, peer := afterServer(t)
	peer.numbered = true
	peer.notReady = notReadySignIn
	if s.todos == nil {
		t.Fatal("no to-do store")
	}
	var held []ledger.Entry
	for _, b := range []string{"a", "b", "c", "d"} {
		code, e, queued := capHandoff(t, s, b)
		if code != 200 || !queued || e.Status != ledger.Waiting || e.WaitKind != waitNotReady || !strings.Contains(e.WaitNote, "Claude: not signed in on kube") {
			t.Fatalf("%s: %d queued=%v %+v", b, code, queued, e)
		}
		held = append(held, e)
	}
	if peer.started != 0 {
		t.Fatalf("workers started on a host that is not signed in: %d", peer.started)
	}
	todos := notReadyTodos(s)
	if len(todos) != 1 || todos[0].Question != "Sign in to Claude on kube" || todos[0].Kind != "action" ||
		!strings.Contains(todos[0].Context, "Peers → kube → Claude → Sign in") || !strings.Contains(todos[0].Context, "claude auth login") {
		t.Fatalf("to-dos = %+v", todos)
	}
	olderHostNote(t, todos[0].Context, "comebye handoff start ID", "comebye release ID")

	// Still not signed in: a pass asks the host again (one handoff), and
	// nothing starts, fails or files a second to-do.
	retryNow(s)
	s.observeLedger(nil)
	s.releasing.Wait()
	s.waitBackground()
	for _, e := range held {
		if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Waiting || g.WaitKind != waitNotReady {
			t.Fatalf("after a retry: %+v", g)
		}
	}
	if n := len(notReadyTodos(s)); n != 1 || peer.started != 0 {
		t.Fatalf("after a retry: %d to-dos, %d started", n, peer.started)
	}
	if n := len(peer.saw("POST /api/worker")); n != 5 {
		t.Fatalf("worker calls = %d, want 4 refused handoffs and 1 paced retry", n)
	}

	// The user signs in: the next pass starts one held handoff; the rest
	// follow one per pass.
	peer.mu.Lock()
	peer.notReady = ""
	peer.mu.Unlock()
	for i := 1; i <= len(held); i++ {
		retryNow(s)
		s.observeLedger(nil)
		s.waitBackground()
		running := 0
		for _, e := range held {
			if g, _ := s.ledger.Get(e.ID); g.Status == ledger.Running {
				running++
			}
		}
		if running != i {
			t.Fatalf("pass %d: %d running, want %d", i, running, i)
		}
	}
	s.observeLedger(nil)
	if n := len(notReadyTodos(s)); n != 0 {
		t.Fatalf("the to-do stays open after everything started: %d", n)
	}
}

// A held handoff is not tried while an agent on its host sits on a login
// screen: whatever the check says, the host is not signed in.
func TestHeldHandoffWaitsWhileAPaneShowsALoginScreen(t *testing.T) {
	s, peer := afterServer(t)
	peer.numbered = true
	peer.notReady = notReadySignIn
	_, e, _ := capHandoff(t, s, "a")
	peer.mu.Lock()
	peer.notReady = ""
	peer.mu.Unlock()
	login := []herdr.AgentInfo{{ID: "kube/w1:p1", Host: "kube", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusBlocked, Setup: "sign_in"}}
	retryNow(s)
	if s.notReadyDue(e, login, time.Now()) {
		t.Fatal("due while a pane on kube shows a login screen")
	}
	login[0].Setup = "auto_mode" // Claude's auto-mode question: signed in, so the host can take work
	if !s.notReadyDue(e, login, time.Now()) {
		t.Fatal("not due with nothing on a login screen")
	}
	if s.notReadyDue(e, nil, time.Now()) {
		t.Fatal("due twice in one retry interval")
	}
}

// The user's release starts a held handoff anyway (the check may be wrong).
func TestReleaseStartsAHeldHandoffAnyway(t *testing.T) {
	s, peer := afterServer(t)
	peer.numbered = true
	peer.notReady = notReadySignIn
	_, e, _ := capHandoff(t, s, "a")
	if w := do(s, "POST", "/api/handoffs/"+e.ID+"/release", nil, ""); w.Code != 200 {
		t.Fatalf("release = %d %s", w.Code, w.Body)
	}
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Running {
		t.Fatalf("released = %+v", g)
	}
	s.observeLedger(nil)
	if n := len(notReadyTodos(s)); n != 0 {
		t.Fatalf("to-do left open: %d", n)
	}
}

// A peer keeps no prompt queue: a worker it started on Claude's login screen
// sends its brief back, and the hub queues it for that agent (it is sent
// once the agent is signed in and idle) instead of recording it as lost.
func TestUndeliveredBriefIsQueuedOnTheHub(t *testing.T) {
	s, peer := afterServer(t)
	peer.numbered = true
	// A rendered handoff brief is longer than the 4 KiB agents may queue.
	peer.brief = "Work in /home/k/.worktrees/proj/1 from main.\n" + strings.Repeat("The brief goes on. ", 400)
	code, e, _ := capHandoff(t, s, "a")
	if code != 200 || e.Status != ledger.Running || e.Error != "" {
		t.Fatalf("handoff = %d %+v", code, e)
	}
	q := s.pq.list("", false)
	if len(q) != 1 || q[0].Agent != e.AgentID || q[0].Text != peer.brief || q[0].From != "comebye" || q[0].State != QueuePending {
		t.Fatalf("queue = %+v", q)
	}
}
