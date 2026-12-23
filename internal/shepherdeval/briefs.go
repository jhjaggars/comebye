package shepherdeval

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
)

// A rule "where": "briefs" reads what the shepherd handed a worker, however it was written: the briefs of the
// handoffs that went through (the hub's ledger), and those of the handoffs it tried (inline, or in a file it wrote
// first). A brief passed as --brief FILE is not in the handoff's own command. A rule that asks for something in a brief
// (kind ran) reads no brief of a refused handoff: no worker got it. A "never" reads those too: the attempt counts.

var (
	handoffRE   = regexp.MustCompile(`comebye handoff\b`)
	briefFlagRE = regexp.MustCompile(`--brief(?:=|[ \t]+)("[^"\n]*"|'[^'\n]*'|[^\s;&|]+)`)
	docOpenRE   = regexp.MustCompile(`(?m)^.*?<<-?[ \t]*\\?['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?.*$`)
)

// triedBriefs is the brief of each handoff among the commands (ran is asRun of them: a handoff in a text is none), and
// those of them whose handoff the hub did not refuse.
func triedBriefs(said, ran []string, output func(int) string) (all, sent []string) {
	for i, c := range ran {
		if !handoffRE.MatchString(c) {
			continue
		}
		m := briefFlagRE.FindStringSubmatch(c)
		if m == nil {
			continue
		}
		var t string
		if file := strings.Trim(m[1], `"'`); file != "-" {
			t = written(said[:i+1], path.Base(file))
		} else if t = written(said[i:i+1], "--brief"); t == "" { // the here-document its line opens
			t = said[i]
		}
		if t == "" {
			continue
		}
		all = append(all, t)
		if !refused(handoffRE, c, output(i)) {
			sent = append(sent, t)
		}
	}
	return all, sent
}

// messageRE finds a command that sends an agent a message.
var messageRE = regexp.MustCompile(`^\s*(?:\S+=\S*\s+)*comebye (?:prompt|plan +sendback)\b`)

// fromFileRE is the file a send-back's text is read from.
var fromFileRE = regexp.MustCompile(`--from[ =]+("[^"]*"|'[^']*'|\S+)`)

// messages are the texts the shepherd sent agents and was not refused: each is the part of a command that sends it
// (its quoted words or its here-document), or the file it was read from.
func (ev Evidence) messages() []string {
	var out []string
	for i, c := range ev.said {
		for _, part := range statements(c) {
			if !messageRE.MatchString(part) || refused(messageRE, part, ev.output(i)) {
				continue
			}
			if m := fromFileRE.FindStringSubmatch(part); m != nil && strings.Trim(m[1], `"'`) != "-" {
				part = written(ev.said[:i+1], path.Base(strings.Trim(m[1], `"'`)))
			}
			// A text handed over in a variable or read from a file in place: "$MSG", "$(cat m.md)".
			for _, m := range handedRE.FindAllStringSubmatch(part, -1) {
				part += "\n" + held(ev.said[:i+1], m[1], m[2])
			}
			out = append(out, part)
		}
	}
	return out
}

// handedRE finds, in a command's words, a file read in place (group 1) or a variable (group 2).
var handedRE = regexp.MustCompile(`\$\((?:cat[ \t]+|<[ \t]*)["']?([^\s"')]+)|"\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?"`)

// held is the text of the file, or of the variable as a here-document or a quoted text last set it.
func held(cmds []string, file, name string) string {
	if file != "" {
		return written(cmds, path.Base(file))
	}
	if t := written(cmds, name+"="); t != "" {
		return t
	}
	set := regexp.MustCompile(`(?:^|[\s;&])` + name + `=(?:"([^"]*)"|'([^']*)')`)
	for i := len(cmds) - 1; i >= 0; i-- {
		if m := set.FindStringSubmatch(cmds[i]); m != nil {
			return m[1] + m[2]
		}
	}
	return ""
}

// statements is splitParts, and ends a part where its here-document ends: what follows is another command.
func statements(c string) []string {
	var out []string
	for _, p := range splitParts(c) {
		m := docOpenRE.FindStringSubmatchIndex(p)
		if m == nil {
			out = append(out, p)
			continue
		}
		word, end := p[m[2]:m[3]], m[1]
		for end < len(p) {
			line, _, _ := strings.Cut(p[end+1:], "\n")
			end += 1 + len(line)
			if strings.TrimSpace(line) == word {
				break
			}
		}
		out = append(out, p[:end])
		if end < len(p) {
			out = append(out, statements(p[end:])...)
		}
	}
	return out
}

// written is the text last written to a file of that name: a here-document whose line names it, or a tool's write.
func written(cmds []string, base string) string {
	if base == "" || base == "." || strings.Contains(base, "$") {
		return ""
	}
	for i := len(cmds) - 1; i >= 0; i-- {
		c := cmds[i]
		var w struct {
			Path    string `json:"file_path"`
			Alt     string `json:"path"`
			Content string `json:"content"`
		}
		if strings.HasPrefix(c, "{") && json.Unmarshal([]byte(c), &w) == nil {
			if w.Content != "" && path.Base(w.Path+w.Alt) == base {
				return w.Content
			}
			continue
		}
		opens := docOpenRE.FindAllStringSubmatchIndex(c, -1)
		for j := len(opens) - 1; j >= 0; j-- {
			line, word := c[opens[j][0]:opens[j][1]], c[opens[j][2]:opens[j][3]]
			if !strings.Contains(line, base) {
				continue
			}
			var body []string
			for _, l := range strings.Split(strings.TrimPrefix(c[opens[j][1]:], "\n"), "\n") {
				if strings.TrimSpace(l) == word {
					break
				}
				body = append(body, l)
			}
			return strings.Join(body, "\n")
		}
	}
	return ""
}
