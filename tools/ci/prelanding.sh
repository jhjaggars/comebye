#!/usr/bin/env bash
# What a worker runs before landing, with a block to paste into the landing report.
#
#   tools/ci/prelanding.sh [--full] [OUT_DIR]
#
# By default, the changed tier: the checks this branch's changes need, against BASE (default origin/main), as
# tools/ci/select.sh picks them from the changed paths (committed, staged, unstaged and untracked alike):
#   - always (seconds): gofmt -l, go vet ./..., node --check web/*.js, node tools/ci/static.mjs; and
#     tools/ci/select_test.sh and remote_test.sh when anything under tools/ci changed
#   - go test -race of select.sh's go= list (the touched packages and their importers; ./... when it says all;
#     nothing for docs)
#   - go test ./internal/cli when select.sh says docs=true and go= does not already hold it (the docs a test reads)
#   - go test ./tools/ci (every file a test reads from another directory has a rule) when tools/ci or a test changed
#   - tools/ci/browser.sh changed, dark: the smoke set plus the scripts mapped to the paths; nothing when no browser
#     script covers them (docs, a leaf Go package); every script when select.sh says all (a change to CI or the driver)
#   - the day in the life (tools/smoke/run.sh, about a minute with its build) when select.sh says day=true: any change the
#     browser smoke set runs for, and internal/cli (handoff arguments went red only in CI once)
#   - the visual scripts in dark and light when select.sh says visual=true
# It prints the tier, the scripts and an estimate (from tools/ci/browser-times.txt) first, and again in the block.
# CI runs the full suite after the push (the merge tier), so a landing runs nothing more than this.
#
# --full: the whole suite, as before: the same quick checks, `go test -race ./...`, then every browser script in both
# colour schemes (tools/uitest/run.sh). For a change select.sh cannot judge, or by hand.
#
# Each step is timed. The block ends with the commit and the tool versions, so a difference from CI (a different
# Chrome, say) is visible in the report. Exit 1 if anything failed. Needs go, node and Chrome (CHROME=/path to override).
set -uo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$here/../throwaway.sh" # run.sh refuses an agent pane's environment: throwaway_run starts it without it, on purpose
# On the test VM when one is configured and answers (tools/ci/prefer-vm.sh; TEST_VM=local keeps it here).
. "$here/prefer-vm.sh"; prefer_vm prelanding "$@"
full=""; [ "${1:-}" = --full ] && { full=1; shift; }
root="$here/../.."
out="${1:-$(mktemp -d)}"; mkdir -p "$out"
cd "$root"

t() { local s=$SECONDS; "$@"; local rc=$?; echo $((SECONDS - s)) > "$out/last-secs"; return $rc; }
rc=0; res=(); nstep=0
# step LABEL CMD...: runs CMD with its output in OUT/NN-LABEL.log. The name is numbered and cut to 60 characters: a
# label with a long package list once made a name over the 255-character limit, the redirect failed, the command never
# ran, and the step said "FAILED after" the previous step's time, with a log that did not exist.
step() {
  local label="$1" f log s; shift
  nstep=$((nstep + 1)); f="${label//[^A-Za-z0-9._-]/_}"; f="$(printf '%02d' "$nstep")-${f:0:60}"; log="$out/$f.log"
  echo "== $label" >&2
  if ! : > "$log"; then res+=("$label: FAILED: its log $log could not be written, so it did not run"); rc=1; return; fi
  rm -f "$out/last-secs"
  if t "$@" >> "$log" 2>&1; then res+=("$label: passed in $(cat "$out/last-secs") s"); return; fi
  rc=1
  if [ -f "$out/last-secs" ]; then s="$(cat "$out/last-secs")"; res+=("$label: FAILED after $s s (log: $log)")
  else res+=("$label: FAILED: it did not run (log: $log)"); fi
}
gofmt_clean() { local u; u="$(gofmt -l .)"; [ -z "$u" ] || { echo "These files need gofmt:"; echo "$u"; return 1; }; }
node_check() { local f; for f in web/*.js; do node --check "$f" || return 1; done; }
# secs NAME...: the scripts' summed seconds in browser-times.txt (30 for one not listed).
secs() { local s; for s in "$@"; do awk -v n="$s" '$1 == n {t = $2} END {print t ? t : 30}' "$here/browser-times.txt"; done | awk '{s += $1} END {print s + 0}'; }
VISUAL="shapes appearance starters depth gradients landscape"

if [ -n "$full" ]; then
  tier="full"
  plan=("Go: go test -race ./..." "Browser: every script, dark and light (tools/uitest/run.sh)"
        "Estimate: browser ~$(( ($(grep -v '^#' "$here/browser-times.txt" | awk '{s += $2} END {print s + 0}') * 2 + 59) / 60 )) min at CI-runner speed (both schemes)")
else
  base="$(git merge-base "${BASE:-origin/main}" HEAD)" || { echo "prelanding: no merge base with ${BASE:-origin/main}" >&2; exit 2; }
  changed="$( { git diff --name-only "$base"; git ls-files --others --exclude-standard; } | sort -u)"
  sel="$(printf '%s\n' "$changed" | "$here/select.sh")"
  val() { sed -n "s/^$1=//p" <<< "$sel"; }
  go_sel="$(val go)"; docs_sel="$(val docs)"; scripts="$(val scripts)"; smoke="$(val smoke)"; day="$(val day)"; visual="$(val visual)"
  n="$(grep -c . <<< "$changed" || true)"
  tier="changed ($n path(s) against ${BASE:-origin/main} at $(git rev-parse --short "$base"))"
  case "$go_sel" in none) go_line="none" ;; all) go_line="go test -race ./..." ;; *) go_line="go test -race $go_sel" ;; esac
  # The docs a test reads: internal/cli's docrefs test, unless the go= list runs it already.
  docs_run=""
  if [ "$docs_sel" = true ]; then case " $go_sel " in *" all "*|*" ./internal/cli "*) ;; *) docs_run=1; go_line="$go_line; docs: go test ./internal/cli" ;; esac; fi
  # The browser estimate, at CI-runner speed: the smoke set is about 130 s (select.sh's SMOKE_BASE) plus each extra.
  if [ "$scripts" = all ]; then
    b_line="every script, dark (select.sh says all)"; est=$(grep -v '^#' "$here/browser-times.txt" | awk '{s += $2} END {print s + 0}')
  elif [ "$smoke" = true ] || [ -n "$scripts" ]; then
    extra=""; for s in $scripts; do case " drive pagesjourney usage peers " in *" $s "*) ;; *) extra="$extra $s" ;; esac; done
    b_line="smoke${scripts:+ + $scripts}, dark"; est=$(( 130 + $(secs $extra) ))
  else
    b_line="none (no browser script covers these changes)"; est=0
  fi
  # The visual scripts in both schemes (every script, dark, has them in dark already).
  vis_schemes=""
  if [ "$visual" = true ]; then
    [ "$scripts" = all ] && vis_schemes="light" || vis_schemes="dark light"
    b_line="$b_line; visual ($VISUAL) in $vis_schemes"
    # shellcheck disable=SC2086
    est=$(( est + $(wc -w <<< "$vis_schemes") * $(secs $VISUAL) ))
  fi
  [ "$day" = true ] && { b_line="$b_line; day in the life (tools/smoke/run.sh)"; est=$(( est + 60 )); }
  plan=("Go: $go_line" "Browser: $b_line" "Estimate: browser ~$(( (est + 59) / 60 )) min at CI-runner speed (plus builds; a loaded machine is slower)")
fi
{ echo "prelanding: tier $tier"; printf '  %s\n' "${plan[@]}"; } >&2

step "gofmt" gofmt_clean
step "go vet ./..." go vet ./...
step "node --check web/*.js" node_check
step "static checks" node tools/ci/static.mjs
if [ -n "$full" ]; then
  step "go test -race ./..." go test -race -timeout 20m ./... # as gotest.sh: internal/server nears go's own limit of 10
  step "browser checks, both themes" throwaway_run tools/uitest/run.sh "$root" "$out/uitest"
else
  if grep -q '^tools/ci/' <<< "$changed"; then
    # As CI runs them: without the settings remote.sh forwards (remote_test.sh checks how they are forwarded).
    clean=(env -u SCHEME -u EXTRA -u PARALLEL -u JOBS -u JOBS_FORCE -u GOTEST_P -u CAP_MEM -u BASE -u PORT -u REPEAT_PORT)
    step "select.sh self-test" "${clean[@]}" tools/ci/select_test.sh
    step "remote.sh self-test" "${clean[@]}" tools/ci/remote_test.sh
    step "flakes.sh self-test" "${clean[@]}" tools/ci/flakes_test.sh
  fi
  if grep -qE '^tools/ci/|_test\.go$' <<< "$changed"; then step "select.sh covers the tests' file reads" go test ./tools/ci; fi
  if [ -n "$docs_run" ]; then step "docs: go test ./internal/cli" go test ./internal/cli; fi
  case "$go_sel" in
    none) ;;
    all) step "go test -race ./..." tools/ci/gotest.sh ;;
    # shellcheck disable=SC2086
    *) step "go test -race $go_sel" tools/ci/gotest.sh $go_sel ;;
  esac
  if [ "$scripts" = all ] || [ "$smoke" = true ] || [ -n "$scripts" ]; then
    step "browser: $( [ "$scripts" = all ] && echo "every script" || echo "smoke${scripts:+ + $scripts}"), dark" \
      env BASE="$base" tools/ci/browser.sh changed dark "$out/uitest"   # the merge base above, even if HEAD moves
  fi
  if [ "$day" = true ]; then step "day in the life (tools/smoke/run.sh)" throwaway_run tools/smoke/run.sh "$out/smoke"; fi
  for sch in $vis_schemes; do step "browser: visual, $sch" tools/ci/browser.sh visual "$sch" "$out/uitest-visual-$sch"; done
fi

chrome="${CHROME:-$(command -v google-chrome || command -v chromium || echo none)}"
echo "Pre-landing run (tier $tier):"
printf '  %s\n' "${plan[@]}"
printf '  %s\n' "${res[@]}"
[ -n "$full" ] || echo "  CI runs the full suite after the push."
echo "  commit $(git rev-parse --short HEAD) $(git diff --quiet && git diff --cached --quiet || echo '(uncommitted changes)')"
echo "  $(go version | cut -d' ' -f3-4), node $(node --version), $("$chrome" --version 2>/dev/null | head -1 || echo 'no chrome'), $(uname -sr), $(nproc) cores"
exit $rc
