package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/todo"
)

// gateResp is what a gated call answers.
type gateResp struct {
	Code     string            `json:"code"`
	Message  string            `json:"message"`
	Text     string            `json:"text"`
	Approval todo.ApprovalView `json:"approval"`
	Todo     *todo.Todo        `json:"todo"`
}

// callGate runs s.gate for action and the text of fields as a route would,
// with the approval id in the header when given. ran: the action went ahead.
func callGate(t *testing.T, s *Server, hdr map[string]string, action, approvalID string, text string, terr error) (code int, ran bool, out gateResp) {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/gated", nil)
	r.RemoteAddr = "100.64.0.1:1234"
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	if approvalID != "" {
		r.Header.Set(HeaderApproval, approvalID)
	}
	w := httptest.NewRecorder()
	s.guard(func(w http.ResponseWriter, r *http.Request) {
		if s.gate(w, r, action, "", text, terr) {
			ran = true
			w.WriteHeader(http.StatusOK)
		}
	})(w, r)
	if w.Code != http.StatusOK {
		_ = json.Unmarshal(w.Body.Bytes(), &out)
	}
	return w.Code, ran, out
}

func must(t *testing.T) func(string, error) string {
	return func(s string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
}

func TestGateTexts(t *testing.T) {
	m := must(t)
	for _, c := range []struct{ got, want string }{
		{m(GateTextPush("devbox", "comebye", "feat/x", "4c1e9a0", "git@example.com:o/comebye.git")), "push devbox comebye feat/x 4c1e9a0 git@example.com:o/comebye.git"},
		{m(GateTextPeerAdd("peerbox", []string{"https://a.example", "https://b.example"}, "")), "peer-add peerbox https://a.example,https://b.example"},
		{m(GateTextPeerAdd("peerbox", []string{"https://a.example"}, "tag:worker")), "peer-add peerbox https://a.example tag=tag:worker"},
		{m(GateTextPeerRemove("peerbox")), "peer-remove peerbox"},
		{m(GateTextRemove([]string{"devbox/w1:p1"}, nil, false)), "remove devbox/w1:p1"},
		{m(GateTextRemove([]string{"devbox/w1:p1", "peerbox/w2:p1"}, map[string]string{"peerbox/w2:p1": "4c1e9a0"}, true)), "remove devbox/w1:p1,peerbox/w2:p1 discard=peerbox/w2:p1@4c1e9a0 working"},
	} {
		if c.got != c.want {
			t.Errorf("text = %q, want %q", c.got, c.want)
		}
	}
	// A field with a space, a newline or nothing in it cannot be written as one.
	for _, err := range []error{
		func() error { _, e := GateTextPeerRemove("a b"); return e }(),
		func() error { _, e := GateTextPeerRemove(""); return e }(),
		func() error { _, e := GateTextRemove([]string{"w1\nremove w2"}, nil, false); return e }(),
		func() error { _, e := GateTextPush("h", "r", "b", "", "u"); return e }(),
	} {
		if err == nil {
			t.Error("a bad field was accepted")
		}
	}
}

func TestParseGatedActions(t *testing.T) {
	for in, want := range map[string]string{"": "", "off": "", "all": "push,peer-add,peer-remove,remove", " peer-add, remove ,peer-add": "peer-add,remove"} {
		got, err := ParseGatedActions(in)
		if err != nil || strings.Join(got, ",") != want {
			t.Errorf("ParseGatedActions(%q) = %v %v, want %q", in, got, err, want)
		}
	}
	if _, err := ParseGatedActions("push,deploy"); err == nil {
		t.Error("an unknown action was accepted")
	}
}

// TestGateOffByDefault: with no -passkey-gate nothing asks for a passkey.
func TestGateOffByDefault(t *testing.T) {
	s, _, _ := passkeyServer(t)
	text, _ := GateTextPeerRemove("peerbox")
	if code, ran, _ := callGate(t, s, userHdr, GatePeerRemove, "", text, nil); code != 200 || !ran {
		t.Fatalf("ungated = %d ran=%v", code, ran)
	}
}

// TestGatePushBinding: one approval runs one push of one tip, once.
func TestGatePushBinding(t *testing.T) {
	s, h, a := passkeyServer(t)
	s.cfg.PasskeyGate = []string{GatePush}
	m := must(t)
	text := m(GateTextPush("devbox", "comebye", "feat/x", "4c1e9a0", "git@example.com:o/comebye.git"))
	moved := m(GateTextPush("devbox", "comebye", "feat/x", "91b07d2", "git@example.com:o/comebye.git"))
	otherURL := m(GateTextPush("devbox", "comebye", "feat/x", "4c1e9a0", "git@example.com:evil/comebye.git"))
	otherBranch := m(GateTextPush("devbox", "comebye", "main", "4c1e9a0", "git@example.com:o/comebye.git"))

	code, ran, out := callGate(t, s, userHdr, GatePush, "", text, nil)
	if code != http.StatusPreconditionRequired || ran || out.Code != "approval_required" || out.Text != text || out.Approval.ID == "" || out.Approval.Subject != text {
		t.Fatalf("first call = %d ran=%v %+v", code, ran, out)
	}
	id := out.Approval.ID
	// The challenge the passkey signs covers the server's text.
	if !strings.Contains(string(out.Approval.Request), `"subject":"`+text+`"`) {
		t.Fatalf("request = %s", out.Approval.Request)
	}
	// Before the passkey: 428 again, the same approval, nothing new opened.
	code, ran, out = callGate(t, s, userHdr, GatePush, id, text, nil)
	if code != http.StatusPreconditionRequired || ran || out.Code != "approval_pending" || out.Approval.ID != id {
		t.Fatalf("pending retry = %d ran=%v %+v", code, ran, out)
	}
	if code, ran, out = callGate(t, s, userHdr, GatePush, "", text, nil); out.Approval.ID != id {
		t.Fatalf("second ask opened %s, want %s", out.Approval.ID, id)
	}
	if c, body := assertFor(t, s, h, id, a); c != 200 {
		t.Fatalf("approve = %d %s", c, body)
	}
	// A changed tip, branch or remote URL is refused, and does not spend it.
	for _, other := range []string{moved, otherURL, otherBranch} {
		if code, ran, out = callGate(t, s, userHdr, GatePush, id, other, nil); code != 403 || ran || out.Code != "approval_refused" {
			t.Fatalf("retry with %q = %d ran=%v %+v", other, code, ran, out)
		}
	}
	// Another gated action with the same approval is refused.
	s.cfg.PasskeyGate = []string{GatePush, GatePeerRemove}
	if code, ran, _ = callGate(t, s, userHdr, GatePeerRemove, id, m(GateTextPeerRemove("peerbox")), nil); code != 403 || ran {
		t.Fatalf("other action = %d ran=%v", code, ran)
	}
	// The exact text runs, once.
	if code, ran, _ = callGate(t, s, userHdr, GatePush, id, text, nil); code != 200 || !ran {
		t.Fatalf("approved retry = %d ran=%v", code, ran)
	}
	code, ran, out = callGate(t, s, userHdr, GatePush, id, text, nil)
	if code != 403 || ran || !strings.Contains(out.Message, "already used") {
		t.Fatalf("second retry = %d ran=%v %+v", code, ran, out)
	}
	// An unknown id is refused.
	if code, ran, _ = callGate(t, s, userHdr, GatePush, "apdeadbeef00", text, nil); code != 403 || ran {
		t.Fatalf("unknown id = %d ran=%v", code, ran)
	}
}

// TestGatePeerAndRemoveBindings: a changed name or URL is refused.
func TestGatePeerAndRemoveBindings(t *testing.T) {
	s, h, a := passkeyServer(t)
	s.cfg.PasskeyGate = []string{GatePeerAdd, GatePeerRemove, GateRemove}
	m := must(t)
	for _, c := range []struct {
		action      string
		text, other string
	}{
		{GatePeerAdd, m(GateTextPeerAdd("peerbox", []string{"https://peerbox.example"}, "")), m(GateTextPeerAdd("peerbox", []string{"https://evil.example"}, ""))},
		{GatePeerAdd, m(GateTextPeerAdd("peerbox", []string{"https://peerbox.example"}, "")), m(GateTextPeerAdd("otherbox", []string{"https://peerbox.example"}, ""))},
		{GatePeerAdd, m(GateTextPeerAdd("peerbox", []string{"https://peerbox.example"}, "")), m(GateTextPeerAdd("peerbox", []string{"https://peerbox.example"}, "tag:admin"))},
		{GatePeerRemove, m(GateTextPeerRemove("peerbox")), m(GateTextPeerRemove("otherbox"))},
		{GateRemove, m(GateTextRemove([]string{"devbox/w1:p1"}, nil, false)), m(GateTextRemove([]string{"devbox/w2:p1"}, nil, false))},
		{GateRemove, m(GateTextRemove([]string{"devbox/w1:p1"}, nil, false)), m(GateTextRemove([]string{"devbox/w1:p1", "devbox/w2:p1"}, nil, false))},
		{GateRemove, m(GateTextRemove([]string{"devbox/w1:p1"}, nil, false)), m(GateTextRemove([]string{"devbox/w1:p1"}, map[string]string{"devbox/w1:p1": "4c1e9a0"}, false))},
		{GateRemove, m(GateTextRemove([]string{"devbox/w1:p1"}, map[string]string{"devbox/w1:p1": "4c1e9a0"}, false)), m(GateTextRemove([]string{"devbox/w1:p1"}, map[string]string{"devbox/w1:p1": "91b07d2"}, false))},
		{GateRemove, m(GateTextRemove([]string{"devbox/w1:p1"}, nil, false)), m(GateTextRemove([]string{"devbox/w1:p1"}, nil, true))},
	} {
		_, _, out := callGate(t, s, userHdr, c.action, "", c.text, nil)
		if out.Code != "approval_required" {
			t.Fatalf("%s: %+v", c.text, out)
		}
		if code, body := assertFor(t, s, h, out.Approval.ID, a); code != 200 {
			t.Fatalf("approve = %d %s", code, body)
		}
		if code, ran, _ := callGate(t, s, userHdr, c.action, out.Approval.ID, c.other, nil); code != 403 || ran {
			t.Fatalf("%q with the approval of %q = %d ran=%v", c.other, c.text, code, ran)
		}
		if code, ran, _ := callGate(t, s, userHdr, c.action, out.Approval.ID, c.text, nil); code != 200 || !ran {
			t.Fatalf("%q = %d ran=%v", c.text, code, ran)
		}
		if code, ran, _ := callGate(t, s, userHdr, c.action, out.Approval.ID, c.text, nil); code != 403 || ran {
			t.Fatalf("%q reused = %d ran=%v", c.text, code, ran)
		}
	}
	// A request that cannot be written as a text is refused before anything opens.
	_, terr := GateTextPeerRemove("a b")
	if code, ran, _ := callGate(t, s, userHdr, GatePeerRemove, "", "", terr); code != 400 || ran {
		t.Fatalf("bad text = %d ran=%v", code, ran)
	}
}

// TestGateExpiry: an approval not answered in 120 s, or answered and not
// used in 120 s, is refused.
func TestGateExpiry(t *testing.T) {
	s, h, a := passkeyServer(t)
	s.cfg.PasskeyGate = []string{GatePeerRemove}
	text := must(t)(GateTextPeerRemove("peerbox"))
	now := time.Now()
	s.approvals.Now = func() time.Time { return now }

	_, _, out := callGate(t, s, userHdr, GatePeerRemove, "", text, nil)
	now = now.Add(todo.ApprovalTTL + time.Second)
	if code, ran, o := callGate(t, s, userHdr, GatePeerRemove, out.Approval.ID, text, nil); code != 403 || ran || !strings.Contains(o.Message, "expired") {
		t.Fatalf("unanswered, expired = %d ran=%v %+v", code, ran, o)
	}
	if code, _ := assertFor(t, s, h, out.Approval.ID, a); code == 200 {
		t.Fatal("an expired approval was answered")
	}

	_, _, out = callGate(t, s, userHdr, GatePeerRemove, "", text, nil)
	if out.Code != "approval_required" {
		t.Fatalf("ask again = %+v", out)
	}
	if code, body := assertFor(t, s, h, out.Approval.ID, a); code != 200 {
		t.Fatalf("approve = %d %s", code, body)
	}
	now = now.Add(gateUse + time.Second)
	if code, ran, o := callGate(t, s, userHdr, GatePeerRemove, out.Approval.ID, text, nil); code != 403 || ran || !strings.Contains(o.Message, "too old") {
		t.Fatalf("answered, then too old = %d ran=%v %+v", code, ran, o)
	}
}

// TestGateFromCLIFilesATodo: a CLI call becomes a to-do of kind approval,
// closed done by the passkey; the app's own call files none.
func TestGateFromCLIFilesATodo(t *testing.T) {
	s, h, a := passkeyServer(t)
	s.cfg.PasskeyGate = []string{GatePeerRemove}
	text := must(t)(GateTextPeerRemove("peerbox"))

	_, _, app := callGate(t, s, userHdr, GatePeerRemove, "", text, nil)
	if app.Todo != nil || app.Approval.Todo != "" {
		t.Fatalf("the app's call filed a to-do: %+v", app)
	}
	cli := map[string]string{"Tailscale-User-Login": "me@example.com", "User-Agent": "comebye-cli/1"}
	_, _, out := callGate(t, s, cli, GatePeerRemove, "", text, nil)
	if out.Approval.ID != app.Approval.ID {
		t.Fatalf("the CLI's call opened another approval")
	}
	if out.Todo == nil || out.Todo.Kind != "approval" || out.Todo.Approval == nil || out.Todo.Approval.ID != out.Approval.ID ||
		!strings.Contains(out.Todo.Question, text) || !strings.Contains(out.Todo.Context, text) || !strings.Contains(out.Message, HeaderApproval+": "+out.Approval.ID) {
		t.Fatalf("cli = %+v todo=%+v", out, out.Todo)
	}
	// Asking again from the CLI files no second item.
	if _, _, again := callGate(t, s, cli, GatePeerRemove, "", text, nil); again.Todo != nil {
		t.Fatalf("a second to-do: %+v", again.Todo)
	}
	if code, body := assertFor(t, s, h, out.Approval.ID, a); code != 200 {
		t.Fatalf("approve = %d %s", code, body)
	}
	it, ok := s.todos.Get(out.Todo.ID)
	if !ok || it.State != todo.TodoDone {
		t.Fatalf("item after the passkey = %+v", it)
	}
	if code, ran, _ := callGate(t, s, cli, GatePeerRemove, out.Approval.ID, text, nil); code != 200 || !ran {
		t.Fatalf("cli retry = %d ran=%v", code, ran)
	}
}

// TestGateApprovalNotFiledByCallers: nobody opens a gated action's approval
// with a text of their own; only the gate writes it.
func TestGateApprovalNotFiledByCallers(t *testing.T) {
	s, _, _ := passkeyServer(t)
	for _, act := range GateActions {
		if w := do(s, "POST", "/api/approvals", agentHdr("w2:p1"), `{"action":"`+act+`","subject":"peer-remove x"}`); w.Code != 403 {
			t.Errorf("agent filing %s = %d %s", act, w.Code, w.Body)
		}
		if w := do(s, "POST", "/api/approvals", csrfFor(t, s), `{"action":"`+act+`","subject":"peer-remove x"}`); w.Code != 403 {
			t.Errorf("user filing %s = %d %s", act, w.Code, w.Body)
		}
	}
	// And an approval of another kind does not open a gate.
	s.cfg.PasskeyGate = []string{GatePeerRemove}
	h := csrfFor(t, s)
	w := do(s, "POST", "/api/approvals", h, `{"action":"passkey-add"}`)
	var f struct {
		Approval todo.ApprovalView `json:"approval"`
	}
	decodeJSON(t, w, &f)
	if code, ran, _ := callGate(t, s, userHdr, GatePeerRemove, f.Approval.ID, "peer-remove x", nil); code != 403 || ran {
		t.Fatalf("passkey-add approval at the gate = %d ran=%v", code, ran)
	}
}

// TestGatedPeerRoutes: the peer routes ask when listed, and not otherwise.
func TestGatedPeerRoutes(t *testing.T) {
	s, h, a := passkeyServer(t)
	s.fleet = fleet.New(nil, s.fleet.LocalName(), nil, fleet.Options{HubMode: true, Logf: func(string, ...any) {}})
	s.cfg.PasskeyGate = []string{GatePeerAdd, GatePeerRemove}
	var out gateResp
	w := do(s, "POST", "/api/peers", userHdr, `{"name":"PeerBox","urls":["https://peerbox.example"]}`)
	decodeJSON(t, w, &out)
	if w.Code != 428 || out.Code != "approval_required" || out.Text != "peer-add peerbox https://peerbox.example" {
		t.Fatalf("add = %d %s", w.Code, w.Body)
	}
	w = do(s, "DELETE", "/api/peers/peerbox", userHdr, "")
	decodeJSON(t, w, &out)
	if w.Code != 428 || out.Text != "peer-remove peerbox" {
		t.Fatalf("remove = %d %s", w.Code, w.Body)
	}
	// Approved, the retry reaches the registry (this test hub keeps none).
	if code, body := assertFor(t, s, h, out.Approval.ID, a); code != 200 {
		t.Fatalf("approve = %d %s", code, body)
	}
	w = do(s, "DELETE", "/api/peers/peerbox", map[string]string{"Tailscale-User-Login": "me@example.com", HeaderApproval: out.Approval.ID}, "")
	if w.Code == 428 || w.Code == 403 || !strings.Contains(w.Body.String(), "no_registry") {
		t.Fatalf("approved remove = %d %s", w.Code, w.Body)
	}
	w = do(s, "DELETE", "/api/peers/peerbox", map[string]string{"Tailscale-User-Login": "me@example.com", HeaderApproval: out.Approval.ID}, "")
	if w.Code != 403 {
		t.Fatalf("second remove = %d %s", w.Code, w.Body)
	}
	s.cfg.PasskeyGate = nil
	if w = do(s, "DELETE", "/api/peers/peerbox", userHdr, ""); w.Code == 428 {
		t.Fatalf("ungated remove = %d %s", w.Code, w.Body)
	}
}

// TestGatedRemovalRoutes: confirming a removal and a direct remove ask when
// "remove" is listed, bound to the sessions, the discarded tips and whether
// working ones close; a peer running the hub's own call does not ask again.
func TestGatedRemovalRoutes(t *testing.T) {
	s, h, a := passkeyServer(t)
	s.cfg.PasskeyGate = []string{GateRemove}
	body := `{"ids":["desk/w9:p1"],"discard":{"desk/w9:p1":"4c1e9a0"}}`
	var out gateResp
	w := do(s, "POST", "/api/removals/confirm", userHdr, body)
	decodeJSON(t, w, &out)
	if w.Code != 428 || out.Code != "approval_required" || out.Text != "remove desk/w9:p1 discard=desk/w9:p1@4c1e9a0" {
		t.Fatalf("confirm = %d %s", w.Code, w.Body)
	}
	if code, b := assertFor(t, s, h, out.Approval.ID, a); code != 200 {
		t.Fatalf("approve = %d %s", code, b)
	}
	with := map[string]string{"Tailscale-User-Login": "me@example.com", HeaderApproval: out.Approval.ID}
	for _, other := range []string{
		`{"ids":["desk/w9:p1"]}`,                                                 // the discard dropped
		`{"ids":["desk/w9:p1"],"discard":{"desk/w9:p1":"91b07d2"}}`,              // another tip
		`{"ids":["desk/w9:p1","desk/w8:p1"],"discard":{"desk/w9:p1":"4c1e9a0"}}`, // one more session
		`{"ids":["desk/w9:p1"],"discard":{"desk/w9:p1":"4c1e9a0"},"allow_working":true}`,
	} {
		if w := do(s, "POST", "/api/removals/confirm", with, other); w.Code != 403 {
			t.Fatalf("%s with the approval of %s = %d %s", other, body, w.Code, w.Body)
		}
	}
	if w := do(s, "POST", "/api/removals/confirm", with, body); w.Code != 200 || !strings.Contains(w.Body.String(), "not_marked") {
		t.Fatalf("approved confirm = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/removals/confirm", with, body); w.Code != 403 {
		t.Fatalf("second confirm = %d %s", w.Code, w.Body)
	}

	// A direct remove on the hub asks, whoever says it is the hub.
	local := s.fleet.LocalName()
	w = do(s, "POST", "/api/remove", map[string]string{"Tailscale-User-Login": "me@example.com", fleet.HeaderHubCall: "1"}, `{"agent":"w9:p1"}`)
	decodeJSON(t, w, &out)
	if w.Code != 428 || out.Text != "remove "+local+"/w9:p1" {
		t.Fatalf("direct remove = %d %s", w.Code, w.Body)
	}
	// A peer (no ledger) runs the hub's own call without asking.
	led := s.ledger
	s.ledger = nil
	w = do(s, "POST", "/api/remove", map[string]string{"Tailscale-User-Login": "me@example.com", fleet.HeaderHubCall: "1"}, `{"agent":"w9:p1"}`)
	s.ledger = led
	if w.Code == 428 || w.Code == 403 {
		t.Fatalf("hub's call on a peer = %d %s", w.Code, w.Body)
	}

	s.cfg.PasskeyGate = nil
	if w := do(s, "POST", "/api/removals/confirm", userHdr, body); w.Code != 200 {
		t.Fatalf("ungated confirm = %d %s", w.Code, w.Body)
	}
}
