package server

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
)

// Answering a hub-blocked to-do from the To do panel.
//
// A hub-blocked item (autotodo.go) carries the dialog it was filed for. A
// choice made on it ("ok 2", what the option buttons send) is not just
// recorded: it is sent to the agent's pane through the same answerDialog the
// dialog endpoint uses, with its fingerprint check and its dedupe, on the
// agent's own host. If the dialog has gone or changed since, nothing is
// typed: the item is dropped (or kept, for a duplicate) and the app is told.

var okOne = regexp.MustCompile(`(?i)^\s*ok\s+(\d+)\s*$`)

// blockedAgent finds the live agent an item waits on.
func (s *Server) blockedAgent(id string) (herdr.AgentInfo, bool) {
	for _, a := range s.fleet.Agents() {
		if state.AgentKey(&a) == id {
			return a, true
		}
	}
	return herdr.AgentInfo{}, false
}

// answerDialog sends the user's answer to a dialog item (todo.KindDialog)
// to the dialog its agent sits at, and records and closes the item; it
// returns the item as it then stands, or why nothing was sent.
func (s *Server) answerDialog(ctx context.Context, it todo.Todo, text, by string) (todo.Todo, *todo.Refusal) {
	id := it.ID
	m := okOne.FindStringSubmatch(text)
	n := 0
	if m != nil {
		n, _ = strconv.Atoi(m[1])
	}
	if n < 1 || n > len(it.Dialog.Rows) {
		return it, &todo.Refusal{Status: http.StatusBadRequest, Code: "bad_answer", Message: "choose one of the dialog's options (ok 1 to ok " + strconv.Itoa(len(it.Dialog.Rows)) + ")"}
	}
	a, found := s.blockedAgent(it.Waiting.ID)
	if !found {
		s.dropBlocked(id, "the agent is gone")
		return it, &todo.Refusal{Status: http.StatusConflict, Code: "agent_gone", Message: "the agent is gone: nothing was sent"}
	}
	body := answerBody{Action: dialog.ActionSelect, Index: it.Dialog.Rows[n-1], Fingerprint: it.Dialog.Fingerprint}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	status, resp := s.sendDialogAnswer(ctx, a, body)
	if status == http.StatusOK {
		// Answered. Record it without a notice: the dialog's own agent
		// needs no relay, and the user is the one who did it.
		if _, err := s.todos.Answer(id, todo.TodoAnswer{Text: text, By: by, Via: "dialog"}); err != nil {
			return it, todoRefusal(err)
		}
		out, err := s.todos.Close(id, todo.TodoDone, by, "")
		if err != nil {
			return it, todoRefusal(err)
		}
		return out, nil
	}
	code, msg := respCode(resp)
	switch code {
	case "no_dialog":
		s.dropBlocked(id, "the dialog was already gone")
		return it, &todo.Refusal{Status: http.StatusConflict, Code: code, Message: "the agent is no longer at that dialog: nothing was sent"}
	case "dialog_changed":
		s.dropBlocked(id, "the dialog changed")
		return it, &todo.Refusal{Status: http.StatusConflict, Code: code, Message: "the dialog changed since this item was filed: nothing was sent. Open the agent to see it"}
	default: // duplicate, unreachable host, herdr refusal: the item stays
		if msg == "" {
			msg = "the answer could not be sent"
		}
		if status < 400 {
			status = http.StatusBadGateway
		}
		return it, &todo.Refusal{Status: status, Code: code, Message: msg}
	}
}

// dropBlocked closes the item as no longer applying.
func (s *Server) dropBlocked(id, reason string) {
	_, _ = s.todos.Close(id, todo.TodoDropped, todo.AutoCreator, reason)
}

// sendDialogAnswer answers the agent's dialog on whichever host owns it,
// through the answer endpoint's own logic.
func (s *Server) sendDialogAnswer(ctx context.Context, a herdr.AgentInfo, body answerBody) (int, any) {
	if s.isLocalAgent(a) {
		cur := a
		if fresh := s.resolveAgent(a.PaneID); fresh != nil {
			cur = *fresh
		}
		status, resp := s.answerAgentDialog(ctx, cur, body)
		if s.manager != nil && status == http.StatusOK {
			s.manager.Refresh()
		}
		return status, resp
	}
	raw, _ := json.Marshal(body)
	status, data, err := s.fleet.CallAgent(ctx, a.Host, a.PaneID, "answer", raw)
	if err != nil {
		return errorBody(err)
	}
	var out map[string]any
	if json.Unmarshal(data, &out) != nil {
		out = map[string]any{"message": string(data)}
	}
	return status, out
}

// respCode pulls the code and message out of an answer response body.
func respCode(resp any) (code, msg string) {
	switch v := resp.(type) {
	case map[string]string:
		return v["code"], v["message"]
	case map[string]any:
		c, _ := v["code"].(string)
		m, _ := v["message"].(string)
		return c, m
	}
	return "", ""
}
