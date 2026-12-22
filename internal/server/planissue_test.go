package server

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
)

// fakeGH stands in for the gh a hub runs: one issue, a log of every call.
type fakeGH struct {
	mu       sync.Mutex
	body     string
	state    string
	comments []string
	calls    [][]string
	stdins   []string
	fail     error
	url      string
	// created are the issues made (the list answers with them); createErr is
	// returned by a create after the issue exists (a timeout), createLost by
	// one that made nothing; noURL makes a create print nothing; listErr fails the list.
	created    []string
	createErr  error
	createLost error
	noURL      bool
	listErr    error
}

func (g *fakeGH) run(_ context.Context, _ string, stdin string, args ...string) ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, append([]string(nil), args...))
	g.stdins = append(g.stdins, stdin)
	if g.fail != nil {
		return nil, g.fail
	}
	if g.state == "" {
		g.state = "OPEN"
	}
	switch strings.Join(args[:2], " ") {
	case "issue view":
		type c struct {
			Body string `json:"body"`
		}
		var cs []c
		for _, b := range g.comments {
			cs = append(cs, c{b})
		}
		return json.Marshal(map[string]any{"body": g.body, "state": g.state, "comments": cs})
	case "issue list":
		if g.listErr != nil {
			return nil, g.listErr
		}
		type it struct {
			URL  string `json:"url"`
			Body string `json:"body"`
		}
		var out []it
		for i, b := range g.created {
			out = append(out, it{"https://github.com/o/r/issues/" + string(rune('7'+i)), b})
		}
		return json.Marshal(out)
	case "issue create":
		if g.createLost != nil {
			return nil, g.createLost
		}
		g.body = stdin
		g.created = append(g.created, stdin)
		if g.url == "" {
			g.url = "https://github.com/o/r/issues/7"
		}
		if g.createErr != nil {
			return nil, g.createErr
		}
		if g.noURL {
			return nil, nil
		}
		return []byte(g.url + "\n"), nil
	case "issue edit":
		g.body = stdin
	case "issue comment", "issue close":
		for i, a := range args {
			if a == "--body" || a == "--comment" {
				g.comments = append(g.comments, args[i+1])
			}
		}
		if args[1] == "close" {
			g.state = "CLOSED"
		}
	}
	return nil, nil
}

// writes are the calls that change GitHub.
func (g *fakeGH) writes() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, c := range g.calls {
		if c[1] != "view" {
			out = append(out, c[0]+" "+c[1])
		}
	}
	return out
}

func (g *fakeGH) count(what string) int {
	n := 0
	for _, w := range g.writes() {
		if w == what {
			n++
		}
	}
	return n
}

type issueWorld struct {
	t       *testing.T
	s       *Server
	gh      *fakeGH
	plan    string
	members map[string]string // slice -> entry id
}

const plannerText = "Keep the tracking issue true.\n\nPeople may edit this text."

// newIssueWorld makes a plan with slices P1, P2 (waits for P1), P3 (optional)
// and a planner in repository github.com/o/r; nothing is submitted.
func newIssueWorld(t *testing.T, text string, titles ...string) *issueWorld {
	t.Helper()
	s, _ := shepherdServer(t)
	gh := &fakeGH{}
	old := ghIssueCmd
	ghIssueCmd = gh.run
	t.Cleanup(func() { ghIssueCmd = old })
	t.Cleanup(s.waitBackground)
	w := &issueWorld{t: t, s: s, gh: gh, members: map[string]string{}}
	def := []string{"Store the table", "Guard the handoff", "Show the card"}
	copy(def, titles)
	titles = def
	p, err := s.ledger.AddPlan(ledger.Plan{Title: "Slices as data", By: "me", ReplyTo: &ledger.Ref{AgentID: "w9/p9", Name: "boss"},
		Slices:    []ledger.Slice{{ID: "P1", Title: titles[0]}, {ID: "P2", Title: titles[1], WaitsFor: []string{"P1"}}, {ID: "P3", Title: titles[2], Optional: true}},
		IssueText: text})
	if err != nil {
		t.Fatal(err)
	}
	w.plan = p.ID
	pl, err := s.ledger.Add(ledger.Entry{Host: "kube", Repo: "/home/k/code/proj", RepoName: "proj", Origin: "github.com/o/r", Branch: "plan/x", Status: ledger.Running, PlanID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	s.ledger.UpdatePlan(p.ID, func(q *ledger.Plan) error { q.Planner = pl.ID; return nil })
	return w
}

func (w *issueWorld) submit(changes ...ledger.SliceChange) {
	w.t.Helper()
	w.s.planSetSubmitted(w.plan, nil, changes)
	w.s.waitBackground()
}

func (w *issueWorld) pass() bool {
	w.t.Helper()
	return w.s.syncPlanIssue(context.Background(), w.plan)
}

func (w *issueWorld) get() ledger.Plan {
	p, _ := w.s.ledger.GetPlan(w.plan)
	return p
}

// build makes the member that builds slice, landed with the given CI ("" for
// none recorded yet).
func (w *issueWorld) build(slice, ci string) {
	w.t.Helper()
	id, ok := w.members[slice]
	if !ok {
		e, err := w.s.ledger.Add(ledger.Entry{Host: "kube", Repo: "/home/k/code/proj", RepoName: "proj", Branch: "feat/" + slice, Status: ledger.Running, PlanID: w.plan, Slice: slice})
		if err != nil {
			w.t.Fatal(err)
		}
		id = e.ID
		w.members[slice] = id
	}
	at := time.Now()
	w.s.ledger.Fixture(id, func(e *ledger.Entry) {
		e.Status, e.FinishedAt = ledger.Landed, &at
		e.LandCheck = &ledger.LandCheck{At: at, OK: true, State: ledger.LandLanded}
		if ci != "" {
			e.LandCheck.CI = &ledger.CI{State: ci, At: at}
		}
	})
}

// A set's submit creates the issue from the planner's text and a checklist of
// the approved slices (not the optional one), once.
func TestPlanIssueCreatedWithGeneratedChecklist(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	p := w.get()
	if p.Issue != "https://github.com/o/r/issues/7" || !p.IssueSync.Own || !p.IssueSync.Managed {
		t.Fatalf("plan = %+v %+v", p.Issue, p.IssueSync)
	}
	if got := w.gh.writes(); len(got) != 1 || got[0] != "issue create" {
		t.Fatalf("writes = %v", got)
	}
	want := plannerText + "\n\n## Slices\n\n" +
		"- [ ] <!-- comebye:slice=P1 --> **P1** Store the table\n" +
		"- [ ] <!-- comebye:slice=P2 --> **P2** Guard the handoff\n\n" + planMark(w.plan)
	if w.gh.body != want {
		t.Fatalf("body = %q\nwant %q", w.gh.body, want)
	}
	c := w.gh.calls[0]
	if strings.Join(c[:2], " ") != "issue create" || !hasFlag(c, "--repo", "github.com/o/r") || !hasFlag(c, "--title", "Slices as data") {
		t.Fatalf("create call = %v", c)
	}
	// Another pass creates nothing and changes nothing.
	w.pass()
	if got := w.gh.writes(); len(got) != 1 {
		t.Fatalf("writes after a second pass = %v", got)
	}
}

func hasFlag(args []string, flag, val string) bool {
	for i, a := range args {
		if a == flag && i+1 < len(args) && args[i+1] == val {
			return true
		}
	}
	return false
}

// A plan that already has an issue keeps that issue's checklist: no issue is
// made, and its lines are found by the slice id.
func TestPlanIssueKeepsExistingChecklist(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Issue = "https://github.com/o/r/issues/3"; return nil })
	w.gh.body = "Intro by a person.\n\n- [ ] P1: store the table (mine)\n- [ ] **P2** guard\n- [ ] P20 is not a slice of this plan\n\nTrailing words."
	w.submit()
	if got := w.gh.writes(); len(got) != 0 {
		t.Fatalf("nothing is landed yet, so nothing is written: %v", got)
	}
	w.build("P1", ledger.CISuccess)
	w.pass()
	want := "Intro by a person.\n\n- [x] P1: store the table (mine)\n- [ ] **P2** guard\n- [ ] P20 is not a slice of this plan\n\nTrailing words."
	if w.gh.body != want || w.gh.count("issue edit") != 1 || w.gh.count("issue create") != 0 {
		t.Fatalf("body = %q writes = %v", w.gh.body, w.gh.writes())
	}
}

// Ticking is safe to repeat, and an issue people edited keeps its edits (CRLF
// line ends and all); the hub's lines are found by their marker.
func TestPlanIssueTickIsIdempotentAndKeepsEdits(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	w.gh.body = "Edited intro.\r\n\r\n- [ ] <!-- comebye:slice=P1 --> **P1** Store the table\r\n- [ ] <!-- comebye:slice=P2 --> **P2** Guard the handoff\r\n\r\nA comment-like paragraph a person added.\r\n- [x] a person's own todo"
	w.build("P1", ledger.CISuccess)
	w.pass()
	want := strings.Replace(w.gh.body, "- [ ] <!-- comebye:slice=P1", "- [x] <!-- comebye:slice=P1", 1)
	if w.gh.body != want {
		t.Fatalf("body = %q", w.gh.body)
	}
	edits := w.gh.count("issue edit")
	for i := 0; i < 3; i++ {
		w.pass()
	}
	if w.gh.count("issue edit") != edits || w.gh.body != want {
		t.Fatalf("a repeat changed something: edits %d -> %d", edits, w.gh.count("issue edit"))
	}
	// A person's tick of P2 stays: the hub never unticks.
	w.gh.body = strings.Replace(w.gh.body, "- [ ] <!-- comebye:slice=P2", "- [x] <!-- comebye:slice=P2", 1)
	before := w.gh.body
	w.pass()
	if w.gh.body != before {
		t.Fatalf("body changed: %q", w.gh.body)
	}
}

// A slice landed with CI red, running, none or not read is not ticked, and the
// issue is not closed; green ticks it.
func TestPlanIssueNotTickedWithoutGreenCI(t *testing.T) {
	for _, ci := range []string{ledger.CIFailure, ledger.CIRunning, ledger.CINone, ""} {
		w := newIssueWorld(t, plannerText)
		w.submit()
		w.build("P1", ci)
		w.build("P2", ci)
		w.pass()
		if strings.Contains(w.gh.body, "[x]") || w.gh.count("issue edit") != 0 || w.gh.count("issue close") != 0 {
			t.Fatalf("ci %q: body %q writes %v", ci, w.gh.body, w.gh.writes())
		}
	}
	// Landed is not enough either: a worker that only reported is not landed.
	w := newIssueWorld(t, plannerText)
	w.submit()
	e, _ := w.s.ledger.Add(ledger.Entry{Host: "kube", Repo: "/r", RepoName: "proj", Branch: "feat/p1", Status: ledger.Running, PlanID: w.plan, Slice: "P1"})
	at := time.Now()
	w.s.ledger.Fixture(e.ID, func(x *ledger.Entry) {
		x.Status, x.FinishedAt, x.FinalReport = ledger.Finished, &at, "done; CI green"
		x.LandCheck = nil
	})
	w.pass()
	if strings.Contains(w.gh.body, "[x]") {
		t.Fatalf("a report ticked: %q", w.gh.body)
	}
}

// Every approved slice green: the issue is closed once, with the fixed comment.
func TestPlanIssueClosedWhenEverySliceIsTicked(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	w.build("P1", ledger.CISuccess)
	w.pass()
	if w.gh.count("issue close") != 0 {
		t.Fatal("closed with P2 open")
	}
	w.build("P2", ledger.CISuccess)
	w.pass()
	if !strings.Contains(w.gh.body, "- [x] <!-- comebye:slice=P1 -->") || !strings.Contains(w.gh.body, "- [x] <!-- comebye:slice=P2 -->") {
		t.Fatalf("body = %q", w.gh.body)
	}
	if w.gh.count("issue close") != 1 || len(w.gh.comments) != 1 || !strings.Contains(w.gh.comments[0], "Every approved slice") || w.gh.state != "CLOSED" {
		t.Fatalf("close: %v %v %s", w.gh.writes(), w.gh.comments, w.gh.state)
	}
	w.pass()
	w.pass()
	if w.gh.count("issue close") != 1 || w.gh.count("issue edit") != 2 {
		t.Fatalf("a repeat wrote: %v", w.gh.writes())
	}
}

// A hub restarted in the middle (the edit went out, the close did not) finishes without repeating the edit.
func TestPlanIssueRestartInTheMiddle(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	w.build("P1", ledger.CISuccess)
	w.build("P2", ledger.CISuccess)
	w.gh.mu.Lock()
	w.gh.body = strings.ReplaceAll(w.gh.body, "- [ ]", "- [x]") // the edit landed, then the hub died
	w.gh.mu.Unlock()
	w.pass()
	if w.gh.count("issue edit") != 0 || w.gh.count("issue close") != 1 {
		t.Fatalf("writes = %v", w.gh.writes())
	}
	// And the comment is there, but the flag was lost with the restart: no second close.
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Sync().Closed = false; return nil })
	w.gh.mu.Lock()
	w.gh.state = "OPEN"
	w.gh.mu.Unlock()
	w.pass()
	if w.gh.count("issue close") != 1 {
		t.Fatalf("closed twice: %v", w.gh.writes())
	}
}

// A slice the user dropped is noted (and left unticked); one the user added
// gets a line; a slice dropped is not waited for when closing.
func TestPlanIssueDropAndAdd(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	// Drop P2, add the optional P3.
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error {
		q.ApplySliceChanges([]ledger.SliceChange{{Slice: "P2", Drop: true, Todo: "t1", At: time.Now()}, {Slice: "P3", Todo: "t1", At: time.Now()}})
		return nil
	})
	w.pass()
	want := plannerText + "\n\n## Slices\n\n" +
		"- [ ] <!-- comebye:slice=P1 --> **P1** Store the table\n" +
		"- [ ] <!-- comebye:slice=P2 --> **P2** Guard the handoff — dropped (not approved) <!-- comebye:dropped -->\n" +
		"- [ ] <!-- comebye:slice=P3 --> **P3** Show the card\n\n" + planMark(w.plan)
	if w.gh.body != want {
		t.Fatalf("body = %q\nwant %q", w.gh.body, want)
	}
	w.pass()
	if w.gh.count("issue edit") != 1 {
		t.Fatalf("repeat wrote: %v", w.gh.writes())
	}
	// P1 and P3 land green: the dropped P2 is not waited for.
	w.build("P1", ledger.CISuccess)
	w.build("P3", ledger.CISuccess)
	w.pass()
	if w.gh.count("issue close") != 1 {
		t.Fatalf("writes = %v", w.gh.writes())
	}
	// Added back by a later answer: the note comes off.
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error {
		q.ApplySliceChanges([]ledger.SliceChange{{Slice: "P2", Todo: "t2", At: time.Now()}})
		return nil
	})
	w.pass()
	if strings.Contains(w.gh.body, "dropped") {
		t.Fatalf("note stayed: %q", w.gh.body)
	}
}

// A plan that is cancelled says so on the issue, once, and the issue stays open.
func TestPlanIssueCancelled(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	w.build("P1", ledger.CISuccess)
	if _, _, err := w.s.ledger.CancelPlan(w.plan, "me", time.Now()); err != nil {
		t.Fatal(err)
	}
	w.pass()
	if w.gh.count("issue comment") != 1 || w.gh.count("issue close") != 0 || w.gh.state != "OPEN" || !strings.Contains(w.gh.comments[0], "cancelled") {
		t.Fatalf("writes = %v comments = %v", w.gh.writes(), w.gh.comments)
	}
	if !strings.Contains(w.gh.body, "- [x] <!-- comebye:slice=P1 -->") {
		t.Fatalf("landed work not ticked: %q", w.gh.body)
	}
	w.pass()
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Sync().CancelNoted = false; return nil }) // the flag lost in a restart
	w.pass()
	if w.gh.count("issue comment") != 1 {
		t.Fatalf("said twice: %v", w.gh.writes())
	}
	// Even with every slice landed green, a cancelled plan's issue is not closed.
	w.build("P2", ledger.CISuccess)
	w.pass()
	if w.gh.count("issue close") != 0 {
		t.Fatalf("closed a cancelled plan's issue: %v", w.gh.writes())
	}
}

// A cancelled plan that never had its issue made gets none.
func TestPlanIssueCancelledBeforeCreation(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Sync().Managed = true; return nil })
	w.s.planSetSubmitted(w.plan, nil, nil)
	w.s.waitBackground()
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Issue = ""; q.Sync().Own = false; return nil })
	w.gh.calls = nil
	w.s.ledger.CancelPlan(w.plan, "me", time.Now())
	w.pass()
	if len(w.gh.calls) != 0 {
		t.Fatalf("calls = %v", w.gh.calls)
	}
}

func TestCheckPostText(t *testing.T) {
	hosts := []string{"myhost", "lab.example.net"}
	panes := []string{"abc:p7"}
	for _, c := range []struct {
		text string
		want string
	}{
		{"built on myhost today", "host name"},
		{"built on MyHost.", "host name"},
		{"see https://lab.example.net/x", "host name"},
		{"the hub is at 10.0.3.14 now", "address"},
		{"ssh 100.64.1.2:22", "address"},
		{"fd7a:115c:a1e0::1234 is up", "address"},
		{"2001:db8:0:0:0:0:0:1", "address"},
		{"the agent w1Q:p1 said", "pane id"},
		{"pane abc:p7 here", "pane id"},
		{"mail me at someone@example.com please", "e-mail address"},
		{"someone@example.com on myhost at 10.0.0.1 in w1Q:p1", "host name"},
	} {
		got := strings.Join(checkPostText(c.text, hosts, panes), ", ")
		if !strings.Contains(got, c.want) {
			t.Errorf("%q -> %q, want %q", c.text, got, c.want)
		}
	}
	for _, clean := range []string{
		"Keep the tracking issue true.", "at 12:30:45 the build ran", "version 1.2.3 of v2", "myhosting is a word", "use @types/node and `a@b`",
		"- [ ] <!-- comebye:slice=P1 --> **P1** Store the table", "ratio 3:4 and p1 and w1:x", "a.b.c.d is not an address",
	} {
		if got := checkPostText(clean, hosts, panes); len(got) != 0 {
			t.Errorf("%q refused: %v", clean, got)
		}
	}
}

// Each kind of private text stops the post: nothing goes to GitHub, the
// owner is told which text and why, once, without the text.
func TestPlanIssueTextCheckRefuses(t *testing.T) {
	for _, c := range []struct {
		name, text, title, label, why string
	}{
		{"host in the planner text", "Built on kube and desk.", "", "the planner's issue text", "host name"},
		{"address in the planner text", "Hub at 192.168.4.5.", "", "the planner's issue text", "address"},
		{"pane id in the planner text", "Ask w1Q:p1 about it.", "", "the planner's issue text", "pane id"},
		{"email in the planner text", "Write to jo@example.org.", "", "the planner's issue text", "e-mail address"},
		{"host in a slice title", plannerText, "Move work to kube", "the checklist of slices", "host name"},
	} {
		t.Run(c.name, func(t *testing.T) {
			titles := []string{"Store the table"}
			if c.title != "" {
				titles = []string{c.title}
			}
			w := newIssueWorld(t, c.text, titles...)
			w.submit()
			if got := w.gh.writes(); len(got) != 0 {
				t.Fatalf("posted: %v %q", got, w.gh.body)
			}
			p := w.get()
			if p.Issue != "" || p.IssueSync == nil || len(p.IssueSync.Notes) != 1 {
				t.Fatalf("plan = %+v %+v", p.Issue, p.IssueSync)
			}
			n := p.IssueSync.Notes[0]
			if n.Kind != "refused_text" || !strings.Contains(n.Text, c.label) || !strings.Contains(n.Text, c.why) {
				t.Fatalf("note = %+v", n)
			}
			for _, secret := range []string{"kube", "192.168.4.5", "w1Q:p1", "jo@example.org"} {
				if strings.Contains(n.Text, secret) {
					t.Fatalf("the note repeats the text: %q", n.Text)
				}
			}
			w.pass()
			w.pass()
			if len(w.get().IssueSync.Notes) != 1 || len(w.gh.writes()) != 0 {
				t.Fatalf("a repeat told again or posted: %+v %v", w.get().IssueSync.Notes, w.gh.writes())
			}
			// The owner is told once, in the hub's own words.
			qs := w.s.pq.list("w9/p9", true)
			if len(qs) != 1 || !strings.Contains(qs[0].Text, c.label) || !strings.Contains(qs[0].Text, c.why) {
				t.Fatalf("owner told = %+v", qs)
			}
			// Fixed, the text goes.
			w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.IssueText = "Clean."; q.Slices[0].Title = "Store"; return nil })
			w.pass()
			if w.gh.count("issue create") != 1 {
				t.Fatalf("writes after the fix = %v", w.gh.writes())
			}
		})
	}
}

// A text the hub adds to an issue that exists is checked too (an added slice's line).
func TestPlanIssueTextCheckOnEdit(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error {
		q.Slices[2].Title = "Move the card to kube"
		q.ApplySliceChanges([]ledger.SliceChange{{Slice: "P3", Todo: "t", At: time.Now()}})
		return nil
	})
	w.build("P1", ledger.CISuccess)
	w.build("P2", ledger.CISuccess)
	w.build("P3", ledger.CISuccess)
	w.pass()
	if w.gh.count("issue edit") != 1 || w.gh.count("issue close") != 0 || strings.Contains(w.gh.body, "P3") || !strings.Contains(w.gh.body, "- [x] <!-- comebye:slice=P2") {
		t.Fatalf("posted a refused line, or held back the ticks: %v %q", w.gh.writes(), w.gh.body)
	}
	if n := w.get().IssueSync.Notes; len(n) != 1 || !strings.Contains(n[0].Text, "host name") {
		t.Fatalf("notes = %+v", n)
	}
}

// Dry run records the writing commands and runs none of them.
func TestPlanIssueDryRun(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	on := true
	w.s.settings.cur.GitHubDryRun = &on
	w.submit()
	if w.gh.count("issue create") != 0 || len(w.gh.writes()) != 0 {
		t.Fatalf("dry run wrote: %v", w.gh.writes())
	}
	rec := w.get().IssueSync.Recorded
	if len(rec) != 1 || strings.Join(rec[0].Args[:3], " ") != "gh issue create" || !strings.Contains(rec[0].Stdin, "**P1** Store the table") || !hasFlag(rec[0].Args, "--repo", "github.com/o/r") {
		t.Fatalf("recorded = %+v", rec)
	}
	w.pass()
	if len(w.get().IssueSync.Recorded) != 1 {
		t.Fatalf("a repeat recorded again: %+v", w.get().IssueSync.Recorded)
	}
	// With an issue, ticks, the cancel note and the close are recorded.
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Issue = "https://github.com/o/r/issues/3"; return nil })
	w.gh.body = "x\n\n- [ ] P1 a\n- [ ] P2 b"
	w.build("P1", ledger.CISuccess)
	w.build("P2", ledger.CISuccess)
	w.pass()
	w.pass()
	if got := w.gh.writes(); len(got) != 0 {
		t.Fatalf("dry run wrote: %v", got)
	}
	var kinds []string
	for _, r := range w.get().IssueSync.Recorded {
		kinds = append(kinds, r.Args[2])
	}
	if strings.Join(kinds, " ") != "create edit close" {
		t.Fatalf("recorded = %v", kinds)
	}
	if w.get().IssueSync.Closed {
		t.Fatal("a recorded close counted as done")
	}
}

// gh missing, not signed in or not allowed: the plan goes on, its owner is told once, and a later pass tries again.
func TestPlanIssueGHFailureBlocksNothing(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.gh.fail = errors.New("exec: \"gh\": executable file not found in $PATH")
	w.submit()
	p := w.get()
	if p.Issue != "" || !p.SlicesFrozen() || len(p.Approved) != 2 {
		t.Fatalf("the plan did not go on: %+v", p)
	}
	if w.pass() {
		t.Fatal("a failed pass says it is done")
	}
	w.pass()
	if n := w.get().IssueSync.Notes; len(n) != 1 || n[0].Kind != "unavailable" {
		t.Fatalf("notes = %+v", n)
	}
	if qs := w.s.pq.list("w9/p9", true); len(qs) != 1 || !strings.Contains(qs[0].Text, "goes on") {
		t.Fatalf("owner told = %+v", qs)
	}
	// A landing on this plan is not held up: recording its CI returns at once, whatever gh does.
	w.build("P1", ledger.CISuccess)
	// gh comes back: the next pass makes the issue and ticks.
	w.gh.fail = nil
	if !w.pass() {
		t.Fatal("pass failed")
	}
	if !strings.Contains(w.gh.body, "- [x] <!-- comebye:slice=P1 -->") {
		t.Fatalf("body = %q", w.gh.body)
	}
	// Not allowed to write: the edit fails, nothing else breaks.
	w2 := newIssueWorld(t, plannerText)
	w2.submit()
	w2.build("P1", ledger.CISuccess)
	w2.gh.mu.Lock()
	w2.gh.fail = errors.New("exit status 1: HTTP 403: Resource not accessible by personal access token")
	w2.gh.mu.Unlock()
	if w2.pass() {
		t.Fatal("pass with a refused write says it is done")
	}
}

// The kick is in the background: a pass that hangs on gh holds up nothing.
func TestPlanIssueKickDoesNotWait(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	release := make(chan struct{})
	ghIssueCmd = func(ctx context.Context, d, in string, a ...string) ([]byte, error) {
		<-release
		return w.gh.run(ctx, d, in, a...)
	}
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Sync().Managed = true; return nil })
	done := make(chan struct{})
	go func() { w.s.planSetSubmitted(w.plan, nil, nil); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("submitting the set waited for gh")
	}
	close(release)
	w.s.waitBackground()
	if w.get().Issue == "" {
		t.Fatal("the pass did not finish")
	}
}

// Plans that are already running, and plans without a slice table, keep their rules.
func TestPlanIssueLeavesOtherPlansAlone(t *testing.T) {
	// A plan without a slice table: its set is submitted, gh is never called.
	s, _ := shepherdServer(t)
	gh := &fakeGH{}
	old := ghIssueCmd
	ghIssueCmd = gh.run
	t.Cleanup(func() { ghIssueCmd = old })
	t.Cleanup(s.waitBackground)
	p, _ := s.ledger.AddPlan(ledger.Plan{Title: "Old", Issue: "https://github.com/o/r/issues/1"})
	s.planSetSubmitted(p.ID, nil, nil)
	s.planIssueSweep()
	s.waitBackground()
	if len(gh.calls) != 0 {
		t.Fatalf("a plan without a table: %v", gh.calls)
	}
	if q, _ := s.ledger.GetPlan(p.ID); q.IssueSync != nil {
		t.Fatalf("state added to an old plan: %+v", q.IssueSync)
	}
	// A plan whose table was frozen before the hub kept issues (not Managed).
	w := newIssueWorld(t, plannerText)
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error {
		q.FreezeSlices(nil, time.Now())
		q.Issue = "https://github.com/o/r/issues/5"
		return nil
	})
	w.gh.body = "- [ ] P1 a"
	w.build("P1", ledger.CISuccess)
	w.s.planIssueSweep()
	w.s.waitBackground()
	if len(w.gh.calls) != 0 {
		t.Fatalf("a running plan was touched: %v", w.gh.calls)
	}
}

// An issue linked by hand is edited only when it is in the plan's own repository.
func TestPlanIssueLinkedIssueMustBeInThePlansRepository(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Issue = "https://github.com/someone/else/issues/9"; return nil })
	w.gh.body = "- [ ] P1 a"
	w.submit()
	w.build("P1", ledger.CISuccess)
	w.pass()
	if len(w.gh.calls) != 0 {
		t.Fatalf("an issue of another repository was read or written: %v", w.gh.calls)
	}
	if n := w.get().IssueSync.Notes; len(n) != 1 || n[0].Kind != "foreign_issue" {
		t.Fatalf("notes = %+v", n)
	}
	// In the plan's own repository (any case, a .git suffix on the origin) it is.
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Issue = "https://GitHub.com/O/R/issues/9"; return nil })
	w.pass()
	if w.gh.count("issue edit") != 1 || w.gh.body != "- [x] P1 a" {
		t.Fatalf("writes = %v body = %q", w.gh.writes(), w.gh.body)
	}
}

// The settings: github_dry_run is the user's alone.
func TestSettingsGitHubDryRunIsTheUsersAlone(t *testing.T) {
	s, _ := shepherdServer(t)
	if w := do(s, "PUT", "/api/settings", agentHdr("w1:p1"), `{"github_dry_run":true}`); w.Code != 403 {
		t.Fatalf("agent = %d %s", w.Code, w.Body)
	}
	if s.githubDryRun() {
		t.Fatal("an agent turned the dry run on")
	}
	if w := do(s, "PUT", "/api/settings", userHdr, `{"github_dry_run":true}`); w.Code != 200 || !s.githubDryRun() {
		t.Fatalf("user = %d %s", w.Code, w.Body)
	}
	if w := do(s, "PUT", "/api/settings", userHdr, `{"default_kind":""}`); w.Code != 200 || !s.githubDryRun() {
		t.Fatalf("another change reset it: %d %s", w.Code, w.Body)
	}
	if w := do(s, "PUT", "/api/settings", userHdr, `{"github_dry_run":false}`); w.Code != 200 || s.githubDryRun() {
		t.Fatalf("off = %d %s", w.Code, w.Body)
	}
}

// The planner's text is filed beside the table, cleaned, and bounded.
func TestPlanIssueTextFiledWithTheTable(t *testing.T) {
	sp := newSlicePlan(t)
	planner, _ := sp.s.ledger.Get(getPlan(t, sp.s, sp.plan).Planner)
	ph, pp, _ := strings.Cut(planner.AgentID, "/")
	body := strings.Replace(sliceTable, `{"slices":[`, `{"issue_text":"Text\u001b[31m for the issue.","slices":[`, 1)
	if w := do(sp.s, "POST", "/api/plans/"+sp.plan+"/slices", agentHdrOn(ph, pp), body); w.Code != 200 {
		t.Fatalf("table = %d %s", w.Code, w.Body)
	}
	if got := getPlan(t, sp.s, sp.plan).IssueText; got != "Text[31m for the issue." {
		t.Fatalf("issue text = %q", got)
	}
	// A table filed again without the field keeps the text.
	if w := do(sp.s, "POST", "/api/plans/"+sp.plan+"/slices", agentHdrOn(ph, pp), sliceTable); w.Code != 200 || getPlan(t, sp.s, sp.plan).IssueText == "" {
		t.Fatalf("refile = %d", w.Code)
	}
	big := strings.Replace(sliceTable, `{"slices":[`, `{"issue_text":"`+strings.Repeat("x", ledger.MaxIssueText+1)+`","slices":[`, 1)
	if w := do(sp.s, "POST", "/api/plans/"+sp.plan+"/slices", agentHdrOn(ph, pp), big); w.Code != 400 {
		t.Fatalf("too big = %d", w.Code)
	}
}

// A repository gh cannot write to (a local path, no origin) gets no issue and no gh call; the owner is told once.
func TestPlanIssueNeedsAHostedRepository(t *testing.T) {
	for _, origin := range []string{"file:/srv/git/proj", "none", "", "github.com/onlyowner"} {
		w := newIssueWorld(t, plannerText)
		pl := w.get().Planner
		w.s.ledger.Fixture(pl, func(e *ledger.Entry) { e.Origin = origin })
		w.submit()
		w.pass()
		if len(w.gh.calls) != 0 {
			t.Fatalf("origin %q: gh was called: %v", origin, w.gh.calls)
		}
		if n := w.get().IssueSync.Notes; len(n) != 1 || !strings.Contains(n[0].Text, "repository") {
			t.Fatalf("origin %q: notes = %+v", origin, n)
		}
	}
}

// ---- creation is safe to repeat ----

func (w *issueWorld) creates() int { return w.gh.count("issue create") }

// A create that times out after GitHub made the issue ends with one issue.
func TestPlanIssueCreateTimeoutAfterTheIssueExists(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.gh.createErr = errors.New("signal: killed (the 30 s timeout)")
	w.submit()
	if w.get().Issue != "" || w.creates() != 1 {
		t.Fatalf("after the timeout: %q %d", w.get().Issue, w.creates())
	}
	w.gh.createErr = nil
	for i := 0; i < 3; i++ {
		w.pass()
	}
	p := w.get()
	if w.creates() != 1 || p.Issue != "https://github.com/o/r/issues/7" || !p.IssueSync.Own || p.IssueSync.OwnURL != p.Issue {
		t.Fatalf("creates %d plan %+v", w.creates(), p.IssueSync)
	}
	if !strings.Contains(w.gh.created[0], planMark(w.plan)) {
		t.Fatal("the body has no marker")
	}
}

// The hub stops after gh made the issue and before the ledger knew it: the next pass finds it by its marker.
func TestPlanIssueRestartBetweenCreateAndRecord(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Issue = ""; q.IssueSync.Own, q.IssueSync.OwnURL = false, ""; return nil })
	w.pass()
	if w.creates() != 1 || w.get().Issue == "" {
		t.Fatalf("creates %d issue %q", w.creates(), w.get().Issue)
	}
}

// An answer without a URL ends with one issue.
func TestPlanIssueCreateAnswerWithoutURL(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.gh.noURL = true
	w.submit()
	if w.get().Issue != "" {
		t.Fatal("an issue without a URL was recorded")
	}
	w.gh.noURL = false
	w.pass()
	w.pass()
	if w.creates() != 1 || w.get().Issue == "" {
		t.Fatalf("creates %d issue %q", w.creates(), w.get().Issue)
	}
}

// When the look-up fails nothing is created; the attempts are bounded, and the owner is told.
func TestPlanIssueLookupFailureCreatesNone(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.gh.createErr = errors.New("connection lost")
	w.submit()
	w.gh.listErr = errors.New("gh: HTTP 502")
	for i := 0; i < 4; i++ {
		if w.pass() {
			t.Fatal("a pass that could not look says it is done")
		}
	}
	if w.creates() != 1 {
		t.Fatalf("created again with no look-up: %d", w.creates())
	}
	// The issue was not made at all: attempts are bounded.
	w2 := newIssueWorld(t, plannerText)
	w2.gh.createLost = errors.New("exit status 1")
	w2.submit()
	for i := 0; i < 6; i++ {
		w2.pass()
	}
	if got := len(w2.gh.calls) - w2.listCalls(); got != ledger.MaxIssueCreateTries {
		t.Fatalf("create attempts = %d", got)
	}
	found := false
	for _, n := range w2.get().IssueSync.Notes {
		found = found || strings.Contains(n.Text, "makes no more")
	}
	if !found {
		t.Fatalf("owner not told: %+v", w2.get().IssueSync.Notes)
	}
}

func (w *issueWorld) listCalls() int {
	n := 0
	for _, c := range w.gh.calls {
		if c[1] == "list" {
			n++
		}
	}
	return n
}

// An issue the hub made, relinked to another repository's issue, gets no write; relinked inside the repository it is kept as a linked issue.
func TestPlanIssueRelinkedIssue(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	w.build("P1", ledger.CISuccess)
	w.build("P2", ledger.CISuccess)
	w.pass() // ticks, closes
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Sync().CancelNoted = true; return nil })
	n := len(w.gh.calls)
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Issue = "https://github.com/someone/else/issues/9"; return nil })
	w.pass()
	if len(w.gh.calls) != n {
		t.Fatalf("a call for a foreign repository: %v", w.gh.calls[n:])
	}
	if sy := w.get().IssueSync; sy.Own || sy.Closed || sy.CancelNoted {
		t.Fatalf("flags of the old issue stayed: %+v", sy)
	}
	// Inside the repository: kept as a linked issue (no lines added for slices nobody added).
	w.s.ledger.UpdatePlan(w.plan, func(q *ledger.Plan) error { q.Issue = "https://github.com/o/r/issues/12"; return nil })
	w.gh.mu.Lock()
	w.gh.body, w.gh.state, w.gh.comments = "Mine.\n\n- [ ] P1 first", "OPEN", nil
	w.gh.mu.Unlock()
	w.pass()
	if w.gh.body != "Mine.\n\n- [x] P1 first" || w.gh.count("issue close") != 2 {
		t.Fatalf("body %q writes %v", w.gh.body, w.gh.writes())
	}
}

// A slice landed through a lander (what the user's "Land it" answer to the landing question starts) is ticked like any other:
// the tick reads the member's own landing check and CI, not how the landing was started.
func TestPlanIssueTicksASliceLandedThroughALander(t *testing.T) {
	w := newIssueWorld(t, plannerText)
	w.submit()
	w.build("P1", ledger.CISuccess)
	w.s.ledger.Fixture(w.members["P1"], func(e *ledger.Entry) {
		e.Approval = &ledger.Approval{Via: "myhost", Lander: "lander-1", Tip: "abc123", Base: "main", By: "the user's answer"}
	})
	w.pass()
	if !strings.Contains(w.gh.body, "- [x] <!-- comebye:slice=P1 -->") || strings.Contains(w.gh.body, "- [x] <!-- comebye:slice=P2 -->") {
		t.Fatalf("body = %q", w.gh.body)
	}
}
