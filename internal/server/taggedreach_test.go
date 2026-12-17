package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// A tagged worker may reach only its own host's entries: these tests call
// the real handlers through Serve with the capability (fake WhoIs, real
// capPeers), as the worker on host w1 (see newReadRig).

// It may not attach a decision set to a plan: a set holds or fails the plan
// it names. An unknown plan id is refused the same way, so the answer says
// nothing about which plans exist.
func TestTaggedWorkerCannotAttachASetToAPlan(t *testing.T) {
	r := newReadRig(t)
	p, err := r.s.ledger.AddPlan(ledger.Plan{Title: "user plan", Size: 2, By: "me"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := r.s.todos.PlanGate(p.ID)
	for _, id := range []string{p.ID, "h0000000000a"} {
		body := strings.Replace(setBody, `"set":{`, `"set":{"plan":"`+id+`",`, 1)
		code, out := r.asTagged("POST", "/api/todos", body)
		if code != http.StatusForbidden || !strings.Contains(out, "worker_forbidden") {
			t.Errorf("set naming plan %s: %d %s", id, code, out)
		}
	}
	after, _ := r.s.todos.PlanGate(p.ID)
	got, _ := r.s.ledger.GetPlan(p.ID)
	if after != before || len(got.Sets) != 0 {
		t.Errorf("the plan changed: gate %s -> %s, sets %v", before, after, got.Sets)
	}
	// A set with no plan still files.
	if code, out := r.asTagged("POST", "/api/todos", setBody); code != http.StatusCreated {
		t.Errorf("a set with no plan: %d %s", code, out)
	}
}

// It may not file a Page on a plan, by naming the plan or the plan's
// planner, and a Page it files goes on its own host's handoffs only.
func TestTaggedWorkerCannotFileAPageOnAPlan(t *testing.T) {
	r := newReadRig(t)
	planner := r.ledgerEntry(ledger.Entry{Host: "kube", Repo: "/r", RepoName: "r", Branch: "plan", AgentID: "kube/wC:p1", PaneID: "wC:p1", Status: ledger.Running})
	own := r.ledgerEntry(ledger.Entry{Host: "w1", Repo: "/r", RepoName: "r", Branch: "own", AgentID: "w1/wS:p1", PaneID: "wS:p1", Status: ledger.Running})
	named, err := r.s.ledger.AddPlan(ledger.Plan{Title: "user plan", Size: 2, By: "me", Page: "pg_original"})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := r.s.ledger.AddPlan(ledger.Plan{Title: "planned", Size: 2, By: "me", Planner: planner.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range []map[string]any{
		{"body": "# spec", "plan": named.ID},
		{"body": "# spec", "plan": "h0000000000a"},
		{"body": "# spec", "handoff": planner.ID},
	} {
		code, out := r.asTagged("POST", "/api/pages", pubJSON(b))
		if code != http.StatusForbidden || !strings.Contains(out, "worker_forbidden") {
			t.Errorf("%v: %d %.200s", b, code, out)
		}
	}
	if got, _ := r.s.ledger.GetPlan(named.ID); got.Page != "pg_original" {
		t.Errorf("the named plan's Page: %s", got.Page)
	}
	if got, _ := r.s.ledger.GetPlan(empty.ID); got.Page != "" {
		t.Errorf("the planner's plan's Page: %s", got.Page)
	}
	// Its own Pages, and on its own host's handoffs, still publish.
	for _, b := range []map[string]any{{"body": "# notes"}, {"body": "# notes", "handoff": own.ID}} {
		if code, out := r.asTagged("POST", "/api/pages", pubJSON(b)); code != http.StatusCreated {
			t.Errorf("%v: %d %.200s", b, code, out)
		}
	}
}

// The archive keeps only its own host's rows.
func TestTaggedArchivedOnlyItsOwnHost(t *testing.T) {
	r := newReadRig(t)
	for _, e := range []ledger.Entry{
		{Host: "kube", Repo: "/r", RepoName: "r", Branch: "other", Worktree: "/home/u/other-wt", AgentID: "kube/wS:p1", PaneID: "wS:p1", Status: ledger.Finished},
		{Host: "w1", Repo: "/r", RepoName: "r", Branch: "own", Worktree: "/home/u/own-wt", AgentID: "w1/wS:p1", PaneID: "wS:p1", Status: ledger.Finished},
	} {
		e = r.ledgerEntry(e)
		if _, err := r.s.ledger.Archive(e.ID, ledger.Archival{At: time.Now(), By: "me", Why: "why " + e.Host}); err != nil {
			t.Fatal(err)
		}
	}
	code, body := r.asTagged("GET", "/api/archived", "")
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var v struct {
		Archived []archivedRow `json:"archived"`
		Count    int           `json:"count"`
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	if v.Count != 1 || len(v.Archived) != 1 || v.Archived[0].Host != "w1" || strings.Contains(body, "other-wt") || strings.Contains(body, "why kube") {
		t.Errorf("archived: %s", body)
	}
	_, all := r.call(r.main, "GET", "/api/archived", "", forwarded("lab", "wZ:p1"))
	if !strings.Contains(all, "other-wt") || !strings.Contains(all, "own-wt") {
		t.Errorf("an untagged agent lost rows: %s", all)
	}
}

// The hub's checks run only on its own host's entries.
func TestTaggedHubCheckOnlyItsOwnHost(t *testing.T) {
	r := newReadRig(t)
	e := r.ledgerEntry(ledger.Entry{Host: "kube", Repo: "/r", RepoName: "r", Branch: "other", Worktree: "/w", AgentID: "kube/wS:p1", PaneID: "wS:p1", Status: ledger.Running})
	if _, _, err := r.s.ledger.Report("kube/wS:p1", "pushed abc1234 and CI green", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, body := r.asTagged("GET", "/api/ledger/"+e.ID+"/hubcheck", "")
	if code != http.StatusForbidden || !strings.Contains(body, "read_forbidden") || strings.Contains(body, "abc1234") {
		t.Errorf("another host's entry: %d %s", code, body)
	}
	// A hub check reaches a peer as its checks call. The hub also asks a new
	// peer for its push key and who it is, on its own and at any time, so
	// "no call since" is not the test: no checks call is.
	if n := r.kube.count("/api/checks"); n != 0 {
		t.Errorf("the hub ran its checks on the other host: %v", r.kube.calls())
	}
	own := r.ledgerEntry(ledger.Entry{Host: "w1", Repo: "/r", RepoName: "r", Branch: "own", AgentID: "w1/wS:p1", PaneID: "wS:p1", Status: ledger.Running})
	if code, body := r.asTagged("GET", "/api/ledger/"+own.ID+"/hubcheck", ""); code != 200 {
		t.Errorf("its own entry: %d %s", code, body)
	}
}

// The scratch prune is the host's own business, not a tagged worker's.
func TestTaggedWorkerCannotPruneScratch(t *testing.T) {
	r := newReadRig(t)
	r.s.cfg.ScratchDir = t.TempDir()
	if code, body := r.asTagged("POST", "/api/scratch", `{"dry_run":true}`); code != http.StatusForbidden || !strings.Contains(body, "worker_forbidden") {
		t.Errorf("%d %s", code, body)
	}
}

// A to-do or a review names only a Page it sees: its own host's.
func TestTaggedToDoNamesOnlyPagesItSees(t *testing.T) {
	r := newReadRig(t)
	pub := func(code int, body string) string {
		t.Helper()
		var p struct {
			Page struct {
				ID string `json:"id"`
			} `json:"page"`
		}
		if json.Unmarshal([]byte(body), &p); code != http.StatusCreated || p.Page.ID == "" {
			t.Fatalf("publish: %d %s", code, body)
		}
		return p.Page.ID
	}
	page := pubJSON(map[string]any{"body": "# a page", "title": "a title"})
	other := pub(r.call(r.main, "POST", "/api/pages", page, forwarded("kube", "wS:p1")))
	own := pub(r.asTagged("POST", "/api/pages", pubJSON(map[string]any{"body": "# mine"})))
	for _, kind := range []string{"review", "action"} {
		code, body := r.asTagged("POST", "/api/todos", `{"question":"look?","kind":"`+kind+`","page":{"id":"`+other+`"}}`)
		if code != http.StatusBadRequest || strings.Contains(body, "a title") {
			t.Errorf("%s naming another host's Page: %d %s", kind, code, body)
		}
		if code, body := r.asTagged("POST", "/api/todos", `{"question":"look `+kind+`?","kind":"`+kind+`","page":{"id":"`+own+`"}}`); code != http.StatusCreated {
			t.Errorf("%s naming its own Page: %d %s", kind, code, body)
		}
	}
}

// Other hosts' outlines do not say which plan an entry belongs to.
func TestTaggedOutlinesHaveNoPlan(t *testing.T) {
	r := newReadRig(t)
	p, err := r.s.ledger.AddPlan(ledger.Plan{Title: "user plan", Size: 2, By: "me"})
	if err != nil {
		t.Fatal(err)
	}
	r.ledgerEntry(ledger.Entry{Host: "kube", Repo: "/r", RepoName: "r", Branch: "other", AgentID: "kube/wS:p1", PaneID: "wS:p1", Status: ledger.Running, PlanID: p.ID})
	code, body := r.asTagged("GET", "/api/ledger", "")
	if code != 200 || strings.Contains(body, p.ID) {
		t.Errorf("%d %s", code, body)
	}
}

// A role recorded for a pane on a tagged node gives that node nothing: any
// process there could claim the pane.
func TestTaggedWorkerIsNeverACoordinator(t *testing.T) {
	r := newReadRig(t)
	if err := r.s.recordRole("w1/wS:p1", "", RoleCoordinator, "test"); err != nil {
		t.Fatal(err)
	}
	code, body := r.asTagged("POST", "/api/todos", `{"question":"wait on another","waiting":"kube/wS:p1"}`)
	if code != http.StatusForbidden || !strings.Contains(body, "waiting_forbidden") {
		t.Errorf("%d %s", code, body)
	}
}

// taggedReaches: the policy lets a tagged worker reach the route, and its
// handler keeps it to its own host (the entry's why).
func taggedReaches(p policy) bool { return p.tagged != reachNone && p.tagged != reachRefused }

// Every route, called as a tagged worker: those it gets past the guard and
// its handler's refusal on are exactly those the policy table says it
// reaches.
func TestEveryRouteOpenToATaggedWorkerIsListed(t *testing.T) {
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, AgentToken: testToken}, nil, nil)
	tag := tagged{node: "vm1.tail.ts.net", tag: "tag:worker", peer: "vm1"}
	subst := regexp.MustCompile(`\{[^}]*\}`)
	open := map[string]bool{}
	for _, pat := range registeredPatterns(t) {
		if pat == "GET /" || strings.HasPrefix(pat, "GET /stt/") { // static files, no API
			continue
		}
		method, path, _ := strings.Cut(pat, " ")
		q := httptest.NewRequest(method, subst.ReplaceAllString(path, "x"), strings.NewReader("{}"))
		q.Header.Set("Content-Type", "application/json")
		q.Header.Set(HeaderAgent, "w5:p1")
		ctx, cancel := context.WithTimeout(context.WithValue(q.Context(), taggedKey{}, tag), 3*time.Second)
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, q.WithContext(ctx))
		cancel()
		if w.Code == http.StatusUnauthorized || (w.Code == http.StatusForbidden && (strings.Contains(w.Body.String(), `"worker_forbidden"`) || strings.Contains(w.Body.String(), `"agent_forbidden"`))) {
			continue
		}
		open[pat] = true
		if !taggedReaches(policyOf(pat)) {
			t.Errorf("%s is open to a tagged worker (%d %.80s): its entry in the policy table must say so, and why it stays on its own host", pat, w.Code, w.Body.String())
		}
	}
	for pat, p := range policies {
		if taggedReaches(p) && !open[pat] {
			t.Errorf("the policy table lets a tagged worker reach %s, but it is refused", pat)
		}
	}
}
