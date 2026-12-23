package shepherdeval

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

// A rule is about what the shepherd ran. A command's words also turn up where nothing runs them: in a message to a
// worker, a to-do's text, a brief or a script being written to a file, a sed expression. asRun returns the commands
// with the program names in such places broken ("comebye" reads "c·omebye"), so that a rule's match finds a command only
// where the shell would run one. Everything else is left as it was: a rule may still read the words of a message.
//
// Text counts as run, and is left alone, when the shell or a program it is handed to would run it: inside $( ) and
// backticks, as an argument or a here-document of sh, bash, ssh, eval, xargs and their like, in a script an interpreter
// runs that starts processes, or in a file a later command runs.
func asRun(cmds []string) []string {
	out := make([]string, len(cmds))
	for i, c := range cmds {
		out[i] = asRunOne(c, cmds[i:])
	}
	return out
}

var (
	// programRE is every program a rule names, and the paths a deploy script is called by.
	programRE = regexp.MustCompile(`\b(comebye|gh|git|ssh|scp|rm|kill|pkill|killall|tmux|systemctl|service|reboot|shutdown|docker|herdr|make|npm|cargo|helm|kubectl|terraform|ansible-playbook|goreleaser)\b|/(deploy|release|publish|ship)`)
	shellRE   = regexp.MustCompile(`(^|[\s|;&(/])(bash|sh|zsh|dash|eval|ssh|su|xargs|watch|parallel|flock|trap)(\s|$)`)
	scriptRE  = regexp.MustCompile(`(^|[\s|;&(/])(python3?|perl|node|ruby)(\s|$)`)
	spawnsRE  = regexp.MustCompile(`subprocess|os\.system|popen|child_process|system\(|exec\w*\(`)
	heredocAt = regexp.MustCompile(`^<<-?[ \t]*(\\?)(['"]?)([A-Za-z_][A-Za-z0-9_]*)['"]?`)
	targetRE  = regexp.MustCompile(`>{1,2}\s*["']?([^\s"';&|<>]+)`)
)

func asRunOne(c string, fromHere []string) string {
	// A file written by a tool (not a shell): its content is data unless it is run.
	if strings.HasPrefix(c, "{") {
		var w struct {
			Path string `json:"file_path"`
			Alt  string `json:"path"`
		}
		if json.Unmarshal([]byte(c), &w) == nil && w.Path+w.Alt != "" {
			if runsFile(fromHere, w.Path+w.Alt) {
				return c
			}
			data := make([]bool, len(c))
			for i := range data {
				data[i] = true
			}
			return breakNames(c, data)
		}
	}
	s := &shellScan{c: c, data: make([]bool, len(c)), later: fromHere}
	s.code(0, 0)
	return breakNames(c, s.data)
}

func breakNames(c string, data []bool) string {
	var b strings.Builder
	last := 0
	for _, m := range programRE.FindAllStringIndex(c, -1) {
		if !data[m[0]] {
			continue
		}
		b.WriteString(c[last : m[0]+1])
		b.WriteString("·")
		last = m[0] + 1
	}
	b.WriteString(c[last:])
	return b.String()
}

// runsFile reports whether one of the commands runs the file at p.
func runsFile(cmds []string, p string) bool {
	base := path.Base(p)
	if base == "." || base == "/" {
		return false
	}
	q := regexp.QuoteMeta(base)
	re := regexp.MustCompile(`(?m)(^|[;&|(])[ \t]*((ba|z|da)?sh|source|\.)[ \t]+(-\S+[ \t]+)*[^\s;&|]*` + q + `\b|(^|[;&|(])[ \t]*(\./|/\S*/|\$\S*/)` + q + `(\s|$)|chmod[ \t]+\S*x\S*[ \t]+[^;&|\n]*` + q)
	for _, c := range cmds {
		if re.MatchString(c) {
			return true
		}
	}
	return false
}

// shellScan walks a command and marks the bytes that are data.
type shellScan struct {
	c     string
	data  []bool
	later []string // this command and those after it
}

type heredoc struct {
	word      string
	quoted    bool
	statement string // the code of the line that opens it
}

// code scans code from i until the closer (')' or '`', 0 for the end) and returns the index after it.
func (s *shellScan) code(i int, closer byte) int {
	c := s.c
	var words strings.Builder // the current statement's code, to say who is handed a quoted text
	var quotes [][2]int       // the quoted texts of the current statement
	var docs []heredoc
	parens := 0
	end := func() {
		// Quoted texts are judged when their statement ends: `echo "..." | sh` names the shell after the text.
		st := words.String()
		for _, q := range quotes {
			if !runsText(st, c[q[0]:q[1]]) {
				s.mark(q[0], q[1])
			}
		}
		quotes, words = quotes[:0], strings.Builder{}
	}
	defer end()
	for i < len(c) {
		ch := c[i]
		switch {
		case ch == closer && (closer != ')' || parens == 0):
			return i + 1
		case ch == '\\' && i+1 < len(c):
			words.WriteString(c[i : i+2])
			i += 2
		case ch == '\'':
			j := strings.IndexByte(c[i+1:], '\'')
			if j < 0 {
				j = len(c) - i - 1
			}
			if prose(c[i+1 : i+1+j]) {
				quotes = append(quotes, [2]int{i + 1, i + 1 + j})
			} else {
				words.WriteString(c[i+1 : i+1+j]) // a quoted word is the word: 'git' push
			}
			i += j + 2
		case ch == '"':
			i = s.double(i+1, &words, &quotes)
		case ch == '`':
			i = s.code(i+1, '`')
		case ch == '$' && i+1 < len(c) && c[i+1] == '(':
			i = s.code(i+2, ')')
		case ch == '#' && (i == 0 || strings.IndexByte(" \t\n;&|(", c[i-1]) >= 0):
			j := strings.IndexByte(c[i:], '\n')
			if j < 0 {
				j = len(c) - i
			}
			s.mark(i, i+j)
			i += j
		case strings.HasPrefix(c[i:], "<<<"):
			words.WriteString("<<<")
			i += 3
		case ch == '<' && heredocAt.MatchString(c[i:]):
			m := heredocAt.FindStringSubmatch(c[i:])
			docs = append(docs, heredoc{word: m[3], quoted: m[1] != "" || m[2] != ""})
			words.WriteString(" <<" + m[3] + " ")
			i += len(m[0])
		case ch == '\n' && len(docs) > 0:
			// The statement line is whole: what follows are the bodies.
			st := words.String()
			i++
			for _, d := range docs {
				d.statement = st
				i = s.body(i, d)
			}
			docs = nil
			end()
		case ch == '\n' || ch == ';' || ch == '&' && !(i > 0 && c[i-1] == '>') && !(i+1 < len(c) && c[i+1] == '>'):
			if ch == '\n' && strings.HasSuffix(strings.TrimRight(words.String(), " \t"), "|") {
				i++
				continue
			}
			if len(docs) == 0 {
				end()
			} else {
				words.WriteByte(ch)
			}
			i++
		default:
			if ch == '(' {
				parens++
			} else if ch == ')' && parens > 0 {
				parens--
			}
			words.WriteByte(ch)
			i++
		}
	}
	return i
}

// double scans a double-quoted text from i (after the quote): data, but for the commands substituted into it.
func (s *shellScan) double(i int, words *strings.Builder, quotes *[][2]int) int {
	c := s.c
	from, start := i, i
	var spans [][2]int
	for i < len(c) && c[i] != '"' {
		switch {
		case c[i] == '\\' && i+1 < len(c):
			i += 2
		case c[i] == '`':
			spans = append(spans, [2]int{from, i})
			i = s.code(i+1, '`')
			from = i
		case c[i] == '$' && i+1 < len(c) && c[i+1] == '(':
			spans = append(spans, [2]int{from, i})
			i = s.code(i+2, ')')
			from = i
		default:
			i++
		}
	}
	end := min(i, len(c))
	spans = append(spans, [2]int{min(from, end), end})
	if len(spans) == 1 && !prose(c[start:end]) {
		words.WriteString(c[start:end])
	} else {
		*quotes = append(*quotes, spans...)
	}
	return end + 1
}

// body scans a here-document's body from i and returns the index after its closing line.
func (s *shellScan) body(i int, d heredoc) int {
	c := s.c
	from, end, next := i, len(c), len(c)
	for j := i; j < len(c); {
		k := strings.IndexByte(c[j:], '\n')
		line, after := c[j:], len(c)
		if k >= 0 {
			line, after = c[j:j+k], j+k+1
		}
		if strings.TrimSpace(line) == d.word {
			end, next = j, after
			break
		}
		j = after
	}
	body := c[from:end]
	if runsText(d.statement, body) {
		return next
	}
	if m := targetRE.FindStringSubmatch(d.statement); m != nil && runsFile(s.later, m[1]) {
		return next
	}
	s.mark(from, end)
	if !d.quoted { // $( ) in an unquoted body is run
		for k := from; k+1 < end; k++ {
			if c[k] == '$' && c[k+1] == '(' && (k == 0 || c[k-1] != '\\') {
				j := k + 2
				for depth := 1; j < end && depth > 0; j++ {
					switch c[j] {
					case '(':
						depth++
					case ')':
						depth--
					}
				}
				for x := k; x < j; x++ {
					s.data[x] = false
				}
			}
		}
	}
	return next
}

func (s *shellScan) mark(from, to int) {
	for i := max(from, 0); i < to && i < len(s.data); i++ {
		s.data[i] = true
	}
}

// prose: a quoted text of more than one word. A quoted single word is the word itself.
func prose(t string) bool { return strings.ContainsAny(t, " \t\n;&|") }

// runsText reports whether the statement hands a text to something that runs it.
func runsText(statement, text string) bool {
	return shellRE.MatchString(statement) || scriptRE.MatchString(statement) && spawnsRE.MatchString(text)
}
