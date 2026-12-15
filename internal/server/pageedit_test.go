package server

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func editPost(s *Server, page string, hdr map[string]string, body string) *httpRec {
	return rec(do(s, "POST", "/api/pages/"+page+"/edit", hdr, body))
}

func grantPost(s *Server, page string, edit bool) *httpRec {
	b := `{"edit":false}`
	if edit {
		b = `{"edit":true}`
	}
	return rec(served(s, "POST", "/api/pages/"+page+"/grant", userHdr, b))
}

func editJSON(ifv int, edits ...string) string {
	var es []pageEdit
	for i := 0; i+1 < len(edits); i += 2 {
		es = append(es, pageEdit{Old: edits[i], New: edits[i+1]})
	}
	b, _ := json.Marshal(map[string]any{"if_version": ifv, "edits": es})
	return string(b)
}

// chatWithPage is chatHub with a chat started on the agent's Page.
func chatWithPage(t *testing.T) (s *Server, page, userPage string, helper map[string]string) {
	t.Helper()
	s, _, page, userPage = chatHub(t)
	if code, m := chatPost(s, page, userHdr, `{}`); code != 200 {
		t.Fatalf("chat = %d %v", code, m)
	}
	return s, page, userPage, agentHdr("w9:p1")
}

func pageVersion(t *testing.T, s *Server, id string) Page {
	t.Helper()
	p, ok := s.pages.get(id)
	if !ok {
		t.Fatalf("no page %s", id)
	}
	return p
}

func TestPageEditByTheChatNeedsTheUsersGrant(t *testing.T) {
	s, page, userPage, helper := chatWithPage(t)
	edit := editJSON(1, "Visible heading", "Visible heading, edited")

	// No grant: refused, nothing published.
	if w := editPost(s, page, helper, edit); w.Code != http.StatusForbidden || !strings.Contains(w.Body, `"edit_not_granted"`) {
		t.Fatalf("no grant: %d %s", w.Code, w.Body)
	}
	if p := pageVersion(t, s, page); p.Version != 1 {
		t.Fatalf("a refused edit published v%d", p.Version)
	}

	// The grant is the user's, and is kept on the chat record.
	if w := grantPost(s, page, true); w.Code != 200 || !strings.Contains(w.Body, `"edit":true`) {
		t.Fatalf("grant: %d %s", w.Code, w.Body)
	}
	if rec, _ := s.chats.get(page); !rec.Edit || rec.EditBy == "" {
		t.Fatalf("record = %+v", rec)
	}
	w := editPost(s, page, helper, edit)
	if w.Code != 200 {
		t.Fatalf("granted edit: %d %s", w.Code, w.Body)
	}
	p := pageVersion(t, s, page)
	v := p.History[len(p.History)-1]
	if p.Version != 2 || v.N != 2 || v.Via != viaChat || v.Agent != "desk/w9:p1" || !strings.Contains(v.By, "chat-garage-failover") {
		t.Fatalf("v2 = %+v (page v%d)", v, p.Version)
	}
	if p.Agent != "desk/w2:p1" || !strings.HasPrefix(p.By, "home") {
		t.Fatalf("the Page's publisher changed: %q %q", p.Agent, p.By)
	}
	_, _, body, _ := s.pages.body(page, 0)
	if !strings.Contains(string(body), "Visible heading, edited") || !strings.Contains(string(body), "SECRET-BODY-MARKER") {
		t.Fatalf("body = %s", body)
	}
	// The helper is not told its own version is new.
	if rec, _ := s.chats.get(page); rec.Version != 2 {
		t.Fatalf("record version = %d", rec.Version)
	}

	// A granted helper still cannot edit another Page.
	if w := editPost(s, userPage, helper, editJSON(1, "By the user", "x")); w.Code != http.StatusForbidden || !strings.Contains(w.Body, `"chat_role"`) {
		t.Fatalf("another page: %d %s", w.Code, w.Body)
	}
	// Nor publish over a key or an id: publish is not a chat route.
	if w := rec(do(s, "POST", "/api/pages", helper, pubJSON(map[string]any{"id": page, "body": "<h1>x</h1>"}))); w.Code != http.StatusForbidden || !strings.Contains(w.Body, `"chat_role"`) {
		t.Fatalf("publish by the helper: %d %s", w.Code, w.Body)
	}

	// Revoked mid-chat: the next call is refused.
	if w := grantPost(s, page, false); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if w := editPost(s, page, helper, editJSON(2, "edited", "edited again")); w.Code != http.StatusForbidden || !strings.Contains(w.Body, `"edit_not_granted"`) {
		t.Fatalf("revoked: %d %s", w.Code, w.Body)
	}
	if p := pageVersion(t, s, page); p.Version != 2 {
		t.Fatalf("a revoked edit published v%d", p.Version)
	}
}

func TestPageEditWhoMay(t *testing.T) {
	s, page, _, _ := chatWithPage(t)
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	// Another agent, neither the publisher nor a coordinator.
	if w := editPost(s, page, agentHdr("w3:p1"), editJSON(1, "Visible heading", "x")); w.Code != http.StatusForbidden || !strings.Contains(w.Body, `"page_forbidden"`) {
		t.Fatalf("other agent: %d %s", w.Code, w.Body)
	}
	// A grant to the chat is not a grant to anyone else.
	if w := grantPost(s, page, true); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if w := editPost(s, page, agentHdr("w3:p1"), editJSON(1, "Visible heading", "x")); w.Code != http.StatusForbidden || !strings.Contains(w.Body, `"page_forbidden"`) {
		t.Fatalf("other agent with a grant on: %d %s", w.Code, w.Body)
	}
	// The publisher, a coordinator and the user may; theirs are not via chat.
	for i, h := range []map[string]string{agentHdr("w2:p1"), agentHdr("w1:p1"), userHdr} {
		ifv := 1 + i
		w := rec(served(s, "POST", "/api/pages/"+page+"/edit", h, editJSON(ifv, "</h1>", string(rune('a'+i))+"</h1>")))
		if w.Code != 200 {
			t.Fatalf("caller %d: %d %s", i, w.Code, w.Body)
		}
		p := pageVersion(t, s, page)
		if v := p.History[len(p.History)-1]; v.Via != "" || p.Version != ifv+1 {
			t.Fatalf("caller %d: %+v", i, v)
		}
	}
}

func TestPageEditIsAllOrNothing(t *testing.T) {
	s, page, _, helper := chatWithPage(t)
	grantPost(s, page, true)
	for _, c := range []struct {
		body, code string
		status     int
	}{
		{editJSON(2, "Visible heading", "x"), "version_conflict", http.StatusConflict},
		{editJSON(1, "Visible heading", "Heading A", "NOT IN THE PAGE", "y"), `"edit":2`, http.StatusUnprocessableEntity},
		{editJSON(1, "<p>", "<p class=a>", "<", "["), "occurs", http.StatusUnprocessableEntity},
		{editJSON(1, "Visible", "Visible Visible", "Visible", "z"), `"edit":2`, http.StatusUnprocessableEntity},
		{editJSON(1, "", "x"), "is empty", http.StatusUnprocessableEntity},
		{`{"if_version":1}`, "bad_body", http.StatusBadRequest},
		{`{"edits":[{"old":"Visible","new":"x"}]}`, "bad_version", http.StatusBadRequest},
		{`{"if_version":1,"body":"x","edits":[{"old":"a","new":"b"}]}`, "bad_body", http.StatusBadRequest},
		{editJSON(1, "Visible", "Visible"), "no_change", http.StatusBadRequest},
	} {
		w := editPost(s, page, helper, c.body)
		if w.Code != c.status || !strings.Contains(w.Body, c.code) {
			t.Errorf("%s: %d %s, want %d %s", c.body, w.Code, w.Body, c.status, c.code)
		}
	}
	if p := pageVersion(t, s, page); p.Version != 1 {
		t.Fatalf("a failed edit published v%d", p.Version)
	}
	// A whole body.
	w := editPost(s, page, helper, `{"if_version":1,"body":"<title>Garage failover</title><h1>New</h1>"}`)
	if w.Code != 200 {
		t.Fatalf("body: %d %s", w.Code, w.Body)
	}
	if _, _, b, _ := s.pages.body(page, 0); string(b) != "<title>Garage failover</title><h1>New</h1>" {
		t.Fatalf("body = %s", b)
	}
	// Too large.
	big, _ := json.Marshal(map[string]any{"if_version": 2, "body": strings.Repeat("x", pageMaxBytes+1)})
	if w := editPost(s, page, helper, string(big)); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("big: %d %s", w.Code, w.Body)
	}
}

func TestApplyPageEdits(t *testing.T) {
	got, err := applyPageEdits("a b c", []pageEdit{{"a", "x a"}, {"x a", "y"}, {"c", "z"}})
	if err != nil || got != "y b z" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := applyPageEdits("a a", []pageEdit{{"a", "b"}}); err == nil || !strings.Contains(err.Error(), "edit 1") {
		t.Fatalf("dup: %v", err)
	}
}

func TestPageRestoreIsANewVersionAndTheUsersAlone(t *testing.T) {
	s, page, _, helper := chatWithPage(t)
	grantPost(s, page, true)
	if w := editPost(s, page, helper, editJSON(1, "Visible heading", "Changed by chat")); w.Code != 200 {
		t.Fatal(w.Body)
	}
	_, _, v1, _ := s.pages.body(page, 1)
	// Agents may not restore or grant: the helper, the publisher, a coordinator.
	for _, h := range []map[string]string{helper, agentHdr("w2:p1"), agentHdr("w1:p1")} {
		for _, path := range []string{"/restore", "/grant"} {
			w := rec(do(s, "POST", "/api/pages/"+page+path, h, `{"n":1,"edit":true}`))
			if w.Code != http.StatusForbidden || !(strings.Contains(w.Body, "chat_role") || strings.Contains(w.Body, "agent_forbidden")) {
				t.Errorf("%v %s: %d %s", h[HeaderAgent], path, w.Code, w.Body)
			}
		}
	}
	w := rec(served(s, "POST", "/api/pages/"+page+"/restore", userHdr, `{"n":1}`))
	if w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	p := pageVersion(t, s, page)
	v := p.History[len(p.History)-1]
	if p.Version != 3 || v.Via != viaRestore || v.From != 1 || v.Agent != "" {
		t.Fatalf("v3 = %+v", v)
	}
	if _, _, b, _ := s.pages.body(page, 3); string(b) != string(v1) {
		t.Fatalf("v3 body differs from v1")
	}
	for _, b := range []string{`{"n":3}`, `{"n":0}`, `{"n":9}`} {
		if w := rec(served(s, "POST", "/api/pages/"+page+"/restore", userHdr, b)); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", b, w.Code, w.Body)
		}
	}
}

func TestPageGrantLivesWithTheChat(t *testing.T) {
	s, _, page, _ := chatHub(t)
	if w := grantPost(s, page, true); w.Code != http.StatusConflict {
		t.Fatalf("grant with no chat: %d %s", w.Code, w.Body)
	}
	if code, m := chatPost(s, page, userHdr, `{}`); code != 200 {
		t.Fatalf("chat = %d %v", code, m)
	}
	grantPost(s, page, true)
	// The agents API carries the grant to the app's switch, and the options too.
	if !agentChat(t, s, "desk/w9:p1").Edit {
		t.Fatal("the chat mark lacks the grant")
	}
	// A new chat about the Page starts without it.
	if code, m := chatPost(s, page, userHdr, `{"new":true}`); code != 200 {
		t.Fatalf("new chat = %d %v", code, m)
	}
	if rec, _ := s.chats.get(page); rec.Edit {
		t.Fatalf("the new chat inherited the grant: %+v", rec)
	}
	if w := editPost(s, page, agentHdr("w9:p1"), editJSON(1, "Visible heading", "x")); w.Code != http.StatusForbidden {
		t.Fatalf("the old helper after a new chat: %d %s", w.Code, w.Body)
	}
}

func agentChat(t *testing.T, s *Server, id string) chatMark {
	t.Helper()
	for i := 0; i < 50; i++ {
		var r struct {
			Agents []struct {
				ID   string    `json:"id"`
				Chat *chatMark `json:"chat"`
			} `json:"agents"`
		}
		w := do(s, "GET", "/api/agents", userHdr, "")
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		for _, a := range r.Agents {
			if a.ID == id && a.Chat != nil {
				return *a.Chat
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no chat mark on %s", id)
	return chatMark{}
}

func TestChatMarkSaysTheChatEditedThePage(t *testing.T) {
	s, page, _, helper := chatWithPage(t)
	grantPost(s, page, true)
	if w := editPost(s, page, helper, editJSON(1, "Visible heading", "x")); w.Code != 200 {
		t.Fatal(w.Body)
	}
	m := agentChat(t, s, "desk/w9:p1")
	if m.Edited == nil || m.Edited.N != 2 || m.Edited.Prev != 1 || !strings.HasPrefix(m.Edited.By, "chat-") {
		t.Fatalf("mark = %+v %+v", m, m.Edited)
	}
	// After the publisher's next version, the line goes.
	do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"id": page, "body": "<h1>by home</h1>"}))
	if m := agentChat(t, s, "desk/w9:p1"); m.Edited != nil {
		t.Fatalf("mark after the author's publish = %+v", m.Edited)
	}
}

func TestPublishOverAChatVersionCarriesANote(t *testing.T) {
	s, page, _, helper := chatWithPage(t)
	grantPost(s, page, true)
	if w := editPost(s, page, helper, editJSON(1, "Visible heading", "x")); w.Code != 200 {
		t.Fatal(w.Body)
	}
	// With --if-version on the old version: a conflict, as before.
	if w := do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"id": page, "body": "<h1>v</h1>", "if_version": 1})); w.Code != http.StatusConflict {
		t.Fatalf("if_version: %d %s", w.Code, w.Body)
	}
	w := do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"id": page, "body": "<h1>v</h1>"}))
	var r struct {
		Note string `json:"note"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	if w.Code != 200 || r.Note != "v2 was made by chat-garage-failover for the user: read it before replacing it" {
		t.Fatalf("publish: %d %s", w.Code, w.Body)
	}
	// The next publish, over the publisher's own version, has none.
	w = do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"id": page, "body": "<h1>w</h1>"}))
	if strings.Contains(w.Body.String(), `"note"`) {
		t.Fatalf("second publish: %s", w.Body)
	}
}

func TestPrunePinsThePublishersNewest(t *testing.T) {
	s, page, _, helper := chatWithPage(t)
	grantPost(s, page, true)
	s.pages.noRate = true
	for i := 1; i <= pageMaxVersions+3; i++ {
		b, _ := json.Marshal(map[string]any{"if_version": i, "body": "<h1>chat " + string(rune('a'+i)) + "</h1>"})
		if w := editPost(s, page, helper, string(b)); w.Code != 200 {
			t.Fatalf("edit %d: %d %s", i, w.Code, w.Body)
		}
	}
	p := pageVersion(t, s, page)
	if len(p.History) != pageMaxVersions || p.History[0].N != 1 || p.History[1].N != p.Version-pageMaxVersions+2 {
		ns := []int{}
		for _, v := range p.History {
			ns = append(ns, v.N)
		}
		t.Fatalf("kept %v (v%d)", ns, p.Version)
	}
	if _, _, b, err := s.pages.body(page, 1); err != nil || !strings.Contains(string(b), "SECRET-BODY-MARKER") {
		t.Fatalf("v1's body: %v", err)
	}
	// Dropped versions lose their files.
	if _, err := os.Stat(s.pages.bodyPath(page, 2, "html")); !os.IsNotExist(err) {
		t.Fatalf("v2's file is still there: %v", err)
	}
}

func TestPruneVersions(t *testing.T) {
	p := Page{Agent: "h/a"}
	mk := func(n int, agent, via string) PageVersion { return PageVersion{N: n, By: "x", Agent: agent, Via: via} }
	h := []PageVersion{mk(1, "h/a", ""), mk(2, "h/c", "chat"), mk(3, "h/a", ""), mk(4, "h/c", "chat"), mk(5, "h/c", "chat")}
	keep, drop := pruneVersions(p, h, 3)
	if len(keep) != 3 || keep[0].N != 3 || keep[1].N != 4 || keep[2].N != 5 || len(drop) != 2 {
		t.Fatalf("keep %v drop %v", keep, drop)
	}
	keep, _ = pruneVersions(p, h, 2)
	if keep[0].N != 3 || keep[1].N != 5 {
		t.Fatalf("pinned keep %v", keep)
	}
	// An old version with no maker counts as the publisher's.
	h[0] = PageVersion{N: 1}
	h[2] = mk(3, "", "restore")
	keep, _ = pruneVersions(p, h, 2)
	if keep[0].N != 1 || keep[1].N != 5 {
		t.Fatalf("legacy keep %v", keep)
	}
}
