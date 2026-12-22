#!/usr/bin/env bash
# Parking obeys the hold set (issue #154, U5) against a throwaway hub, and the session decider that
# acts for parking (internal/server/decide.go). A fake herdr (tools/devserver) runs seven idle pi agents,
# each in a clean worktree of a throwaway repository, and the hub runs with -park-mode auto and
# -test-park-after 3s, so an agent idle that long is a candidate (the park monitor ticks every minute):
#   pi-a  kept by the user (a Keep on its handoff)
#   pi-b  a hub loop runs it
#   pi-c  a to-do waits on it, for good
#   pi-d  a prompt is queued for it (seeded, held for the user to release: an idle agent would take it at once)
#   pi-e, pi-f, pi-g  a to-do waits on each, dropped one at a time below: then nothing holds that agent
# None is suggested for parking or parked. Then, one at a time, the coordinator drops the to-do of pi-e, pi-f and
# pi-g, and the hub parks that agent (why: auto) and none of the others: first with the default decider,
# then with `session_decider: old` put in while the hub runs (no restart), then back to the default. The
# held four are never parked. The CLI talks to the throwaway hub alone.
#
#   tools/uitest/parkholds.sh      (needs go, git, python3, jq; about ten minutes: the monitor ticks once a minute)
set -Eeuo pipefail
[ -n "${COMEBYE_CAPPED:-}" ] || exec "$(dirname "${BASH_SOURCE[0]}")/../ci/capped.sh" "${BASH_SOURCE[0]}" "$@"
. "$(dirname "${BASH_SOURCE[0]}")/../throwaway.sh"
throwaway_guard "$@"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
d="$(mktemp -d -t comebye-parkholds.XXXXXX)"
pids=()
cleanup() { for p in "${pids[@]:-}"; do [ -n "$p" ] && kill "$p" 2>/dev/null || true; done; sleep 0.3; rm -rf "$d"; }
trap cleanup EXIT
(cd "$root" && go build -o "$d/fake-herdr" ./tools/devserver && go build -o "$d/comebye" .)
throwaway_env "$d"
mkdir -p "$d/bin"; printf '#!/bin/sh\necho "[]"\n' >"$d/bin/gh"; chmod +x "$d/bin/gh"
export PATH="$d/bin:$PATH"
fail() { echo "FAIL: $*" >&2; exit 1; }

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
git init -q --bare -b main "$d/origin.git"
git clone -q "$d/origin.git" "$d/proj" 2>/dev/null
git -C "$d/proj" checkout -q -b main 2>/dev/null || true
echo base >"$d/proj/README"; git -C "$d/proj" add .; git -C "$d/proj" commit -q -m base; git -C "$d/proj" push -q origin main
wt="$d/worktrees/proj"; mkdir -p "$wt"
for w in a b c d e f g; do git -C "$d/proj" worktree add -q -b "feat/$w" "$wt/$w" main; done

state="$d/state"; mkdir -p "$state"
python3 - "$d" "$state" "${SESSION_DECIDER:-}" <<'PY'
import json, sys, datetime
d, state, decider = sys.argv[1:]
now = datetime.datetime.now(datetime.timezone.utc)
ago = lambda m: (now - datetime.timedelta(minutes=m)).isoformat()
def entry(i, w, name, **extra):
    e = {"id": "h%011d" % (i + 1), "host": "devbox", "repo": d + "/proj", "repo_name": "proj", "branch": "feat/" + w, "base": "main",
         "kind": "pi", "agent_name": name, "agent_id": "devbox/fx%d:p1" % (20 + i), "pane_id": "fx%d:p1" % (20 + i), "workspace_id": "fx%d" % (20 + i),
         "worktree": d + "/worktrees/proj/" + w, "brief": "fixture", "status": "running", "saw_working": True, "created_at": ago(60)}
    e.update(extra)
    return e
entries = [entry(0, "a", "pi-a", kept={"by": "the user", "at": ago(30)}),
           entry(1, "b", "pi-b", loop="watch the PRs", loop_every_minutes=60)]
json.dump({"version": 1, "entries": entries, "marks": []}, open(state + "/ledger.json", "w"))
# A prompt queued for pi-d that stays queued (held for the user to release, as after a scope change): a
# prompt for an idle agent would be delivered within seconds.
json.dump({"version": 1, "items": [{"id": "qfixture01", "agent_id": "devbox/fx23:p1", "name": "pi-d", "text": "run the tests when you are back",
           "from": "the user", "at": ago(5), "state": "pending", "scope_held": "held for the user to release", "scope_held_at": ago(5)}]}, open(state + "/queue.json", "w"))
json.dump({"rev": 1, "sweep_loop": {"enabled": False, "every_minutes": 15}, **({"session_decider": decider} if decider else {})}, open(state + "/settings.json", "w"))
PY

port="$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')"
url="http://127.0.0.1:$port"
export COMEBYE_SCRATCH_DIR="$d/scratch"; mkdir -p "$COMEBYE_SCRATCH_DIR"
setsid "$d/fake-herdr" -sock "$d/h.sock" -dir "$d/tx" -pi-dir "$wt/a,$wt/b,$wt/c,$wt/d,$wt/e,$wt/f,$wt/g" >"$d/herdr.log" 2>&1 & pids+=("$!")
for _ in $(seq 100); do [ -S "$d/h.sock" ] && break; sleep 0.1; done
COMEBYE_TEST_INSECURE_PEERS=1 setsid "$d/comebye" serve -throwaway "$d" -sock "$d/h.sock" -addr "127.0.0.1:$port" -insecure-no-auth -test-mode -hub-mode -test-park-after 3s -park-mode auto -push=false \
  -state-dir "$state" -host-name devbox -auto-remove=false -launch-root "$d" -worktree-root "$d/worktrees" >"$d/comebye.log" 2>&1 & pids+=("$!")
for _ in $(seq 100); do curl -sf "$url/api/agents" >/dev/null && break; sleep 0.1; done
for _ in $(seq 50); do [ -s "$state/agent-token" ] && break; sleep 0.1; done
trap 'rc=$?; [ $rc = 0 ] || { echo "--- hub log"; tail -60 "$d/comebye.log"; echo "--- the agents"; curl -sf "$url/api/agents" | jq -c ".. | objects | select(.name? != null and (.name | startswith(\"pi-\"))) | {name, status, status_since, park_hint, wt: .worktree.is_linked}" 2>/dev/null | head -8; }; cleanup' EXIT
cb() { env -u HERDR_PANE_ID COMEBYE_LOGIN=me@example.com COMEBYE_URL="$url" COMEBYE_STATE_DIR="$state" "$d/comebye" "$@"; }
agent_id() { curl -sf "$url/api/agents" | jq -r --arg n "$1" '[.. | objects | select(.name? == $n) | .id][0]'; }
has_pane() { curl -sf "$url/api/agents" | jq -e --arg n "$1" '[.. | objects | select(.name? == $n)] | length > 0' >/dev/null; }
for _ in $(seq 50); do has_pane pi-g && break; sleep 0.2; done

# The fake agent alpha is recorded as a coordinator: a coordinator may file a to-do that waits on another agent.
curl -sf -X POST "$url/api/roles" -H 'Content-Type: application/json' -d '{"agent_id":"devbox/fx1:p1","role":"coordinator"}' >/dev/null \
  || fail "the hub refused to record the coordinator (403 agent_origin when a held agent runs this script: run it from a plain shell or in CI)"
cbc() { COMEBYE_URL="$url" COMEBYE_STATE_DIR="$state" HERDR_PANE_ID=fx1:p1 "$d/comebye" "$@"; }
# A to-do waiting on pi-c (the prompt for pi-d is in the seeded queue).
declare -A todo_of
for n in c e f g; do
  out="$(cbc todo add "Which database should $n use?" --option "sqlite" --option "postgres" --waiting "$(agent_id "pi-$n")" --json)" || fail "todo add for pi-$n"
  todo_of[$n]="$(jq -r '.id // .todo.id' <<<"$out")"; [ -n "${todo_of[$n]}" ] && [ "${todo_of[$n]}" != null ] || fail "no to-do id for pi-$n: $out"
done
curl -sf "$url/api/queue?agent=$(agent_id pi-d)" | jq -e '[.. | objects | select(.state? == "pending")] | length == 1' >/dev/null || fail "no prompt queued for pi-d"

parked_names() { cb parked --json --fields id,name,why --limit 0 | jq -r '.items[] | .name' | sort | tr '\n' ' '; }
hinted() { curl -sf "$url/api/agents" | jq -r '[.. | objects | select(has("park_hint")) | .name] | sort | join(" ")'; }
decider() { curl -sf -X PUT "$url/api/settings" -H 'Content-Type: application/json' -d "{\"sweep_loop\":{\"enabled\":false,\"every_minutes\":15},\"session_decider\":\"$1\"}" >/dev/null || fail "PUT session_decider $1"; echo "== session_decider: $(curl -sf "$url/api/settings" | jq -r '.settings.session_decider // "shadow (default)"')"; }

# The hold set at work before anything is dropped: nobody is suggested, nobody parked.
sleep 140
[ -z "$(hinted)" ] || fail "an agent with a hold is suggested: [$(hinted)]"
[ -z "$(parked_names)" ] || fail "an agent with a hold was parked: [$(parked_names)]"
echo "ok: seven idle agents, all held: none suggested, none parked"

# release NAME LETTER: the user drops its to-do; then the hub parks that agent within four minutes, and
# the agents still held, and every held one before, stay as they are (a further tick passes first).
release() { # release N WANT_PARKED...
  local n="$1"; shift
  cbc todo drop "${todo_of[$n]}" >/dev/null || fail "todo drop for pi-$n"
  for _ in $(seq 120); do cb parked --json --fields name --limit 0 | jq -e --arg n "pi-$n" '[.items[].name] | index($n)' >/dev/null && break; sleep 2; done
  cb parked --json --fields name,why --limit 0 | jq -e --arg n "pi-$n" '[.items[] | select(.name==$n and .why=="auto")] | length == 1' >/dev/null || fail "pi-$n was not parked automatically: $(cb parked --json --fields name,why --limit 0)"
  sleep 70
  local want got; want="$(printf '%s\n' "$@" | sort | tr '\n' ' ')"; got="$(parked_names)"
  [ "$got" = "$want" ] || fail "parked: [$got], want [$want]"
  local h; h="$(hinted)"
  case " $h " in *" pi-a "*|*" pi-b "*|*" pi-c "*|*" pi-d "*) fail "a held agent has a 'can park' hint: [$h]";; esac
  echo "ok: pi-$n parked (auto); parked now: [$got]; hinted: [$h]"
}
diffs() {
  local js; js="$(cb log --kind decision-diff --since 1d --limit 0 --full --json)" || fail "comebye log"
  echo "--- comebye log --kind decision-diff"; cb log --kind decision-diff --since 1d --limit 0 --full
  if grep -q 'unexplained' <<<"$js"; then fail "a decision difference that is not on the written list"; fi
}

echo "== phase 1: the default decider"
release e pi-e
echo "== phase 2: session_decider old, put in while the hub runs"
decider old
release f pi-e pi-f
echo "== phase 3: back to the default"
decider shadow
release g pi-e pi-f pi-g
diffs
echo "--- comebye shadow"; cb shadow || fail "comebye shadow"
echo "OK: a Keep, a loop, a waiting to-do and a queued prompt held their agents under both deciders; an agent whose hold was dropped was parked by the hub each time"
