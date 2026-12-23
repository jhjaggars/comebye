package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	reportpkg "github.com/jhjaggars/comebye/internal/report"
	"github.com/jhjaggars/comebye/internal/todo"
)

// askRig is a hub with one real repository, a worker (w2:p1, slice P3 of a
// plan) that reported, the plan's running shepherd (w3:p1) and a coordinator
// (w1:p1). RelaySend records what the hub types into agents.
type askRig struct {
	s     *Server
	r     landedRepo
	e     ledger.Entry
	tip   string
	plan  ledger.Plan
	mu    sync.Mutex
	typed []string // "agent id: text"
}

func newAskRig(t *testing.T) *askRig {
	t.Helper()
	fh, client := startFakeLaunchHerdr(t)
	fh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{
			{Name: "coordinator", PaneID: "w1:p1", Agent: "claude", Status: herdr.StatusIdle},
			{Name: "home", PaneID: "w2:p1", Agent: "pi", Status: herdr.StatusIdle},
			{Name: "shep", PaneID: "w3:p1", Agent: "claude", Status: herdr.StatusIdle},
		}
	})
	m := managerWith(t, client, "desk", 3)
	s := newServer(t, Config{AllowLogins: []string{"me@example.com"}, ReadLines: 100, HostName: "desk", StateDir: t.TempDir(), AgentToken: testToken, LaunchRoots: []string{t.TempDir()}}, client, m)
	s.findExec = func(name string) bool { return name == "pi" || name == "claude" }
	s.askPoll, s.askWait = 10*time.Millisecond, 100*time.Millisecond
	s.cleanupWait = time.Second
	t.Cleanup(s.asking.Wait)
	t.Cleanup(s.waitBackground)
	if err := s.recordRole("desk/w1:p1", "coordinator", RoleCoordinator, "me"); err != nil {
		t.Fatal(err)
	}
	s.todos.Send = func(context.Context, herdr.AgentInfo, string) error { return nil }
	r := newLandedRepo(t)
	tip := r.edit(t, r.wt, 3, "the worker's change")
	s.cfg.LaunchRoots = []string{r.repo[:strings.LastIndex(r.repo, "/")]}
	s.cfg.WorktreeRoot = t.TempDir()
	shep, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: r.repo, RepoName: "proj", Branch: "shepherd", Base: "main", AgentID: "desk/w3:p1", PaneID: "w3:p1", AgentName: "shep", Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.ledger.AddPlan(ledger.Plan{Title: "Plan", Size: 1, Shepherd: shep.ID, LandRule: ledger.LandRuleAnswers, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: r.repo, RepoName: "proj", Branch: "w", Base: "main", AgentID: "desk/w2:p1", PaneID: "w2:p1", AgentName: "home", Worktree: r.wt, Status: ledger.Running, PlanID: p.ID, Slice: "P3", ReplyTo: &ledger.Ref{AgentID: "desk/w3:p1"}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := reportpkg.ParseFields(json.RawMessage(`{"decisions":[],"risk":{"undo":{"level":"low","why":"one revert"},"blast_radius":{"level":"low","why":"one package"},"new_dependencies":{"level":"low","why":"none"},"production":{"level":"low","why":"none"},"sensitive_data":{"level":"low","why":"none"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ledger.ReportFields("desk/w2:p1", "## Summary\nbuilt the thing as "+tip, false, f, time.Now().Add(-time.Hour)); !ok {
		t.Fatal("report")
	}
	e, _ = s.ledger.Get(e.ID)
	a := &askRig{s: s, r: r, e: e, tip: tip, plan: p}
	s.todos.RelaySend = func(_ context.Context, ag herdr.AgentInfo, text string) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.typed = append(a.typed, ag.ID+": "+text)
		return nil
	}
	return a
}

func (a *askRig) typedTo(agent string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []string
	for _, x := range a.typed {
		if strings.HasPrefix(x, agent+": ") {
			out = append(out, x)
		}
	}
	return out
}

// ready says the slice is ready, as the caller.
func (a *askRig) ready(t *testing.T, hdr map[string]string, body string) (int, todo.Todo, map[string]any) {
	t.Helper()
	w := do(a.s, "POST", "/api/landings/ready", hdr, body)
	var out struct {
		Todo todo.Todo `json:"todo"`
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	var m map[string]any
	json.Unmarshal(w.Body.Bytes(), &m)
	return w.Code, out.Todo, m
}

func (a *askRig) answer(t *testing.T, id, body string) {
	t.Helper()
	if w := do(a.s, "POST", "/api/todos/"+id+"/answer", userHdr, body); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
}

// settled waits until the hub decided what the answer did.
func (a *askRig) settled(t *testing.T, id string) todo.Todo {
	t.Helper()
	var it todo.Todo
	until(t, "the hub decides", func() bool {
		it, _ = a.s.todos.Get(id)
		return it.Land != nil && it.Land.Outcome != ""
	})
	return it
}

// The owner (the shepherd) or the worker says the slice is ready; the hub
// files the one question, with the report's summary, the worker's risk view
// and its own checks, waiting on the plan's shepherd, with exact marks. A
// second question for the slice is refused and names the open one.
func TestReadyFilesOneLandingQuestionPerSlice(t *testing.T) {
	a := newAskRig(t)
	code, it, out := a.ready(t, agentHdr("w3:p1"), `{"agent_id":"desk/w2:p1"}`)
	if code != 200 || it.ID == "" {
		t.Fatalf("ready = %d %v", code, out)
	}
	if it.Source != todo.SourceLanding || it.Land == nil || it.Land.Slice != "P3" || it.Land.Plan != a.plan.ID || it.Land.Tip != a.tip || it.Land.Via != "desk" {
		t.Fatalf("land = %+v source %q", it.Land, it.Source)
	}
	if it.Waiting == nil || it.Waiting.ID != "desk/w3:p1" {
		t.Fatalf("waits on %+v: want the plan's shepherd", it.Waiting)
	}
	if len(it.Options) != 2 || len(it.Options[0].Lands) != 1 || it.Options[0].Lands[0] != "P3" || len(it.Options[1].Lands) != 0 {
		t.Fatalf("options = %+v", it.Options)
	}
	for _, want := range []string{"built the thing", "Commit:", short(a.tip), "The hub checked itself", "commit(s) of the branch are not in main", "The worker's own view of the risk", "Undo: low: one revert"} {
		if !strings.Contains(it.Context, want) {
			t.Errorf("the question lacks %q:\n%s", want, it.Context)
		}
	}
	if it.Risk == nil || it.Risk.Handoff != a.e.ID {
		t.Fatalf("risk = %+v", it.Risk)
	}
	// A second question: from the worker itself, from the shepherd.
	for name, hdr := range map[string]map[string]string{"worker": agentHdr("w2:p1"), "shepherd": agentHdr("w3:p1")} {
		body := `{"agent_id":"desk/w2:p1"}`
		if name == "worker" {
			body = `{}`
		}
		code, _, out := a.ready(t, hdr, body)
		if code != 409 || out["code"] != "already_asked" || !strings.Contains(out["message"].(string), it.ID) {
			t.Fatalf("%s asks again = %d %v", name, code, out)
		}
	}
	if n := len(a.s.todos.List("")); n != 1 {
		t.Fatalf("%d items, want 1", n)
	}
}

// Somebody else's agent may not say a slice is ready.
func TestReadyRefusedForAnAgentThatOwnsNothing(t *testing.T) {
	a := newAskRig(t)
	a.s.recordRole("desk/w1:p1", "", "", "")
	w := do(a.s, "POST", "/api/landings/ready", agentHdr("w9:p1"), `{"agent_id":"desk/w2:p1"}`)
	if w.Code != 403 {
		t.Fatalf("stranger = %d %s", w.Code, w.Body)
	}
}

// The user's answer in the app is the slice's landing permission when the
// worker asked, and "Land it" starts the lander at once, with nothing sent
// to the coordinator; the owner is told what the hub did.
func TestLandItStartsTheLanderAndGoesToTheOwner(t *testing.T) {
	a := newAskRig(t)
	_, it, _ := a.ready(t, agentHdr("w2:p1"), `{}`) // the worker says it of itself
	if it.ID == "" {
		t.Fatal("no question")
	}
	a.answer(t, it.ID, `{"text":"ok 1","choice":[1]}`)
	got := a.settled(t, it.ID)
	if !got.Land.Started {
		t.Fatalf("outcome: %s", got.Land.Outcome)
	}
	if ok, why := getPlan(t, a.s, a.plan.ID).LandCovers("P3"); !ok {
		t.Fatalf("no permission recorded: %s", why)
	}
	if ok, _ := getPlan(t, a.s, a.plan.ID).LandCovers("P4"); ok {
		t.Fatal("the permission covers a slice the question is not about")
	}
	l := landerFor(t, a.s, a.e.ID)
	if n := landersOf(a); n != 1 {
		t.Fatalf("%d landers", n)
	}
	if l.Lands != a.e.ID || !strings.Contains(l.Brief, a.tip) {
		t.Fatalf("lander = %+v", l)
	}
	if g, _ := a.s.ledger.Get(a.e.ID); g.Status != ledger.Landing || g.Approval.Tip != a.tip || g.Approval.Via != "desk" {
		t.Fatalf("entry = %s %+v", g.Status, g.Approval)
	}
	until(t, "the shepherd is told", func() bool { return len(a.typedTo("desk/w3:p1")) == 1 })
	if msg := a.typedTo("desk/w3:p1")[0]; !strings.Contains(msg, "started the lander") || !strings.Contains(msg, "do not land this slice yourself") {
		t.Fatalf("the shepherd was told: %s", msg)
	}
	// The shepherd is typed into before the hub marks the notice sent, so wait for that (the relay is done) and only then
	// say that nothing is left for the coordinator and that it was never typed into.
	until(t, "the relay of the answer is done", func() bool { return len(a.s.todos.PendingNotices()) == 0 })
	if n := len(a.typedTo("desk/w1:p1")); n != 0 {
		t.Fatalf("the coordinator was typed into: %v", a.typedTo("desk/w1:p1"))
	}
	if n := len(a.typedTo("desk/w3:p1")); n != 1 {
		t.Fatalf("the shepherd was told %d times: %v", n, a.typedTo("desk/w3:p1"))
	}
}

// "Hold it" records the answer, starts nothing, and is relayed to the owner.
func TestHoldItStartsNothing(t *testing.T) {
	a := newAskRig(t)
	_, it, _ := a.ready(t, agentHdr("w3:p1"), `{"agent_id":"desk/w2:p1"}`)
	a.answer(t, it.ID, `{"text":"ok 2","choice":[2]}`)
	got := a.settled(t, it.ID)
	if got.Land.Started || !strings.Contains(got.Land.Outcome, "nothing was started") {
		t.Fatalf("outcome: %+v", got.Land)
	}
	if e, _ := a.s.ledger.Get(a.e.ID); e.Status != ledger.Finished || e.Approval != nil {
		t.Fatalf("entry = %s %+v", e.Status, e.Approval)
	}
	if ok, _ := getPlan(t, a.s, a.plan.ID).LandCovers("P3"); ok {
		t.Fatal("holding it gave a permission")
	}
	until(t, "the shepherd is told", func() bool { return len(a.typedTo("desk/w3:p1")) == 1 })
}

// A branch that moved after the question was filed lands nothing: the user
// is asked again, about the commit now on it, and the new question is the
// open one.
func TestMovedBranchAsksAgain(t *testing.T) {
	a := newAskRig(t)
	_, it, _ := a.ready(t, agentHdr("w3:p1"), `{"agent_id":"desk/w2:p1"}`)
	newTip := a.r.edit(t, a.r.wt, 4, "a later commit the user never saw")
	a.answer(t, it.ID, `{"text":"ok 1","choice":[1]}`)
	got := a.settled(t, it.ID)
	if got.Land.Started || !strings.Contains(got.Land.Outcome, "asked the user again") {
		t.Fatalf("outcome: %s", got.Land.Outcome)
	}
	if e, _ := a.s.ledger.Get(a.e.ID); e.Status != ledger.Finished {
		t.Fatalf("it landed a commit the user did not see: %s", e.Status)
	}
	open, ok := a.s.todos.OpenLandingFor(a.e.ID, a.plan.ID, "P3")
	if !ok || open.ID == it.ID || open.Land.Tip != newTip || !strings.Contains(open.Context, "Asked again") {
		t.Fatalf("the new question = %+v %v", open, ok)
	}
}

// An answer an agent records is not the user's: no permission, no landing.
func TestAgentRecordedAnswerStartsNothing(t *testing.T) {
	a := newAskRig(t)
	_, it, _ := a.ready(t, agentHdr("w3:p1"), `{"agent_id":"desk/w2:p1"}`)
	w := do(a.s, "POST", "/api/todos/"+it.ID+"/answer", agentHdr("w1:p1"), `{"text":"ok 1","choice":[1]}`)
	time.Sleep(100 * time.Millisecond)
	a.s.waitBackground()
	if e, _ := a.s.ledger.Get(a.e.ID); e.Status != ledger.Finished {
		t.Fatalf("answer %d started a landing: %s", w.Code, e.Status)
	}
	if ok, _ := getPlan(t, a.s, a.plan.ID).LandCovers("P3"); ok {
		t.Fatal("an agent's answer gave the permission")
	}
}

// A question an agent writes by hand, marks and all, starts no landing: not
// for the slice it names, and not for one it does not.
func TestHandWrittenQuestionStartsNoLanding(t *testing.T) {
	a := newAskRig(t)
	add := `{"question":"Land slice P3?","kind":"decision","options":[{"label":"Land it","lands":["P3"]},{"label":"Hold it"}]}`
	w := do(a.s, "POST", "/api/todos", agentHdr("w3:p1"), add)
	it := todoOf(t, w.Body.Bytes())
	if it.Land != nil || it.Source == todo.SourceLanding {
		t.Fatalf("an agent's item carries the hub's mark: %+v", it)
	}
	a.answer(t, it.ID, `{"text":"ok 1","choice":[1]}`)
	a.s.waitBackground()
	if e, _ := a.s.ledger.Get(a.e.ID); e.Status != ledger.Finished {
		t.Fatalf("a hand-written question landed P3: %s", e.Status)
	}
	// Its permission is what it always was: the slice it names, for the
	// shepherd to land itself.
	if ok, _ := getPlan(t, a.s, a.plan.ID).LandCovers("P3"); !ok {
		t.Fatal("the shepherd's question no longer gives its permission")
	}
	// A hand-written "Land it" naming no slice, and one naming another slice
	// than the worker's, grant nothing for P3 when a worker asks it.
	for _, lands := range []string{`"lands":["all"]`, `"lands":["P9"]`} {
		a2 := newAskRig(t)
		body := `{"question":"Land it?","kind":"decision","options":[{"label":"Land it",` + lands + `},{"label":"Hold it"}]}`
		it := todoOf(t, do(a2.s, "POST", "/api/todos", agentHdr("w2:p1"), body).Body.Bytes())
		a2.answer(t, it.ID, `{"text":"ok 1","choice":[1]}`)
		a2.s.waitBackground()
		if e, _ := a2.s.ledger.Get(a2.e.ID); e.Status != ledger.Finished {
			t.Fatalf("%s: landed: %s", lands, e.Status)
		}
		if ok, _ := getPlan(t, a2.s, a2.plan.ID).LandCovers("P3"); ok {
			t.Fatalf("%s: a worker's own question granted P3", lands)
		}
	}
}

// The hub's own question starts a landing only for the slice it is bound
// to: an option whose marks are anything else starts nothing.
func TestChosenLandsMustBeExactlyTheSlice(t *testing.T) {
	mk := func(lands []string) todo.Todo {
		return todo.Todo{Land: &todo.TodoLand{Slice: "P3"}, Options: []todo.TodoOption{{Label: "Land it", OptionMarks: todo.OptionMarks{Lands: lands}}},
			Answer: &todo.TodoAnswer{Choice: []int{1}}}
	}
	if l, _ := chosenLands(mk([]string{"P3"})); !l {
		t.Fatal("P3 for P3 does not land")
	}
	for _, lands := range [][]string{{"P4"}, {"all"}, {"P3", "P4"}, {"P3", "all"}} {
		if l, _ := chosenLands(mk(lands)); l {
			t.Fatalf("marks %v start the landing of P3", lands)
		}
	}
}

// An answer that both lands a slice and adds one does each exactly once:
// one permission, one slice change, and (for a question written by hand)
// no landing started by it.
func TestAnswerThatLandsAndAddsDoesEachOnce(t *testing.T) {
	a := newAskRig(t)
	now := time.Now()
	if _, _, err := a.s.ledger.UpdatePlan(a.plan.ID, func(p *ledger.Plan) error {
		p.Slices = []ledger.Slice{{ID: "P3", Title: "three"}, {ID: "P7", Title: "seven"}}
		p.Approved, p.ApprovedAt = []string{"P3"}, &now
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	body := `{"question":"Land P3 and add P7?","kind":"decision","options":[{"label":"Both","lands":["P3"],"adds":["P7"]},{"label":"Neither"}]}`
	it := todoOf(t, do(a.s, "POST", "/api/todos", agentHdr("w3:p1"), body).Body.Bytes())
	a.answer(t, it.ID, `{"text":"ok 1","choice":[1]}`)
	a.s.waitBackground()
	p := getPlan(t, a.s, a.plan.ID)
	if len(p.LandPerms) != 1 || len(p.SliceChanges) != 1 || len(p.Approved) != 2 {
		t.Fatalf("perms %d, changes %d, approved %v: want 1, 1, [P3 P7]", len(p.LandPerms), len(p.SliceChanges), p.Approved)
	}
	if e, _ := a.s.ledger.Get(a.e.ID); e.Status != ledger.Finished {
		t.Fatalf("the hand-written question landed: %s", e.Status)
	}
}

// The user's answer to the hub's own landing question does not wake the
// shepherd with a pass while the hub is deciding what it does: the relay of
// what the hub did is its one prompt (the lander is started first). Any
// other answer on the plan still wakes it.
func TestLandingAnswerIsNoPlanEventUntilTheHubActs(t *testing.T) {
	a := newAskRig(t)
	_, it, _ := a.ready(t, agentHdr("w2:p1"), `{}`)
	if _, err := a.s.todos.Answer(it.ID, todo.TodoAnswer{Text: "ok 1", Choice: []int{1}, By: "me", Via: "app"}); err != nil {
		t.Fatal(err) // answered, and landAnswered not run: the window the hub is deciding in
	}
	shep, _ := a.s.ledger.ByAgent("desk/w3:p1")
	p, _ := a.s.ledger.GetPlan(a.plan.ID)
	now := time.Now().Add(time.Minute)
	if ev, ok := a.s.planEventOf(p, shep, now); ok {
		t.Fatalf("the undecided landing answer woke the shepherd: %q", ev.What)
	}
	// Another question of the shepherd's, answered and not relayed, does.
	other, _, err := a.s.todos.Add(todo.Todo{Question: "Which name?", Kind: "decision", CreatedBy: "shep", CreatedByID: shep.AgentID, Source: todo.SourceAgent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.s.todos.Answer(other.ID, todo.TodoAnswer{Text: "the second", By: "me", Via: "app"}); err != nil {
		t.Fatal(err)
	}
	if ev, ok := a.s.planEventOf(p, shep, time.Now().Add(time.Minute)); !ok || !strings.Contains(ev.What, other.ID) {
		t.Fatalf("an ordinary answer did not wake the shepherd: %v %q", ok, ev.What)
	}
}

// A shepherd that is told early could land the slice itself beside the
// hub's lander. It cannot: the landing is recorded once, so a second asker
// gets the same landing, never a second lander.
func TestShepherdLandingBesideTheHubsIsOneLander(t *testing.T) {
	a := newAskRig(t)
	_, it, _ := a.ready(t, agentHdr("w2:p1"), `{}`)
	a.answer(t, it.ID, `{"text":"ok 1","choice":[1]}`)
	body := `{"agent_id":"desk/w2:p1","note":"the user said land it","via":"desk","commit":"` + a.tip + `"}`
	w := do(a.s, "POST", "/api/landings", agentHdr("w3:p1"), body)
	t.Logf("shepherd's own landing: %d %s", w.Code, strings.TrimSpace(w.Body.String()))
	a.settled(t, it.ID)
	l := landerFor(t, a.s, a.e.ID)
	if n := landersOf(a); n != 1 {
		t.Fatalf("%d landers for one slice (%s)", n, l.ID)
	}
}

func landersOf(a *askRig) int {
	n := 0
	for _, x := range a.s.ledger.Entries() {
		if x.Lands == a.e.ID {
			n++
		}
	}
	return n
}
