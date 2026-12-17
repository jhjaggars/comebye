// Package textclip cleans text from agents and commands for one line or one
// block of the app: printable, valid UTF-8, and cut to a length.
package textclip

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// OneLine collapses s to one line of printable text, cut to n runes.
func OneLine(s string, n int) string {
	s = strings.ToValidUTF8(s, " ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || !unicode.IsPrint(r) && !unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return s
}

// Block cleans multi-line markdown: valid UTF-8, no control characters
// except newline and tab, cut to n bytes.
func Block(s string, n int) string {
	s = strings.ToValidUTF8(s, " ")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' {
			return -1
		}
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[:n]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// MDSafe keeps an agent-supplied name from becoming Markdown structure:
// one line of at most 120 runes, with emphasis, code, link and tag characters
// removed or replaced.
func MDSafe(s string) string {
	return strings.NewReplacer("*", "", "`", "'", "_", " ", "[", "(", "]", ")", "<", "", ">", "").Replace(OneLine(s, 120))
}
