package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/driver/pi"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/playbook"
	"github.com/jhjaggars/comebye/internal/signin"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/statusline"
	"github.com/jhjaggars/comebye/internal/usage"
)

// Agents over the stream (plan "Drop herdr", slices H6 and H11): as the host's
// stream setting says, a new claude agent here starts in a holder over
// stream-json (internal/driver/claude) and a new pi agent over pi's RPC mode
// (internal/driver/pi) instead of in a herdr pane. Off, the default, nothing
// changes. A chat helper stays in herdr: its token is bound to its pane.
//
// Parking, resuming and restarting one, and moving an agent to the stream or
// back, are in streampark.go; the fresh start of a streamed coordinator in
// streamreset.go. A host running one never stops as idle under it
// (syncStreamHolds).

// StreamConfig is what main gives the server for streamed agents.
type StreamConfig struct {
	// Driver drives the claude ones; nil: this host has none (a hub only).
	Driver *claude.Driver
	// Pi drives the pi ones, in the same holders directory; nil only when
	// Driver is, or in a test without.
	Pi *pi.Driver
	// Unit is the holders' systemd unit (deploy/comebye-agents.service),
	// installed when the setting is turned on.
	Unit string
	// Daemon, when set, runs the holders' service in this process
	// instead (a throwaway hub, the browser tests): it runs until ctx ends.
	Daemon func(ctx context.Context) error
	// Install installs the pinned claude (default claude.Install into
	// claude.Dir); tests replace it.
	Install func(ctx context.Context) (string, error)
}

// isStreamed reports whether a runs over the stream (its driver's label).
func isStreamed(a herdr.AgentInfo) bool { return a.StateLabels["runtime"] == held.Runtime }

// streamDriver is what the server asks of a driver of agents in holders,
// whatever program they run. What only one of them can do (claude's /clear and
// sign-in) is asked of that one.
type streamDriver interface {
	driver.Driver
	driver.Acknowledger
	Ready(ctx context.Context) error
	Busy(id string) []string
	Park(ctx context.Context, id string, force bool) error
	Parked(id string) bool
	Kept(id string) bool
	ToRun(id string) bool
	Repark(id string) error
	Restart(ctx context.Context, id string, force bool) (herdr.AgentInfo, error)
	Resume(ctx context.Context, id string) (herdr.AgentInfo, error)
	Forget(id string)
	CutOf(id string) *herdr.Cut
	Took(id, msg, text string) (bool, error)
	RunsWith(id string) (session string, args []string, ok bool)
	CallerArgs(id string) (args []string, ok bool)
	SetWaiting(id string, w *herdr.RestartWait)
}

// streamers are this host's drivers of streamed agents, none on a hub only.
func (s *Server) streamers() (ds []streamDriver) {
	if d := s.cfg.Stream.Driver; d != nil {
		ds = append(ds, d)
	}
	if d := s.cfg.Stream.Pi; d != nil {
		ds = append(ds, d)
	}
	return ds
}

// streamerFor is the driver that starts agents of kind, nil when none does.
func (s *Server) streamerFor(kind string) streamDriver {
	switch {
	case kind == "claude" && s.cfg.Stream.Driver != nil:
		return s.cfg.Stream.Driver
	case kind == "pi" && s.cfg.Stream.Pi != nil:
		return s.cfg.Stream.Pi
	}
	return nil
}

// streamerOf is the driver of the streamed agent id, running or not. An id none
// of them has gets claude's, which says so to whatever it is asked; nil only
// where nothing is streamed.
func (s *Server) streamerOf(id string) streamDriver {
	if s.cfg.Stream.Pi != nil && streamKind(s.cfg.Stream.Pi.Dir, id) == "pi" {
		return s.cfg.Stream.Pi
	}
	if s.cfg.Stream.Driver == nil {
		return nil
	}
	return s.cfg.Stream.Driver
}

// streamKind is the kind of the streamed agent id, as its spec says.
func streamKind(dir, id string) string {
	if !holder.ValidID(id) {
		return ""
	}
	sp, err := holder.ReadSpec(dir, id)
	switch {
	case err != nil:
		return ""
	case sp.Labels[held.LabelDriver] == pi.DriverLabel:
		return "pi"
	}
	return "claude"
}

// streamedAgents are this host's streamed agents, of every kind.
func (s *Server) streamedAgents(ctx context.Context) (as []herdr.AgentInfo) {
	for _, d := range s.streamers() {
		l, _ := d.List(ctx)
		as = append(as, l...)
	}
	return as
}

// The stream setting: which new agents here start over the stream.
const (
	streamOff    = "off"    // none
	streamClaude = "claude" // the claude ones
	streamAll    = "on"     // the claude and the pi ones
)

// streamMode is the stream setting as it counts here.
func (s *Server) streamMode() string {
	if s.cfg.Stream.Driver == nil || s.settings == nil {
		return streamOff
	}
	return s.settings.get().streamMode()
}

func (h hostSettings) streamMode() string {
	switch {
	case h.ClaudeStream == nil || !*h.ClaudeStream:
		return streamOff
	case h.PiStream == nil || !*h.PiStream:
		return streamClaude
	}
	return streamAll
}

// streamOn reports whether any new agents here start over the stream.
func (s *Server) streamOn() bool { return s.streamMode() != streamOff }

// streamsKind reports whether a new agent of kind starts over the stream.
func (s *Server) streamsKind(kind string) bool {
	return kind == "claude" && s.streamOn() || kind == "pi" && s.streamMode() == streamAll && s.cfg.Stream.Pi != nil
}

// streamNames adds the names of this host's streamed agents to taken.
func (s *Server) streamNames(ctx context.Context, taken map[string]bool) {
	for _, a := range s.streamedAgents(ctx) {
		if a.Name != "" {
			taken[a.Name] = true
		}
	}
}

// streamedAgent is the streamed agent with pane id pane, nil when none.
func (s *Server) streamedAgent(ctx context.Context, pane string) *herdr.AgentInfo {
	if s.cfg.Stream.Driver == nil || pane == "" {
		return nil
	}
	a, err := s.streamerOf(pane).Get(ctx, pane)
	if err != nil || a.PaneID != pane {
		return nil
	}
	return &a
}

// startStreamed starts a streamed agent of kind in dir with args (no first
// prompt and no status line: the prompt goes in over the stream, and the
// plan's limits come from it) and sends it prompt.
func (s *Server) startStreamed(ctx context.Context, kind, name, dir string, args []string, prompt string) (herdr.AgentInfo, *launchError) {
	d := s.streamerFor(kind)
	if dir != "" && kind == "claude" {
		if err := trustClaudeFolder(dir); err != nil {
			log.Printf("stream: could not pre-trust %s: %v", dir, err)
		}
	}
	// The prompt is kept before the agent exists, under the id it will have:
	// comebye stopped anywhere from here on still gives it to the agent.
	id, msg := holder.NewID(), held.NewMessageID()
	if prompt != "" {
		s.msgStarting.Store(messageKey(msg), true)
		defer s.msgStarting.Delete(messageKey(msg))
		s.messages.Put(outbox.Record{Key: messageKey(msg), To: state.QualifiedID(s.fleet.LocalName(), id),
			State: outbox.Pending, Ack: true, Tag: msg, Mark: -1, Text: prompt})
	}
	a, err := d.Start(ctx, driver.StartRequest{ID: id, Name: name, Kind: kind, Dir: dir, Args: args})
	if err == nil && prompt != "" {
		if _, err = s.handMessage(ctx, d, a, msg, prompt, s.ackWait); err == nil {
			if got, gerr := d.Get(ctx, id); gerr == nil {
				a = got
			}
		}
	}
	if err != nil {
		s.messages.Drop(messageKey(msg))
		var de *driver.Error
		if errors.As(err, &de) {
			return a, &launchError{status: de.Status, code: de.Code, message: de.Message}
		}
		return a, &launchError{status: http.StatusBadGateway, code: "stream_start_failed", message: "could not start the streamed " + kind + ": " + errMessage(err)}
	}
	if s.manager != nil {
		s.manager.Refresh()
	}
	s.syncStreamHolds(time.Now())
	return a, nil
}

// askFolderTrust refuses a launch into a folder this host has not seen until
// the user said yes to it (trust), which it records. A host that could not
// start the agent anyway says that first (Driver.Start), and asks nothing.
func (s *Server) askFolderTrust(ctx context.Context, dir string, trust bool) *launchError {
	d := s.cfg.Stream.Driver
	if d.Bin == nil || d.Bin() == "" || !holder.DaemonRunning(d.Dir) {
		return nil
	}
	known, scope := folderTrust(ctx, dir)
	if known {
		return nil
	}
	if !trust {
		return &launchError{status: http.StatusConflict, code: "folder_not_trusted", message: fmt.Sprintf(
			"claude has not worked in %s on %s before. It can read, edit and run files there, and the folder's own settings can run commands. Start it only if you trust what is in it.",
			homeLabel(scope), s.fleet.LocalName())}
	}
	if err := trustClaudeFolder(scope); err != nil {
		log.Printf("stream: could not record that %s is trusted: %v", scope, err)
	}
	return nil
}

// piSkips warns of a folder whose own pi settings and extensions a streamed pi
// passes over without a word: pi asks whether it is trusted in a terminal only.
func (s *Server) piSkips(kind, dir string) string {
	if kind != "pi" || dir == "" {
		return ""
	}
	what := pi.Untrusted(dir)
	if what == "" {
		return ""
	}
	return "pi passes over " + homeLabel(what) + " (the project's own settings, extensions and skills): it asks whether to trust them only in a terminal. To use them, take the agent over (comebye attach --now), run /trust and leave again"
}

// launchStreamed is POST /api/launch's start of a streamed agent: no
// workspace, the first prompt sent over the stream. more, when set, adds to the
// answer what a coordinator's has, once the agent runs.
func (s *Server) launchStreamed(w http.ResponseWriter, ctx context.Context, kind, name, dir string, args []string, prompt string, choice *agentChoice, more func(id string, resp map[string]any)) {
	if w := s.piSkips(kind, dir); w != "" {
		choice.Warnings = append(choice.Warnings, w)
	}
	a, lerr := s.startStreamed(ctx, kind, name, dir, args, prompt)
	if lerr != nil {
		writeLaunchError(w, lerr)
		return
	}
	host := s.fleet.LocalName()
	resp := map[string]any{
		"agent": browserAgent{
			ID: state.QualifiedID(host, a.PaneID), Host: host, PaneID: a.PaneID,
			Name: name, Agent: kind, Status: a.Status, CWD: dir,
		},
		"stream":      true,
		"kind_source": choice.KindSource,
	}
	if len(choice.Warnings) > 0 {
		resp["warnings"] = choice.Warnings
	}
	if choice.Model != "" {
		resp["model"] = choice.Model
	}
	if choice.Thinking != "" {
		resp["thinking"] = choice.Thinking
	}
	if more != nil {
		more(state.QualifiedID(host, a.PaneID), resp)
	}
	writeJSON(w, resp)
}

// startStreamedWorker starts a worker as a streamed agent in its worktree.
func (s *Server) startStreamedWorker(ctx context.Context, kind, name, branch, base, baseShown, repo string, reused bool, opened openedWorkspace, brief string, choice *agentChoice) (*workerResult, *launchError) {
	if w := s.piSkips(kind, opened.Path); w != "" {
		choice.Warnings = append(choice.Warnings, w)
	}
	r := strings.NewReplacer("{{worktree}}", opened.Path, "{{base}}", baseShown)
	prompt := r.Replace(brief)
	if strings.Contains(prompt, "{{push_remote}}") {
		prompt = strings.ReplaceAll(prompt, "{{push_remote}}", pushRemoteFor(ctx, opened.Path))
	}
	a, lerr := s.startStreamed(ctx, kind, name, opened.Path, append(slices.Clone(choice.Args), playbook.WorkerArgs(kind)...), prompt)
	if lerr != nil {
		lerr.message += " (the worktree " + opened.Path + " is kept)"
		return nil, lerr
	}
	s.kinds.remember(kind, time.Now())
	host := s.fleet.LocalName()
	return &workerResult{
		Agent: browserAgent{
			ID: state.QualifiedID(host, a.PaneID), Host: host, PaneID: a.PaneID,
			Name: name, Agent: kind, Status: a.Status, CWD: opened.Path,
		},
		Worktree: opened.Path, Branch: branch, Base: base, Repo: repo, Reused: reused,
		KindSource: choice.KindSource, Model: choice.Model, Thinking: choice.Thinking, Warnings: choice.Warnings,
		ModelSource: choice.ModelSource, ModelWhy: choice.ModelWhy,
	}, nil
}

// ---- turning it on ----

// streamSetup is the state of the host's preparation for streamed agents:
// the pinned claude installed and the holders' service running.
type streamSetup struct {
	mu      sync.Mutex
	running bool
	State   string `json:"state"` // "", "preparing", "ready", "failed"
	Message string `json:"message,omitempty"`
	daemon  bool   // the in-process service was started
}

// streamView is the claude_stream part of GET /api/settings.
type streamView struct {
	// Available: this host can run streamed agents (not a hub only).
	Available bool `json:"available"`
	// Mode is the stream setting as it counts here; On: it is not "off".
	Mode      string `json:"mode"`
	On        bool   `json:"on"`
	Version   string `json:"claude_version"`
	Installed bool   `json:"installed"`
	Holders   bool   `json:"holders_running"`
	State     string `json:"state,omitempty"`
	Message   string `json:"message,omitempty"`
	// Pi is the host's pi, when its agents start over the stream.
	Pi *piView `json:"pi,omitempty"`
}

// piView says whether this host's pi runs over the stream.
type piView struct {
	Version string `json:"version,omitempty"`
	// Supported is the versions that do.
	Supported string `json:"supported"`
	// Message is why it does not, "" when it does.
	Message string `json:"message,omitempty"`
}

func (s *Server) streamView() streamView {
	v := streamView{Version: claude.Version, Mode: streamOff}
	d := s.cfg.Stream.Driver
	if d == nil {
		return v
	}
	v.Available, v.Mode, v.On = true, s.streamMode(), s.streamOn()
	if d.Bin != nil {
		v.Installed = d.Bin() != ""
	}
	v.Holders = holder.DaemonRunning(d.Dir)
	s.stream.mu.Lock()
	v.State, v.Message = s.stream.State, s.stream.Message
	s.stream.mu.Unlock()
	if p := s.cfg.Stream.Pi; p != nil && s.streamsKind("pi") {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		v.Pi = &piView{Supported: pi.MinVersion + " and later of pi " + strings.SplitN(pi.MinVersion, ".", 2)[0]}
		ver, err := p.Version(ctx)
		if v.Pi.Version = ver; err == nil {
			err = pi.Supported(ver)
		}
		if err != nil {
			v.Pi.Message = errMessage(err)
		}
	}
	return v
}

// prepareStream installs the pinned claude when it is missing and starts
// the holders' service, in the background; GET /api/settings shows how it
// went. Turning the setting on calls it, and so does a start with it on.
func (s *Server) prepareStream() {
	if s.cfg.Stream.Driver == nil {
		return
	}
	s.stream.mu.Lock()
	if s.stream.running {
		s.stream.mu.Unlock()
		return
	}
	s.stream.running, s.stream.State, s.stream.Message = true, "preparing", ""
	s.stream.mu.Unlock()
	s.spawn(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		err := s.prepareStreamNow(ctx)
		s.stream.mu.Lock()
		s.stream.running = false
		if err != nil {
			s.stream.State, s.stream.Message = "failed", errMessage(err)
			log.Printf("stream: %v", err)
		} else {
			s.stream.State, s.stream.Message = "ready", ""
		}
		s.stream.mu.Unlock()
	})
}

func (s *Server) prepareStreamNow(ctx context.Context) error {
	sc := s.cfg.Stream
	if sc.Driver.Bin == nil || sc.Driver.Bin() == "" {
		install := sc.Install
		if install == nil {
			install = func(ctx context.Context) (string, error) { return claude.Install(ctx, claude.Dir(os.Getenv), nil) }
		}
		p, err := install(ctx)
		if err != nil {
			return fmt.Errorf("installing claude %s: %w", claude.Version, err)
		}
		log.Printf("stream: installed claude %s at %s", claude.Version, p)
	}
	if sc.Daemon == nil {
		if err := updateHolderUnit(ctx, sc.Unit, systemctlUser); err != nil {
			return err
		}
	}
	if holder.DaemonRunning(sc.Driver.Dir) {
		return nil
	}
	if sc.Daemon != nil {
		s.stream.mu.Lock()
		start := !s.stream.daemon
		s.stream.daemon = true
		s.stream.mu.Unlock()
		if start {
			go func() {
				if err := sc.Daemon(context.Background()); err != nil {
					log.Printf("stream: holders' service: %v", err)
				}
			}()
		}
	} else if err := installHolderService(ctx, sc.Unit); err != nil {
		return err
	}
	deadline := time.Now().Add(15 * time.Second)
	for !holder.DaemonRunning(sc.Driver.Dir) {
		if time.Now().After(deadline) {
			return errors.New("the holders' service did not start (systemctl --user status comebye-agents)")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil
}

// oldHolderUnits are the SHA-256 of the holders' units earlier releases
// installed. Add the one in deploy/ here when you change it.
var oldHolderUnits = []string{
	"347e86a670f7f4a97562540bae74bbeb54242b307d0f16cc2efdcff38a87f8e6", // v0.5.80: no PATH
}

func holderUnitPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "systemd", "user", "comebye-agents.service"), nil
}

// systemctlUser runs systemctl --user args.
func systemctlUser(ctx context.Context, args ...string) error {
	args = append([]string{"--user"}, args...)
	if out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// updateHolderUnit replaces an installed unit that is an earlier release's,
// unchanged, with this one's, and restarts the holders' service on it: the
// holders and their agents run on (KillMode=process), and those started from
// then on get the new environment. A unit the user changed is left as it is.
// It runs each time comebye starts with the setting on, so after an upgrade,
// and each time the setting is applied.
func updateHolderUnit(ctx context.Context, unit string, systemctl func(ctx context.Context, args ...string) error) error {
	p, err := holderUnitPath()
	if err != nil || unit == "" {
		return err
	}
	old, err := os.ReadFile(p)
	if os.IsNotExist(err) || err == nil && string(old) == unit {
		return nil
	}
	if err != nil {
		return err
	}
	if !slices.Contains(oldHolderUnits, fmt.Sprintf("%x", sha256.Sum256(old))) {
		log.Printf("stream: %s is not one comebye installed, so it is left as it is (this release's has a PATH with ~/.local/bin)", p)
		return nil
	}
	if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
		return err
	}
	err = systemctl(ctx, "daemon-reload")
	if err == nil {
		err = systemctl(ctx, "try-restart", "comebye-agents.service")
	}
	if err != nil {
		// The old one again, so that the next start tries once more.
		_ = os.WriteFile(p, old, 0o644)
		return fmt.Errorf("updating the holders' service: %w", err)
	}
	log.Printf("stream: updated %s and restarted the holders' service", p)
	return nil
}

// installHolderService writes the holders' unit when it is missing and
// enables and starts it (systemctl --user).
func installHolderService(ctx context.Context, unit string) error {
	p, err := holderUnitPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(p); os.IsNotExist(err) {
		if unit == "" {
			return errors.New("this comebye carries no holders' unit to install")
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(unit), 0o644); err != nil {
			return err
		}
	}
	if err := systemctlUser(ctx, "daemon-reload"); err != nil {
		return err
	}
	return systemctlUser(ctx, "enable", "--now", "comebye-agents.service")
}

// ---- holds: a host running a streamed agent never stops under it ----

const (
	// streamWorkHold is how long one look keeps the host up while a
	// streamed agent works; RunStreamHolds looks every streamHoldTick.
	streamWorkHold = 15 * time.Minute
	streamHoldTick = time.Minute
	// streamWaitHold is how long an agent waiting on the user (a
	// permission, a question) keeps the host up.
	streamWaitHold = 24 * time.Hour
)

// streamHolds is what syncStreamHolds set, by hold name.
type streamHolds struct {
	mu      sync.Mutex
	waiting map[string]time.Time // hold name -> since when it waits on the user
	held    map[string]bool
}

func streamHoldName(pane string) string { return "stream-" + strings.ToLower(pane) }

// syncStreamHolds sets, renews and clears the idle holds of this host's
// streamed agents: held while working (or a background task runs), up to
// a day while it waits on the user, cleared when it is idle or gone.
func (s *Server) syncStreamHolds(now time.Time) {
	if s.cfg.Stream.Driver == nil || s.cfg.StateDir == "" {
		return
	}
	var as []herdr.AgentInfo
	if s.streamList != nil {
		var err error
		if as, err = s.streamList(context.Background()); err != nil {
			return
		}
	} else {
		as = s.streamedAgents(context.Background())
	}
	h := &s.streamHolds
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waiting == nil {
		h.waiting, h.held = map[string]time.Time{}, map[string]bool{}
	}
	seen := map[string]bool{}
	for _, a := range as {
		name := streamHoldName(a.PaneID)
		seen[name] = true
		who := a.Name
		if who == "" {
			who = a.PaneID
		}
		switch {
		case a.Taken != nil:
			// The user has it, and may have forgotten the terminal: a day.
			if until := a.Taken.Since.Add(streamWaitHold); until.After(now) {
				s.holdIdleUntil(name, until, "streamed agent "+who+" is taken over in a terminal")
				h.held[name] = true
			} else if h.held[name] {
				s.clearIdleHold(name)
				delete(h.held, name)
			}
		// Not one whose program has ended: it runs nothing, and is still cut
		// off after the host stopped and started.
		case a.Status == herdr.StatusBlocked && (a.InteractiveReady || a.Cut == nil || a.Cut.Kind != herdr.CutEnded):
			since, ok := h.waiting[name]
			if !ok {
				since = now
				h.waiting[name] = since
			}
			if until := since.Add(streamWaitHold); until.After(now) {
				s.holdIdleUntil(name, until, "streamed agent "+who+" waits on the user")
				h.held[name] = true
			} else if h.held[name] {
				s.clearIdleHold(name)
				delete(h.held, name)
			}
			continue
		case a.Status == herdr.StatusWorking || len(a.Background) > 0:
			s.holdIdle(name, streamWorkHold, "streamed agent "+who+" is working")
			h.held[name] = true
		default:
			if h.held[name] {
				s.clearIdleHold(name)
				delete(h.held, name)
			}
		}
		delete(h.waiting, name)
	}
	for name := range h.held {
		if !seen[name] {
			s.clearIdleHold(name)
			delete(h.held, name)
			delete(h.waiting, name)
		}
	}
}

// RunStreamHolds keeps the holds current until ctx ends: at once, on each
// change, and every minute (a long quiet tool call sends nothing).
func (s *Server) RunStreamHolds(ctx context.Context, changed <-chan struct{}) {
	if s.cfg.Stream.Driver == nil {
		return
	}
	if s.streamOn() {
		s.prepareStream()
	}
	t := time.NewTicker(streamHoldTick)
	defer t.Stop()
	for {
		s.syncStreamHolds(time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-changed:
		}
	}
}

// ---- plan limits from the stream ----

// StreamLimits is streamLimits, for main's driver.
func (s *Server) StreamLimits(info claude.RateLimitInfo, at time.Time) { s.streamLimits(info, at) }

// ExpectSubscription is expectSubscription, for main's driver.
func (s *Server) ExpectSubscription(ctx context.Context) bool { return s.expectSubscription(ctx) }

// streamLimits records a rate_limit_event's windows as the plan's limits,
// as the status line does for a herdr agent (#158), under the account
// `claude auth status` names.
func (s *Server) streamLimits(info claude.RateLimitInfo, at time.Time) {
	if s.cfg.StateDir == "" || s.usage == nil || s.usage.limits == nil {
		return
	}
	wins := claude.LimitWindows(info, at)
	if len(wins) == 0 {
		return
	}
	acct, ok := s.streamAccount()
	if !ok {
		return
	}
	if err := usage.WriteLimitsSpool(usage.LimitsSpoolDir(s.cfg.StateDir), usage.Limits{Provider: statusline.Provider, Account: acct.Key,
		Plan: acct.Plan, Windows: wins, Seen: at.Unix(), Source: claude.LimitsSource}); err != nil {
		log.Printf("stream: plan limits: %v", err)
	}
}

// streamAccount is the account the pinned claude runs as, cached for an hour.
func (s *Server) streamAccount() (statusline.Account, bool) {
	s.streamAcct.mu.Lock()
	defer s.streamAcct.mu.Unlock()
	if time.Since(s.streamAcct.at) < time.Hour {
		return s.streamAcct.acct, s.streamAcct.ok
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, _ := s.cfg.Stream.Driver.AuthStatusJSON(ctx)
	s.streamAcct.acct, s.streamAcct.ok = statusline.AccountFromAuthStatus(out)
	s.streamAcct.at = time.Now()
	return s.streamAcct.acct, s.streamAcct.ok
}

type streamAccount struct {
	mu   sync.Mutex
	at   time.Time
	acct statusline.Account
	ok   bool
}

// expectSubscription: this host runs claude on the subscription unless its
// sign-in says it runs on a key.
func (s *Server) expectSubscription(ctx context.Context) bool {
	if s.signin == nil {
		return true
	}
	return s.signin.AuthState(ctx, []string{"claude"})["claude"].Method != signin.MethodKey
}
