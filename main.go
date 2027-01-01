// comebye is a small web app for driving herdr agents from a phone.
//
// It talks to herdr's local socket API, serves a phone-friendly UI, and is
// meant to be exposed only through Tailscale Serve (tailnet-only HTTPS).
// See README.md for deployment.
package main

import (
	"context"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jhjaggars/comebye/internal/agenttoken"
	"github.com/jhjaggars/comebye/internal/archive"
	"github.com/jhjaggars/comebye/internal/cli"
	"github.com/jhjaggars/comebye/internal/codexlimits"
	"github.com/jhjaggars/comebye/internal/driver"
	"github.com/jhjaggars/comebye/internal/driver/claude"
	"github.com/jhjaggars/comebye/internal/driver/pi"
	"github.com/jhjaggars/comebye/internal/fleet"
	"github.com/jhjaggars/comebye/internal/gitfetch"
	"github.com/jhjaggars/comebye/internal/herdr"
	"github.com/jhjaggars/comebye/internal/holder"
	"github.com/jhjaggars/comebye/internal/hublock"
	"github.com/jhjaggars/comebye/internal/openclaw"
	"github.com/jhjaggars/comebye/internal/provhub"
	"github.com/jhjaggars/comebye/internal/provision"
	"github.com/jhjaggars/comebye/internal/push"
	"github.com/jhjaggars/comebye/internal/release"
	"github.com/jhjaggars/comebye/internal/rollout"
	"github.com/jhjaggars/comebye/internal/scratch"
	"github.com/jhjaggars/comebye/internal/server"
	"github.com/jhjaggars/comebye/internal/state"
	"github.com/jhjaggars/comebye/internal/testruns"
	"github.com/jhjaggars/comebye/internal/throwaway"
	"github.com/jhjaggars/comebye/internal/transcript"
	"github.com/jhjaggars/comebye/internal/tsauth"
	"github.com/jhjaggars/comebye/internal/usage"
)

// releaseScript is the release tagging script a person runs by hand
// (docs/releasing.md); the server runs this same text, not a checkout's copy.
//
//go:embed deploy/comebye-agents.service
var holderUnit string

//go:embed tools/release/tag
var releaseScript string

func main() {
	// The front door (cli.Front): a first word that is not a flag is a CLI
	// word, and only "serve" or bare comebye (flags only) reach the server.
	cli.Version = buildVersion()
	// comebye holder: the holders' service, one agent's holder and the fake
	// agent (internal/holder). Nothing else uses holders yet, so the word
	// is not among the CLI's commands.
	if len(os.Args) > 1 && os.Args[1] == "holder" {
		holder.Version = cli.Version
		os.Exit(holder.Main(os.Args[2:], os.Stdout, os.Stderr, os.Getenv))
	}
	// comebye claude: comebye's own pinned claude, which streamed agents
	// run (internal/driver/claude): install it, find it, the fake.
	if len(os.Args) > 1 && os.Args[1] == "claude" {
		os.Exit(claude.Main(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	// comebye pi: what comebye's own pi extension calls (internal/driver/pi).
	if len(os.Args) > 1 && os.Args[1] == "pi" {
		os.Exit(pi.Main(os.Args[2:], os.Stdin, os.Stdout, os.Stderr, os.Getenv))
	}
	os.Exit(cli.Front(os.Args[1:], cli.OSEnv(), func(args []string, bare bool) int {
		serverMain(args, bare)
		return 0
	}))
}

// serverMain runs the server with its flags (comebye serve [flags]). bare
// is the deprecated spelling without "serve", kept so units not yet moved
// keep working.
func serverMain(args []string, bare bool) {
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "Usage: comebye serve [flags]     run the server\n       comebye <command> [args]  run a CLI command (agents use these to coordinate)\n       comebye [flags]           deprecated spelling of comebye serve (outside an agent environment)\n\nCommands:\n%s\nServer flags:\n", cli.Summary())
		flag.PrintDefaults()
	}
	var (
		addr           = flag.String("addr", "127.0.0.1:8741", "listen address (keep loopback; use Tailscale Serve for TLS)")
		sock           = flag.String("sock", defaultSocketPath(), "herdr API socket path (default $COMEBYE_SOCK, else $HERDR_SOCKET_PATH, else herdr's default)")
		tsAllow        = flag.String("ts-allow-login", getenv("COMEBYE_TS_ALLOW_LOGIN"), "comma-separated Tailscale logins admitted via Tailscale Serve identity headers (e.g. you@example.com)")
		ntfyBase       = flag.String("ntfy-url", envOr("COMEBYE_NTFY_URL", "https://ntfy.sh"), "ntfy root URL; empty disables ntfy")
		ntfyTopic      = flag.String("ntfy-topic", getenv("COMEBYE_NTFY_TOPIC"), "ntfy topic (optional fallback channel); empty disables ntfy")
		ntfyClick      = flag.String("ntfy-click", getenv("COMEBYE_NTFY_CLICK"), "URL opened when an ntfy notification is tapped (the Serve URL)")
		ntfyThottle    = flag.Duration("ntfy-throttle", 0, "deprecated alias for -notify-throttle")
		ntfyExcerpt    = flag.Int("ntfy-excerpt", envInt("COMEBYE_NTFY_EXCERPT", 0), "max characters of the agent's last message to include in ntfy notifications; 0 (default) sends none, since ntfy.sh topics are public")
		throttle       = flag.Duration("notify-throttle", envDuration("COMEBYE_NOTIFY_THROTTLE", 30*time.Second), "minimum interval between repeat notifications per agent and kind (Web Push and ntfy)")
		notifyKinds    = flag.String("notify-kinds", envOr("COMEBYE_NOTIFY_KINDS", "blocked,question,done,plan"), "which notifications to send (Web Push and ntfy), comma-separated: blocked (needs input), question (finished on a question), done (finished), plan (a plan settled); none for no notifications")
		doneDigest     = flag.Duration("notify-done-digest", envDuration("COMEBYE_NOTIFY_DONE_DIGEST", 0), "collect \"done\" notifications for this long after the first and send them as one (\"3 agents finished\"); 0 sends each at once. Questions are never delayed")
		blockedDelay   = flag.Duration("notify-blocked-delay", envDuration("COMEBYE_NOTIFY_BLOCKED_DELAY", 15*time.Second), "wait this long before notifying that an agent needs input, and send nothing if it stopped being blocked meanwhile; 0 notifies at once")
		stateDir       = flag.String("state-dir", envOr("COMEBYE_STATE_DIR", defaultStateDir()), "directory for the VAPID key and push subscriptions (created mode 0700)")
		pushOn         = flag.Bool("push", envBool("COMEBYE_PUSH", true), "enable Web Push notifications")
		pushSubject    = flag.String("push-subject", getenv("COMEBYE_PUSH_SUBJECT"), "VAPID contact (mailto:you@example.com or an https:// URL); default mailto:<first -ts-allow-login that is an email>, else the project URL")
		pushExcerpt    = flag.Int("push-excerpt", envInt("COMEBYE_PUSH_EXCERPT", 200), "max characters of the agent's last message in Web Push notifications (end-to-end encrypted); 0 sends none")
		hostName       = flag.String("host-name", envOr("COMEBYE_HOST_NAME", fleet.DefaultHostName()), "this host's name in agent IDs and URLs (lowercase DNS label)")
		peersSpec      = flag.String("peers", getenv("COMEBYE_PEERS"), "make this instance a hub over other comebye instances: comma-separated name=https://host.tailnet.ts.net (name optional; several addresses per peer, tried in order, separated by |)")
		noAuth         = flag.Bool("insecure-no-auth", false, "serve without -ts-allow-login: every device that reaches the port (your whole tailnet through Serve) can drive your agents")
		launchOn       = flag.Bool("launch", envBool("COMEBYE_LAUNCH", true), "let the app start new agents in directories under -launch-root")
		scratchDir     = flag.String("scratch-dir", envOr("COMEBYE_SCRATCH_DIR", "/tmp"), "the temporary directory agents leave scratchpads and tmp.* directories in (often RAM): removing a session cleans up its scratchpad, a periodic prune removes the rest, and Status reports how full it is; empty turns the cleanup off")
		scratchEvery   = flag.Duration("scratch-prune-every", envDuration("COMEBYE_SCRATCH_PRUNE_EVERY", server.DefaultScratchEvery), "how often to prune scratchpads whose worktree is gone and old tmp.* directories (see `comebye scratch`); 0 turns the prune off")
		tmpLimitSpec   = flag.String("tmp-limit", getenv("COMEBYE_TMP_LIMIT"), "the most -scratch-dir may hold when it is a size-limited volume on a bigger disk (a Kubernetes emptyDir's sizeLimit, written the same way: 256Mi, 1Gi): Status then measures the directory against it, and reports the disk under it on its own; empty: the directory's filesystem is its limit")
		tmpMaxAge      = flag.Duration("tmp-max-age", envDuration("COMEBYE_TMP_MAX_AGE", 48*time.Hour), "how long a tmp.* or hl.* directory of this user must be untouched before the prune removes it; negative leaves them alone")
		worktreeRoot   = flag.String("worktree-root", envOr("COMEBYE_WORKTREE_ROOT", "~/.worktrees"), "where handed-off workers get their git worktrees (<root>/<repo>/<branch>, or see -worktree-layout)")
		worktreeLayout = flag.String("worktree-layout", envOr("COMEBYE_WORKTREE_LAYOUT", server.LayoutName), "the shape of workers' worktree paths under -worktree-root: name (the default) for <root>/<repo>/<branch>, or origin for <root>/<host>/<owner>/<repo>/<branch> taken from the repository's origin URL (falling back to name when it has no origin of that shape: none, a local path, an ssh host alias or a nested owner such as a GitLab subgroup)")
		hubMode        = flag.Bool("hub-mode", envBool("COMEBYE_HUB_MODE", false), "make this instance a hub even with no peers yet, so peers can be added at runtime (comebye peer add); also implied by -peers or stored peers")
		peerDomains    = flag.String("peer-domains", getenv("COMEBYE_PEER_DOMAINS"), "extra tailnet domain suffixes (comma-separated, e.g. mytailnet.example.com) allowed for peers added at runtime; *.ts.net is always allowed; tailnet IPs only as fallback addresses")
		hubURL         = flag.String("hub", getenv("COMEBYE_HUB"), "on a peer: the hub's Tailscale Serve URL (https://hub.tailnet.ts.net); the coordinator CLI's ledger, handoff, mark and prompt requests are forwarded there and this instance keeps no ledger")
		tsAllowCap     = flag.String("ts-allow-cap", getenv("COMEBYE_TS_ALLOW_CAP"), "on a hub: the Tailscale app capability (example.com/cap/peer) that admits a tagged node through Tailscale Serve (run Serve with --accept-app-caps); the node must also be a registered peer, and gets the forwarded-agent role only")
		removedTags    = flag.String("ts-allow-tag", getenv("COMEBYE_TS_ALLOW_TAGS"), "REMOVED, ignored with a warning: tagged nodes come in through Serve with -ts-allow-cap")
		removedListen  = flag.String("peer-listen", getenv("COMEBYE_PEER_LISTEN"), "REMOVED, ignored with a warning: the peer listener (port 8742) is gone; use Serve with -ts-allow-cap")
		selfRegister   = flag.Bool("peer-self-register", envBool("COMEBYE_PEER_SELF_REGISTER", false), "on a hub: let a node holding the -ts-allow-cap capability register itself as a peer (POST /api/peers/announce); needs -ts-allow-cap; off by default")
		tsSocket       = flag.String("ts-socket", envOr("COMEBYE_TS_SOCKET", tsauth.DefaultSocket), "tailscaled's LocalAPI socket (WhoIs for tagged nodes; this node's name for -announce)")
		announce       = flag.Bool("announce", envBool("COMEBYE_ANNOUNCE", false), "on a peer with -hub: announce this node to the hub as a peer at startup (the hub needs -peer-self-register and this node the -ts-allow-cap capability)")
		announceURL    = flag.String("announce-url", getenv("COMEBYE_ANNOUNCE_URL"), "the Serve URL to announce (default https://<this node's MagicDNS name>)")
		ledgerOn       = flag.Bool("ledger", envBool("COMEBYE_LEDGER", true), "keep the handoff ledger and coordinator roles here (the hub, or a single instance); off on a peer with -hub")
		coordDir       = flag.String("coordinator-dir", envOr("COMEBYE_COORDINATOR_DIR", "~"), "where the app's Coordinator preset starts a coordinator agent (may lie outside the launch roots; only that preset uses it)")
		publicURL      = flag.String("public-url", getenv("COMEBYE_PUBLIC_URL"), "the https URL this hub is reached at (https://hub.tailnet.ts.net); `comebye publish` prints links built from it")
		pagesListen    = flag.String("pages-listen", getenv("COMEBYE_PAGES_LISTEN"), "serve published pages on a second loopback listener (e.g. 127.0.0.1:8742) that has only /p and no /api; put Tailscale Serve on its own port in front (tailscale serve --https=8443 http://127.0.0.1:8742) so pages get an origin of their own; needs -pages-url")
		pagesURL       = flag.String("pages-url", getenv("COMEBYE_PAGES_URL"), "the https URL of that pages listener as the browser reaches it (https://hub.tailnet.ts.net:8443); the app frames pages from it and page links are built from it")
		allowHosts     = hostList{getenv("COMEBYE_ALLOW_HOSTS")}
		launchRoots    = hostList{envOr("COMEBYE_LAUNCH_ROOTS", "")}
		coordArgs      = hostList{getenv("COMEBYE_COORDINATOR_ARGS")}
		defaultKind    = flag.String("default-kind", getenv("COMEBYE_DEFAULT_KIND"), "the agent kind a start on this host uses when the request names none (a seed: settings.json, edited in the app or with `comebye settings`, wins); empty guesses from the running agents")
		allowedKinds   = hostList{getenv("COMEBYE_ALLOWED_KINDS")}
		archiveDir     = flag.String("archive-dir", getenv("COMEBYE_ARCHIVE_DIR"), "keep a final copy of an agent's transcript here when it is removed (see `comebye archive`); empty disables")
		archiveS3      = flag.String("archive-s3", getenv("COMEBYE_ARCHIVE_S3"), "keep those copies in this bucket instead: https://HOST/BUCKET (see `comebye archive`)")
		archiveS3Cr    = flag.String("archive-s3-credentials", getenv("COMEBYE_ARCHIVE_S3_CREDENTIALS"), "mode-0600 file of key_id= and secret_key= lines for -archive-s3")
		archiveEnc     = flag.String("archive-encryption", getenv("COMEBYE_ARCHIVE_ENCRYPTION"), "the archive's mode: age or none (plaintext; only where something else encrypts the copy); required with -archive-dir or -archive-s3")
		archiveRcpt    = flag.String("archive-recipient", getenv("COMEBYE_ARCHIVE_RECIPIENT"), "the archive's recipients: age1... and/or ssh-... public keys, or a file of them")
		usageOn        = flag.Bool("usage", envBool("COMEBYE_USAGE", true), "count the tokens this host's agents spend (Claude Code and Pi transcripts: counts and labels only, never text) for the Usage screen and `comebye usage`; needs the state directory")
		usageEvery     = flag.Duration("usage-interval", envDuration("COMEBYE_USAGE_INTERVAL", 2*time.Minute), "how often to scan the session files for token counts (and, on a hub, to gather the peers')")
		archiveWorkers = flag.Bool("archive-workers", envBool("COMEBYE_ARCHIVE_WORKERS", false), "with an archive set up: also pull the worker VMs' sessions into it hourly (comebye-worker archive --all; the machine that runs the workers, since a worker holds no archive key)")
		recallIndex    = flag.String("recall-index", getenv("COMEBYE_RECALL_INDEX"), "the transcript index the app searches, read-only (default ~/.local/state/comebye/recall/index.db; see `comebye archive index`)")
		throwawayRoot  = flag.String("throwaway", "", "run as a throwaway hub (a live check, a browser check, the dev harness) rooted at this directory: it refuses to start if it could reach the real hub or the real host's state (its HOME, every path it uses and its agents' CLI state must lie under the root; no HERDR_* and no COMEBYE_* that names a hub, a credential or a path outside the root; not on the real hub's address), the scratch directory defaults to <root>/tmp, and every clean-up stays under the root (internal/throwaway)")
		openclawConf   = flag.String("openclaw-config", getenv("COMEBYE_OPENCLAW_CONFIG"), "a JSON file listing OpenClaw gateways whose sessions this host shows as agents (see docs/openclaw.md); default <state-dir>/openclaw.json when it exists")
		releaseRepo    = flag.String("release-repo", getenv("COMEBYE_RELEASE_REPO"), "a dedicated comebye clone this host tags releases from, with its own git and gh credentials (see docs/security.md). On a hub it backs the app's \"Approve release\" button; on a peer (-hub) it lets the hub tag through this host (-release-host there); empty: off")
		releaseHost    = flag.String("release-host", getenv("COMEBYE_RELEASE_HOST"), "on the hub: the peer whose -release-repo the \"Approve release\" button tags through (the hub asks it to check, tag and report the build; it keeps no clone or credentials of its own); not with -release-repo")
		provisionBin   = flag.String("provision-worker", envOr("COMEBYE_PROVISION_WORKER", "comebye-worker"), "with -provision-config: the worker tool binary (a name looked up on PATH, or a path); the default for a config given without its own")
		provisionReal  = flag.Bool("provision-create", envBool("COMEBYE_PROVISION_CREATE", false), "with -provision-config: let the app's Add host create cloud resources. Off (the default), every job runs the worker tool's create --dry-run: the plan, nothing created")
		provisionMax   = flag.Float64("provision-max-usd-hour", envFloat("COMEBYE_PROVISION_MAX_USD_HOUR", 1.0), "with -provision-config: the most one host may cost an hour, checked on this host from its own price list")
		provisionHosts = flag.Int("provision-max-hosts", 3, "with -provision-config: the most real hosts this provisioner's jobs may have built")
		provisionHost  = flag.String("provision-host", getenv("COMEBYE_PROVISION_HOST"), "on the hub: the default provisioner peer, the one the app's Add host wizard asks first (the others that answer stay selectable); the hub holds no cloud credential. Not with -provision-config")
		releaseUp      = flag.Bool("release-upgrade", envBool("COMEBYE_RELEASE_UPGRADE", false), "let the app's Upgrade button run `comebye upgrade --version` on this host (a transient systemd user unit)")
		releaseDry     = flag.Bool("release-dry-run", envBool("COMEBYE_RELEASE_DRY_RUN", false), "the release and upgrade buttons do every check and change nothing (no tag, no install)")
		releaseDeploy  = flag.String("release-deploy-cmd", getenv("COMEBYE_RELEASE_DEPLOY_CMD"), "on the host that owns -release-repo: a command (absolute program path and arguments, no shell) that the release item's second button runs once the build passed, with the version appended as the last argument and in COMEBYE_RELEASE_VERSION. Approve release never runs it. For example a script that commits the version to a deployment repository; empty: no such button")
		releaseCanary  = flag.String("release-canary", getenv("COMEBYE_RELEASE_CANARY"), "the rollout's canary: this peer is upgraded first, alone, and soaks (10 minutes by default) before the others; the hub setting rollout.canary wins over it (default: the -release-host peer)")
		releaseDepLbl  = flag.String("release-deploy-label", getenv("COMEBYE_RELEASE_DEPLOY_LABEL"), "the name of that button (default Deploy)")
		testArchive    = flag.Duration("test-archive-after", 0, "with -test-mode only (the dev harness): the sweep loop archives finished work after this idle time instead of days, and re-runs the archived proof every 2 s; 0 keeps the settings")
		summaryURL     = flag.String("summary-url", envOr("COMEBYE_SUMMARY_URL", ""), "hub: the activity summaries' homelab endpoint, an OpenAI-compatible API base on the private network (https on *.ts.net, such as https://llm.example.ts.net/v1; loopback over http for tests); from the environment only, never the settings, and never shown")
		summaryModel   = flag.String("summary-model", envOr("COMEBYE_SUMMARY_MODEL", ""), "hub: the model name the homelab endpoint is asked for")
		summaryKeyFile = flag.String("summary-key-file", envOr("COMEBYE_SUMMARY_KEY_FILE", ""), "hub: a mode 0600 file holding the homelab endpoint's key (empty: none sent)")
		testSummary    = flag.Duration("test-summary-every", 0, "with -test-mode only (live checks): the activity summaries' interval (a third of it the early-growth gap), looked at every second; 0 keeps the settings")
		testPark       = flag.Duration("test-park-after", 0, "with -test-mode only (live checks): suggest parking, and park automatically, an agent idle this long instead of a day; 0 keeps the settings")
		testNeeded     = flag.Duration("test-still-needed-after", 0, "with -test-mode only (the dev harness and live checks): ask \"Is NAME still needed?\" of a standing worker after this time without a progress note or a report instead of 7 days, and look every 2 s; 0 keeps the settings")
		testReady      = flag.Bool("test-agents-ready", false, "with -test-mode only (browser checks): every agent kind counts as ready (signed in, first run done), so a throwaway HOME's signed-out Claude does not refuse a chat; ignored without -test-mode")
		testMode       = flag.Bool("test-mode", false, testModeHelp)
		releaseSim     = flag.Bool("release-simulate", false, "demo and browser tests: the release button runs nothing at all and answers with canned results")
		landTurn       = flag.Duration("land-turn-timeout", envDuration("COMEBYE_LAND_TURN_TIMEOUT", server.DefaultLandTurnTimeout), "how long a worker may hold its turn in a landing queue before the slot is released and its coordinator told; negative never. Hub only")
		parkMode       = flag.String("park-mode", envOr("COMEBYE_PARK_MODE", server.ParkModeAuto), "auto: the hub parks an agent idle for a day whose worktree is clean (no edits, no untracked files) and that nothing holds (a Keep, a standing role or loop, a background task, wakeup or cron, an open question or a to-do waiting on it, a queued prompt); it shows under Recently closed as parked automatically. suggest: only the \"can park\" chip and review. off: neither")
		parkSuggest    = flag.Duration("park-suggest-after", envDuration("COMEBYE_PARK_SUGGEST_AFTER", server.DefaultParkSuggestAfter), "how long an agent must have been idle before the app suggests parking it (a \"can park\" chip and a one-tap review; nothing is parked by itself), at least 1h. 0 turns the suggestions off")
		loopAfter      = flag.Duration("loop-nudge-after", envDuration("COMEBYE_LOOP_NUDGE_AFTER", server.DefaultLoopNudgeAfter), "how long a worker handed off with --loop may sit idle with nothing running before the hub nudges it, and the wait after the second nudge before it tells the requester the loop is dead (also what shortened timings in a check change). 0 turns the loop nudge off (a standing loop's passes, `loop set --every`, still go out). Hub only")
		loopAgain      = flag.Duration("loop-nudge-again", envDuration("COMEBYE_LOOP_NUDGE_AGAIN", server.DefaultLoopNudgeAgain), "how long after the first loop nudge the second goes out if the worker is still idle. Hub only")
		agentGone      = flag.Duration("agent-gone-after", envDuration("COMEBYE_AGENT_GONE_AFTER", server.DefaultAgentGoneAfter), "how long a plan's shepherd or worker must be missing from its host's agent list (the host reachable, the list read lately, several reads) before the hub takes it for gone: the plan goes back to its coordinator and the user is offered a new shepherd, or the owner is told of the worker. Negative never. Hub only")
		quietAfter     = flag.Duration("quiet-after", envDuration("COMEBYE_QUIET_AFTER", server.DefaultQuietAfter), "how long a working handoff worker may write nothing to its session file before the hub marks it quiet (in the app and `comebye agents`) and files one to-do for it, cleared when it writes again; not for a worker with a background task running. 0 turns it off. Hub only")
		relayBlocked   = flag.Duration("relay-blocked-after", envDuration("COMEBYE_RELAY_BLOCKED_AFTER", server.DefaultRelayBlocked), "how long an agent that has a coordinator must be blocked at a dialog before the hub logs it (comebye log, kind blocked; it logs again when the dialog clears); the coordinator is messaged only if it stays blocked for 30 minutes with no to-do for it (a Claude Code safeguard stop at once); 0 turns the relay off. Hub only")
		autoRemove     = flag.Bool("auto-remove", envBool("COMEBYE_AUTO_REMOVE", true), "hub: with \"Clean up automatically\" on (Peers screen), remove a worker marked ready to remove without the user's tap when every check is clean (its work is in origin's default branch, nothing unpushed or uncommitted, the session answered SAFE, nothing waits on it, it is idle); the removals review lists recent ones for a day with an Undo. -auto-remove=false leaves every removal to the user, whatever the setting says")
		resetTokens    = flag.Int("coordinator-reset-tokens", envInt("COMEBYE_COORDINATOR_RESET_TOKENS", server.DefaultResetTokens), "hub: the context size, in tokens, past which the hub (looking every 10 minutes) marks the coordinator's in-place reset due (the hub sends /clear into its pane when it is idle with nothing queued, and a SessionStart hook injects a digest; needs `comebye coordinator install-hook`); 0 turns the automatic reset off. The app's Fresh start works either way")
		autoTodo       = flag.String("auto-todo", envOr("COMEBYE_AUTO_TODO", "blocked,question"), "to-do items the hub files itself, comma-separated: blocked (an agent blocked at a dialog, unwatched, past -auto-todo-blocked-after), question (an agent idle on questions past -auto-todo-question-after, one suggestion per question to keep or dismiss; skipped for 10 minutes after the user viewed or typed in the agent); off for none")
		autoBlocked    = flag.Duration("auto-todo-blocked-after", envDuration("COMEBYE_AUTO_TODO_BLOCKED_AFTER", server.DefaultAutoBlocked), "how long an agent must be blocked, with no device viewing it, before -auto-todo files an item (a Claude Code safeguard stop: at most 1m)")
		autoQuestion   = flag.Duration("auto-todo-question-after", envDuration("COMEBYE_AUTO_TODO_QUESTION_AFTER", server.DefaultAutoQuestion), "how long an agent must sit idle or done on a question, with no device viewing it and the user away for 10 minutes, before -auto-todo suggests items")
		hubOnly        = flag.Bool("hub-only", envBool("COMEBYE_HUB_ONLY", false), "run with no herdr (nothing waits for a socket) and host no agents. On a hub (no -hub): the ledger, to-dos, plans, peers, archive, push and the app all work; implies -hub-mode. With -hub and -ledger=false: a peer that only answers its hub and reports 0 agents, e.g. the in-cluster provisioner (docs/workers.md). Also implied by an explicitly empty -sock (see docs/setup.md)")
		lockWait       = flag.Duration("lock-wait", envDuration("COMEBYE_LOCK_WAIT", 0), "when another comebye holds the state directory, retry this long before refusing to start (0 refuses at once); a Kubernetes replacement pod can set 30s")
		healthAddr     = flag.String("health-addr", getenv("COMEBYE_HEALTH_ADDR"), "also serve /healthz and /readyz (nothing else, no login) on this address, e.g. :8743, for probes that cannot reach the loopback listener; empty (default) serves them on -addr only")
		gpgWatch       = flag.Bool("gpg-watch", envBool("COMEBYE_GPG_WATCH", false), "on a host that uses GPG unlock with Face ID (comebye gpg setup): run the GPG watcher in the server, which ends an unlock after its 8 hours and files the one \"GPG is locked\" item while an agent here is active (it replaces the comebye-gpg-watch service); off by default")
		stewardConf    = flag.String("steward", getenv("COMEBYE_STEWARD"), "the steward's config (tools/steward/config.example.json): run the steward's rule-based pass hourly in the server and act on it (comebye steward pass --post: a message to the coordinator it names, once per finding); set it on the one host that keeps that config; off when empty (default)")
		passkeyGate    = flag.String("passkey-gate", getenv("COMEBYE_PASSKEY_GATE"), "on a hub: the actions that need your passkey each time, comma-separated: "+strings.Join(server.GateActions, ", ")+", or all; a call without an approval answers 428 approval_required and opens one (a call from the CLI also files a to-do). Empty (default): none")
		showVersion    = flag.Bool("version", false, "print the version and exit")
	)
	flag.Var(&allowedKinds, "allowed-kinds", "the only agent kinds this host starts (comma-separated, e.g. pi); a seed that settings.json overrides; empty allows every installed kind")
	flag.Var(&coordArgs, "coordinator-args", "extra arguments the app's Coordinator preset passes to an agent kind, as KIND=ARGS (ARGS split on spaces; repeatable, or ';'-separated), e.g. pi=--auto for a Pi install with a permission gate that has --auto")
	flag.Var(&launchRoots, "launch-root", "directory inside which the app may start new agents (repeatable or comma-separated; default ~/code); roots that do not exist are ignored")
	flag.Var(&allowHosts, "allow-host", "extra Host name the server answers to besides localhost, loopback IPs and *.ts.net (repeatable or comma-separated); other Hosts are refused against DNS rebinding")
	provisionCfgs := &listFlag{vals: nonEmpty(getenv("COMEBYE_PROVISION_CONFIG"))}
	flag.Var(provisionCfgs, "provision-config", "on a peer: make it a provisioner, the host the hub asks which cloud credentials are present and for a price list. The worker tool's config file (tools/worker/config.example; AWS profile, region); the tool runs here as a subprocess and its credentials never leave this host. One provisioner can drive several configs (AWS beside KubeVirt): repeat the flag, or list them with commas in COMEBYE_PROVISION_CONFIG; an entry is CONFIG or CONFIG:BINARY (a binary of its own, else -provision-worker). Needs -ledger=false and -hub; empty: off")
	defineRetiredFlags(flag.CommandLine, log.Printf)
	flag.CommandLine.Parse(args) // ExitOnError: a bad flag exits 2
	if flag.NArg() > 0 {
		name := "comebye serve"
		if bare {
			name = "comebye"
		}
		fmt.Fprintf(os.Stderr, "%s: unexpected argument %q: the server takes only flags (comebye help lists the commands)\n", name, flag.Arg(0))
		os.Exit(2)
	}
	if bare && !*showVersion {
		log.Printf("starting the server as bare comebye is deprecated: use comebye serve with the same flags")
	}
	switch *parkMode {
	case server.ParkModeAuto, server.ParkModeSuggest, server.ParkModeOff:
	default:
		log.Fatalf("-park-mode must be auto, suggest or off, not %q", *parkMode)
	}
	switch *worktreeLayout {
	case server.LayoutName, server.LayoutOrigin:
	default:
		log.Fatalf("-worktree-layout must be name or origin, not %q", *worktreeLayout)
	}
	if *throwawayRoot != "" {
		explicit := map[string]bool{}
		flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
		root, err := filepath.Abs(expandHome(*throwawayRoot))
		if err != nil {
			log.Fatalf("-throwaway: %v", err)
		}
		*throwawayRoot = root
		if !explicit["scratch-dir"] && os.Getenv("COMEBYE_SCRATCH_DIR") == "" {
			// The shared /tmp holds the real host's scratchpads: a throwaway
			// hub prunes only its own.
			*scratchDir = filepath.Join(root, "tmp")
			_ = os.MkdirAll(*scratchDir, 0o700)
		}
		paths := map[string]string{
			"state-dir": expandHome(*stateDir), "sock": expandHome(*sock), "scratch-dir": *scratchDir,
			"worktree-root": expandHome(*worktreeRoot), "coordinator-dir": expandHome(*coordDir),
			"archive-dir": expandHome(*archiveDir), "recall-index": expandHome(*recallIndex), "openclaw-config": expandHome(*openclawConf),
		}
		for i, r := range launchRootList(true, launchRoots) {
			paths[fmt.Sprintf("launch-root[%d]", i)] = expandHome(r)
		}
		if *hubOnly {
			delete(paths, "sock")
		}
		problems := throwaway.Check(throwaway.Facts{Root: root, Env: os.Environ(), AccountHome: accountHome(), Paths: paths,
			Addr: *addr, RealAddrs: []string{"127.0.0.1:8741", "localhost:8741", "[::1]:8741"}})
		if len(problems) > 0 {
			fmt.Fprintf(os.Stderr, "comebye serve -throwaway %s: refusing to start: it could reach the real hub or the real host's state:\n", root)
			for _, p := range problems {
				fmt.Fprintf(os.Stderr, "  - %s\n", p)
			}
			fmt.Fprintf(os.Stderr, "Start it from a clean environment with a home of its own, e.g.\n  env -i PATH=\"$PATH\" HOME=%s/home comebye serve -throwaway %s ...\n(tools/throwaway.sh does this for the repository's harnesses.)\n", root, root)
			os.Exit(2)
		}
		log.Printf("throwaway hub: rooted at %s; everything it uses and cleans up lies under it", root)
	}
	if *showVersion {
		fmt.Println("comebye", buildVersion())
		return
	}
	gated, err := server.ParseGatedActions(*passkeyGate)
	if err != nil {
		log.Fatal(err)
	}
	// An explicitly empty -sock (flag, not env) says "no herdr here".
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "sock" && strings.TrimSpace(*sock) == "" {
			*hubOnly = true
		}
	})
	if *hubOnly {
		isPeer := strings.TrimSpace(*hubURL) != ""
		if err := hubOnlyError(isPeer, *ledgerOn); err != nil {
			log.Fatal(err)
		}
		// A hub-only hub is the hub; a hub-only peer (-hub) only answers its
		// hub, and so is not in hub mode.
		if !isPeer {
			*hubMode = true
		}
		*launchOn = false
	}
	if *ntfyThottle > 0 {
		*throttle = *ntfyThottle
	}
	kinds, err := state.ParseKinds(*notifyKinds)
	if err != nil {
		log.Fatalf("-notify-kinds: %v", err)
	}
	if *doneDigest < 0 || *blockedDelay < 0 {
		log.Fatalf("-notify-done-digest and -notify-blocked-delay must not be negative")
	}
	autoCfg, err := parseAutoTodo(*autoTodo, *autoBlocked, *autoQuestion)
	if err != nil {
		log.Fatalf("-auto-todo: %v", err)
	}
	logins := splitLogins(*tsAllow)
	if len(logins) == 0 && !*noAuth {
		log.Fatalf("no Tailscale login allowlist: set -ts-allow-login / COMEBYE_TS_ALLOW_LOGIN to your login (or pass -insecure-no-auth to serve an unauthenticated API)")
	}

	if !fleet.ValidName(*hostName) {
		log.Fatalf("-host-name %q: must be a lowercase DNS label (a-z, 0-9, -)", *hostName)
	}
	// TEST ONLY, deliberately not a flag: lets a hub use plain-http
	// loopback peers and (with -insecure-no-auth) run without an
	// allowlist, for wiring two local instances together without Tailscale
	// Serve. Never set it in a real deployment.
	insecureTestPeers := getenv("COMEBYE_TEST_INSECURE_PEERS") == "1"
	peers, err := fleet.ParsePeers(*peersSpec, fleet.ParseOptions{LocalName: *hostName, AllowHTTPLoopback: insecureTestPeers})
	if err != nil {
		log.Fatalf("-peers: %v", err)
	}
	// Peers added at runtime (comebye peer add) live in peers.json in the
	// state dir; they are merged with the static -peers, which win a name
	// clash. Runtime addresses must be tailnet hosts: a peer receives the
	// hub's requests and is trusted with its agents.
	addrOpt := fleet.AddrOptions{AllowHTTPLoopback: insecureTestPeers, Domains: []string{".ts.net"}}
	for _, d := range strings.Split(*peerDomains, ",") {
		if d = strings.TrimSpace(d); d != "" {
			addrOpt.Domains = append(addrOpt.Domains, d)
		}
	}
	if *stateDir == defaultStateDir() {
		migrateStateDir(expandHome(*stateDir))
	}
	// One server per state directory: taken before anything reads or writes
	// it (see internal/hublock and docs/setup.md).
	lock, err := hublock.Acquire(expandHome(*stateDir), hublock.Options{Name: *hostName, Addr: *addr, Wait: *lockWait, Logf: log.Printf})
	if err != nil {
		log.Fatalf("%v", err)
	}
	peerStore, err := fleet.OpenStore(expandHome(*stateDir))
	if err != nil {
		log.Fatalf("peers: %v", err)
	}
	staticPeers := peers
	peers = append(append([]fleet.Peer(nil), staticPeers...), fleet.LoadDynamic(peerStore, staticPeers, *hostName, addrOpt, log.Printf)...)
	if len(peers) > 0 || *hubMode {
		if len(logins) == 0 && !insecureTestPeers {
			log.Fatalf("-peers / -hub-mode needs -ts-allow-login: a hub drives every peer, so it must not be open to the whole tailnet")
		}
		if insecureTestPeers {
			log.Printf("WARNING: COMEBYE_TEST_INSECURE_PEERS=1 (test only): http loopback peers and no-allowlist hubs are allowed")
		}
		for _, p := range peers {
			if len(p.URLs) > 1 {
				log.Printf("hub: peer %s at %s (addresses tried in order)", p.Name, p.Addrs())
			} else {
				log.Printf("hub: peer %s at %s", p.Name, p.Addrs())
			}
		}
	}

	// The plain-HTTP peer listener (port 8742) and its tag allowlist were
	// removed: tagged nodes come in through Serve with the app capability.
	// Warn and carry on rather than exit, so a hub upgraded before its env
	// file is cleaned up keeps running (nothing is listening on the old
	// port, and nothing is admitted that was not already admitted by the
	// capability).
	if strings.TrimSpace(*removedListen) != "" {
		log.Printf("WARNING: -peer-listen / COMEBYE_PEER_LISTEN is removed and ignored: the peer listener is gone; tagged nodes use the Serve URL with -ts-allow-cap (run Serve with --accept-app-caps)")
	}
	if strings.TrimSpace(*removedTags) != "" {
		log.Printf("WARNING: -ts-allow-tag / COMEBYE_TS_ALLOW_TAGS is removed and ignored: tags no longer admit anything; set -ts-allow-cap / COMEBYE_TS_ALLOW_CAP and a Tailscale grant carrying that capability")
	}
	allowCap, err := tsauth.NormalizeCap(*tsAllowCap)
	if err != nil {
		log.Fatalf("-ts-allow-cap: %v", err)
	}
	switch {
	case allowCap != "" && !(len(peers) > 0 || *hubMode):
		log.Fatalf("-ts-allow-cap is for a hub: set -hub-mode (or -peers)")
	case *selfRegister && allowCap == "":
		log.Fatalf("-peer-self-register needs -ts-allow-cap")
	case *announce && strings.TrimSpace(*hubURL) == "":
		log.Fatalf("-announce needs -hub")
	}
	localAPI := &tsauth.LocalAPI{Socket: *tsSocket}

	var upstream *fleet.Upstream
	if strings.TrimSpace(*hubURL) != "" {
		if len(peers) > 0 || *hubMode {
			log.Fatalf("-hub and -peers/-hub-mode: an instance is either the hub (with peers) or a peer (with a hub), not both")
		}
		upstream, err = fleet.NewUpstream(*hubURL, insecureTestPeers, nil)
		if err != nil {
			log.Fatalf("-hub: %v", err)
		}
		log.Printf("peer: the coordinator CLI's requests go to the hub at %s; no ledger here", upstream.URL())
	}

	sockPath := expandHome(*sock)
	if *hubOnly {
		sockPath = ""
	}
	client := herdr.NewClient(sockPath)
	// Wait for herdr when it is not up yet: after a reboot herdr's server
	// starts only when the user connects remotely, so its socket may
	// appear minutes or hours later. Waiting here (instead of exiting)
	// keeps systemd from crash-looping comebye into its start limit
	// before that happens. A socket that exists but cannot be reached is
	// a real problem and still fails fast.
	if *hubOnly {
		log.Printf("hub-only: no herdr; this host (%s) hosts no agents, everything else runs", *hostName)
	} else {
		waitForHerdr(client, sockPath, time.Sleep)
	}

	notifier := &state.Notifier{
		BaseURL:     *ntfyBase,
		Topic:       *ntfyTopic,
		ClickURL:    *ntfyClick,
		MinInterval: *throttle,
		// Bounded excerpt of the agent's last message; 0 keeps message
		// text off the (by default public) ntfy server.
		ExcerptChars: *ntfyExcerpt,
	}

	manager := state.New(client, notifier)
	presence := push.NewPresence()
	var pushSvc *push.Service
	if *pushOn {
		subject := *pushSubject
		if subject == "" {
			subject = push.DefaultSubjectFor(logins)
		}
		dir := expandHome(*stateDir)
		var err error
		pushSvc, err = push.New(push.Config{
			Dir:          dir,
			Subject:      subject,
			ExcerptChars: *pushExcerpt,
			MinInterval:  *throttle,
		})
		if err != nil {
			log.Fatalf("web push: %v (fix it, or disable with -push=false)", err)
		}
		log.Printf("web push enabled: state %s, subject %s, %d subscription(s)", dir, subject, pushSvc.Store().Len())
	}
	// The agent token lets the comebye CLI (run by a coordinator on this
	// host) act as the restricted agent role.
	agentToken, err := agenttoken.LoadOrCreate(expandHome(*stateDir))
	if err != nil {
		log.Printf("agent token: %v (the comebye CLI will not work on this host)", err)
	}
	// Avoid a typed-nil interface: a nil *push.Service is "no pusher".
	if pushSvc != nil {
		manager.SetPush(pushSvc, presence)
	} else {
		manager.SetPush(nil, presence)
	}
	// The fleet merges this host with its peers (none on a plain
	// instance) and owns the browser broadcasts. Peer notifications share
	// the local dispatcher: same channels, throttle and presence.
	manager.Dispatcher().ShowHost = len(peers) > 0 || *hubMode
	manager.Dispatcher().Kinds = kinds
	manager.Dispatcher().DoneDigest = *doneDigest
	manager.Dispatcher().BlockedDelay = *blockedDelay
	log.Printf("notifications: %s; blocked delay %v; done digest %v", *notifyKinds, *blockedDelay, *doneDigest)
	// What git has reported as damaged in the repositories agents work in here,
	// and the daily fsck that looks for it. Shown on the host, and to the hub.
	repoHealth := gitfetch.OpenHealth(filepath.Join(expandHome(*stateDir), "repo-health.json"), log.Printf)
	tmpLimit, err := scratch.ParseSize(*tmpLimitSpec)
	if err != nil {
		log.Fatalf("-tmp-limit %q: %v", *tmpLimitSpec, err)
	}
	tmpMeter := &scratch.Meter{Path: *scratchDir, Limit: tmpLimit}
	tmpUsage := func() *scratch.Usage {
		if *scratchDir == "" {
			return nil
		}
		return tmpMeter.Usage()
	}
	// The test suites running here (a test VM's busy slots, written by tools/ci/remote.sh): shown on the host, and to
	// the hub.
	runsDir := testruns.Dir(expandHome(*stateDir))
	fopts := fleet.Options{Version: buildVersion(), HubMode: *hubMode, NoLocalAgents: *hubOnly, RepoDamage: repoHealth.List, Tmp: tmpUsage,
		TestRuns:    func() []state.TestRun { return testruns.List(runsDir, time.Now()) },
		TestHistory: func() []state.TestRun { return testruns.History(testruns.DoneDir(expandHome(*stateDir))) }}
	if *testMode {
		// Browser tests and the dev server: a peer that comes back (a worker started, a hub restarted) is seen
		// within 2 s, not after a reconnect delay that has doubled up to 30 s while it was down.
		fopts.MaxBackoff = 2 * time.Second
	}
	fl := fleet.New(manager, *hostName, peers, fopts)
	repoHealth.OnChange = fl.Changed
	go testruns.Watch(context.Background(), runsDir, testRunsEvery(*testMode), fl.Changed)
	fl.AttachStore(peerStore, addrOpt)
	go fl.Run(context.Background())
	// OpenClaw sessions are mirrored under the state directory when it is not
	// the default one (a throwaway hub, a test), as for OpenCode's.
	openclawDir := getenv("COMEBYE_OPENCLAW_MIRROR_DIR")
	if openclawDir == "" && *stateDir != defaultStateDir() {
		openclawDir = filepath.Join(expandHome(*stateDir), "openclaw-sessions")
	}
	// The drivers of agents that are not herdr panes (internal/driver):
	// OpenClaw gateways' sessions. Their agents join the list (AddSource).
	var drivers []driver.Driver
	if !*hubOnly {
		if gws := startOpenClaw(*openclawConf, expandHome(*stateDir), openclawDir, buildVersion(), manager); len(gws) > 0 {
			oc := driver.NewOpenClaw(gws, manager.Agents, manager.Refresh)
			manager.AddSource(oc)
			drivers = append(drivers, oc)
		}
	}
	// Streamed agents (internal/driver/claude and internal/driver/pi,
	// docs/agents.md "Claude over the stream" and "Pi over the stream"): listed
	// whatever the stream setting says, so one started while it was on stays in
	// sight once it is off.
	var stream server.StreamConfig
	if !*hubOnly {
		stream = newStream(expandHome(*stateDir), *addr, *throwawayRoot != "" || *testMode, manager)
		manager.AddSource(stream.Driver)
		manager.AddSource(stream.Pi)
		drivers = append(drivers, stream.Driver, stream.Pi)
	}
	if !*hubOnly {
		go func() {
			if err := manager.Run(context.Background()); err != nil {
				log.Printf("state manager stopped: %v", err)
			}
		}()
	}

	var arch *archive.Archiver
	acfg := archive.Config{
		Encryption: *archiveEnc, Dir: *archiveDir, Recipient: *archiveRcpt, Host: *hostName,
		S3: *archiveS3, S3Credentials: *archiveS3Cr, S3Region: getenv("COMEBYE_ARCHIVE_S3_REGION"), S3Plaintext: getenv("COMEBYE_ARCHIVE_S3_PLAINTEXT"),
		ClaudeDir: getenv("COMEBYE_ARCHIVE_CLAUDE_DIR"), PiDir: getenv("COMEBYE_ARCHIVE_PI_DIR"), OpencodeDir: getenv("COMEBYE_OPENCODE_MIRROR_DIR"),
	}
	if acfg.OpencodeDir == "" && *stateDir != defaultStateDir() {
		// A hub on its own state directory (a throwaway one, a test) keeps
		// its OpenCode mirror there, never in the user's real one.
		acfg.OpencodeDir = filepath.Join(expandHome(*stateDir), "opencode-sessions")
	}
	if acfg.GooseDir = getenv("COMEBYE_GOOSE_MIRROR_DIR"); acfg.GooseDir == "" && *stateDir != defaultStateDir() {
		acfg.GooseDir = filepath.Join(expandHome(*stateDir), "goose-sessions") // as for OpenCode's
	}
	acfg.OpenclawDir = openclawDir
	if acfg.Configured() {
		var err error
		if arch, err = acfg.OpenDeferred(); err != nil {
			log.Fatalf("archive: %v", err)
		}
		log.Printf("archive: final transcript copies go to %s", *archiveDir+*archiveS3)
		if w := acfg.RecipientWarning(); w != "" {
			log.Printf("archive: warning: %s", w)
		}
	}
	if err := releaseFlagError(*noAuth, *releaseRepo, *releaseHost, *releaseUp, *releaseSim, *addr, !*ledgerOn, strings.TrimSpace(*hubURL) != ""); err != nil {
		log.Fatal(err)
	}
	provEntries, err := provision.ParseToolEntries(provisionCfgs.vals...)
	if err != nil {
		log.Fatalf("-provision-config: %v", err)
	}
	if err := provisionFlagError(*noAuth, provisionCfgs.String(), *provisionHost, *addr, !*ledgerOn, strings.TrimSpace(*hubURL) != "", insecureTestPeers); err != nil {
		log.Fatal(err)
	}
	var provCfg provhub.ProvisionConfig
	if len(provEntries) > 0 {
		var tools []*provision.Tool
		for _, e := range provEntries {
			c := expandHome(e.Config)
			if st, err := os.Stat(c); err != nil || st.IsDir() {
				log.Fatalf("-provision-config %q: not a file", c)
			}
			bin := e.Bin
			if bin == "" {
				bin = strings.TrimSpace(*provisionBin)
			}
			tools = append(tools, &provision.Tool{Bin: expandHome(bin), Config: c, Real: *provisionReal, MaxUSDHour: *provisionMax, MaxHosts: *provisionHosts})
		}
		provision.NameTools(tools)
		provCfg.Tool, provCfg.Extra = tools[0], tools[1:]
		if *provisionReal {
			log.Printf("provision: the real create path is ON: the app can build hosts that cost money (at most $%.2f an hour each)", *provisionMax)
		} else {
			log.Printf("provision: dry-run only: the app's Add host plans and walks the stages but creates nothing (-provision-create turns the real path on)")
		}
		for _, t := range tools {
			log.Printf("provision: this host is a provisioner (config %q: %s, worker tool %s, config %s); the hub may ask it for credentials' presence and prices", t.Name, t.Provider, t.Bin, filepath.Base(t.Config))
		}
	}
	if h := strings.TrimSpace(*provisionHost); h != "" {
		if err := provisionHostError(h, *hostName, fl.HasPeer); err != nil {
			log.Fatal(err)
		}
		provCfg.Host = h
		log.Printf("provision: the default provisioner is the peer %s", h)
	}
	deployCmd, err := releaseDeployCmd(*releaseDeploy, *releaseRepo, *releaseHost, *releaseSim)
	if err != nil {
		log.Fatal(err)
	}
	if len(deployCmd) > 0 {
		log.Printf("release: deploy command loaded: %s (%d argument(s) not shown)", filepath.Base(deployCmd[0]), len(deployCmd)-1)
	}
	var relCfg rollout.ReleaseConfig
	switch {
	case *releaseSim:
		// A simulated -hub-only peer is upgraded with its hub, as the real one is
		// (it reports with_hub), so it does not "upgrade" itself.
		relCfg = rollout.ReleaseConfig{Tool: &release.Simulated{}, Upgrade: !(*hubOnly && !*ledgerOn), Simulated: true, Runner: rollout.SimulatedUpgrade{}}
		log.Printf("release: SIMULATED (canned results, nothing runs)")
	default:
		relCfg = rollout.ReleaseConfig{Upgrade: *releaseUp, DryRun: *releaseDry, DeployCmd: deployCmd, DeployLabel: strings.TrimSpace(*releaseDepLbl), Canary: strings.TrimSpace(*releaseCanary)}
		if h := strings.TrimSpace(*releaseHost); h != "" {
			// The hub asks that peer to tag; it must be a peer we know now.
			if err := releaseHostError(h, *hostName, fl.HasPeer); err != nil {
				log.Fatal(err)
			}
			relCfg.Host = h
			log.Printf("release: the app tags releases through the peer %s (dry run here %v; the peer has its own flag)", h, *releaseDry)
		}
		if r := strings.TrimSpace(*releaseRepo); r != "" {
			repo := expandHome(r)
			if st, err := os.Stat(filepath.Join(repo, ".git")); err != nil || st == nil {
				log.Fatalf("-release-repo %q: not a git checkout", repo)
			}
			relCfg.Tool = &release.Script{Source: releaseScript, Repo: repo}
			log.Printf("release: the app may tag releases from %s (dry run %v)", repo, *releaseDry)
		}
		if *releaseUp {
			log.Printf("release: the app may upgrade this host (dry run %v)", *releaseDry)
		}
	}
	if relCfg.Upgrade {
		if exe, err := os.Executable(); err == nil {
			relCfg.Bin = exe
		}
	}
	srv := server.New(server.Config{
		Release:        relCfg,
		Provision:      provCfg,
		Version:        buildVersion(),
		Archive:        arch,
		ArchiveSources: acfg.Sources(),
		OpencodeDir:    acfg.OpencodeDir,
		GooseDir:       acfg.GooseDir,
		Drivers:        drivers,
		Stream:         stream,
		Throwaway:      *throwawayRoot,
		Usage: server.UsageConfig{Off: !*usageOn, Interval: *usageEvery, Sources: usageSources(acfg.Sources()),
			// Codex's plan limits, read only where codex is installed.
			LimitReaders: []server.LimitReader{&codexlimits.Reader{}}},
		RecallIndex: (&archive.Config{Index: *recallIndex}).IndexPath(),
		ArchiveShip: archiveShip(arch != nil, acfg, *archiveWorkers, *addr, expandHome(*stateDir), (&archive.Config{Index: *recallIndex}).IndexPath()),
		Steward:     stewardPass(expandHome(*stewardConf), *addr, expandHome(*stateDir)),
		Addr:        *addr,
		AllowLogins: logins,
		// Checked again by ListenAndServe, so a library caller cannot
		// end up open by accident either.
		InsecureNoAuth:       *noAuth,
		AllowHosts:           server.SplitHosts(allowHosts...),
		PublicURL:            strings.TrimRight(strings.TrimSpace(*publicURL), "/"),
		PagesURL:             strings.TrimRight(strings.TrimSpace(*pagesURL), "/"),
		ReadLines:            1000,
		TestMode:             *testMode,
		TestArchiveAfter:     *testArchive,
		TestStillNeededAfter: *testNeeded,
		TestParkAfter:        *testPark,
		TestSummaryEvery:     *testSummary,
		Summary:              server.SummaryConfig{URL: *summaryURL, Model: *summaryModel, KeyFile: expandHome(*summaryKeyFile)},
		TestAgentsReady:      *testReady,
		PasskeyGate:          gated,
		Push:                 pushSvc,
		Presence:             presence,
		AutoTodo:             autoCfg,
		Fleet:                fl,
		// Images sent from the app, for agents on this host to read.
		UploadDir:   filepath.Join(expandHome(*stateDir), "uploads"),
		LaunchRoots: launchRootList(*launchOn, launchRoots),
		// Workers' worktrees: <root>/<repo>/<branch>, or <root>/<host>/
		// <owner>/<repo>/<branch> with -worktree-layout=origin.
		WorktreeRoot:   expandHome(*worktreeRoot),
		WorktreeLayout: *worktreeLayout,
		ScratchDir:     *scratchDir,
		TmpLimit:       tmpLimit,
		ScratchEvery:   *scratchEvery,
		TmpMaxAge:      *tmpMaxAge,
		// The handoff ledger, roles and handoff-template.md.
		StateDir:               expandHome(*stateDir),
		GPGWatch:               *gpgWatch,
		GPGLifetime:            envDuration("COMEBYE_GPG_LIFETIME", 0), // throwaway checks only; never longer than 8 h
		RepoHealth:             repoHealth,
		NoLedger:               !*ledgerOn,
		Upstream:               upstream,
		AgentToken:             agentToken,
		CoordinatorDir:         expandHome(*coordDir),
		CoordinatorResetTokens: *resetTokens,
		CoordinatorArgs:        parseKindArgs(coordArgs),
		StatusLineExe:          statusLineExe(),
		DefaultKind:            checkKind("-default-kind", strings.ToLower(strings.TrimSpace(*defaultKind))),
		AllowedKinds:           parseKinds("-allowed-kinds", allowedKinds),
		AllowCap:               allowCap,
		WhoIs:                  localAPI,
		SelfRegister:           *selfRegister,
		HubOnly:                *hubOnly,
		RelayBlocked:           *relayBlocked,
		QuietAfter:             *quietAfter,
		LoopNudgeAfter:         *loopAfter,
		LoopNudgeAgain:         *loopAgain,
		AgentGoneAfter:         *agentGone,
		ParkSuggestAfter:       *parkSuggest,
		ParkMode:               *parkMode,
		LandTurnTimeout:        *landTurn,
		AutoRemove:             *autoRemove,
		LockErr:                lock.Err,
	}, client, manager)
	if allowCap != "" {
		log.Printf("tagged peers admitted through Tailscale Serve with capability %s (agent role only; self-registration %v); Serve needs --accept-app-caps=%s", allowCap, *selfRegister, allowCap)
	}
	if *announce {
		go announceToHub(upstream, localAPI, *hostName, *announceURL)
	}
	if d := stream.Driver; d != nil {
		changed := make(chan struct{}, 1)
		d.OnChange = func() {
			manager.Refresh()
			select {
			case changed <- struct{}{}:
			default:
			}
		}
		stream.Pi.OnChange = d.OnChange
		d.OnLimits = func(_ string, info claude.RateLimitInfo, at time.Time) { srv.StreamLimits(info, at) }
		d.ExpectSubscription = srv.ExpectSubscription
		d.Scan(context.Background()) // its agents are known before the first request
		go d.Run(context.Background())
		stream.Pi.Scan(context.Background())
		go stream.Pi.Run(context.Background())
		go srv.RunMessages(context.Background())             // messages streamed agents have not taken yet
		go srv.RunStreamHolds(context.Background(), changed) // a host running a streamed agent never stops under it
	}
	go srv.RunWatch(context.Background())   // report, quiet, auto to-do, blocked relay, loop nudge, park suggest, reset
	go srv.RunJanitor(context.Background()) // auto-remove, sweep, archive, auto-park, still needed, reask, scratch, ship
	transcript.DefaultResolver.OpencodeDir = acfg.OpencodeDir
	transcript.DefaultResolver.GooseDir = acfg.GooseDir
	go srv.RunUsage(context.Background())
	go srv.RunSummaries(context.Background()) // the hub's activity summaries: off until the user turns them on
	go srv.RunOpencodeMirror(context.Background())
	if sockPath != "" {
		go srv.RunGooseWatch(context.Background()) // goose: herdr neither starts nor recognises it
	}
	go srv.RunRelease(context.Background()) // rollout (with the catch-up), auto rollout, release sweep
	go srv.RunProvision(context.Background())
	go srv.RunRepoHealth(context.Background())
	go srv.RunOriginPins(context.Background()) // the hub pins labelled projects to their git origin
	go srv.RunGPGWatch(context.Background())   // -gpg-watch: the unlock's 8 h end and the "GPG is locked" item
	go srv.RunPiRefresh(context.Background())  // COMEBYE_PI_REFRESH_PROVIDER: a worker's pi model list from its gateway

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		log.Print("shutting down")
		srv.ShuttingDown()
		lock.Release()
		os.Exit(0)
	}()

	if *healthAddr != "" {
		go func() {
			hs := &http.Server{Addr: *healthAddr, Handler: srv.HealthHandler(), ReadHeaderTimeout: 5 * time.Second}
			log.Printf("health probes (/healthz, /readyz only) on http://%s", *healthAddr)
			if err := hs.ListenAndServe(); err != nil {
				log.Fatalf("-health-addr: %v", err)
			}
		}()
	}
	if *pagesListen != "" {
		if strings.TrimSpace(*pagesURL) == "" {
			log.Fatalf("-pages-listen needs -pages-url: the app frames pages from that origin")
		}
		go func() { log.Fatalf("pages listener: %v", srv.ListenPages(*pagesListen)) }()
	}
	if err := srv.ListenAndServe(); err != nil {
		lock.Release()
		log.Fatal(err)
	}
}

// waitForHerdr blocks until herdr answers on its socket, or fatals when
// the socket exists but herdr cannot be reached (a misconfiguration, not
// a boot race). sleep paces the retries (tests shrink it).
func waitForHerdr(client *herdr.Client, sockPath string, sleep func(time.Duration)) {
	backoff := time.Second
	// A socket file that exists but refuses a connection is also what a
	// herdr looks like in the instant between bind and listen (or a dial
	// that raced the bind), so only a socket that keeps failing is fatal.
	const fatalAfter = 3
	present := 0
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := client.ListAgents(ctx)
		cancel()
		if err == nil {
			return
		}
		if _, statErr := os.Stat(sockPath); !os.IsNotExist(statErr) {
			present++
		} else {
			present = 0
		}
		if present >= fatalAfter {
			log.Fatalf("cannot reach herdr at %s: %v", sockPath, err)
		}
		log.Printf("waiting for herdr at %s (it starts when you connect remotely): %v", sockPath, err)
		sleep(backoff)
		if backoff *= 2; backoff > 15*time.Second {
			backoff = 15 * time.Second
		}
	}
}

// hostList is a repeatable list flag (-allow-host, -launch-root); it
// starts with its environment variable and each value may be
// comma-separated.
type hostList []string

func (h *hostList) String() string { return strings.Join(*h, ",") }

func (h *hostList) Set(v string) error {
	*h = append(*h, v)
	return nil
}

// parseKindArgs turns -coordinator-args values (KIND=ARGS, repeatable or
// ';'-separated) into extra arguments per agent kind. A malformed entry is
// fatal: a silently dropped flag would start agents unexpectedly.
func parseKindArgs(values hostList) map[string][]string {
	out := map[string][]string{}
	for _, v := range values {
		for _, entry := range strings.Split(v, ";") {
			if entry = strings.TrimSpace(entry); entry == "" {
				continue
			}
			kind, args, ok := strings.Cut(entry, "=")
			kind = strings.TrimSpace(kind)
			if !ok || kind == "" {
				log.Fatalf("-coordinator-args %q: want KIND=ARGS, e.g. pi=--auto", entry)
			}
			out[kind] = append(out[kind], strings.Fields(args)...)
		}
	}
	return out
}

// parseKinds turns a comma-separated kind list flag into kinds; one herdr
// does not know is fatal, like a malformed -coordinator-args.
func parseKinds(flagName string, values hostList) []string {
	var out []string
	for _, v := range values {
		for _, k := range strings.Split(v, ",") {
			if k = checkKind(flagName, strings.ToLower(strings.TrimSpace(k))); k != "" && !slices.Contains(out, k) {
				out = append(out, k)
			}
		}
	}
	return out
}

func checkKind(flagName, k string) string {
	if k != "" && !slices.Contains(herdr.LaunchKinds, k) {
		log.Fatalf("%s: %q is not an agent kind (%s)", flagName, k, strings.Join(herdr.LaunchKinds, ", "))
	}
	return k
}

// launchRootList expands the -launch-root values (default ~/code); nil
// when launching is off.
func launchRootList(on bool, roots hostList) []string {
	if !on {
		return nil
	}
	var out []string
	for _, v := range roots {
		for _, r := range strings.Split(v, ",") {
			if r = strings.TrimSpace(r); r != "" {
				out = append(out, filepath.Clean(expandHome(r)))
			}
		}
	}
	if len(out) == 0 {
		out = []string{expandHome("~/code")}
	}
	var abs []string
	for _, r := range out {
		if filepath.IsAbs(r) {
			abs = append(abs, r)
		} else {
			log.Printf("ignoring -launch-root %q: not an absolute path", r)
		}
	}
	return abs
}

func splitLogins(s string) []string {
	var out []string
	for _, l := range strings.Split(s, ",") {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// accountHome is the account's home directory from the password database,
// whatever $HOME says ("" when it cannot be read).
func accountHome() string {
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), "/"))
		}
	}
	return p
}

// getenv reads a COMEBYE_* variable, falling back to its pre-rename
// HERDRPHONE_* name (logged once) so existing env files keep working.
func getenv(key string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	legacy := "HERDRPHONE_" + strings.TrimPrefix(key, "COMEBYE_")
	v := os.Getenv(legacy)
	if v != "" {
		if _, seen := warnedLegacy.LoadOrStore(legacy, true); !seen {
			log.Printf("%s is deprecated; rename it to %s", legacy, key)
		}
	}
	return v
}

var warnedLegacy sync.Map

// listFlag is a repeatable string flag whose default comes from the
// environment: the first use on the command line replaces the default.
type listFlag struct {
	vals []string
	set  bool
}

func (l *listFlag) String() string {
	if l == nil {
		return ""
	}
	return strings.Join(l.vals, ",")
}

func (l *listFlag) Set(v string) error {
	if !l.set {
		l.vals, l.set = nil, true
	}
	l.vals = append(l.vals, v)
	return nil
}

func nonEmpty(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return []string{s}
}

func envOr(key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}

func envFloat(key string, def float64) float64 {
	if v := getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
			return f
		}
		log.Printf("ignoring %s=%q: not a positive number", key, v)
	}
	return def
}

func envBool(key string, def bool) bool {
	if v := getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
		log.Printf("ignoring %s=%q: not a boolean", key, v)
	}
	return def
}

// testRunsEvery is how often the host looks for test runs starting or ending (internal/testruns.Watch): a run shows
// within this. Test mode (the browser tests) looks every 500 ms.
// testModeHelp is -test-mode's help (main_test.go checks it names what the mode loosens).
const testModeHelp = "browser tests and the dev server only, never on a real hub: the app polls every 300 ms instead of every 3 to 20 s, a down peer is retried every 2 s at most instead of 30 s, the hub's background loops (sweep, janitor, archive, release, origin checks) tick in seconds, the to-do list, page publishing and approvals have no per-minute limit, automatic rollouts default to off, passkeys and GPG unlock accept a localhost origin, and a test approval action is offered"

func testRunsEvery(testMode bool) time.Duration {
	if testMode {
		return 500 * time.Millisecond
	}
	return 10 * time.Second
}

// defaultStateDir is $XDG_STATE_HOME/comebye, else
// ~/.local/state/comebye.
// version is stamped by release builds (-ldflags "-X main.version=v1.2.3").
var version = ""

// buildVersion reports the release version, else the module version that
// go install recorded, else "dev" for a plain checkout build.
func buildVersion() string {
	if version != "" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// defaultSocketPath is the -sock default: COMEBYE_SOCK, then herdr's own
// HERDR_SOCKET_PATH (set inside herdr panes, so a comebye started there
// finds that herdr), then herdr's default location.
func defaultSocketPath() string {
	if v := getenv("COMEBYE_SOCK"); v != "" {
		return v
	}
	return envOrRaw("HERDR_SOCKET_PATH", herdr.DefaultSocketPath)
}

// envOrRaw is envOr for variables outside the COMEBYE_* namespace.
func envOrRaw(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func defaultStateDir() string {
	if x := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, "comebye")
	}
	return "~/.local/state/comebye"
}

// migrateStateDir moves the pre-rename state directory (a sibling named
// herdr-phone) to dir when dir does not exist yet, so the VAPID key and push
// subscriptions carry over and phones keep receiving notifications.
func migrateStateDir(dir string) {
	legacy := filepath.Join(filepath.Dir(dir), "herdr-phone")
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		return
	}
	if fi, err := os.Stat(legacy); err != nil || !fi.IsDir() {
		return
	}
	if err := os.Rename(legacy, dir); err != nil {
		log.Printf("state dir: could not move %s to %s: %v", legacy, dir, err)
		return
	}
	log.Printf("state dir: moved %s to %s", legacy, dir)
}

// retiredFlag is a server flag that does nothing. It is still accepted,
// whatever its value, because an unknown flag stops the server, and a unit
// or a manifest that sets it must keep starting.
type retiredFlag struct{ name, why string }

var retiredFlags = []retiredFlag{
	{"digest-every", "routine hub notices are events, read with comebye log"}, // no backquotes: flag would read them as the value's name
	{"park-retention", "the hub does not remove parked agents by age; a worker's finished session is archived and kept until you remove it"},
}

// defineRetiredFlags accepts each flag of retiredFlags on fs and logs one
// line for each that is set, however often.
func defineRetiredFlags(fs *flag.FlagSet, logf func(string, ...any)) {
	for _, r := range retiredFlags {
		logged := false
		fs.Func(r.name, "ignored: "+r.why, func(string) error {
			if !logged {
				logged = true
				logf("-%s is ignored: %s; remove it", r.name, r.why)
			}
			return nil
		})
	}
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
		log.Printf("ignoring %s=%q: not a duration", key, v)
	}
	return def
}

func envInt(key string, def int) int {
	if v := getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		log.Printf("ignoring %s=%q: not an integer", key, v)
	}
	return def
}

func isLoopbackListen(addr string) bool {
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

// releaseFlagError refuses the release flags in combinations that would
// leave the buttons open. They act as the user with the user's credentials,
// so they are never offered without an identity allowlist: with
// -insecure-no-auth anyone who reaches the port (and the CSRF token, which
// then protects nothing) could tag or upgrade. -release-simulate runs
// nothing, so it may go with -insecure-no-auth (the browser tests do), but
// not with the real flags, and only on loopback.
func releaseFlagError(noAuth bool, repo, host string, upgrade, simulate bool, addr string, noLedger, hasHub bool) error {
	repo, host = strings.TrimSpace(repo), strings.TrimSpace(host)
	real := repo != "" || host != "" || upgrade
	switch {
	case noAuth && real:
		return errors.New("-release-repo / -release-host / -release-upgrade need -ts-allow-login: they cannot be combined with -insecure-no-auth")
	case repo != "" && host != "":
		return errors.New("-release-repo and -release-host together are ambiguous: tag from a clone here, or through a peer's clone, not both")
	case host != "" && (noLedger || hasHub):
		return errors.New("-release-host is for the hub (it keeps the ledger and has no -hub): the peer that owns the clone sets -release-repo")
	case repo != "" && noLedger && !hasHub:
		// As for -release-upgrade below: a host with no ledger is a peer, and
		// the hub-call route to its clone is open on it.
		return errors.New("-release-repo with -ledger=false needs -hub: a host with no ledger is a peer, tagging for its hub")
	case upgrade && noLedger && !hasHub:
		// A host with no ledger is a peer (the hub's upgrade route is open on
		// it); with no hub to ask it, nothing should be reaching that route.
		return errors.New("-release-upgrade with -ledger=false needs -hub: a host with no ledger is a peer, upgraded by its hub")
	case simulate && (real || !isLoopbackListen(addr)):
		return errors.New("-release-simulate is for demos and tests: not with -release-repo, -release-host or -release-upgrade, and only on a loopback address")
	}
	return nil
}

// provisionFlagError refuses the provisioner flags in combinations that would
// leave a cloud-facing route open or make no sense. They act with the user's
// cloud credentials, so like the release flags they need an identity allowlist:
// with -insecure-no-auth anyone who reaches the port could ask. The browser
// tests are the one exception (COMEBYE_TEST_INSECURE_PEERS=1, loopback only).
func provisionFlagError(noAuth bool, cfg, host, addr string, noLedger, hasHub, testInsecure bool) error {
	cfg, host = strings.TrimSpace(cfg), strings.TrimSpace(host)
	switch {
	case cfg != "" && host != "":
		return errors.New("-provision-config and -provision-host together are ambiguous: a hub asks a peer; the peer that holds the credentials sets -provision-config")
	case noAuth && (cfg != "" || host != "") && !(testInsecure && isLoopbackListen(addr)):
		return errors.New("-provision-config / -provision-host need -ts-allow-login: they cannot be combined with -insecure-no-auth")
	case host != "" && (noLedger || hasHub):
		return errors.New("-provision-host is for the hub (it keeps the ledger and has no -hub): the peer that holds the credentials sets -provision-config")
	case cfg != "" && !(noLedger && hasHub):
		return errors.New("-provision-config needs -ledger=false and -hub: a provisioner is a peer, answering its hub")
	}
	return nil
}

// hubOnlyError checks -hub-only against -hub and -ledger. Without -hub it is
// a hub with no herdr, and the ledger is the point of it. With -hub it is a
// peer with no herdr (the in-cluster provisioner pod), which keeps no ledger.
func hubOnlyError(hasHub, ledgerOn bool) error {
	switch {
	case hasHub && ledgerOn:
		return errors.New("-hub-only and -hub: a peer with no herdr (a provisioner pod) keeps no ledger; add -ledger=false, or drop -hub for a hub that hosts no agents")
	case !hasHub && !ledgerOn:
		return errors.New("-hub-only and -ledger=false: the ledger is the point of a hub-only instance")
	}
	return nil
}

// provisionHostError refuses a -provision-host that is not a peer this hub
// knows (a typo, this host itself, a peer not added yet).
func provisionHostError(host, local string, hasPeer func(string) bool) error {
	if !fleet.ValidName(host) || host == local || !hasPeer(host) {
		return fmt.Errorf("-provision-host %q: not a peer of this hub (add the peer first; this host is %s)", host, local)
	}
	return nil
}

// releaseDeployCmd parses -release-deploy-cmd. The command runs as this
// server's user on the user's click, so it must name its program by absolute
// path (no PATH lookup), runs without a shell, and belongs on the host that
// owns the release clone: not on a hub that tags through -release-host (the
// peer holds it), and not with -release-simulate.
func releaseDeployCmd(spec, repo, host string, simulate bool) ([]string, error) {
	argv := strings.Fields(spec)
	switch {
	case len(argv) == 0:
		return nil, nil
	case strings.TrimSpace(repo) == "":
		return nil, errors.New("-release-deploy-cmd goes with -release-repo: the host that tags runs the deploy (on a hub that uses -release-host, set it on that peer)")
	case strings.TrimSpace(host) != "":
		return nil, errors.New("-release-deploy-cmd and -release-host together: the peer that owns the clone runs the deploy; set it there")
	case simulate:
		return nil, errors.New("-release-deploy-cmd cannot be combined with -release-simulate")
	case !filepath.IsAbs(argv[0]):
		return nil, fmt.Errorf("-release-deploy-cmd: the program %q must be an absolute path", argv[0])
	}
	return argv, nil
}

// releaseHostError refuses a -release-host that is not a peer this hub knows
// (a typo, this host itself, a peer not added yet): the button would
// otherwise fail at the first click.
func releaseHostError(host, local string, hasPeer func(string) bool) error {
	if !fleet.ValidName(host) || host == local || !hasPeer(host) {
		return fmt.Errorf("-release-host %q: not a peer of this hub (add the peer first; this host is %s)", host, local)
	}
	return nil
}

// parseAutoTodo reads -auto-todo: a comma list of detectors, or off.
func parseAutoTodo(spec string, blockedAfter, questionAfter time.Duration) (server.AutoTodoConfig, error) {
	var cfg server.AutoTodoConfig
	for _, k := range strings.Split(spec, ",") {
		switch k = strings.ToLower(strings.TrimSpace(k)); k {
		case "", "off", "none":
		case "blocked":
			if blockedAfter <= 0 {
				return cfg, fmt.Errorf("-auto-todo-blocked-after must be positive")
			}
			cfg.Blocked = blockedAfter
		case "question":
			if questionAfter <= 0 {
				return cfg, fmt.Errorf("-auto-todo-question-after must be positive")
			}
			cfg.Question = questionAfter
		default:
			return cfg, fmt.Errorf("unknown detector %q (want blocked, question, or off)", k)
		}
	}
	return cfg, nil
}

// usageSources are the session directories the token counting scans: the
// same ones the archive and the recall index cover.
func usageSources(in []archive.Source) []usage.Source {
	var out []usage.Source
	for _, s := range in {
		out = append(out, usage.Source{Kind: s.Kind, Root: s.Root})
	}
	return out
}

// stewardPass is the janitor's steward stage's setup (internal/server/steward.go):
// nil without -steward. The child `comebye steward pass` reaches this server
// (its address and state directory, for the agent token).
func stewardPass(conf, addr, stateDir string) *server.StewardPass {
	if conf == "" {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		log.Printf("steward: the steward stage is off: %v", err)
		return nil
	}
	if _, err := os.Stat(conf); err != nil {
		log.Printf("steward: %v (the stage runs anyway and logs each failed pass)", err)
	}
	return &server.StewardPass{Bin: exe, Config: conf, Env: []string{"COMEBYE_STATE_DIR=" + stateDir, "COMEBYE_URL=http://" + addr}}
}

// archiveShip is the janitor's ship stage's setup (internal/server/archiveship.go):
// nil where no archive is set up. The child `comebye archive` gets the archive
// settings this server was given (as flags or environment), the index this
// server reads, and this server's address and state directory for the ledger.
func archiveShip(on bool, c archive.Config, workers bool, addr, stateDir, index string) *server.ArchiveShip {
	if !on {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		log.Printf("archive: the ship stage is off: %v", err)
		return nil
	}
	env := []string{
		"COMEBYE_ARCHIVE_ENCRYPTION=" + c.Encryption, "COMEBYE_ARCHIVE_DIR=" + c.Dir, "COMEBYE_ARCHIVE_S3=" + c.S3,
		"COMEBYE_ARCHIVE_S3_CREDENTIALS=" + c.S3Credentials, "COMEBYE_ARCHIVE_RECIPIENT=" + c.Recipient,
		"COMEBYE_HOST_NAME=" + c.Host, "COMEBYE_OPENCODE_MIRROR_DIR=" + c.OpencodeDir, "COMEBYE_GOOSE_MIRROR_DIR=" + c.GooseDir,
		"COMEBYE_RECALL_INDEX=" + index, "COMEBYE_STATE_DIR=" + stateDir, "COMEBYE_URL=http://" + addr,
	}
	return &server.ArchiveShip{Bin: exe, Env: env, Workers: workers}
}

// statusLineExe is this binary's path, for the status line Claude agents
// start with (#158); empty when it cannot be found.
func statusLineExe() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	return exe
}

// startOpenClaw connects to the OpenClaw gateways listed in conf (default
// <stateDir>/openclaw.json, when it exists); the caller adds their
// sessions to the agent list through the OpenClaw driver. A gateway that is down or not yet paired shows as one card
// saying so; the server keeps trying.
func startOpenClaw(conf, stateDir, mirrorDir, version string, manager *state.Manager) []*openclaw.Gateway {
	if conf == "" {
		conf = filepath.Join(stateDir, "openclaw.json")
		if _, err := os.Stat(conf); err != nil {
			return nil
		}
	}
	cfg, err := openclaw.LoadConfig(expandHome(conf))
	if err != nil {
		log.Printf("openclaw: %v (no OpenClaw sessions will show)", err)
		return nil
	}
	if len(cfg.Gateways) == 0 {
		return nil
	}
	keyFile := expandHome(cfg.DeviceKey)
	if keyFile == "" {
		keyFile = filepath.Join(stateDir, "openclaw", "device.key")
	}
	id, err := openclaw.LoadIdentity(keyFile)
	if err != nil {
		log.Printf("openclaw: device key: %v (no OpenClaw sessions will show)", err)
		return nil
	}
	if mirrorDir == "" {
		mirrorDir = openclaw.DefaultDir()
	}
	mirror := &openclaw.Mirror{Dir: mirrorDir}
	var out []*openclaw.Gateway
	for _, gc := range cfg.Gateways {
		token, err := openclaw.ReadToken(expandHome(gc.TokenFile))
		if err != nil {
			log.Printf("openclaw %s: token: %v (skipped)", gc.Name, err)
			continue
		}
		g := &openclaw.Gateway{
			Name:     gc.Name,
			Client:   &openclaw.Client{URL: gc.URL, Token: token, Identity: id, Version: version},
			Mirror:   mirror,
			Recent:   time.Duration(gc.RecentHours) * time.Hour,
			OnChange: manager.Refresh,
			KeepFile: filepath.Join(stateDir, "openclaw", gc.Name+"-sessions.json"),
		}
		go g.Start(context.Background())
		log.Printf("openclaw %s: connecting to %s as device %s", gc.Name, gc.URL, id.DeviceID()[:12])
		out = append(out, g)
	}
	return out
}

// newStream is this host's drivers of streamed agents: holders in
// $COMEBYE_HOLDERS_DIR, else <state-dir>/holders; comebye's pinned claude and
// the host's own pi ($COMEBYE_CLAUDE_BIN and $COMEBYE_PI_BIN override them: the
// fakes, in the dev harness and the browser tests). A throwaway or test hub runs the holders'
// service itself; a real host installs comebye-agents.service.
func newStream(stateDir, addr string, inProcess bool, manager *state.Manager) server.StreamConfig {
	dir := os.Getenv("COMEBYE_HOLDERS_DIR")
	if dir == "" {
		dir = filepath.Join(stateDir, "holders")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	// The agent's own comebye CLI finds this host's comebye.
	env := []string{"COMEBYE_URL=http://" + net.JoinHostPort(host, port), "COMEBYE_STATE_DIR=" + stateDir}
	d := claude.New(claude.Options{
		Dir: dir,
		Bin: func() string {
			if b := os.Getenv("COMEBYE_CLAUDE_BIN"); b != "" {
				return b
			}
			return claude.BinPath(os.Getenv)
		},
		Env: env,
	})
	p := pi.New(pi.Options{
		Dir: dir,
		Bin: func() string {
			if b := os.Getenv("COMEBYE_PI_BIN"); b != "" {
				return b
			}
			return server.FindExec("pi")
		},
		Path: server.AgentPath,
		Env:  env,
	})
	sc := server.StreamConfig{Driver: d, Pi: p, Unit: holderUnit}
	if inProcess {
		sc.Daemon = func(ctx context.Context) error {
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			return holder.Daemon(ctx, holder.DaemonOptions{Dir: dir, Exe: exe})
		}
	}
	return sc
}
