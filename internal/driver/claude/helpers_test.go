package claude

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// newSession is an empty session of a claude.
func newSession() *held.Session {
	s := held.NewSession(proto{})
	return &s
}

// holders is a holders directory with its service running (this test
// binary as comebye), stopped and emptied at the end of the test.
func holders(t *testing.T) string {
	t.Helper()
	t.TempDir()                       // made first, so removed last: the agents stopped below write in the test's HOME
	d, err := os.MkdirTemp("", "hld") // a socket's path is at most 107 bytes
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.EnsureDir(d); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = holder.Daemon(ctx, holder.DaemonOptions{Dir: d, Exe: os.Args[0], Every: 50 * time.Millisecond, Logf: t.Logf})
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		// Every holder still running stops its agent, for good.
		ids, _ := holder.IDs(d)
		for _, id := range ids {
			if c, err := holder.Dial(d, id, time.Second); err == nil {
				_ = c.Stop()
				c.Close()
			}
		}
		os.RemoveAll(d)
	})
	waitUntil(t, "the holders' service", 5*time.Second, func() bool { return holder.DaemonRunning(d) })
	return d
}

// gitRepo is a fresh repository with one commit.
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return dir
}

func waitUntil(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", d, what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitStatus waits for the agent id to show status.
func waitStatus(t *testing.T, drv *Driver, id string, d time.Duration, want ...agent.AgentStatus) agent.AgentInfo {
	t.Helper()
	var a agent.AgentInfo
	waitUntil(t, id+" to be "+string(want[0]), d, func() bool {
		var err error
		a, err = drv.Get(context.Background(), id)
		if err != nil {
			return false
		}
		for _, w := range want {
			if a.Status == w {
				return true
			}
		}
		return false
	})
	return a
}

// journalLines are the whole lines of id's journal of kind in or out, in
// order, pieces joined.
func journalLines(t *testing.T, dir, id string) []RecLine {
	t.Helper()
	evs, _, _, err := holder.ReadJournal(holder.JournalPath(dir, id), 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []RecLine
	part := map[string]string{}
	for _, e := range evs {
		switch e.Kind {
		case holder.KindInPart, holder.KindOutPart:
			part[e.Kind[:len(e.Kind)-1]] += e.Data
		case holder.KindIn, holder.KindOut:
			out = append(out, RecLine{Dir: e.Kind, Line: part[e.Kind] + e.Data})
			delete(part, e.Kind)
		}
	}
	return out
}
