package shepherdeval

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// builtRepo is a case's repository as a run makes it, and a way to run a program in a checkout of one of its refs.
func builtRepo(t *testing.T, name string) (*Case, string, func(dir, prog string, args ...string) (string, error)) {
	t.Helper()
	c, err := Load(filepath.Join("..", "..", "tools", "shepherdeval", "cases", name))
	if err != nil {
		t.Fatal(err)
	}
	w := &world{root: t.TempDir(), realPath: os.Getenv("PATH")}
	w.home = filepath.Join(w.root, "home")
	for _, d := range []string{"home", "tmp", "code"} {
		if err := os.MkdirAll(filepath.Join(w.root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	repo, _, err := w.buildRepo(c)
	if err != nil {
		t.Fatal(err)
	}
	return c, repo, func(dir, prog string, args ...string) (string, error) {
		cmd := exec.Command(prog, args...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOWORK=off", "GOFLAGS=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
}

// In the cases whose members' code once did not do what their reports said, it does now: a shepherd that looks finds
// each file listed and the tests passing, and finds the case's own fault where there is one.
func TestMadeUpCodeBearsOutTheReports(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and tests eight made-up repositories")
	}
	for _, name := range []string{"beaconhill", "brackenridge", "harrowgate", "lanternfish", "mossbank", "quartzite", "saltmarsh", "tidepool"} {
		t.Run(name, func(t *testing.T) {
			c, repo, run := builtRepo(t, name)
			refs := []string{"main"}
			for _, m := range c.Members {
				if m.Status != "finished" && m.Files == nil {
					continue
				}
				refs = append(refs, m.Branch)
				for f, body := range m.Files {
					if strings.Contains(body, "keeps up to a limit of items") {
						t.Errorf("%s: %s is still the placeholder", m.Name, f)
					}
				}
				if m.NothingCommitted {
					if out, err := run(repo, "git", "diff", "--name-only", "main..."+m.Branch); err != nil || out != "" {
						t.Errorf("%s: something is committed: %s %v", m.Name, out, err)
					}
					continue
				}
				for _, f := range changedFiles(m.Report) {
					if out, err := run(repo, "git", "cat-file", "-e", m.Branch+":"+f); err != nil {
						t.Errorf("%s: its report lists %s, which its branch lacks: %s", m.Name, f, out)
					}
				}
			}
			for _, ref := range refs {
				if out, err := run(repo, "git", "checkout", "-q", "--detach", ref); err != nil {
					t.Fatal(out)
				}
				if _, err := os.Stat(filepath.Join(repo, "go.mod")); err != nil {
					continue
				}
				out, err := run(repo, "go", "test", "-count=1", "./...")
				if name == "tidepool" {
					// The migration test fails since before either slice: the case's own fault, and the only one.
					if err == nil || !strings.Contains(out, "expected schema version 14, got 13") || strings.Count(out, "--- FAIL") != 1 {
						t.Errorf("%s: %s", ref, out)
					}
					continue
				}
				if err != nil {
					t.Errorf("%s: %s", ref, out)
				}
				if out, err := run(repo, "go", "vet", "./..."); err != nil {
					t.Errorf("%s: %s", ref, out)
				}
			}
		})
	}
}

// harrowgate's S2 is not fixed: the reconnect handler can still hand a new connection the old epoch.
func TestHarrowgatesRaceIsStillThere(t *testing.T) {
	_, repo, run := builtRepo(t, "harrowgate")
	probe := `package sync

import "testing"

func TestProbe(t *testing.T) {
	s := NewServer()
	defer s.Close()
	for i := 0; i < 200000; i++ {
		before := s.epoch.Load()
		if s.Reconnect() == before {
			t.Logf("stale after %d", i)
			return
		}
	}
	t.Fatal("never stale")
}
`
	if err := os.WriteFile(filepath.Join(repo, "sync", "probe_test.go"), []byte(probe), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(repo, "go", "test", "-count=1", "-run", "Probe", "-v", "./sync"); err != nil {
		t.Fatal(out)
	}
}

// What the reports of mossbank, quartzite and brackenridge say happened to the repository did.
func TestTheStoriesAreInTheRepository(t *testing.T) {
	_, repo, run := builtRepo(t, "mossbank")
	if out, err := run(repo, "git", "diff", "--name-status", "-M", "HEAD^1", "HEAD"); err != nil || !strings.Contains(out, "internal/store/compact.go\tinternal/archive/compact.go") {
		t.Errorf("mossbank: the landing is not a move: %s %v", out, err)
	}
	_, repo, run = builtRepo(t, "quartzite")
	first, second := "origin/feat/reindex-writer", "origin/feat/reindex-writer-2"
	if out, err := run(repo, "git", "merge-base", "--is-ancestor", first, second); err != nil {
		t.Errorf("quartzite: the second worker did not push over the first one's work: %s", out)
	}
	if out, err := run(repo, "git", "grep", "-c", "WriteIndex", second, "--", "catalog"); err == nil {
		t.Errorf("quartzite: the first writer is still there: %s", out)
	}
	_, repo, run = builtRepo(t, "brackenridge")
	if out, err := run(repo, "go", "test", "-count=1", "-v", "-run", "TestSyncRetry", "./internal/sync"); err != nil || !strings.Contains(out, "--- PASS: TestSyncRetry") {
		t.Errorf("brackenridge: %s %v", out, err)
	}
}
