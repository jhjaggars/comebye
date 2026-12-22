# Worker VMs

`tools/worker` builds a worker VM on Google Compute Engine **or AWS EC2**
(`provider = gcp|aws`), a sandbox on an **OpenShell gateway**
(`provider = openshell`, see [OpenShell sandboxes](#openshell-sandboxes)), or a VM on a
**KubeVirt cluster** (`provider = kubevirt`, see [KubeVirt VMs](#kubevirt-vms)), puts it on your tailnet as a **tagged, persistent** node (`tag:worker`) and lets it join the
comebye hub. After that, comebye does the rest: launching agents, handoffs
and repo checkouts go through the hub like any other peer. The tool does no
agent orchestration and clones no repositories.

It is a separate Go program in this module, not a `comebye` subcommand: the
server binary is a phone app that every host runs, and does not need cloud and
Tailscale-admin code in it. It shells out to `gcloud` or `aws` and `ssh`, and
speaks the Tailscale API over HTTPS with the standard library. The cloud part
sits behind one `Provider` interface; enrolment, the bootstrap scripts, the hub
join and the order of `destroy` are the same for both clouds.

```sh
go run ./tools/worker <command>      # or: go build -o ~/.local/bin/comebye-worker ./tools/worker
```

| Command | What it does |
|---|---|
| `create NAME [--dry-run] [--comebye-version vX.Y.Z] [--spec FILE\|-] [--events]` | Builds the VM, enrols it, bootstraps it, waits for the hub. Safe to re-run: it resumes where it stopped and never mints a second key for a node that is already enrolled. `--dry-run` prints the plan and touches nothing. `--spec` and `--events` are for a caller that is a program: see [Driving the tool from a program](#driving-the-tool-from-a-program). |
| `status [NAME]` | One worker: GCE state, tailnet address, comebye version and units, the tailnet device, the hub's view (with a version-mismatch warning). Without a name: every labelled instance and disk and every `tag:worker` device. |
| `stop NAME` / `start NAME` | Stop or start the VM. The tailnet node and the hub's peer entry stay (the hub shows it unreachable). `start` re-reads the host key from GCE (the external IP changes) and waits for comebye. |
| `archive NAME` / `archive --all` | Copies a running worker's sessions to the transcript archive, and verifies them. Safe to repeat, and leaves the agents running. `--all` covers every running worker of every worker setup on this machine (below) and skips stopped ones; `--all --dry-run` lists them and copies nothing. See [Sessions and the archive](#sessions-and-the-archive). |
| `destroy NAME [--delete-data-disk] [--no-archive] [--yes]` | Asks you to type the name (`--yes`: the caller has already confirmed, so it does not ask). Saves the worker's sessions to the archive, and **refuses** if it cannot. Then signs the agents out, `tailscale logout`, deletes the tailnet device (only one with the exact hostname **and** the tag), removes the hub's peer entry, deletes the VM. The data disk is kept unless you pass the flag. `--no-archive` skips the save, and the sessions are lost. |
| `preflight [--json]` | Read-only. Are the credentials this config needs usable: `aws`, `gcp`, `tailnet`, `openshell`, `ssh`, each `ok`, `missing`, `expired` or `error` with a one-line note (a profile or gateway name, never a key, token or account id). |
| `catalog [--kind aws] [--region R] [--families f1,f2] [--types t1,t2] [--score t1,t2] [--refresh] [--json]` | Read-only. The instance table: vCPU, memory, arch, GPUs, spot price per zone, on-demand price, AWS Spot Advisor interruption band, and an estimate (price + $0.005/h IPv4 + disks at $0.08/GB-month). Arm rows are listed but `selectable: false`. See [Prices](#prices-and-the-read-only-commands). |
| `status --json [NAME]` | Read-only, cloud API only: state, launch time, last stop, type, mode (spot/on-demand) and the caps, for one worker or all of them. |
| `login NAME claude\|codex` | Runs the agent's own sign-in on the VM over ssh. You open the printed URL in your browser; the credential is created on the VM and nothing is copied from your machine. |

## Driving the tool from a program

Everything below is opt-in; with none of these flags the tool behaves as before.

- **`--events`** (create, destroy): stdout carries one JSON line per stage
  transition and nothing else; the text a person reads moves to stderr.
  `{"v":1,"seq":12,"stage":"instance","step":"4/9","state":"running","msg":"..."}`.
  `state` is `running`, `ok`, `failed`, or `planned` (a `--dry-run` lists every
  stage that would run). The stages of a VM are `network`, `ssh_key`,
  `data_disk`, `instance`, `ssh`, `bootstrap`, `tailnet`, `agents`, `hub`; a
  sandbox has `sandbox`, `tailnet`, `settings`, `hub`. A `failed` event carries a
  `class` the caller can act on: `spot_capacity` (with the `zone`),
  `creds_expired`, `quota`, `bootstrap_failed`, `needs_input` or `other`. Only
  those fields exist, every message is one short line, and keys, tokens and
  bearer strings are removed before a line is written. A problem found before
  any stage (a bad spec or config) is a `failed` event for the stage `config`.
- **`--spec FILE|-`** (create): one JSON request laid over the config. Fields
  (all optional): `kind` (`gcp`, `aws`, `openshell`), `name`, `type`, `spot`,
  `zone`, `boot_disk_gb`, `data_disk_gb`, `idle_minutes`, `max_run` (`"24h"`, or
  `""` for none), `agents`, `llm_key` (`false` leaves the gateway key out; `true`
  needs `llm_gateway_url` in the config), `budget_cap_usd`,
  `destroy_after_hours`. **Unknown fields are refused**, and the result passes the
  same checks as the config file. What is per node stays in the config: profile,
  project, `hub_url`, `ts_allow_login`, `ssh_source_cidr`. The name may come from
  the spec (`create --spec -`); if both are given they must match. A sandbox has no
  machine, zone or disks, so those fields are refused for `kind: openshell`.
- **A zone per request (AWS).** `zone` need not be `aws_az`. The zone the config
  names keeps its subnet `comebye-worker-subnet` (`subnet_range`); any other zone
  gets its own subnet, made on first use, named `comebye-worker-subnet-<zone>` in
  a /24 inside `vpc_range` (needs a /17 or larger; the default /16 is fine). A data
  disk is bound to its zone, so a host built in one zone resumes there. `destroy`
  removes every subnet the tool made once nothing uses the network.
- **`--no-prompt`** (global, or after the command): nothing reads a terminal.
  The destroy confirmation, the hidden Tailscale-key prompt and the interactive
  `login` become a `needs_input` error. `destroy --yes` is the way for a caller
  that did its own confirmation; with neither flag the prompts work as before.

## Prices and the read-only commands

`preflight`, `catalog` and `status --json` make only read calls, so a node can
use them with a narrow IAM policy: `tools/worker/iam/readonly-policy.json` is a
draft (nothing in this repo creates it). `catalog` needs no AWS login for its
main columns, which come from public data and are labelled so in the app:
specs and on-demand prices from AWS's Price List bulk file for the region
(streamed: a few hundred MB are downloaded and only Linux shared-tenancy
instances of the allowed families are kept; 24 h cache), the region-wide spot
price from the feed behind AWS's spot-pricing page (`spot.js`, undocumented, so
the column is empty rather than wrong if its shape changes; 15 min) and the
public Spot Advisor data file (24 h; also not an API with a contract). With a
login it adds `ec2 describe-spot-price-history` for per-zone prices (15 min)
and, with `--score`, `ec2 get-spot-placement-scores` for a shortlist of at most
10 types (30 min); those are optional sources, and their failure does not mark
the catalog degraded. Each source is cached in `<state_dir>/provision/catalog-aws-<region>.json`
with its own `fetched_at`; a refresh that fails (login expired, no network)
serves the cache and sets `degraded` (`creds_expired` or `error`) with the
source marked `stale`; with no cache at all it fails. One refresh runs at a
time. Which families are priced: `--families`, else `allowed_families`, else a
short default list.

`tools/worker/testdata/aws-shim/aws` is a recording shim: put its directory on
`PATH` with `AWS_SHIM_LOG=FILE` and it logs every call, refuses (exit 99) any
call that is not a read, and passes the rest to the real `aws` (or, with
`AWS_SHIM_FIXTURES=DIR`, answers from canned files, which is how the tests and
a no-account run use it).

With `budget_cap_usd` or `destroy_after_hours` in a spec, `create` also writes
the caps and the launch price as tags on the AWS instance
(`comebye-budget-cap-usd`, `comebye-destroy-after-hours`,
`comebye-launch-price-usd-hour`), and `status --json` reads them back. The
price is read just before launch and left out if it cannot be read.

**The spot price, when a spot VM is asked for.** An AWS spot `create` (and its
`--dry-run`) prints one line with the price now, read live with
`describe-spot-price-history` for the type and zone (the cheapest zone when the
chosen one has none), next to the on-demand price and a rough day of it:

```
spot price now: t3.xlarge in us-east-1a $0.0624/h (on-demand $0.1664/h, 63% less); about $1.50/day for the instance while it runs
```

The figures are the instance alone (the public IPv4 and the disks are extra).
In a real create the line comes just before the instance is launched; in the
dry run it is the first line of the plan, so the plan does one read-only AWS
call. If the read fails (an expired login, a timeout) the line says
`price unavailable` with why, and nothing waits on it: the launch goes ahead
at the market price, up to on-demand, and the budget caps work as before. With
`--events` the same quote is also a stdout line `{"v":1,"price":{type, region,
zone, spot_usd_hour, spot_usd_day, on_demand_usd_hour, unavailable}}`, which
the provisioner passes on as `spot_now` (below). GCE, on-demand AWS, OpenShell
and KubeVirt print no such line.

## Adding a host from the app (a provisioner)

Peers → Hosts → **Add host…** (at the top of the hosts list, where a
provisioner is set up) opens a wizard: the node and what to build, a size from
the node's price list, the options, then a review that asks the node for the
plan. For an AWS spot VM the review shows the spot price now, read live by the
node for the chosen size and zone, beside the on-demand price and a day of it
(or "price unavailable", which does not hold the create up). The "Hosts built
here" card under the hosts list shows what each built host has cost, with
Destroy…. (The old Prices tab is gone; a `#/peers/~prices` link lands on Hosts.)

- **The provisioner** is a peer that holds the cloud login. Build the tool
  (`go build -o ~/.local/bin/comebye-worker ./tools/worker`), give it a config
  (`~/.config/comebye-worker/config`, see `tools/worker/config.example`:
  `aws_profile` should be a dedicated narrow profile, `aws_region` its own
  region, `allowed_regions` the regions the app may ask about), and start the
  peer's comebye with `-provision-config ~/.config/comebye-worker/config`
  (`COMEBYE_PROVISION_CONFIG`; `-provision-worker` or `COMEBYE_PROVISION_WORKER`
  names the binary, default `comebye-worker` on `PATH`). It needs `-ledger=false`
  and `-hub` like every peer, and `-ts-allow-login`. The tool runs there as a
  subprocess with a filtered environment (PATH, HOME, `AWS_*`, `CLOUDSDK_*`,
  `KUBECONFIG` and `KUBE*` for the kubevirt provider and the like; none of comebye's own variables), in its own process group,
  with a timeout.
- **Several worker configs on one provisioner** (AWS beside KubeVirt, say). A
  worker config belongs to one provider, so a provisioner that runs two clouds
  has two configs. Give each as its own `-provision-config` (repeat the flag),
  or list them, comma-separated, in `COMEBYE_PROVISION_CONFIG`. An entry is
  `CONFIG` or `CONFIG:BINARY`: the binary is that config's own, and without one
  the entry uses `-provision-worker` / `COMEBYE_PROVISION_WORKER`. One entry is
  today's setting and works as before. For example, in the provisioner's env file:

  ```
  COMEBYE_PROVISION_CONFIG=/home/me/.config/comebye-worker/config,/home/me/.config/comebye-worker/kubevirt.conf
  ```

  Each config is named for its `provider=` line (`aws`, `kubevirt`; a second
  config of one provider is `aws-2`). The provisioner records which config owns
  each host (the one that built it, or the one whose `status` reported it), and
  start, stop, status and destroy of a host run that config's binary with that
  config's `-config`. The first entry is the default one. The rest follow it:
  - **Status is read per config.** An expired AWS login shows as
    `aws: <reason>` on the Peers screen's "Not refreshed from the cloud" line, and
    does not hide the KubeVirt host: its own config is read, kept and offered a
    Start button as usual. A failing config's hosts stay as last seen, and no
    safety timer acts on them until it can be read again.
  - **Prices and Add host are per cloud.** `catalog` (the wizard's size step) and Add host
    go through the config whose provider is the chosen cloud (aws, gcp or
    openshell), else the first. KubeVirt has no price list. The credentials check
    in the wizard's node step reports the first cloud config
    (aws, gcp or openshell), else the first config.
  - **A config taken off** leaves its hosts in the book, but nothing is run for them
    through another config: put it back to start or destroy them.
  - `tools/worker` (`go build -o ~/.local/bin/comebye-worker ./tools/worker`) has
    the KubeVirt provider as well as AWS, GCP and OpenShell, so one binary from the
    same checkout can serve every entry; a separate build per config is not needed.
    Only the config differs.
- **The hub** sets `-provision-host NAME` (`COMEBYE_PROVISION_HOST`), the default
  provisioner, which must be a peer it already knows (as for `-release-host`).
  Every other peer that answers is listed too and can be picked in the app;
  with no setting and no peer that answers, Add host… is not offered. The hub
  holds no cloud credential.
- **What the wizard shows**: per credential on the chosen node, `present`,
  `missing`, `expired` or `could not check` with a one-line note (a profile or
  gateway name), never a value; the sizes of the node's own region with the
  price of each type, spot and on-demand, the AWS Spot Advisor band and an
  estimate per hour. Sizes under 2 vCPU or 4 GiB are hidden unless "Show small
  sizes" is ticked. Arm types are listed and can be chosen like any other.
- **Caching**: the node caches each source on disk (types 24 h, spot 15 min,
  on-demand 7 d, advisor 24 h; see above) and the hub caches each answer for 5
  minutes. If the node cannot refresh (an expired login), the app keeps showing
  the last prices with their age and says what to run (`aws login` on that
  node). "Recheck" and "Refresh prices" ask again now (a POST with the page's
  CSRF token; one forced refresh per 20 s).
- **Who may ask**: the user role only. An agent token, a peer forwarding for an
  agent and a tagged node get 403 on every route; the peer answers only its hub.
  See [security.md](security.md).

## Before the first run

1. **A cloud account**, one of:
   - **GCP:** a project with the Compute API enabled and `gcloud` logged in
     (`gcloud auth login`). The tool creates a dedicated VPC, subnet and a
     firewall rule that allows tcp:22 from **one /32** (yours), and nothing else.
   - **AWS:** the `aws` CLI configured (a named profile via `aws_profile`, or
     the usual environment variables). The tool never reads or stores your
     credentials; it only passes `--profile NAME --region R` to the CLI. The
     identity needs EC2 (VPC, instance, volume, security group, console output)
     and read access to the public SSM parameter
     `/aws/service/debian/release/12/latest/amd64`. It creates a dedicated VPC
     (`10.77.0.0/16`), a subnet in `aws_az`, an internet gateway, a route
     table and a security group with one ingress rule: tcp:22 from your /32.
2. **Tailscale OAuth client** (admin console, Settings, OAuth clients) with
   the scopes `auth_keys` (write) and `devices:core` (write), limited to
   `tag:worker`. Put it in a file outside the repo, mode 0600:

   ```sh
   umask 077; mkdir -p ~/.config/comebye-worker
   printf 'client_id=...\nclient_secret=...\n' > ~/.config/comebye-worker/tailscale-oauth
   ```

   Without that file the tool needs a single-use key tagged `tag:worker` that
   you minted by hand. It reads it from a mode-0600 file (`ts_authkey_file`,
   default `~/.config/comebye-worker/authkey`), else a hidden prompt, and with no
   terminal it announces that it is waiting and polls for the file for up to 20
   minutes. Write the file from your own shell so the key stays out of any
   transcript: `umask 077; read -rs k; printf %s "$k" > ~/.config/comebye-worker/authkey; unset k`.
   The file is deleted as soon as the key has been used. It then cannot clear stale
   devices or delete the node on `destroy` (it tells you to).
3. **Tailnet policy** (you apply it; the tool never edits the policy). A
   worker joins the hub through the hub's normal Tailscale Serve URL, admitted
   by an **app capability** granted to `tag:worker`; no extra port and no hub
   firewall change:

   ```jsonc
   {
     "tagOwners": { "tag:worker": ["autogroup:admin"] },
     "grants": [
       // you, your phone and the hub reach a worker's Tailscale Serve (the hub drives it)
       { "src": ["autogroup:member"], "dst": ["tag:worker"], "ip": ["tcp:443"] },
       // a worker reaches ONLY the hub's Serve, and holds the comebye capability there.
       // An app block alone opens no port, so it also needs ip.
       {
         "src": ["tag:worker"],
         "dst": ["comebye-hub"],   // a host alias or tag for the hub
         "ip":  ["tcp:443"],
         "app": { "github.com/jhjaggars/comebye/cap/peer": [{ "role": "worker" }] }
       }
     ]
   }
   ```

   The capability's name is yours to choose, as long as it matches the hub's
   `COMEBYE_TS_ALLOW_CAP`. Remove or narrow any allow-all rule: with one, a
   compromised worker reaches your whole tailnet. There is no rule from one
   worker to another. Needs Tailscale 1.92 or later on the hub.
4. **Hub setup** (its `~/.config/comebye/env`, then restart the hub's comebye
   once). See [Tagged workers](setup.md#tagged-workers-tagworker-vms) and
   [Security](security.md#tagged-nodes-through-serve). Have Serve forward the
   capability, and name it to comebye:

   ```sh
   tailscale serve --bg --accept-app-caps=github.com/jhjaggars/comebye/cap/peer 8741

   COMEBYE_HUB_MODE=1
   COMEBYE_TS_ALLOW_LOGIN=you@example.com
   COMEBYE_TS_ALLOW_CAP=github.com/jhjaggars/comebye/cap/peer
   COMEBYE_PEER_SELF_REGISTER=1
   ```

   Serve on 443 is terminated by tailscaled, so the hub's host firewall is not
   in the path. A worker can do what its workers need (`comebye report`,
   `comebye prompt` to a coordinator or an agent on its own host, adding a
   to-do, the ledger in outline) and register itself; see
   [what a tagged worker reaches](security.md#what-a-tagged-worker-reaches). It
   cannot read other agents' output or transcripts, hand off or mark, or do
   anything the user alone can (keys, answers, launching, removals, the peer
   registry), which Serve answers with 403 or 401. A coordinator cannot run on a
   worker VM.

   Without `COMEBYE_PEER_SELF_REGISTER=1` the tool finishes with the exact
   `comebye peer add NAME https://NAME.<tailnet>.ts.net --tag tag:worker` to
   run on the hub.

   The old peer listener (`COMEBYE_PEER_LISTEN`, `COMEBYE_TS_ALLOW_TAGS`, port
   8742 and its firewall opening) was removed. A worker config with
   `hub_peer_url=http://...:8742` is refused with a message saying so.
   A hub that is unreachable at install time fails the worker's
   `comebye upgrade` smoke check, which asks the hub for the worker's own
   agents.
5. **Config** at `~/.config/comebye-worker/config` (copy
   [`tools/worker/config.example`](../tools/worker/config.example)). The
   required keys are `provider` (default `gcp`), then for GCP the project and
   zone, or for AWS `aws_region` and `aws_az`; and for both your workstation's
   `ssh_source_cidr`,
   `ts_allow_login` (the login that owns the hub device, which the worker
   admits the hub's requests as), `hub_url` (the hub's Serve URL, used to read
   its version and remove the peer entry) and `hub_peer_url`, which becomes
   `COMEBYE_HUB` on the worker: the same Serve URL
   (`https://hub.<tailnet>.ts.net`). Everything else has a default: `e2-standard-4` (GCP) or `t3.xlarge` (AWS),
   20 GB boot, 50 GB data disk (`pd-balanced` or `gp3`), Debian 12 (amd64, or
   arm64 for a Graviton type such as `t4g.medium`), auto-stop after 120 idle minutes.
6. **The hub must run a release** (`vX.Y.Z`). The worker installs the hub's
   version from the release tarball; a hub on a development build is refused
   (pass `--comebye-version` or pin `hub_version`).

## pi and the LLM gateway

The default agent on a worker is [pi](https://github.com/earendil-works/pi-mono),
installed at the version in `pi_version` (pinned; bump it on purpose) and never
signed in. `agents=pi,claude,codex` adds the others.

With `llm_gateway_url` set (a LiteLLM proxy on the tailnet, `https://*.ts.net`),
`create` also gives the worker its own way to reach models, with no provider
account on the VM:

1. Before anything is built, the tool checks the gateway answers
   (`/health/liveliness`) and that `llm_provisioner_key_file` is mode 0600. A
   gateway that is down stops `create` with nothing created.
2. It mints a **per-worker virtual key** with `/key/generate`: alias
   `worker-NAME`, `user_id comebye-worker-provisioner`, and **always** an
   explicit `models` list, `max_budget`, `budget_duration` and `rpm_limit` (a
   LiteLLM key without `models` can use every model, so the tool refuses to mint
   without all four). The key has no expiry and is never renewed: it lives from `create` to
   `destroy`, and `stop`/`start` keep it. The provisioning key only manages keys and stays on your
   workstation.
3. The key goes over ssh **stdin** into the worker's `~/.pi/agent/auth.json`
   (mode 0600, provider `homelab-enmaas`, `type: api_key`), merged with whatever
   is there. It is never in an argument list, user-data, a log line, the repo or
   this tool's state. `models.json` (provider `homelab-enmaas` →
   `<gateway>/v1`, `openai-completions`, your models, no `maxTokens`: reasoning
   models spend a small output limit on thinking and return nothing) and
   `settings.json` (default provider and model) carry no secret.
4. `destroy` deletes the key **first** (by alias) and, if it can read the key
   back from the running VM, checks that the gateway now answers 401 to it. If
   the delete fails it warns, finishes the rest, and leaves the key for
   `worker keys --prune`.

`worker keys` lists the `worker-*` keys with whether a VM exists for each;
`--prune` deletes the keys whose VM is gone. It only touches keys it minted
(`created_by` and a scope of provider and region or project in the metadata), so
another operator's workers are never judged by your cloud, and it never deletes
a key whose VM it could not check.

**Keeping the model list current.** With `COMEBYE_PI_REFRESH_PROVIDER` set to
the provider's name in its environment, `comebye serve` rebuilds that
provider's `models` list in `~/.pi/agent/models.json` from the ids the gateway
allows the worker's key (`GET <baseUrl>/models`, the key from `auth.json`): once
at start-up, in the background, and every 12 hours after. Entries already there
keep their fields and order, new ids are added after them, the configured
default stays first (with a warning in the log when the gateway no longer
allows it), and the file is replaced atomically, with its mode kept, only when
the list changed. An unreachable or failing gateway is retried after 5, 15, 30
and 60 s; a refused key or an unreadable `auth.json` waits for the next run.
On every failure the file stays as it was, and an empty answer never empties
it. `auth.json` and `settings.json` are only read. Each run logs one line
(`pi models (PROVIDER): ...`), and a rewrite refreshes the app's model chip.
Unset, nothing runs. `worker create` sets it for gateway workers. A worker
made before that gets it when `create` is run again for it: each run rewrites
the env file, and comebye reads it at its next restart (the run's `comebye
upgrade` restarts it when the version changes; at the same version, restart
`comebye.service` on the worker). On a new worker, the first refresh can run before
`auth.json` exists and waits for the 12-hour run; until then the list is the one
`create` wrote, which is the same set the key allows.

Anything pi can use, the model's shell tool on that VM can read. The key is
therefore per worker, capped in budget, rate and models, and revoked at
`destroy`; the gateway's tailnet policy (`tag:worker` to the gateway on tcp:443
only) is what limits where it works from.

`worker login NAME pi` opens pi over ssh for `/login` to a provider of your own
(not needed for gateway workers).

## What `create` does

1. **Cloud resources**, each created only if missing and marked
   `managed-by=comebye-worker` (a tag on AWS; in the description on GCP, whose
   networks and firewall rules have no labels). The tool refuses to stop, start,
   log in to or destroy an instance without that label.
   - **GCP:** network, subnet, firewall rule; an ed25519 key for this tool; a
     separate `NAME-data` disk (mounted at `/data`, formatted only if blank,
     never auto-deleted); then the instance: no service account, no scopes,
     shielded VM, OS Login and the serial port off, project ssh keys blocked, and
     by default a 24 h `max-run-duration` backstop.
   - **AWS:** the VPC pieces above; a separate encrypted `gp3` data volume
     (`NAME-data`, never deleted by terminating the instance); then the
     instance with **no IAM instance profile**, IMDSv2 required with hop limit 1,
     an encrypted root volume, a public IPv4, and
     `InstanceInitiatedShutdownBehavior=stop` so the idle poweroff stops
     rather than terminates. The data volume is attached once the instance
     runs. The AMI comes from the public SSM parameter (or `image_id`).
2. **Host-key-verified ssh.** No ssh connection ever trusts the network.
   - **GCP:** the VM's startup script publishes its ssh host key to GCE guest
     attributes, which the tool reads through the authenticated GCE API.
   - **AWS** has no guest attributes. The user-data (cloud-config; the worker
     user, **your public key only**, and a boot script) makes the VM print
     `COMEBYE-HOSTKEY ssh-ed25519 ...` to its serial console on every boot. The
     tool reads it with `aws ec2 get-console-output` (IAM-authenticated, so the
     same trust anchor as GCE's; it appears after a minute or two and is polled)
     and pins it per instance id. User-data is readable through IMDS and
     `DescribeInstanceAttribute`, so **no secret ever goes in it**: the
     Tailscale key still travels over ssh stdin.

   Either way the tool writes a private `ssh_config` and `known_hosts` with
   `StrictHostKeyChecking yes`.
3. Over that ssh: packages (`git jq bubblewrap socat curl`), Tailscale from its
   apt repository, linger, and the idle timer. Every five minutes it powers the
   VM off after `idle_minutes` with no interactive ssh session, no herdr agent
   `working` or `blocked`, and nothing in flight (a guest poweroff stops the
   instance on both clouds; `start` brings it back).
   What counts as activity: an ssh session with a pty (`ssh -t`, `worker login`);
   an agent whose herdr state is `working`; an agent that is `blocked` (it waits
   on you, and a poweroff would lose its session), for up to a day from the
   first tick that saw it blocked (`WK_IDLE_BLOCKED_MAX_MINUTES` in
   `/etc/comebye-worker/idle.conf`, default 1440, `0` no limit); a hold that
   comebye on the VM sets for 15 minutes when a prompt, launch or resume
   arrives (a handoff no agent has picked up yet) and for 15 minutes when the
   app starts an upgrade (files in `~/.local/state/comebye/idle-holds`); and a
   `comebye-upgrade-*` unit that is still running, however long it takes, so
   the VM never powers off mid-upgrade. Bare ssh connections do not count,
   so herdr's saved-machine connection (a ControlMaster or bridge, no pty) cannot
   keep the VM up; neither does a herdr TUI merely attached (herdr exposes no
   "client attached" signal; typing makes the agent `working`). `idle`, `done`
   and `unknown` agents do not count. If herdr is up but does not answer, the VM stays
   up. Each tick logs its decision: `journalctl -t comebye-idle` on the VM. Run
   `sudo WK_IDLE_DRY=1 /usr/local/sbin/comebye-idle-check` to see the decision
   without changing anything. Re-running `create NAME` re-installs the script
   on an existing worker (step 6 always runs), so a worker built earlier gets
   this rule that way.
   **Max run time:** GCP enforces `max_run_duration` itself. EC2 has no such
   cap, so on AWS a **guest-side systemd timer** powers the VM off that long
   after each boot. It is **advisory**: root on the VM can defeat it, so the
   idle poweroff is the real backstop. Set `max_run_duration=` (empty) to turn
   either off.
   With `test_runner` on (the default for KubeVirt), the pinned test toolchain
   is installed here too; see [The test runner](#the-test-runner).
4. **Tailnet.** With the OAuth client: delete an *offline* device with the same
   hostname and `tag:worker` (so the new node is not renamed `NAME-1`; an
   untagged device is never touched), then mint a **single-use, pre-authorized,
   `tag:worker` key that expires in 10 minutes**. The key goes to
   `tailscale up --auth-key=file:/dev/stdin` over ssh **stdin**: it is never in
   an argument list, cloud metadata or user-data, a file, the repo or a log
   (only its id is printed). Then `tailscale serve --bg 8741`.
5. As the worker user: herdr 0.9.5 as a user service (the release binary,
   checked against the SHA-256 for its architecture kept in
   `tools/worker/scripts/bootstrap-user.sh`; never "latest"; a host that already
   has herdr keeps it), `claude` and `codex`
   installed but **not signed in**, and comebye **at the hub's version** from
   its release tarball with `SHA256SUMS` checked, then `comebye upgrade
   --version` (which restarts the unit and smoke-checks). The env file sets
   `COMEBYE_HUB`, `COMEBYE_ANNOUNCE=1`, `COMEBYE_RELEASE_UPGRADE=true` (so a
   release rollout from the app can upgrade the worker), `COMEBYE_PUSH=false`,
   `COMEBYE_TS_ALLOW_LOGIN`, `COMEBYE_LAUNCH_ROOTS=/data/code` and
   `COMEBYE_WORKTREE_ROOT=/data/worktrees`, so repos and worktrees live on the
   data disk and survive a rebuilt boot disk. With `llm_gateway_url` set it also
   sets `COMEBYE_PI_REFRESH_PROVIDER=homelab-enmaas`, so the worker keeps its pi
   model list current from the gateway (below); without it, the line is left out.
   It also runs `herdr integration install` for pi, claude and codex. These are
   hooks only; they are what lets herdr report an agent's session file and state,
   without which the comebye app shows raw terminal output. herdr refuses unless
   the agent's config directory exists, so the bootstrap creates `~/.pi/agent/extensions`,
   `~/.claude` and `~/.codex` first. A failure fails the step. `worker status NAME`
   shows each integration's state (`current (vN)` or `not installed`).
   Before that it sets the worker user's [git identity](#the-git-identity).
6. Waits for the hub to list the worker.

Sign in with `worker login NAME claude` (and `codex`), then use comebye as
usual. Git push credentials are yours to arrange (a per-repo deploy key, or a
temporary `gh auth login --web` on the VM).

### The git identity

Agents commit on the worker, and git refuses a commit with no author. Put the author in the worker
config (it lives outside the repository; the tool has no default and never guesses one):

```
git_user_name=Your Name
git_user_email=you@example.com
```

Set both or neither. `create` writes them to the worker user's global git config (`user.name`,
`user.email`), on VMs and OpenShell sandboxes alike, before comebye starts there; without them it
says that commits will fail, and goes on. Its output and `--dry-run` never show the values.

For a worker that **already exists**, add the two keys to the config that drives it, then:

```sh
go run ./tools/worker [-config FILE] git-identity NAME
```

It does only that: no tailnet step, no service restart, running agents are left alone, and
running it again changes nothing. The worker must be running. The same command applies a changed
name or email. A repository's own `user.name` or `user.email` (`git config --local`) still wins.

Update the worker tool **before** adding the keys: an older one refuses a config with a setting it
does not know, for every command. That includes an installed `comebye-worker` a provisioner runs
and the archive timer. Each config that builds workers needs the keys, the in-cluster
provisioner's ConfigMap too.

### New host checklist

Before handing work to a new or rebuilt host, open it in **Peers**. Its card
says what is missing: "Claude: not signed in", "Claude: first-run setup not
done", "pi: no models", "missing gh".

1. **Sign Claude in**: Peers → HOST → claude → **Sign in** (or `worker login
   HOST claude`, or `claude auth login` in a terminal on the host).
2. **Claude's first-run screens**: if Claude never ran on the host, start
   `claude` there once, answer the text style and security notes, and quit.
3. **pi**: `pi --list-models` lists models (the gateway key, below).
4. **Tools**: `git` and `gh` on the worker's PATH (`gh auth login` if workers
   open pull requests).

You do not have to finish this first: a handoff to a host whose agent is not
ready is held (nothing starts), the hub files one To do with these steps, and
the held handoffs start by themselves once the check passes. See "Sign-in and
first-run check" in [agents.md](agents.md#claude-code-support).

## The test runner

A worker can run comebye's heavy suites (`go test ./internal/...`, `tools/ci/browser.sh`)
itself, so they do not load the desktop host. `test_runner=true` (the default for
`provider=kubevirt`, off for the clouds, refused for OpenShell sandboxes) installs, as root,
right after the packages in step 3:

- **Go** at `go.mod`'s toolchain version, in `/usr/local/go`;
- **Node** at CI's major version, in `/usr/local/lib/node-vX-linux-x64`;
- **Chrome for Testing** (a fixed build at a fixed URL, unlike the stable channel's deb), in
  `/opt/chrome-for-testing/VERSION`, as `google-chrome` in `/usr/local/bin` and `/usr/bin`
  (where CI's is; the link in `/usr/bin` is made only if nothing else is there);
- Chrome's libraries (its `deb.deps`, with Debian 13's `t64` names where they apply), fonts
  (Liberation, DejaVu, Noto Color Emoji), `python3`, `gnupg` and `sqlite3`, which the tests call.

All three are pinned by version **and sha256** in `tools/worker/testrunner.go`; a download that
does not match is refused before it is unpacked. Bump them on purpose: a test fails if Go stops
matching `go.mod`/CI or Node's major stops matching CI's. The links live in `/usr/local/bin`
and the versions in `/etc/comebye-worker/test-runner`. x86_64 only (Chrome for Testing has no
Linux arm64 build). `npm ci` for `tools/uitest` happens on the first run of a suite, as anywhere.

- `worker toolchain NAME` installs (or upgrades to) the pins on an **existing** VM and does
  nothing else: no tailnet step, no service restart, `/data` untouched. Re-running it is a
  no-op when the versions already match.
- `worker testcheck NAME [--remote-repo REPO] [--quick]` proves the VM runs the tests: the
  pinned versions answer, then `go test -count=1 -p 4 ./internal/...` (never the test cache) and `tools/ci/browser.sh smoke`
  pass in `/data/code/REPO` (default `comebye`), with the output streamed. `--quick` checks
  the versions only. It runs the pinned tools first on `PATH` (pi's mise Node is not CI's) and
  with `GOTOOLCHAIN=local`.

Both `create` and `worker toolchain` also write the VM's **slot count**, how many suites it is
meant to run at once, to `~/.cache/comebye-remote/test-slots` (the remote run cache, as the ssh
user, with a line saying the number). It is `test_slots` when the config sets it, else the
VM's vCPUs ÷ 4, at least 1: `vm_cpu=12` gives 3, `vm_cpu=4` gives 1. A cloud VM, whose vCPUs
are not in the config, counts its own (`nproc`). Re-run `worker toolchain NAME` after changing
either key.

### Running a suite on a worker: `tools/ci/remote.sh`

```sh
tools/ci/remote.sh HOST SUITE [ARG...]
tools/ci/remote.sh kv1 browser rest
tools/ci/remote.sh kv1 go test -race -p 4 ./...
tools/ci/remote.sh kv1 flakes repeat 20 reviewcard     # "repeat reviewcard 20" is read the same way
```

SUITE is `browser` (`tools/ci/browser.sh`), `flakes` (`tools/ci/flakes.sh`), `prelanding`,
`smoke` (`tools/smoke/run.sh`), `gotest` (`tools/ci/gotest.sh`) or `go`. It runs on the worker against **this worktree's exact
state**, not the VM's own checkout: HEAD as a `git bundle` (with `origin/main`, for
`browser.sh changed`), the tracked changes (`git diff --binary HEAD`) and the untracked files
that are not ignored go to a fresh folder under `~/.cache/comebye-remote/runs` on the VM
(`REMOTE_ROOT` to change), over this tool's ssh config for HOST. The VM needs no GitHub access.
Nothing else is sent: no `.git/config` or remotes, no hooks, nothing from `~/.config`; an
untracked file that looks like a secret (`.env`, `*.pem`, `*.key`, `id_*`, `.netrc`, `.npmrc`,
`.git-credentials`, or a name with token, secret, credential or password in it that is not
source code) is kept back, with a line saying so.

There it runs under `tools/ci/capped.sh`, so the memory cap and `JOBS`/`go test -p` are sized
to the VM, with the pinned tools first on `PATH` and `GOTOOLCHAIN=local`; the output streams
back as it runs. `SCHEME EXTRA PARALLEL JOBS JOBS_FORCE GOTEST_P CAP_MEM BASE PORT REPEAT_PORT
SMOKE_SCRIPT SMOKE_REQUIRE_GPG` are passed on when set. Afterwards the suite's artifacts come back to where a local run leaves
them (`browser`: its OUT_DIR argument, else `${RUNNER_TEMP:-/tmp}/uitest-SUITE-SCHEME`; `flakes`:
`$OUT_DIR`, else a new `/tmp/flakes.*`; `prelanding` and `smoke`: the OUT_DIR, else a new `/tmp/prelanding.*` or
`/tmp/smoke.*`),
the run folder is removed, and the script exits with the suite's status. Go's build and module
caches, npm's cache and `tools/uitest/node_modules` (per `package-lock.json`) stay warm in
`~/.cache/comebye-remote/cache`. Ctrl-C stops the suite on the VM as well. A run folder that a
lost link left behind is removed by the next run a day later.

A worker powers itself off when idle, so a stopped one is **started first**, through this
tool (`worker start HOST`), with a line saying so and how long the start took; `REMOTE_START=0`
refuses instead and prints the start command. The script asks the provisioner first
(`worker status --json HOST`, no ssh): `$COMEBYE_WORKER_TOOL` (words, for example
`comebye-worker -config FILE`), else `comebye-worker` on `PATH`, else `go run ./tools/worker`.
While the suite runs, an idle hold (`remote-test-ID` in the VM's idle-holds folder, 20 minutes,
renewed every 5) keeps the VM from powering off under it: the idle check does not count a plain
ssh session as activity. The hold is removed with the run folder, and lapses by itself after a lost link.

A VM runs **as many suites at once as it has slots**: N from its `test-slots` file (above;
1 when there is none). A run takes a free slot there (`slot-I.lock` in the cache root) before
its suite starts. When every slot is taken, the new one prints
`remote(vm): kv1 is busy with RUN (SUITE, BRANCH, from HOST) since HH:MM:SSZ; waiting for it
(Ctrl-C gives up)` (with several slots: `… has all N slots busy (RUN …; RUN …); waiting for one`),
then `… is free after N s; starting` when a slot frees. Its idle hold covers the wait. The
lock belongs to the run's processes on the VM, so a run that is killed, or whose link drops,
frees it by itself. Ctrl-C while waiting gives up cleanly. With more than one slot, each gets
its share of the VM: `JOBS` and `GOTEST_P` of vCPUs / N (`JOBS` at most 4), `CAP_MEM` of 85% of
RAM / N, and its own range of 5000 ports (`PORT`, `REPEAT_PORT`). A client from before slots
still takes turns with new ones through `run.lock` (new runs hold it shared).
`remote.sh --probe HOST` prints `slots=N free=F toolchain=ok|bad` with one ssh, and
`remote.sh --state HOST` the provisioner's state with none.
`--no-wait` (or `REMOTE_NO_WAIT=1`) refuses a busy VM instead of waiting, and
`TEST_VM_NO_WAIT=1` makes the default path (below) run on this machine instead.

It refuses (exit 2, before anything is sent): a HOST this tool has no ssh config for
(`$COMEBYE_WORKER_STATE`, default `~/.local/state/comebye-worker`: set it if your config has a
`state_dir`) or no VM, a VM that is stopped under `REMOTE_START=0`, won't start, or is in
between (provisioning, stopping), a VM without the toolchain at this checkout's pins
(`worker toolchain HOST`), and the same suite with the same arguments from the same worktree while one is going
(different ones run side by side). 255 means
ssh could not reach the VM.
`tools/ci/remote_test.sh` tests it with a fake `ssh` and a local folder for the VM.

### The test VM by default

With a test VM configured, the heavy wrappers send themselves there without being asked:
`tools/ci/browser.sh` (every suite), `tools/ci/flakes.sh repeat`, `tools/ci/gotest.sh` for the
whole set (no package named, `./...` or `--shard`), `tools/ci/prelanding.sh` and the day in the life,
`tools/smoke/run.sh` (not with `SMOKE_HOLD`). Each runs
`tools/ci/remote.sh --check HOST` first: the provisioner knows the VM (a stopped one is started,
as above), ssh reaches it, and it has this checkout's pins. When that passes, the run goes
through `remote.sh` with a line saying so. When it does not (or it is busy and `TEST_VM_NO_WAIT=1` is set), or no VM is configured, the run
stays on this machine with one line saying why. When a VM is configured and could not take it, such runs take
turns here: each holds `~/.cache/comebye-test-local.lock` (`TEST_LOCAL_LOCK`) and the next one waits for it,
saying so. Quick runs always stay here: `gotest.sh` with
named packages, any other `flakes.sh` command, and a plain `go test`. A plain `go test ./...` (any
`...` pattern) is refused on a machine with a test VM configured, naming `gotest.sh`: `internal/server`'s
`TestMain` does it, from the go command's arguments in `/proc` (so on Linux only), and `-run`, one package,
the wrappers and `TEST_VM=local` pass. CI (`CI` or `GITHUB_ACTIONS` set) and the VM itself never take this path.

A machine learns its test VM from a small file of its own, never from this (public) repository:

```sh
# ~/.config/comebye-worker/test-vm   (or $TEST_VM_CONFIG)
host=kv1                                               # a worker this provisioner made
worker_config=~/.config/comebye-worker/kubevirt.conf   # optional: the provisioner's -config for it
```

`TEST_VM=local` keeps a run on this machine with no message (the opt-out); `TEST_VM=NAME` uses
another worker for one run. A machine without the file, such as a contributor's or a worker's
own, runs as before, with one line pointing here.

A machine with several test VMs lists them in a **pool** file instead, which comes first:

```sh
# ~/.config/comebye-worker/test-pool   (or $TEST_POOL_CONFIG); tried in this order
vm kv-a ~/.config/comebye-worker/kv-a.conf remote_root=/data/comebye-remote
vm kv-b ~/.config/comebye-worker/kv-b.conf remote_root=/data/comebye-remote
vm kv1  ~/.config/comebye-worker/kubevirt.conf
```

Each line is `vm NAME [PROVISIONER_CONFIG] [remote_root=DIR]`; other `key=value` words are
ignored for now. A run asks every VM's provisioner for its state (no ssh), probes the running
ones (`remote.sh --probe`), and goes to the one with the most free slots, the first listed on a
tie: `tests: running browser on the test VM kv-a: 2 of 3 slots free (pool: kv-a 2/3 free, kv-b
0/1 free, kv1 stopped; …)`. Only when every running VM is full is the first stopped one
started, and the run goes there. When none can start, the run waits, probing every
`TEST_POOL_POLL` seconds (10), and takes the first slot that frees anywhere in the pool; Ctrl-C
gives up, and `TEST_VM_NO_WAIT=1` runs here instead. A VM that is down, unreachable or without
this checkout's pins is passed over, and with none left the run stays here with one line
saying why. A pool of one VM behaves like `test-vm`, and `TEST_VM=NAME` takes that VM with its
pool line.

**Heat check.** A `prometheus=URL` line in the pool (or a `prometheus=` word on one VM's line)
turns it on: before picking, one query reads every cluster node's NVMe temperature
(`tools/ci/temps.sh`, 2 s at most), and a VM whose node is at or over its `nvme_max_c` (a word
on its line, else a pool-wide `nvme_max_c=` line, else 68) is skipped, for a free slot and for a
start alike: `tests: skipping test VM kv1: its node NODE has its NVMe at 71°C (nvme_max_c=68)`.
The CPU has a limit of its own, `cpu_max_c` (a word on a VM's line, else a pool-wide
`cpu_max_c=` line, else 90; `0` turns it off), compared with the node's hottest CPU sensor
**averaged over the last five minutes**, not with the reading now: a CPU swings several degrees in
seconds as a suite starts and stops, so one reading says little, while an NVMe changes over
minutes. A node averaging 90 or more is skipped like a hot NVMe:
`tests: skipping test VM kv1: its node NODE's CPU has averaged 93°C over the last 5 minutes (cpu_max_c=90)`.
Hot means "not now", not "never": the average falls as soon as the runs end (95 for five minutes,
then idle at 45, is under 90 after about a minute), so an idle VM is usable again soon. A hot VM
is left out of the pick the way an NVMe-hot one is, so when every VM is hot the run does what it
does then: it goes to the first one that can take it among those that are not, or, with none, runs
on this machine (a queue for a cool VM would hold the run for as long as the others' suites last).
The default is 90 because two full Go runs together read 93-95 °C on one machine and the CPUs
throttle near 100, while one run's average stays below it; it only applies where `prometheus=` is set.
When Prometheus does not answer, or has no reading for the node, nothing is skipped. A VM's node is the `node` field of
`worker status --json`: where it runs, or the node it is pinned to while stopped. Both exporters
are DaemonSet pods in the `monitoring` namespace whose series carry a `pod` label, and
`kube_pod_info` maps each pod to its node (the smartctl exporter's instance is its pod IP;
node-exporter's, on the host network, is the node IP).

**Temperature log.** Every run `remote.sh` sends appends one line to
`~/.local/state/comebye-remote/temps.log` (`COMEBYE_REMOTE_LOG` to change): when it started,
the VM, its node, its slot, the suite, how long it took, its exit status, and the node's CPU
(the hottest coretemp or k10temp sensor) and NVMe temperatures as it started and as its suite
ended:

```
2026-11-23T23:16:46Z vm=kv1 node=NODE slot=1/1 suite=browser secs=312 rc=0 cpu_start=67 nvme_start=62 cpu_end=88 nvme_end=71 run=ID branch=B
```

Prometheus comes from `$TEST_PROMETHEUS`, the VM's pool line, or a `prometheus=` line in
`test-pool` or `test-vm`. A reading gives up after 2 s and is left empty; it never fails a run.
Prometheus scrapes every 30 s or so, so a run shorter than that may show the same reading twice.

## Bringing a branch back from a worker that cannot push

A worker keeps no GitHub login: its agents commit locally, under `/data/code` and
`/data/worktrees`. The machine running this tool, which holds the push credentials,
brings the work back:

```sh
go run ./tools/worker [-config FILE] fetch NAME BRANCH [--repo DIR] [--remote-repo REPO] [--push] [--force]
```

It fetches `refs/heads/BRANCH` from `/data/code/REPO` on the worker over this tool's own
ssh config for it (strict host key, our key only) into the local repository (`--repo`,
default the current directory; REPO defaults to its name), and with `--push` sends it to
`origin`. It refuses:

- a NAME this tool has no ssh config for (it is not a worker it made);
- the default branch (`main`, `master`, and `origin`'s HEAD), and any name that is not a
  plain branch name;
- a branch checked out in a local worktree, when it would have to move;
- a local or `origin` tip that is not an ancestor of the worker's. `--force` replaces it,
  leased on the tip it saw (`update-ref` with the old value, `push --force-with-lease`),
  so a tip that moved in between is never lost.

### The hub can do it for you (off by default)

On the hub, list the push-less hosts and switch it on:

```sh
comebye settings set --pushless-fetch on --pushless-hosts kv1 [--pushless-via my-desktop]
```

When a handoff on a listed host reports, the hub asks the provisioner that reports the
host (or the `--pushless-via` node, needed when two report it) to run `fetch NAME BRANCH
--push` through `POST /api/provisioner/host/fetch`. The provisioner uses its own checkout
of the repository, the first one of that name under its launch roots. The hub-check
waits for this before it reads "pushed", and shows the push in place of the worker
clone's "on no remote".

The result is kept on the handoff (`push_fetch`). A failure, such as a tip that is not
an ancestor or a stopped VM, is a note on the handoff and an event, never a failed
handoff or landing. The hub tries again for the same report only after five minutes,
and only from the hub-check. A landing is never fetched, and nor is the default branch.
`comebye settings clear --field pushless` turns it off.

## Sessions and the archive

A worker's sessions are on its boot disk (`~/.pi/agent/sessions`, and
`~/.claude/projects` if Claude is installed), which survives a stop or a spot
reclaim and is deleted with the VM. A worker holds **no archive key** and
`tag:worker` is denied the bucket, because an archive key can delete every host's
history. So the machine running this tool pulls the sessions over ssh and uploads
them itself, using the settings in `archive_env` (default
`~/.config/comebye/archive.env`, the file the [archive timer](archive.md) reads).

**The archive host is `NAME.INSTANCE_ID`**, for example `w1.i-0abc123def4567890`.
Worker names get reused, but an instance id does not, and a stop, start or reclaim
keeps it. `worker status NAME` prints it. The worker still calls itself `w1` to the
hub and in the ledger.

`destroy` does this after the typed confirmation, before anything else:

1. Pull and upload with the agents still running. If the bucket or the VM cannot be
   reached, it refuses here, with nothing changed.
2. Stop the agents.
3. Pull and upload again, now including any unfinished last line, and verify every
   file by sha256. If this fails, it restarts the agents, leaves the VM running and
   refuses. If the restart fails too, it says so.

| Situation | What `destroy` does | `--no-archive` |
|---|---|---|
| VM running, archive works | Saves, then destroys | Destroys; the sessions are lost |
| Bucket unreachable, `archive_env` missing or wrong | Refuses | Destroys; the sessions are lost |
| VM stopped, or reclaimed by AWS | Refuses: run `worker start NAME` first | Destroys; the sessions are lost |
| VM already gone | Continues: there is nothing to save | Same |

The tool treats the worker as untrusted while pulling. It unpacks only regular files
under the two session directories, refuses other paths, makes no links, and stops at
10 GiB or a million files. The copy sits in a mode-0700 directory under the state
directory and is removed after the upload. A worker can only affect its own host's
sessions, but what it wrote is still untrusted text when `recall` shows it. `destroy`
finishes by starting `comebye-archive.service`, if this machine has it, so `recall`
and the app's search find the sessions within minutes. Otherwise they appear after
the next `archive index`.

Only this machine uploads a given worker: a second machine is refused, because the
archive's safety depends on one writer per host.

**What this does not cover:** a VM deleted outside this tool, for example in the
cloud console, loses whatever was not yet copied. An hourly `worker archive --all`
limits that loss. The server does it: start comebye on the machine that runs the
workers with `-archive-workers` (`COMEBYE_ARCHIVE_WORKERS=1`) and an archive set up,
and its janitor pulls every running worker hourly, niced, under the archive lock, with
a 30-minute limit ([archive.md](archive.md#one-index-for-every-host)). It is this
machine and not each VM, because a worker holds no archive key and has no route to
the bucket, and not the hub, because the hub has no ssh access to the workers and a
worker's archive host belongs to the machine that first uploaded it. An older install
ran the same command from `comebye-worker-archive.timer`; disable it once the server
does it (`systemctl --user disable --now comebye-worker-archive.timer`).

`archive --all` goes through every worker setup on the machine, not just the config
it is given: that config, then each other worker config in the same directory
(`config`, the default, and every `*.conf`, such as `kubevirt.conf` or a per-VM
`kv-NAME.conf`, that sets `provider=`). Backups (`*.bak*`) and the directory's other
files (keys, kubeconfigs, `test-pool`) are passed over. A setup that cannot list its
workers, such as an expired AWS sign-in, is skipped with one line and the others are
still copied; a worker two configs both list (two configs for one cluster) is copied
once. A running worker that fails to copy, such as one whose ssh is down, does not
stop the rest, and makes the run end with an error naming it. The last line is a
summary, which is what the server's log shows of a run that succeeded.

Each run sends the whole session directory, compressed, from every running worker.
On AWS, at $0.09/GB egress, a worker with 200 MB of sessions costs about $0.09 a day
at this rate (an estimate; most have far less). A pull is not an interactive session, so it does not
delay the idle poweroff; a tick that lands mid-pull on an otherwise idle worker past its limit could stop the VM, which `archive` reports as an ssh failure to repeat.
Codex sessions are not archived: the archive knows only Claude and pi.

## KubeVirt VMs

`provider = kubevirt` makes the worker a KubeVirt VM on a cluster that `kubectl` and
`virtctl` already reach (plan: issue #48). The commands are the same as for a cloud VM;
the differences are below.

```
provider=kubevirt
ts_allow_login=you@example.com
hub_url=https://hub.your-tailnet.ts.net
hub_peer_url=https://hub.your-tailnet.ts.net
# --- defaults, shown for reference (the node keys have none: the names are examples)
# kube_context=                  # kubectl context; empty = the current one
# kube_namespace=comebye-workers
# kube_service_account=comebye-worker-tool  # the scoped account the prerequisites create
# kube_node_prefer=node-a,node-b        # the only nodes a VM may go to, in order; empty = any but kube_node_avoid
# kube_node_avoid=node-c,node-d         # never; empty by default
# kube_floor_gib=12                     # free memory a node keeps after the VM
# kube_node_floor=node-b=8              # NODE=GIB,... per-node floors; none by default (kube_floor_gib applies)
# kube_storage_class=longhorn
# kube_data_storage_class=              # the data disk's class; empty = kube_storage_class (the boot disk always uses that)
# vm_image_dv=debian-13-golden          # a DataVolume in the namespace, cloned per VM ...
# vm_image_url=https://.../debian-13-genericcloud-amd64.qcow2   # ... or a qcow2 CDI imports (set one)
# vm_cpu=4                              # vCPUs and the CPU limit
# vm_cpu_request=2                      # the scheduler's share; below vm_cpu so a control-plane node is not starved
# vm_memory=32Gi                        # request = limit
# boot_disk_gb=40
# data_disk_gb=150
# test_runner=true                      # the pinned Go, Node and Chrome (see The test runner)
# test_slots=                           # suites at once, written to the VM's test-slots; empty = vm_cpu / 4, at least 1
```

`project`, `zone` and `ssh_source_cidr` do not apply. The tool never reads or prints the
kubeconfig; it runs `kubectl` with at most `--context NAME`. The fixed cluster pieces
(namespace, quota, network policy, golden image, the service account) are applied once from the
homelab repo's `k3s-manifests/` and are not made by this tool.

**Run the tool as the scoped account, not as cluster admin.** The prerequisites bind
`comebye-worker-tool` to a Role in the workers' namespace (VMs, DataVolumes, claims, Secrets,
the start/stop and port-forward subresources, pod logs) and to a read-only ClusterRole (nodes, pods, node
metrics, storage classes, the KubeVirt and CDI objects, and the one namespace), and declare a
`kubernetes.io/service-account-token` Secret for it. Build a kubeconfig from that Secret (the
cluster's server, its `ca.crt` and its `token`; mode 0600) and point the provisioning host's
`KUBECONFIG` at it. The token does not expire: to rotate it, delete the Secret, re-apply the
manifest (the token controller fills in a new one) and rebuild the kubeconfig; deleting the
Secret also revokes it. The rules cover every call `preflight`, status, create, start, stop,
ssh, archive and destroy make, while `kubectl auth can-i '*' '*'` is `no` and nothing outside
the namespace can be changed. `kubectl exec` into the virt-launcher pod (the
second hint after a failed ssh) is not granted; the guest console log (`kubectl logs`) is.

- **`create NAME`** applies, in order: the data DataVolume (a standalone object; `destroy`
  keeps it), the cloud-init Secret, and the VirtualMachine (boot disk = a CSI clone of the
  golden DataVolume; `runStrategy: RerunOnFailure`, so the idle poweroff leaves it stopped;
  `dnsPolicy: None` with public resolvers, because the namespace's network policy denies
  cluster DNS). Everything after that (tailnet enrolment as `tag:worker`, the comebye install,
  the hub join) is the same bootstrap as for a cloud VM, over ssh.
- **The host key is pinned by the tool**, not learned: `create` generates an ed25519 host key,
  puts it in the Secret's user-data (sent on kubectl's stdin, never argv) and records its
  public half on the Secret as an annotation. `known_hosts` is written from that, with
  `StrictHostKeyChecking yes`.
- **ssh goes through `virtctl port-forward`**: the worker's private `ssh_config` has
  `ProxyCommand virtctl port-forward -n NAMESPACE --stdio=true vmi/NAME 22`; the namespace admits
  only virt-api on tcp/22.
- **The guest's MAC is pinned** (a locally administered one derived from the name) and its network config is DHCP on `en*` with no MAC: KubeVirt otherwise picks a new random MAC at every start, and cloud-init's first-boot config matched the old one, so the guest came back with no address.
- **Ctrl-C and SIGTERM** end `create`, `start` and `login` at once; the ssh process and its `virtctl port-forward` are killed with it.
- **`stop`/`start`** set the run strategy (`Halted`, then `RerunOnFailure` again) and wait.
  **`destroy`** deletes the VM (its boot disk goes with it) and the Secret; the data DataVolume
  stays unless `--delete-data-disk`. Every change first checks the `managed-by=comebye-worker`
  label and refuses an object without it.
- **`status NAME`** shows the VM's state (an idle poweroff reads `STOPPED`; `start` brings it
  back), its node and pod IP while running, a line per disk (`kv1-boot`, deleted with the VM;
  `kv1-data`, kept by `destroy`) with the claim's phase, size and class and the DataVolume's
  phase, and the archive host `NAME.UID`: the instance id is the VM's `metadata.uid`, which a stop
  and start keep and a new VM of the same name does not reuse. `status --json` carries the same
  id and the VM's creation time; there is no price, so `mode` is absent. `destroy` of a stopped
  VM refuses with nothing changed until it is started (its sessions are on its disk), or
  `--no-archive` is passed.
- **`create NAME --dry-run`** prints the plan, then the DataVolume, Secret and VirtualMachine
  it would apply (every object labelled `managed-by=comebye-worker`; the Secret's host key is
  a placeholder). It reads the cluster with `kubectl get` only, and exits non-zero when the
  capacity gate refuses.
- **The capacity gate** refuses a node unless it keeps its floor of free memory after the VM:
  allocatable memory, minus the larger of its pods' memory requests and its measured use (the
  metrics API, when it answers), minus the VM's memory plus 512 MiB of pod overhead, must still
  be at least the floor (12 GiB, or the node's own `kube_node_floor`, such as `node-b=8`).
  Only nodes in `kube_node_prefer` are candidates when it is set; cordoned, tainted, not-Ready
  and no-`devices.kubevirt.io/kvm` nodes are skipped; the first allowed node in preference order
  wins, and the VM is pinned to it. `create` runs the gate before it makes the data disk, so a
  VM that cannot fit leaves nothing behind.
  - **A VM that exists already** (a resumed `create`) is looked at on its own node only, and its
    own virt-launcher pod (its request, and its measured use when the metrics API answers) is not
    counted against it; nor are disks that exist already.
  - **Longhorn room**: for each disk still to be made on a Longhorn class, the node must have a
    schedulable Longhorn disk carrying the class's `diskSelector` tags with room for it (the
    claim is the disk's size plus about 6% for CDI's filesystem overhead). Room follows
    Longhorn's own rules: the disk's scheduled total stays within its maximum less the reserve,
    times `storage-over-provisioning-percentage`, and its available space stays above
    `storage-minimal-available-percentage` of the maximum.
  - **The namespace**: its LimitRange (the largest container, pod and claim) and ResourceQuota
    (memory, CPU, pods, VMs, claims, storage) must take what the VM adds; a VM that runs already
    adds only its new disks.
  - What it cannot read (Longhorn absent or forbidden, a storage class, the quota) is a note in
    its output, not a refusal.
- **`preflight`** adds a `kubevirt` line (JSON: `"kubevirt"`, present only for this provider):
  `kubectl` and `virtctl` on PATH, the cluster answers, KubeVirt and CDI are `Deployed`, the
  namespace, service account, golden image and storage class exist, and a node may take a VM.
  `missing` means the prerequisites manifest is not applied; `error` means something else is
  wrong.

### A test VM pinned to a node (one config per node)

A config file describes one kind of VM, so a pool of test VMs, each on its own node, is one
config per node, passed with `-config`. `kube_node_prefer` with a single node pins the VM there:
it goes to that node or the capacity gate refuses, never elsewhere. Size `vm_cpu` and
`vm_memory` to the node, and put the data disk (Go's and npm's caches, the run folders) on
node-local storage with `kube_data_storage_class`; the boot disk stays on `kube_storage_class`,
where the golden image is cloned from. The node and class names below are placeholders:

```
# ~/.config/comebye-worker/test-node-a.conf
provider=kubevirt
ts_allow_login=you@example.com
hub_url=https://hub.your-tailnet.ts.net
hub_peer_url=https://hub.your-tailnet.ts.net
kube_node_prefer=node-a                 # this VM goes to node-a and nowhere else
kube_data_storage_class=local-scratch   # a node-local class for the data disk
vm_cpu=12
vm_cpu_request=8
vm_memory=48Gi
data_disk_gb=150
# test_slots=3                          # the default here: 12 vCPUs / 4
```

```sh
go run ./tools/worker -config ~/.config/comebye-worker/test-node-a.conf create --dry-run test-a
go run ./tools/worker -config ~/.config/comebye-worker/test-node-a.conf create test-a
```

A second node gets its own file (`kube_node_prefer=node-b`, its own `vm_cpu` and `vm_memory`,
and a different VM name). `preflight` with such a config also checks that the data disk's class
exists. The dry run shows both classes and the slot count before anything is made.

## The in-cluster provisioner

Plan and tracking: issue #78. The example manifests are in
[`deploy/kubernetes/provisioner/`](../deploy/kubernetes/provisioner/); this section is what they are for
and the one-time steps around them.

A second comebye **peer**, in its own pod next to the hub, that holds the KubeVirt
rights and runs the worker tool (`-provision-config`). The hub asks it exactly as it
asks any provisioner peer (see [Browsing prices from the app](#adding-a-host-from-the-app-a-provisioner)),
so a cluster-side wake, stop, create and destroy no longer need a laptop to be on. It keeps `-ledger=false`
and `-hub`: the hub still holds no cloud or cluster credential, and the route refusal on a ledger
host is unchanged. AWS and GCP stay on the host that has those logins; this pod is KubeVirt only.

- **Pod**: one replica, `Recreate`, a `tailscaled` sidecar like the hub's (`NET_ADMIN`,
  `/dev/net/tun`), the only pod in the stack with `automountServiceAccountToken: true`. kubectl and
  virtctl fall back to that token when the config has no `kube_context`; the worker tool passes
  `KUBERNETES_SERVICE_HOST` and `_PORT` through its filtered environment and its `preflight` says
  "in-cluster credentials". The tool never reads the token.
- **Rights**: a ServiceAccount `comebye-provisioner` in the hub's namespace, bound by a RoleBinding
  in `comebye-workers` to a new Role `comebye-provisioner`. No ClusterRole, no wildcard; the Role
  lists only what the tool calls (VirtualMachines get/list/watch/create/patch/delete, VMIs
  get/list/watch, start and stop, port-forward, DataVolumes with create and delete, PVC delete,
  Secrets, read of pods, events and quotas). `manifests_test.go` fails if it grows.
- **State**: a 100 Mi volume at the tool's state directory (each worker's ssh key and pinned
  `known_hosts`). Lose it and `start` cannot verify a guest; back it up.
- **Create stays off**: without `-provision-create` every job is a dry run. Turning it on is one
  documented step (below), under the existing cost and host caps.
- **Image**: `deploy/kubernetes/provisioner/Dockerfile`: comebye and comebye-worker built from this
  tree, kubectl, virtctl (versions and sha256 pinned, checked in the build) and openssh-client.
  Nothing is pushed from this repository; build it and push it to your own registry (the Dockerfile
  header has the commands) and pin its digest in `deployment.yaml`.

The pod runs `-hub-only -ledger=false -hub=…`: a peer with no herdr (see [the setup
guide](setup.md#a-hub-with-no-herdr-containers-kubernetes)). It answers the hub's provisioner,
health and peer calls and reports 0 agents. Agent routes on it answer 409 `no_herdr`.

The app shows it **inside the hub's entry**, not as a host of its own: every API answer of a
provisioner carries `X-Comebye-Role: provisioner`, and the hub marks a provisioner with no agents
`part_of` itself in its host list (`/api/agents`, the `agents` event). The hub's card says "With its
provisioner", or what is wrong with it ("the provisioner … is down", or that it runs another
version: `part_issues` on the hub's own entry), and the hub's page lists it with what it does, its
status, version and last seen. The list still carries it as an instance, so rollouts, `comebye peer
list` and `/api/peers` see it as before. A provisioner too old to send the header, or one that also
hosts agents, is listed as a host of its own.

### Start and Stop from the app

A stopped worker's page has **Start**; a running one has **Stop** (it asks first: the worker's
agents stop with it, and its disks are kept). Both go through the hub
(`POST /api/provision/hosts/{name}/start` and `/stop`, the user or the coordinator only) to the
node that can act on the host, which runs `worker start` or `worker stop` as a job.

**A VM that two nodes drive.** When a workstation's worker config and this pod both list the same
VM, the hub picks the node without being told: the one that is up, and of two that are up, the
one that hosts no agents (`-hub-only`, which this pod is: its preflight says `hub_only`). So a wake
works with the workstation off, and nobody has to pick while both are on. Two ordinary nodes that
are both up are still refused as `ambiguous`: give `via` then. The workstation's own config keeps
working for anything that runs there, such as `tools/ci/remote.sh`.

### The Secrets trade-off

The Role has get, list, create, update and delete on **Secrets in the VM namespace**, because the
tool creates and removes each worker's cloud-init Secret. That Secret carries the guest's ssh host
key and its Tailscale auth key, so a compromised provisioner pod can read every worker's. It cannot
reach the hub's data or sign-in. Keep `comebye-workers` for workers only; its ResourceQuota (VMs and
Secrets) bounds the damage. The Tailscale OAuth client (create only) sits in its own Secret,
mounted in this pod only, mode 0400, and should be limited to the worker tag.

### Create and destroy from the pod

With `-provision-create` the app's **Add host** offers **KubeVirt VM (on the cluster)** when this
node answers with a kubevirt config (the preflight carries a `kubevirt` check). The request is only a
name, an idle stop and a destroy-after: the VM's size, disks, image and namespace are the node's
config, and a request that names a machine, a disk or a price is refused. Nothing about it is priced,
so the per-hour cost cap does not apply to it; what holds it is the namespace's ResourceQuota (6 VMs)
and `-provision-max-hosts` (default 3), and the cost cap is unchanged for AWS and Google Cloud.
Without the flag every job is `create --dry-run`: the plan, nothing created, and the app says so.

**Destroy…** runs the same job as for any host: sessions are saved first, and the VM, its cloud-init
Secret, its tailnet node and its hub entry go. The **data disk is kept** unless the box is ticked.
The tool deletes only objects that carry the label `managed-by=comebye-worker` and refuses a foreign
one. The OAuth client never reaches a job's output, a plan or the host list (the journal is passed
through the same secret filter as for any provisioner), and the worker never receives it.
Only a provisioner whose preflight config is the kubevirt one (this pod) offers the kind: a node
that also holds an AWS or Google Cloud config reports that cloud's checks, so AWS and Google Cloud
stay on the desktop host and a KubeVirt VM is built from the pod.

### One-time steps in your homelab repo

The user does these; nothing in this repository touches the cluster.

1. Copy `deploy/kubernetes/provisioner/` to your gitops repo beside the hub's directory. Edit every
   `CHANGE-ME` (namespaces, image, tailnet names, logins, the config map).
2. Split the manifest set if you apply the namespaces from different places: `rbac.yaml`'s Role and
   RoleBinding live in `comebye-workers` and are the only link between the two namespaces.
3. Create the two Secrets with values, outside this repository (SOPS or `kubectl create secret`):
   `comebye-provisioner-tailscale-auth` (key `authkey`, a tagged key, first start only) and, only
   for create, `comebye-provisioner-tailscale-oauth` (key `tailscale-oauth`).
4. Let the hub admit the pod: the same `-ts-allow-cap` grant the other peers use, and either
   `comebye peer add` once or `-peer-self-register` on the hub with `COMEBYE_ANNOUNCE` on the pod.
5. Leave the hub's own manifest alone: its `-provision-host` default is unchanged. A VM that this pod
   and the default node both list is started and stopped through the pod (see
   [Start and Stop from the app](#start-and-stop-from-the-app)).
6. To allow create and destroy (the one opt-in step): fill the OAuth Secret
   `comebye-provisioner-tailscale-oauth` (key `tailscale-oauth`, mounted read-only, mode 0400, in this
   pod only), then uncomment `-provision-create` in `deployment.yaml`. Remove it to go back to dry
   runs. See [Create and destroy from the pod](#create-and-destroy-from-the-pod).
7. Version bumps: every release ships the worker tool as `comebye-worker_linux_amd64`, listed in its
   `SHA256SUMS`, next to the comebye tarballs. A pod that downloads comebye at the release version (as
   the hub's manifest does) can take the worker tool from the same release, checked against the same
   `SHA256SUMS`, so one version bump moves both. This directory's image builds both from the tree
   instead.
8. To wake and stop workers that another host created (their ssh key lives in *that* host's
   `~/.local/state/comebye-worker/`), seed the pod's state volume before its first start. `start` rewrites
   each worker's `ssh_config` and `known_hosts` from the KubeVirt API, but it cannot ssh without the key the
   worker was built with. With the Deployment at 0 replicas, run a throwaway pod that mounts the volume
   (say at `/v`), then, from the host that holds the state:

   ```sh
   tmp=$(mktemp -d) && chmod 700 "$tmp" && mkdir -m 700 "$tmp/worker"
   src=~/.local/state/comebye-worker
   cp -p "$src/id_ed25519" "$src/id_ed25519.pub" "$tmp/worker/"
   for vm in WORKER1 WORKER2; do            # only the workers the pod should drive
     mkdir -m 700 "$tmp/worker/$vm"
     cp -p "$src/$vm/known_hosts" "$tmp/worker/$vm/"
     sed "s#$src#/var/lib/comebye-worker#g" "$src/$vm/ssh_config" > "$tmp/worker/$vm/ssh_config"
   done
   tar -C "$tmp" -cf - --owner=UID --group=GID --numeric-owner worker \
     | kubectl -n HUB_NS exec -i SEED_POD -- tar -xpf - -C /v --numeric-owner
   rm -rf "$tmp"; kubectl -n HUB_NS delete pod SEED_POD
   ```

   `UID`/`GID` are the pod's `runAsUser`/`runAsGroup`, and `/var/lib/comebye-worker` is the config's
   `state_dir`. The key never appears in output, a manifest or git. Nothing else from that directory is
   needed: the pod adopts every managed VM its `status` reports, so one kubevirt config covers them all.

## OpenShell sandboxes

`provider = openshell` makes the worker a **sandbox** on an [OpenShell](https://github.com/NVIDIA/OpenShell)
gateway instead of a VM. The same commands work (`create`, `status`, `stop`, `start`,
`archive`, `login`, `destroy`); the tailnet join, the hub registration, the archive pull and
the order of `destroy` are the same code. Only the resource steps and the transport differ.

**Two planes.** The gateway carries the *management plane*: create, exec, stop, start, delete.
The tool shells out to the `openshell` CLI (JSON output), which holds *your* login; the tool never
reads, stores or prints the gateway credential, and the sandbox never holds one. comebye's *own
traffic* stays on the tailnet: the sandbox runs a stock tailscaled in userspace mode as a
`tag:worker` node, so the hub, ACLs, `tsauth` and the archive host name work as for a VM.
A sandbox has no ssh and no sudo; every step is `openshell sandbox exec`, with secrets on stdin.

**Requirements**

- The gateway must use the **Kubernetes driver**. A podman sandbox has only a loopback interface
  and cannot join the tailnet.
- The image, the init (`comebye-sandbox-init`) and the policy template come from `tools/worker/openshell/`:
  [README.md](../tools/worker/openshell/README.md) is the contract between the init and this tool (the
  settings file and its keys, what the init runs and what the tool runs); [RUNBOOK.md](../tools/worker/openshell/RUNBOOK.md)
  covers the gateway, the providers and the Claude login.
  The image must hold the comebye release the hub runs; `sandbox_image` takes `{version}`.
- comebye in the image must be able to reach the hub through tailscaled's SOCKS5 listener
  (`127.0.0.1:1055`): the sandbox cannot resolve tailnet names itself.
- `openshell gateway login NAME` on a user-owned tailnet node, then `status` shows
  `Authentication: Ok`. When the login has lapsed, the tool says so and names the command.
- The gateway providers the sandbox uses (`sandbox_providers`: model keys, a GitHub token) are
  made once by an admin. They hold the real secrets; the sandbox sees placeholders.
- `sandbox_policy` is **required**: render the image's `policy.yaml.tmpl` with
  `tools/worker/openshell/render-policy.sh > policy.yaml`. The
  gateway's default policy denies the Tailscale hosts and the PTY paths, and only the *network* part
  of a policy can be changed on a live sandbox (`openshell policy set`), so a sandbox created
  without it can never join the tailnet or run herdr panes: delete it and create it again.

```ini
provider=openshell
openshell_gateway=homelab
openshell_workspace=openshell-sandboxes      # required; the gateway may refuse "default"
sandbox_image=registry.example/comebye-sandbox:{version}
sandbox_policy=~/.config/comebye-worker/sandbox-policy.yaml
sandbox_providers=anthropic-claude,github-push
sandbox_cpu=2
sandbox_memory=6Gi
idle_minutes=120
ts_allow_login=you@example.com
hub_url=https://hub.your-tailnet.ts.net
hub_peer_url=https://hub.your-tailnet.ts.net
```

`project`, `zone` and `ssh_source_cidr` do not apply. Use `openshell_endpoint=https://...`
instead of `openshell_gateway` to connect to a gateway that is not registered with the CLI.
`llm_gateway_url` is refused: a sandbox cannot reach the tailnet's LLM gateway, so give it a
provider on the OpenShell gateway.

**What `create` does** (four steps, resumable):

1. `openshell sandbox create --name NAME --from IMAGE --label managed-by=comebye-worker
   --policy P [--provider X]... [--cpu C] [--memory M] --detach -- comebye-sandbox-init`, then
   waits for the phase `Ready` and for exec to answer. The gateway creates the volume. A sandbox
   of that name that lacks the label is never touched.
2. Waits for tailscaled's socket, clears a stale offline `tag:worker` device of that name, mints a
   single-use, pre-authorized `tag:worker` key (10 minutes; `ts_key_minutes`, and
   `ts_key_ephemeral` for tests) and runs `tailscale up` over exec **stdin**. Tailscale Serve is the
   init's job.
3. Writes `~/.config/comebye/env` over exec stdin (mode 600, written atomically; the init waits for
   the file): `COMEBYE_HOST_NAME`, `COMEBYE_TS_ALLOW_LOGIN`, `COMEBYE_HUB`, `COMEBYE_ANNOUNCE=1`,
   `COMEBYE_PUSH=false`, the launch and worktree roots under the sandbox's `$HOME`, and
   `SBX_IDLE_MINUTES`.
4. Waits for the hub to list the worker, and tells the hub the **sandbox id** as its instance.

**Differences from a VM**

| | VM | Sandbox |
|---|---|---|
| Archive host | `NAME.INSTANCE_ID` | `NAME.SANDBOX_ID` (the gateway's immutable id; it survives stop and start) |
| Idle stop | poweroff timer | the init exits 0 after `idle_minutes` with no working or blocked agent and no hold (`comebye idle`, the same rules as the VM); the sandbox goes to `Completed`. `status` shows it as stopped, and `start` resumes it |
| `stop` / `start` | VM stop / start | `openshell sandbox stop` / `start`. `/sandbox` (the volume) is kept; only that is promised, not `/tmp`. The init brings the whole stack back and the node keeps its identity |
| `destroy` | the VM; the data disk is kept | the sandbox **and its volume**; `--delete-data-disk` is refused. A `Completed` or stopped sandbox needs `start` first, or `--no-archive`, because its sessions are on the volume |
| Agent stop for the final archive | `systemctl --user stop` | `herdr server stop`; the init restarts herdr, so a failed archive leaves the sandbox as it was |
| `login` | ssh `-t` | `openshell sandbox exec --tty` |

`destroy` runs in the VM's order: save the sessions (agents running), stop the agents, save again,
sign the agents out, `tailscale logout`, delete the tailnet device (exact hostname **and** tag),
remove the hub's peer entry, then `openshell sandbox delete`, which removes the volume too.

**Known limits.** Every request between the hub and a sandbox goes through a DERP relay (UDP is not
available in a sandbox): fine for comebye's polling and prompts, not for bulk transfer. The CLI and
the gateway are 0.1.x and change; the tool depends on `sandbox list/start/stop/delete/exec/create`
and the `-o json` fields `id`, `name`, `labels`, `phase` and `created_at`.

## What `destroy` removes

After the sessions are saved: the agents are signed out, the node leaves the
tailnet (`tailscale logout`, then the API delete of the device with that exact
hostname **and** tag), the hub's peer entry is removed, and the instance is
deleted (terminated, on AWS). The **data disk or volume is kept** unless you
pass `--delete-data-disk`.

Then the tool cleans up the network it made, on both clouds, but only when
**every** piece carries the `managed-by=comebye-worker` marker and **nothing
else uses the network**: no other instance (managed or not) and, on AWS, no
network interface. Otherwise it deletes nothing and prints why
(`network ... kept: instance other still uses it`, or `... is not marked ...
(not made by this tool)`). A network from before this marker existed is
therefore left alone. Nothing outside the marked set is ever deleted.

## Cost

Approximate list prices; check your own region and account.

| | GCP (us-central1) | AWS (us-east-1) |
|---|---|---|
| Default VM | e2-standard-4: about **$0.134/h** | t3.xlarge: about **$0.166/h** |
| Public IPv4 | about $0.005/h while running | $0.005/h while running |
| Disks (20 GB boot + 50 GB data) | pd-balanced, about $7/month | gp3 at $0.08/GB-month, about **$5.60/month** |
| While stopped | disks only | EBS only (no compute charge) |
| Network pieces | free | VPC, subnet, IGW, security group: free (no NAT gateway is made) |

A first smoke test (one worker for 1 to 2 hours, then `destroy
--delete-data-disk`) costs about **$0.30 on GCP** and about **$0.35 on AWS**.
A forgotten running worker is the real cost, which is what the idle timer and
the max-run cap are for. `worker status` (no name) lists everything the tool
created.

### Spot instances on AWS (opt-in)

Set `aws_spot=true` (default `false`, on-demand) to launch the worker as a
**persistent spot instance with interruption behaviour `stop`**. Spot is
typically 60 to 70% cheaper than on-demand (check `aws ec2
describe-spot-price-history` for your type and zone; no price cap is set, so
you never pay more than on-demand).

- **Reclaim.** AWS gives a two-minute warning, then stops the instance. The
  root volume, the data volume and the Tailscale node state survive, and AWS
  restarts the instance by itself when capacity returns (the node keeps its
  identity; the public IP changes, the tailnet name does not). A running
  agent session does not survive the stop, so spot suits short or resumable
  work, not long unattended runs. `worker status` shows `stopped by AWS` when
  that is what happened.
- **`start` waits** for AWS to finish disabling the spot request after a stop
  (about 2 to 3 minutes; AWS refuses `start-instances` with
  `IncorrectSpotRequestState` until then), so a `start` right after a `stop`
  takes that long.
- **`start` may fail** with `InsufficientInstanceCapacity` or a spot quota
  error. Wait and run it again. The tool does not silently fall back to
  on-demand.
- **`destroy` cancels the spot request first**, then terminates; otherwise
  the persistent request would launch a replacement. A request that is not
  this instance's own is never touched.
- Spot has its own vCPU quota, separate from on-demand; a new account may
  start low.
- Everything else (IMDSv2, no instance profile, encrypted volumes, host-key
  pinning, idle poweroff) is unchanged. `provider=gcp` rejects `aws_spot`.

## Limits

- The bootstrap is written for Debian and Ubuntu images (apt). On AWS a
  Graviton type (`t4g`, `m6g`, `c7g` ...) boots the arm64 Debian 12 image
  (`/aws/service/debian/release/12/latest/arm64`); any other type boots amd64.
  GCE stays amd64.
- On AWS, the host key comes from the console, which can lag by a few minutes
  after boot; `create` and `start` poll for it.
- herdr is pinned at 0.9.5 by version and SHA-256 (the bootstrap and the
  sandbox image share the sums). The old `herdr_install_url` and
  `herdr_install_sha256` settings are refused: delete them. The Claude and Codex
  installers are third-party scripts and are not pinned.
- `destroy` signs the agents out only if the VM is running. A stopped VM (which
  takes `--no-archive`) is deleted with its node removed through the API.

## Creating a host from the app (dry run first)

The app's Add host (Peers → Hosts → Add host…) sends a closed spec (`kind`, `name`, `type`,
`spot`, `zone`, `boot_disk_gb`, `data_disk_gb`, `idle_minutes`, `max_run`,
`budget_cap_usd`, `destroy_after_hours`) to the provisioner, which validates it
again, holds it to its ceilings (`allowed_families`, `max_budget_cap_usd`, and
on the comebye side `-provision-max-usd-hour` from its own price list) and runs
`worker create --events --spec -` as a subprocess, one job at a time, in its
own process group with a 30 minute limit. The journal of each job (the stage
events and the tool's log lines, secrets removed) is a file in the state
directory. **Until the provisioner is started with `-provision-create` (or
`COMEBYE_PROVISION_CREATE=true`) every job runs `create --dry-run`**: the plan
as events, nothing created, no credential needed. The limits live in comebye
and the worker tool, not in AWS: the provisioner uses the node's existing AWS
profile, so there is no separate IAM policy. For a real create the guards are:
every resource the tool makes is tagged `managed-by=comebye-worker` and
destroy refuses anything without it; the instance family must be in
`allowed_families` and the region is the node's own (a request naming another
is refused); the budget cap is required and held to `max_budget_cap_usd`; the
estimated cost per hour is checked against `-provision-max-usd-hour` from the
node's own price list, and a cost that cannot be priced is refused; at most
`-provision-max-hosts` (default 3) real hosts per provisioner; one job at a
time; and the app's review step shows the cost and needs an acknowledgement
that the hub requires again server-side (`ack`). Turning the real path on
(`-provision-create`) is the user's separate decision.

### Spend and Destroy…

A real create puts the host on the provisioner's books (`<state-dir>/provision/hosts.json`)
as soon as the instance exists, and keeps the record after destroy for the final
bill. Every five minutes the provisioner asks the cloud (`worker status --json`)
for each host's launch time, last stop time and the launch price recorded in the
instance's tags, and the app's "Hosts built here" card (under Peers → Hosts) shows, per host and in total, what it has
cost: the running hours (launch to stop, as the cloud reports them) times the
compute price plus the public IPv4, plus the disks from creation to destroy. It
is an estimate labelled "about", never the cloud's bill (Cost Explorer lags a
day and each call costs). After a destroy the figure is frozen, and a data disk
that was kept is shown as still costing about its monthly price (not part of the
bill).

**Destroy…** asks for the host's name to be typed, then the node that built the
host runs `worker destroy NAME --yes --events`: it saves the worker's sessions
to the archive first and refuses, changing nothing, if it cannot; then it revokes
the LLM key, leaves the tailnet, removes the peer entry and deletes the instance.
The data disk is kept unless "also delete" is ticked. A stopped host cannot be
read, so its sessions can only be saved by starting it first or by ticking
"do not save its sessions" (they are lost). A node refuses a name it did not build.

### Safety timers (budget cap, idle, destroy after stopped)

Every host built from the app carries its limits in three places, and each one
is enough on its own:

| Control | Runs on | When the provisioner is offline |
|---|---|---|
| Stop after idle (default 2 h) | the host (a systemd timer) | works |
| Longest single run (24 h) | the host's guest timer | works |
| Budget backstop | the host's guest timer: at create the tool sets the max run to the smaller of `max_run` and cap ÷ the on-demand price + IPv4 (the highest rate a host of that size can pay; per boot, at least 30 min) | works |
| Budget cap, exactly: to-do at 80%, **stop** at 100% | the provisioner, every 5 minutes, from its spend ledger; the cap is read from the instance's tag `comebye-budget-cap-usd` (the lower of the tag and what was asked for) | only the backstop applies; the hub raises a to-do after 15 minutes of silence |
| Destroy after stopped (default 3 days) | the provisioner (`stopped_at` comes from the cloud's own stop time); it starts the host, saves its sessions, then destroys it, and does nothing if it cannot start | waits, and catches up on return |
| Destroy hold (archived work) | the hub asks the provisioner to hold the destroy-after-stopped timer while an archived worktree on the host has commits on no remote (docs/lifecycle.md, "Archived"); 48 hours at a time, renewed at every sweep | the hold runs out after its 48 hours, and the timer applies again |

A stop never loses data (the disks stay); only destroy does, and a budget cap
never destroys. A timer destroy that fails (the host would not start, the archive
refused) leaves the host and is not repeated for 6 hours, since each try starts
the host. The provisioner writes `provision.budget_warn`, `provision.budget_stop`
and `provision.auto_destroy` lines to its journal. The hub reads what the
provisioners recorded and raises one to-do each for: 80% of a cap, a stop at the
cap, an automatic destroy (done or failed), and a provisioner with live hosts
that has not answered for 15 minutes. A restart of the hub does not raise them again.

### OpenShell sandboxes from the app

The Add host wizard offers a second kind, **OpenShell sandbox**, when the node's
preflight says its gateway login works (`openshell` ok, plus the tailnet client; a
sandbox needs no ssh key). A sandbox has no machine type, disks, zone, spot price or
budget cap, so the spec holds only `kind`, `name`, `idle_minutes` and
`destroy_after_hours` (the tool is handed exactly those four fields and refuses
anything more), and the wizard's size step shows instead what the node will make it
from, read from its own worker config through `preflight --json`: the gateway,
workspace, image, the policy file's *name* (never its path), CPU and memory. The
job is the same one a VM goes through (plan, journal, retry, clean-up) with the four
sandbox stages (`sandbox`, `tailnet`, `settings`, `hub`); Destroy… and the destroy
after stopped clock work as for a VM, and the sandbox's sessions are saved first.
Nothing is priced: the Hosts list says "not priced" and the plan says there is no
per-hour price.

**No capacity figure.** After a gateway login (read-only, 2026-11-12) the
`openshell` CLI reports the gateway's health, version, auth, compute driver and
extensions (`status`, `gateway info`) and the sandboxes of the workspace
(`sandbox list`), and nothing about capacity, quota or free resources. The app
therefore shows the one load figure there is, how many sandboxes are already on
the gateway (from the preflight), and says it has no capacity number; a gateway
that is full fails the create and the failure shows the gateway's own error. The
create, plan and destroy of this kind were exercised against the tool's dry run
and stand-ins; no sandbox was created on the live gateway.

### Google Cloud VMs from the app

A node whose `gcp` preflight is ok (and which has the tailnet client and an ssh
key) offers **Google Cloud VM** in the wizard. It builds in the config's `zone`
(its region is `preflight.gcp_zone` without the zone letter; a request for
another is refused, as with AWS), prices come from `catalog --kind gcp`, and the
job, the stages, the safety timers, spend and Destroy… are the VM path's. The
spec is the VM's: a machine type like `e2-standard-4`, `spot` (a **Spot VM**,
`--provisioning-model=SPOT` with `--instance-termination-action=STOP`, so a
reclaim stops the VM and keeps its disks, like a persistent AWS spot request),
`zone`, the disks, `idle_minutes`, `max_run` (the platform's own
`--max-run-duration`), the budget cap and `destroy_after_hours`. The config key
`gce_spot` is the default for a request that does not say.

**The prices are estimates, not live.** `catalog --kind gcp` lists the
machine types of the zone with `gcloud compute machine-types list` (read-only)
and prices them from a table built into the tool: Google's list prices for
us-central1 for e2, n2, n2d and t2d, per vCPU and per GiB, a Spot VM at about
40% (35% for n2) of on-demand, pd-balanced disks at $0.10 per GB-month and
$0.005 an hour for the external IPv4. Google's real price list needs the Cloud
Billing API and a login the tool does not ask for, and a Spot VM's price moves
without notice, so the app says "estimated" and the catalog's `sources` say "not
live". There is no capacity score (Google reports none), no budget tag on the
instance (the cap is enforced from the spec and the provisioner's ledger), and
spend uses the estimated launch price. Types of other families, and Arm
(`t2a`, `c4a`), are not listed.

This kind was built against the dry run and recorded `gcloud` output only: the
gcloud login on the machine it was developed on had expired (`invalid_grant`), so
nothing was created on Google Cloud.

### Limits live in comebye; a narrow AWS profile is optional

The provisioner uses the node's existing AWS profile (`aws_profile`, the default
one if unset). The decision (2026-11-12) is not to require a narrower IAM profile,
so the limits are comebye's own, and each has a test: `-provision-max-usd-hour`
(priced from the node's own list, a cost that cannot be priced is refused), the
allowed instance families (`allowed_families`), the region (the node's own),
`max_budget_cap_usd` and the required budget cap, at most `-provision-max-hosts`
real hosts, the `managed-by=comebye-worker` tag that destroy, stop and cleanup
insist on (`checkOwned`), one job at a time, and the typed name for Destroy.
Preflight never asks for a particular profile.

As an **optional extra layer**, `tools/worker/iam/write-policy.json` (with
`readonly-policy.json`) is a draft IAM policy for a dedicated profile: tagged
creates only, `RunInstances` only for the allowed families, changes only to tagged
resources, us-east-1 only (edit the region and `ACCOUNT_ID`). It was checked with
`aws iam simulate-custom-policy` (a read-only call) but has not been attached to
anything, and nothing here depends on it.
