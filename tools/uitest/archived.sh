#!/usr/bin/env bash
# The archived state (internal/server/archived.go, issue #86 slice 5) against a throwaway hub: a
# fake herdr (tools/devserver, four idle pi agents with session files, no real session), a
# throwaway bare git "origin" in a temp dir (never a real remote), and a seeded ledger of four
# finished workers, all idle for days:
#   pi-a  feat/unmerged  one commit pushed, not merged
#   pi-b  poc/demo       one local commit (a delivered kind)
#   pi-c  feat/dirty     an uncommitted file
#   pi-d  feat/rust      Rust-shaped: Cargo.toml, an ignored target/ holding 50 MB, untracked notes
# The hub runs with -test-mode -test-archive-after 3s, so its loop ticks every second and archives
# after 3 s. Then, through the CLI binary only: all four are archived; their worktree source and
# branches are still there; target/ is gone and `comebye archived --json` reports about 50 MB
# freed; their fake panes are closed, with park records. A coordinator restores pi-a and is refused
# `restore pi-b --resume` (resuming is the user's alone); the user resumes pi-a's parked pane and
# runs `restore pi-b --resume`. At the end the work of two archived
# sessions lands: the clean-up removes them and the user brings both back, one with Undo and one from
# Recently closed. The CLI talks to the throwaway hub alone (COMEBYE_URL and its state dir).
#
# The session decider acts for archiving (internal/server/decide.go): by default it decides, and
# SESSION_DECIDER=old starts the hub with the old rules in charge. Either way, at the end the setting is
# flipped to the other value while the hub runs, the loop is switched on again, and the two restored
# sessions are archived again by the other decider (their restore moved them, so they are due in 3 s).
#
#   tools/uitest/archived.sh      (needs go, git, python3, jq)
#   SESSION_DECIDER=old tools/uitest/archived.sh
set -Eeuo pipefail
[ -n "${COMEBYE_CAPPED:-}" ] || exec "$(dirname "${BASH_SOURCE[0]}")/../ci/capped.sh" "${BASH_SOURCE[0]}" "$@"
# Never from a real agent's environment: the throwaway hubs and their agents must not reach the real hub (tools/throwaway.sh).
. "$(dirname "${BASH_SOURCE[0]}")/../throwaway.sh"
throwaway_guard "$@"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
d="$(mktemp -d -t comebye-archived.XXXXXX)"
pids=()
. "$here/../stopwait.sh"
cleanup() { stop_and_wait "${pids[@]:-}" || true; rm -rf "$d"; }
trap cleanup EXIT
(cd "$root" && go build -o "$d/fake-herdr" ./tools/devserver && go build -o "$d/comebye" .)
throwaway_env "$d" # HOME=$d/home, nothing inherited from the real environment
mkdir -p "$d/bin"; printf '#!/bin/sh\necho "[]"\n' >"$d/bin/gh"; chmod +x "$d/bin/gh"
export PATH="$d/bin:$PATH"
fail() { echo "FAIL: $*" >&2; exit 1; }

# --- git fixtures ---
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
git init -q --bare -b main "$d/origin.git"
git clone -q "$d/origin.git" "$d/proj" 2>/dev/null
git -C "$d/proj" checkout -q -b main 2>/dev/null || true
printf 'target/\nnode_modules/\n.env\n' >"$d/proj/.gitignore"; echo base >"$d/proj/README"
git -C "$d/proj" add .; git -C "$d/proj" commit -q -m base; git -C "$d/proj" push -q origin main
wt="$d/worktrees/proj"; mkdir -p "$wt"
add() { git -C "$d/proj" worktree add -q -b "$2" "$wt/$1" main; }
add a feat/unmerged; echo a >"$wt/a/a.txt"; git -C "$wt/a" add .; git -C "$wt/a" commit -q -m a; git -C "$wt/a" push -q origin feat/unmerged
add b poc/demo;      echo b >"$wt/b/b.txt"; git -C "$wt/b" add .; git -C "$wt/b" commit -q -m b
add c feat/dirty;    echo wip >"$wt/c/wip.txt"
add d feat/rust;     printf '[package]\nname = "r"\n' >"$wt/d/Cargo.toml"; git -C "$wt/d" add .; git -C "$wt/d" commit -q -m rust
mkdir -p "$wt/d/target/debug"; head -c 52428800 /dev/zero >"$wt/d/target/debug/big.rlib"
printf 'Signature: 8a477f597d28d172789f06886806bc55\n' >"$wt/d/target/CACHEDIR.TAG"
echo notes >"$wt/d/notes.md"; echo SECRET=1 >"$wt/d/.env"
git -C "$d/proj" fetch -q origin

# --- the seeded ledger ---
state="$d/state"; mkdir -p "$state"
python3 - "$d" "$state" "${SESSION_DECIDER:-}" <<'PY'
import json, sys, datetime
d, state, decider = sys.argv[1:]
now = datetime.datetime.now(datetime.timezone.utc)
ago = lambda days: (now - datetime.timedelta(days=days)).isoformat()
rows = [("a", "feat/unmerged", "pi-a"), ("b", "poc/demo", "pi-b"), ("c", "feat/dirty", "pi-c"), ("d", "feat/rust", "pi-d")]
entries = [{"id": "h%011d" % (i + 1), "host": "devbox", "repo": d + "/proj", "repo_name": "proj", "branch": b, "base": "main",
            "kind": "pi", "agent_name": n, "agent_id": "devbox/fx%d:p1" % (20 + i), "pane_id": "fx%d:p1" % (20 + i), "workspace_id": "fx%d" % (20 + i),
            "worktree": d + "/worktrees/proj/" + w, "brief": "fixture", "status": "finished",
            "created_at": ago(12), "finished_at": ago(9), "final_report": "Done: " + n, "report_source": "explicit"}
           for i, (w, b, n) in enumerate(rows)]
json.dump({"version": 1, "entries": entries, "marks": []}, open(state + "/ledger.json", "w"))
json.dump({"rev": 1, "sweep_loop": {"enabled": True, "every_minutes": 15}, **({"session_decider": decider} if decider else {})}, open(state + "/settings.json", "w"))
PY

# The session decision (internal/server/shadow.go, decide.go): list where the new decider and the old
# rules differed, and fail on a difference that is not on the written list.
decision_diffs() { # decision_diffs URL STATE_DIR
  local js
  js="$(COMEBYE_URL="$1" COMEBYE_STATE_DIR="$2" "$d/comebye" log --kind decision-diff --since 1d --limit 0 --full --json)" || { echo "FAIL: comebye log"; return 1; }
  echo "--- comebye log --kind decision-diff"
  COMEBYE_URL="$1" COMEBYE_STATE_DIR="$2" "$d/comebye" log --kind decision-diff --since 1d --limit 0 --full
  if grep -q 'unexplained' <<<"$js"; then echo "FAIL: a decision difference that is not on the written list"; return 1; fi
  echo "ok: no unexplained decision difference"
}

# --- the hub, on a fake herdr ---
port="$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')"
export COMEBYE_SCRATCH_DIR="$d/scratch"; mkdir -p "$COMEBYE_SCRATCH_DIR"
setsid "$d/fake-herdr" -sock "$d/h.sock" -dir "$d/tx" -pi-dir "$wt/a,$wt/b,$wt/c,$wt/d" >"$d/herdr.log" 2>&1 & pids+=("$!")
for _ in $(seq 100); do [ -S "$d/h.sock" ] && break; sleep 0.1; done
COMEBYE_DEV_WEB_DIR="$root/web" setsid "$d/comebye" serve -throwaway "$d" -sock "$d/h.sock" -addr "127.0.0.1:$port" -insecure-no-auth -test-mode -test-archive-after 3s -push=false \
  -state-dir "$state" -host-name devbox -auto-remove=false -park-mode off -launch-root "$d" -worktree-root "$d/worktrees" >"$d/comebye.log" 2>&1 & pids+=("$!")
for _ in $(seq 100); do curl -sf "http://127.0.0.1:$port/api/agents" >/dev/null && break; sleep 0.1; done

# The CLI, pointed at the throwaway hub only (its own state dir and token), as the fake agent alpha,
# recorded as a coordinator: archiving and restoring are the user's or a coordinator's.
for _ in $(seq 50); do [ -s "$state/agent-token" ] && break; sleep 0.1; done
curl -sf -X POST "http://127.0.0.1:$port/api/roles" -H 'Content-Type: application/json' -d '{"agent_id":"devbox/fx1:p1","role":"coordinator"}' >/dev/null \
  || fail "the hub refused to record the coordinator (403 agent_origin when a held agent runs this script: run it from a plain shell or in CI)"
cb() { COMEBYE_URL="http://127.0.0.1:$port" COMEBYE_STATE_DIR="$state" HERDR_PANE_ID=fx1:p1 "$d/comebye" "$@"; }

trap 'rc=$?; [ $rc = 0 ] || { echo "--- hub log"; tail -40 "$d/comebye.log"; }; cleanup' EXIT
for _ in $(seq 60); do
  n="$(cb archived --json | jq '.total')"; [ "$n" = 4 ] && break; sleep 1
done
cb archived --json --fields all --full --limit 0 >"$d/archived.json"
[ "$(jq '.total' "$d/archived.json")" = 4 ] || { cat "$d/archived.json"; fail "want 4 archived"; }
echo "--- comebye archived"; cb archived
echo "--- comebye ledger --archived"; cb ledger --archived

# The source and the branches are all there; only target/ went.
for f in a/a.txt b/b.txt c/wip.txt d/Cargo.toml d/notes.md d/.env; do [ -e "$wt/$f" ] || fail "$f was removed"; done
[ ! -e "$wt/d/target" ] || fail "target/ is still there"
for b in feat/unmerged poc/demo feat/dirty feat/rust; do git -C "$d/proj" rev-parse -q --verify "refs/heads/$b" >/dev/null || fail "branch $b went"; done
git -C "$d/proj" ls-remote --exit-code origin feat/unmerged >/dev/null || fail "origin/feat/unmerged went"
freed="$(jq '[.items[] | select(.name=="pi-d") | .archive.build_freed][0]' "$d/archived.json")"
[ "$freed" -ge 52428800 ] && [ "$freed" -lt 53000000 ] || fail "pi-d freed $freed bytes, want about 50 MB"
total="$(jq '.build_freed' "$d/archived.json")"; echo "build output freed: $total bytes (pi-d: $freed)"
# Their panes are closed, each with a park record.
parks="$(jq -r '[.items[].archive.park_id | select(. != null and . != "")] | length' "$d/archived.json")"
[ "$parks" = 4 ] || fail "want 4 park ids, got $parks"
live="$(curl -sf "http://127.0.0.1:$port/api/agents" | jq -r '[.. | objects | select(has("name")) | .name | select(startswith("pi-"))] | unique | join(",")')"
[ -z "$live" ] || fail "panes still open: $live"
cb parked --json --fields id,why --limit 0 | jq -e '[.items[] | select(.why=="archive")] | length == 4' >/dev/null || { cb parked --json --fields id,why --limit 0; fail "want 4 park records with why=archive"; }
# The board counts them and lists none of them.
board="$(curl -sf "http://127.0.0.1:$port/api/board")"
[ "$(jq '.loose.archived' <<<"$board")" = 4 ] || fail "board loose.archived = $(jq '.loose' <<<"$board")"
jq -e '[.lanes[] | select(.key != "hub_did") | .items[] | select(.type=="handoff")] | length == 0' <<<"$board" >/dev/null || fail "an archived entry is in a lane"
echo "--- hub did"; jq -r '.lanes[] | select(.key=="hub_did") | .items[] | .title' <<<"$board" | head -8

# From here the loop archives nothing more: 3 s after its restore a session would be due again.
curl -sf -X PUT "http://127.0.0.1:$port/api/settings" -H 'Content-Type: application/json' \
  -d '{"sweep_loop":{"enabled":false,"every_minutes":15}}' >/dev/null || fail "PUT /api/settings"
# The same CLI as the user, from their own terminal: a login and no pane (the hub is -insecure-no-auth).
cb_user() { env -u HERDR_PANE_ID COMEBYE_LOGIN=me@example.com COMEBYE_URL="http://127.0.0.1:$port" COMEBYE_STATE_DIR="$state" "$d/comebye" "$@"; }
status_of() { cb ledger --json --limit 0 | jq -r --arg n "$1" '.items[] | select(.agent_name==$n) | .status'; }
has_pane() { curl -sf "http://127.0.0.1:$port/api/agents" | jq -e --arg n "$1" '[.. | objects | select(.name? == $n)] | length > 0' >/dev/null; }
wait_pane() { for _ in $(seq 20); do has_pane "$1" && return 0; sleep 0.5; done; return 1; }
want_back() { # want_back NAME: out of the archive
  local st; st="$(status_of "$1")"
  [ "$st" = finished ] || [ "$st" = running ] || fail "$1 is $st after restore"
}
park_a="$(jq -r '.items[] | select(.name=="pi-a") | .archive.park_id' "$d/archived.json")"

# The coordinator restores one; its pane stays parked.
echo "--- coordinator: comebye archived restore pi-a"; cb archived restore pi-a
want_back pi-a
! has_pane pi-a || fail "pi-a has a pane after a restore without --resume"
# Resuming is the user's alone: the coordinator is refused, and nothing changed.
echo "--- coordinator: comebye archived restore pi-b --resume"
if cb archived restore pi-b --resume >"$d/refused" 2>&1; then cat "$d/refused"; fail "an agent resumed a parked agent"; fi
cat "$d/refused"
grep -q "resuming a parked agent is the user's alone" "$d/refused" || fail "refused for another reason"
[ "$(status_of pi-b)" = archived ] || fail "pi-b is $(status_of pi-b) after the refused restore"
! has_pane pi-b || fail "pi-b has a pane after the refused restore"
# The user resumes the restored one, as the app's Resume does, and restores and resumes another in one go.
echo "--- user: resume pi-a ($park_a)"
curl -sS --fail-with-body -X POST "http://127.0.0.1:$port/api/resume" -H 'Content-Type: application/json' -d "{\"id\":\"$park_a\"}" >"$d/resumed" || { cat "$d/resumed"; fail "the user could not resume pi-a"; }
wait_pane pi-a || fail "pi-a was not resumed"
echo "--- user: comebye archived restore pi-b --resume"; cb_user archived restore pi-b --resume | tee "$d/restored"
grep -q '^Resumed as ' "$d/restored" || fail "pi-b was not resumed"
want_back pi-b
wait_pane pi-b || fail "pi-b has no pane after the resume"

# What is left: two archived, in the CLI's lists and on the board.
echo "--- comebye archived"; cb archived
[ "$(cb archived --json | jq -r '[.items[].name] | sort | join(",")')" = pi-c,pi-d ] || fail "want pi-c and pi-d archived after the restores"
echo "--- comebye ledger --archived"; cb ledger --archived
board="$(curl -sf "http://127.0.0.1:$port/api/board")"
[ "$(jq '.loose.archived' <<<"$board")" = 2 ] || fail "board loose.archived = $(jq '.loose' <<<"$board") after the restores"
decision_diffs "http://127.0.0.1:$port" "$state" || fail "decision differences"

# The setting is flipped while the hub runs and the loop is on again: pi-c, restored (its pane stays
# parked), is due again 3 s after its restore and is archived by the other decider. (pi-a and pi-b were
# resumed above, and the fake herdr gives a resumed pane no session file to park it from: the loop's
# attempts on them are refused, which is not what is checked here.)
other=old; [ "${SESSION_DECIDER:-}" = old ] && other=shadow
echo "--- coordinator: comebye archived restore pi-c"; cb archived restore pi-c; want_back pi-c
curl -sf -X PUT "http://127.0.0.1:$port/api/settings" -H 'Content-Type: application/json' \
  -d "{\"sweep_loop\":{\"enabled\":true,\"every_minutes\":15},\"session_decider\":\"$other\"}" >/dev/null || fail "PUT /api/settings session_decider $other"
echo "== session_decider flipped to $other while the hub runs"
for _ in $(seq 60); do [ "$(status_of pi-c)" = archived ] && break; sleep 1; done
[ "$(status_of pi-c)" = archived ] || { cb ledger --archived; fail "after the flip to $other: pi-c was not archived again"; }
cb archived --json --fields all --full --limit 0 | jq -r '.items[] | select(.name=="pi-c") | .name + ": " + .archive.why'
curl -sf -X PUT "http://127.0.0.1:$port/api/settings" -H 'Content-Type: application/json' \
  -d '{"sweep_loop":{"enabled":false,"every_minutes":15}}' >/dev/null || fail "PUT /api/settings"
decision_diffs "http://127.0.0.1:$port" "$state" || fail "decision differences after the flip"
echo "--- comebye shadow"; cb_user shadow || fail "comebye shadow"

# The work of two archived sessions lands: the sweep marks them and its clean-up removes them, each
# with its worktree. Their park records stay, as automatic removals' records: the user undoes one
# removal and resumes the other from Recently closed, both on the old conversation. pi-c was restored
# and archived again with its pane already closed; pi-d has not been touched since it was archived.
parked() { curl -sf "http://127.0.0.1:$port/api/parked?all=1" | jq -c --arg n "$1" '[.. | objects | select(.name? == $n and has("session"))]'; }
rec_c="$(parked pi-c | jq -r '.[0].id')"; rec_d="$(parked pi-d | jq -r '.[0].id')"
session_c="$(parked pi-c | jq -r '.[0].session')"; session_d="$(parked pi-d | jq -r '.[0].session')"
entry_d="$(cb ledger --json --limit 0 --fields id,agent_name | jq -r '.items[] | select(.agent_name=="pi-d") | .id')"
git -C "$wt/c" add wip.txt; git -C "$wt/c" commit -q -m c; rm "$wt/d/notes.md"
git -C "$d/proj" merge -q --no-edit feat/dirty; git -C "$d/proj" merge -q --no-edit feat/rust; git -C "$d/proj" push -q origin main
curl -sf -X PUT "http://127.0.0.1:$port/api/settings" -H 'Content-Type: application/json' \
  -d '{"sweep_loop":{"enabled":true,"every_minutes":15}}' >/dev/null || fail "PUT /api/settings"
curl -sS --fail-with-body -X POST "http://127.0.0.1:$port/api/sweep" -H 'Content-Type: application/json' -d '{}' >"$d/swept" || { cat "$d/swept"; fail "POST /api/sweep"; }
for _ in $(seq 60); do [ "$(status_of pi-c)/$(status_of pi-d)" = removed/removed ] && break; sleep 1; done
[ "$(status_of pi-c)/$(status_of pi-d)" = removed/removed ] || { cb ledger; fail "the clean-up did not remove pi-c and pi-d: $(status_of pi-c)/$(status_of pi-d)"; }
[ ! -e "$wt/c" ] && [ ! -e "$wt/d" ] || fail "a worktree is still there after the removal"
for n in pi-c pi-d; do
  parked "$n" | jq -e 'length == 1 and .[0].why == "auto_removed" and .[0].worktree_gone and .[0].landed != ""' >/dev/null || fail "$n has no automatic removal record: $(parked "$n")"
done
# Each comes back on its own session file, in a worktree made again.
came_back() { # came_back NAME SESSION WORKTREE
  wait_pane "$1" || fail "$1 has no pane"
  [ -d "$3" ] || fail "$1's worktree was not recreated"
  grep -F "agent.start $1 [--session $2" "$d/herdr.log" >/dev/null || { grep agent.start "$d/herdr.log"; fail "$1 was not started on its old session $2"; }
}
echo "--- user: undo pi-d's removal"
curl -sS --fail-with-body -X POST "http://127.0.0.1:$port/api/removals/undo" -H 'Content-Type: application/json' -d "{\"entry_id\":\"$entry_d\"}" >"$d/undone" || { cat "$d/undone"; fail "pi-d's removal could not be undone"; }
jq -r .note "$d/undone"; jq -e '.note | startswith("the session was resumed")' "$d/undone" >/dev/null || fail "undo did not resume the session"
came_back pi-d "$session_d" "$wt/d"
echo "--- user: resume pi-c from Recently closed ($rec_c)"
curl -sS --fail-with-body -X POST "http://127.0.0.1:$port/api/resume" -H 'Content-Type: application/json' -d "{\"id\":\"$rec_c\"}" >"$d/resumed" || { cat "$d/resumed"; fail "pi-c could not be resumed"; }
came_back pi-c "$session_c" "$wt/c"
[ "$(parked pi-d | jq -r '.[0].id')" = "$rec_d" ] || fail "pi-d's record changed its id"
echo "OK: 4 archived, source and branches kept, target/ cleared ($freed bytes), panes parked, pi-a and pi-b restored, resumed by the user only; pi-c and pi-d removed after their work landed and resumed on their old sessions"
