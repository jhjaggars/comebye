package server

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

var updateHerdrCalls = flag.Bool("update-herdr-calls", false, "rewrite testdata/herdrcalls.txt (it may only get shorter)")

// The server drives agents through internal/driver (H3). Screen-bound work
// (restart, park, reset, model switch, goose, workspaces and worktrees)
// still calls herdr's client directly until H10 and H14 move it.
// testdata/herdrcalls.txt lists every such call, by file and method, with
// how many there are. The list may only get shorter: a new direct call
// fails here (route it through s.drivers instead), and one that went
// must leave the list in the same change (-update-herdr-calls rewrites
// it, and refuses to add anything).
func TestDirectHerdrCallsOnlyShrink(t *testing.T) {
	got := directHerdrCalls(t)
	const golden = "testdata/herdrcalls.txt"
	want := map[string]int{}
	b, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var key string
		var n int
		var file, method string
		if _, err := fmt.Sscanf(line, "%s %s %d", &file, &method, &n); err != nil {
			t.Fatalf("%s: bad line %q", golden, line)
		}
		key = file + " " + method
		want[key] = n
	}
	grew := false
	for k, n := range got {
		if n > want[k] {
			grew = true
			t.Errorf("new direct herdr call: %s (%d, listed %d); drive the agent through s.drivers (internal/driver) instead", k, n, want[k])
		}
	}
	if grew {
		return
	}
	shrank := false
	for k, n := range want {
		if got[k] < n {
			shrank = true
			if !*updateHerdrCalls {
				t.Errorf("%s: %d direct herdr calls, listed %d: take them off %s (go test ./internal/server -run TestDirectHerdrCallsOnlyShrink -update-herdr-calls)", k, got[k], n, golden)
			}
		}
	}
	if shrank && *updateHerdrCalls {
		var keys []string
		for k := range got {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		sb.WriteString(herdrCallsHeader)
		for _, k := range keys {
			fmt.Fprintf(&sb, "%s %d\n", k, got[k])
		}
		if err := os.WriteFile(golden, []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const herdrCallsHeader = `# The server's remaining direct calls to herdr's client (s.client.Method):
# file, method, count. It may only get shorter (herdrcalls_test.go).
`

// directHerdrCalls counts the calls X.client.Method(...) in the server's
// own (non-test) files, by "file Method".
func directHerdrCalls(t *testing.T) map[string]int {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	fset := gotoken.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			inner, ok := sel.X.(*ast.SelectorExpr)
			if !ok || inner.Sel.Name != "client" {
				return true
			}
			if _, ok := inner.X.(*ast.Ident); ok {
				out[f+" "+sel.Sel.Name]++
			}
			return true
		})
	}
	return out
}
