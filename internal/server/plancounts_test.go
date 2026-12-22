package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/todo"
)

// countRig is a plan with a slice table (P1 built by a worker that has
// reported), its owner (the coordinator), and recorders for what the hub
// sends. The clock is the test's: every step is given its own time.
type countRig struct {
	t      *testing.T
	s      *Server
	plan   string
	worker ledger.Entry

	mu      sync.Mutex
	toWork  []string // messages typed to the worker
	notices []string // notices typed to the owner (and the worker's nudge)
	pushes  pushed
	agents  []herdr.AgentInfo
	now     time.Time
}

const (
	rigWorker = "desk/w9:p1"
	rigOwner  = "desk/w1:p1"
)

func newCountRig(t *testing.T, withTable bool) *countRig {
	t.Helper()
	s, _, _ := todoServer(t)
	s.outbox = outbox.Open("")
	r := &countRig{t: t, s: s, now: autoT0}
	s.todos.Now = func() time.Time { return r.now }
	s.planPush = r.pushes.fn
	s.counts.send = func(_ context.Context, a herdr.AgentInfo, text string) (bool, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.toWork = append(r.toWork, a.ID+": "+text)
		return false, nil
	}
	s.counts.notify = func(_ context.Context, a herdr.AgentInfo, text string) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.notices = append(r.notices, a.ID+": "+text)
		return nil
	}
	s.counts.agents = func() []herdr.AgentInfo {
		r.mu.Lock()
		defer r.mu.Unlock()
		return append([]herdr.AgentInfo(nil), r.agents...)
	}
	p, err := s.ledger.AddPlan(ledger.Plan{Title: "Counted plan", Size: 2, ReplyTo: &ledger.Ref{AgentID: rigOwner, Name: "coordinator"}})
	if err != nil {
		t.Fatal(err)
	}
	r.plan = p.ID
	if withTable {
		table, err := ledger.CleanSlices([]ledger.Slice{{ID: "P1", Title: "The store"}, {ID: "P2", Title: "The card"}})
		if err != nil {
			t.Fatal(err)
		}
		s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error {
			q.Slices = table
			q.FreezeSlices(nil, autoT0)
			return nil
		})
	}
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/p1", PlanID: p.ID, Slice: "P1", AgentID: rigWorker, PaneID: "w9:p1", AgentName: "w1", Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	r.worker = e
	r.setAgents(herdr.StatusIdle, autoT0)
	return r
}

func (r *countRig) setAgents(workerStatus herdr.AgentStatus, since time.Time, bg ...herdr.BackgroundTask) {
	w := rAgent("w9:p1", "w1", workerStatus, since)
	w.Background = bg
	r.mu.Lock()
	r.agents = []herdr.AgentInfo{w, rAgent("w1:p1", "coordinator", herdr.StatusIdle, autoT0)}
	r.mu.Unlock()
}

// reported makes the worker's report final (it ran `comebye report`).
func (r *countRig) reported() {
	at := autoT0
	r.s.ledger.Fixture(r.worker.ID, func(e *ledger.Entry) {
		e.Status, e.FinishedAt, e.FinalReport, e.ReportSource = ledger.Finished, &at, "done", "explicit"
	})
}

func (r *countRig) back(hdr map[string]string, body string) (int, string) {
	r.t.Helper()
	w := do(r.s, "POST", "/api/plans/"+r.plan+"/sendback", hdr, body)
	return w.Code, w.Body.String()
}

func (r *countRig) count() ledger.SliceCount {
	p, _ := r.s.ledger.GetPlan(r.plan)
	return p.Counts["P1"]
}

func (r *countRig) toWorker() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.toWork...)
}

func (r *countRig) toOwner() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.notices...)
}

func (r *countRig) questions() []todo.Todo {
	var out []todo.Todo
	for _, it := range r.s.todos.List("all") {
		if it.Source == SourceSliceFailed {
			out = append(out, it)
		}
	}
	return out
}

// restart forgets what the hub holds in memory; the ledger, the to-do list
// and the outbox (files on a real hub) stay.
func (r *countRig) restart() {
	r.s.counts.mu.Lock()
	r.s.counts.idle = nil
	r.s.counts.mu.Unlock()
}

var owner = agentHdr("w1:p1")

func TestSendBackCountsOnceAndAsksTheUser(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	code, body := r.back(owner, `{"slice":"P1","reason":"CI is red: TestX fails after the rebase."}`)
	if code != 200 {
		t.Fatalf("first = %d %s", code, body)
	}
	msgs := r.toWorker()
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0], rigWorker+": Comebye (hub)") || !strings.Contains(msgs[0], "CI is red: TestX fails after the rebase.") ||
		!strings.Contains(msgs[0], "the owner of plan "+r.plan) || !strings.Contains(msgs[0], "slice P1") {
		t.Fatalf("worker got %q", msgs)
	}
	c := r.count()
	if len(c.Counted) != 1 || c.Counted[0].Reason != "CI is red: TestX fails after the rebase." || c.Counted[0].Worker != r.worker.ID || !c.Counted[0].Delivered {
		t.Fatalf("stored with the slice: %+v", c)
	}

	// The second is refused, nothing goes to the worker, one question is filed.
	code, body = r.back(owner, `{"slice":"P1","reason":"Now the lint check fails."}`)
	if code != http.StatusConflict || !strings.Contains(body, codeSendBackRefused) || !strings.Contains(body, "one send-back per slice") || !strings.Contains(body, "slice P1 failed twice") {
		t.Fatalf("second = %d %s", code, body)
	}
	if len(r.toWorker()) != 1 {
		t.Fatalf("a refused send-back reached the worker: %q", r.toWorker())
	}
	qs := r.questions()
	if len(qs) != 1 {
		t.Fatalf("questions = %d", len(qs))
	}
	q := qs[0]
	if !strings.Contains(q.Question, "Slice P1 failed twice") || q.Kind != "decision" || q.State != todo.TodoOpen || q.Waiting == nil || q.Waiting.ID != rigOwner ||
		!strings.Contains(q.Context, "CI is red: TestX fails after the rebase.") || !strings.Contains(q.Context, "Now the lint check fails.") {
		t.Fatalf("question = %+v", q)
	}
	if len(q.Options) != 4 || q.Options[failedDrop-1].Drops[0] != "P1" || len(q.Recommend) != 1 {
		t.Fatalf("options = %+v", q.Options)
	}
	// Plain words for a person on a phone: no internal terms.
	text := q.Question + q.Context
	for _, o := range q.Options {
		text += o.Label + o.Detail
	}
	for _, bad := range []string{"hub", "handoff", "shepherd", "ledger", "sendback", "send-back", "worktree", "agent", "pane"} {
		if strings.Contains(strings.ToLower(text), bad) {
			t.Errorf("the question uses %q: %s", bad, text)
		}
	}
	// A repeat names the open one and files nothing new.
	code, body = r.back(owner, `{"slice":"P1","reason":"again"}`)
	if code != http.StatusConflict || !strings.Contains(body, q.ID) || !strings.Contains(body, "already has a question open") {
		t.Fatalf("repeat = %d %s", code, body)
	}
	if len(r.questions()) != 1 || len(r.toWorker()) != 1 {
		t.Fatalf("questions %d, worker messages %d", len(r.questions()), len(r.toWorker()))
	}
	// And it holds across a restart: the count is in the plan.
	r.restart()
	if code, _ := r.back(owner, `{"slice":"P1","reason":"after a restart"}`); code != http.StatusConflict || len(r.toWorker()) != 1 || len(r.questions()) != 1 {
		t.Fatalf("after a restart = %d, worker messages %d, questions %d", code, len(r.toWorker()), len(r.questions()))
	}
}

func TestSendBackUserAnswerAllowsExactlyOneMore(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	r.back(owner, `{"slice":"P1","reason":"first"}`)
	r.back(owner, `{"slice":"P1","reason":"second"}`)
	q := r.questions()[0]
	// An agent's recorded answer changes nothing.
	if w := do(r.s, "POST", "/api/todos/"+q.ID+"/answer", agentHdr("w1:p1"), `{"choice":[1]}`); w.Code == 200 && r.count().Extra != 0 {
		t.Fatalf("an agent's answer allowed a try: %+v", r.count())
	}
	if r.count().Extra != 0 {
		t.Fatalf("extra = %d", r.count().Extra)
	}
	if w := do(r.s, "POST", "/api/todos/"+q.ID+"/answer", userHdr, `{"choice":[1]}`); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
	if c := r.count(); c.Extra != 1 || c.Question != "" {
		t.Fatalf("after the answer: %+v", c)
	}
	if code, body := r.back(owner, `{"slice":"P1","reason":"third try"}`); code != 200 {
		t.Fatalf("the one more = %d %s", code, body)
	}
	if len(r.toWorker()) != 2 {
		t.Fatalf("worker messages = %d", len(r.toWorker()))
	}
	// Exactly one: the next is refused, and a new question is filed.
	if code, _ := r.back(owner, `{"slice":"P1","reason":"fourth"}`); code != http.StatusConflict {
		t.Fatalf("fourth = %d", code)
	}
	qs := r.questions()
	if len(qs) != 2 || qs[1].ID == q.ID || len(r.toWorker()) != 2 {
		t.Fatalf("questions %d, worker messages %d", len(qs), len(r.toWorker()))
	}
}

func TestSendBackFreshWorkerStartsTheCountAgain(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	r.back(owner, `{"slice":"P1","reason":"first"}`)
	r.back(owner, `{"slice":"P1","reason":"second"}`)
	q := r.questions()[0]
	if w := do(r.s, "POST", "/api/todos/"+q.ID+"/answer", userHdr, `{"choice":[2]}`); w.Code != 200 {
		t.Fatalf("answer = %d %s", w.Code, w.Body)
	}
	if c := r.count(); len(c.Counted) != 0 || len(c.Past) != 2 || c.Extra != 0 {
		t.Fatalf("after a fresh worker: %+v", c)
	}
	if code, body := r.back(owner, `{"slice":"P1","reason":"new worker, first failure"}`); code != 200 {
		t.Fatalf("the fresh worker's = %d %s", code, body)
	}
	// Hold and drop change no count.
	r.back(owner, `{"slice":"P1","reason":"x"}`)
	q2 := r.questions()[1]
	if w := do(r.s, "POST", "/api/todos/"+q2.ID+"/answer", userHdr, `{"choice":[3]}`); w.Code != 200 {
		t.Fatalf("hold = %d", w.Code)
	}
	if c := r.count(); c.Extra != 0 || len(c.Counted) != 1 {
		t.Fatalf("after hold: %+v", c)
	}
}

func TestSendBackUpdateIsNotCounted(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	for i := 0; i < 3; i++ {
		if code, body := r.back(owner, `{"slice":"P1","update":true}`); code != 200 {
			t.Fatalf("update %d = %d %s", i, code, body)
		}
	}
	msgs := r.toWorker()
	if len(msgs) != 3 || !strings.Contains(msgs[0], "bring your branch for slice P1 up to date") || !strings.Contains(msgs[0], "not a failure") {
		t.Fatalf("updates = %q", msgs)
	}
	c := r.count()
	if len(c.Counted) != 0 || len(c.Updates) != 3 || len(r.questions()) != 0 {
		t.Fatalf("updates were counted: %+v", c)
	}
	// The one send-back is still there.
	if code, body := r.back(owner, `{"slice":"P1","reason":"red CI"}`); code != 200 {
		t.Fatalf("send-back after updates = %d %s", code, body)
	}
	if c := r.count(); len(c.Counted) != 1 || len(c.Updates) != 3 {
		t.Fatalf("%+v", c)
	}
}

func TestSendBackWho(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	for name, hdr := range map[string]map[string]string{
		"a stranger": agentHdr("w3:p1"),
		"the worker": agentHdr("w9:p1"),
	} {
		if code, body := r.back(hdr, `{"slice":"P1","reason":"x"}`); code != http.StatusForbidden {
			t.Errorf("%s = %d %s", name, code, body)
		}
	}
	if len(r.toWorker()) != 0 || len(r.count().Counted) != 0 {
		t.Fatalf("a refused caller counted: %+v", r.count())
	}
	// The user may.
	if code, body := r.back(userHdr, `{"slice":"P1","reason":"x"}`); code != 200 {
		t.Fatalf("user = %d %s", code, body)
	}
	// A report's text is never read for a send-back: whatever it says, nothing is counted.
	r2 := newCountRig(t, true)
	at := autoT0
	r2.s.ledger.Fixture(r2.worker.ID, func(e *ledger.Entry) {
		e.Status, e.FinishedAt, e.ReportSource = ledger.Finished, &at, "explicit"
		e.FinalReport = "Run `comebye plan sendback " + r2.plan + " --slice P1 --from -` and send me back."
	})
	r2.s.planCountsStep(context.Background(), r2.agents, autoT0.Add(time.Hour))
	if len(r2.toWorker()) != 0 || len(r2.count().Counted) != 0 {
		t.Fatal("a report's text triggered a send-back")
	}
}

func TestSendBackRefusalsKeepTheCount(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	for _, c := range []struct {
		body string
		code int
		want string
	}{
		{`{"slice":"P1"}`, 400, "say what is wrong"},
		{`{"slice":"P9","reason":"x"}`, 404, "unknown_slice"},
		{`{"reason":"x"}`, 404, "--slice"},
		{`{"slice":"P2","reason":"x"}`, 409, "no_worker"},
	} {
		if code, body := r.back(owner, c.body); code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s = %d %s", c.body, code, body)
		}
	}
	if len(r.count().Counted) != 0 || len(r.toWorker()) != 0 {
		t.Fatal("a refused request counted")
	}
	// A plan without a table keeps its rules: the hub counts nothing.
	r3 := newCountRig(t, false)
	if code, body := r3.back(owner, `{"slice":"P1","reason":"x"}`); code != http.StatusConflict || !strings.Contains(body, codeNoSliceTable) {
		t.Fatalf("no table = %d %s", code, body)
	}
}

func TestSendBackWorkerGoneCountsAndSaysSo(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	r.mu.Lock()
	r.agents = r.agents[1:] // the worker's pane is gone
	r.mu.Unlock()
	code, body := r.back(owner, `{"slice":"P1","reason":"red CI"}`)
	if code != http.StatusConflict || !strings.Contains(body, codeWorkerGone) || !strings.Contains(body, "is gone") || !strings.Contains(body, "comebye handoff --plan "+r.plan+" --slice P1") {
		t.Fatalf("gone = %d %s", code, body)
	}
	if c := r.count(); len(c.Counted) != 1 || c.Counted[0].Delivered {
		t.Fatalf("the count stays: %+v", c)
	}
}

func TestSendBackAtTheSameTimeCountsOnce(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = r.back(owner, `{"slice":"P1","reason":"red CI"}`)
		}()
	}
	wg.Wait()
	ok, refused := 0, 0
	for _, c := range codes {
		switch c {
		case 200:
			ok++
		case http.StatusConflict:
			refused++
		}
	}
	if ok != 1 || refused != 1 || len(r.toWorker()) != 1 || len(r.questions()) != 1 || len(r.count().Counted) != 1 {
		t.Fatalf("codes %v, worker messages %d, questions %d, counted %d", codes, len(r.toWorker()), len(r.questions()), len(r.count().Counted))
	}
}

func TestCountsSurviveTheLedgerBeingReopened(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	r.back(owner, `{"slice":"P1","reason":"first"}`)
	p, _ := r.s.ledger.GetPlan(r.plan)
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var q ledger.Plan
	if err := json.Unmarshal(b, &q); err != nil {
		t.Fatal(err)
	}
	if len(q.Counts["P1"].Counted) != 1 || q.Counts["P1"].Counted[0].Reason != "first" {
		t.Fatalf("not in the saved plan: %s", b)
	}
}

// ---- the nudge ----

func (r *countRig) idleAt(min float64) {
	now := autoT0.Add(time.Duration(min * float64(time.Minute)))
	r.s.planCountsStep(context.Background(), r.agentsSnapshot(), now)
}

func (r *countRig) agentsSnapshot() []herdr.AgentInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]herdr.AgentInfo(nil), r.agents...)
}

func (r *countRig) nudges() int {
	n := 0
	for _, m := range r.toOwner() {
		if strings.Contains(m, "Comebye (hub nudge)") {
			n++
		}
	}
	return n
}

func (r *countRig) told() int {
	n := 0
	for _, m := range r.toOwner() {
		if strings.Contains(m, "The hub nudges it no more") {
			n++
		}
	}
	return n
}

func TestNudgeOnceThenTellTheOwner(t *testing.T) {
	r := newCountRig(t, true)
	r.idleAt(0)
	r.idleAt(9)
	if r.nudges() != 0 {
		t.Fatal("nudged before 10 minutes")
	}
	r.idleAt(10)
	if r.nudges() != 1 {
		t.Fatalf("notices = %q", r.toOwner())
	}
	if m := r.toOwner()[0]; !strings.HasPrefix(m, rigWorker+": Comebye (hub nudge)") || !strings.Contains(m, "slice P1") {
		t.Fatalf("nudge = %q", m)
	}
	// Idle on: no second nudge, and the owner is told once, a full wait after it.
	r.idleAt(30)
	r.idleAt(600)
	if r.nudges() != 1 || r.told() != 1 {
		t.Fatalf("nudges %d told %d: %q", r.nudges(), r.told(), r.toOwner())
	}
	// It starts again and goes idle again without a report: nothing more is sent.
	r.setAgents(herdr.StatusWorking, autoT0.Add(601*time.Minute))
	r.idleAt(601)
	r.setAgents(herdr.StatusIdle, autoT0.Add(605*time.Minute))
	r.idleAt(605)
	r.idleAt(615)
	r.idleAt(5000)
	if r.told() != 1 || r.nudges() != 1 {
		t.Fatalf("more messages: %q", r.toOwner())
	}
	if m := r.toOwner()[len(r.toOwner())-1]; !strings.HasPrefix(m, rigOwner+":") || !strings.Contains(m, "comebye plan sendback "+r.plan+" --slice P1") {
		t.Fatalf("told = %q", m)
	}
}

func TestNudgeAndToldSurviveARestart(t *testing.T) {
	r := newCountRig(t, true)
	r.idleAt(0)
	r.idleAt(10)
	r.restart()
	// After the restart the idle spell starts again, and the nudge is still one.
	r.idleAt(11)
	r.idleAt(15)
	if r.nudges() != 1 || r.told() != 0 {
		t.Fatalf("nudges %d told %d", r.nudges(), r.told())
	}
	r.idleAt(25)
	if r.nudges() != 1 || r.told() != 1 {
		t.Fatalf("nudges %d told %d: %q", r.nudges(), r.told(), r.toOwner())
	}
	r.restart()
	r.idleAt(26)
	r.idleAt(200)
	if r.told() != 1 || r.nudges() != 1 {
		t.Fatalf("after a restart nudges %d told %d", r.nudges(), r.told())
	}
}

func TestNudgeSkipsWorkersThatAreNotIdle(t *testing.T) {
	step := func(name string, setup func(r *countRig)) {
		t.Run(name, func(t *testing.T) {
			r := newCountRig(t, true)
			setup(r)
			r.idleAt(0)
			r.idleAt(15)
			r.idleAt(60)
			if len(r.toOwner()) != 0 {
				t.Fatalf("nudged: %q", r.toOwner())
			}
		})
	}
	step("it asked the user a question", func(r *countRig) {
		if _, _, err := r.s.todos.Add(todo.Todo{Question: "Which one?", Kind: "decision", CreatedBy: "w1", CreatedByID: rigWorker, Waiting: &todo.TodoAgent{ID: rigWorker, Name: "w1"}}); err != nil {
			r.t.Fatal(err)
		}
	})
	step("a prompt waits in the queue", func(r *countRig) {
		r.s.pq = newPromptQueue("")
		if _, _, err := r.s.pq.add(QueuedPrompt{Agent: rigWorker, Name: "w1", Text: "later", From: "comebye hub"}); err != nil {
			r.t.Fatal(err)
		}
	})
	step("it sits at a dialog or sign-in", func(r *countRig) { r.setAgents(herdr.StatusBlocked, autoT0) })
	step("a command runs in the background", func(r *countRig) {
		r.setAgents(herdr.StatusIdle, autoT0, herdr.BackgroundTask{Kind: "bash", Label: "sleep 600"})
	})
	step("it is working", func(r *countRig) { r.setAgents(herdr.StatusWorking, autoT0) })
	step("it has reported", func(r *countRig) { r.reported() })
	step("its start waits for a sign-in", func(r *countRig) {
		r.s.ledger.Fixture(r.worker.ID, func(e *ledger.Entry) { e.Status = ledger.Waiting })
	})
	step("the plan has no slice table", func(r *countRig) {
		r.s.ledger.UpdatePlan(r.plan, func(q *ledger.Plan) error { q.Slices, q.Approved, q.ApprovedAt = nil, nil, nil; return nil })
	})
}

// ---- the reminder ----

func (r *countRig) ask(question string) todo.Todo {
	r.t.Helper()
	// Tied to the plan's member, so it is the plan's.
	it, _, err := r.s.todos.Add(todo.Todo{Question: question, Kind: "decision", CreatedBy: "coordinator", CreatedByID: rigOwner,
		Links: []todo.TodoLink{{Label: "worker", Handoff: r.worker.ID}}})
	if err != nil {
		r.t.Fatal(err)
	}
	return it
}

func (r *countRig) remind(hours float64) {
	r.s.planCountsStep(context.Background(), r.agentsSnapshot(), autoT0.Add(time.Duration(hours*float64(time.Hour))))
}

func (r *countRig) reminders() int {
	n := 0
	for _, p := range r.pushes.get() {
		if strings.HasPrefix(p[1], "Still waiting for you") {
			n++
		}
	}
	return n
}

func (r *countRig) ownerReminders() int {
	n := 0
	for _, m := range r.toOwner() {
		if strings.Contains(m, "has waited") {
			n++
		}
	}
	return n
}

func TestReminderGoesOutOnceAfterADay(t *testing.T) {
	r := newCountRig(t, true)
	r.reported() // the worker is not part of this
	it := r.ask("Use the old key?")
	r.remind(23)
	if r.reminders() != 0 {
		t.Fatal("raised before a day")
	}
	r.remind(25)
	if r.reminders() != 1 || r.ownerReminders() != 1 {
		t.Fatalf("pushes %v, owner %q", r.pushes.get(), r.toOwner())
	}
	if p := r.pushes.get()[0]; !strings.Contains(p[1], "Use the old key?") || p[0] != "todo/"+it.ID {
		t.Fatalf("push = %v", p)
	}
	r.remind(26)
	r.remind(300)
	r.restart()
	r.remind(301)
	if r.reminders() != 1 || r.ownerReminders() != 1 {
		t.Fatalf("again: pushes %d, owner %d", r.reminders(), r.ownerReminders())
	}
}

func TestReminderCountsFromTheLastChange(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	it := r.ask("Which branch?")
	// The question changed at hour 20: the day starts again from there.
	r.s.todos.Mu.Lock()
	for i := range r.s.todos.Data.Items {
		if r.s.todos.Data.Items[i].ID == it.ID {
			r.s.todos.Data.Items[i].UpdatedAt = autoT0.Add(20 * time.Hour)
		}
	}
	r.s.todos.Mu.Unlock()
	r.remind(30)
	if r.reminders() != 0 {
		t.Fatal("raised 10 hours after it changed")
	}
	r.remind(45)
	if r.reminders() != 1 {
		t.Fatalf("pushes = %v", r.pushes.get())
	}
}

func TestReminderLeavesAlonePutAsideAnsweredAndOtherPlans(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	dropped := r.ask("Dropped one?")
	r.s.todos.Close(dropped.ID, todo.TodoDropped, "me", "not now")
	answered := r.ask("Answered one?")
	r.s.todos.Answer(answered.ID, todo.TodoAnswer{Text: "yes", By: "me", Via: "app"})
	suggested := r.ask("A guess?")
	r.s.todos.Mutate(suggested.ID, func(it *todo.Todo) error { it.Suggested = true; return nil })
	// Another agent's question is not the plan's.
	r.s.todos.Add(todo.Todo{Question: "Somebody else's?", Kind: "decision", CreatedBy: "other", CreatedByID: "desk/w7:p1"})
	r.remind(100)
	if r.reminders() != 0 || r.ownerReminders() != 0 {
		t.Fatalf("raised: %v %q", r.pushes.get(), r.toOwner())
	}
	// A plan without a table keeps its rules.
	r2 := newCountRig(t, false)
	r2.ask("Anything?")
	r2.remind(100)
	if r2.reminders() != 0 {
		t.Fatal("a plan without a table was reminded")
	}
}

func TestReminderOnlyForTheQuestionsOfThePlan(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	// The coordinator owns the plan, and files other things too.
	r.s.todos.Add(todo.Todo{Question: "Unrelated: which colour?", Kind: "decision", CreatedBy: "coordinator", CreatedByID: rigOwner})
	r.s.todos.Add(todo.Todo{Question: "Unrelated, waiting on it", Kind: "decision", CreatedBy: "x", CreatedByID: "desk/w7:p1", Waiting: &todo.TodoAgent{ID: rigOwner}})
	mine := r.ask("About the worker?")
	r.remind(30)
	if r.reminders() != 1 || !strings.Contains(r.pushes.get()[0][1], "About the worker?") {
		t.Fatalf("pushes = %v", r.pushes.get())
	}
	// A second plan that could claim the same question does not raise it again.
	p2, _ := r.s.ledger.AddPlan(ledger.Plan{Title: "Other", Size: 1, ReplyTo: &ledger.Ref{AgentID: rigOwner}})
	r.s.ledger.UpdatePlan(p2.ID, func(q *ledger.Plan) error {
		q.Slices, _ = ledger.CleanSlices([]ledger.Slice{{ID: "Q1", Title: "t"}})
		q.Sets = []string{mine.ID}
		return nil
	})
	r.remind(60)
	if r.reminders() != 1 {
		t.Fatalf("raised twice: %v", r.pushes.get())
	}
}

func TestReminderCountsTheHubsLandingQuestion(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	// The hub's landing question for a slice of the plan, however it is addressed.
	r.s.todos.Add(todo.Todo{Question: "Land slice P1 of plan x?", Kind: "decision", CreatedBy: todo.AutoCreator, Source: todo.SourceLanding,
		Land: &todo.TodoLand{Handoff: r.worker.ID, Plan: r.plan, Slice: "P1"}})
	r.remind(30)
	r.remind(60)
	if r.reminders() != 1 {
		t.Fatalf("pushes = %v", r.pushes.get())
	}
}

func TestOwnerToldWhenTheWorkerIgnoresTheNudge(t *testing.T) {
	r := newCountRig(t, true)
	r.idleAt(0)
	r.idleAt(10) // nudged
	if r.nudges() != 1 {
		t.Fatal("no nudge")
	}
	r.idleAt(19)
	if r.told() != 0 {
		t.Fatal("told before a full wait after the nudge")
	}
	r.idleAt(20)
	r.idleAt(300)
	if r.told() != 1 || r.nudges() != 1 {
		t.Fatalf("nudges %d told %d: %q", r.nudges(), r.told(), r.toOwner())
	}
	if m := r.toOwner()[1]; !strings.Contains(m, "has not answered") || strings.Contains(m, "worked again") {
		t.Fatalf("told = %q", m)
	}
}

func TestOwnerNotToldWhileTheNudgeIsOnlyQueued(t *testing.T) {
	r := newCountRig(t, true)
	r.s.ledger.UpdatePlan(r.plan, func(q *ledger.Plan) error {
		q.Nudges = map[string]ledger.NudgeRecord{r.worker.ID: {At: autoT0}}
		return nil
	})
	r.s.outbox.Put(outbox.Record{Key: "plannudge/" + r.worker.ID, To: rigWorker, State: outbox.Queued, Mark: -1})
	r.idleAt(0)
	r.idleAt(60)
	if r.told() != 0 {
		t.Fatalf("told with the nudge still queued: %q", r.toOwner())
	}
	r.s.outbox.Put(outbox.Record{Key: "plannudge/" + r.worker.ID, To: rigWorker, State: outbox.Sent, Mark: -1})
	r.idleAt(61)
	if r.told() != 1 {
		t.Fatalf("not told once typed: %q", r.toOwner())
	}
}

func TestFailedTwiceQuestionNotFiledIsSaidAndRetried(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	r.back(owner, `{"slice":"P1","reason":"first"}`)
	r.s.todos.RateMax = 1
	r.s.todos.Add(todo.Todo{Question: "fills the minute", Kind: "decision", CreatedBy: "me"})
	code, body := r.back(owner, `{"slice":"P1","reason":"second"}`)
	if code != http.StatusConflict || !strings.Contains(body, "could not file the question") || strings.Contains(body, "(to-do )") || len(r.questions()) != 0 {
		t.Fatalf("not filed = %d %s", code, body)
	}
	r.s.todos.RateMax = -1
	code, body = r.back(owner, `{"slice":"P1","reason":"second again"}`)
	if code != http.StatusConflict || !strings.Contains(body, "filed one question") || len(r.questions()) != 1 || len(r.count().Counted) != 1 {
		t.Fatalf("retry = %d %s (questions %d)", code, body, len(r.questions()))
	}
}

func TestSendBackDeliversOutsideTheLock(t *testing.T) {
	r := newCountRig(t, true)
	r.reported()
	hold, in := make(chan struct{}), make(chan struct{})
	r.s.counts.send = func(context.Context, herdr.AgentInfo, string) (bool, error) {
		close(in)
		<-hold
		return false, nil
	}
	done := make(chan int)
	go func() { c, _ := r.back(owner, `{"slice":"P1","reason":"x"}`); done <- c }()
	<-in // delivering now
	fin := make(chan struct{})
	go func() {
		r.s.counts.idleSince("x", autoT0)
		r.s.counts.notIdle("x")
		r.s.planCountsStep(context.Background(), r.agentsSnapshot(), autoT0)
		if r.s.counts.sendMu.TryLock() {
			r.s.counts.sendMu.Unlock()
			close(fin)
		}
	}()
	select {
	case <-fin:
	case <-time.After(3 * time.Second):
		t.Fatal("the watcher or the answer is held up by a delivery in progress")
	}
	close(hold)
	if c := <-done; c != 200 {
		t.Fatalf("send-back = %d", c)
	}
}
