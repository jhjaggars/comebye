package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	reportpkg "github.com/jhjaggars/comebye/internal/report"
)

const checkedGood = "## Summary\nok\n## Changes\n- a\n## Verification\nVerified live: ran it\n## Follow-ups\nNone.\n## Decisions for the user\nNone.\n"

func postReport(t *testing.T, s *Server, pane string, body map[string]any) (int, map[string]any) {
	t.Helper()
	b, _ := json.Marshal(body)
	w := do(s, "POST", "/api/report", agentHdr(pane), string(b))
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// With "check": true the hub refuses a report with a section missing or a
// decisions section it cannot read, with the fix and the override in the
// message, and records nothing: the handoff stays running.
func TestReportCheckRefuses(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"missing sections", "## Summary\ndone\n", "missing ## Changes, ## Verification, ## Follow-ups, ## Decisions for the user"},
		{"unreadable decisions", strings.Replace(checkedGood, "Decisions for the user\nNone.", "Decisions for the user\nI would keep the old key, probably.", 1), "no numbered or bulleted decision"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, e := decisionsServer(t)
			code, out := postReport(t, s, "w9:p1", map[string]any{"text": c.text, "check": true})
			msg, _ := out["message"].(string)
			if code != http.StatusUnprocessableEntity || out["code"] != "report_refused" || !strings.Contains(msg, c.want) || !strings.Contains(msg, "comebye report --as-is -") {
				t.Fatalf("refusal = %d %v", code, out)
			}
			if probs, _ := out["problems"].([]any); len(probs) != 1 {
				t.Fatalf("problems = %v", out["problems"])
			}
			g, _ := s.ledger.Get(e.ID)
			if g.Status != ledger.Running || g.FinalReport != "" || g.Callback != nil || len(activeItems(s)) != 0 {
				t.Fatalf("a refused report was recorded: %+v", g)
			}
			// The corrected report finishes it.
			if code, out := postReport(t, s, "w9:p1", map[string]any{"text": checkedGood, "check": true}); code != 200 {
				t.Fatalf("corrected = %d %v", code, out)
			}
			if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Finished || g.ReportAsIs {
				t.Fatalf("corrected entry = %+v", g)
			}
		})
	}
}

// --as-is always goes through, and the requester's notice says so; a later
// checked report clears the mark.
func TestReportAsIsIsRecorded(t *testing.T) {
	s, fh, _ := coordServer(t)
	e, _ := s.ledger.Add(ledger.Entry{Host: "desk", RepoName: "proj", Branch: "feat/x", AgentID: "desk/w9:p1", PaneID: "w9:p1",
		AgentName: "feat-x", Status: ledger.Running, ReplyTo: &ledger.Ref{AgentID: "desk/w1:p1", Name: "coordinator"}})
	if code, out := postReport(t, s, "w9:p1", map[string]any{"text": "all done, see the branch", "as_is": true}); code != 200 {
		t.Fatalf("as is = %d %v", code, out)
	}
	g, _ := s.ledger.Get(e.ID)
	if g.Status != ledger.Finished || g.FinalReport != "all done, see the branch" || !g.ReportAsIs {
		t.Fatalf("entry = %+v", g)
	}
	s.deliverCallbacks([]herdr.AgentInfo{cbAgent("w1:p1", "coordinator", herdr.StatusIdle)})
	waitFor(t, func() bool { g, _ := s.ledger.Get(e.ID); return g.Callback.State == ledger.CallbackDelivered })
	if text, _ := fh.call("agent.prompt").Params["text"].(string); !strings.Contains(text, "sent as is: read it yourself") || strings.Contains(text, "all done") {
		t.Fatalf("notice = %q", text)
	}
	// "as_is" wins over "check".
	if code, _ := postReport(t, s, "w9:p1", map[string]any{"text": "still no format", "as_is": true, "check": true}); code != 200 {
		t.Fatalf("as is with check = %d", code)
	}
	if code, _ := postReport(t, s, "w9:p1", map[string]any{"text": checkedGood, "check": true}); code != 200 {
		t.Fatal("checked")
	}
	if g, _ := s.ledger.Get(e.ID); g.ReportAsIs || strings.Contains(callbackText(g, false), "sent as is") {
		t.Fatalf("a checked report kept the as-is mark: %+v", g)
	}
}

// A request without "check" (an older client) is recorded as today.
func TestReportWithoutCheckIsRecorded(t *testing.T) {
	s, e := decisionsServer(t)
	if code, out := postReport(t, s, "w9:p1", map[string]any{"text": "## Summary\ndone\n"}); code != 200 {
		t.Fatalf("unchecked = %d %v", code, out)
	}
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Finished || g.ReportAsIs {
		t.Fatalf("entry = %+v", g)
	}
}

// report_check: off in the hub's settings turns the hub's check off.
func TestReportCheckSettingOff(t *testing.T) {
	s, e := decisionsServer(t)
	if _, err := s.settings.put(hostSettings{ReportCheck: "off"}, nil, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if code, out := postReport(t, s, "w9:p1", map[string]any{"text": "## Summary\ndone\n", "check": true}); code != 200 {
		t.Fatalf("check off = %d %v", code, out)
	}
	if g, _ := s.ledger.Get(e.ID); g.Status != ledger.Finished {
		t.Fatalf("entry = %+v", g)
	}
	if b, _ := json.Marshal(s.settingsView()); !strings.Contains(string(b), `"report_check":"off"`) {
		t.Fatal("the setting is not shown")
	}
}

// A landing report needs no decisions section: the land prompt asks for
// none. Its other sections are still checked.
func TestReportCheckLandingReport(t *testing.T) {
	s, _, e, _ := landingFix(t)
	told(s, e.ID)
	if code, _ := land(t, s, `{"agent_id":"desk/w2:p1","note":"ok"}`); code != 200 {
		t.Fatal("land")
	}
	landingReport := "## Summary\nlanded\n## Changes\n- abc123\n## Verification\nVerified live: CI green\n## Follow-ups\nNone.\n"
	if code, out := postReport(t, s, "w2:p1", map[string]any{"text": "## Summary\nlanded\n", "check": true}); code != http.StatusUnprocessableEntity || strings.Contains(out["message"].(string), "Decisions") {
		t.Fatalf("bad landing report = %d %v", code, out)
	}
	if code, out := postReport(t, s, "w2:p1", map[string]any{"text": landingReport, "check": true}); code != 200 {
		t.Fatalf("landing report = %d %v", code, out)
	}
}

// The handoff template's own example of the format passes the check.
func TestHandoffTemplateExamplePasses(t *testing.T) {
	i := strings.Index(defaultHandoffTemplate, "\n## Summary\n")
	if i < 0 {
		t.Fatal("the template has no report example")
	}
	if probs := reportpkg.Refusals(defaultHandoffTemplate[i:], false); len(probs) != 0 {
		t.Fatalf("the template's example is refused: %q", probs)
	}
}
