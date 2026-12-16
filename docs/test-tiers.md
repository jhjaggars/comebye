# Test tiers

comebye's tests run in three tiers so that the free GitHub runners do the right amount of work at the right
time. The plan, with the measurements behind it, is the Page "Test tiers plan" in the Pages screen.

| Tier | Trigger | What runs | Target | A failure blocks |
|---|---|---|---|---|
| Pre-submit | a pull request | lint; `go test -race` of the packages the change touches and their importers; the browser smoke set (dark, ~160 checks, about 2 min); the scripts for the paths touched (a change that needs every script, such as one to CI or the driver, or whose smoke set plus extra scripts is estimated over 5 min from `tools/ci/browser-times.txt`, runs the merge tier's parallel browser jobs instead); `go test` in 3 jobs (`internal/server` in 2 halves, the rest beside them) when `internal/server` is among the packages | 3.5 min (4 when `internal/server` changed) | merging the pull request |
| Merge | a push to main (or `gh workflow run CI --ref BRANCH`) | what `tools/ci/select.sh` picks for the pushed change (`merge_go`, `merge_browser`): a docs-only change runs the docs job alone, a leaf Go package its tests and its importers'; most code changes run all of: lint; all Go in 3 parts; every browser script once (dark), as a `drive` job and the `rest` scripts in 7 parallel parts; the visual pass in dark and light, 2 parts each | 4 min | the next release of that commit (and the landing queue reads it) |
| Release | a `v*` tag | the gate (below), govulncheck, the 4 builds, then the publish | 2 min | nothing: it publishes |

The **day in the life** (`tools/smoke/run.sh`, about 15 seconds after the build) is one more job in the pre-submit tier
(with the browser smoke set) and in the merge tier: handoff, report, a to-do answered on a phone, landing to a
bare origin, a Page and its chat, park, resume, restart, GPG unlock and the coordinator's board, log and digest, on a
throwaway hub with stand-in agents. It is the guard for hardening: a slice that makes normal use hard turns it red.
See `tools/smoke/README.md`.

Workers land by fast-forward after the **changed tier** on their own machine: `tools/ci/prelanding.sh`, this
repository's land check (`land_check` in `.comebye.toml`, which the land prompt names). CI runs the merge tier after
the push (for most code, all Go and every browser script; only what `select.sh` picks), so a landing runs nothing more. Put the block it prints in the landing report. The worker keeps its landing
slot while CI runs on its pushed commit; if CI fails it reruns the failed jobs once (`gh run rerun ID --failed`), and if
it is still red it reverts its own commits at once (plain `git revert`, fast-forward push) and reports what failed. `--full` is for a change
`select.sh` cannot judge, or by hand.

Every tier but the release also runs the **private-names** check, whatever changed (docs included): no tracked file
names one of the owner's hosts, logins or internal services. The list is a secret of hashes, so a fork skips it;
see "Private names" in `CONTRIBUTING.md`.

## Which checks does a change need?

`tools/ci/select.sh` reads the changed paths and prints what to run. Docs-only changes run only the **docs** job
(`go test ./internal/cli`, about a second of tests, on pull requests and pushes alike) when a Go test reads the doc:
`docs/*.md`, `README.md`, `tools/steward/README.md` and `internal/pageskit/SKILL.md` (the pages skill also runs its
own package's tests, since the binary embeds it), whose `comebye …` lines internal/cli's docrefs test holds to the
spec; other docs run nothing. A leaf Go
package runs its tests and its importers', no browser; anything under `internal/server`, `main.go` or `web/`
runs the browser too; a path it does not know runs everything. Try it:

```sh
git diff --name-only origin/main... | tools/ci/select.sh
```

`tools/ci/select_test.sh` (in the lint job) checks a few of its answers, and that the browser parts hold every script once.
`tools/ci/reads_test.go` (`go test ./tools/ci`, in the lint job too) finds every file a Go test reads from outside its
own directory (`os.ReadFile("../../docs/x.md")`, a glob, a `filepath.Join("..", …)`), which the importer walk cannot
see, and fails when `select.sh` given that file does not run the reading package (or, for internal/cli, the docs job).

The merge tier is full except for docs-only and leaf-Go-only changes. The pre-submit tier uses the whole table
(`tools/ci/select.sh` has it, one rule per path pattern). A rule never runs fewer checks than the table says, and
the merge tier runs all Go and every browser script for every path whose rule asks for them (most code), so a wrong
pre-submit rule is caught on the next push to main. A path whose rule runs less (docs, a leaf Go package) runs only
that on the push too.

## Running a suite locally

```sh
tools/ci/prelanding.sh           # the changed tier, with a block for the landing report (below)
tools/ci/prelanding.sh --full    # every check: go test -race ./... and tools/uitest/run.sh in both schemes
tools/ci/browser.sh changed      # what a pull request would run for your changes (committed or not) against origin/main
tools/ci/browser.sh smoke        # ~160 checks covering every screen, about 2 min
tools/ci/browser.sh drive light  # drive.mjs in the light scheme
tools/ci/browser.sh rest dark "" 2/7  # part 2 of 7 of the rest scripts (what one CI job runs)
tools/ci/browser.sh parts rest 7      # which scripts each of those parts runs (runs nothing)
tools/ci/browser.sh full         # everything, one scheme (tools/uitest/run.sh runs both)
tools/ci/gotest.sh --shard 1/3   # a third of the Go work (CI's part 1: half of internal/server)
SCRIPTS="sidepanel peers" tools/uitest/run.sh   # just these scripts
SHOTS=1 tools/uitest/run.sh      # a screenshot after every drive.mjs check (otherwise only failed ones)
UITEST_PROFILE=/tmp/p.txt tools/ci/browser.sh rest  # also log each Chrome start, for profiling
```

Several suites on one machine need different bases: `PORT=24741 tools/uitest/run.sh`.

`tools/ci/prelanding.sh` runs the **changed tier** for the branch against `BASE` (default `origin/main`), from what
`select.sh` says for its changed paths (committed or not): gofmt, `go vet ./...`, `node --check` and the static checks
always (plus `select_test.sh` and `remote_test.sh` when `tools/ci` changed); `go test -race` of the `go=` packages (the
touched ones and their importers; none for docs), and `go test ./internal/cli` when it says `docs=true` and the
`go=` list does not hold it; `go test ./tools/ci` when `tools/ci` or a test changed; `browser.sh changed` in dark (the smoke set plus the mapped scripts,
nothing for docs or a leaf Go package, every script when `select.sh` says all); and the visual scripts in both schemes
when it says `visual=true`. It prints the tier, the scripts and an estimate from `browser-times.txt` first, and ends
with a block for the landing report. `--full` runs the whole suite instead. On a 16-core machine with `go test -p 4`
and a warm build cache, `go test -race` of a web change's set (`.`, `./internal/server`, `./web`) took about 3 minutes,
and of an `internal/cli` change's (`.`, `./internal/cli`) under one (Dec 2026).

`PARALLEL=2 tools/ci/browser.sh rest` runs the rest parts at once (each on its own servers and ports, inside the one
memory cap): the wall time drops to about the longest part's. It is serial unless asked, because it loads the machine
more; keep it to 2 to 4 and never beside another heavy suite.

## Keeping the browser suites fast

Where the time went, and the rules that keep it from coming back:

- **A wait that times out must fail the check.** `waitForFunction(…, { timeout: 40000 }).catch(() => {})` or an
  optional `click().catch(() => {})` on something that is not there spends its whole timeout on every run, silently
  (wakepolish spent 86 s of its 122 s that way; reviewcard 30 s; tododeeplink 32 s). Check for the element first
  (`if (await loc.count())`), or let the wait throw.
- **One Chrome per script.** `launch()` in `tools/uitest/lib.mjs` starts Chrome once per process and gives each call a
  fresh context (its own cookies, storage and permissions); `browser.close()` closes that context.
- **Wait for the app, not the clock.** `settled(page)` in `tools/uitest/lib.mjs` waits until the app says it is
  settled: no fetch in flight, no redraw pending, no finite animation running. It is a test-only signal in
  `web/app.js` (`window.__cb`, `<html data-settled>`), on only when lib.mjs's `launch()` sets its flag, so a user's
  app is unchanged. `clickStable` and `readInPage` wait for it first. A fixed sleep is only for a wait that is the
  point of the check (nothing may happen in that time, an undo window, a rate limit), and says so in a comment.
- **Slow down only what is under test.** pagetheme throttles the network after the app has loaded, and its heavy Page
  is as heavy as the check needs (its load comes seconds after the first paint), not more.
- **`-test-mode` shortens waits that only exist for real fleets:** the app polls every 300 ms, and a peer that is down
  is retried every 2 s at most (not 30 s), so a worker that starts is seen at once.
- **Journeys share a set-up.** A journey (`navjourney`, `pagesjourney`, `pagereplyjourney`, `paneljourney`,
  `fleetjourney`) runs several parts (`NAME.part.mjs`, each once a script of its own) one after the other in one
  process, so they share one Chrome and the hub run.sh started for it (`tools/uitest/journey.mjs`). A part keeps its
  checks and their names; `PARTS="a b"` runs only those parts. A new check for one of these areas goes into its part.
- `UITEST_PROFILE=FILE` logs every Chrome start; the `== script NAME: N s` lines give each script's time.

## Sharding the browser job

`tools/ci/browser.sh rest dark OUT I/N` runs part I of N. The parts are balanced by `tools/ci/browser-times.txt`
(each script's seconds; an unlisted script counts 30), so a new script lands in some part with no list to edit.
Every script prints `== script NAME: N s` when the next one starts: when the parts drift apart, copy those numbers
from a CI log into the file. `ci-status` is still the one required check; it waits for all the parts.

## Heavy local runs are capped

`tools/ci/gotest.sh`, `tools/ci/browser.sh`, `tools/uitest/run.sh` and `tools/ci/flakes.sh repeat` re-run themselves inside `tools/ci/capped.sh`: `systemd-run --user --scope -p MemoryMax=N -p MemorySwapMax=0`, so a runaway run is killed by the kernel instead of freezing the machine. N is the lower of 40% of RAM and 24G; `CAP_MEM=8G` sets it, `CAP_MEM=off` disables it. Without user systemd (a container, a runner) the command runs uncapped and one line says so. On CI (`CI` or `GITHUB_ACTIONS` set) nothing changes.

Locally, parallelism is bounded too (`tools/ci/jobs.sh`): `JOBS` for `flakes.sh repeat` defaults to min(4, cores/4); a larger `JOBS` is lowered to cores/2 unless `JOBS_FORCE=1`; `go test -p` is capped at cores/2 (`GOTEST_P=n`). **Do not run two heavy suites at once** (two `repeat` runs, or `repeat` beside a `-race` loop): each is capped alone, but two together can still starve the machine. `tools/ci/capped_test.sh` checks the wrapper (an allocator over the cap is killed, the fallback path, the JOBS rules). To keep a heavy suite off this machine altogether, run it on a worker VM with `tools/ci/remote.sh HOST SUITE…` (see [workers](workers.md#running-a-suite-on-a-worker-toolsciremotesh)). With a test VM configured (`~/.config/comebye-worker/test-vm`), `browser.sh`, `flakes.sh repeat`, `gotest.sh` for the whole set and `prelanding.sh` go there by themselves and fall back to this machine, with one line, when it does not answer; `TEST_VM=local` keeps a run here (see [workers](workers.md#the-test-vm-by-default)).

## Test mode

`comebye serve -test-mode` (off by default; `run.sh` and `dev.sh` set it; never on a real hub) makes the app poll
every 300 ms (the side panel every 1 s) instead of every 3 to 20 s, and lifts the per-minute limits of the to-do list,
page publishing and approvals. It also runs the hub's background loops on a clock of seconds, turns automatic
rollouts off by default, lets passkeys and GPG unlock use a localhost origin, and offers a test approval action;
`comebye serve -h` lists it all. The browser checks wait for conditions, not for the app's own timers.

## No flaky list, no warnings

A check that fails fails the run. There is no list of checks allowed to fail, no automatic retry (it hides the
cause), and no step that only warns: a CI check either fails the build or is removed. A flaky check is fixed (wait on
the condition the next step needs) or deleted.

## Finding a new flake

To find a flaky check, run a script (or all of them) several times by hand and look at what fails only sometimes:

```sh
tools/ci/flakes.sh repeat 5 navjourney reviewcard   # these two, five runs each, 4 at a time (JOBS=n changes it)
tools/ci/flakes.sh repeat 3                         # every script run.sh knows
```

It prints `FLAKY script / check: failed k of N` for a check that failed in some runs and not all (exit 1), and `BROKEN` for one
that failed every time. Slow runners are mimicked locally with `taskset -c 0,1` plus a few busy loops on those cores. It runs by hand only, not in CI. The cause is nearly always a wait on a fixed time or on
state the app refreshes underneath the test: wait on the condition that the next step needs instead.

## Releasing

The Release workflow checks the tagged commit itself, and each of these fails the
release: `tools/ci/releasegate.sh` finds no green push CI run on the commit, so `go vet` and `go test -race` run
(with a green run they are skipped); `govulncheck` (the newest advisory database); the 4-target build. There is no
force input: a failure is fixed and the workflow re-run (by hand from the Actions tab with the tag, if the tag exists).
