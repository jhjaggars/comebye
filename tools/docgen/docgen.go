package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/server"
	"github.com/jhjaggars/comebye/internal/vocab"
)

// facts is everything the blocks are written from.
type facts struct {
	routes   []server.RouteDoc
	tagged   []server.TaggedRouteDoc
	limits   []server.Limit
	statuses []statusDoc
	flags    []flagDoc
}

type statusDoc struct {
	name                      string
	active, board, archivable bool
	next                      []string
}

type flagDoc struct {
	name, env, def, help string
}

// hostPlaceholder stands in for this machine's host name, the one default
// that differs between machines.
const hostPlaceholder = "docgen-host-name"

// gather reads the facts from the code under root.
func gather(root string) (facts, error) {
	f := facts{routes: server.Routes(), tagged: server.TaggedRoutes(), limits: server.Limits(), statuses: statuses()}
	help, err := serveHelp(root)
	if err != nil {
		return f, err
	}
	envs, err := flagEnvs(filepath.Join(root, "main.go"))
	if err != nil {
		return f, err
	}
	f.flags, err = parseFlags(help, envs)
	return f, err
}

func statuses() []statusDoc {
	var out []statusDoc
	for _, st := range ledger.Statuses {
		d := statusDoc{
			name:       string(st),
			active:     slices.Contains(vocab.ActiveStatuses, string(st)),
			board:      slices.Contains(vocab.BoardStatuses, string(st)),
			archivable: ledger.Archivable(st),
		}
		for _, to := range ledger.Statuses {
			if to == st {
				continue
			}
			if slices.ContainsFunc(ledger.Transitions, func(t ledger.Transition) bool { return t.From == st && t.To == to }) {
				d.next = append(d.next, string(to))
			}
		}
		out = append(out, d)
	}
	return out
}

// serveHelp builds the binary and returns what `comebye serve -h` prints,
// run with no COMEBYE_ variables and a fixed host name so the defaults are
// the code's own.
func serveHelp(root string) (string, error) {
	dir, err := os.MkdirTemp("", "docgen")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "comebye")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build: %v: %s", err, out)
	}
	cmd := exec.Command(bin, "serve", "-h")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "COMEBYE_HOST_NAME=" + hostPlaceholder}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("comebye serve -h: %v: %s", err, out)
	}
	return string(out), nil
}

var (
	quotedDefaultRE = regexp.MustCompile(` \(default ("(?:[^"\\]|\\.)*")\)$`)
	defaultRE       = regexp.MustCompile(` \(default ([^()"]*)\)$`)
)

// parseFlags reads the flags from the help text: after "Server flags:",
// each is a "  -name [type]" line and its usage on "    \t" lines.
func parseFlags(help string, envs map[string]string) ([]flagDoc, error) {
	_, rest, ok := strings.Cut(help, "\nServer flags:\n")
	if !ok {
		return nil, errors.New("comebye serve -h printed no \"Server flags:\" line")
	}
	var out []flagDoc
	var kind string
	for _, line := range strings.Split(rest, "\n") {
		switch {
		case strings.HasPrefix(line, "  -"):
			name, typ, _ := strings.Cut(line[3:], " ")
			kind = typ
			out = append(out, flagDoc{name: name, env: envs[name]})
		case strings.HasPrefix(line, "    \t") && len(out) > 0:
			fd := &out[len(out)-1]
			if fd.help != "" {
				fd.help += " "
			}
			fd.help += strings.TrimPrefix(line, "    \t")
			m := quotedDefaultRE.FindStringSubmatch(fd.help)
			if m == nil {
				m = defaultRE.FindStringSubmatch(fd.help)
			}
			if m != nil {
				fd.help = strings.TrimSuffix(fd.help, m[0])
				fd.def = m[1]
				if s, err := strconv.Unquote(fd.def); err == nil {
					fd.def = s
				}
			} else if fd.def == "" {
				fd.def = zeroDefault(kind)
			}
		case strings.TrimSpace(line) == "":
		default:
			return nil, fmt.Errorf("unexpected line in comebye serve -h: %q", line)
		}
	}
	if len(out) < 50 {
		return nil, fmt.Errorf("comebye serve -h listed %d flags; it has more than 50", len(out))
	}
	return out, nil
}

// zeroDefault is how a flag with a zero default is shown: -h prints none.
func zeroDefault(typ string) string {
	switch typ {
	case "":
		return "false"
	case "duration", "int", "float":
		return "0"
	}
	return ""
}

// flagEnvs maps each flag main.go defines to the COMEBYE_ variable it reads:
// the first such string in the flag call, or in the declaration of the
// variable a flag.Var call binds.
func flagEnvs(mainGo string) (map[string]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, mainGo, nil, 0)
	if err != nil {
		return nil, err
	}
	decls := map[string]ast.Node{} // a variable's name -> its initialiser
	funcs := map[string]ast.Node{} // a function's name -> its body
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Recv == nil && n.Body != nil {
				funcs[n.Name.Name] = n.Body
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if i < len(n.Values) {
					decls[id.Name] = n.Values[i]
				}
			}
		case *ast.AssignStmt:
			for i, l := range n.Lhs {
				if id, ok := l.(*ast.Ident); ok && i < len(n.Rhs) && n.Tok == token.DEFINE {
					decls[id.Name] = n.Rhs[i]
				}
			}
		}
		return true
	})
	envs := map[string]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 2 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "flag" {
			return true
		}
		nameArg := 0
		if sel.Sel.Name == "Var" {
			nameArg = 1
		}
		lit, ok := call.Args[nameArg].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		name, _ := strconv.Unquote(lit.Value)
		var where ast.Node = call
		if sel.Sel.Name == "Var" {
			where = decls[identOf(call.Args[0])]
		}
		if env := firstEnv(where, funcs); env != "" {
			envs[name] = env
		}
		return true
	})
	return envs, nil
}

func identOf(e ast.Expr) string {
	if u, ok := e.(*ast.UnaryExpr); ok {
		e = u.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// firstEnv finds the first COMEBYE_ name in n, looking one level into the
// main.go functions it calls (defaultSocketPath reads COMEBYE_SOCK).
func firstEnv(n ast.Node, funcs map[string]ast.Node) string {
	if n == nil {
		return ""
	}
	var env string
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			if s, _ := strconv.Unquote(n.Value); n.Kind == token.STRING && len(s) > len("COMEBYE_") && strings.HasPrefix(s, "COMEBYE_") && !strings.ContainsAny(s, " =") {
				env = s
			}
		case *ast.CallExpr:
			if id, ok := n.Fun.(*ast.Ident); ok && funcs[id.Name] != nil && funcs != nil {
				if e := firstEnv(funcs[id.Name], nil); e != "" {
					env = e
				}
			}
		}
		return env == ""
	})
	return env
}

// block is one generated block: the file it is in, its name and its text.
type block struct {
	file, name, text string
}

func blocks(f facts) []block {
	return []block{
		{"docs/api.md", "routes", routesBlock(f.routes)},
		{"docs/security.md", "tagged", taggedBlock(f.tagged)},
		{"docs/setup.md", "flags", flagsBlock(f.flags)},
		{"docs/lifecycle.md", "statuses", statusesBlock(f.statuses)},
		{"docs/lifecycle.md", "limits", limitsBlock(f.limits)},
	}
}

// cell makes text safe in a Markdown table cell.
func cell(s string) string {
	return strings.NewReplacer("|", "\\|", "<", "&lt;", ">", "&gt;").Replace(s)
}

func code(s string) string {
	if s == "" {
		return ""
	}
	return "`" + s + "`"
}

func routesBlock(rs []server.RouteDoc) string {
	var b strings.Builder
	b.WriteString("| Method | Path | Who may call it |\n| --- | --- | --- |\n")
	sorted := slices.Clone(rs)
	slices.SortStableFunc(sorted, func(a, b server.RouteDoc) int {
		return strings.Compare(a.Path+" "+a.Method, b.Path+" "+b.Method)
	})
	for _, r := range sorted {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", r.Method, code(r.Path), r.Who)
	}
	return b.String()
}

// taggedBlock lists the routes a tagged worker reaches, from the policy
// table (internal/server/policy.go).
func taggedBlock(rs []server.TaggedRouteDoc) string {
	var b strings.Builder
	b.WriteString("| Method | Path | What it reaches | How the handler keeps it there |\n| --- | --- | --- | --- |\n")
	for _, r := range rs {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", r.Method, code(r.Path), cell(r.Reach), cell(r.Why))
	}
	return b.String()
}

func flagsBlock(fs []flagDoc) string {
	var b strings.Builder
	b.WriteString("| Flag | Environment | Default | Description |\n| --- | --- | --- | --- |\n")
	for _, f := range fs {
		def := code(f.def)
		if f.def == hostPlaceholder {
			def = "this machine's short host name"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", code("-"+f.name), code(f.env), def, cell(f.help))
	}
	return b.String()
}

func yes(v bool) string {
	if v {
		return "yes"
	}
	return ""
}

func statusesBlock(ss []statusDoc) string {
	var b strings.Builder
	b.WriteString("| Status | Active (one worker per branch) | On the board | Can be archived | Can change to |\n| --- | --- | --- | --- | --- |\n")
	for _, s := range ss {
		next := "(final)"
		if len(s.next) > 0 {
			var c []string
			for _, n := range s.next {
				c = append(c, code(n))
			}
			next = strings.Join(c, ", ")
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", code(s.name), yes(s.active), yes(s.board), yes(s.archivable), next)
	}
	return b.String()
}

// words writes a duration the way the docs do: "1 hour", "30 minutes".
func words(d time.Duration) string {
	plural := func(n int64, unit string) string {
		if n == 1 {
			return "1 " + unit
		}
		return fmt.Sprintf("%d %ss", n, unit)
	}
	switch {
	case d >= 48*time.Hour && d%(24*time.Hour) == 0:
		return plural(int64(d/(24*time.Hour)), "day")
	case d%time.Hour == 0:
		return plural(int64(d/time.Hour), "hour")
	case d%time.Minute == 0:
		return plural(int64(d/time.Minute), "minute")
	case d%time.Second == 0:
		return plural(int64(d/time.Second), "second")
	}
	return d.String()
}

func limitsBlock(ls []server.Limit) string {
	var b strings.Builder
	b.WriteString("| Constant | Value | What it bounds |\n| --- | --- | --- |\n")
	for _, l := range ls {
		v := strconv.Itoa(l.N)
		switch {
		case l.D != 0:
			v = words(l.D)
		case l.Unit != "":
			v += " " + l.Unit
		}
		fmt.Fprintf(&b, "| %s | %s | %s |\n", code(l.Name), v, cell(l.What))
	}
	return b.String()
}

var markerRE = regexp.MustCompile(`<!-- docgen:([a-z]+)\b[^>]*-->`)

// apply replaces the text between NAME's markers in doc.
func apply(doc, name, text string) (string, error) {
	begin := regexp.MustCompile(`<!-- docgen:` + name + `\b[^>]*-->\n`)
	end := "<!-- /docgen:" + name + " -->"
	locs := begin.FindAllStringIndex(doc, -1)
	if len(locs) != 1 {
		return "", fmt.Errorf("want one <!-- docgen:%s --> marker, found %d", name, len(locs))
	}
	start := locs[0][1]
	j := strings.Index(doc[start:], end)
	if j < 0 {
		return "", fmt.Errorf("<!-- docgen:%s --> has no %s after it", name, end)
	}
	return doc[:start] + "\n" + text + "\n" + doc[start+j:], nil
}

// update rewrites the blocks in the docs under root when write is set, and
// returns the blocks that were stale, as FILE:NAME.
func update(root string, f facts, write bool) ([]string, error) {
	docs := map[string]string{}
	var order []string
	var stale []string
	for _, bl := range blocks(f) {
		doc, ok := docs[bl.file]
		if !ok {
			b, err := os.ReadFile(filepath.Join(root, bl.file))
			if err != nil {
				return nil, err
			}
			doc = string(b)
			order = append(order, bl.file)
		}
		next, err := apply(doc, bl.name, bl.text)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", bl.file, err)
		}
		if next != doc {
			stale = append(stale, bl.file+":"+bl.name)
		}
		docs[bl.file] = next
	}
	// A marker no generator writes is a mistake too.
	for _, file := range order {
		for _, m := range markerRE.FindAllStringSubmatch(docs[file], -1) {
			if !slices.ContainsFunc(blocks(f), func(b block) bool { return b.file == file && b.name == m[1] }) {
				return nil, fmt.Errorf("%s: no generator writes the block %q", file, m[1])
			}
		}
	}
	if write {
		for _, file := range order {
			if err := os.WriteFile(filepath.Join(root, file), []byte(docs[file]), 0o644); err != nil {
				return nil, err
			}
		}
	}
	return stale, nil
}
