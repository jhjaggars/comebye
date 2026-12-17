#!/usr/bin/env bash
# A long-running dev server for looking at the web app while you change it.
#
#   tools/uitest/dev.sh start [--port P] [--push] [--openclaw] [--tagged] [--signed-out]   build, start, seed, print the URL, return
#                                          (--push: the hub gates pushes, -passkey-gate push, and has a pushable
#                                          worktree, pushfix.mjs; `dev.sh push` files its approval in To do)
#                                          (--openclaw: a fake OpenClaw gateway, "lab", whose sessions show as
#                                          agents; POST <openclaw-url>/control/approval or /control/ask raises a
#                                          command approval or a question; the URL is in $d/openclaw-url.
#                                          DEV_OPENCLAW_CONFIG=file uses a real gateway's config instead)
#                                          (--tagged: a fake tailscaled whose WhoIs says any tailnet address is
#                                          peerbox's tagged worker, and the hub admits it by -ts-allow-cap: send
#                                          Tailscale-App-Capabilities: {"<cap>":[]} with X-Forwarded-For: 100.64.0.9
#                                          and X-Comebye-Agent: <pane>; the capability is in $d/tagged-cap)
#                                          (--signed-out: peerbox's Claude is installed but never signed in: the fake
#                                          claude (internal/signin/testdata/claude) first on its PATH with a throw-away
#                                          HOME, $d/so-home; a handoff to peerbox (repo $d/so-code/proj) is held and
#                                          files one To do; signing in from its Peers page, or
#                                          `touch $d/so-home/.claude/fake-ok`, releases it. While $d/claude-login
#                                          exists, a claude that peerbox's fake herdr starts shows that file as its
#                                          screen; signinhold.mjs runs the whole check)
#   tools/uitest/dev.sh restart            rebuild the Go side and restart (same port)
#   tools/uitest/dev.sh stop               kill everything it started, remove its temp dir
#   tools/uitest/dev.sh status | url | logs
#
# It starts the fake herdr (tools/devserver -fixtures: workers, a coordinator,
# home agents, a blocked dialog, long names, a marked session) and comebye
# built from THIS checkout, plus a second fake herdr + comebye as a peer host
# ("peerbox"), seeded with a coordinator and a mark (seed.mjs).
# web/ is served from disk (COMEBYE_DEV_WEB_DIR): edit web/*.js|css|html and
# reload, no rebuild. Go changes need `restart`. State lives in a mktemp dir
# recorded in tools/uitest/.dev-run (git-ignored), so each checkout has its
# own server and several agents can run at once on different ports.
# Look at it with shot.mjs (see CONTRIBUTING.md). Needs go, node, google-chrome.
set -Eeuo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
rec="$here/.dev-run"
# The dev hub and its agents never reach the real hub or the host's state (tools/throwaway.sh, -throwaway).
. "$root/tools/throwaway.sh"

run_dir() { [ -f "$rec" ] && cat "$rec" || true; }
alive() { [ -n "${1:-}" ] && kill -0 "$1" 2>/dev/null; }
free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }

running() { # is the recorded server up?
  local d; d="$(run_dir)"
  [ -n "$d" ] && [ -f "$d/pids" ] && alive "$(head -1 "$d/pids")"
}

spawn() { # spawn NAME LOGFILE CMD...: a detached background process, pid recorded
  local name="$1" log="$2"; shift 2
  setsid nohup "$@" >"$log" 2>&1 </dev/null &
  echo "$!" >>"$d/pids"
  echo "$name" >>"$d/names"
}

wait_for() { # wait_for DESCRIPTION CMD...: up to 10s
  local what="$1"; shift
  for _ in $(seq 100); do "$@" >/dev/null 2>&1 && return 0; sleep 0.1; done
  echo "dev: timed out waiting for $what (logs in $d)" >&2
  return 1
}

start_servers() { # uses $d, $port, $peerport
  : >"$d/pids"; : >"$d/names"
  # Token usage: session files for the hub and the peer (counts only), and the ledger entries of the hub's workers.
  node "$here/usagefix.mjs" "$d/usage" >/dev/null
  mkdir -p "$d/state" && cp "$d/usage/ledger.json" "$d/state/ledger.json"
  # Plan limits (#158): each host's own readings (a Claude account on both, a Codex account on the peer).
  cp "$d/usage/hub/limits.json" "$d/state/limits.json"
  mkdir -p "$d/peer-state" && cp "$d/usage/peer/limits.json" "$d/peer-state/limits.json"
  # A plan with a planner (fix-detail-menu), one whose planner is gone, and a building one with a shepherd and members
  # (the fake herdr's -plan-agents) (#151); seed.mjs adds the first one's Page and set.
  node "$here/planfix.mjs" "$d/state/ledger.json" devbox >/dev/null
  # --push: a worktree the hub may push (to a file:// remote) and its handoff; the hub gates pushes on the passkey.
  local hubenv=()
  if [ -f "$d/push-on" ]; then
    node "$here/pushfix.mjs" "$d/push" "$d/state/ledger.json" devbox >/dev/null
    # Its handoffs' worktrees stay in the temp dir, not the real ~/.worktrees.
    hubenv=(COMEBYE_PASSKEY_GATE=push "COMEBYE_LAUNCH_ROOTS=$d/push" "COMEBYE_WORKTREE_ROOT=$d/worktrees")
  fi
  # Never let a dev server prune the real /tmp: its fake herdr has no live agents.
  export COMEBYE_SCRATCH_DIR="$d/scratch"; mkdir -p "$COMEBYE_SCRATCH_DIR"
  local web="$root/web" peer_url="http://127.0.0.1:$peerport"
  # Context windows of the fixture Pi model (the agent's own config file is where comebye learns them).
  mkdir -p "$d/ctxhome/.pi/agent"
  echo '{"providers":{"fixture":{"models":[{"id":"m1","contextWindow":128000}]}}}' >"$d/ctxhome/.pi/agent/models.json"
  export COMEBYE_CTX_CONFIG_HOME="$d/ctxhome"
  # --signed-out: peerbox's Claude is installed but never signed in (the fake claude, a throw-away HOME that has
  # been through Claude's first-run screens), with a repository to hand off into.
  local peerenv=() peerflags=() herdrflags=()
  if [ -f "$d/signedout-on" ]; then
    mkdir -p "$d/so-bin" "$d/so-home/.claude" "$d/so-wt" "$d/so-code/proj"
    cp "$root/internal/signin/testdata/claude" "$d/so-bin/claude" && chmod 755 "$d/so-bin/claude"
    [ -f "$d/so-home/.claude.json" ] || echo '{"hasCompletedOnboarding":true}' >"$d/so-home/.claude.json"
    if [ ! -d "$d/so-code/proj/.git" ]; then
      git -C "$d/so-code/proj" init -q -b main && echo "# proj" >"$d/so-code/proj/README.md" &&
        git -C "$d/so-code/proj" add README.md && git -C "$d/so-code/proj" -c user.name=dev -c user.email=dev@example.com commit -q -m first
    fi
    peerenv=(-u ANTHROPIC_API_KEY -u ANTHROPIC_AUTH_TOKEN -u CLAUDE_CONFIG_DIR "HOME=$d/so-home" "PATH=$d/so-bin:$PATH" "COMEBYE_WORKTREE_ROOT=$d/so-wt")
    peerflags=(-launch-root "$d/so-code")
    herdrflags=(-claude-login "$d/claude-login")
  fi
  # The peer host first, so the hub can reach it.
  spawn peer-herdr "$d/peer-herdr.log" "$d/fake-herdr" -sock "$d/peer.sock" -dir "$d/peer" -fixtures -fixture-host peerbox ${herdrflags[@]+"${herdrflags[@]}"}
  wait_for "the peer's fake herdr" test -S "$d/peer.sock"
  COMEBYE_ARCHIVE_CLAUDE_DIR="$d/usage/peer/claude" COMEBYE_ARCHIVE_PI_DIR="$d/usage/peer/pi" COMEBYE_USAGE_INTERVAL=5s COMEBYE_DEV_WEB_DIR="$web" spawn peer "$d/peer.log" env ${peerenv[@]+"${peerenv[@]}"} "$d/comebye" serve -throwaway "$d" -sock "$d/peer.sock" -addr "127.0.0.1:$peerport" \
    -insecure-no-auth -test-mode -push=false -state-dir "$d/peer-state" -host-name peerbox -ledger=false ${peerflags[@]+"${peerflags[@]}"}
  wait_for "the peer" curl -sf "$peer_url/api/agents"
  # A synthetic transcript index, for the Transcripts screen. Needs sqlite3.
  [ -f "$d/recall.db" ] || "$d/fake-herdr" -recall-fixture "$d/recall.db" || echo "dev: no transcript fixture (is sqlite3 installed?)" >&2
  spawn herdr "$d/herdr.log" "$d/fake-herdr" -sock "$d/h.sock" -dir "$d/tx" -fixtures -plan-agents
  wait_for "the fake herdr" test -S "$d/h.sock"
  # --tagged: a fake tailscaled (tools/devserver -tailscaled-fake) that makes peerbox a tagged node.
  if [ -f "$d/tagged-on" ]; then
    spawn tailscaled "$d/tailscaled.log" "$d/fake-herdr" -tailscaled-fake "$d/tailscaled.sock" -tagged-node 127.0.0.1
    wait_for "the fake tailscaled" test -S "$d/tailscaled.sock"
    echo "example.com/cap/comebye-dev" >"$d/tagged-cap"
    hubenv+=("COMEBYE_TS_SOCKET=$d/tailscaled.sock" "COMEBYE_TS_ALLOW_CAP=example.com/cap/comebye-dev")
  fi
  # --openclaw: a fake OpenClaw gateway (tools/devserver -openclaw-fake) whose sessions the hub shows as agents.
  local occonf="${DEV_OPENCLAW_CONFIG:-}"
  # A real gateway's config is copied in: a throwaway hub reads only files under its own root.
  if [ -n "$occonf" ]; then cp "$occonf" "$d/openclaw-real.json"; occonf="$d/openclaw-real.json"; fi
  if [ -z "$occonf" ] && [ -f "$d/openclaw-on" ]; then
    local ocport; ocport="$(free_port)"
    spawn openclaw "$d/openclaw.log" "$d/fake-herdr" -openclaw-fake "127.0.0.1:$ocport" -openclaw-token devtoken
    wait_for "the fake OpenClaw gateway" curl -sf "http://127.0.0.1:$ocport/control/state"
    (umask 077; printf devtoken >"$d/openclaw-token")
    occonf="$d/openclaw.json"
    printf '{"gateways":[{"name":"lab","url":"ws://127.0.0.1:%s","token_file":"%s"}]}\n' "$ocport" "$d/openclaw-token" >"$occonf"
    echo "http://127.0.0.1:$ocport" >"$d/openclaw-url"
  fi
  COMEBYE_ARCHIVE_CLAUDE_DIR="$d/usage/hub/claude" COMEBYE_ARCHIVE_PI_DIR="$d/usage/hub/pi" COMEBYE_USAGE_INTERVAL=5s COMEBYE_DEV_WEB_DIR="$web" COMEBYE_TEST_INSECURE_PEERS=1 spawn comebye "$d/comebye.log" env "${hubenv[@]}" "$d/comebye" serve -throwaway "$d" -sock "$d/h.sock" \
    -addr "127.0.0.1:$port" -insecure-no-auth -test-mode -push=false -state-dir "$d/state" -host-name devbox -peers "peerbox=$peer_url" -recall-index "$d/recall.db" -release-simulate \
    ${occonf:+-openclaw-config "$occonf"}
  wait_for "comebye" curl -sf "http://127.0.0.1:$port/api/agents"
  # the peer's agents arrive on the hub's next poll
  wait_for "the peer's agents" bash -c "curl -sf http://127.0.0.1:$port/api/agents | grep -q peerbox-build"
  node "$here/seed.mjs" "http://127.0.0.1:$port" >"$d/seed.log" 2>&1 || { cat "$d/seed.log" >&2; return 1; }
}

build() {
  (cd "$root" && go build -o "$d/fake-herdr" ./tools/devserver && go build -o "$d/comebye" .)
  (cd "$here" && [ -d node_modules/playwright-core ] || npm ci --no-audit --no-fund --silent)
}

do_stop() {
  local d; d="$(run_dir)"
  if [ -n "$d" ] && [ -f "$d/pids" ]; then
    while read -r pid; do
      if alive "$pid"; then kill -- "-$pid" 2>/dev/null || kill "$pid" 2>/dev/null || true; fi
    done <"$d/pids"
    for _ in $(seq 30); do
      local any=0
      while read -r pid; do alive "$pid" && any=1; done <"$d/pids"
      [ $any = 0 ] && break; sleep 0.1
    done
    while read -r pid; do alive "$pid" && kill -9 "$pid" 2>/dev/null || true; done <"$d/pids"
  fi
  [ -n "$d" ] && case "$d" in */comebye-dev.*) rm -rf "$d" ;; esac
  rm -f "$rec"
}

cmd="${1:-start}"; shift || true
case "$cmd" in
start|restart)
  throwaway_guard "$cmd" "$@"
  port=""; push=0; openclaw=0; tagged=0; signedout=0
  while [ $# -gt 0 ]; do
    case "$1" in
      --port) port="$2"; shift 2 ;;
      --push) push=1; shift ;;
      --openclaw) openclaw=1; shift ;;
      --tagged) tagged=1; shift ;;
      --signed-out) signedout=1; shift ;;
      *) echo "dev: unknown option $1" >&2; exit 2 ;;
    esac
  done
  if [ "$cmd" = restart ]; then
    d="$(run_dir)"
    if [ -n "$d" ] && [ -f "$d/port" ]; then port="${port:-$(cat "$d/port")}"; fi
    if [ -n "$d" ] && [ -f "$d/push-on" ]; then push=1; fi
    if [ -n "$d" ] && [ -f "$d/openclaw-on" ]; then openclaw=1; fi
    if [ -n "$d" ] && [ -f "$d/tagged-on" ]; then tagged=1; fi
    if [ -n "$d" ] && [ -f "$d/signedout-on" ]; then signedout=1; fi
    do_stop
  elif running; then
    echo "already running: $(cat "$(run_dir)/url") (dev.sh stop first, or restart)"; exit 0
  fi
  d="$(mktemp -d -t comebye-dev.XXXXXX)"
  echo "$d" >"$rec"
  trap 'do_stop' ERR
  build
  throwaway_env "$d" # from here on: HOME=$d/home, nothing inherited from the real environment
  port="${port:-$(free_port)}"; peerport="$(free_port)"
  echo "$port" >"$d/port"
  if [ "$push" = 1 ]; then : >"$d/push-on"; fi
  if [ "$openclaw" = 1 ]; then : >"$d/openclaw-on"; fi
  if [ "$tagged" = 1 ]; then : >"$d/tagged-on"; fi
  if [ "$signedout" = 1 ]; then : >"$d/signedout-on"; fi
  start_servers
  trap - ERR
  echo "http://127.0.0.1:$port" >"$d/url"
  echo "dev server: http://127.0.0.1:$port   (web/ served from disk: edit and reload; Go changes: dev.sh restart)"
  echo "  logs: $d/*.log   stop: tools/uitest/dev.sh stop"
  ;;
stop) do_stop; echo "stopped" ;;
push) # the fixture worker's `comebye push request`: files the approval in To do, waits for it, then has the push run
  d="$(run_dir)"; running && [ -f "$d/push-on" ] || { echo "dev: not running with --push" >&2; exit 1; }
  node "$here/pushfix.mjs" request "$(cat "$d/url")" ;;
status) if running; then echo "running: $(cat "$(run_dir)/url") ($(run_dir))"; else echo "not running"; exit 1; fi ;;
url) running && cat "$(run_dir)/url" || { echo "dev: not running" >&2; exit 1; } ;;
logs) d="$(run_dir)"; [ -n "$d" ] && tail -n 40 "$d"/*.log || { echo "dev: not running" >&2; exit 1; } ;;
*) echo "usage: dev.sh start [--port P] [--push] [--openclaw] [--tagged] [--signed-out] | restart | stop | status | url | logs | push" >&2; exit 2 ;;
esac
