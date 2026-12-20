package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// modelRule turns the rule that a handoff names its model on for one test
// (the package's tests run with it off: TestMain).
func modelRule(t *testing.T) {
	t.Helper()
	handoffModelRequired = true
	t.Cleanup(func() { handoffModelRequired = false })
}

// A handoff of a claude or pi worker, or of the host's default kind, with
// no model is refused before anything starts, and the answer says how to
// pick; any other kind starts on its own default.
func TestHandoffWithoutModelIsRefused(t *testing.T) {
	s, _, repo, _, _ := handoffOnce(t) // its own first handoff names no model: the rule goes on after it
	modelRule(t)
	for _, kind := range []string{``, `"kind":"claude",`, `"kind":"pi",`} {
		w := do(s, "POST", "/api/handoffs", nil, `{"repo":"`+repo+`","branch":"feat/n",`+kind+`"brief":"B"}`)
		var r map[string]string
		json.Unmarshal(w.Body.Bytes(), &r)
		if w.Code != 400 || r["code"] != "model_required" || !strings.Contains(r["message"], "--model") {
			t.Fatalf("%q: %d %s", kind, w.Code, w.Body)
		}
		if kind != `"kind":"pi",` && (!strings.Contains(r["message"], "sonnet") || !strings.Contains(r["message"], "opus")) {
			t.Fatalf("%q: the message does not say how to choose: %s", kind, r["message"])
		}
	}
	if _, ok := s.ledger.Find(func(e *ledger.Entry) bool { return e.Branch == "feat/n" }); ok {
		t.Fatal("a refused handoff left an entry")
	}
	// A blank model is no model.
	if w := do(s, "POST", "/api/handoffs", nil, `{"repo":"`+repo+`","branch":"feat/n","kind":"claude","model":"  ","brief":"B"}`); w.Code != 400 {
		t.Fatalf("blank model: %d %s", w.Code, w.Body)
	}
}

// A model on the request is accepted, recorded on the entry, and a plan's
// queued step keeps it.
func TestHandoffWithModelIsAcceptedAndRecorded(t *testing.T) {
	modelRule(t)
	s, _ := shepherdServer(t)
	coord := agentHdr("w1:p1")
	w := do(s, "POST", "/api/plans", coord, `{"title":"Models"}`)
	var pr struct {
		Plan planView `json:"plan"`
	}
	json.Unmarshal(w.Body.Bytes(), &pr)
	body := func(extra string) string {
		return `{"host":"kube","repo":"/home/k/code/proj","kind":"claude","brief":"Do it.","plan":"` + pr.Plan.ID + `",` + extra + `}`
	}
	// A plan handoff, a planner and an --after step all need the model too.
	for _, extra := range []string{`"branch":"feat/a"`, `"branch":"plan/m","role":"planner"`, `"branch":"feat/b","after":["feat/a"]`} {
		if w := do(s, "POST", "/api/handoffs", coord, body(extra)); w.Code != 400 || !strings.Contains(w.Body.String(), "model_required") {
			t.Fatalf("%s without a model: %d %s", extra, w.Code, w.Body)
		}
	}
	w = do(s, "POST", "/api/handoffs", coord, body(`"branch":"feat/a","model":"sonnet"`))
	s.releasing.Wait()
	var r struct {
		Entry ledger.Entry `json:"entry"`
	}
	json.Unmarshal(w.Body.Bytes(), &r)
	if w.Code != 200 || r.Entry.Model != "sonnet" {
		t.Fatalf("with a model: %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/handoffs", coord, body(`"branch":"feat/b","model":"opus","after":["feat/a"]`)); w.Code != 200 || !strings.Contains(w.Body.String(), `"model":"opus"`) {
		t.Fatalf("queued step with a model: %d %s", w.Code, w.Body)
	}
	// A kind that takes no model by default needs none.
	if w := do(s, "POST", "/api/handoffs", coord, `{"host":"kube","repo":"/home/k/code/proj","branch":"feat/c","kind":"codex","brief":"Do it."}`); w.Code == 400 && strings.Contains(w.Body.String(), "model_required") {
		t.Fatalf("codex asked for a model: %s", w.Body)
	}
}
