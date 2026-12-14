package vocab

import (
	"encoding/json"
	"strings"
)

// JSONContextMessage is the refusal for a to-do context (or a page note's
// details) that is a JSON object. The app shows a context as Markdown, so an
// object such as {"kind": "action", "text": "…", "detail": "…"} reaches the
// user as braces, keys and literal \n. Agents read the message and retry, so
// it says exactly what to send instead.
const JSONContextMessage = `the context is a JSON object, but it must be plain Markdown: the app shows it as written, braces, keys and \n included. ` +
	`Send the Markdown text itself (the question goes in the question, choices in options), e.g. --context - with the Markdown on standard input`

// IsJSONObject reports whether s, trimmed, is a whole JSON object. Markdown
// that merely contains braces (a code block, a sentence with {x}, an
// object inside a fenced block) is not one: only text that starts with {,
// ends with } and parses as an object is.
func IsJSONObject(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' {
		return false
	}
	var m map[string]json.RawMessage
	return json.Unmarshal([]byte(s), &m) == nil
}
