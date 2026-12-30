package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/pages"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/todo"
)

func getBoard(t *testing.T, s *Server, hdr map[string]string) BoardView {
	t.Helper()
	w := do(s, "GET", "/api/board", hdr, "")
	if w.Code != 200 {
		t.Fatalf("board = %d %s", w.Code, w.Body)
	}
	var v BoardView
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	return v
}

func laneOf(t *testing.T, v BoardView, key string) BoardLane {
	t.Helper()
	for _, l := range v.Lanes {
		if l.Key == key {
			return l
		}
	}
	t.Fatalf("no lane %s", key)
	return BoardLane{}
}

func laneIDs(l BoardLane) string {
	var ids []string
	for _, it := range l.Items {
		ids = append(ids, it.ID)
	}
	return strings.Join(ids, ",")
}

func TestBoardLanesFromRecords(t *testing.T) {
	s, _, _ := todoServer(t)
	now := time.Now()
	old := now.Add(-5 * 24 * time.Hour)
	add := func(e ledger.Entry) string {
		t.Helper()
		e.Host, e.Repo, e.RepoName, e.Branch = "desk", "/r/comebye", "comebye", "feat/"+e.AgentName
		got, err := s.ledger.Add(e)
		if err != nil {
			t.Fatal(err)
		}
		return got.ID
	}
	fin := now.Add(-time.Hour)
	run := add(ledger.Entry{AgentName: "w-run", Status: ledger.Running, Brief: "build the thing", Model: "sonnet"})
	wait := add(ledger.Entry{AgentName: "w-wait", Status: ledger.Waiting, After: []string{run}, Brief: "later"})
	rtl := add(ledger.Entry{AgentName: "w-ready", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &fin}, Brief: "done, not landed"})
	research := add(ledger.Entry{AgentName: "w-res", Status: ledger.Finished, Purpose: "research", RoundState: ledger.RoundState{FinishedAt: &fin}})
	lnd := add(ledger.Entry{AgentName: "w-landing", Status: ledger.Landing, LandingState: ledger.LandingState{Approval: &ledger.Approval{At: fin}}})
	ld := add(ledger.Entry{AgentName: "w-landed", Status: ledger.Landed, RoundState: ledger.RoundState{FinishedAt: &fin}})
	ldOld := add(ledger.Entry{AgentName: "w-landed-old", Status: ledger.Landed, RoundState: ledger.RoundState{FinishedAt: &old}})
	rm := add(ledger.Entry{AgentName: "w-rtr-landed", Status: ledger.ReadyToRemove, RemovalState: ledger.RemovalState{MarkedFrom: ledger.Landed}, RoundState: ledger.RoundState{FinishedAt: &fin}})
	rm2 := add(ledger.Entry{AgentName: "w-rtr-never", Status: ledger.ReadyToRemove, RemovalState: ledger.RemovalState{MarkedFrom: ledger.Finished}, RoundState: ledger.RoundState{FinishedAt: &fin}})
	_ = []string{ldOld, rm2}

	q, _, err := s.todos.Add(todo.Todo{Question: "ship it?", Kind: "decision", CreatedBy: "agent", Waiting: &todo.TodoAgent{ID: "desk/w2:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	done, _, _ := s.todos.Add(todo.Todo{Question: "old", Kind: "decision", CreatedBy: "agent"})
	s.todos.Mu.Lock()
	for i := range s.todos.Data.Items {
		if s.todos.Data.Items[i].ID == done.ID {
			s.todos.Data.Items[i].State = todo.TodoDone
		}
	}
	s.todos.Mu.Unlock()
	rel, _, _ := s.todos.Add(todo.Todo{Question: "release v1.2.3", Kind: "release", CreatedBy: "agent", Release: &rollout.TodoRelease{Version: "v1.2.3", Commit: "abc1234", State: rollout.RelTagged}})
	dis, _, _ := s.todos.Add(todo.Todo{Question: "release v1.0.0", Kind: "release", CreatedBy: "agent", Release: &rollout.TodoRelease{Version: "v1.0.0", Commit: "abc1234", State: rollout.RelTagged, Dismissed: true}})

	v := getBoard(t, s, userHdr)
	if len(v.Lanes) != 7 {
		t.Fatalf("lanes = %d", len(v.Lanes))
	}
	for _, it := range laneOf(t, v, "running").Items {
		if it.ID == run && it.Model != "sonnet" {
			t.Errorf("the running card's model = %q, want sonnet", it.Model)
		}
	}
	check := func(key string, count int, ids ...string) {
		t.Helper()
		l := laneOf(t, v, key)
		if l.Count != count || l.Rule == "" {
			t.Errorf("%s: count %d rule %q, want %d", key, l.Count, l.Rule, count)
		}
		for _, id := range ids {
			if !strings.Contains(laneIDs(l), id) {
				t.Errorf("%s lacks %s: %s", key, id, laneIDs(l))
			}
		}
	}
	check(laneNeeds, 1, q.ID)
	check(laneRunning, 1, run)
	check(laneWaiting, 2, wait, rel.ID)
	check(laneLanding, 2, rtl, lnd)
	check(laneReports, 1, research)
	check(laneLanded, 2, ld, rm)
	for _, l := range v.Lanes {
		if strings.Contains(laneIDs(l), dis.ID) || strings.Contains(laneIDs(l), done.ID) {
			t.Errorf("dismissed or done item shown in %s", l.Key)
		}
	}
	if v.Loose.Reports != 0 || v.Loose.ReadyToRemove != 1 {
		t.Errorf("loose = %+v", v.Loose)
	}
	if it := laneOf(t, v, laneNeeds).Items[0]; it.Project != "Not tied to a project" || it.Kind != "decision" {
		t.Errorf("needs item = %+v", it)
	}
	if it := laneOf(t, v, laneWaiting).Items; !strings.Contains(it[0].Detail+it[1].Detail, "queued behind "+run+"") {
		t.Errorf("waiting detail = %+v", it)
	}
}

func TestBoardIsReadOnlyAndAuthed(t *testing.T) {
	s, _, _ := todoServer(t)
	if w := do(s, "GET", "/api/board", nil, ""); w.Code == 200 {
		t.Fatalf("anonymous board = %d", w.Code)
	}
	if w := do(s, "POST", "/api/board", userHdr, "{}"); w.Code != 405 && w.Code != 404 {
		t.Fatalf("POST board = %d", w.Code)
	}
}

func TestBoardDialogBlockedIsNeedsYou(t *testing.T) {
	fh, client := startFakeLaunchHerdr(t)
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{
			{Name: "coordinator", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusIdle},
			{Name: "home", PaneID: "w2:p1", Agent: "pi", Status: herdr.StatusBlocked},
		}
	})
	m := managerWith(t, client, "desk", 2)
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), AgentToken: testToken}, client, m)
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "comebye", Branch: "b", AgentName: "home", AgentID: "desk/w2:p1", PaneID: "w2:p1", Status: ledger.Running, Brief: "b"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		v := getBoard(t, s, userHdr)
		if n := laneOf(t, v, laneNeeds); n.Count == 1 && n.Items[0].ID == e.ID && n.Items[0].Type == "dialog" {
			if laneOf(t, v, laneRunning).Count != 0 {
				t.Fatal("also in running")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("not in Needs you: %+v", v.Lanes)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A lane longer than the cap keeps the newest items, whatever order the
// ledger holds them in, and its count still says how many there are.
func TestBoardCapKeepsNewest(t *testing.T) {
	s, _, _ := todoServer(t)
	now := time.Now()
	n := boardMaxItems + 9
	var newest, oldest string
	for i := 0; i < n; i++ { // added oldest first, so the newest come last in the ledger
		fin := now.Add(-time.Duration(n-i) * time.Hour)
		got, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: "/r/c", RepoName: "comebye", Branch: fmt.Sprintf("feat/b%d", i), AgentName: fmt.Sprintf("w%d", i), Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &fin}})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			oldest = got.ID
		}
		newest = got.ID
	}
	l := laneOf(t, getBoard(t, s, userHdr), laneLanding)
	if l.Count != n || len(l.Items) != boardMaxItems {
		t.Fatalf("count %d items %d, want %d and %d", l.Count, len(l.Items), n, boardMaxItems)
	}
	if l.Items[0].ID != newest || strings.Contains(laneIDs(l), oldest) {
		t.Errorf("newest first %v, oldest shown %v", l.Items[0].ID == newest, strings.Contains(laneIDs(l), oldest))
	}
}

// A finished research handoff is a card in Reports to read, with its report
// flag, purpose and the Pages published for it; a marked one is not.
func TestBoardReportsLane(t *testing.T) {
	s, _, _ := todoServer(t)
	fin := time.Now().Add(-time.Hour)
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: "/r/c", RepoName: "comebye", Branch: "r/etcd", AgentName: "etcd-op", Status: ledger.Finished, Purpose: "research", RoundState: ledger.RoundState{FinishedAt: &fin, FinalReport: "# findings"}})
	if err != nil {
		t.Fatal(err)
	}
	s.pages.Mu.Lock()
	s.pages.Data.Pages = append(s.pages.Data.Pages, pages.Page{ID: "pg_etcd", Title: "etcd lifecycle", Handoff: e.ID})
	s.pages.Mu.Unlock()
	l := laneOf(t, getBoard(t, s, userHdr), laneReports)
	if l.Count != 1 || len(l.Items) != 1 {
		t.Fatalf("reports lane = %+v", l)
	}
	it := l.Items[0]
	if it.ID != e.ID || !it.Report || it.Kind != "research" || len(it.Pages) != 1 || it.Pages[0].ID != "pg_etcd" {
		t.Errorf("item = %+v", it)
	}
}

// Whether finished work is a report or work to land comes from its purpose,
// else its branch prefix: a poc/ branch is a report, a docs/ one is not.
func TestBoardLanesByBranchPurpose(t *testing.T) {
	s, _, _ := todoServer(t)
	fin := time.Now().Add(-time.Hour)
	add := func(branch, purpose string) string {
		t.Helper()
		e, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: "/r/c", RepoName: "comebye", Branch: branch, AgentName: branch, Status: ledger.Finished, Purpose: purpose, RoundState: ledger.RoundState{FinishedAt: &fin, FinalReport: "r"}})
		if err != nil {
			t.Fatal(err)
		}
		return e.ID
	}
	poc, docs, declared := add("poc/x", ""), add("docs/x", ""), add("feat/y", "eval")
	v := getBoard(t, s, userHdr)
	reports, landing := laneIDs(laneOf(t, v, laneReports)), laneIDs(laneOf(t, v, laneLanding))
	if !strings.Contains(reports, poc) || strings.Contains(landing, poc) {
		t.Errorf("poc/x: reports %s, landing %s", reports, landing)
	}
	if !strings.Contains(landing, docs) || strings.Contains(reports, docs) {
		t.Errorf("docs/x: reports %s, landing %s", reports, landing)
	}
	if !strings.Contains(reports, declared) {
		t.Errorf("declared eval: reports %s", reports)
	}
	for _, it := range laneOf(t, v, laneReports).Items {
		if it.ID == poc && it.Kind != "poc" {
			t.Errorf("poc card kind = %q", it.Kind)
		}
	}
}

// A loop worker between passes is on the board as running, with its phase,
// since its last pass ended: not under Landing as a finished worker.
func TestBoardLoopWorkerBetweenPasses(t *testing.T) {
	s, _, _ := todoServer(t)
	pass := time.Now().Add(-20 * time.Minute).UTC().Truncate(time.Second)
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "comebye", Branch: "steward/notes", AgentName: "steward", AgentID: "desk/w5:p1", PaneID: "w5:p1",
		Status: ledger.Running, Brief: "b", LoopState: ledger.LoopState{Loop: "run a steward pass", LoopEveryMinutes: 60, LastPassAt: &pass}})
	if err != nil {
		t.Fatal(err)
	}
	v := getBoard(t, s, userHdr)
	r := laneOf(t, v, laneRunning)
	if r.Count != 1 || r.Items[0].ID != e.ID || r.Items[0].Phase != "between passes (every 1h)" || r.Items[0].Since != pass.Format(time.RFC3339) {
		t.Fatalf("running = %+v", r.Items)
	}
}

// The rows the Status page draws from the board: each is a handoff (or a
// release) and the lane it must be in, or "" for none.
func TestBoardRowsForStatus(t *testing.T) {
	s, _, _ := todoServer(t)
	now := time.Now()
	hourAgo, fourDays, fiveDays := now.Add(-time.Hour), now.Add(-4*24*time.Hour), now.Add(-5*24*time.Hour)
	add := func(e ledger.Entry) string {
		t.Helper()
		e.Host, e.Repo, e.RepoName, e.Branch = "desk", "/r/comebye", "comebye", "feat/"+e.AgentName
		got, err := s.ledger.Add(e)
		if err != nil {
			t.Fatal(err)
		}
		return got.ID
	}
	failed := add(ledger.Entry{AgentName: "w-failed", Status: ledger.Failed, Error: "the worker never started", RoundState: ledger.RoundState{FinishedAt: &hourAgo}})
	failedNoTime := add(ledger.Entry{AgentName: "w-failed-new", Status: ledger.Failed, Error: "no pane"})
	failedOld := add(ledger.Entry{AgentName: "w-failed-old", Status: ledger.Failed, RoundState: ledger.RoundState{FinishedAt: &fiveDays}})
	landedToday := add(ledger.Entry{AgentName: "w-landed-today", Status: ledger.Landed, RoundState: ledger.RoundState{FinishedAt: &fourDays},
		LandingState: ledger.LandingState{LandCheck: &ledger.LandCheck{At: hourAgo, OK: true, State: ledger.LandLanded}},
	})
	finishedOld := add(ledger.Entry{AgentName: "w-finished-old", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &fiveDays}})
	finishedRep := add(ledger.Entry{AgentName: "w-finished-rep", Status: ledger.Finished, RoundState: ledger.RoundState{FinishedAt: &hourAgo, FinalReport: "## Summary\nFixed."}})
	held := add(ledger.Entry{AgentName: "w-held", Status: ledger.Waiting, WaitKind: waitNotReady, WaitNote: "held until its host's agent is signed in"})
	// Reading the board runs a release pass, which would try the held handoff
	// in the background: its directory is outside the launch roots, so it
	// would turn failed, at times before the board is built. Its host counts
	// as asked already (an hour ahead, so no slow run outlasts the pacing).
	s.coord.mu.Lock()
	s.coord.notReadyAt = map[string]time.Time{"desk": now.Add(time.Hour)}
	s.coord.mu.Unlock()
	rel, _, err := s.todos.Add(todo.Todo{Question: "release v1.2.4", Kind: "release", CreatedBy: "agent", Release: &rollout.TodoRelease{Version: "v1.2.4", Commit: "abc1234", State: rollout.RelTagged}})
	if err != nil {
		t.Fatal(err)
	}

	v := getBoard(t, s, userHdr)
	where := func(id string) (string, BoardItem) {
		for _, l := range v.Lanes {
			for _, it := range l.Items {
				if it.ID == id {
					return l.Key, it
				}
			}
		}
		return "", BoardItem{}
	}
	for _, c := range []struct{ name, id, lane string }{
		{"failed an hour ago", failed, laneFailed},
		{"failed, no finish time", failedNoTime, laneFailed},
		{"failed five days ago", failedOld, ""},
		{"finished four days ago, landed today", landedToday, laneLanded},
		{"finished five days ago, not landed", finishedOld, laneLanding},
		{"finished with a report, to land", finishedRep, laneLanding},
		{"held for sign-in", held, laneWaiting},
		{"a release rolling out", rel.ID, laneWaiting},
	} {
		if got, _ := where(c.id); got != c.lane {
			t.Errorf("%s: lane %q, want %q", c.name, got, c.lane)
		}
	}
	if _, it := where(failed); it.Detail != "the worker never started" || it.State != "failed" {
		t.Errorf("failed item = %+v", it)
	}
	// A fix still to land keeps its report readable on the board, as Status showed it before.
	if _, it := where(finishedRep); !it.Report {
		t.Errorf("finished item with a report has report=false: %+v", it)
	}
	if _, it := where(finishedOld); it.Report {
		t.Errorf("finished item with no report has report=true: %+v", it)
	}
	if _, it := where(held); it.Detail != "held until its host's agent is signed in" {
		t.Errorf("held item detail = %q", it.Detail)
	}
	if _, it := where(rel.ID); it.Type != "release" || it.Title != "Release v1.2.4" {
		t.Errorf("release item = %+v", it)
	}
}

// A landing worker stuck on a dialog needs the user, as a running one does:
// it is in Needs you, not under Ready to land, or landing.
func TestBoardLandingBlockedIsNeedsYou(t *testing.T) {
	fh, client := startFakeLaunchHerdr(t)
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{
			{Name: "coordinator", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusIdle},
			{Name: "lander", PaneID: "w2:p1", Agent: "pi", Status: herdr.StatusBlocked},
		}
	})
	m := managerWith(t, client, "desk", 2)
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), AgentToken: testToken}, client, m)
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "comebye", Branch: "b", AgentName: "lander", AgentID: "desk/w2:p1", PaneID: "w2:p1", Status: ledger.Landing, LandingState: ledger.LandingState{Approval: &ledger.Approval{At: time.Now()}}, Brief: "b"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		v := getBoard(t, s, userHdr)
		if n := laneOf(t, v, laneNeeds); n.Count == 1 && n.Items[0].ID == e.ID && n.Items[0].Type == "dialog" {
			if n.Items[0].State != "landing" {
				t.Errorf("state = %q, want landing", n.Items[0].State)
			}
			if laneOf(t, v, laneLanding).Count != 0 {
				t.Fatal("also under landing")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("not in Needs you: %+v", v.Lanes)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
