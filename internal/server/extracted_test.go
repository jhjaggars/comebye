package server

import (
	"go/build"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// extractedPackages left this package. Each talks to the server only through
// an interface, so none of them may import internal/server, directly or
// through another of this module's packages.
var extractedPackages = []string{
	"internal/rollout",
	"internal/provhub",
	"internal/todo",
	"internal/pages",
}

const modulePath = "github.com/jhjaggars/comebye"

func TestExtractedPackagesDoNotImportServer(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(here), "..", "..")
	for _, rel := range extractedPackages {
		path := modulePath + "/" + rel
		chain, err := importsServer(root, path, map[string]bool{})
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			continue
		}
		if chain != nil {
			t.Errorf("%s imports internal/server: %s", rel, strings.Join(chain, " -> "))
		}
	}
}

// importsServer walks this module's imports of path, tests included, and
// returns the chain to internal/server if there is one.
func importsServer(root, path string, seen map[string]bool) ([]string, error) {
	if path == modulePath+"/internal/server" {
		return []string{path}, nil
	}
	if seen[path] || !strings.HasPrefix(path, modulePath+"/") {
		return nil, nil
	}
	seen[path] = true
	dir := filepath.Join(root, strings.TrimPrefix(path, modulePath+"/"))
	pkg, err := build.ImportDir(dir, 0)
	if err != nil {
		return nil, err
	}
	imports := append(append(append([]string{}, pkg.Imports...), pkg.TestImports...), pkg.XTestImports...)
	for _, imp := range imports {
		chain, err := importsServer(root, imp, seen)
		if err != nil {
			return nil, err
		}
		if chain != nil {
			return append([]string{strings.TrimPrefix(path, modulePath+"/")}, chain...), nil
		}
	}
	return nil, nil
}
