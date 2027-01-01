package server

import (
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/fleet"
)

// The other direction of TestEveryCheckOptReachesAPeer: every query
// parameter a peer's handler reads is one the operation forwards, and every
// one it forwards is read. The handlers' sources are parsed, so a new read
// fails here until it is listed, and a new GET operation until it is named.
func TestPeerHandlersReadOnlyWhatIsForwarded(t *testing.T) {
	// op -> the functions that read its request's query, as "name" or
	// "name:case" for one case of a switch.
	readers := map[string][]string{
		"launch-options": {"handleLaunchOptions"}, "models": {"handleModels"}, "settings": {"handleGetSettings"},
		"launch-dirs": {"handleLaunchDirs"}, "repos": {"handleRepos"}, "checks": {"handleChecks"},
		"probe": {"handleProbe", "probeLocal"}, "usage-sessions": {"handleUsageSessions"}, "usage-limits": {"handleUsageLimits"},
		"signin-get": {"handleSigninGet"}, "test-run-log": {"handleTestRunLog"}, "parked": {"handleParked"},
		"panel-diff": {"handlePanelHost", "panelRun:diff"}, "panel-file": {"handlePanelHost", "panelRun:file"},
		"release-status": {"handleUpgradeStatus"}, "release-build": {"handlePeerBuild"}, "release-deploy-status": {"handlePeerDeployStatus"},
		"provision-preflight": {"HandlePeerPreflight"}, "provision-catalog": {"HandlePeerCatalog"},
		"provision-job": {"HandlePeerJob"}, "provision-hosts": {"HandlePeerHosts"},
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, dir := range []string{".", "../provhub"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no sources in %s: %v", dir, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			tree, err := parser.ParseFile(gotoken.NewFileSet(), f, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range tree.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok {
					funcs[fd.Name.Name] = fd
				}
			}
		}
	}
	for op, forwarded := range fleet.HostOpQueries() {
		if len(readers[op]) == 0 {
			t.Errorf("%s: name its handler here", op)
			continue
		}
		read := map[string]bool{}
		for _, r := range readers[op] {
			name, only, _ := strings.Cut(r, ":")
			fd := funcs[name]
			if fd == nil {
				t.Errorf("%s: no function %s", op, name)
				continue
			}
			queryReads(fd.Body, only, read)
		}
		got, want := slices.Sorted(maps.Keys(read)), slices.Sorted(slices.Values(forwarded))
		if !slices.Equal(got, want) {
			t.Errorf("%s: the peer reads %q, the hub forwards %q", op, got, want)
		}
	}
}

// queryReads adds to out the literal keys n reads from a query: Get or Has
// on q, qp or a Query() call, and FormValue. only keeps, of each switch,
// the case of that string.
func queryReads(n ast.Node, only string, out map[string]bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		if cc, ok := n.(*ast.CaseClause); ok && only != "" && len(cc.List) == 1 {
			if lit, ok := cc.List[0].(*ast.BasicLit); ok && lit.Value != strconv.Quote(only) {
				return false
			}
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		lit, isLit := call.Args[0].(*ast.BasicLit)
		if !ok || !isLit || lit.Kind != gotoken.STRING {
			return true
		}
		query := sel.Sel.Name == "FormValue"
		if sel.Sel.Name == "Get" || sel.Sel.Name == "Has" {
			switch x := sel.X.(type) {
			case *ast.Ident:
				query = x.Name == "q" || x.Name == "qp"
			case *ast.CallExpr:
				s, ok := x.Fun.(*ast.SelectorExpr)
				query = ok && s.Sel.Name == "Query"
			}
		}
		if k, err := strconv.Unquote(lit.Value); err == nil && query {
			out[k] = true
		}
		return true
	})
}
