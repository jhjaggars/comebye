package server

import (
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Held for sign-in: a handoff whose host refused to start its kind because
// it is not ready there (readiness.go: Claude not signed in, its first-run
// setup not done, pi without models) is not failed and not started. It
// waits as a `waiting` ledger entry with WaitKind "not_ready", and the hub
// files ONE action to-do for the user per host and kind, "Sign in to Claude
// on HOST", with the exact steps. The hub asks the host again, one held
// handoff per host every notReadyRetry, and never while an agent on that
// host sits on a setup screen; the first that starts lets the rest follow
// on the next passes, and the to-do closes once nothing is held there.
// Several handoffs never start into a login screen: the host refuses each
// before it makes a worktree or a pane.

const (
	waitNotReady = "not_ready"
	// notReadyRetry is how often a host with held handoffs is asked again.
	notReadyRetry = 20 * time.Second
	// notReadyCreator is the CreatedByID of the hub's sign-in to-dos.
	notReadyCreator = "hub:not-ready"
)

// notReadyQuestion is the to-do's question for kind on host.
func notReadyQuestion(kind, reason, host string) string {
	switch {
	case reason == notReadyFirstRun:
		return "Finish " + kindDisplay(kind) + "'s first-run setup on " + host
	case reason == notReadyNoModels:
		return "Set up " + kindDisplay(kind) + "'s models on " + host
	}
	return "Sign in to " + kindDisplay(kind) + " on " + host
}

// heldNote is the waiting entry's note.
func heldNote(kind, reason, host string) string {
	return "held: " + notReadyText(kind, reason) + " on " + host + ". It starts by itself once the host's check passes; To do has the steps."
}

// holdNotReady answers a handoff whose host said its kind is not ready
// (lerr, code agent_not_ready): the queued entry keeps waiting, or a new
// waiting entry is recorded, and the user gets the to-do.
func (s *Server) holdNotReady(b handoffBody, from string, reply *ledger.Ref, queued *ledger.Entry, lerr *launchError) (int, any) {
	kind := lerr.kind
	if kind == "" {
		kind = b.Kind
	}
	note := heldNote(kind, lerr.reason, b.Host)
	var e ledger.Entry
	if queued != nil {
		first := queued.WaitKind != waitNotReady
		if cur, ok := s.ledger.Get(queued.ID); ok {
			s.setWait(cur, waitNotReady, note)
		}
		e, _ = s.ledger.Get(queued.ID)
		if first {
			s.notReadyTodo(b.Host, kind, lerr.reason, e)
		}
	} else {
		branch := strings.TrimSpace(b.Branch)
		q := ledger.Entry{
			Host: b.Host, Repo: filepath.Clean(b.Repo), RepoName: filepath.Base(filepath.Clean(b.Repo)), Branch: branch, Base: strings.TrimSpace(b.Base),
			Kind: b.Kind, From: from, ReplyTo: reply, Status: ledger.Waiting, WaitKind: waitNotReady, WaitNote: note,
		}
		applyRequest(&q, b, false) // AgentName carries the requested worker name until it starts
		added, err := s.ledger.Add(q)
		if err != nil {
			return http.StatusInternalServerError, apiErr("ledger_error", err.Error())
		}
		e = added
		s.notReadyTodo(b.Host, kind, lerr.reason, e)
	}
	log.Printf("handoff %s held: %s", e.ID, note)
	return http.StatusOK, map[string]any{"entry": e, "queued": true, "held": waitNotReady, "note": note}
}

// notReadyTodo files the one to-do for kind on host (an open one with the
// same question is not filed again).
func (s *Server) notReadyTodo(host, kind, reason string, e ledger.Entry) {
	if s.todos == nil {
		return
	}
	t := todo.Todo{
		Question: notReadyQuestion(kind, reason, host),
		Context: "The hub held a handoff to **" + host + "** (" + e.Branch + " in " + dashIf(e.RepoName) + ", `" + e.ID + "`) instead of starting it: " +
			notReadyText(kind, reason) + " there. A worker started now would open on " + kindDisplay(kind) + "'s login or first-run screen and lose its brief.\n\n" +
			readySteps(kind, reason, host, true) + "\n\n" +
			"Every handoff to " + host + " waits until then: `comebye ledger` lists them as waiting. " +
			"If the check is wrong, `comebye handoff start ID` starts one anyway (on a host with an older comebye: `comebye release ID`); `comebye cancel ID` drops one.",
		Kind:        "action",
		CreatedBy:   todo.AutoCreator,
		CreatedByID: notReadyCreator,
	}
	if _, dup, err := s.todos.Add(t); err != nil {
		log.Printf("not ready: to-do for %s on %s: %v", kind, host, err)
	} else if !dup {
		s.Changed(state.ChangedTodos)
	}
}

// notReadyDue says whether held handoff e may be tried again now: its host
// was not asked within notReadyRetry, and no agent there sits on a setup
// screen (a worker that started into one says the host is not ready, what
// ever its check said; the trust and auto-mode questions do not say that).
// It takes the host's turn when it says yes.
func (s *Server) notReadyDue(e ledger.Entry, agents []herdr.AgentInfo, now time.Time) bool {
	for _, a := range agents {
		if a.Setup != "" && a.Setup != dialog.SetupTrust && a.Setup != dialog.SetupAutoMode && sameHost(a.Host, e.Host) {
			return false
		}
	}
	s.coord.mu.Lock()
	defer s.coord.mu.Unlock()
	if s.coord.notReadyAt == nil {
		s.coord.notReadyAt = map[string]time.Time{}
	}
	if last, ok := s.coord.notReadyAt[e.Host]; ok && now.Sub(last) < notReadyRetry {
		return false
	}
	s.coord.notReadyAt[e.Host] = now
	return true
}

// settleNotReadyTodos closes the hub's sign-in to-do of each host that has
// no handoff held for it any more (they started, or were cancelled).
func (s *Server) settleNotReadyTodos() {
	if s.todos == nil || s.ledger == nil {
		return
	}
	held := map[string]bool{}
	for _, e := range s.ledger.Queued() {
		if e.WaitKind == waitNotReady {
			held[e.Host] = true
		}
	}
	for _, t := range s.todos.List(todo.TodoOpen) {
		if t.CreatedByID != notReadyCreator {
			continue
		}
		host := t.Question[strings.LastIndex(t.Question, " on ")+len(" on "):]
		if held[host] {
			continue
		}
		if _, err := s.todos.Close(t.ID, todo.TodoDone, todo.AutoCreator, "nothing is held for "+host+" any more: its check passed and the held handoffs started (or were cancelled)"); err != nil {
			log.Printf("not ready: close %s: %v", t.ID, err)
			continue
		}
		s.Changed(state.ChangedTodos)
	}
}

// queueBrief puts a worker's brief that its host could not deliver (the
// agent sat at its login or first-run screen, and the host keeps no queue)
// on the hub's prompt queue: it is sent once the agent is idle at its prompt,
// and waits as long as the agent shows a setup screen (promptq.go).
func (s *Server) queueBrief(res *workerResult) {
	if s.pq == nil {
		res.PromptError = "the worker started at a dialog, but its brief was not delivered: no prompt queue here to keep it"
		return
	}
	if _, _, err := s.pq.addBrief(QueuedPrompt{Agent: res.Agent.ID, Name: res.Agent.Name, Text: res.Brief, From: "comebye"}); err != nil {
		res.PromptError = "the worker started at a dialog, but its brief could not be queued: " + err.Error()
		return
	}
	res.PromptNote = "the worker started at a dialog (its login or first-run screen): its brief is queued on the hub and is sent once the agent is signed in and idle"
}
