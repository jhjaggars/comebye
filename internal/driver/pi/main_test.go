package pi

import (
	"os"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/holder"
)

// The test binary is also the holders' comebye (`holder ...`, `pi ...`) and,
// with PI_TEST_FAKE=1 in its environment, the fake pi a holder runs.
func TestMain(m *testing.M) {
	own := func(word string) bool {
		return os.Getenv("PI_TEST_MAIN") == "1" && len(os.Args) > 1 && os.Args[1] == word
	}
	switch {
	case own("pi"): // also the hook of a fake pi, in the environment of that
		os.Exit(Main(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	case own("holder"):
		holder.CallerAgents = func(int) []string { return strings.Fields(os.Getenv("PI_TEST_CALLER")) }
		os.Exit(holder.Main(os.Args[2:], os.Stdout, os.Stderr, os.Getenv))
	case os.Getenv("PI_TEST_FAKE") == "1":
		os.Exit(RunFake(FakeOptions{Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}))
	}
	os.Setenv("PI_TEST_MAIN", "1")
	os.Exit(m.Run())
}
