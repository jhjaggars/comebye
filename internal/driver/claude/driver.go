package claude

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/jhjaggars/comebye/internal/dialog"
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
	// Unrecorded lets Start run a pin with no recording: only the live
	// conformance test, which records it.
	Unrecorded bool

	mu     sync.Mutex
	agents map[string]*tracked
	sendMu sync.Map // id -> *sync.Mutex: one writer per agent
}

type tracked struct {
	spec    holder.Spec
	sess    Session
	cancel  context.CancelFunc
	refused string // why comebye stopped it (an API key where the subscription is expected)
	limits  time.Time
}

var _ driver.Driver = (*Driver)(nil)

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
		s, err := holder.ReadSpec(d.Dir, id)
		if err != nil || s.Labels[LabelDriver] != DriverLabel || s.State == holder.StateStopped {
			continue
		}
		seen[id] = true
		d.mu.Lock()
		if d.agents == nil {
			d.agents = map[string]*tracked{}
		}
		t, ok := d.agents[id]
		if !ok {
			fctx, cancel := context.WithCancel(ctx)
			t = &tracked{spec: s, cancel: cancel}
			t.sess.onUnknown = func(key, line string) {
				d.logf("claude %s: an unknown message (%s), passed over: %.300s", id, key, line)
			}
			d.agents[id] = t
			go d.follow(fctx, id)
		} else {
			t.spec = s
		}
		d.mu.Unlock()
		if !ok {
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
	for ctx.Err() == nil {
		after := d.seq(id)
		c, err := holder.Dial(d.Dir, id, 2*time.Second)
		if err == nil {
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
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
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
	pending int
	bg      int
	session string
}

func (t *tracked) view() view {
	return view{t.sess.Status(), t.note(), len(t.sess.Pending), len(t.sess.Background), t.sess.SessionID}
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
	spec := t.spec
	d.mu.Unlock()
	if limits != nil && d.OnLimits != nil {
		d.OnLimits(id, *limits, at)
	}
	if resume {
		d.setResume(id, spec)
	}
	if refuse != "" && d.expectSubscription(context.Background()) {
		d.refuseKey(id, refuse)
		after.note = "x" // changed
	}
	if before != after {
		d.changed()
	}
}

// setResume makes the spec resume claude's session when the agent comes
// back (after a reboot): only once the session exists, since --resume of a
// session never written fails.
func (d *Driver) setResume(id string, s holder.Spec) {
	cur, err := holder.ReadSpec(d.Dir, id)
	if err != nil || cur.State != holder.StateRun || len(cur.Resume) > 0 {
		return
	}
	cur.Resume = resumeArgv(cur.Argv, cur.Labels[LabelSession])
	if err := holder.WriteSpec(d.Dir, cur); err != nil {
		d.logf("claude %s: spec: %v", id, err)
		return
	}
	d.mu.Lock()
	if t := d.agents[id]; t != nil {
		t.spec = cur
	}
	d.mu.Unlock()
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
	a := agent.AgentInfo{
		Name: t.spec.Labels[LabelName], PaneID: id, Agent: Kind, DisplayAgent: "Claude Code",
		Status: s.Status(), CWD: t.spec.Dir, InteractiveReady: s.Running,
		StateLabels:  map[string]string{"runtime": Runtime, "claude_version": Version},
		AgentSession: &agent.AgentSessionInfo{Source: "stream", Agent: Kind, Kind: "id", Value: sid},
		StatusNote:   t.note(),
		Background:   slices.Clone(s.Background),
	}
	if t.refused != "" {
		a.Status = agent.StatusDone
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
// claude's command: the stream both ways, and permissions and questions
// asked over it (--permission-prompt-tool stdio, as the SDKs ask).
func StartArgs() []string {
	return []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--permission-prompt-tool", "stdio"}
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
	id, sid := holder.NewID(), NewSessionID()
	argv := append(append(append([]string{bin}, StartArgs()...), "--session-id", sid), req.Args...)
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
		if time.Now().After(deadline) || ctx.Err() != nil {
			return agent.AgentInfo{}, driver.Errorf(http.StatusGatewayTimeout, "holder_not_started",
				"no holder answered for %s in %s (see %s.log in %s)", id, timeout, id, d.Dir)
		}
		time.Sleep(50 * time.Millisecond)
	}
	var seq uint64
	if req.Prompt != "" {
		var err error
		if seq, err = d.send(id, UserLine(req.Prompt)); err != nil {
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
	mu, _ := d.sendMu.LoadOrStore(id, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	c, err := holder.Dial(d.Dir, id, 5*time.Second)
	if err != nil {
		return 0, driver.Errorf(http.StatusServiceUnavailable, "agent_not_running", "%s's holder does not answer: %v", id, err)
	}
	defer c.Close()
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
	blocked, running := len(t.sess.Pending) > 0, t.sess.Running
	d.mu.Unlock()
	switch {
	case blocked:
		return agent.AgentInfo{}, driver.ErrDialogOpen
	case !running:
		return agent.AgentInfo{}, driver.Errorf(http.StatusConflict, "agent_not_running", "%s is not running", target)
	}
	seq, err := d.send(id, UserLine(text))
	if err != nil {
		return agent.AgentInfo{}, err
	}
	d.waitSeen(ctx, id, seq)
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

// pendingDialog is the dialog of p, as the app shows it.
func pendingDialog(p Pending) *dialog.Dialog {
	d := &dialog.Dialog{Source: "stream", Agent: Kind, Selected: -1, Keys: "stream", Answerable: true}
	if p.Tool.ToolName == AskTool {
		var in struct {
			Questions []Question `json:"questions"`
		}
		_ = json.Unmarshal(p.Tool.Input, &in)
		d.Kind, d.Title, d.CancelLabel = QuestionDialog, "Claude asks", "Decline"
		if len(in.Questions) > 0 {
			q := in.Questions[0]
			d.Header, d.Question, d.Multi = q.Header, q.Question, q.MultiSelect
			for _, o := range q.Options {
				d.Options = append(d.Options, dialog.Option{Label: o.Label, Description: o.Description})
			}
			// One question, one choice: the rest is answered in H7.
			d.Answerable = len(in.Questions) == 1 && !q.MultiSelect && len(q.Options) > 0
			d.Questions = len(in.Questions)
		} else {
			d.Answerable = false
		}
	} else {
		d.Kind, d.Title, d.CancelLabel = PermissionDialog, "Allow "+toolName(p.Tool)+"?", "No"
		d.Question = p.Tool.Description
		d.Detail = toolSummary(p.Tool.ToolName, p.Tool.Input)
		if d.Question == "" {
			d.Question = "Claude wants to use " + toolName(p.Tool)
		}
		d.Options = []dialog.Option{{Label: "Yes"}, {Label: "No"}}
	}
	d.Finish()
	sum := sha256.Sum256([]byte(d.Fingerprint + "\x00" + p.ID))
	d.Fingerprint = hex.EncodeToString(sum[:])[:16]
	return d
}

// Dialog is the tool request claude waits on, oldest first: a permission
// (Yes / No) or AskUserQuestion's question.
func (d *Driver) Dialog(_ context.Context, a agent.AgentInfo, _ driver.DialogRequest) (*dialog.Dialog, error) {
	_, t := d.lookup(a.PaneID)
	if t == nil {
		return nil, driver.ErrNotFound(a.PaneID)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(t.sess.Pending) == 0 {
		return nil, nil
	}
	return pendingDialog(t.sess.Pending[0]), nil
}

func (d *Driver) CheckAnswer(action string) error {
	switch action {
	case dialog.ActionSelect, dialog.ActionCancel:
		return nil
	}
	return driver.Errorf(http.StatusBadRequest, "bad_answer", "a streamed claude's permission or question takes select or cancel")
}

// Answer answers the request behind dg: a permission's Yes runs the tool
// and No (or cancel) does not; a question's option is the answer, and
// cancel declines it.
func (d *Driver) Answer(_ context.Context, a agent.AgentInfo, dg *dialog.Dialog, action string, index int) ([]string, error) {
	if err := d.CheckAnswer(action); err != nil {
		return nil, err
	}
	id, t := d.lookup(a.PaneID)
	if t == nil {
		return nil, driver.ErrNotFound(a.PaneID)
	}
	d.mu.Lock()
	var p *Pending
	for i := range t.sess.Pending {
		if pendingDialog(t.sess.Pending[i]).Fingerprint == dg.Fingerprint {
			x := t.sess.Pending[i]
			p = &x
			break
		}
	}
	d.mu.Unlock()
	if p == nil {
		return nil, driver.Errorf(http.StatusConflict, "dialog_changed", "the question changed")
	}
	cur := pendingDialog(*p)
	var line string
	switch {
	case action == dialog.ActionCancel && cur.Kind == QuestionDialog:
		line = DenyLine(p.ID, "The user declined to answer.")
	case action == dialog.ActionCancel:
		line = DenyLine(p.ID, "The user said no.")
	case !cur.Answerable:
		return nil, driver.Errorf(http.StatusConflict, "not_answerable", "this question has several parts: answer it in a later comebye (H7), or cancel it")
	case index < 0 || index >= len(cur.Options):
		return nil, driver.Errorf(http.StatusBadRequest, "bad_answer", "no option %d", index)
	case cur.Kind == QuestionDialog:
		in, err := answerInput(p.Tool.Input, map[string]string{cur.Question: cur.Options[index].Label})
		if err != nil {
			return nil, driver.Errorf(http.StatusBadGateway, "bad_question", "%v", err)
		}
		line = AllowLine(p.ID, in)
	case index == 0:
		line = AllowLine(p.ID, p.Tool.Input)
	default:
		line = DenyLine(p.ID, "The user said no.")
	}
	seq, err := d.send(id, line)
	if err != nil {
		return nil, err
	}
	d.waitSeen(context.Background(), id, seq)
	return nil, nil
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
	s.Lines = nil
	return s, true
}
