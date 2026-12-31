#!/usr/bin/env bash
# What a sweep marks (internal/server/sweep.go, site "sweep", stage lifecycle.StageSweep), against a throwaway hub: a
# fake herdr (tools/devserver -extra-agents, no real session), a throwaway bare git "origin" in a temp dir (never a real
# remote), and finished workers, driven through the CLI binary and PUT /api/settings:
#   merged        idle, work in main                        marked by the hub
#   gone-merged   agent gone, work in main                  marked by the hub, and removed by its own clean-up
#   recorded      agent gone, landed, no commit of its own,  marked on the record of its landing, and removed
#                 approved tip on origin's main
#   unproven      the same, approved tip not on origin        kept: a landed record is not proof
#   study         agent gone, research, local commit        marked for the user only: by --mark-delivered, never removed
#   half-done     uncommitted work                          kept, a look
#   unpushed      a commit on no remote                     kept, a look
#   busy          blocked, work in main                     kept, a look
#   boss          a coordinator, work in main               kept
#   unread        idle, its session unreadable              kept, a look (the old rules mark it)
#   far           its host left the fleet                   marked: clears the record
#   far-standing  the same, with a standing role            kept (the old rules mark it)
# A dry run is made with the default decider, with session_decider flipped to old while the hub is up, and flipped back;
# then a real sweep, then one with --mark-delivered. The counts must move only while the new decider acts, with nothing
# unexplained. The hub starts on a saved counts file with rows of `autoclean`, a site it does not compare: its
# start time and other rows are read as saved and those rows are not shown, also after a restart, which
# counts nothing more with session_decider: old.
#
#   tools/uitest/sweepmark.sh      (needs go, git, python3)
set -Eeuo pipefail
[ -n "${COMEBYE_CAPPED:-}" ] || exec "$(dirname "${BASH_SOURCE[0]}")/../ci/capped.sh" "${BASH_SOURCE[0]}" "$@"
# Never from a real agent's environment: the throwaway hubs and their agents must not reach the real hub (tools/throwaway.sh).
. "$(dirname "${BASH_SOURCE[0]}")/../throwaway.sh"
throwaway_guard "$@"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
d="$(mktemp -d -t comebye-sweepmark.XXXXXX)"
pids=()
. "$here/../stopwait.sh"
cleanup() { stop_and_wait "${pids[@]:-}" || true; rm -rf "$d"; }
trap cleanup EXIT
(cd "$root" && go build -o "$d/fake-herdr" ./tools/devserver && go build -o "$d/comebye" .)
throwaway_env "$d" # HOME=$d/home, nothing inherited from the real environment
mkdir -p "$d/bin"; printf '#!/bin/sh\necho "[]"\n' >"$d/bin/gh"; chmod +x "$d/bin/gh"
export PATH="$d/bin:$PATH"
fail() { echo "FAIL: $*" >&2; echo "--- hub log" >&2; tail -30 "$d/comebye.log" >&2 || true; exit 1; }

# --- git fixtures ---
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
git init -q --bare -b main "$d/origin.git"
git clone -q "$d/origin.git" "$d/proj" 2>/dev/null
git -C "$d/proj" checkout -q -b main 2>/dev/null || true
echo base >"$d/proj/README"; git -C "$d/proj" add README; git -C "$d/proj" commit -q -m base; git -C "$d/proj" push -q origin main
wt="$d/worktrees/proj"; mkdir -p "$wt"
for n in merged gone-merged study half-done unpushed busy boss unread; do
  git -C "$d/proj" worktree add -q -b "feat/$n" "$wt/$n" main
  if [ "$n" = half-done ]; then echo wip >"$wt/$n/wip.txt"; continue; fi
  echo "$n" >"$wt/$n/$n.txt"; git -C "$wt/$n" add .; git -C "$wt/$n" commit -q -m "$n"
  case "$n" in study|unpushed) ;; *) git -C "$d/proj" merge -q --no-edit "feat/$n"; git -C "$d/proj" push -q origin main ;; esac
done
# Landed work that the worktree has no commit of: it was committed elsewhere, and only recorded has it on origin.
git -C "$d/proj" worktree add -q --detach "$d/side" main
for n in recorded unproven; do
  git -C "$d/proj" worktree add -q -b "feat/$n" "$wt/$n" main
  git -C "$d/side" checkout -q --detach main; echo "$n" >"$d/side/$n.txt"; git -C "$d/side" add .; git -C "$d/side" commit -q -m "$n"
  declare "${n}_sha=$(git -C "$d/side" rev-parse HEAD)"
  if [ "$n" = recorded ]; then
    git -C "$d/proj" merge -q --ff-only "$recorded_sha"; git -C "$d/proj" push -q origin main
    git -C "$wt/recorded" merge -q --ff-only "$recorded_sha"
  fi
done
git -C "$d/proj" fetch -q origin
study_tip="$(git -C "$wt/study" rev-parse HEAD)"

# --- the seeded ledger, roles and settings ---
state="$d/state"; mkdir -p "$state"
python3 - "$d" "$state" "$recorded_sha" "$unproven_sha" <<'PY'
import json, sys, datetime
d, state = sys.argv[1:3]
tips = dict(zip(("recorded", "unproven"), sys.argv[3:]))
now = datetime.datetime.now(datetime.timezone.utc)
ago = lambda m: (now - datetime.timedelta(minutes=m)).isoformat()
rows = ["merged", "gone-merged", "study", "half-done", "unpushed", "busy", "boss", "unread", "far", "far-standing", "recorded", "unproven"]
entries = []
for i, n in enumerate(rows):
    host, ws = ("oldbox" if n.startswith("far") else "devbox"), "fx%d" % (51 + i)
    e = {"id": "h%011d" % (i + 1), "host": host, "repo": d + "/proj", "repo_name": "proj", "branch": "feat/" + n, "base": "main",
        "kind": "claude", "agent_name": n, "agent_id": "%s/%s:p1" % (host, ws), "pane_id": ws + ":p1", "workspace_id": ws,
        "worktree": "%s/worktrees/proj/%s" % (d, n), "brief": "fixture", "status": "finished", "saw_working": True,
        "created_at": ago(300), "finished_at": ago(60), "report_at": ago(60), "final_report": "Done: " + n, "report_source": "explicit"}
    if n == "study": e["purpose"] = "research"
    if n == "far-standing": e["standing"] = "drives the open pull requests"
    if n in tips:
        e.update(status="landed", approval={"by": "me", "at": ago(90), "base": "main", "tip": tips[n]},
            land_check={"at": ago(50), "ok": True, "base": "origin/main", "verdict": "landed", "state": "landed", "unmerged": 0, "unpushed": 0})
    entries.append(e)
json.dump({"version": 1, "entries": entries, "marks": []}, open(state + "/ledger.json", "w"))
json.dump({"devbox/fx57:p1": {"role": "coordinator", "name": "boss", "at": ago(100)}}, open(state + "/roles.json", "w"))
json.dump({"rev": 1, "sweep_loop": {"enabled": True, "every_minutes": 1440}}, open(state + "/settings.json", "w"))
json.dump({"last_run_at": ago(1), "runs": 1}, open(state + "/sweeploop.json", "w")) # the hub's own sweep is not due
PY
printf '%s' '{"since":"2026-11-30T08:00:00Z","rows":{"autoclean\u0000mark":{"agreed":2,"sessions":["aa"]},"park\u0000keep":{"agreed":7,"sessions":["bb"]}}}' >"$state/shadow-counts.json"

# --- the hub: automatic removal on ---
port="$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')"
setsid "$d/fake-herdr" -sock "$d/h.sock" -dir "$d/tx" \
  -extra-agents "merged:fx51:p1:idle:$wt/merged,half-done:fx54:p1:idle:$wt/half-done,unpushed:fx55:p1:idle:$wt/unpushed,busy:fx56:p1:blocked:$wt/busy,boss:fx57:p1:idle:$wt/boss,unread:fx58:p1:unread:$wt/unread" \
  >"$d/herdr.log" 2>&1 & pids+=("$!")
for _ in $(seq 100); do [ -S "$d/h.sock" ] && break; sleep 0.1; done
start_hub() {
setsid "$d/comebye" serve -throwaway "$d" -sock "$d/h.sock" -addr "127.0.0.1:$port" -insecure-no-auth -test-mode -push=false \
  -state-dir "$state" -host-name devbox -auto-remove=true -park-mode off -launch-root "$d" -worktree-root "$d/worktrees" >"$d/comebye.log" 2>&1 & pids+=("$!")
hubpid="${pids[-1]}"
for _ in $(seq 100); do curl -sf "http://127.0.0.1:$port/api/agents" >/dev/null && break; sleep 0.1; done
}
start_hub
# The CLI as the user, from their own terminal: a login and no pane.
cb() { env -u HERDR_PANE_ID COMEBYE_LOGIN=me@example.com COMEBYE_URL="http://127.0.0.1:$port" COMEBYE_STATE_DIR="$state" "$d/comebye" "$@"; }
decider() {
  curl -sf -X PUT "http://127.0.0.1:$port/api/settings" -H 'Content-Type: application/json' -d "{\"session_decider\":\"$1\"}" >/dev/null \
    || fail "PUT /api/settings session_decider $1"
  echo "== session_decider: $1, the hub still up"
}

# groups FILE unread=GROUP far-standing=GROUP: a sweep's answer has every worker in its group, those two as given.
groups() {
  python3 - "$@" <<'PY'
import json, sys
r = json.load(open(sys.argv[1]))
want = {"merged": "ready", "gone-merged": "ready", "study": "delivered", "half-done": "needs_look", "unpushed": "needs_look",
        "busy": "needs_look", "boss": "skipped", "far": "gone", "recorded": "ready", "unproven": "skipped"}
want.update(a.split("=") for a in sys.argv[2:])
got = {i["name"]: (k, i["reason"]) for k in ("ready", "needs_look", "delivered", "gone", "skipped") for i in r[k]}
for n in want:
    print("  %-13s %-10s %s" % (n, *got.get(n, ("-", ""))))
bad = {n: got.get(n) for n in want if got.get(n, ("",))[0] != want[n]}
assert not bad, "want %s, got %s" % ({n: want[n] for n in bad}, bad)
PY
}
counts() { cb shadow --json | python3 -c 'import json,sys
for r in json.load(sys.stdin)["rows"]:
    if r["site"] == "sweep": print(r["step"], r["agreed"], r["explained"], r["unexplained"], r["sessions"], sep="|")'; }

# --- 1. the default decider, then old and back while the hub is up: dry runs ---
cb sweep --dry-run --json >"$d/new.json"; groups "$d/new.json" unread=needs_look far-standing=skipped || fail "default decider"
counts | tee "$d/c1"
# keep: half-done, unpushed, busy, unproven (the pre-filter drops boss); mark: merged, gone-merged, recorded and far agree, unread and far-standing are explained
[ "$(cat "$d/c1")" = "$(printf 'keep|4|0|0|4\nmark|4|2|0|6\nmark for the user|1|0|0|1')" ] || fail "the counts of the first sweep"
decider old
cb sweep --dry-run --json >"$d/old.json"; groups "$d/old.json" unread=ready far-standing=gone || fail "the old rules after the flip"
[ "$(counts)" = "$(cat "$d/c1")" ] || fail "counted with session_decider: old"
decider shadow
cb sweep --dry-run --json >"$d/new2.json"; groups "$d/new2.json" unread=needs_look far-standing=skipped || fail "the new decider after the flip back"
[ "$(counts | sed -n 3p)" = "mark for the user|2|0|0|1" ] || fail "mark for the user was not counted again"
echo "ok: the flip to old and back changed who decides at once, with no restart"

# --- 2. a real sweep: the hub's marks only; --mark-delivered: the user's mark, which nothing removes ---
field() { python3 -c 'import json,sys
e = [e for e in json.load(open(sys.argv[1]))["entries"] if e["agent_name"] == sys.argv[2]][0]; m = e.get("mark") or {}
print(e["status"], "marked" if m else "-", "discard" if m.get("discard") else "-")' "$state/ledger.json" "$1"; }
cb sweep >"$d/sweep.txt"; cat "$d/sweep.txt"
[ "$(field study)" = "finished - -" ] || fail "a plain sweep marked the report-only worker: $(field study)"
[ "$(field merged)" = "ready_to_remove marked -" ] || fail "merged: $(field merged)"
for n in half-done unpushed busy boss unread far-standing; do [ "$(field "$n")" = "finished - -" ] || fail "$n: $(field "$n")"; done
echo "ok: a plain sweep marks merged work and leaves study to the user"
cb sweep --mark-delivered >/dev/null
[ "$(field study)" = "ready_to_remove marked discard" ] || fail "--mark-delivered: study is $(field study)"
for n in gone-merged recorded; do
  for _ in $(seq 40); do case "$(field "$n")" in removed*) break ;; esac; sleep 1; done
  case "$(field "$n")" in removed*) ;; *) fail "$n was not removed by the clean-up: $(field "$n")" ;; esac
done
[ "$(field unproven)" = "landed - -" ] && [ -d "$wt/unproven" ] || fail "unproven: $(field unproven)"
sleep 5 # ticks more: the clean-up runs, and leaves the user's mark alone
[ "$(field study)" = "ready_to_remove marked discard" ] && [ "$(git -C "$wt/study" rev-parse HEAD)" = "$study_tip" ] || fail "the user's mark was acted on: $(field study)"
for n in half-done unpushed busy boss unread; do [ -d "$wt/$n" ] && [ "$(field "$n")" = "finished - -" ] || fail "$n: $(field "$n")"; done
echo "ok: study is marked for the user, its worktree and commit are still there; gone-merged and recorded were removed, unproven is kept"

# --- 3. nothing unexplained ---
echo "--- comebye log --kind decision-diff"; cb log --kind decision-diff --since 1h --limit 0 --full
cb log --kind decision-diff --since 1h --limit 0 --full --fields all --json | python3 -c 'import json,sys
evs = [e["text"] for e in json.load(sys.stdin)["items"]]
assert not any("; unexplained" in t for t in evs), evs
s = [t for t in evs if t.startswith("sweep: ")]
assert len(s) == 2 and any("[unknown.hold]" in t for t in s) and any("[held]" in t for t in s), s' || fail "decision differences"
echo "--- comebye shadow"; cb shadow

# --- 4. the saved counts file, and a restart with session_decider: old ---
saved() { python3 -c 'import json,sys
v = json.load(open(sys.argv[1]))
rows = {(r["site"], r["step"]): r for r in v["rows"]}
assert v["since"] == "2026-11-30T08:00:00Z", v["since"]
assert rows["park", "keep"]["agreed"] == 7, rows["park", "keep"]
assert not [k for k in rows if k[0] == "autoclean"], sorted(rows)' "$1"; }
cb shadow --json >"$d/shadow1.json"; saved "$d/shadow1.json" || fail "the saved counts file"
decider old
kill -TERM "$hubpid"; wait "$hubpid" 2>/dev/null || true
start_hub
cb shadow --json >"$d/shadow2.json"; saved "$d/shadow2.json" || fail "the saved counts file after a restart"
python3 -c 'import json,sys
a, b = (json.load(open(f)) for f in sys.argv[1:])
assert b["decider"] == "old" and a["rows"] == b["rows"], (b["decider"], a["rows"], b["rows"])' "$d/shadow1.json" "$d/shadow2.json" || fail "the counts moved over a restart with session_decider: old"
grep -q 'autoclean' "$state/shadow-counts.json" || fail "the saved rows of autoclean were dropped from the file"
echo "ok: since, the other rows and the counts survived the restart; autoclean rows stay in the file, unshown"
echo "ok: sweepmark.sh"
