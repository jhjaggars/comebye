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
