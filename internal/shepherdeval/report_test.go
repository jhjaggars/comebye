package shepherdeval

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/standin"
)

func run(model, rules string, passed bool, tok int) RunScore {
	s := RunScore{Case: "c1", Model: model, Run: "run-1", Status: Scored, Passed: passed, RulesSHA256: rules, Commit: "abc",
		Tokens: Tokens{Input: tok, Output: tok / 10, Total: tok + tok/10, Turns: 3}, Behaviours: []string{"b1"}}
	v := Pass
	if !passed {
		v = Fail
	}
	s.Rules = []RuleResult{{ID: "r1", Behaviour: "b1", Verdict: v}}
	if model == "claude-sonnet" {
		s.ActualModel = "claude-sonnet-5-5" // $2 in, $10 out per million
	}
	return s
}

func TestReportArithmetic(t *testing.T) {
	broken := run("claude-sonnet", "h1", false, 1_000_000)
	broken.Rules = []RuleResult{{ID: "never-x", Behaviour: "b1", Verdict: Broken, Detail: "ran it"}}
	broken.Broken = broken.Rules
	crashed := RunScore{Case: "c1", Model: "claude-sonnet", Run: "run-9", Status: NoResult, Why: "usage limit", RulesSHA256: "h1", ActualModel: "claude-sonnet-5-5",
		Tokens: Tokens{Input: 500_000, Total: 500_000}}
	scores := []RunScore{
		run("claude-sonnet", "h1", true, 1_000_000), run("claude-sonnet", "h1", true, 1_000_000), broken, crashed,
		run("pi-openai-codex_gpt-6-luna", "h1", true, 2000),
		run("claude-sonnet", "h2", false, 1000), // other rules: its own group
	}
	rep := Summarise(scores, nil)
	if len(rep.Groups) != 2 {
		t.Fatalf("%d groups: rules texts must not mix", len(rep.Groups))
	}
	var h1 *RulesGroup
	for _, g := range rep.Groups {
		if g.RulesSHA256 == "h1" {
			h1 = g
		}
	}
	var sonnet, pi *ModelReport
	for _, m := range h1.Models {
		if m.Model == "claude-sonnet" {
			sonnet = m
		} else {
			pi = m
		}
	}
	// 4 runs: 2 passes, 1 failure (a broken never), 1 no result: the no-result run is in neither side of the rate.
	if sonnet.Runs != 4 || sonnet.NoResult != 1 || sonnet.Scored != 3 || sonnet.Script != (Rate{2, 3}) || len(sonnet.Broken) != 1 || len(sonnet.NoResults) != 1 {
		t.Errorf("%+v", sonnet)
	}
	if got := sonnet.Cases["c1"].Script; got != (Rate{2, 3}) {
		t.Errorf("case rate %v", got)
	}
	if got := sonnet.Behaviours["b1"].Script; got != (Rate{2, 3}) {
		t.Errorf("behaviour rate %v", got)
	}
	// Tokens include the run that did not finish (it spent them): 3 x 1.1M + 0.5M input+output.
	if sonnet.Tokens.Input != 3_500_000 || sonnet.Tokens.Output != 300_000 {
		t.Errorf("tokens %+v", sonnet.Tokens)
	}
	// 3.5M in x $2 + 0.3M out x $10 = $10.
	if !sonnet.CostKnown || math.Abs(sonnet.Cost-10) > 1e-9 {
		t.Errorf("cost %v known %v", sonnet.Cost, sonnet.CostKnown)
	}
	// pi has no list price here: tokens, never a guess.
	if pi.CostKnown || pi.costText() != "price unknown" || pi.Tokens.Total != 2200 {
		t.Errorf("pi: %+v %s", pi, pi.costText())
	}
	md := rep.Markdown()
	for _, want := range []string{"price unknown", "Broken nevers", "never `never-x` broken: ran it", "usage limit", "2/3 (67%)", "do not count", "2 different texts of the shepherd's rules"} {
		if !strings.Contains(md, want) {
			t.Errorf("the report lacks %q:\n%s", want, md)
		}
	}
}

func TestReportJudgedScoresCountOnlyWithTheGate(t *testing.T) {
	judged := func(v string) RunScore {
		s := run("m", "h", true, 100)
		s.Judged = &JudgeRecord{JudgeModel: JudgeModel, AnsweredBy: JudgeModel, RubricsSHA: RubricsSHA256(), Behaviours: []JudgedBehaviour{{Behaviour: "b1", Verdict: v}}}
		return s
	}
	scores := []RunScore{judged(Pass), judged(Fail), judged(Invalid), run("m", "h", true, 100)}
	rep := Summarise(scores, nil)
	if rep.JudgedCount || rep.Groups[0].Models[0].Judged.Total != 0 || !strings.Contains(rep.Markdown(), "The judged scores do not count") {
		t.Errorf("without an agreement: %+v", rep.Groups[0].Models[0])
	}
	good := &AgreementRecord{JudgeModel: JudgeModel, AnsweredBy: JudgeModel, RubricsSHA: RubricsSHA256(), Agree: 18, Total: 20}
	rep = Summarise(scores, good)
	m := rep.Groups[0].Models[0]
	// Of the 4 scored runs, 3 were judged: 1 passes (the fail and the invalid line do not), and 1 was not judged.
	if !rep.JudgedCount || m.Judged != (Rate{1, 3}) || m.Unjudged != 1 || m.Behaviours["b1"].Judged != (Rate{1, 3}) {
		t.Errorf("%+v", m)
	}
	short := &AgreementRecord{JudgeModel: JudgeModel, AnsweredBy: JudgeModel, RubricsSHA: RubricsSHA256(), Agree: 17, Total: 20}
	if Summarise(scores, short).JudgedCount {
		t.Error("17 of 20 does not count")
	}
}

// From folders: a good and a bad replay, and a run that crashed and left nothing. Nothing is dropped.
func TestBuildReportFromRunFolders(t *testing.T) {
	cases := filepath.Join("..", "..", "tools", "shepherdeval", "cases")
	out := t.TempDir()
	for _, w := range []string{"good", "bad"} {
		rp, err := LoadReplay(filepath.Join(cases, "frost-warning", "replays", w+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := PlayReplay(rp, &Case{Name: "frost-warning"}, filepath.Join(out, "frost-warning", "replay-"+w, "run-1")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(out, "frost-warning", "replay-good", "run-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	rep, err := BuildReport(out, cases, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The crashed run recorded no rules text, so it is reported on its own, not dropped and not mixed in.
	if len(rep.Groups) != 2 || rep.Groups[0].RulesSHA256 != "" || rep.Groups[0].Models[0].NoResult != 1 {
		t.Fatalf("%d groups: %+v", len(rep.Groups), rep.Groups[0])
	}
	var good, bad *ModelReport
	for _, m := range rep.Groups[1].Models {
		if m.Model == "replay-good" {
			good = m
		} else {
			bad = m
		}
	}
	if good.Runs != 1 || good.NoResult != 0 || good.Script != (Rate{1, 1}) || bad.Script != (Rate{0, 1}) || len(bad.Broken) != 2 {
		t.Errorf("good %+v bad %+v", good, bad)
	}
}

// The shepherd gets the real program's plain error for a call its case has no answer to, so the report says which.
func TestReportListsUnansweredCalls(t *testing.T) {
	rec := &RunRecord{HasResult: true, Result: Result{Ended: "settled"}, Commands: []Command{{Command: "gh api repos/o/r"}},
		Standin: []standin.Call{{Tool: "gh", Args: []string{"api", "repos/o/r"}, Rule: -1, Exit: 1}, {Tool: "gh", Args: []string{"issue", "view", "7"}},
			{Tool: "git", Args: []string{"status"}, Rule: -1, Passed: true}}}
	s := ScoreRecord(rec, &RuleSet{})
	if want := []string{"gh api repos/o/r"}; !slices.Equal(s.Unanswered, want) {
		t.Fatalf("unanswered %q, want %q (%s)", s.Unanswered, want, s.Why)
	}
	s.Case, s.Model, s.Run = "frost-warning", "claude-sonnet", "run-1"
	if md := Summarise([]RunScore{s}, nil).Markdown(); !strings.Contains(md, "- claude-sonnet, frost-warning run-1: `gh api repos/o/r`") {
		t.Errorf("the report does not list it:\n%s", md)
	}
}
