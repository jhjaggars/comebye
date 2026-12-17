package report

import (
	"regexp"
	"strings"
)

// A task brief (the handoff's prompt to a worker) is read here too, for the
// summariser's anchor: its title, its Intent section, and whether a text has
// the brief's own headings at all.

var (
	briefTitleRE   = regexp.MustCompile(`(?m)^#\s+(.+?)\s*$`)
	briefHeadingRE = regexp.MustCompile(`(?m)^#{1,2}\s+`)
	briefIntentRE  = regexp.MustCompile(`(?m)^##\s+Intent\s*$`)
)

// BriefTask is a task brief's title (its first "# " heading) and its Intent
// section (from "## Intent" to the next "# " or "## " heading), trimmed; ""
// for either that is missing.
func BriefTask(brief string) (title, intent string) {
	if m := briefTitleRE.FindStringSubmatch(brief); m != nil {
		title = m[1]
	}
	if loc := briefIntentRE.FindStringIndex(brief); loc != nil {
		rest := brief[loc[1]:]
		if h := briefHeadingRE.FindStringIndex(rest); h != nil {
			rest = rest[:h[0]]
		}
		intent = strings.TrimSpace(rest)
	}
	return title, intent
}

// HasBriefHeadings says whether a text has a task brief's own headings: a
// "## Your task" or "## Intent" line after the first, or "## Your task" first.
func HasBriefHeadings(s string) bool {
	return strings.Contains(s, "\n## Your task") || strings.Contains(s, "\n## Intent") ||
		strings.HasPrefix(strings.TrimSpace(s), "## Your task")
}
