package agent

import (
	"go/build"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoHerdr keeps the agent records free of the herdr client: neither this
// package nor anything of comebye's it imports may import internal/herdr.
func TestNoHerdr(t *testing.T) {
	const mod = "github.com/jhjaggars/comebye/"
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var walk func(path, via string)
	walk = func(path, via string) {
		if seen[path] {
			return
		}
		seen[path] = true
		if path == mod+"internal/herdr" {
			t.Errorf("internal/agent imports internal/herdr (%s)", via)
			return
		}
		pkg, err := build.ImportDir(filepath.Join(root, strings.TrimPrefix(path, mod)), 0)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, imp := range pkg.Imports {
			if strings.HasPrefix(imp, mod) {
				walk(imp, via+" -> "+imp)
			}
		}
	}
	walk(mod+"internal/agent", "internal/agent")
}
