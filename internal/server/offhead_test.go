package server

// The clean-up also judges what a worktree has checked out, not only the
// branch recorded for its session: through a hub ("desk") and a peer
// ("kube") with real git repositories, which also does the removing.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
)

const offPane = "w2:p1"

// offHosts is two hosts whose peer can remove, with a worker on it whose
// branch w has landed on origin/main: ready, until the worktree moves on.
func offHosts(t *testing.T) (*twoHosts, ledger.Entry) {
	t.Helper()
	r := newLandedRepo(t)
	pfh, pc := startFakeLaunchHerdr(t)
	var wts []map[string]any
	wh := worktreeHook(t, &wts, nil)
	session := filepath.Join(t.TempDir(), "s1.jsonl")
	if err := os.WriteFile(session, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pfh.set(func(f *fakeLaunchHerdr) {
		f.agents = []herdr.AgentInfo{{Name: offPane, PaneID: offPane, WorkspaceID: "w2", CWD: r.wt, Agent: "pi", Status: herdr.StatusIdle,
			AgentSession: &herdr.AgentSessionInfo{Agent: "pi", Kind: "path", Value: session}}}
		f.hook = func(method string, p map[string]any) (any, *herdr.Error, bool) {
			switch method {
			case "workspace.list":
				return map[string]any{"type": "workspace_list", "workspaces": []any{
					map[string]any{"workspace_id": "w2", "label": "proj/w", "pane_count": 1, "worktree": map[string]any{"repo_name": "proj", "repo_root": r.repo, "checkout_path": r.wt, "is_linked_worktree": true, "repo_key": "k"}},
				}}, nil, true
			case "workspace.close", "pane.close":
				f.agents = nil
				return map[string]any{"type": "ok"}, nil, true
			}
			return wh(method, p)
		}
	})
	h, _ := twoHostsOver(t, r.repo, ledger.Entry{}, []string{offPane}, nil, pc)
	h.r = r
	h.s.autoRemove = true
	h.s.events = openEvents("")
	e := h.worker("kube", offPane, "w", nil)
	r.edit(t, r.wt, 3, "the worker's change")
	r.landCherryPick(t)
	git(t, r.wt, "fetch", "-q", "origin")
	h.report(e, "## Summary\ndone", time.Hour)
	return h, e
}

// newFile commits a file of its own in the worktree.
func newFile(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", name)
	git(t, dir, "commit", "-q", "-m", name)
	return git(t, dir, "rev-parse", "HEAD")
}

// offShape moves a ready worktree on. It returns the commit that must still
// be there when the session is kept ("" for a ready one).
type offShape struct {
	name string
	move func(t *testing.T, r landedRepo) string
	// why is in the reason of a kept session; "" for one that stays ready.
	why []string
}

var offShapes = []offShape{
	{name: "another branch, unpushed", why: []string{"on another branch, next", "1 commit only there (not in"},
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "-c", "next", "origin/main")
			return newFile(t, r.wt, "new.txt")
		}},
	{name: "another branch stacked on the recorded one", why: []string{"on another branch, next", "1 commit only there"},
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "-c", "next")
			return newFile(t, r.wt, "new.txt")
		}},
	{name: "another branch, pushed and unmerged", why: []string{"on another branch, next", "2 commits only there"},
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "-c", "next", "origin/main")
			newFile(t, r.wt, "one.txt")
			sha := newFile(t, r.wt, "two.txt")
			git(t, r.wt, "push", "-q", "origin", "next")
			return sha
		}},
	{name: "another branch, merged",
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "-c", "next", "origin/main")
			newFile(t, r.wt, "new.txt")
			git(t, r.repo, "merge", "-q", "--ff-only", "next")
			git(t, r.repo, "push", "-q", "origin", "main")
			return ""
		}},
	{name: "another branch, squash-merged",
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "-c", "next", "origin/main")
			newFile(t, r.wt, "one.txt")
			newFile(t, r.wt, "two.txt")
			git(t, r.repo, "merge", "-q", "--squash", "next")
			git(t, r.repo, "commit", "-q", "-m", "squashed")
			git(t, r.repo, "push", "-q", "origin", "main")
			return ""
		}},
	{name: "detached, commits of its own", why: []string{"on no branch (detached HEAD)", "1 commit only there"},
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "--detach")
			return newFile(t, r.wt, "new.txt")
		}},
	{name: "detached on the default branch",
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "--detach", "origin/main")
			return ""
		}},
	{name: "a rebase in progress", why: []string{"a rebase is in progress"},
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "-c", "next", "origin/main~2")
			sha := r.edit(t, r.wt, 38, "clashes with the base")
			cmd := exec.Command("git", "-C", r.wt, "rebase", "origin/main")
			if out, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("the rebase did not stop: %s", out)
			}
			return sha
		}},
	{name: "the recorded branch is gone here", why: []string{"on another branch, renamed", "1 commit only there"},
		move: func(t *testing.T, r landedRepo) string {
			git(t, r.wt, "switch", "-q", "-c", "renamed", "origin/main")
			git(t, r.wt, "branch", "-q", "-D", "w")
			return newFile(t, r.wt, "new.txt")
		}},
	{name: "the recorded branch itself",
		move: func(*testing.T, landedRepo) string { return "" }},
}

func (h *twoHosts) sweep() (class, why string) {
	h.t.Helper()
	return classOf(sweepOf(h.t, h.s, `{"idle_after":"1m"}`), "kube/"+offPane)
}

// safe gives e's mark the session's NOTHING LEFT, marking it first if need be.
func (h *twoHosts) safe(e ledger.Entry) {
	h.t.Helper()
	ask := &ledger.Ask{State: ledger.AskSafe, At: time.Now().UTC()}
	if h.get(e).Mark == nil {
		if _, err := h.s.ledger.SetMark(ledger.Mark{AgentID: e.AgentID, Host: "kube", PaneID: offPane, Name: offPane, Worktree: h.r.wt, By: "desk/w1:p1", Reason: "landed"}); err != nil {
			h.t.Fatal(err)
		}
	}
	h.s.asking.Wait()
	if _, _, err := h.s.ledger.Fixture(e.ID, func(x *ledger.Entry) { x.Mark.Ask = ask }); err != nil {
		h.t.Fatal(err)
	}
}

func (h *twoHosts) autoRemove() []string {
	h.t.Helper()
	h.s.coord.mu.Lock()
	clear(h.s.coord.calling)
	h.s.coord.mu.Unlock()
	return h.s.autoRemoveStep(context.Background(), time.Now())
}

// kept asserts that the worktree and the commit are still there.
func (h *twoHosts) kept(sha string) {
	h.t.Helper()
	if _, err := os.Stat(h.r.wt); err != nil {
		h.t.Fatalf("the worktree is gone: %v", err)
	}
	if got := git(h.t, h.r.wt, "cat-file", "-t", sha); got != "commit" {
		h.t.Fatalf("%s is %q", sha, got)
	}
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

func TestPeerOffHead(t *testing.T) {
	for _, sh := range offShapes {
		t.Run(sh.name+"/marking", func(t *testing.T) {
			h, e := offHosts(t)
			sha := sh.move(t, h.r)
			class, why := h.sweep()
			t.Logf("%s: %s", class, why)
			if sh.why == nil {
				if class != SweepReady || h.get(e).Status != ledger.ReadyToRemove {
					t.Fatalf("%s %q, status %s; want ready and marked", class, why, h.get(e).Status)
				}
				h.safe(e)
				if got := h.autoRemove(); len(got) != 1 {
					t.Fatalf("removed %v", got)
				}
				if _, err := os.Stat(h.r.wt); !os.IsNotExist(err) {
					t.Fatalf("the worktree stayed: %+v", h.get(e).AutoRemoved)
				}
				return
			}
			if class != SweepNeedsLook || !containsAll(why, sh.why) || h.get(e).Status == ledger.ReadyToRemove {
				t.Fatalf("%s %q, status %s; want needs a look with %q", class, why, h.get(e).Status, sh.why)
			}
			h.kept(sha)
		})
		if sh.why == nil {
			continue
		}
		// Marked while it was ready; the commits appeared afterwards.
		t.Run(sh.name+"/already marked", func(t *testing.T) {
			h, e := offHosts(t)
			if class, why := h.sweep(); class != SweepReady {
				t.Fatalf("before: %s %q", class, why)
			}
			h.safe(e)
			sha := sh.move(t, h.r)
			if got := h.autoRemove(); len(got) != 0 {
				t.Fatalf("removed %v", got)
			}
			if got := h.s.sweepCleanStep(context.Background(), time.Now().Add(100*time.Hour), true); len(got) != 0 {
				t.Fatalf("the clean-up removed %v", got)
			}
			h.kept(sha)
			// The user's own removal shows it, and keeps the worktree.
			list := do(h.s, "GET", "/api/removals", userHdr, "").Body.String()
			if !containsAll(list, sh.why) || !strings.Contains(list, `"safe":false`) {
				t.Fatalf("review: %s", list)
			}
			w := do(h.s, "POST", "/api/removals/confirm", userHdr, `{"ids":["`+e.AgentID+`"]}`)
			if w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) || strings.Contains(w.Body.String(), `"worktree_removed":true`) {
				t.Fatalf("confirm = %d %s", w.Code, w.Body)
			}
			h.kept(sha)
		})
		// The commits appear after the hub's review passed: the host looks
		// again before it removes.
		t.Run(sh.name+"/right before removing", func(t *testing.T) {
			h, e := offHosts(t)
			h.safe(e)
			var sha string
			autoRemoveBeforeConfirm = func() {
				if sha == "" {
					sha = sh.move(t, h.r)
				}
			}
			t.Cleanup(func() { autoRemoveBeforeConfirm = nil })
			h.autoRemove()
			if sha == "" {
				t.Fatal("the hub's review never passed")
			}
			h.kept(sha)
			if a := h.get(e).AutoRemoved; a != nil && (a.WorktreeRemoved || !containsAll(a.Kept, sh.why)) {
				t.Fatalf("%+v", a)
			}
		})
	}
}

// A landing is about its branch: work that moved on in the worktree does not
// fail it, and the sweep still keeps the session.
func TestPeerOffHeadLanding(t *testing.T) {
	h := newTwoHosts(t, []string{offPane}, nil)
	e := h.worker("kube", offPane, "w", nil)
	h.r.edit(t, h.r.wt, 3, "the worker's change")
	h.report(e, "## Summary\ndone", time.Hour)
	e = h.land(e)
	h.r.landCherryPick(t)
	git(t, h.r.wt, "switch", "-q", "--detach")
	sha := newFile(t, h.r.wt, "follow-up.txt")
	h.report(e, "landed", 10*time.Minute)
	g := h.recheck(e)
	if lc := g.LandCheck; g.Status != ledger.Landed || lc == nil || !lc.OK || !strings.Contains(lc.Verdict, "detached HEAD") {
		t.Fatalf("%s %+v", g.Status, lc)
	}
	if class, why := h.sweep(); class != SweepNeedsLook || !strings.Contains(why, "detached HEAD") {
		t.Fatalf("%s %q", class, why)
	}
	h.kept(sha)
}

// A peer from before off_head answers without it: the hub decides as it did,
// no more and no less.
func TestPeerOffHeadOldPeer(t *testing.T) {
	h, e := offHosts(t)
	h.old("off_head")
	git(t, h.r.wt, "switch", "-q", "--detach")
	newFile(t, h.r.wt, "new.txt")
	if class, why := h.sweep(); class != SweepReady || h.get(e).Status != ledger.ReadyToRemove {
		t.Fatalf("%s %q", class, why)
	}
}

// A session that names no branch in a "commits" item: the commits on HEAD
// are not "all in main".
func TestPeerOffHeadCommitsItem(t *testing.T) {
	h, e := offHosts(t)
	git(t, h.r.wt, "switch", "-q", "--detach")
	newFile(t, h.r.wt, "new.txt")
	it := &removal{ID: e.AgentID, Host: "kube", Worktree: h.r.wt, Branch: "w", Base: "main"}
	state, why, _ := h.s.recheckCommits(context.Background(), it, ledger.AskItem{Type: "commits"})
	if state != itemOpen || !strings.Contains(why, "detached HEAD") {
		t.Fatalf("%s %q", state, why)
	}
}

// HEAD at, or behind, the recorded branch costs no second comparison.
func TestOffHeadCostsNothingOnItsBranch(t *testing.T) {
	r := newLandedRepo(t)
	r.edit(t, r.wt, 3, "one")
	r.edit(t, r.wt, 4, "two")
	cherries := func() int {
		trace := filepath.Join(t.TempDir(), "trace")
		t.Setenv("GIT_TRACE", trace)
		checkWorktree(ctx(), r.wt, "w", "main")
		t.Setenv("GIT_TRACE", "0")
		b, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(b), "built-in: git cherry ")
	}
	on := cherries()
	if on == 0 {
		t.Fatal("the trace saw no comparison")
	}
	git(t, r.wt, "switch", "-q", "--detach", "w~1")
	if behind := cherries(); behind != on {
		t.Errorf("behind the branch: %d comparisons, %d on it", behind, on)
	}
	newFile(t, r.wt, "new.txt")
	if off := cherries(); off <= on {
		t.Errorf("off the branch: %d comparisons, %d on it", off, on)
	}
}

// A HEAD that cannot be compared keeps the session.
func TestOffHeadCannotCompare(t *testing.T) {
	gitEnv(t)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	repo, wt := filepath.Join(dir, "proj"), filepath.Join(dir, "wt")
	git(t, dir, "init", "-q", "-b", "trunk", "proj")
	newFile(t, repo, "base.txt")
	git(t, repo, "worktree", "add", "-q", "-b", "w", wt)
	git(t, wt, "switch", "-q", "--detach")
	newFile(t, wt, "new.txt")
	git(t, repo, "switch", "-q", "--detach") // no main, no master, no origin, no HEAD branch
	o := checkOffHead(ctx(), wt, "", git(t, repo, "rev-parse", "trunk"))
	if o == nil || o.Commits != -1 || !strings.Contains(o.text(), "could not be compared") {
		t.Fatalf("%+v", o)
	}
	if ok, _ := (worktreeChecks{Exists: true, OffHead: o}).Removable(); ok {
		t.Fatal("removable")
	}
}
