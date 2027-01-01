#!/usr/bin/env bash
# Run the browser checks against the web app of a checkout.
#
#   tools/uitest/run.sh [APP_DIR] [OUT_DIR]
#
# APP_DIR is the checkout whose comebye binary and web/ are tested (default:
# this repo), so a regression can be bisected by pointing it at a scratch
# `git worktree` of an older commit. The fake herdr (tools/devserver) and the
# driver always come from the checkout this script lives in. Needs go, node,
# npm and google-chrome (CHROME=/path to override). Screenshots, the console
# and network logs land in OUT_DIR (default: a temp dir). Exit 1 on failure.
set -euo pipefail
[ -n "${COMEBYE_CAPPED:-}" ] || exec "$(dirname "${BASH_SOURCE[0]}")/../ci/capped.sh" "${BASH_SOURCE[0]}" "$@"
# Never from a real agent's environment: the throwaway hubs and their agents must not reach the real hub (tools/throwaway.sh).
. "$(dirname "${BASH_SOURCE[0]}")/../throwaway.sh"
throwaway_guard "$@"

# SCHEME=dark|light picks the emulated prefers-color-scheme (CI runs one per
# job; dark also serves pages from a second listener unless PAGES_LISTENER
# says otherwise, light from the app's origin). Unset, the whole
# run happens twice on fresh servers (state left by one pass would skew the
# other): dark in OUT_DIR, then light in OUT_DIR/light.
if [ -z "${SCHEME:-}" ]; then
  me="${BASH_SOURCE[0]}"; rc=0
  o="${2:-$(mktemp -d)}"
  # The dark pass serves pages from a second listener on its own origin
  # (-pages-listen); the light pass serves them from the app's origin (the
  # default), so both set-ups are driven in a browser.
  # Each pass says how it ended on the last lines, so a pass that never ran its checks (its port taken, say) is not
  # lost above the other pass's output.
  SCHEME=dark PAGES_LISTENER=1 "$me" "${1:-}" "$o" && dark=ok || { dark="FAILED (exit $?)"; rc=1; }
  SCHEME=light PAGES_LISTENER=0 PORT=$(( ${PORT:-18741} + 1 )) "$me" "${1:-}" "$o/light" && light=ok || { light="FAILED (exit $?)"; rc=1; }
  echo "run.sh: dark pass $dark, light pass $light" >&2
  exit $rc
fi

# SCRIPTS="drive sidepanel" runs only those scripts (a name per tools/uitest/<name>.mjs); unset runs all.
# CI's suites (smoke, drive, rest, visual) set SCRIPTS in tools/ci/browser.sh.
# Each script that runs prints a marker with how long the one before it took, so a log shows where the time goes
# (the shards in tools/ci/browser.sh are balanced from these numbers).
want() {
  [ -z "${SCRIPTS:-}" ] || [[ " $SCRIPTS " == *" $1 "* ]] || return 1
  note_script "$1"
}
_prev=""; _prev_at=$SECONDS
note_script() {
  [ -z "$_prev" ] || echo "== script $_prev: $((SECONDS - _prev_at)) s"
  _prev="$1"; _prev_at=$SECONDS
}

# Set up for the pass picked above: the dark pass uses the pages listener.
if [ -z "${PAGES_LISTENER:-}" ]; then
  [ "$SCHEME" = dark ] && PAGES_LISTENER=1 || PAGES_LISTENER=0
fi

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
app="$(cd "${1:-$root}" && pwd)"
out="${2:-$(mktemp -d)}"
port="${PORT:-18741}"
tmp="$(mktemp -d)"
throwaway_env "$tmp" # HOME=$tmp/home, nothing inherited from the real environment
export THROWAWAY_ROOT="$tmp" # the hubs the scripts start themselves are rooted here too (lib.mjs, throwaway)
# The servers started here must never prune the real /tmp (their fake herdr has no live agents).
export COMEBYE_SCRATCH_DIR="$tmp/scratch"; mkdir -p "$COMEBYE_SCRATCH_DIR"
mkdir -p "$out"
# GPG unlock checks (gpgunlock.mjs, and the hub's relay) use a throwaway GNUPGHOME: never the user's own ~/.gnupg.
export GNUPGHOME="$tmp/gnupg"; mkdir -p "$GNUPGHOME"; chmod 700 "$GNUPGHOME"
# On exit: stop the servers started here and wait for them to be gone before their directory is removed (a server
# still writing its state while rm -rf runs makes "Directory not empty", and a failing trap fails a green run).
cleanup() {
  local pids i
  gpgconf --kill gpg-agent 2>/dev/null || true
  pkill -f -- "$tmp/comebye holder run" 2>/dev/null || true # a streamed agent's holder is detached (streamasks)
  pids="$(jobs -p)"
  if [ -n "$pids" ]; then
    # shellcheck disable=SC2086
    kill $pids 2>/dev/null || true
    for i in $(seq 50); do kill -0 $pids 2>/dev/null || break; sleep 0.1; done # up to 5 s for a clean stop
    kill -9 $pids 2>/dev/null || true
    wait 2>/dev/null || true
  fi
  for i in 1 2 3; do rm -rf "$tmp" 2>/dev/null && return 0; sleep 0.5; done
  echo "run.sh: could not remove $tmp (left behind)" >&2
}
trap cleanup EXIT

# The driver's modules and the two binaries at once: on a CI runner, one after the other, they were most of the
# 15 s before the first check.
(cd "$here" && [ -d node_modules/playwright-core ] || npm ci --no-audit --no-fund --silent) & npm_pid=$!
(cd "$root" && go build -o "$tmp/fake-herdr" ./tools/devserver) & herdr_pid=$!
(cd "$app" && go build -o "$tmp/comebye" .)
wait "$herdr_pid"; wait "$npm_pid"

# shellcheck disable=SC2086
"$tmp/fake-herdr" -sock "$tmp/h.sock" -dir "$tmp" ${FAKE_ARGS--trust-prompt} >"$out/fake-herdr.log" 2>&1 &
for _ in $(seq 300); do [ -S "$tmp/h.sock" ] && break; sleep 0.1; done

"$tmp/fake-herdr" -recall-fixture "$tmp/recall.db" 2>"$out/recall-fixture.log"

# Something else already listening on the port would answer the readiness loop below and the driver would then
# test (or hang on) that: refuse to start instead.
if (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null; then
  echo "port $port is already in use by another process: set PORT=<free port> (the light pass uses PORT+1)" >&2
  exit 1
fi

pages_args=()
pages_url=""
if [ "${PAGES_LISTENER:-0}" = 1 ]; then
  pport="$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')"
  pages_url="http://127.0.0.1:$pport"
  pages_args=(-pages-listen "127.0.0.1:$pport" -pages-url "$pages_url" -public-url "http://127.0.0.1:$port")
fi
"$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/h.sock" -addr "127.0.0.1:$port" -insecure-no-auth -test-mode -push=false "${pages_args[@]}" \
  -state-dir "$tmp/state" -host-name uitest -recall-index "$tmp/recall.db" -release-simulate >"$out/comebye.log" 2>&1 &
serve_pid=$!
# Ready means this run's hub answers. Another run that took the port after the check above would answer the curl
# too while this hub fails to listen and exits: so the hub must still be running, and (where ss can say) be the one
# listening on the port. Otherwise stop here, loudly, rather than run the checks against someone else's hub.
ours() { command -v ss >/dev/null || return 0; ss -Hltnp "sport = :$port" 2>/dev/null | grep "pid=$serve_pid," >/dev/null; }
ready=""
for _ in $(seq 300); do
  kill -0 "$serve_pid" 2>/dev/null || break
  curl -sf "http://127.0.0.1:$port/api/agents" >/dev/null && ours && { ready=1; break; }
  sleep 0.1
done
sleep 0.2
if [ -z "$ready" ] || ! kill -0 "$serve_pid" 2>/dev/null; then
  echo "run.sh: the hub on port $port did not start or is not this run's (is the port taken? set PORT=<free port>; the light pass uses PORT+1). Its log:" >&2
  tail -n 20 "$out/comebye.log" >&2
  exit 1
fi

echo "app: $app ($(git -C "$app" log -1 --format='%h %s'))"
# The first script's time starts here, not at the top: the builds and the hub's start are no script's (they made the
# first script of every CI shard look 15 to 20 s slower than it was).
_prev_at=$SECONDS
cd "$here"
rc=0
if want drive; then node drive.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want coordnav; then node coordnav.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi

# Markdown rendering in the chat, in a real browser (Chrome picks its own debugging port, so suites side by side do not clash).
if want markdown; then node "$root/web/test/markdown.test.mjs" "http://127.0.0.1:$port/" --chrome "${CHROME:-google-chrome}" || rc=1; fi

# Voice input (stt.mjs). The "not installed" and secure-context checks always
# run, against the server above (no speech files in its state dir). The rest
# need the real model: set STT_DATA to a state directory that
# `comebye stt fetch --state-dir DIR` filled (about 290 MB, not downloaded
# here), and a second server is started on it. STT_GPU=1 runs them on the GPU.
inst=""
if [ -n "${STT_DATA:-}" ]; then
  mkdir -p "$tmp/state-stt"
  ln -s "$STT_DATA/stt" "$tmp/state-stt/stt"
  iport=$((port + 100))
  "$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/h.sock" -addr "127.0.0.1:$iport" -insecure-no-auth -test-mode -push=false \
    -state-dir "$tmp/state-stt" -host-name uitest -recall-index "$tmp/recall.db" >"$out/comebye-stt.log" 2>&1 &
  for _ in $(seq 300); do curl -sf "http://127.0.0.1:$iport/api/agents" >/dev/null && break; sleep 0.1; done
  inst="http://127.0.0.1:$iport"
fi
if want stt; then node stt.mjs "http://127.0.0.1:$port" "$out" $inst || rc=1 ; fi

# The Copy strip on code blocks (clipboard read back in headless Chrome).
if want copycode; then node copycode.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want appearance; then node appearance.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want depth; then node depth.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Slight gradients (soft chrome, accent threads): on by default, off under more contrast, reduced transparency, forced colours and Flat.
if want gradients; then node gradients.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The phone chat's floating capsules (#142): their controls, hit areas, chips, and the chat scrolling under them.
if want floatchrome; then node floatchrome.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The phone list's floating capsules (#142 slice 2c): what each holds, its controls and ⋮'s items, the list scrolling under them.
if want listfloat; then node listfloat.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Pages and To do with floating capsules (#142 slice 2d): the Pages list and an open Page, the offline chip, #/todo under the list's capsules.
if want pagesfloat; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node pagesfloat.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The space at the foot of the phone chat: the composer's margin and the last row's gap, through the keyboard, iOS's
# short viewport after it (web/app/core.js viewportHeal), a screen change and a background.
if want bottomgap; then node bottomgap.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The left nav, one journey (#139 slice 6): its nav row, host picker, status tabs and filter box, and Group by menu.
if want navjourney; then node navjourney.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want shapes; then node shapes.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Tap-to-copy values, whole-message copy and the other copy buttons.
if want copytap; then node copytap.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Fresh reports: a report's age, and a newer reply beside it, in the app's report views.
if want reportage; then node reportage.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Tool calls as one grey line per run: the list, a call's input and output, the failure peek.
if want toolruns; then node toolruns.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The same lines by keyboard only (arrows, Home/End, Enter/Space, Esc), the status line and a light axe-style audit.
if want toolkeys; then node toolkeys.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Who said it: user bubbles, hub lines with a chip, agent chips, a spoofed prefix as a bubble.
if want origins; then node origins.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Decision sets in the To do panel: the card, the phone stepper, conflicts, drafts and Submit.
if want decisionsets; then node decisionsets.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want setfreetext; then node setfreetext.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# A set revised with --replaces: the "replaces" chip, carried answers, the superseded old set.
if want setreplaces; then node setreplaces.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want chatswitch; then node chatswitch.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Agent chat on a phone in landscape (with the notch insets) uses the width; portrait and desktop unchanged.
if want landscape; then node landscape.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want parked; then node parked.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The Agents filter box also searches Recently closed: matches, the empty state, the collapse kept, a status tab hides it.
if want parkfilter; then node parkfilter.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The Archived screen (#/archived): list, filter, Unarchive/Resume/Propose removal, the board footer and the links.
if want archived; then node archived.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Honest loading and empty states on a held or dead link (issue #136, slice 1): /api/ routed in the browser, the shared hub untouched.
if want offline; then node offline.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Saved state (issue #136, slice 4): the last lists kept in IndexedDB, shown at once and marked old; cleared on another viewer, a 401 or Forget; the caps; a broken IndexedDB.
if want saved; then node saved.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Opening with no network (issue #136, slice 5): sw.js keeps the app shell (network first); offline reload, a new release, /api/* never cached.
if want shell; then node shell.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want restart; then node restart.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want quietmark; then node quietmark.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# fixture_hub NAME OFFSET: its own fake herdr with the dev fixtures (blocked, working, marked rows; a list long enough to
# scroll) and its own hub on port+OFFSET, state in $tmp/state-NAME. Sets fxport.
fixture_hub() { # fixture_hub NAME PORT_OFFSET [FAKE_HERDR_FLAG...]
  "$tmp/fake-herdr" -sock "$tmp/$1.sock" -dir "$tmp/$1" -fixtures "${@:3}" >"$out/fake-herdr-$1.log" 2>&1 &
  for _ in $(seq 300); do [ -S "$tmp/$1.sock" ] && break; sleep 0.1; done
  fxport=$((port + $2))
  "$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/$1.sock" -addr "127.0.0.1:$fxport" -insecure-no-auth -test-mode -push=false \
    -state-dir "$tmp/state-$1" -host-name uitest >"$out/comebye-$1.log" 2>&1 &
  for _ in $(seq 300); do curl -sf "http://127.0.0.1:$fxport/api/agents" >/dev/null && break; sleep 0.1; done
}
# The press layer (#135): every tappable kind shows a pressed look under real touch input; a scroll is not a press.
if want press; then
  fixture_hub press 280
  COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-press" node press.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# The return mark (#135): back on a list from a row you opened, that row is marked for a moment, then clears.
if want returnmark; then
  fixture_hub retmark 281
  COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-retmark" node returnmark.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# Pull to refresh (#136 slice 6): real touch at 390 px on the list and the phone screens; the arm point, one refresh, the
# 500 ms spin, ⋮ › Refresh, the chat never pulls, offline says so and keeps the rows; 1280 px unchanged.
if want pullrefresh; then
  fixture_hub pullref 283
  node pullrefresh.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# Tap targets (#135): on a touch screen every tappable thing has a 44x44 hit box and none overlap; a mouse sees no change.
if want taptargets; then
  fixture_hub taptgt 282
  COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-taptgt" node taptargets.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# Field zoom: on a touch screen every text field is at least 16px at every text size (iOS zooms in under 16); a mouse sees no change.
if want fieldzoom; then
  fixture_hub fieldzm 287
  COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-fieldzm" node fieldzoom.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# View Transitions (#135): screen changes slide on a phone and fade on the desktop; none under reduced motion; a tap mid-way lands.
if want viewtrans; then
  fixture_hub viewtr 285
  node viewtrans.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# Vibrate (#135): a Settings choice, off by default, shown only on a touch screen with navigator.vibrate (Android);
# with it on, Send, an answer and a tab switch buzz.
if want vibrate; then
  fixture_hub vibrate 286
  node vibrate.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# Messages to a streamed agent carry an id, kept over a lost answer.
if want streamsend; then
  fixture_hub streamsend 296
  node streamsend.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# Keyed redraws (#139 slice 4): a poll patches the agent list, so a row stays the same element; focus, scroll and a press across a redraw hold.
if want keyed; then
  fixture_hub keyed 284
  node keyed.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# The plan focus (#151 slice 3): the Plan tab beside a planner's chat (only there), Submit from Decide, a Page update's
# reload, #/plan/<id> cold, and the full screen when the planner is gone. planfix.mjs writes the plans before the hub starts.
if want planfocus; then
  mkdir -p "$tmp/state-planfocus" && node planfix.mjs "$tmp/state-planfocus/ledger.json" uitest >/dev/null
  fixture_hub planfocus 288 -plan-agents
  COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-planfocus" node planfocus.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
# To-dos link back to the agent that proposed them: a live proposer, a gone one (its transcript), the hub's report decisions
# (one item and a set), a coordinator's item, the plan focus's Decide panel and the split review mode.
if want proposer; then
  mkdir -p "$tmp/state-proposer" && node planfix.mjs "$tmp/state-proposer/ledger.json" uitest >/dev/null
  node proposer.mjs seed "$tmp/state-proposer" uitest >/dev/null
  fixture_hub proposer 289
  COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-proposer" node proposer.mjs "http://127.0.0.1:$fxport" "$out" || rc=1
fi
if want seenidle; then node seenidle.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want notes; then node notes.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The hub's summaries on Status: the line on a card and the Last hour section (the API's answers are laid over).
if want summaries; then node summaries.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want refused; then node refused.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
if want versionbanner; then node versionbanner.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The Pages checks publish with the real CLI, so they need the binary and its state.
# The Page viewer, one journey (#139 slice 6): pagescript, pageback, pages (the sandbox and the screen), pagetheme.
if want pagesjourney; then PAGES_URL="$pages_url" COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node pagesjourney.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The page starters (comebye pages new): published by the real CLI, opened in the viewer under the real CSP.
if want starters; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node starters.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Answering a Page, one journey (#139 slice 6): comments (select, comment, send; what the viewer refuses from a hostile
# page), the Page staying put meanwhile, revision marks, and "Chat about this".
if want pagereplyjourney; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node pagereplyjourney.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The review card in To do: a kind "review" item about a Page (thumbnail, Looks good with Undo, Needs changes and its Fix item, keys).
if want reviewcard; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node reviewcard.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# An expanded To do item (and the split review mode) does not trap navigation: header, fleet menu, agent, Page link, Back.
if want todonav; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node todonav.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# "Open session" on a To do item: the agent in its detail view with the prompt focused, the item untouched; none, gone, set and split cases.
if want todoopen; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node todoopen.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# #/todo/<id>: opens one item (phone and desktop, cold and in-app), done/dropped read only, unknown id notice, set, split.
if want tododeeplink; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node tododeeplink.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Passkeys (issue #3, slice 1): Settings, register with Chrome's virtual authenticator (PRF on), rename, remove, the approval item in To do.
if want passkeys; then COMEBYE_STATE_DIR="$tmp/state" node passkeys.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# GPG unlock (issue #3, slice 3): the Set up and Unlock cards, with the real CLI and gpg in a throwaway GNUPGHOME and the virtual authenticator's PRF.
if want gpgunlock; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node gpgunlock.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# A chat helper in the app: the `chat` chip in Agents, the strip over its conversation, the review card's "Chat about this".
if want chatstrip; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node chatstrip.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# Page chat v2 (#164 slice 1): "Chat about this" opens the helper's chat with its Page beside it (half sheet on a phone); a new version reloads the frame.
if want pagechat; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state" node pagechat.mjs "http://127.0.0.1:$port" "$out" || rc=1 ; fi
# The chat may edit its Page (#164 slice 3): the "Let it edit" switch, a refused and a granted edit by the helper's CLI,
# "Page is now vN · Restore", the version menu's "by <chat> for you" and Restore of an older version.
# It needs a hub that starts agents (a real chat record holds the grant), so it has its own, with a launch root.
# -test-agents-ready: its throwaway HOME has no Claude sign-in, and a claude on the host's PATH would say so and refuse the chat.
if [ -z "${SCRIPTS:-}" ] || [[ " $SCRIPTS " == *" chatedit "* ]]; then
  "$tmp/fake-herdr" -sock "$tmp/ce.sock" -dir "$tmp/ce" -fixtures >"$out/fake-herdr-ce.log" 2>&1 &
  for _ in $(seq 300); do [ -S "$tmp/ce.sock" ] && break; sleep 0.1; done
  ceport=$((port + 410)); mkdir -p "$tmp/ce-root"
  "$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/ce.sock" -addr "127.0.0.1:$ceport" -insecure-no-auth -test-mode -push=false \
    -launch-root "$tmp/ce-root" -state-dir "$tmp/state-ce" -host-name uitest -test-agents-ready >"$out/comebye-ce.log" 2>&1 &
  for _ in $(seq 300); do curl -sf "http://127.0.0.1:$ceport/api/agents" >/dev/null && break; sleep 0.1; done
fi
if want chatedit; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-ce" node chatedit.mjs "http://127.0.0.1:$ceport" "$out" || rc=1 ; fi
# OpenClaw sessions as agents (docs/openclaw.md): a fake gateway (tools/devserver -openclaw-fake) and a hub of its own
# connected to it, so the shared fleet's agent count is untouched.
if [ -z "${SCRIPTS:-}" ] || [[ " $SCRIPTS " == *" openclaw "* ]]; then
  ocgw="$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')"
  "$tmp/fake-herdr" -openclaw-fake "127.0.0.1:$ocgw" -openclaw-token uitest-token >"$out/fake-openclaw.log" 2>&1 &
  for _ in $(seq 300); do curl -sf "http://127.0.0.1:$ocgw/control/state" >/dev/null && break; sleep 0.1; done
  mkdir -p "$tmp/state-oc" && (umask 077; printf uitest-token >"$tmp/state-oc/openclaw-token")
  printf '{"gateways":[{"name":"lab","url":"ws://127.0.0.1:%s","token_file":"%s"}]}\n' "$ocgw" "$tmp/state-oc/openclaw-token" >"$tmp/state-oc/openclaw.json"
  ocport=$((port + 420))
  "$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/h.sock" -addr "127.0.0.1:$ocport" -insecure-no-auth -test-mode -push=false \
    -state-dir "$tmp/state-oc" -host-name uitest >"$out/comebye-oc.log" 2>&1 &
  for _ in $(seq 300); do curl -sf "http://127.0.0.1:$ocport/api/agents" | grep -q '"lab-main"' && break; sleep 0.1; done
fi
if want openclaw; then node openclaw.mjs "http://127.0.0.1:$ocport" "$out" "http://127.0.0.1:$ocgw" || rc=1 ; fi
# What a streamed claude asks, and one the user takes over in a terminal (docs/agents.md "Claude over the stream"): a hub
# of its own whose claude and pi are the fake ones.
if [ -z "${SCRIPTS:-}" ] || [[ " $SCRIPTS " == *" streamasks "* || " $SCRIPTS " == *" takeover "* || " $SCRIPTS " == *" streampark "* || " $SCRIPTS " == *" streamcoord "* || " $SCRIPTS " == *" streampi "* ]]; then
  (cd "$app" && go build -o "$tmp/fake-claude" ./tools/smoke/fakeclaude && go build -o "$tmp/fake-pi" ./tools/smoke/fakepi)
  for w in 390 1280; do
    for d in "new$w" "take$w" "pi$w"; do
      git init -q "$tmp/sa-root/$d"
      git -C "$tmp/sa-root/$d" -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m initial
    done
    git -C "$tmp/sa-root/new$w" worktree add -q -b "park$w" "$tmp/sa-root/park$w" # parked and resumed: a worktree of its own
  done
  # The hook that gives a coordinator its digest (streamcoord), as a host has it.
  COMEBYE_STATE_DIR="$tmp/state-sa" "$tmp/comebye" coordinator install-hook >/dev/null
  saport=$((port + 430))
  COMEBYE_CLAUDE_BIN="$tmp/fake-claude" COMEBYE_PI_BIN="$tmp/fake-pi" "$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/h.sock" -addr "127.0.0.1:$saport" -insecure-no-auth -test-mode -push=false \
    -launch-root "$tmp/sa-root" -state-dir "$tmp/state-sa" -host-name uitest -test-agents-ready >"$out/comebye-sa.log" 2>&1 &
  for _ in $(seq 300); do curl -sf "http://127.0.0.1:$saport/api/agents" >/dev/null && break; sleep 0.1; done
fi
if want streamasks; then node streamasks.mjs "http://127.0.0.1:$saport" "$out" "$tmp/sa-root" || rc=1 ; fi
if want takeover; then node takeover.mjs "http://127.0.0.1:$saport" "$out" "$tmp/sa-root" "$tmp/comebye" "$tmp/state-sa" || rc=1 ; fi
if want streampark; then node streampark.mjs "http://127.0.0.1:$saport" "$out" "$tmp/sa-root" || rc=1 ; fi
if want streampi; then node streampi.mjs "http://127.0.0.1:$saport" "$out" "$tmp/sa-root" "$tmp/comebye" "$tmp/state-sa" || rc=1 ; fi
if want streamcoord; then node streamcoord.mjs "http://127.0.0.1:$saport" "$out" || rc=1 ; fi
# A release item closes itself once the fleet runs its version: a second build with a version stamped in, its own state.
if want releaseauto; then
  (cd "$app" && go build -ldflags "-X main.version=v100.0.0" -o "$tmp/comebye-stamped" .)
  COMEBYE_STAMPED_BIN="$tmp/comebye-stamped" FAKE_SOCK="$tmp/h.sock" AUTO_PORT=$((port + 400)) node releaseauto.mjs "$out" || rc=1
fi
# herdr calls a busy agent blocked: its own fake herdr and hub, so the shared fleet's agent count is untouched.
"$tmp/fake-herdr" -sock "$tmp/fb.sock" -dir "$tmp/fb" -false-blocked >"$out/fake-herdr-fb.log" 2>&1 &
for _ in $(seq 300); do [ -S "$tmp/fb.sock" ] && break; sleep 0.1; done
fport=$((port + 200))
"$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/fb.sock" -addr "127.0.0.1:$fport" -insecure-no-auth -test-mode -push=false \
  -state-dir "$tmp/state-fb" -host-name uitest >"$out/comebye-fb.log" 2>&1 &
for _ in $(seq 300); do curl -sf "http://127.0.0.1:$fport/api/agents" >/dev/null && break; sleep 0.1; done
if want falseblocked; then node falseblocked.mjs "http://127.0.0.1:$fport" "$out" || rc=1 ; fi
# The context usage chip in the agent view: agents whose sessions carry usage, on their own fake herdr and hub (Pi's window comes from a fixture config).
mkdir -p "$tmp/ctxhome/.pi/agent"
echo '{"providers":{"fixture":{"models":[{"id":"m1","contextWindow":128000}]}}}' >"$tmp/ctxhome/.pi/agent/models.json"
"$tmp/fake-herdr" -sock "$tmp/cx.sock" -dir "$tmp/cx" -context >"$out/fake-herdr-cx.log" 2>&1 &
for _ in $(seq 300); do [ -S "$tmp/cx.sock" ] && break; sleep 0.1; done
cxport=$((port + 270))
COMEBYE_CTX_CONFIG_HOME="$tmp/ctxhome" "$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/cx.sock" -addr "127.0.0.1:$cxport" -insecure-no-auth -test-mode -push=false \
  -state-dir "$tmp/state-cx" -host-name uitest >"$out/comebye-cx.log" 2>&1 &
for _ in $(seq 300); do curl -sf "http://127.0.0.1:$cxport/api/agents" >/dev/null && break; sleep 0.1; done
if want ctxchip; then node ctxchip.mjs "http://127.0.0.1:$cxport" "$out" || rc=1 ; fi
if want modelchip; then node modelchip.mjs "http://127.0.0.1:$cxport" "$out" || rc=1 ; fi
# The model field in a host's settings: its own list (not a datalist), the whole catalog on opening, a warning for a model
# the host no longer lists (settings and catalog mocked, so any hub does).
if want modelpicker; then node modelpicker.mjs "http://127.0.0.1:$cxport" "$out" || rc=1 ; fi
# The slim agent header below 1100px (back, status dot with the context ring, name, side panel, menu) on the same hub.
if want slimheader; then node slimheader.mjs "http://127.0.0.1:$cxport" "$out" || rc=1 ; fi
# Claude's auto-mode prompt with the "will automatically block" countdown: its own fake herdr and hub.
"$tmp/fake-herdr" -sock "$tmp/ab.sock" -dir "$tmp/ab" -autoblock >"$out/fake-herdr-ab.log" 2>&1 &
for _ in $(seq 300); do [ -S "$tmp/ab.sock" ] && break; sleep 0.1; done
abport=$((port + 250))
"$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/ab.sock" -addr "127.0.0.1:$abport" -insecure-no-auth -test-mode -push=false \
  -state-dir "$tmp/state-ab" -host-name uitest >"$out/comebye-ab.log" 2>&1 &
for _ in $(seq 300); do curl -sf "http://127.0.0.1:$abport/api/agents" >/dev/null && break; sleep 0.1; done
if want autoblock; then node autoblock.mjs "http://127.0.0.1:$abport" "$out" || rc=1 ; fi
# Answering that kind of to-do from the To do panel: a hub that files the item after 2 s, on its own fake herdr.
"$tmp/fake-herdr" -sock "$tmp/ta.sock" -dir "$tmp/ta" -autoblock >"$out/fake-herdr-ta.log" 2>&1 &
for _ in $(seq 300); do [ -S "$tmp/ta.sock" ] && break; sleep 0.1; done
taport=$((port + 260))
"$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/ta.sock" -addr "127.0.0.1:$taport" -insecure-no-auth -test-mode -push=false -auto-todo-blocked-after 2s \
  -state-dir "$tmp/state-ta" -host-name uitest >"$out/comebye-ta.log" 2>&1 &
for _ in $(seq 300); do curl -sf "http://127.0.0.1:$taport/api/agents" >/dev/null && break; sleep 0.1; done
if want todoanswer; then COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-ta" node todoanswer.mjs "http://127.0.0.1:$taport" "$out" || rc=1 ; fi
# The Doc and Diff side panels: an agent in a real git worktree (a temp HOME, under a dot-directory), declaring its document
# with the real CLI; its own fake herdr and hub so the shared fleet's agent count is untouched.
pdir="$tmp/phome"; mkdir -p "$pdir"
"$tmp/fake-herdr" -sock "$tmp/fp.sock" -dir "$tmp/fp" -panel-dir "$pdir/.worktrees/proj/feat" >"$out/fake-herdr-panel.log" 2>&1 &
for _ in $(seq 300); do [ -S "$tmp/fp.sock" ] && break; sleep 0.1; done
pport=$((port + 350))
HOME="$pdir" "$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/fp.sock" -addr "127.0.0.1:$pport" -insecure-no-auth -test-mode -push=false \
  -state-dir "$tmp/state-panel" -host-name uitest >"$out/comebye-panel.log" 2>&1 &
for _ in $(seq 300); do curl -sf "http://127.0.0.1:$pport/api/agents" >/dev/null && break; sleep 0.1; done
# The side panel, one journey (#139 slice 6) on that hub: Status as its third tab (statussplit), the agent's Pages as its
# fourth (pagessplit: the match, a Page in the panel, live, back, full screen, empty), and the Doc and Diff tabs (sidepanel).
if want paneljourney; then PANEL_HOME="$pdir" COMEBYE_BIN="$tmp/comebye" COMEBYE_STATE_DIR="$tmp/state-panel" node paneljourney.mjs "http://127.0.0.1:$pport" "$out" || rc=1 ; fi
# Passkey gates on peers and removals (#3 slice 5d): a hub that gates them, on its own fake herdr and state.
"$tmp/fake-herdr" -sock "$tmp/gt.sock" -dir "$tmp/gt" -fixtures >"$out/fake-herdr-gt.log" 2>&1 &
for _ in $(seq 300); do [ -S "$tmp/gt.sock" ] && break; sleep 0.1; done
gtport=$((port + 380))
COMEBYE_TEST_INSECURE_PEERS=1 "$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/gt.sock" -addr "127.0.0.1:$gtport" -insecure-no-auth -test-mode -push=false \
  -hub-mode -launch-root "$tmp" -passkey-gate peer-add,peer-remove,remove -state-dir "$tmp/state-gt" -host-name uitest >"$out/comebye-gt.log" 2>&1 &
for _ in $(seq 300); do curl -sf "http://127.0.0.1:$gtport/api/agents" >/dev/null && break; sleep 0.1; done
if want passkeygate; then COMEBYE_BIN="$tmp/comebye" node passkeygate.mjs "http://127.0.0.1:$gtport" "$out" || rc=1 ; fi
# The push approval card (#3 slice 5c): a hub that gates pushes, whose launch root holds a pushable worktree (pushfix.mjs)
# and its handoff; the test plays the worker's `comebye push request` and pushes to a file:// remote. It runs both schemes
# itself (CI's rest suite is dark only), so the light pass leaves it out.
"$tmp/fake-herdr" -sock "$tmp/pc.sock" -dir "$tmp/pc" >"$out/fake-herdr-pc.log" 2>&1 &
for _ in $(seq 300); do [ -S "$tmp/pc.sock" ] && break; sleep 0.1; done
pcport=$((port + 390)); mkdir -p "$tmp/state-pc"
node pushfix.mjs "$tmp/pushfix" "$tmp/state-pc/ledger.json" uitest >/dev/null
"$tmp/comebye" serve -throwaway "$tmp" -sock "$tmp/pc.sock" -addr "127.0.0.1:$pcport" -insecure-no-auth -test-mode -push=false \
  -launch-root "$tmp/pushfix" -passkey-gate push -state-dir "$tmp/state-pc" -host-name uitest >"$out/comebye-pc.log" 2>&1 &
for _ in $(seq 300); do curl -sf "http://127.0.0.1:$pcport/api/agents" >/dev/null && break; sleep 0.1; done
if [ "$SCHEME" != light ] && want pushcard; then PUSH_DIR="$tmp/pushfix" PUSH_HOST=uitest node pushcard.mjs "http://127.0.0.1:$pcport" "$out" || rc=1 ; fi
# The Peers screen and the host defaults: real servers (a hub, a peer, a peer that is down) on the same fake herdr.
if want peers; then FAKE_SOCK="$tmp/h.sock" COMEBYE_BIN="$tmp/comebye" node peers.mjs "$out" || rc=1 ; fi
# Test runs on a test VM (#138): a hub and a peer playing the VM, with run records in its state dir.
if want testruns; then FAKE_SOCK="$tmp/h.sock" COMEBYE_BIN="$tmp/comebye" node testruns.mjs "$out" || rc=1 ; fi
# Signing an agent in from a peer's page: a hub, a peer and the fake claude (never a real sign-in).
if want signin; then FAKE_SOCK="$tmp/h.sock" COMEBYE_BIN="$tmp/comebye" node signin.mjs "$out" || rc=1 ; fi
# Signing an agent back in from its chat (/login): the link on the answer card, the code typed into the pane.
if want signincode; then FAKE_HERDR="$tmp/fake-herdr" COMEBYE_BIN="$tmp/comebye" node signincode.mjs "$out" || rc=1 ; fi
# The rolling rollout end to end: a simulated hub and three simulated peers, the hub killed and restarted mid-rollout.
if want rolloutlive; then FAKE_SOCK="$tmp/h.sock" COMEBYE_BIN="$tmp/comebye" node rolloutlive.mjs "$out" || rc=1 ; fi
if want changed; then FAKE_SOCK="$tmp/h.sock" COMEBYE_BIN="$tmp/comebye" node changed.mjs "$out" || rc=1 ; fi
# Adding hosts and waking stopped workers, one journey (#139 slice 6), each part with its own hub, peers and a stand-in
# for the worker tool: a default provisioner and the Add host wizard with its live spot price (provision); hosts built from the app, their spend
# and Destroy… (provhosts); the same for a KubeVirt worker (provkubevirt); Start on a stopped worker with the tool's
# progress (wake); one provisioner with two worker configs (multiconfig); the Start banner and a send that starts the
# host (wakeuse); the launch picker and the rollout confirm on a stopped worker (wakepolish); the provisioner shown inside
# the hub's entry (provfold).
if want fleetjourney; then FAKE_SOCK="$tmp/h.sock" COMEBYE_BIN="$tmp/comebye" node fleetjourney.mjs "$out" || rc=1 ; fi
# The Usage screen: a hub and a peer, each with fixture session files (counts only), a ledger, and a coordinator.
if want usage; then FAKE_HERDR="$tmp/fake-herdr" COMEBYE_BIN="$tmp/comebye" node usage.mjs "$out" || rc=1 ; fi
# (The "GPG is locked" item staying open over minutes is Go tests with an injected clock: internal/gpgunlock/trigger_test.go,
# internal/server/approvals_keep_test.go, internal/cli/gpg_test.go. The Unlock card itself is gpgunlock.mjs.)
note_script ""
exit $rc
