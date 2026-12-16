package openclaw

import (
	"encoding/json"
	"strings"
	"testing"
)

func msgs(t *testing.T, ss ...string) []json.RawMessage {
	t.Helper()
	var out []json.RawMessage
	for _, s := range ss {
		if !json.Valid([]byte(s)) {
			t.Fatalf("bad json %s", s)
		}
		out = append(out, json.RawMessage(s))
	}
	return out
}

func ids(t *testing.T, lines [][]byte) []string {
	t.Helper()
	var out []string
	for _, l := range lines {
		var m struct{ ID string }
		if err := json.Unmarshal(l, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m.ID)
	}
	return out
}

const (
	userA   = `{"role":"user","content":"a","timestamp":1,"__openclaw":{"id":"u1"}}`
	callX   = `{"role":"assistant","content":[{"type":"toolCall","id":"x","name":"exec","arguments":{}}],"timestamp":2,"__openclaw":{"id":"a1"}}`
	resultX = `{"role":"toolResult","toolCallId":"x","content":[{"type":"text","text":"ok"}],"timestamp":3,"__openclaw":{"id":"r1"}}`
	replyA  = `{"role":"assistant","content":[{"type":"text","text":"done"}],"timestamp":4,"__openclaw":{"id":"a2"}}`
	userB   = `{"role":"user","content":"b","timestamp":5,"__openclaw":{"id":"u2"}}`
	queued  = `{"role":"user","content":"q","__openclaw":{"id":"pending:7"}}`
	system  = `{"role":"system","content":"x","__openclaw":{"id":"s1"}}`
)

func TestConvertStopsAtARunningToolCall(t *testing.T) {
	out, err := convert(msgs(t, userA, callX), map[string]bool{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids(t, out), ","); got != "u1" {
		t.Errorf("wrote %s, want only u1 (the call has no result yet)", got)
	}
	out, _ = convert(msgs(t, userA, callX, resultX, replyA), map[string]bool{"u1": true}, "u1")
	if got := strings.Join(ids(t, out), ","); got != "a1,r1,a2" {
		t.Errorf("wrote %s, want a1,r1,a2", got)
	}
}

func TestConvertWritesAnAbortedToolCall(t *testing.T) {
	// The run was aborted before the call got a result; a later prompt
	// means it never will.
	out, _ := convert(msgs(t, userA, callX, userB), map[string]bool{}, "")
	if got := strings.Join(ids(t, out), ","); got != "u1,a1,u2" {
		t.Errorf("wrote %s, want u1,a1,u2", got)
	}
}

func TestConvertSkipsQueuedAndOtherRoles(t *testing.T) {
	out, _ := convert(msgs(t, userA, system, replyA, queued), map[string]bool{}, "")
	if got := strings.Join(ids(t, out), ","); got != "u1,a2" {
		t.Errorf("wrote %s, want u1,a2", got)
	}
}

func TestConvertChainsParentsAndCleans(t *testing.T) {
	out, _ := convert(msgs(t, userA, replyA), map[string]bool{}, "h0")
	var first, second struct {
		ParentID string          `json:"parentId"`
		Message  json.RawMessage `json:"message"`
	}
	_ = json.Unmarshal(out[0], &first)
	_ = json.Unmarshal(out[1], &second)
	if first.ParentID != "h0" || second.ParentID != "u1" {
		t.Errorf("parents %q, %q; want h0, u1", first.ParentID, second.ParentID)
	}
	if strings.Contains(string(first.Message), "__openclaw") {
		t.Errorf("gateway metadata left in %s", first.Message)
	}
}
