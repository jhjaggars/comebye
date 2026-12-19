package holder

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Taking an agent over from a terminal (comebye attach): the holder stops
// the agent, the terminal runs it, and when the terminal is done the holder
// starts it again.
//
// Who has the agent is a lock, <id>.term, which the terminal's comebye holds
// (flock) from before it asks for the agent until it is done with it. The
// kernel drops it when that process dies, however it dies, so a terminal that
// is gone (a dropped ssh, a kill -9) never keeps an agent, a second terminal
// cannot take what the first one has, and a holder that was itself killed
// meanwhile finds the lock held when it comes back and waits. While it is
// held, a driver hands the agent no new message (TermHeld): the turn can end,
// and what comes in waits for the agent's return.
//
// The file says which process runs the agent in the terminal, so that the
// holder can end one that outlived its comebye before it starts the agent:
// a session has one writer.

// Term is the lock on an agent that a terminal takes over.
type Term struct {
	f *os.File
}

// termFile is what the lock file says.
type termFile struct {
	PID   int    `json:"pid"`   // the agent's process in the terminal
	Start string `json:"start"` // when it started (procStart), so a reused pid is not it
}

func termPath(dir, id string) string { return path(dir, id, ".term") }

// ErrTaken: another terminal has the agent.
var ErrTaken = errors.New("another terminal has taken it over")

// LockTerm takes id's terminal lock; ErrTaken when another terminal has it.
func LockTerm(dir, id string) (*Term, error) {
	if !ValidID(id) {
		return nil, fmt.Errorf("%q is not a held agent's id", id)
	}
	f, err := takeLock(termPath(dir, id), time.Second)
	if err != nil {
		if TermHeld(dir, id) {
			return nil, ErrTaken
		}
		return nil, err
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		return nil, err
	}
	return &Term{f}, nil
}

// Running records pid as the agent's process in the terminal.
func (t *Term) Running(pid int) error {
	b, _ := json.Marshal(termFile{PID: pid, Start: procStart(pid)})
	_, err := t.f.WriteAt(b, 0)
	return err
}

// Release gives the agent back.
func (t *Term) Release() {
	_ = t.f.Truncate(0)
	unlock(t.f)
	t.f.Close()
}

// TermHeld reports whether a terminal has id, or waits to take it.
func TermHeld(dir, id string) bool {
	f, err := os.Open(termPath(dir, id))
	if err != nil {
		return false
	}
	defer f.Close()
	if err := tryShared(f); err != nil {
		return true
	}
	unlock(f)
	return false
}

// termProcess is the process that runs id in a terminal, 0 when none does.
func termProcess(dir, id string) int {
	b, err := os.ReadFile(termPath(dir, id))
	var t termFile
	if err != nil || json.Unmarshal(b, &t) != nil || t.PID <= 1 || t.Start == "" {
		return 0
	}
	if syscall.Kill(t.PID, 0) != nil || procStart(t.PID) != t.Start {
		return 0
	}
	return t.PID
}

// endTermProcess ends what still runs id in a terminal.
func endTermProcess(dir, id string) {
	pid := termProcess(dir, id)
	if pid == 0 {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	for deadline := time.Now().Add(stopGrace); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if termProcess(dir, id) == 0 {
			return
		}
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	for deadline := time.Now().Add(stopGrace); time.Now().Before(deadline) && termProcess(dir, id) != 0; {
		time.Sleep(50 * time.Millisecond)
	}
}

// procStart is when pid started, as the kernel counts it ("" when unknown:
// not Linux, or it is gone or a zombie).
func procStart(pid int) string {
	fs := procStat("/proc", pid)
	if len(fs) < 20 || fs[0] == "Z" {
		return ""
	}
	return fs[19]
}

// procStat is /proc/PID/stat after the command's name: the state, the
// parent, ….
func procStat(root string, pid int) []string {
	b, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return nil
	}
	// pid (comm) state ppid …; comm may hold spaces and parentheses.
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return nil
	}
	return strings.Fields(string(b)[i+1:])
}

// AgentsAbove are the ids of the agents pid was started for: the
// $HERDR_PANE_ID and $COMEBYE_AGENT_ID of pid and of every parent of it (at
// most 64 steps up), nearest first. root is /proc.
func AgentsAbove(root string, pid int) []string {
	var out []string
	for i := 0; pid > 1 && i < 64; i++ {
		env, _ := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "environ"))
		for _, kv := range strings.Split(string(env), "\x00") {
			v, ok := strings.CutPrefix(kv, "HERDR_PANE_ID=")
			if !ok {
				v, ok = strings.CutPrefix(kv, EnvAgentID+"=")
			}
			if ok && v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
		pid = ParentPID(root, pid)
	}
	return out
}

// ParentPID is pid's parent, read from root (/proc); 0 when unknown.
func ParentPID(root string, pid int) int {
	fs := procStat(root, pid)
	if len(fs) < 2 {
		return 0
	}
	ppid, _ := strconv.Atoi(fs[1])
	return ppid
}
