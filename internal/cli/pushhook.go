package cli

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jhjaggars/comebye/internal/pushhook"
)

// `comebye pushhook pre-push REMOTE URL` is the body of the pre-push hook
// the hub puts into the worktrees it creates when the host's push_hook
// setting is on (internal/pushhook). git runs it in the worktree with the
// push's lines on stdin. It runs the repository's own pre-push hook first;
// then it refuses a forced update, the delete of a branch that is not the
// worker's own and a push to the default branch unless the worktree's
// handoff is landing. With the setting off it takes the hook out and lets
// the push go.

var pushhookSpec = &cmdSpec{
	name:    "pushhook",
	summary: "(the body of the pre-push hook in the worktrees the hub creates, with the host's push_hook setting on) runs the repository's own pre-push hook, then refuses a forced update, the delete of a branch that is not the worker's own, and a push to the default branch unless the handoff is landing",
	examples: []string{
		`comebye pushhook pre-push origin git@example.com:you/repo.git < push-lines`,
		`comebye pushhook pre-push --help`,
	},
	verbs: []verbSpec{
		{name: "pre-push", summary: "check a push: git's pre-push arguments (REMOTE URL) and lines on stdin; exits 1 with the reasons when it is refused",
			examples: []string{`comebye pushhook pre-push origin git@example.com:you/repo.git < push-lines`}},
	},
}

// pushhookTimeout bounds the whole check, the repository's hook included.
var pushhookTimeout = 5 * time.Minute

func cmdPushhook(e *Env, args []string) error {
	_, pos, err := parseVerb(e, pushhookSpec, flag.NewFlagSet("pushhook", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(pos) > 2 {
		return usageErr("pushhook pre-push takes git's two arguments: REMOTE URL")
	}
	stdin, err := io.ReadAll(io.LimitReader(e.Stdin, 4<<20))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), pushhookTimeout)
	defer cancel()
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	top, err := pushhook.Toplevel(ctx, dir)
	if err != nil {
		return err
	}
	say := func(format string, a ...any) { fmt.Fprintf(e.Stderr, "comebye pre-push: "+format+"\n", a...) }
	if err := pushhook.RunRepoHook(ctx, top, pos, stdin, e.Stderr, e.Stderr); err != nil {
		say("the repository's own pre-push hook refused the push (%v)", err)
		return exitStatus(1)
	}
	ups, err := pushhook.ParseUpdates(bytes.NewReader(stdin))
	if err != nil {
		say("%v: refused", err)
		return exitStatus(1)
	}
	remote := ""
	if len(pos) > 0 {
		remote = pos[0]
	}
	p := pushhook.Policy{Default: pushhook.DefaultBranches(ctx, top, remote)}
	if b := pushhook.CurrentBranch(ctx, top); b != "" {
		p.Own = append(p.Own, b)
	}

	// The host says whether the checks are on, and the hub whether this
	// worktree's handoff is landing. When neither answers the checks stay
	// on: a push to the default branch is then refused, the rest checked.
	c, err := newClient(e)
	if err == nil && e.HTTP == nil {
		c.http.Timeout = 20 * time.Second
	}
	var set apiSettings
	switch {
	case err != nil:
		p.LandingUnknown = err.Error()
	case c.call("GET", "/api/settings", nil, nil, &set) != nil:
		p.LandingUnknown = "this host's Comebye did not answer"
	case set.Settings.PushHook == nil || !*set.Settings.PushHook:
		if err := pushhook.Uninstall(ctx, top); err != nil {
			say("push checks are off on this host, but this worktree's hook could not be taken out: %v", err)
		} else {
			say("push checks are off on this host (setting push_hook): took this worktree's hook out")
		}
		return nil
	default:
		landing, own, err := handoffAt(c, set.Host, top)
		if err != nil {
			p.LandingUnknown = "the ledger did not answer: " + err.Error()
		}
		p.Landing = landing
		for _, b := range own {
			if !slices.Contains(p.Own, b) {
				p.Own = append(p.Own, b)
			}
		}
	}
	refused := pushhook.Check(ctx, top, p, ups)
	if len(refused) == 0 {
		return nil
	}
	for _, r := range refused {
		say("refused %s", r)
	}
	say("this check is the hub's rule for workers (comebye's push_hook setting); the user decides about anything it refuses")
	return exitStatus(1)
}

// handoffAt finds the handoffs worked in the worktree at top on host:
// whether one is landing, and their branches.
func handoffAt(c *client, host, top string) (landing bool, branches []string, err error) {
	l, err := c.getLedger()
	if err != nil {
		return false, nil, err
	}
	for _, e := range l.Entries {
		if e.Worktree == "" || filepath.Clean(e.Worktree) != filepath.Clean(top) || (host != "" && e.Host != host) {
			continue
		}
		if e.Status == "landing" {
			landing = true
		}
		if e.Branch != "" && (e.Status == "landing" || e.Status == "running" || e.Status == "finished" || e.Status == "waiting") {
			branches = append(branches, e.Branch)
		}
	}
	return landing, branches, nil
}

// pushHookLabel is the setting as `comebye settings` shows it.
func pushHookLabel(v *bool) string {
	if v != nil && *v {
		return "on: the worktrees the hub creates refuse a forced push, the delete of another branch and a push to the default branch unless landing"
	}
	return "off"
}
