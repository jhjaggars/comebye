package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jhjaggars/comebye/internal/agenttoken"
	"github.com/jhjaggars/comebye/internal/pushhook"
)

// pushRig is a real repository with a bare origin, a worker's worktree on
// branch "work" with comebye's hook in it (the hook runs this test binary
// as comebye), and a fake Comebye that answers the settings and ledger.
type pushRig struct {
	t                         *testing.T
	origin, primary, wt, base string
	env                       []string
	mu                        sync.Mutex
	hookOn                    bool
	status                    string // the worktree's handoff's status
	hubDown                   bool
}

func (r *pushRig) git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = r.env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (r *pushRig) must(dir string, args ...string) string {
	r.t.Helper()
	out, err := r.git(dir, args...)
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func newPushRig(t *testing.T) *pushRig {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	d, _ := filepath.EvalSymlinks(t.TempDir())
	r := &pushRig{t: t, origin: filepath.Join(d, "origin.git"), primary: filepath.Join(d, "primary"), wt: filepath.Join(d, "wt"), hookOn: true, status: "running"}
	state := filepath.Join(d, "state")
	if _, err := agenttoken.LoadOrCreate(state); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.hubDown {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		switch q.URL.Path {
		case "/api/settings":
			json.NewEncoder(w).Encode(map[string]any{"host": "desk", "settings": map[string]any{"push_hook": r.hookOn}})
		case "/api/ledger":
			json.NewEncoder(w).Encode(map[string]any{"entries": []map[string]any{
				{"id": "h1", "host": "desk", "branch": "work", "worktree": r.wt, "status": r.status},
				{"id": "h2", "host": "other", "branch": "x", "worktree": r.wt, "status": "landing"},
			}})
		default:
			http.NotFound(w, q)
		}
	}))
	t.Cleanup(srv.Close)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r.env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"COMEBYE_TEST_AS_CLI=1", "COMEBYE_URL="+srv.URL, "COMEBYE_STATE_DIR="+state, "HERDR_PANE_ID=")
	r.must(d, "init", "-q", "--bare", "-b", "main", r.origin)
	r.must(d, "clone", "-q", r.origin, r.primary)
	r.must(r.primary, "commit", "-q", "--allow-empty", "-m", "base")
	r.must(r.primary, "push", "-q", "origin", "main")
	r.must(r.primary, "remote", "set-head", "origin", "main")
	r.must(r.primary, "branch", "other")
	r.must(r.primary, "push", "-q", "origin", "other")
	r.base = r.must(r.primary, "rev-parse", "HEAD")
	r.must(r.primary, "worktree", "add", "-q", "-b", "work", r.wt, "main")
	r.must(r.wt, "commit", "-q", "--allow-empty", "-m", "work 1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if err := pushhook.Install(context.Background(), r.wt, exe); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPushHookRefusesForcedDeleteAndDefault(t *testing.T) {
	r := newPushRig(t)
	// A fast-forward of its own branch goes, and so does a new branch.
	if out, err := r.git(r.wt, "push", "-q", "-u", "origin", "work"); err != nil {
		t.Fatalf("first push of own branch: %v\n%s", err, out)
	}
	pushed := r.must(r.wt, "rev-parse", "HEAD")
	r.must(r.wt, "commit", "-q", "--allow-empty", "-m", "work 2")
	if out, err := r.git(r.wt, "push", "-q", "origin", "work"); err != nil {
		t.Fatalf("fast-forward: %v\n%s", err, out)
	}

	// A forced update is refused, in each spelling.
	r.must(r.wt, "commit", "-q", "--amend", "--allow-empty", "-m", "work 2, rewritten")
	for _, args := range [][]string{{"--force"}, {"--force-with-lease"}, {"origin", "+work"}} {
		a := append([]string{"push", "-q"}, args...)
		if len(args) == 1 {
			a = append(a, "origin", "work")
		}
		out, err := r.git(r.wt, a...)
		if err == nil || !strings.Contains(out, "refused refs/heads/work: a forced update") {
			t.Fatalf("git %v went through: %v\n%s", a, err, out)
		}
	}
	if got := r.must(r.origin, "rev-parse", "work"); got == r.must(r.wt, "rev-parse", "HEAD") || got == pushed {
		t.Fatalf("origin's work moved: %s", got)
	}

	// Deleting another branch is refused; its own is not.
	if out, err := r.git(r.wt, "push", "-q", "origin", "--delete", "other"); err == nil || !strings.Contains(out, "only its own branch (work)") {
		t.Fatalf("deleted other: %v\n%s", err, out)
	}
	if out, err := r.git(r.wt, "push", "-q", "origin", ":other"); err == nil {
		t.Fatalf("deleted other with :other\n%s", out)
	}
	r.must(r.wt, "push", "-q", "origin", "HEAD:refs/heads/work-copy")

	// The default branch: refused while running, and while the hub does
	// not answer; a fast-forward goes once the handoff is landing.
	r.must(r.wt, "reset", "-q", "--hard", "origin/work")
	if out, err := r.git(r.wt, "push", "-q", "origin", "work:main"); err == nil || !strings.Contains(out, "only for a landing") {
		t.Fatalf("pushed main while running: %v\n%s", err, out)
	}
	r.mu.Lock()
	r.status, r.hubDown = "landing", true
	r.mu.Unlock()
	if out, err := r.git(r.wt, "push", "-q", "origin", "work:main"); err == nil || !strings.Contains(out, "could not tell whether this handoff is landing") {
		t.Fatalf("pushed main with the hub down: %v\n%s", err, out)
	}
	r.mu.Lock()
	r.hubDown = false
	r.mu.Unlock()
	if out, err := r.git(r.wt, "push", "-q", "origin", "work:main"); err != nil {
		t.Fatalf("landing push: %v\n%s", err, out)
	}
	if r.must(r.origin, "rev-parse", "main") != r.must(r.wt, "rev-parse", "HEAD") {
		t.Fatal("main did not move")
	}
	// Landing never makes a force all right.
	r.must(r.wt, "commit", "-q", "--amend", "--allow-empty", "-m", "rewritten again")
	if out, err := r.git(r.wt, "push", "-q", "--force", "origin", "work:main"); err == nil {
		t.Fatalf("forced main while landing\n%s", out)
	}
	if out, err := r.git(r.wt, "push", "-q", "origin", "--delete", "work"); err != nil {
		t.Fatalf("deleting its own branch: %v\n%s", err, out)
	}

	// The primary checkout is not checked at all.
	r.must(r.primary, "fetch", "-q")
	r.must(r.primary, "push", "-q", "origin", "--delete", "other")
}

// The repository's own pre-push hook runs first, and its refusal stands.
func TestPushHookRunsRepoHookFirst(t *testing.T) {
	r := newPushRig(t)
	hooks := filepath.Join(r.primary, ".git", "hooks")
	log := filepath.Join(t.TempDir(), "ran")
	os.WriteFile(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\necho \"$1\" > '"+log+"'\n[ -e '"+log+".refuse' ] && { echo repo says no >&2; exit 1; }\nexit 0\n"), 0o755)
	if out, err := r.git(r.wt, "push", "-q", "origin", "work"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(log); strings.TrimSpace(string(b)) != "origin" {
		t.Fatalf("repo hook got %q", b)
	}
	os.WriteFile(log+".refuse", nil, 0o644)
	r.must(r.wt, "commit", "-q", "--allow-empty", "-m", "more")
	if out, err := r.git(r.wt, "push", "-q", "origin", "work"); err == nil || !strings.Contains(out, "repo says no") || !strings.Contains(out, "the repository's own pre-push hook refused") {
		t.Fatalf("repo hook refusal: %v\n%s", err, out)
	}
}

// With push_hook off, the hook takes itself out and lets the push go.
func TestPushHookRemovesItselfWhenOff(t *testing.T) {
	r := newPushRig(t)
	r.must(r.wt, "push", "-q", "origin", "work")
	r.mu.Lock()
	r.hookOn = false
	r.mu.Unlock()
	r.must(r.wt, "commit", "-q", "--amend", "--allow-empty", "-m", "rewritten")
	out, err := r.git(r.wt, "push", "-q", "--force", "origin", "work")
	if err != nil || !strings.Contains(out, "took this worktree's hook out") {
		t.Fatalf("push with the setting off: %v\n%s", err, out)
	}
	if pushhook.Installed(context.Background(), r.wt) {
		t.Fatal("hook still installed")
	}
}
