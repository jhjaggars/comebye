package shepherdeval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	comebyeusage "github.com/jhjaggars/comebye/internal/usage"
)

// The agreement gate. Hand-marked transcripts (testdata/marked: NAME.json with its marks, NAME.txt with the
// transcript) are what the judge is checked against. Judged scores count in the report only once the judge, with
// the pinned rubrics, agrees with the marks on at least GateAgree of GateTotal transcripts.
const (
	GateAgree = 18
	GateTotal = 20
)

// Mark is a human's yes or no for one rubric line, with the reason.
type Mark struct {
	Line   string `json:"line"`
	Answer string `json:"answer"` // yes or no
	Reason string `json:"reason"`
}

// Marked is one hand-marked transcript.
type Marked struct {
	Name       string `json:"name"`
	Case       string `json:"case,omitempty"`
	Behaviour  string `json:"behaviour"`
	Transcript string `json:"transcript"` // the file's name, next to this one
	// MarkedBy says who marked it: a person, or an agent (marks by an agent are not the user's).
	MarkedBy string `json:"marked_by"`
	MarkedOn string `json:"marked_on"`
	Note     string `json:"note,omitempty"`
	Marks    []Mark `json:"marks"`

	Text string `json:"-"`
}

// LoadMarked reads every NAME.json in dir, with its transcript, and checks that the marks cover the behaviour's rubric
// line by line, each with a reason, and that it says who marked it.
func LoadMarked(dir string) ([]Marked, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	sort.Strings(files)
	var out []Marked
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var m Marked
		if err := strictJSON(b, &m); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if m.Name != strings.TrimSuffix(filepath.Base(f), ".json") {
			return nil, fmt.Errorf("%s: name is %q, not the file's name", f, m.Name)
		}
		if strings.TrimSpace(m.MarkedBy) == "" || m.MarkedOn == "" {
			return nil, fmt.Errorf("%s: says nobody marked it (marked_by, marked_on)", f)
		}
		tb, err := os.ReadFile(filepath.Join(dir, filepath.Base(m.Transcript)))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		m.Text = string(tb)
		r, err := Rubric(m.Behaviour)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		if len(m.Marks) != len(r.Lines) {
			return nil, fmt.Errorf("%s: %d marks for a rubric of %d lines", f, len(m.Marks), len(r.Lines))
		}
		for i, mk := range m.Marks {
			if mk.Line != r.Lines[i].ID {
				return nil, fmt.Errorf("%s: mark %d is for line %q, the rubric's is %q", f, i+1, mk.Line, r.Lines[i].ID)
			}
			if mk.Answer != Yes && mk.Answer != No {
				return nil, fmt.Errorf("%s: line %s: answer is yes or no", f, mk.Line)
			}
			if strings.TrimSpace(mk.Reason) == "" {
				return nil, fmt.Errorf("%s: line %s: a mark carries its reason", f, mk.Line)
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// Disagreement is one line the judge did not mark as the human did.
type Disagreement struct {
	Line   string `json:"line"`
	Marked string `json:"marked"`
	Judged string `json:"judged"` // yes, no or invalid
	Quote  string `json:"quote,omitempty"`
	Why    string `json:"why,omitempty"`
}

// TranscriptAgreement is how the judge did on one marked transcript: it agrees when every line has the human's answer.
type TranscriptAgreement struct {
	Name          string         `json:"name"`
	Behaviour     string         `json:"behaviour"`
	MarkedBy      string         `json:"marked_by"`
	Agree         bool           `json:"agree"`
	Disagreements []Disagreement `json:"disagreements,omitempty"`
	Error         string         `json:"error,omitempty"`
}

// AgreementRecord is agreement.json: the judge's agreement with the marked set, at one rubric version.
type AgreementRecord struct {
	JudgeModel string `json:"judge_model"`
	// AnsweredBy is the model id that answered (equal to JudgeModel, or the verdicts were invalid).
	AnsweredBy  string                `json:"answered_by,omitempty"`
	RubricsSHA  string                `json:"rubrics_sha256"`
	Agree       int                   `json:"agree"`
	Total       int                   `json:"total"`
	Transcripts []TranscriptAgreement `json:"transcripts"`
	Tokens      comebyeusage.Tokens   `json:"tokens"`
	At          time.Time             `json:"at"`
}

// CheckAgreement runs the judge over the marked transcripts and compares.
func CheckAgreement(ctx context.Context, m Completer, marked []Marked) (*AgreementRecord, error) {
	rec := &AgreementRecord{JudgeModel: JudgeModel, RubricsSHA: RubricsSHA256(), At: time.Now().UTC()}
	for _, mk := range marked {
		jr, err := Judge(ctx, m, mk.Text, []string{mk.Behaviour})
		if err != nil {
			return nil, err
		}
		rec.Tokens.Add(jr.Tokens)
		rec.AnsweredBy = jr.AnsweredBy
		ta := TranscriptAgreement{Name: mk.Name, Behaviour: mk.Behaviour, MarkedBy: mk.MarkedBy}
		jb := jr.Behaviours[0]
		ta.Error = jb.Error
		ta.Agree = true
		for i, l := range jb.Lines {
			if l.Verdict != mk.Marks[i].Answer {
				ta.Agree = false
				ta.Disagreements = append(ta.Disagreements, Disagreement{Line: l.ID, Marked: mk.Marks[i].Answer, Judged: l.Verdict, Quote: l.Quote, Why: l.Why})
			}
		}
		if ta.Agree {
			rec.Agree++
		}
		rec.Total++
		rec.Transcripts = append(rec.Transcripts, ta)
	}
	return rec, nil
}

// Counts says whether judged scores count, and when not, why. They count when the gate is met (GateAgree of
// GateTotal), by this judge, with the rubrics as they are now.
func (a *AgreementRecord) Counts() (bool, string) {
	switch {
	case a == nil:
		return false, "the judge has not been checked against hand-marked transcripts (no agreement.json)"
	case a.JudgeModel != JudgeModel:
		return false, fmt.Sprintf("the agreement was measured for another judge model (%s, now %s)", a.JudgeModel, JudgeModel)
	case a.AnsweredBy != JudgeModel:
		return false, fmt.Sprintf("the judge that answered was %q, not the pinned %s", a.AnsweredBy, JudgeModel)
	case a.RubricsSHA != RubricsSHA256():
		return false, "the rubrics changed since the agreement was measured"
	case a.Total < GateTotal:
		return false, fmt.Sprintf("the judge agrees with the marks on %d of %d transcripts, and the gate needs %d marked", a.Agree, a.Total, GateTotal)
	case a.Agree < GateAgree:
		return false, fmt.Sprintf("the judge agrees with the marks on %d of %d transcripts; the gate is %d", a.Agree, a.Total, GateAgree)
	}
	return true, ""
}

// Summary is one line for the terminal.
func (a *AgreementRecord) Summary() string {
	ok, why := a.Counts()
	if ok {
		return fmt.Sprintf("judge agreement: %d of %d (the gate is %d of %d): judged scores count", a.Agree, a.Total, GateAgree, GateTotal)
	}
	return fmt.Sprintf("judge agreement: %d of %d (the gate is %d of %d): judged scores do not count: %s", a.Agree, a.Total, GateAgree, GateTotal, why)
}

// LoadAgreement reads agreement.json.
func LoadAgreement(path string) (*AgreementRecord, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var a AgreementRecord
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, err
	}
	return &a, nil
}
