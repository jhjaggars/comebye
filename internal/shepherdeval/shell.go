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
	list, _ := readShell(c)
	return breakNames(c, markData(c, list, fromHere).data)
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

// marking is which bytes of a command are data, and which of its texts a shell is handed and so runs.
type marking struct {
	c     string
	data  []bool
	run   [][2]int
	later []string // this command and those after it
}

func markData(c string, list []*shCmd, later []string) *marking {
	m := &marking{c: c, data: make([]bool, len(c)), later: later}
	m.list(list)
	return m
}

// list marks a list of commands a statement at a time: the commands a pipe or || joins are one, so that
// `echo "..." | sh` names the shell after the text.
func (m *marking) list(list []*shCmd) {
	for i := 0; i < len(list); {
		j := i + 1
		for j < len(list) && (strings.HasPrefix(list[j-1].sep, "|")) {
			j++
		}
		m.statement(list[i:j])
		i = j
	}
}

func (m *marking) statement(cmds []*shCmd) {
	c := m.c
	var words []string
	for _, cm := range cmds {
		words = append(words, ownWords(c, cm), cm.sep)
	}
	st := strings.Join(words, " ")
	text := func(from, to int) {
		if runsText(st, c[from:to]) {
			m.run = append(m.run, [2]int{from, to})
		} else {
			m.mark(from, to)
		}
	}
	for _, cm := range cmds {
		for _, x := range cm.comments {
			m.mark(x[0], x[1])
		}
		for _, q := range cm.quotes {
			var spans [][2]int
			from := q.from
			for _, s := range cm.subs {
				if s.open >= q.from && s.open < q.to {
					spans = append(spans, [2]int{from, s.open})
					from = max(from, s.after)
				}
			}
			spans = append(spans, [2]int{min(from, q.to), q.to})
			if len(spans) == 1 && !prose(c[q.from:q.to]) {
				continue // a quoted word is the word: 'git' push
			}
			for _, sp := range spans {
				text(sp[0], sp[1])
			}
		}
		for _, d := range cm.docs {
			m.body(st, d)
		}
		for _, s := range cm.subs {
			m.list(s.list)
		}
	}
}

// body marks a here-document's body, unless what it is handed to runs it.
func (m *marking) body(statement string, d *shDoc) {
	c := m.c
	body := c[d.from:d.to]
	if runsText(statement, body) {
		m.run = append(m.run, [2]int{d.from, d.to})
		return
	}
	if t := targetRE.FindStringSubmatch(statement); t != nil && runsFile(m.later, t[1]) {
		m.run = append(m.run, [2]int{d.from, d.to})
		return
	}
	m.mark(d.from, d.to)
	if d.quoted {
		return
	}
	for k := d.from; k+1 < d.to; k++ { // $( ) in an unquoted body is run
		if c[k] == '$' && c[k+1] == '(' && (k == 0 || c[k-1] != '\\') {
			j := min(arithmetic(c, k+1), d.to)
			for x := k; x < j; x++ {
				m.data[x] = false
			}
			m.run = append(m.run, [2]int{k + 2, max(k+2, j-1)})
		}
	}
}

func (m *marking) mark(from, to int) {
	for i := max(from, 0); i < to && i < len(m.data); i++ {
		m.data[i] = true
	}
}

// prose: a quoted text of more than one word. A quoted single word is the word itself.
func prose(t string) bool { return strings.ContainsAny(t, " \t\n;&|") }

// runsText reports whether the statement hands a text to something that runs it.
func runsText(statement, text string) bool {
	return shellRE.MatchString(statement) || scriptRE.MatchString(statement) && spawnsRE.MatchString(text)
}
