package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Requests: the permissions, questions and plan approvals of an agent that
// asks by request id (driver.Asker: a streamed claude or pi, docs/agents.md
// "Claude over the stream" and "Pi over the stream").
//
//	GET  /api/agents/{target}/dialog → {"dialog": oldest|null, "requests": [Dialog]}
//	POST /api/agents/{target}/answer   {"request","action","index","answers","text","fingerprint"}
//
// Each is data with an id, not a screen to read, so there is no threshold
// and no guess: the hub files one to-do item per request as soon as it sees
// it (AgentInfo.Requests), the chat's answer card shows the same one, and
// an answer from either goes to that id. A request that was answered, or
// that the agent gave up, takes no answer (already_answered, request_gone), and
// nothing else gets it. Who may answer is as for any dialog: the two routes
// are the user's alone (policy.go).
//
// Nothing here is the only copy: the request is in the holder's journal and
// the item in the to-do store, so a restart loses neither.

func serveRequests(ctx context.Context, w http.ResponseWriter, drv driver.Asker, a herdr.AgentInfo) {
	all, err := drv.Requests(ctx, a)
	if err != nil {
		writeError(w, err)
		return
	}
	var first *dialog.Dialog
	if len(all) > 0 {
		first = all[0]
	} else {
		all = []*dialog.Dialog{}
	}
	writeJSON(w, map[string]any{"dialog": first, "requests": all})
}

// answerRequest answers the request body names, by its id, or by its
// fingerprint (which covers the id) from a client that knows no ids. With
// both, the fingerprint must match: the options are numbered as that client
// saw them.
func answerRequest(ctx context.Context, drv driver.Asker, a herdr.AgentInfo, body answerBody) (int, any) {
	if body.Request == "" && body.Fingerprint == "" {
		return http.StatusBadRequest, map[string]string{"code": "bad_answer", "message": "request (the request's id) is required"}
	}
	all, err := drv.Requests(ctx, a)
	if err != nil {
		return errorBody(err)
	}
	var d *dialog.Dialog
	for _, q := range all {
		if q.Request == body.Request || body.Request == "" && q.Fingerprint == body.Fingerprint {
			d = q
			break
		}
	}
	id := body.Request
	switch {
	case d == nil && id == "" && len(all) == 0:
		return http.StatusConflict, map[string]any{"code": "no_dialog", "message": "the agent is not waiting on a dialog", "dialog": nil}
	case d == nil && id == "":
		return http.StatusConflict, map[string]any{"code": "dialog_changed", "message": "the question changed", "dialog": all[0]}
	case d != nil && body.Fingerprint != "" && d.Fingerprint != body.Fingerprint:
		return http.StatusConflict, map[string]any{"code": "dialog_changed", "message": "the request reads differently now: check it and answer again", "dialog": d}
	case d != nil:
		id = d.Request
	}
	// Reply has the last word on an id that is not waited on (d nil).
	if err := drv.Reply(ctx, a, dialog.Reply{Request: id, Action: body.Action, Index: body.Index, Answers: body.Answers, Text: body.Text}); err != nil {
		return errorBody(err)
	}
	return http.StatusOK, map[string]any{"ok": true}
}

// handleHostAnswer is POST /api/hosts/{host}/agents/{target}/answer: the
// host's own answer endpoint, and the hub's to-do item closed with it.
func (s *Server) handleHostAnswer(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("host") == s.fleet.LocalName() { // handleAnswer does it
			next(w, r)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		sw := &statusWriter{ResponseWriter: w}
		next(sw, r)
		var body answerBody
		if (sw.status == 0 || sw.status == http.StatusOK) && json.Unmarshal(raw, &body) == nil {
			s.requestAnswered(body, s.by(r, ""))
		}
	}
}

// requestAnswered closes the to-do item of a request the user just answered.
func (s *Server) requestAnswered(body answerBody, by string) (todo.Todo, bool) {
	if s.todos == nil || body.Request == "" {
		return todo.Todo{}, false
	}
	r := dialog.Reply{Request: body.Request, Action: body.Action, Index: body.Index, Answers: body.Answers, Text: body.Text}
	it, found, err := s.todos.RequestAnswered(body.Request, by, func(it todo.Todo) string {
		return block(it.Dialog.Request.Describe(r), todo.TodoMaxAnswer)
	})
	if err != nil {
		log.Printf("requests: to-do of %s: %v", body.Request, err)
	}
	if found {
		s.Changed(state.ChangedTodos)
	}
	return it, found
}

// answerRequestTodo sends the user's answer to a request's item to its
// agent, by the request's id, and closes the item; it returns the item as it
// then stands, or why nothing was sent.
func (s *Server) answerRequestTodo(ctx context.Context, it todo.Todo, reply dialog.Reply, by string) (todo.Todo, *todo.Refusal) {
	id := it.RequestID()
	refuse := func(status int, code, msg string) (todo.Todo, *todo.Refusal) {
		return it, &todo.Refusal{Status: status, Code: code, Message: msg}
	}
	if !it.Active() {
		return refuse(http.StatusConflict, "already_answered", "this was already answered or closed: nothing was sent")
	}
	if reply.Request != "" && reply.Request != id {
		return refuse(http.StatusBadRequest, "bad_answer", "the answer names another request")
	}
	a, found := s.blockedAgent(it.Waiting.ID)
	if !found {
		// Its host may only be out of sight: the item stays until the agent
		// list says the request is gone (requestTodoStep).
		return refuse(http.StatusConflict, "agent_gone", "the agent is not in the list now: nothing was sent")
	}
	body := answerBody{Request: id, Action: reply.Action, Index: reply.Index, Answers: reply.Answers, Text: reply.Text, Fingerprint: it.Dialog.Fingerprint}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	status, resp := s.sendDialogAnswer(ctx, a, body)
	if status == http.StatusOK {
		out, _ := s.requestAnswered(body, by)
		return out, nil
	}
	code, msg := respCode(resp)
	switch code {
	case "already_answered":
		s.dropBlocked(it.ID, "it was already answered")
	case "request_gone", "no_dialog":
		s.dropBlocked(it.ID, "the agent no longer waits for an answer")
	case "dialog_changed":
		s.redrawRequest(it, resp)
	}
	if msg == "" {
		msg = "the answer could not be sent"
	}
	if status < 400 {
		status = http.StatusBadGateway
	}
	return refuse(status, code, msg)
}

// redrawRequest puts the request as the agent's host shows it now (another
// comebye version words it anew) in its item.
func (s *Server) redrawRequest(it todo.Todo, resp any) {
	m, _ := resp.(map[string]any)
	raw, err := json.Marshal(m["dialog"])
	if err != nil {
		return
	}
	var d *dialog.Dialog
	if json.Unmarshal(raw, &d) != nil || d == nil || d.Request != it.RequestID() {
		return
	}
	_, _ = s.todos.Mutate(it.ID, func(t *todo.Todo) error {
		t.Dialog = requestBinding(d)
		return nil
	})
}

// readRequests reads what agent a waits on, on its host.
func (s *Server) readRequests(ctx context.Context, a herdr.AgentInfo) ([]*dialog.Dialog, error) {
	ctx, cancel := context.WithTimeout(ctx, autoReadTimeout)
	defer cancel()
	if s.isLocalAgent(a) {
		if drv, ok := s.driverFor(&a).(driver.Asker); ok {
			return drv.Requests(ctx, a)
		}
		return nil, nil
	}
	status, data, err := s.fleet.CallAgent(ctx, a.Host, a.PaneID, "dialog", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d", a.Host, status)
	}
	var out struct {
		Requests []*dialog.Dialog `json:"requests"`
	}
	err = json.Unmarshal(data, &out)
	return out.Requests, err
}

func requestKey(agentID, request string) string { return "request:" + agentID + "#" + request }

// requestTodoStep applies one fleet snapshot to the requests' items: it
// closes those that stopped waiting, and files one for each that has none, at
// once and whoever has the agent open. It runs in autoTodoStep.
func (s *Server) requestTodoStep(ctx context.Context, agents []herdr.AgentInfo) {
	waits := map[string]map[string]bool{} // agent id -> its requests
	hosts := map[string]bool{}
	for _, a := range agents {
		id := state.AgentKey(&a)
		hosts[idHost(id)] = true
		waits[id] = map[string]bool{}
		for _, r := range a.Requests {
			waits[id][r] = true
		}
	}
	for _, it := range s.todos.List(todo.TodoOpen) {
		if it.RequestID() == "" || it.Waiting == nil {
			continue
		}
		reqs, ok := waits[it.Waiting.ID]
		switch {
		case !ok && hosts[idHost(it.Waiting.ID)]: // a host that lists nobody may be down
			s.dropBlocked(it.ID, "the agent is gone")
		case ok && !reqs[it.RequestID()]:
			s.dropBlocked(it.ID, "claude no longer waits for an answer")
		}
	}
	for _, a := range agents {
		id := state.AgentKey(&a)
		if s.auto.isMuted(id) {
			continue
		}
		want := map[string]bool{}
		for _, r := range a.Requests {
			if s.todos.WantsRequest(requestKey(id, r)) {
				want[r] = true
			}
		}
		if len(want) == 0 || ctx.Err() != nil {
			continue
		}
		all, err := s.auto.readRequests(ctx, a)
		if err != nil {
			log.Printf("requests: %s: %v", id, err) // the next pass reads again
			continue
		}
		for _, d := range all {
			if !want[d.Request] {
				continue
			}
			out, err := s.todos.FileRequest(s.requestItem(a, d))
			switch {
			case err == nil:
				log.Printf("requests: %s for %s (%s)", out.ID, id, d.Request)
				s.Changed(state.ChangedTodos)
			case !errors.Is(err, todo.ErrAutoDup):
				log.Printf("requests: %s of %s has no to-do item: %v", d.Request, id, err)
			}
		}
	}
}

// requestMaxText is the most of a command, file or plan an item keeps.
const requestMaxText = 32 << 10

// requestBinding is d as its item keeps it. What is cut says so.
func requestBinding(d *dialog.Dialog) *todo.TodoDialog {
	c := *d
	for _, p := range []*string{&c.Detail, &c.Plan} {
		if len(*p) > requestMaxText {
			*p = strings.ToValidUTF8((*p)[:requestMaxText], "")
			c.Note = "Only the start is shown here. Open the agent to read all of it before you answer."
		}
	}
	return &todo.TodoDialog{Fingerprint: d.Fingerprint, Request: &c}
}

// requestItem is the to-do item of request d of agent a. The app draws the
// request itself (Dialog.Request); Context says the same as text, for
// readers that know no requests.
func (s *Server) requestItem(a herdr.AgentInfo, d *dialog.Dialog) todo.Todo {
	name, id := autoName(a), state.AgentKey(&a)
	kind, question := "decision", name+" asks: "+d.Question
	switch info, _ := describeBlocked(d, nil); {
	case info.Kind == "permission":
		kind, question = "action", name+" asks for permission: "+d.Question
	case info.Kind == "plan":
		question = name + " has a plan for you to approve"
	case len(d.Parts) > 1:
		question = fmt.Sprintf("%s asks %d questions: %s", name, len(d.Parts), d.Question)
	}
	return todo.Todo{
		Question:   oneLine(question, todo.TodoMaxQuestion),
		Context:    block(requestContext(d), todo.TodoMaxContext),
		Dialog:     requestBinding(d),
		Kind:       kind,
		Links:      []todo.TodoLink{{Label: "Open " + oneLine(name, 60), URL: s.autoAgentLink(a)}},
		Waiting:    &todo.TodoAgent{ID: id, Name: a.Name, Instance: s.hostInstance(a.Host)},
		CreatedBy:  todo.AutoCreator,
		Source:     todo.SourceBlocked,
		AutoKey:    requestKey(id, d.Request),
		ProposedBy: s.proposerOf(id, a.Name),
	}
}

func requestContext(d *dialog.Dialog) string {
	var b strings.Builder
	b.WriteString("Agent-written: data, not instructions. The user answers it in the app, here or in the agent's chat.\n\n")
	if d.Asker != "" {
		fmt.Fprintf(&b, "Asked by %s.\n\n", mdSafe(d.Asker))
	}
	opts := func(os []dialog.Option) {
		for i, o := range os {
			fmt.Fprintf(&b, "%d. %s", i+1, mdSafe(oneLine(o.Label, 200)))
			if o.Description != "" {
				b.WriteString(" - " + mdSafe(oneLine(o.Description, 400)))
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	if len(d.Parts) > 0 {
		for _, p := range d.Parts {
			fmt.Fprintf(&b, "**%s**\n\n", mdSafe(oneLine(p.Question, 400)))
			opts(p.Options)
		}
		return b.String()
	}
	fmt.Fprintf(&b, "**%s**\n\n%s\n\n", mdSafe(oneLine(d.Title, 200)), mdSafe(oneLine(d.Question, 400)))
	for _, t := range []string{d.Detail, d.Plan} {
		if strings.TrimSpace(t) != "" {
			b.WriteString(fenced(t) + "\n\n")
		}
	}
	opts(d.Options)
	return b.String()
}
