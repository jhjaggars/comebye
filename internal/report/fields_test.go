package report

import (
	"strings"
	"testing"
)

const fullRisk = `"risk": {
 "undo": {"level": "low", "why": "revert the commit"},
 "blast_radius": {"level": "Medium", "why": "the report route"},
 "new_dependencies": {"level": "low", "why": "none"},
 "production": {"level": "low", "why": "not deployed by this"},
 "sensitive_data": {"level": "low", "why": "  no   secrets "}}`

func TestParseFields(t *testing.T) {
	f, err := ParseFields([]byte(`{"decisions": [{"id": "D1", "title": "Land it?"}], ` + fullRisk + `}`))
	if err != nil {
		t.Fatal(err)
	}
	if !f.HasDecisions() || f.Risk.BlastRadius.Level != "medium" || f.Risk.SensitiveData.Why != "no secrets" {
		t.Fatalf("fields = %+v %+v", f, f.Risk)
	}
	// Only a risk part: the Markdown section is read for decisions.
	f, err = ParseFields([]byte(`{` + fullRisk + `}`))
	if err != nil || f.HasDecisions() {
		t.Fatalf("risk only = %+v %v", f, err)
	}
	// "decisions": [] says there are none, and still wins.
	f, err = ParseFields([]byte(`{"decisions": []}`))
	if err != nil || !f.HasDecisions() {
		t.Fatalf("empty decisions = %+v %v", f, err)
	}
	for _, c := range []struct{ in, want string }{
		{`not json`, "not a JSON object"},
		{`{"decision": []}`, "unknown field"},
		{`{"decisions": {"id": "D1"}}`, "must be a list"},
		{`{}`, "neither"},
		{`{"risk": {"undo": {"level": "low", "why": "x"}}}`, "lacks blast_radius, new_dependencies, production, sensitive_data"},
		{strings.Replace(`{`+fullRisk+`}`, `"Medium"`, `"tiny"`, 1), "blast_radius: level is one of low, medium, high"},
		{strings.Replace(`{`+fullRisk+`}`, `"revert the commit"`, `" "`, 1), "undo: say in one line why"},
		{`{"decisions": []} {}`, "more than one"},
	} {
		if _, err := ParseFields([]byte(c.in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.in, err, c.want)
		}
	}
}

// With the decisions sent as fields, the text's decisions section is
// neither required nor read: it only refers to them.
func TestRefusalsWithFieldDecisions(t *testing.T) {
	const noDec = "## Summary\nx\n## Changes\nx\n## Verification\nVerified live: x\n## Follow-ups\nNone.\n"
	if p := Refusals(noDec, false); len(p) != 1 {
		t.Fatalf("plain = %v", p)
	}
	if p := RefusalsWith(noDec, false, true); p != nil {
		t.Fatalf("fields, no section = %v", p)
	}
	prose := noDec + "## Decisions for the user\nSent as fields: one question, whether to land.\n"
	if p := RefusalsWith(prose, false, true); p != nil {
		t.Fatalf("fields, prose section = %v", p)
	}
	if p := RefusalsWith(prose, false, false); len(p) != 1 {
		t.Fatalf("no fields, prose section = %v", p)
	}
}
