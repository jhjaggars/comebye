#!/usr/bin/env bash
# Self-test of the CI selection (no network, no browser, a few seconds): tools/ci/select.sh's answers for a few changes,
# that tools/ci/browser.sh's parts hold every script exactly once, and gotest.sh's --shard argument checks.
#
#   tools/ci/select_test.sh
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
fails=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fails=$((fails + 1)); }

# sel PATHS...: select.sh's output for these changed paths. key OUT NAME: one value.
sel() { printf '%s\n' "$@" | tools/ci/select.sh; }
key() { sed -n "s/^$2=//p" <<< "$1"; }
expect() { # NAME OUT KEY WANT
  local got; got="$(key "$2" "$3")"
  if [ "$got" = "$4" ]; then ok "$1: $3=$4"; else bad "$1: $3 is '$got', want '$4'"; fi
}

o="$(sel docs/x.md)"
expect "docs only" "$o" lint false
expect "docs only" "$o" go none
expect "docs only" "$o" scripts ""
expect "docs only" "$o" go_shards 1
expect "docs only" "$o" browser_parallel false

# Docs a Go test reads (internal/cli's docrefs_test.go holds their `comebye …` lines to the spec): the docs job.
for f in docs/agents.md README.md tools/steward/README.md SECURITY.md; do
  o="$(sel "$f")"
  expect "$f" "$o" docs true
  expect "$f" "$o" go none
done
# The pages skill is also embedded in the binary: its own package's tests too.
o="$(sel internal/pageskit/SKILL.md)"
expect "the pages skill" "$o" docs true
case " $(key "$o" go) " in *" ./internal/pageskit "*) ok "the pages skill: go names ./internal/pageskit" ;; *) bad "the pages skill: go is '$(key "$o" go)'" ;; esac
expect "the pages skill" "$o" merge_go true
# web/app_test.go checks the vendored files' list in web/vendor/README.md.
o="$(sel web/vendor/README.md)"
case " $(key "$o" go) " in *" ./web "*) ok "the vendor list: go names ./web" ;; *) bad "the vendor list: go is '$(key "$o" go)'" ;; esac
# Docs with generated blocks, the generator, and main.go (its flags): tools/docgen's check.
for f in docs/api.md docs/setup.md docs/lifecycle.md docs/gen.go tools/docgen/docgen.go main.go; do
  o="$(sel "$f")"
  case " $(key "$o" go) " in *" ./tools/docgen "*) ok "$f: go names ./tools/docgen" ;; *) bad "$f: go is '$(key "$o" go)'" ;; esac
done
# A markdown file no test reads: nothing at all.
o="$(sel deploy/notes.md)"
expect "an unread doc" "$o" docs false
expect "an unread doc" "$o" go none

# The day in the life: for a cli or server change (and the smoke's own files), not for docs.
for f in internal/cli/handoff.go internal/server/foo.go tools/smoke/day.mjs; do o="$(sel "$f")"; expect "$f" "$o" day true; done
o="$(sel docs/x.md)"; expect "docs only" "$o" day false
o="$(sel .github/workflows/ci.yml)"; expect "CI change" "$o" day true

o="$(sel .comebye.toml)"
expect ".comebye.toml" "$o" go none
expect ".comebye.toml" "$o" scripts ""

o="$(sel .github/workflows/ci.yml)"
expect "CI change" "$o" scripts all
expect "CI change" "$o" go all
expect "CI change" "$o" go_shards 3
expect "CI change" "$o" browser_parallel true

# One small extra script: the smoke job (about 130 s plus 7 s).
o="$(sel tools/uitest/peers.mjs)"
expect "one script" "$o" scripts peers
expect "one script" "$o" smoke true
expect "one script" "$o" browser_parallel false
expect "one script" "$o" go_shards 1

# The side panel's journey and four scripts (offline and saved alone are nearly 4 minutes): the parallel jobs.
o="$(sel web/sidepanel.js)"
expect "side panel" "$o" scripts "paneljourney pagechat chatstrip offline saved shell planfocus"
expect "side panel" "$o" browser_parallel true
expect "side panel" "$o" visual false
expect "side panel" "$o" merge_go true      # the web package embeds it, and its tests check the embedded files

# internal/server is among the packages: go-changed in 3 jobs.
o="$(sel internal/server/x.go)"
expect "server" "$o" go_shards 3
case " $(key "$o" go) " in *" ./internal/server "*) ok "server: go names ./internal/server" ;; *) bad "server: go is '$(key "$o" go)'" ;; esac

# go_shards follows whether ./internal/server is in go, whatever imports what.
# (Labels name the directory: "x.go: " in the log would look like a compiler error to the runner's Go problem matcher.)
for d in internal/pageskit internal/usage tools/genicon internal/fleet; do
  o="$(sel "$d/x.go")"; g=" $(key "$o" go) "; want=1
  case "$g" in *" ./internal/server "*) want=3 ;; esac
  expect "a change in $d" "$o" go_shards "$want"
done

# The shepherd eval world: its Go packages, no browser, not "run everything".
o="$(sel tools/shepherdeval/run.sh tools/shepherdeval/cases/frost-warning/case.json)"
expect "the eval world" "$o" smoke false
expect "the eval world" "$o" scripts ""
case " $(key "$o" go) " in *" ./internal/shepherdeval "*) ok "the eval world: go has its package" ;; *) bad "the eval world: go is '$(key "$o" go)'" ;; esac

# A visual script among the extras turns the visual pass on when the run goes parallel (the rest parts leave it out),
# and leaves it as it was when it stays in the smoke job.
o="$(sel internal/pageskit/x.go)"
expect "pages kit" "$o" scripts "pagesjourney starters"
expect "pages kit" "$o" browser_parallel false
expect "pages kit" "$o" visual false
o="$(printf 'internal/pageskit/x.go\n' | SMOKE_MAX=100 tools/ci/select.sh)"
expect "pages kit, SMOKE_MAX=100" "$o" browser_parallel true
expect "pages kit, SMOKE_MAX=100" "$o" visual true
expect "pages kit, SMOKE_MAX=100" "$o" scripts "pagesjourney starters"

# The web files that once fell through to the generic web/* rule (#149) run their own scripts.
o="$(sel web/stt.js)"
expect "voice input" "$o" scripts "stt shell"
expect "voice input" "$o" visual false
o="$(sel web/stt-worker.js)"
expect "the voice worker" "$o" scripts stt
expect "the voice worker" "$o" smoke false
o="$(sel web/keys.js)"
expect "the keyboard layer" "$o" scripts "toolkeys coordnav shell planfocus"
o="$(sel web/unlockcrypto.js)"
expect "the unlock crypto" "$o" scripts "gpgunlock passkeys shell"
case " $(key "$o" go) " in *" ./internal/gpgunlock "*) ok "the unlock crypto: go names ./internal/gpgunlock" ;; *) bad "the unlock crypto: go is '$(key "$o" go)'" ;; esac
# GPG unlock's hub and CLI sides run the browser check that drives them (main once broke gpgunlock from these with
# only the generic rules selected, so pre-submit never ran it).
for f in internal/server/gpg.go internal/server/gpgwatch.go internal/server/deploygate.go internal/server/passkeys.go internal/cli/gpg.go internal/cli/passkeys.go; do
  o="$(sel "$f")"
  case " $(key "$o" scripts) " in *" gpgunlock "*) ok "$f: scripts name gpgunlock" ;; *) bad "$f: scripts are '$(key "$o" scripts)', want gpgunlock among them" ;; esac
done
expect "the passkey routes" "$(sel internal/server/passkeys.go)" scripts "gpgunlock passkeys"
expect "comebye gpg" "$(sel internal/cli/gpg.go)" scripts "pagesjourney starters gpgunlock"
# Every file in web/ hits a rule of its own, not only the generic web/* one (smoke and the visual pass, nothing
# aimed): a new web file fails here until select.sh maps it to the scripts that exercise it.
generic="$(sel web/no-such-file.zz)"; before=$fails
expect "an unknown web file" "$generic" visual true
while IFS= read -r f; do
  if [ "$(sel "$f")" = "$generic" ]; then bad "$f: only the generic web/* rule maps it (add a rule to tools/ci/select.sh)"; fi
done < <(git ls-files web)
[ "$fails" = "$before" ] && ok "every web/ file has a rule of its own ($(git ls-files web | wc -l) files)"
# The page's scripts come from web.Shell (web/assets.go): a script added there with no rule of its own (a new one in
# web/app/) is selected as the app's scripts are, and a web file that is not in Shell keeps the generic rule.
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
sed 's|"app/core.js", |"app/core.js", "app/screen-x.js", |' web/assets.go > "$tmp/assets.go"
grep -q '"app/screen-x.js"' "$tmp/assets.go" || bad "select_test.sh: could not add a script to a copy of web.Shell"
app="$(sel web/app/core.js)"
o="$(printf 'web/app/screen-x.js\n' | WEB_ASSETS="$tmp/assets.go" tools/ci/select.sh)"
if [ "$o" = "$app" ]; then ok "a new page script in web.Shell is selected as web/app/core.js is"; else bad "a new page script in web.Shell: got '$o', web/app/core.js gives '$app'"; fi
expect "a new web file not in web.Shell" "$(sel web/app/screen-x.js)" scripts ""
# Every page script runs internal/vocab, whose blocks test reads them all (web.PageSource).
for f in $(sed -n '/^var Shell = \[\]string{/,/}/p' web/assets.go | grep -o '"[^"]*\.js"' | grep -v '^"vendor/' | tr -d '"'); do
  case " $(key "$(sel "web/$f")" go) " in *" ./internal/vocab "*) ok "web/$f: go names ./internal/vocab" ;; *) bad "web/$f: go does not name ./internal/vocab" ;; esac
done

# The hub's summaries on Status: their script on top of what every app script runs; the script alone for its own change.
expect "the summaries screen" "$(sel web/app/summaries.js)" scripts "$(key "$app" scripts) summaries"
expect "the summaries check" "$(sel tools/uitest/summaries.mjs)" scripts summaries

# The summariser: its own Go tests and its importers' (the hub's loop in internal/server, since Q2), no browser; a change
# to internal/usage selects it too (it imports usage).
o="$(sel internal/summary/openai.go internal/summary/testdata/prompt.txt)"
expect "the summariser" "$o" go ". ./internal/report ./internal/server ./internal/shepherdeval ./internal/summary ./tools/chatspike/args ./tools/docgen ./tools/shepherdeval"
expect "the summariser" "$o" lint true
expect "the summariser" "$o" merge_go true
expect "the summariser" "$o" smoke false
expect "the summariser" "$o" scripts ""
case " $(key "$(sel internal/usage/store.go)" go) " in *" ./internal/summary "*) ok "the usage store: go names ./internal/summary" ;; *) bad "the usage store: go does not name ./internal/summary" ;; esac

# internal/report's TestNoOtherReportParsers reads every non-test Go file in the repo: any such change runs it (and
# only it, not its importers, for the lint's sake); a test file or a doc does not.
for f in internal/summary/recent.go internal/fleet/x.go main.go tools/genicon/x.go; do
  case " $(key "$(sel "$f")" go) " in *" ./internal/report "*) ok "$f: go names ./internal/report" ;; *) bad "$f: go does not name ./internal/report (its repo-wide lint)" ;; esac
done
expect "a summariser test" "$(sel internal/summary/recent_test.go)" go ". ./internal/server ./internal/shepherdeval ./internal/summary ./tools/chatspike/args ./tools/docgen ./tools/shepherdeval"
expect "a doc" "$(sel docs/x.md)" go none

# The CI scripts no test job runs, and the selection itself (select_test.sh, in lint): lint only, no browser.
for f in tools/ci/prelanding.sh tools/ci/select.sh tools/ci/remote.sh; do
  o="$(sel "$f")"
  expect "$f" "$o" scripts ""
  expect "$f" "$o" go none
  expect "$f" "$o" lint true
done
# The rest of tools/ci shapes the test jobs: everything.
o="$(sel tools/ci/browser.sh)"
expect "tools/ci/browser.sh" "$o" scripts all

# A journey's part runs its journey; the journeys' runner runs every journey; a part no journey lists runs everything
# (#139 slice 6).
o="$(sel tools/uitest/wakepolish.part.mjs)"
expect "a fleet part" "$o" scripts fleetjourney
o="$(sel tools/uitest/statussplit.part.mjs)"
expect "a side-panel part" "$o" scripts paneljourney
o="$(sel tools/uitest/pages.part.mjs)"
expect "the pages part" "$o" scripts pagesjourney
o="$(sel tools/uitest/journey.mjs)"
expect "the journeys' runner" "$o" scripts "fleetjourney navjourney pagereplyjourney pagesjourney paneljourney"
o="$(sel tools/uitest/nosuch.part.mjs)"
expect "a part no journey lists" "$o" scripts all
# Every part is listed by exactly one journey, and every journey run.sh knows.
for p in tools/uitest/*.part.mjs; do
  b="$(basename "$p" .part.mjs)"; n="$(grep -l "\"$b\"" tools/uitest/?*journey.mjs | wc -l)"
  if [ "$n" = 1 ]; then ok "part $b: in one journey"; else bad "part $b: in $n journeys"; fi
done
for j in tools/uitest/?*journey.mjs; do
  b="$(basename "$j" .mjs)"
  if grep -q "want $b;" tools/uitest/run.sh; then ok "journey $b: run.sh runs it"; else bad "journey $b: not in run.sh"; fi
done

# run.sh's fixture hubs each have a port of their own (keyed and pullrefresh once shared 283).
dup="$(grep -o 'fixture_hub [a-z]* [0-9]*' tools/uitest/run.sh | awk '{print $3}' | sort | uniq -d | tr '\n' ' ')"
if [ -z "$dup" ]; then ok "run.sh: every fixture hub has its own port"; else bad "run.sh: fixture hubs share the port offset(s) $dup"; fi

# The parts: every rest and visual script in exactly one part, for the counts CI uses and a few others.
all="$(grep -o 'want [a-z]*;' tools/uitest/run.sh | awk '{print $2}' | tr -d ';' | sort)"
visual="appearance depth gradients landscape shapes starters"
rest="$(comm -23 <(echo "$all") <(printf '%s\n' drive $visual | sort))"
check_parts() { # SUITE N WANT
  local got; got="$(tools/ci/browser.sh parts "$1" "$2" | sed 's/^[^:]*: //' | tr ' ' '\n' | sed '/^$/d' | sort)"
  if [ "$got" = "$3" ]; then ok "$1 in $2 parts: every script once ($(wc -l <<< "$got"))"
  else bad "$1 in $2 parts: $(diff <(echo "$3") <(echo "$got") | grep '^[<>]' | tr '\n' ' ')"; fi
  if tools/ci/browser.sh parts "$1" "$2" | grep -q ':\s*$'; then bad "$1 in $2 parts: an empty part"; fi
}
for n in 4 6 7; do check_parts rest "$n" "$rest"; done
check_parts visual 2 "$(printf '%s\n' $visual | sort)"

# gotest.sh --shard with packages needs internal/server among them (it splits that package's tests).
if out="$(TEST_VM=local tools/ci/gotest.sh --shard 1/2 ./internal/usage 2>&1)"; then bad "gotest --shard without internal/server ran: $out"
else case "$out" in *"name ./internal/server"*) ok "gotest --shard without internal/server is refused" ;; *) bad "gotest --shard: $out" ;; esac; fi
if out="$(TEST_VM=local tools/ci/gotest.sh --shard 4/3 2>&1)"; then bad "gotest --shard 4/3 ran"
else ok "gotest --shard 4/3 is refused"; fi
if out="$(TEST_VM=local tools/ci/gotest.sh --shard 1/4 2>&1)"; then bad "gotest --shard 1/4 ran"
else ok "gotest --shard 1/4 is refused"; fi

echo
[ "$fails" = 0 ] && echo "select_test: all ok" || echo "select_test: $fails FAILED"
[ "$fails" = 0 ]