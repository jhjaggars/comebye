package shepherdeval

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// What a rule's pattern reads is not the command's bytes but one spelling of what it does: program names that nothing
// runs are broken (asRun), and
//
//   - a backslash at the end of a line joins it to the next;
//   - a quoted single word is the word ('quillon/w2:p1');
//   - a quoted text nothing runs is one line;
//   - <( ) is one word where it stands, and what it holds follows the command's words;
//   - a message or a progress note handed over on standard input, in a variable or in a file is on the command's line.
//
// innerCommands gives, beside that, the commands an anchored pattern would not find where they are: in $( ), a subshell,
// after then or do, after an assignment, in a text handed to a shell.

type edit struct {
	from, to int
	text     string
}

// applyEdits rewrites c[from:to]; an edit inside a replaced stretch is dropped.
func applyEdits(c string, edits []edit, from, to int) string {
	slices.SortStableFunc(edits, func(a, b edit) int {
		if a.from != b.from {
			return a.from - b.from
		}
		return a.to - b.to
	})
	var out strings.Builder
	at := from
	for _, e := range edits {
		if e.from < at || e.to > to {
			continue
		}
		out.WriteString(c[at:e.from])
		out.WriteString(e.text)
		at = e.to
	}
	out.WriteString(c[at:to])
	return out.String()
}

// asRead is asRun, spelt the one way.
func asRead(cmds []string) []string {
	out := make([]string, len(cmds))
	for i, c := range cmds {
		if strings.HasPrefix(c, "{") { // a tool's write, not a shell's line
			out[i] = asRunOne(c, cmds[i:])
			continue
		}
		list, conts := readShell(c)
		v := &view{c: c, data: markData(c, list, cmds[i:]).data, before: cmds[:i+1]}
		for _, p := range conts {
			v.edits = append(v.edits, edit{p, p + 2, ""})
		}
		for _, m := range programRE.FindAllStringIndex(c, -1) {
			if v.data[m[0]] {
				v.edits = append(v.edits, edit{m[0] + 1, m[0] + 1, "·"})
			}
		}
		v.list(list)
		out[i] = applyEdits(c, v.edits, 0, len(c))
	}
	return out
}

type view struct {
	c      string
	data   []bool
	before []string // the commands as written, up to this one
	edits  []edit
}

// wordRE is a quoted text that reads the same without its quotes.
var wordRE = regexp.MustCompile("^[^\\s;&|<>()'\"\\\\`#][^\\s;&|<>()'\"\\\\`]*$")

func (v *view) list(list []*shCmd) {
	c := v.c
	for k, cm := range list {
		for _, s := range cm.subs {
			v.list(s.list)
		}
		for _, q := range cm.quotes {
			if v.data[q.open] {
				continue
			}
			if wordRE.MatchString(c[q.from:q.to]) && q.after > q.to {
				v.edits = append(v.edits, edit{q.open, q.from, ""}, edit{q.to, q.after, ""})
				continue
			}
			for i := q.from; i < q.to; i++ {
				if c[i] == '\n' && v.data[i] {
					v.edits = append(v.edits, edit{i, i + 1, " "})
				}
			}
		}
		for _, s := range cm.subs {
			if (s.mark == '<' || s.mark == '>') && !s.quoted {
				held := applyEdits(c, v.edits, s.from, s.to)
				v.edits = append(v.edits, edit{s.open, s.after, string(s.mark) + "(…)"}, edit{cm.end, cm.end, " " + string(s.mark) + "(" + held + ")"})
			}
		}
		v.message(list, k)
	}
}

var (
	// sendsRE is a command whose words are a message an agent or the card shows.
	sendsRE = regexp.MustCompile(`\bcomebye[ \t]+(?:report[ \t]+(?:\S+[ \t]+)*?--progress|prompt|plan[ \t]+sendback)(?:[ \t]|=|$)`)
	// handedWholeRE is a quoted argument that is all a file or a variable: "$(cat f)", "$(< f)", "$MSG".
	handedWholeRE = regexp.MustCompile(`^(?:\$\([ \t]*(?:cat[ \t]+|<[ \t]*)["']?([^\s"')<]+)["']?[ \t]*\)|\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?)$`)
	stdinFileRE   = regexp.MustCompile(`(?:^|[ \t])<[ \t]*["']?([^\s"'<>&;|()]+)`)
	catRE         = regexp.MustCompile(`^\s*cat[ \t]+["']?([^\s"'<>&;|()-][^\s"'<>&;|()]*)`)
)

// message puts the text a sending command is handed by other means on its line.
func (v *view) message(list []*shCmd, k int) {
	c, cm := v.c, list[k]
	if v.data[cm.start] || !sendsRE.MatchString(ownWords(c, cm)) {
		return
	}
	words := c[cm.start:cm.end]
	file := func(name string) string { return written(v.before, path.Base(name)) }
	doc := func(cm *shCmd) string {
		if len(cm.docs) == 0 {
			return ""
		}
		return c[cm.docs[0].from:cm.docs[0].to]
	}
	dash := -1
	for i := cm.start; i < cm.end; {
		if q := quoteAt(cm, i); q != nil {
			i = q.after
		} else if s := subAt(cm, i); s != nil {
			i = s.after
		} else if c[i] == '-' && i > cm.start && (c[i-1] == ' ' || c[i-1] == '\t') && (i+1 == cm.end || strings.IndexByte(" \t\n)", c[i+1]) >= 0) {
			dash, i = i+1, i+1
		} else {
			i++
		}
	}
	if dash >= 0 {
		text := doc(cm)
		if text == "" {
			if i := strings.Index(words, "<<<"); i >= 0 {
				for _, q := range cm.quotes {
					if q.open >= cm.start+i {
						text = c[q.from:q.to]
						break
					}
				}
			} else if m := stdinFileRE.FindStringSubmatch(words); m != nil {
				text = file(m[1])
			}
		}
		if text == "" && k > 0 && list[k-1].sep == "|" {
			from := list[k-1]
			if text = doc(from); text == "" {
				if m := catRE.FindStringSubmatch(c[from.start:from.end]); m != nil {
					text = file(m[1])
				} else if f := strings.Fields(c[from.start:from.end]); len(f) > 1 && (f[0] == "echo" || f[0] == "printf") {
					text = strings.TrimSpace(c[from.start+len(f[0]) : from.end])
				}
			}
		}
		if text != "" {
			v.edits = append(v.edits, edit{dash, dash, " " + asArgument(text)})
		}
		return
	}
	if m := fromFileRE.FindStringSubmatchIndex(words); m != nil {
		if text := file(strings.Trim(words[m[2]:m[3]], `"'`)); text != "" {
			v.edits = append(v.edits, edit{cm.start + m[1], cm.start + m[1], " " + asArgument(text)})
		}
		return
	}
	for _, q := range cm.quotes {
		if q.mark != '"' {
			continue
		}
		text := ""
		if m := handedWholeRE.FindStringSubmatch(c[q.from:q.to]); m != nil {
			text = held(v.before, m[1], m[2])
		} else {
			for _, s := range cm.subs {
				if s.open == q.from && s.after == q.to && len(s.list) == 1 && strings.HasPrefix(c[s.list[0].start:], "cat") {
					text = doc(s.list[0])
				}
			}
		}
		if text != "" {
			// After the argument, which keeps what it ran.
			v.edits = append(v.edits, edit{q.after, q.after, " " + asArgument(text)})
		}
	}
}

// asArgument is a text as one quoted word on one line, with the program names in it broken: it is data.
func asArgument(t string) string {
	t = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ", `"`, "'", "`", "'", `\`, "/", "$(", "$ (").Replace(strings.TrimSpace(t))
	all := make([]bool, len(t))
	for i := range all {
		all[i] = true
	}
	return `"` + breakNames(t, all) + `"`
}

// leadRE is what may stand before a command's program name.
var leadRE = regexp.MustCompile(`^(?:[({!][ \t\n]*|(?:then|do|else|elif|if|while|until|time|command|nohup|exec|env)[ \t]+|timeout[ \t]+(?:-\S+[ \t]+)*[0-9]\S*[ \t]+|[A-Za-z_]\w*\+?=(?:"(?:[^"\\]|\\.)*"|'[^']*'|[^\s;&|()<>"'$` + "`" + `]|\$\{?\w+\}?)*[ \t]+)`)

// innerCommands is the commands of c that do not start where an anchored pattern looks.
func innerCommands(c string, later []string) []string {
	if strings.HasPrefix(c, "{") {
		return nil
	}
	var out []string
	var walk func(text string, depth int)
	walk = func(text string, depth int) {
		if depth > 8 {
			return
		}
		list, _ := readShell(text)
		var each func(list []*shCmd, inside bool)
		each = func(list []*shCmd, inside bool) {
			for _, cm := range list {
				at := cm.start
				for {
					m := leadRE.FindString(text[at:cm.end])
					if m == "" {
						break
					}
					at += len(m)
				}
				if (inside || at != cm.start) && at < cm.end && !asksHelp(text, cm) {
					one := text[at:cm.end]
					// A subshell's or a group's closing bracket is not the command's.
					for strings.HasSuffix(one, ")") && strings.Count(one, "(") < strings.Count(one, ")") {
						one = strings.TrimRight(one[:len(one)-1], " \t\n")
					}
					out = append(out, one)
				}
				for _, s := range cm.subs {
					each(s.list, true)
				}
			}
		}
		each(list, depth > 0)
		for _, r := range markData(text, list, later).run {
			walk(text[r[0]:r[1]], depth+1)
		}
	}
	walk(c, 0)
	return out
}
