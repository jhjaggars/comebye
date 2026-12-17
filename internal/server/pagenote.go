package server

import (
	"encoding/json"
	"net/http"
	"sync"

	"github.com/jhjaggars/comebye/internal/pages"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/vocab"
)

// A Page's chat helper hands findings back with one narrow route:
// POST /api/pages/{id}/note. It can file a to-do that links that Page, and
// nothing else: a followup (the default) waits on nobody; an action or a
// decision waits on the helper itself, so the user's answer is relayed back
// to that chat. The link and the waiter are fixed here, never taken from the
// body. Only the Page's own chat helper (or the user) may call it, so the
// claude helper's allow-list names `comebye pages note`, not the general
// `comebye todo add`. One chat keeps at most pageNoteCap items open.

const (
	pageNoteDetailMax = 4 << 10
	pageNoteCap       = 3
)

// pageNoteKinds are the kinds a note may be.
var pageNoteKinds = map[string]bool{"followup": true, "action": true, "decision": true}

// pageNoteMu makes the cap's count and the add one step, so two notes at
// once cannot both be the third.
var pageNoteMu sync.Mutex

// openNotes counts the open items the helper filed about the Page, leaving
// out one with the same question (filing it again is a duplicate, not new).
func (s *Server) openNotes(page, helper, q string) int {
	n := 0
	for _, it := range s.todos.List(todo.TodoOpen) {
		if it.CreatedByID == helper && it.Page != nil && it.Page.ID == page && it.Question != q {
			n++
		}
	}
	return n
}

func (s *Server) handlePageNote(w http.ResponseWriter, r *http.Request) {
	if s.todoOff(w, r) || s.pagesOff(w, r) {
		return
	}
	var b struct {
		Finding string `json:"finding"`
		Details string `json:"details"`
		Kind    string `json:"kind"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&b); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	bad := func(code, msg string) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": code, "message": msg})
	}
	who := s.pageCaller(r)
	p, ok := s.pages.Get(r.PathValue("id"))
	if !ok || !who.sees(p) {
		pageErr(w, pages.ErrPageNotFound)
		return
	}
	if !who.User && !s.chats.helperOf(p.ID, who.Agent) {
		writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "not_the_helper", "message": "only the chat helper of this Page can file a note about it"})
		return
	}
	q := oneLine(b.Finding, todo.TodoMaxQuestion)
	if q == "" {
		bad("bad_question", "a finding is required")
		return
	}
	if vocab.IsJSONObject(b.Details) {
		bad("context_json", vocab.JSONContextMessage)
		return
	}
	if len(b.Details) > pageNoteDetailMax {
		bad("context_too_large", "the details are limited to 4096 bytes")
		return
	}
	kind := b.Kind
	if kind == "" {
		kind = "followup"
	}
	if !pageNoteKinds[kind] {
		bad("bad_kind", "kind is followup, action or decision")
		return
	}
	page, err := s.pageFor(p.ID, 0)
	if err != nil {
		bad("bad_page", err.Error())
		return
	}
	c := callerOf(r)
	it := todo.Todo{Question: q, Context: block(b.Details, pageNoteDetailMax), Kind: kind, Page: page, CreatedBy: s.by(r, "")}
	helper := ""
	if c.agent() {
		it.Source = todo.SourceAgent
		if c.pane != "" {
			helper = s.replyID(c)
			it.CreatedByID = helper
		}
	}
	if kind != "followup" && helper != "" {
		// The answer goes back to the chat that asked, never to another agent.
		it.Waiting = &todo.TodoAgent{ID: helper, Instance: s.hostInstance(idHost(helper))}
		for _, a := range s.fleet.Agents() {
			if a.ID == helper {
				it.Waiting.Name = a.Name
			}
		}
	}
	pageNoteMu.Lock()
	defer pageNoteMu.Unlock()
	if helper != "" && s.openNotes(p.ID, helper, q) >= pageNoteCap {
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"code": "chat_note_cap",
			"message": "this chat already has 3 open to-dos about the Page: wait until the user answers or closes one, and ask in the chat meanwhile"})
		return
	}
	out, dup, err := s.todos.Add(it)
	if err != nil {
		todoErr(w, err)
		return
	}
	writeJSONStatus(w, http.StatusCreated, map[string]any{"todo": map[string]any{"id": out.ID, "kind": out.Kind}, "duplicate": dup})
}
