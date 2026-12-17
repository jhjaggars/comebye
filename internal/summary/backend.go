package summary

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/jhjaggars/comebye/internal/usage"
)

// Summary is the model's answer: what the agent is doing about the owner's
// request, what of it was finished in this stretch, and a flag.
type Summary struct {
	Doing    string `json:"doing"`
	Finished string `json:"finished"`
	Flag     string `json:"flag"` // none, stuck or waiting
}

// Flags.
const (
	FlagNone    = "none"
	FlagStuck   = "stuck"
	FlagWaiting = "waiting"
)

// Reply is one model call's raw answer and what it cost.
type Reply struct {
	Text   string
	Model  string       // the model that answered, as it says
	Tokens usage.Tokens // In, Out (and cache counts where known); Calls 1
}

// Backend sends the prompt and the input to a model and returns its answer.
type Backend interface {
	Complete(ctx context.Context, system, user string) (Reply, error)
}

// Summarise asks b for a summary of r. The Reply comes back even when the
// answer is refused, so that its tokens can still be counted.
func Summarise(ctx context.Context, b Backend, r Request) (Summary, Reply, error) {
	rep, err := b.Complete(ctx, Prompt, r.UserText())
	if err != nil {
		return Summary{}, rep, err
	}
	s, err := Parse(rep.Text)
	return s, rep, err
}

// Limits on an answer. The prompt asks for at most 24 words; a little over
// is kept, a ramble is not.
const (
	maxAnswer      = 2000 // bytes, once reasoning is stripped
	maxDoingWords  = 40
	maxDoingBytes  = 320
	maxFinishWords = 40
	maxFinishBytes = 320
)

// Errors Parse returns.
var (
	ErrEmpty     = errors.New("summary: empty answer")
	ErrReasoning = errors.New("summary: the answer was all reasoning")
	ErrOversized = errors.New("summary: answer too long")
	ErrMalformed = errors.New("summary: answer is not the expected JSON object")
	ErrFlag      = errors.New("summary: unknown flag")
)

var (
	thinkBlockRE = regexp.MustCompile(`(?is)<(think|thinking|reasoning)>.*?</(?:think|thinking|reasoning)>`)
	thinkOpenRE  = regexp.MustCompile(`(?i)<(?:think|thinking|reasoning)>`)
	thinkCloseRE = regexp.MustCompile(`(?i)</(?:think|thinking|reasoning)>`)
	fenceRE      = regexp.MustCompile("(?s)^```(?:json)?\\s*(.*?)\\s*```$")
)

// StripReasoning removes reasoning blocks (<think>…</think> and the like).
// A block left open means the answer never got past its reasoning: ok is
// false. Text before a lone closing tag (a server that drops the opening
// one) is reasoning too.
func StripReasoning(s string) (out string, ok bool) {
	s = thinkBlockRE.ReplaceAllString(s, "")
	if loc := thinkOpenRE.FindStringIndex(s); loc != nil {
		return strings.TrimSpace(s[:loc[0]]), false
	}
	if locs := thinkCloseRE.FindAllStringIndex(s, -1); len(locs) > 0 {
		s = s[locs[len(locs)-1][1]:]
	}
	return strings.TrimSpace(s), true
}

// Parse accepts exactly one JSON object with the three fields and nothing
// else, once reasoning is stripped (a code fence around it is tolerated).
// Anything else is an error: an empty or all-reasoning answer, malformed
// JSON, unknown or missing fields, an unknown flag, an oversized answer.
func Parse(text string) (Summary, error) {
	s, ok := StripReasoning(text)
	if !ok && s == "" {
		return Summary{}, ErrReasoning
	}
	if s == "" {
		if strings.TrimSpace(text) != "" {
			return Summary{}, ErrReasoning
		}
		return Summary{}, ErrEmpty
	}
	if len(s) > maxAnswer {
		return Summary{}, ErrOversized
	}
	if m := fenceRE.FindStringSubmatch(s); m != nil {
		s = m[1]
	}
	if !strings.HasPrefix(s, "{") {
		return Summary{}, ErrMalformed
	}
	var raw struct {
		Doing    *string `json:"doing"`
		Finished *string `json:"finished"`
		Flag     *string `json:"flag"`
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return Summary{}, ErrMalformed
	}
	if rest, _ := io.ReadAll(dec.Buffered()); len(bytes.TrimSpace(rest)) > 0 || dec.More() {
		return Summary{}, ErrMalformed
	}
	if raw.Doing == nil || raw.Finished == nil || raw.Flag == nil {
		return Summary{}, ErrMalformed
	}
	out := Summary{
		Doing:    strings.Join(strings.Fields(mask(*raw.Doing)), " "),
		Finished: strings.Join(strings.Fields(mask(*raw.Finished)), " "),
		Flag:     *raw.Flag,
	}
	switch out.Flag {
	case FlagNone, FlagStuck, FlagWaiting:
	default:
		return Summary{}, ErrFlag
	}
	if out.Doing == "" {
		return Summary{}, fmt.Errorf("%w: no doing", ErrMalformed)
	}
	if len(strings.Fields(out.Doing)) > maxDoingWords || len(out.Doing) > maxDoingBytes ||
		len(strings.Fields(out.Finished)) > maxFinishWords || len(out.Finished) > maxFinishBytes {
		return Summary{}, ErrOversized
	}
	return out, nil
}
