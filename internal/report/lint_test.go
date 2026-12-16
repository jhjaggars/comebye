package report

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Reports are read in one place. Elsewhere, a regular expression or a "## "
// prefix test that reads report headings or sections fails this lint: call
// this package instead.
//
// allowed are the readers that stay, with how many such calls each file
// may have. They read other text (a coordinator's state file, an agent's
// free chat), not reports. The list only shrinks.
var allowed = map[string]int{
	"internal/digest/digest.go":    1, // the coordinator's state file
	"internal/question/extract.go": 1, // free chat: any heading ends a question list
	"internal/server/panelfile.go": 1, // a document's outline in the side panel
}

// suspect: a pattern or literal that reads Markdown headings or names a
// report section.
var suspect = regexp.MustCompile(`(?i)(^|[^\\])#\{1,6\}|\^\\s\*#|\^#[#{+ ]|\n## |^##+ |decisions for the user|verified live|unit tests only|\(summary\|`)

func TestNoOtherReportParsers(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]int{}
	var where []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "testdata", "vendor":
				return filepath.SkipDir
			}
			if rel == "internal/report" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return nil
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok || (pkg.Name != "regexp" && pkg.Name != "strings") {
				return true
			}
			if pkg.Name == "regexp" && !strings.HasPrefix(sel.Sel.Name, "MustCompile") && !strings.HasPrefix(sel.Sel.Name, "Compile") {
				return true
			}
			for _, a := range call.Args {
				lit, ok := a.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil || !suspect.MatchString(v) {
					continue
				}
				found[rel]++
				where = append(where, fset.Position(lit.Pos()).String()+": "+lit.Value)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for file, n := range found {
		if n > allowed[file] {
			t.Errorf("%s reads report headings or sections itself (%d call(s), %d allowed): use internal/report", file, n, allowed[file])
		}
	}
	for file, n := range allowed {
		if found[file] < n {
			t.Errorf("%s now has %d such call(s): lower its allowance from %d", file, found[file], n)
		}
	}
	if t.Failed() {
		t.Log(strings.Join(where, "\n"))
	}
}
