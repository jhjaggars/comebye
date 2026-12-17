package web

import (
	"flag"
	"fmt"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The app's scripts (app/*.js in web.Shell) are plain scripts that share the
// page's global scope. Each one lists at its top the names it takes from the
// other scripts, by script, and this test holds that list to the code:
//
//   - a name declared at the top level of one script is declared in no other;
//   - the names a script uses that another script declares at its top level
//     are exactly its list (a local of the same name is the script's own);
//   - code that runs while a script loads (outside any function) uses no name
//     from a script that loads after it, which would not be declared yet.
//
// go test ./web -run TestAppScriptNames -update-uses rewrites the lists.
var updateUses = flag.Bool("update-uses", false, "rewrite the list of names each app script uses from the others")

const usesHead = "// Names from the other app scripts (web/crossfile_test.go holds this list to the code):"

func appScripts() []string {
	var out []string
	for _, s := range PageScripts() {
		if strings.HasPrefix(s, "app/") {
			out = append(out, s)
		}
	}
	return out
}

func TestAppScriptNames(t *testing.T) {
	files := appScripts()
	if len(files) < 2 || files[0] != "app/core.js" || files[len(files)-1] != "app/launch.js" {
		t.Fatalf("app scripts in web.Shell = %q: core.js first, launch.js last", files)
	}
	srcs := map[string]string{}
	an := map[string]*jsFile{}
	owner := map[string]string{} // top-level name -> the script that declares it
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		srcs[f] = string(b)
		a, err := analyzeJS(string(b))
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		an[f] = a
		for _, n := range a.top {
			if o, ok := owner[n]; ok {
				t.Errorf("%s is declared at the top level of both %s and %s", n, o, f)
			}
			owner[n] = f
		}
	}
	order := map[string]int{}
	for i, f := range files {
		order[f] = i
	}
	for _, f := range files {
		got := map[string][]string{} // script -> the names this one uses from it
		seen := map[string]bool{}
		for _, r := range an[f].refs {
			o, ok := owner[r.name]
			if !ok || o == f {
				continue
			}
			if r.load && order[o] > order[f] {
				t.Errorf("%s:%d: %s runs while the script loads, but %s declares it and loads later", f, r.line, r.name, o)
			}
			if !seen[r.name] {
				seen[r.name] = true
				got[o] = append(got[o], r.name)
			}
		}
		want := usesBlock(files, got)
		have, start, end, err := readUses(srcs[f])
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		if *updateUses {
			lines := strings.Split(srcs[f], "\n")
			out := append(append(slices.Clone(lines[:start]), want...), lines[end:]...)
			if err := os.WriteFile(f, []byte(strings.Join(out, "\n")), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if !slices.Equal(have, want) {
			t.Errorf("%s: the names it uses from the other app scripts are not its list (go test ./web -run TestAppScriptNames -update-uses rewrites it). The list should be:\n%s", f, strings.Join(want, "\n"))
		}
	}
}

// usesBlock is the comment that lists the names, under the script that declares them, in load order.
func usesBlock(files []string, got map[string][]string) []string {
	out := []string{usesHead}
	for _, o := range files {
		names := got[o]
		if len(names) == 0 {
			continue
		}
		sort.Strings(names)
		label := "//   " + strings.TrimSuffix(path.Base(o), ".js") + ":"
		line := label
		for _, n := range names {
			if len(line)+1+len(n) > 120 && line != label {
				out = append(out, line)
				line = "//" + strings.Repeat(" ", len(label)-2)
			}
			line += " " + n
		}
		out = append(out, line)
	}
	if len(out) == 1 {
		out = append(out, "//   (none)")
	}
	return out
}

// readUses finds the list: its lines, where it starts, and the line after it.
func readUses(src string) ([]string, int, int, error) {
	lines := strings.Split(src, "\n")
	for i, l := range lines {
		if l != usesHead {
			continue
		}
		j := i + 1
		for j < len(lines) && strings.HasPrefix(lines[j], "//   ") {
			j++
		}
		return slices.Clone(lines[i:j]), i, j, nil
	}
	return nil, 0, 0, fmt.Errorf("no list of the names it uses from the other app scripts (a line %q above \"use strict\")", usesHead)
}

// ---- a small reader of the app's JavaScript: enough to find declarations, bindings and references ----

type jsTok struct {
	kind  byte // 'i' identifier, 'p' punctuator, 's' string, 't' template, 'n' number, 'r' regular expression
	v     string
	line  int
	fd    int  // how many functions it is inside (0: it runs while the script loads)
	depth int  // brackets around it; a closer has its opener's
	open  int  // a closer: its opener's index
	brace int  // the innermost { around it, or -1
	param bool // a function's parameter list, its parentheses included
}

func isIDStart(c rune) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0xc0
}
func isIDPart(c rune) bool { return isIDStart(c) || (c >= '0' && c <= '9') }

var regexAfterWord = map[string]bool{"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true,
	"delete": true, "void": true, "throw": true, "case": true, "do": true, "else": true, "yield": true, "await": true}

var puncts = []string{">>>=", "...", "===", "!==", "**=", "<<=", ">>=", ">>>", "&&=", "||=", "??=", "=>", "==", "!=", "<=", ">=",
	"&&", "||", "??", "?.", "++", "--", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "**", "<<", ">>"}

func tokenizeJS(src string) ([]jsTok, error) {
	s := []rune(src)
	n := len(s)
	var toks []jsTok
	line := 1
	var tmpl []int // the brace count at each open substitution in a template
	braces := 0
	regexOK := func() bool {
		if len(toks) == 0 {
			return true
		}
		t := toks[len(toks)-1]
		switch t.kind {
		case 'i':
			return regexAfterWord[t.v]
		case 'p':
			return t.v != ")" && t.v != "]" && t.v != "}"
		}
		return false
	}
	i := 0
	readTemplate := func() (bool, error) { // after a backtick, or a substitution's closing brace: true at a substitution
		for i < n {
			switch c := s[i]; {
			case c == '\\':
				i += 2
				continue
			case c == '\n':
				line++
			case c == '`':
				i++
				return false, nil
			case c == '$' && i+1 < n && s[i+1] == '{':
				i += 2
				return true, nil
			}
			i++
		}
		return false, fmt.Errorf("line %d: unterminated template", line)
	}
	for i < n {
		c := s[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '/' && i+1 < n && s[i+1] == '/':
			for i < n && s[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && s[i+1] == '*':
			j := i + 2
			for j+1 < n && !(s[j] == '*' && s[j+1] == '/') {
				if s[j] == '\n' {
					line++
				}
				j++
			}
			i = j + 2
		case c == '"' || c == '\'':
			j := i + 1
			for j < n && s[j] != c {
				if s[j] == '\\' {
					j++
				}
				j++
			}
			toks = append(toks, jsTok{kind: 's', line: line})
			i = j + 1
		case c == '`':
			i++
			toks = append(toks, jsTok{kind: 't', line: line})
			in, err := readTemplate()
			if err != nil {
				return nil, err
			}
			if in {
				tmpl = append(tmpl, braces)
				braces++
				toks = append(toks, jsTok{kind: 'p', v: "(", line: line})
			}
		case c == '}' && len(tmpl) > 0 && tmpl[len(tmpl)-1] == braces-1:
			braces--
			tmpl = tmpl[:len(tmpl)-1]
			toks = append(toks, jsTok{kind: 'p', v: ")", line: line})
			i++
			in, err := readTemplate()
			if err != nil {
				return nil, err
			}
			if in {
				tmpl = append(tmpl, braces)
				braces++
				toks = append(toks, jsTok{kind: 'p', v: "(", line: line})
			}
		case isIDStart(c):
			j := i
			for j < n && isIDPart(s[j]) {
				j++
			}
			toks = append(toks, jsTok{kind: 'i', v: string(s[i:j]), line: line})
			i = j
		case c >= '0' && c <= '9' || c == '.' && i+1 < n && s[i+1] >= '0' && s[i+1] <= '9':
			j := i
			for j < n && (isIDPart(s[j]) || s[j] == '.') {
				j++
			}
			toks = append(toks, jsTok{kind: 'n', line: line})
			i = j
		case c == '/' && regexOK():
			j, class := i+1, false
			for ; j < n; j++ {
				if s[j] == '\\' {
					j++
				} else if s[j] == '[' {
					class = true
				} else if s[j] == ']' {
					class = false
				} else if s[j] == '/' && !class {
					break
				} else if s[j] == '\n' {
					return nil, fmt.Errorf("line %d: a regular expression runs past the line", line)
				}
			}
			j++
			for j < n && isIDPart(s[j]) {
				j++
			}
			toks = append(toks, jsTok{kind: 'r', line: line})
			i = j
		default:
			v := string(c)
			for _, p := range puncts {
				if strings.HasPrefix(string(s[i:min(i+4, n)]), p) {
					v = p
					break
				}
			}
			if v == "?." && i+2 < n && s[i+2] >= '0' && s[i+2] <= '9' {
				v = "?"
			}
			if v == "{" {
				braces++
			} else if v == "}" {
				braces--
			}
			toks = append(toks, jsTok{kind: 'p', v: v, line: line})
			i += len([]rune(v))
		}
	}
	return toks, nil
}

var blockWords = map[string]bool{"if": true, "for": true, "while": true, "switch": true, "catch": true, "with": true}

type jsRef struct {
	name string
	line int
	load bool // it runs while the script loads
}

type jsFile struct {
	top  []string // the names declared at the top level
	refs []jsRef  // references to names the script does not bind locally
}

// analyzeJS finds a script's top-level declarations, and its references to names it does not bind itself.
func analyzeJS(src string) (*jsFile, error) {
	T, err := tokenizeJS(src)
	if err != nil {
		return nil, err
	}
	isP := func(k int, v string) bool { return k >= 0 && k < len(T) && T[k].kind == 'p' && T[k].v == v }
	// Brackets, and which code is inside a function: a { after "=>", or after ")" whose "(" follows a name (a function
	// or a method; not if, for, while, switch, catch or with); and an arrow's expression body, up to its end.
	type frame struct {
		kind  string
		depth int
		open  int
	}
	var stack []frame
	var braces []int
	fd, depth := 0, 0
	arrowEnd := map[int]int{} // "=>" with an expression body -> the token that ends it
	popArrows := func(k int, done func(frame) bool) {
		for len(stack) > 0 && stack[len(stack)-1].kind == "arrow" && done(stack[len(stack)-1]) {
			arrowEnd[stack[len(stack)-1].open] = k
			stack = stack[:len(stack)-1]
			fd--
		}
	}
	for k := range T {
		t := &T[k]
		if t.kind == 'p' {
			switch t.v {
			case ",", ";":
				popArrows(k, func(a frame) bool { return a.depth == depth })
			case ")", "]", "}":
				popArrows(k, func(a frame) bool { return depth-1 < a.depth })
			}
		}
		t.fd, t.depth, t.brace = fd, depth, -1
		if len(braces) > 0 {
			t.brace = braces[len(braces)-1]
		}
		if t.kind != 'p' {
			continue
		}
		switch t.v {
		case "(", "[":
			depth++
			stack = append(stack, frame{t.v, depth, k})
		case "{":
			isFn := isP(k-1, "=>")
			if isP(k-1, ")") {
				if o := T[k-1].open; o > 0 && T[o-1].kind == 'i' && !blockWords[T[o-1].v] {
					isFn = true
				}
			}
			depth++
			kind := "{"
			if isFn {
				kind = "fn"
				fd++
			}
			stack = append(stack, frame{kind, depth, k})
			braces = append(braces, k)
		case ")", "]", "}":
			if len(stack) == 0 || stack[len(stack)-1].kind == "arrow" {
				return nil, fmt.Errorf("line %d: unbalanced %s", t.line, t.v)
			}
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if f.kind == "fn" {
				fd--
			}
			if t.v == "}" {
				braces = braces[:len(braces)-1]
			}
			t.open = f.open
			depth--
			t.depth = depth
		case "=>":
			if !isP(k+1, "{") {
				stack = append(stack, frame{"arrow", depth, k})
				fd++
			}
		}
	}
	popArrows(len(T), func(frame) bool { return true })
	if len(stack) != 0 {
		return nil, fmt.Errorf("unbalanced brackets at the end")
	}
	match := map[int]int{} // opener -> closer
	for k, t := range T {
		if t.kind == 'p' && (t.v == ")" || t.v == "]" || t.v == "}") {
			match[t.open] = k
		}
	}

	// Local bindings: name -> the token ranges where it is a local.
	type rng struct{ from, to int }
	local := map[string][]rng{}
	bind := func(name string, from, to int) { local[name] = append(local[name], rng{from, to}) }
	blockOf := func(k int) (int, int) { // the innermost { ... } around token k, or the whole script
		if b := T[k].brace; b >= 0 {
			return b, match[b]
		}
		return 0, len(T)
	}
	// bodyEnd: after a parameter list's ")" (or an arrow's one parameter), the end of the body that follows.
	bodyEnd := func(k int) int {
		j := k + 1
		if isP(j, "=>") {
			if isP(j+1, "{") {
				return match[j+1]
			}
			if e, ok := arrowEnd[j]; ok {
				return e
			}
			return len(T)
		}
		if isP(j, "{") {
			return match[j]
		}
		return len(T)
	}
	// pattern reads a binding pattern (a name, { ... } or [ ... ]) at k, calls fn for each name it binds, and returns
	// the index after it. A default value (= ...) is code, not a binding.
	var pattern func(k int, fn func(int)) int
	pattern = func(k int, fn func(int)) int {
		if k >= len(T) {
			return k
		}
		t := T[k]
		if t.kind == 'i' {
			fn(k)
			return k + 1
		}
		if !isP(k, "{") && !isP(k, "[") {
			return k + 1
		}
		close := match[k]
		for j := k + 1; j < close; {
			u := T[j]
			switch {
			case isP(j, ",") || isP(j, "..."):
				j++
			case isP(j, "="): // a default: on to the next , at this level
				for j++; j < close && !(isP(j, ",") && T[j].depth == u.depth); j++ {
				}
			case t.v == "{" && (u.kind == 'i' || u.kind == 's' || u.kind == 'n') && isP(j+1, ":"):
				j = pattern(j+2, fn) // key: pattern
			case t.v == "{" && isP(j, "["): // [computed key]: pattern
				j = match[j] + 1
				if isP(j, ":") {
					j = pattern(j+1, fn)
				}
			default:
				j = pattern(j, fn)
			}
		}
		return close + 1
	}
	binding := map[int]bool{} // tokens that name a binding, not a reference
	// params binds a parameter list (open: its "(", close: its ")") over [open, to], and marks it as the function's.
	params := func(open, close, to int) {
		for p := open + 1; p < close; {
			p = pattern(p, func(x int) { bind(T[x].v, open, to); binding[x] = true })
			for p < close && !(isP(p, ",") && T[p].depth == T[open].depth+1) {
				p++
			}
			p++
		}
		for p := open; p <= close; p++ {
			if !T[p].param {
				T[p].fd++
				T[p].param = true
			}
		}
	}
	var top []string
	for k := 0; k < len(T); k++ {
		t := T[k]
		if t.kind != 'i' || isP(k-1, ".") || isP(k-1, "?.") {
			continue
		}
		atTop := t.depth == 0 && t.fd == 0
		switch t.v {
		case "function", "class":
			j := k + 1
			if isP(j, "*") {
				j++
			}
			if j < len(T) && T[j].kind == 'i' && T[j].v != "extends" {
				binding[j] = true
				if atTop {
					top = append(top, T[j].v)
				} else {
					from, to := blockOf(k)
					bind(T[j].v, from, to)
				}
				j++
			}
			if t.v == "function" && isP(j, "(") {
				params(j, match[j], bodyEnd(match[j]))
			}
		case "const", "let", "var":
			from, to := blockOf(k)
			if isP(k-1, "(") && k > 1 && T[k-2].kind == 'i' && T[k-2].v == "for" {
				from, to = k-1, bodyEnd(match[k-1])
			}
			d := t.depth
			for j := k + 1; ; {
				j = pattern(j, func(x int) {
					binding[x] = true
					if atTop {
						top = append(top, T[x].v)
					} else {
						bind(T[x].v, from, to)
					}
				})
				for j < len(T) && !(T[j].kind == 'p' && (T[j].depth < d || T[j].depth == d && (T[j].v == "," || T[j].v == ";"))) &&
					!(T[j].kind == 'i' && T[j].depth == d && (T[j].v == "of" || T[j].v == "in")) {
					j++
				}
				if !(isP(j, ",") && T[j].depth == d) {
					break
				}
				j++
			}
		case "catch":
			if isP(k+1, "(") {
				close := match[k+1]
				to := bodyEnd(close)
				pattern(k+2, func(x int) { bind(T[x].v, k+1, to); binding[x] = true })
			}
		}
	}
	// Arrow and method parameters: "(a, b) =>", "a =>", and "name(a, b) {" in a class or an object.
	for k := range T {
		switch {
		case isP(k, "=>") && k > 0 && T[k-1].kind == 'i':
			to := bodyEnd(k - 1)
			bind(T[k-1].v, k-1, to)
			binding[k-1] = true
			T[k-1].fd++
		case isP(k, "=>") && isP(k-1, ")"):
			params(T[k-1].open, k-1, bodyEnd(k-1))
		case isP(k, "(") && k > 0 && T[k-1].kind == 'i' && !blockWords[T[k-1].v] && T[k-1].v != "function" && !T[k].param && isP(match[k]+1, "{"):
			// a method, "name(...) {" (a call is never followed by a block)
			binding[k-1] = true
			params(k, match[k], match[match[k]+1])
		}
	}
	isLocal := func(name string, k int) bool {
		for _, r := range local[name] {
			if k >= r.from && k <= r.to {
				return true
			}
		}
		return false
	}
	var refs []jsRef
	for k, t := range T {
		if t.kind != 'i' || binding[k] || isP(k-1, ".") || isP(k-1, "?.") {
			continue
		}
		// a key in an object literal ({ key: ... }) is not a reference
		if isP(k+1, ":") && (isP(k-1, "{") || isP(k-1, ",")) {
			continue
		}
		if isLocal(t.v, k) {
			continue
		}
		refs = append(refs, jsRef{t.v, t.line, t.fd == 0})
	}
	return &jsFile{top: top, refs: refs}, nil
}
