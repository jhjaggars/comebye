package holder

import (
	"context"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// The holders' service (deploy/comebye-agents.service runs
// `comebye holder daemon`): it starts a holder for every agent whose spec
// says run and that has none, and nothing else. It does not hold the agents
// itself: each holder runs in a session of its own and outlives it, and the
// unit's KillMode=process lets systemd stop or restart only the daemon. So
// restarting the service, or upgrading comebye and restarting it, leaves
// every holder and agent running; the new daemon finds them by their locks.
// After a reboot nothing holds the agents, so the daemon starts each one's
// holder again, which starts the agent idle on its own session (Spec.Resume).
//
// An agent whose holder dies (kill -9) dies with it (agentAttr), and the
// daemon starts both again within its next look; a holder that keeps dying
// is started again less and less often, up to once a minute.

// DaemonOptions are the daemon's.
type DaemonOptions struct {
	Dir string
	// Exe is the comebye binary holders are started from (`Exe holder run`).
	Exe string
	// Every is how often it looks (default a second).
	Every time.Duration
	Logf  func(format string, args ...any)
}

// maxLog is the most a holder's log keeps; past it the log starts again.
const maxLog = 1 << 20

// Daemon runs the holders' service until ctx ends. Only one runs per
// directory.
func Daemon(ctx context.Context, o DaemonOptions) error {
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	if o.Every <= 0 {
		o.Every = time.Second
	}
	if err := EnsureDir(o.Dir); err != nil {
		return err
	}
	// Not refused at once: DaemonRunning takes the lock for a moment to look.
	lock, err := takeLock(filepath.Join(o.Dir, "daemon.lock"), time.Second)
	if err != nil {
		return err
	}
	defer func() {
		unlock(lock)
		lock.Close()
	}()
	type try struct {
		next time.Time
		wait time.Duration
	}
	tries := map[string]*try{}
	tick := time.NewTicker(o.Every)
	defer tick.Stop()
	broken := map[string]bool{}
	for {
		ids, err := IDs(o.Dir)
		if err != nil {
			o.Logf("holders: %v", err)
		}
		for _, id := range ids {
			spec, err := ReadSpec(o.Dir, id)
			if err != nil {
				if !broken[id] {
					o.Logf("holders: %v", err)
					broken[id] = true
				}
				continue
			}
			delete(broken, id)
			if spec.State != StateRun {
				delete(tries, id)
				continue
			}
			t := tries[id]
			if Held(o.Dir, id) {
				if t != nil && time.Now().After(t.next.Add(time.Minute)) {
					delete(tries, id) // it stayed up: start afresh next time
				}
				continue
			}
			if t == nil {
				t = &try{wait: time.Second}
				tries[id] = t
			} else if time.Now().Before(t.next) {
				continue
			} else {
				t.wait = min(2*t.wait, time.Minute)
			}
			t.next = time.Now().Add(t.wait)
			if err := spawn(o, id); err != nil {
				o.Logf("holders: starting %s: %v", id, err)
			} else {
				o.Logf("holders: started the holder of %s", id)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

// DaemonRunning reports whether the holders' service runs for dir.
func DaemonRunning(dir string) bool { return locked(filepath.Join(dir, "daemon.lock")) }

// spawn starts id's holder, detached, its errors to <id>.log.
func spawn(o DaemonOptions, id string) error {
	lp := path(o.Dir, id, ".log")
	if st, err := os.Stat(lp); err == nil && st.Size() > maxLog {
		_ = os.Truncate(lp, 0)
	}
	lf, err := os.OpenFile(lp, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(o.Exe, "holder", "run", "--dir", o.Dir, id)
	cmd.Stdout, cmd.Stderr = lf, lf
	cmd.SysProcAttr = detached()
	if err := cmd.Start(); err != nil {
		lf.Close()
		return err
	}
	lf.Close()
	go func() { _ = cmd.Wait() }() // reap it should it end while the daemon runs
	return nil
}
