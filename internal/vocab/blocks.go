package vocab

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Block returns the quoted strings in the marked block NAME of src: the
// lines between a comment holding "vocab:begin NAME" and one holding
// "vocab:end NAME". The comment may be // or #, so the same markers work in
// JavaScript and Python. It is for tests that compare a copy of a list in
// another language with its Go definition; a missing or doubled block is an
// error.
func Block(src, name string) ([]string, error) {
	begin, end := "vocab:begin "+name, "vocab:end "+name
	var out []string
	in, seen := false, 0
	for _, ln := range strings.Split(src, "\n") {
		t := strings.TrimSpace(ln)
		isComment := strings.HasPrefix(t, "//") || strings.HasPrefix(t, "#")
		switch {
		case isComment && markerIs(t, begin):
			if in {
				return nil, fmt.Errorf("vocab block %s: begins twice", name)
			}
			in = true
			seen++
		case isComment && markerIs(t, end):
			if !in {
				return nil, fmt.Errorf("vocab block %s: ends before it begins", name)
			}
			in = false
		case in && !isComment:
			for _, m := range quotedRE.FindAllString(ln, -1) {
				s, err := unquote(m)
				if err != nil {
					return nil, fmt.Errorf("vocab block %s: %s: %v", name, m, err)
				}
				out = append(out, s)
			}
		}
	}
	switch {
	case seen == 0:
		return nil, fmt.Errorf("vocab block %s: not found", name)
	case seen > 1:
		return nil, fmt.Errorf("vocab block %s: found %d times", name, seen)
	case in:
		return nil, fmt.Errorf("vocab block %s: never ends", name)
	}
	return out, nil
}

// markerIs: the comment line t holds marker as a whole word (so
// "vocab:begin ids" is not "vocab:begin ids-more").
func markerIs(t, marker string) bool {
	i := strings.Index(t, marker)
	if i < 0 {
		return false
	}
	rest := t[i+len(marker):]
	return rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == ':' || rest[0] == '('
}

// quotedRE: a double- or single-quoted string with no escapes but \\ and \".
var quotedRE = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'`)

func unquote(s string) (string, error) {
	if s[0] == '\'' {
		s = `"` + strings.ReplaceAll(s[1:len(s)-1], `"`, `\"`) + `"`
	}
	return strconv.Unquote(s)
}
