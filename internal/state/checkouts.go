package state

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/worktree"
)

// checkoutTTL is how long a directory's checkout, as git read it, is kept:
// a refresh runs on every burst of events, and a branch renamed meanwhile
// shows within this.
const checkoutTTL = 5 * time.Second

// checkouts reads the repository and branch an agent works in from git
// (its working directory's checkout), kept checkoutTTL per directory.
type checkouts struct {
	git worktree.Git
	mu  sync.Mutex
	m   map[string]checkoutEntry
}

type checkoutEntry struct {
	info *herdr.WorktreeInfo // nil: not in a git checkout
	at   time.Time
}

func newCheckouts(g worktree.Git) *checkouts {
	return &checkouts{git: g, m: map[string]checkoutEntry{}}
}

// of answers the checkout dir is in, nil outside one.
func (c *checkouts) of(ctx context.Context, dir string) *herdr.WorktreeInfo {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil
	}
	now := time.Now()
	c.mu.Lock()
	e, ok := c.m[dir]
	c.mu.Unlock()
	if ok && now.Sub(e.at) < checkoutTTL {
		return e.info
	}
	var info *herdr.WorktreeInfo
	if in, err := c.git.Of(ctx, dir); err == nil {
		info = &herdr.WorktreeInfo{RepoName: in.RepoName, CheckoutPath: in.Top, IsLinked: in.Linked}
		if in.Linked {
			info.Branch = in.Branch
			if info.Branch == "" {
				// Detached: the checkout's own name (the branch it was made for).
				parts := strings.Split(strings.Trim(in.Top, "/"), "/")
				info.Branch = parts[len(parts)-1]
			}
		}
	} else if ctx.Err() != nil {
		return nil // not an answer: ask again next time
	}
	c.mu.Lock()
	c.m[dir] = checkoutEntry{info: info, at: now}
	for d, old := range c.m {
		if now.Sub(old.at) > 10*time.Minute {
			delete(c.m, d)
		}
	}
	c.mu.Unlock()
	return info
}

// fill sets each agent's Worktree from its working directory's checkout.
// Each call hands out its own copies, so a caller may change them.
func (c *checkouts) fill(ctx context.Context, agents []herdr.AgentInfo) {
	for i := range agents {
		if wt := c.of(ctx, agents[i].CWD); wt != nil {
			cp := *wt
			agents[i].Worktree = &cp
		}
	}
}
