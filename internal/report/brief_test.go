package report

import "testing"

func TestBriefTask(t *testing.T) {
	for _, c := range []struct{ name, in, title, intent string }{
		{"both", "# Fix the sorter\n\n## Your task\nDo it.\n\n## Intent\nKeep the list stable.\nTwo lines.\n\n## Done when\nTests pass.\n",
			"Fix the sorter", "Keep the list stable.\nTwo lines."},
		{"intent last", "# T\n## Intent\n  The end.  \n", "T", "The end."},
		{"a deeper heading stays in", "# T\n## Intent\nA\n### Note\nB\n# Next\nC", "T", "A\n### Note\nB"},
		{"no title", "## Intent\nX\n", "", "X"},
		{"neither", "just words\n", "", ""},
		{"## is not a title", "## Your task\nY\n", "", ""},
	} {
		title, intent := BriefTask(c.in)
		if title != c.title || intent != c.intent {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", c.name, title, intent, c.title, c.intent)
		}
	}
}

func TestHasBriefHeadings(t *testing.T) {
	for in, want := range map[string]bool{
		"# T\n\n## Your task\nX":   true,
		"text\n## Intent\nX":       true,
		"  ## Your task\nX":        true,
		"## Intent first\nX":       false,
		"# T\n### Your task\nX":    false,
		"no headings at all":       false,
		"# T\n## Summary\nnothing": false,
	} {
		if got := HasBriefHeadings(in); got != want {
			t.Errorf("HasBriefHeadings(%q) = %v, want %v", in, got, want)
		}
	}
}
