package openclawtest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/openclaw"
)

// Start runs g until the test ends, and then waits until nothing writes its
// files any more. Call it after the t.TempDir calls g's directories come
// from, so that its cleanup runs before they are removed.
func Start(t testing.TB, g *openclaw.Gateway) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		g.Start(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
		waitForMirror(g)
	})
}

// waitForMirror returns once nothing will write to g's mirror again. Call
// it after g.Start has returned: an event's sync runs in a goroutine of its
// own that Start does not wait for, and one that has already fetched its
// history still writes the file. It does so holding the session's lock, so
// holding that lock once outlasts it; any sync after it cannot fetch
// (the client is disconnected), and so writes nothing.
func waitForMirror(g *openclaw.Gateway) {
	for _, a := range g.Agents() {
		if a.AgentSession == nil {
			continue
		}
		path := a.AgentSession.Value
		id := strings.TrimSuffix(filepath.Base(path), ".jsonl")
		// Sync calls fetch with the lock held, but skips a session synced
		// a moment ago: forget that, until fetch is reached.
		for locked := false; !locked; {
			g.Mirror.Forget(path)
			g.Mirror.Sync(context.Background(), g.Name, id, "", time.Time{},
				func(context.Context, int, int) (*openclaw.HistoryPage, error) {
					locked = true
					return nil, openclaw.ErrNotConnected
				})
		}
	}
}
