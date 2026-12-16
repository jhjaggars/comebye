package cli

import (
	"os"
	"testing"
)

// TestMain points the OpenCode and goose mirrors at a scratch directory, so no test in
// this package reads or writes the user's real
// ~/.local/state/comebye/opencode-sessions or goose-sessions.
func TestMain(m *testing.M) {
	// The push hook re-runs this binary as comebye (pushhook_test.go).
	if os.Getenv("COMEBYE_TEST_AS_CLI") == "1" {
		os.Exit(Run(os.Args[1:], OSEnv()))
	}
	dir, err := os.MkdirTemp("", "opencode-mirror-")
	if err != nil {
		panic(err)
	}
	os.Setenv("COMEBYE_OPENCODE_MIRROR_DIR", dir)
	os.Setenv("COMEBYE_GOOSE_MIRROR_DIR", dir) // goose's mirror too (files are <slug>/<id>.jsonl in both; ids never collide)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}
