package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/transcript"
)

// Kind is the agent kind of a streamed claude: the same as a herdr one's.
const Kind = "claude"

// The labels of a streamed claude's holder spec (holder.Spec.Labels).
const (
	LabelDriver  = "driver"  // "claude-stream": the spec is this driver's
	LabelName    = "name"    // the agent's name
	LabelSession = "session" // claude's session id
	DriverLabel  = "claude-stream"
)

// The kinds of a streamed claude's dialogs.
const (
	PermissionDialog = "claude-stream-permission"
	QuestionDialog   = "claude-stream-question"
	PlanDialog       = "claude-stream-plan"
)

// Driver drives claude agents that run in holders over the stream. It is
// a driver.Driver for the server and a state.Source for its agent list.
// Run must run for it to know its agents.
type Driver struct {
	// Dir is the holders directory.
	Dir string
	// Bin is the pinned claude's path ("" when it is not installed);
	// default BinPath(os.Getenv).
	Bin func() string
	// Env is added to each agent's environment (after Env()): what the
	// agent's own comebye CLI needs to find this host's comebye.
	Env []string
	// ExpectSubscription reports whether this host runs claude on the
	// subscription, so that a claude on an API key is refused. Nil: always.
	ExpectSubscription func(ctx context.Context) bool
	// AuthStatus runs `claude auth status` with env (tests replace it).
	AuthStatus func(ctx context.Context, bin string, env []string) ([]byte, error)
	// Settings asks claude for its settings in dir (mode.go; tests replace it).
	Settings func(ctx context.Context, bin string, env []string, dir string) (settingsAnswer, error)
	// OnChange is told when an agent's status, dialog or list changes
	// (the state manager's Refresh). Nil: nothing.
	OnChange func()
	// OnLimits is told of each rate_limit_event: the plan's windows. Nil:
	// nothing.
	OnLimits func(id string, info RateLimitInfo, at time.Time)
	// Logf logs; default log.Printf.
	Logf func(format string, args ...any)
	// Poll is how often Run looks for new specs and holders (1 s).
	Poll time.Duration
	// SessionFile is an agent's session file; default
	// transcript.SessionPath.
	SessionFile func(a agent.AgentInfo) (string, error)
	// Unrecorded lets Start run a pin with no recording: only the live
	// conformance test, which records it.
	Unrecorded bool

	specMu sync.Mutex // held over a change of a spec: read, changed, written
	mu     sync.Mutex
	agents map[string]*tracked
	sendMu sync.Map                      // id -> *sync.Mutex: one writer per agent
	halts  sync.Map                      // id -> true while it is parked, resumed or restarted (park.go)
	waits  map[string]*agent.RestartWait // under mu; SetWaiting
}

type tracked struct {
	spec    holder.Spec
	sess    Session
	cancel  context.CancelFunc
	wait    *agent.RestartWait // a restart that waits for it (SetWaiting)
	refused string             // why comebye stopped it (an API key where the subscription is expected)
	limits  time.Time
	claimed map[string]bool // request ids whose answer is being sent (requests.go)
	asks    string          // the request ids last written to the asks file
	replay  bool            // the journal is being read from its start
}

var (
	_ driver.Driver       = (*Driver)(nil)
	_ driver.Acknowledger = (*Driver)(nil)
)

// New is a driver over the holders in dir.
func New(dir string) *Driver { return &Driver{Dir: dir} }

func (d *Driver) logf(format string, args ...any) {
	if d.Logf != nil {
		d.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

func (d *Driver) bin() string {
	if d.Bin != nil {
		return d.Bin()
	}
	return BinPath(os.Getenv)
}

func (d *Driver) changed() {
	if d.OnChange != nil {
		d.OnChange()
	}
}

func (d *Driver) Name() string { return "claude-stream" }

// Owns is true for an agent this driver started (its holder spec is the
// driver's).
func (d *Driver) Owns(a agent.AgentInfo) bool {
	if !holder.ValidID(a.PaneID) {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	_, ok := d.agents[a.PaneID]
	return ok
}

// HasScreen is false: a streamed agent draws nothing.
func (d *Driver) HasScreen() bool { return false }

// Run keeps the driver's view of its agents: every Poll it reads the
// holders directory for its specs, and follows each agent's journal. It
// returns when ctx ends.
func (d *Driver) Run(ctx context.Context) {
	every := d.Poll
	if every <= 0 {
		every = time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		d.scan(ctx)
		select {
		case <-ctx.Done():
			d.mu.Lock()
			for _, a := range d.agents {
				a.cancel()
			}
			d.mu.Unlock()
			return
		case <-t.C:
		}
	}
}

// Scan reads the holders directory once (Run does it every Poll).
func (d *Driver) Scan(ctx context.Context) { d.scan(ctx) }

func (d *Driver) scan(ctx context.Context) {
	ids, _ := holder.IDs(d.Dir)
	seen := map[string]bool{}
	gone := false
	for _, id := range ids {
		d.specMu.Lock() // an edit (editSpec) between the read and t.spec would be lost there
		s, err := holder.ReadSpec(d.Dir, id)
		if err != nil || s.Labels[LabelDriver] != DriverLabel || s.State == holder.StateStopped || s.State == holder.StateParked {
			d.specMu.Unlock()
			continue
		}
		seen[id] = true
		d.mu.Lock()
		if d.agents == nil {
			d.agents = map[string]*tracked{}
		}
		t, ok := d.agents[id]
		fctx := ctx
		if !ok {
			var cancel context.CancelFunc
			fctx, cancel = context.WithCancel(ctx)
			t = &tracked{spec: s, cancel: cancel}
			t.sess.onUnknown = func(key, line string) {
				d.logf("claude %s: an unknown message (%s), passed over: %.300s", id, key, line)
			}
			t.wait = d.waits[id]
			d.agents[id] = t
		} else {
			if t.spec.Labels[LabelSession] != s.Labels[LabelSession] {
				gone = true // a terminal's /clear or /resume: it has another session
			}
			if len(t.spec.Argv) > 0 && len(s.Argv) > 0 && t.spec.Argv[0] != s.Argv[0] {
				gone = true // moved to another copy: it has another version
			}
			t.spec = s
		}
		d.mu.Unlock()
		d.specMu.Unlock()
		if !ok {
			// What it did so far first, so that no reader sees it without the
			// requests it waits on.
			d.replay(id)
			go d.follow(fctx, id)
			gone = true // a new one: the list changed
		}
	}
	d.mu.Lock()
	for id, t := range d.agents {
		if !seen[id] {
			t.cancel()
			delete(d.agents, id)
			gone = true
		}
	}
	d.mu.Unlock()
	if gone {
		d.changed()
	}
}

// follow reads id's journal for as long as ctx lasts: from its holder while
// one runs, else from the file.
func (d *Driver) follow(ctx context.Context, id string) {
	var gone time.Time // since when it has no holder
	for ctx.Err() == nil {
		after := d.seq(id)
		c, err := holder.Dial(d.Dir, id, 2*time.Second)
		if err == nil {
			gone = time.Time{}
			stop := context.AfterFunc(ctx, func() { c.Close() })
			// The read ends when the holder ends or lets this reader go:
			// either way, read on from where it got to.
			_ = c.Read(after, true, func(a holder.Answer) error {
				d.apply(id, a)
				return ctx.Err()
			})
			stop()
			c.Close()
		} else if evs, _, _, jerr := holder.ReadJournal(holder.JournalPath(d.Dir, id), after); jerr == nil {
			for _, e := range evs {
				d.apply(id, holder.Answer{Ev: &e})
			}
			switch {
			case len(evs) > 0 || holder.Held(d.Dir, id):
				gone = time.Time{}
			case gone.IsZero():
				gone = time.Now()
			case time.Since(gone) > lostAfter:
				d.setLost(id)
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// lostAfter is how long an agent may have no holder before one in the middle
// of a turn shows as cut off: the holders' service starts another within a
// second or two, when it runs.
const lostAfter = 5 * time.Second

func (d *Driver) setLost(id string) {
	d.mu.Lock()
	t := d.agents[id]
	was := t == nil || t.sess.lost
	if t != nil {
		t.sess.lost = true
	}
	d.mu.Unlock()
	if !was {
		d.changed()
	}
}

func (d *Driver) seq(id string) uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t := d.agents[id]; t != nil {
		return t.sess.Seq
	}
	return 0
}

// view is what the list shows of a session: a change of it is a change.
type view struct {
	status  agent.AgentStatus
	note    string
	pending string
	bg      int
	taken   int
	session string
	takenBy bool // a terminal has it
	cut     uint64
}

func (t *tracked) view() view {
	v := view{t.sess.Status(), t.note(), strings.Join(t.sess.requestIDs(), " "), len(t.sess.Background), t.sess.taken, t.sess.SessionID, t.sess.Taken, 0}
	if t.sess.Cut != nil {
		v.cut = t.sess.Cut.ID
	}
	return v
}

// waiting is the restart that waits for the agent, with what it waits for
// as it is now.
func (t *tracked) waiting() *agent.RestartWait {
	if t.wait == nil {
		return nil
	}
	w := *t.wait
	if doing := t.sess.Doing(); w.Failed == "" && len(doing) > 0 {
		w.For, w.Loses = doing[0], doing
	}
	return &w
}

// SetWaiting shows (or, with nil, stops showing) a restart that waits for id.
func (d *Driver) SetWaiting(id string, w *agent.RestartWait) {
	d.mu.Lock()
	if d.waits == nil {
		d.waits = map[string]*agent.RestartWait{}
	}
	if w == nil {
		delete(d.waits, id)
	} else {
		d.waits[id] = w
	}
	if t := d.agents[id]; t != nil {
		t.wait = w
	}
	d.mu.Unlock()
	d.changed()
}

func (t *tracked) note() string {
	if t.refused != "" {
		return t.refused
	}
	return t.sess.Note()
}

func (d *Driver) apply(id string, a holder.Answer) {
	d.mu.Lock()
	t := d.agents[id]
	if t == nil {
		d.mu.Unlock()
		return
	}
	before := t.view()
	if a.Gap != nil {
		t.sess.Gap()
		t.sess.restore(d.readAsks(id), a.Gap.To)
		if a.Gap.To > t.sess.Seq {
			t.sess.Seq = a.Gap.To
		}
	} else if a.Ev != nil {
		t.sess.Apply(*a.Ev)
	}
	after := t.view()
	var limits *RateLimitInfo
	if t.sess.Limits != nil && t.sess.LimitsAt.After(t.limits) {
		t.limits = t.sess.LimitsAt
		l := *t.sess.Limits
		limits = &l
	}
	at := t.limits
	refuse := ""
	if t.refused == "" && t.sess.Running && t.sess.APIKeySource != "" && t.sess.APIKeySource != "none" {
		refuse = t.sess.APIKeySource
	}
	resume := t.sess.SessionID != "" && len(t.spec.Resume) == 0 && t.spec.State == holder.StateRun
	quiet := t.replay // scan says it changed once it is read
	d.saveAsks(id, t)
	d.mu.Unlock()
	if limits != nil && d.OnLimits != nil {
		d.OnLimits(id, *limits, at)
	}
	if resume {
		d.setResume(id)
	}
	d.follows(id)
	if refuse != "" && d.expectSubscription(context.Background()) {
		d.refuseKey(id, refuse)
		after.note = "x" // changed
	}
	if before != after && !quiet {
		d.changed()
	}
}

// setResume makes the spec resume claude's session when the agent comes
// back (after a reboot): only once the session exists, since --resume of a
// session never written fails.
func (d *Driver) setResume(id string) {
	if err := d.editSpec(id, func(cur *holder.Spec) bool {
		if cur.State != holder.StateRun || len(cur.Resume) > 0 {
			return false
		}
		cur.Resume = resumeArgv(cur.Argv, cur.Labels[LabelSession])
		return true
	}); err != nil {
		d.logf("claude %s: spec: %v", id, err)
	}
}

// resumeArgv is argv with its --session-id swapped for --resume.
func resumeArgv(argv []string, sid string) []string {
	out := slices.Clone(argv)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "--session-id" && out[i+1] == sid {
			out[i] = "--resume"
			return out
		}
	}
	return nil
}

func (d *Driver) expectSubscription(ctx context.Context) bool {
	if d.ExpectSubscription == nil {
		return true
	}
	return d.ExpectSubscription(ctx)
}

// refuseKey stops an agent whose claude runs on an API key where this host
// uses the subscription (it got past the check at its start: a key set
// later in the holders' environment).
func (d *Driver) refuseKey(id, source string) {
	msg := fmt.Sprintf("stopped by comebye: claude ran on an API key (%s) where this host uses the Claude subscription", source)
	d.mu.Lock()
	if t := d.agents[id]; t != nil {
		t.refused = msg
	}
	d.mu.Unlock()
	d.logf("claude %s: %s", id, msg)
	_ = d.interrupt(id)
	if c, err := holder.Dial(d.Dir, id, 2*time.Second); err == nil {
		_ = c.Stop()
		c.Close()
	}
}

// List is every agent the driver runs (stopped ones are gone).
func (d *Driver) List(context.Context) ([]agent.AgentInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]agent.AgentInfo, 0, len(d.agents))
	for id, t := range d.agents {
		out = append(out, t.info(id))
	}
	slices.SortFunc(out, func(a, b agent.AgentInfo) int { return strings.Compare(a.PaneID, b.PaneID) })
	return out, nil
}

func (t *tracked) info(id string) agent.AgentInfo {
	s := &t.sess
	sid := t.spec.Labels[LabelSession]
	// What this claude said it is: a holder started before an upgrade runs
	// the earlier pin. Until it has spoken, it is the copy the spec names,
	// else the pin.
	version := s.Version
	if version == "" && len(t.spec.Argv) > 0 {
		version = copyVersion(t.spec.Argv[0], os.Getenv)
	}
	if version == "" {
		version = Version
	}
	a := agent.AgentInfo{
		Name: t.spec.Labels[LabelName], PaneID: id, Agent: Kind, DisplayAgent: "Claude Code",
		Status: s.Status(), CWD: t.spec.Dir, InteractiveReady: s.Running,
		StateLabels:  map[string]string{"runtime": Runtime, "claude_version": version},
		AgentSession: &agent.AgentSessionInfo{Source: "stream", Agent: Kind, Kind: "id", Value: sid},
		StatusNote:   t.note(),
		Background:   slices.Clone(s.Background),
		Requests:     s.requestIDs(),
	}
	if s.Taken {
		a.Taken = &agent.Taken{Since: s.TakenAt}
	}
	a.Restart = t.waiting()
	if s.cutOff() {
		if a.Cut = s.Cut; a.Cut == nil || s.busy() {
			a.Cut = &agent.Cut{Kind: agent.CutHolder, Why: whyHolderLost, At: s.LastActive}
		} else {
			c := *s.Cut
			a.Cut = &c
		}
	}
	if t.refused != "" {
		a.Status, a.Cut = agent.StatusDone, nil
	}
	if !s.LastActive.IsZero() {
		la := s.LastActive
		a.LastActive = &la
	}
	if s.Model != "" {
		a.StateLabels["model"] = s.Model
	}
	return a
}

func (d *Driver) lookup(target string) (string, *tracked) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.agents[target]; ok {
		return target, t
	}
	for id, t := range d.agents {
		if t.spec.Labels[LabelName] == target && target != "" {
			return id, t
		}
	}
	return "", nil
}

func (d *Driver) Get(ctx context.Context, target string) (agent.AgentInfo, error) {
	id, t := d.lookup(target)
	if t == nil {
		return agent.AgentInfo{}, driver.ErrNotFound(target)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return t.info(id), nil
}

// StartArgs are the words before the caller's arguments in a streamed
// claude's command: the stream both ways, permissions and questions asked
// over it (--permission-prompt-tool stdio, as the SDKs ask), and each
// message echoed when claude takes it (Send).
func StartArgs() []string {
	return []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--permission-prompt-tool", "stdio", "--replay-user-messages"}
}

// Start starts claude in a holder: req.Dir is its working directory,
// req.Args the caller's arguments (the model, the playbook's, a
// coordinator's settings: what a herdr claude gets), and req.Prompt, when
// set, its first message. It refuses when the pinned claude is missing or
// was never recorded, when the holders' service does not run, and when
// claude is signed out or on an API key where the host uses the
// subscription.
func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (agent.AgentInfo, error) {
	if !Recorded(Version) && !d.Unrecorded {
		return agent.AgentInfo{}, driver.Errorf(http.StatusInternalServerError, "claude_pin_untested",
			"this comebye pins claude %s but has no recorded conformance run for it, so it starts no streamed agent (see docs/agents.md, \"Claude over the stream\")", Version)
	}
	bin := d.bin()
	if bin == "" {
		return agent.AgentInfo{}, driver.Errorf(http.StatusServiceUnavailable, "claude_not_installed",
			"comebye's own claude %s is not installed on this host: turn the claude_stream setting off and on again, or run comebye claude install", Version)
	}
	if !holder.DaemonRunning(d.Dir) {
		return agent.AgentInfo{}, driver.Errorf(http.StatusServiceUnavailable, "holders_not_running",
			"the holders' service is not running on this host (systemctl --user start comebye-agents)")
	}
	env := append(Env(), d.Env...)
	if err := d.CheckSignIn(ctx, bin, env); err != nil {
		return agent.AgentInfo{}, err
	}
	if req.Dir == "" {
		return agent.AgentInfo{}, driver.Errorf(http.StatusBadRequest, "bad_dir", "a streamed agent needs a working directory")
	}
	if req.Name != "" {
		if _, t := d.lookup(req.Name); t != nil {
			return agent.AgentInfo{}, driver.Errorf(http.StatusConflict, "agent_name_taken", "an agent named %s is already running", req.Name)
		}
	}
	id, sid := req.ID, req.Session
	if sid == "" {
		sid = NewSessionID()
	} else if !ValidMessageID(sid) { // a session's id is a UUID too
		return agent.AgentInfo{}, driver.Errorf(http.StatusBadRequest, "bad_session", "%q is not a claude session's id", sid)
	}
	if id == "" {
		id = holder.NewID()
	} else if !holder.ValidID(id) {
		return agent.AgentInfo{}, driver.Errorf(http.StatusBadRequest, "bad_agent_id", "%q is not a held agent's id", id)
	}
	flag := "--session-id"
	if req.Session != "" {
		flag = "--resume"
	}
	argv := append(append([]string{bin}, StartArgs()...), flag, sid)
	argv = append(append(argv, d.modeArgs(ctx, bin, env, req.Dir, req.Args)...), req.Args...)
	s := holder.Spec{ID: id, Argv: argv, Dir: req.Dir, State: holder.StateRun, Created: time.Now().UTC(), Env: env,
		Labels: map[string]string{LabelDriver: DriverLabel, LabelName: req.Name, LabelSession: sid}}
	if err := holder.WriteSpec(d.Dir, s); err != nil {
		return agent.AgentInfo{}, driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
	}
	d.scan(context.Background())
	timeout := 15 * time.Second
	if req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	for {
		if c, err := holder.Dial(d.Dir, id, time.Second); err == nil {
			c.Close()
			break
		}
		if cur, ok := d.Session(id); ok && cur.startSeq > 0 && cur.Ended != "" {
			break // it ended already: a session that does not resume (up says so)
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			if req.Session != "" {
				d.Forget(id) // it must not start later, beside the one that goes on
			}
			return agent.AgentInfo{}, driver.Errorf(http.StatusGatewayTimeout, "holder_not_started",
				"no holder answered for %s in %s (see %s.log in %s)", id, timeout, id, d.Dir)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if req.Session != "" {
		if err := d.up(ctx, id, 0); err != nil {
			d.Forget(id)
			return agent.AgentInfo{}, err
		}
	}
	var seq uint64
	if req.Prompt != "" {
		var err error
		if seq, err = d.send(id, MessageLine(NewMessageID(), req.Prompt)); err != nil {
			return agent.AgentInfo{}, err
		}
	}
	d.waitSeen(ctx, id, seq)
	d.changed()
	d.mu.Lock()
	defer d.mu.Unlock()
	if t := d.agents[id]; t != nil {
		return t.info(id), nil
	}
	// Already gone (comebye stopped it at once): it started all the same.
	return agent.AgentInfo{Name: req.Name, PaneID: id, Agent: Kind, Status: agent.StatusDone, CWD: req.Dir}, nil
}

// waitSeen waits a little for the follower to have read the agent's start
// and the journal's event seq (what was just sent), so what the caller
// reads next is the agent's true status.
func (d *Driver) waitSeen(ctx context.Context, id string, seq uint64) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		d.mu.Lock()
		t := d.agents[id]
		ok := t == nil || (t.sess.Running || t.sess.Ended != "") && t.sess.Seq >= seq
		d.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// authStatus is what `claude auth status` says.
type authStatus struct {
	LoggedIn     bool   `json:"loggedIn"`
	AuthMethod   string `json:"authMethod"`
	APIKeySource string `json:"apiKeySource"`
}

// CheckSignIn refuses to start claude (bin, in env) when it is signed out,
// or reports an API key where this host uses the subscription.
func (d *Driver) CheckSignIn(ctx context.Context, bin string, env []string) error {
	run := d.AuthStatus
	if run == nil {
		run = runAuthStatus
	}
	out, err := run(ctx, bin, env)
	var st authStatus
	if jerr := json.Unmarshal(out, &st); jerr != nil {
		if err == nil {
			err = jerr
		}
		return driver.Errorf(http.StatusServiceUnavailable, "claude_auth_unknown", "could not read claude %s's sign-in (claude auth status): %v", Version, err)
	}
	usesKey := st.AuthMethod == "api_key" || (st.APIKeySource != "" && st.APIKeySource != "none")
	switch {
	case usesKey && d.expectSubscription(ctx):
		src := st.APIKeySource
		if src == "" {
			src = st.AuthMethod
		}
		return driver.Errorf(http.StatusConflict, "claude_api_key",
			"claude reports an API key (%s) where this host uses the Claude subscription: a streamed agent would bill the key, so it is not started. Remove the key from comebye's environment (and the holders' service's), or turn claude_stream off", src)
	case !st.LoggedIn:
		return driver.Errorf(http.StatusConflict, "claude_signed_out", "claude is not signed in on this host: sign in (the app's Peers page, or claude /login), then start it again")
	}
	return nil
}

func runAuthStatus(ctx context.Context, bin string, env []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "auth", "status")
	cmd.Env = append(os.Environ(), env...)
	return cmd.Output() // a signed-out claude exits 1 and still answers
}

// send writes one line to id's claude; seq is its journal event's number.
func (d *Driver) send(id, line string) (uint64, error) {
	defer d.lockSend(id)()
	if d.isTaken(id) {
		return 0, errTaken(id, "it is answered and stopped")
	}
	c, err := holder.Dial(d.Dir, id, 5*time.Second)
	if err != nil {
		return 0, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s's holder does not answer: %v", id, err)
	}
	defer c.Close()
	return writeLine(c, id, line)
}

// lockSend takes id's write lock; the answer releases it.
func (d *Driver) lockSend(id string) func() {
	mu, _ := d.sendMu.LoadOrStore(id, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

func writeLine(c *holder.Conn, id, line string) (uint64, error) {
	seq, err := c.SendLine(line)
	if err != nil {
		if errors.Is(err, holder.ErrUnsupported) {
			return 0, driver.Errorf(http.StatusConflict, "holder_too_old", "%s's holder is too old to take a line this long", id)
		}
		return 0, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s did not take it: %v", id, err)
	}
	return seq, nil
}

// Guard refuses a prompt while claude waits on an answer: it would sit in
// its queue behind the question, unread.
func (d *Driver) Guard(_ context.Context, a agent.AgentInfo, _ *transcript.Ask, _ bool) error {
	if _, t := d.lookup(a.PaneID); t != nil {
		d.mu.Lock()
		blocked := len(t.sess.Pending) > 0
		d.mu.Unlock()
		if blocked {
			return driver.ErrDialogOpen
		}
	}
	return nil
}

// Prompt sends text as the user's message. Sent while a turn runs, claude
// takes it when the turn's next step comes. With a wait it returns once
// the agent has settled (or the timeout passed, 10 minutes by default).
func (d *Driver) Prompt(ctx context.Context, target, text string, opts driver.PromptOptions) (agent.AgentInfo, error) {
	id, t := d.lookup(target)
	if t == nil {
		return agent.AgentInfo{}, driver.ErrNotFound(target)
	}
	d.mu.Lock()
	blocked, running, taken := len(t.sess.Pending) > 0, t.sess.Running, t.sess.Taken
	d.mu.Unlock()
	switch {
	case taken:
		return agent.AgentInfo{}, errTaken(target, "it is written to")
	case blocked:
		return agent.AgentInfo{}, driver.ErrDialogOpen
	case !running:
		return agent.AgentInfo{}, driver.Errorf(http.StatusConflict, "agent_not_running", "%s is not running", target)
	}
	seq, err := d.send(id, MessageLine(NewMessageID(), text))
	if err != nil {
		return agent.AgentInfo{}, err
	}
	d.waitSeen(ctx, id, seq)
	return d.Settle(ctx, id, opts)
}

// Settle is the agent named by target, with a wait once it has settled (or
// the timeout passed, 10 minutes by default).
func (d *Driver) Settle(ctx context.Context, id string, opts driver.PromptOptions) (agent.AgentInfo, error) {
	if opts.Wait {
		timeout := 10 * time.Minute
		if opts.TimeoutMs > 0 {
			timeout = time.Duration(opts.TimeoutMs) * time.Millisecond
		}
		until := opts.Until
		if len(until) == 0 {
			until = []agent.AgentStatus{agent.StatusIdle, agent.StatusBlocked, agent.StatusDone}
		}
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			a, err := d.Get(ctx, id)
			if err != nil || slices.Contains(until, a.Status) {
				break
			}
			sleepCtx(ctx, 100*time.Millisecond)
		}
	}
	return d.Get(ctx, id)
}

func sleepCtx(ctx context.Context, dur time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(dur):
	}
}

func (d *Driver) interrupt(id string) error {
	seq, err := d.send(id, ControlLine(NewRequestID(), "interrupt"))
	if err == nil {
		d.waitSeen(context.Background(), id, seq)
	}
	return err
}

// Interrupt stops claude's turn (a control request): it ends the turn and
// waits for the next message.
func (d *Driver) Interrupt(_ context.Context, a agent.AgentInfo) error {
	id, t := d.lookup(a.PaneID)
	if t == nil {
		return driver.ErrNotFound(a.PaneID)
	}
	return d.interrupt(id)
}

// Keys maps Escape and Ctrl+C to Interrupt and refuses the rest: there is
// no keyboard.
func (d *Driver) Keys(ctx context.Context, target string, keys []string) error {
	_, t := d.lookup(target)
	if t == nil {
		return driver.ErrNotFound(target)
	}
	for _, k := range keys {
		switch strings.ToLower(k) {
		case "esc", "ctrl+c":
			a, err := d.Get(ctx, target)
			if err != nil {
				return err
			}
			return d.Interrupt(ctx, a)
		}
	}
	return driver.Errorf(http.StatusBadRequest, "bad_key", "a streamed claude takes no keys but Escape or Ctrl+C (stop)")
}

// Type is refused: a streamed agent has no screen to type into.
func (d *Driver) Type(context.Context, agent.AgentInfo, string) error {
	return driver.Errorf(http.StatusConflict, "no_screen", "a streamed claude has no screen to type into")
}

// Read is the "screen" of an agent that has none: its newest conversation
// as text.
func (d *Driver) Read(_ context.Context, a agent.AgentInfo, req driver.ReadRequest) (driver.ReadResult, error) {
	_, t := d.lookup(a.PaneID)
	if t == nil {
		return driver.ReadResult{}, driver.ErrNotFound(a.PaneID)
	}
	n := req.Lines
	if req.Source == "visible" || n <= 0 {
		n = 40
	}
	d.mu.Lock()
	text := t.sess.Text(n)
	d.mu.Unlock()
	return driver.ReadResult{Text: text, Format: "text", Source: "stream"}, nil
}

// Sync has nothing to do: claude writes its own session file.
func (d *Driver) Sync(context.Context, agent.AgentInfo) {}

// Stop ends the agent for good: its holder stops claude, and its spec says
// stopped, so nothing starts it again.
func (d *Driver) Stop(_ context.Context, a agent.AgentInfo) error {
	id, t := d.lookup(a.PaneID)
	if t == nil {
		return driver.ErrNotFound(a.PaneID)
	}
	if c, err := holder.Dial(d.Dir, id, 2*time.Second); err == nil {
		err = c.Stop()
		c.Close()
		if err != nil {
			return driver.Errorf(http.StatusBadGateway, "holder", "%v", err)
		}
	} else {
		s, err := holder.ReadSpec(d.Dir, id)
		if err != nil {
			return driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
		}
		s.State = holder.StateStopped
		if err := holder.WriteSpec(d.Dir, s); err != nil {
			return driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
		}
	}
	d.scan(context.Background())
	return nil
}

// Session is a copy of id's session (tests, the server's holds).
func (d *Driver) Session(id string) (Session, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, ok := d.agents[id]
	if !ok {
		return Session{}, false
	}
	s := t.sess
	s.Pending = slices.Clone(s.Pending)
	s.Background = slices.Clone(s.Background)
	s.Lines, s.msgs = nil, nil
	return s, true
}
