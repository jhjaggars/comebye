# Comebye

Your [herdr](https://herdr.dev) coding agents, on your phone.

Comebye is a small web app you install on your phone's home screen. It shows
every agent herdr is running, on every machine you connect, live: which ones
are working, which are done, and which are waiting on you. Open one to read
its conversation as a chat, send it a message (or a screenshot), answer its
questions with a tap, or stop it. You get a push notification when an agent
finishes or needs input.

It is a single Go binary that talks to herdr's local socket, so your phone and
your terminal drive the **same** agents; there is nothing to sync. One machine
is the hub and the others join it, so the whole fleet is one list. It is
reached over your private [Tailscale](https://tailscale.com) network, never
the public internet.

Beyond watching agents, it can:

- **start new agents** on any host and in any project directory, from the phone;
- **hand work to workers**, each on its own branch in its own git worktree;
  the hub keeps a **ledger** of every handoff and, once you OK it, has the
  worker land its own work;
- keep a **To do list** of what waits on you: questions, decisions (one at a
  time, or a **decision set** for a whole plan), actions and releases,
  answered from the app;
- read the **Pages** agents publish: `comebye publish report.html` (or
  Markdown) from any agent, shown in a sandbox. Agents learn to make good ones
  from the `comebye-pages` skill (`comebye skill install`, `comebye pages new`);
- show a **side panel** beside a chat with the agent's Doc, Diff, Status,
  Pages and Settings, and a **Status** screen of what needs you, what runs and what landed;
- let a **coordinator** agent (Claude Code, Pi or others) organize work and
  tell you where things stand when you ask, and a **steward** check PRs, plans
  and stalled work every hour, with rules rather than a model, and tell the
  coordinator once per finding (`tools/steward/README.md`);
- **clean up**: sweeps remove finished sessions with nothing to lose (asking
  you about the rest, keeping branches) and archive stale work;
- run workers on **VMs** (GCE, AWS or KubeVirt), started when work arrives and
  stopped when idle, and send heavy test runs to a pool of test VMs;
- **roll out releases** to every host from the app (`comebye upgrade` on one);
- keep an encrypted **archive** of every agent session, searchable with
  `comebye recall`;
- be scripted: `comebye api` runs read-only Python scripts against the hub.

Chat view works for Claude Code and Pi; other agents show their terminal output.

> **Comebye is effectively a remote shell in a browser.** Anyone who can use
> it can make your agents run commands as you. Read the
> [security model](docs/security.md) before exposing it.

## Getting started

You need herdr and Tailscale on the machine running your agents (with
[HTTPS certificates](https://tailscale.com/kb/1153/enabling-https) enabled
for your tailnet), and Tailscale on your phone.

**1. Install** a release binary (Linux or macOS, amd64 or arm64):

```sh
os=$(uname -s | tr A-Z a-z); arch=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')
mkdir -p ~/.local/bin
curl -fsSL "https://github.com/jhjaggars/comebye/releases/latest/download/comebye_${os}_${arch}.tar.gz" \
  | tar -xz --strip-components=1 -C ~/.local/bin "comebye_${os}_${arch}/comebye"
```

or build it with Go 1.25+:
`GOBIN=~/.local/bin go install github.com/jhjaggars/comebye@latest`

**2. Say who may use it.** Comebye only admits the Tailscale logins you list.
Use the one your phone is signed in as (`tailscale status` shows it):

```sh
mkdir -p ~/.config/comebye
echo 'COMEBYE_TS_ALLOW_LOGIN=you@example.com' > ~/.config/comebye/env
chmod 600 ~/.config/comebye/env
```

**3. Run it as a service** (Linux with systemd):

```sh
mkdir -p ~/.config/systemd/user
curl -fsSL https://raw.githubusercontent.com/jhjaggars/comebye/main/deploy/comebye.service \
  -o ~/.config/systemd/user/comebye.service
systemctl --user daemon-reload
systemctl --user enable --now comebye
```

**4. Put it on your tailnet.** It listens on `127.0.0.1:8741`; Tailscale
Serve adds HTTPS and your identity:

```sh
tailscale serve --bg 8741
```

Never use `tailscale funnel` for this; that makes it public.

**5. Open it on your phone** at `https://<machine>.<tailnet>.ts.net`, add it
to your home screen, then tap the bell to turn on notifications. On iPhone
notifications need iOS 16.4+ and the home-screen app, not a Safari tab.

[docs/setup.md](docs/setup.md) covers the rest: notification options,
connecting several machines, and every setting.

## Documentation

- [Setup](docs/setup.md): install, notifications, multiple hosts, configuration,
  upgrading from herdr-phone
- [Releasing](docs/releasing.md): `tools/release/tag` tags and pushes a release
- [Worker VMs](docs/workers.md): `tools/worker` builds a tagged GCE or AWS worker and joins it to the hub
- [Agents, workers and coordinators](docs/agents.md): launching agents,
  handoffs and cleanup, coordinators and the `comebye` command line, Claude
  Code support, limitations
- [Claude Code mods](docs/mods.md): `comebye mod install` adds a status band, instant `/todo` `/handoff` `/show` commands and a guard that refuses the commands the worker brief forbids
- [Voice input](docs/speech-to-text.md): the mic buttons; `comebye stt fetch` installs the speech model on a host
- [OpenClaw sessions as agents](docs/openclaw.md): a host shows an OpenClaw gateway's sessions as cards to read, prompt and answer
- [Security model](docs/security.md) and [SECURITY.md](SECURITY.md) (reporting
  vulnerabilities)
- [API](docs/api.md): the JSON API behind the app
- [The board](docs/board.md): the lanes in the app's Status page and their rules

## Development

```sh
go build ./... && go vet ./... && go test ./...
gofmt -l .                       # must print nothing
for f in web/*.js web/app/*.js; do node --check "$f"; done
go run . -insecure-no-auth       # local only: http://127.0.0.1:8741, needs herdr running
```

The server is Go with four module dependencies: `filippo.io/age` and `klauspost/compress` for the transcript archive (see `docs/archive.md`), `golang.org/x/net` for page previews and `golang.org/x/sys` for agent sign-in; the web app is plain
HTML/CSS/JS in `web/` with no build step, embedded into the binary. See
[CONTRIBUTING.md](CONTRIBUTING.md) before sending changes.

## License

Copyright 2026 Jesse Jaggars. Licensed under the
[Apache License, Version 2.0](LICENSE).

The web app bundles marked (MIT) and DOMPurify (Apache-2.0 / MPL-2.0) in
`web/vendor/`, with their license texts.
