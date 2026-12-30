#!/usr/bin/env bash
# The automatic clean-up mark (internal/server/autoclean.go, site "autoclean", stage lifecycle.StageMarkLanded),
# against a throwaway hub: a fake herdr (tools/devserver -extra-agents, no real session), a throwaway bare git
# "origin" in a temp dir (never a real remote), and five landed handoffs whose work is in main, whose branch is gone from
# origin and whose worktree is clean, each with a landing check that says landed, CI green, a few minutes ago:
#   land-idle    its agent is idle                 marked: Decide acts and the old rule agrees, no decision-diff
#   land-block   its agent is blocked              kept: "busy" (the old rule would mark it; explained)
#   land-coord   its agent is a coordinator        kept: "coordinator" (the same)
#   land-unread  idle, its session unreadable      kept: "unknown.hold" (the same)
#   land-busy    its agent is working              NOT reachable: the ledger turns a landed, reported handoff whose agent works
#                                                  into a new round (running) before the clean-up may mark it, so it is no
#                                                  candidate (ledger.Observe; autoCleanCandidate wants status landed). The run
#                                                  shows that: it stays running, unmarked, and has no decision-diff.
# Nothing calls autoCleanOne directly: the hub's janitor does, every second under -test-mode. The sweep's schedule is set
# to have run a moment ago, so it does not mark them first, and -auto-remove=false leaves the marks in place to read.
# The script then reads, through the CLI binary only: the cleanup events, the mark's reason, the decision-diff log and
# `comebye shadow`, and fails unless the autoclean counts are one agreed and three explained marks and nothing
# unexplained. It prints the counts. Then a second hub on the same state, with session_decider: old, marks all four, must
# count nothing more; and the counts survive that restart. (A flip while the hub is up: sweepmark.sh.)
#
#   tools/uitest/autoclean.sh      (needs go, git, python3)
set -Eeuo pipefail
[ -n "${COMEBYE_CAPPED:-}" ] || exec "$(dirname "${BASH_SOURCE[0]}")/../ci/capped.sh" "${BASH_SOURCE[0]}" "$@"
# Never from a real agent's environment: the throwaway hubs and their agents must not reach the real hub (tools/throwaway.sh).
. "$(dirname "${BASH_SOURCE[0]}")/../throwaway.sh"
throwaway_guard "$@"
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../.." && pwd)"
d="$(mktemp -d -t comebye-autoclean.XXXXXX)"
pids=()
. "$here/../stopwait.sh"
cleanup() { stop_and_wait "${pids[@]:-}" || true; rm -rf "$d"; }
trap cleanup EXIT
(cd "$root" && go build -o "$d/fake-herdr" ./tools/devserver && go build -o "$d/comebye" .)
throwaway_env "$d" # HOME=$d/home, nothing inherited from the real environment
mkdir -p "$d/bin"; printf '#!/bin/sh\necho "[]"\n' >"$d/bin/gh"; chmod +x "$d/bin/gh"
export PATH="$d/bin:$PATH"
fail() { echo "FAIL: $*" >&2; echo "--- hub log" >&2; tail -30 "$d/comebye.log" >&2 || true
  python3 -c 'import json,sys; [print(e["agent_name"], e["status"], (e.get("mark") or {}).get("reason")) for e in json.load(open(sys.argv[1]))["entries"]]' "$state/ledger.json" >&2 || true; exit 1; }

# --- git fixtures: work merged into main, its branch deleted on origin, the worktree clean ---
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
git init -q --bare -b main "$d/origin.git"
git clone -q "$d/origin.git" "$d/proj" 2>/dev/null
git -C "$d/proj" checkout -q -b main 2>/dev/null || true
echo base >"$d/proj/README"; git -C "$d/proj" add README; git -C "$d/proj" commit -q -m base; git -C "$d/proj" push -q origin main
wt="$d/worktrees/proj"; mkdir -p "$wt"
for n in land-idle land-busy land-block land-coord land-unread; do
  git -C "$d/proj" worktree add -q -b "feat/$n" "$wt/$n" main
  echo "$n" >"$wt/$n/$n.txt"; git -C "$wt/$n" add .; git -C "$wt/$n" commit -q -m "$n"; git -C "$wt/$n" push -q origin "feat/$n"
  git -C "$d/proj" merge -q --no-edit "feat/$n"; git -C "$d/proj" push -q origin main
  git -C "$d/proj" push -q origin --delete "feat/$n"
done
git -C "$d/proj" fetch -q --prune origin

# --- the seeded ledger, roles and settings ---
state="$d/state"; mkdir -p "$state"
python3 - "$d" "$state" <<'PY'
import json, sys, datetime
d, state = sys.argv[1:]
now = datetime.datetime.now(datetime.timezone.utc)
ago = lambda m: (now - datetime.timedelta(minutes=m)).isoformat()
rows = [("land-idle", "fx51"), ("land-busy", "fx52"), ("land-block", "fx53"), ("land-coord", "fx54"), ("land-unread", "fx55")]
entries = []
for i, (n, ws) in enumerate(rows):
    entries.append({"id": "h%011d" % (i + 1), "host": "devbox", "repo": d + "/proj", "repo_name": "proj", "branch": "feat/" + n, "base": "main",
        "kind": "claude", "agent_name": n, "agent_id": "devbox/%s:p1" % ws, "pane_id": ws + ":p1", "workspace_id": ws,
        "worktree": "%s/worktrees/proj/%s" % (d, n), "brief": "fixture", "status": "landed", "saw_working": True,
        "created_at": ago(300), "finished_at": ago(60), "final_report": "Landed: " + n, "report_source": "explicit",
        "land_check": {"at": ago(20), "ok": True, "state": "landed", "base": "origin/main", "verdict": "landed", "landed": ["deadbeef"],
                       "unmerged": 0, "unpushed": 0, "ci": {"state": "success", "at": ago(10)}}})
json.dump({"version": 1, "entries": entries, "marks": []}, open(state + "/ledger.json", "w"))
json.dump({"devbox/fx54:p1": {"role": "coordinator", "name": "land-coord", "at": ago(100)}}, open(state + "/roles.json", "w"))
json.dump({"rev": 1, "sweep_loop": {"enabled": False, "every_minutes": 1440}}, open(state + "/settings.json", "w"))
# The sweep ran a moment ago: it is not due, so it does not mark these before the clean-up looks.
json.dump({"last_run_at": ago(1), "runs": 1}, open(state + "/sweeploop.json", "w"))
PY

# --- the hub, on a fake herdr with the five agents ---
free_port() { python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])'; }
start_hub() { # start_hub SOCKNUM -> sets port
  port="$(free_port)"
  setsid "$d/fake-herdr" -sock "$d/h$1.sock" -dir "$d/tx$1" \
    -extra-agents "land-idle:fx51:p1:idle:$wt/land-idle,land-busy:fx52:p1:working:$wt/land-busy,land-block:fx53:p1:blocked:$wt/land-block,land-coord:fx54:p1:idle:$wt/land-coord,land-unread:fx55:p1:unread:$wt/land-unread" \
    >"$d/herdr$1.log" 2>&1 & pids+=("$!")
  for _ in $(seq 100); do [ -S "$d/h$1.sock" ] && break; sleep 0.1; done
  setsid "$d/comebye" serve -throwaway "$d" -sock "$d/h$1.sock" -addr "127.0.0.1:$port" -insecure-no-auth -test-mode -push=false \
    -state-dir "$state" -host-name devbox -auto-remove=false -launch-root "$d" -worktree-root "$d/worktrees" >"$d/comebye.log" 2>&1 & pids+=("$!")
  hubpid="${pids[-1]}"
  for _ in $(seq 100); do curl -sf "http://127.0.0.1:$port/api/agents" >/dev/null && break; sleep 0.1; done
}
cb() { COMEBYE_URL="http://127.0.0.1:$port" COMEBYE_STATE_DIR="$state" "$d/comebye" "$@"; }
# The counts are the user's to read (GET /api/shadow): the CLI as the user, from their own terminal, a login and no pane.
cb_user() { env -u HERDR_PANE_ID COMEBYE_LOGIN=me@example.com COMEBYE_URL="http://127.0.0.1:$port" COMEBYE_STATE_DIR="$state" "$d/comebye" "$@"; }
start_hub 1

# --- 1. the hub's own loop looks at the four it can, and marks one ---
seen() { cb_user shadow --json | python3 -c 'import json,sys; print(sum(r["agreed"]+r["explained"]+r["unexplained"] for r in json.load(sys.stdin)["rows"] if r["site"]=="autoclean"))'; }
for _ in $(seq 60); do n="$(seen)"; [ "$n" -ge 4 ] && break; sleep 1; done
[ "$n" -ge 4 ] || fail "the clean-up looked at $n of 4 landed handoffs"
sleep 3 # a few ticks more: a candidate is looked at once, and nothing may change
python3 - "$state/ledger.json" <<'PY' || fail "the wrong handoffs are marked"
import json, sys
for e in json.load(open(sys.argv[1]))["entries"]:
    n, m = e["agent_name"], e.get("mark")
    if n == "land-idle":
        assert m and m["reason"] == "landed, CI green, remote branch deleted, worktree clean (marked by the hub)", (n, m)
        print("ok: %s marked by the clean-up: %s" % (n, m["reason"]))
        continue
    assert not m and e["status"] == ("running" if n == "land-busy" else "landed"), (n, e["status"], m)
    print("ok: %s is %s, unmarked" % (n, e["status"]))
PY
cb log --kind cleanup --since 1h --limit 0 --json >"$d/cleanup.json"
python3 - "$d/cleanup.json" <<'PY' || fail "cleanup events"
import json, sys
evs = json.load(open(sys.argv[1]))["items"]
assert len(evs) == 1, evs
print("ok: %d cleanup event" % len(evs))
PY

# --- 2. the differences: "busy" (blocked), "coordinator" and "unknown.hold", explained; none for the idle one ---
cb log --kind decision-diff --since 1h --limit 0 --full --fields all --json >"$d/diffs.json"
echo "--- comebye log --kind decision-diff"; cb log --kind decision-diff --since 1h --limit 0 --full
python3 - "$d/diffs.json" <<'PY' || fail "decision-diff events"
import json, sys
evs = json.load(open(sys.argv[1]))["items"]
by = {e["who"]: e["text"] for e in evs}
codes = {"land-block": "[busy]", "land-coord": "[coordinator]", "land-unread": "[unknown.hold]"}
assert sorted(by) == sorted(codes), sorted(by)
for n, code in codes.items():
    assert code in by[n] and "explained: " in by[n] and "the new decider acted" in by[n] and "unexplained" not in by[n], by[n]
print("ok: busy (blocked), coordinator and unknown.hold are explained; land-idle has no decision-diff; nothing unexplained")
PY

# --- 3. the counts ---
echo "--- comebye shadow"; cb_user shadow
cb_user shadow --json >"$d/shadow1.json"
python3 - "$d/shadow1.json" <<'PY' || fail "the counts of the autoclean site"
import json, sys
v = json.load(open(sys.argv[1]))
rows = {(r["site"], r["step"]): r for r in v["rows"]}
m = rows[("autoclean", "mark")]
assert (m["agreed"], m["explained"], m["unexplained"], m["sessions"]) == (1, 3, 0, 4), m
assert rows[("autoclean", "keep")]["unexplained"] == 0, rows[("autoclean", "keep")]
for k in [("park", "park"), ("archive", "archive"), ("autoremove", "remove")]:
    assert k in rows, k   # a row never asked is there, as 0
assert v["decider"] == "shadow" and v["since"]
print("ok: autoclean mark: 1 agreed, 3 explained (busy, coordinator, unknown.hold), 0 unexplained, 4 sessions")
PY

# --- 4. a restart with session_decider: old counts nothing, and the earlier counts are kept ---
kill -TERM "$hubpid"; sleep 1.5
[ -s "$state/shadow-counts.json" ] || fail "no shadow-counts.json after a stop"
python3 - "$state/settings.json" <<'PY'
import json, sys
s = json.load(open(sys.argv[1])); s["session_decider"] = "old"; s["rev"] = s.get("rev", 0) + 1
json.dump(s, open(sys.argv[1], "w"))
PY
python3 - "$state/ledger.json" <<'PY'
import json, sys
l = json.load(open(sys.argv[1]))
for e in l["entries"]:   # unmarked and landed again: the clean-up would look once more, but nothing is asked with old
    if e["agent_name"] != "land-busy":
        e["status"], e["mark"] = "landed", None
json.dump(l, open(sys.argv[1], "w"))
PY
start_hub 2
for _ in $(seq 40); do
  n="$(python3 -c 'import json,sys; print(sum(1 for e in json.load(open(sys.argv[1]))["entries"] if e.get("mark")))' "$state/ledger.json")"
  [ "$n" = 4 ] && break; sleep 1
done
[ "$n" = 4 ] || fail "the second hub, on the old rules, marked $n of 4"
sleep 2
cb_user shadow --json >"$d/shadow2.json"
python3 - "$d/shadow1.json" "$d/shadow2.json" <<'PY' || fail "the counts after a restart with session_decider: old"
import json, sys
a, b = (json.load(open(f)) for f in sys.argv[1:])
assert b["decider"] == "old", b["decider"]
assert a["since"] == b["since"], (a["since"], b["since"])
assert a["rows"] == b["rows"], "counted with session_decider: old, or lost on a restart"
print("ok: the counts survived the restart and did not move with session_decider: old")
PY
echo "ok: autoclean.sh"
