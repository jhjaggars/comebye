// Package ci holds a test of the CI selection (tools/ci/select.sh) that needs Go's parser: the shell checks are
// in select_test.sh.
package ci

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// A Go test that reads a file of another directory from disk (os.ReadFile("../../docs/x.md"),
// filepath.Glob("../../docs/*.md"), filepath.Join("..", "apipy")) depends on it without importing it, so
// select.sh's importer walk cannot see it: each such file needs a rule that runs the reading package. This test
// finds every relative path literal in the repository's _test.go files that leaves the test's own directory, and
// fails when select.sh, given that file alone, does not run the reading package: in go= (or go=all), or, for
// internal/cli, in the docs job (docs=true). It replaces the "keep this list in step" comment select.sh had.
func TestSelectCoversCrossPackageReads(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	tracked := trackedFiles(t, root)

	// reads: a repository file -> the packages (./dir) whose tests read it.
	reads := map[string]map[string]bool{}
	for f := range tracked {
		if !strings.HasSuffix(f, "_test.go") {
			continue
		}
		dir := filepath.Dir(f)
		for _, lit := range relPaths(t, filepath.Join(root, f)) {
			for _, file := range resolve(root, dir, lit, tracked) {
				pkg := "./" + dir
				if dir == "." {
					pkg = "."
				}
				if reads[file] == nil {
					reads[file] = map[string]bool{}
				}
				reads[file][pkg] = true
			}
		}
	}
	if len(reads) == 0 {
		t.Fatal("found no cross-directory reads: the scan is broken (internal/cli reads docs/*.md)")
	}
	for _, want := range []string{"docs/agents.md", "README.md", "internal/pageskit/SKILL.md", "docs/lifecycle.md"} {
		if !reads[want]["./internal/cli"] {
			t.Errorf("the scan missed internal/cli's read of %s", want)
		}
	}

	files := make([]string, 0, len(reads))
	for f := range reads {
		files = append(files, f)
	}
	sort.Strings(files)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, f := range files {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			out, err := selectFor(root, f)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Errorf("select.sh for %s: %v", f, err)
				return
			}
			goPkgs := " " + out["go"] + " "
			for pkg := range reads[f] {
				switch {
				case out["go"] == "all", strings.Contains(goPkgs, " "+pkg+" "):
				case pkg == "./internal/cli" && out["docs"] == "true":
				default:
					t.Errorf("%s: %s's tests read it, but select.sh runs neither them nor the docs job for it (go=%s docs=%s): add a rule to tools/ci/select.sh",
						f, pkg, out["go"], out["docs"])
				}
			}
		}()
	}
	wg.Wait()
}

// trackedFiles: the repository's files (git ls-files), slash-separated and relative to root.
func trackedFiles(t *testing.T, root string) map[string]bool {
	t.Helper()
	cmd := exec.Command("git", "ls-files")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("git ls-files: %v (not a checkout)", err)
	}
	m := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		m[sc.Text()] = true
	}
	return m
}

// relPaths: the string literals of a Go file that start with "../", and the paths of filepath.Join calls whose
// arguments are all literals and whose first one is "..".
func relPaths(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Join" || len(n.Args) < 2 {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "filepath" {
				return true
			}
			var parts []string
			for _, a := range n.Args {
				s, ok := strLit(a)
				if !ok {
					return true
				}
				parts = append(parts, s)
			}
			if parts[0] == ".." {
				out = append(out, filepath.ToSlash(filepath.Join(parts...)))
			}
		case *ast.BasicLit:
			if s, ok := strLit(n); ok && strings.HasPrefix(s, "../") {
				out = append(out, s)
			}
		}
		return true
	})
	return out
}

func strLit(e ast.Expr) (string, bool) {
	b, ok := e.(*ast.BasicLit)
	if !ok || b.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(b.Value)
	return s, err == nil
}

// resolve: the tracked files a literal in a test of dir names, when it leaves dir: the file itself, a glob's
// matches, or every file under a directory. A path to the repository root or above, or to one of dir's own
// ancestors (the whole tree: a build of the binary, say), names no file in particular and is left out.
func resolve(root, dir, lit string, tracked map[string]bool) []string {
	p := filepath.ToSlash(filepath.Clean(filepath.Join(dir, lit)))
	if p == "." || strings.HasPrefix(p, "../") || p == ".." {
		return nil
	}
	if p == dir || strings.HasPrefix(dir+"/", p+"/") || strings.HasPrefix(p+"/", dir+"/") {
		return nil // dir itself, an ancestor, or back inside dir
	}
	var out []string
	if strings.ContainsAny(p, "*?[") {
		for f := range tracked {
			if ok, _ := filepath.Match(p, f); ok {
				out = append(out, f)
			}
		}
		return out
	}
	if tracked[p] {
		return []string{p}
	}
	if st, err := os.Stat(filepath.Join(root, p)); err == nil && st.IsDir() {
		_ = filepath.WalkDir(filepath.Join(root, p), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			if rel = filepath.ToSlash(rel); tracked[rel] {
				out = append(out, rel)
			}
			return nil
		})
	}
	return out
}

// selectFor: select.sh's key=value answer for one changed path.
func selectFor(root, path string) (map[string]string, error) {
	cmd := exec.Command("bash", filepath.Join(root, "tools/ci/select.sh"))
	cmd.Dir = root
	cmd.Stdin = strings.NewReader(path + "\n")
	b, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			m[k] = v
		}
	}
	return m, nil
}
