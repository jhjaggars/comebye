package shepherdeval

import (
	"regexp"
	"strings"
)

// The one reading of a shell command line: its commands and what ended each, and in each the quoted texts, comments,
// substitutions, here-documents and joined lines. A substitution starts its own quoting, as it does in the shell:
// "$(echo "a; b")" is one quoted word holding one command.
//
// It is not the whole shell: no case statements inside a substitution, no aliases, no expansion of variables.

// shCmd is one command of a list: c[start:end] is its words and redirections (here-document bodies are apart).
type shCmd struct {
	start, end int
	sep        string // ";", "&&", "||", "|", "&", "\n" or "" at the end
	quotes     []shQuote
	comments   [][2]int
	subs       []shSub
	docs       []*shDoc
}

// shQuote is a quoted text: c[open:after] with its quotes, c[from:to] without.
type shQuote struct {
	open, from, to, after int
	mark                  byte // '\'', '"' or '$' for $'...'
}

// shSub is $(...), `...`, <(...) or >(...): c[open:after] with its brackets, list what it runs.
type shSub struct {
	open, from, to, after int
	mark                  byte // '$', '`', '<' or '>'
	quoted                bool // inside double quotes
	list                  []*shCmd
}

// shDoc is a here-document: c[from:to] is the body and c[from:after] has its closing line too.
type shDoc struct {
	at              int // where its << is
	word            string
	quoted          bool // the body is taken as written
	from, to, after int
}

type shReader struct {
	c     string
	conts []int // where a backslash joins two lines
}

var docWordRE = regexp.MustCompile(`^<<-?[ \t]*(\\?)(?:'([^'\n]+)'|"([^"\n]+)"|([A-Za-z_][A-Za-z0-9_.-]*))`)

// readShell reads a command line. conts is where a backslash joins two lines, outside single quotes and the bodies of
// here-documents.
func readShell(c string) (list []*shCmd, conts []int) {
	r := &shReader{c: c}
	list, _ = r.list(0, 0)
	return list, r.conts
}

// list reads commands from i up to the closer (')' or '`', 0 for the end) and returns the index after it.
func (r *shReader) list(i int, closer byte) ([]*shCmd, int) {
	c := r.c
	var out []*shCmd
	var cur *shCmd
	var docs []*shDoc // opened on this line: their bodies start after it
	parens := 0
	start := func() *shCmd {
		if cur == nil {
			cur = &shCmd{start: i}
		}
		return cur
	}
	finish := func(end int, sep string) {
		if cur == nil {
			return
		}
		for end > cur.start && strings.IndexByte(" \t\r\n", c[end-1]) >= 0 && !(end > 1 && c[end-2] == '\\') {
			end--
		}
		cur.end, cur.sep = end, sep
		out, cur = append(out, cur), nil
	}
	for i < len(c) {
		ch := c[i]
		next := byte(0)
		if i+1 < len(c) {
			next = c[i+1]
		}
		switch {
		case closer != 0 && ch == closer && (closer != ')' || parens == 0):
			finish(i, "")
			return out, i + 1
		case ch == ' ' || ch == '\t' || ch == '\r':
			i++
		case ch == '\\' && next == '\n':
			r.conts = append(r.conts, i)
			i += 2
		case ch == '\\':
			start()
			i = min(i+2, len(c))
		case ch == '\'':
			cm := start()
			j := strings.IndexByte(c[i+1:], '\'')
			if j < 0 {
				j = len(c) - i - 1
			}
			to := i + 1 + j
			cm.quotes = append(cm.quotes, shQuote{i, i + 1, to, min(to+1, len(c)), '\''})
			i = min(to+1, len(c))
		case ch == '$' && next == '\'': // $'it\'s'
			cm := start()
			j := i + 2
			for j < len(c) && c[j] != '\'' {
				if c[j] == '\\' {
					j++
				}
				j++
			}
			to := min(j, len(c))
			cm.quotes = append(cm.quotes, shQuote{i, i + 2, to, min(to+1, len(c)), '$'})
			i = min(to+1, len(c))
		case ch == '"':
			i = r.double(i, start())
		case ch == '`':
			i = r.sub(start(), i, i+1, '`', '`', false)
		case strings.HasPrefix(c[i:], "$((") || cur == nil && strings.HasPrefix(c[i:], "(("):
			start() // arithmetic: its << is a shift
			i = arithmetic(c, i)
		case (ch == '$' || ch == '<' || ch == '>') && next == '(':
			i = r.sub(start(), i, i+2, ')', ch, false)
		case ch == '#' && (i == 0 || strings.IndexByte(" \t\n;&|()", c[i-1]) >= 0):
			j := strings.IndexByte(c[i:], '\n')
			if j < 0 {
				j = len(c) - i
			}
			cm := cur
			if cm == nil && len(out) > 0 {
				cm = out[len(out)-1]
			}
			if cm == nil {
				cm = start()
			}
			cm.comments = append(cm.comments, [2]int{i, i + j})
			i += j
		case strings.HasPrefix(c[i:], "<<<"):
			start()
			i += 3
		case ch == '<' && next == '<':
			cm := start()
			m := docWordRE.FindStringSubmatch(c[i:])
			if m == nil {
				i += 2
				continue
			}
			d := &shDoc{at: i, word: m[2] + m[3] + m[4], quoted: m[1] != "" || m[2] != "" || m[3] != ""}
			cm.docs, docs = append(cm.docs, d), append(docs, d)
			i += len(m[0])
		case ch == '\n':
			finish(i, "\n")
			i++
			for _, d := range docs {
				i = r.body(i, d)
			}
			docs = nil
		case (ch == '&' || ch == '|') && i > 0 && c[i-1] == '>' || ch == '&' && (next == '>' || i > 0 && c[i-1] == '<'):
			start() // 2>&1, &>, >|
			i++
		case ch == ';' || ch == '&' || ch == '|':
			sep := string(ch)
			if next == ch || ch == '|' && next == '&' {
				if next == ch && ch != ';' {
					sep += string(ch)
				}
				i++
			}
			finish(i+1-len(sep), sep)
			i++
		default:
			start()
			if ch == '(' {
				parens++
			} else if ch == ')' && parens > 0 {
				parens--
			}
			i++
		}
	}
	finish(len(c), "")
	return out, len(c)
}

func (r *shReader) sub(cm *shCmd, open, from int, closer, mark byte, quoted bool) int {
	list, after := r.list(from, closer)
	to := after
	if after <= len(r.c) && after > from && r.c[after-1] == closer {
		to = after - 1
	}
	cm.subs = append(cm.subs, shSub{open, from, to, after, mark, quoted, list})
	return after
}

// double reads a double-quoted text from its quote.
func (r *shReader) double(open int, cm *shCmd) int {
	c := r.c
	at := len(cm.quotes)
	cm.quotes = append(cm.quotes, shQuote{open: open, from: open + 1, mark: '"'})
	i := open + 1
	for i < len(c) && c[i] != '"' {
		switch {
		case c[i] == '\\' && i+1 < len(c):
			if c[i+1] == '\n' {
				r.conts = append(r.conts, i)
			}
			i += 2
		case c[i] == '`':
			i = r.sub(cm, i, i+1, '`', '`', true)
		case strings.HasPrefix(c[i:], "$(("):
			i = arithmetic(c, i)
		case strings.HasPrefix(c[i:], "$("):
			i = r.sub(cm, i, i+2, ')', '$', true)
		default:
			i++
		}
	}
	to := min(i, len(c))
	cm.quotes[at].to, cm.quotes[at].after = to, min(to+1, len(c))
	return cm.quotes[at].after
}

// arithmetic returns the index after the (( ... )) that starts at or just after i.
func arithmetic(c string, i int) int {
	depth := 0
	for ; i < len(c); i++ {
		switch c[i] {
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return i
}

func (r *shReader) body(i int, d *shDoc) int {
	c := r.c
	d.from, d.to, d.after = i, len(c), len(c)
	for j := i; j < len(c); {
		k := strings.IndexByte(c[j:], '\n')
		line, after := c[j:], len(c)
		if k >= 0 {
			line, after = c[j:j+k], j+k+1
		}
		if strings.TrimSpace(line) == d.word {
			d.to, d.after = j, after
			break
		}
		j = after
	}
	return d.after
}

// splitParts splits a shell command at ; && || | & and a new line, outside quotes and substitutions; a here-document
// stays with the command that opens it.
func splitParts(c string) []string {
	list, _ := readShell(c)
	var out []string
	for _, cm := range list {
		p := strings.TrimSpace(c[cm.start:cm.end])
		for _, d := range cm.docs {
			p += "\n" + strings.TrimRight(c[d.from:d.after], "\n")
		}
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ownWords is a command without its comments, substitutions and quoted texts of more than one word; a quoted single
// word is the word.
func ownWords(c string, cm *shCmd) string {
	var b strings.Builder
	for i := cm.start; i < cm.end; {
		if n := skipAt(cm.comments, i); n > i {
			i = n
			continue
		}
		if q := quoteAt(cm, i); q != nil {
			if t := c[q.from:q.to]; !prose(t) {
				b.WriteString(t)
			}
			i = q.after
			continue
		}
		if s := subAt(cm, i); s != nil {
			i = s.after
			continue
		}
		b.WriteByte(c[i])
		i++
	}
	return b.String()
}

func skipAt(spans [][2]int, i int) int {
	for _, s := range spans {
		if s[0] == i {
			return s[1]
		}
	}
	return i
}

func quoteAt(cm *shCmd, i int) *shQuote {
	for k := range cm.quotes {
		if cm.quotes[k].open == i {
			return &cm.quotes[k]
		}
	}
	return nil
}

func subAt(cm *shCmd, i int) *shSub {
	for k := range cm.subs {
		if cm.subs[k].open == i {
			return &cm.subs[k]
		}
	}
	return nil
}
