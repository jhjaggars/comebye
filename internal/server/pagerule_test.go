package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/pages"
	"github.com/jhjaggars/comebye/internal/park"
)

// farHdr is an agent of another host reaching the hub through the tailnet.
func farHdr(pane string) map[string]string {
	return map[string]string{HeaderAgent: pane, HeaderAgentHost: "elsewhere", "Tailscale-User-Login": "me@example.com", HeaderForwarded: "1"}
}

func updateBody(id string, ifv int, body string) string {
	m := map[string]any{"id": id, "body": body}
	if ifv > 0 {
		m["if_version"] = ifv
	}
	return pubJSON(m)
}

// Any agent on the Page's host may add a version, if it says which version it
// started from; the one that made the newest version need not.
func TestPageUpdateByAnotherAgentOnTheHost(t *testing.T) {
	s, _, _ := todoServer(t)
	p := pageOf(t, do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"key": "k", "body": "<p>one"})).Body.Bytes())
	other := agentHdr("w3:p1")

	// Without a version: refused, naming the version and the flag, by id and by key.
	for _, body := range []string{updateBody(p.ID, 0, "<p>x"), pubJSON(map[string]any{"key": "k", "body": "<p>x"})} {
		w := do(s, "POST", "/api/pages", other, body)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"version_required"`) ||
			!strings.Contains(w.Body.String(), "version 1") || !strings.Contains(w.Body.String(), "--if-version 1") {
			t.Fatalf("no version: %d %s", w.Code, w.Body)
		}
	}
	// With the right one: a new version, made by that agent.
	w := do(s, "POST", "/api/pages", other, updateBody(p.ID, 1, "<p>two"))
	u := pageOf(t, w.Body.Bytes())
	if w.Code != 200 || u.Version != 2 || u.Agent != "desk/w2:p1" || u.By != p.By || u.History[1].Agent != "desk/w3:p1" || u.History[1].By == "" {
		t.Fatalf("other agent with the version: %d %+v", w.Code, u)
	}
	// With an old one: a conflict, nothing published.
	if w := do(s, "POST", "/api/pages", other, updateBody(p.ID, 1, "<p>three")); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"version_conflict"`) {
		t.Fatalf("old version: %d %s", w.Code, w.Body)
	}
	// The first publisher did not make the newest version: it must say the version too.
	if w := do(s, "POST", "/api/pages", agentHdr("w2:p1"), updateBody(p.ID, 0, "<p>x")); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "version_required") {
		t.Fatalf("publisher after another's version: %d %s", w.Code, w.Body)
	}
	// The one that made the newest version may go on without (nobody wrote since).
	if w := do(s, "POST", "/api/pages", other, updateBody(p.ID, 0, "<p>four")); w.Code != 200 {
		t.Fatalf("last writer: %d %s", w.Code, w.Body)
	}
	// The user and a coordinator are not asked; neither are the app's own paths.
	for _, h := range []map[string]string{userHdr, agentHdr("w1:p1")} {
		if w := do(s, "POST", "/api/pages", h, updateBody(p.ID, 0, "<p>by them")); w.Code != 200 {
			t.Fatalf("user/coordinator: %d %s", w.Code, w.Body)
		}
	}
	if w := do(s, "POST", "/api/pages/"+p.ID+"/restore", userHdr, `{"n":1}`); w.Code != 200 {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	// An agent on another host is refused, with or without a version.
	for _, ifv := range []int{0, 6} {
		if w := do(s, "POST", "/api/pages", farHdr("w3:p1"), updateBody(p.ID, ifv, "<p>x")); w.Code != 403 || !strings.Contains(w.Body.String(), "page_forbidden") {
			t.Errorf("other host (if_version %d): %d %s", ifv, w.Code, w.Body)
		}
	}
	// Deleting stays with the user, a coordinator and the publisher.
	if w := do(s, "DELETE", "/api/pages/"+p.ID, other, ""); w.Code != 403 {
		t.Errorf("another agent deletes: %d %s", w.Code, w.Body)
	}
	if w := do(s, "DELETE", "/api/pages/"+p.ID, agentHdr("w2:p1"), ""); w.Code != 200 {
		t.Errorf("publisher deletes: %d %s", w.Code, w.Body)
	}
}

// A caller that may not read a Page (scope, labels) may not change it: it is
// as if there were none.
func TestPageUpdateKeepsTheReadLimits(t *testing.T) {
	rg := newScopeReadRig(t, "work", true)
	s := rg.s
	cur, _ := s.pages.Get(rg.homePage)
	if w := do(s, "POST", "/api/pages", coordHdr, updateBody(rg.homePage, cur.Version, "# mine")); w.Code != http.StatusNotFound {
		t.Errorf("out-of-scope update = %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/pages", coordHdr, updateBody(rg.workPage, 1, "# work v2")); w.Code != http.StatusOK {
		t.Errorf("in-scope update = %d %s", w.Code, w.Body)
	}
}

// A tagged node changes only its own host's Pages.
func TestPageUpdateTaggedNodeOwnAndOtherHost(t *testing.T) {
	r := newRigWith(t, false, func(c *Config) { c.AllowCap = testCap; c.StateDir = t.TempDir() })
	r.addPeer("w1", "https://w1.t.ts.net", "tag:worker")
	r.addPeer("w2", "https://w2.t.ts.net", "tag:worker")
	r.who.setHolder("w1.t.ts.net", "tag:worker")
	code, body := r.serve("POST", "/api/pages", `{"body":"<p>from w1","key":"k"}`, map[string]string{HeaderAgent: "w:1"})
	if code != http.StatusCreated {
		t.Fatalf("publish: %d %s", code, body)
	}
	mine := pageOf(t, []byte(body))
	// Another pane of the same node, with the version: in.
	if code, body := r.serve("POST", "/api/pages", `{"id":"`+mine.ID+`","body":"<p>2","if_version":1}`, map[string]string{HeaderAgent: "w:9"}); code != 200 {
		t.Errorf("same node: %d %s", code, body)
	}
	// A Page of another host (the user's) is not its to change.
	code, body = r.call(r.main, "POST", "/api/pages", `{"body":"# user"}`, map[string]string{"Tailscale-User-Login": "me@example.com"})
	if code != http.StatusCreated {
		t.Fatalf("user publish: %d %s", code, body)
	}
	theirs := pageOf(t, []byte(body))
	if code, _ := r.serve("POST", "/api/pages", `{"id":"`+theirs.ID+`","body":"x","if_version":1}`, nil); code != 403 {
		t.Errorf("tagged node on another host's Page: %d", code)
	}
}

// pruneVersions with several writers: the first publisher's newest plain
// version stays, however many others wrote after it.
func TestPageVersionsKeepThePublishersNewest(t *testing.T) {
	s, _, _ := todoServer(t)
	p := pageOf(t, do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"body": "<p>orig"})).Body.Bytes())
	cur := p.Version
	for i := 0; i < pages.PageMaxVersions+3; i++ {
		who := agentHdr("w3:p1")
		if i%2 == 1 {
			who = agentHdr("w4:p1")
		}
		w := do(s, "POST", "/api/pages", who, updateBody(p.ID, cur, "<p>x"+strings.Repeat("y", i)))
		if w.Code != 200 {
			t.Fatalf("update %d: %d %s", i, w.Code, w.Body)
		}
		cur = pageOf(t, w.Body.Bytes()).Version
	}
	got, _ := s.pages.Get(p.ID)
	if len(got.History) > pages.PageMaxVersions || got.History[0].N != 1 || got.History[0].Agent != "desk/w2:p1" {
		t.Fatalf("history = %+v", got.History)
	}
}

// ---- comments follow the work ----

func agentsOf(as ...herdr.AgentInfo) []herdr.AgentInfo { return as }

func TestPageThreadFollowsAResume(t *testing.T) {
	s, _, _ := todoServer(t)
	p := pages.Page{ID: "pg_x", Agent: "desk/w2:p1", By: "home (desk/w2:p1)", Host: "desk", Handoff: ""}

	// The publisher runs: it gets them.
	if a, via, ok := s.pageThread(p, agentsOf(cbAgent("w2:p1", "home", herdr.StatusIdle))); !ok || a.ID != "desk/w2:p1" || via != "publisher" {
		t.Fatalf("publisher: %v %v %v", a.ID, via, ok)
	}
	// A reused pane id: another agent is at w2:p1 now, and the publisher is gone.
	if a, _, ok := s.pageThread(p, agentsOf(cbAgent("w2:p1", "someone-else", herdr.StatusIdle))); ok {
		t.Fatalf("a reused pane id got the comments: %v", a.ID)
	}
	// Parked, then resumed in a new pane: the park record leads to it.
	now := time.Now()
	rec := park.Record{ID: "pk_resume0001", Name: "home", Kind: "claude", Host: "desk", PaneID: "w2:p1", ParkedAt: now.Add(-time.Hour)}
	if err := s.parkStore().Add(rec); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := s.pageThread(p, nil); ok {
		t.Fatal("a parked publisher is running")
	}
	if _, err := s.parkStore().Update(rec.ID, func(x *park.Record) { x.ResumedAt, x.ResumedPane = &now, "w7:p1" }); err != nil {
		t.Fatal(err)
	}
	if a, via, ok := s.pageThread(p, agentsOf(cbAgent("w7:p1", "home", herdr.StatusIdle))); !ok || a.ID != "desk/w7:p1" || via != "resumed" {
		t.Fatalf("resumed: %v %v %v", a.ID, via, ok)
	}
	// ...and the reused id w2:p1 (a stranger) still gets nothing when it is the only one.
	if _, _, ok := s.pageThread(p, agentsOf(cbAgent("w2:p1", "stranger", herdr.StatusIdle))); ok {
		t.Fatal("a stranger at the old pane id")
	}

	// The handoff's current agent leads, whoever it is now.
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/a", AgentID: "desk/w8:p1", AgentName: "home", Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	p.Handoff = e.ID
	if a, via, ok := s.pageThread(p, agentsOf(cbAgent("w2:p1", "home", herdr.StatusIdle), cbAgent("w8:p1", "home", herdr.StatusIdle))); !ok || a.ID != "desk/w8:p1" || via != "handoff" {
		t.Fatalf("handoff: %v %v %v", a.ID, via, ok)
	}
	// A different agent at the handoff's pane id (reused) does not count.
	if a, via, ok := s.pageThread(p, agentsOf(cbAgent("w8:p1", "other", herdr.StatusIdle))); ok {
		t.Fatalf("reused handoff pane: %v %v", a.ID, via)
	}
}

// The user's comments reach the resumed agent, not the pane id it left, and
// it may update and delete its own Page from its new pane.
func TestPageCommentsAndUpdateAfterAResume(t *testing.T) {
	s, fh, _ := coordServer(t)
	quietQueue(t, s)
	p := pageOf(t, do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"body": "<title>T</title><h1>hi</h1>"})).Body.Bytes())

	now := time.Now()
	rec := park.Record{ID: "pk_resume0002", Name: "home", Kind: "claude", Host: "desk", PaneID: "w2:p1", ParkedAt: now.Add(-time.Hour)}
	if err := s.parkStore().Add(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.parkStore().Update(rec.ID, func(x *park.Record) { x.ResumedAt, x.ResumedPane = &now, "w7:p1" }); err != nil {
		t.Fatal(err)
	}
	// The pane w2:p1 is taken by a stranger; the resumed agent is at w7:p1.
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{
			{Name: "coordinator", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusIdle},
			{Name: "stranger", PaneID: "w2:p1", Agent: "pi", Status: herdr.StatusIdle},
			{Name: "home", PaneID: "w7:p1", Agent: "claude", Status: herdr.StatusIdle},
		}
	})
	waitFleet(t, s, func(as []herdr.AgentInfo) bool { return hasAgent(as, "desk/w7:p1") })
	var resp struct {
		Sent, Note string
	}
	w := do(s, "POST", "/api/pages/"+p.ID+"/comments", userHdr, `{"version":1,"comments":[{"quote":"hi","note":"n"}]}`)
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	items := s.pq.list("", true)
	if resp.Sent != "queued" || len(items) == 0 || items[len(items)-1].Agent != "desk/w7:p1" {
		t.Fatalf("comments: %+v, queued %+v", resp, items)
	}
	for _, it := range items {
		if it.Agent == "desk/w2:p1" {
			t.Fatalf("the stranger at the reused pane got %+v", it)
		}
	}
	// The resumed agent (new pane id) updates, with the version, and deletes.
	if w := do(s, "POST", "/api/pages", agentHdr("w7:p1"), updateBody(p.ID, 0, "<p>x")); w.Code != http.StatusConflict {
		t.Fatalf("resumed, no version: %d %s", w.Code, w.Body)
	}
	if w := do(s, "POST", "/api/pages", agentHdr("w7:p1"), updateBody(p.ID, 1, "<title>T</title><p>x")); w.Code != 200 {
		t.Fatalf("resumed update: %d %s", w.Code, w.Body)
	}
	if w := do(s, "DELETE", "/api/pages/"+p.ID, agentHdr("w3:p1"), ""); w.Code != 403 {
		t.Fatalf("another agent deletes: %d", w.Code)
	}
	if w := do(s, "DELETE", "/api/pages/"+p.ID, agentHdr("w7:p1"), ""); w.Code != 200 {
		t.Fatalf("resumed publisher deletes: %d %s", w.Code, w.Body)
	}
}

// When none runs, the comments stay in To do, and the answer says so.
func TestPageCommentsWithNoOneRunning(t *testing.T) {
	s, fh, _ := coordServer(t)
	quietQueue(t, s)
	p := pageOf(t, do(s, "POST", "/api/pages", agentHdr("w2:p1"), pubJSON(map[string]any{"body": "<h1>hi</h1>"})).Body.Bytes())
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{{Name: "coordinator", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusIdle}}
	})
	waitFleet(t, s, func(as []herdr.AgentInfo) bool { return !hasAgent(as, "desk/w2:p1") })
	body := do(s, "POST", "/api/pages/"+p.ID+"/comments", userHdr, `{"version":1,"comments":[{"quote":"hi","note":"n"}]}`).Body.String()
	if !strings.Contains(body, `"sent":"none"`) || !strings.Contains(body, "no agent is working on this page's thread") {
		t.Fatalf("answer: %s", body)
	}
	if n := len(s.todos.List("all")); n < 1 {
		t.Fatalf("to do items = %d", n)
	}
}

func hasAgent(as []herdr.AgentInfo, id string) bool {
	for _, a := range as {
		if a.ID == id {
			return true
		}
	}
	return false
}
