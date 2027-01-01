// Package server exposes the phone web app: static UI, a small JSON API
// over herdr, and an SSE feed of agent state.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jhjaggars/comebye/internal/archive"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/gitfetch"
	"github.com/jhjaggars/comebye/internal/gpgunlock"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/ledger"
	"github.com/jhjaggars/comebye/internal/outbox"
	"github.com/jhjaggars/comebye/internal/pages"
	"github.com/jhjaggars/comebye/internal/park"
	"github.com/jhjaggars/comebye/internal/passkey"
	"github.com/jhjaggars/comebye/internal/provhub"
	"github.com/jhjaggars/comebye/internal/push"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/signin"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/todo"
	"github.com/jhjaggars/comebye/internal/transcript"
	"github.com/jhjaggars/comebye/internal/tsauth"
	"github.com/jhjaggars/comebye/web"
)

// Config configures the HTTP server.
type Config struct {
	// GPGHost is this host's GPG unlock state; nil means the state
	// directory's files and the user's gpg (tests set it).
	GPGHost *gpgunlock.Host
	// GPGWatch runs this host's GPG watcher in the server (gpgwatch.go): it
	// ends an unlock at its 8 hours and keeps the one "GPG is locked" item.
	// For hosts that use GPG unlock; off, nothing runs.
	GPGWatch bool
	// GPGLifetime shortens the unlock's 8 hours (throwaway checks and
	// tests); zero, or anything longer, is the 8 hours.
	GPGLifetime time.Duration
	// GPGUnitDirs are where the server looks for the old daemon's systemd
	// unit (tests); nil means the systemd user unit directories.
	GPGUnitDirs []string
	// OpencodeDir is where OpenCode sessions are mirrored as files (default
	// under the state directory); see internal/opencode.
	OpencodeDir string
	// GooseDir is where goose sessions are mirrored as files (default under
	// the state directory); see internal/goose.
	GooseDir string
	// Drivers are the drivers of this host's agents besides herdr's (an
	// OpenClaw gateway's sessions; internal/driver). The first that owns an
	// agent drives it; herdr drives the rest.
	Drivers []driver.Driver
	// Stream is this host's streamed claude agents (stream.go): its driver
	// is among Drivers too. Its zero value: none.
	Stream StreamConfig
	// Throwaway is a throwaway hub's root (-throwaway): main refused to
	// start unless everything it uses lies under it, and every clean-up
	// (the scratch prune, a worktree's removal, a chat's or parked
	// scratchpad's deletion) leaves paths outside it alone. It also lets
	// held agents that are not this hub's act as its user (logingate.go,
	// heldCounts). Empty on a real hub.
	Throwaway string

	// Version is the binary's release version (comebye -version); every
	// API response carries it in X-Comebye-Version, so `comebye upgrade`
	// can tell the restarted service runs the binary it installed.
	Version string
	// Archive, when set, receives a final copy of an agent's transcript
	// (and its subagents') just before the agent is removed; ArchiveSources
	// are the session directories it covers. Off when nil.
	Archive        *archive.Archiver
	ArchiveSources []archive.Source
	// ArchiveShip, when set, is the janitor's ship stage: copy session files
	// to the archive, and on the hub build the recall index (archiveship.go).
	ArchiveShip *ArchiveShip
	// Steward, when set, is the janitor's steward stage: the steward's
	// rule-based pass, hourly, acting on its findings (steward.go).
	Steward *StewardPass
	// RecallIndex is the transcript index file the app searches, read-only.
	// Empty, or no such file: the app says there is no index.
	RecallIndex string
	// Addr to listen on. Intended to be loopback only; exposure to phones
	// happens through Tailscale Serve, which provides TLS.
	Addr string
	// AllowLogins, when set, admits requests whose Tailscale-User-Login
	// header (set by Tailscale Serve) matches one of these lowercase logins.
	// Only valid with a loopback Addr, where Serve is the sole client.
	AllowLogins []string
	// InsecureNoAuth lets ListenAndServe run without AllowLogins, serving
	// an unauthenticated API to anyone who reaches it. Off by default.
	InsecureNoAuth bool
	// PublicURL is the https URL this hub is reached at (the Tailscale Serve
	// name, no trailing slash); links to published pages are built from it.
	// Empty: the API gives paths only.
	PublicURL string
	// PagesURL is the https URL of the pages listener (-pages-listen) as the
	// browser reaches it, e.g. https://hub.tailnet.ts.net:8443: the app frames
	// pages from there, and page links are built from it. Empty: pages are
	// served on the app's own origin.
	PagesURL string
	// AllowHosts are extra Host names (lowercase, no port) the server
	// answers to besides localhost, loopback IPs and *.ts.net; any other
	// Host is refused as possible DNS rebinding (see hostAllowed).
	AllowHosts []string
	// ReadLines caps the ?lines= parameter for output reads.
	ReadLines int
	// Push, when set, enables the Web Push subscription endpoints.
	Push *push.Service
	// Presence, when set, records which agent each client is viewing so
	// notifications for it are suppressed.
	Presence *push.Presence
	// Fleet is the merged view of this host and its peers (and runs the
	// broadcasts). When nil, New builds a peerless one named HostName
	// (default "local") that nobody runs, which is enough for tests.
	Fleet *fleet.Fleet
	// HostName names the local host when Fleet is nil.
	HostName string
	// PingInterval is the SSE heartbeat interval (default 15s). Hubs use
	// the pings to tell that a peer is alive.
	PingInterval time.Duration
	// UploadDir is where images sent from the app are stored for agents
	// to read. Empty disables uploads.
	UploadDir string
	// LaunchRoots are the directories (absolute, symlinks allowed) inside
	// which the app may start new agents; ones that do not exist are
	// ignored. Empty turns launching off.
	LaunchRoots []string
	// WorktreeRoot is where workers' worktrees are created, as
	// <root>/<repo>/<branch>, or as WorktreeLayout says (default
	// ~/.worktrees). Checks and removals
	// may touch it besides the launch roots.
	WorktreeRoot string
	// WorktreeLayout is the shape of new workers' worktree paths: "name"
	// (the default) for <root>/<repo>/<branch>, "origin" for
	// <root>/<host>/<owner>/<repo>/<branch> from the checkout's origin.
	// Paths are read back under either shape whatever this says (wtpath).
	WorktreeLayout string
	// ScratchDir is the temporary directory whose leftovers are cleaned up
	// when a session is removed and by the periodic prune (/tmp). Empty
	// turns all of that off.
	ScratchDir string
	// TmpLimit is the most ScratchDir may hold when it is a size-limited
	// volume on a bigger disk (scratch.UsageWithin); 0: its filesystem.
	TmpLimit int64
	// ScratchEvery is how often the prune runs (0: not at all);
	// TmpMaxAge is how old a tmp.* directory must be to be pruned (0: the
	// default of 48h; negative: tmp.* directories are left alone).
	ScratchEvery time.Duration
	TmpMaxAge    time.Duration
	// Signin sets the limits of the host's agent sign-ins (zero: the defaults; tests shorten them).
	Signin signin.Config
	// StateDir holds the handoff ledger (ledger.json), the roles
	// (roles.json) and an optional handoff-template.md. Empty turns handoffs and marks off.
	StateDir string
	// RepoHealth hears about damaged repositories (fetches, other git
	// commands, the daily fsck); nil leaves them unreported.
	RepoHealth *gitfetch.Health
	// NoLedger turns the ledger (and the roles) off even with
	// a state directory: the instance is a peer that is not the hub.
	NoLedger bool
	// Upstream, on a peer, is its hub: the agent role's requests are
	// forwarded there, and the peer keeps no ledger of its own.
	Upstream *fleet.Upstream
	// TestMode is for the browser tests and the dev server (-test-mode): the app polls every
	// TestPollMs instead of every 3 to 20 s, and the to-do list has no per-minute limit.
	// It changes no other behaviour; off by default.
	TestMode bool
	// TestArchiveAfter (with TestMode, the dev harness): the sweep loop's
	// archive clock, in place of days (archived.go).
	TestArchiveAfter time.Duration
	// TestStillNeededAfter (with TestMode, the dev harness and live checks):
	// how long a standing worker may go without a note before the hub asks
	// "Is NAME still needed?", in place of 7 days (stillneeded.go).
	TestStillNeededAfter time.Duration
	// TestParkAfter (with TestMode, live checks): how long an agent is idle
	// before parking is suggested and the hub parks it, in place of a day
	// (parksuggest.go).
	TestParkAfter time.Duration
	// TestSummaryEvery (with TestMode, live checks): the summaries'
	// interval (a third of it the early-growth gap), looked at every second.
	TestSummaryEvery time.Duration
	// TestAgentsReady (with TestMode only, browser checks): every agent kind
	// counts as ready, so a throwaway HOME's signed-out Claude does not
	// refuse a chat (readiness.go). Ignored without TestMode.
	TestAgentsReady bool
	// PasskeyGate lists the actions that need the user's passkey each time
	// (gate.go: push, peer-add, peer-remove, remove); empty gates nothing.
	PasskeyGate []string
	// AutoTodo turns on the to-do items the hub files itself (autotodo.go).
	AutoTodo AutoTodoConfig
	// Release turns on the release and upgrade buttons (release.go).
	Release rollout.ReleaseConfig
	// Provision turns on adding hosts: on a peer, the provisioner role; on a hub,
	// the default provisioner (provision.go).
	Provision provhub.ProvisionConfig
	// AgentToken is the local agent token (see agenttoken); requests that
	// carry it get the agent role. Empty disables the agent role.
	AgentToken string
	// CoordinatorDir is where the "Coordinator" launch preset starts its
	// agent (default the home directory). It need not lie in a launch
	// root; only that preset may use it.
	CoordinatorDir string
	// CoordinatorResetTokens is the context size, in tokens, past which the
	// hub marks the coordinator's in-place reset due (reset.go).
	// 0 turns the automatic reset off. Hub only.
	CoordinatorResetTokens int
	// RelayBlocked, when positive, is how long an agent that has a
	// coordinator must be blocked before the coordinator is told (the
	// blocked relay, blockedrelay.go). Hub only: it needs the ledger.
	RelayBlocked time.Duration
	// QuietAfter, when positive, is how long a working handoff worker may
	// leave its session file untouched before the hub marks it quiet and
	// files one to-do (quiet.go). Hub only.
	QuietAfter time.Duration
	// LoopNudgeAfter and LoopNudgeAgain, when positive, time the loop nudge
	// (loopnudge.go): a worker handed off with --loop that sits idle for the
	// first gets a nudge, the second after the first, and the requester is
	// told the grace (LoopNudgeAfter) after the second. Hub only.
	LoopNudgeAfter, LoopNudgeAgain time.Duration
	// AgentGoneAfter is how long a shepherd's or a plan worker's agent must
	// be missing from its host's list to count as gone (plangone.go); 0 is
	// the default, negative never.
	AgentGoneAfter time.Duration
	// ParkSuggestAfter, when positive, is how long an agent must have been idle
	// before the hub suggests parking it (at least an hour). Suggest only: nothing is parked by itself.
	ParkSuggestAfter time.Duration
	// ParkMode is "auto" (the default: the hub parks an agent idle for a day
	// with a clean worktree and every guard passing), "suggest" (a chip and a
	// review only) or "off".
	ParkMode string
	// LandTurnTimeout is how long a worker may hold its turn in a landing
	// queue before the slot is released and its coordinator told (0: the
	// default, 45 minutes; negative: never). Hub only.
	LandTurnTimeout time.Duration
	// AutoRemove lets the hub remove a worker marked ready to remove, without
	// the user's tap, when every check is clean (see autoremove.go). Hub only.
	AutoRemove bool
	// CoordinatorArgs are extra arguments per agent kind that the
	// Coordinator preset appends to the preset's own (e.g. pi: --auto,
	// a flag only some Pi installs have).
	CoordinatorArgs map[string][]string
	// StatusLineExe is this binary: Claude agents start with --settings
	// whose status line runs `<StatusLineExe> statusline`, the plan-limits
	// tap (#158). Empty: no tap (and with plan limits off).
	StatusLineExe string
	// DefaultKind and AllowedKinds seed the host settings (-default-kind,
	// -allowed-kinds): used where settings.json has no value.
	DefaultKind  string
	AllowedKinds []string
	// AllowCap is the app capability that admits a tagged node through
	// Tailscale Serve (capPeers); WhoIs identifies the callers there.
	AllowCap string
	// WhoIs identifies a connection's tailnet node (tailscaled's WhoIs).
	WhoIs tsauth.Resolver
	// SelfRegister lets a tagged node announce itself as a peer.
	SelfRegister bool
	// HubOnly: this hub hosts no agents (no herdr); /healthz says so.
	HubOnly bool
	// Usage configures token counting (usage.go).
	Usage UsageConfig
	// Summary is the homelab endpoint of the activity summaries
	// (summaries.go): the hub's environment's, never its settings'.
	Summary SummaryConfig
	// LockErr, when set, is the single-hub lock's health (hublock.Lock.Err);
	// /readyz fails while it returns an error.
	LockErr func() error
}

// Server is the phone app HTTP server.
type Server struct {
	// ro is the release side: release items, upgrades, the deploy and the
	// rolling rollout (service.go).
	ro *rollout.Service

	// bg counts the queued-prompt senders that run in the background, so a test can wait for them before its
	// state directory is removed (waitBackground).
	bg     sync.WaitGroup
	cfg    Config
	recall *archive.Reader
	// viewerKey signs the viewer value of /api/version (viewer.go).
	viewerKey []byte
	// sw is the hub's state for slice waits: the versions it ran, the notices (slicewaits.go).
	sw sliceWaits
	// client is herdr's, for the screen-bound work that still calls it
	// directly (restart, park, reset, model switch, goose: herdrcalls_test.go
	// lists those calls); everything else goes through drivers.
	client *herdr.Client
	// drivers drive the agents: list, start, prompt, answer, interrupt,
	// read and stop (internal/driver).
	drivers *driver.Set
	// goose is the watch over goose panes (goose.go).
	goose   gooseWatch
	manager *state.Manager
	fleet   *fleet.Fleet
	mux     *http.ServeMux
	// version is this build's app version (a hash of the embedded web
	// assets). Pages compare it to the one they loaded with and reload
	// after a deploy.
	version string
	// streams counts open /api/events streams (see maxStreams).
	streams atomic.Int32
	// panels holds the side-panel change watchers (panelwatch.go).
	panels panelHub
	// bgAgents caches each idle agent's background tasks (bgagents.go).
	bgAgents bgAgents
	// crons caches each session's in-session cron (holds.go); cronRead
	// replaces the read in tests.
	crons    cronCache
	cronRead func(a herdr.AgentInfo) bool
	// quiet follows working workers that stopped writing (quiet.go).
	quiet *quietMon
	loops *loopMon
	// counts is the hub's counting for plans with a slice table (plancounts.go).
	counts planCounts
	// twatch follows the session files open apps read (transcriptwatch.go).
	twatch transcriptWatch
	// parkSug suggests parking long-idle agents (parksuggest.go); nil when off.
	parkSug *parkSuggest
	// peerAgents replaces the fleet's agent list for peerBackground (tests).
	peerAgents func() []herdr.AgentInfo
	// health tests that the state directory is writable (nil without one);
	// shuttingDown fails /readyz.
	health       *healthProbe
	shuttingDown atomic.Bool
	// findExec reports whether an executable is installed (default
	// installed; tests replace it).
	findExec func(name string) bool
	// kindReady, when set (tests), answers readyOf instead of probing the
	// host's agents (readiness.go).
	kindReady func(ctx context.Context, kind string) agentReady
	// agentReadyPoll and agentReadyWait pace waitForNamedAgent, the wait
	// for a launched agent to become an active named agent (tests shrink
	// them).
	agentReadyPoll time.Duration
	agentReadyWait time.Duration
	// briefWait, briefTries and briefBackoff pace deliverPrompt, the
	// verified delivery of a first prompt (tests shrink them).
	briefWait    time.Duration
	briefTries   int
	briefBackoff time.Duration
	// landTurn is the landing queue's turn timeout (0: never).
	landTurn time.Duration
	// noticeArriveWait: see notice.go.
	noticeArriveWait time.Duration
	// askPoll and askWait pace asking a marked session whether it is safe
	// to remove (tests shrink them); latest, when set, replaces latestOf.
	askPoll time.Duration
	askWait time.Duration
	// cleanupWait bounds a \"Let it clean up\" (tests shorten it).
	cleanupWait time.Duration
	// asking counts the asks under way (they run git checks in the
	// session's worktree), so tests can wait for them before cleaning up.
	asking sync.WaitGroup
	// probes caches the removals review's re-checks (see askcheck.go);
	// probeTTL is how long one lives (tests shrink it).
	probes *probeCache
	// signin holds this host's agent sign-ins, in memory only (signin.go).
	signin   *signin.Manager
	probeTTL time.Duration
	// reaskGap, reaskCap and reaskMax pace the hub's automatic re-asks
	// (tests change them); reaskEvery is how often the janitor's reask stage looks.
	reaskGap, reaskCap time.Duration
	openGap            time.Duration
	reaskMax           int
	reaskEvery         time.Duration
	// releasing counts the releaseQueued passes started by queueing a step,
	// so tests can wait for them before asserting or cleaning up.
	releasing sync.WaitGroup
	// shepherdMu holds a plan's shepherd handoff from acting until the plan
	// names it: startShepherd queues the handoff and records it on the plan
	// under it, and shepherdStarted and shepherdFailed take it before they
	// look the plan up (shepherd.go).
	shepherdMu sync.Mutex
	gone       goneWatch // missing shepherds and workers (plangone.go)
	latest     func(ctx context.Context, host, pane string) *transcript.Latest
	// input replaces inputOf in tests; unmark is the auto-unmark's state
	// (unmark.go).
	input  func(ctx context.Context, a herdr.AgentInfo) *transcript.Input
	unmark *unmarkState
	// planPush tells the user a plan settled (the dispatcher's NotifyPlan;
	// tests replace it).
	planPush func(id, title, body string)
	// approvalPush tells the user a new approval item waits (the dispatcher's
	// NotifyApproval): once per item, never for a renewed request.
	approvalPush func(id, title, body string)
	// ledger records handoffs and marks (nil without a state directory,
	// and on a peer that is not the hub).
	ledger *ledger.Store
	// roles live next to the ledger (nil when it is).
	pq    *promptQueue
	todos *todo.TodoStore
	// passkeys, approvals and reg are the hub's passkey list, its pending
	// approvals and the open registrations (passkeys.go, approvals.go).
	passkeys   *passkey.Store
	gpg        *gpgunlock.Host // this host's GPG unlock state (gpg.go)
	gpgMu      sync.Mutex
	gpgWake    chan struct{} // wakes the GPG watcher; nil while it is off (gpgwatch.go)
	gpgActive  atomic.Bool   // some agent of this host is active, for the GPG watcher
	approvals  *todo.ApprovalStore
	reg        regState
	events     *eventStore   // what the hub handled itself (events.go)
	shadowN    *shadowCounts // the shadow's comparisons, counted (shadowcount.go)
	typed      *typedStore   // what the hub typed into panes that is not the user's (typed.go)
	outbox     *outbox.Box   // one record per notice: was it sent? (outbox.go)
	autoRemove bool
	sweeps     *sweepLoop // the scheduled sweep's state (sweeploop.go)
	auto       *autoTodo
	relay      *blockedRelay

	// issues are the passes over plans' tracking issues (planissue.go).
	issues planIssueSyncer

	// messages are the messages this host's streamed agents were sent, kept
	// until each is echoed; msgStarting the first ones of agents being
	// started; ackWait how long a background sender waits (ack.go).
	messages    *outbox.Box
	msgStarting sync.Map
	ackWait     time.Duration

	// ph is the provisioning side: the provisioner's jobs and hosts, the
	// hub's view of them (provhub.Service).
	ph             *provhub.Service
	wake           *wakeBook           // on a hub: stopped workers it is starting (wake.json)
	pushless       pushlessState       // on a hub: fetches from push-less hosts under way
	peerStatusHook func(string) string // tests: what a peer's status is
	pages          *pages.PageStore
	chats          *chatStore  // Page -> its chat helper (chat.go)
	chatTokens     *chatTokens // the chat helpers started here (chattoken.go)
	chatRate       chatLimiter
	imageRate      pages.ImageLimiter // POST /api/pages/{id}/images (pages/pageimage.go)
	commentLim     pages.CommentLimiter
	cmtOnce        sync.Once
	pageCmts       *pages.CommentStore
	resets         *resetStore
	// resetPoll and resetWait pace a reset's wait for the new session
	// (tests shrink them).
	resetPoll, resetWait time.Duration
	// restart is the in-place restart's state (restart.go); restartPoll and
	// restartWait pace its wait for the old process to end (tests shrink them).
	restart                  restartState
	onMove                   movingPanes   // pane id -> moving: the agents between herdr and the stream (moving.go)
	forwarding               sync.Map      // messages.json key -> true while it is typed into a pane (ack.go)
	starting                 sync.Map      // park record id -> true while this process starts its agent (moveleft.go)
	startLost                time.Duration // how long an agent a stopped comebye was starting in herdr is looked for
	cutAsk                   cutAsk        // whether claude is signed in (cutnote.go)
	moves                    *agentMoves   // the agents' moves between herdr and the stream that were followed (agentmoved.go)
	waits                    restartWaits  // restarts that wait for a streamed agent (restartwait.go)
	restartPoll, restartWait time.Duration
	roles                    *roleStore
	// labels are the sides of projects, hosts and models (labels.go): the
	// hub only; nil elsewhere.
	labels *labelStore
	// repoCache keeps each peer's repository origins a minute (origin.go).
	repoCache repoOriginCache
	// connPane finds the herdr panes of the process at the other end of a
	// request (logingate.go); nil is procConnPane (tests replace it).
	connPane func(r *http.Request) ([]string, int)
	// askers: the coordinator that last prompted an agent that is not its
	// handoff (route.go).
	askers *askerStore
	// kinds remembers the agent kinds that worked on this host (nil
	// without a state directory).
	kinds *kindStore
	// unrec saves the raw screen of a blocked agent whose dialog is not recognised.
	unrec *unrecCapture
	// pins: the documents agents declared (comebye show), see panelpin.go.
	pins *pinStore
	// settings is this host's settings.json (see settings.go); nil without a state directory.
	settings *settingsStore
	// capSeen caches peers' per-repository worker caps (cap.go).
	capMu   sync.Mutex
	capSeen map[string]capCacheEntry
	// parks is the park record store (parked.json); see park.go. Opened on first use.
	parkOnce sync.Once
	parks    *park.Store
	parkErr  error
	// pcache is the hub's view of every host's park records (parkhub.go).
	pcache parkCache
	// seen is the user's record of done agents they have looked at (seen.go).
	seenOnce sync.Once
	seen     *seenStore
	// switchGap is the pause between the slash commands of one model
	// switch (tests shrink it).
	switchGap time.Duration
	// models caches each kind's model list; listModels, when set,
	// replaces the discovery (tests).
	models     modelCache
	listModels func(ctx context.Context, kind string) *modelCatalog
	coord      coord
	// typing holds messages for panes whose user is typing (typing.go).
	typing *typingTracker
	// watch is the agent-watch pass (watch.go).
	watch *watcher
	// stream, streamHolds and streamAcct are streamed agents' preparation,
	// idle holds and account (stream.go).
	stream      streamSetup
	streamHolds streamHolds
	streamAcct  streamAccount
	// streamList, when set, replaces the driver's list in syncStreamHolds (tests).
	streamList func(context.Context) ([]herdr.AgentInfo, error)
	// janitor runs the clean-up stages (janitor.go); ship is its archive
	// stage, nil where no archive is set up (archiveship.go).
	janitor *janitor
	ship    *shipper
	// steward is the janitor's steward stage, nil unless -steward is set
	// (steward.go).
	steward *stewarder
	// usage counts tokens (usage.go); nil when off.
	usage *usageState
	// summaries is the hub's activity-summary loop and its store
	// (summaries.go); nil on a host that is not the hub.
	summaries *summarizer
}

// maxStreams caps concurrent SSE clients. A phone holds one or two and a
// hub one per peer; each stream costs a goroutine and a hub subscription.
const maxStreams = 64

// New builds the server. manager is the local host's state manager.
func New(cfg Config, client *herdr.Client, manager *state.Manager) *Server {
	if cfg.RepoHealth != nil {
		originFetcher.Health = cfg.RepoHealth
		gitHealth = cfg.RepoHealth
	}
	f := cfg.Fleet
	if f == nil {
		name := cfg.HostName
		if name == "" {
			name = "local"
		}
		f = fleet.New(manager, name, nil, fleet.Options{Version: cfg.Version})
	}
	if cfg.PingInterval <= 0 {
		cfg.PingInterval = 15 * time.Second
	}
	s := &Server{cfg: cfg, recall: archive.NewReader(cfg.RecallIndex), client: client, drivers: driver.NewSet(driver.NewHerdr(client), cfg.Drivers...), manager: manager, fleet: f, mux: http.NewServeMux(),
		agentReadyPoll: 200 * time.Millisecond, agentReadyWait: launchStartTimeout, switchGap: 700 * time.Millisecond, resetPoll: 500 * time.Millisecond, resetWait: 30 * time.Second,
		restartPoll: 250 * time.Millisecond, restartWait: restartExitWait, startLost: launchStartTimeout + 30*time.Second,
		briefWait: 20 * time.Second, briefTries: 3, briefBackoff: 3 * time.Second, askPoll: askPoll, askWait: askWait, cleanupWait: cleanupWait,
		signin: signin.NewManager(cfg.Signin),
		probes: newProbeCache(), probeTTL: probeTTL, reaskGap: reaskGap, openGap: openGap, reaskCap: reaskCap, reaskMax: reaskMax, reaskEvery: reaskEvery}
	switch {
	case cfg.LandTurnTimeout == 0:
		s.landTurn = DefaultLandTurnTimeout
	case cfg.LandTurnTimeout > 0:
		s.landTurn = cfg.LandTurnTimeout
	}
	s.typing = newTypingTracker()
	s.unmark = newUnmarkState()
	s.watch = newWatcher(s)
	s.initParkMode(cfg.ParkSuggestAfter, cfg.ParkMode)
	s.ro = &rollout.Service{Hub: serverHub{s}, Rel: rollout.NewRelState()}
	s.viewerKey = openViewerKey(cfg.StateDir)
	s.ph = provhub.NewService(provServerHub{s}, cfg.StateDir, cfg.Provision.Tool != nil, cfg.TestMode)
	s.wake = openWakeBook(cfg.StateDir)
	switch rc := &s.cfg.Release; {
	case rc.Host != "" && rc.Tool != nil:
		log.Printf("release: both a local release tool and -release-host %s are set: tagging is off", rc.Host)
		rc.Host, rc.Tool = "", nil
	case rc.Host != "":
		rc.Tool = &rollout.RemoteTool{S: s.ro, Host: rc.Host}
	}
	if cfg.StateDir != "" {
		s.health = &healthProbe{dir: cfg.StateDir, now: time.Now}
	}
	s.coord = coord{checks: map[string]cachedChecks{}, checking: map[string]bool{}, reporting: map[string]time.Time{}, starting: map[string]bool{}, started: map[string]time.Time{}, quiet: map[string]time.Time{}, calling: map[string]time.Time{}, landSched: map[string]landSched{}, bg: map[string]bgCache{}}
	s.ackWait = ackWait
	if cfg.StateDir != "" {
		s.messages = outbox.Open(messagesPath(cfg.StateDir))
		if cfg.Stream.Driver != nil {
			s.waits.open(restartsPath(cfg.StateDir), func(id string, w *herdr.RestartWait) { s.streamerOf(id).SetWaiting(id, w) })
		}
		s.kinds = openKinds(kindsPath(cfg.StateDir))
		s.unrec = newUnrecCapture(cfg.StateDir, s.fleet.LocalName())
		s.settings = openSettings(settingsPath(cfg.StateDir))
		s.moves = openAgentMoves(agentMovesPath(cfg.StateDir))
		s.pins = openPins(pinsPath(cfg.StateDir))
	} else {
		s.moves = openAgentMoves("")
		s.pins = &pinStore{data: map[string]docPin{}}
	}
	if cfg.StateDir != "" && !cfg.NoLedger && cfg.Upstream == nil {
		l, err := openLedger(cfg.StateDir)
		if err != nil {
			log.Printf("handoff ledger disabled: %v", err)
		} else {
			s.ledger = l
			s.sw.runs = openHubRuns(hubRunsPath(cfg.StateDir), cfg.Version, time.Now())
			s.ro.OpenRollout(filepath.Join(cfg.StateDir, "release", "rollout.json"), TestPollMs*time.Millisecond)
			s.events = openEvents(eventsPath(cfg.StateDir))
			s.shadowN = openShadowCounts(shadowCountsPath(cfg.StateDir))
			s.outbox = outbox.Open(outboxPath(cfg.StateDir))
			importSent(cfg.StateDir, s.outbox)
			s.typed = openTyped(typedPath(cfg.StateDir))
			s.autoRemove = cfg.AutoRemove
			s.sweeps = openSweepLoop(filepath.Join(cfg.StateDir, "sweeploop.json"), cfg.TestMode)
			if cfg.TestMode && cfg.TestArchiveAfter > 0 {
				s.sweeps.archiveAge, s.sweeps.recheck = cfg.TestArchiveAfter, 2*time.Second
			}
			if s.resets, err = openResets(filepath.Join(cfg.StateDir, "coordinator-reset.json")); err != nil {
				log.Printf("coordinator reset: %v (starting with none)", err)
				s.resets = &resetStore{path: filepath.Join(cfg.StateDir, "coordinator-reset.json"), busy: map[string]bool{}}
			}
			if s.roles, err = openRoles(filepath.Join(cfg.StateDir, "roles.json")); err != nil {
				log.Printf("roles: %v (starting with none; agents are read-only while labels exist, until a role is saved)", err)
				s.roles = &roleStore{path: filepath.Join(cfg.StateDir, "roles.json"), data: map[string]Role{}, broken: true}
			}
			s.labels = openLabels(cfg.StateDir)
			s.roles.needAll = func() bool { return s.labels.get() != nil }
			s.roles.fits = func(sc *Scope) bool { return mainFits(s.labels.get(), sc) }
			if s.askers, err = openAskers(askersPath(cfg.StateDir)); err != nil {
				log.Printf("askers: %v (starting with none)", err)
				s.askers = &askerStore{data: map[string]Asker{}}
			}
			if s.pq, err = openPromptQueue(queuePath(cfg.StateDir)); err != nil {
				log.Printf("prompt queue: %v (starting empty)", err)
				s.pq = newPromptQueue("") // in memory: never overwrite the unreadable file
			}
			if s.todos, err = todo.OpenTodoStore(todo.TodoPath(cfg.StateDir)); err != nil {
				log.Printf("to-do list: %v (starting empty)", err)
				s.todos = todo.NewTodoStore("") // in memory: never overwrite the unreadable file
			}
			if cfg.TestMode {
				s.todos.RateMax = -1
			}
			s.reg.chals = map[string]regChal{}
			if s.passkeys, err = passkey.Open(passkey.Path(cfg.StateDir)); err != nil {
				log.Printf("passkeys: %v (passkeys are off)", err)
				s.passkeys = nil // never overwrite the unreadable file
			}
			if s.approvals, err = todo.OpenApprovals(todo.ApprovalsPath(cfg.StateDir)); err != nil {
				log.Printf("approvals: %v (starting empty)", err)
				s.approvals = &todo.ApprovalStore{Now: time.Now} // in memory
			}
			s.initAutoTodo(cfg.AutoTodo)
			s.initBlockedRelay(cfg.RelayBlocked)
			s.initQuiet(cfg.QuietAfter)
			s.initLoopNudge(cfg.LoopNudgeAfter, cfg.LoopNudgeAgain)
			s.gone.after = cfg.AgentGoneAfter
			if s.gone.after == 0 {
				s.gone.after = DefaultAgentGoneAfter
			}
			if s.pages, err = pages.OpenPageStore(filepath.Join(cfg.StateDir, "pages")); err != nil {
				log.Printf("pages: %v (published pages are off)", err)
				s.pages = nil // never overwrite the unreadable index
			} else if cfg.TestMode {
				s.pages.NoRate = true // the browser tests publish many pages a minute from one CLI
			}
			if s.chats, err = openChats(filepath.Join(cfg.StateDir, "chats.json")); err != nil {
				log.Printf("chats: %v (starting empty)", err)
				s.chats = &chatStore{path: filepath.Join(cfg.StateDir, "chats.json"), data: map[string]ChatRec{}}
			}
			s.endStaleAsks()
			s.trackInstances()
			s.ro.RecoverTagging()
		}
	}
	s.initUsage()
	s.initSummaries(cfg)
	if cfg.StateDir != "" {
		p := filepath.Join(cfg.StateDir, "chat-tokens.json")
		var terr error
		if s.chatTokens, terr = openChatTokens(p); terr != nil {
			log.Printf("chat tokens: %v (starting empty: earlier chat helpers here lose their access)", terr)
			s.chatTokens = &chatTokens{path: p, data: map[string]chatGrant{}}
		}
	}
	if manager != nil {
		manager.Dispatcher().Quiet = s.quietAgent
		s.planPush = manager.Dispatcher().NotifyPlan
		s.approvalPush = manager.Dispatcher().NotifyApproval
		s.ro.RolloutPush = manager.Dispatcher().NotifyRollout
	}
	s.ship = newShipper(s, cfg.ArchiveShip)
	s.steward = newStewarder(s, cfg.Steward)
	s.janitor = newJanitor(s)
	s.ro.RelCache.Ttl = rollout.RelHostsTTL
	if cfg.TestMode {
		s.ro.RelCache.Ttl = TestPollMs * time.Millisecond / 2 // under the loop's tick, as relHostsTTL is under 5 s
	}
	s.ro.RelLoop = rollout.NewReleaseLoop(s.ro)
	s.wireChanged()
	s.routes()
	if client != nil {
		// A prompt typed into a goose pane marks it working at once (goose.go).
		client.OnReportedInput = s.noteGooseInput
	}
	if manager != nil {
		manager.SetAnnotate(func(agents []herdr.AgentInfo) {
			s.annotateGoose(agents)
			annotateOrigins(agents)
		})
	}
	return s
}

func (s *Server) routes() {
	static, err := newStaticHandler(web.FS)
	if err != nil {
		log.Fatalf("static assets: %v", err)
	}
	s.version = static.version
	static.csp = appCSP(s.pagesOrigin())
	app := static.ServeHTTP
	if dir := os.Getenv("COMEBYE_DEV_WEB_DIR"); dir != "" {
		log.Printf("serving the app from %s (COMEBYE_DEV_WEB_DIR; edits show on reload)", dir)
		app = diskStatic{dir, appCSP(s.pagesOrigin())}.ServeHTTP
	}
	for _, rt := range s.routeTable(app) {
		s.mux.HandleFunc(rt.pattern, s.guarded(rt))
	}
}

// routeTable is every route of the main listener, with who may call it
// (routetable.go). app serves the app's files at GET /.
func (s *Server) routeTable(app http.HandlerFunc) []route {
	t := []route{{"GET /", app}}
	// Routes the agent role may use are agentOK (forwarded to the hub on a
	// peer with -hub), workerOK (the same, and open to a tagged node) or
	// agentLocal; every userOnly route is the user's alone (see agentauth.go).
	t = append(t, s.recallRouteTable()...)
	t = append(t, s.recallQueryRouteTable()...)
	t = append(t, s.usageRouteTable()...)
	t = append(t, []route{
		{"GET /api/version", s.handleVersion},
		{"GET /api/hub/versions", s.handleHubVersions},
		{"GET /api/test-mode", s.handleTestMode},
		{"POST /api/test/seed", s.handleTestSeed},
		{"POST /api/test/tell", s.handleTestTell},
		{"POST /api/test/todo", s.handleTestTodo},
		{"GET /api/stt", s.handleSTT},
		{"GET /stt/{version}/{path...}", s.serveSTT},
		{"GET /api/whoami", s.handleWhoami},
		{"GET /api/playbook", s.handlePlaybook},
		{"GET /api/agents", s.handleAgents},
		{"GET /api/agents/{target}/output", s.readGuard(s.sideGuard(s.handleOutput))},
		{"GET /api/agents/{target}/transcript", s.readGuard(s.sideGuard(s.handleTranscript))},
		{"GET /api/agents/{target}/subagents/{sub}/transcript", s.readGuard(s.sideGuard(s.handleSubagentTranscript))},
		{"POST /api/agents/{target}/prompt", s.unmarkOnUserChat(s.selfGuard(s.promptGuard(s.sideGuard(s.labelAgentPrompt(s.noteAsker(s.handlePrompt))))))},
		{"POST /api/agents/{target}/model", s.selfGuard(s.sideGuard(s.handleSwitchModel))},
		{"POST /api/hosts/{host}/agents/{target}/model", s.selfGuard(s.sideGuard(s.handleSwitchModel))},
		// The coordinator's context reset, on the agent's host: the hub's own
		// calls (the user's identity), never an agent's.
		{"GET /api/agents/{target}/context", s.handleContext},
		{"POST /api/agents/{target}/reset", s.handleResetAgent},
		{"POST /api/agents/{target}/noticeseen", s.handleNoticeSeen},
		{"POST /api/agents/{target}/keys", s.handleKeys},
		{"POST /api/agents/{target}/seen", s.handleSeen},
		{"POST /api/hosts/{host}/agents/{target}/seen", s.handleSeen},
		{"GET /api/agents/{target}/dialog", s.handleDialog},
		{"GET /api/agents/{target}/activity", s.handleActivity},
		{"POST /api/agents/{target}/answer", s.handleAnswer},
		{"POST /api/agents/{target}/image", s.handleImage},
		// Host-qualified routes: the local host is served directly, a peer's
		// agents are proxied to that peer (hub only).
		{"GET /api/hosts", s.handleHosts},
		{"GET /api/peers", s.handlePeers},
		{"POST /api/peers", s.handleAddPeer},
		{"DELETE /api/peers/{name}", s.handleRemovePeer},
		{"PUT /api/peers/{name}/instance", s.handleSetInstance},
		// Self-registration: answered only to a tagged node (capPeers).
		{"POST /api/peers/announce", s.handleAnnounce},
		{"GET /api/hosts/{host}/agents/{target}/output", s.readGuard(s.sideGuard(s.onHost("output", s.handleOutput)))},
		{"GET /api/hosts/{host}/agents/{target}/transcript", s.readGuard(s.sideGuard(s.onHost("transcript", s.handleTranscript)))},
		{"GET /api/hosts/{host}/agents/{target}/subagents/{sub}/transcript", s.readGuard(s.sideGuard(s.onHost("subagent-transcript", s.handleSubagentTranscript)))},
		{"POST /api/hosts/{host}/agents/{target}/prompt", s.unmarkOnUserChat(s.selfGuard(s.promptGuard(s.sideGuard(s.labelAgentPrompt(s.noteAsker(s.typedForPeer(s.onHost("prompt", s.handlePrompt))))))))},
		{"POST /api/hosts/{host}/agents/{target}/keys", s.onHost("keys", s.handleKeys)},
		{"GET /api/hosts/{host}/agents/{target}/dialog", s.onHost("dialog", s.handleDialog)},
		{"GET /api/hosts/{host}/agents/{target}/activity", s.onHost("activity", s.handleActivity)},
		{"POST /api/hosts/{host}/agents/{target}/answer", s.handleHostAnswer(s.onHost("answer", s.handleAnswer))},
		{"POST /api/hosts/{host}/agents/{target}/image", s.onHost("image", s.handleImage)},
		{"GET /api/launch/options", s.handleLaunchOptions},
		{"GET /api/launch/dirs", s.handleLaunchDirs},
		{"GET /api/models", s.handleModels},
		// Host settings: read by the user, a coordinator (any host) and a tagged
		// node (its own host); written by the user alone.
		{"GET /api/settings", s.settingsGuard(s.handleGetSettings)},
		{"GET /api/summaries", s.handleSummaries},
		{"GET /api/summaries/preview", s.handleSummaryPreview},
		{"PUT /api/settings", s.userGated("a host's settings", s.handlePutSettings)},
		{"GET /api/hosts/{host}/settings", s.settingsGuard(s.onHostLaunch("settings", s.handleGetSettings))},
		{"PUT /api/hosts/{host}/settings", s.userGated("a host's settings", s.onHostLaunch("settings-set", s.handlePutSettings))},
		{"GET /api/hosts/{host}/models", s.onHostLaunch("models", s.handleModels)},
		{"POST /api/launch", s.handleLocalLaunch},
		{"GET /api/hosts/{host}/launch/options", s.onHostLaunch("launch-options", s.handleLaunchOptions)},
		{"GET /api/hosts/{host}/launch/dirs", s.onHostLaunch("launch-dirs", s.handleLaunchDirs)},
		{"POST /api/hosts/{host}/launch", s.handleHostLaunch},
		// The side panels (see panel.go): the user reads any agent's, an agent its
		// own; the hub reads a peer's through fleet.CallHost (/api/panel/*).
		{"GET /api/agents/{target}/diff", s.sideGuard(s.handlePanelDiff)},
		{"GET /api/agents/{target}/file", s.sideGuard(s.handlePanelFile)},
		{"GET /api/hosts/{host}/agents/{target}/diff", s.sideGuard(s.handlePanelDiff)},
		{"GET /api/hosts/{host}/agents/{target}/file", s.sideGuard(s.handlePanelFile)},
		{"GET /api/agents/{target}/panel/events", s.sideGuard(s.handlePanelEvents)},
		{"GET /api/hosts/{host}/agents/{target}/panel/events", s.sideGuard(s.handlePanelEvents)},
		{"POST /api/show", s.handleShow},
		{"GET /api/panel/diff", s.handlePanelHost("diff")},
		{"GET /api/panel/file", s.handlePanelHost("file")},
		// Workers, on this host: the hub calls a peer's through fleet.CallHost.
		{"GET /api/repos", s.handleRepos},
		{"GET /api/checks", s.handleChecks},
		{"GET /api/probe", s.handleProbe},
		{"POST /api/worker", s.handleWorker},
		{"POST /api/remove", s.handleRemove},
		{"POST /api/stale-branch", s.handleStaleBranch},
		// Push approvals (pushgate.go): a worker asks, the user's passkey
		// approves, the worktree's host pushes once.
		{"POST /api/push", s.handlePush},
		{"POST /api/push/preview", s.handlePushPreview},
		{"POST /api/push/run", s.handlePushRun},
		{"POST /api/scratch", s.handleScratch},
		// Park and resume (park.go): the user's alone. The host writes the record.
		{"POST /api/park", s.handlePark},
		{"POST /api/build-sweep", s.handleBuildSweep},
		{"POST /api/buildout/clear", s.handleBuildoutClear},
		{"POST /api/hosts/{host}/build-sweep", s.onHostLaunch("build-sweep", s.handleBuildSweep)},
		{"POST /api/resume", s.handleResume},
		{"GET /api/parked", s.handleParked},
		{"POST /api/hosts/{host}/park", s.onHostLaunch("park", s.handlePark)},
		{"POST /api/hosts/{host}/resume", s.onHostLaunch("resume", s.handleResume)},
		// Restart in place (restart.go): the user's alone.
		// Sign an agent in on this host (signin.go): the user's alone. Local host only for now.
		// A peer's sign-in is relayed by the hub (fleet.ProxyHost, no state kept);
		// the peer serves it on the host-less routes.
		{"POST /api/signin", s.handleSigninStart},
		{"GET /api/signin/{id}", s.handleSigninGet},
		{"POST /api/signin/{id}/code", s.handleSigninCode},
		{"DELETE /api/signin/{id}", s.handleSigninCancel},
		{"POST /api/hosts/{host}/signin", s.onHostLaunch("signin-start", s.handleSigninStart)},
		{"GET /api/hosts/{host}/signin/{id}", s.onHostLaunch("signin-get", s.handleSigninGet)},
		{"POST /api/hosts/{host}/signin/{id}/code", s.onHostLaunch("signin-code", s.handleSigninCode)},
		{"DELETE /api/hosts/{host}/signin/{id}", s.onHostLaunch("signin-cancel", s.handleSigninCancel)},
		{"POST /api/restart", s.handleRestart},
		{"POST /api/hosts/{host}/restart", s.onHostLaunch("restart", s.handleRestart)},
		// Bulk: the hub restarts a host's eligible agents of one kind one by one
		// (restartbulk.go); coordinators are skipped.
		{"POST /api/restart/bulk", s.handleRestartBulk},
		{"POST /api/hosts/{host}/restart/bulk", s.handleRestartBulk},
		{"POST /api/park/mark", s.handleParkMark},
		{"POST /api/park/pin", s.handleParkPin},
		{"POST /api/hosts/{host}/park/pin", s.onHostLaunch("park-pin", s.handleParkPin)},
		{"GET /api/parked/all", s.handleParkedAll},
		{"GET /api/hosts/{host}/parked", s.parkedOnHost(s.onHostLaunch("parked", s.handleParked))},
		{"GET /api/hosts/{host}/repos", s.onHostLaunch("repos", s.handleRepos)},
		{"GET /api/hosts/{host}/checks", s.onHostLaunch("checks", s.handleChecks)},
		// A finished test run's log on a test VM (testrunlog.go): the user's, like the reads above.
		{"GET /api/test-runs/{id}/log", s.handleTestRunLog},
		{"GET /api/hosts/{host}/test-runs/{id}/log", s.onHostLaunch("test-run-log", s.handleTestRunLog)},
		// The handoff ledger (hub side).
		{"GET /api/ledger", s.handleLedger},
		// Archived sessions (archived.go): any reader lists them; archiving and
		// restoring are the user's or a coordinator's.
		{"GET /api/archived", s.handleArchived},
		{"POST /api/archived", s.handleArchiveAdd},
		{"POST /api/archived/restore", s.handleArchiveRestore},
		{"GET /api/inspect", s.handleInspect},
		{"GET /api/ledger/{id}/hubcheck", s.handleHubCheck},
		{"POST /api/handoffs", s.handleHandoff},
		{"POST /api/handoffs/{id}/release", s.handleReleaseHandoff},
		{"POST /api/handoffs/{id}/cancel", s.handleCancelHandoff},
		{"POST /api/handoffs/{id}/hold", s.handleHoldHandoff},
		{"POST /api/handoffs/{id}/loop", s.handleSetLoop},
		{"POST /api/handoffs/{id}/standing", s.handleSetStanding},
		{"POST /api/report", s.handleReport},
		{"POST /api/landings", s.handleLanding},
		{"POST /api/landings/ready", s.handleLandReady},
		// comebye upgrade asks first: the user's alone, or a run this server
		// started (deploygate.go). Answered here, never forwarded.
		{"POST /api/upgrade/permit", s.handleUpgradePermit},
		// comebye gpg lock, reset and remove-passkey ask first: the user's alone.
		{"POST /api/gpg/permit", s.handleGPGPermit},
		{"GET /api/landings/queue", s.handleLandQueue},
		{"POST /api/landings/queue", s.handleLandQueueEdit},
		{"POST /api/plans", s.handleCreatePlan},
		{"GET /api/plans", s.handleListPlans},
		{"GET /api/plans/{id}", s.handleGetPlan},
		{"POST /api/plans/{id}/size", s.handlePlanSize},
		{"POST /api/plans/{id}/slices", s.handlePlanSlices},
		{"POST /api/plans/{id}/sendback", s.handlePlanSendBack},
		{"POST /api/plans/{id}/issue", s.handlePlanIssue},
		{"POST /api/plans/{id}/cancel", s.handlePlanCancel},
		{"POST /api/plans/{id}/replaced", s.handlePlanReplaced},
		{"POST /api/queue", s.handleQueueAdd},
		{"GET /api/queue", s.handleQueueList},
		{"DELETE /api/queue/{id}", s.handleQueueCancel},
		{"POST /api/queue/{id}/release", s.handleQueueRelease},
		// The to-do list: any agent adds and reads; answering, finishing and
		// dropping are the user's or a coordinator's (checked in the handler).
		{"POST /api/todos", s.handleTodoAdd},
		// Passkeys and approvals (passkeys.go, approvals.go). Filing a request and
		// reading the public keys are open to agents and hosts (an agent only for
		// its own host); everything else is the user's, with the CSRF token.
		{"POST /api/approvals", s.handleApprovalCreate},
		{"GET /api/passkeys", s.handlePasskeyList},
		{"POST /api/approvals/{id}/withdraw", s.handleApprovalWithdraw},
		{"GET /api/approvals/{id}", s.handleApprovalGet},
		{"POST /api/approvals/{id}/respond", s.handleApprovalRespond},
		// The hub relays an unlock answer to a peer host here (gpg.go).
		{"POST /api/gpg/complete", s.handleGPGComplete},
		{"POST /api/passkeys/register/begin", s.handlePasskeyBegin},
		{"POST /api/passkeys/register/finish", s.handlePasskeyFinish},
		{"PUT /api/passkeys/{id}", s.handlePasskeyRename},
		{"DELETE /api/passkeys/{id}", s.handlePasskeyRemove},
		{"POST /api/todos/from-last", s.handleTodoFromLast},
		{"GET /api/todos", s.handleTodoList},
		{"GET /api/todos/{id}", s.handleTodoGet},
		{"POST /api/todos/{id}/answer", s.handleTodoAnswer},
		{"PUT /api/todos/{id}/draft", s.handleTodoDraft},
		{"POST /api/todos/{id}/decisions", s.handleSetAddDecision},
		{"POST /api/todos/{id}/submit", s.handleTodoSubmit},
		{"POST /api/todos/{id}/verdict", s.handleTodoVerdict},
		{"POST /api/todos/{id}/undo", s.handleTodoUndo},
		{"POST /api/todos/{id}/done", s.handleTodoDone},
		{"POST /api/todos/{id}/drop", s.handleTodoDrop},
		{"POST /api/todos/{id}/keep", s.handleTodoKeep},
		{"POST /api/todos/{id}/dismiss", s.handleTodoDismiss},
		// Releasing and upgrading: the user role only (userOnly), never an agent
		// level; TestReleaseRoutesAreUserOnly keeps it so.
		{"GET /api/release/upgrade", s.handleUpgradeStatus},
		{"POST /api/release/upgrade", s.handleUpgradeLocal},
		// A hub's tagging through this peer (-release-host there): hub calls only.
		{"POST /api/release/check", s.handlePeerCheck},
		{"POST /api/release/tag", s.handlePeerTag},
		{"GET /api/release/build", s.handlePeerBuild},
		{"POST /api/release/deploy", s.handlePeerDeploy},
		{"GET /api/release/deploy", s.handlePeerDeployStatus},
		{"GET /api/releases", s.handleReleases},
		{"GET /api/board", s.handleBoard},
		{"GET /api/log", s.handleLog},
		{"GET /api/shadow", s.handleShadow},
		{"GET /api/release/{id}", s.handleReleaseView},
		{"POST /api/release/{id}/approve", s.handleReleaseApprove},
		{"POST /api/release/{id}/dismiss", s.handleReleaseDismiss},
		{"POST /api/release/{id}/deploy", s.handleReleaseDeploy},
		{"POST /api/hosts/{host}/release/upgrade", s.handleHostUpgrade},
		{"POST /api/release/rollout", s.handleRolloutStart},
		{"POST /api/release/rollout/pause", s.handleRolloutControl("pause")},
		{"POST /api/release/rollout/resume", s.handleRolloutControl("resume")},
		{"POST /api/release/rollout/cancel", s.handleRolloutControl("cancel")},
		{"POST /api/release/rollout/skip-soak", s.handleRolloutControl("skip-soak")},
	}...)
	t = append(t, s.provisionRouteTable()...)
	t = append(t, s.pageRouteTable()...)
	return append(t, []route{
		{"POST /api/marks/reask", s.handleReask},
		{"POST /api/marks/cleanup", s.handleLetCleanup},
		{"POST /api/marks", s.handleMark},
		{"POST /api/marks/clear", s.handleUnmark},
		{"POST /api/deliveries", s.handleDeliver},
		{"POST /api/sweep", s.handleSweep},
		{"GET /api/removals", s.handleRemovals},
		// Removal confirmation is the user's alone, always.
		{"POST /api/removals/confirm", s.handleConfirmRemovals},
		{"POST /api/removals/undo", s.handleUndoAutoRemove},
		// The coordinator roles (hub side).
		{"GET /api/coordinator", s.handleCoordinator},
		{"POST /api/coordinator/reset", s.handleCoordinatorReset},
		{"GET /api/roles", s.handleRoles},
		{"GET /api/coordinators", s.handleCoordinators},
		{"POST /api/roles", s.handleSetRole},
		{"POST /api/roles/scope", s.handleSetScope},
		{"GET /api/labels", s.handleGetLabels},
		{"PUT /api/labels", s.handlePutLabels},
		{"PUT /api/labels/rule", s.handleSetRule},
		{"DELETE /api/labels", s.handleDeleteLabels},
		{"POST /api/labels/propose", s.handleProposeLabels},
		{"POST /api/labels/confirm", s.handleConfirmLabels},
		{"GET /api/labels/scopes", s.handleScopeOptions},
		{"GET /api/events", s.handleEvents},
		{"GET /api/push/key", s.handlePushKey},
		{"POST /api/push/subscribe", s.handlePushSubscribe},
		{"POST /api/push/unsubscribe", s.handlePushUnsubscribe},
		{"POST /api/push/test", s.handlePushTest},
		{"POST /api/push/presence", s.handlePresence},
	}...)
}

// ListenAndServe runs until the listener fails.
func (s *Server) ListenAndServe() error {
	if len(s.cfg.AllowLogins) > 0 && !isLoopbackAddr(s.cfg.Addr) {
		return fmt.Errorf("Tailscale login auth needs a loopback listen address, got %q: any other client could forge the Tailscale-User-Login header", s.cfg.Addr)
	}
	if len(s.cfg.AllowLogins) == 0 {
		if !s.cfg.InsecureNoAuth {
			return errors.New("no Tailscale login allowlist configured: set -ts-allow-login / COMEBYE_TS_ALLOW_LOGIN (or pass -insecure-no-auth to serve an unauthenticated API)")
		}
		log.Printf("WARNING: -insecure-no-auth: no Tailscale login allowlist; the API is unauthenticated, so Tailscale Serve exposes it to your whole tailnet")
	}
	log.Printf("listening on http://%s (phone app; put Tailscale Serve in front)", s.cfg.Addr)
	hs := &http.Server{
		Addr:    s.cfg.Addr,
		Handler: s.Handler(),
		// No WriteTimeout: /api/events streams for as long as the client
		// stays. Slow or idle connections are still bounded.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	return hs.ListenAndServe()
}

// Handler returns the server's HTTP handler with Host checking (against DNS
// rebinding, see hostAllowed) and CSRF protection applied.
// Tailscale identity auth is ambient (Serve attaches it to every request,
// like a cookie), so without this any web page the phone visits could POST
// prompts or keys to the agents. CrossOriginProtection rejects cross-origin
// unsafe requests via Sec-Fetch-Site/Origin; requiring a JSON content type
// also forces a CORS preflight on browsers too old to send those headers.
func (s *Server) Handler() http.Handler {
	app := s.pagesHeaders(false, s.checkHost(s.capPeers(s.base())))
	// The health probes come first: no Host check (a kubelet probes the pod
	// IP), no login, nothing secret in the answer (see health.go).
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Nothing of this origin may keep a handle on a window another site
		// opened, or give one to a window it opened.
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		if !s.serveHealth(w, r) {
			app.ServeHTTP(w, r)
		}
	})
}

func (s *Server) base() http.Handler {
	jsonOnly := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A GET is outside the cross-origin rule, and it can make the hub run
		// git or gh, or hold an event stream open: the API is for this site
		// (and for clients that send no site at all: the CLI, peers).
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("Sec-Fetch-Site") == "cross-site" {
			writeJSONStatus(w, http.StatusForbidden, map[string]string{"code": "cross_site", "message": "not from another site"})
			return
		}
		if r.Method == http.MethodPost {
			ct := r.Header.Get("Content-Type")
			if mt, _, _ := strings.Cut(ct, ";"); strings.TrimSpace(strings.ToLower(mt)) != "application/json" {
				http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
				return
			}
		}
		s.mux.ServeHTTP(w, r)
	})
	return http.NewCrossOriginProtection().Handler(withGzip(jsonOnly))
}

func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// handleAgents returns the current agent list (every host's, on a hub)
// and each host's status. It is served from cache and never dials.
func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	rs := s.readScopeOf(r) // scope: only the agents the caller may read
	if fullRecords(r) && !callerOf(r).tagged {
		writeJSON(w, map[string]any{"agents": rs.fullAgents(s.withBackground(s.fleet.Agents())), "hosts": s.fleet.Hosts()})
		return
	}
	writeJSON(w, agentsView{Agents: rs.slimAgents(s.slimAgents(s.fleet.Agents())), Hosts: slimHosts(s.fleet.Hosts())})
}

// fullRecords reports whether the caller (a hub reading a peer) asked for
// herdr's full agent records instead of the browser's slim view.
func fullRecords(r *http.Request) bool { return r.URL.Query().Get("full") == "1" }

// spawn runs f in the background and counts it in s.bg, so waitBackground (a test's cleanup, before its temp
// directory goes) joins it. Every fire-and-forget goroutine that can touch the state directory starts here.
func (s *Server) spawn(f func()) {
	s.bg.Add(1)
	go func() {
		defer s.bg.Done()
		f()
	}()
}

// waitBackground waits for the background work that is running: asks, queued-prompt senders, release passes. Tests call it before their temp directory
// goes, so a sender that settles a prompt late does not write into a directory being removed.
//
// A release pass is counted in bg as well as in releasing, so bg stays above zero while a pass runs and the
// workers it starts (bg.Add) are counted before bg.Wait can return. Waiting on releasing here would be too
// late: bg.Wait would already be done, and the pass's bg.Add would run after it.
func (s *Server) waitBackground() { s.asking.Wait(); s.bg.Wait() }

// startRelease runs one releaseQueued pass in the background. releasing lets a test wait for just the passes.
func (s *Server) startRelease() {
	s.bg.Add(1)
	s.releasing.Add(1)
	go func() {
		defer s.bg.Done()
		defer s.releasing.Done()
		s.releaseQueued()
	}()
}

// handleVersion returns the app version, which every /api response also
// carries in X-App-Version.
// TestPollMs is the app's poll interval in test mode, in place of the 3 to 20 s ones.
const TestPollMs = 300

// handleTestMode tells the app whether to poll fast: {"poll_ms":300} in test mode, {} otherwise.
func (s *Server) handleTestMode(w http.ResponseWriter, r *http.Request) {
	if s.cfg.TestMode {
		writeJSON(w, map[string]int{"poll_ms": TestPollMs})
		return
	}
	writeJSON(w, map[string]int{})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	// viewer: who is asking, as an HMAC of the login (viewer.go), so the app can tell users apart in what it saved.
	writeJSON(w, map[string]string{"version": s.version, "viewer": s.viewerOf(r)})
}

// handleHosts returns each host's status.
func (s *Server) handleHosts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"hosts": s.fleet.Hosts()})
}

// onHost routes a host-qualified per-agent call: the local host's to the
// local handler, a configured peer's to that peer, anything else to 404.
func (s *Server) onHost(op string, local http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		host := r.PathValue("host")
		switch {
		case host == s.fleet.LocalName():
			local(w, r)
		case s.fleet.HasPeer(host):
			if op == "prompt" {
				// Sending a prompt to a stopped worker starts it (wakeuse.go).
				if s.wakeGate(w, r, host, "a prompt") {
					return
				}
				w = s.sessionGone(w, host, r.PathValue("target"))
			}
			s.fleet.Proxy(w, r, host, r.PathValue("target"), op)
		default:
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "unknown_host", "message": "no such host"})
		}
	}
}

// handleOutput reads a pane's recent output (recent_unwrapped), or with
// ?source=visible just the current screen — what a selection dialog looks
// like right now, for the "needs your answer" snapshot.
func (s *Server) handleOutput(w http.ResponseWriter, r *http.Request) {
	target := r.PathValue("target")
	source := r.URL.Query().Get("source")
	switch source {
	case "":
		source = "recent_unwrapped"
	case "recent_unwrapped", "visible":
	default:
		http.Error(w, "source must be recent_unwrapped or visible", http.StatusBadRequest)
		return
	}
	lines := 200
	if v := r.URL.Query().Get("lines"); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 && n <= s.cfg.ReadLines {
			lines = n
		}
	}
	// Resolve the target (agent name or pane id) via the cache.
	a := s.resolveAgent(target)
	if a == nil {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if source == "visible" {
		lines = 0 // the whole screen; a line count only applies to scrollback reads
	}
	read, err := s.driverFor(a).Read(ctx, *a, driver.ReadRequest{Source: source, Lines: lines})
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, read)
}

// handleTranscript renders the agent's session JSONL (Pi or Claude Code) as
// chat messages. Agents whose session file cannot be resolved get 404 with
// code "no_session", which the client uses to fall back to raw pane output.
func (s *Server) handleTranscript(w http.ResponseWriter, r *http.Request) {
	agent := s.resolveAgent(r.PathValue("target"))
	if agent == nil {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	s.syncOpencode(r.Context(), *agent, false)
	s.syncGoose(r.Context(), *agent, false)
	s.driverFor(agent).Sync(r.Context(), *agent)
	path, err := transcript.SessionPath(*agent, s.manager.Agents())
	if err != nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_session", "message": err.Error()})
		return
	}
	s.watchTranscript(*agent, path) // the app is told when it grows (transcriptwatch.go)
	decorate := s.transcriptDecorator(*agent, path)
	if r.URL.Query().Get("input") == "1" {
		// The hub asks for the newest input when a marked agent starts
		// working (unmark.go).
		plain := decorate
		decorate = func(t *transcript.Transcript) {
			plain(t)
			t.Input = s.localInput(*agent, path)
		}
	}
	s.serveTranscript(w, r, path, transcript.Read, decorate)
}

// transcriptDecorator adds what the hub knows to a session's transcript:
// the context usage, and each user message's origin from the typed record.
func (s *Server) transcriptDecorator(agent herdr.AgentInfo, path string) func(*transcript.Transcript) {
	return func(t *transcript.Transcript) {
		t.Context = s.contextUsage(agent, path)
		s.typed.markOrigins(agent.ID, t)
	}
}

// handleSubagentTranscript renders the transcript of one of a Claude
// agent's subagents ({sub} is its agentId), which Claude keeps next to the
// agent's own session.
func (s *Server) handleSubagentTranscript(w http.ResponseWriter, r *http.Request) {
	agent := s.resolveAgent(r.PathValue("target"))
	if agent == nil {
		http.Error(w, "unknown agent", http.StatusNotFound)
		return
	}
	session, err := transcript.SessionPath(*agent, s.manager.Agents())
	if err != nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_session", "message": err.Error()})
		return
	}
	s.serveSubagent(w, r, session, r.PathValue("sub"))
}

// serveSubagent answers for subagent id of the session at session.
func (s *Server) serveSubagent(w http.ResponseWriter, r *http.Request, session, id string) {
	if !transcript.ValidAgentID(id) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_subagent", "message": "invalid subagent id"})
		return
	}
	path, err := transcript.SubagentPath(session, id)
	if err != nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_subagent", "message": err.Error()})
		return
	}
	s.serveTranscript(w, r, path, transcript.ReadSubagent, nil)
}

// serveTranscript answers a transcript request for the session file at
// path, parsed by read (transcript.Read or transcript.ReadSubagent).
func (s *Server) serveTranscript(w http.ResponseWriter, r *http.Request, path string, read func(string, int, int) (*transcript.Transcript, error), decorate func(*transcript.Transcript)) {
	limit, skip := queryInt(r, "limit", 100), queryInt(r, "skip", 0)
	if limit < 1 || limit > 500 {
		limit = 100
	}
	if skip < 0 {
		skip = 0
	}
	from := r.URL.Query().Get("from")
	// The app polls this every few seconds while the agent works; most
	// polls find the file unchanged. The ETag covers everything the
	// response depends on, so an unchanged poll is answered 304 without
	// reading the file (the browser revalidates on its own).
	fi, err := os.Stat(path)
	if err != nil {
		writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_session", "message": "session file is gone"})
		return
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%d\x00%s\x00%d\x00%d\x00%s\x00%s", path, fi.Size(), fi.ModTime().UnixNano(), s.version, limit, skip, from, r.URL.Query().Get("input")))
	etag := `W/"` + hex.EncodeToString(sum[:12]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	t, err := read(path, limit, skip)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeJSONStatus(w, http.StatusNotFound, map[string]string{"code": "no_session", "message": "session file is gone"})
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if decorate != nil {
		decorate(t)
	}
	// ?from=<id>: only that message and the ones after it. The app passes
	// its oldest message that can still change (a tool call still waiting
	// for its result), else its newest, so a poll carries only what is new.
	// An id outside the window (or gone) gets the whole window instead.
	if from != "" {
		for i, m := range t.Messages {
			if m.ID == from {
				t.Messages = t.Messages[i:]
				t.Partial = true
				break
			}
		}
	}
	writeJSON(w, t)
}

func queryInt(r *http.Request, key string, def int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// promptBody is the JSON body of a prompt request.
type promptBody struct {
	Text      string `json:"text"`
	Wait      bool   `json:"wait"`
	TimeoutMs int64  `json:"timeout_ms"`
	// Force is the app's "Send anyway": skip the typing hold and the
	// unrecognised-blocked refusal (a recognised dialog still refuses).
	Force bool `json:"force,omitempty"`
	// ID is the message's id (a UUID in lower case), for a sender that may
	// send it again when it lost the answer: a streamed agent takes an id
	// once. Other agents ignore it, unless comebye had the message already
	// when the agent ran over the stream.
	ID string `json:"id,omitempty"`
}

// handlePrompt sends a prompt to an agent. By default it returns as soon as
// herdr accepts the text; with wait=true herdr also starts a status wait in
// the same call, so the response reflects the settled state (no race).
func (s *Server) handlePrompt(w http.ResponseWriter, r *http.Request) {
	target := r.PathValue("target")
	var body promptBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		http.Error(w, "text is required", http.StatusBadRequest)
		return
	}
	opts := driver.PromptOptions{}
	if body.Wait {
		opts.Wait = true
		opts.Until = []herdr.AgentStatus{herdr.StatusIdle, herdr.StatusBlocked, herdr.StatusDone}
		if body.TimeoutMs > 0 {
			opts.TimeoutMs = body.TimeoutMs
		}
	}
	// A prompt+wait can legitimately take minutes; allow a long request.
	timeout := 30 * time.Second
	if body.Wait {
		timeout = time.Duration(body.TimeoutMs)*time.Millisecond + 30*time.Second
		if timeout > 30*time.Minute {
			timeout = 30 * time.Minute
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	// The guard runs here, on the host that owns the pane (a prompt
	// forwarded from another host arrives at this handler), and for any
	// target herdr knows, cached or not.
	a := s.resolveAgent(target)
	for _, d := range s.streamers() {
		if a != nil {
			break
		}
		// Not in the list yet: comebye has only just started.
		if got, err := d.Get(ctx, target); err == nil {
			a = &got
		}
	}
	mv, moves := s.movingAway(target, a)
	from := ""
	if callerOf(r).agent() {
		from = oneLine(s.by(r, ""), 100)
	}
	if a != nil || moves {
		var k driver.Acknowledger
		if a != nil {
			k = s.ackerOf(*a)
		}
		if k != nil || moves {
			if body.ID != "" && !held.ValidMessageID(body.ID) {
				writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_message_id", "message": "id must be a UUID in lower case"})
				return
			}
			if moves {
				s.holdIdle("prompt", inFlightHold, "a prompt for "+oneLine(target, 80))
				s.promptMoving(w, mv, a, body, from)
				return
			}
			s.holdIdle("prompt", inFlightHold, "a prompt for "+oneLine(target, 80))
			s.promptStreamed(w, ctx, k, *a, body, opts, from)
			return
		}
	}
	if a == nil {
		if got, err := s.drivers.Fallback().Get(ctx, target); err == nil {
			a = &got
		}
	}
	if a != nil && !callerOf(r).agent() && s.typeSigninCode(ctx, w, *a, body.Text) {
		return // Claude's sign-in code screen: the code the user pasted (signincode.go)
	}
	// Sent before, when the agent ran over the stream: comebye has it, and it
	// goes in once (forwardMessage).
	if v, ok := s.messageHere(body.ID); ok && a != nil {
		writeJSON(w, map[string]any{"agent": *a, "message": v})
		return
	}
	drv := s.driverFor(a)
	if a != nil && s.isLocalAgent(*a) {
		done, ok := s.onMove.types(ctx, *a)
		if !ok { // the move began since that was asked
			if mv, moves = s.movingAway(target, a); moves && (body.ID == "" || held.ValidMessageID(body.ID)) {
				s.promptMoving(w, mv, a, body, from)
				return
			}
			if done, ok = s.onMove.types(ctx, *a); !ok { // and it is not over since
				writeError(w, errOnTheMove)
				return
			}
		}
		defer done()
	}
	if a != nil {
		if err := s.guardPromptForce(ctx, *a, body.Force); err != nil {
			writeError(w, err)
			return
		}
	}
	if a != nil && callerOf(r).agent() {
		s.typed.record(originAgent, oneLine(s.by(r, ""), 100), a.ID, body.Text)
	}
	// Typed into an idle pane, the prompt is work no agent has picked up
	// yet: keep the host from stopping as idle meanwhile (R2).
	s.holdIdle("prompt", inFlightHold, "a prompt for "+oneLine(target, 80))
	agent, err := drv.Prompt(ctx, target, body.Text, opts)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]any{"agent": agent})
}

// keysBody is the JSON body of a key-press request.
type keysBody struct {
	Keys []string `json:"keys"`
}

// handleKeys sends whitelisted keys (esc, enter, ctrl+c, ...) to an agent.
func (s *Server) handleKeys(w http.ResponseWriter, r *http.Request) {
	target := r.PathValue("target")
	var body keysBody
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if len(body.Keys) == 0 {
		http.Error(w, "keys is required", http.StatusBadRequest)
		return
	}
	for _, k := range body.Keys {
		if !herdr.ValidKey(k) {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"code": "bad_key", "message": "key " + k + " not allowed"})
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if err := s.driverFor(s.resolveAgent(target)).Keys(ctx, target, body.Keys); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// handleEvents streams agent state over SSE. The initial agents snapshot is
// sent on connect; later events update it. On resync the client should
// refetch /api/agents. "changed" events (Changed) name a store with new data.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	if s.streams.Add(1) > maxStreams {
		s.streams.Add(-1)
		http.Error(w, "too many event streams", http.StatusServiceUnavailable)
		return
	}
	defer s.streams.Add(-1)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	events, cancel := s.fleet.Hub().Subscribe()
	defer cancel()
	changes, cancelChanges := s.fleet.Changes().Subscribe()
	defer cancelChanges()

	full := fullRecords(r)
	var last []byte // the last "agents" payload sent to this client
	send := func(ev state.Event) {
		if ev.Type == "agents" {
			// Always this instance's version: a hub's merged snapshots
			// are built locally, never relayed from a peer.
			ev.Version = s.version
		}
		var payload []byte
		var err error
		if full && ev.Agents != nil {
			ev.Agents = s.withBackground(ev.Agents)
		}
		if full {
			payload, err = json.Marshal(ev)
		} else {
			payload, err = json.Marshal(s.slimEvent(ev))
		}
		if err != nil {
			return
		}
		if ev.Type == "agents" && !full {
			// Most updates change only fields browsers do not get: skip
			// them rather than wake the phone's radio and redraw for
			// nothing.
			if bytes.Equal(payload, last) {
				return
			}
			last = payload
		}
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, payload)
		flusher.Flush()
	}

	// Initial snapshot.
	send(s.fleet.Snapshot())

	heartbeat := time.NewTicker(s.cfg.PingInterval)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, "event: ping\ndata: {}\n\n")
			flusher.Flush()
		case ev, ok := <-events:
			if !ok {
				return
			}
			send(ev)
		case ev, ok := <-changes:
			if !ok {
				return
			}
			b, _ := json.Marshal(map[string]string{"kind": ev.Kind})
			fmt.Fprintf(w, "event: changed\ndata: %s\n\n", b)
			flusher.Flush()
		}
	}
}

// Changed tells every open app that kind has new data (see state.Changes:
// ledger, todos, pages, parked, releases, usage, transcript:<id>, job:<id>),
// so the screen that shows it fetches it again. Every write path of a store
// the app shows calls it, through the store's save hook (changed.go).
func (s *Server) Changed(kind string) {
	if s == nil || s.fleet == nil {
		return
	}
	s.fleet.ChangedKind(kind)
}

// resolvePane maps an agent name or pane id to a pane id using the cached
// agent list.
func (s *Server) resolvePane(target string) string {
	for _, a := range s.manager.Agents() {
		if a.PaneID == target || (a.Name != "" && a.Name == target) {
			return a.PaneID
		}
	}
	return ""
}

// driverFor is the driver of a (nil: an agent not known yet, herdr's).
func (s *Server) driverFor(a *herdr.AgentInfo) driver.Driver {
	return s.drivers.For(a)
}

// driverOf is the driver of the agent target names (a name or pane id),
// by the cached list; herdr's when it is not listed (yet).
func (s *Server) driverOf(target string) driver.Driver {
	if s.manager == nil {
		return s.drivers.Fallback()
	}
	return s.drivers.For(s.resolveAgent(target))
}

// resolveAgent returns the cached AgentInfo for a target, if live.
func (s *Server) resolveAgent(target string) *herdr.AgentInfo {
	for _, a := range s.manager.Agents() {
		if a.PaneID == target || (a.Name != "" && a.Name == target) {
			copyOfAgent := a
			return &copyOfAgent
		}
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	var de *driver.Error
	if errors.As(err, &de) {
		writeJSONStatus(w, de.Status, map[string]string{"code": de.Code, "message": de.Message})
		return
	}
	var he *herdr.Error
	if errors.As(err, &he) {
		status := http.StatusBadGateway
		switch he.Code {
		case "agent_blocked", "dialog_open", "input_busy":
			status = http.StatusConflict
		case "pane_not_found", "agent_not_found":
			status = http.StatusNotFound
		case "agent_name_taken", "no_herdr":
			status = http.StatusConflict
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": he.Code, "message": he.Message})
		return
	}
	http.Error(w, err.Error(), http.StatusBadGateway)
}
