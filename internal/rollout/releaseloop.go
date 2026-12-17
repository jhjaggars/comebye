package rollout

import (
	"context"
	"log"
	"sync"
	"time"
)

// The release loop (#143, slice 6).
//
// One loop drives a release, as ordered steps on one clock:
//
//  1. rollout: the engine's tick (rolloutEngine.tick): a running job
//     advances (canary, verify, soak, the rest, the hub), a job stopped at
//     the hub retries it once the release host answers, and otherwise the
//     one catch-up looks for hosts behind (rolloutEngine.catchUp, with the
//     automatic rollout's say in it: Server.catchUpPlan);
//  2. auto: start the automatic rollout of a green, approved tag
//     (autoRolloutTick), every minute;
//  3. sweep: close release items whose rollout finished (sweepReleases),
//     every 30 s.
//
// The loop ticks every 5 s while a rollout is live and every 30 s
// otherwise; each step keeps its own cadence, and the catch-up keeps its
// own clock (a minute while a skipped host is away, 5 minutes otherwise). A
// step is time-boxed as the janitor's stages are: the pass waits for it at
// most releaseBox, then goes on while the slow one finishes by itself, and
// a step still running when the next pass reaches it is skipped.
//
// The steps share one fleet answer: relHostsCached keeps the last relHosts
// answer for relHostsTTL, a little under the live tick, so each tick of a
// live rollout asks the peers once and afresh, and the steps after the
// engine's use the same answer. Starting an upgrade or a deploy drops it
// (dropRelHosts): what the fleet said before is out of date at once.

const (
	// releaseIdleTick: the loop's clock while no rollout is live.
	ReleaseIdleTick = releaseSweepEvery
	// releaseBox is how long a pass waits for one step.
	releaseBox = 10 * time.Second
	// relHostsTTL: how long a relHosts answer is reused (-test-mode: a
	// little under its tick).
	RelHostsTTL = 4 * time.Second
)

type relStep struct {
	name  string
	every time.Duration // 0: every pass
	run   func(ctx context.Context)

	// under releaseLoop.mu
	Next    time.Time
	running bool
	Runs    int
}

// releaseLoop runs the steps. RunRelease drives it from the clock; tests
// call pass directly.
type ReleaseLoop struct {
	s     *Service
	Steps []*relStep
	box   time.Duration
	// live and idle are the clock while a rollout is live and otherwise.
	Live, Idle time.Duration
	Now        func() time.Time

	Mu sync.Mutex
	// passes and boxed count passes and steps that went over their box (tests).
	passes, boxed int
}

func NewReleaseLoop(s *Service) *ReleaseLoop {
	l := &ReleaseLoop{s: s, box: releaseBox, Live: rolloutTick, Idle: ReleaseIdleTick, Now: time.Now}
	auto := autoRolloutEvery
	if s.cfg().TestMode {
		auto = autoRolloutTestEvery
	}
	if s.Rollout != nil && s.Rollout.tickEvery > 0 {
		l.Live = s.Rollout.tickEvery
	}
	if s.cfg().TestMode {
		l.Idle = l.Live // the browser tests wait seconds, not half a minute
	}
	l.Steps = []*relStep{
		{name: "rollout", run: func(ctx context.Context) {
			if s.Rollout != nil {
				s.Rollout.Tick(ctx)
			}
		}},
		{name: "auto", every: auto, run: func(ctx context.Context) { s.AutoRolloutTick(ctx) }},
		{name: "sweep", every: releaseSweepEvery, run: func(ctx context.Context) { s.SweepReleases(ctx) }},
	}
	return l
}

func (l *ReleaseLoop) Step(name string) *relStep {
	for _, st := range l.Steps {
		if st.name == name {
			return st
		}
	}
	return nil
}

// RunRelease runs the release loop until ctx ends. Only the ledger host has
// a rollout engine: elsewhere it returns at once.
func (s *Service) RunRelease(ctx context.Context) {
	l := s.RelLoop
	if l == nil || s.Rollout == nil || s.fleet() == nil || s.todos() == nil {
		return
	}
	s.Rollout.ResumeAfterRestart()
	t := time.NewTimer(l.Every())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			l.Pass(ctx)
			t.Reset(l.Every())
		}
	}
}

// every is the time to the next pass: the live tick while a rollout is
// live, else the idle one.
func (l *ReleaseLoop) Every() time.Duration {
	// Peek: a tick holds the engine's lock across its calls out, and the
	// clock must not wait for it (the file is written atomically).
	if j, ok := l.s.Rollout.Peek(); ok && j.Live() {
		return l.Live
	}
	return l.Idle
}

// pass runs the steps that are due, in order.
func (l *ReleaseLoop) Pass(ctx context.Context) {
	now := l.Now()
	l.Mu.Lock()
	l.passes++
	l.Mu.Unlock()
	for _, st := range l.Steps {
		if ctx.Err() != nil {
			return
		}
		l.Mu.Lock()
		if st.Next.IsZero() && st.every > 0 {
			st.Next = now.Add(st.every) // a step starts as its own ticker did
		}
		// A second of slack: the passes are not exactly on time.
		due := st.every <= 0 || !now.Add(time.Second).Before(st.Next)
		if !due || st.running {
			l.Mu.Unlock()
			continue
		}
		st.running = true
		st.Runs++
		if st.every > 0 {
			st.Next = now.Add(st.every)
		}
		l.Mu.Unlock()
		l.run(ctx, st)
	}
}

// run runs one step and waits for it at most the box.
func (l *ReleaseLoop) run(ctx context.Context, st *relStep) {
	done := make(chan struct{})
	l.s.spawn(func() {
		defer close(done)
		defer func() {
			l.Mu.Lock()
			st.running = false
			l.Mu.Unlock()
		}()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("release loop: %s: %v", st.name, r)
			}
		}()
		st.run(ctx)
	})
	t := time.NewTimer(l.box)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		l.Mu.Lock()
		l.boxed++
		l.Mu.Unlock()
	}
}

// ---- the one fleet answer ----

// relHostsCache is the last relHosts answer the release loop's steps share.
type relHostsCache struct {
	fetch sync.Mutex // one fan-out at a time: a second caller waits and reuses it
	Mu    sync.Mutex
	Ttl   time.Duration
	gen   uint64 // bumped by drop: an answer asked for before it is not kept
	At    time.Time
	hosts []RelHost
	Asks  int // fan-outs made (tests)
}

func (c *relHostsCache) get(now time.Time) ([]RelHost, uint64, bool) {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if c.hosts != nil && now.Sub(c.At) < c.Ttl {
		return cloneHosts(c.hosts), c.gen, true
	}
	return nil, c.gen, false
}

func cloneHosts(h []RelHost) []RelHost { return append([]RelHost(nil), h...) }

// relHostsCached is relHosts, reused for relHostsTTL: the steps of one
// release-loop pass ask every peer once between them. The caller gets its
// own copy, which it may mark.
func (s *Service) RelHostsCached(ctx context.Context) []RelHost {
	c := &s.RelCache
	if h, _, ok := c.get(time.Now()); ok {
		return h
	}
	c.fetch.Lock()
	defer c.fetch.Unlock()
	h, gen, ok := c.get(time.Now())
	if ok {
		return h // another caller asked while this one waited
	}
	hosts := s.RelHosts(ctx)
	c.Mu.Lock()
	c.Asks++
	if c.gen == gen && ctx.Err() == nil {
		c.hosts, c.At = cloneHosts(hosts), time.Now()
	}
	c.Mu.Unlock()
	return hosts
}

// dropRelHosts forgets the cached answer: an upgrade or a deploy was just
// started, so the next step asks the fleet afresh.
func (s *Service) DropRelHosts() {
	c := &s.RelCache
	c.Mu.Lock()
	c.gen++
	c.hosts = nil
	c.Mu.Unlock()
}
