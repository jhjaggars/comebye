package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/passkey/passkeytest"
	"github.com/jhjaggars/comebye/internal/todo"
)

// pushFix is a hub gating push, with the worker "home" (desk/w2:p1) on a
// handoff whose worktree (branch w) pushes to a bare remote.
type pushFix struct {
	s *Server
	h map[string]string
	a *passkeytest.Authenticator
	r landedRepo
	e ledger.Entry
}

func newPushFix(t *testing.T) *pushFix {
	t.Helper()
	r := newLandedRepo(t)
	s, h, a := passkeyServer(t)
	s.cfg.PasskeyGate = []string{GatePush}
	s.cfg.LaunchRoots = []string{filepath.Dir(r.repo)}
	e, err := s.ledger.Add(ledger.Entry{Host: "desk", Repo: r.repo, RepoName: "proj", Branch: "w", Base: "main", AgentID: "desk/w2:p1", PaneID: "w2:p1",
		AgentName: "home", Worktree: r.wt, Status: ledger.Running})
	if err != nil {
		t.Fatal(err)
	}
	return &pushFix{s: s, h: h, a: a, r: r, e: e}
}

type pushAnswer struct {
	gateResp
	Push *todo.TodoPush `json:"push"`
}

// ask is the worker's `comebye push request` call (with approval id, the retry).
func (f *pushFix) ask(t *testing.T, approvalID string) (int, pushAnswer, ledger.Push) {
	t.Helper()
	h := agentHdr("w2:p1")
	if approvalID != "" {
		h[HeaderApproval] = approvalID
	}
	w := do(f.s, "POST", "/api/push", h, `{}`)
	var out pushAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	var rec struct {
		Push ledger.Push `json:"push"`
	}
	if w.Code == 200 {
		_ = json.Unmarshal(w.Body.Bytes(), &rec)
	} else if out.Code == "" {
		t.Logf("answer %d %s", w.Code, w.Body)
	}
	return w.Code, out, rec.Push
}

// approve answers the approval with the passkey.
func (f *pushFix) approve(t *testing.T, id string) {
	t.Helper()
	if c, body := assertFor(t, f.s, f.h, id, f.a); c != 200 {
		t.Fatalf("approve = %d %s", c, body)
	}
}

// requestAndApprove asks, checks the 428, approves; it returns the approval.
func (f *pushFix) requestAndApprove(t *testing.T) gateResp {
	t.Helper()
	code, out, _ := f.ask(t, "")
	if code != http.StatusPreconditionRequired || out.Code != "approval_required" {
		t.Fatalf("request = %d %+v", code, out)
	}
	f.approve(t, out.Approval.ID)
	return out.gateResp
}

func remoteTip(t *testing.T, bare, branch string) string {
	t.Helper()
	out, err := runGit(ctx(), bare, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		return ""
	}
	return out
}

// TestPushNewBranch: the request shows the server's reading (branch, tip,
// URL, commits, diffstat) on the to-do; once approved, the host pushes the
// new branch and the outcome lands on the item and the entry.
func TestPushNewBranch(t *testing.T) {
	f := newPushFix(t)
	tip := f.r.edit(t, f.r.wt, 3, "the worker's change")
	runs := gitPushRuns.Load()

	code, out, _ := f.ask(t, "")
	if code != http.StatusPreconditionRequired || out.Code != "approval_required" {
		t.Fatalf("request = %d %+v", code, out)
	}
	want := "push desk proj w " + tip + " " + f.r.origin
	if out.Text != want || out.Approval.Subject != want {
		t.Fatalf("text = %q, want %q", out.Text, want)
	}
	p := out.Push
	if p == nil || p.Tip != tip || p.Remote != "origin" || p.URL != f.r.origin || p.Base != "origin/main" || len(p.Commits) != 1 ||
		p.Commits[0].Subject != "the worker's change" || !strings.Contains(p.Diffstat, "f.txt") {
		t.Fatalf("preview = %+v", p)
	}
	it := out.Todo
	if it == nil || it.Kind != "approval" || it.Push == nil || it.Push.Tip != tip || it.Push.URLKind != "file" || it.Push.SignWait != 60 || it.Push.StartedAt != nil ||
		!strings.Contains(it.Context, "the worker's change") || !strings.Contains(it.Context, "1 commit not in origin/main") ||
		!strings.Contains(it.Context, "f.txt") || !strings.Contains(it.Context, "never forced") {
		t.Fatalf("to-do = %+v", it)
	}
	// Before the passkey the retry waits, and the host is not asked to push.
	if code, out2, _ := f.ask(t, out.Approval.ID); code != http.StatusPreconditionRequired || out2.Code != "approval_pending" {
		t.Fatalf("pending retry = %d %+v", code, out2)
	}
	f.approve(t, out.Approval.ID)
	code, _, rec := f.ask(t, out.Approval.ID)
	if code != 200 || !rec.OK || rec.Outcome != pushOutPushed || rec.Tip != tip || rec.Branch != "w" || len(rec.Lines) == 0 {
		t.Fatalf("push = %d %+v", code, rec)
	}
	if got := remoteTip(t, f.r.origin, "w"); got != tip {
		t.Fatalf("remote w = %q, want %q", got, tip)
	}
	if n := gitPushRuns.Load() - runs; n != 1 {
		t.Fatalf("%d pushes ran, want 1", n)
	}
	e, _ := f.s.ledger.Get(f.e.ID)
	if e.LastPush == nil || e.LastPush.Outcome != pushOutPushed || e.LastPush.Approval != out.Approval.ID || e.LastPush.Tip != tip {
		t.Fatalf("entry's last push = %+v", e.LastPush)
	}
	item, found := f.s.todos.Get(it.ID)
	if !found || item.State != todo.TodoDone || item.Push == nil || item.Push.Result == nil || item.Push.Result.Outcome != pushOutPushed ||
		item.Push.StartedAt == nil || item.Push.StartedAt.After(item.Push.Result.At) ||
		!strings.Contains(item.Context, "Result: Pushed "+short(tip)+" to w on origin.") {
		t.Fatalf("item after = %+v", item)
	}
	// The approval is spent: the same retry pushes nothing more.
	if code, out3, _ := f.ask(t, out.Approval.ID); code != 403 || out3.Code != "approval_refused" || gitPushRuns.Load()-runs != 1 {
		t.Fatalf("second retry = %d %+v", code, out3)
	}
}

// TestPushFastForward: a branch already on the remote moves forward.
func TestPushFastForward(t *testing.T) {
	f := newPushFix(t)
	first := f.r.edit(t, f.r.wt, 3, "one")
	git(t, f.r.wt, "push", "-q", "origin", "w")
	second := f.r.edit(t, f.r.wt, 5, "two")
	ap := f.requestAndApprove(t)
	if !strings.Contains(ap.Todo.Context, "2 commits not in origin/main") {
		t.Fatalf("context = %q", ap.Todo.Context)
	}
	code, _, rec := f.ask(t, ap.Approval.ID)
	if code != 200 || rec.Outcome != pushOutPushed || !rec.OK {
		t.Fatalf("push = %d %+v", code, rec)
	}
	if got := remoteTip(t, f.r.origin, "w"); got != second || got == first {
		t.Fatalf("remote w = %q, want %q", got, second)
	}
}

// TestPushMovedRemoteRejectedNotRetried: someone else moved the remote
// branch; the plain push is rejected once, never forced or retried.
func TestPushMovedRemoteRejectedNotRetried(t *testing.T) {
	f := newPushFix(t)
	f.r.edit(t, f.r.wt, 3, "one")
	git(t, f.r.wt, "push", "-q", "origin", "w")
	// Another clone moves origin's w.
	other := filepath.Join(filepath.Dir(f.r.repo), "other")
	git(t, filepath.Dir(f.r.repo), "clone", "-q", "-b", "w", f.r.origin, "other")
	moved := f.r.edit(t, other, 20, "someone else's")
	git(t, other, "push", "-q", "origin", "w")
	f.r.edit(t, f.r.wt, 5, "two")
	runs := gitPushRuns.Load()

	ap := f.requestAndApprove(t)
	code, _, rec := f.ask(t, ap.Approval.ID)
	if code != 200 || rec.OK || rec.Outcome != pushOutRejected || !strings.Contains(strings.Join(rec.Lines, "\n"), "rejected") {
		t.Fatalf("push = %d %+v", code, rec)
	}
	if got := remoteTip(t, f.r.origin, "w"); got != moved {
		t.Fatalf("remote w = %q, want it left at %q", got, moved)
	}
	if n := gitPushRuns.Load() - runs; n != 1 {
		t.Fatalf("%d pushes ran, want exactly 1 (no retry)", n)
	}
	item, _ := f.s.todos.Get(ap.Todo.ID)
	if !strings.Contains(item.Context, "the remote has moved. Nothing was forced or retried") {
		t.Fatalf("item = %q", item.Context)
	}
	if e, _ := f.s.ledger.Get(f.e.ID); e.LastPush == nil || e.LastPush.Outcome != pushOutRejected || e.LastPush.OK {
		t.Fatalf("entry = %+v", e.LastPush)
	}
}

// TestPushChangedURLRefused: the remote's URL changed between the approval
// and the push: the approval no longer matches and nothing runs.
func TestPushChangedURLRefused(t *testing.T) {
	f := newPushFix(t)
	f.r.edit(t, f.r.wt, 3, "one")
	elsewhere := filepath.Join(filepath.Dir(f.r.repo), "elsewhere.git")
	git(t, filepath.Dir(f.r.repo), "init", "-q", "--bare", "elsewhere.git")
	runs := gitPushRuns.Load()

	ap := f.requestAndApprove(t)
	git(t, f.r.wt, "remote", "set-url", "origin", elsewhere)
	code, out, _ := f.ask(t, ap.Approval.ID)
	if code != 403 || out.Code != "approval_refused" || !strings.Contains(out.Message, elsewhere) {
		t.Fatalf("retry = %d %+v", code, out)
	}
	if gitPushRuns.Load() != runs || remoteTip(t, elsewhere, "w") != "" || remoteTip(t, f.r.origin, "w") != "" {
		t.Fatal("a push ran")
	}
	// The item and the entry say that nothing ran, and why.
	item, _ := f.s.todos.Get(ap.Todo.ID)
	if item.Push == nil || item.Push.Result == nil || item.Push.Result.Outcome != pushOutRefused || item.Push.URL != f.r.origin || item.Push.StartedAt != nil ||
		!strings.Contains(item.Context, "Result: Nothing ran") || !strings.Contains(item.Context, "is now "+elsewhere) {
		t.Fatalf("item = %+v", item)
	}
	if e, _ := f.s.ledger.Get(f.e.ID); e.LastPush == nil || e.LastPush.Outcome != pushOutRefused || e.LastPush.URL != f.r.origin {
		t.Fatalf("entry = %+v", e.LastPush)
	}
	// Asked again, the approval stays refused and the item says it once.
	if code, _, _ := f.ask(t, ap.Approval.ID); code != 403 {
		t.Fatalf("again = %d", code)
	}
	if item, _ := f.s.todos.Get(ap.Todo.ID); strings.Count(item.Context, "Result:") != 1 {
		t.Fatalf("context = %q", item.Context)
	}

	// The host checks once more right before it pushes.
	tip := git(t, f.r.wt, "rev-parse", "HEAD")
	res := runPushHere(ctx(), f.r.wt, pushRunBody{Path: f.r.wt, Branch: "w", Tip: tip, Remote: "origin", URL: f.r.origin})
	if res.OK || res.Outcome != pushOutRefused || !strings.Contains(res.Lines[0], "nothing ran") || gitPushRuns.Load() != runs {
		t.Fatalf("host = %+v", res)
	}
}

// TestPushPinsTheApprovedTip: the branch moved after the request; the push
// carries the commit the user approved, not the newer one.
func TestPushPinsTheApprovedTip(t *testing.T) {
	f := newPushFix(t)
	approved := f.r.edit(t, f.r.wt, 3, "approved")
	ap := f.requestAndApprove(t)
	later := f.r.edit(t, f.r.wt, 5, "after the request")
	code, _, rec := f.ask(t, ap.Approval.ID)
	if code != 200 || rec.Outcome != pushOutPushed || rec.Tip != approved {
		t.Fatalf("push = %d %+v", code, rec)
	}
	if got := remoteTip(t, f.r.origin, "w"); got != approved || got == later {
		t.Fatalf("remote w = %q, want the approved %q", got, approved)
	}
}

// TestPushOffAndRefusals: off unless push is gated; a default branch, a
// worker with no handoff and the host route outside the hub's call push
// nothing.
func TestPushOffAndRefusals(t *testing.T) {
	f := newPushFix(t)
	f.r.edit(t, f.r.wt, 3, "one")
	f.s.cfg.PasskeyGate = nil
	if code, out, _ := f.ask(t, ""); code != 409 || out.Code != "push_off" {
		t.Fatalf("off = %d %+v", code, out)
	}
	f.s.cfg.PasskeyGate = []string{GatePush}
	if w := do(f.s, "POST", "/api/push", agentHdr("w1:p1"), `{}`); w.Code != 404 {
		t.Fatalf("no handoff = %d %s", w.Code, w.Body)
	}
	if w := do(f.s, "POST", "/api/push/run", userHdr, `{"path":"`+f.r.wt+`","branch":"w","tip":"x","remote":"origin","url":"`+f.r.origin+`"}`); w.Code != 403 || !strings.Contains(w.Body.String(), "hub_only") {
		t.Fatalf("run as the user = %d %s", w.Code, w.Body)
	}
	if w := do(f.s, "POST", "/api/push/run", agentHdr("w2:p1"), `{}`); w.Code != 403 {
		t.Fatalf("run as an agent = %d %s", w.Code, w.Body)
	}
	if p := readPushPreview(ctx(), f.r.repo, "main", "main", ""); !strings.Contains(p.Refused, "default branch") {
		t.Fatalf("main = %+v", p)
	}
	if got := pushURLKind("git@example.com:o/r.git") + pushURLKind("ssh://example.com/r") + pushURLKind("/srv/r.git") + pushURLKind("file:///srv/r.git") + pushURLKind("https://example.com/r"); got != "sshsshfilefileother" {
		t.Fatalf("kinds = %s", got)
	}
	if why := pushURLRefusal("https://example.com/o/r.git"); !strings.Contains(why, "not SSH") {
		t.Fatalf("https = %q", why)
	}
	t.Setenv("SSH_AUTH_SOCK", "")
	if why := pushURLRefusal("git@example.com:o/r.git"); !strings.Contains(why, "no SSH agent") {
		t.Fatalf("no agent = %q", why)
	}
}

// TestPushStopsWhenNothingSigns: an SSH push whose agent never signs (git
// prints nothing) is stopped after pushSignWait.
func TestPushStopsWhenNothingSigns(t *testing.T) {
	f := newPushFix(t)
	tip := f.r.edit(t, f.r.wt, 3, "one")
	script := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, f.r.wt, "config", "core.sshCommand", script)
	// An inherited GIT_SSH_COMMAND outranks core.sshCommand, and the go command sets one ("ssh -o ControlMaster=no
	// -o BatchMode=yes"), which would run the real ssh: the stand-in goes there too.
	t.Setenv("GIT_SSH_COMMAND", script)
	git(t, f.r.wt, "remote", "set-url", "origin", "ssh://git.example.invalid/o/proj.git")
	t.Setenv("SSH_AUTH_SOCK", "/nonexistent/agent.sock")
	old := pushSignWait
	pushSignWait = 300 * time.Millisecond
	t.Cleanup(func() { pushSignWait = old })
	start := time.Now()
	res := runPushHere(ctx(), f.r.wt, pushRunBody{Path: f.r.wt, Branch: "w", Tip: tip, Remote: "origin", URL: "ssh://git.example.invalid/o/proj.git"})
	if res.OK || res.Outcome != pushOutTimeout || !strings.Contains(strings.Join(res.Lines, "\n"), "nothing signed the push") {
		t.Fatalf("push = %+v", res)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %s", d)
	}
}
