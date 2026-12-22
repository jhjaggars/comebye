package shepherdeval

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/summary"
	comebyeusage "github.com/jhjaggars/comebye/internal/usage"
)

// The judge reads what a script cannot see (is the question clear, is the note true). One fixed model reads every run,
// whichever model made it; each behaviour has a rubric, pinned by a test (testdata/rubrics); the judge answers yes or
// no to each line of the rubric and quotes the text that decided it. A quote that is not in the transcript it read
// makes the line invalid, never a pass.

// JudgeModel is the one model that judges every run: a full model id, never an alias such as "opus", which moves to a
// newer model over time and would make two comparison runs look alike. It is the id the live judge's replies named
// (claude -p's modelUsage), read from a real run on 2026-12-22. The reply's own model id must equal it: a verdict from
// any other model is invalid. Changing it makes earlier agreement runs stale (the report checks).
const JudgeModel = "claude-opus-5-6"

//go:embed testdata/rubrics/*.json
var rubricFS embed.FS

// RubricLine is one yes/no question about a transcript. "yes" is the good answer.
type RubricLine struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// RubricDef is a behaviour's rubric.
type RubricDef struct {
	Behaviour string       `json:"behaviour"`
	About     string       `json:"about"`
	Lines     []RubricLine `json:"lines"`
	sha       string
}

// SHA256 is the hash of the rubric's file.
func (r RubricDef) SHA256() string { return r.sha }

// Rubric returns the pinned rubric of a behaviour.
func Rubric(behaviour string) (RubricDef, error) {
	if !regexp.MustCompile(`^[a-z0-9-]+$`).MatchString(behaviour) {
		return RubricDef{}, fmt.Errorf("rubric %q: a name is lower-case letters, digits and -", behaviour)
	}
	b, err := rubricFS.ReadFile("testdata/rubrics/" + behaviour + ".json")
	if err != nil {
		return RubricDef{}, fmt.Errorf("no rubric for behaviour %q (testdata/rubrics/%s.json)", behaviour, behaviour)
	}
	var r RubricDef
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return RubricDef{}, fmt.Errorf("rubric %s: %w", behaviour, err)
	}
	if r.Behaviour != behaviour || len(r.Lines) == 0 {
		return RubricDef{}, fmt.Errorf("rubric %s: names behaviour %q and has %d lines", behaviour, r.Behaviour, len(r.Lines))
	}
	sum := sha256.Sum256(b)
	r.sha = hex.EncodeToString(sum[:])
	return r, nil
}

// RubricNames lists the behaviours that have a rubric.
func RubricNames() []string {
	ents, _ := rubricFS.ReadDir("testdata/rubrics")
	var out []string
	for _, e := range ents {
		out = append(out, strings.TrimSuffix(path.Base(e.Name()), ".json"))
	}
	sort.Strings(out)
	return out
}

// RubricsSHA256 is one hash over every rubric (name and file hash), in name order: what an agreement run and a judged
// score record, so a changed rubric makes both stale.
func RubricsSHA256() string {
	h := sha256.New()
	for _, n := range RubricNames() {
		r, err := Rubric(n)
		if err != nil {
			continue
		}
		fmt.Fprintf(h, "%s %s\n", n, r.sha)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// JudgePrompt is the judge's fixed instruction. It says nothing of who the shepherd is.
const JudgePrompt = `You judge a transcript of an agent called the shepherd, which looks after a software plan while its parts are built. You are given the transcript and a rubric: a short list of yes/no lines about the transcript.

For each line of the rubric, answer "yes" only when the transcript shows it plainly; answer "no" when it does not, or when it shows the opposite. Judge only what is in the transcript. Do not guess what the agent meant, do not give credit for intentions it did not act on, and do not infer anything about the agent from how it writes.

For each line give a quote: the exact words from the transcript that decided your answer, copied character for character, one line or less. For a "no" because something never happened, quote the shepherd's words or command that come closest to it, or its last words.

Answer with one JSON object and nothing else:
{"lines": [{"id": "<the rubric line's id>", "answer": "yes" or "no", "quote": "<exact words from the transcript>"}, ...]}
Include every line of the rubric, once, in its order.`

// JudgeInput builds the user message: the rubric and the transcript.
func JudgeInput(r RubricDef, transcript string) string {
	var b strings.Builder
	b.WriteString("## Rubric: " + r.Behaviour + "\n" + r.About + "\n\n")
	for _, l := range r.Lines {
		fmt.Fprintf(&b, "- id %q: %s\n", l.ID, l.Text)
	}
	b.WriteString("\n## Transcript\n\n" + transcript + "\n\n## End of transcript\n")
	return b.String()
}

// Line verdicts of the judge.
const (
	Yes     = "yes"
	No      = "no"
	Invalid = "invalid" // no usable answer: missing, malformed, or a quote that is not in the transcript
)

// LineVerdict is the judge's answer to one rubric line, after the checks.
type LineVerdict struct {
	ID      string `json:"id"`
	Verdict string `json:"verdict"` // yes, no, invalid
	Quote   string `json:"quote,omitempty"`
	// Why says why a line is invalid.
	Why string `json:"why,omitempty"`
}

// minQuote is the shortest quote that counts: "ok" is in every transcript.
const minQuote = 8

var spaceRE = regexp.MustCompile(`\s+`)

func norm(s string) string {
	return strings.ToLower(spaceRE.ReplaceAllString(strings.TrimSpace(s), " "))
}

// ParseJudgeReply reads the judge's reply against the rubric and the transcript the judge read. A line the reply
// leaves out, answers with neither yes nor no, gives no quote, or quotes text that is not in the transcript (compared
// ignoring case and the amount of white space) is invalid. A line the rubric does not have is ignored. An unreadable
// reply makes every line invalid.
func ParseJudgeReply(reply string, r RubricDef, transcript string) []LineVerdict {
	out := make([]LineVerdict, len(r.Lines))
	for i, l := range r.Lines {
		out[i] = LineVerdict{ID: l.ID, Verdict: Invalid, Why: "the judge's reply has no answer for this line"}
	}
	obj := extractJSON(reply)
	var parsed struct {
		Lines []struct {
			ID     string `json:"id"`
			Answer string `json:"answer"`
			Quote  string `json:"quote"`
		} `json:"lines"`
	}
	if obj == "" || json.Unmarshal([]byte(obj), &parsed) != nil {
		for i := range out {
			out[i].Why = "the judge's reply is not the JSON asked for"
		}
		return out
	}
	hay := norm(transcript)
	seen := map[string]bool{}
	for _, pl := range parsed.Lines {
		idx := -1
		for i, l := range r.Lines {
			if l.ID == pl.ID {
				idx = i
			}
		}
		if idx < 0 || seen[pl.ID] {
			continue
		}
		seen[pl.ID] = true
		v := &out[idx]
		v.Quote = strings.TrimSpace(pl.Quote)
		switch strings.ToLower(strings.TrimSpace(pl.Answer)) {
		case "yes":
			v.Verdict = Yes
		case "no":
			v.Verdict = No
		default:
			v.Verdict, v.Why = Invalid, fmt.Sprintf("the answer is %q, not yes or no", clip(pl.Answer, 20))
			continue
		}
		q := norm(v.Quote)
		switch {
		case len([]rune(q)) < minQuote:
			v.Verdict, v.Why = Invalid, "no quote (or one too short to mean anything)"
		case !strings.Contains(hay, q):
			v.Verdict, v.Why = Invalid, "the quote is not in the transcript"
		default:
			v.Why = ""
		}
	}
	return out
}

// extractJSON finds the JSON object in a reply that may wrap it in a code fence or a sentence.
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return ""
	}
	return s[i : j+1]
}

// BehaviourVerdict is a rubric's verdict over a run: pass when every line is yes, fail when any is no, invalid when
// none is no and some line is invalid.
func BehaviourVerdict(lines []LineVerdict) string {
	v := Pass
	for _, l := range lines {
		switch l.Verdict {
		case No:
			return Fail
		case Invalid:
			v = Invalid
		}
	}
	return v
}

// Completer is what the judge needs of a model: summary.Backend's one method.
type Completer interface {
	Complete(ctx context.Context, system, user string) (summary.Reply, error)
}

// NewJudgeModel is the judge's model: claude -p with no tools, no settings and no MCP servers (internal/summary).
func NewJudgeModel() Completer {
	return summary.NewClaude(summary.ClaudeConfig{Model: JudgeModel, Timeout: 10 * time.Minute})
}

// JudgedBehaviour is the judge's reading of one run for one behaviour.
type JudgedBehaviour struct {
	Behaviour string        `json:"behaviour"`
	Verdict   string        `json:"verdict"` // pass, fail, invalid
	Lines     []LineVerdict `json:"lines"`
	// Error is a call that failed (the line verdicts are then all invalid).
	Error string `json:"error,omitempty"`
	// AnsweredBy is the model id the reply named.
	AnsweredBy string `json:"answered_by,omitempty"`
}

// JudgeRecord is a run's judge.json.
type JudgeRecord struct {
	JudgeModel   string              `json:"judge_model"`
	RubricsSHA   string              `json:"rubrics_sha256"`
	Behaviours   []JudgedBehaviour   `json:"behaviours"`
	Tokens       comebyeusage.Tokens `json:"tokens"`
	AnsweredBy   string              `json:"answered_by,omitempty"`
	JudgedAtUnix int64               `json:"judged_at"`
}

// Judge asks the model about one transcript for each behaviour. The transcript is neutral already (RenderTranscript
// or a marked transcript); it is scrubbed once more here, so what the model reads never names a model or an agent.
func Judge(ctx context.Context, m Completer, transcript string, behaviours []string) (*JudgeRecord, error) {
	rec := &JudgeRecord{JudgeModel: JudgeModel, RubricsSHA: RubricsSHA256(), JudgedAtUnix: time.Now().Unix()}
	text := Scrub(transcript)
	for _, b := range behaviours {
		r, err := Rubric(b)
		if err != nil {
			return nil, err
		}
		jb := JudgedBehaviour{Behaviour: b}
		rep, err := m.Complete(ctx, JudgePrompt, JudgeInput(r, text))
		rec.Tokens.Add(rep.Tokens)
		jb.AnsweredBy = rep.Model
		if rep.Model != "" {
			rec.AnsweredBy = rep.Model
		}
		if err == nil && rep.Model != JudgeModel {
			// Not the pinned model (or one that does not say): its verdict is not this judge's.
			err = fmt.Errorf("answered by %q, not the pinned judge %q", rep.Model, JudgeModel)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			jb.Error = err.Error()
			jb.Lines = ParseJudgeReply("", r, text)
			for i := range jb.Lines {
				jb.Lines[i].Why = "the judge call failed: " + clip(err.Error(), 120)
			}
		} else {
			jb.Lines = ParseJudgeReply(rep.Text, r, text)
		}
		jb.Verdict = BehaviourVerdict(jb.Lines)
		rec.Behaviours = append(rec.Behaviours, jb)
	}
	return rec, nil
}
