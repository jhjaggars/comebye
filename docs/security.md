# Security model

**This app is a remote shell in a browser.** Sending a prompt to a coding
agent is, in practice, arbitrary command execution on the host as your user.
Treat access to it like SSH access to that machine.

- **Loopback only.** The server listens on
  `127.0.0.1`. The only intended
  path from your phone is Tailscale Serve, which terminates HTTPS and is
  reachable only from inside your tailnet.
- <a id="tagged-nodes-through-serve"></a><a id="tagged-nodes-and-the-peer-listener"></a>**Tagged nodes through Serve
  (opt-in).** With `-ts-allow-cap`, a tagged node holding that app capability
  from a tailnet grant is admitted on the main listener, through Serve run with
  `--accept-app-caps`. The role: the
  forwarded agent only, [limited as below](#what-a-tagged-worker-reaches), a
  registered peer (or one announcing itself), `/api/*` only, and no login,
  token or host name it claims counts.
  - **Identity:** Serve's `Tailscale-App-Capabilities` header must hold the
    capability, and tailscaled's WhoIs on the address in `X-Forwarded-For` must
    show a tagged node that holds it too. Serve replaces both headers, so a
    tailnet node cannot forge them. WhoIs answers are cached for 30 s. A grant
    removed from the policy stops the header as soon as the hub's tailscaled
    sees it.
  - **The trade-off:** a **local process on the hub**
    can forge both headers on the loopback port, the same way it can forge
    `Tailscale-User-Login`. This adds no new power: forging the login already
    gets it the user role, while this gets it only the agent role, and only as
    a node that really holds the grant.
  - **Admission needs two things:** the capability (in the header and in
    WhoIs's answer), and a registered peer whose address is that very node
    (and that carries the peer's tag, if one was recorded). A tagged VM that
    nobody registered gets 403.
  - **Self-registration** (`-peer-self-register`, off by default) lets such a
    node add *only itself*: the announced URL must be its own node, `https`
    under `*.ts.net`; names are unique; repeating it is a no-op; it is logged
    and recorded as `added_by tag:worker@<node>`. It can never remove or alter
    a peer; removal is the user's alone. Note what registration grants: the
    hub sends a peer its prompts and trusts its agent list, so tag (and
    self-register) only machines you control.
  - **Removed:** releases up to v0.5.x could also open a plain-HTTP "peer
    listener" on its tailnet IP (`-peer-listen`, port 8742, with
    `-ts-allow-tag`). Tags alone no longer admit anything; the capability is
    the only way in. Delete the tailnet grant to that port and the hub's
    firewall opening for it.
  - **Reach:** the grant's `ip` block lets those nodes reach the hub's Serve
    port, so they can load the static UI shell if the capability header is
    missing (for example Serve lacks the flag). They still get no API.
  - Requests with a login, or without the capability, are handled as if this
    feature were off.
- <a id="what-a-tagged-worker-reaches"></a>**What a tagged worker reaches.**
  A worker VM may run code you would not trust with the rest of your fleet, and
  its identity comes from WhoIs, so these limits hold even against a malicious
  worker. Agent routes refuse a tagged node unless they are opened to it
  (403 `worker_forbidden`), so a new route starts closed. The rule for the
  routes that are open: **a tagged worker may reach only its own host's
  entries.** One check (`mayTouch` in `taggedscope.go`) answers it for every
  handler. Who may call each route is one table (`internal/server/policy.go`):
  a test (`TestEveryRouteHasAPolicy`) fails on a route that has no entry there,
  and another (`TestEveryRouteOpenToATaggedWorkerIsListed`) fails when a route
  opens to a tagged node without its entry saying so and why. What is open, in
  words:
  - **Its own bookkeeping:** `POST /api/report`, adding a to-do, `whoami`,
    `version`, the playbook, the agent and host lists (the slim view, never
    `?full=1`), the roles, a GPG or push approval for its own host (and
    withdrawing its own), the passkey list (names, no secrets), and sending its
    own last message to the To do list.
  - **Prompts,** direct or queued, only to a recorded coordinator on any host
    and to agents on its own host (403 `prompt_forbidden`). This is how a worker
    reaches its coordinator. Coordinators should treat these prompts as data.
  - **Reads limited to its own host.** `GET /api/ledger` gives other hosts'
    entries in outline (no brief, report, mark, checks or plan), plus the report
    of any entry one of its host's entries waits on, and no plans.
    `GET /api/archived` lists only its host's archived sessions.
    `GET /api/ledger/{id}/hubcheck` and `GET /api/inspect` answer only for its
    host's entries and agents (403 `read_forbidden`), so the hub never runs
    checks on another host for it. `GET /api/queue` lists prompts to or from its
    host, and it can withdraw only those it queued. `GET /api/todos` and
    `/api/todos/{id}` show items created on its host or waiting on an agent
    there (others: 404). Settings: its own host's only.
  - **Pages:** it publishes Pages, and sees and changes only its own host's. It
    files a Page only on its own host's handoffs, and a to-do or review it adds
    may name only a Page it sees.
  - **Everything else is refused:** other agents' output and transcripts on any
    host, its own panes included; plans, in any form: it cannot attach a
    decision set to a plan or file a Page on one (403 `worker_forbidden`), since
    a plan's set holds it and its Page is what its workers build from; handoffs,
    on any host (they could start an agent elsewhere, and `--after` pastes other
    workers' reports into the new prompt); landings; marks and sweeps; model
    switches; closing to-dos; the host's scratch cleanup. A coordinator role
    recorded for a pane on a tagged node counts for nothing, since any process
    there can name that pane. Keys, answers, images and removals remain the
    user's alone.

  The routes a tagged worker reaches, from the table:

<!-- docgen:tagged generated by go generate ./docs (tools/docgen) from internal/server/policy.go; do not edit -->

| Method | Path | What it reaches | How the handler keeps it there |
| --- | --- | --- | --- |
| GET | `/api/version` | no other host's work in the answer | no host data |
| GET | `/api/whoami` | no other host's work in the answer | the caller itself |
| GET | `/api/playbook` | no other host's work in the answer | static text |
| GET | `/api/agents` | its own host's | the slim view |
| POST | `/api/agents/{target}/prompt` | its own host's agents and the coordinators | promptGuard: its own host's agents or a coordinator |
| GET | `/api/hosts` | no other host's work in the answer | host names and health |
| POST | `/api/peers/announce` | its own host's | a tagged node registers itself only |
| POST | `/api/hosts/{host}/agents/{target}/prompt` | its own host's agents and the coordinators | promptGuard: its own host's agents or a coordinator |
| GET | `/api/settings` | its own host's | settingsGuard: its own host's |
| GET | `/api/hosts/{host}/settings` | its own host's | settingsGuard: its own host's |
| GET | `/api/ledger` | its own host's | taggedEntries: its own host's in full, other hosts in outline |
| GET | `/api/archived` | its own host's | its own host's rows |
| GET | `/api/inspect` | its own host's | its own host's agents |
| GET | `/api/ledger/{id}/hubcheck` | its own host's | its own host's entries |
| POST | `/api/report` | its own host's | its own entry |
| POST | `/api/queue` | its own host's agents and the coordinators | promptGuard's rule: its own host's agents or a coordinator |
| GET | `/api/queue` | its own host's | taggedQueue: prompts to or from its own host |
| DELETE | `/api/queue/{id}` | its own host's | what its own host queued |
| POST | `/api/todos` | its own host's | no plan; Pages it sees; waits on itself or a coordinator |
| POST | `/api/approvals` | its own host's | its own host only |
| GET | `/api/passkeys` | no other host's work in the answer | names, no secrets |
| POST | `/api/approvals/{id}/withdraw` | its own host's | what it asked for |
| POST | `/api/todos/from-last` | its own host's | its own last message only |
| GET | `/api/todos` | its own host's | todoVisible: its own host's items |
| GET | `/api/todos/{id}` | its own host's | todoVisible: its own host's items |
| POST | `/api/pages` | its own host's | its own Pages; no plan; its own host's handoffs |
| GET | `/api/pages` | its own host's | pageWho.sees: its own host's |
| GET | `/api/pages/{id}` | its own host's | pageWho.sees: its own host's |
| GET | `/api/pages/{id}/preview` | its own host's | pageWho.sees: its own host's |
| PUT | `/api/pages/{id}/thumbs` | its own host's | pageWho.mayChange: its own host's |
| GET | `/api/pages/{id}/thumb` | its own host's | pageWho.sees: its own host's |
| DELETE | `/api/pages/{id}` | its own host's | pageWho.mayChange: its own host's |
| POST | `/api/pages/{id}/note` | its own host's | pageWho.sees: its own host's |
| POST | `/api/pages/{id}/edit` | its own host's | pageWho.mayChange: its own host's |
| POST | `/api/pages/{id}/images` | its own host's | pageWho.mayChange: its own host's |
| GET | `/api/roles` | no other host's work in the answer | to find its coordinator |

<!-- /docgen:tagged -->

  What this leaves open: a worker can still put text in front of a coordinator
  by prompt, in a to-do or in its report. Its brief and any report it waits on
  are visible to it by design.
- <a id="searching-transcripts"></a>**Searching transcripts.** `/api/recall/*` reads
  the index: every session the hub indexed, tool output included. Those routes are
  the user's alone, with no agent level at all, except `POST /api/recall/query`, the
  `comebye recall` CLI's one route. The plaintext index must never reach a worker, so a
  tagged node gets 403 on every one of them, the query route included. The query route
  admits the agent role, and on a peer it forwards an agent's question to the hub, so an
  agent on any untagged host can search every host's sessions. Before, only an agent on a
  host that built its own index could, by reading the file. Other agents' output is still
  untrusted text when `recall` shows it: it is a prompt-injection route, as it was through
  the local file. The usual limit applies: a local process on the hub can read the file
  anyway. The server opens the index with `sqlite3 -readonly -safe`, in
  a process per query with a 3 s limit and at most two at once, and checks path values
  against an allowlist. It does not log queries. Answers are `no-store`, and the app
  keeps no query or transcript text in browser storage (it remembers filters; a query
  does appear in the browser's history, through the URL). Messages go through the same
  sanitizer as chat; tool arguments and output are only ever text nodes. Secret-looking
  text is [masked when indexed](archive.md#what-the-index-keeps), which limits what a
  shoulder-surfer or a snapshot sees and is not access control.
- <a id="reading-other-agents"></a>**Reading other agents' output.** Output and
  transcripts (`/output`, `/transcript`, the subagent transcript, bare or under
  `/api/hosts/{host}/`, and so `comebye read`) hold tool output and possibly
  secrets. The user reads any. An agent reads those **on its own host**, and an
  agent recorded as a **coordinator** on the hub reads any host's. A tagged node
  reads none. Any other request gets 403 `read_forbidden`. The rule is applied
  on the hub, since a peer with `-hub` forwards its agents' reads there; the hub
  then calls the peer as itself, with none of the caller's claims. A coordinator
  must be recorded: the Coordinator preset or the app's "Make coordinator" does
  it, and one you started by hand reads only its own host until then.
  **Limitation, inherited and not widened (issues #3 and #4):** for an untagged
  agent this is a guard rail, not a boundary. The pane and host it is judged by
  are self-asserted, so a process with the agent token can claim a coordinator's
  pane, and any local process can forge the identity header on the loopback
  port or read the session files directly. A worker on the same host as your
  other agents is not contained by it. For a real boundary, run the work on a
  tagged worker VM, where none of those claims count.
- **Identity allowlist.** Tailscale Serve adds a `Tailscale-User-Login`
  header to every request it proxies from a tailnet device and strips any
  client-supplied copy. With `-ts-allow-login`, only the listed logins get
  through; other tailnet users, tagged devices (which carry no user
  identity; see above for how they can be admitted, never as the user), and
  Funnel traffic are rejected with 401, and the app shows a
  "Not authorized" message. Matching is case-insensitive. The server
  refuses to start with an allowlist unless it listens on loopback, since
  any other client could forge the header. There are no passwords, tokens
  or login endpoints; static assets (the UI shell) are served without auth
  and every `/api/*` call requires an allowed login.
- **Cross-site requests are rejected.** The identity header is ambient,
  like a cookie, so the server wraps everything in Go's
  `http.CrossOriginProtection` (checks `Sec-Fetch-Site`/`Origin`) and
  requires `Content-Type: application/json` on POSTs. A web page the phone
  visits cannot drive your agents through Serve. A GET to `/api/*` that the
  browser marks `Sec-Fetch-Site: cross-site` is refused too (a GET can make
  the hub run git or `gh`, or hold an event stream open). Every response carries
  `Cross-Origin-Opener-Policy: same-origin`.
- **Text from an agent is labelled, and cannot pose as the hub.** Agents run
  as you, so the hub tells their words apart. A prompt an agent sends to
  another agent (`comebye prompt`, and the queue) is refused when a line of
  it starts like a hub message (`Comebye (hub notice)`, `Comebye (hub relay)`,
  however spaced or dressed), and every such prompt reaches the target as
  `From agent NAME (host/pane), not the user and not the hub: ...`. All text typed
  into a pane has its control and escape characters removed (newline and tab
  stay), so it cannot act as keys. A to-do an agent files can wait on that
  agent or a coordinator only; the hub never relays an answer an agent
  recorded as "the user's own". Landing, cancelling a landing and the landing
  queue are the user's or a recorded coordinator's; a request with no pane
  header is not a coordinator's. Plans and handoffs act only for their owner
  or a coordinator (`ownerOrCoord`, ownership.go): a plan's Page (`publish
  --plan`), size, issue and cancelling are its owner's (its creator, or its
  shepherd once building; its planner may also file the Page), and a
  handoff's release, cancel, loop and standing role are its requester's, its
  plan owner's or its own worker's; the user and a recorded coordinator may
  do any of them, and a request with no pane header owns nothing (from the
  user's own terminal, outside a herdr pane, the CLI sends these as the user
  when `COMEBYE_LOGIN` is set; the origin gate still refuses that login from
  an agent's processes, and inside a herdr pane only an explicit `--login`
  acts as the user). A request as the user from an agent's pane is refused
  on whichever host the pane runs: the CLI sends its pane and host with the
  login, and the hub looks the pane up on its own host, on the host the CLI
  names and on the node Tailscale Serve relayed the request from (WhoIs,
  which the request cannot choose). An agent a holder runs
  (`internal/holder`, [below](#held-agents)) has no herdr pane: its holder
  removes the `HERDR_` variables and sets `COMEBYE_AGENT_ID` (`held-` and
  twelve hex digits, never equal to a pane id, which always has a colon), and
  the CLI, the origin gate and the steward treat it as they treat
  `HERDR_PANE_ID`. A held agent is always an agent: a request as the user
  that names one, or comes from a process a held agent started (its parents'
  environments are read, so dropping the variable does not hide it), is
  refused 403 `agent_origin` on every host, with no lookup of whether it
  runs. The one exception is a throwaway hub (`comebye serve -throwaway
  ROOT`, which refuses to start on the real hub's home, state, address or
  credentials) whose holders directory lies under ROOT: it ignores held
  agents that are neither its own nor its peers', so a held agent can run the
  test and browser suites, which act as the user of the hub they start.
  `-test-mode` alone does not do this. Once a plan
  is building, an agent cannot file another Page as its Page. Resuming a
  parked agent, `archived restore --resume` included, is the user's alone.
  An answer is passed on as the user's only when the user gave it (in the
  app, or as the user role): a review verdict, a decision set's choice or
  note, and a set's submit that an agent recorded, a coordinator included,
  are labelled with that agent's name wherever the hub passes them on (the
  Page's publisher, the agent waiting on the set, a plan's shepherd), and a
  choice an agent made is not relayed by the hub itself (`giverOf`,
  attribution.go). A choice keeps whose it is until it changes.
  Deploying is the user's alone too, checked by the hub with one rule
  (`deployUserOnly`, deploygate.go): a landing that carries a deploy
  (`comebye land --deploy`) is refused for every agent, a recorded
  coordinator included (403 `deploy_user_only`), and the approval records
  the deploy, so the CLI tells the worker to deploy only when the hub
  recorded it. `comebye upgrade` asks this host's server first
  (`POST /api/upgrade/permit`) and installs nothing when refused: the user
  sends it with `--login` (or `COMEBYE_LOGIN` outside a herdr pane), and an
  upgrade the app starts runs with a one-time permit (single use, 15 minutes,
  held only in the server's memory and that run's environment). As
  elsewhere, this stops a well-meaning agent, not one that downloads and
  installs a binary itself.
  **Limitation:** the pane header is still
  self-asserted (see above), so an agent that claims a coordinator's pane can
  still record an answer or a landing; the hub does not pass such an answer on
  as the user's. Per-agent identity is what closes the rest.
- **`-ts-allow-login` is required.** Without it the API would be
  unauthenticated and every device on your tailnet could drive your agents,
  so the server refuses to start unless you also pass `-insecure-no-auth`
  (local testing only; it logs a warning).
- **DNS rebinding is blocked.** Every request (UI and API) must be
  addressed to `localhost`, a loopback IP, a `*.ts.net` name (what
  Tailscale Serve forwards) or a name listed with `-allow-host`; anything
  else gets 421. Otherwise a web page in a browser on the host could
  re-resolve its own domain to `127.0.0.1` and, being same-origin with the
  loopback port, drive your agents with a forged identity header.
- <a id="health-probes"></a>**Health probes are the one unauthenticated API.**
  `GET /healthz` and `/readyz` (see [Health probes](setup.md#health-probes))
  answer without a login and on any `Host` header, so a kubelet can probe the
  pod IP. They are read-only, do no network I/O and say nothing but the version,
  whether the hub is hub-only, and `ok`/`fail` per check (never a path, host
  name, peer or count). The only side effect is a small file written and removed
  in the state directory, at most once every 5 s however often they are hit. A
  failing check tells a caller that the volume is unwritable or the lock lost,
  which is operational, not secret. `-health-addr` opens a **second listener**
  that serves only these two paths: bind it to the pod network, not to a
  tailnet interface you do not control, and note that nothing on it is checked
  against a login, so it must never be pointed at the main handler.
- <a id="single-hub-lock"></a>**One server per state directory.** `hub.lock`
  (mode 0600, holding the holder's pid, machine name, `-host-name`, listen
  address and times) is an integrity guard against two servers overwriting each
  other's ledger and to-dos, not an access control: anything that can write the
  state directory can already replace every file in it. Where `flock` is
  honored (a local filesystem, Longhorn RWO) it is exact; on storage that does
  not carry it between machines a heartbeat lease (20 s) backs it up, so a
  second hub on another machine is refused for as long as the first keeps
  writing. See [One server per state directory](setup.md#one-server-per-state-directory).
- <a id="state-directory-backups"></a>**State directory backups are secrets.**
  The directory holds `vapid.pem` (the Web Push signing key: whoever has it can
  send notifications to every subscribed phone), `agent-token` (the local CLI's
  token), the ledger and to-dos (prompts, reports, questions you were
  asked), and `push-subscriptions.json`. A tarball of it is as sensitive as the
  directory: create it mode 0600, store it encrypted (or on storage only you can
  read), and exclude `hub.lock`. A restore needs the same care: extract into a
  directory only the server's user can read (mode 0700). A hub in a container
  keeps the same rule as on a host: the main listener stays on loopback
  (with `tailscaled` as a sidecar sharing the pod's network namespace, Serve is
  its only client), so no `Service` or `Ingress` should point at it.
- <a id="local-users-are-trusted"></a>**Local users are trusted, except where a
  passkey gates.** Any process on the same host can connect to the loopback
  port and forge the identity header, and to the hub it is then the user. That
  includes every agent, since agents run as you. It can do anything the user
  role can that no passkey gates: send keys, answer dialogs, launch, mark and
  keep sessions, answer to-dos, tag releases and upgrade hosts. It can also give
  the app's confirmations itself, because a tap in the app is just another
  request carrying that same header. A passkey is what it cannot forge: the
  private key stays on your phone or security key. So a passkey guards:
  - **the GPG unlock**, always: a host checks the assertion against the passkeys
    it pinned at setup ([below](#gpg-unlock-in-the-app-slice-3-of-issue-3));
  - **adding a second passkey**, always: it needs an approval from an existing one;
  - **the actions in the hub's `-passkey-gate`** (off by default): pushing a
    branch, adding a peer, removing a peer, and removing sessions (confirming a
    removal, or a direct remove). Each needs your passkey every time, for that
    exact action ([Passkey gates](#passkey-gates-slice-5-of-issue-3)).

  **The limit on the hub's own host:** the hub keeps its passkey list and its
  approvals in its state directory, as files your user can write. An agent on
  the hub's host can add a passkey of its own to that list and approve its own
  gated calls, or restart the hub without `-passkey-gate`. The gates hold
  against agents on other hosts, and against a mistake by any agent; on the
  hub's host they hold only while no agent there turns on them. Run the hub
  where no agent runs (`-hub-only`, see [setup](setup.md#a-hub-with-no-herdr-containers-kubernetes))
  for them to hold everywhere. Do not run this on a shared multi-user machine.
- **Agents get a restricted role, not a boundary.** The `comebye` CLI
  authenticates with the local agent token (`<state-dir>/agent-token`,
  0600, compared in constant time; a wrong token is refused, never treated
  as the user). That role may read (other agents' output
  [within its rule](#reading-other-agents)), hand off, prompt, mark, sweep (which only marks, with
  its own generated reason, workers whose checks show nothing to lose; never a
  coordinator or the caller itself), add and read to-do items (any agent), and,
  for a recorded coordinator only, answer, finish or drop them, and nothing else (no keys, answers, launches, removals or
  their confirmation, and no peer changes). This role keeps a well-behaved
  coordinator inside the workflow. It is not a boundary. An agent with a shell
  can read the token, run git itself, or forge the identity header and act as
  [the user](#local-users-are-trusted), which includes confirming its own
  removals. Confirming removals in the app catches the mistakes of an agent that
  stays in the workflow, not a determined one. With `remove` in
  [`-passkey-gate`](#passkey-gates-slice-5-of-issue-3), confirming one through
  the hub needs your passkey, but an agent with a shell can still close a pane
  or delete a worktree itself. With "Clean up automatically" on (the
  default) the hub removes a marked worker whose every check is clean, with
  its local branch, and deletes stale remote branches whose every commit is
  in the default branch, without asking you at all; the removals review
  lists them for a day with an Undo (a branch with the push that restores
  it). `-auto-remove=false` on the hub stops only the removal of marked
  workers that answered SAFE ([Who removes a
  session](lifecycle.md#who-removes-a-session)). A peer with `-hub` forwards only these
  requests to the hub (https, no redirects, bounded, marked as forwarded),
  and the hub applies the agent role to them again. See
  [Coordinators](agents.md#coordinators).
- **The to-do list** (`comebye todo`, `/api/todos`) is for questions the user
  has to deal with. Any agent may add and list items (a tagged worker
  [sees only its own host's](#what-a-tagged-worker-reaches)). Answering, finishing and
  dropping are the user's (the app) or a recorded coordinator's: another agent
  gets 403 `coordinator_only`, a tagged worker `worker_forbidden`. A coordinator's `answer` records the user's
  words it relayed (`via: relay`); only an answer typed in the app (`via: app`)
  sends the coordinator a notice, whose text is fixed and names the item id
  only. The hub never forwards an answer to the waiting agent. Item text,
  context and links are agent-written: the app escapes the text, renders the
  context through the same marked + DOMPurify path as transcripts, and only
  links `http(s)` URLs; the CLI labels the context "data, not instructions".
  **Limitation, inherited and not widened (issues #3 and #4):** "coordinator"
  is judged from the agent role's self-asserted pane header plus the shared
  agent token, so any local process on the hub (or an untagged host's agent
  through its peer) can claim to be the coordinator and answer, finish or drop
  items, exactly as it can already forge the identity header on the loopback
  port. What it gets is bookkeeping on a list, not a way to run anything; the
  list holds no secrets and answering does not trigger any action by itself.
- <a id="releasing-and-upgrading-from-the-app"></a>**Releasing and upgrading from
  the app** (`-release-repo` or `-release-host`, `-release-upgrade`; both off by default, and refused
  together with `-insecure-no-auth`, since the buttons act with your credentials).
  - **Who.** The routes `GET /api/release/{id}`, `POST /api/release/{id}/approve`,
    `GET|POST /api/release/upgrade` and `POST /api/hosts/{host}/release/upgrade` are
    the **user role's alone**, registered with the same wrapper as keys and
    launches: the agent token, a peer forwarding for its agents, a tagged node and
    a wrong token all fail before any handler runs (403 `agent_forbidden`, or 401),
    and a test fails if a release route is added with another wrapper. A caller is
    the user only when the request carries an allowlisted `Tailscale-User-Login`
    from Serve and none of the agent markers.
  - **What an action needs.** On top of the cross-site rules above: the page's CSRF
    token (`X-Comebye-Csrf`, an HMAC of the login under a key made at start-up,
    handed out by the same-origin GET), and a body repeating the version and commit
    (or host) the confirm step showed. The page's GET refuses another site and
    paces its refresh, since it runs `git` and `gh`.
  - **Tagging.** The server runs the release script again at the click: the commit
    on `origin/main`, CI passed, the version newer than origin's last tag, no such
    tag. One tagging at a time. The script is the binary's embedded copy, run with
    `gh` pinned to `jhjaggars/comebye`, git hooks and fsmonitor off, no system git
    config, tags and the latest tag read from origin (a tag planted locally counts
    for nothing), and origin (fetch and push URL, after any `insteadOf`) required to
    be that repository. It uses your global git config on purpose (that is where
    your credentials and signing key are). A tagging a restart interrupted becomes
    `failed` at start-up, and a failed push removes its local tag, so it can be tried again.
  - **Upgrading.** A hub upgrades a host only for a tagged item whose release build
    it has just seen pass (this needs `-release-repo` on the hub), with an exact
    version (never `latest`, `--from-source` or `--force`). A peer is asked by the
    hub, on your click, over `POST /api/release/upgrade`; that route is **only for
    a hub calling its peer**: it needs the hub-call marker the hub's own calls carry
    (no browser path sets it) and a host that keeps no ledger, so on a hub it is
    refused outright. The marker is not authentication, only a guard: whoever can
    forge the login can add it.
  - **What an agent can do.** Raise the item, and only a recorded coordinator may:
    it fixes a version and a full commit id and nothing else is acted on. The title
    is the server's (`Release vX (abc1234)?`), the facts shown are the server's own
    check, and the item's context stays untrusted text. Answering, finishing or
    dropping the item as a coordinator approves nothing. An agent can still squat a
    version with an open item until you drop it.
  - **Audit.** Every action goes to the ledger's audit log and the journal. The log
    is **not tamper-proof against agents**: they run as the same OS user and can
    edit the ledger file, and the result of an upgrade is read from a record file in
    the state directory that they can write too (a forged "running" record also
    blocks an upgrade for 15 minutes).
  - **Limitations, inherited and not widened (issues #3 and #4).** Anything that can
    present your login can do these: a local process forging the header on the
    loopback port, and also a process on **any untagged peer host**, which can call
    the hub's Serve URL (Serve stamps your login on it) without the forwarded
    marker. The CSRF token does not stop it, since the same GET hands it out.
    What bounds it: the tag must be a CI-green commit of `main` and newer than the
    last release, and an upgrade needs a tagged release with a passed build. And an
    agent with a shell can run `git push` of a tag or `comebye upgrade` itself, as it
    always could, so the harness rule against agents pushing tags still matters.
  - **Provisioning (Add host).** A peer started with `-provision-config` (one or
    several worker configs, each its own subprocess and credentials) runs
    the worker tool for two read-only questions, which credentials it holds and its
    price list, and the hub (`-provision-host`) relays them to the app. The
    credentials never leave that peer: the answers carry only `present` or `missing`
    and a profile or gateway name, and the hub decodes them into fixed types,
    bounds them and scrubs anything shaped like a key, token, account id or email
    before it caches or shows them. The routes are the user role only (an agent
    token, a peer forwarding for an agent and a tagged node get 403; a table test
    walks them), the peer answers only the hub's own call (the same
    `X-Comebye-Hub-Call` guard as release tagging; `ProxyHost` refuses the ops) and
    only on a host with no ledger, a peer started without the role answers 404, and
    the one route that makes the hub ask again (`POST /api/provision/refresh`) needs
    the CSRF token and is limited to one forced refresh per 20 s. Both flags refuse
    `-insecure-no-auth`. The tool runs as a subprocess with an allow-listed
    environment, argv built from validated values (no shell), its own process group
    and a timeout. This slice makes no cloud write: the AWS identity it uses needs
    only the read actions in `tools/worker/iam/readonly-policy.json`, and as for
    tagging, an agent running on the provisioner as the same unix user can still
    read that profile directly, which is why it should be a dedicated narrow one.
  - **Tagging through a peer** (`-release-host NAME` on the hub; the peer sets
    `-release-repo`). Then **the peer, not the hub, holds the git and `gh`
    credentials** and the clone; the hub holds none for releases and runs no
    script. The trust path is *you → the hub's page → the hub → that peer*:
    - The hub checks everything the user does (user role, CSRF token, confirm
      body, the item's state, one tagging at a time) before it asks, and only a
      user click on an item a coordinator raised ever causes a call. It asks over
      the existing fleet connection with three hub-only ops, `release-check`,
      `release-tag` and `release-build` (`POST /api/release/check`, `POST
      /api/release/tag`, `GET /api/release/build`).
    - The peer answers them only for **the hub's own call**: the user role (the
      hub device owner's login from Serve, so a wrong or foreign login is 401), the
      hub-call marker `X-Comebye-Hub-Call` (set by the hub's `CallHost` and by no
      browser forward; `ProxyHost` refuses these ops), and a host with no ledger.
      A browser, an agent token, a peer forwarding for its agents and a tagged
      node are refused (403 `agent_forbidden` or `hub_only`, 401), and a host that
      keeps the ledger (a hub) refuses them outright. Tests cover each.
    - The peer **does not trust the hub's judgement**: it validates the version and
      the 40-character commit again, then runs the same embedded script with all
      its checks (commit on `origin/main`, CI green, newer than origin's last tag,
      tag absent, origin pinned) and the same pins on `gh`, hooks and git config.
      Its audit lines (`release.tagged`, `release.failed`, `release.dry_run`) go to
      its journal; the hub's log records the same event with the peer as its
      host. A peer's dry-run flag is its own. The peer refuses a check while it
      is tagging (they share the clone), and the hub's page does not ask one then.
    - **Deploying** (`-release-deploy-cmd`, an operator-chosen command on the
      release host) is a second hub-only op pair, `release-deploy` and
      `release-deploy-status` (`POST`/`GET /api/release/deploy`), behind the same
      guard. A request sends only a version (`vMAJOR.MINOR.PATCH`) that is appended
      to the configured argument list, never a program or a shell string. The peer
      re-checks that the version's Release build passed before it starts, runs one
      at a time, and audits `deploy.request`. What the command can do is whatever
      the operator wired: a deploy-capable credential widens what the release
      host's user can do from "tag comebye" to "change that deployment", which is a
      reason to give the release peer its own OS user (below).
    - A tag that went through while its answer was lost is reconciled by the hub:
      an item the user approved, failed, whose tag is on origin at exactly the
      item's commit (read by the peer's `--check`) becomes tagged, with a
      `release.reconciled` audit line. It adds no way to tag, only a record.
    - The hub does not trust the peer's answer more than it must: a check about
      another commit is refused, a dry run that reports a push is a failure, a link
      that is not an `https://github.com/` URL is dropped, and a run with no stated push is a failure.
      A compromised peer can of course lie about CI, which the hub shows, and it
      holds the credentials anyway: **the peer's account is the release boundary**.
    - Limitation, same as upgrades: the hub-call marker is a guard, not
      authentication. Whoever can present the hub device owner's login to the
      peer, and add the header, can call these ops directly (a local process on the
      peer forging the login header on its loopback port; a host that can reach the
      peer's Serve URL with that login). That is bounded by the script's checks
      above and is no wider than what the peer's account could already do with the
      same credentials.
  - **Optional hardening: the release peer is its own OS user.** The simple setup
    (your own comebye on the host holds the clone) is fine for a single user, and
    is what the docs start from; this is for when you want the credentials out of
    your agents' reach. The marker does not authenticate the hub, so on a host where
    agents run as the user that owns the credentials, a forged call to the peer's
    loopback port, or just reading `~/.config/gh`, `~/.ssh` and the clone, gets a
    tag with no click. Run a second comebye there as a dedicated account with its
    own home (mode 700), `-hub`, `-release-repo` on its own clone, its own
    `-host-name`, port and Serve name, and only a repo-scoped `gh` token and push
    credential that only it can read; the hub's `-release-host` names that peer.
    The agents' comebye on the host keeps no `-release-repo`. What remains is the
    loopback port: the script's checks (a CI-green commit of `main`, newer than the
    last tag, origin pinned) still bound a forged call, and the credentials are out
    of the agents' reach. Setup steps are in `docs/releasing.md`.
  - **The checkout.** `git` and `gh` run in `-release-repo` (on the hub, or on the
    `-release-host` peer) with that host's user's credentials,
    and anyone who can write that directory can write its `.git/config`. Give it a
    **dedicated clone** that no agent works in (not a worktree host or an agent's
    checkout); the pins above close the easy routes, not an agent with write access
    to the same account's files. `-release-simulate` (demos and browser tests)
    runs nothing, is loopback-only and cannot go with the real flags; the page says
    SIMULATED when it is on.
- **Never use Tailscale Funnel**, and do not put another reverse proxy in
  front of it.
- **Key input is whitelisted** (esc, enter, arrows, ctrl+c, and similar,
  plus the single characters 1-9, y and n for answering dialogs). No other
  printable characters; free text goes through the prompt endpoint, which
  herdr refuses while the agent is blocked (and the app holds back while a
  transcript question is pending).
- **Push endpoints are restricted.** The server POSTs to whatever endpoint
  a browser subscribed with, so endpoints must be `https` on the default
  port at a known push service (FCM, Mozilla, Apple, WNS), and the
  outbound dialer refuses private, loopback, link-local and CGNAT
  (tailnet) addresses after DNS resolution, with no redirects. Push
  payloads are encrypted end to end; logs show only the push service
  origin, never the endpoint path.
- **A hub is not an open proxy.** It only contacts the peers named in
  `-peers`, or added by the user through the peer registry
  (`comebye peer add`: user role only, tailnet hosts only), https only (no
  redirects followed, no proxy from the environment), and only for the per-agent calls on
  `/api/agents/<target>/…` (`output`, `transcript`, `prompt`, `keys`,
  `dialog`, `answer`, `image`) and the per-host launch calls on
  `/api/launch/…`, with a fixed set of query parameters, size-capped
  bodies and responses, and timeouts. An
  unknown `{host}` is a 404. None of the browser's headers are forwarded.
  The hub's own allowlist, cross-origin protection and JSON-only POST rule
  apply before anything is proxied, and every peer applies its own again.
  Anyone allowed on the hub can drive every peer.
- **Launching is confined to the launch roots.** Directory listings and
  launches resolve the path (symlinks included) and refuse anything
  outside `-launch-root` with 403, without saying whether it exists;
  relative paths are refused. Agent kinds are limited to the ones herdr
  supports and that are installed (or running) on the host, and agent
  names to herdr's `[a-z][a-z0-9_-]{0,31}`. `-launch=false` turns it off.
- Static files are served with a restrictive Content-Security-Policy
  (same-origin scripts only, no inline script, no remote images),
  `X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`.
- **Agent text is untrusted.** Markdown from transcripts is parsed with
  [marked](https://github.com/markedjs/marked) and the resulting HTML is
  always passed through [DOMPurify](https://github.com/cure53/DOMPurify)
  with a small allowlist: no script, style, iframe, form, image or SVG
  elements, no event-handler, style or id attributes, only `http(s):` and
  `mailto:` links (opened with `rel="noopener noreferrer"`), and only
  read-only task-list checkboxes. Raw HTML tags outside a short list of
  formatting tags are shown as text; images are shown as links. Both
  libraries are vendored in `web/vendor/` at pinned versions, copied byte
  for byte from the npm tarballs with their hashes recorded in
  `web/vendor/README.md` (checked by `go test`), and served from the app's
  own origin; nothing is loaded from a CDN.
- **Voice input** ([docs/speech-to-text.md](speech-to-text.md)) adds one word
  to the policy: `script-src 'self' 'wasm-unsafe-eval'`. It allows compiling
  WebAssembly (the speech runtime) and nothing else; `eval` and
  `new Function` stay blocked, and `connect-src`, `worker-src` and the rest
  are unchanged. The audio is transcribed in the browser and goes nowhere. The
  files it needs are served only by exact pinned name, were checked against
  pinned SHA-256s when fetched, and no `Permissions-Policy` is sent, so the
  microphone is not blocked.

See [SECURITY.md](../SECURITY.md) for the threat model and how to report a
vulnerability.

## Passkeys and approvals (slice 1 of issue #3)

The hub keeps the user's passkeys (`passkeys.json` in its state directory:
credential id, public key, RP ID hash, a name, the time; **no secret**). A
passkey approves an action with its own user verification (Face ID, Touch
ID, a security key's PIN); what an approval unlocks on a host is a later slice.
What this slice fixes:

- **Any passkey, but PRF is required.** A registration without `prf.enabled`
  and a result is refused (`no_prf`). The message names Apple Passwords
  passkeys as ones that do PRF and where to turn them on in iOS; security keys
  with `hmac-secret` do too, and the hub checks nothing about the maker (the
  AAGUID is stored, never checked). Bitwarden's stored passkeys do not answer
  PRF yet, so they are refused. The hub cannot see the PRF output, so this is
  a check on an honest client; the real enforcement is that a host's setup
  cannot make its blob without PRF, and there is no design without it: a
  secret that a passkey's signature merely released would sit on the hub or
  the host, and a copy of their disks would then give up the passphrase with
  no passkey at all.
- **The RP ID is the hub's host name** (its `*.ts.net` name, the one the app
  is opened on), recorded with the first passkey. The hub refuses to register
  on any other name; an address is refused, and `localhost` is allowed only
  under `-test-mode`.
- **Checks, in code (`internal/passkey`, no dependency):** client data type,
  challenge and https origin; attestation `none`; the RP ID hash; flags UP and
  UV; ES256 on P-256 (the point must be on the curve); the signature over
  `authData || SHA-256(clientData)`. Synced passkeys report counter 0, so the
  counter is checked only when the stored and the new value are both above 0.
  Replay protection is a nonce in the request, a 120 s expiry and a single use;
  three failed tries kill a request.
- **Who can ask.** Only the user changes passkeys or answers an approval (user
  role, plus the CSRF token). An agent or a host may file a `gpg-unlock`
  request for **its own host only**, and read the public keys (a host pins
  them). The to-do item's wording is the server's: an agent's subject is kept
  only when it is exactly a key fingerprint line ("Unlock GPG key <hex>"),
  otherwise the server's own wording is used. A gpg approval is answered only
  when its request id is a host's own (`gu_...`); any other is refused and no
  sealed key is stored for it. "Not now" (closing the item) denies the
  request and is the user's alone: an agent's `todo done` or `todo drop` on
  an approval item, a coordinator's included, is refused (403
  `approval_user_only`) and the request stays pending. "Not now" quiets every
  agent's refiling of an approval for ten minutes, the `auto` flag or not. A second
  passkey needs an approved `passkey-add` approval from an existing one.
- **The hub's check is a first filter.** A host must check the assertion
  itself against the passkeys it pinned during setup; a hub that is compromised
  can add passkeys to its own list, not to a host's.
- The pending requests, challenges and assertions are in `approvals.json`
  (public by design; the sealed key a browser may attach is opaque to the hub).

## GPG unlock in the app (slice 3 of issue #3)

The Set up and Unlock cards (To do, kind `approval`) are the browser's half of
`comebye gpg` (`web/unlockcrypto.js`; the formats are in `internal/gpgunlock`).
The page checks what it can of the host's signed request (the hub's challenge is
the hash of that very request, the host key's signature where the browser has
Ed25519), asks the passkey (with user verification) for a PRF output with a salt that names the host and
its keys, derives K from the PRF output, seals K to the request's one-use key
and posts the assertion and the sealed K. At setup it also encrypts the typed
passphrase under K and posts that blob.

- **One blob per passkey.** Each passkey has its own PRF secret, so its own K,
  and a blob made under one K opens with that passkey only. The host keeps one
  blob per pinned passkey (`gpg-blobs.json`, by credential id; the format, its
  AAD of host and keygrips, and the crypto are the same for each) and opens the
  one the answer's credential id names. A pinned passkey with no blob here is
  refused with "passkey NAME has no passphrase stored on HOST". A host set up
  before this has a single `gpg-blob.json` that does not say whose it is: the
  first unlock whose K opens it (and whose passphrase signs) files it under
  that passkey and removes the old file. `comebye gpg status` lists which
  pinned passkeys unlock.
- **The request names its passkeys (`creds`).** The host's signed request
  lists the credential ids that may answer it: for an unlock, the pinned
  passkeys with a blob (every pinned one while only the old single blob is
  there); for a first setup, every pinned passkey; for an add, only the
  passkey being added. `creds` is under the host key's signature and inside
  the challenge, so the hub cannot widen it: the page builds
  `allowCredentials` from the request it checked (the card says which
  passkeys can answer), and the host refuses a passkey its request did not
  name. A request from before `creds` still allows any pinned passkey.
- **Adding a passkey types the passphrase once more.** `comebye gpg setup`
  on a host that already has a blob pins the hub's list again (the same
  fingerprint check) and files "Add a passkey to GPG unlock on HOST"
  (`gpg-add-passkey`): the set-up exchange, answered only by the new passkey,
  whose blob is stored under it alone after the test signature passes. It
  does not need the old passkey at hand. A passkey can be dropped from one
  host with `comebye gpg remove-passkey` (its blob and its pin).
- **Locking, resetting and removing a passkey are the user's alone.**
  `comebye gpg lock`, `reset` and `remove-passkey` change the host's
  unlock without a passkey, so each asks the host's server first
  (`POST /api/gpg/permit`) and changes nothing when refused. The hub applies
  the same rule as deploys (`userAlone`, deploygate.go): any agent, a
  recorded coordinator included, gets 403 `gpg_user_only`, and the login
  from an agent's pane `agent_origin`. As elsewhere this stops a
  well-meaning agent, not one that deletes the files or reloads gpg-agent
  itself.
- **The hub relays and keeps nothing secret.** The passphrase, K and the PRF
  output never leave the page in the clear; the hub sees the assertion, the
  sealed K (it holds no key to open it) and, once at setup, the ciphertext blob,
  which it passes to the host and does not store. A hub whose *code* is changed
  can still serve JavaScript that copies the passphrase or K (see the plan's
  limit above); this slice does not close that.
- **The host decides.** It checks the request, the passkey it pinned, the
  assertion and the sealed K again, and a request is spent on its first try. A
  wrong passphrase at setup or at an add stores nothing.
- **Nothing is left in the page.** The passphrase is read from its box once
  the passkey has answered and the box is emptied; the PRF output and K are zeroed
  after use. Nothing goes to storage, a draft or the DOM (checked by
  `tools/uitest/gpgunlock.mjs`).
- **The unlock lasts a fixed 8 hours.** The card says so and has no picker.
- **The host key's fingerprint is compared once**, at setup: the card shows the
  one computed from the request; the terminal printed the one it made. (An
  add shows it again, for the same check.)

What a second passkey changes:

- **Each added passkey is one more key to each host it is added on.** Anyone
  who can use it with user verification can unlock GPG there for 8 hours. It
  is opt-in, per host and per passkey.
- **The host's pins are what count.** Removing a passkey in the app
  (Settings, Passkeys) does not stop it unlocking a host that pinned it: run
  `comebye gpg remove-passkey` there too, or `comebye gpg setup` again, which
  re-pins the hub's current list and deletes the blob of any passkey no longer
  on it.
- **A security key** (with `hmac-secret`) keeps its secret on the key: a touch
  and its PIN each time. It is stronger than a synced passkey, but it is one
  key: lose it and remove it from each host.
- **A synced passkey** (Apple Passwords in iCloud Keychain) keeps its secret
  end-to-end encrypted, and each use asks for Face ID or Touch ID on the
  device that has it.
- **Bitwarden, once it answers PRF for stored passkeys** (not as of this
  writing, so the hub refuses them): the passkey's secret, and its PRF secret,
  live in the vault under the master password. Its "user verification" can be
  just an unlocked vault, so an unlocked extension may approve without a fresh
  biometric, and a vault export or someone with the master password and the
  second factor has the passkey too. Turn on the master-password reprompt for
  that passkey item and keep the vault timeout short.

## When GPG is locked: the triggers (slice 4 of issue #3)

Two things ask for a passkey, and they share one item per host.

- **The host's watcher, inside the comebye server** (`-gpg-watch`; see
  [setup.md](setup.md#gpg-unlock-with-a-passkey); it replaced the
  `comebye gpg watch` daemon). It sweeps at start and at each expiry, so an
  unlock ends at its fixed 8 hours and a restart cannot extend it; under it,
  gpg-agent's `max-cache-ttl 28800` (written by setup, checked by the server
  at start) ends a preset passphrase even while comebye is down. It does not
  poll: it looks when one of this host's agents starts or stops working or
  being blocked (the server's own agent events), when an unlock or a request
  lands, and when its standing request is due for renewal. If the key is
  locked **and an agent is working or blocked on this host**, it files the
  request (`POST /api/approvals`, for its own host only, in process on the
  hub, through the hub link on a peer). An idle host files nothing.
- **A worker**, whose signed commit failed, runs `comebye gpg unlock`.

One item per host, three ways: the host remembers the request it filed
(`gpg-filed.json` in the state directory, no secret in it) and neither the
watcher nor `gpg unlock` files another while it waits (the request lasts
120 s); the hub replaces a pending request of the same action and host rather
than adding one; and after an unanswered request the watcher waits 10 minutes
before asking again. When the key becomes unlocked, by a passkey (the hub closes
the item) or by any other means such as pinentry, the watcher calls
`POST /api/approvals/{id}/withdraw` and the item closes itself. The host's agent
may withdraw only its own host's request, and a request being answered is not
withdrawn. This changes nothing about what is trusted: a request is still
checked by the host against the passkeys it pinned, and a withdrawal only
removes a prompt.

## Passkey gates (slice 5 of issue #3)

The hub's `-passkey-gate` (`COMEBYE_PASSKEY_GATE`) lists the actions that need
your passkey each time: `push`, `peer-add`, `peer-remove` and `remove`, or
`all`. It is empty by default, and it is a flag: no API call changes it.

- **Bound to the exact action.** A gated call without an approval answers 428
  `approval_required` and opens an approval for the action's text, which the
  server writes from the request it is about to run, never from anything an
  agent says:

  ```
  push HOST REPO BRANCH TIP REMOTE-URL
  peer-add NAME URL[,URL...] [tag=TAG]
  peer-remove NAME
  remove AGENT[,AGENT...] [discard=AGENT@TIP,...] [working]
  ```

  The app shows that text and asks for the passkey. The caller sends the same
  call again with the header `Approval: ID`, and the hub writes the text again
  from the retry: it runs only for an approval of that exact text, approved,
  unspent and fresh (120 s to answer, three tries, one use). A call from the
  CLI or an agent also files a to-do of kind `approval`, so you find it in To
  do. With no passkey registered a gated call is refused (409 `no_passkeys`);
  it never runs ungated.
- **`push`** (`comebye push request`; see [the API](api.md)): the hub reads,
  on the worktree's host, the branch, its tip, the remote and its push URL, the
  commits against the base and the diffstat, and the item shows them. Once you
  approve, that host runs one plain `git push REMOTE TIP:refs/heads/BRANCH` of
  the tip you saw: never forced, never retried, and nothing runs if the URL
  changed. A default branch and an https URL are refused. Your SSH agent still
  signs the push itself; comebye holds no key. Nothing runs while you are
  away: the approval expires after two minutes, and a push the SSH agent does
  not sign within 60 s is stopped.
- **`peer-add` and `peer-remove`** gate `POST /api/peers` and
  `DELETE /api/peers/{name}`. A peer's URLs and tag are in the text, since the
  tag changes what the peer may do.
- **`remove`** gates confirming marked removals and a direct remove. The text
  names each session, each one whose work is discarded with the tip you
  reviewed, and whether working sessions close.

What the gates do not cover:

- **Doing the thing directly.** A gate binds what the hub runs. An agent with a
  shell can still run its own `git push` with the same SSH agent (whose prompt
  cannot say which push it signs), close a pane or delete a worktree; on the
  hub's host it can edit `peers.json` too. Keeping agents from that is a
  separate question; a tagged worker VM is the boundary for it.
- **The hub's own host** ([above](#local-users-are-trusted)): `passkeys.json`
  and `approvals.json` are files there, so an agent on that host can add its
  own passkey or approve its own call, or restart the hub with another
  `-passkey-gate`. The GPG unlock does not depend on the hub's list: a host
  trusts only the passkeys it pinned.
- **A peer's own half.** The gate is applied on the hub. A peer runs the
  removal or the push the hub calls it for without asking again, and the
  hub-call marker is not authentication, so a process on a peer can forge that
  call through the peer's loopback port: no more than its shell could do
  already. Give the peer `-passkey-gate remove` too and it refuses a direct
  remove (it keeps no passkeys; removals go through the hub), but a forged hub
  call still goes through.
- **What stays ungated:** keys, dialog answers, launches, marks, model
  switches, to-do answers, releases and upgrades, and the automatic paths:
  "Clean up automatically" and `-auto-remove` (on by default: the hub
  removes a marked worker whose every check is clean, and deletes provably
  stale remote branches) and `-peer-self-register` (opt-in).

## OpenClaw gateways

A host with an `openclaw.json` ([docs/openclaw.md](openclaw.md)) holds two
credentials for each gateway it shows:

- **The gateway's shared token**, read from a file that must be mode 0600.
  comebye refuses a token file that its group or others can read. The token
  is sent only to that gateway, in its `connect` request, and never logged.
- **A device key** (Ed25519, `<state>/openclaw/device.key`, mode 0600, made
  on first start). It signs each connect. A gateway on another machine
  accepts it only after `openclaw devices approve` on the gateway host, and
  `openclaw devices revoke` takes it back.

comebye asks for the operator `read`, `write`, `approvals` and `questions`
scopes, not `admin`. It can read sessions and their history, send prompts,
stop runs, and answer approvals and questions. It cannot change the gateway's
config, its agents or its devices. The gateway lets comebye stop and answer
only runs it started and runs from chat channels, not runs started from
another operator device.

The app's routes for an OpenClaw card are the agent routes it already has
(prompt, keys, dialog, answer, transcript), with the same roles. An agent can
prompt an OpenClaw session the way it prompts another agent. Stopping a run
(keys) and answering an approval or a question are for the user only, as for
a pane.

A session's conversation is mirrored into a file under the state directory,
mode 0600, in Pi's format. The transcript archive encrypts it as it does
other agents' sessions. The mirror only reads the gateway: comebye writes
nothing into OpenClaw's own transcripts.

## Token usage

Each host counts the tokens its agents spend by reading their session files
(`~/.claude/projects`, `~/.pi/agent/sessions`) and keeps **numbers and labels
only**: counts, model names, hours, the session id, the directory and the git
branch. It never copies a message, a prompt or a tool result, so the store
(`usage.json` in the state directory, mode 0600) and the Usage screen need no
secrets check. The hub gathers its peers' counts with a hub-only call
(`GET /api/usage/sessions`, user role, never forwardable by an agent) and
labels them from the ledger; a peer never sees the ledger.

Plan limits (how much of a subscription's five-hour and weekly windows is
used) are kept the same way: `limits.json` in the state directory, mode 0600,
gathered by the hub with a hub-only call (`GET /api/usage/limits`). An
account is stored only as a hash of the provider's account or organisation
id; any field holding an email-shaped string is dropped when a reading is
recorded, when the hub takes a peer's answer and when the file is read back.

Claude's limits come from its documented status line (`rate_limits` in the
JSON Claude Code hands a status line command), and only for the Claude
agents Comebye starts: they start with `--settings` naming a file in
`<state>/statusline/` whose status line is `comebye statusline`. The user's
`~/.claude/settings.json` is never written; the tap reads the user's own
status line command from it (and from the project's `.claude/settings*.json`)
and runs it with the same input, so the user's line is unchanged. The account
comes from `claude auth status --json`: only `loggedIn`, the account or
organisation id (hashed at once), `planTier` and `subscriptionType` are read,
never the email, and no login token or credentials file is opened. The
answer is cached for ten minutes as the hash and the plan. The tap drops its
reading in `<state>/limits-in/` (mode 0600 files) and the server takes it in.

Codex's limits are read by the server itself, and only where `codex` is on
the PATH (no codex, no reader and no error). Every five minutes at most it
starts `codex app-server` and asks `account/rateLimits/read` over its stdio
(JSON-RPC), merging any `account/rateLimits/updated` notification sent
before the server exits; the account is the answer's `accountId`, hashed at
once. `account/read`, which answers an email, is never called. When the
app-server gives nothing it falls back to the newest `token_count` event in
Codex's session logs (`$CODEX_HOME/sessions`, default `~/.codex/sessions`),
whose account is the session's `creator_account_id`: only the session_meta
line and the token_count lines are decoded, never what was said. Codex's
`auth.json` and login tokens are never opened.

Who may read the totals: **you, and a coordinator** (any host; a peer forwards
its coordinator's request to the hub). A worker, a tagged node and an agent
that is not a coordinator get 403: spend is the coordinator's to watch, and a
worker has no use for it. Only you change the price table, and prices are
estimates. `-usage=false` turns the counting off on a host.

## Activity summaries

The hub can summarise what each agent is doing, for you alone (plan
h90faa797c101, slice Q2). It is **off by default**: `summaries.on` in the
hub's settings turns it on, and only you can write the settings.

**What is read.** Once a minute the hub reads each agent's newest messages
through the transcript route it already uses for peers (a local agent's
session file directly), and only when a summary is due: 15 minutes and new
text, about 5k tokens of new text at least 5 minutes after the last summary,
or the agent stopped working (once). An agent with nothing new is never sent.
One call's input is capped at about 5k tokens; the input format and the
prompt are `internal/summary`'s, which masks secrets before it cuts text.

**Where it goes.** The hub decides for every call, from the labels as they
are at that moment, which side the agent's text is on:

| Host, model and project | Counts as | Goes to |
|---|---|---|
| All three labelled personal | personal | the homelab, then Haiku on the hub while the homelab is down |
| Any of them labelled work | work | the homelab, no fallback |
| Any unlabelled, or no labels file | work | the homelab, no fallback |

Each side has its model in the settings (`homelab`, `haiku` or `none`,
default `homelab`). A side set to `none` is not summarised, and neither is
the work side set to `haiku`: the hub's Claude account would be a new place
for a work agent's text. After three homelab failures in a row the homelab
is tried again every 10 minutes; meanwhile personal agents use Haiku on the
hub (`claude -p --model haiku`, no tools, no settings, no MCP servers, no
saved session) and work and unlabelled agents wait.

**The endpoint.** The homelab is an OpenAI-compatible endpoint on the private
network (https on a `*.ts.net` name, such as `https://llm.example.ts.net/v1`;
loopback only for tests). Its address, model name and key come from the
hub's environment alone (`COMEBYE_SUMMARY_URL`, `COMEBYE_SUMMARY_MODEL`,
`COMEBYE_SUMMARY_KEY_FILE`, or the matching flags), never from
`settings.json`, which agents may read; the app can neither set nor see them,
and no answer of the API holds them (a refused address is logged on the hub
only). The key lives in a mode 0600 file, is read at each call, goes only in
the Authorization header, and is scrubbed from any error. Each request asks a
LiteLLM gateway not to log it (`"no-log": true`).

**Seeing it first.** `comebye summaries --dry-run AGENT` (`GET
/api/summaries/preview`, yours alone like the summaries) prints the exact text
that would be sent for an agent and which model it would go to. It is built by
the loop's own code and sends nothing, also while summaries are off.

**Limits.** One homelab call and one Haiku call in flight, 60 s each, and a
daily cap of input tokens (3M by default): at the cap nothing is sent until
midnight and `GET /api/summaries`'s status says why. A peer that does not
answer is skipped within seconds and holds up no one else.

**Who sees a summary.** The results are kept 24 hours in `summaries.json`
(mode 0600) in the hub's state directory, with the agent, its session's id, the time,
the three fields, the model used and its side, and survive a restart.
`GET /api/summaries` serves them to you alone: the policy table refuses
every agent role, coordinators included, and a tagged node and a chat helper.
A summary never goes into anything a worker or a peer can fetch, nor into a
push, a to-do, parking, a sweep, a digest or a prompt; the only thing it is
fed to is the next summary of the same agent's session (as "your previous
summary"). The app's `changed` event of kind `summaries` carries the kind
alone. Every call is counted in usage as role `hub`, purpose `summaries`, by
project and model; the homelab's calls are recorded as model `homelab`,
which has no price, so they carry no dollars and its model name is not shown.

## Published pages

`comebye publish` lets any agent put an HTML or Markdown page on the hub for
you to read in the app. A page is code an agent wrote (it may have read a web
page, a repository or a log on the way), and Tailscale Serve's identity is
ambient, like a cookie: a script that could call `/api/*` from your browser
would be you. So a page never runs as the app:

- **Opaque origin.** Every response under `/p/` carries
  `Content-Security-Policy: sandbox allow-scripts; default-src 'none'; connect-src 'none'; form-action 'none'; ...`
  with no `allow-same-origin`, and the app shows a page only in
  `<iframe sandbox="allow-scripts">`. The page's own scripts run, but with no
  access to the app's cookies or storage, no way to read a response from `/api`
  or from another page (CORS fails, and `connect-src` is `none` besides), no
  fetch, form post, nested frame, popup, or navigation of the top window.
  **Links:** a page cannot open a tab or window itself (no `allow-popups`: security
  review F7 found that `allow-popups-to-escape-sandbox` let one tap open an unsandboxed
  tab that could keep a handle on the app). The script the hub adds to every page it
  serves catches a click on a link to another site (`http:`, `https:` or `mailto:`),
  stops it, and posts `{type:"comebye-open", v:1, url}` to the app. The app takes it only
  from a page frame it loaded, only while the user's click is still live
  (`navigator.userActivation.isActive`), once per activation, with exactly those keys and an
  `http(s)` or `mailto` URL under 2 KB; all it does is show a sheet, "Leaving Comebye",
  with the host in large monospace type, the full URL, and the page's title and publisher,
  and the buttons Open in browser, Copy link and Cancel. Open calls
  `window.open(url, "_blank", "noopener,noreferrer")` from the user's tap in the app, so
  the tab has no opener and no referrer. A page's script can post the message itself,
  but only during a click, and it still only gets the sheet: the user reads the real
  address before anything opens. `#anchor` links stay inside the page. There is still no
  `allow-top-navigation`, `allow-forms`, `allow-modals` or `allow-same-origin`.
  Images and fonts must be `data:` URIs; scripts are inline or from cdnjs.
  `comebye publish` turns an HTML page's relative image references into `data:`
  URIs, reading only beside the page (no `..`, no symlink out) and only images.
  The app's frame has `allow="clipboard-write"` (a page's Copy button works on
  a click; a page can never read the clipboard). A Markdown page's `mermaid`
  fence is drawn by the vendored Mermaid (`/p/_/mermaid.js`, loaded only for a
  page that has one, `securityLevel: "strict"`).
- **The header is on everything under `/p/`:** pages, 404s, auth failures, a
  wrong Host, and any path that matches no route.
- **No CORS, ever.** No page or asset response carries
  `Access-Control-Allow-Origin`. Serve's identity is not a CORS credential, so
  one would let any website you visit read your pages.
- **POSTs stay JSON-only** (and cross-origin-protected) as everywhere else, so
  a page cannot post as you.
- **Who is who.** The publisher shown in the app is the authenticated caller,
  never a field in the body. An agent's id is only claimed (it is the pane id
  the CLI names), and a resumed agent has a new one, so the publisher's id is
  no better proof than the host. The user, a recorded coordinator and any
  agent on the host the page came from add versions to it (publish with
  `--update` or `--key`, edit, images, thumbnails); what an agent can already
  not read (labels, scope) it cannot change. To keep one agent from silently
  overwriting another's work, an agent updating an existing page must name the
  version it started from (`if_version`: 409 `version_required` with the
  current version and the flag; 409 `version_conflict` when old). The agent
  that made the newest version, by id and name, may go on without; the user, a
  coordinator, the app's own paths (chat edit, restore) and a plan's shepherd
  on its plan's page are not asked. Every version keeps the name and id its
  maker claimed (shown in the app's version list); they are claims, not proof.
  Only the user, a recorded coordinator and the publisher (or the agent now on
  its thread after a resume) delete a page, and the page's own chat helper
  edits it (and adds images) only while the user's grant is on. A tagged node
  sees only its own host's pages and changes only those: its pane is only
  claimed, so any caller on that host counts as the same (and may delete). A Page filed on a plan is
  filed by the plan's owner (the agent that made it, or its shepherd), its
  planner, a coordinator or the user; a tagged node files none. Reading a page
  is the user's alone (`/p/`), and an agent reads a body back only for its own
  host's pages unless it is a coordinator.
- **The theme message.** A page cannot read the app's theme, so the app sends
  it: after the frame loads, and again whenever the theme changes, it posts
  `{type: "comebye-theme", scheme: "light" | "dark", tokens: {"--bg": "#101218", ...}}`
  into the frame (`postMessage` with target origin `"*"`, because the frame's
  origin is opaque). It carries colours only (the theme's token names and
  values, as in `web/themes.js`) and nothing about you, the app or the hub. A
  page that does not listen ignores it; one that does should apply only known
  `--` names with colour values and never evaluate the data (the page template
  does exactly that, and falls back to `prefers-color-scheme` without it).
- **Comments (the page-to-app message).** The hub adds a small script to every
  page it serves (the stored page is not changed). When the user selects text,
  it posts `{type: "comebye-selection", v: 1, quote, before, after}` (strings)
  to the app (the same script also sends a clicked link, `comebye-open`: see
  **Links** above). A page is untrusted, so the app checks it rather than believing
  it (`web/app/pages.js`, `pageSelectionMessage`):
  - **Source frame.** The message must come from the exact frame the app
    opened (`e.source === frame.contentWindow`). A nested frame or a popup of
    the page is dropped. `e.origin` is `"null"` for a sandboxed frame, so it is
    only a second check (it must be `"null"` or the pages origin).
  - **Strict schema.** Exactly those five keys, `type` and `v` exact, three
    strings, a quote of up to 500 characters and its context up to 80; control
    characters stripped. Anything else drops the message.
  - **No recipient.** The message has no recipient, page id or version. The
    comments go to the page the viewer shows, and the hub sends them to the
    agent working on the page's thread from its own records: the handoff's
    current agent, else the agent a park record of the publisher resumed as,
    else the publisher if it runs; each must also carry the name the page
    recorded, so a pane id reused by another agent gets nothing. With none, the
    comments stay in To do and the answer says so. `POST /api/pages/{id}/comments`
    refuses a body with any other field.
  - **Rate limits.** The app takes at most 10 such messages a second. The hub
    takes at most 10 batches a minute per page, 20 comments and 64 KiB a batch.
  - **The other way (marks).** The app also posts `{type: "comebye-marks", v: 1, quotes: [...]}`
    and `{type: "comebye-reveal", v: 1, quote}` into the frame so the page marks
    the quoted text (the CSS Custom Highlight API: no DOM change) and scrolls to
    it. The reporter takes them only from `window.parent`, at most 40 quotes of
    500 characters, as text to find (regex-escaped), never as markup.
  - **Revision marks.** The page may also tell the app how many blocks carry a
    `data-revision` mark: `{type: "comebye-revisions", v: 1, count}` (an integer
    from 0 to 10000, exactly those three keys, same frame and rate checks). The
    app answers with `{type: "comebye-changes", v: 1, on, since}` (a boolean and an
    integer), which the reporter takes only from the window's parent; it sets an
    attribute on the marked blocks in the page's own memory, nothing is stored.
  - **Rendering.** Page text is put in the DOM with `textContent` only, and goes
    to the agent as a quoted excerpt that the message says is page text, not an
    instruction. The endpoint is the user's alone (an agent token is refused)
    and the page's `connect-src 'none'` still stops it calling the API.
- **Markdown** is rendered in the sandboxed shell with DOMPurify: raw HTML is
  shown as text, no images, links shown as text with their URL.
- **Limits:** 5 MiB a version, 10 versions a page, 500 MiB and 1000 pages in
  all, 20 publishes a minute per publisher.

- **A separate origin (optional, recommended).** With `-pages-listen` and
  `-pages-url`, pages are also served by a second loopback listener that has
  only `/p/...` (every other path, `/api` included, is a 404), published on its
  own Serve port, so a page's origin shares nothing with the app and there is no
  API beside it at all. The app then frames pages from that origin only (its
  Content-Security-Policy `frame-src` names it), page links use it, and a page's
  `frame-ancestors` names the app's `-public-url`. The listener applies the same
  Host check and user login as the main one. The main listener still serves
  `/p/` too (sandboxed the same way), so old links keep working.

Without the listener the page is served from the app's own origin and the
isolation rests on the browser honouring `sandbox`. A page can show anything, so the app puts a provenance bar (who
published it, when) above it: use the app's link, not a page's own text, to
know where it came from. A page's script is held back from the network: the
Content-Security-Policy refuses fetches, forms and (`webrtc 'block'`, where the
browser supports that directive) WebRTC. That does not stop a page from sending
what it holds by other means a browser permits, such as navigating away or a
link the viewer opens, so treat anything a page can read as readable by whoever
wrote the page. Its text is also agent text: do not paste commands from it.

### Chat about a page (issues #22 and #164)

"Chat about this" starts a helper agent to discuss one page. The first thing
the helper does is read agent-written text, so a page can carry instructions
meant for it (security review F3). The helper is treated as untrusted. Two
layers hold it, and the hub is the one that counts.

**What it may do.**

- Read its own page (`comebye pages show`, any version, on any host) and talk
  with the user.
- Search and read the web (`WebSearch`, `WebFetch`). Fetches to private
  addresses are refused (see below).
- Edit its own page, only while the user has turned on "Let it edit" for that
  chat (`POST /api/pages/{id}/grant`, user only). An edit must name the
  version it starts from (`if_version`). The grant is checked on every edit
  and dies with the chat. Each version the helper makes is stamped
  `via: chat` and audited (`page.chat_edit`).
- Add photos to its own page under the same grant (`comebye pages image`).
  The CLI fetches the URL through the public-only dialer (`internal/netguard`:
  loopback, private, link-local, CGNAT and tailnet addresses are refused at
  dial time, redirects included). The hub decodes and re-encodes the image as
  a JPEG and stores it with the page, and audits it (`page.chat_image`). The
  page then embeds it as a `data:` URI, so the page still loads nothing from
  the network.
- File a to-do about its page (`comebye pages note`), only when the user asks:
  a `followup`, or an `action` or `decision` that waits on the helper itself.
  At most 3 open items per chat, 4 KiB of details each.

**What holds it.**

- **The hub's `chat_role` allow-list** (`internal/server/chatrole.go`). An
  agent with the chat role gets only the routes the policy table
  (`internal/server/policy.go`) opens to it. Every other route answers 403
  `chat_role`, and so does a new route until its entry opens it.
  The page routes are scoped to the helper's own page: the `{id}` in the path
  must be its page. `POST /api/pages` (publish) stays refused, so the edit
  route, with its grant check, is its only way to change the page. This holds
  whatever the helper's harness settings say.
- **Its own token** (`internal/server/chattoken.go`). A claude helper is
  started with a token of its own (`COMEBYE_CHAT_TOKEN`, in the `env` of
  its `--settings`), issued by the host that starts it and bound to its page
  and pane. The CLI sends that token instead of the host's agent token, and
  never sends the user's login alongside it. A request with it is the
  helper's, held to its page's routes, whatever pane id it sends or leaves
  out: the limits fail closed rather than lapsing when the pane is missing.
  A peer that forwards such a request names the page
  (`X-Comebye-Chat-Page`), and the hub holds it to that page too. The host
  stores only each token's SHA-256 (`chat-tokens.json`, mode 0600) and drops
  a helper's token when the helper is removed.
- **Nothing to leak.** Because the helper has the web, it gets nothing it
  could send out that didn't come from the user or its own page. The ledger,
  the agent list, and other agents' transcripts and output are not on the
  list, so `comebye read` and `comebye ledger` answer 403. This finishes F3's
  removal of read and ledger access.
- **The harness** (`chatArgs` in `internal/server/chat.go`). A claude helper
  starts in a fresh, empty scratch directory, `<state>/chats/<page>-<n>`,
  outside the launch roots, with:
  - `--permission-mode dontAsk`: only what `--allowedTools` names runs.
    Anything else is refused without a prompt, so the user can't approve a
    widening by tapping through a dialog. The allow-list is `comebye pages show`,
    `pages note`, `pages edit`, `pages image` and `whoami`, plus the tools below.
  - `--tools Bash,Read,Grep,Glob,WebSearch,WebFetch`: these are the only
    tools it has. There is no Edit, Write or NotebookEdit, so it can't write
    a file.
  - `--restricted`: the file tools can read only the scratch directory, and
    the user's, project's and local settings files (allow rules, hooks) are
    not loaded, so they can't widen the list either.
  - `--settings` with `WebFetch` deny rules for `localhost`, `*.local`,
    `*.lan`, `*.internal`, `*.home.arpa`, `*.ts.net` and `*.tailscale.net`, and
    for loopback, private, link-local, CGNAT (100.64/10, the tailnet) and
    other reserved IPv4 ranges.

  `tools/chatspike/spike.py` checks these flags against a real claude.
  A kind with no enforced mode like this (pi, opencode) is refused
  (409 `chat_no_readonly`).

**Why not plan mode.** Before #164 the helper ran in claude's plan mode with
`ExitPlanMode` refused, and it could only read. Once it had the web, the
slice 4 spike showed that plan mode didn't hold it. Plan mode runs, without
asking, any command claude judges read-only (`cat ~/.ssh/config`), and its
file tools read anywhere. With the web added, that is a path from your files
to any website. So the helper moved to `dontAsk`, where only the named
commands run.

**The risk that remains.**

- **A page can rewrite itself.** If a page carries injected instructions and
  the user turns on "Let it edit", the helper may follow them and rewrite that
  page, but only that page. The damage is bounded:
  - every chat version is marked as the chat's (`via: chat`, and the app shows
    it);
  - pruning never drops the first publisher's own newest version (with several
    agents writing it is one anchor kept among the ten, whoever wrote last);
  - the user can Restore any kept version (`POST /api/pages/{id}/restore`,
    user only);
  - the author is warned before publishing over a chat's version.

  Turn the grant on for a page whose source you trust, and only while you
  want edits.
- **A public name for a private address.** The deny rules match the host as
  written, not the address it resolves to. A public DNS name that points at a
  private address gets past them; the spike showed this with
  `127.0.0.1.nip.io`. What stops it is that WebFetch upgrades `http` to
  `https` and checks the certificate, and a private service has a certificate
  only for its own name. A private HTTPS service with a valid certificate for
  a public name that resolves to it would still be reachable. `comebye pages
  image` doesn't have this gap, because its dialer checks the address it
  connects to. The stronger answer is to run the helper in a sandbox host
  (OpenShell, see [sandbox hosts](sandbox-hosts.md)), where the network policy
  is enforced outside claude. That isn't built: today the helper runs on an
  ordinary host.
- **Chats parked before #164 slice 4** resume with the arguments they were
  started with: plan mode and no web.
- **A helper with no token.** A kind with no enforced read-only mode,
  started anyway with the user's override, gets no chat token (its harness
  has no settings to carry one): the hub finds its chat role from its pane
  id, like the rest of the agent role, and nothing but the brief holds it.
  So does a chat started before chat tokens existed. The host's agent token
  is still a file any local process of the user's can read; a claude helper
  cannot, because its file tools are kept to its scratch directory and its
  shell runs only the five `comebye` commands.

## Held agents

Slice H5 of issue #166 adds holders (`internal/holder`): one small process
per agent that keeps it running while comebye restarts or upgrades. Nothing
runs a real agent in one yet, only the fake agent it is tested with. What
they change:

- **Identity.** A held agent carries `COMEBYE_AGENT_ID` (`held-` and twelve
  hex digits) and no `HERDR_` variable. It is an agent everywhere a herdr
  pane's agent is, and never the user: the CLI names it in its calls and does
  not take the user's `COMEBYE_LOGIN` in it, and the origin gate refuses a
  request as the user that names a held agent or comes from a process one
  started, also when that process dropped the variable (see the agent role
  above).
- **This user only.** The holders directory
  (`~/.local/state/comebye/holders`, or `COMEBYE_HOLDERS_DIR`) is mode 0700,
  and the sockets, journals and specs in it are 0600. Anyone who can talk to
  a holder's socket can type to its agent and read everything it said, so the
  socket is no wider than the agent token's file. A process of the same user
  can still do both, as it can in a herdr pane.
- **Taking over** (`comebye attach`, and `comebye watch`) is the user's alone.
  The CLI refuses when it runs in an agent, and the holder refuses when the
  process that asks (`SO_PEERCRED`, Linux) or one above it was started for a
  held agent, also when that dropped its variables. As with the socket itself,
  a process of the same user that sets out to get past this can. The terminal's
  claude runs with the holder's environment, not the shell's, and is still the
  agent to comebye (`COMEBYE_AGENT_ID`).
  From another machine, `attach` and `watch` run the system's `ssh -t` to the
  agent's host: the CLI refuses an agent first, before ssh starts, and the
  other side refuses again. The host (a peer the hub lists, a plain host name
  that does not start with `-`) and the id (a held id) come from the hub and
  are checked before they reach the command line, which is a list of
  arguments, never a shell string on this side; nothing of an agent's name,
  project or note goes there or to the terminal as control characters. The
  worker tool's private ssh config is used when there is one, else plain ssh;
  no option weakening host key checking is ever added. The command there is
  run with `--here`, so it cannot go on to another host.
- **The permission mode** of a streamed claude is the one an interactive
  claude of the same user starts in there. comebye passes a mode in one case:
  `--permission-mode auto`, when claude itself says that no settings name one
  (its built-in mode on a terminal). A mode you or your organization set wins,
  `disableAutoMode` holds, a project cannot turn auto on, and when claude
  cannot say what the settings are comebye passes nothing. It never passes
  `bypassPermissions`, nor `dontAsk` but to a page's chat helper (above).
  See [agents.md](agents.md#the-permission-mode-it-starts-in).
- **The journal** keeps everything the agent printed and was sent, in plain
  text on disk, like a session transcript. It is bounded: a file rolls over
  at 8 MiB and two are kept (`--journal-limit`); what rolls out is gone.
  Records carry a checksum, so a damaged one is skipped and reported, not
  passed on.
- **Its own service.** `deploy/comebye-agents.service` runs the holders'
  daemon with `KillMode=process`: stopping or restarting that service, or
  comebye's, does not stop a held agent; stopping it through its holder
  (the `holder stop` command) does. A
  holder kills its agent's process group when it is itself told to stop, and
  the agent dies with a holder that is killed (Linux), so no agent runs
  unheld; the daemon then starts both again.
- **Versions.** A holder keeps running the binary that started it, so after
  an upgrade a newer comebye talks to it. The protocol says its version, the
  holder lists the operations it serves, and a newer comebye uses only those.

## The in-cluster provisioner (issue #78)

[`deploy/kubernetes/provisioner/`](../deploy/kubernetes/provisioner/) holds example manifests for a
second peer, in the hub's namespace, that wakes, stops, creates and destroys KubeVirt worker VMs
([docs/workers.md](workers.md#the-in-cluster-provisioner)). What it changes and what it does not:

- **The hub stays credential-free.** The pod is a peer with `-ledger=false -hub=...`, so the rule that
  refuses the provisioner routes on a host with a ledger is untouched. The hub's service account still
  has no token mounted; only the provisioner pod mounts one.
- **One namespace, no ClusterRole.** The service account `comebye-provisioner` is bound by a
  RoleBinding in `comebye-workers` to a Role listing exactly what the worker tool calls. A Go test
  (`deploy/kubernetes/provisioner/manifests_test.go`) fails on a wildcard, a ClusterRole or
  ClusterRoleBinding, or any verb or resource outside that list. Deleting the RoleBinding removes the
  pod's cluster rights at once.
- **The Secrets trade-off.** The Role includes get, list, create, update and delete on Secrets in the
  VM namespace, which means a compromise of the pod reads every worker's cloud-init Secret (the guest's
  ssh host key and its Tailscale auth key) and can make VMs up to the namespace quota. It cannot reach
  the hub's state or your sign-in, which are in another pod with another volume and no shared token.
  Keep the VM namespace for workers only.
- **The OAuth client** (used to enrol a new worker; it can enrol any `tag:worker` node) is its own Secret,
  mounted read-only, mode 0400, in this pod only, and not needed until `-provision-create` is on. Create
  is off by default: every job is a dry run, and the per-hour cost and host caps apply when it is on.
- **No secret value is committed.** The Secrets in the example are placeholders with no data, and a test
  fails if any manifest holds a Secret value or a credential-shaped string. Fill them outside the
  repository.
- **The pod's token** is a service-account token kubectl uses in cluster mode; the worker tool passes
  only `KUBERNETES_SERVICE_HOST` and `_PORT` to it, never reads the token and never prints it. Prefer a
  bound (projected) token your cluster refreshes; revoke by deleting the RoleBinding.
- **The worker directory** (each worker's ssh key, pinned host key) is on a volume in the pod. Back it up
  like any key store.
