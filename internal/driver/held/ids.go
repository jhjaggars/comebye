package held

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
)

// NewRequestID is a fresh control request id.
func NewRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "comebye-" + hex.EncodeToString(b)
}

// NewSessionID is a fresh session id (a version 4 UUID, which
// claude's --session-id requires).
func NewSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// Line is v as one line of JSON.
func Line(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only maps and strings
	}
	return string(b)
}

// NewMessageID is a fresh message id (a version 4 UUID).
func NewMessageID() string { return NewSessionID() }

var messageIDRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidMessageID reports whether id can be a message's: a UUID in lower case.
func ValidMessageID(id string) bool { return messageIDRE.MatchString(id) }

// OneLine is s on one line, cut to n runes.
func OneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// ShellWords are words as one command line of a shell.
func ShellWords(words ...string) string {
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}
