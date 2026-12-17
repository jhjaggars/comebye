// Package report is the one reader of a worker's final report: the hub,
// `comebye report`, `comebye read`, the Stop hook and the "is it finished?"
// guess all read the sections through it, so they cannot disagree about
// what a report says.
//
// It reads leniently and judges strictly. Parse and Decisions accept a
// section heading of any level ("## Summary", "### Summary", "# Summary"),
// any case, with bold or a trailing colon; Problems lists, separately, what
// the text lacks of the fixed format (docs/lifecycle.md), so a caller can
// warn or refuse without reading it differently.
//
// The format:
//
//	## Summary
//	## Changes
//	## Verification   (grouped as Verified live / Unit tests only / Not verified)
//	## Follow-ups
//	## Decisions for the user
//
// Nothing outside this package should parse report sections with its own
// regular expression or "## " prefix test (lint_test.go checks).
package report

import (
	"regexp"
	"strings"
)

// The report's sections, by their canonical names, in order.
const (
	Summary      = "Summary"
	Changes      = "Changes"
	Verification = "Verification"
	FollowUps    = "Follow-ups"
	DecisionsFor = "Decisions for the user"
)

// Sections are the sections a report must have, in order.
var Sections = []string{Summary, Changes, Verification, FollowUps, DecisionsFor}

// VerifyGroups are the groups the Verification section is graded in.
var VerifyGroups = []string{"Verified live", "Unit tests only", "Not verified"}

// Section is one heading of a report and the lines under it.
type Section struct {
	// Name is the heading's text without marks ("Follow-ups", "Notes").
	Name string
	// Canon is the canonical name of a report section ("Follow-ups" for
	// "Follow-up" or "followups"), "" for any other heading.
	Canon string
	// Level is the heading's number of '#'.
	Level int
	// At is the heading's line, counted from 0.
	At int
	// Lines are the lines after the heading up to the next heading of the
	// same or a higher level, or the next heading that names a report
	// section, whichever comes first. Deeper headings stay in it.
	Lines []string
}

// Body is the section's text, trimmed.
func (s Section) Body() string { return strings.TrimSpace(strings.Join(s.Lines, "\n")) }

// Own is the section's lines before its first nested heading.
func (s Section) Own() []string {
	fence := false
	for i, l := range s.Lines {
		if isFence(l) {
			fence = !fence
			continue
		}
		if !fence && headingRE.MatchString(strings.TrimSpace(l)) {
			return s.Lines[:i]
		}
	}
	return s.Lines
}

// Report is a parsed report.
type Report struct {
	// All is every heading outside code fences, in order.
	All []Section
}

var headingRE = regexp.MustCompile(`^(#{1,6})(?:\s+(.*?))?\s*#*\s*$`)

func isFence(l string) bool {
	t := strings.TrimSpace(l)
	return strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")
}

// headingName is a heading's text without emphasis or trailing punctuation.
func headingName(h string) string {
	return strings.Join(strings.Fields(strings.Trim(strings.TrimSpace(h), "*_:. \t")), " ")
}

// Canonical is the report section a heading's text names, "" for none.
func Canonical(h string) string {
	n := strings.ToLower(headingName(h))
	switch n {
	case "summary":
		return Summary
	case "changes":
		return Changes
	case "verification":
		return Verification
	case "follow-ups", "follow-up", "followups", "followup", "follow ups", "follow up":
		return FollowUps
	case "decisions for the user":
		return DecisionsFor
	}
	return ""
}

// lines is text split into lines, without carriage returns.
func lines(text string) []string {
	return strings.Split(strings.ReplaceAll(strings.ToValidUTF8(text, " "), "\r", ""), "\n")
}

// Parse reads the text's headings; see Section for where each one ends.
func Parse(text string) Report {
	ls := lines(text)
	type head struct {
		at, level int
		name      string
	}
	var heads []head
	fence := false
	for i, l := range ls {
		if isFence(l) {
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		t := strings.TrimSpace(l)
		if len(l)-len(strings.TrimLeft(l, " ")) > 3 {
			continue // indented four or more: code, not a heading
		}
		if m := headingRE.FindStringSubmatch(t); m != nil {
			heads = append(heads, head{i, len(m[1]), headingName(m[2])})
		}
	}
	var r Report
	for k, h := range heads {
		end := len(ls)
		for _, n := range heads[k+1:] {
			if n.level <= h.level || Canonical(n.name) != "" {
				end = n.at
				break
			}
		}
		r.All = append(r.All, Section{Name: h.name, Canon: Canonical(h.name), Level: h.level, At: h.at, Lines: ls[h.at+1 : end]})
	}
	return r
}

// Find is the first section with the canonical name, at any level.
func (r Report) Find(canon string) (Section, bool) {
	for _, s := range r.All {
		if s.Canon == canon {
			return s, true
		}
	}
	return Section{}, false
}

// Top is the report's own sections: the headings at the level of its first
// report-section heading (or, with none, at the highest level used).
func (r Report) Top() []Section {
	level := 0
	for _, s := range r.All {
		if s.Canon != "" {
			level = s.Level
			break
		}
	}
	if level == 0 {
		for _, s := range r.All {
			if level == 0 || s.Level < level {
				level = s.Level
			}
		}
	}
	var out []Section
	for _, s := range r.All {
		if s.Level == level || (s.Canon != "" && s.Level > level) {
			out = append(out, s)
		}
	}
	return out
}

// HasHeadings says whether the text has a heading that names a report
// section: it is a report, not a status line.
func HasHeadings(text string) bool {
	for _, s := range Parse(text).All {
		if s.Canon != "" {
			return true
		}
	}
	return false
}

// SummaryText is the first paragraph of the Summary section, on one line
// and cut to max runes ("…" added); "" when there is none.
func SummaryText(text string, max int) string {
	s, ok := Parse(text).Find(Summary)
	if !ok {
		return ""
	}
	var para []string
	fence := false
	for _, l := range s.Own() {
		t := strings.TrimSpace(l)
		if isFence(l) {
			fence = !fence
		}
		if t == "" && !fence {
			if len(para) > 0 {
				break
			}
			continue
		}
		para = append(para, t)
	}
	out := strings.Join(strings.Fields(strings.Join(para, " ")), " ")
	if r := []rune(out); max > 0 && len(r) > max {
		out = string(r[:max]) + "…"
	}
	return out
}

// Problems lists what the text lacks of the fixed format, in words a
// worker can act on: a section missing, a heading at another level than
// "##", Verification without its groups, a decisions section with prose
// and no decision. nil when the report is in shape.
func Problems(text string) []string {
	r := Parse(text)
	var missing []string
	for _, name := range Sections {
		if _, ok := r.Find(name); !ok {
			missing = append(missing, name)
		}
	}
	var probs []string
	if len(missing) > 0 {
		probs = append(probs, "missing ## "+strings.Join(missing, ", ## "))
	}
	probs = append(probs, Warnings(text)...)
	if unreadableDecisions(text) {
		probs = append(probs, decisionsProblem)
	}
	return probs
}

// Warnings is the part of Problems that never stops a report: a heading at
// another level than "##", and Verification without its groups.
func Warnings(text string) []string {
	r := Parse(text)
	var level []string
	for _, name := range Sections {
		if s, ok := r.Find(name); ok && s.Level != 2 {
			level = append(level, name)
		}
	}
	var probs []string
	if len(level) > 0 {
		probs = append(probs, "write the heading(s) "+strings.Join(level, ", ")+" with ## (level 2)")
	}
	if s, ok := r.Find(Verification); ok {
		body := strings.ToLower(strings.Join(s.Lines, "\n"))
		var gone []string
		for _, g := range VerifyGroups {
			if !strings.Contains(body, strings.ToLower(g)) {
				gone = append(gone, g)
			}
		}
		if len(gone) > 0 {
			probs = append(probs, "Verification does not name the group(s) "+strings.Join(gone, ", ")+" (group it as Verified live / Unit tests only / Not verified; say \"none\" for an empty group)")
		}
	}
	return probs
}

const decisionsProblem = "Decisions for the user has no numbered or bulleted decision: write each as \"1. Question?\" with its choices indented under it, or \"None.\""

// unreadableDecisions says whether the text has a decisions section with
// words in it and no decision the hub can read.
func unreadableDecisions(text string) bool {
	d := Decisions(text)
	return d.Found && d.Unparsed && strings.TrimSpace(d.Raw) != ""
}

// Refusals is the part of Problems that stops a report (`comebye report`,
// and the hub when the request asks it to check): a section missing, or a
// decisions section with no decision the hub can read. A heading at another
// level and the Verification groups stay warnings. A landing report needs
// no decisions section (the land prompt does not ask for one), but one it
// has must be readable. nil when the report may be recorded.
func Refusals(text string, landing bool) []string {
	return RefusalsWith(text, landing, false)
}

// RefusalsWith is Refusals for a report whose decisions may come as fields
// (`comebye report --fields`): with fieldDecisions the decisions section
// is neither required nor read, since the fields carry the decisions and
// the text only refers to them.
func RefusalsWith(text string, landing, fieldDecisions bool) []string {
	r := Parse(text)
	var missing []string
	for _, name := range Sections {
		if _, ok := r.Find(name); !ok && !((landing || fieldDecisions) && name == DecisionsFor) {
			missing = append(missing, name)
		}
	}
	var probs []string
	if len(missing) > 0 {
		probs = append(probs, "missing ## "+strings.Join(missing, ", ## ")+" (add each one; write \"None.\" under a section with nothing to say)")
	}
	if !fieldDecisions && unreadableDecisions(text) {
		probs = append(probs, decisionsProblem)
	}
	return probs
}

// RefusalMessage is what a refused report's sender reads: what to fix, and
// the override that always goes through.
func RefusalMessage(probs []string) string {
	return "the report was not recorded: it is not in the handoff's format: " + strings.Join(probs, "; ") +
		". Fix it and send it again with `comebye report -`. If you were told to use another format, or cannot fix it, send it unchanged with `comebye report --as-is -`: it is recorded, and the requester is told it was sent as is and to read it themselves."
}

// A worker that goes idle while a background task still runs looks, to the
// hub's idle-after-working guess, like a worker that finished; its captured
// "report" is then a status line ("the test run is still going").
// LooksLikeProgress tells such a line from a report. It is a word test, so
// it may only delay a guessed notice (the hub holds one for at most 15
// minutes), never decide anything.
const (
	progressMaxLines = 4
	progressMaxBytes = 500
)

var progressWordsRE = regexp.MustCompile(`(?i)\b(still|in progress|running|waiting|monitor(ing)?|background|in the background|not (yet )?(done|finished|complete)|will (report|finish|continue|check|follow)|once (it|the|that|they)|until|meanwhile|checking)\b`)

// LooksLikeProgress says whether a text reads as a status line: short, no
// report heading, and worded as something still going on.
func LooksLikeProgress(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || len(t) > progressMaxBytes || HasHeadings(t) {
		return false
	}
	if strings.Count(t, "\n")+1 > progressMaxLines {
		return false
	}
	return progressWordsRE.MatchString(t)
}
