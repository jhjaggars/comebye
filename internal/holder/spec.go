package holder

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// A holders directory (DefaultDir) keeps, for each agent id:
//
//	<id>.json        the spec: what to run, and whether it is wanted
//	<id>.lock        held (flock) by the agent's holder for as long as it runs
//	<id>.sock        the holder's socket (proto.go)
//	<id>.term        held (flock) by the terminal that takes the agent over (term.go)
//	<id>.journal     the journal, and <id>.journal.1 the part rolled over
//	<id>.log         the holder's own errors
//
// and daemon.lock, held by the holders' service (daemon.go). The directory
// is mode 0700 and every file in it 0600: only this user reads an agent's
// journal or talks to its holder.

// Spec states.
const (
	StateRun     = "run"     // keep it running
	StateStopped = "stopped" // stopped on request
	StateExited  = "exited"  // the agent ended on its own
	StateParked  = "parked"  // stopped to be started again under the same id, when asked
)

// Spec is what the holders' service keeps running.
type Spec struct {
	ID   string   `json:"id"`
	Argv []string `json:"argv"`
	// Resume, when set, is run instead of Argv when the agent comes back
	// after its holder was gone (killed, or the machine restarted): the
	// command that resumes the agent's own session.
	Resume []string `json:"resume,omitempty"`
	// Dir is the agent's working directory ("": the holder's).
	Dir string `json:"dir,omitempty"`
	// Env is added to the agent's environment ("KEY=value"; a key already
	// there takes this value), after AgentEnv: what the driver that started
	// the agent wants it to have (its updater off, the comebye it reports
	// to).
	Env []string `json:"env,omitempty"`
	// Labels are the driver's own notes on the agent (its name, which
	// driver it is); the holder keeps them and reads none.
	Labels       map[string]string `json:"labels,omitempty"`
	State        string            `json:"state"`
	Created      time.Time         `json:"created"`
	JournalLimit int64             `json:"journal_limit,omitempty"`
	// Skip are the beginnings of output lines that are not journalled: what
	// an agent writes many times over and nobody reads (pi's partial
	// messages).
	Skip []string `json:"skip,omitempty"`
}

// DefaultDir is the holders directory: $COMEBYE_HOLDERS_DIR, else holders
// in comebye's state directory.
func DefaultDir(getenv func(string) string) string {
	if d := getenv("COMEBYE_HOLDERS_DIR"); d != "" {
		return expandHome(d, getenv)
	}
	state := getenv("COMEBYE_STATE_DIR")
	switch x := getenv("XDG_STATE_HOME"); {
	case state != "":
		state = expandHome(state, getenv)
	case filepath.IsAbs(x):
		state = filepath.Join(x, "comebye")
	default:
		state = expandHome("~/.local/state/comebye", getenv)
	}
	return filepath.Join(state, "holders")
}

func expandHome(p string, getenv func(string) string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		return filepath.Join(getenv("HOME"), strings.TrimPrefix(p, "~"))
	}
	return p
}

// EnsureDir makes dir (mode 0700, also when it was there with another).
func EnsureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

func path(dir, id, ext string) string { return filepath.Join(dir, id+ext) }

// SocketPath is the socket of id's holder.
func SocketPath(dir, id string) string { return path(dir, id, ".sock") }

// JournalPath is id's journal.
func JournalPath(dir, id string) string { return path(dir, id, ".journal") }

// ReadSpec reads id's spec.
func ReadSpec(dir, id string) (Spec, error) {
	if !ValidID(id) {
		return Spec{}, fmt.Errorf("%q is not a held agent's id", id)
	}
	b, err := os.ReadFile(path(dir, id, ".json"))
	if err != nil {
		return Spec{}, err
	}
	var s Spec
	if err := json.Unmarshal(b, &s); err != nil {
		return Spec{}, fmt.Errorf("%s: %v", path(dir, id, ".json"), err)
	}
	if s.ID != id || len(s.Argv) == 0 {
		return Spec{}, fmt.Errorf("%s: not a spec for %s", path(dir, id, ".json"), id)
	}
	return s, nil
}

// WriteSpec writes s (atomically, mode 0600).
func WriteSpec(dir string, s Spec) error {
	if !ValidID(s.ID) || len(s.Argv) == 0 {
		return errors.New("a spec needs an id and a command")
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path(dir, s.ID, ".json"), append(b, '\n'))
}

func writeFileAtomic(p string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), "."+filepath.Base(p)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// IDs are the ids with a spec in dir, in name order.
func IDs(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if id, ok := strings.CutSuffix(e.Name(), ".json"); ok && ValidID(id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// Held reports whether id has a holder running (its lock is taken).
func Held(dir, id string) bool {
	return locked(path(dir, id, ".lock"))
}

// locked reports whether another process holds the lock file p.
func locked(p string) bool {
	f, err := os.OpenFile(p, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := tryLock(f); err != nil {
		return true
	}
	unlock(f)
	return false
}

// takeLock opens p and takes its lock, waiting up to wait for another
// holder of it to let go.
func takeLock(p string, wait time.Duration) (*os.File, error) {
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err := tryLock(f)
		if err == nil {
			return f, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("%s is held by another process", p)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
