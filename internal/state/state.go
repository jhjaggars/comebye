// Package state maintains an in-memory view of herdr's agents, keeps the
// event subscription aligned with the live pane set, diffs status changes,
// sends notifications (Web Push and optional ntfy), and broadcasts updates to SSE clients.
package state

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/jhjaggars/comebye/internal/scratch"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jhjaggars/comebye/internal/dialog"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/worktree"
)

// Manager owns the agent view and the event stream.
type Manager struct {
	client   *herdr.Client
	dispatch *Dispatcher
	stream   *herdr.Stream
	debounce time.Duration

	mu     sync.Mutex
	host   string // stamped on every agent as Host (and the ID prefix)
	agents []herdr.AgentInfo
	// overrideLogged paces the log line for a blocked status the screen contradicts.
	overrideLogged map[string]time.Time
	// tracker diffs statuses so notifications fire only on transitions
	// into blocked/done, and records when each agent entered its current
	// status (the fallback for AgentInfo.LastActive).
	tracker *Tracker

	// refreshTimer coalesces event-driven refreshes (scheduleRefresh).
	// refreshFirst is when the pending one was first asked for: a burst
	// pushes it back by the debounce only until refreshMaxWait has passed
	// since then. refreshRunning is set while one runs, and refreshAgain
	// when it was asked for meanwhile, so it runs once more after.
	refreshTimer   *time.Timer
	refreshFirst   time.Time
	refreshRunning bool
	refreshAgain   bool
	subRebuild     bool
	// pollEvery is the safety poll's period (30 s; tests set it lower).
	pollEvery time.Duration

	hub *Hub
	// checkouts reads agents' repositories and branches from git.
	checkouts *checkouts

	annotate func([]herdr.AgentInfo)

	// sources add agents that are not herdr panes (an OpenClaw gateway's
	// sessions); see AddSource.
	sources []Source
	// listedAt is when agent.list (and every source) was last read in full.
	listedAt time.Time
}

// Source is a set of agents herdr does not know: another driver's, such as
// an OpenClaw gateway's sessions (internal/driver). Every refresh appends
// what its List returns after herdr's; a source calls Refresh when they
// change.
type Source interface {
	List(ctx context.Context) ([]herdr.AgentInfo, error)
}

// AddSource adds a source of agents. Call before Run.
func (m *Manager) AddSource(src Source) {
	m.mu.Lock()
	m.sources = append(m.sources, src)
	m.mu.Unlock()
}

// SetAnnotate sets a function every refresh passes the agents to before they
// are stored, to add what herdr does not know (the session of an agent kind
// comebye reports itself).
func (m *Manager) SetAnnotate(fn func([]herdr.AgentInfo)) {
	m.mu.Lock()
	m.annotate = fn
	m.mu.Unlock()
}

// New wires up a Manager and performs the initial snapshot + subscription.
func New(client *herdr.Client, notifier *Notifier) *Manager {
	m := &Manager{
		client:    client,
		dispatch:  &Dispatcher{Ntfy: notifier},
		debounce:  400 * time.Millisecond,
		pollEvery: 30 * time.Second,
		tracker:   NewTracker(),
		hub:       NewHub(),
		checkouts: newCheckouts(worktree.Exec),
	}
	m.stream = herdr.NewStream(client, m.onEvent, m.onResync)
	return m
}

// SetDebounce sets how long a burst of refresh requests is coalesced (400 ms by default). Tests set it low so a
// Refresh does not cost 400 ms. Call before Run.
func (m *Manager) SetDebounce(d time.Duration) {
	m.mu.Lock()
	m.debounce = d
	m.mu.Unlock()
}

// SetPush enables Web Push delivery and foreground suppression (which
// also applies to ntfy). Call before Run.
func (m *Manager) SetPush(p Pusher, v Viewer) {
	m.dispatch.Push = p
	m.dispatch.Viewer = v
}

// Dispatcher returns the notification dispatcher, so the hub can share its
// channels, throttling and presence for peer agents.
func (m *Manager) Dispatcher() *Dispatcher { return m.dispatch }

// SetHost names this instance's host: every agent gets Host = name and
// ID = name + "/" + pane_id. Call before Run.
func (m *Manager) SetHost(name string) {
	m.mu.Lock()
	m.host = name
	m.mu.Unlock()
}

// Host returns the name set with SetHost.
func (m *Manager) Host() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.host
}

// Hub returns the SSE broadcast hub.
func (m *Manager) Hub() *Hub { return m.hub }

// Run starts the stream and blocks until ctx is done.
func (m *Manager) Run(ctx context.Context) error {
	if err := m.refresh(ctx); err != nil {
		return fmt.Errorf("initial snapshot: %w", err)
	}
	m.resubscribe(ctx)

	// Safety net: even a healthy event stream can miss edge cases, and
	// herdr status classification is heuristic. Poll every 30s regardless,
	// and rebuild the per-pane status subscriptions with it, so a pane whose
	// lifecycle event was missed is subscribed to within one poll.
	m.mu.Lock()
	every := m.pollEvery
	m.mu.Unlock()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			m.stream.Stop()
			return nil
		case <-ticker.C:
			m.mu.Lock()
			m.subRebuild = true
			m.mu.Unlock()
			m.scheduleRefresh()
		}
	}
}

func (m *Manager) onEvent(ev herdr.PushEvent) {
	switch herdr.EventKind(ev.Event) {
	case "pane.agent_status_changed":
		// Fast path: the event carries the new status; apply it immediately.
		var d herdr.AgentStatusChangedData
		// "blocked" waits for the refresh, which checks it against the
		// screen (verifyBlocked): a false one would notify before then.
		if err := json.Unmarshal(ev.Data, &d); err == nil && d.PaneID != "" && herdr.AgentStatus(d.Status) != herdr.StatusBlocked {
			m.applyStatus(d.PaneID, herdr.AgentStatus(d.Status))
		}
		// Also fall through to a debounced authoritative refresh, since the
		// pane may host a different agent now.
		m.scheduleRefresh()
	case "pane.created", "pane.closed", "pane.exited", "pane.moved", "pane.agent_detected", "pane.updated":
		// Pane set or contents changed: refresh state and rebuild the
		// per-pane status subscriptions once the refresh settles.
		m.mu.Lock()
		m.subRebuild = true
		m.mu.Unlock()
		m.scheduleRefresh()
	default:
		m.scheduleRefresh()
	}
}

func (m *Manager) onResync(reason string) {
	log.Printf("herdr stream resync: %s", reason)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.refresh(ctx); err != nil {
		log.Printf("refresh after resync: %v", err)
	}
	m.resubscribe(ctx)
	m.hub.Broadcast(Event{Type: "resync", Reason: reason})
}

// refreshMaxWaits is how many debounce periods a burst may push a pending
// refresh back: at the default 400 ms debounce, a refresh runs at most 2 s
// after it was first asked for.
const refreshMaxWaits = 5

// scheduleRefresh coalesces bursts of events (a busy pane can emit many
// pane.updated events per second) into one agent.list call. Each request
// pushes the pending refresh back by the debounce, but only until
// refreshMaxWaits debounces have passed since the first: events from any
// pane arriving faster than the debounce would otherwise postpone it, and
// the safety poll with it, for as long as they kept coming. A request made
// while a refresh runs gets one more refresh after it, since the running
// one may have read agent.list before the change.
func (m *Manager) scheduleRefresh() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refreshRunning {
		m.refreshAgain = true
		return
	}
	if m.refreshTimer != nil {
		// Stop fails once the timer has fired: its refresh is about to
		// run, after this request, so it covers it.
		if time.Since(m.refreshFirst) < refreshMaxWaits*m.debounce && m.refreshTimer.Stop() {
			m.refreshTimer.Reset(m.debounce)
		}
		return
	}
	m.refreshFirst = time.Now()
	m.refreshTimer = time.AfterFunc(m.debounce, m.runScheduledRefresh)
}

func (m *Manager) runScheduledRefresh() {
	m.mu.Lock()
	m.refreshTimer = nil
	m.refreshRunning = true
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.refresh(ctx); err != nil {
		log.Printf("scheduled refresh: %v", err)
	}
	m.mu.Lock()
	rebuild := m.subRebuild
	m.subRebuild = false
	again := m.refreshAgain
	m.refreshAgain = false
	m.refreshRunning = false
	m.mu.Unlock()
	if rebuild {
		m.resubscribe(ctx)
	}
	if again {
		m.scheduleRefresh()
	}
}

// Refresh asks for an agent.list re-read soon (coalesced like events), for
// when this server itself changed the agent set (a launch).
func (m *Manager) Refresh() { m.scheduleRefresh() }

// refresh re-reads agent.list, enriches agents with the repository and
// branch git reads from their working directories, applies status
// transitions (with notifications), and broadcasts the new list to SSE
// clients.
func (m *Manager) refresh(ctx context.Context) error {
	agents, err := m.client.ListAgents(ctx)
	if err != nil {
		return err
	}
	// The repository and branch each agent works in, from git (an agent
	// outside any checkout keeps none: the UI falls back to its directory).
	m.checkouts.fill(ctx, agents)
	sort.Slice(agents, func(i, j int) bool {
		if agents[i].PaneID != agents[j].PaneID {
			return agents[i].PaneID < agents[j].PaneID
		}
		return agents[i].Name < agents[j].Name
	})

	m.surfaceDialogs(ctx, agents)
	m.verifyBlocked(ctx, agents)
	m.mu.Lock()
	annotate := m.annotate
	sources := m.sources
	m.mu.Unlock()
	if annotate != nil {
		annotate(agents)
	}
	// Agents from other sources are not panes: no screen to read, so they
	// skip the dialog checks above and carry their own status.
	complete := true
	for _, src := range sources {
		more, err := src.List(ctx)
		if err != nil {
			log.Printf("agents from another driver: %v", err)
			complete = false
			continue
		}
		agents = append(agents, more...)
	}

	m.mu.Lock()
	for i := range agents {
		agents[i].Host = m.host
		agents[i].ID = QualifiedID(m.host, agents[i].PaneID)
	}
	transitions := m.tracker.Observe(agents, time.Now())
	for i := range agents {
		since := m.tracker.Since(AgentKey(&agents[i]))
		if agents[i].LastActive == nil { // a source may know better (an OpenClaw session's last turn)
			agents[i].LastActive = lastActive(&agents[i], since)
		}
		agents[i].StatusSince = timeOrNil(since)
	}
	m.agents = agents
	if complete {
		m.listedAt = time.Now()
	}
	snapshot := agents
	m.mu.Unlock()

	// Notify outside the lock: ntfy posts can take seconds.
	for _, t := range transitions {
		m.notifyTransition(&t.Agent)
	}
	m.hub.Broadcast(Event{Type: "agents", Agents: snapshot})
	return nil
}

// surfaceDialogs marks an idle agent as blocked when its screen shows a
// dialog, or a setup screen (dialog.DetectSetup: a login, first-run or trust
// screen, which marks it Setup and says which in StatusNote). herdr classifies agents by its own screen rules and reports a
// dialog it does not know as idle: Pi's startup prompt ("Trust project
// folder?"), Claude Code's safeguard stop ("Session paused", when its
// footer or layout changes), any new prompt. The list, the notifications,
// the auto to-do and the coordinator notice would then never surface it,
// and the user finds out only at the terminal. The screen parser (the one
// the handoff guard uses) is the authority; a numbered choice at the bottom
// of the screen that no detector recognises (dialog.LooksLikeChoice) counts
// too, and shows as blocked on a dialog the app cannot read, to be answered
// in the terminal. Only idle (or done) panes are read, and a read that fails
// leaves herdr's status alone.
func (m *Manager) surfaceDialogs(ctx context.Context, agents []herdr.AgentInfo) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range agents {
		a := &agents[i]
		// An agent herdr does not know the state of yet ("unknown": a Claude
		// that never reached its prompt) is read too, for its setup screens.
		if (a.Status != herdr.StatusIdle && a.Status != herdr.StatusDone && a.Status != herdr.StatusUnknown) || a.PaneID == "" || a.Agent == "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			read, err := m.client.ReadPane(rctx, a.PaneID, "visible", 0)
			if err != nil {
				return
			}
			// A login, first-run or trust screen first: the agent never took
			// any work, and the note says what it waits for.
			if su := dialog.DetectSetup(read.Text, a.Agent); su != nil {
				a.Status, a.StatusNote, a.Setup = herdr.StatusBlocked, su.Note(), su.Kind
				return
			}
			if a.Status == herdr.StatusUnknown {
				return
			}
			if d := dialog.Detect(read.Text, a.Agent); d != nil && d.Kind != dialog.KindConfirm {
				a.Status = herdr.StatusBlocked
			} else if d == nil && dialog.LooksLikeChoice(read.Text) {
				a.Status = herdr.StatusBlocked
			}
		}()
	}
	wg.Wait()
}

// verifyBlocked checks herdr's "blocked" against the screen. herdr decides
// from text anywhere in the recent screen (a phrase in command output, a
// footer, a task panel can match a dialog rule) and so can call a busy agent
// blocked while nobody is asked anything: the app then shows "needs you",
// pushes the user and tells the coordinator. "Blocked" must mean a dialog
// waiting for the user, so a blocked agent whose screen shows no dialog the
// parser recognises and an active spinner ("✻ Running… (3m 2s)") is
// reported as working, with a note saying why. A blocked agent with no
// readable screen, or with a dialog, or with neither a dialog nor a
// spinner (a dialog this app may not know) stays blocked: hiding a real
// prompt costs more than showing a false one. Every override is logged
// with the bottom of the screen, so a wrong one can be diagnosed.
func (m *Manager) verifyBlocked(ctx context.Context, agents []herdr.AgentInfo) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i := range agents {
		a := &agents[i]
		if a.Status != herdr.StatusBlocked || a.PaneID == "" || a.Setup != "" {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			read, err := m.client.ReadPane(rctx, a.PaneID, "visible", 0)
			if err != nil {
				return
			}
			if su := dialog.DetectSetup(read.Text, a.Agent); su != nil {
				a.StatusNote, a.Setup = su.Note(), su.Kind // blocked, and on what
				return
			}
			if dialog.Detect(read.Text, a.Agent) != nil {
				return
			}
			act := dialog.DetectActivity(read.Text, a.Agent)
			if act == nil {
				return
			}
			note := "running: " + act.Text
			if act.Note != "" {
				note += " (" + act.Note + ")"
			}
			a.Status, a.StatusNote = herdr.StatusWorking, note
			m.logBlockedOverride(a, read.Text)
		}()
	}
	wg.Wait()
}

// logBlockedOverride records an override once per pane per minute.
func (m *Manager) logBlockedOverride(a *herdr.AgentInfo, screen string) {
	m.mu.Lock()
	if m.overrideLogged == nil {
		m.overrideLogged = map[string]time.Time{}
	}
	last, ok := m.overrideLogged[a.PaneID]
	now := time.Now()
	if ok && now.Sub(last) < time.Minute {
		m.mu.Unlock()
		return
	}
	m.overrideLogged[a.PaneID] = now
	m.mu.Unlock()
	lines := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	if len(lines) > 14 {
		lines = lines[len(lines)-14:]
	}
	log.Printf("status: herdr says %s (%s) is blocked, but its screen shows no dialog and a running spinner (%s); reporting it as working. Bottom of the screen:\n%s",
		a.Name, a.PaneID, a.StatusNote, strings.Join(lines, "\n"))
}

// lastActive prefers the agent's session file mtime, which survives server
// restarts, and falls back to when we first saw the current status.
func lastActive(a *herdr.AgentInfo, since time.Time) *time.Time {
	if s := a.AgentSession; s != nil && s.Kind == "path" && s.Value != "" {
		if fi, err := os.Stat(s.Value); err == nil {
			t := fi.ModTime()
			return &t
		}
	}
	if since.IsZero() {
		return nil
	}
	return &since
}

func timeOrNil(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// applyStatus optimistically patches the cached status for one pane and
// pushes it out without waiting for the debounced refresh.
func (m *Manager) applyStatus(paneID string, status herdr.AgentStatus) {
	m.mu.Lock()
	// Copy-on-write: a snapshot handed out by Agents or a broadcast must
	// not change under its reader.
	agents := append([]herdr.AgentInfo(nil), m.agents...)
	var notify *herdr.AgentInfo
	found := false
	for i := range agents {
		a := &agents[i]
		if a.PaneID != paneID {
			continue
		}
		// An agent on a setup screen stays blocked until the refresh that
		// follows has read its screen: herdr calls most of those screens
		// idle, and idle would say its turn is over.
		if a.Setup != "" && status != herdr.StatusWorking {
			break
		}
		found = true
		a.Status = status
		key := AgentKey(a)
		if _, changed := m.tracker.Update(key, status, time.Now()); changed {
			a.LastActive = lastActive(a, m.tracker.Since(key))
			a.StatusSince = timeOrNil(m.tracker.Since(key))
			copyOfAgent := *a
			notify = &copyOfAgent
		}
		break
	}
	if found {
		m.agents = agents
	}
	m.mu.Unlock()
	if !found {
		return
	}

	// Notify outside the lock: ntfy posts can take seconds.
	if notify != nil {
		m.notifyTransition(notify)
	}
	m.hub.Broadcast(Event{Type: "agents", Agents: agents})
}

func (m *Manager) notifyTransition(a *herdr.AgentInfo) {
	ref := LocalRef(a)
	m.dispatch.Observe(a, ref)
	if !m.dispatch.Wants(a, ref) {
		return // skip resolving the session path for nothing
	}
	m.dispatch.Notify(a, ref, localLatest(a, m.Agents()))
}

// resubscribe rebuilds the subscription set from the current agent list:
// global pane events plus per-pane agent_status_changed for every live pane.
// herdr fixes the subscription set per connection, so a changed pane set
// requires a fresh connection (Stream.Start handles the swap).
func (m *Manager) resubscribe(ctx context.Context) {
	agents, err := m.client.ListAgents(ctx)
	if err != nil {
		log.Printf("resubscribe: list agents: %v", err)
		return
	}
	seen := map[string]bool{}
	subs := herdr.GlobalSubscriptions()
	for _, a := range agents {
		if !seen[a.PaneID] {
			seen[a.PaneID] = true
			subs = append(subs, herdr.StatusSubscription(a.PaneID))
		}
	}
	m.stream.Start(subs)
}

// ListedAt is when the agent list was last read in full (zero: never). A list
// that could not be read, or whose other sources failed, does not move it, so
// an agent missing from an old or partial list is not taken for gone.
func (m *Manager) ListedAt() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listedAt
}

// Agents returns the current cached agent list.
func (m *Manager) Agents() []herdr.AgentInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]herdr.AgentInfo(nil), m.agents...)
}

// Event is a message broadcast to SSE clients.
type Event struct {
	Type   string `json:"type"` // "agents" | "resync" | "changed"
	Reason string `json:"reason,omitempty"`
	// Kind is what a "changed" event says has new data (see changes.go).
	Kind   string            `json:"kind,omitempty"`
	Agents []herdr.AgentInfo `json:"agents,omitempty"`
	// Hosts is the per-host status (this instance first) on "agents"
	// events sent to browsers.
	Hosts []HostStatus `json:"hosts,omitempty"`
	// Version is the serving instance's app version, stamped on "agents"
	// events as they are written to a browser.
	Version string `json:"version,omitempty"`
}

// HostStatus is one host's health as seen by this instance.
type HostStatus struct {
	Name string `json:"name"`
	// Local marks this instance's own herdr; the others are peers.
	Local bool `json:"local,omitempty"`
	// Status is "ok", "connecting" (not reached yet) or "down".
	Status string `json:"status"`
	// Error is the last connection error of a peer that is not ok.
	Error string `json:"error,omitempty"`
	// Class is the hub's diagnosis of a peer that is not ok: dns, tcp,
	// tls or http (empty when it could not be classified). A health
	// probe (/api/whoami) keeps it fresh while the peer is down.
	Class string `json:"class,omitempty"`
	// Since is when the host's status last changed ("down since").
	Since *time.Time `json:"since,omitempty"`
	// Addr is the peer address that last answered, when the peer has
	// more than one configured (a name plus a tailnet IP, say).
	Addr string `json:"addr,omitempty"`
	// LastSeen is when the peer last sent anything (event or ping).
	LastSeen *time.Time `json:"last_seen,omitempty"`
	// Version is the instance's binary version (a peer's, from its
	// X-Comebye-Version header); empty when unknown - a peer too old to
	// send it, or not reached yet.
	Version string `json:"version,omitempty"`
	// VersionMismatch: a peer's known version differs from the hub's.
	// VersionSkew says which way (version.SkewOf): "newer", "older", or
	// "differs" when the two cannot be ordered; "" when they match.
	VersionMismatch bool   `json:"version_mismatch,omitempty"`
	VersionSkew     string `json:"version_skew,omitempty"`
	Agents          int    `json:"agents"`
	// NoAgents marks a host that runs no agents by design (a hub-only
	// hub): the app says "no agents here" instead of an empty count.
	NoAgents bool `json:"no_agents,omitempty"`
	// Role is what a peer said it is for (fleet.RoleHeader): "provisioner"
	// for the peer that creates and stops worker VMs; "" for a host.
	Role string `json:"role,omitempty"`
	// PartOf names the host this one belongs to: a provisioner with no
	// agents is part of its hub, and the app shows it inside the hub's entry
	// instead of as a host of its own. The list still carries it, so a
	// rollout or an API client sees every instance.
	PartOf string `json:"part_of,omitempty"`
	// PartIssues, on the hub's own entry, says what is wrong with the parts
	// folded into it (a provisioner down, or on another version), so the hub
	// entry says so.
	PartIssues []string `json:"part_issues,omitempty"`
	// RepoDamage lists the host's repositories whose object store git reports
	// as damaged (see gitfetch.Health). A peer reports its own; the hub keeps it.
	RepoDamage []RepoDamage `json:"repo_damage,omitempty"`
	// Tmp is how full the host's temporary directory is (/tmp is RAM on
	// many Linux hosts); a peer reports its own and the hub keeps it.
	Tmp *scratch.Usage `json:"tmp,omitempty"`
	// TestRuns are the test suites running on the host now, one per busy slot of a
	// test VM (tools/ci/remote.sh writes them; internal/testruns reads them). A peer
	// reports its own; the hub keeps them, and drops each one when it expires.
	TestRuns TestRuns `json:"test_runs,omitempty"`
	// TestHistory are the host's last finished test runs, newest first (at most
	// 20; the VM keeps 50). A peer reports its own; the hub keeps the last report
	// while the peer is down, so a sleeping test VM's history still shows.
	TestHistory TestRuns `json:"test_history,omitempty"`
}

// TestRuns decodes leniently: a run this version cannot read is left out, and a
// field that is not a list at all is no runs, so a peer of another version never
// costs the hub the rest of its event.
type TestRuns []TestRun

// UnmarshalJSON keeps the runs it can read.
func (t *TestRuns) UnmarshalJSON(b []byte) error {
	*t = nil
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	for _, r := range raw {
		var one TestRun
		if json.Unmarshal(r, &one) == nil {
			*t = append(*t, one)
		}
	}
	return nil
}

// TestRun is one suite running in a slot of a test VM, as tools/ci/remote.sh
// records it on the VM. The record is renewed while the run goes, so one whose
// Expires has passed is a run that died without removing it.
type TestRun struct {
	ID      string    `json:"id"`    // the run's id (also its idle hold's name)
	Slot    int       `json:"slot"`  // 1-based
	Slots   int       `json:"slots"` // how many the VM has
	Suite   string    `json:"suite"` // browser, flakes, prelanding, gotest or go
	Branch  string    `json:"branch,omitempty"`
	Head    string    `json:"head,omitempty"`  // the commit it tests
	Started time.Time `json:"started"`         // when it took its slot
	Agent   string    `json:"agent,omitempty"` // the starting agent's id (host/pane), when it had one
	From    string    `json:"from,omitempty"`  // the host it was started from
	Expires time.Time `json:"expires,omitzero"`
	// A finished run's (HostStatus.TestHistory): when it ended, how long its suite
	// took, its exit status, the node's CPU and NVMe temperatures in whole °C as it
	// started and as it ended (nil: no reading), and whether its host keeps the
	// tail of its output (GET /api/test-runs/{id}/log there).
	Ended     time.Time `json:"ended,omitzero"`
	Secs      int       `json:"secs,omitempty"`
	RC        *int      `json:"rc,omitempty"`
	CPUStart  *int      `json:"cpu_start,omitempty"`
	NVMeStart *int      `json:"nvme_start,omitempty"`
	CPUEnd    *int      `json:"cpu_end,omitempty"`
	NVMeEnd   *int      `json:"nvme_end,omitempty"`
	Log       bool      `json:"log,omitempty"`
}

// RepoDamage is a repository whose object store git reports as damaged: missing
// objects, or a ref that points at one. Nothing repairs it automatically.
type RepoDamage struct {
	Repo   string `json:"repo"` // its name
	Path   string `json:"path"` // the repository's directory on that host
	Reason string `json:"reason"`
	Ref    string `json:"ref,omitempty"` // the broken ref git named, if any
	Hint   string `json:"hint"`          // how to repair it by hand
	// Source is what found it: fetch, git (another git command) or fsck.
	Source string    `json:"source"`
	Since  time.Time `json:"since"`
	// Worktrees are the checkouts that share the store, so the app can mark
	// the agents working in them.
	Worktrees []string `json:"worktrees,omitempty"`
}

// Hub fans out Events to connected SSE clients.
type Hub struct {
	mu      sync.Mutex
	clients map[chan Event]struct{}
}

// NewHub creates an empty hub.
func NewHub() *Hub {
	return &Hub{clients: map[chan Event]struct{}{}}
}

// Subscribe registers a client and returns its channel plus a cancel func.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 16)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.clients[ch]; ok {
			delete(h.clients, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

// Broadcast delivers ev to every client, dropping it for clients that are
// too slow to keep up (the phone client refetches on reconnect).
func (h *Hub) Broadcast(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- ev:
		default:
			// Slow consumer: drop rather than block. If this is the only
			// symptom the client sees, its EventSource reconnect will
			// recover state via the initial agents event.
		}
	}
}
