package server

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/pushhook"
)

// With push_hook on, the worktree a worker starts in gets the pre-push
// hook (and the primary checkout does not); with it off again, the next
// start in that worktree takes it out.
func TestWorkerWorktreeGetsPushHook(t *testing.T) {
	root, repo, wtRoot := workerTree(t)
	fh, client := startFakeLaunchHerdr(t)
	wts := []map[string]any{{"path": repo, "branch": "main", "is_linked_worktree": false, "label": "proj"}}
	fh.set(func(f *fakeLaunchHerdr) { f.hook = worktreeHook(t, &wts, nil) })
	s := newServer(t, Config{ReadLines: 100, HostName: "desk", LaunchRoots: []string{root}, WorktreeRoot: wtRoot, StateDir: t.TempDir()}, client, nil)
	s.findExec = func(name string) bool { return name == "pi" }
	old := pushHookExe
	pushHookExe = func() (string, error) { return "/usr/local/bin/comebye", nil }
	t.Cleanup(func() { pushHookExe = old })
	ctx := context.Background()

	// Off by default: no hook.
	code, r := startWorkerReq(t, s, `{"repo":"`+repo+`","branch":"fix/a","kind":"pi"}`)
	if code != 200 {
		t.Fatalf("worker = %d %v", code, r)
	}
	if pushhook.Installed(ctx, r["worktree"].(string)) {
		t.Fatal("a hook with push_hook unset")
	}

	on := true
	if _, err := s.settings.put(hostSettings{PushHook: &on}, nil, "me", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, r = startWorkerReq(t, s, `{"repo":"`+repo+`","branch":"fix/b","kind":"pi","name":"b"}`)
	wt := r["worktree"].(string)
	if code != 200 || r["warnings"] != nil {
		t.Fatalf("worker = %d %v", code, r)
	}
	if !pushhook.Installed(ctx, wt) {
		t.Fatal("no hook with push_hook on")
	}
	if pushhook.Installed(ctx, repo) || git(t, repo, "rev-parse", "--path-format=absolute", "--git-path", "hooks") != filepath.Join(repo, ".git", "hooks") {
		t.Fatal("the primary checkout's hooks changed")
	}
	if hooks := git(t, wt, "rev-parse", "--git-path", "hooks"); !strings.HasSuffix(hooks, pushhook.HookDir) {
		t.Fatalf("worktree hooks = %s", hooks)
	}

	// Off again: reopening the worktree takes it out.
	off := false
	if _, err := s.settings.put(hostSettings{PushHook: &off}, nil, "me", time.Now()); err != nil {
		t.Fatal(err)
	}
	wts = append(wts, map[string]any{"path": wt, "branch": "fix/b", "is_linked_worktree": true, "label": "fix-b", "open_workspace_id": "w9"})
	panes := []map[string]any{{"pane_id": "w9:p1", "workspace_id": "w9", "agent": "pi"}, {"pane_id": "w9:p2", "workspace_id": "w9"}}
	fh.set(func(f *fakeLaunchHerdr) { f.calls = nil; f.hook = worktreeHook(t, &wts, panes) })
	if code, r := startWorkerReq(t, s, `{"repo":"`+repo+`","branch":"fix/b","kind":"pi","name":"b2"}`); code != 200 || r["reused"] != true {
		t.Fatalf("reuse = %d %v", code, r)
	}
	if pushhook.Installed(ctx, wt) {
		t.Fatal("hook left with push_hook off")
	}
}

// PUT /api/settings keeps push_hook when the body leaves it out, and sets
// it when it is given.
func TestSettingsPushHook(t *testing.T) {
	r := newSettingsRig(t, nil)
	if r.s.pushHookOn() {
		t.Fatal("on by default")
	}
	if code, body := r.put(t, `{"push_hook":true}`); code != 200 || !strings.Contains(body, `"push_hook":true`) {
		t.Fatalf("set = %d %s", code, body)
	}
	if code, body := r.put(t, `{"default_kind":"pi"}`); code != 200 || !r.s.pushHookOn() {
		t.Fatalf("kept = %d %s", code, body)
	}
	if code, body := r.put(t, `{"push_hook":false}`); code != 200 || r.s.pushHookOn() {
		t.Fatalf("off = %d %s", code, body)
	}
}
