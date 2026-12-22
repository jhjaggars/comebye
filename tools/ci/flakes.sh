#!/usr/bin/env bash
# Find flaky browser checks by hand. Not run in CI.
#
#   tools/ci/flakes.sh repeat N [SCRIPT...] run each uitest script (default: every one run.sh knows) N times, JOBS (default 4 in CI, min(4, cores/4) locally; lowered to cores/2 locally without JOBS_FORCE=1)
#                                           at a time, each on its own server; list the checks that failed in some runs but
#                                           not all (FLAKY k/N) and, apart, those that failed every time (BROKEN); exit 1 if any
#                                           run failed (FLAKY or BROKEN: with N=1 every failure is BROKEN, and a caller that
#                                           trusts the exit code must not read it as a pass).
#
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$here/../throwaway.sh" # run.sh refuses an agent pane's environment: throwaway_run starts it without it, on purpose
# ports_free P: nothing listens on any of the ports a run.sh with PORT=P uses.
ports_free() { local p; for p in 0 1 100 200 250 270 400 500; do (exec 3<>"/dev/tcp/127.0.0.1/$(($1 + p))") 2>/dev/null && return 1; done; return 0; }

cmd="${1:-}"; shift || true
# The heavy subcommand runs on the test VM when one is configured and answers (tools/ci/prefer-vm.sh; TEST_VM=local
# keeps it here), and here inside a memory cap (tools/ci/capped.sh).
case "$cmd" in repeat) . "$here/prefer-vm.sh"; prefer_vm flakes "$cmd" "$@"; [ -n "${COMEBYE_CAPPED:-}" ] || exec "$here/capped.sh" "$0" "$cmd" "$@";; esac
case "$cmd" in
  repeat)
    n="${1:-3}"; shift || true
    scripts="${*:-$(grep -o 'want [a-z]*;' "$here/../uitest/run.sh" | awk '{print $2}' | tr -d ';' | tr '\n' ' ')}"
    . "$here/jobs.sh"; jobs="$COMEBYE_JOBS"; base="${REPEAT_PORT:-21000}"; scheme="${SCHEME:-dark}"
    out="${OUT_DIR:-$(mktemp -d)}"; mkdir -p "$out"
    app="${APP_DIR:-$here/../..}"
    # One npm ci before the jobs start, not one per job racing on node_modules.
    (cd "$here/../uitest" && { [ -d node_modules/playwright-core ] || npm ci --no-audit --no-fund --silent; })
    declare -a slot=()
    for script in $scripts; do
      for i in $(seq "$n"); do
        free=""
        while [ -z "$free" ]; do
          for k in $(seq 0 $((jobs - 1))); do
            if [ -z "${slot[$k]:-}" ] || ! kill -0 "${slot[$k]}" 2>/dev/null; then free="$k"; break; fi
          done
          [ -n "$free" ] || sleep 1
        done
        # Each job has its own server on ports PORT, +1 and up to +500 (what run.sh uses): the first PORT from
        # base+1000*slot whose ports nothing listens on (a developer's machine has a syncthing on 22000).
        port=$((base + 1000 * free))
        while ! ports_free "$port"; do port=$((port + 10)); done
        ( SCRIPTS="$script" SCHEME="$scheme" PORT=$port throwaway_run "$here/../uitest/run.sh" "$app" "$out/$script-$i" > "$out/$script-$i.log" 2>&1
          echo $? > "$out/$script-$i.rc" ) &
        slot[$free]=$!
      done
    done
    wait
    rc=0; table=""
    for script in $scripts; do
      # The failed checks of each run, one per line; a run that failed with no FAIL line (a crash, a port taken) counts as its own check.
      all=""
      for i in $(seq "$n"); do
        f="$(sed -n 's/^[[:space:]]*FAIL[[:space:]]\{1,\}//p' "$out/$script-$i.log" | sed 's/ -- .*$//' | sort -u)"
        [ -z "$f" ] && [ "$(cat "$out/$script-$i.rc" 2>/dev/null || echo 1)" != 0 ] && f="(the script exited non-zero with no FAIL line; see its .log)"
        all="$all
$f"
      done
      while read -r cnt name; do
        [ -n "$name" ] || continue
        if [ "$cnt" -ge "$n" ]; then table="$table
BROKEN $script / $name: failed $cnt of $n"; rc=1
        else table="$table
FLAKY  $script / $name: failed $cnt of $n"; rc=1; fi
      done < <(printf '%s\n' "$all" | grep -v '^$' | sort | uniq -c | sed -E 's/^ *([0-9]+) /\1 /')
    done
    # A run that exited non-zero is a failure even when nothing above names it (its log had no FAIL line and it wrote no .rc).
    for script in $scripts; do for i in $(seq "$n"); do
      [ "$(cat "$out/$script-$i.rc" 2>/dev/null || echo 1)" = 0 ] || rc=1
    done; done
    if [ -z "$table" ]; then msg="No check failed in $n runs of each of: $scripts"; else msg="$(printf '%s\n' "$table" | sed '/^$/d')"; fi
    echo "$msg"
    exit $rc ;;
  *) sed -n '2,8p' "$0"; exit 2 ;;
esac
