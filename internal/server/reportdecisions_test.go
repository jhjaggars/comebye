package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/ledger"
)

func TestParseReportDecisions(t *testing.T) {
	const head = "## Summary\nx\n## Decisions for the user\n"
	cases := []struct {
		name                  string
		text                  string
		found, none, unparsed bool
		n, skipped            int
		q0                    string
		opts, rec             int
	}{
		{"no section", "## Summary\nx\n## Follow-ups\nNone.\n", false, false, false, 0, 0, "", 0, 0},
		{"None.", head + "None.\n", true, true, false, 0, 0, "", 0, 0},
		{"bold none", head + "**None.**\n## Follow-ups\n", true, true, false, 0, 0, "", 0, 0},
		{"one bullet", head + "- May I delete the old key?\n", true, false, false, 1, 0, "May I delete the old key?", 0, 0},
		{"nested options", head + "- Which key?\n  1. Mint a key - fresh\n  2. **Reuse** the old one\n  Recommend: 2\n- Second?\n", true, false, false, 2, 0, "Which key?", 2, 1},
		{"recommend multi", head + "- Which?\n  1. a\n  2. b\n  3. c\n  My recommendation: ok 1+3\n", true, false, false, 1, 0, "Which?", 3, 2},
		{"carries an id", head + "- Already filed t0123456789\n- New one?\n", true, false, false, 1, 1, "New one?", 0, 0},
		{"only ids", head + "- t0123456789 is filed\n", true, false, false, 0, 1, "", 0, 0},
		{"prose", head + "I think you should look at the key and decide.\n", true, false, true, 0, 0, "", 0, 0},
		{"empty", head, true, false, true, 0, 0, "", 0, 0},
		{"ends at next heading", head + "- A?\n## Follow-ups\n- not a decision\n", true, false, false, 1, 0, "A?", 0, 0},
		{"fenced heading ignored", "```\n## Decisions for the user\n- fake?\n```\n## Summary\nx\n", false, false, false, 0, 0, "", 0, 0},
		{"numbered top level", head + "1. Which key?\n   1. Mint a key\n   2. Reuse it\n   My recommendation: ok 2\n2. Second?\n   1. a\n   2. b\n   My recommendation: ok 1\n", true, false, false, 2, 0, "Which key?", 2, 1},
		// Real reports: research-rolling-rollout, and the tracking probe.
		{"None. then prose", head + "None. All are decided (t8fa20f7215 and the earlier answers).\n", true, true, false, 0, 0, "", 0, 0},
		{"None then sub-heading list", head + "None.\n\n### Answers\n\n1. The probe is read-only.\n2. It files nothing.\n3. Third.\n4. Fourth.\n5. Fifth.\n", true, true, false, 0, 0, "", 0, 0},
		{"sub-heading ends section", head + "- A?\n### Notes\n- not a decision\n", true, false, false, 1, 0, "A?", 0, 0},
		// Real endings that filed false items (t932694fcf5, t81bc3749c5, t3954eae0d0).
		{"bulleted None.", head + "- None.\n", true, true, false, 0, 0, "", 0, 0},
		{"bold bulleted none", head + "- **None.**\n", true, true, false, 0, 0, "", 0, 0},
		{"numbered none", head + "1. None.\n", true, true, false, 0, 0, "", 0, 0},
		{"None needed + prose", head + "None needed. The PR's remaining blocker is the maintainer decision on the RFC's four open questions (callback routing owner, storage ownership) - that is theirs, not the user's. One GPG unlock was needed mid-rebase.\n", true, true, false, 0, 0, "", 0, 0},
		{"No decisions needed", head + "No decisions needed.\n", true, true, false, 0, 0, "", 0, 0},
		{"bold No decisions needed", head + "**No decisions needed**\n", true, true, false, 0, 0, "", 0, 0},
		{"Nothing to decide", head + "Nothing to decide.\n", true, true, false, 0, 0, "", 0, 0},
		{"bullet Nothing to decide", head + "* Nothing to decide\n", true, true, false, 0, 0, "", 0, 0},
		{"none, bullet then real", head + "- None needed: all decided.\n", true, true, false, 0, 0, "", 0, 0},
		{"prose about tests", head + "The old .mjs test files were deleted on main and replaced with TypeScript case files. The PR's OIDC tests need porting after the rebase completes. This is significant work.\n", true, false, true, 0, 0, "", 0, 0},
		{"None of these is not none", head + "None of the options is clearly better, pick one.\n", true, false, true, 0, 0, "", 0, 0},
		{"real bullets after prose-free", head + "- Port the tests?\n- None.\n- Drop them?\n", true, false, false, 2, 0, "Port the tests?", 0, 0},
		{"case and colon", "## decisions for the user:\n- A?\n", true, false, false, 1, 0, "A?", 0, 0},
	}
	for _, c := range cases {
		ds, found, none, unparsed, skipped, _ := parseReportDecisions(c.text)
		if found != c.found || none != c.none || unparsed != c.unparsed || len(ds) != c.n || skipped != c.skipped {
			t.Errorf("%s: found=%v none=%v unparsed=%v n=%d skipped=%d", c.name, found, none, unparsed, len(ds), skipped)
			continue
		}
		if c.n > 0 && (ds[0].Question != c.q0 || len(ds[0].Options) != c.opts || len(ds[0].Rec) != c.rec) {
			t.Errorf("%s: first = %+v", c.name, ds[0])
		}
	}
}

func decisionsServer(t *testing.T) (*Server, ledger.Entry) {
	t.Helper()
	s, _, _ := todoServer(t)
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/x", AgentID: "desk/w9:p1", PaneID: "w9:p1",
		AgentName: "feat-x", Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, e
}

func report(t *testing.T, s *Server, text string) int {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"text": text})
	return do(s, "POST", "/api/report", agentHdr("w9:p1"), string(b)).Code
}

func activeItems(s *Server) []Todo { return s.todos.list("all") }

func TestReportFilesDecisions(t *testing.T) {
	s, e := decisionsServer(t)
	const tail = "## Summary\nx\n## Decisions for the user\n"
	text := tail + "- Which key should the service use?\n  1. Mint a key - fresh, rotates\n  2. Reuse the old key\n  Recommend: 2\n- Delete the old branch?\n- Already asked (t0123456789)\n"
	if c := report(t, s, text); c != http.StatusOK {
		t.Fatalf("report = %d", c)
	}
	// Two decisions are one set: the one with choices keeps them, the open
	// one is answered in words.
	items := activeItems(s)
	if len(items) != 1 || items[0].Set == nil || len(items[0].Set.Decisions) != 2 {
		t.Fatalf("items = %+v", items)
	}
	it := items[0]
	if it.Source != SourceReport || it.CreatedBy != AutoCreator || it.Kind != "decision" ||
		it.Waiting == nil || it.Waiting.ID != "desk/w9:p1" || len(it.Links) != 2 || it.Links[0].Handoff != e.ID || it.Links[0].Label != "Full report" ||
		!strings.Contains(it.Context, "What the report says it did:** x") || !strings.Contains(it.Context, "D2 Delete the old branch?**: answered in words") {
		t.Fatalf("item = %+v", it)
	}
	d1, d2 := it.Set.Decisions[0], it.Set.Decisions[1]
	if d1.Title != "Which key should the service use?" || len(d1.Options) != 2 || d1.Options[0].Label != "Mint a key" || d1.Options[0].Detail != "fresh, rotates" || d1.Recommend != 2 {
		t.Fatalf("D1 = %+v", d1)
	}
	if d2.Title != "Delete the old branch?" || d2.Options == nil || len(d2.Options) != 0 || d2.Recommend != 0 {
		t.Fatalf("D2 = %+v", d2)
	}
	// The same report again files nothing; one more bullet files one item.
	report(t, s, text)
	if n := len(activeItems(s)); n != 1 {
		t.Fatalf("after repeat: %d items", n)
	}
	report(t, s, text+"- A brand new question?\n")
	if items := activeItems(s); len(items) != 2 || items[1].Set != nil || items[1].Question != "A brand new question?" {
		t.Fatalf("after change: %+v", items)
	}
	// Asked already stays deduped after the user closed the set.
	if _, err := s.todos.close(it.ID, TodoDropped, "me", "moot"); err != nil {
		t.Fatal(err)
	}
	report(t, s, text)
	if n := len(activeItems(s)); n != 2 {
		t.Fatalf("after drop and repeat: %d items", n)
	}
}

func TestReportDecisionsNoneFilesNothing(t *testing.T) {
	s, _ := decisionsServer(t)
	for _, text := range []string{"## Summary\nx\n## Decisions for the user\nNone.\n", "## Summary\nx\n"} {
		if c := report(t, s, text); c != http.StatusOK {
			t.Fatalf("report = %d", c)
		}
	}
	if n := len(activeItems(s)); n != 0 {
		t.Fatalf("%d items", n)
	}
}

func TestReportDecisionsCapAndFallback(t *testing.T) {
	s, _ := decisionsServer(t)
	var sb strings.Builder
	sb.WriteString("## Decisions for the user\n")
	for i := 0; i < setMaxDecisions+3; i++ {
		sb.WriteString("- Question number " + strconv.Itoa(i+1) + "?\n")
	}
	report(t, s, sb.String())
	items := activeItems(s)
	if len(items) != 1 || items[0].Set == nil || len(items[0].Set.Decisions) != setMaxDecisions {
		t.Fatalf("want one set of %d: %+v", setMaxDecisions, items)
	}
	if !strings.Contains(items[0].Context, "3 more decisions") {
		t.Fatalf("overflow not mentioned: %q", items[0].Context)
	}
	// A prose-only section files nothing (the finished notice says so).
	s2, e2 := decisionsServer(t)
	prose := "## Summary\nx\n## Decisions for the user\nYou should look at the key and decide.\n"
	report(t, s2, prose)
	if items = activeItems(s2); len(items) != 0 {
		t.Fatalf("prose filed %+v", items)
	}
	if got := callbackText(e2, false); strings.Contains(got, "no numbered") {
		t.Fatalf("notice for an unreported entry: %q", got)
	}
	e2.Status, e2.FinalReport = ledger.Finished, prose
	if got := callbackText(e2, false); !strings.Contains(got, "filed no to-do") {
		t.Fatalf("finished notice lacks the prose line: %q", got)
	}
	// Choices that break the rules (one option) are kept as text, not dropped.
	s3, _ := decisionsServer(t)
	report(t, s3, "## Decisions for the user\n- Pick?\n  1. only one\n  Recommend: 1\n")
	items = activeItems(s3)
	if len(items) != 1 || len(items[0].Options) != 0 || !strings.Contains(items[0].Context, "1. only one") {
		t.Fatalf("bad options = %+v", items)
	}
	// In a set, such a decision is answered in words, its choices as text.
	s4, _ := decisionsServer(t)
	report(t, s4, "## Decisions for the user\n- Pick?\n  1. only one\n  Recommend: 1\n- Other?\n  1. a\n  2. b\n")
	items = activeItems(s4)
	if len(items) != 1 || items[0].Set == nil || len(items[0].Set.Decisions[0].Options) != 0 || !strings.Contains(items[0].Set.Decisions[0].Question, "1. only one") {
		t.Fatalf("set with bad options = %+v", items)
	}
}

// A worker whose handoff is landed or marked ready to remove can report
// again (it was refused as "not a handoff worker"), and its decisions are
// filed.
func TestReportAfterLandedOrMarkedRoute(t *testing.T) {
	for _, st := range []ledger.Status{ledger.Landed, ledger.ReadyToRemove} {
		s, _, _ := coordServer(t)
		e, _ := s.ledger.Add(ledger.Entry{Host: "desk", Branch: "feat/x", AgentID: "desk/w9:p1", PaneID: "w9:p1", AgentName: "feat-x", Status: st, FinalReport: "old", Mark: &ledger.Mark{AgentID: "desk/w9:p1"}})
		if c := report(t, s, "## Summary\nagain\n## Decisions for the user\n- One more?\n"); c != http.StatusOK {
			t.Fatalf("%s: report = %d", st, c)
		}
		g, _ := s.ledger.Get(e.ID)
		if g.Status != ledger.Finished || !strings.Contains(g.FinalReport, "again") || len(s.todos.list("")) != 1 {
			t.Fatalf("%s: entry %+v, items %d", st, g, len(s.todos.list("")))
		}
	}
}

// hubK8sSection paraphrases the section hub-k8s's report filed as a
// fallback: numbered decisions, indented numbered options, a recommendation.
const hubK8sSection = `## Summary
x

## Decisions for the user
1. Recall index refresh after the cutover (step M)?
   1. Give the hub its own archive key and an hourly index container in the pod.
   2. Keep the VM's index job and copy the index over on a schedule.
   3. Accept a stale index at first and decide later.
   My recommendation: ok 1
2. May I run the read-only preparation on the old VM and the rehearsal on another port?
   1. Yes, both.
   2. Preparation only.
   3. Not yet.
   My recommendation: ok 1
3. When should the cutover window be, and what is the rollback deadline?
   1. A quiet slot you name; rollback by copy-back within 4 hours.
   2. Same slot, but a stricter 1-hour deadline.
   My recommendation: ok 1
`

// Three decisions with choices are one decision set, not three loose items.
func TestReportFilesNumberedDecisions(t *testing.T) {
	s, _ := decisionsServer(t)
	report(t, s, hubK8sSection)
	items := activeItems(s)
	if len(items) != 1 || items[0].Set == nil || len(items[0].Set.Decisions) != 3 {
		t.Fatalf("want one set of 3: %+v", items)
	}
	it := items[0]
	if it.Source != SourceReport || it.Waiting == nil || len(it.Links) != 2 || !strings.Contains(it.Question, "3 decisions") {
		t.Fatalf("set item = %+v", it)
	}
	d := it.Set.Decisions[0]
	if d.ID != "D1" || d.Title != "Recall index refresh after the cutover (step M)?" || len(d.Options) != 3 || d.Recommend != 1 {
		t.Fatalf("D1 = %+v", d)
	}
	if !strings.Contains(it.Context, "What the report says it did:** x") || !strings.Contains(it.Context, "D2 May I run") {
		t.Fatalf("context = %q", it.Context)
	}
	// Re-sent, it is not filed again, even after the first is closed.
	report(t, s, hubK8sSection)
	s.todos.close(it.ID, TodoDropped, "me", "moot")
	report(t, s, hubK8sSection)
	if n := len(s.todos.list("all")); n != 1 {
		t.Fatalf("re-sent report filed %d items", n)
	}
}

// Decisions without choices go into the set too (answered in words): never
// loose items next to it. A single decision with choices stays a plain item.
func TestReportSetAlongsideLooseItems(t *testing.T) {
	s, _ := decisionsServer(t)
	report(t, s, "## Decisions for the user\n- Open question with no choices?\n- First pick?\n  1. a\n  2. b\n  Recommend: 1+2\n- Second pick?\n  1. c\n  2. d\n")
	items := activeItems(s)
	if len(items) != 1 || items[0].Set == nil || len(items[0].Set.Decisions) != 3 {
		t.Fatalf("items = %+v", items)
	}
	ds := items[0].Set.Decisions
	if ds[0].Title != "Open question with no choices?" || len(ds[0].Options) != 0 || len(ds[1].Options) != 2 {
		t.Fatalf("decisions = %+v", ds)
	}
	if ds[1].Recommend != 0 {
		t.Fatalf("a combined recommendation is not one suggestion: %+v", ds[1])
	}
	s2, _ := decisionsServer(t)
	report(t, s2, "## Decisions for the user\n- Only pick?\n  1. a\n  2. b\n")
	if items := activeItems(s2); len(items) != 1 || items[0].Set != nil || len(items[0].Options) != 2 {
		t.Fatalf("one decision with choices: %+v", items)
	}
}

func TestReportProseFilesNothing(t *testing.T) {
	s, _ := decisionsServer(t)
	report(t, s, "## Decisions for the user\nFirst thought.\n\nSecond thought.\n  indented\n")
	if items := activeItems(s); len(items) != 0 {
		t.Fatalf("items = %+v", items)
	}
}

// The to-do carries the report's summary and the decision's own text, keeps
// the choices structured only, and a re-sent report with a reworded
// punctuation does not file the question again.
func TestReportDecisionContextAndDedupe(t *testing.T) {
	s, e := decisionsServer(t)
	text := "## Summary\nI moved the cache behind a flag.\nIt is off by default.\n\nMore detail.\n## Decisions for the user\n" +
		"1. Should the flag default to on?\n   The flag costs 3 ms per request when on.\n   1. Yes - faster reads\n   2. No - safer\n   Recommend: 2\n"
	report(t, s, text)
	items := activeItems(s)
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	c := items[0].Context
	for _, want := range []string{"I moved the cache behind a flag. It is off by default.", "The flag costs 3 ms per request when on."} {
		if !strings.Contains(c, want) {
			t.Errorf("context lacks %q: %q", want, c)
		}
	}
	if strings.Contains(c, "More detail") || strings.Contains(c, "1. ") || strings.Contains(c, "recommendation") {
		t.Errorf("context = %q", c)
	}
	if len(items[0].Options) != 2 || items[0].Options[1].Detail != "safer" || items[0].Recommend[0] != 2 || items[0].Links[0].Handoff != e.ID {
		t.Errorf("item = %+v", items[0])
	}
	report(t, s, strings.Replace(text, "default to on?", "default to ON ?", 1))
	if n := len(activeItems(s)); n != 1 {
		t.Fatalf("re-sent report filed %d items", n)
	}
}

// A report that names a Page makes a set whose first link is that Page; a
// Page published by the worker is linked too; "Full report" opens the
// stored report; ids that are not Pages are left out.
func TestReportLinksPagesFirst(t *testing.T) {
	s, e := decisionsServer(t)
	s.pages = newPageStore(t.TempDir())
	named, _, err := s.pages.publish(pageIn{Kind: "md", Title: "Review to-do UX", Body: []byte("# a")}, pageWho{user: true, by: "me"})
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := s.pages.publish(pageIn{Kind: "md", Title: "Worker demo", Body: []byte("# b"), Handoff: e.ID}, pageWho{user: true, by: "me"})
	if err != nil {
		t.Fatal(err)
	}
	text := "## Summary\nMockup at http://hub/p/" + named.ID + " and pg_0000000000 (gone).\n## Decisions for the user\n- First pick?\n  1. a\n  2. b\n- Second pick?\n  1. c\n  2. d\n"
	report(t, s, text)
	items := activeItems(s)
	if len(items) != 1 || items[0].Set == nil {
		t.Fatalf("items = %+v", items)
	}
	l := items[0].Links
	if len(l) != 4 || l[0].Label != "Page: Review to-do UX" || l[0].URL != "/#/pages/"+named.ID ||
		l[1].Label != "Page: Worker demo" || l[1].URL != "/#/pages/"+other.ID ||
		l[2].Label != "Full report" || l[2].Kind != "report" || l[2].Handoff != e.ID ||
		l[3].Label != "Transcript" || l[3].Kind != "transcript" {
		t.Fatalf("links = %+v", l)
	}
	if pg := items[0].Page; pg == nil || pg.ID != named.ID || pg.Version != 1 {
		t.Fatalf("page ref = %+v", pg)
	}
	// A single "from report" item gets the same links.
	s2, e2 := decisionsServer(t)
	s2.pages = s.pages
	report(t, s2, "## Decisions for the user\n- Only question? see "+named.ID+"\n")
	it := activeItems(s2)[0]
	if len(it.Links) < 3 || it.Links[0].Label != "Page: Review to-do UX" || it.Links[len(it.Links)-2].Handoff != e2.ID {
		t.Fatalf("single item links = %+v", it.Links)
	}
	if it.Page == nil || it.Page.ID != named.ID {
		t.Fatalf("single item page ref = %+v", it.Page)
	}
}

// A worker that files a question with `todo add` and also lists it in its
// report leaves one visible item: the report's set. The worker's own item
// (reworded, no handoff link) is dropped with a pointer to it.
func TestReportAbsorbsSelfFiledItems(t *testing.T) {
	s, _ := decisionsServer(t)
	b, _ := json.Marshal(map[string]any{"question": "Should I keep the CSV format for exports?", "kind": "decision"})
	if c := do(s, "POST", "/api/todos", agentHdr("w9:p1"), string(b)).Code; c != http.StatusCreated {
		t.Fatalf("add = %d", c)
	}
	// A question for someone else is not absorbed.
	if _, _, err := s.todos.add(Todo{Question: "Release this?", Kind: "decision", Source: SourceAgent, CreatedByID: "desk/w9:p1", Waiting: &TodoAgent{ID: "desk/w1:p1"}}); err != nil {
		t.Fatal(err)
	}
	report(t, s, "## Decisions for the user\n1. Keep the CSV format?\n   1. yes\n   2. no\n2. Which compression?\n   1. gzip\n   2. zstd\n")
	var open, dropped []Todo
	for _, it := range activeItems(s) {
		if it.active() {
			open = append(open, it)
		} else if it.State == TodoDropped {
			dropped = append(dropped, it)
		}
	}
	if len(open) != 2 || len(dropped) != 1 {
		t.Fatalf("open=%d dropped=%d: %+v", len(open), len(dropped), activeItems(s))
	}
	var set Todo
	for _, it := range open {
		if it.Set != nil {
			set = it
		}
	}
	if set.ID == "" {
		t.Fatalf("no set among %+v", open)
	}
	for _, d := range dropped {
		if d.ClosedBy != "hub" || !strings.Contains(d.DropReason, set.ID) {
			t.Errorf("dropped item %+v", d)
		}
	}
}

// A self-filed item that carries the handoff link is absorbed too.
func TestReportAbsorbsHandoffLinkedItem(t *testing.T) {
	s, e := decisionsServer(t)
	b, _ := json.Marshal(map[string]any{"question": "Totally different words?", "kind": "decision", "links": []map[string]string{{"handoff": e.ID}}})
	do(s, "POST", "/api/todos", agentHdr("w9:p1"), string(b))
	report(t, s, "## Decisions for the user\n- Ship it?\n")
	n := 0
	for _, it := range activeItems(s) {
		if it.active() {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("active = %d: %+v", n, activeItems(s))
	}
}

// "None." and a bullet that names an item id absorb nothing.
func TestReportNoneKeepsSelfFiledItems(t *testing.T) {
	s, _ := decisionsServer(t)
	b, _ := json.Marshal(map[string]any{"question": "Keep CSV?", "kind": "decision"})
	do(s, "POST", "/api/todos", agentHdr("w9:p1"), string(b))
	report(t, s, "## Decisions for the user\nNone.\n")
	if it := activeItems(s)[0]; !it.active() {
		t.Fatalf("dropped on None: %+v", it)
	}
}

// A later report of the same handoff does not re-file a question that was
// answered or dropped, nor one still open; a new question is filed. The same
// holds for a question inside a set.
func TestLaterReportDoesNotRefileAskedQuestions(t *testing.T) {
	s, _ := decisionsServer(t)
	first := "## Decisions for the user\n1. Keep the CSV format?\n   1. yes\n   2. no\n2. Which compression?\n   1. gzip\n   2. zstd\n"
	report(t, s, first)
	items := activeItems(s)
	if len(items) != 1 || items[0].Set == nil {
		t.Fatalf("items = %+v", items)
	}
	if _, err := s.todos.close(items[0].ID, TodoDropped, "user", "answered elsewhere"); err != nil {
		t.Fatal(err)
	}
	report(t, s, first+"3. Ship Friday?\n   1. yes\n   2. no\n")
	items = activeItems(s)
	if len(items) != 2 {
		t.Fatalf("after second report: %+v", items)
	}
	if items[1].Set != nil || !strings.Contains(items[1].Question, "Ship Friday") {
		t.Fatalf("second item = %+v", items[1])
	}
	// The same report again: nothing new.
	report(t, s, first+"3. Ship Friday?\n   1. yes\n   2. no\n")
	if n := len(activeItems(s)); n != 2 {
		t.Fatalf("third report: %d items", n)
	}
}

// A worker that files its questions after its report (the Stop hook's old
// nag, or just habit) gets the report's item back as a duplicate.
func TestSelfFileAfterReportIsDuplicate(t *testing.T) {
	s, _ := decisionsServer(t)
	report(t, s, "## Decisions for the user\n- Should the flag default to on?\n  1. yes\n  2. no\n")
	b, _ := json.Marshal(map[string]any{"question": "Should the flag default to ON?", "kind": "decision"})
	r := do(s, "POST", "/api/todos", agentHdr("w9:p1"), string(b))
	if !strings.Contains(r.Body.String(), `"duplicate":true`) || len(activeItems(s)) != 1 {
		t.Fatalf("%d %s items=%+v", r.Code, r.Body.String(), activeItems(s))
	}
}

// The decisions section of a real report, word for word (its host made generic):
// the worker filed its question itself and listed the choices under it.
// The hub read the two choices as two decisions.
const filedSection = "## Summary\nx\n## Decisions for the user\n\n" +
	"Filed as decision to-do td4619aa56e:\n" +
	"https://hub.example.ts.net/#/todo/td4619aa56e — \"Push the\n" +
	"web-console fixture fix (af4cdecd) to PR #1480?\" (recommendation: push it).\n\n" +
	"1. Push `af4cdecd` — fixes the web console gate and the CI Gate, re-runs all\n" +
	"   checks including E2E/OpenShift\n" +
	"2. Hold — leave the PR as-is for now\n"

// The same choices under a question the worker did not file.
const askedSection = "## Summary\nx\n## Decisions for the user\n\n" +
	"Push the\nweb-console fixture fix (af4cdecd) to PR #1480? (recommendation: push it).\n\n" +
	"1. Push `af4cdecd` — fixes the web console gate and the CI Gate, re-runs all\n" +
	"   checks including E2E/OpenShift\n" +
	"2. Hold — leave the PR as-is for now\n"

func TestParseQuestionThenChoices(t *testing.T) {
	ds, found, none, unparsed, skipped, _ := parseReportDecisions(filedSection)
	if !found || none || unparsed || len(ds) != 0 || skipped != 1 {
		t.Fatalf("filed: found=%v none=%v unparsed=%v skipped=%d ds=%+v", found, none, unparsed, skipped, ds)
	}
	if ids := reportFiledIDs(filedSection); len(ids) != 1 || ids[0] != "td4619aa56e" {
		t.Fatalf("filed ids = %v", ids)
	}

	cases := []struct {
		name, text string
		rec        []int
	}{
		{"recommendation in the question", askedSection, []int{1}},
		{"nested Recommend", askedSection + "   Recommend: 1\n", []int{1}},
		{"Recommend at the margin", askedSection + "Recommend: 2\n", []int{2}},
		{"no recommendation", strings.Replace(askedSection, " (recommendation: push it).", "", 1), nil},
	}
	for _, c := range cases {
		ds, found, none, unparsed, skipped, _ := parseReportDecisions(c.text)
		if !found || none || unparsed || skipped != 0 || len(ds) != 1 {
			t.Errorf("%s: found=%v none=%v unparsed=%v skipped=%d ds=%+v", c.name, found, none, unparsed, skipped, ds)
			continue
		}
		d := ds[0]
		if d.Question != "Push the web-console fixture fix (af4cdecd) to PR #1480?" || len(d.Options) != 2 ||
			d.Options[0].Label != "Push `af4cdecd`" || d.Options[0].Detail != "fixes the web console gate and the CI Gate, re-runs all checks including E2E/OpenShift" ||
			d.Options[1].Label != "Hold" || d.Options[1].Detail != "leave the PR as-is for now" || fmt.Sprint(d.Rec) != fmt.Sprint(c.rec) {
			t.Errorf("%s: %+v", c.name, d)
		}
	}

	// Numbered lines that are not the choices of a question stay decisions.
	keep := []struct {
		name, text string
		n          int
	}{
		{"no question before the list", "## Decisions for the user\nTwo things:\n1. Delete the old branch\n2. Push the fix\n", 2},
		{"numbered questions", "## Decisions for the user\nPlease answer these?\n1. Delete the old branch?\n2. Push the fix?\n", 2},
		{"questions with nested choices", "## Decisions for the user\nWhat now?\n1. Which key?\n   1. Mint\n   2. Reuse\n   Recommend: 2\n2. Which region?\n   1. east\n   2. west\n", 2},
		{"a list that does not start at 1", "## Decisions for the user\nWhich?\n2. a\n3. b\n", 2},
		{"a paragraph naming an id it did not file", "## Decisions for the user\nThe earlier t0123456789 is answered.\n\n- Ship it?\n", 1},
	}
	for _, c := range keep {
		if ds, _, _, _, _, _ := parseReportDecisions(c.text); len(ds) != c.n {
			t.Errorf("%s: %d decisions: %+v", c.name, len(ds), ds)
		}
	}
}

// A question followed by its choices files one item with those choices.
func TestReportQuestionThenChoicesFilesOneItem(t *testing.T) {
	s, _ := decisionsServer(t)
	report(t, s, askedSection)
	items := activeItems(s)
	if len(items) != 1 || items[0].Set != nil {
		t.Fatalf("items = %+v", items)
	}
	it := items[0]
	if it.Question != "Push the web-console fixture fix (af4cdecd) to PR #1480?" || len(it.Options) != 2 || it.Options[1].Label != "Hold" || fmt.Sprint(it.Recommend) != "[1]" {
		t.Fatalf("item = %+v", it)
	}
}

// A section that says the worker filed its question files nothing, keeps
// the worker's item open, and links that item to the report.
func TestReportFiledItemIsLinkedNotRefiled(t *testing.T) {
	s, e := decisionsServer(t)
	b, _ := json.Marshal(map[string]any{"question": "Push the web-console fixture fix (af4cdecd) to PR #1480?", "kind": "decision",
		"options": []map[string]string{{"label": "Push"}, {"label": "Hold"}}, "recommend": []int{1}})
	w := do(s, "POST", "/api/todos", agentHdr("w9:p1"), string(b))
	if w.Code != http.StatusCreated {
		t.Fatalf("add = %d %s", w.Code, w.Body)
	}
	var resp struct{ Todo Todo }
	json.Unmarshal(w.Body.Bytes(), &resp)
	own := resp.Todo
	if own.ID == "" {
		t.Fatalf("add = %s", w.Body)
	}
	text := strings.ReplaceAll(filedSection, "td4619aa56e", own.ID)
	report(t, s, text)
	items := activeItems(s)
	if len(items) != 1 || items[0].ID != own.ID || !items[0].active() || !linksHandoff(items[0], e.ID) {
		t.Fatalf("items = %+v", items)
	}
	// Re-sent, the links are not added twice.
	n := len(items[0].Links)
	report(t, s, text+"\n")
	if got, _ := s.todos.get(own.ID); len(got.Links) != n {
		t.Fatalf("links %d then %d", n, len(got.Links))
	}
	e.FinalReport, e.Status = text, ledger.Finished
	if c := callbackText(e, false); !strings.Contains(c, "already filed "+own.ID) {
		t.Fatalf("notice = %q", c)
	}
}

// A report longer than the stored cap still files its decisions, and the
// stored text keeps its last section: the cut is in the middle.
func TestLongReportKeepsDecisions(t *testing.T) {
	s, e := decisionsServer(t)
	text := "## Summary\nlong\n## Changes\n" + strings.Repeat("- a change line that goes on and on\n", 22000/36) +
		"## Decisions for the user\n- Ship the long change?\n  1. Ship\n  2. Hold\n  Recommend: 1\n"
	if len(text) < 22000 || len(text) <= ledger.MaxReport {
		t.Fatalf("fixture is %d bytes", len(text))
	}
	if c := report(t, s, text); c != http.StatusOK {
		t.Fatalf("report = %d", c)
	}
	if items := activeItems(s); len(items) != 1 || items[0].Question != "Ship the long change?" {
		t.Fatalf("items = %+v", items)
	}
	g, _ := s.ledger.Get(e.ID)
	if len(g.FinalReport) > ledger.MaxReport || !strings.HasPrefix(g.FinalReport, "## Summary\nlong\n") ||
		!strings.HasSuffix(g.FinalReport, "## Decisions for the user\n- Ship the long change?\n  1. Ship\n  2. Hold\n  Recommend: 1\n") ||
		!strings.Contains(g.FinalReport, "[… cut]") {
		t.Fatalf("stored report (%d bytes) ends %q", len(g.FinalReport), g.FinalReport[max(0, len(g.FinalReport)-200):])
	}
}
