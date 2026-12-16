# Setup

Installing and running Comebye on a host, notifications, several hosts, and every setting.

## Requirements

- [herdr](https://herdr.dev) running on the same machine, with its socket
  API available (default `~/.config/herdr/herdr.sock`; set `-sock` or
  `COMEBYE_SOCK` for another location).
- [Tailscale](https://tailscale.com) on that machine and on your phone, with
  [HTTPS certificates](https://tailscale.com/kb/1153/enabling-https) enabled
  for the tailnet (needed by Tailscale Serve).
- Go 1.25 or newer, only to build from source. `go.mod` names a patched
  toolchain (`toolchain` line), which `go` downloads automatically unless you set
  `GOTOOLCHAIN=local`; release binaries should be built with it.
- Linux with systemd is assumed for the service setup below; anything that
  runs Go and herdr should work.

## Install

Each [release](https://github.com/jhjaggars/comebye/releases) has static
binaries for Linux and macOS (amd64, arm64), packed with the systemd units,
the worker tool for Linux amd64 as a bare binary (`comebye-worker_linux_amd64`,
see [Worker VMs](workers.md)), and a `SHA256SUMS` file covering all of them:

```sh
os=$(uname -s | tr A-Z a-z); arch=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
mkdir -p ~/.local/bin
curl -fsSL "https://github.com/jhjaggars/comebye/releases/latest/download/comebye_${os}_${arch}.tar.gz" \
  | tar -xz --strip-components=1 -C ~/.local/bin "comebye_${os}_${arch}/comebye"
comebye -version
```

Or build from source:

```sh
go install github.com/jhjaggars/comebye@latest
# or, from a checkout:
go build -o ~/.local/bin/comebye .
```

`go install` puts the binary in `$(go env GOPATH)/bin`; the systemd unit
below expects `~/.local/bin/comebye`, so adjust one or the other.

Quick check (herdr must be running; the server exits if it cannot reach the
socket, and refuses to start without a login allowlist):

```sh
comebye serve -ts-allow-login you@example.com   # serves http://127.0.0.1:8741
```

`comebye serve [flags]` runs the server; every other first word is a
command (`comebye help` lists them, `comebye version` or `-v` prints the
version), and an unknown word is an error (exit 2) that starts nothing.
Bare `comebye`, or `comebye` with only server flags, still starts the server
outside an agent environment, so units written before `serve` keep working,
but that spelling is **deprecated** for servers: it logs a warning, and in an
agent's herdr pane (`$HERDR_PANE_ID` set) bare `comebye` prints a short home
view instead and starts nothing. Use `comebye serve` in units and scripts.

## Deployment options

Comebye runs the same way in all three; pick the smallest that fits.

1. **A single host (the default).** comebye and herdr on one machine, as a
   systemd user service ([steps 1-3](#2-run-as-a-systemd-user-service)). Nothing
   below is needed or changes: no hub-only mode, no probes to configure, no
   Kubernetes. (The state directory's `hub.lock` and the `/healthz` endpoint
   are present but invisible.)
2. **A host plus peers.** One of your hosts is the hub and the others run
   comebye as peers ([Multiple hosts](#multiple-hosts)). The hub still has its
   own herdr and agents.
3. **In Kubernetes (optional).** For a hub that should live in a cluster
   rather than on a machine you keep awake: a single-replica StatefulSet running
   comebye in [`-hub-only` mode](#a-hub-with-no-herdr-containers-kubernetes)
   (it hosts no agents; they run on peers), a `tailscaled` sidecar to publish it
   with Serve, a persistent volume for the state directory, probes on
   `/healthz` and `/readyz` ([Health probes](#health-probes)), and
   [backups](#backup-and-restore) of the volume. A generic starting point is in
   [`deploy/kubernetes/`](../deploy/kubernetes/). Nothing about the
   comebye server requires it: the same binary and state directory work on a
   plain host, and a state directory can move between the two (see
   [the state directory](#the-state-directory-what-is-in-it-and-moving-it)).

## 1. Configure

The server reads flags and, for most of them, environment variables. The
systemd unit loads `~/.config/comebye/env` if it exists, which is the
recommended place for settings:

```sh
mkdir -p ~/.config/comebye
umask 077
cat > ~/.config/comebye/env <<'EOF'
COMEBYE_TS_ALLOW_LOGIN=you@example.com
# Web Push contact for Apple/Google/Mozilla (needed if your login is not an
# email address with a public domain, e.g. you@github):
# COMEBYE_PUSH_SUBJECT=mailto:you@example.com
# Optional ntfy fallback:
# COMEBYE_NTFY_TOPIC=herdr-<long-random-string>
# COMEBYE_NTFY_CLICK=https://machine.tailnet.ts.net
EOF
```

Use the Tailscale login that your phone is signed in as (shown by
`tailscale status` or in the admin console).

## 2. Run as a systemd user service

```sh
mkdir -p ~/.config/systemd/user
cp deploy/comebye.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now comebye
journalctl --user -u comebye -f
```

The unit runs `comebye serve`. A unit written before `serve` (bare
`comebye -addr …`) keeps working, since its process has no agent
environment, but change it to `comebye serve -addr …` when you next edit it.

To keep it running while you are logged out, enable lingering:
`loginctl enable-linger "$USER"`.

## 3. Expose it on your tailnet with Tailscale Serve

```sh
tailscale serve --bg 8741
tailscale serve status
```

Open `https://machine.tailnet.ts.net` (your machine's MagicDNS name) on your
phone, then use the browser's share menu (iOS) or "Add to Home screen"
(Android) to install it.

**Never use `tailscale funnel` with this app.** Funnel publishes the port to
the public internet.

## 4. Notifications

**Web Push** is the primary channel and is on by default. Open the app, tap
the bell in the header, and choose **Enable notifications**. Use **Send
test** to check delivery. You are notified when an agent transitions
**into** `blocked` ("needs input", after `-notify-blocked-delay`, 15s by
default, if it is still blocked) or `done` ("is done", or "has a
question" when its last message ends with `?`), at most once per agent and
kind per `-notify-throttle`. Tapping a notification opens that agent's chat
(`/#/agent/<pane>`). No notification is sent for an agent that some device
has open on screen right now.

**Choosing what notifies.** With many agents, "done" adds up. On the
instance that sends notifications (the hub, with several hosts):

- `-notify-kinds` (`COMEBYE_NOTIFY_KINDS`) picks the kinds: `blocked`
  (needs input), `question` (finished on a question), `done` (finished
  otherwise) and `plan` (all workers of a plan finished, or it needs a
  look); default all four, `none` for none.
  `COMEBYE_NOTIFY_KINDS=blocked,question` mutes plain "done" but still
  tells you when an agent finished by asking you something (Comebye reads
  its last message to tell, even with excerpts off).
- `-notify-done-digest` (`COMEBYE_NOTIFY_DONE_DIGEST`), a duration, sends
  "done" as a digest: the first one starts a window of that length,
  and at its end one notification lists every agent that finished in it
  ("3 agents finished", names and repositories, no message text; it opens
  the list). A lone agent gets its usual notification. Agents you opened
  in the meantime, or that went back to work, are left out. The window
  does not slide, so nothing waits longer than the digest; questions are
  never delayed.
- `-notify-blocked-delay` (`COMEBYE_NOTIFY_BLOCKED_DELAY`, default `15s`)
  holds a "needs input" that long and sends nothing if the agent stopped
  being blocked meanwhile (it worked through the block, or you answered
  at the terminal); `0` notifies at once.

Both apply to Web Push and ntfy. After a notification, an agent gets no
more until you open it in the app or it starts working again (or 12 hours
pass), so the noise is many agents finishing, not one repeating.

- **iPhone / iPad**: needs iOS/iPadOS **16.4 or later**, and only works in
  the app **added to the Home Screen** (Safari: Share, then "Add to Home
  Screen"; open herdr from the Home Screen icon, then enable). A Safari tab
  cannot subscribe; the bell panel says so.
- **Android**: works in Chrome or Firefox, in a tab or installed.
- **Desktop browsers** work too.

How it works: the server keeps a VAPID key pair and the browser
subscriptions in its state directory (`-state-dir`, default
`$XDG_STATE_HOME/comebye` or `~/.local/state/comebye`; files are
mode 0600). It encrypts each notification to the subscribing browser
(RFC 8291), so Apple, Google and Mozilla only relay ciphertext. That is why
Web Push bodies include a short excerpt of the agent's last message by
default (`-push-excerpt 200`; `0` sends none). The server needs outbound
HTTPS to the push services, but nothing has to reach the server: the phone
does not need Tailscale up to receive a notification, only to open the app.
Back up the state directory with the rest of your config; deleting
`vapid.pem` invalidates every subscription (the app re-subscribes when it
next opens, if permission is still granted).

Push services require a contact in the VAPID `sub` claim. The default is
`mailto:` plus the first `-ts-allow-login` that is an email address with a
public domain, otherwise the project URL. Apple rejects contacts such as
`admin@localhost`, `.local` or undotted domains (`403 BadJwtToken`), so if
your Tailscale login is something like `you@github`, set
`-push-subject mailto:you@example.com` (or an `https://` URL you own).

**ntfy (optional fallback)**: install the ntfy app, choose a long random
topic name (anyone who knows it can read your notifications), subscribe to
it, and set `COMEBYE_NTFY_TOPIC`. Set `COMEBYE_NTFY_CLICK` to the
Serve URL so a tap opens the agent (`<ntfy-click>/#/agent/<pane>`). ntfy
notifications carry **no message text** by default, because on public
ntfy.sh anyone who knows the topic can read them and the server caches them
for hours; `-ntfy-excerpt 200` opts in, ideally only with a self-hosted
ntfy (`COMEBYE_NTFY_URL`). On iOS a tap on an ntfy notification opens
Safari rather than the installed app, another reason to prefer Web Push.

## GPG unlock with a passkey

Agents that sign commits need the host's GPG key unlocked. Instead of typing
the passphrase into a pinentry on a headless host, you approve with a passkey
in the app (Face ID, Touch ID, or a security key), and the host unlocks the
key for a fixed **8 hours**. The passphrase is stored on the host only
encrypted under a key that exists only after your passkey answers; the design and its limits are in
[security.md](security.md#gpg-unlock-in-the-app-slice-3-of-issue-3). Each host
that signs does this once, on its own.

**You need:** `gpg`, `gpg-connect-agent`, `gpgconf` and `gpg-preset-passphrase`
(a helper of gpg-agent: comebye looks in `/usr/lib/gnupg/`, `/usr/lib/gnupg2/` and
`/usr/libexec/`), and one passkey in the app (Settings, Passkeys).

**Which passkeys work.** The passkey must support PRF; the app refuses one that
doesn't when you add it ("This passkey does not support PRF"), and nothing is
sent. Passkeys that do: Apple Passwords (iOS 18, macOS 15; in iOS, turn on
Passwords under Settings, General, AutoFill & Passwords, AutoFill From) and
security keys with `hmac-secret` (a YubiKey 5, for one). Bitwarden's stored
passkeys don't answer PRF yet; once they do, turn on the master-password
reprompt for that item and keep the vault timeout short (see
[security.md](security.md#gpg-unlock-in-the-app-slice-3-of-issue-3)). A host
can trust several passkeys, each with its own copy of the passphrase:
[add one](#add-or-remove-a-passkey) after setup.

1. **Set up, once per host.** On the host, as the user whose key signs:

   ```sh
   comebye gpg setup --key FINGERPRINT      # FINGERPRINT: the 40-character fpr line of gpg --list-secret-keys --with-colons
   ```

   It shows the hub's passkeys with fingerprints it computed itself; compare
   them with Settings, Passkeys and answer `y` (or pass `--yes` if you compared
   them another way). It pins only those passkeys, sets `allow-preset-passphrase`
   and `max-cache-ttl 28800` in the agent's config, and files a **Set up GPG
   unlock on HOST** item in To do (it waits 10 minutes; `comebye gpg unlock`
   files it again).
2. **Answer the item in the app.** Check that the host key fingerprint on the
   card matches the one the terminal printed, type the key's passphrase
   (once; it is encrypted in the page and never stored there) and approve with
   your passkey. A wrong passphrase stores nothing.
3. **Turn on the server's watcher.** Add `COMEBYE_GPG_WATCH=1` to
   `~/.config/comebye/env` (or pass `-gpg-watch`) and restart comebye
   (`systemctl --user restart comebye`). The server then forgets the key when
   the 8 hours end (at start too, so a restart cannot extend an unlock), and
   while an agent of this host is working or blocked and the key is locked it
   files **one** "GPG is locked on HOST" item. When the key is unlocked by any
   means (a passkey, or you typed the passphrase in a pinentry), it takes the
   item back. It files nothing for an idle host. It follows the server's own
   agent events, so nothing polls; hosts without GPG unlock leave it off (the
   default) and nothing runs.

   **The floor.** Setup writes `max-cache-ttl 28800` to `gpg-agent.conf`:
   gpg-agent itself then forgets a preset passphrase after 8 hours, so the
   8 hours hold even while comebye is down. The server checks this at start
   and logs one warning when gpg-agent's max-cache-ttl is longer (it does not
   change `gpg-agent.conf` itself: reloading gpg-agent would forget an unlock
   in force). To fix it by hand, set `max-cache-ttl 28800` in
   `$(gpgconf --list-dirs homedir)/gpg-agent.conf` and run
   `gpgconf --reload gpg-agent`, or run `comebye gpg setup` again.

   **Upgrading from the `comebye-gpg-watch` service.** The separate
   `comebye gpg watch` daemon is retired: the command now only says so and
   exits. The server logs once at start while its unit is still installed.
   After upgrading, on each host that ran it:

   ```sh
   echo COMEBYE_GPG_WATCH=1 >> ~/.config/comebye/env
   systemctl --user restart comebye
   systemctl --user disable --now comebye-gpg-watch.service
   rm ~/.config/systemd/user/comebye-gpg-watch.service
   systemctl --user daemon-reload
   ```

   Without systemd, drop the `comebye gpg watch` line from the host's startup
   (or its launchd agent) and start comebye with `-gpg-watch`.

**Every day.** A worker whose signed commit fails because the key is locked
runs `comebye gpg unlock` (the one documented path; it never files a second
item while one waits, and says so). You get **GPG is locked on HOST** in To
do; tap **Unlock with passkey** (the card names the passkeys that can answer:
those with a passphrase stored on that host); the worker retries and the
commit signs. The item stays while an agent is active: the watcher renews its
request before the 2 minutes run out, on the same item. `comebye gpg status`
says `locked` or `unlocked until HH:MM` and, for each pinned passkey, whether
it unlocks; `comebye gpg lock` forgets the key now; `comebye gpg reset`
deletes every stored passphrase, the pinned passkeys and the host key (lost
passkey recovery: you still know the passphrase; run setup again).
`lock`, `reset` and `remove-passkey` are yours alone: each asks this host's
Comebye first and changes nothing if it refuses. Run them from your own
terminal with `--login you@example.com` (or `COMEBYE_LOGIN` set); from an
agent's pane they are refused.

### Add or remove a passkey

A second passkey (a security key, say) lets you unlock without the phone. Each
host that should accept it needs it added once, by typing the passphrase once
more with that passkey.

**Update the hub before the hosts.** An older hub doesn't know the
`gpg-add-passkey` request (it answers `bad_action`), and its page offers every
passkey rather than only the ones the host's request names.

Run `comebye passkeys` to see the names and ids of the hub's passkeys
(read-only; add or remove them in the app).

1. **Add the passkey in the app** (Settings, Passkeys, Add; a passkey you
   already have approves it).
2. **On each host, run setup again:**

   ```sh
   comebye gpg setup --key FINGERPRINT                      # the one new passkey
   comebye gpg setup --key FINGERPRINT --passkey "Security key"   # NAME or ID, when several are new
   ```

   It pins the hub's passkeys again (compare the fingerprints as at the first
   setup; the passkeys already pinned keep their counters) and, since a
   passphrase is stored, files **Add a passkey to GPG unlock on HOST** in To
   do instead of a setup item (it waits 10 minutes; run setup again to refile
   it). Without `--passkey` it adds the one pinned passkey that has no
   passphrase stored; with several it stops and lists them. It refuses a
   passkey that already unlocks here and a different key (`gpg reset` first).
3. **Answer the item** with the new passkey (only it is offered): check the
   host key fingerprint, type the passphrase, tap **Add passkey**. The host
   checks it with a test signature and stores it under the new passkey only;
   the key is then unlocked for 8 hours, as after a setup. **A wrong
   passphrase stores nothing but locks the key**, even if it was unlocked: the
   attempt replaces gpg-agent's cached passphrase, so an agent may need
   another unlock.

**A host set up by an earlier version** keeps a single stored passphrase that
doesn't say which passkey made it. Unlock once with that passkey (`comebye gpg
unlock`) before adding another; setup says so. `comebye gpg status` shows
"passphrase stored by an earlier version" until then.

**Remove a passkey from one host:**

```sh
comebye gpg remove-passkey "Security key" --yes   # NAME or ID
```

It deletes that passkey's stored passphrase and unpins it on this host only.
It refuses the last passkey that unlocks and the last one pinned: use
`comebye gpg reset` for that. The hub's list is not changed, and **the host's
pins are what count**: deleting a passkey in the app does not stop it
unlocking a host that pinned it. Run `remove-passkey` on each host, or run
`comebye gpg setup` again after deleting it in the app: setup re-pins the
hub's current list and deletes the stored passphrase of any passkey no longer
on it. The other way round, setup pins a passkey you removed from a host
again if it is still on the hub's list (with no passphrase, so it can't
unlock until you add it).

## Multiple hosts

To see agents from several machines in one app, run comebye on **every**
host (each talks only to its own herdr socket, exactly as above) and make
one of them the **hub**. The hub subscribes to each peer's event stream over
your tailnet, merges their agents into its own list, proxies opening,
prompting and keys to the owning peer, and sends the notifications for all
of them. The phone only ever talks to the hub.

1. **Install and run comebye on each host** (steps 1-3 above: binary,
   systemd unit, `tailscale serve --bg 8741`). Each host gets its own Serve
   URL, e.g. `https://vm.tailnet.ts.net`.
2. **Allowlist on every host.** Set `COMEBYE_TS_ALLOW_LOGIN` on each peer
   to include the Tailscale login that **owns the hub device** (usually your
   own login, the same one your phone uses). The hub's requests to a peer go
   through the peer's Tailscale Serve, which tags them with that identity,
   so no keys or tokens are needed. The hub device must be a user-owned
   node: a tagged device carries no user identity and every peer rejects it.
3. **Turn off Web Push on the peers**: `COMEBYE_PUSH=false` (and no ntfy
   topic). The hub notifies for every host; only the hub should have push
   subscriptions. A peer with push on never notifies on its own unless a
   browser subscribed on the peer's own URL, but if you did, that device
   gets everything twice (the hub logs a warning when a peer has push on).
4. **Give the hub its peers**, either live (next section) or, for a fixed
   setup, in its env file:

   ```sh
   COMEBYE_TS_ALLOW_LOGIN=you@example.com
   COMEBYE_PEERS=vm=https://vm.tailnet.ts.net,laptop=https://laptop.tailnet.ts.net
   ```

   The name before `=` is optional (it defaults to the first DNS label) and
   appears in the app, in agent IDs (`vm/wS:p1`) and in deep links
   (`/#/agent/vm/wS:p1`). Name the hub itself with `-host-name` if its
   short hostname is not what you want to see. A hub refuses to start
   without `-ts-allow-login`.

   A peer may list **several addresses**, separated by `|`, tried in order
   with the first that answers used (the hub logs and reports which one):

   ```sh
   COMEBYE_PEERS=lab=https://lab-1.tailnet.ts.net|https://100.101.102.103
   ```

   A MagicDNS name plus the peer's tailnet IP survives a rename; two names
   (an old and a new one) work too. One caveat: the TLS certificate
   Tailscale Serve presents is issued for the peer's **name**, not its IP,
   so an IP address can fail the handshake with a certificate error even
   though the peer is fine - prefer names, and treat an IP as a fallback
   that trades the certificate check for reachability (the hub reports
   this case as `tls` with exactly that explanation).
5. Open the **hub's** URL on your phone and enable notifications there.

### Adding and removing peers live

Peers do not have to be in the env file. Start the hub with
`COMEBYE_HUB_MODE=1` (alongside `COMEBYE_TS_ALLOW_LOGIN`; `COMEBYE_PEERS` is
then optional) and manage peers while it runs, with no restart:

```sh
comebye peer add vm https://vm.tailnet.ts.net        # several: URL1|URL2
comebye peer add w1 https://w1.tailnet.ts.net --tag tag:worker
comebye peer list                                     # status, agents, version
comebye peer remove vm
```

A new peer is connected and health-checked at once and its agents show up
in the app and in `comebye agents`; a removed one disappears the same way
(requests in flight to it fail cleanly). Run these **on the hub host**, as
the user: `comebye peer` acts with a Tailscale login (`--login`, or, in a
shell outside a herdr pane, `COMEBYE_LOGIN` or the first of
`COMEBYE_TS_ALLOW_LOGIN` when your shell has it) rather than the agent token, because the registry is the user's alone -
an agent's token gets 403. The same operations are `GET/POST /api/peers` and
`DELETE /api/peers/{name}` ([API](api.md#peers)).

- Peers added live are stored in `peers.json` in the state directory
  (written atomically, mode 0600) and merged with `COMEBYE_PEERS` at
  startup. A peer set in `COMEBYE_PEERS` is listed as `static`; it cannot be
  removed through the API (the error says so: edit the env file and restart)
  and a live peer may not reuse its name.
- **Addresses added live must be tailnet hosts:** `https` URLs under
  `*.ts.net` (or the domains in `COMEBYE_PEER_DOMAINS`, comma-separated, for
  a custom tailnet domain), and a tailnet IP (100.64.0.0/10,
  fd7a:115c:a1e0::/48) only as a fallback address next to a name. A peer is
  sent the hub's requests (agents' prompts, transcript reads) and is trusted
  with the agents it reports, so the API will not point the hub at an
  arbitrary host. The static `COMEBYE_PEERS` is not restricted: it is set by
  whoever controls the hub's environment.
- Names follow the same rule as host names (a lowercase DNS label). Each add
  and remove is logged with who did it.
- `comebye peer list` and `comebye agents` show each host's **version**
  (read from the `X-Comebye-Version` header it sends; a peer too old to send
  it shows as `unknown`). When a peer runs a different version than the hub,
  `comebye agents` prints a warning line and the app shows a small badge on
  that host's chip: upgrade the one that is behind
  (`comebye upgrade` on that host).

With more than one host the list shows a small host chip on every agent and
the detail header names the host; a peer the hub cannot reach shows as one
"unreachable: dns (since 3h ago)" row and never affects the other hosts.
The hub health-checks every peer at startup and every few minutes
(GET /api/whoami) and classifies the failure - `dns` (the name does not
resolve; a Tailscale rename?), `tcp` (no connection), `tls` (the handshake
failed; a stale `tailscale serve`?) or `http` (it answered, but rejected
the hub) - so the row, `comebye agents` and the error tooltip say what
broke and since when, with the fix where one is known. A peer is marked
down when its stream misses pings for 45 s or a reconnect fails; the hub
retries with backoff (up to 30 s) and re-baselines statuses on reconnect,
so it does not notify for transitions that happened while the peer was
unreachable. A plain instance without `-peers` or `-hub-mode` behaves
exactly as before.

### Tagged workers (`tag:worker` VMs)

A VM that joins the tailnet with an ACL tag (`tag:worker`, e.g. from an auth
key created for the tag) has **no user login**, so Tailscale Serve sends no
`Tailscale-User-Login` for it and the hub's `-ts-allow-login` check rejects
it: its workers could not `comebye report`. The way in is an **app capability
through Serve**: the worker uses the hub's normal Serve URL, with no extra port
or firewall opening, and gets a limited role. See
[below](#a-capability-through-serve). (The separate plain-HTTP peer listener on
port 8742, `-peer-listen` and `-ts-allow-tag`, was removed; the hub ignores
those settings with a warning, so delete them from its env.)

#### A capability through Serve

This needs Tailscale 1.92 or later on the hub. Add a grant to your tailnet
policy. An `app` block alone opens no port, so it also needs `ip`:

```jsonc
"grants": [
  {
    "src": ["tag:worker"],
    "dst": ["comebye-hub"],   // a host alias or tag for the hub
    "ip":  ["tcp:443"],
    "app": {"github.com/jhjaggars/comebye/cap/peer": [{"role": "worker"}]},
  },
],
```

The capability's name is yours to choose, as long as it matches the hub's
setting. Its values are not read: holding it is what counts.

On the hub, have Serve forward the capability, and name it to comebye:

```sh
tailscale serve --bg --accept-app-caps=github.com/jhjaggars/comebye/cap/peer 8741

COMEBYE_HUB_MODE=1
COMEBYE_TS_ALLOW_CAP=github.com/jhjaggars/comebye/cap/peer
COMEBYE_PEER_SELF_REGISTER=1         # optional: let workers register themselves
# COMEBYE_TS_SOCKET=/var/run/tailscale/tailscaled.sock   # LocalAPI, if elsewhere
```

On the tagged worker VM:

```sh
COMEBYE_HUB=https://hub.tailnet.ts.net       # the hub's normal Serve URL
COMEBYE_ANNOUNCE=1                           # register with the hub at startup
```

The rest of this section applies here too. Serve's header doesn't say who the caller is, so the
hub also asks WhoIs about the address Serve puts in `X-Forwarded-For`, and that
answer must show the capability too. A 403 `cap_not_held` means WhoIs disagrees
with the header; if the header never arrives (Serve lacks `--accept-app-caps`)
the worker just gets 401, and can still load the app's static files like any
node that can reach Serve. For the trust model, see
[Security](security.md#tagged-nodes-through-serve).

#### What a tagged node gets

- **What a tagged node can do:** less than a peer's forwarded agent: what its
  workers need (`comebye report`, `comebye prompt` to a coordinator or an agent
  on its own host, adding a to-do, the ledger in outline), attributed to the
  peer's name. See [what a tagged worker reaches](security.md#what-a-tagged-worker-reaches).
  **What it can't:** read other agents' output or transcripts, hand off, mark,
  anything the user alone can do (keys, answers, launching, removals, push, the
  peer registry), the web app, or anything as the user. Only `/api/*` is
  answered.
- **Two conditions, both checked on every request:** the node is tagged and
  holds the capability, and it is a **registered peer** - one of the peer's addresses
  is the node itself (its MagicDNS name). A tagged node that is not
  registered gets 403 `not_a_peer`. A peer added with `--tag` must still
  carry that tag.
- **Registering:** either the user runs `comebye peer add w1
  https://w1.tailnet.ts.net --tag tag:worker` on the hub, or, with
  `COMEBYE_PEER_SELF_REGISTER=1`, the worker announces itself
  (`COMEBYE_ANNOUNCE=1`; retried until the hub answers). The announced
  address must be the caller's own node, so a worker cannot register another
  machine. Announcing again from the same node changes nothing; a name held
  by another node, or a second name for a registered node, is refused (409).
  The hub's usual rule applies: `https` under `*.ts.net`. Each registration
  is logged and recorded with `added_by` `tag:worker@<node>` and the tag.
- **Removal is the user's alone** (`comebye peer remove`); a tagged node can
  not unregister itself or anyone else.
- **Trade-offs:** self-registering gives the node what any peer has: the hub
  sends it prompts and trusts its agent list, so only tag machines you trust.
  See [Security](security.md#tagged-nodes-through-serve).

### Which agent each host starts (host settings)

Each host decides which agent a start uses when nothing is asked for: the launch sheet, `comebye handoff` without `--kind`, a queued plan step. Set it once per host, for example pi on the VMs and the laptop and claude on the desktop:

- In the app: **Peers** (the Fleet menu, or the nav on a desktop) lists every host with its status and version. Open one to see its installed agents and models and to set the **default agent**, the **allowed agents**, and a **model and thinking level per agent**. Save writes the host's own `settings.json`; the hub reaches a peer's through its proxy, so you can edit every host from the hub.
- From a shell: `comebye settings --host wk1`, `comebye settings set --host wk1 --default-kind pi --allow pi --model pi=anthropic/sonnet --thinking pi=high --login you@example.com`, `comebye peer show wk1`.
- At creation, for a host that is rebuilt (a spot worker): `COMEBYE_DEFAULT_KIND=pi` and `COMEBYE_ALLOWED_KINDS=pi` seed the values that `settings.json` does not have.

Order for one start: what the request names, then `settings.json`, then those flags, then the old guess (the kind most running agents use). A request that names another kind than the host's default still starts, with a warning, and the ledger records `kind_source: request`; a kind outside the allowed list is refused with `kind_not_allowed`, whoever asks. Only you change settings (the app, or the CLI with your login); coordinators read them (`comebye settings --host H`) and cannot write, and a tagged worker node reads only its own host's. The settings live on the host that starts the agent, so they follow it when the hub moves, work for peers set with `-peers`, and apply to a peer used without a hub. A peer on an older version has none: the Peers screen says to upgrade it, and its starts keep the old guess. A peer that is down cannot be edited until it is back.

### A host's agents must be signed in

A host refuses to start an agent kind that is not ready there: Claude not
signed in or its first-run screens never answered, pi without models. A
handoff to it is held, not failed, and the hub files one To do, *Sign in to
Claude on HOST*, with the steps; the held work starts by itself once the check
passes. The Peers card shows what is missing ("Claude: not signed in · missing
gh"). Sign in from the host's page in Peers (**Sign in**) or with `claude auth
login` on the host. Details: "Sign-in and first-run check" in
[agents.md](agents.md#claude-code-support); the new-host checklist is in
[workers.md](workers.md#new-host-checklist).

### Re-pointing a peer after a Tailscale rename

When a host re-registers in the tailnet it gets a new name (`lab` ->
`lab-1`) and `tailscale serve` keeps serving under its **old** config:
the hub then sees either `dns` (the old name is gone) or `tls` (Serve
answers TLS with an internal error alert because its config names a host
that no longer exists). Nothing on the hub needs to change for the second
case; fix the peer:

```sh
# on the renamed peer, as the user running comebye:
tailscale serve reset && tailscale serve --bg 8741
```

Then update the hub's `COMEBYE_PEERS` to the new name (or add it as a
second `|`-separated address, above, so the next rename does not bite). A
peer added with `comebye peer add` is simply removed and added again under
its new name.
The hub picks the peer up again on its next retry (at most 30 s) or its
next health check; no restart needed.

**Trust model:** anyone allowed on the hub can drive every peer, because
the hub acts with its owner's identity. Keep the hub's allowlist as tight as
each peer's.

## A hub with no herdr (containers, Kubernetes)

A hub does not have to run agents itself. `-hub-only` (`COMEBYE_HUB_ONLY=true`)
starts comebye as a **hub that hosts no agents**: it does not wait for a herdr
socket and never talks to one. `-hub-only` implies `-hub-mode` (peers can be
added live) and turns launching off on this host. An
**explicitly empty** `-sock=` also means hub-only. A merely missing socket
does not: a normal instance keeps waiting for herdr to appear, as before.

```sh
comebye serve -hub-only -addr 127.0.0.1:8741 -host-name hub \
  -ts-allow-login you@example.com -state-dir /var/lib/comebye
```

`-hub-only` refuses to start with `-ledger=false` unless `-hub` is set too (the
ledger is the point of a hub-only hub). With `-hub` and `-ledger=false` it is a
**peer with no herdr**: not a hub (no `-hub-mode`), it answers only its hub's
calls (the provisioner routes, health, peer calls), reports 0 agents, and the
hub lists it as "no agents here" (a provisioner is shown inside the hub's entry instead: see
[workers](workers.md#the-in-cluster-provisioner)). The in-cluster provisioner pod uses this;
agent routes there answer 409 `no_herdr`. On a hub, everything that is not about a pane on this machine works as
on any hub:

| Feature | In hub-only mode |
| --- | --- |
| Handoff ledger, plans, marks, reports, landings, queue | Work as on any hub. A worker runs on a **peer**; name the host when you hand off. |
| To do, the board, coordinator roles | Work. |
| Peers, the agent list, push and ntfy notifications, release | Work: the hub merges its peers' agents and notifies for them. |
| Archive and `recall` search | Searching works (it reads the index, `-recall-index`). The server ships a transcript copy only when a **local** agent is removed, so a hub-only hub ships none. |
| The app's host list | The hub's own host shows **"no agents here"** (`no_agents` in `/api/hosts`), not an error or a bare 0. Its peers' hosts are listed as usual. |
| Launching (the + button, Coordinator preset, `comebye handoff`), workers, repo checks | Not on the hub itself: `403 launch_disabled`, and the app greys out the hub's host in the launch form and starts on a peer. On a peer they work through the hub. |
| Keys, answers, dialogs, images, output and prompts for a **local** pane | There are none: `409 no_herdr` ("this hub hosts no agents"). Peers' agents are reached through the proxy as before. |
| Daily repository fsck | Nothing local to check; peers report their own. |

## Health probes

`GET /healthz` and `GET /readyz` answer without a login and on **any `Host`
header** (a kubelet probes the pod IP, which the DNS-rebinding check would
otherwise refuse). They do no network I/O, and the answer carries no path, name
or count: only the version and a status per check.

```
$ curl -i localhost:8741/healthz
HTTP/1.1 200 OK
{"checks":{"state_dir":"ok"},"hub_only":true,"status":"ok","version":"v1.2.3"}
```

| Probe | Checks | Use for |
| --- | --- | --- |
| `/healthz` | The process is serving, and **the state directory is writable**: a file is written, synced and removed there (at most once every 5 s; a probe storm costs one write). 503 `"status":"fail"` otherwise. | Liveness. |
| `/readyz` | `/healthz`, plus **the single-hub lock is still held** (its heartbeat is being written, see below) and the server is **not shutting down** (it fails as soon as SIGTERM arrives, so traffic drains first). | Readiness. |

Both answer `GET` and `HEAD` only. Because the main listener is loopback-only
(Tailscale Serve must be its only client), a kubelet `httpGet` probe cannot
reach it. Either probe with `exec` (`curl -fs localhost:8741/readyz` inside the
container), or give the probes their own listener:
`-health-addr :8743` (`COMEBYE_HEALTH_ADDR`) serves **only** these two paths,
with no login and nothing else behind it.

## One server per state directory

Two comebye servers writing one state directory would overwrite each other's
ledger and to-dos. On start, before it reads anything, the server takes an
exclusive lock on **`hub.lock`** in the state directory and holds it until it
exits. The file says who holds it:

```
{"pid":4321,"host":"comebye-0","name":"hub","addr":"127.0.0.1:8741",
 "started":"2026-11-08T15:06:22-05:00","heartbeat":"2026-11-08T15:08:42-05:00"}
```

A second server on the same directory refuses to start and names the holder:

```
state directory is in use by another comebye: pid 4321 on comebye-0 (host-name hub), started 2026-11-08T15:06:22-05:00, last heartbeat 2026-11-08T15:08:42-05:00 (flock lock /var/lib/comebye/hub.lock). Only one server may use a state directory; stop that one first
```

`-lock-wait 30s` (`COMEBYE_LOCK_WAIT`) retries once a second for that long
before refusing, so a replacement pod waits for the old one to leave. The
default `0` refuses at once.

- **After a crash** there is nothing to clean up. The lock is an `flock(2)`
  that the kernel drops when the process dies, however it dies (`kill -9`, OOM,
  node loss); the leftover `hub.lock` is only a stale note. The next server
  starts at once and logs `the previous server on this machine did not shut down
  cleanly`. A clean exit empties the file. Do not delete `hub.lock` by hand to
  "unstick" a start: if the message names a live process, that process is real.
- **On shared storage** `flock` alone is not trusted. Some network filesystems
  (NFS without lock support, some FUSE and object-store mounts) do not carry it
  between machines, and then two servers on two machines could both "hold" it.
  So the holder also rewrites `heartbeat` every 5 s, and a server that wins the
  flock but finds a record from **another machine** (`host` differs) with a
  heartbeat younger than **20 s** refuses too (`lease` in the message). A
  record from another machine older than 20 s is taken over, with a log line
  naming the previous holder (a crash, or a node that went away). The cost is
  at most a 20 s wait after an unclean loss of a different machine; use
  `-lock-wait 30s` to ride it out. A record from the **same** machine needs no
  wait: there the flock is authoritative.
- **Longhorn ReadWriteOnce** (and any block volume) is mounted on one node at a
  time and is an ordinary local filesystem to the pod, so the `flock` is
  authoritative and the lease is a second line of defence. A ReadWriteMany or
  NFS volume is exactly the case the lease exists for; even so, run one
  replica (`replicas: 1`, a StatefulSet) and do not rely on the lock to make
  two replicas safe: it makes a mistake loud, it does not make two hubs
  correct.
- If the volume goes read-only or away while the hub runs, the heartbeat fails,
  `/readyz` returns 503 (`"lock":"fail"`) and the log says so; after 20 s
  another machine may take over, so stop the old one (the failing probes will).

## The state directory: what is in it, and moving it

`-state-dir` (default `~/.local/state/comebye`; in a container set it, for
example `/var/lib/comebye`, on the persistent volume). Files marked
**required** are the hub's memory: without them it starts empty and forgets.
**Rebuildable** ones come back by themselves or by a command. Nothing in the
directory is a secret except the files marked *secret*; keep the volume and its
backups private.

| Path | What it is | If lost |
| --- | --- | --- |
| `ledger.json` | The handoff ledger: workers, marks, plans, reports | **Required.** History and open work are gone. |
| `todo.json` | The To do list | **Required.** |
| `coordinator-reset.json` | The last coordinator resets, and any due one | Optional; the next look (every 10 minutes) decides again. |
| `roles.json` | Which agents are coordinators | **Required**; coordinators must be marked again. |
| `queue.json` | Prompts waiting to be delivered | **Required** if prompts are queued; otherwise empty. |
| `peers.json` | Peers added live (`comebye peer add`) | **Required**, or re-add each peer. Peers in `-peers` need no file. |
| `vapid.pem` *(secret)* | The Web Push signing key | **Required.** A new key invalidates every phone's subscription: each must turn notifications on again. |
| `push-subscriptions.json` | Phones subscribed to push | **Required**, or each phone re-subscribes. |
| `handoff-template.md` | Your handoff template, if you made one | **Required** if present. |
| `settings.json` | The host's agent settings: default kind, model and thinking level per kind, allowed kinds (set in the app's Peers screen or with `comebye settings set`; the hub edits a peer's through the proxy) | Re-enter them (or seed with `-default-kind` / `-allowed-kinds`); starts fall back to the guess until then. |
| `kinds.json` | When each agent kind last worked here (orders the launch form) | Rebuildable; refills as agents work. |
| `agent-token` *(secret)* | The local CLI's token | Rebuildable: a new one is made at start. Only the `comebye` CLI run on this host needs to read the new one. |
| `repo-health.json` | Damaged repositories git reported | Rebuildable (the daily fsck refills it); meaningless on a hub-only hub. |
| `uploads/` | Images sent from the app for agents on this host | Disposable. |
| `recall/index.db` | The transcript search index (`comebye archive index` builds it) | Rebuildable from the archive. **Not under `-state-dir`**: `-recall-index` defaults to `~/.local/state/comebye/recall/index.db` whatever `-state-dir` says; point `-recall-index` at the volume if the hub should keep it. |
| `hub.lock`, `.healthz` | The lock (above) and the writability probe's scratch file | **Never restore.** Created at start. |
| `coordinator/`, `locks/`, `stt/` | Seen on a long-lived host: scratch the coordinator agents and the archive shipper keep (`locks/` holds the shipper's per-host `archive-<host>.lock`) | Not read by a hub-only hub. |

Every JSON file is written whole to a temp file, synced and renamed, so a
copy taken while the hub runs contains each file either before or after a
change, never half of one. A copy is not a snapshot across files (a worker
filed in `ledger.json` while `todo.json` was copied earlier). For a backup that
is also consistent across files, take it with the hub stopped (a StatefulSet
scaled to 0) or from a volume snapshot.

**What hard-codes the host name.** Agent ids are `<host>/<pane>`, and that id
is stored in `ledger.json` (`host`, `agent_id`), `todo.json` (who waits),
`queue.json` and `roles.json`. The `-host-name` of the
hub that wrote them is therefore **part of the data**. When a hub moves:

1. Give the new hub a `-host-name` that is **not** the old hub's, and not the
   pod's hostname (a StatefulSet pod is `comebye-0`; the default host name is
   the machine's short hostname, so always set `-host-name` explicitly).
2. Register the machine that used to be the hub **as a peer under its old
   host name** (`comebye peer add OLDNAME https://...`), so the ids already in
   the ledger (`OLDNAME/w1:p1`) resolve to its agents again. A peer cannot
   take the hub's own name; that is why step 1 matters.
3. Keep the **tailnet name** if phones and peers know the hub by it: the
   browser's push subscriptions and the app's saved URL are tied to that origin,
   and peers' `-hub` URLs point at it.
4. The archive's per-host claim (`hosts/<host>.json`) records the machine that
   writes a host's transcripts, by machine id (else hostname). It matters
   only to a hub that ships transcripts, which a hub-only hub does not.

### Backup and restore

Backup (the hub may be running; see the caveat above):

```sh
tar -C /var/lib/comebye --exclude=./hub.lock --exclude=./.healthz \
    -czf comebye-state-$(date +%Y%m%d-%H%M%S).tgz .
chmod 600 comebye-state-*.tgz     # it holds vapid.pem and agent-token
```

Restore into an empty directory, with **no hub running on it**:

```sh
mkdir -m 700 /var/lib/comebye && tar -C /var/lib/comebye -xzf comebye-state-XXXX.tgz
comebye serve -hub-only -state-dir /var/lib/comebye -host-name hub -ts-allow-login you@example.com
```

Check it: `curl localhost:8741/readyz`, then `comebye todo list` and
`comebye ledger` with `COMEBYE_STATE_DIR=/var/lib/comebye` show your data. To
rehearse a restore without touching the live hub, extract the archive into a
scratch directory and start a second hub there on **another port** (`-addr
127.0.0.1:18761`) and its own `-state-dir`: the lock is per directory, so it
does not collide. Do this before you rely on a backup, and again after you
change anything about where the hub's state lives.

## Upgrading

`comebye upgrade` replaces the installed binary and restarts the user
service, on this host only. Run it on each host (the peer first, then the
hub): it deliberately does not reach into other hosts, so it needs no extra
trust.

Upgrading is yours alone: `comebye upgrade` first asks this host's Comebye
(`POST /api/upgrade/permit`) and installs nothing if it refuses. Run it from
your own terminal with `--login you@example.com` (or `COMEBYE_LOGIN` set);
from an agent's pane, or with the agent token, it is refused. `--dry-run`
installs nothing and asks nothing. If the server cannot be reached to ask,
put the previous binary back by hand (`cp ~/.local/bin/comebye.prev
~/.local/bin/comebye`) and start it.

```sh
comebye upgrade --dry-run          # download + verify the latest release, change nothing
comebye upgrade                    # install the latest release
comebye upgrade --version v0.2.0   # a specific release
comebye upgrade --from-source --ref origin/main   # unreleased: build in a temp worktree of the current checkout (runs go vet + go test)
comebye upgrade --rollback         # put comebye.prev back
```

What it does:

1. Reads `comebye -version` of `~/.local/bin/comebye` (override: `--bin`).
2. Release (the default): downloads `comebye_<os>_<arch>.tar.gz` and
   `SHA256SUMS` from the GitHub release (`COMEBYE_RELEASES_URL` overrides the
   base), verifies the checksum and that the binary reports the tag. No Go
   toolchain needed. `--from-source` instead fetches, builds the commit
   with the version stamped in, and runs `go vet` and `go test`.
3. Same version: nothing to do. An older version is refused unless
   `--force` (use `--rollback` to go back to the previous binary).
4. Copies the old binary to `comebye.prev`, renames the new one over it
   (atomic, so the running process is unaffected), and runs
   `systemctl --user restart comebye`. The unit file and its drop-ins are
   never touched.
5. Smoke check, using the new binary and this host only: the unit is
   active; `whoami` reaches the local server; its `index.html` is served;
   the server's `X-Comebye-Version` header (on any `/api` response) equals
   the version just installed, else it is a failure (a target as old as
   v0.2.0, which does not send the header, passes with a note);
   `agents --host <this host>` runs; on a hub `ledger`, `queue` and
   `sweep --dry-run` exit 0 (a sweep that fails only because another host
   is unreachable is a warning); the journal since the restart has no
   error-level lines. On a peer, `ledger`, `queue` and `sweep` go through
   the hub, so a hub that is down or restarting is a warning, never a
   failure.
6. If the restart or the smoke check fails, it restores `comebye.prev`,
   restarts, and exits non-zero saying so. On success it prints the
   versions and the manual rollback command
   (`cp ~/.local/bin/comebye.prev ~/.local/bin/comebye && systemctl --user restart comebye`).

### Without systemd (sandbox hosts)

A host with no systemd user unit, such as an OpenShell sandbox whose init
loop keeps `comebye` running, upgrades with `--restart exit` (the default
when `systemctl` is missing or has no `comebye` unit; `--restart systemd`
forces the unit):

```sh
comebye upgrade --restart exit            # or just: comebye upgrade
comebye upgrade --restart exit --pid 123  # when several comebye servers run as this user
```

Steps 1 to 4 are the same: the same checksum, version and downgrade checks,
the same `comebye.prev`. The restart is different: instead of
`systemctl restart`, it sends the running server SIGTERM (it logs "shutting
down" and exits 0), waits for it to go, and relies on the supervisor to start
`~/.local/bin/comebye` again. The server is found by its command line: a
`comebye` process of this user with no subcommand (only flags). The smoke
check is the same minus the unit and journal checks: it waits (up to 30 s)
for the local server to answer, then runs the same `whoami`, `index.html`,
served-version, `agents` and `ledger` steps. If the server never comes back
(nothing restarts it), it restores `comebye.prev`, signals again and says so.
The supervisor must therefore start the binary by name from a PATH where
`~/.local/bin` comes first; see [sandbox hosts](sandbox-hosts.md).

### macOS (launchd)

On a Mac comebye runs as a launchd user agent (for example
`~/Library/LaunchAgents/com.jhjaggars.comebye.plist`, label
`com.jhjaggars.comebye`, `RunAtLoad` and `KeepAlive` true, program
`~/.local/bin/comebye`). `comebye upgrade` there needs no flags: with no
systemd it checks that `launchctl print gui/<uid>/<label>` knows the agent
and uses the **launchd** restart mode. The label is, in order: `--launchd-label`
(or `COMEBYE_LAUNCHD_LABEL`), the label of the plist in `~/Library/LaunchAgents`
whose arguments name the installed binary, else `com.jhjaggars.comebye`.

```sh
comebye upgrade                              # the latest release
comebye upgrade --launchd-label my.label     # an agent with another label
comebye upgrade --restart launchd            # force the mode
```

Steps 1 to 3 are as above. The restart is
`launchctl kickstart -k gui/<uid>/<label>` (kill and start again; no /proc
is read). The wait is until `launchctl print` says `state = running` and the
local server answers; then the same smoke check runs, minus the journal check
(launchd writes the log to the plist's `StandardOutPath`). A failure restores
`comebye.prev`, kickstarts again and exits non-zero. A binary built by the
release (Go links an ad-hoc signature on darwin/arm64) and installed by
`upgrade` runs as is: it needs no `codesign` and carries no quarantine
attribute, since `upgrade` downloads it itself rather than through a browser.
Manual rollback: `cp ~/.local/bin/comebye.prev ~/.local/bin/comebye && launchctl kickstart -k gui/$(id -u)/com.jhjaggars.comebye`.
Run `upgrade` from a terminal or ssh session, not from a process the agent
itself started: the kickstart would kill it.

`COMEBYE_UPGRADE_RESTART` sets the default for `--restart`.

A binary that predates `comebye upgrade` cannot run it. On such a host,
bootstrap once from the release tarball, then use the command from then on.
The tarball extracts to a `comebye_<os>_<arch>/` directory (the binary,
`comebye.service`, LICENSE and README), not to a bare `./comebye`:

```sh
d=$(mktemp -d) && cd "$d"
curl -fsSLO https://github.com/jhjaggars/comebye/releases/latest/download/comebye_linux_amd64.tar.gz
curl -fsSLO https://github.com/jhjaggars/comebye/releases/latest/download/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS && tar -xzf comebye_linux_amd64.tar.gz
comebye_linux_amd64/comebye upgrade
```

The binary runs from the extracted directory, and `upgrade` installs to
`~/.local/bin/comebye` whatever its own path. Swap `linux_amd64` for the
host's os and arch.

## Upgrading from herdr-phone

Comebye was called herdr-phone. An existing install keeps working after the
rename:

- `HERDRPHONE_*` environment variables are still read (each logs a
  deprecation note once); rename them to `COMEBYE_*`.
- On first start with the default state directory, `~/.local/state/herdr-phone`
  is moved to `~/.local/state/comebye`, so the VAPID key and push
  subscriptions carry over and phones keep their notifications.
- The unit reads `~/.config/herdr-phone/env` as well as
  `~/.config/comebye/env`. To switch over:

```sh
mkdir -p ~/.config/comebye && mv ~/.config/herdr-phone/env ~/.config/comebye/env
systemctl --user disable --now herdr-phone
cp deploy/comebye.service ~/.config/systemd/user/ && systemctl --user daemon-reload
systemctl --user enable --now comebye
```

The URL (your Tailscale Serve name) does not change, so an installed home
screen app keeps working; iOS shows the new name only after it is added
to the home screen again.

## Worktree layout and git config per forge

Each worker gets its own git worktree under `-worktree-root` (default
`~/.worktrees`). `-worktree-layout` (`COMEBYE_WORKTREE_LAYOUT`) picks the
path's shape. Slashes in the branch become `-`.

| Layout | Path | Example |
| --- | --- | --- |
| `name` (default) | `<root>/<repo>/<branch>` | `~/.worktrees/widget/fix-login` |
| `origin` | `<root>/<host>/<owner>/<repo>/<branch>` | `~/.worktrees/github.com/acme/widget/fix-login` |

Under `origin`, the host, owner and repository come from the primary
checkout's `origin` remote, read the same way the hub reads a project's
origin. `git@github.com:acme/widget.git`, `ssh://git@github.com:22/acme/widget.git`
and `https://user@github.com/acme/widget` all give `github.com/acme/widget`:
the host is lower-cased, and the scheme, user, port and `.git` are dropped.
A repository whose origin does not name exactly a host, an owner and a
repository gets the `name` shape instead:

- no `origin` remote;
- a local path or a `file://` URL;
- an ssh host alias with no dot in it (`gh:acme/widget`, with the real host
  in `~/.ssh/config`). Put the real host name in the URL to get the
  `origin` shape;
- a nested owner, such as a GitLab subgroup (`gitlab.com/group/sub/widget`).

Choose `origin` when two of your repositories share a name, such as a fork
and its upstream, or `widget` on two forges. Under `name`, their workers on
the same branch would want the same directory. It also helps tools that work
by directory (direnv, per-directory toolchains, editor settings), which
can then tell forges and owners apart.

Changing the setting affects new worktrees only. Existing ones stay where
they are and keep working, because every host reads both shapes, whatever
its own setting. A hub reads its peers' paths without knowing their layout,
so hosts may differ. Where git knows a worktree's repository (herdr's
checkout info, or the worker's ledger entry), that wins over the path.

### HTTPS fetch, SSH push

A common setup is to fetch over HTTPS and push over SSH, so that your SSH
agent signs every push. Git's `pushInsteadOf` does this. Scope it by
remote, with `includeIf "hasconfig:remote.*.url:…"` (git 2.36 or later).
That covers a primary checkout and every worker worktree made from it, under
either layout, with no change to the layout:

```ini
# ~/.gitconfig
[includeIf "hasconfig:remote.*.url:https://github.com/**"]
    path = ~/.config/git/github-push-ssh.inc
```

```ini
# ~/.config/git/github-push-ssh.inc
[url "git@github.com:"]
    pushInsteadOf = https://github.com/
```

`git remote get-url --push origin` shows the URL a push will use, and
`git remote get-url origin` shows the one a fetch uses.

**Scoping by path.** An `includeIf "gitdir:…"` matches the location of
the repository's git directory. For a linked worktree, that directory sits
inside the primary checkout (`~/code/widget/.git/worktrees/fix-login`), not
in the worktree's own path. So:

- `includeIf "gitdir:~/code/work/"` covers the checkouts under
  `~/code/work` and every worker worktree made from them, under either
  layout;
- `includeIf "gitdir:~/.worktrees/"` matches none of comebye's worktrees,
  and neither does `gitdir:~/.worktrees/github.com/`.

```ini
# ~/.gitconfig
[includeIf "gitdir:~/code/work/"]
    path = ~/.config/git/github-push-ssh.inc
```

To scope by the worktree's own path, which is what the `origin` layout
makes possible, use a tool that works by directory. For example, with direnv,
a `~/.worktrees/github.com/.envrc` holds:

```sh
export GIT_CONFIG_COUNT=1
export GIT_CONFIG_KEY_0='url.git@github.com:.pushInsteadOf'
export GIT_CONFIG_VALUE_0='https://github.com/'
```

This only applies in a shell that runs direnv's hook, and an agent's own
commands may not. The remote-scoped include above applies everywhere.

## Pushes from workers: the push hook and branch protection

Workers are told never to force-push, never to delete another branch and
never to push the default branch unless they are landing. Two things make
that hold beyond the wording of a brief.

**The push hook (per host, off by default).** `comebye settings set
--push-hook on --login you@example.com` (add `--host H` for a peer) makes
that host put a pre-push hook into every worktree it starts a worker in.
The hook refuses:

- a forced update: any push that is not a fast-forward of what the remote
  has (`--force`, `--force-with-lease`, a `+` refspec);
- the delete of a branch or tag that is not the worker's own branch (the
  worktree's branch, or its handoff's), and the delete of the default
  branch always;
- a push to the remote's default branch (`refs/remotes/<remote>/HEAD`, else
  `main` and `master`), unless the worktree's handoff is landing, which
  only `comebye land` does after you OK it. When the hub cannot be asked,
  the push to the default branch is refused.

It runs the repository's own pre-push hook first (`core.hooksPath`, else
`.git/hooks/pre-push`), and a refusal there stands. A refused push fails
with a `refused` line from `comebye pushhook pre-push` that names the ref and the reason.

It is set per worktree: `core.hooksPath` in the worktree's own
`config.worktree`, which needs `extensions.worktreeConfig` on in the
repository. Your primary checkout and its other worktrees keep their hooks.
`git rev-parse --git-path hooks` in a worktree shows which hooks it runs.

To turn it off: `comebye settings set --push-hook off --login you@example.com`.
The next worker start in a worktree takes the hook out, and so does the hook
itself at the worktree's next push. By hand, in a worktree:
`git config --worktree --unset core.hooksPath`.

**Branch protection (at the remote, yours to turn on).** The hook guards
against mistakes; `git push --no-verify` skips it. Only the remote can
refuse a push whatever the client does. On GitHub, protect the default
branch (Settings, then Branches or Rules) with:

- **Allow force pushes** off;
- **Allow deletions** off;
- optionally, **Require status checks to pass** with your CI, and
  **Require linear history** if you land with fast-forwards.

Leave **Require a pull request before merging** off if your coordinators
land by pushing a fast-forward to the default branch: with it on, those
pushes are refused.

Check that it is on (with the `gh` CLI, from the primary checkout):

```sh
gh api "repos/{owner}/{repo}/branches/$(git symbolic-ref --short refs/remotes/origin/HEAD | sed 's|^origin/||')/protection" \
  --jq '{force_pushes: .allow_force_pushes.enabled, deletions: .allow_deletions.enabled}'
```

It should print `{"deletions":false,"force_pushes":false}`. A `404 Branch
not protected` means classic protection is off. If you protect the branch
with a ruleset instead (rules **Restrict deletions** and **Block force
pushes**), check with
`gh api "repos/{owner}/{repo}/rules/branches/main" --jq '[.[].type]'`, which
should list `deletion` and `non_fast_forward`. On other forges the same settings
are usually called protected branches (GitLab: **Allowed to force push**
off).

## Configuration

| Flag | Environment | Default | Description |
| --- | --- | --- | --- |
| `-addr` | | `127.0.0.1:8741` | Listen address. Keep it on loopback and use Tailscale Serve for TLS. |
| `-sock` | `COMEBYE_SOCK`, then `HERDR_SOCKET_PATH` | `~/.config/herdr/herdr.sock` | herdr API socket path, for a herdr listening somewhere other than its default. `~` is expanded. herdr sets `HERDR_SOCKET_PATH` in its panes, so a comebye started in one finds that herdr. |
| `-ts-allow-login` | `COMEBYE_TS_ALLOW_LOGIN` | (none) | Comma-separated Tailscale logins admitted via Tailscale Serve identity headers. Requires a loopback `-addr`. Required unless `-insecure-no-auth`. |
| `-insecure-no-auth` | | `false` | Start without `-ts-allow-login`, serving an unauthenticated API to anyone who reaches the port (your whole tailnet through Serve). For local testing only. |
| `-allow-host` | `COMEBYE_ALLOW_HOSTS` | (none) | Extra `Host` names the server answers to, besides `localhost`, loopback IPs and `*.ts.net`. Repeatable or comma-separated. Other hosts get 421 (DNS rebinding protection). |
| `-host-name` | `COMEBYE_HOST_NAME` | short hostname | This host's name in agent IDs (`<host>/<pane>`), URLs and the UI. Lowercase DNS label. |
| `-peers` | `COMEBYE_PEERS` | (none) | Makes this instance a hub: comma-separated `name=https://host.tailnet.ts.net` (name optional; several addresses per peer, tried in order, `|`-separated). `https` Serve URLs only; requires `-ts-allow-login`. |
| `-hub-mode` | `COMEBYE_HUB_MODE` | `false` | Makes this instance a hub even with no peers yet, so they can be added at runtime (`comebye peer add`). Implied by `-peers` or by stored peers. Requires `-ts-allow-login`. |
| `-ts-allow-tag` | `COMEBYE_TS_ALLOW_TAGS` | | **Removed**: ignored with a warning. Use `-ts-allow-cap`. |
| `-ts-allow-cap` | `COMEBYE_TS_ALLOW_CAP` | (none) | On a hub: the app capability that admits a tagged node through Serve (run Serve with `--accept-app-caps`). See [A capability through Serve](#a-capability-through-serve). |
| `-peer-listen` | `COMEBYE_PEER_LISTEN` | | **Removed**: ignored with a warning. Tagged nodes use the Serve URL with `-ts-allow-cap`. |
| `-peer-self-register` | `COMEBYE_PEER_SELF_REGISTER` | `false` | On a hub: let a node holding the capability register itself as a peer. Needs `-ts-allow-cap`. |
| `-ts-socket` | `COMEBYE_TS_SOCKET` | `/var/run/tailscale/tailscaled.sock` | tailscaled's LocalAPI socket (WhoIs; this node's name for `-announce`). |
| `-announce` | `COMEBYE_ANNOUNCE` | `false` | On a peer with `-hub`: announce this node to the hub as a peer at startup. |
| `-announce-url` | `COMEBYE_ANNOUNCE_URL` | `https://<this node's name>` | The Serve URL to announce; must be this node. |
| `-peer-domains` | `COMEBYE_PEER_DOMAINS` | (none) | Extra tailnet domain suffixes (comma-separated) allowed for peers added at runtime; `*.ts.net` is always allowed. Not applied to `-peers`. |
| `-launch` | `COMEBYE_LAUNCH` | `true` | Let the app start new agents (see [Launching agents](agents.md#launching-agents)). |
| `-launch-root` | `COMEBYE_LAUNCH_ROOTS` | `~/code` | Directory inside which agents may be launched (symlinks resolved). Repeatable or comma-separated; roots that do not exist are ignored. |
| `-release-repo` | `COMEBYE_RELEASE_REPO` | empty (off) | On the hub: the comebye checkout the To do page's **Approve release** button tags from, using this server's own `git` and `gh` credentials. See [Releasing](releasing.md#from-the-app). |
| `-release-upgrade` | `COMEBYE_RELEASE_UPGRADE` | `false` | Let the To do page's **Upgrade** button run `comebye upgrade --version` on this host (needs `systemd-run`; on a peer it also needs `-hub`, and `-ledger=false` needs `-hub` with it). |
| `-release-dry-run` | `COMEBYE_RELEASE_DRY_RUN` | `false` | Both buttons do every check and change nothing: no tag, no install. For trying it out. |
| `-release-deploy-cmd` | `COMEBYE_RELEASE_DEPLOY_CMD` | empty (off) | On the host that owns `-release-repo`: a command (absolute program path and arguments, no shell) that a release item's second button runs once the build passed, with the version appended as the last argument and in `COMEBYE_RELEASE_VERSION`. Approve release never runs it. See [Releasing](releasing.md#deploying-a-release-your-own-command). |
| `-release-deploy-label` | `COMEBYE_RELEASE_DEPLOY_LABEL` | `Deploy` | The name of that button. |
| `-worktree-root` | `COMEBYE_WORKTREE_ROOT` | `~/.worktrees` | Where workers get their git worktrees (`<root>/<repo>/<branch>`, or see `-worktree-layout`); also allowed for worktree checks and removal. |
| `-worktree-layout` | `COMEBYE_WORKTREE_LAYOUT` | `name` | The shape of worker worktree paths under `-worktree-root`: `name` for `<root>/<repo>/<branch>`, or `origin` for `<root>/<host>/<owner>/<repo>/<branch>` taken from the repository's origin URL (git@, ssh:// or https://), falling back to `name` when the repository has no origin that names all three. `origin` keeps the paths distinct per forge and owner, for tools that work by directory (direnv, per-directory toolchains). Every host reads both shapes. See [Worktree layout and git config per forge](#worktree-layout-and-git-config-per-forge). |
| `-scratch-dir` | `COMEBYE_SCRATCH_DIR` | `/tmp` | The temporary directory agents leave scratchpads (`claude-<uid>/…`) and `tmp.*` directories in. Removing a session cleans up its scratchpad and stops processes left running in its worktree; a periodic prune and `comebye scratch` do the rest; Status shows how full it is. Empty turns all of that off. See [Scratch space](agents.md#scratch-space-tmp). |
| `-park-suggest-after` | `COMEBYE_PARK_SUGGEST_AFTER` | `24h` | How long an agent must have been idle before the app suggests parking it: a "can park" chip on its row and a one-tap review (park several at once). The guards are live checks: idle or done, a worker or ad-hoc session in its own worktree (never a coordinator or a repository's home session), no open question of its own, no background task, nobody typing in its box, and a clean worktree. With `-park-mode suggest` nothing is parked by itself. At least `1h`; `0` turns the suggestions off. See "Park and resume" in [Agents](agents.md). |
| `-park-mode` | `COMEBYE_PARK_MODE` | `auto` | `auto`: the hub parks an agent by itself when it has been idle for a day (at least `-park-suggest-after`), its worktree is clean (no edits, no untracked files; unpushed commits are fine), it is not a coordinator, and it has no open question, queued prompt, background task, loop or wakeup (a `CronCreate` or `ScheduleWakeup` still pending in its session). It shows under *Recently closed* as "parked automatically", with an audit entry and a digest line; at most 2 per minute and 10 per hour. A guard the hub cannot read leaves it suggested only. `suggest`: only the chip and review. `off`: neither. |
| `-park-retention` | `COMEBYE_PARK_RETENTION` | none | Retired (#154): accepted and ignored. The hub no longer proposes removing parked agents by age; a worker's finished session is archived and kept until you remove it (docs/lifecycle.md, "The ladder"). |
| `-scratch-prune-every` | `COMEBYE_SCRATCH_PRUNE_EVERY` | `1h` | How often the prune runs; `0` turns it off. |
| `-tmp-limit` | `COMEBYE_TMP_LIMIT` | (none) | The most `-scratch-dir` may hold when it is a size-limited volume on a bigger disk, such as a Kubernetes emptyDir's `sizeLimit`. Write it the same way (`256Mi`, `1Gi`). Status then measures the directory against the limit and reports the disk under it separately. Empty: the directory's filesystem is the limit. |
| `-tmp-max-age` | `COMEBYE_TMP_MAX_AGE` | `48h` | How long a `tmp.*` / `hl.*` directory of yours must be untouched before the prune removes it; negative leaves them alone. |
| `-public-url` | `COMEBYE_PUBLIC_URL` | (none) | The `https://` URL the hub is reached at (`https://hub.tailnet.ts.net`). `comebye publish` prints page links built from it (a peer's CLI uses its `-hub` URL instead); with `-pages-listen` it is also the one origin allowed to frame a page. |
| `-pages-listen` | `COMEBYE_PAGES_LISTEN` | (none) | A second loopback listener (e.g. `127.0.0.1:8742`) that serves only published pages (`/p/...`): no `/api`, no app, everything else 404. Publish it on its own Serve port (`tailscale serve --bg --https=8443 http://127.0.0.1:8742`), so pages get an origin of their own. Needs `-pages-url`; must differ from `-addr`; loopback when `-ts-allow-login` is set. |
| `-pages-url` | `COMEBYE_PAGES_URL` | (none) | That listener as the browser reaches it (`https://hub.tailnet.ts.net:8443`): the app frames pages from it (its Content-Security-Policy names it), and page links use it. |
| `-hub` | `COMEBYE_HUB` | (none) | On a peer: the hub's `https://` Serve URL (a tagged node uses it too). The coordinator CLI's requests are forwarded there and this instance keeps no ledger. Exclusive with `-peers` and `-hub-mode`. See [Coordinators](agents.md#coordinators). |
| `-ledger` | `COMEBYE_LEDGER` | `true` | Keep the handoff ledger and coordinator roles here (off on a peer with `-hub`). |
| `-default-kind` | `COMEBYE_DEFAULT_KIND` | (none) | The agent kind a start on this host uses when the request names none (a launch, a handoff, a plan step). A seed: a value saved in `settings.json` (the app's Peers screen, `comebye settings set`) wins. Empty: the kind most of the running agents use. Use it to give an ephemeral host (a spot worker) a rule at creation: `COMEBYE_DEFAULT_KIND=pi`. |
| `-allowed-kinds` | `COMEBYE_ALLOWED_KINDS` | (none) | The only agent kinds this host starts, comma-separated (`pi`, or `pi,codex`); anything else is refused (`kind_not_allowed`) and the launch sheet does not offer it. A seed that `settings.json` overrides. Empty: every installed kind. |
| `-coordinator-dir` | `COMEBYE_COORDINATOR_DIR` | `~` | Where the app's Coordinator preset starts a coordinator (may lie outside the launch roots; only that preset uses it). |
| `-coordinator-reset-tokens` | `COMEBYE_COORDINATOR_RESET_TOKENS` | `150000` | Hub: the context size past which the hub marks the coordinator's in-place reset (`/clear` plus a digest) due; it runs when the coordinator is idle with nothing queued. `0` turns it off. Needs `comebye coordinator install-hook`; see [coordinator-reset.md](coordinator-reset.md). |
| `-coordinator-args` | `COMEBYE_COORDINATOR_ARGS` | none | Extra arguments the Coordinator preset passes per agent kind, `KIND=ARGS` (repeatable or `;`-separated), e.g. `pi=--auto` for an install whose Pi has that extension flag. |
| `-hub-only` | `COMEBYE_HUB_ONLY` | `false` | Run with no herdr (nothing waits for a socket) and host no agents; on a hub it implies `-hub-mode`; with `-hub` and `-ledger=false` it is a herdr-less peer (a provisioner pod). Turns launching off here. An explicitly empty `-sock=` means the same. See [A hub with no herdr](#a-hub-with-no-herdr-containers-kubernetes). |
| `-lock-wait` | `COMEBYE_LOCK_WAIT` | `0` | When another comebye holds the state directory, retry this long (once a second) before refusing to start. See [One server per state directory](#one-server-per-state-directory). |
| `-health-addr` | `COMEBYE_HEALTH_ADDR` | (none) | Also serve `/healthz` and `/readyz` (nothing else, no login) on this address, e.g. `:8743`, for probes that cannot reach the loopback listener. |
| `-push` | `COMEBYE_PUSH` | `true` | Enable Web Push. Set `false` on peers. |
| `-state-dir` | `COMEBYE_STATE_DIR` | `$XDG_STATE_HOME/comebye`, else `~/.local/state/comebye` | Holds `vapid.pem`, `push-subscriptions.json`, the `agent-token`, and on the hub `peers.json` (peers added live), `ledger.json` and `roles.json` (dir 0700, files 0600), and an optional `handoff-template.md`; `hub.lock` keeps a second server off it. The CLI reads the token from here too. Every file is listed, with what to do if it is lost, in [The state directory](#the-state-directory-what-is-in-it-and-moving-it). |
| `-push-subject` | `COMEBYE_PUSH_SUBJECT` | `mailto:<first email login>`, else the project URL | VAPID contact, `mailto:` or `https://`; must be a public domain. |
| `-push-excerpt` | `COMEBYE_PUSH_EXCERPT` | `200` | Max characters of the agent's last message in Web Push bodies (end-to-end encrypted); `0` sends none. |
| `-notify-throttle` | `COMEBYE_NOTIFY_THROTTLE` | `30s` | Minimum interval between repeat notifications per agent and kind (both channels). |
| `-notify-kinds` | `COMEBYE_NOTIFY_KINDS` | `blocked,question,done,plan` | Which notifications to send: `blocked`, `question` (finished on a question), `done`, `plan` (every worker of a plan finished, or it needs a look); `none` for none. |
| `-notify-done-digest` | `COMEBYE_NOTIFY_DONE_DIGEST` | `0` | Collect "done" notifications for this long after the first and send one digest; `0` sends each at once. |
| `-notify-blocked-delay` | `COMEBYE_NOTIFY_BLOCKED_DELAY` | `15s` | Wait this long before a "needs input" notification and drop it if the agent is no longer blocked; `0` notifies at once. |
| `-ntfy-url` | `COMEBYE_NTFY_URL` | `https://ntfy.sh` | ntfy server root URL; empty disables ntfy. |
| `-ntfy-topic` | `COMEBYE_NTFY_TOPIC` | (none) | ntfy topic; empty (the default) disables ntfy. |
| `-ntfy-click` | `COMEBYE_NTFY_CLICK` | (none) | URL opened when an ntfy notification is tapped. |
| `-ntfy-excerpt` | `COMEBYE_NTFY_EXCERPT` | `0` | Max characters of the agent's last message in ntfy notifications; `0` sends no message text. |
| `-ntfy-throttle` | | | Deprecated alias for `-notify-throttle`. |

Flags take precedence over environment variables. Run `comebye serve -h` for
the authoritative list.
