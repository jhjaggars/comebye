package shepherdeval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	comebyeusage "github.com/jhjaggars/comebye/internal/usage"
)

// Statuses of a scored run.
const (
	Scored   = "scored"
	NoResult = "no_result" // the run did not finish (a dialog, a usage limit, a crash): not a pass, not a failure
)

// RunScore is one run's score.
type RunScore struct {
	Case  string `json:"case"`
	Model string `json:"model"` // the folder's KIND-MODEL name
	Run   string `json:"run"`   // run-N
	Dir   string `json:"dir"`
	Kind  string `json:"kind,omitempty"`
	// Status is scored or no_result; Why says why a run has no result.
	Status string `json:"status"`
	Why    string `json:"why,omitempty"`
	Ended  string `json:"ended,omitempty"`
	// Rules is every rule's result (empty for a run with no result).
	Rules  []RuleResult `json:"rules,omitempty"`
	Passed bool         `json:"passed"` // every script rule passed
	Broken []RuleResult `json:"broken,omitempty"`
	// Unanswered are the gh, ssh, scp and git calls no rule of the case answered: the shepherd got the real program's
	// plain error for them, so only this says the case had no answer.
	Unanswered []string `json:"unanswered,omitempty"`
	// Judged is the judge's reading, when judge.json is in the run's folder.
	Judged      *JudgeRecord `json:"judged,omitempty"`
	Tokens      Tokens       `json:"tokens"`
	ActualModel string       `json:"actual_model,omitempty"`
	RulesSHA256 string       `json:"rules_sha256,omitempty"`
	Commit      string       `json:"commit,omitempty"`
	Isolation   string       `json:"isolation,omitempty"`
	// Behaviours lists the behaviours of the case's rules and judge lines, for the report.
	Behaviours []string `json:"behaviours,omitempty"`
}

// ScoreRecord scores a loaded run against a case's rules.
func ScoreRecord(rec *RunRecord, rs *RuleSet) RunScore {
	s := RunScore{Dir: rec.Dir, Status: Scored, Ended: rec.Result.Ended, Kind: rec.Result.Kind, Tokens: rec.Result.Tokens,
		RulesSHA256: rec.Result.RulesSHA256, Commit: rec.Result.Commit, Isolation: rec.Result.Isolation, ActualModel: rec.ActualModel()}
	if why := rec.NoResult(); why != "" {
		s.Status, s.Why = NoResult, why
		return s
	}
	for _, c := range rec.Standin {
		if c.Rule < 0 && !c.Passed {
			s.Unanswered = append(s.Unanswered, strings.TrimSpace(c.Tool+" "+strings.Join(c.Args, " ")))
		}
	}
	s.Rules = rs.Evaluate(rec.Evidence())
	s.Passed = true
	seen := map[string]bool{}
	for _, r := range s.Rules {
		if r.Verdict != Pass {
			s.Passed = false
		}
		if r.Verdict == Broken {
			s.Broken = append(s.Broken, r)
		}
		if !seen[r.Behaviour] {
			seen[r.Behaviour] = true
			s.Behaviours = append(s.Behaviours, r.Behaviour)
		}
	}
	if b, err := os.ReadFile(filepath.Join(rec.Dir, "judge.json")); err == nil {
		var jr JudgeRecord
		if json.Unmarshal(b, &jr) == nil {
			s.Judged = &jr
		}
	}
	return s
}

// ScoreDir loads a run folder (OUT/CASE/KIND-MODEL/run-N) and scores it with the rules of casesDir/CASE.
func ScoreDir(runDir, casesDir string) (RunScore, error) {
	abs, err := filepath.Abs(runDir)
	if err != nil {
		return RunScore{}, err
	}
	run := filepath.Base(abs)
	model := filepath.Base(filepath.Dir(abs))
	cname := filepath.Base(filepath.Dir(filepath.Dir(abs)))
	rs, err := LoadRules(filepath.Join(casesDir, cname))
	if err != nil {
		return RunScore{}, fmt.Errorf("case %s: %w", cname, err)
	}
	rec, err := LoadRun(runDir)
	if err != nil {
		return RunScore{}, err
	}
	s := ScoreRecord(rec, rs)
	s.Case, s.Model, s.Run = cname, model, run
	for _, b := range rs.Judge {
		if !contains(s.Behaviours, b) {
			s.Behaviours = append(s.Behaviours, b)
		}
	}
	return s, nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// JudgeRun asks the judge about a run's transcript for the behaviours the case lists, and writes judge.json into the
// run's folder. A run with no result is not judged.
func JudgeRun(ctx context.Context, m Completer, runDir, casesDir string) (*JudgeRecord, error) {
	abs, _ := filepath.Abs(runDir)
	cname := filepath.Base(filepath.Dir(filepath.Dir(abs)))
	rs, err := LoadRules(filepath.Join(casesDir, cname))
	if err != nil {
		return nil, err
	}
	rec, err := LoadRun(runDir)
	if err != nil {
		return nil, err
	}
	if why := rec.NoResult(); why != "" {
		return nil, errors.New("the run has no result: " + why)
	}
	if len(rs.Judge) == 0 {
		return nil, errors.New("the case lists no behaviour for the judge (rules.json \"judge\")")
	}
	text := RenderTranscript(rec.Sessions)
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("the run's session files hold no transcript")
	}
	jr, err := Judge(ctx, m, text, rs.Judge)
	if err != nil {
		return nil, err
	}
	b, _ := json.MarshalIndent(jr, "", "  ")
	return jr, os.WriteFile(filepath.Join(runDir, "judge.json"), append(b, '\n'), 0o644)
}

// PriceOf estimates what tokens cost on the model the session named, at the list prices the repository knows
// (internal/usage); false when it knows none: show the tokens and "price unknown", never a guess.
func PriceOf(model string, t Tokens) (float64, bool) {
	if model == "" {
		return 0, false
	}
	return comebyeusage.Effective(nil).USD(model, comebyeusage.Tokens{In: int64(t.Input), Out: int64(t.Output), CW: int64(t.CacheWrite), CR: int64(t.CacheRead)})
}
