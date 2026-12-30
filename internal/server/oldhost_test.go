package server

import (
	"strings"
	"testing"
)

// olderHostNote checks a hub message that may reach a host on an older build,
// which knows only the old command names: it gives the new one and the old.
func olderHostNote(t *testing.T, text, now, old string) {
	t.Helper()
	before, after, ok := strings.Cut(text, "older comebye")
	if !ok || !strings.Contains(before, "`"+now) {
		t.Errorf("want `%s ...` and then a note for an older comebye: %s", now, text)
		return
	}
	// The old name stands in the note's brackets or clause, before or after
	// the words "older comebye".
	if !strings.Contains(before, "`"+old) && !strings.Contains(after, "`"+old) {
		t.Errorf("the note for an older comebye does not name `%s`: %s", old, text)
	}
}
