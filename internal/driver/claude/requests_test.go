package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// asked is a Session that waits on one request, with suggestions.
func asked(t *testing.T, tool, input, sugg string) held.Pending {
	t.Helper()
	s := newSession()
	s.Apply(holder.Event{Seq: 1, Kind: holder.KindStart})
	if sugg == "" {
		sugg = "[]"
	}
	s.Apply(holder.Event{Seq: 2, Kind: holder.KindOut, Data: fmt.Sprintf(
		`{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":%q,"input":%s,"permission_suggestions":%s}}`, tool, input, sugg)})
	if len(s.Pending) != 1 {
		t.Fatalf("pending %+v", s.Pending)
	}
	return s.Pending[0]
}

// sent is the answer replyLine makes of r: the request it names and its body.
func sent(t *testing.T, p held.Pending, r dialog.Reply) (id string, resp map[string]any) {
	t.Helper()
	r.Request = p.ID
	line, err := proto{}.Reply(p, r)
	if err != nil {
		t.Fatalf("%+v: %v", r, err)
	}
	var m struct {
		Response struct {
			RequestID string         `json:"request_id"`
			Response  map[string]any `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatal(err)
	}
	return m.Response.RequestID, m.Response.Response
}

const bashSuggestions = `[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"touch a.txt"}],"behavior":"allow","destination":"localSettings"},
 {"type":"setMode","mode":"acceptEdits","destination":"session"},{"type":"setMode","mode":"bypassPermissions","destination":"session"}]`

func TestPermissionAnswers(t *testing.T) {
	p := asked(t, "Bash", `{"command":"touch a.txt"}`, bashSuggestions)
	d := proto{}.Dialog(p)
	if d.Request != "r1" || d.Detail != "touch a.txt" || len(d.Options) != 3 || d.Options[optAlways].Role != dialog.RoleAlways ||
		!strings.Contains(d.Options[optAlways].Description, "Bash(touch a.txt) in this folder") {
		t.Fatalf("dialog %+v", d)
	}
	id, r := sent(t, p, dialog.Reply{Action: dialog.ActionSelect, Index: optYes})
	if id != "r1" || r["behavior"] != "allow" || r["updatedPermissions"] != nil {
		t.Fatalf("yes: %s %v", id, r)
	}
	_, r = sent(t, p, dialog.Reply{Action: dialog.ActionSelect, Index: optNo, Text: "use mkdir"})
	if r["behavior"] != "deny" || !strings.Contains(r["message"].(string), "use mkdir") {
		t.Fatalf("no: %v", r)
	}
	// Always: the rule it named and nothing else, above all no other mode.
	_, r = sent(t, p, dialog.Reply{Action: dialog.ActionSelect, Index: optAlways})
	b, _ := json.Marshal(r["updatedPermissions"])
	if r["behavior"] != "allow" || !strings.Contains(string(b), "touch a.txt") || strings.Contains(string(b), "setMode") {
		t.Fatalf("always: %v", r)
	}
	// With no suggestion there is nothing standing to grant.
	bare := asked(t, "Bash", `{"command":"x"}`, "")
	if _, err := (proto{}).Reply(bare, dialog.Reply{Request: "r1", Action: dialog.ActionSelect, Index: optAlways}); !driver.IsCode(err, "bad_answer") {
		t.Fatalf("always with no suggestion: %v", err)
	}
	if d := (proto{}).Dialog(asked(t, "Bash", `{"command":"x"}`, `[{"type":"setMode","mode":"bypassPermissions","destination":"session"}]`)); len(d.Options) != 2 {
		t.Fatalf("bypassPermissions was offered: %+v", d.Options)
	}
	if d := (proto{}).Dialog(asked(t, "Write", `{"file_path":"/p/h.txt","content":"alpha\nbeta"}`, "")); d.Detail != "/p/h.txt\n\nalpha\nbeta" {
		t.Fatalf("a write shows %q", d.Detail)
	}
}

func TestQuestionAnswers(t *testing.T) {
	const two = `{"questions":[{"question":"Which color?","header":"Color","options":[{"label":"Red"},{"label":"Blue"}]},
	 {"question":"Which extras?","header":"Extras","multiSelect":true,"options":[{"label":"Tests"},{"label":"Docs"},{"label":"CI"}]}]}`
	p := asked(t, AskTool, two, "")
	d := proto{}.Dialog(p)
	if len(d.Parts) != 2 || !d.Parts[1].Multi || !d.Answerable {
		t.Fatalf("dialog %+v", d)
	}
	answers := func(p held.Pending, as ...dialog.PartAnswer) string {
		_, r := sent(t, p, dialog.Reply{Action: dialog.ActionAnswers, Answers: as})
		in, _ := r["updatedInput"].(map[string]any)
		b, _ := json.Marshal(in["answers"])
		return string(b)
	}
	if got := answers(p, dialog.PartAnswer{Picks: []int{1}}, dialog.PartAnswer{Picks: []int{2, 0}, Text: " a changelog "}); got != `{"Which color?":"Blue","Which extras?":"Tests, CI, a changelog"}` {
		t.Fatalf("one and several: %s", got)
	}
	if got := answers(p, dialog.PartAnswer{Text: "Green"}, dialog.PartAnswer{Picks: []int{0}}); !strings.Contains(got, `"Which color?":"Green"`) {
		t.Fatalf("free text: %s", got)
	}
	for name, as := range map[string][]dialog.PartAnswer{
		"one of two":           {{Picks: []int{0}}},
		"an empty one":         {{Picks: []int{0}}, {}},
		"two for a single":     {{Picks: []int{0, 1}}, {Picks: []int{0}}},
		"an option not there":  {{Picks: []int{7}}, {Picks: []int{0}}},
		"a pick and own words": {{Picks: []int{0}, Text: "x"}, {Picks: []int{0}}},
	} {
		if _, err := (proto{}).Reply(p, dialog.Reply{Request: "r1", Action: dialog.ActionAnswers, Answers: as}); !driver.IsCode(err, "bad_answer") {
			t.Errorf("%s: %v, want bad_answer", name, err)
		}
	}
	if _, err := (proto{}).Reply(p, dialog.Reply{Request: "r1", Action: dialog.ActionSelect}); !driver.IsCode(err, "bad_answer") {
		t.Errorf("select on two questions: %v", err)
	}
	if _, r := sent(t, p, dialog.Reply{Action: dialog.ActionCancel}); r["behavior"] != "deny" {
		t.Errorf("decline: %v", r)
	}
}

func TestPlanAnswers(t *testing.T) {
	p := asked(t, PlanTool, `{"plan":"# Do it\n\n1. One","planFilePath":"/x"}`, "")
	d := proto{}.Dialog(p)
	if d.Kind != PlanDialog || !strings.HasPrefix(d.Plan, "# Do it") {
		t.Fatalf("dialog %+v", d)
	}
	if _, r := sent(t, p, dialog.Reply{Action: dialog.ActionSelect, Index: optYes}); r["behavior"] != "allow" || r["updatedPermissions"] != nil {
		t.Fatalf("approve: %v", r)
	}
	_, r := sent(t, p, dialog.Reply{Action: dialog.ActionSelect, Index: optAlways})
	if b, _ := json.Marshal(r["updatedPermissions"]); !strings.Contains(string(b), "acceptEdits") {
		t.Fatalf("approve and accept edits: %v", r)
	}
	if _, r := sent(t, p, dialog.Reply{Action: dialog.ActionSelect, Index: optNo, Text: "two steps"}); r["behavior"] != "deny" || !strings.Contains(r["message"].(string), "two steps") {
		t.Fatalf("keep planning: %v", r)
	}
}

// start is a fake agent that was given prompt and now waits on n requests.
func startAsking(t *testing.T, d *Driver, prompt string, n int) (agent.AgentInfo, []*dialog.Dialog) {
	t.Helper()
	ctx := context.Background()
	a, err := d.Start(ctx, driver.StartRequest{Name: "ask", Dir: gitRepo(t), Prompt: prompt})
	if err != nil {
		t.Fatal(err)
	}
	var qs []*dialog.Dialog
	waitUntil(t, fmt.Sprintf("%d requests", n), 10*time.Second, func() bool {
		qs, _ = d.Requests(ctx, a)
		return len(qs) == n
	})
	return a, qs
}

func said(t *testing.T, d *Driver, a agent.AgentInfo, what string) string {
	t.Helper()
	_, tr := d.Lookup(a.PaneID)
	var text string
	waitUntil(t, "it to say "+what, 10*time.Second, func() bool {
		d.Mu.Lock()
		defer d.Mu.Unlock()
		text = tr.Sess.Text(0)
		return strings.Contains(text, what)
	})
	return text
}

// Two requests wait at once: each answer reaches the one it names,
// whatever the order.
func TestTwoRequestsAtOnce(t *testing.T) {
	ctx := context.Background()
	d, _ := newFakeDriver(t)
	a, qs := startAsking(t, d, "[[two]]", 2)
	if got, _ := d.Get(ctx, a.PaneID); len(got.Requests) != 2 || got.Requests[1] != qs[1].Request {
		t.Fatalf("requests of the agent: %v", got.Requests)
	}
	if qs[0].Asker != "" || qs[1].Asker == "" {
		t.Fatalf("askers %q, %q", qs[0].Asker, qs[1].Asker)
	}
	if err := d.Reply(ctx, a, dialog.Reply{Request: qs[1].Request, Action: dialog.ActionSelect, Index: optNo}); err != nil {
		t.Fatal(err)
	}
	left, _ := d.Requests(ctx, a)
	if len(left) != 1 || left[0].Request != qs[0].Request {
		t.Fatalf("left: %+v", left)
	}
	if err := d.Reply(ctx, a, dialog.Reply{Request: qs[0].Request, Action: dialog.ActionSelect, Index: optYes}); err != nil {
		t.Fatal(err)
	}
	text := said(t, d, a, "second:")
	first, second, _ := strings.Cut(text[strings.Index(text, "first:"):], "second:")
	if !strings.Contains(first, `"allow"`) || !strings.Contains(second, `"deny"`) {
		t.Fatalf("it got %q", text)
	}
}

// An answer to a request that was answered, or that claude gave up, is
// refused and goes nowhere: not to the request that waits now.
func TestLateAndRepeatedAnswers(t *testing.T) {
	ctx := context.Background()
	d, _ := newFakeDriver(t)
	a, qs := startAsking(t, d, "[[permission]] touch one", 1)
	yes := dialog.Reply{Request: qs[0].Request, Action: dialog.ActionSelect, Index: optYes}

	// The same answer many times over: one goes out.
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := d.Reply(ctx, a, yes)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else if !driver.IsCode(err, "already_answered") {
				t.Errorf("repeated: %v", err)
			}
		}()
	}
	wg.Wait()
	if ok != 1 {
		t.Fatalf("%d of 8 answers went out, want 1", ok)
	}
	said(t, d, a, "allowed: touch one")

	// Another request waits now; the old id does not answer it.
	waitStatus(t, d, a.PaneID, 5*time.Second, agent.StatusIdle)
	if _, err := d.Prompt(ctx, a.PaneID, "[[permission]] touch two", driver.PromptOptions{}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, d, a.PaneID, 5*time.Second, agent.StatusBlocked)
	if err := d.Reply(ctx, a, yes); !driver.IsCode(err, "already_answered") {
		t.Fatalf("old id: %v, want already_answered", err)
	}
	if err := d.Reply(ctx, a, dialog.Reply{Request: "nope", Action: dialog.ActionSelect}); !driver.IsCode(err, "request_gone") {
		t.Fatalf("unknown id: %v, want request_gone", err)
	}
	now, _ := d.Requests(ctx, a)
	if len(now) != 1 {
		t.Fatalf("the waiting request was touched: %+v", now)
	}
	// claude gives it up (an interrupt): a late answer is refused too.
	if err := d.StopTurn(a.PaneID); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, d, a.PaneID, 5*time.Second, agent.StatusIdle)
	if err := d.Reply(ctx, a, dialog.Reply{Request: now[0].Request, Action: dialog.ActionSelect}); !driver.IsCode(err, "request_gone") {
		t.Fatalf("late: %v, want request_gone", err)
	}
	n := 0
	for _, l := range journalLines(t, d.Dir, a.PaneID) {
		if l.Dir == holder.KindIn && strings.Contains(l.Line, `"behavior"`) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d answers were written to claude, want 1", n)
	}
}

// A new comebye (another Driver over the same holders) has the waiting
// requests in its first look, and answers them.
func TestRequestsSurviveARestart(t *testing.T) {
	ctx := context.Background()
	d, _ := newFakeDriver(t)
	a, qs := startAsking(t, d, "[[questions]]", 1)
	d2 := New(Options{Dir: d.Dir, Bin: d.Bin, Env: d.Env, Logf: t.Logf})
	ctx2, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	d2.Scan(ctx2)
	again, err := d2.Requests(ctx, a)
	if err != nil || len(again) != 1 || again[0].Request != qs[0].Request || again[0].Fingerprint != qs[0].Fingerprint {
		t.Fatalf("after a restart: %+v, %v", again, err)
	}
	r := dialog.Reply{Request: qs[0].Request, Action: dialog.ActionAnswers, Answers: []dialog.PartAnswer{{Text: "Green"}, {Picks: []int{0, 2}}}}
	if err := d2.Reply(ctx, a, r); err != nil {
		t.Fatal(err)
	}
	if text := said(t, d2, a, "answered:"); !strings.Contains(text, `"Which color?":"Green"`) || !strings.Contains(text, `"Which extras?":"Tests, CI"`) {
		t.Fatalf("it got %q", text)
	}
	// And a third one knows it was answered.
	d3 := New(Options{Dir: d.Dir, Bin: d.Bin, Env: d.Env, Logf: t.Logf})
	d3.Scan(ctx2)
	if err := d3.Reply(ctx, a, r); !driver.IsCode(err, "already_answered") {
		t.Fatalf("answered before the restart: %v", err)
	}
}

// The journal rolled over and the request's own event is gone from it: the
// asks file has it.
func TestRequestOutOfTheJournal(t *testing.T) {
	dir := t.TempDir()
	const id = "s-test"
	p := asked(t, "Bash", `{"command":"touch a"}`, "")
	old := p
	old.ID, old.SeqSeen = "r-later", 900 // still in the journal, so the journal says what became of it
	d := New(Options{Dir: dir, Logf: t.Logf})
	if err := d.WriteAsks(id, []held.Pending{p, old}); err != nil {
		t.Fatal(err)
	}
	d.Agents = map[string]*held.Tracked{id: {Sess: held.NewSession(proto{})}}
	d.Apply(id, holder.Answer{Gap: &holder.Gap{From: 1, To: 500}})
	d.Apply(id, holder.Answer{Ev: &holder.Event{Seq: 501, Time: time.Now(), Kind: holder.KindOut, Data: `{"type":"system","subtype":"status"}`}})
	s := &d.Agents[id].Sess
	if got := s.RequestIDs(); len(got) != 1 || got[0] != "r1" || s.Status() != agent.StatusBlocked {
		t.Fatalf("requests %v, status %s; want r1, blocked", got, s.Status())
	}
	d.Apply(id, holder.Answer{Ev: &holder.Event{Seq: 502, Kind: holder.KindIn, Data: AllowLine("r1", nil)}})
	if _, err := os.Stat(held.AsksFile(dir, id)); !os.IsNotExist(err) {
		t.Fatalf("the asks file stays after the last answer: %v", err)
	}
}

// A turn's end takes the agent's own requests with it, not a subagent's.
func TestSubagentRequestOutlivesTheTurn(t *testing.T) {
	s := newSession()
	s.Apply(holder.Event{Seq: 1, Kind: holder.KindStart})
	ask := func(seq uint64, id, sub string) {
		s.Apply(holder.Event{Seq: seq, Kind: holder.KindOut, Data: fmt.Sprintf(
			`{"type":"control_request","request_id":%q,"request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"x"},"agent_id":%q}}`, id, sub)})
	}
	ask(2, "mine", "")
	ask(3, "subs", "a1")
	s.Apply(holder.Event{Seq: 4, Kind: holder.KindOut, Data: `{"type":"result","subtype":"success","result":"ok"}`})
	if got := s.RequestIDs(); len(got) != 1 || got[0] != "subs" || s.Status() != agent.StatusBlocked {
		t.Fatalf("after the turn: %v, %s", got, s.Status())
	}
	s.Apply(holder.Event{Seq: 5, Kind: holder.KindOut, Data: `{"type":"control_cancel_request","request_id":"subs"}`})
	if len(s.Pending) != 0 || s.Status() != agent.StatusIdle {
		t.Fatalf("after claude cancelled it: %v, %s", s.RequestIDs(), s.Status())
	}
}
