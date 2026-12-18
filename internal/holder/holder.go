// Package holder keeps agents running while comebye restarts or upgrades.
//
// One small holder process per agent runs the agent as its child, writes
// everything the agent says and is sent to the agent's journal (journal.go),
// and answers comebye on a unix socket (proto.go): who it holds, the
// journal from any event on, and input for the agent. Holders run in a
// service of their own (deploy/comebye-agents.service, Daemon), so
// restarting or upgrading comebye does not touch them, and restarting that
// service does not either: it restarts only the daemon, which starts a
// holder for every agent that should run and has none.
//
// A held agent is named by its id (id.go), which it carries as
// $COMEBYE_AGENT_ID in place of herdr's $HERDR_PANE_ID.
package holder

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

// Version is this binary's comebye version (main sets it); a holder says it
// in hello.
var Version = "dev"

// Options are a holder's.
type Options struct {
	Dir string
	ID  string
	// Env is what the agent's environment is made from (AgentEnv);
	// default os.Environ().
	Env  []string
	Logf func(format string, args ...any)
}

// stopGrace is how long an agent has to end after SIGTERM before SIGKILL.
const stopGrace = 5 * time.Second

type holder struct {
	o    Options
	spec Spec
	ln   net.Listener

	mu      sync.Mutex
	j       *Journal
	dirty   bool
	subs    map[*sub]struct{}
	st      Status
	ended   bool // the agent is gone and its last event written
	stopReq bool

	inMu  sync.Mutex
	stdin *os.File

	exited chan struct{} // closed when the agent process has ended
	conns  sync.WaitGroup
}

// sub is one reader following the journal.
type sub struct {
	ch     chan Event
	behind bool // it fell behind and was let go: it reads on from its cursor
}

const subBuffer = 4096

// Run is id's holder: it starts the agent, journals it and serves its
// socket until the agent ends or ctx does (the holder was signalled: the
// agent is stopped, and comes back when a holder is next started for it).
func Run(ctx context.Context, o Options) error {
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	if o.Env == nil {
		o.Env = os.Environ()
	}
	spec, err := ReadSpec(o.Dir, o.ID)
	if err != nil {
		return err
	}
	if spec.State != StateRun {
		return fmt.Errorf("%s is %s, not to be run", o.ID, spec.State)
	}
	lock, err := takeLock(path(o.Dir, o.ID, ".lock"), 2*time.Second)
	if err != nil {
		return err
	}
	defer func() {
		unlock(lock)
		lock.Close()
	}()
	j, err := OpenJournal(JournalPath(o.Dir, o.ID), spec.JournalLimit)
	if err != nil {
		return err
	}
	defer j.Close()
	if j.Torn > 0 || j.Damaged > 0 {
		o.Logf("holder %s: journal: cut a torn last record (%d bytes), %d damaged records skipped", o.ID, j.Torn, j.Damaged)
	}
	h := &holder{o: o, spec: spec, j: j, subs: map[*sub]struct{}{}, exited: make(chan struct{})}
	h.st = Status{ID: o.ID, Version: Version, HolderPID: os.Getpid(), State: "starting", Last: j.Next() - 1, Damaged: j.Damaged}

	reason, argv := "new", spec.Argv
	switch j.Last().Kind {
	case "":
	case KindExit, KindStop:
		reason = "started again"
	case KindDown:
		reason = "back after its holder was stopped"
		argv = resumeArgv(spec)
	default:
		reason = "back after its holder was lost (killed, or the machine went down)"
		argv = resumeArgv(spec)
	}

	sock := SocketPath(o.Dir, o.ID)
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	h.ln = ln
	defer func() {
		ln.Close()
		_ = os.Remove(sock)
	}()
	if err := os.Chmod(sock, 0o600); err != nil {
		return err
	}

	waited, pumps, err := h.start(argv, reason)
	if err != nil {
		h.append(KindExit, "could not start: "+err.Error())
		h.markSpec(StateExited)
		return err
	}
	go h.accept()
	stopSync := h.syncer()
	defer stopSync()

	var werr error
	down := false
	select {
	case werr = <-waited:
	case <-ctx.Done():
		down = true
		h.append(KindDown, "the holder was told to stop: the agent is stopped, and comes back when its holder starts again")
		werr = h.terminate(waited)
	}
	close(h.exited)
	pumpsDone := make(chan struct{})
	go func() { pumps.Wait(); close(pumpsDone) }()
	select {
	case <-pumpsDone:
	case <-time.After(2 * time.Second): // a child of the agent keeps its output open
	}
	if !down {
		h.append(KindExit, exitText(werr))
		h.mu.Lock()
		stopped := h.stopReq
		h.mu.Unlock()
		if !stopped {
			h.markSpec(StateExited)
		}
	}
	h.end()
	return nil
}

func resumeArgv(s Spec) []string {
	if len(s.Resume) > 0 {
		return s.Resume
	}
	return s.Argv
}

func exitText(err error) string {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return "exited 0"
	case errors.As(err, &ee):
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return "killed by " + ws.Signal().String()
		}
		return fmt.Sprintf("exited %d", ee.ExitCode())
	}
	return err.Error()
}

// start starts the agent: waited answers its end, pumps its output's end.
func (h *holder) start(argv []string, reason string) (<-chan error, *sync.WaitGroup, error) {
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = h.spec.Dir
	cmd.Env = append(AgentEnv(h.o.Env, h.o.ID), h.spec.Env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = inR, outW, errW
	cmd.SysProcAttr = agentAttr()
	started := make(chan error, 1)
	waited := make(chan error, 1)
	// The agent's death signal fires when the thread that started it ends,
	// so one locked thread starts it and waits for it, and ends only after.
	go func() {
		runtime.LockOSThread()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		waited <- cmd.Wait()
	}()
	err = <-started
	inR.Close()
	outW.Close()
	errW.Close()
	if err != nil {
		inW.Close()
		outR.Close()
		errR.Close()
		return nil, nil, err
	}
	h.stdin = inW
	h.mu.Lock()
	h.st.AgentPID, h.st.State, h.st.Started, h.st.Argv = cmd.Process.Pid, "running", time.Now().UTC(), argv
	h.appendLocked(KindStart, fmt.Sprintf("%s: pid %d: %s", reason, cmd.Process.Pid, strings.Join(argv, " ")))
	h.mu.Unlock()
	pumps := &sync.WaitGroup{}
	for _, p := range []struct {
		f    *os.File
		kind string
	}{{outR, KindOut}, {errR, KindErr}} {
		pumps.Add(1)
		go func() {
			defer pumps.Done()
			defer p.f.Close()
			h.pump(p.f, p.kind)
		}()
	}
	return waited, pumps, nil
}

// pump journals what the agent writes, a line at a time. A line longer
// than one event is journalled in pieces, each but the last with kind+"+"
// (out+, err+), and cut only between whole characters, so the pieces join
// back into the line exactly.
func (h *holder) pump(r io.Reader, kind string) {
	// Room for the few bytes of a character carried over from a piece.
	br := bufio.NewReaderSize(r, maxData-utf8.UTFMax)
	var carry []byte
	for {
		line, err := br.ReadSlice('\n')
		full := errors.Is(err, bufio.ErrBufferFull)
		piece := append(carry, line...)
		carry = nil
		if full {
			// End the piece on a whole character; the rest starts the next.
			for i := len(piece) - 1; i >= 0 && i >= len(piece)-utf8.UTFMax; i-- {
				if utf8.RuneStart(piece[i]) {
					if !utf8.FullRune(piece[i:]) {
						carry = append([]byte(nil), piece[i:]...)
						piece = piece[:i]
					}
					break
				}
			}
		}
		if len(piece) > 0 {
			k := kind
			if full {
				k += "+" // a piece: the line goes on in the next event
			}
			h.append(k, strings.TrimSuffix(string(piece), "\n"))
		}
		if err != nil && !full {
			return
		}
	}
}

// terminate stops the agent's process group: SIGTERM, then SIGKILL.
func (h *holder) terminate(waited <-chan error) error {
	pid := h.status().AgentPID
	signalGroup(pid, syscall.SIGTERM)
	select {
	case err := <-waited:
		return err
	case <-time.After(stopGrace):
	}
	signalGroup(pid, syscall.SIGKILL)
	return <-waited
}

func (h *holder) append(kind, data string) (Event, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.appendLocked(kind, data)
}

// appendLocked writes an event and hands it to every reader that follows.
func (h *holder) appendLocked(kind, data string) (Event, error) {
	if h.ended {
		return Event{}, errors.New("the holder has ended")
	}
	e, err := h.j.Append(kind, data)
	if err != nil {
		h.o.Logf("holder %s: journal: %v", h.o.ID, err)
		return Event{}, err
	}
	h.dirty = true
	h.st.Last = e.Seq
	for s := range h.subs {
		select {
		case s.ch <- e:
		default: // too far behind: it reads on from its cursor
			s.behind = true
			close(s.ch)
			delete(h.subs, s)
		}
	}
	return e, nil
}

// syncer flushes the journal to the disk every second it changed.
func (h *holder) syncer() (stop func()) {
	done := make(chan struct{})
	tick := time.NewTicker(time.Second)
	go func() {
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				h.mu.Lock()
				if h.dirty && !h.ended {
					_ = h.j.Sync()
					h.dirty = false
				}
				h.mu.Unlock()
			}
		}
	}()
	return func() { close(done) }
}

// end closes every reader's stream after the last event, and waits a
// little for them to be sent.
func (h *holder) end() {
	h.mu.Lock()
	h.ended = true
	h.st.State = "exited"
	_ = h.j.Sync()
	for s := range h.subs {
		close(s.ch)
		delete(h.subs, s)
	}
	h.mu.Unlock()
	h.ln.Close()
	done := make(chan struct{})
	go func() { h.conns.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

func (h *holder) status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.st
	if h.stopReq && st.State == "running" {
		st.State = "stopping"
	}
	return st
}

func (h *holder) markSpec(state string) {
	s, err := ReadSpec(h.o.Dir, h.o.ID)
	if err != nil {
		s = h.spec
	}
	s.State = state
	if err := WriteSpec(h.o.Dir, s); err != nil {
		h.o.Logf("holder %s: spec: %v", h.o.ID, err)
	}
}

func (h *holder) accept() {
	for {
		c, err := h.ln.Accept()
		if err != nil {
			return
		}
		h.conns.Add(1)
		go func() {
			defer h.conns.Done()
			defer c.Close()
			h.serve(c)
		}()
	}
}

// writeTimeout bounds one answer to a reader that stopped reading.
const writeTimeout = 30 * time.Second

func (h *holder) serve(c net.Conn) {
	br := bufio.NewReader(c)
	dec := json.NewDecoder(br)
	bw := bufio.NewWriter(c)
	enc := json.NewEncoder(bw)
	send := func(a Answer) error {
		a.V = Proto
		_ = c.SetWriteDeadline(time.Now().Add(writeTimeout))
		if err := enc.Encode(a); err != nil {
			return err
		}
		return bw.Flush()
	}
	fail := func(code, msg string) error { return send(Answer{Code: code, Error: msg}) }
	for {
		var req Request
		if err := dec.Decode(&req); err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				_ = fail("bad_request", "not a request: "+err.Error())
			}
			return
		}
		var err error
		switch req.Op {
		case "hello":
			st := h.status()
			err = send(Answer{OK: true, Proto: Proto, Ops: Ops, Status: &st})
		case "read":
			var more bool
			more, err = h.read(c, dec, send, req)
			if !more {
				return
			}
		case "send", "write":
			var e Event
			if e, err = h.send(req.Text, req.Op == "write" && req.More); err != nil {
				err = fail("send_failed", err.Error())
			} else {
				err = send(Answer{OK: true, Seq: e.Seq})
			}
		case "stop":
			h.stop()
			err = send(Answer{OK: true})
		default:
			err = fail("unsupported", fmt.Sprintf("this holder (protocol %d) has no op %q", Proto, req.Op))
		}
		if err != nil {
			return
		}
	}
}

// read answers a read; more is false when the connection is done (a
// stream that ended, or a failed write).
func (h *holder) read(c net.Conn, dec *json.Decoder, send func(Answer) error, req Request) (more bool, err error) {
	h.mu.Lock()
	evs, first, _, rerr := ReadJournal(JournalPath(h.o.Dir, h.o.ID), req.After)
	last := h.j.Next() - 1
	var s *sub
	if rerr == nil && req.Follow && !h.ended {
		s = &sub{ch: make(chan Event, subBuffer)}
		h.subs[s] = struct{}{}
	}
	h.mu.Unlock()
	if rerr != nil {
		return true, send(Answer{Code: "journal", Error: rerr.Error()})
	}
	if s != nil {
		defer func() {
			h.mu.Lock()
			if _, ok := h.subs[s]; ok {
				delete(h.subs, s)
				close(s.ch)
			}
			h.mu.Unlock()
		}()
	}
	if err := send(Answer{OK: true, First: first, Last: last}); err != nil {
		return false, err
	}
	want := req.After + 1
	emit := func(e Event) error {
		if e.Seq < want {
			return nil
		}
		if e.Seq > want {
			if err := send(Answer{Gap: &Gap{From: want, To: e.Seq - 1}}); err != nil {
				return err
			}
		}
		want = e.Seq + 1
		return send(Answer{Ev: &e})
	}
	for _, e := range evs {
		if err := emit(e); err != nil {
			return false, err
		}
	}
	if s == nil {
		return !req.Follow, send(Answer{End: true})
	}
	// Following: the connection now only streams. A client that hangs up
	// ends it.
	gone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, io.MultiReader(dec.Buffered(), c))
		close(gone)
	}()
	for {
		select {
		case e, ok := <-s.ch:
			if !ok {
				h.mu.Lock()
				behind := s.behind
				h.mu.Unlock()
				if behind {
					return false, send(Answer{Code: "behind", Error: "this reader fell behind; read on from the last event it saw"})
				}
				return false, send(Answer{End: true})
			}
			if err := emit(e); err != nil {
				return false, err
			}
		case <-gone:
			return false, nil
		}
	}
}

// send writes text and a newline to the agent's standard input, journalled
// first. With more (write's), text is a piece of a longer line: it is
// written as it is, with no newline, and journalled as in+.
func (h *holder) send(text string, more bool) (Event, error) {
	if len(text) > maxData {
		return Event{}, fmt.Errorf("the text is longer than %d bytes", maxData)
	}
	h.inMu.Lock()
	defer h.inMu.Unlock()
	h.mu.Lock()
	if h.ended || h.st.State != "running" || h.stopReq {
		h.mu.Unlock()
		return Event{}, errors.New("the agent is not running")
	}
	kind := KindIn
	if more {
		kind = KindInPart
	}
	e, err := h.appendLocked(kind, text)
	h.mu.Unlock()
	if err != nil {
		return Event{}, err
	}
	if !more && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	_ = h.stdin.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(h.stdin, text); err != nil {
		return Event{}, fmt.Errorf("the agent did not take it: %v", err)
	}
	return e, nil
}

// stop stops the agent for good: its spec says stopped, so it is not started
// again. It waits a little for the agent to end.
func (h *holder) stop() {
	h.mu.Lock()
	if h.stopReq || h.ended {
		h.mu.Unlock()
		return
	}
	h.stopReq = true
	pid := h.st.AgentPID
	h.appendLocked(KindStop, "stopped on request")
	h.mu.Unlock()
	h.markSpec(StateStopped)
	signalGroup(pid, syscall.SIGTERM)
	select {
	case <-h.exited:
		return
	case <-time.After(stopGrace):
	}
	signalGroup(pid, syscall.SIGKILL)
	select {
	case <-h.exited:
	case <-time.After(stopGrace):
	}
}
