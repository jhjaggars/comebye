package dialog

import "strings"

// Requests: what an agent asks over a protocol rather than on a screen (a
// streamed claude's permission, question or plan approval). Each has an id
// of its own, and an answer names the id: it goes to that request or to
// none. The dialog's other fields hold the same content a screen's would.

// ActionAnswers answers every question of a request at once (Reply.Answers).
const ActionAnswers = "answers"

// RoleAlways is the option that also grants what was asked from now on; its
// Description says exactly what it grants, and where.
const RoleAlways = "always"

// MaxReplyText is the most text one answer carries, in bytes.
const MaxReplyText = 8 << 10

// Part is one question of a request that asks several at once, or one.
type Part struct {
	Header   string   `json:"header,omitempty"`
	Question string   `json:"question"`
	Multi    bool     `json:"multi,omitempty"`
	Options  []Option `json:"options,omitempty"`
	// For a question with no options, answered with a text: Hint is what to
	// write, Text what is there to begin with, and Long that it may have
	// several lines.
	Hint string `json:"hint,omitempty"`
	Text string `json:"text,omitempty"`
	Long bool   `json:"long,omitempty"`
}

// Reply is the user's answer to the request with id Request.
type Reply struct {
	Request string `json:"request"`
	// Action is select (Options[Index]), answers (Answers, one per part) or
	// cancel (decline).
	Action  string       `json:"action"`
	Index   int          `json:"index,omitempty"`
	Answers []PartAnswer `json:"answers,omitempty"`
	// Text goes with a no: why, or what to do instead.
	Text string `json:"text,omitempty"`
}

// PartAnswer answers one question: the options picked (indexes), the
// user's own words, or, where several may be picked, both.
type PartAnswer struct {
	Picks []int  `json:"picks,omitempty"`
	Text  string `json:"text,omitempty"`
}

// Values is a as the words of the answer: the picked options' labels in the
// options' order, then the user's own words. ok is false when a does not
// answer p: nothing given, an option that is not there, or more than one
// answer to a question that takes one.
func (p Part) Values(a PartAnswer) (vals []string, ok bool) {
	picked := make([]bool, len(p.Options))
	for _, i := range a.Picks {
		if i < 0 || i >= len(p.Options) {
			return nil, false
		}
		picked[i] = true
	}
	for i, on := range picked {
		if on {
			vals = append(vals, p.Options[i].Label)
		}
	}
	if t := strings.TrimSpace(a.Text); t != "" {
		vals = append(vals, t)
	}
	return vals, len(vals) == 1 || len(vals) > 1 && p.Multi
}

// Describe is r in words, for the record of an answer to d.
func (d *Dialog) Describe(r Reply) string {
	text := strings.TrimSpace(r.Text)
	with := func(s string) string {
		if text != "" {
			return s + ": " + text
		}
		return s
	}
	switch r.Action {
	case ActionCancel:
		if d.CancelLabel != "" {
			return with(d.CancelLabel)
		}
		return with("No")
	case ActionAnswers:
		var out []string
		for i, p := range d.Parts {
			if i >= len(r.Answers) {
				break
			}
			vals, _ := p.Values(r.Answers[i])
			s := strings.Join(vals, ", ")
			if len(d.Parts) > 1 {
				s = p.Question + " " + s
			}
			out = append(out, s)
		}
		return strings.Join(out, "\n")
	}
	if r.Index >= 0 && r.Index < len(d.Options) {
		return with(d.Options[r.Index].Label)
	}
	return text
}
