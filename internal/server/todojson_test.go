package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The JSON object an agent once piped into `todo add --context -`: the app
// showed it as braces, keys and literal \n.
const jsonCtx = `{"kind": "action", "text": "Run the migration", "detail": "Run:\n\n` + "```sh\\nmake migrate\\n```" + `\n"}`

// mdWithBraces is ordinary Markdown that contains braces and a whole JSON
// object, in a fenced block: it is not refused.
const mdWithBraces = "## why\n\nThe config is wrong:\n\n```json\n{\"a\": 1}\n```\n\nand `f() {}` too."

func refusedAsJSON(t *testing.T, what string, code int, body string) {
	t.Helper()
	var m map[string]string
	_ = json.Unmarshal([]byte(body), &m)
	if code != http.StatusBadRequest || m["code"] != "context_json" || !strings.Contains(m["message"], "plain Markdown") {
		t.Fatalf("%s = %d %s", what, code, body)
	}
}

func TestTodoAddRefusesJSONObjectContext(t *testing.T) {
	s, _, _ := todoServer(t)
	body, _ := json.Marshal(map[string]any{"question": "Run the migration?", "kind": "action", "context": jsonCtx})
	w := do(s, "POST", "/api/todos", agentHdr("w2:p1"), string(body))
	refusedAsJSON(t, "json context", w.Code, w.Body.String())
	if l := s.todos.List("all"); len(l) != 0 {
		t.Fatalf("filed anyway: %+v", l)
	}
	// A set's context is checked too: it goes through the same add.
	body, _ = json.Marshal(map[string]any{"question": "Which path?", "kind": "decision", "context": jsonCtx,
		"set": map[string]any{"decisions": []any{map[string]any{"id": "D1", "title": "t", "options": []any{map[string]any{"label": "a"}, map[string]any{"label": "b"}}}}}})
	w = do(s, "POST", "/api/todos", agentHdr("w2:p1"), string(body))
	refusedAsJSON(t, "set context", w.Code, w.Body.String())

	body, _ = json.Marshal(map[string]any{"question": "Run the migration?", "kind": "action", "context": mdWithBraces})
	w = do(s, "POST", "/api/todos", agentHdr("w2:p1"), string(body))
	if w.Code != http.StatusCreated {
		t.Fatalf("markdown with braces = %d %s", w.Code, w.Body)
	}
	if it := todoOf(t, w.Body.Bytes()); it.Context != mdWithBraces {
		t.Fatalf("context = %q", it.Context)
	}
}

func TestSetAddDecisionRefusesJSONObjectContext(t *testing.T) {
	s, _ := decisionsServer(t)
	set := fileSet(t, s, "w9:p1", trioSet)
	body, _ := json.Marshal(map[string]any{"question": "Ship it Friday?", "context": jsonCtx})
	w := do(s, "POST", "/api/todos/"+set.ID+"/decisions", agentHdr("w9:p1"), string(body))
	refusedAsJSON(t, "set add", w.Code, w.Body.String())
	body, _ = json.Marshal(map[string]any{"question": "Ship it Friday?", "context": "because {the} build `{}` is slow"})
	if w := do(s, "POST", "/api/todos/"+set.ID+"/decisions", agentHdr("w9:p1"), string(body)); w.Code != http.StatusCreated {
		t.Fatalf("markdown = %d %s", w.Code, w.Body)
	}
}

func TestPageNoteRefusesJSONObjectDetails(t *testing.T) {
	s, _, page, _ := chatHub(t)
	if code, m := chatPost(s, page, userHdr, `{}`); code != 200 {
		t.Fatalf("chat = %d %v", code, m)
	}
	body, _ := json.Marshal(map[string]any{"finding": "The figure is wrong", "details": jsonCtx})
	w := notePost(s, page, agentHdr("w9:p1"), string(body))
	refusedAsJSON(t, "note", w.Code, w.Body.String())
	body, _ = json.Marshal(map[string]any{"finding": "The figure is wrong", "details": mdWithBraces})
	if w := notePost(s, page, agentHdr("w9:p1"), string(body)); w.Code != http.StatusCreated {
		t.Fatalf("markdown = %d %s", w.Code, w.Body)
	}
}
