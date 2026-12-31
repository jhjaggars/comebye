package holder

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// A come-back may move an agent to a newer copy of its program (Upgrade).
// The newer copy has to show that it is up before it counts: until then the
// holder takes nothing for the agent, so that no message is ever written to a
// copy that may be given up. One that quits instead is replaced by the copy
// the agent had, on the same command.

// Move is a newer command for a come-back.
type Move struct {
	// Name is what moves, for the journal and the log ("claude 2.0.0").
	Name string
	// Argv is the newer command; its first word is the newer program.
	Argv []string
	// Fallback is the command the agent had, nil when its program is gone:
	// then Argv is all there is, and nothing is tried.
	Fallback []string
	// Probe is a line written to the agent as it starts (not journalled),
	// and Up reports whether a line of its output answers it.
	Probe string
	Up    func(line string) bool
	// Adopt writes the newer command into the spec, once it is up. Reject
	// notes there that it did not come up where the older one did.
	Adopt, Reject func(*Spec)
}

// Upgrade, when set (main, by the driver), is the move s's next start should
// make; nil for none. It is asked only when an agent is started again.
var Upgrade func(Spec) *Move

// TrialWait is how long a newer copy has to answer before it is given up.
var TrialWait = 2 * time.Minute

// TrialStartDelay holds a trial back between its start and the journal's word
// of it: for tests, which widen that window.
var TrialStartDelay time.Duration

type trialEnd int

const (
	trialUp     trialEnd = iota // it answered
	trialFailed                 // it quit by itself, or said nothing for TrialWait
	trialLeft                   // neither: stopped, killed, or still silent on the copy it had
)

// comeBack starts the agent again: on argv, or on move's newer command with
// the older one to fall back to. serve starts answering the socket, which a
// trial does before it waits, so that the holder can be read and stopped; but
// not before the journal has the start: until then its last word is that the
// agent went down, and a message would be refused.
func (h *holder) comeBack(ctx context.Context, argv []string, reason string, move *Move, serve func()) (chan error, *sync.WaitGroup, error) {
	if move == nil {
		return h.start(argv, reason)
	}
	if move.Fallback == nil {
		h.updateSpec(move.Adopt)
		h.o.Logf("holder %s: moved to %s (the copy it had is gone)", h.o.ID, move.Name)
		return h.start(move.Argv, reason+", moved to "+move.Name)
	}
	gate := make(chan struct{})
	h.mu.Lock()
	h.gate = gate
	h.st.State, h.st.AgentPID, h.st.Argv = "starting", 0, nil
	h.mu.Unlock()
	alive := false
	defer func() {
		h.mu.Lock()
		h.gate, h.up = nil, nil
		if alive && h.st.State == "starting" {
			h.st.State = "running"
		}
		h.mu.Unlock()
		close(gate)
	}()

	waited, pumps, end, err := h.try(ctx, move, move.Argv, reason+", trying "+move.Name, true, serve)
	switch {
	case err != nil:
		h.append(KindErr, "could not start "+move.Name+": "+err.Error())
	case end == trialUp:
		alive = true
		h.updateSpec(move.Adopt)
		h.o.Logf("holder %s: moved to %s", h.o.ID, move.Name)
		return waited, pumps, nil
	case end == trialLeft:
		alive = len(waited) == 0
		return waited, pumps, nil
	default:
		drain(pumps)
	}
	waited, pumps, end, err = h.try(ctx, move, move.Fallback, reason+", back on the earlier copy as "+move.Name+" did not resume", false, serve)
	if err != nil {
		return nil, nil, err
	}
	alive = len(waited) == 0
	if end == trialUp {
		h.updateSpec(move.Reject)
		h.o.Logf("holder %s: %s did not resume the session: back on the earlier copy, and not tried again for this agent", h.o.ID, move.Name)
	} else {
		h.o.Logf("holder %s: %s did not resume the session, and the earlier copy did not show that it does: tried again next time", h.o.ID, move.Name)
	}
	return waited, pumps, nil
}

// try starts argv and waits for its answer to move's probe. kill says that
// one still silent after TrialWait is ended. What it ended with is left in
// waited. serve is comeBack's.
func (h *holder) try(ctx context.Context, move *Move, argv []string, reason string, kill bool, serve func()) (chan error, *sync.WaitGroup, trialEnd, error) {
	up := make(chan struct{})
	var once sync.Once
	h.mu.Lock()
	h.up = func(line string) {
		if move.Up(line) {
			once.Do(func() { close(up) })
		}
	}
	h.mu.Unlock()
	waited, pumps, err := h.start(argv, reason)
	if err != nil {
		return nil, nil, trialFailed, err
	}
	serve()
	// Not waited for: a program that reads nothing must not hold this.
	go func() {
		h.inMu.Lock()
		defer h.inMu.Unlock()
		_, _ = h.stdin.WriteString(move.Probe + "\n")
	}()
	answered := func() bool {
		select {
		case <-up:
			return true
		default:
			return false
		}
	}
	limit := time.NewTimer(TrialWait)
	defer limit.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-up:
			return waited, pumps, trialUp, nil
		case werr := <-waited:
			drain(pumps)
			waited <- werr
			switch {
			case answered():
				return waited, pumps, trialUp, nil
			case ctx.Err() == nil && !h.stopping() && quit(werr):
				return waited, pumps, trialFailed, nil
			}
			return waited, pumps, trialLeft, nil
		case <-ctx.Done():
			return waited, pumps, trialLeft, nil
		case <-tick.C:
			if h.stopping() {
				// A stop that came between two copies missed this one.
				signalGroup(h.status().AgentPID, syscall.SIGTERM)
				return waited, pumps, trialLeft, nil
			}
		case <-limit.C:
			if !kill {
				return waited, pumps, trialLeft, nil
			}
			waited <- h.terminate(waited)
			return waited, pumps, trialFailed, nil
		}
	}
}

// quit reports whether the agent ended of its own accord: not killed by a
// signal, nor with the status of one (128 and up, as a program that catches
// it ends).
func quit(err error) bool {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode() >= 0 && ee.ExitCode() < 128
	}
	return err == nil
}

// drain waits for the agent's output to be journalled, a while: a child of
// it may keep it open.
func drain(pumps *sync.WaitGroup) {
	done := make(chan struct{})
	go func() { pumps.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

func (h *holder) stopping() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopReq
}

// settled waits while a newer copy is being tried.
func (h *holder) settled() {
	h.mu.Lock()
	gate := h.gate
	h.mu.Unlock()
	if gate != nil {
		<-gate
	}
}

// updateSpec changes the spec on disk, and the holder's copy of it.
func (h *holder) updateSpec(change func(*Spec)) {
	if change == nil {
		return
	}
	h.specMu.Lock()
	defer h.specMu.Unlock()
	s, err := ReadSpec(h.o.Dir, h.o.ID)
	if err != nil {
		h.o.Logf("holder %s: spec: %v", h.o.ID, err)
		return
	}
	change(&s)
	if err := WriteSpec(h.o.Dir, s); err != nil {
		h.o.Logf("holder %s: spec: %v", h.o.ID, err)
		return
	}
	h.mu.Lock()
	h.spec = s
	h.mu.Unlock()
}
