package summary

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/transcript"
)

// AnchorWindow is how far back the owner's own words are looked for.
const AnchorWindow = 3 * time.Hour

// MaxAnchor caps the anchor text.
const MaxAnchor = 3000

const (
	maxTitle  = 200
	maxIntent = 1500
	maxWords  = 500 // one message of the owner's
)

// Anchor is what the owner asked for, in their own words: the task's title
// and Intent (from the handoff; empty for an agent with none), the owner's
// own messages to the agent in the last AnchorWindow, and their words relayed
// to it (a to-do answer the hub typed, "the user said …" from a coordinator).
// Hub notices and to-do boilerplate are left out. Every piece is masked
// before it is cut; over MaxAnchor, the oldest of the owner's words go first.
func Anchor(title, intent string, msgs []transcript.Message, now time.Time) string {
	var head []string
	if t := clean(title, maxTitle); t != "" {
		head = append(head, "Task: "+t)
	}
	if in := cleanBlock(intent, maxIntent); in != "" {
		head = append(head, "Intent: "+in)
	}
	var words []string
	since := now.Add(-AnchorWindow)
	for _, m := range msgs {
		at, ok := parseTime(m.Time)
		if !ok || at.Before(since) || m.Kind != "user" {
			continue
		}
		who, text := ownerWords(m)
		if text == "" {
			continue
		}
		words = append(words, fmt.Sprintf("%s, %s: %s", who, ago(now, at), text))
	}
	size := 0
	for _, h := range head {
		size += len(h) + 1
	}
	keep := len(words)
	for keep > 0 {
		n := 0
		for _, w := range words[len(words)-keep:] {
			n += len(w) + 1
		}
		if size+n <= MaxAnchor {
			break
		}
		keep--
	}
	all := append(head, words[len(words)-keep:]...)
	if len(all) == 0 {
		return ""
	}
	return clip(strings.Join(all, "\n"), MaxAnchor)
}

var (
	relayWordsRE   = regexp.MustCompile(`(?s)Their words:\s*(.*?)(?:\n\s*This is the user's own answer|\z)`)
	relayChoiceRE  = regexp.MustCompile(`(?s)Their choices so far:\s*(.*?)(?:\n\s*\n|\z)`)
	relayedOwnerRE = regexp.MustCompile(`(?i)\b(?:the )?(?:user|owner)(?:'s)? (?:said|says|wrote|asked|answered|replied|wants|words)\b`)
)

// ownerWords is who said a user message and its words, if they are the
// owner's; "" for a hub notice, a brief, a command, or a relay with none.
func ownerWords(m transcript.Message) (who, text string) {
	switch m.Origin {
	case "", "user", "app":
		t := strings.TrimSpace(m.Text)
		if IsBrief(t) || strings.HasPrefix(t, "/") || strings.HasPrefix(t, "! ") || strings.HasPrefix(t, "[image") {
			return "", ""
		}
		return "The owner", clean(t, maxWords)
	case "relay":
		if p := relayWordsRE.FindStringSubmatch(m.Text); p != nil {
			return "The owner's answer to a to-do, relayed", clean(p[1], maxWords)
		}
		if p := relayChoiceRE.FindStringSubmatch(m.Text); p != nil {
			return "The owner's choices on a to-do set, relayed", clean(p[1], maxWords)
		}
	case "agent":
		if loc := relayedOwnerRE.FindStringIndex(m.Text); loc != nil {
			return "The owner's words, relayed by a coordinator", clean(m.Text[loc[0]:], maxWords)
		}
	}
	return "", ""
}

// cleanBlock is clean for text whose line breaks matter little: masked, white
// space folded, cut.
func cleanBlock(s string, n int) string { return clean(s, n) }

var (
	titleRE   = regexp.MustCompile(`(?m)^#\s+(.+?)\s*$`)
	headingRE = regexp.MustCompile(`(?m)^#{1,2}\s+`)
	intentRE  = regexp.MustCompile(`(?m)^##\s+Intent\s*$`)
)

// TaskOf reads a task brief's title (its first "# " heading) and its Intent
// section (from "## Intent" to the next heading), for Anchor.
func TaskOf(brief string) (title, intent string) {
	if m := titleRE.FindStringSubmatch(brief); m != nil {
		title = m[1]
	}
	if loc := intentRE.FindStringIndex(brief); loc != nil {
		rest := brief[loc[1]:]
		if h := headingRE.FindStringIndex(rest); h != nil {
			rest = rest[:h[0]]
		}
		intent = strings.TrimSpace(rest)
	}
	return title, intent
}
