package main

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/web"
)

// The comment lint: a comment says what the code does now. A history
// paragraph ("this used to ...", "X is retired", "no longer ...") goes stale
// as soon as nobody remembers the old behavior, and a comment that points at
// a file sends the reader nowhere once that file is renamed. The lint reads
// the comments (not the strings) of the files below and fails on either.
//
// commentLintAllow lists the comments that were there when the lint came in
// and are fine as they stand (a state, such as an agent that is "no longer
// running", is not history). It only shrinks: an entry that matches nothing
// fails too, so a fixed comment takes its entry with it. Do not add to it;
// reword the comment instead.

// commentLintRoots are the files and directories (not recursive) linted:
// these, and every script the page loads (web.PageScripts), wherever the
// app's code sits.
var commentLintRoots = append([]string{"main.go", "internal/server", "internal/rollout", "internal/provhub", "internal/pages", "internal/todo", "internal/textclip", "tools/uitest/run.sh"}, commentLintScripts...)

// commentLintScripts are the page's scripts, repository-relative.
var commentLintScripts = func() []string {
	var out []string
	for _, s := range web.PageScripts() {
		out = append(out, "web/"+s)
	}
	return out
}()

const pageScriptsKey = "web/*.js"

// commentLintAllow: "path: the comment line, trimmed". A comment in a page
// script is keyed "web/*.js" (pageScriptsKey), not by its script, so moving
// code between the page's scripts leaves the list as it is.
var commentLintAllow = []string{
	"internal/server/approvals.go: two renewals back: no longer answerable",
	"internal/server/archived.go: it asked for before that no longer apply.",
	"internal/server/archived_test.go: host's destroy timer, and lifts the hold once it no longer applies.",
	"internal/server/archiveship.go: Peers only ship: two hosts no longer build the same index.",
	"internal/server/autoclean_test.go: Marked once: it is no longer a candidate.",
	"internal/server/battery_test.go: The file grows: the old ETag no longer matches.",
	"internal/server/blockedrelay.go: 1. The dialog cache: drop what is no longer blocked.",
	"internal/server/callback.go: Held work: its coordinator was removed or no longer covers it,",
	"internal/server/captured.go: work no longer counts as captured).",
	"internal/server/coordinator.go: and side (roles-retired.json, scopechange.go); nil until read.",
	"internal/server/coordinator.go: broken: roles.json or roles-retired.json could not be read, so who is",
	"internal/server/coordinator.go: retired are the coordinators the user removed, kept with their scope",
	"internal/server/coordinator.go: the one that was is no longer).",
	"internal/server/coordinators.go: or the owner is no longer a coordinator.",
	"internal/server/dialog.go: screen no longer refuse (herdr's own TUI would have typed it). A dialog",
	"internal/server/gitops.go: RemoteGone answers checks?remote=1: whether origin no longer has the",
	"internal/server/gitops.go: checkGone is the check for a worktree that no longer exists, from the",
	"internal/server/gitops.go: error: what was approved can no longer be found.",
	"internal/server/gitops.go: repository (the recorded one no longer exists); RepoNote says the",
	"internal/server/handoff_rename_test.go: pi is no longer found, but a reopened store still remembers it.",
	"internal/server/janitor_test.go: A slow stage holds up the others no longer than its box, is not started",
	"internal/server/landed_test.go: no longer exists",
	"internal/server/landed_test.go: with no such sibling, say the recorded repository no longer exists.",
	"internal/server/markask.go: otherwise answer from its memory of SHAs that no longer exist there. It",
	"internal/pages/pagecomments.go: comment is \"addressed\" once a newer version of the page no longer contains",
	"internal/pages/pagecomments.go: of the page; \"addressed\" once a newer version no longer has it.",
	"internal/server/park_queue_test.go: After the resume the item points at the new pane and is no longer parked.",
	"internal/server/promptq.go: setHeld marks pending id as held for typing (why \"\") or no longer, and",
	"internal/todo/todo.go: Gone is computed when the item is served: the agent is no longer in",
	"internal/provhub/provhosts.go: whose config is no longer set here is an error too, never another config.",
	"internal/provhub/provjobs.go: recorded before there were several, or its config is no longer set).",
	"internal/server/pushgate.go: so a remote whose URL changed no longer matches the approval and nothing",
	"internal/server/pushgate_test.go: and the push: the approval no longer matches and nothing runs.",
	"internal/server/pushless_test.go: The worker moved on since: the push no longer settles it.",
	"internal/server/quiet.go: quietClose closes the open quiet items whose worker is no longer quiet.",
	"internal/server/restart.go: paneAgentGone reports whether herdr no longer lists an agent in the pane.",
	"internal/server/restart_test.go: The note goes to the pane, not to a name that no longer exists.",
	"internal/todo/review.go: UndoUntil is when a Looks good can no longer be taken back.",
	"internal/server/review_test.go: Published by a pane that is no longer in the fleet.",
	"internal/rollout/rollout_canary.go: - a version that went back: it no longer runs the release (its smoke",
	"internal/server/rollout_routes_test.go: Cancelled: the buttons of the hosts are back (Upgrade is no longer refused for the rollout).",
	"internal/server/route.go: no longer covers project (its work is held, scopechange.go): then it is",
	"internal/server/scopechange.go: A removed coordinator is remembered (roles-retired.json) with its scope",
	"internal/server/scopechange.go: loadRetiredLocked reads roles-retired.json once (s.mu held).",
	"internal/server/scopechange.go: took it, or its scope no longer covers the handoff's project.",
	"internal/server/scopechange.go: whose scope no longer covers the target's project. A prompt to a",
	"internal/server/scopeharden_test.go: A roles-retired.json that does not parse sets it too.",
	"internal/server/sendguard.go: allowed\", \"is forbidden\"), and does not negate that (\"is no longer",
	"internal/server/sendguard.go: hesitate to\"); and \"no longer forbidden\" is no rule. So a brief that",
	"internal/server/sendguard.go: itself negated (\"does not block\", \"no longer refuses\", \"no reason not",
	"internal/server/sendguard.go: to\", \"not required to ask\", \"no longer\", \"don't hesitate to\").",
	"internal/server/settings_test.go: A value that no longer passes the check (a hand-edited file) fails the",
	"internal/server/shepherd_test.go: may no longer hand off into the plan, and is told who may.",
	"internal/server/slim.go: its owner is no longer a coordinator.",
	"internal/server/stalebranch.go: origin no longer has it",
	"internal/server/stillneeded.go: the threshold, and closes the ones that no longer apply. It returns how",
	"internal/todo/todo.go: Gone is computed when the item is served: the host is no longer that",
	"internal/server/todo.go: todoGone marks the waiting agent gone when its host is no longer the",
	"internal/server/todoanswer.go: dropBlocked closes the item as no longer applying.",
	"internal/server/watch.go: an interval no longer than the clock's runs every tick; the others count",
	"internal/server/worker.go: once the pane is closed the session file can no longer be found from it.",
	"internal/server/worker.go: worktree that no longer exists: the repository's primary checkout,",
	"tools/uitest/run.sh: the host no longer lists (settings and catalog mocked, so any hub does).",
	"web/*.js: A remembered value the index no longer has.",
	"web/*.js: Forget ids the ledger no longer has, so the list cannot grow for ever.",
	"web/*.js: addressed once a newer version no longer has the quoted text).",
	"web/*.js: cacheForget: a 401 (this login is no longer allowed), or Settings › Forget saved data.",
	"web/*.js: mcbWarn: a saved model the host no longer lists, with the catalog's default offered in its place.",
	"web/*.js: pathForSend is pathFor for a message: a session on a worker that powered off is no longer listed",
	"web/*.js: that is no longer on screen.",
}

var (
	commentHistory = regexp.MustCompile(`(?i)\b(no longer|retired)\b|(?:^|[^a-z])((?:is|are|be|been|being|get|gets|got) )?used to\b`)
	commentFile    = regexp.MustCompile(`(?:^|[\s(` + "`" + `"'])((?:[\w.-]+/)*[\w-]+(?:[.-]\w+)*\.(?:go|js|sh|css|html|md))\b`)
)

type lintComment struct {
	path string // repository-relative
	line int
	text string // one line of the comment, trimmed
}

func TestCommentLint(t *testing.T) {
	var comments []lintComment
	for _, f := range commentLintFiles(t) {
		comments = append(comments, fileComments(t, f)...)
	}
	allowed := map[string]bool{}
	for _, a := range commentLintAllow {
		allowed[a] = false
	}
	files := repoFiles(t)
	for _, c := range comments {
		why := commentProblem(c, files)
		if why == "" {
			continue
		}
		key := c.path + ": " + c.text
		if slices.Contains(commentLintScripts, c.path) {
			key = pageScriptsKey + ": " + c.text // wherever the app's code sits
		}
		if _, ok := allowed[key]; ok {
			allowed[key] = true
			continue
		}
		t.Errorf("%s:%d: %s: %s", c.path, c.line, why, c.text)
	}
	var stale []string
	for k, used := range allowed {
		if !used {
			stale = append(stale, k)
		}
	}
	sort.Strings(stale)
	for _, k := range stale {
		t.Errorf("commentLintAllow lists a comment the lint does not flag (remove the entry): %s", strconv.Quote(k))
	}
}

// commentProblem says what is wrong with one comment line, or "".
func commentProblem(c lintComment, files []string) string {
	for _, m := range commentHistory.FindAllStringSubmatch(c.text, -1) {
		if m[2] != "" { // "is used to sign": present tense, not history
			continue
		}
		return "history in a comment (" + strings.TrimLeft(strings.ToLower(m[0]), " (") + ")"
	}
	for _, m := range commentFile.FindAllStringSubmatch(c.text, -1) {
		name := m[1]
		if strings.HasSuffix(name, ".md") && !strings.Contains(name, "/") {
			continue // a bare NAME.md is often a file agents keep (AGENTS.md, a template)
		}
		if !fileNamed(c.path, name, files) {
			return "names a file that does not exist (" + name + ")"
		}
	}
	return ""
}

// fileNamed: the name is a path from the comment's directory, or the end
// of some file's path in the repository (a bare name, transcript/x.go).
func fileNamed(from, name string, files []string) bool {
	if _, err := os.Stat(filepath.Join(filepath.Dir(from), name)); err == nil {
		return true
	}
	for _, f := range files {
		if f == name || strings.HasSuffix(f, "/"+name) {
			return true
		}
	}
	return false
}

// repoFiles lists the repository's files, slash-separated.
func repoFiles(t *testing.T) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(".", func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules") {
			return filepath.SkipDir
		}
		if !d.IsDir() {
			names = append(names, filepath.ToSlash(p))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

func commentLintFiles(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, r := range commentLintRoots {
		st, err := os.Stat(r)
		if err != nil {
			t.Fatal(err)
		}
		if !st.IsDir() {
			out = append(out, r)
			continue
		}
		ents, err := os.ReadDir(r)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
				out = append(out, filepath.Join(r, e.Name()))
			}
		}
	}
	return out
}

func fileComments(t *testing.T, path string) []lintComment {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	switch filepath.Ext(path) {
	case ".go":
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		var raw []rawComment
		for _, g := range f.Comments {
			for _, c := range g.List {
				raw = append(raw, rawComment{fset.Position(c.Pos()).Line, c.Text})
			}
		}
		return splitComments(path, raw)
	case ".js":
		return splitComments(path, jsComments(string(src)))
	case ".sh":
		return splitComments(path, shComments(string(src)))
	}
	t.Fatalf("no comment reader for %s", path)
	return nil
}

// rawComment is a comment's text (markers included) and its first line.
type rawComment struct {
	line int
	text string
}

// splitComments turns each raw comment into trimmed lines without markers.
func splitComments(path string, raw []rawComment) []lintComment {
	var out []lintComment
	for _, r := range raw {
		for i, l := range strings.Split(r.text, "\n") {
			l = strings.TrimSpace(l)
			l = strings.TrimPrefix(l, "//")
			l = strings.TrimPrefix(l, "/*")
			l = strings.TrimSuffix(l, "*/")
			l = strings.TrimLeft(l, "#*")
			if l = strings.TrimSpace(l); l != "" {
				out = append(out, lintComment{path, r.line + i, l})
			}
		}
	}
	return out
}

// jsComments finds the comments in JavaScript source, skipping strings,
// template literals (and the code in their interpolations) and regular
// expression literals.
func jsComments(src string) []rawComment {
	var out []rawComment
	line := 1
	var stack []byte  // open template literals: a backtick while in the text, '{' while in an interpolation
	var braces []int  // brace depth inside each interpolation
	prev := byte('(') // the last significant character, to tell a regex from a division
	n := len(src)
	for i := 0; i < n; i++ {
		c := src[i]
		if len(stack) > 0 && stack[len(stack)-1] == '`' {
			switch {
			case c == '\n':
				line++
			case c == '\\':
				if i+1 < n && src[i+1] == '\n' {
					line++
				}
				i++
			case c == '`':
				stack = stack[:len(stack)-1]
				prev = 'a'
			case c == '$' && i+1 < n && src[i+1] == '{':
				stack = append(stack, '{')
				braces = append(braces, 0)
				i++
				prev = '('
			}
			continue
		}
		switch {
		case c == '\n':
			line++
		case c == ' ' || c == '\t' || c == '\r':
		case c == '/' && i+1 < n && src[i+1] == '/':
			j := strings.IndexByte(src[i:], '\n')
			if j < 0 {
				j = n - i
			}
			out = append(out, rawComment{line, src[i : i+j]})
			i += j - 1
		case c == '/' && i+1 < n && src[i+1] == '*':
			j := strings.Index(src[i+2:], "*/")
			if j < 0 {
				j = n - i - 4
			}
			body := src[i : i+j+4]
			out = append(out, rawComment{line, body})
			line += strings.Count(body, "\n")
			i += len(body) - 1
		case c == '\'' || c == '"':
			for i++; i < n && src[i] != c; i++ {
				if src[i] == '\\' {
					i++
				}
				if i < n && src[i] == '\n' {
					line++
				}
			}
			prev = 'a'
		case c == '`':
			stack = append(stack, '`')
		case c == '/' && strings.IndexByte("(,=:[!&|?{};+-*%<>~^", prev) >= 0:
			inClass := false
			for i++; i < n && src[i] != '\n'; i++ {
				if src[i] == '\\' {
					i++
				} else if src[i] == '[' {
					inClass = true
				} else if src[i] == ']' {
					inClass = false
				} else if src[i] == '/' && !inClass {
					break
				}
			}
			prev = 'a'
		case c == '{' && len(stack) > 0:
			braces[len(braces)-1]++
			prev = c
		case c == '}' && len(stack) > 0 && braces[len(braces)-1] == 0:
			stack = stack[:len(stack)-1]
			braces = braces[:len(braces)-1]
		case c == '}' && len(stack) > 0:
			braces[len(braces)-1]--
			prev = c
		default:
			prev = c
			if isIdent(c) {
				start := i
				for i+1 < n && isIdent(src[i+1]) {
					i++
				}
				switch src[start : i+1] {
				case "return", "typeof", "case", "in", "of", "void", "delete":
					prev = '('
				}
			}
		}
	}
	return out
}

func isIdent(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// shComments finds the comments in a shell script: a # that starts a word
// outside quotes, to the end of the line. The #! line is not one.
func shComments(src string) []rawComment {
	var out []rawComment
	for ln, l := range strings.Split(src, "\n") {
		if ln == 0 && strings.HasPrefix(l, "#!") {
			continue
		}
		var q byte
		for i := 0; i < len(l); i++ {
			c := l[i]
			switch {
			case q != 0:
				if c == q {
					q = 0
				} else if c == '\\' && q == '"' {
					i++
				}
			case c == '\\':
				i++
			case c == '\'' || c == '"':
				q = c
			case c == '#' && (i == 0 || l[i-1] == ' ' || l[i-1] == '\t'):
				out = append(out, rawComment{ln + 1, l[i:]})
				i = len(l)
			}
		}
	}
	return out
}
