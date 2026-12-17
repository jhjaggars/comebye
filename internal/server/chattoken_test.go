package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chatTokenOf starts a chat about page as the user and returns the token the
// helper was started with (in its claude settings' env).
func chatTokenOf(t *testing.T, s *Server, fh *fakeLaunchHerdr, page string) string {
	t.Helper()
	if code, m := chatPost(s, page, userHdr, `{}`); code != 200 {
		t.Fatalf("chat = %d %v", code, m)
	}
	var args []string
	for _, a := range fh.call("agent.start").Params["args"].([]any) {
		args = append(args, a.(string))
	}
	for i, a := range args {
		if a != "--settings" || i+1 >= len(args) {
			continue
		}
		raw := []byte(args[i+1])
		if !strings.HasPrefix(strings.TrimSpace(args[i+1]), "{") {
			b, err := os.ReadFile(args[i+1])
			if err != nil {
				t.Fatal(err)
			}
			raw = b
		}
		var st struct {
			Env map[string]string `json:"env"`
		}
		if err := json.Unmarshal(raw, &st); err != nil {
			t.Fatal(err)
		}
		if tok := st.Env[ChatTokenEnv]; tok != "" {
			return tok
		}
	}
	t.Fatalf("the helper was started with no chat token: %q", args)
	return ""
}

func chatHdr(tok, pane string) map[string]string {
	h := map[string]string{HeaderAgentToken: tok}
	if pane != "" {
		h[HeaderAgent] = pane
	}
	return h
}

// A chat helper holds a credential of its own, not the host's agent token.
func TestChatHelperStartsWithItsOwnToken(t *testing.T) {
	s, fh, page, _ := chatHub(t)
	tok := chatTokenOf(t, s, fh, page)
	if tok == testToken || len(tok) < 32 {
		t.Fatalf("chat token = %q", tok)
	}
}

// A chat helper keeps only its chat rights whatever pane it names: none, its
// own, or another agent's.
func TestChatHelperKeepsOnlyItsChatRightsWithAnyPane(t *testing.T) {
	s, fh, page, userPage := chatHub(t)
	tok := chatTokenOf(t, s, fh, page)
	for _, pane := range []string{"", "w9:p1", "w2:p1"} {
		h := chatHdr(tok, pane)
		if w := do(s, "GET", "/api/todos", h, ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "chat_role") {
			t.Errorf("pane %q: todo list = %d %s, want 403 chat_role", pane, w.Code, w.Body)
		}
		if w := do(s, "GET", "/api/ledger", h, ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "chat_role") {
			t.Errorf("pane %q: ledger = %d %s, want 403 chat_role", pane, w.Code, w.Body)
		}
		if w := do(s, "GET", "/api/pages/"+userPage, h, ""); w.Code != http.StatusForbidden {
			t.Errorf("pane %q: another Page = %d %s", pane, w.Code, w.Body)
		}
		if w := do(s, "GET", "/api/pages/"+page, h, ""); w.Code != http.StatusOK {
			t.Errorf("pane %q: its own Page = %d %s", pane, w.Code, w.Body)
		}
		// It is the helper whatever pane it names.
		w := do(s, "GET", "/api/whoami", h, "")
		var who struct{ Agent string }
		_ = json.Unmarshal(w.Body.Bytes(), &who)
		if w.Code != http.StatusOK || who.Agent != "desk/w9:p1" {
			t.Errorf("pane %q: whoami = %d %s, want the helper desk/w9:p1", pane, w.Code, w.Body)
		}
	}
}

// Every route but the helper's own refuses a chat token sent with no pane.
func TestChatTokenWithNoPaneIsRefusedEveryRouteButItsOwn(t *testing.T) {
	s, fh, page, _ := chatHub(t)
	tok := chatTokenOf(t, s, fh, page)
	h := chatHdr(tok, "")
	for _, pat := range registeredPatterns(t) {
		if pat == "GET /" || strings.HasPrefix(pat, "GET /stt/") {
			continue
		}
		if policyOf(pat).chat != reachNone {
			continue
		}
		method, path, _ := strings.Cut(pat, " ")
		p := strings.NewReplacer("{id}", "x", "{target}", "x", "{host}", "x", "{name}", "x").Replace(path)
		for strings.Contains(p, "{") {
			i, j := strings.Index(p, "{"), strings.Index(p, "}")
			p = p[:i] + "x" + p[j+1:]
		}
		if w := do(s, method, p, h, "{}"); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"chat_role"`) {
			t.Errorf("%s: %d %s, want 403 chat_role", pat, w.Code, w.Body)
		}
	}
}

// A token the host did not issue is refused, never downgraded.
func TestUnknownChatTokenIsRefused(t *testing.T) {
	s, _, page, _ := chatHub(t)
	if w := do(s, "GET", "/api/pages/"+page, chatHdr(strings.Repeat("ab", 32), ""), ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("= %d %s, want 401", w.Code, w.Body)
	}
}

// A peer forwarding a chat helper's request says which Page it is bound to,
// and the hub holds it to that Page with or without a pane.
func TestForwardedChatHelperKeepsOnlyItsChatRights(t *testing.T) {
	s, _, page, userPage := chatHub(t)
	for _, pane := range []string{"", "w2:p1"} {
		h := map[string]string{"Tailscale-User-Login": "me@example.com", HeaderForwarded: "1", HeaderAgentHost: "kube", HeaderChatPage: page}
		if pane != "" {
			h[HeaderAgent] = pane
		}
		if w := do(s, "GET", "/api/todos", h, ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "chat_role") {
			t.Errorf("pane %q: todo list = %d %s, want 403 chat_role", pane, w.Code, w.Body)
		}
		if w := do(s, "GET", "/api/pages/"+userPage, h, ""); w.Code != http.StatusForbidden {
			t.Errorf("pane %q: another Page = %d %s", pane, w.Code, w.Body)
		}
	}
	// A malformed Page id binds to nothing: still only the chat routes.
	h := map[string]string{"Tailscale-User-Login": "me@example.com", HeaderForwarded: "1", HeaderAgentHost: "kube", HeaderChatPage: "not a page"}
	if w := do(s, "GET", "/api/todos", h, ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "chat_role") {
		t.Errorf("bad page id: todo list = %d %s, want 403 chat_role", w.Code, w.Body)
	}
}

// A peer passes the binding on when it forwards a chat helper's request.
func TestForwardToHubCarriesTheChatBinding(t *testing.T) {
	c := caller{role: roleAgent, pane: "w9:p1", host: "kube", chat: "pg_0123456789"}
	if h := forwardHeader(c); h.Get(HeaderChatPage) != "pg_0123456789" || h.Get(HeaderAgent) != "w9:p1" {
		t.Fatalf("forwarded header = %v", h)
	}
	if h := forwardHeader(caller{role: roleAgent, pane: "w1:p1"}); h.Get(HeaderChatPage) != "" {
		t.Fatalf("an ordinary agent's forward names a chat: %v", h)
	}
}

// The tokens outlive a restart, and go with the helper when it is removed.
func TestChatTokensPersistAndAreDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat-tokens.json")
	ts, err := openChatTokens(path)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := ts.mint("pg_0123456789", "w9:p1")
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v %v", fi, err)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), tok) {
		t.Fatal("the token itself is stored")
	}
	again, err := openChatTokens(path)
	if err != nil {
		t.Fatal(err)
	}
	if g, ok := again.lookup(tok); !ok || g.Page != "pg_0123456789" || g.Pane != "w9:p1" {
		t.Fatalf("after reopening: %v %v", g, ok)
	}
	again.movePane("w9:p1", "w4:p2") // parked and resumed in another pane
	if g, ok := again.lookup(tok); !ok || g.Pane != "w4:p2" {
		t.Fatalf("after a resume: %v %v", g, ok)
	}
	again.dropPane("w4:p2")
	if _, ok := again.lookup(tok); ok {
		t.Fatal("a removed helper's token still works")
	}
	if _, ok := again.lookup(""); ok {
		t.Fatal("the empty token matched")
	}
}
