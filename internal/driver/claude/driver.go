package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/jhjaggars/comebye/internal/agent"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Kind is the agent kind of a streamed claude: the same as a herdr one's.
const Kind = "claude"

// DriverLabel is the spec label ("driver") of a streamed claude.
const DriverLabel = "claude-stream"

// The kinds of a streamed claude's dialogs.
const (
	PermissionDialog = "claude-stream-permission"
	QuestionDialog   = "claude-stream-question"
	PlanDialog       = "claude-stream-plan"
)

// Options are a Driver's, set before it runs.
type Options struct {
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
}

// Driver drives claude agents that run in holders over stream-json. It is
// a driver.Driver for the server and a state.Source for its agent list.
// Run must run for it to know its agents.
type Driver struct {
	held.Driver
	Bin                func() string
	ExpectSubscription func(ctx context.Context) bool
	AuthStatus         func(ctx context.Context, bin string, env []string) ([]byte, error)
	Settings           func(ctx context.Context, bin string, env []string, dir string) (settingsAnswer, error)
	OnLimits           func(id string, info RateLimitInfo, at time.Time)
	Unrecorded         bool

	limits map[string]time.Time // the newest rate_limit_event told of, by agent; under Mu
}

var (
	_ driver.Driver       = (*Driver)(nil)
	_ driver.Acknowledger = (*Driver)(nil)
	_ driver.Asker        = (*Driver)(nil)
)

// New is a driver over the holders in o.Dir.
func New(o Options) *Driver {
	d := &Driver{Bin: o.Bin, ExpectSubscription: o.ExpectSubscription, AuthStatus: o.AuthStatus, Settings: o.Settings,
		OnLimits: o.OnLimits, Unrecorded: o.Unrecorded, limits: map[string]time.Time{}}
	d.Driver.P, d.Driver.Dir, d.Driver.Env = &proto{find: o.SessionFile}, o.Dir, o.Env
	d.Driver.OnChange, d.Driver.Logf, d.Driver.Poll = o.OnChange, o.Logf, o.Poll
	d.Driver.Ready, d.Driver.Applied, d.Driver.Gated = d.Ready, d.applied, d.IsClearing
	return d
}

// applied looks at what an event of id's changed that only a claude has: the
// plan's limits, the session and the model it is on, and a claude that runs
// on an API key.
func (d *Driver) applied(id string) {
	d.Mu.Lock()
	t := d.Agents[id]
	if t == nil {
		d.Mu.Unlock()
		return
	}
	x := *more(&t.Sess)
	tell := x.Limits != nil && x.LimitsAt.After(d.limits[id])
	if tell {
		d.limits[id] = x.LimitsAt
	}
	refuse := t.Refused == "" && t.Sess.Running && x.APIKeySource != "" && x.APIKeySource != "none"
	d.Mu.Unlock()
	if tell && d.OnLimits != nil {
		d.OnLimits(id, *x.Limits, x.LimitsAt)
	}
	d.follows(id)
	if refuse && d.expectSubscription(context.Background()) {
		d.refuseKey(id, x.APIKeySource)
		d.Changed()
	}
}

func (d *Driver) bin() string {
	if d.Bin != nil {
		return d.Bin()
	}
	return BinPath(os.Getenv)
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
	d.Mu.Lock()
	if t := d.Agents[id]; t != nil {
		t.Refused = msg
	}
	d.Mu.Unlock()
	d.Log("%s: %s", id, msg)
	_ = d.StopTurn(id)
	if c, err := holder.Dial(d.Dir, id, 2*time.Second); err == nil {
		_ = c.Stop()
		c.Close()
	}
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
	if err := d.CheckStart(req); err != nil {
		return agent.AgentInfo{}, err
	}
	env := append(Env(), d.Env...)
	if err := d.CheckSignIn(ctx, bin, env); err != nil {
		return agent.AgentInfo{}, err
	}
	id, sid := req.ID, req.Session
	if sid == "" {
		sid = held.NewSessionID()
	} else if !held.ValidMessageID(sid) { // a session's id is a UUID too
		return agent.AgentInfo{}, driver.Errorf(http.StatusBadRequest, "bad_session", "%q is not a claude session's id", sid)
	}
	if id == "" {
		id = holder.NewID()
	}
	flag := "--session-id"
	if req.Session != "" {
		flag = "--resume"
	}
	argv := append(append([]string{bin}, StartArgs()...), flag, sid)
	argv = append(append(argv, d.modeArgs(ctx, bin, env, req.Dir, req.Args)...), req.Args...)
	s := holder.Spec{ID: id, Argv: argv, Dir: req.Dir, State: holder.StateRun, Created: time.Now().UTC(), Env: env,
		Labels: map[string]string{held.LabelDriver: DriverLabel, held.LabelName: req.Name, held.LabelSession: sid}}
	if err := holder.WriteSpec(d.Dir, s); err != nil {
		return agent.AgentInfo{}, driver.Errorf(http.StatusInternalServerError, "holder_spec", "%v", err)
	}
	if err := d.Started(ctx, s, time.Duration(req.TimeoutMs)*time.Millisecond, req.Session != ""); err != nil {
		return agent.AgentInfo{}, err
	}
	return d.First(ctx, s, req.Prompt)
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
