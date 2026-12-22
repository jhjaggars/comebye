package server

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"

	"github.com/jhjaggars/comebye/internal/rollout"
)

// TestMain points the OpenCode and goose mirrors at a scratch directory, so no test in
// this package reads or writes the user's real
// ~/.local/state/comebye/opencode-sessions or goose-sessions, and stands in for gh and k3d
// (see noExternalTools).
func TestMain(m *testing.M) {
	flag.Parse()
	exists := func(f string) bool { _, err := os.Stat(f); return err == nil }
	if msg := wholeSetHere(os.Getenv, parentArgs(os.ReadFile, strconv.Itoa(os.Getppid())), testsFiltered(), exists); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "opencode-mirror-")
	if err != nil {
		panic(err)
	}
	os.Setenv("COMEBYE_OPENCODE_MIRROR_DIR", dir)
	os.Setenv("COMEBYE_GOOSE_MIRROR_DIR", dir) // goose's mirror too (files are <slug>/<id>.jsonl in both; ids never collide)
	noExternalTools()
	handoffModelRequired = false // most tests hand off without a model; modelrequired_test.go turns the rule on
	illegal := strictRolloutTables()
	code := m.Run()
	if n := illegal(); n > 0 && code == 0 {
		code = 1
	}
	os.RemoveAll(dir)
	os.Exit(code)
}

// errNoGH is what every gh and k3d call answers in tests.
var errNoGH = errors.New("gh and k3d are not run in tests")

// noExternalTools replaces every probe that runs gh or k3d with one that
// fails the way an unsigned-in gh does on CI, so a test's outcome never
// depends on whether gh is signed in where it runs, or on the real state of
// a PR or a cluster. A test that needs an answer stubs the probe itself
// (stubProbes, ghMergedPRs, ghOpenPRs, ghRuns, userLogin).
func noExternalTools() {
	probeGHPR = func(context.Context, string, int) (*probeResult, error) { return nil, errNoGH }
	probeGHIssue = func(context.Context, string, int) (*probeResult, error) { return nil, errNoGH }
	probeK3D = func(context.Context, string) (bool, error) { return false, errNoGH }
	ghMergedPRs = func(context.Context, string, string) ([]ghPR, error) { return nil, errNoGH }
	ghOpenPRs = func(context.Context, string, string) ([]ghPR, error) { return nil, errNoGH }
	ghRuns = func(context.Context, string, string) ([]byte, error) { return nil, errNoGH }
	ghIssueCmd = func(context.Context, string, string, ...string) ([]byte, error) { return nil, errNoGH }
	userLogin = func(context.Context) string { return "" }
}

// strictRolloutTables makes a change of state that the release side's
// tables (internal/rollout/transitions.go) do not list fail the run: every
// release and rollout test then checks the tables against the code. It
// returns how many there were, printing each.
func strictRolloutTables() func() int {
	var mu sync.Mutex
	var seen []string
	rollout.OnIllegal = func(m rollout.Machine, id, from, to string) {
		mu.Lock()
		defer mu.Unlock()
		if from == "" {
			from = "(new)"
		}
		seen = append(seen, fmt.Sprintf("%s %s: %s -> %s", m, id, from, to))
	}
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range seen {
			fmt.Fprintln(os.Stderr, "FAIL: a change the rollout tables do not list:", s)
		}
		return len(seen)
	}
}
