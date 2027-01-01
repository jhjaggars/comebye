// Package pi drives pi agents that run in holders over pi's RPC mode (`pi
// --mode rpc`): what pi says and how it is started. What it has in common with
// the other agents in holders is internal/driver/held.
package pi

import (
	"context"
	_ "embed"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// The versions of pi this driver runs: from MinVersion on, of the same major
// version. recorded/ was recorded with MinVersion, and the live test ran with
// that one and with TestedVersion. An earlier pi lacks what the driver goes by,
// or was not tried; a new major version may change any of it.
const (
	MinVersion    = "1.5.0"
	TestedVersion = "1.10.0"
)

// Options are a Driver's, set before it runs.
type Options struct {
	// Dir is the holders directory.
	Dir string
	// Bin is this host's pi ("" when it has none). comebye has no copy of its
	// own: it runs the one the host's herdr agents run.
	Bin func() string
	// Env is added to each agent's environment.
	Env []string
	// Path, when set, is the PATH its agents get: the holders' service has a
	// short one, and pi is often a script that looks for node on it.
	Path func() string

	OnChange func()
	Logf     func(format string, args ...any)
	Poll     time.Duration
}

// Driver drives pi agents that run in holders. It is a driver.Driver for the
// server and a state.Source for its agent list. Run must run for it to know its
// agents.
type Driver struct {
	held.Driver
	Bin  func() string
	Path func() string

	verMu   sync.Mutex
	version string // of bin, as it said at verAt
	verBin  string
	verAt   time.Time
}

var (
	_ driver.Driver       = (*Driver)(nil)
	_ driver.Acknowledger = (*Driver)(nil)
	_ driver.Asker        = (*Driver)(nil)
)

// New is a driver over the holders in o.Dir.
func New(o Options) *Driver {
	d := &Driver{Bin: o.Bin, Path: o.Path}
	d.Driver.P, d.Driver.Dir, d.Driver.Env = proto{}, o.Dir, o.Env
	d.Driver.OnChange, d.Driver.Logf, d.Driver.Poll = o.OnChange, o.Logf, o.Poll
	d.Driver.Ready, d.Driver.Applied = d.Ready, d.applied
	return d
}

// applied writes the session pi is on into the spec, and takes messages back
// that an abort left in pi's queue: pi does not come to them until it is sent
// another one.
func (d *Driver) applied(id string) {
	d.Mu.Lock()
	t := d.Agents[id]
	if t == nil || t.Replay || !t.Sess.Running {
		d.Mu.Unlock()
		return
	}
	x := more(&t.Sess)
	sid, file := t.Sess.OnSession, x.File
	same := sid == "" || sid == t.Spec.Labels[held.LabelSession] && file == t.Spec.Labels[LabelFile]
	// It was told something there: its file is written by now.
	said := t.Sess.Results > 0 && sid != "" && t.Spec.Labels[LabelSaid] != sid && t.Sess.Took > 0 && fileThere(file)
	stuck := len(x.queue) > 0 && !x.clearing && !t.Sess.Turn && !t.Sess.Compacting
	if stuck {
		x.clearing = true
	}
	d.Mu.Unlock()
	if stuck {
		go func() {
			c, err := holder.Dial(d.Dir, id, 5*time.Second)
			if err == nil {
				_, err = held.WriteLine(c, id, CommandLine(held.NewRequestID(), "clear_queue"))
				c.Close()
			}
			if err != nil {
				d.Mu.Lock()
				if t := d.Agents[id]; t != nil {
					more(&t.Sess).clearing = false
				}
				d.Mu.Unlock()
			}
		}()
	}
	if same && !said {
		return
	}
	if err := d.EditSpec(id, func(s *holder.Spec) bool {
		if s.Labels[held.LabelSession] != sid {
			if err := held.ToSession(proto{}, s, sid); err != nil {
				d.Log("%s: went to session %s: %v", id, sid, err)
				return false
			}
		}
		if file != "" {
			s.Labels[LabelFile] = file
		}
		if said {
			s.Labels[LabelSaid] = sid
		}
		return true
	}); err != nil {
		d.Log("%s: %v", id, err)
	}
	d.Changed()
}

func fileThere(f string) bool {
	fi, err := os.Stat(f)
	return err == nil && fi.Size() > 0
}

// ---- the program ----

func (d *Driver) bin() string {
	if d.Bin == nil {
		return ""
	}
	return d.Bin()
}

func (d *Driver) env() []string {
	env := slices.Clone(d.Env)
	if d.Path != nil {
		if p := d.Path(); p != "" {
			env = append(env, "PATH="+p)
		}
	}
	return env
}

var versionRe = regexp.MustCompile(`\b(\d+)\.(\d+)\.(\d+)\S*`)

// Version is the version of this host's pi, asked for again after a minute.
func (d *Driver) Version(ctx context.Context) (string, error) {
	bin := d.bin()
	if bin == "" {
		return "", driver.Errorf(http.StatusServiceUnavailable, "pi_not_installed", "pi is not installed on this host")
	}
	d.verMu.Lock()
	defer d.verMu.Unlock()
	if d.version != "" && d.verBin == bin && time.Since(d.verAt) < time.Minute {
		return d.version, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.Env = append(holder.AgentEnv(os.Environ(), ""), d.env()...)
	out, err := cmd.Output()
	v := versionRe.FindString(string(out))
	if v == "" {
		if err == nil {
			err = errors.New("it printed none")
		}
		return "", driver.Errorf(http.StatusServiceUnavailable, "pi_version_unknown", "could not read the version of this host's pi (%s --version): %v", bin, err)
	}
	d.version, d.verBin, d.verAt = v, bin, time.Now()
	return v, nil
}

// Supported says why version v of pi cannot run over the stream, nil when it
// can.
func Supported(v string) error {
	have, want := versionRe.FindStringSubmatch(v), versionRe.FindStringSubmatch(MinVersion)
	if have != nil && have[1] == want[1] {
		for i := 2; i <= 3; i++ {
			h, _ := strconv.Atoi(have[i])
			w, _ := strconv.Atoi(want[i])
			if h > w || h == w && i == 3 {
				return nil
			}
			if h < w {
				break
			}
		}
	}
	return driver.Errorf(http.StatusConflict, "pi_version", "pi %s on this host cannot run over the stream: comebye supports %s and later of pi %s (see docs/agents.md, \"Pi over the stream\")", v, MinVersion, want[1])
}

//go:embed comebye.ts
var extension string

// extensionPath is where comebye's extension is, beside the specs.
func (d *Driver) extensionPath() string { return filepath.Join(d.Dir, "pi", "comebye.ts") }

// extensionIn is comebye's extension in a command, "" for none.
func extensionIn(argv []string) string {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-e" && strings.HasSuffix(argv[i+1], "/pi/comebye.ts") {
			return argv[i+1]
		}
	}
	return ""
}

func writeExtension(p string) error {
	if b, err := os.ReadFile(p); err == nil && string(b) == extension {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".comebye*")
	if err != nil {
		return err
	}
	_, err = f.WriteString(extension)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), p)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// Ready refuses a start that cannot work, before anything is stopped for it.
func (d *Driver) Ready(ctx context.Context) error {
	v, err := d.Version(ctx)
	if err != nil {
		return err
	}
	if err := Supported(v); err != nil {
		return err
	}
	if !holder.DaemonRunning(d.Dir) {
		return held.ErrNoHolders
	}
	if err := writeExtension(d.extensionPath()); err != nil {
		return driver.Errorf(http.StatusInternalServerError, "holder_spec", "comebye's extension for pi: %v", err)
	}
	return nil
}

// StartArgs are the words of a streamed pi's command that a terminal's does not
// have.
func StartArgs() []string { return []string{"--mode", "rpc"} }

// Start starts pi in a holder: req.Dir is its working directory, req.Args the
// caller's arguments (the model and the thinking level, the playbook's), and
// req.Prompt, when set, its first message. req.Session is the file of a session
// to go on with. It returns once pi answers.
func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (agent.AgentInfo, error) {
	if err := d.Ready(ctx); err != nil {
		return agent.AgentInfo{}, err
	}
	if err := d.CheckStart(req); err != nil {
		return agent.AgentInfo{}, err
	}
	labels := map[string]string{held.LabelDriver: DriverLabel, held.LabelName: req.Name, held.LabelSession: held.NewSessionID()}
	pick := []string{"--session-id", labels[held.LabelSession]}
	if req.Session != "" {
		sid, err := SessionID(req.Session)
		if err != nil {
			return agent.AgentInfo{}, driver.Errorf(http.StatusBadRequest, "bad_session", "%v", err)
		}
		labels[held.LabelSession], labels[LabelFile] = sid, req.Session
		pick = []string{"--session", req.Session}
	}
	labels[LabelVersion], _ = d.Version(ctx)
	s := holder.Spec{ID: req.ID, Dir: req.Dir, State: holder.StateRun, Created: time.Now().UTC(), Env: d.env(), Labels: labels, Skip: Skip}
	if s.ID == "" {
		s.ID = holder.NewID()
	}
	s.Argv = append(append([]string{d.bin()}, StartArgs()...), pick...)
	s.Argv = append(append(s.Argv, "-e", d.extensionPath()), req.Args...)
	if err := holder.WriteSpec(d.Dir, s); err != nil {
		return agent.AgentInfo{}, driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
	}
	if err := d.Started(ctx, s, time.Duration(req.TimeoutMs)*time.Millisecond, true); err != nil {
		return agent.AgentInfo{}, err
	}
	return d.First(ctx, s, req.Prompt)
}

// SessionID is the id of the session in file, as its first row has it.
func SessionID(file string) (string, error) {
	if !filepath.IsAbs(file) {
		return "", errors.New("a session of pi's is given by its file")
	}
	id, err := headerID(file)
	if err != nil {
		return "", err
	}
	if !(proto{}).ValidSession(id) {
		return "", errors.New(file + " is no session of pi's")
	}
	return id, nil
}

// sessionGone refuses to start an agent whose session's file is not there any
// more: pi would begin an empty session in its place and not say so. One that
// was never told anything has no file yet.
func (d *Driver) sessionGone(id string) error {
	s, err := holder.ReadSpec(d.Dir, id)
	if err != nil {
		return nil // the start says so
	}
	f, _ := proto{}.SessionFile(s)
	if _, err := os.Stat(f); f == "" || !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	evs, _, _, err := holder.ReadJournal(holder.JournalPath(d.Dir, id), 0)
	if err != nil {
		return nil
	}
	if goneFile(s) != "" {
		return driver.Errorf(http.StatusConflict, "session_gone", "%s", goneText(f))
	}
	j := held.NewSession(proto{})
	for _, e := range evs {
		j.Apply(e)
	}
	if j.OnSession != "" && j.OnSession != s.Labels[held.LabelSession] || !slices.ContainsFunc(j.Lines, func(l string) bool { return strings.HasPrefix(l, "> ") }) {
		return nil
	}
	return driver.Errorf(http.StatusConflict, "session_gone", "%s", goneText(f))
}

// Restart and Resume are held's, and note the version of pi that runs now.
func (d *Driver) Restart(ctx context.Context, id string, force bool) (agent.AgentInfo, error) {
	if err := d.sessionGone(id); err != nil {
		return agent.AgentInfo{}, err
	}
	a, err := d.Driver.Restart(ctx, id, force)
	d.noteVersion(ctx, id, err)
	return a, err
}

func (d *Driver) Resume(ctx context.Context, id string) (agent.AgentInfo, error) {
	if err := d.sessionGone(id); err != nil {
		return agent.AgentInfo{}, err
	}
	a, err := d.Driver.Resume(ctx, id)
	d.noteVersion(ctx, id, err)
	return a, err
}

func (d *Driver) noteVersion(ctx context.Context, id string, err error) {
	v, verr := d.Version(ctx)
	if err != nil || verr != nil {
		return
	}
	_ = d.EditSpec(id, func(s *holder.Spec) bool {
		same := s.Labels[LabelVersion] == v
		s.Labels[LabelVersion] = v
		return !same
	})
}

// RunsWith is the session file the agent id is on and the arguments it is
// started with, as its spec says them now.
func (d *Driver) RunsWith(id string) (session string, args []string, ok bool) {
	s, err := holder.ReadSpec(d.Dir, id)
	if err != nil {
		return "", nil, false
	}
	args, ok = d.CallerArgs(id)
	f, _ := proto{}.SessionFile(s)
	return f, args, ok
}

// CallerArgs are the arguments the agent id was started with: its command
// without the stream's, the session's and comebye's extension.
func (d *Driver) CallerArgs(id string) (args []string, ok bool) {
	s, err := holder.ReadSpec(d.Dir, id)
	n := 1 + len(StartArgs())
	if err != nil || len(s.Argv) < n+4 || !slices.Equal(s.Argv[1:n], StartArgs()) || s.Argv[n+2] != "-e" {
		return nil, false
	}
	return slices.Clone(s.Argv[n+4:]), true
}

// SetModel moves id's pi to model (provider/id; "" leaves it) and thinking
// level ("" leaves it), on the session it is on, and answers the model it runs
// on now. The agent is started with them from then on. What pi does not know is
// refused; a refused level leaves a new model in place.
func (d *Driver) SetModel(ctx context.Context, id, model, thinking string) (string, error) {
	if _, t := d.Lookup(id); t == nil {
		return "", driver.ErrNotFound(id)
	}
	defer d.Hold(id)()
	c, err := d.Quiet(ctx, id, "its model is switched")
	if err != nil {
		return "", err
	}
	defer c.Close()
	ask := func(rid, line string) (held.Session, string, error) {
		if _, err := held.WriteLine(c, id, line); err != nil {
			return held.Session{}, "", err
		}
		for deadline := time.Now().Add(held.AnswerWait); ; held.Sleep(ctx, 20*time.Millisecond) {
			d.Mu.Lock()
			t, no := d.Agents[id], ""
			var s held.Session
			if t != nil {
				s, no = t.Sess, more(&t.Sess).thinkErr[rid]
			}
			d.Mu.Unlock()
			if s.Replied == rid {
				return s, no, nil
			}
			if !s.Running || time.Now().After(deadline) || ctx.Err() != nil {
				return s, "", driver.Errorf(http.StatusGatewayTimeout, "model_not_confirmed", "pi did not say that it switched: look at the model it shows")
			}
		}
	}
	write := func(flag, v string) error {
		err := d.EditSpec(id, func(s *holder.Spec) bool {
			s.Argv = held.WithFlag(s.Argv, flag, v, "-e")
			if len(s.Resume) > 0 {
				s.Resume = held.WithFlag(s.Resume, flag, v, "-e")
			}
			return true
		})
		if err != nil {
			return driver.Errorf(http.StatusInternalServerError, "holder_spec", "pi has switched (%s %s), but that could not be written down, so a restart takes it back", flag, v)
		}
		return nil
	}
	if model != "" {
		if !strings.Contains(model, "/") {
			return "", driver.Errorf(http.StatusBadRequest, "unknown_model", "a model of pi's is PROVIDER/MODEL: the agent stays on the model it had")
		}
		rid := held.NewRequestID()
		s, _, err := ask(rid, SetModelLine(rid, model))
		switch {
		case err != nil:
			return "", err
		case s.Switch.Unknown:
			return "", driver.Errorf(http.StatusBadRequest, "unknown_model", "pi does not know it (%s): the agent stays on the model it had", s.Switch.Err)
		case s.Switch.Err != "":
			return "", driver.Errorf(http.StatusConflict, "model_refused", "pi did not switch (%s): the agent stays on the model it had", s.Switch.Err)
		}
		if err := write("--model", model); err != nil {
			return "", err
		}
	}
	if thinking != "" {
		rid := held.NewRequestID()
		if _, no, err := ask(rid, SetThinkingLine(rid, thinking)); err != nil {
			return "", err
		} else if no != "" {
			return "", driver.Errorf(http.StatusConflict, "model_refused", "pi did not take the thinking level: %s", no)
		}
		if err := write("--thinking", thinking); err != nil {
			return "", err
		}
	}
	// What it is on now: a model that cannot think takes any level and stays off.
	rid := held.NewRequestID()
	s, _, err := ask(rid, CommandLine(rid, "get_state"))
	if err != nil {
		return "", err
	}
	d.Changed()
	return held.OrText(s.Model, model), nil
}
