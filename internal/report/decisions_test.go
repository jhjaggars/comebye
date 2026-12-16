package report

import (
	"fmt"
	"strings"
	"testing"
)

// The decisions section of a real report, word for word (its host made generic):
// the worker filed its question itself and listed the choices under it.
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
	d := Decisions(filedSection)
	if !d.Found || d.None || d.Unparsed || len(d.Items) != 0 || len(d.FiledIDs) != 1 || d.FiledIDs[0] != "td4619aa56e" {
		t.Fatalf("filed: %+v", d)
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
		sec := Decisions(c.text)
		if !sec.Found || sec.None || sec.Unparsed || len(sec.Items) != 1 {
			t.Errorf("%s: %+v", c.name, sec)
			continue
		}
		d := sec.Items[0]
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
		if ds := Decisions(c.text).Items; len(ds) != c.n {
			t.Errorf("%s: %d decisions: %+v", c.name, len(ds), ds)
		}
	}
}

func TestLooksLikeProgress(t *testing.T) {
	for text, want := range map[string]bool{
		"The uitest run is still going; I'll report when it finishes.": true,
		"Waiting for the background monitor to finish.":                true,
		"## Summary\nstill running things\n## Verification\nok":        false,
		"### Summary\nstill running":                                   false,
		"Done. The fix is pushed.":                                     false,
		"":                                                             false,
		"a\nb\nc\nd\ne is still running":                               false,
	} {
		if got := LooksLikeProgress(text); got != want {
			t.Errorf("LooksLikeProgress(%q) = %v", text, got)
		}
	}
}
