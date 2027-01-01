#!/usr/bin/env bash
# Which checks does a change need? Reads the changed paths (one per line) on stdin, or with --base REF
# from `git diff --name-only REF...HEAD`, and prints key=value lines (CI appends them to $GITHUB_OUTPUT):
#
#   lint=true|false         gofmt, vet, build, node --check, static checks, contrast (cheap: false only for docs)
#   docs=true|false         the docs job: go test ./internal/cli, whose docrefs test holds every `comebye …` line in
#                           docs/*.md, README.md, tools/steward/README.md and the pages skill to the spec (both tiers)
#   go=none|all|PKGS        pre-submit: Go packages to test (the ones touched and their importers)
#   scripts=...|all         pre-submit: browser scripts for the touched paths, besides the smoke set
#   smoke=true|false        pre-submit: the browser smoke set
#   day=true|false          pre-submit: the day in the life (tools/smoke/run.sh): whenever smoke is true, and for a change to
#                           internal/cli, which the browser smoke set does not reach but the day's handoff, report and land do
#   visual=true|false       the two-theme visual pass is needed
#   merge_go=true|false     merge: all Go tests
#   merge_browser=true|false  merge: all browser checks
#   go_shards=1|3           pre-submit: go-changed in 3 jobs when internal/server is among the packages (or go=all)
#   browser_parallel=true|false  pre-submit: run the browser checks as the merge tier's parallel jobs (drive and the rest
#                           parts), not the one serial smoke job: when scripts=all, or when the smoke set plus the extra
#                           scripts is estimated over SMOKE_MAX seconds (300) from tools/ci/browser-times.txt. The
#                           parallel jobs run every script, so nothing the smoke job would have run is left out
#                           (a visual script in the extras turns visual on, since the rest parts leave those out).
#
# The rule table is docs/test-tiers.md. A path that matches no rule means "everything", so a new directory
# costs a full run until it is added here. This script never runs fewer checks than the table says.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

if [ "${1:-}" = "--base" ]; then
  files="$(git diff --name-only "$2...HEAD")"
else
  files="$(cat)"
fi

go_all=false; go_pkgs=""; smoke=false; day=false; visual=false; scripts=""; lint=false; docs=false
merge_go=false; merge_browser=false; everything=false

add_script() { case " $scripts " in *" $1 "*) ;; *) scripts="$scripts $1";; esac; }
add_pkg() { case " $go_pkgs " in *" $1 "*) ;; *) go_pkgs="$go_pkgs $1";; esac; }
# Repo-wide lints: packages whose tests read every Go file in the repository (internal/report's TestNoOtherReportParsers
# reads every non-test Go file). Any such change runs them, without their importers (the files are read, not imported).
lint_pkgs=""

# The page's own scripts (web/X.js), read from web.Shell in web/assets.go (D3's one list; WEB_ASSETS names another copy, for
# select_test.sh): internal/vocab's blocks test reads them all together (web.PageSource), and one with no rule of its own
# below (each of the app's scripts in web/app/) gets the app's rule (app_rule).
page_scripts="$(sed -n '/^var Shell = \[\]string{/,/}/p' "${WEB_ASSETS:-web/assets.go}" | grep -o '"[^"]*\.js"' | tr -d '"' | grep -v '^vendor/' | sed 's|^|web/|' | tr '\n' ' ')"
[ -n "$page_scripts" ] || { echo "select.sh: no page scripts in web.Shell (${WEB_ASSETS:-web/assets.go})" >&2; exit 1; }
is_page_script() { case " $page_scripts " in *" $1 "*) return 0 ;; esac; return 1; }
# The app's script: smoke, the visual pass, the screens a whole-app change reaches, and the Go packages that read it.
app_rule() { lint=true; smoke=true; visual=true; add_script offline; add_script saved; add_script shell; add_script pullrefresh; add_script planfocus; merge_browser=true; merge_go=true; add_pkg ./web; add_pkg ./internal/server; add_pkg ./internal/pageskit; add_pkg ./internal/vocab; }

# The package a path belongs to: its first two components (internal/x, tools/x), so a testdata file or a
# subdirectory names the package that owns it, not a directory with no Go files.
pkg_of() { local a b rest; IFS=/ read -r a b rest <<< "$1"; echo "./$a/$b"; }

while IFS= read -r f; do
  [ -n "$f" ] || continue
  if is_page_script "$f"; then add_pkg ./internal/vocab; fi
  case "$f" in *_test.go) ;; *.go) lint_pkgs="./internal/report" ;; esac
  case "$f" in
    # Files that Go tests of OTHER packages read straight from disk (os.ReadFile("../../...")): they are not
    # imports, so the importer walk below cannot see them. tools/ci/reads_test.go finds every such read and fails
    # when the rule for the file does not run the reading package (or, for internal/cli, the docs job).
    docs/lifecycle.md) lint=true; merge_go=true; add_pkg ./internal/cli; add_pkg ./internal/server; add_pkg ./internal/ledger; add_pkg ./tools/docgen ;;
    # The docs with generated blocks (tools/docgen's test checks them), and the generator itself.
    docs/api.md|docs/setup.md) docs=true; lint=true; merge_go=true; add_pkg ./tools/docgen ;;
    docs/gen.go|tools/docgen/*) lint=true; merge_go=true; add_pkg ./tools/docgen ;;
    internal/playbook/*) lint=true; merge_go=true; add_pkg ./internal/playbook; add_pkg ./internal/server ;;
    internal/dialog/*) lint=true; merge_go=true; add_pkg ./internal/dialog; add_pkg ./internal/state; add_pkg ./internal/server ;;
    web/test/unlockinterop.mjs) lint=true; merge_browser=true; merge_go=true; add_script markdown; add_pkg ./internal/gpgunlock ;;
    tools/release/tag) lint=true; merge_go=true; add_pkg .; add_pkg ./internal/release ;;   # main.go embeds it
    tools/worker/testdata/*) lint=true; add_script fleetjourney; merge_browser=true; merge_go=true; add_pkg ./tools/worker; add_pkg ./internal/provision; add_pkg ./internal/server ;;
    # The provisioner example manifests have a Go test (deploy/kubernetes/provisioner/manifests_test.go): the Role's allow-list, the Secret lint, kustomize.
    # It reads the hub's statefulset.yaml too.
    deploy/kubernetes/provisioner/*|deploy/kubernetes/statefulset.yaml) lint=true; merge_go=true; add_pkg ./deploy/kubernetes/provisioner ;;
    # The holders' unit: main.go embeds it, and internal/server's stream tests read it.
    deploy/comebye-agents.service) lint=true; merge_go=true; add_pkg .; add_pkg ./internal/server ;;
    # The docs internal/cli's docrefs test reads (lifecycle.md, a design, it leaves out: its rule is above).
    docs/*.md|README.md|tools/steward/README.md) docs=true ;;
    # internal/cli's docsfacts test reads it beside docs/lifecycle.md.
    SECURITY.md) docs=true ;;
    # The pages skill: docrefs reads it, and internal/pageskit embeds it in the binary.
    internal/pageskit/SKILL.md) docs=true; lint=true; merge_go=true; add_pkg ./internal/pageskit ;;
    # The vendored files' list: web/app_test.go checks it against web/vendor.
    web/vendor/README.md) lint=true; merge_go=true; add_pkg ./web ;;
    # The handoff ledger's source: internal/cli's lifecycle test reads it beside docs/lifecycle.md.
    internal/server/handoff.go) lint=true; smoke=true; merge_browser=true; merge_go=true; add_pkg ./internal/server; add_pkg ./internal/cli ;;
    # The shepherd eval world (by hand, with a real model): its Go packages' tests, which need no model. Before the
    # "nothing to test" rule below: its cases' issue.md and its README are read by those tests (a case is loaded).
    tools/shepherdeval/*|tools/standin/*|tools/livecheck/attach.py) lint=true; merge_go=true; add_pkg ./internal/shepherdeval; add_pkg ./internal/standin ;;
    docs/*|*.md|LICENSE|.gitignore|.comebye.toml|deploy/*) ;;         # nothing to test (.comebye.toml: read from origin by the hub at land time)
    # CI scripts that no test job runs (the pre-landing run, the test-VM plumbing) or that only the lint job runs (the
    # selection itself, checked by select_test.sh there): lint. The rest of tools/ci (browser.sh, gotest.sh, the times,
    # the caps) shapes every test job, so it runs everything below.
    tools/ci/prelanding.sh|tools/ci/select.sh|tools/ci/select_test.sh|tools/ci/reads_test.go|tools/ci/remote.sh|tools/ci/remote_test.sh|tools/ci/prefer-vm.sh|tools/ci/temps.sh)
      lint=true ;;
    .github/*|go.mod|go.sum|tools/uitest/package.json|tools/uitest/package-lock.json|tools/uitest/run.sh|tools/uitest/lib.mjs|tools/ci/*)
      everything=true ;;
    web/themes.js) lint=true; smoke=true; visual=true; merge_browser=true; merge_go=true; add_pkg ./internal/pageskit ;;
    web/sidepanel.js) lint=true; smoke=true; add_script paneljourney; add_script pagechat; add_script chatstrip; add_script offline; add_script saved; add_script shell; add_script planfocus; merge_browser=true; merge_go=true; add_pkg ./web ;;
    web/test/*) lint=true; add_script markdown; merge_browser=true ;;
    web/sw.js|web/index.html|web/manifest.webmanifest) lint=true; smoke=true; visual=true; add_script shell; add_script offline; add_script saved; add_script pullrefresh; merge_browser=true; merge_go=true; add_pkg ./web; add_pkg ./internal/server; add_pkg ./internal/pageskit ;;
    # Every file in web/ has a rule of its own above web/* (select_test.sh checks): the generic rule is for a new file, and
    # a page script (in web.Shell: each of web/app/*.js, and a new one) gets the app's rule there.
    # The keyboard layer: the palette and shortcut sheet (drive's keyboard group), the keys-only scripts, the shell cache,
    # and planfocus (Ctrl K's Plans…).
    web/keys.js) lint=true; smoke=true; add_script toolkeys; add_script coordnav; add_script shell; add_script planfocus; merge_browser=true; merge_go=true; add_pkg ./web ;;
    # Voice input: stt.js loads on every page (and is in the shell cache); the worker and its engine only in stt.
    web/stt.js) lint=true; smoke=true; add_script stt; add_script shell; merge_browser=true; merge_go=true; add_pkg ./web ;;
    web/stt-worker.js|web/vendor/transformers.bundle.js) lint=true; add_script stt; merge_browser=true; merge_go=true; add_pkg ./web ;;
    # The GPG unlock and passkey crypto: both scripts, the shell cache, and the Go interop test that runs it in Node.
    web/unlockcrypto.js) lint=true; smoke=true; add_script gpgunlock; add_script passkeys; add_script shell; merge_browser=true; merge_go=true; add_pkg ./web; add_pkg ./internal/gpgunlock ;;
    web/favicon.svg|web/icon-192.png|web/icon-512.png) lint=true; add_script shell; merge_browser=true; merge_go=true; add_pkg ./web ;;
    web/app_test.go|web/assets_test.go|web/crossfile_test.go) lint=true; merge_go=true; add_pkg ./web ;;
    # The shell cache's list and the files that define the app version (web.Shell, web.VersionFiles); web.Shell is also
    # the page's scripts, which internal/vocab's blocks test reads.
    web/assets.go) lint=true; smoke=true; add_script shell; merge_browser=true; merge_go=true; add_pkg ./web; add_pkg ./internal/vocab ;;
    # Markdown in every chat: the markdown test and the shell cache. Code highlighting is the side panel's; diagrams are Pages'.
    web/vendor/marked.umd.js|web/vendor/purify.min.js) lint=true; smoke=true; add_script markdown; add_script shell; merge_browser=true; merge_go=true; add_pkg ./web ;;
    web/vendor/hljs/*) lint=true; add_script paneljourney; add_script markdown; merge_browser=true; merge_go=true; add_pkg ./web ;;
    web/vendor/mermaid.min.js) lint=true; add_script pagesjourney; merge_browser=true; merge_go=true; add_pkg ./web ;;
    web/vendor/LICENSE-*) ;;                                           # licence texts: nothing to test
    # What the binary embeds, and how: everything the generic rule runs, plus the shell cache.
    web/embed.go) lint=true; smoke=true; visual=true; add_script shell; merge_browser=true; merge_go=true; add_pkg ./web; add_pkg ./internal/server; add_pkg ./internal/pageskit ;;
    # The hub's summaries on Status: the app's rule, and their own script.
    web/app/summaries.js) app_rule; add_script summaries ;;
    web/*) if is_page_script "$f"; then app_rule
           else lint=true; smoke=true; visual=true; merge_browser=true; merge_go=true; add_pkg ./web; add_pkg ./internal/server; add_pkg ./internal/pageskit; fi ;;
    # tools/docgen reads main.go's flags for docs/setup.md's flag table.
    main.go|announce.go|main_test.go) lint=true; smoke=true; merge_browser=true; merge_go=true; add_pkg .; add_pkg ./tools/docgen ;;
    # Push approvals (#3 slice 5b/5c): the card's script too.
    # OpenClaw sessions as agents: the package, the hub's routes for them, the fake gateway, and their browser check.
    internal/openclaw/*|internal/openclaw/openclawtest/*|internal/server/openclaw.go|internal/server/openclaw_test.go|tools/devserver/openclaw.go)
      lint=true; add_script openclaw; merge_browser=true; merge_go=true; add_pkg ./internal/openclaw/...; add_pkg ./internal/server ;;
    # GPG unlock: the hub's routes and watch, the user-only gate in front of lock, reset and remove-passkey
    # (deploygate.go's permit), the passkeys they unlock with, and the CLI's comebye gpg and comebye passkeys. The
    # browser check that drives them end to end is gpgunlock (passkeys for the passkey routes); the generic
    # internal/server and internal/cli rules below would not run it.
    internal/server/gpg.go|internal/server/gpgwatch.go|internal/server/deploygate.go)
      lint=true; smoke=true; add_script gpgunlock; merge_browser=true; merge_go=true; add_pkg ./internal/server ;;
    internal/server/passkeys.go)
      lint=true; smoke=true; add_script gpgunlock; add_script passkeys; merge_browser=true; merge_go=true; add_pkg ./internal/server ;;
    internal/cli/gpg.go|internal/cli/passkeys.go)
      lint=true; day=true; add_script pagesjourney; add_script starters; add_script gpgunlock; merge_browser=true; merge_go=true; add_pkg ./internal/cli ;;
    internal/server/pushgate.go|internal/server/pushgate_test.go) lint=true; smoke=true; add_script pushcard; merge_browser=true; merge_go=true; add_pkg ./internal/server ;;
    internal/server/requests.go|internal/server/claudetrust.go|internal/server/stream.go|internal/server/streampark.go|internal/server/streamreset.go|internal/todo/request.go)
      lint=true; smoke=true; add_script streamasks; add_script takeover; add_script streampark; add_script streamcoord; add_script streampi; merge_browser=true; merge_go=true; add_pkg "$(pkg_of "$f")" ;;
    # The shepherd's rules: internal/cli's docrefs test checks every command they name.
    internal/server/testdata/shepherd_rules.txt) lint=true; smoke=true; merge_browser=true; merge_go=true; add_pkg ./internal/server; add_pkg ./internal/cli ;;
    internal/server/*|internal/herdr/*|internal/agent/*|internal/state/*)
      lint=true; smoke=true; merge_browser=true; merge_go=true; add_pkg "$(pkg_of "$f")" ;;
    internal/pageskit/*) lint=true; smoke=true; add_script pagesjourney; add_script starters; merge_browser=true; merge_go=true; add_pkg ./internal/pageskit ;;
    internal/fleet/*) lint=true; add_script peers; add_script testruns; merge_browser=true; merge_go=true; add_pkg ./internal/fleet ;;
    internal/testruns/*) lint=true; add_script testruns; merge_browser=true; merge_go=true; add_pkg ./internal/testruns; add_pkg ./internal/fleet ;;
    tools/worker/*|internal/provision/*) lint=true; add_script fleetjourney; merge_browser=true; merge_go=true; add_pkg "$(pkg_of "$f")"
      # internal/server's tests read the provision and tools/worker golden files and testdata
      add_pkg ./internal/provision; add_pkg ./internal/server ;;
    internal/cli/*) lint=true; day=true; add_script pagesjourney; add_script starters; merge_browser=true; merge_go=true; add_pkg ./internal/cli ;;
    # `comebye api`'s module: the cli runs it, internal/server's golden test checks the generated records.
    # internal/vocab's blocks test reads the module's marked status blocks.
    internal/apipy/*) lint=true; merge_go=true; add_pkg ./internal/apipy; add_pkg ./internal/cli; add_pkg ./internal/server; add_pkg ./internal/vocab ;;
    internal/usage/*) lint=true; add_script usage; merge_browser=true; merge_go=true; add_pkg ./internal/usage ;;
    # The summariser: a library with no caller yet, Go tests only (its live tests are opt-in).
    internal/summary/*) lint=true; merge_go=true; add_pkg ./internal/summary ;;
    internal/release/*|internal/upgrade/*) lint=true; add_script releaseauto; merge_browser=true; merge_go=true; add_pkg "$(pkg_of "$f")" ;;
    # The day-in-the-life smoke (tools/smoke) runs whenever the browser smoke set does (see ci.yml); its own files run it.
    # What a streamed claude asks, answered in the browser: the driver and the hub's side of it.
    internal/driver/pi/*) lint=true; add_script streampi; merge_browser=true; merge_go=true; add_pkg ./internal/driver/... ;;
    internal/driver/held/*) lint=true; add_script streamasks; add_script takeover; add_script streampark; add_script streamcoord; add_script streampi; merge_browser=true; merge_go=true; add_pkg ./internal/driver/... ;;
    internal/driver/claude/*) lint=true; add_script streamasks; add_script takeover; add_script streampark; add_script streamcoord; merge_browser=true; merge_go=true; add_pkg ./internal/driver/... ;;
    tools/smoke/*) lint=true; smoke=true; merge_browser=true; merge_go=true; add_pkg ./tools/smoke/fakeherdr; add_pkg ./tools/smoke/fakeclaude; add_pkg ./tools/smoke/fakepi; add_pkg ./internal/driver ;;
    # The helper the GPG scripts share: both of them, and (through tools/smoke/day.mjs) the day in the life.
    tools/uitest/gpghelp.mjs) lint=true; smoke=true; merge_browser=true; add_script gpgunlock ;;
    # The push fixture: the push approval card's script.
    tools/uitest/pushfix.mjs) lint=true; smoke=true; merge_browser=true; add_script pushcard ;;
    # The journeys' runner: every journey (#139 slice 6).
    tools/uitest/journey.mjs) lint=true; smoke=true; merge_browser=true; for j in tools/uitest/?*journey.mjs; do add_script "$(basename "$j" .mjs)"; done ;;
    # A journey's part (NAME.part.mjs): the journey that lists it.
    tools/uitest/*.part.mjs)
      lint=true; smoke=true; merge_browser=true; b="$(basename "$f" .part.mjs)"
      j="$(grep -l "\"$b\"" tools/uitest/?*journey.mjs | head -1 || true)"; if [ -n "$j" ]; then add_script "$(basename "$j" .mjs)"; else everything=true; fi ;;
    # The shell cache's script: web's assets test compares its SHELL block with web.Shell.
    tools/uitest/shell.mjs) lint=true; smoke=true; merge_browser=true; add_script shell; merge_go=true; add_pkg ./web ;;
    tools/uitest/*.mjs)
      lint=true; smoke=true; merge_browser=true
      b="$(basename "$f" .mjs)"; add_script "$b"; case "$b" in shapes|appearance|starters|depth|gradients|landscape|empties|contrast|tokens|static) visual=true;; esac ;;
    tools/uitest/*|tools/devserver/*) lint=true; smoke=true; merge_browser=true ;;
    # A leaf Go package: nothing the browser scripts reach (they go through the hub), so Go tests only.
    internal/*/*.go|internal/*/*/*) lint=true; merge_go=true; add_pkg "$(pkg_of "$f")" ;;
    tools/genicon/*) lint=true; merge_go=true; add_pkg "$(pkg_of "$f")" ;;
    # No Go files: node --check and the static checks only.
    tools/demo/*|tools/release/*|tools/stt/*|tools/livecheck/*) lint=true ;; # livecheck needs a real herdr: run by hand
    *.go) lint=true; merge_go=true; add_pkg . ;;
    *) everything=true ;;                                             # unknown: run everything
  esac
done <<< "$files"

if $everything; then
  echo "lint=true"; echo "docs=true"; echo "go=all"; echo "scripts=all"; echo "smoke=true"; echo "day=true"; echo "visual=true"
  echo "merge_go=true"; echo "merge_browser=true"; echo "go_shards=3"; echo "browser_parallel=true"; exit 0
fi

# The smoke job's estimated script time: its own set (drive's smoke groups, pagesjourney's pages part, usage, peers: about 130 s on a
# runner) plus each extra script's time in browser-times.txt (30 s when not listed). Over SMOKE_MAX, the parallel
# jobs finish sooner (about 4 min), so a pull request with many extras no longer waits 20 minutes on one job.
SMOKE_BASE=130; SMOKE_MAX="${SMOKE_MAX:-300}"
browser_parallel=false
if [ -n "$scripts" ]; then
  est="$(for s in $scripts; do echo "$s"; done | awk -v base="$SMOKE_BASE" '
    NR == FNR { if ($1 !~ /^#/ && NF >= 2) t[$1] = $2; next }
    $1 == "drive" || $1 == "pagesjourney" || $1 == "usage" || $1 == "peers" { next }
    { base += ($1 in t) ? t[$1] : 30 }
    END { print base }' tools/ci/browser-times.txt -)"
  if [ "$est" -gt "$SMOKE_MAX" ]; then
    browser_parallel=true
    for s in $scripts; do case " shapes appearance starters depth gradients landscape " in *" $s "*) visual=true;; esac; done
  fi
fi

# Importers: a changed package's tests are not enough, so add every package that imports it.
go_out="none"
if [ -n "$go_pkgs" ] || [ -n "$lint_pkgs" ]; then
  affected="$go_pkgs"
  if command -v go >/dev/null 2>&1; then
    mod="$(go list -m)"
    all="$(go list -f '{{.ImportPath}} {{join .Deps " "}}' ./... 2>/dev/null || true)"
    for p in $go_pkgs; do
      imp="$mod/${p#./}"; [ "$p" = . ] && imp="$mod"
      while read -r pkg deps; do
        case " $deps " in *" $imp "*) affected="$affected ./${pkg#"$mod"/}";; esac
      done <<< "$all"
    done
  fi
  go_out="$(for p in $affected $lint_pkgs; do echo "$p"; done | sed 's|^\./\.$|.|;s|^\./'"${mod:-x}"'$|.|' | sort -u | tr '\n' ' ' | sed 's/ $//')"
fi

echo "lint=$lint"
echo "docs=$docs"
echo "go=$go_out"
echo "scripts=$(echo $scripts)"
echo "smoke=$smoke"
[ "$smoke" = true ] && day=true
echo "day=$day"
echo "visual=$visual"
echo "merge_go=$merge_go"
echo "merge_browser=$merge_browser"
case " $go_out " in *" ./internal/server "*) echo "go_shards=3" ;; *) echo "go_shards=1" ;; esac
echo "browser_parallel=$browser_parallel"
