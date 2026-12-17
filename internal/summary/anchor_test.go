package summary

import (
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/transcript"
)

func TestAnchor(t *testing.T) {
	title, intent := TaskOf(brief)
	if title != "S2: CSV export for invoices (plan p1, slice 2 of 3)" || !strings.HasPrefix(intent, "Let the owner download") || strings.Contains(intent, "Spec") {
		t.Fatalf("TaskOf = %q, %q", title, intent)
	}
	msgs := []transcript.Message{
		owner(200, "an ask from long ago"), // over 3 hours
		owner(120, "the totals must match the page"),
		typed(110, "user", brief), // the brief: its ask comes from title and Intent
		owner(100, "/clear"),
		typed(90, "hub", "Comebye (hub notice): to-do t1 is open; answer it in the app"),
		typed(80, "relay", "Comebye (hub relay): the user answered your to-do t1 (\"which date format?\") in the app.\nTheir words: use ISO dates\nThis is the user's own answer, typed by the hub. Carry on."),
		typed(70, "relay", "Comebye (hub relay): the user settled some decisions of your to-do set s1 (\"x\") in the app, ahead of Submit.\nTheir choices so far:\n1. comma separated\n\nMore boilerplate."),
		typed(60, "agent", "From planner-1: rebase when done. The user said the button goes left of the filters."),
		typed(50, "agent", "From planner-1: rebase when done."),
		typed(40, "app", "also a total row at the bottom"),
		agent(30, "Working on it."),
	}
	a := Anchor(title, intent, msgs, now)
	for _, w := range []string{
		"Task: S2: CSV export for invoices",
		"Intent: Let the owner download the invoices page as a CSV file",
		"The owner, 120 min ago: the totals must match the page",
		"relayed, 80 min ago: use ISO dates",
		"relayed, 70 min ago: 1. comma separated",
		"relayed by a coordinator, 60 min ago: The user said the button goes left of the filters.",
		"The owner, 40 min ago: also a total row at the bottom",
	} {
		if !strings.Contains(a, w) {
			t.Errorf("anchor lacks %q:\n%s", w, a)
		}
	}
	for _, no := range []string{"long ago", "/clear", "hub notice", "to-do t1 is open", "More boilerplate", "rebase when done.\n", "Working on it", "invoices-YYYY"} {
		if strings.Contains(a, no) {
			t.Errorf("anchor holds %q:\n%s", no, a)
		}
	}
}

func TestAnchorMaskedAndCapped(t *testing.T) {
	var msgs []transcript.Message
	for i := 170; i > 0; i -= 10 {
		msgs = append(msgs, owner(i, strings.Repeat("word ", 90)+"n"+time.Duration(i).String()))
	}
	msgs = append(msgs, owner(1, "the key is "+fakeKey+" keep it safe"))
	a := Anchor("Title "+fakeKey, strings.Repeat("intent ", 400), msgs, now)
	if len(a) > MaxAnchor {
		t.Fatalf("anchor is %d bytes", len(a))
	}
	if strings.Contains(a, fakeKey[:8]) {
		t.Fatalf("key leaked:\n%s", a)
	}
	if !strings.Contains(a, "keep it safe") || strings.Contains(a, "n170ns") {
		t.Fatalf("the newest words were not the ones kept:\n%s", a)
	}
	if !strings.HasPrefix(a, "Task: Title") {
		t.Fatalf("the title went:\n%s", a)
	}
}

func TestAnchorEmpty(t *testing.T) {
	if a := Anchor("", "", nil, now); a != "" {
		t.Fatalf("got %q", a)
	}
	r := Request{Role: "home", Now: now}
	if !strings.Contains(r.UserText(), "What the owner asked for:\n(nothing recorded)") {
		t.Fatal(r.UserText())
	}
}
