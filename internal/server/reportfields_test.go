package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/todo"
)

// The decisions of a report as fields (`comebye report --fields FILE`)
// and as Markdown, and the risk part beside them.

const fieldsText = "## Summary\nx\n## Changes\n- a\n## Verification\nVerified live: ran it\nUnit tests only: none\nNot verified: none\n## Follow-ups\nNone.\n"

const fieldsRisk = `{"undo": {"level": "low", "why": "revert the two commits"},
 "blast_radius": {"level": "medium", "why": "every report goes through it"},
 "new_dependencies": {"level": "low", "why": "none"},
 "production": {"level": "low", "why": "nothing deploys until landed"},
 "sensitive_data": {"level": "low", "why": "no secrets touched"}}`

func reportFields(t *testing.T, s *Server, text, fields string) (int, map[string]any) {
	t.Helper()
	body := map[string]any{"text": text, "check": true}
	if fields != "" {
		body["fields"] = json.RawMessage(fields)
	}
	return postReport(t, s, "w9:p1", body)
}

// card is what the user sees of an item: everything but its id, times and
// the handoff-specific keys and links.
func card(it todo.Todo) todo.Todo {
	it.ID, it.AutoKey, it.Links = "", "", nil
	it.CreatedAt, it.UpdatedAt = time.Time{}, time.Time{}
	if it.ProposedBy != nil {
		p := *it.ProposedBy
		p.Handoff = ""
		it.ProposedBy = &p
	}
	if it.Risk != nil {
		r := *it.Risk
		r.Handoff = ""
		it.Risk = &r
	}
	return it
}

// Both forms of the same decisions file the same card: one decision as a
// plain item, two as one set.
func TestReportFieldsFileTheSameCard(t *testing.T) {
	for _, c := range []struct{ name, md, fields string }{
		{"one decision",
			"1. Land slice P4: decisions as fields?\n   1. Land it - push to main\n   2. Hold it\n   Recommend: 1\n",
			`[{"id": "D1", "title": "Land slice P4: decisions as fields?", "options": [{"label": "Land it", "detail": "push to main"}, {"label": "Hold it"}], "recommend": 1}]`},
		{"two decisions",
			"1. Which key should the service use?\n   1. Mint a key - fresh, rotates\n   2. Reuse the old key\n   Recommend: 2\n2. Delete the old branch?\n",
			`[{"id": "D1", "title": "Which key should the service use?", "options": [{"label": "Mint a key", "detail": "fresh, rotates"}, {"label": "Reuse the old key"}], "recommend": 2},
			  {"id": "D2", "title": "Delete the old branch?", "options": []}]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			s1, _ := decisionsServer(t)
			if code, out := reportFields(t, s1, fieldsText+"## Decisions for the user\n"+c.md, ""); code != 200 {
				t.Fatalf("markdown = %d %v", code, out)
			}
			s2, _ := decisionsServer(t)
			if code, out := reportFields(t, s2, fieldsText+"## Decisions for the user\nSent as fields.\n", `{"decisions": `+c.fields+`}`); code != 200 {
				t.Fatalf("fields = %d %v", code, out)
			}
			a, b := activeItems(s1), activeItems(s2)
			if len(a) != 1 || len(b) != 1 {
				t.Fatalf("items: markdown %d, fields %d", len(a), len(b))
			}
			ja, _ := json.MarshalIndent(card(a[0]), "", " ")
			jb, _ := json.MarshalIndent(card(b[0]), "", " ")
			if string(ja) != string(jb) {
				t.Fatalf("cards differ:\nmarkdown %s\nfields %s", ja, jb)
			}
		})
	}
}

// Fields win when both are sent: the Markdown section's decisions are not
// filed. "decisions": [] files nothing at all.
func TestReportFieldsWin(t *testing.T) {
	s, e := decisionsServer(t)
	md := fieldsText + "## Decisions for the user\n1. Keep the CSV format?\n   1. Yes\n   2. No\n"
	if code, out := reportFields(t, s, md, `{"decisions": [{"id": "D1", "title": "Ship the JSON format?", "options": [{"label": "Ship"}, {"label": "Wait"}]}]}`); code != 200 {
		t.Fatalf("report = %d %v", code, out)
	}
	items := activeItems(s)
	if len(items) != 1 || items[0].Question != "Ship the JSON format?" {
		t.Fatalf("items = %+v", items)
	}
	if g, _ := s.ledger.Get(e.ID); g.ReportFields == nil || !g.ReportFields.HasDecisions() {
		t.Fatalf("entry fields = %+v", g.ReportFields)
	}

	s, _ = decisionsServer(t)
	if code, out := reportFields(t, s, md, `{"decisions": []}`); code != 200 {
		t.Fatalf("empty = %d %v", code, out)
	}
	if items := activeItems(s); len(items) != 0 {
		t.Fatalf("decisions [] filed %+v", items)
	}
}

// A bad file is refused, and nothing is recorded: the handoff stays running
// and nothing is filed.
func TestReportFieldsBadIsRefused(t *testing.T) {
	md := fieldsText + "## Decisions for the user\nNone.\n"
	for _, c := range []struct{ name, fields, want string }{
		{"one option", `{"decisions": [{"id": "D1", "title": "Ship?", "options": [{"label": "Ship"}]}]}`, "options"},
		{"no title", `{"decisions": [{"id": "D1", "options": []}]}`, "no title"},
		{"unknown decision key", `{"decisions": [{"id": "D1", "title": "Ship?", "colour": "red"}]}`, "colour"},
		{"recommend out of range", `{"decisions": [{"id": "D1", "title": "Ship?", "options": [{"label": "a"}, {"label": "b"}], "recommend": 3}]}`, "recommend 3"},
		{"bad level", `{"risk": ` + strings.Replace(fieldsRisk, `"medium"`, `"huge"`, 1) + `}`, "blast_radius"},
		{"risk part short", `{"risk": {"undo": {"level": "low", "why": "x"}}}`, "lacks"},
		{"not an object", `[1, 2]`, "not a JSON object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, e := decisionsServer(t)
			code, out := reportFields(t, s, md, c.fields)
			msg, _ := out["message"].(string)
			if code != http.StatusUnprocessableEntity || out["code"] != "bad_fields" || !strings.Contains(msg, c.want) {
				t.Fatalf("refusal = %d %v", code, out)
			}
			g, _ := s.ledger.Get(e.ID)
			if g.Status != ledger.Running || g.FinalReport != "" || g.ReportFields != nil || g.Callback != nil || len(activeItems(s)) != 0 {
				t.Fatalf("a refused report was recorded: %+v", g)
			}
		})
	}
}

// With the decisions as fields the text needs no decisions section, and
// the requester's notice does not call its prose unreadable.
func TestReportFieldsTextOnlyRefers(t *testing.T) {
	s, fh, _ := coordServer(t)
	e, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/x", AgentID: "desk/w9:p1", PaneID: "w9:p1",
		AgentName: "feat-x", Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}})
	prose := fieldsText + "## Decisions for the user\nSent as fields: whether to land.\n"
	if code, out := reportFields(t, s, prose, `{"decisions": [{"id": "D1", "title": "Land it?", "options": [{"label": "Land it"}, {"label": "Hold it"}]}]}`); code != 200 {
		t.Fatalf("report = %d %v", code, out)
	}
	s.deliverCallbacks([]herdr.AgentInfo{cbAgent("w1:p1", "coordinator", herdr.StatusIdle)})
	waitFor(t, func() bool { g, _ := s.ledger.Get(e.ID); return g.Callback.State == ledger.CallbackDelivered })
	if text, _ := fh.call("agent.prompt").Params["text"].(string); strings.Contains(text, "prose with no numbered") {
		t.Fatalf("notice = %q", text)
	}
	// Without fields, the same prose is refused.
	s2, _ := decisionsServer(t)
	if code, _ := reportFields(t, s2, prose, ""); code != http.StatusUnprocessableEntity {
		t.Fatalf("prose without fields = %d", code)
	}
}

// The question that asks the user to land carries the worker's risk view,
// and the handoff for the hub's own counts. A report with no risk part
// carries no levels: the app says "risk not stated", never "low". A
// question that lands nothing carries none of it.
func TestReportRiskOnLandQuestion(t *testing.T) {
	land := "## Decisions for the user\n1. Land slice P4: decisions as fields?\n   1. Land it - push to main\n   2. Hold it\n   Recommend: 1\n"
	s, e := decisionsServer(t)
	if code, out := reportFields(t, s, fieldsText+land, `{"risk": `+fieldsRisk+`}`); code != 200 {
		t.Fatalf("report = %d %v", code, out)
	}
	items := activeItems(s)
	if len(items) != 1 || items[0].Risk == nil || items[0].Risk.Handoff != e.ID || items[0].Risk.Stated == nil ||
		items[0].Risk.Stated.BlastRadius.Level != "medium" || items[0].Risk.Stated.Undo.Why != "revert the two commits" {
		t.Fatalf("items = %+v", items)
	}

	// No risk part: the land question says so (no levels).
	s, e = decisionsServer(t)
	if code, out := reportFields(t, s, fieldsText+land, ""); code != 200 {
		t.Fatalf("report = %d %v", code, out)
	}
	items = activeItems(s)
	if len(items) != 1 || items[0].Risk == nil || items[0].Risk.Handoff != e.ID || items[0].Risk.Stated != nil {
		t.Fatalf("no risk part: %+v", items[0].Risk)
	}

	// An option marked lands makes a set a land question too.
	s, _ = decisionsServer(t)
	if code, out := reportFields(t, s, fieldsText, `{"decisions": [
		{"id": "D1", "title": "Which name?", "options": [{"label": "a"}, {"label": "b"}]},
		{"id": "D2", "title": "Go ahead with P4?", "options": [{"label": "Yes", "lands": ["P4"]}, {"label": "No"}]}], "risk": `+fieldsRisk+`}`); code != 200 {
		t.Fatalf("set report = %d %v", code, out)
	}
	if items := activeItems(s); len(items) != 1 || items[0].Set == nil || items[0].Risk == nil || items[0].Risk.Stated == nil ||
		items[0].Set.Decisions[1].Options[0].Lands[0] != "P4" {
		t.Fatalf("set = %+v", items)
	}

	// A question that lands nothing.
	s, _ = decisionsServer(t)
	if code, out := reportFields(t, s, fieldsText+"## Decisions for the user\n1. Which key should the service use?\n   1. Mint\n   2. Reuse\n", `{"risk": `+fieldsRisk+`}`); code != 200 {
		t.Fatalf("report = %d %v", code, out)
	}
	if items := activeItems(s); len(items) != 1 || items[0].Risk != nil {
		t.Fatalf("not a land question: %+v", items[0].Risk)
	}
}
