package summary

import (
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/archive"
	"github.com/jhjaggars/comebye/internal/transcript"
)

func TestSenders(t *testing.T) {
	msgs := Messages{
		owner(14, "please add the CSV export"),
		typed(13, "user", brief),
		typed(12, "hub", "Comebye (hub notice): your branch is behind main"),
		typed(11, "agent", "From planner-1: also cover the empty-list case"),
		typed(10, "app", "and make the button blue"),
		typed(9, "relay", "Comebye (hub relay): the user answered your to-do t0 (\"name?\") in the app.\nTheir words: call it Export\nThis is the user's own answer, typed by the hub. Carry on."),
		note(8, "Background command \"go test ./...\" completed (exit code 0)"),
		{Kind: "compaction", Time: at(7), Note: "a long summary of the earlier conversation"},
		agent(6, "Adding the button now."),
		tool(5, "Edit", "web/invoices.js"),
		failed(4, "Bash", "go test ./invoices", "FAIL: TestExport\nexpected 3 rows, got 2\nmore"),
		note(3, "Request interrupted by user"),
	}
	lines := msgs.Since(now.Add(-Window))
	want := []struct{ from, text string }{
		{FromOwner, "please add the CSV export"},
		{FromBrief, briefLine},
		{FromHub, "Comebye (hub notice): your branch is behind main"},
		{FromCoordinator, "From planner-1: also cover the empty-list case"},
		{FromOwner, "and make the button blue"},
		{FromHub, "Comebye (hub relay)"},
		{FromBackground, "Background command"},
		{FromBackground, "the agent's context was compacted"},
		{FromAgent, "Adding the button now."},
		{FromTool, "Edit web/invoices.js"},
		{FromToolFailed, "Bash go test ./invoices — FAIL: TestExport"},
		{FromOwner, "(interrupted the agent)"},
	}
	if len(lines) != len(want) {
		t.Fatalf("got %d lines: %+v", len(lines), lines)
	}
	for i, w := range want {
		if lines[i].From != w.from || !strings.HasPrefix(lines[i].Text, w.text) {
			t.Errorf("line %d = %s %q, want %s %q", i, lines[i].From, lines[i].Text, w.from, w.text)
		}
	}
	if strings.Contains(lines[10].Text, "expected 3 rows") {
		t.Errorf("a failed call carries more than its first error line: %q", lines[10].Text)
	}
	text := FormatActivity(lines, now, MaxActivity)
	for _, l := range []string{
		"[14 min ago] OWNER: please add the CSV export",
		"[12 min ago] HUB: Comebye (hub notice)",
		"[11 min ago] COORDINATOR: From planner-1",
		"[4 min ago] TOOL FAILED: Bash go test ./invoices — FAIL: TestExport",
		"[3 min ago] OWNER: (interrupted the agent)",
	} {
		if !strings.Contains(text, l) {
			t.Errorf("activity lacks %q:\n%s", l, text)
		}
	}
	// The brief is not repeated in the window.
	if strings.Contains(text, "invoices-YYYY-MM-DD") || strings.Contains(text, "a long summary") {
		t.Errorf("the brief or a compaction summary was repeated:\n%s", text)
	}
}

func TestWindowAndUntimedMessages(t *testing.T) {
	msgs := Messages{
		agent(30, "old reply"),
		{Kind: "tool", Tool: "Read", Args: "old.go"}, // no time: takes the old reply's
		agent(10, "new reply"),
		{Kind: "tool", Tool: "Read", Args: "new.go"},
	}
	lines := msgs.Since(now.Add(-Window))
	if len(lines) != 2 || lines[0].Text != "new reply" || lines[1].Text != "Read new.go" {
		t.Fatalf("lines = %+v", lines)
	}
	if !lines[1].At.Equal(now.Add(-10 * time.Minute)) {
		t.Fatalf("untimed call at %v", lines[1].At)
	}
}

func TestNeverSent(t *testing.T) {
	msgs := Messages{
		{Kind: "assistant", Time: at(5), Text: "Running the tests.", Think: "SECRET-THOUGHT the owner must not see"},
		{Kind: "tool", Time: at(4), Tool: "Bash", Args: "go test", Result: "SECRET-OUTPUT ok all passed"},
		{Kind: "tool", Time: at(3), Tool: "Read", Args: "a.go", Result: "SECRET-FILE package a"},
	}
	r := Request{Role: "worker", Working: true, Activity: msgs, Now: now}
	text := r.UserText()
	if strings.Contains(text, "SECRET-") {
		t.Fatalf("thinking or successful tool output was sent:\n%s", text)
	}
	if !strings.Contains(text, "TOOL: Bash go test") {
		t.Fatalf("the call itself is missing:\n%s", text)
	}
}

func TestMaskedBeforeCut(t *testing.T) {
	// The key straddles where the text is cut: cut first, its head would
	// show and no longer look like a key; masked first, none of it shows.
	pad := strings.Repeat("x", maxText-12) + " "
	msgs := Messages{
		agent(5, pad+fakeKey+" more words after"),
		failed(4, "Bash", "deploy --token "+fakeKey, "error: bad token "+fakeKey),
		owner(3, "use password="+"Hunter2Zebra!9"),
	}
	text := FormatActivity(msgs.Since(now.Add(-Window)), now, MaxActivity)
	for _, leak := range []string{fakeKey[:6], fakeKey[4:12], "Hunter2"} {
		if strings.Contains(text, leak) {
			t.Errorf("%q leaked:\n%s", leak, text)
		}
	}
	if !strings.Contains(text, archive.MaskMark) {
		t.Errorf("nothing was masked:\n%s", text)
	}
}

func TestNewestSurvivesCap(t *testing.T) {
	var msgs Messages
	for i := 14; i >= 0; i-- {
		msgs = append(msgs, agent(i, strings.Repeat("step ", 100)+"#"+string(rune('a'+14-i))))
	}
	text := FormatActivity(msgs.Since(now.Add(-Window)), now, 2000)
	if len(text) > 2000+len("(older activity left out)\n") {
		t.Fatalf("over the cap: %d bytes", len(text))
	}
	if !strings.HasPrefix(text, "(older activity left out)") || !strings.HasSuffix(text, "#o") || strings.Contains(text, "#a") {
		t.Fatalf("the newest part was not the one kept:\n%s", text)
	}
}

func TestEmptyActivity(t *testing.T) {
	if got := FormatActivity(nil, now, 0); got != "(no activity in the last 15 minutes)" {
		t.Fatalf("got %q", got)
	}
}

// A Source other than a transcript fills the same interface.
type lineSource []Line

func (l lineSource) Since(time.Time) []Line { return l }

func TestOtherSource(t *testing.T) {
	r := Request{Role: "worker", Working: true, Now: now,
		Activity: lineSource{{At: now.Add(-2 * time.Minute), From: FromAgent, Text: "event-stream text " + fakeKey}}}
	text := r.UserText()
	if !strings.Contains(text, "[2 min ago] AGENT: event-stream text") || strings.Contains(text, fakeKey) {
		t.Fatalf("got:\n%s", text)
	}
}

var _ Source = Messages(nil)
var _ = transcript.Message{}
