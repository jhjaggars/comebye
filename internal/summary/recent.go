// Package summary asks a cheap model what an agent is doing, in terms of what
// its owner asked for. It builds the model's input from the agent's recent
// activity (recent.go) and the owner's own words (anchor.go), sends it with a
// fixed prompt (prompt.go) to an OpenAI-compatible endpoint (openai.go) or to
// Haiku through claude -p (claude.go), and accepts only one exact shape of
// answer (backend.go). Nothing in it acts on a summary: a summary is shown,
// never fed to anything else.
package summary

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jhjaggars/comebye/internal/archive"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Senders: who a line of activity came from. The prompt names each one.
const (
	FromOwner       = "OWNER"       // the owner typed it (or the hub typed the owner's queued text)
	FromCoordinator = "COORDINATOR" // another agent relaying work
	FromHub         = "HUB"         // automatic notices, and to-do answers the hub relays
	FromBrief       = "BRIEF"       // a pasted task brief
	FromBackground  = "BACKGROUND"  // the agent's own background-job notices, compaction
	FromAgent       = "AGENT"       // the agent's replies
	FromTool        = "TOOL"        // a tool call that succeeded, with short arguments
	FromToolFailed  = "TOOL FAILED" // a tool call that failed, with its error's first line
)

// Window is how far back the activity goes.
const Window = 15 * time.Minute

// MaxActivity caps the activity text; over it, the newest lines are kept.
const MaxActivity = 8000

// Caps on one line's text, applied after masking.
const (
	maxText = 600 // what someone wrote: the owner, an agent, the hub
	maxArgs = 160 // a tool call's arguments
	maxErr  = 200 // a failed call's first error line
	maxNote = 240 // a background notice
	maxLine = 700 // any line handed in by a Source
)

// briefLine stands in for a pasted brief: the brief is not repeated, since
// its ask is in the anchor.
const briefLine = `the task brief was pasted in (its ask is under "What the owner asked for")`

// Line is one item of activity.
type Line struct {
	At   time.Time
	From string // one of the From constants
	Text string
}

// Source is recent activity text since a point in time, oldest first. A
// transcript is one (Messages); a later one, such as an agent's event stream,
// fills the same interface and nothing else changes. A Source masks secrets
// before it cuts text; FormatActivity masks again, in case one does not.
type Source interface {
	Since(t time.Time) []Line
}

// Messages is a transcript window as a Source. Thinking and the output of a
// call that succeeded are never used; a message with no time of its own (a
// Claude tool call) takes the time of the message before it.
type Messages []transcript.Message

// Since implements Source.
func (ms Messages) Since(since time.Time) []Line {
	var out []Line
	var at time.Time
	for _, m := range ms {
		if t, ok := parseTime(m.Time); ok {
			at = t
		}
		if at.IsZero() || at.Before(since) {
			continue
		}
		if l, ok := lineOf(m); ok {
			l.At = at
			out = append(out, l)
		}
	}
	return out
}

// lineOf is a message's sender and text, masked and then cut.
func lineOf(m transcript.Message) (Line, bool) {
	switch m.Kind {
	case "user":
		if IsBrief(m.Text) {
			return Line{From: FromBrief, Text: briefLine}, true
		}
		from := FromOwner
		switch m.Origin {
		case "hub", "relay":
			from = FromHub
		case "agent":
			from = FromCoordinator
		}
		t := clean(m.Text, maxText)
		return Line{From: from, Text: t}, t != ""
	case "assistant":
		t := clean(m.Text, maxText)
		return Line{From: FromAgent, Text: t}, t != ""
	case "tool":
		if m.Tool == "" {
			return Line{}, false
		}
		head := m.Tool
		if a := clean(m.Args, maxArgs); a != "" {
			head += " " + a
		}
		if m.Err {
			e := clean(firstLine(mask(m.Result)), maxErr)
			if e == "" {
				e = "(no error text)"
			}
			return Line{From: FromToolFailed, Text: head + " — " + e}, true
		}
		return Line{From: FromTool, Text: head}, true
	case "note":
		n := strings.TrimSpace(m.Note)
		if strings.HasPrefix(n, "Request interrupted by user") {
			return Line{From: FromOwner, Text: "(interrupted the agent)"}, true
		}
		t := clean(n, maxNote)
		return Line{From: FromBackground, Text: t}, t != ""
	case "compaction":
		return Line{From: FromBackground, Text: "the agent's context was compacted"}, true
	}
	return Line{}, false
}

// IsBrief reports whether a user message is a pasted task brief: a long text
// with the handoff's own headings.
func IsBrief(s string) bool {
	if len(s) < 300 {
		return false
	}
	return strings.Contains(s, "\n## Your task") || strings.Contains(s, "\n## Intent") ||
		strings.HasPrefix(strings.TrimSpace(s), "## Your task")
}

// FormatActivity writes lines as the model reads them, one per line, each
// saying how many minutes before now it happened and who it came from. Over
// max bytes, the oldest lines go.
func FormatActivity(lines []Line, now time.Time, max int) string {
	if max <= 0 {
		max = MaxActivity
	}
	out := make([]string, 0, len(lines))
	size, dropped := 0, false
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		from := l.From
		if from == "" {
			from = FromBackground
		}
		s := fmt.Sprintf("[%s] %s: %s", ago(now, l.At), from, clean(l.Text, maxLine))
		if size+len(s)+1 > max {
			dropped = true
			break
		}
		size += len(s) + 1
		out = append(out, s)
	}
	if len(out) == 0 && !dropped {
		return "(no activity in the last 15 minutes)"
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	if dropped {
		out = append([]string{"(older activity left out)"}, out...)
	}
	return strings.Join(out, "\n")
}

// ago is "N min ago", whole minutes before now.
func ago(now, at time.Time) string {
	d := now.Sub(at)
	if d < 0 {
		d = 0
	}
	return fmt.Sprintf("%d min ago", int(d/time.Minute))
}

func parseTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

// mask is archive.Mask without the flag.
func mask(s string) string {
	m, _ := archive.Mask(s)
	return m
}

// clean masks s whole, then makes it one line and cuts it to n bytes. The
// mask comes first, so a cut never leaves half a secret showing.
func clean(s string, n int) string {
	return clip(strings.Join(strings.Fields(mask(s)), " "), n)
}

// clip cuts s to at most n bytes on a rune boundary, marking the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	n -= len("…")
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n]) + "…"
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}
