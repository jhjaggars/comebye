package server

import (
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/holder"
)

// The janitor's steward stage (#144, slice 1): the steward's pass, with no
// model and no agent.
//
// The steward was an agent on a standing loop: every hour the hub sent its
// pane a prompt, a model ran tools/steward/pass.py, judged its findings,
// wrote notes, and messaged the coordinator or filed a to-do. The pass now
// acts on its own findings (`comebye steward pass --post`: one queued
// message to the coordinator the config names, PRs needing the user's
// decision included, never a to-do of its own, and a sent record, so each finding goes out once and is
// reminded once). What is left to schedule is one child process an hour.
//
// It is a janitor stage, not a standing loop: a loop's pass is a prompt to
// an agent's pane, and there is no agent any more. The janitor already runs
// timed child work (the ship stage) niced, with a timeout, never twice at
// once, and on every kind of host, so the steward runs on the host whose
// server was started with -steward CONFIG (COMEBYE_STEWARD), where its
// config and sent record live, and nowhere else. Without the flag the stage
// is off.

const (
	stewardEvery   = time.Hour
	stewardFirst   = 5 * time.Minute // let the server and the hub link come up first
	stewardTimeout = 10 * time.Minute
)

// StewardPass configures the janitor's steward stage. Nil: off.
type StewardPass struct {
	// Bin is the comebye binary to run (the server's own).
	Bin string
	// Config is the steward's config (tools/steward/config.example.json).
	Config string
	// Env is what the child adds where the server's environment has no
	// value: this server's address and state directory.
	Env []string
}

type stewarder struct {
	s   *Server
	cfg StewardPass

	mu      sync.Mutex
	runs    int
	lastErr string
	lastOK  time.Time
}

func newStewarder(s *Server, c *StewardPass) *stewarder {
	if c == nil || c.Bin == "" || c.Config == "" {
		return nil
	}
	return &stewarder{s: s, cfg: *c}
}

func (st *stewarder) argv() []string {
	return []string{st.cfg.Bin, "steward", "pass", "--config", st.cfg.Config, "--post"}
}

// env is the server's environment with this server's address and state
// directory filled in, and no agent id: the pass is the server's, not that
// of whichever agent started it (a server run by hand in a herdr pane, or by
// a held agent).
func (st *stewarder) env() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HERDR_PANE_ID=") && !strings.HasPrefix(kv, holder.EnvAgentID+"=") {
			env = append(env, kv)
		}
	}
	return mergeEnv(env, st.cfg.Env)
}

// step runs one pass and logs its one-line summary.
func (st *stewarder) step(ctx context.Context, _ time.Time) {
	t0 := time.Now()
	out, err := runNiced(ctx, stewardTimeout, st.argv(), st.env(), nil)
	st.mu.Lock()
	st.runs++
	if err != nil {
		st.lastErr = err.Error()
	} else {
		st.lastErr, st.lastOK = "", time.Now()
	}
	st.mu.Unlock()
	if err != nil {
		log.Printf("steward: the pass failed after %s: %v%s", time.Since(t0).Round(time.Second), err, tailText(out))
		return
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	log.Printf("steward: %s (%s)", clip(strings.TrimSpace(lines[len(lines)-1]), 300), time.Since(t0).Round(time.Second))
}
