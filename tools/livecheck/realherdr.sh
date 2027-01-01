#!/usr/bin/env bash
# A live check against a real herdr, on a throwaway hub that can never reach the real hub or the real host's state.
#
#   env -i HOME="$HOME" PATH="$PATH" tools/livecheck/realherdr.sh start    build, then start a herdr session and a hub
#   tools/livecheck/realherdr.sh check [--answer]       hand off a real Claude worker, prompt it, read it, (answer a
#                                                        permission,) interrupt it and remove it, through the hub's API
#   tools/livecheck/realherdr.sh check --stream [long-start|long-end]
#                                                        the same and more with the claude_stream setting on: a real
#                                                        claude over stream-json in a holder (tools/livecheck/stream.py)
#   tools/livecheck/realherdr.sh check --stream restarts  50 numbered messages while the throwaway hub is killed and
#                                                        started again at random (restart-hub): each arrives once
#   tools/livecheck/realherdr.sh check --takeover         comebye attach and watch on ptys: a streamed claude taken over
#                                                        in a terminal, handed back, dropped (tools/livecheck/takeover.py)
#   tools/livecheck/realherdr.sh check --move            a streamed claude begun on an earlier pin moves to this one when
#                                                        it comes back, on the same session (tools/livecheck/move.py)
#   tools/livecheck/realherdr.sh check --hop             comebye attach and watch from another host through ssh, on a fake ssh and a proxy that
#                                                        puts the agent on a peer (tools/livecheck/hop.py)
#   tools/livecheck/realherdr.sh check --start           a streamed claude finds comebye by name and starts in the permission
#                                                        mode an interactive one has (tools/livecheck/start.py)
#   tools/livecheck/realherdr.sh check --park [OUT_DIR [mover|parker|crasher|switcher|lead ...]]   the web app in a browser parks, resumes and restarts a streamed
#                                                        claude, moves one between herdr and the stream, restarts one whose claude
#                                                        was killed in a turn, switches a model, gives a coordinator a fresh start,
#                                                        and answers what they ask; screenshots in OUT_DIR (tools/livecheck/park.mjs; needs
#                                                        npm ci in tools/uitest)
#   tools/livecheck/realherdr.sh check --pi              this machine's pi, on its configured model, over its RPC mode in a holder: a handoff from
#                                                        brief to report, its queue, an abort, an extension's questions, a take-over, a crash, a
#                                                        model switch, a move to herdr and back (tools/livecheck/pi.py). LIVECHECK_PI=PATH takes
#                                                        another pi; the switch needs LIVECHECK_PI_MODEL2=PROVIDER/ID, a second model you may use. It needs no Claude sign-in of its own, though start does
#   tools/livecheck/realherdr.sh env | url | logs | stop
#
# Everything lives under one throwaway root (mktemp), recorded in tools/livecheck/.run (git-ignored):
#   - start refuses an environment that belongs to a real agent or hub (an agent pane's HERDR_*, COMEBYE_URL,
#     COMEBYE_STATE_DIR, a token: tools/throwaway.sh), so run it under env -i as above;
#   - the herdr session, the hub and every agent run with HOME=<root>/home, TMPDIR=<root>/tmp and no inherited
#     COMEBYE_* or HERDR_*; the agents' comebye CLI is pointed at the throwaway hub (COMEBYE_URL, and
#     COMEBYE_STATE_DIR=<root>/state for its agent token), never the real one;
#   - the hub runs as comebye serve -throwaway <root>, which checks all of that again, refuses the real hub's
#     address, and keeps every clean-up (the scratch prune, worktree removal) under the root;
#   - the only things copied in from the real home are the short-lived part of Claude's sign-in (the access token,
#     its end, its scopes and plan, out of ~/.claude/.credentials.json) and its first-run answers, so the worker is a
#     real, signed-in Claude (with comebye's mods, written from this build, and this build's comebye first on its
#     PATH); stop removes the whole root. check --pi also copies pi's settings, its model list and those of its sign-ins
#     that are plain API keys (tools/livecheck/pi_home.py), readable by this user alone.
#
# The sign-in (tools/livecheck/signin.py; its tests: python3 -B tools/livecheck/signin_test.py): the renewal token is
# never copied, as a claude that renewed with a copy of it would sign this machine out. Nothing here renews the real
# sign-in either. So start and every check refuse to begin unless the access token lasts 20 more minutes: check --answer
# passes in under half a minute and check --stream in a minute and a half, and a mode that fails can sit in its waits for
# most of those 20. check --stream long-start wants 80, as long-end comes an hour later. Each check copies the sign-in afresh, in case this machine renewed it since start. A check that fails because
# the sign-in was refused says SIGN-IN FAILED and exits 3, not FAIL. LIVECHECK_SIGNIN_HOME=DIR reads the sign-in from
# DIR/.claude instead of the account's home (to try all this with a made-up one).
# Needs go, git, python3, curl and herdr (0.9.5 or later).
set -Eeuo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo="$(cd "$here/../.." && pwd)"
rec="$here/.run"
session=livecheck
need_minutes=20                       # what the access token must still last for a check to begin
long_need_minutes=$((60 + need_minutes)) # for check --stream long-start: long-end comes an hour later
. "$repo/tools/throwaway.sh"

run_root() { [ -f "$rec" ] && cat "$rec" || true; }
need_root() { r="$(run_root)"; [ -n "$r" ] && [ -d "$r" ] || { echo "realherdr: not running (start first)" >&2; exit 1; }; }
free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }

do_stop() {
  local r; r="$(run_root)"
  [ -n "$r" ] && [ -d "$r" ] || { rm -f "$rec"; return 0; }
  # Streamed agents' holders (comebye holder run --dir <root>/state/holders): detached, so stopped by their path.
  pkill -f -- "$r/comebye holder run" 2>/dev/null || true
  # The session's own HOME, so this names the throwaway herdr session and never a real one.
  env -i HOME="$r/home" PATH="$PATH" herdr --session "$session" server stop >/dev/null 2>&1 || true
  if [ -f "$r/pids" ]; then
    # shellcheck disable=SC2046
    kill $(cat "$r/pids") 2>/dev/null || true
    sleep 1
    # shellcheck disable=SC2046
    kill -9 $(cat "$r/pids") 2>/dev/null || true
  fi
  if [ -n "${KEEP:-}" ]; then echo "kept $r"; else rm -rf "$r"; fi
  rm -f "$rec"
}

# start_hub ROOT SOCK PORT: the throwaway hub, in the environment throwaway_env made (HOME=<root>/home).
start_hub() {
  local r="$1" sock="$2" port="$3" url="http://127.0.0.1:$3"
  setsid nohup env TMPDIR="$r/tmp" COMEBYE_CLAUDE_DIR="$r/claude" "$r/comebye" serve -throwaway "$r" -sock "$sock" -addr "127.0.0.1:$port" \
    -insecure-no-auth -test-mode -push=false -host-name livecheck -launch-root "$r/code" >>"$r/hub.log" 2>&1 </dev/null &
  echo "$!" >"$r/hub.pid"; echo "$!" >>"$r/pids"
  for _ in $(seq 150); do curl -sf "$url/api/agents" >/dev/null && break; sleep 0.2; done
  curl -sf "$url/api/agents" >/dev/null || { echo "realherdr: the hub did not start:" >&2; tail -20 "$r/hub.log" >&2; exit 1; }
}

cmd="${1:-}"; shift || true
case "$cmd" in
start)
  throwaway_guard start "$@"
  [ -z "$(run_root)" ] || { echo "realherdr: already running in $(run_root) (stop first)" >&2; exit 1; }
  real_home="$(getent passwd "$(id -un)" | cut -d: -f6)"
  signin_home="$(cd "${LIVECHECK_SIGNIN_HOME:-$real_home}" && pwd)"
  python3 -I "$here/signin.py" check "$signin_home" "$need_minutes" # before anything is built or started
  r="$(mktemp -d -t comebye-livecheck.XXXXXX)"
  echo "$r" >"$rec"
  trap 'do_stop' EXIT # a start that fails part-way leaves nothing behind
  (cd "$repo" && go build -o "$r/comebye" .)
  pin="$(cd "$repo" && go run ./tools/livecheck/pin 2>/dev/null || true)" # before HOME moves: the real go cache
  # The agents' comebye is this build, not the host's installed release (which may predate what is checked).
  mkdir -p "$r/bin" && ln -s "$r/comebye" "$r/bin/comebye"
  PATH="$r/bin:$PATH"
  throwaway_env "$r" # HOME=$r/home, nothing inherited from the real environment
  mkdir -p "$r/tmp" "$r/state" "$r/code" "$HOME/.claude"
  chmod 700 "$r" "$HOME"
  # Claude's short-lived sign-in (never its renewal token) and first-run answers, nothing else (no settings, no
  # history, no hooks, no MCP servers).
  echo "$signin_home" >"$r/signin-home"
  python3 -I "$here/signin.py" copy "$signin_home" "$HOME" "$need_minutes"
  python3 - "$signin_home/.claude.json" "$HOME/.claude.json" <<'PY'
import json, sys
keep = ("hasCompletedOnboarding", "lastOnboardingVersion", "lastReleaseNotesSeen")
try:
    src = json.load(open(sys.argv[1]))
except Exception:
    src = {}
out = {k: src[k] for k in keep if k in src}
out.setdefault("hasCompletedOnboarding", True)
json.dump(out, open(sys.argv[2], "w"))
PY
  chmod 600 "$HOME/.claude.json"
  # comebye's own Claude Code mods (the band, the guard that refuses what the worker brief forbids), as a host
  # has them: today's hooks and mods, written from this build into the throwaway HOME.
  "$r/comebye" mod install >"$r/mods.log" 2>&1 || echo "realherdr: comebye mod install failed (see $r/mods.log): the agents run without comebye's mods" >&2
  # comebye's pinned claude for streamed agents (check --stream): the real home's copy of that version when its
  # checksum is the pin's, else the hub downloads it when the setting is turned on.
  if [ -n "$pin" ]; then
    set -- $pin # version sha256
    src="$real_home/.local/share/claude/versions/$1"
    if [ -f "$src" ] && [ "$(sha256sum "$src" | cut -d' ' -f1)" = "$2" ]; then
      install -D -m 755 "$src" "$r/claude/$1/claude"
    fi
  fi
  # Ask before tools run (the account may default to auto mode), so check --answer has a permission to answer.
  echo '{"permissions":{"defaultMode":"default"}}' >"$HOME/.claude/settings.json"
  git config --global user.name "Live Check"; git config --global user.email "livecheck@example.invalid"
  git config --global init.defaultBranch main; git config --global commit.gpgsign false
  git init -q "$r/code/proj" && (cd "$r/code/proj" && printf '# proj\n' >README.md && git add README.md && git commit -qm initial)

  port="${PORT:-$(free_port)}"
  [ "$port" != 8741 ] || { echo "realherdr: 8741 is the real hub's port" >&2; exit 2; }
  url="http://127.0.0.1:$port"
  echo "$url" >"$r/url"; : >"$r/pids"
  sock="$HOME/.config/herdr/sessions/$session/herdr.sock"
  # herdr's server is started by its client, which needs a terminal: a pty kept attached in the background. The
  # session's environment is what every agent in it inherits.
  setsid nohup env HOME="$HOME" PATH="$PATH" TMPDIR="$r/tmp" TERM=xterm-256color \
    COMEBYE_URL="$url" COMEBYE_STATE_DIR="$r/state" \
    python3 -I "$here/attach.py" herdr --session "$session" >"$r/herdr-client.log" 2>&1 </dev/null &
  echo "$!" >>"$r/pids"
  for _ in $(seq 100); do [ -S "$sock" ] && break; sleep 0.1; done
  [ -S "$sock" ] || { echo "realherdr: herdr did not start (logs in $r)" >&2; exit 1; }
  start_hub "$r" "$sock" "$port"
  trap - EXIT
  echo "throwaway hub: $url   herdr session: $session (socket $sock)"
  echo "  root: $r   logs: $r/*.log   check: $0 check   stop: $0 stop"
  ;;
check)
  need_root
  if [ "${1:-}" = --pi ]; then
    eval "$(python3 -I "$here/pi_home.py" "$(cat "$r/signin-home")" "$r" "${LIVECHECK_PI:-}")"
    cp "$repo/internal/driver/pi/testdata/live.ts" "$r/home/.pi/agent/extensions/livecheck.ts"
    env -i HOME="$r/home" PATH="$PATH" herdr integration install pi >/dev/null # a pane's session, as on any host set up for agents
    exec env PI_MODEL="$PI_MODEL" PI_MODEL2="${LIVECHECK_PI_MODEL2:-}" python3 -u -B "$here/pi.py" "$(cat "$r/url")" "$r/code/proj" "$r"
  fi
  need="$need_minutes"
  [ "${1:-} ${2:-}" != "--stream long-start" ] || need="$long_need_minutes"
  python3 -I "$here/signin.py" copy "$(cat "$r/signin-home")" "$r/home" "$need"
  url="$(cat "$r/url")"; proj="$r/code/proj"
  case "${1:-}" in
  --takeover) run=(python3 -u "$here/takeover.py" "$url" "$proj" "$r") ;;
  --hop) run=(python3 -u -B "$here/hop.py" "$url" "$proj" "$r") ;;
  --start) run=(python3 -u -B "$here/start.py" "$url" "$proj" "$r") ;;
  --park) # herdr tells comebye a pane's session through its own hook, as on any host set up for agents (bootstrap-user.sh)
    env -i HOME="$r/home" PATH="$PATH" herdr integration install claude >/dev/null
    run=(node "$here/park.mjs" "$url" "$proj" "$r" "${2:-$r/shots}" "${@:3}") ;;
  --move) run=(python3 -u -B "$here/move.py" "$url" "$proj" "$r") ;;
  --stream) shift; run=(python3 -u -I "$here/stream.py" "$url" "$proj" "$r" "$@") ;;
  *) run=(python3 -u -I "$here/check.py" "$url" "$proj" "$@") ;;
  esac
  python3 -I "$here/signin.py" run "$r" "$url" -- "${run[@]}" ;;
restart-hub) # kill -9 the throwaway hub and start it again; its agents, herdr session and state stay (check --stream restarts)
  need_root
  kill -9 "$(cat "$r/hub.pid")" 2>/dev/null || true
  url="$(cat "$r/url")"
  throwaway_env "$r"; PATH="$r/bin:$PATH"
  start_hub "$r" "$HOME/.config/herdr/sessions/$session/herdr.sock" "${url##*:}" ;;
env) need_root; echo "export HOME=$r/home TMPDIR=$r/tmp COMEBYE_URL=$(cat "$r/url") COMEBYE_STATE_DIR=$r/state" ;;
url) need_root; cat "$r/url" ;;
logs) need_root; tail -n 40 "$r"/*.log ;;
stop) do_stop; echo stopped ;;
*) echo "usage: realherdr.sh start | check [--answer] | check --stream [restarts|long-start|long-end] | check --takeover | check --move | check --hop | check --start | check --park | check --pi | restart-hub | env | url | logs | stop" >&2; exit 2 ;;
esac
