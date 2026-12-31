package claude

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/holder"
)

// The test binary is also the holders' comebye (`holder ...`) and, with
// CLAUDE_TEST_FAKE=1 in its environment, the fake claude a holder runs.
func TestMain(m *testing.M) {
	if os.Getenv("CLAUDE_TEST_FAKE") == "1" {
		os.Exit(RunFake(FakeOptions{Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}))
	}
	if os.Getenv("CLAUDE_TEST_TERMINAL") != "" {
		os.Exit(testTerminal())
	}
	if os.Getenv("CLAUDE_TEST_MAIN") == "1" && len(os.Args) > 1 && os.Args[1] == "holder" {
		// These tests may run in an agent themselves.
		holder.CallerAgents = func(int) []string { return strings.Fields(os.Getenv("CLAUDE_TEST_CALLER")) }
		// The copies of the move tests are scripts: one is whole unless it
		// says it is partial.
		verifyCopy = func(p string) error {
			b, err := os.ReadFile(p)
			if err == nil && strings.Contains(string(b), "partial") {
				err = errors.New("not the pinned build")
			}
			return err
		}
		if w, err := time.ParseDuration(os.Getenv("CLAUDE_TEST_TRIAL_WAIT")); err == nil {
			holder.TrialWait = w
		}
		if w, err := time.ParseDuration(os.Getenv("CLAUDE_TEST_TRIAL_START")); err == nil {
			holder.TrialStartDelay = w
		}
		if os.Getenv("CLAUDE_TEST_OLD_HOLDER") != "" { // one that lists no park and no restart
			holder.Ops = []string{"hello", "read", "send", "stop", "take", "write"}
		}
		os.Exit(holder.Main(os.Args[2:], os.Stdout, os.Stderr, os.Getenv))
	}
	if os.Getenv("CLAUDE_TEST_MAIN") == "1" && len(os.Args) > 1 && os.Args[1] == "claude" {
		os.Exit(Main(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	os.Setenv("CLAUDE_TEST_MAIN", "1")
	os.Exit(m.Run())
}
