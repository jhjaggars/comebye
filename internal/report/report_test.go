package report

import (
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/report/reporttest"
)

// Check reports how d differs from the table's case c; "" when it agrees.
func check(c reporttest.Case, d DecisionSection) string {
	ids := 0
	for _, it := range d.Items {
		if len(it.ItemIDs) > 0 {
			ids++
		}
	}
	if d.Found != c.Found || d.None != c.None || d.Unparsed != c.Unparsed || len(d.Items) != c.N || ids != c.IDs || len(d.FiledIDs) != c.Filed || d.Asks() != c.Asks {
		return "found/none/unparsed/n/ids/filed/asks"
	}
	if c.N > 0 && (d.Items[0].Question != c.Q0 || len(d.Items[0].Options) != c.Opts || len(d.Items[0].Rec) != c.Rec) {
		return "first decision"
	}
	return ""
}

func TestSharedTable(t *testing.T) {
	for _, c := range reporttest.Cases {
		d := Decisions(c.Text)
		if why := check(c, d); why != "" {
			t.Errorf("%s: %s: %+v", c.Name, why, d)
		}
	}
}

func TestParseSections(t *testing.T) {
	text := "# Report\n## Summary\nDid it.\n\nMore.\n## Verification\n### Verified live\na\n### Unit tests only\nb\n```\n## Changes\n```\n## Follow-ups\nNone.\n"
	r := Parse(text)
	var top []string
	for _, s := range r.Top() {
		top = append(top, s.Name)
	}
	if strings.Join(top, ",") != "Summary,Verification,Follow-ups" {
		t.Fatalf("top = %v", top)
	}
	v, _ := r.Find(Verification)
	if !strings.Contains(v.Body(), "Verified live") || !strings.Contains(v.Body(), "## Changes") {
		t.Fatalf("verification = %q", v.Body())
	}
	if got := SummaryText(text, 0); got != "Did it." {
		t.Fatalf("summary = %q", got)
	}
	if got := SummaryText("### summary:\n"+strings.Repeat("word ", 50), 10); got != "word word …" {
		t.Fatalf("cut summary = %q", got)
	}
	if !HasHeadings("### Changes\nx") || HasHeadings("## Notes\nx") || HasHeadings("```\n## Summary\n```") {
		t.Fatal("HasHeadings")
	}
}

func TestProblems(t *testing.T) {
	good := "## Summary\nx\n## Changes\nx\n## Verification\n### Verified live\na\n### Unit tests only\nb\n### Not verified\nnone\n## Follow-ups\nNone.\n## Decisions for the user\nNone.\n"
	if p := Problems(good); len(p) != 0 {
		t.Fatalf("good report: %v", p)
	}
	p := Problems(strings.ReplaceAll(good, "## ", "### ") + "")
	if len(p) != 1 || !strings.Contains(p[0], "with ##") {
		t.Fatalf("level 3: %v", p)
	}
	p = Problems("## Summary\n## Verification\nVerified live: x\n## Decisions for the user\nYou decide.\n")
	if len(p) != 3 || !strings.Contains(p[0], "missing ## Changes, ## Follow-ups") || !strings.Contains(p[1], "Unit tests only, Not verified") || !strings.Contains(p[2], "no numbered or bulleted") {
		t.Fatalf("bad report: %v", p)
	}
}

func TestProblemsFromTheCLI(t *testing.T) {
	if p := Problems("## Summary\n## Changes\n## Verification\nVerified live: x\n## Follow-ups\nVerified live, Unit tests only, Not verified\n## Decisions for the user\nNone.\n"); len(p) != 1 ||
		!strings.Contains(p[0], "Unit tests only, Not verified") {
		t.Fatalf("groups outside Verification count: %v", p)
	}
	if p := Problems("## summary\n## changes\n##  Verification\n**Verified live** a\n**Unit tests only** b\n**Not verified** c\n## Follow-ups\n## Decisions for the user\n"); len(p) != 0 {
		t.Fatalf("problems = %v", p)
	}
}

func FuzzDecisions(f *testing.F) {
	for _, c := range reporttest.Cases {
		f.Add(c.Text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		d := Decisions(text)
		Problems(text)
		SummaryText(text, 100)
		Parse(text).Top()
		if !d.Found && (d.None || d.Unparsed || len(d.Items) > 0 || d.Raw != "") {
			t.Fatalf("not found but %+v", d)
		}
		if d.None && (len(d.Items) > 0 || d.Unparsed) {
			t.Fatalf("none with items: %+v", d)
		}
		if len(d.Items) > 0 && !d.Asks() {
			t.Fatalf("items but does not ask: %+v", d)
		}
		for _, it := range d.Items {
			if strings.TrimSpace(it.Question) == "" {
				t.Fatalf("empty question: %+v", d)
			}
		}
	})
}

// Refusals is the part of Problems that stops a report: a section missing,
// or a decisions section the hub cannot read. A heading at another level
// and the Verification groups stay warnings. A landing report needs no
// decisions section: the land prompt does not ask for one.
func TestRefusals(t *testing.T) {
	const good = "## Summary\nok\n## Changes\n- a\n## Verification\n- ran it\n## Follow-ups\nNone.\n## Decisions for the user\nNone.\n"
	const landing = "## Summary\nlanded\n## Changes\n- abc123\n## Verification\nVerified live: CI green\n## Follow-ups\nNone.\n"
	for _, c := range []struct {
		name, text string
		landing    bool
		want       string // a fragment of the one refusal; "" for none
	}{
		{"good", good, false, ""},
		{"good, groups missing (a warning)", good, false, ""},
		{"### headings (a warning)", strings.ReplaceAll(good, "## ", "### "), false, ""},
		{"missing sections", "## Summary\ndone\n", false, "missing ## Changes, ## Verification, ## Follow-ups, ## Decisions for the user"},
		{"prose decisions", strings.Replace(good, "Decisions for the user\nNone.", "Decisions for the user\nI think we should probably keep the old key.", 1), false, "Decisions for the user has no numbered or bulleted decision"},
		{"landing without decisions", landing, true, ""},
		{"landing report as a new round", landing, false, "missing ## Decisions for the user"},
		{"landing missing a section", "## Summary\nlanded\n", true, "missing ## Changes, ## Verification, ## Follow-ups"},
		{"landing with prose decisions", landing + "## Decisions for the user\nmaybe later\n", true, "no numbered or bulleted decision"},
	} {
		got := Refusals(c.text, c.landing)
		if c.want == "" {
			if len(got) != 0 {
				t.Errorf("%s: refused: %q", c.name, got)
			}
			continue
		}
		if len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if c.landing && strings.Contains(got[0], DecisionsFor) && strings.HasPrefix(got[0], "missing") {
			t.Errorf("%s: a landing report was asked for a decisions section: %q", c.name, got)
		}
	}
	msg := RefusalMessage([]string{"missing ## Changes"})
	for _, want := range []string{"was not recorded", "missing ## Changes", "comebye report -", "comebye report --as-is -"} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal message lacks %q: %s", want, msg)
		}
	}
}
