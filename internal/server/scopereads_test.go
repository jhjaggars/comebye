package server

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/archive"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/park"
)

// scopeReadRig is writeRig with something of each side on every read path: plans,
// queued prompts, a landing queue, archived sessions, park records, hub
// events and Pages. home-proj is personal, work-proj is work; the
// coordinator (desk/w1:p1, personal-side) has the scope the test gives it.
type scopeReadRig struct {
	*writeRig
	homePlan, workPlan, barePlan string
	homePlanE, workPlanE         ledger.Entry
	homeLand, workLand           ledger.Entry
	homePage, workPage, userPage string
	homePrompt, workPrompt       string
}

func newScopeReadRig(t *testing.T, scope string, labels bool) *scopeReadRig {
	t.Helper()
	rg := &scopeReadRig{writeRig: newWriteRig(t, scope, labels)}
	s := rg.s
	add := func(e ledger.Entry) ledger.Entry {
		got, err := s.ledger.Add(e)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	plan := func(title string) string {
		p, err := s.ledger.AddPlan(ledger.Plan{Title: title, Size: 1, By: "w"})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	rg.homePlan, rg.workPlan, rg.barePlan = plan("home plan"), plan("work plan"), plan("bare plan")
	// Running members, handed off by the coordinator (they are its handoffs).
	coord := &ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}
	rg.homePlanE = add(ledger.Entry{Host: "desk", RepoName: "home-proj", Branch: "feat/home-plan", AgentID: "desk/w5:p5", Status: ledger.Running, PlanID: rg.homePlan, Brief: "home brief", ReplyTo: coord})
	rg.workPlanE = add(ledger.Entry{Host: "desk", RepoName: "work-proj", Branch: "feat/work-plan", AgentID: "desk/w4:p4", Status: ledger.Running, PlanID: rg.workPlan, Brief: "work brief", ReplyTo: coord})
	appr := &ledger.Approval{By: "me", At: time.Now(), Queued: true}
	rg.homeLand = add(ledger.Entry{Host: "desk", Repo: "/x/home-proj", RepoName: "home-proj", Branch: "feat/home-land", AgentID: "desk/w3:p3", Status: ledger.Landing, LandingState: ledger.LandingState{Approval: appr}})
	rg.workLand = add(ledger.Entry{Host: "desk", Repo: "/x/work-proj", RepoName: "work-proj", Branch: "feat/work-land", AgentID: "desk/w8:p8", Status: ledger.Landing, LandingState: ledger.LandingState{Approval: appr}})
	// Archived sessions the Archived screen lists (they need an Archival).
	for _, e := range []ledger.Entry{rg.homeArch, rg.workArch} {
		if _, _, err := s.ledger.Fixture(e.ID, func(x *ledger.Entry) { x.Archive = &ledger.Archival{At: time.Now(), By: "hub", Why: "old"} }); err != nil {
			t.Fatal(err)
		}
	}
	// Hub events about each side, and one about no entry.
	s.logEvent(evArchive, rg.home.ID, "home", "", "home event")
	s.logEvent(evArchive, rg.work.ID, "work", "", "work event")
	s.logEvent(evSweep, "", "", "", "sweep event")
	// Queued prompts to each side's worker.
	for _, p := range []struct {
		to  string
		out *string
	}{{rg.homeAgent, &rg.homePrompt}, {rg.workAgent, &rg.workPrompt}} {
		it, _, err := s.pq.add(QueuedPrompt{Agent: p.to, Text: "later " + p.to, From: "me"})
		if err != nil {
			t.Fatal(err)
		}
		*p.out = it.ID
	}
	// Park records on each side.
	for _, r := range []park.Record{
		{ID: "pk_00000000a1", Name: "home-parked", Kind: "claude", Host: "desk", Worktree: "/home/u/.worktrees/home-proj/feat-a", ParkedAt: time.Now()},
		{ID: "pk_00000000b2", Name: "work-parked", Kind: "claude", Host: "desk", Worktree: "/home/u/.worktrees/work-proj/feat-b", ParkedAt: time.Now()},
	} {
		if err := s.parkStore().Add(r); err != nil {
			t.Fatal(err)
		}
	}
	// Pages: the home agent's (w2:p1 works in home-proj), one for the work
	// handoff, and the user's (no project).
	pub := func(hdr map[string]string, body string) string {
		w := do(s, "POST", "/api/pages", hdr, body)
		if w.Code != http.StatusCreated {
			t.Fatalf("publish = %d %s", w.Code, w.Body)
		}
		return pageIDOf(t, w.Body.Bytes())
	}
	rg.homePage = pub(agentHdr("w2:p1"), `{"title":"home page","body":"# home"}`)
	rg.workPage = pub(userHdr, `{"title":"work page","body":"# work","handoff":"`+rg.work.ID+`"}`)
	rg.userPage = pub(userHdr, `{"title":"user page","body":"# user"}`)
	return rg
}

var coordHdr = agentHdr("w1:p1")

func pageIDOf(t *testing.T, body []byte) string {
	t.Helper()
	var v struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	if err := json.Unmarshal(body, &v); err != nil || v.Page.ID == "" {
		t.Fatalf("no page in %s", body)
	}
	return v.Page.ID
}

func get(t *testing.T, s *Server, path string, hdr map[string]string) string {
	t.Helper()
	w := do(s, "GET", path, hdr, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, w.Code, w.Body)
	}
	return w.Body.String()
}

// listChecks are the list reads: what a reader of the work side only must
// see (work) and must not (home), in each one's answer.
func (rg *scopeReadRig) listChecks() map[string]struct {
	path       string
	work, home []string
} {
	type c = struct {
		path       string
		work, home []string
	}
	return map[string]c{
		"ledger":        {"/api/ledger", []string{"feat/work\"", rg.workPlan, "work brief", rg.workAgent}, []string{"feat/home\"", rg.homePlan, "home brief", rg.homeAgent}},
		"board":         {"/api/board", []string{"feat/work-plan", "feat/work-land", "work question?", "work event"}, []string{"feat/home", "home question?", "home event", "sweep event"}},
		"log":           {"/api/log?since=1h", []string{"work event"}, []string{"home event", "sweep event"}},
		"todos":         {"/api/todos?state=all", []string{rg.workTodo}, []string{rg.homeTodo}},
		"coordinators":  {"/api/coordinators", []string{rg.workPlanE.ID}, []string{rg.homePlanE.ID}},
		"agents":        {"/api/agents", []string{"desk/w1:p1"}, []string{"desk/w2:p1"}},
		"agents full":   {"/api/agents?full=1", []string{"desk/w1:p1"}, []string{"desk/w2:p1"}},
		"plans":         {"/api/plans", []string{rg.workPlan}, []string{rg.homePlan, rg.barePlan}},
		"queue":         {"/api/queue?all=1", []string{rg.workPrompt}, []string{rg.homePrompt}},
		"landing queue": {"/api/landings/queue", []string{rg.workLand.ID}, []string{rg.homeLand.ID}},
		"archived":      {"/api/archived", []string{rg.workArch.ID}, []string{rg.homeArch.ID}},
		"parked":        {"/api/parked?all=1", []string{"work-parked"}, []string{"home-parked"}},
		"parked all":    {"/api/parked/all", []string{"work-parked"}, []string{"home-parked"}},
		"host parked":   {"/api/hosts/desk/parked?all=1", []string{"work-parked"}, []string{"home-parked"}},
		"pages":         {"/api/pages", []string{rg.workPage}, []string{rg.homePage, rg.userPage}},
	}
}

// A coordinator scoped to the work side sees only work on every list read.
func TestScopeReadsFilterLists(t *testing.T) {
	rg := newScopeReadRig(t, "work", true)
	for name, c := range rg.listChecks() {
		body := get(t, rg.s, c.path, coordHdr)
		for _, want := range c.work {
			if !strings.Contains(body, want) {
				t.Errorf("%s: missing %q: %s", name, want, body)
			}
		}
		for _, bad := range c.home {
			if strings.Contains(body, bad) {
				t.Errorf("%s: shows %q to a work-scoped coordinator: %s", name, bad, body)
			}
		}
	}
}

// The user, a coordinator with scope all, and anyone while there are no
// labels see everything, as before.
func TestScopeReadsAllSeeEverything(t *testing.T) {
	for _, tc := range []struct {
		name   string
		scope  string
		labels bool
		hdr    map[string]string
	}{
		{"user", "work", true, userHdr},
		{"scope all", "all", true, coordHdr},
		{"no labels", "work", false, coordHdr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rg := newScopeReadRig(t, tc.scope, tc.labels)
			for name, c := range rg.listChecks() {
				if name == "agents" || name == "agents full" {
					continue // the fake herdr's agents: the work worker is gone
				}
				body := get(t, rg.s, c.path, tc.hdr)
				for _, want := range append(append([]string{}, c.work...), c.home...) {
					if !strings.Contains(body, want) {
						t.Errorf("%s: missing %q: %s", name, want, body)
					}
				}
			}
		})
	}
}

// Single reads of something out of scope: not found (a to-do, a plan, a
// Page), or out_of_scope (an agent's git state and panel, a hub check);
// in scope they answer.
func TestScopeReadsSingleItems(t *testing.T) {
	rg := newScopeReadRig(t, "work", true)
	s := rg.s
	for name, c := range map[string]struct {
		path string
		code int
	}{
		"todo":          {"/api/todos/" + rg.homeTodo, http.StatusNotFound},
		"plan":          {"/api/plans/" + rg.homePlan, http.StatusNotFound},
		"page":          {"/api/pages/" + rg.homePage, http.StatusNotFound},
		"page body":     {"/api/pages/" + rg.homePage + "?body=1", http.StatusNotFound},
		"user page":     {"/api/pages/" + rg.userPage, http.StatusNotFound},
		"page preview":  {"/api/pages/" + rg.homePage + "/preview", http.StatusNotFound},
		"page thumb":    {"/api/pages/" + rg.homePage + "/thumb", http.StatusNotFound},
		"inspect":       {"/api/inspect?agent=" + rg.homeAgent, http.StatusForbidden},
		"hub check":     {"/api/ledger/" + rg.home.ID + "/hubcheck", http.StatusForbidden},
		"panel events":  {"/api/agents/w2:p1/panel/events", http.StatusForbidden},
		"usage":         {"/api/usage", http.StatusForbidden},
		"usage of home": {"/api/usage?project=home-proj", http.StatusForbidden},
	} {
		w := do(s, "GET", c.path, coordHdr, "")
		if w.Code != c.code {
			t.Errorf("%s = %d %s, want %d", name, w.Code, w.Body, c.code)
		}
		if c.code == http.StatusForbidden && !strings.Contains(w.Body.String(), "out_of_scope") {
			t.Errorf("%s: %s", name, w.Body)
		}
	}
	for name, path := range map[string]string{
		"todo": "/api/todos/" + rg.workTodo,
		"plan": "/api/plans/" + rg.workPlan,
		"page": "/api/pages/" + rg.workPage + "?body=1",
	} {
		if w := do(s, "GET", path, coordHdr, ""); w.Code != http.StatusOK {
			t.Errorf("%s in scope = %d %s", name, w.Code, w.Body)
		}
	}
	if w := do(s, "GET", "/api/usage?project=work-proj", coordHdr, ""); strings.Contains(w.Body.String(), "out_of_scope") {
		t.Errorf("usage of an in-scope project refused: %s", w.Body)
	}
	// A plan lists only the members the reader reads.
	if body := get(t, s, "/api/plans/"+rg.workPlan, coordHdr); strings.Contains(body, "home-proj") {
		t.Errorf("plan shows a home member: %s", body)
	}
	// The user reads them all.
	for _, path := range []string{"/api/todos/" + rg.homeTodo, "/api/pages/" + rg.homePage + "?body=1", "/api/pages/" + rg.userPage, "/api/plans/" + rg.homePlan} {
		if w := do(s, "GET", path, userHdr, ""); w.Code != http.StatusOK {
			t.Errorf("user %s = %d %s", path, w.Code, w.Body)
		}
	}
}

// A Page takes its project at publish: the handoff it names, else the
// publishing agent's worktree; the user's has none. An update keeps it, and
// an agent may not add a version to a Page it may not read.
func TestPageProjectAtPublish(t *testing.T) {
	rg := newScopeReadRig(t, "work", true)
	s := rg.s
	for id, want := range map[string]string{rg.homePage: "home-proj", rg.workPage: "work-proj", rg.userPage: ""} {
		p, ok := s.pages.Get(id)
		if !ok || p.Project != want {
			t.Errorf("page %s project = %q, want %q", id, p.Project, want)
		}
	}
	w := do(s, "POST", "/api/pages", userHdr, `{"id":"`+rg.homePage+`","body":"# home v2"}`)
	if p, _ := s.pages.Get(rg.homePage); w.Code != http.StatusOK || p.Project != "home-proj" {
		t.Errorf("update = %d %s, project %q", w.Code, w.Body, p.Project)
	}
	if w := do(s, "POST", "/api/pages", coordHdr, `{"id":"`+rg.homePage+`","body":"# mine now"}`); w.Code != http.StatusNotFound {
		t.Errorf("out-of-scope update = %d %s, want 404", w.Code, w.Body)
	}
	if w := do(s, "DELETE", "/api/pages/"+rg.homePage, coordHdr, ""); w.Code != http.StatusNotFound {
		t.Errorf("out-of-scope delete = %d %s, want 404", w.Code, w.Body)
	}
	// The coordinator's own Page (it works in no project) stays its own.
	w = do(s, "POST", "/api/pages", coordHdr, `{"title":"coord page","body":"# mine"}`)
	if id := pageIDOf(t, w.Body.Bytes()); !strings.Contains(get(t, s, "/api/pages", coordHdr), id) {
		t.Errorf("own page %q not listed", id)
	}
}

// A handoff --after a step outside what the caller reads is refused: the
// step's report would go into the new worker's prompt.
func TestScopeAfterNeedsReadableSteps(t *testing.T) {
	rg := newScopeReadRig(t, "work", true)
	w := do(rg.s, "POST", "/api/handoffs", coordHdr, `{"host":"desk","repo":"/x/work-proj","branch":"feat/next","kind":"claude","brief":"Next.","after":["`+rg.home.ID+`"]}`)
	if !refusedFor(w.Code, w.Body.String(), "out_of_scope") || !strings.Contains(w.Body.String(), rg.home.ID) {
		t.Errorf("after a home step = %d %s", w.Code, w.Body)
	}
	w = do(rg.s, "POST", "/api/handoffs", coordHdr, `{"host":"desk","repo":"/x/work-proj","branch":"feat/next","kind":"claude","brief":"Next.","after":["`+rg.work.ID+`"]}`)
	if strings.Contains(w.Body.String(), "out_of_scope") {
		t.Errorf("after a work step refused: %s", w.Body)
	}
}

// A read-only coordinator (no scope) reads what its side allows: a
// personal-side one reads everything.
func TestScopeReadsReadOnlyBySide(t *testing.T) {
	rg := newScopeReadRig(t, "", true)
	body := get(t, rg.s, "/api/todos?state=all", coordHdr)
	if !strings.Contains(body, rg.homeTodo) || !strings.Contains(body, rg.workTodo) {
		t.Errorf("read-only personal coordinator: %s", body)
	}
	// Made work-side (its host labelled work), it reads only work.
	l := rg.s.labels.get()
	l.Hosts["desk"] = SideWork
	if _, err := rg.s.labels.put(*l, "me"); err != nil {
		t.Fatal(err)
	}
	body = get(t, rg.s, "/api/todos?state=all", coordHdr)
	if strings.Contains(body, rg.homeTodo) || !strings.Contains(body, rg.workTodo) {
		t.Errorf("read-only work-side coordinator: %s", body)
	}
	if body := get(t, rg.s, "/api/pages", coordHdr); strings.Contains(body, rg.userPage) || strings.Contains(body, rg.homePage) {
		t.Errorf("work-side coordinator sees personal or project-less pages: %s", body)
	}
}

// recall keeps only the sessions and threads of projects the reader reads.
func TestScopeReadsRecall(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	rg := newScopeReadRig(t, "work", true)
	rg.s.cfg.RecallIndex = scopeRecallIndex(t)
	q := func(hdr map[string]string, body string) (int, string) {
		w := do(rg.s, "POST", "/api/recall/query", hdr, body)
		return w.Code, w.Body.String()
	}
	for _, op := range []string{`{"op":"search","args":["zebra"]}`, `{"op":"list"}`, `{"op":"threads"}`} {
		code, body := q(coordHdr, op)
		if code != 200 || !strings.Contains(body, "work-proj") || strings.Contains(body, "home-proj") {
			t.Errorf("%s as work-scoped = %d %s", op, code, body)
		}
		code, body = q(userHdr, op)
		if code != 200 || !strings.Contains(body, "work-proj") || !strings.Contains(body, "home-proj") {
			t.Errorf("%s as user = %d %s", op, code, body)
		}
	}
	if code, body := q(coordHdr, `{"op":"show","args":["`+scopeHomeSID+`"]}`); code != http.StatusNotFound {
		t.Errorf("show of a home session = %d %s", code, body)
	}
	if code, body := q(coordHdr, `{"op":"show","args":["`+scopeWorkSID+`"]}`); code != 200 {
		t.Errorf("show of a work session = %d %s", code, body)
	}
}

const (
	scopeHomeSID = "55555555-5555-4555-8555-555555555555"
	scopeWorkSID = "66666666-6666-4666-8666-666666666666"
)

// scopeRecallIndex is an index with one session in each project.
func scopeRecallIndex(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for sid, cwd := range map[string]string{scopeHomeSID: "/home/u/.worktrees/home-proj/feat-a", scopeWorkSID: "/home/u/.worktrees/work-proj/feat-b"} {
		sess := filepath.Join(d, "claude", "-p"+sid[:4], sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(sess), 0o755); err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(map[string]any{"type": "user", "sessionId": sid, "cwd": cwd, "timestamp": "2026-10-03T08:00:00Z", "message": map[string]any{"role": "user", "content": "zebra notes"}})
		if err := os.WriteFile(sess, append(line, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := archive.Config{Encryption: archive.ModeNone, Dir: filepath.Join(d, "store"), ClaudeDir: filepath.Join(d, "claude"), PiDir: filepath.Join(d, "pi"), Host: "desk"}
	a, err := cfg.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunFinal(cfg.Sources()); err != nil {
		t.Fatal(err)
	}
	o, err := cfg.OpenIdentity()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d, "index.db")
	if _, err := (&archive.Index{Path: path}).Sync(a, o, nil, archive.SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	return path
}
