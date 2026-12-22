#!/usr/bin/env bash
# Self-test of the exit status of `tools/ci/flakes.sh repeat`: non-zero when any run failed, whether the failure is FLAKY
# (some runs) or BROKEN (every run, so always with 1 run), or a run that died without a FAIL line; zero only when all passed.
# Runs a copy of flakes.sh on a stand-in run.sh whose outcome each script name picks. No browser, no network.
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/tools/ci" "$tmp/tools/uitest/node_modules/playwright-core"
cp "$here/flakes.sh" "$here/jobs.sh" "$here/capped.sh" "$here/prefer-vm.sh" "$here/../throwaway.sh" "$tmp/tools/ci/" 2>/dev/null
cp "$here/../throwaway.sh" "$tmp/tools/"
cat >"$tmp/tools/uitest/run.sh" <<'SH'
#!/usr/bin/env bash
# SCRIPTS names the outcome: pass; broken (FAIL every run); flaky (FAIL on odd ports' runs: every other run, by a counter file);
# crash (exit 1, no FAIL line).
n="$(cat "$0.$SCRIPTS" 2>/dev/null || echo 0)"; echo $((n + 1)) >"$0.$SCRIPTS"
case "$SCRIPTS" in
  pass) echo "ok   a check" ;;
  broken) echo "FAIL a check -- why"; exit 1 ;;
  flaky) if [ $((n % 2)) = 0 ]; then echo "FAIL a check -- why"; exit 1; fi; echo "ok   a check" ;;
  crash) echo "port taken"; exit 1 ;;
esac
SH
chmod +x "$tmp/tools/uitest/run.sh" "$tmp/tools/ci/flakes.sh"
fails=0
t() { # name, want rc, want output pattern, N, scripts...
  local name="$1" want="$2" pat="$3" n="$4"; shift 4
  rm -f "$tmp"/tools/uitest/run.sh.*
  local out rc
  out="$(cd "$tmp" && TEST_VM=local COMEBYE_CAPPED=1 JOBS=1 JOBS_FORCE=1 OUT_DIR="$tmp/out-$RANDOM" tools/ci/flakes.sh repeat "$n" "$@" 2>&1)"; rc=$?
  if [ "$rc" = "$want" ] && grep -Eq "$pat" <<<"$out"; then echo "ok   $name"; else echo "FAIL $name: rc $rc (want $want), output: $out"; fails=1; fi
}
t "every run passes: exit 0" 0 "No check failed" 3 pass
t "1 run, it fails: BROKEN and exit 1" 1 "^BROKEN broken / a check: failed 1 of 1" 1 broken
t "3 runs, all fail: BROKEN and exit 1" 1 "^BROKEN broken / a check: failed 3 of 3" 3 broken
t "3 runs, some fail: FLAKY and exit 1" 1 "^FLAKY  flaky / a check: failed 2 of 3" 3 flaky
t "a run that crashes with no FAIL line: exit 1" 1 "no FAIL line" 1 crash
t "one script passes, another fails: exit 1" 1 "^BROKEN broken" 1 pass broken
exit $fails
