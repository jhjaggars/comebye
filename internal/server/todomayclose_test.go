package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// may_close in the list says who `todo done` is open to, and agrees with it.
func TestTodoListSaysWhoMayClose(t *testing.T) {
	s, _, _ := todoServer(t)
	shep, err := s.ledger.Add(ledger.Entry{Host: "desk", AgentID: "desk/w3:p1", PaneID: "w3:p1", AgentName: "shepherd-h0123456789ab", Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ledger.AddPlan(ledger.Plan{Title: "Plan", Size: 1, Shepherd: shep.ID}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		who  string
		hdr  map[string]string
		want bool
	}{
		{"a worker", agentHdr("w2:p1"), false},
		{"a shepherd", agentHdr("w3:p1"), false},
		{"a coordinator", agentHdr("w1:p1"), true},
		{"the user", userHdr, true},
	} {
		w := do(s, "GET", "/api/todos", c.hdr, "")
		var l struct {
			MayClose bool `json:"may_close"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil {
			t.Fatalf("%s: %v: %s", c.who, err, w.Body)
		}
		if l.MayClose != c.want {
			t.Errorf("%s: may_close = %v", c.who, l.MayClose)
		}
		added := do(s, "POST", "/api/todos", userHdr, `{"question":"for `+c.who+`","kind":"followup"}`)
		done := do(s, "POST", "/api/todos/"+todoOf(t, added.Body.Bytes()).ID+"/done", c.hdr, "")
		if (done.Code == http.StatusOK) != c.want {
			t.Errorf("%s: done = %d %s", c.who, done.Code, done.Body)
		}
	}
}
