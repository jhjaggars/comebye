package holder

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The test binary is also comebye holder: the daemon starts holders with
// it, and holders run the fake agent with it.
func TestMain(m *testing.M) {
	if os.Getenv("HOLDER_TEST_MAIN") == "1" && len(os.Args) > 1 && os.Args[1] == "holder" {
		os.Exit(Main(os.Args[2:], os.Stdout, os.Stderr, os.Getenv))
	}
	os.Setenv("HOLDER_TEST_MAIN", "1")
	os.Exit(m.Run())
}

// shortDir is a holders directory with a short path (a unix socket's path
// is at most 107 bytes).
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "hld")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	if err := EnsureDir(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func fakeArgv(dir string, chunks int, delay time.Duration) []string {
	return []string{os.Args[0], "holder", "fake-agent", "--session-dir", dir, "--chunks", fmt.Sprint(chunks), "--delay", delay.String()}
}

func newSpec(t *testing.T, dir string, chunks int, delay time.Duration, limit int64) Spec {
	t.Helper()
	s := Spec{ID: NewID(), Argv: fakeArgv(dir, chunks, delay), Dir: dir, State: StateRun, Created: time.Now(), JournalLimit: limit}
	if err := WriteSpec(dir, s); err != nil {
		t.Fatal(err)
	}
	return s
}

func waitFor(t *testing.T, what string, d time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// runHolder runs id's holder in this process until the test ends.
func runHolder(t *testing.T, dir, id string, env []string) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Options{Dir: dir, ID: id, Env: env, Logf: t.Logf}) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Error("the holder did not end")
			}
		})
	}
	t.Cleanup(stop)
	waitFor(t, "the holder", 10*time.Second, func() bool {
		c, err := Dial(dir, id, time.Second)
		if err != nil {
			return false
		}
		c.Close()
		return true
	})
	return stop
}

func dial(t *testing.T, dir, id string) *Conn {
	t.Helper()
	c, err := Dial(dir, id, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func journal(t *testing.T, dir, id string) []Event {
	t.Helper()
	evs, _, _, err := ReadJournal(JournalPath(dir, id), 0)
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func hasOut(evs []Event, data string) bool {
	for _, e := range evs {
		if e.Kind == KindOut && e.Data == data {
			return true
		}
	}
	return false
}

// contiguous checks that seqs are 1..n with none missing or repeated.
func contiguous(t *testing.T, what string, seqs []uint64) {
	t.Helper()
	for i, s := range seqs {
		if s != uint64(i+1) {
			t.Fatalf("%s: event %d is number %d (%v)", what, i+1, s, seqs)
		}
	}
}

// ---- the journal ----

// A torn last record (a holder killed mid-write) is cut off; a damaged one
// in the middle is skipped and counted, and a reader is told of the gap;
// numbering goes on after the highest whole record.
func TestDamagedJournal(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.journal")
	j, err := OpenJournal(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if _, err := j.Append(KindOut, fmt.Sprint("line ", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	j.Close()
	b, _ := os.ReadFile(p)
	lines := strings.SplitAfter(string(b), "\n")
	lines[2] = strings.Replace(lines[2], "line 3", "line X", 1) // its checksum no longer matches
	torn := lines[4][:len(lines[4])/2]                          // the fifth, half written
	if err := os.WriteFile(p, []byte(lines[0]+lines[1]+lines[2]+lines[3]+torn), 0o600); err != nil {
		t.Fatal(err)
	}
	evs, first, bad, err := ReadJournal(p, 0)
	if err != nil || first != 1 || bad != 2 || len(evs) != 3 || evs[2].Seq != 4 {
		t.Fatalf("read: %v first %d damaged %d err %v", evs, first, bad, err)
	}
	j, err = OpenJournal(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	if j.Torn == 0 || j.Damaged != 1 || j.Next() != 5 {
		t.Fatalf("reopened: torn %d damaged %d next %d", j.Torn, j.Damaged, j.Next())
	}
	if e, err := j.Append(KindOut, "after"); err != nil || e.Seq != 5 {
		t.Fatalf("append after repair: %v %v", e, err)
	}
	j.Close()
	if evs, _, bad, _ = ReadJournal(p, 0); bad != 1 || len(evs) != 4 || evs[3].Data != "after" {
		t.Fatalf("after: %v damaged %d", evs, bad)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
}

// The journal never holds much more than twice its limit; what rolled out
// is a gap, and the rest reads in order.
func TestFullJournal(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.journal")
	const limit = 2048
	j, err := OpenJournal(p, limit)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 500 {
		if _, err := j.Append(KindOut, fmt.Sprint("a line of output, number ", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	j.Close()
	for _, f := range []string{p, p + ".1"} {
		st, err := os.Stat(f)
		if err != nil || st.Size() > limit || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, st, err)
		}
	}
	evs, first, bad, err := ReadJournal(p, 0)
	if err != nil || bad != 0 || first <= 1 || evs[0].Seq != first || evs[len(evs)-1].Seq != 500 {
		t.Fatalf("first %d damaged %d err %v", first, bad, err)
	}
	for i, e := range evs {
		if e.Seq != first+uint64(i) {
			t.Fatalf("out of order at %d: %d", i, e.Seq)
		}
	}
	if j, err = OpenJournal(p, limit); err != nil || j.Next() != 501 {
		t.Fatalf("reopened: next %d %v", j.Next(), err)
	}
	j.Close()
}

// ---- a holder ----

// The agent runs with its own id and no HERDR_ variable; it takes input,
// and its output is journalled; the socket and journal are this user's.
func TestHolderRunsTheAgent(t *testing.T) {
	dir := shortDir(t)
	s := newSpec(t, dir, 2, 10*time.Millisecond, 0)
	env := append(os.Environ(), "HERDR_PANE_ID=w1:p1", "HERDR_SOCKET_PATH=/x")
	runHolder(t, dir, s.ID, env)
	c := dial(t, dir, s.ID)
	if st := c.Status(); c.Hello.Proto != Proto || st == nil || st.ID != s.ID || st.State != "running" || st.AgentPID == 0 {
		t.Fatalf("hello: %+v", c.Hello)
	}
	if _, err := c.Send("hi"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the turn", 10*time.Second, func() bool { return hasOut(journal(t, dir, s.ID), "turn 1 done") })
	evs := journal(t, dir, s.ID)
	if !hasOut(evs, "fake agent: session "+s.ID+", 0 turns so far, herdr pane none") {
		t.Fatalf("the agent's environment: %v", evs)
	}
	for _, f := range []string{SocketPath(dir, s.ID), JournalPath(dir, s.ID), path(dir, s.ID, ".json")} {
		if st, err := os.Stat(f); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", f, st, err)
		}
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode())
	}
	// An op the holder does not know is answered, and the connection goes on.
	raw, err := net.Dial("unix", SocketPath(dir, s.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	br := bufio.NewReader(raw)
	fmt.Fprintln(raw, `{"v":9,"op":"teleport","future":true}`)
	line, _ := br.ReadString('\n')
	fmt.Fprintln(raw, `{"v":9,"op":"hello"}`)
	line2, _ := br.ReadString('\n')
	if !strings.Contains(line, `"code":"unsupported"`) || !strings.Contains(line2, `"proto":1`) {
		t.Fatalf("unknown op: %s / %s", line, line2)
	}
	// Stopped: the spec says so, and nothing starts it again.
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop", 10*time.Second, func() bool { return !Held(dir, s.ID) })
	if sp, _ := ReadSpec(dir, s.ID); sp.State != StateStopped {
		t.Fatalf("spec after stop: %+v", sp)
	}
	evs = journal(t, dir, s.ID)
	if evs[len(evs)-2].Kind != KindStop || evs[len(evs)-1].Kind != KindExit {
		t.Fatalf("the end: %v", evs[len(evs)-3:])
	}
}

// A holder over a damaged journal starts, goes on numbering after the last
// whole record, and tells a reader of the damaged one.
func TestHolderOverADamagedJournal(t *testing.T) {
	dir := shortDir(t)
	s := newSpec(t, dir, 1, time.Millisecond, 0)
	jp := JournalPath(dir, s.ID)
	j, err := OpenJournal(jp, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"one", "two", "three"} {
		j.Append(KindOut, d)
	}
	j.Close()
	b, _ := os.ReadFile(jp)
	b = []byte(strings.Replace(string(b), "two", "tw0", 1))
	b = append(b, "0badc0de {\"seq\":4,\"k\":\"ou"...) // torn
	os.WriteFile(jp, b, 0o600)
	runHolder(t, dir, s.ID, nil)
	c := dial(t, dir, s.ID)
	if c.Status().Damaged != 1 {
		t.Fatalf("hello: %+v", c.Status())
	}
	var got []string
	err = c.Read(0, false, func(a Answer) error {
		if a.Gap != nil {
			got = append(got, fmt.Sprintf("gap %d..%d", a.Gap.From, a.Gap.To))
		} else {
			got = append(got, fmt.Sprintf("%d %s", a.Ev.Seq, a.Ev.Kind))
		}
		return nil
	})
	if err != nil || len(got) < 4 || got[0] != "1 out" || got[1] != "gap 2..2" || got[2] != "3 out" || got[3] != "4 start" {
		t.Fatalf("read: %v %v", got, err)
	}
}

// A full journal: the agent goes on, a reader from the start is told what
// rolled out, then reads on in order.
func TestHolderWithAFullJournal(t *testing.T) {
	dir := shortDir(t)
	s := newSpec(t, dir, 200, 0, 4096)
	runHolder(t, dir, s.ID, nil)
	c := dial(t, dir, s.ID)
	c.Send("fill it")
	waitFor(t, "the turn", 20*time.Second, func() bool { return hasOut(journal(t, dir, s.ID), "turn 1 done") })
	var gaps []Gap
	var seqs []uint64
	if err := c.Read(0, false, func(a Answer) error {
		if a.Gap != nil {
			gaps = append(gaps, *a.Gap)
		} else {
			seqs = append(seqs, a.Ev.Seq)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(gaps) != 1 || gaps[0].From != 1 || gaps[0].To+1 != seqs[0] {
		t.Fatalf("gaps %v, first read %d", gaps, seqs[0])
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] != seqs[i-1]+1 {
			t.Fatalf("out of order: %v", seqs)
		}
	}
	if st, _ := os.Stat(JournalPath(dir, s.ID)); st.Size() > 4096 {
		t.Fatalf("journal size %d", st.Size())
	}
	if _, err := c.Send("still there"); err != nil {
		t.Fatal(err)
	}
}

// ---- reading on ----

var errRestart = errors.New("comebye restarts")

// The acceptance: comebye reads on from the last event it saw, none lost or
// repeated, across its own restarts (the reader stops and starts again from
// its cursor), the holders' service restarting (the holder survives it),
// and the holder being killed (the daemon starts it again, and the agent
// comes back idle on its own session).
func TestReadOnAfterRestarts(t *testing.T) {
	dir := shortDir(t)
	exe := os.Args[0]
	daemon := func() (stop func()) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := Daemon(ctx, DaemonOptions{Dir: dir, Exe: exe, Every: 50 * time.Millisecond, Logf: t.Logf}); err != nil {
				t.Error(err)
			}
		}()
		return func() { cancel(); <-done }
	}
	stopDaemon := daemon()
	s := newSpec(t, dir, 30, 15*time.Millisecond, 0)
	t.Cleanup(func() { // the holders outlive the daemon: end them
		if c, err := Dial(dir, s.ID, time.Second); err == nil {
			c.Stop()
			c.Close()
		}
	})
	waitFor(t, "the holder", 10*time.Second, func() bool { return Held(dir, s.ID) })
	waitFor(t, "the socket", 10*time.Second, func() bool {
		c, err := Dial(dir, s.ID, time.Second)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	holderPID := func() int {
		c, err := Dial(dir, s.ID, time.Second)
		if err != nil {
			return 0
		}
		defer c.Close()
		return c.Status().HolderPID
	}
	send := func(text string) {
		t.Helper()
		var err error
		for range 100 {
			var c *Conn
			if c, err = Dial(dir, s.ID, time.Second); err == nil {
				_, err = c.Send(text)
				c.Close()
				if err == nil {
					return
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal(err)
	}
	cur := Cursor{Path: filepath.Join(t.TempDir(), "cursor")}
	var seen []uint64
	var gaps []Gap
	// readSome reads on until n more events were taken, then "restarts".
	readSome := func(n int) {
		t.Helper()
		taken := 0
		err := ReadOn(dir, s.ID, cur, true, func(e Event) error {
			if taken == n {
				return errRestart // not taken: the next reader gets it
			}
			seen = append(seen, e.Seq)
			taken++
			return nil
		}, func(g Gap) { gaps = append(gaps, g) })
		if !errors.Is(err, errRestart) {
			t.Fatalf("read on: %v", err)
		}
	}
	send("one")
	readSome(5)
	readSome(7) // comebye restarted mid-turn
	// The holders' service restarts: the holder and its agent keep running.
	before := holderPID()
	stopDaemon()
	readSome(5)
	stopDaemon = daemon()
	defer func() { stopDaemon() }()
	if after := holderPID(); after != before || before == 0 {
		t.Fatalf("the holder changed across a service restart: %d -> %d", before, after)
	}
	readSome(5)
	waitFor(t, "turn 1", 20*time.Second, func() bool { return hasOut(journal(t, dir, s.ID), "turn 1 done") })
	// kill -9 the holder in the middle of a turn.
	send("two")
	readSome(4)
	if err := syscall.Kill(before, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a new holder", 20*time.Second, func() bool { p := holderPID(); return p != 0 && p != before })
	waitFor(t, "the agent back on its own session, idle", 10*time.Second, func() bool {
		evs := journal(t, dir, s.ID)
		return hasOut(evs, "fake agent: session "+s.ID+", 2 turns so far, herdr pane none") && evs[len(evs)-1].Data == "idle"
	})
	readSome(3)
	var evs []Event
	send("three")
	waitFor(t, "turn 3", 20*time.Second, func() bool { return hasOut(journal(t, dir, s.ID), "turn 3 done") })
	evs = journal(t, dir, s.ID)
	// Take every event there is, and stop at the next one (none comes).
	stopAt := int(evs[len(evs)-1].Seq) - len(seen)
	taken := 0
	ctxErr := ReadOn(dir, s.ID, cur, false, func(e Event) error {
		seen = append(seen, e.Seq)
		taken++
		return nil
	}, func(g Gap) { gaps = append(gaps, g) })
	if ctxErr != nil || taken != stopAt {
		t.Fatalf("the rest: took %d of %d: %v", taken, stopAt, ctxErr)
	}
	if len(gaps) != 0 {
		t.Fatalf("gaps: %v", gaps)
	}
	contiguous(t, "read on", seen)
	var all []uint64
	for _, e := range evs {
		all = append(all, e.Seq)
	}
	contiguous(t, "journal", all)
	if len(all) != len(seen) {
		t.Fatalf("read %d of %d events", len(seen), len(all))
	}
}

// A look at whether the service runs takes its lock for a moment: a service
// that starts just then waits for it, and does not give up.
func TestDaemonStartsWhileLookedFor(t *testing.T) {
	dir := shortDir(t)
	f, err := takeLock(filepath.Join(dir, "daemon.lock"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Daemon(ctx, DaemonOptions{Dir: dir, Exe: os.Args[0], Logf: t.Logf}) }()
	select {
	case err := <-done:
		t.Fatalf("it gave up: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	unlock(f)
	time.Sleep(200 * time.Millisecond)
	if !DaemonRunning(dir) {
		t.Error("it did not start")
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// comebye holder start waits for the holder, and is content when the
// agent already came and went.
func TestStartCommand(t *testing.T) {
	dir := shortDir(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Daemon(ctx, DaemonOptions{Dir: dir, Exe: os.Args[0], Every: 50 * time.Millisecond, Logf: t.Logf})
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "the daemon", 5*time.Second, func() bool { return DaemonRunning(dir) })
	getenv := func(k string) string {
		if k == "COMEBYE_HOLDERS_DIR" {
			return dir
		}
		return os.Getenv(k)
	}
	var out, errb strings.Builder
	if code := Main([]string{"start", "--", "/bin/sh", "-c", "echo quick"}, &out, &errb, getenv); code != 0 {
		t.Fatalf("start a quick agent: %d %s", code, errb.String())
	}
	id := strings.TrimSpace(out.String())
	waitFor(t, "its exit", 10*time.Second, func() bool {
		s, _ := ReadSpec(dir, id)
		return s.State == StateExited
	})
	if evs := journal(t, dir, id); !hasOut(evs, "quick") || evs[len(evs)-1].Kind != KindExit || evs[len(evs)-1].Data != "exited 0" {
		t.Fatalf("journal: %v", evs)
	}
	// ls lists it, and tail reads its journal with no holder.
	out.Reset()
	if code := Main([]string{"ls"}, &out, &errb, getenv); code != 0 || !strings.Contains(out.String(), id) || !strings.Contains(out.String(), "exited") {
		t.Fatalf("ls: %d %s %s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := Main([]string{"tail", id}, &out, &errb, getenv); code != 0 || !strings.Contains(out.String(), "\tout\tquick") {
		t.Fatalf("tail: %d %s %s", code, out.String(), errb.String())
	}
}

// ---- versions ----

// oldHolder answers as a holder of an older protocol would: a lower version,
// fewer ops (no stop), and fields this comebye does not know.
func oldHolder(t *testing.T, proto int, ops []string) string {
	t.Helper()
	sock := filepath.Join(shortDir(t), "old.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				dec := json.NewDecoder(c)
				out := func(s string) { fmt.Fprintln(c, s) }
				for {
					var req map[string]any
					if dec.Decode(&req) != nil {
						return
					}
					switch req["op"] {
					case "hello":
						b, _ := json.Marshal(ops)
						out(fmt.Sprintf(`{"v":%d,"ok":true,"proto":%d,"ops":%s,"status":{"id":"held-0123456789ab","state":"running","holder_pid":7,"colour":"blue"},"since":"long ago"}`, proto, proto, b))
					case "read":
						out(`{"v":1,"ok":true,"first":1,"last":2,"extra":1}`)
						if req["after"] == nil {
							out(`{"v":1,"ev":{"seq":1,"t":"2026-01-01T00:00:00Z","k":"out","d":"old","mood":"fine"}}`)
						}
						out(`{"v":1,"ev":{"seq":2,"t":"2026-01-01T00:00:01Z","k":"out","d":"older"}}`)
						out(`{"v":1,"end":true}`)
					case "send":
						out(`{"v":1,"ok":true,"seq":3}`)
					default:
						out(`{"v":1,"code":"unsupported","error":"no such op"}`)
					}
				}
			}()
		}
	}()
	return sock
}

// An old holder with a new comebye: it reads on and sends as before, and
// what the old holder lacks is a clear error, never a guess.
func TestOldHolderNewComebye(t *testing.T) {
	sock := oldHolder(t, 1, []string{"hello", "read", "send"})
	c, err := DialPath(sock, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Hello.Proto != 1 || c.Status().ID != "held-0123456789ab" {
		t.Fatalf("hello: %+v", c.Hello)
	}
	var got []string
	if err := c.Read(1, false, func(a Answer) error { got = append(got, a.Ev.Data); return nil }); err != nil || len(got) != 1 || got[0] != "older" {
		t.Fatalf("read: %v %v", got, err)
	}
	if seq, err := c.Send("hi"); err != nil || seq != 3 {
		t.Fatalf("send: %d %v", seq, err)
	}
	if err := c.Stop(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("stop on an old holder: %v", err)
	}
	// One older than this comebye can talk to is refused at hello.
	if _, err := DialPath(oldHolder(t, 0, []string{"hello"}), 5*time.Second); err == nil || !strings.Contains(err.Error(), "protocol 0") {
		t.Fatalf("a too-old holder: %v", err)
	}
}

// park and restart stop the agent only when nothing happened since the event
// they are asked after, unless forced; parked, a holder does not run it.
func TestHalt(t *testing.T) {
	dir := shortDir(t)
	s := newSpec(t, dir, 1, time.Millisecond, 0)
	runHolder(t, dir, s.ID, nil)
	c := dial(t, dir, s.ID)
	seen := c.Status().Last
	if _, err := c.Send("hello"); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"park", "restart"} {
		if err := c.Halt(op, seen, false); !errors.Is(err, ErrMoved) {
			t.Fatalf("%s after the agent moved on: %v", op, err)
		}
	}
	if err := c.Halt("restart", seen, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the holder to end", 5*time.Second, func() bool { return !Held(dir, s.ID) })
	if sp, _ := ReadSpec(dir, s.ID); sp.State != StateRun {
		t.Fatalf("restarted: the spec says %s", sp.State)
	}
	if last := journal(t, dir, s.ID); last[len(last)-1].Data != RestartText && last[len(last)-1].Kind != KindOut {
		t.Fatalf("the journal ends with %+v", last[len(last)-1])
	}
	runHolder(t, dir, s.ID, nil)
	c = dial(t, dir, s.ID)
	if err := c.Halt("park", c.Status().Last, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the holder to end", 5*time.Second, func() bool { return !Held(dir, s.ID) })
	if sp, _ := ReadSpec(dir, s.ID); sp.State != StateParked {
		t.Fatalf("parked: the spec says %s", sp.State)
	}
	if err := Run(context.Background(), Options{Dir: dir, ID: s.ID, Logf: t.Logf}); err == nil {
		t.Fatal("a holder ran a parked agent")
	}
}
