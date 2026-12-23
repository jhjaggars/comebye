# Day in the life: the end-to-end smoke

One script that does what the user and the agents actually do, on a throwaway hub, so a hardening change
that makes normal use hard fails here first. Every hardening slice must keep it green. It runs in CI
(`day-in-the-life` in `.github/workflows/ci.yml`, pre-submit with the browser smoke set and on every push to main)
and takes about 15 seconds after the build, plus up to a minute for step 8 (the hub's landed check follows the lander's push on its own schedule).

```sh
env -i HOME="$HOME" PATH="$PATH" tools/smoke/run.sh [OUT_DIR]   # from an agent pane: see below; needs go, node, npm, git, gpg and google-chrome (CHROME=/path to override)
SMOKE_HOLD=1 tools/smoke/run.sh   # leave the world up and print how to talk to it (for debugging a step by hand)
```

Screenshots (`N-name-390.png`, phone width), the hub's log and the stand-in herdr's land in `OUT_DIR`. A failed check
also writes `state-FAIL-N.txt`: the agents, the ledger, the to-dos and every prompt typed into each stand-in agent.

## What it does

| Step | What happens | Real or stand-in |
|---|---|---|
| setup | a coordinator runs; the user makes it the coordinator | stand-in agent, real hub role |
| 1 | the coordinator hands off a worker (own branch, real `git worktree`); the worker commits and reports; the hub types the finished notice into the coordinator's pane | stand-in agents, real hub, CLI and git |
| 2 | a second worker files a decision to-do with buttons; the user taps a choice **on the phone** (390px headless Chrome, the real Content-Security-Policy); the hub types the answer, labelled as the user's, into the worker and closes the item | same |
| 3 | the coordinator files "Land?", the user answers in the app, the coordinator runs `comebye land`; the worker is told, labelled as an agent's, and pushes to a **bare throwaway origin**; the hub sees it and the board and the app show it landed | same |
| 4 | the worker publishes a Page (the template, with a recorder); the user opens it in the viewer and every visible frame is in the app's theme (no flash); "Chat about this" starts a read-only `claude` helper and opens its conversation | the helper is a stand-in agent |
| 5 | park the idle second worker (pane closes, worktree, branch and session stay), resume it (new pane, same session, catch-up note), restart it (same pane, same flags) | stand-in agents |
| 6 | GPG unlock with a passkey: Chrome's virtual authenticator (PRF), real gpg in a throwaway `GNUPGHOME`, the real set-up item and card; the key then signs with no prompt | real gpg and CLI; reuses `tools/uitest/gpghelp.mjs` |
| 7 | as the coordinator: `comebye board`, `comebye log` and `comebye coordinator digest` show what happened | real CLI |
| 8 | a second host, `lab` (a peer with its own stand-in herdr, a clone whose push URL goes nowhere): a plan's set lets the user's answer land slice V1 only; two workers on `lab` build V1 and V2 and cannot push; `comebye land WORKER --via smoke` for V2 is refused with the reason; for V1 the hub records the approved commit and starts a lander on `smoke` (sonnet, the pinned template); the stand-in lander fetches, rebases, pushes to the bare origin and reports, and the hub shows V1 landed | stand-in agents and herdr, a real peer, real hub, CLI and git |
| 9 | a stand-in planner files a plan's slice table (`comebye plan slices`) and its set; the user submits it, which freezes the approved list; the shepherd's handoff of an unapproved slice and of one whose earlier slice has not landed are refused with the reason, the first slice goes; `plan show` and the plan card at 390px (dark and light, `9-plan-slices-390-*.png`) show each slice's state; the owner sends P1's worker back twice (`comebye plan sendback`): the worker gets one message, the second is refused and one question "Slice P1 failed twice" waits in To do (M8); then the hub keeps the plan's tracking issue: it creates it when the set is submitted (the planner's text and a checklist of P1 and P2), ticks P1 when the shepherd's landing of it is on the base with green CI, ticks P2 and closes the issue with its fixed comment when that lands; the stand-in `gh`'s log (`gh.log`) is the proof | stand-in agents and `gh`, real hub, CLI and app |
| 10 | one landing question per slice: a plan with a running shepherd (stand-in) and a worker on `lab` for slice V3; the shepherd runs `comebye land WORKER --ready --via smoke` and the hub files the one question (a second is refused, naming it); the user taps "Land it" **on the phone** (390px); the hub records the permission, starts the lander on `smoke` by itself, and only then tells the shepherd what it did; the stand-in herdr's log shows nothing was typed into either coordinator or the shepherd between the tap and the lander | stand-in agents and herdr, real hub, CLI, git and browser |
| 11 | a second plan's table has slices that wait for plan A's X1 (`PLAN:SLICE`), a date and a hub release; wrong references are refused with the reason; the shepherd's handoff is refused with what the slice still waits for; plan A's X1 lands (the coordinator relays the landing, the worker pushes), and the hub types ONE ready notice into each owner's pane (plan B's Q1, plan A's own X2), naming a host, with no pass after it; `comebye version --hub`; the plan card with waits at 390px (dark and light, `11-waits-390-*.png`) | stand-in agents, real hub, CLI and app |
| 12 | a dead shepherd and done meaning landed: the stand-in shepherd's pane is closed; after the grace time (the hub runs with `-agent-gone-after 10s`) the plan is back with the coordinator, who is told once, and one to-do offers a new shepherd; a worker whose pane is closed is told once; the user taps "Start a new shepherd" **on the phone** and it starts on `shepherd/<plan>-2`, told where the plan stands; one worker stops without a report and its pane is closed: the plan reads building until a fresh one reports (M11); the plan reads built after the last report, still built after one landing, done after the last; the new shepherd's report ends its loop; the plan card closed and opened, and the to-do, at 390px (`12-*.png`) | stand-in agents and herdr, real hub, CLI, git and browser |

`SMOKE_SCRIPT=sleep.mjs tools/smoke/run.sh` runs `sleep.mjs` instead (about two minutes, not in CI): a plan's shepherd that
sleeps. The stand-in herdr logs every prompt it is typed (`fakeherdr: prompt #N typed into ...`); the script checks that the
shepherd's pane gets none while the plan is quiet, exactly one (the member's finished notice) after a member reports, and
exactly one pass when a held slice's date passes.

## Real and stand-in, and why

- **Real:** the hub (the built `comebye`) and a second instance as its peer `lab` (step 8), the `comebye` CLI run as each agent (its pane id and the local agent token, so
  the agent role and the coordinator-only rules apply), git worktrees and the bare origin, gpg, headless Chrome.
- **Stand-in herdr:** `tools/smoke/fakeherdr`, a small stateful stand-in for herdr's socket API (workspaces, panes, agents,
  real `git worktree add`, the agent's `/exit`, session files). herdr is not installed on CI runners, so CI cannot use
  the real one; the script never touches a real herdr and never reads its config: the socket is a path under the run's
  temp directory. **No step uses a real herdr, claude or pi, locally or in CI.** `claude` and `pi` on the hub's `PATH`
  are stubs that only say "installed". (`tools/devserver` is the other fake: fixed agents for the browser checks.)
- **Stand-in `gh`:** `gh` on the hub's `PATH` is the logging stand-in of `internal/standin` (`tools/standin`): CI is green, the calls on a plan's tracking issue are answered and logged in `$tmp/gh.log`, and no call reaches GitHub. The repository's origin reads `https://github.com/smoke/proj.git` (git's `insteadOf` sends it to the bare throwaway origin).
- **Stand-in agents:** `day.mjs` plays every agent. It reads what the hub typed into each agent's pane (the brief, the
  notices, the relay, the land prompt) and does what a well-behaved agent does in answer. That keeps it deterministic and
  free; it does not test a model's judgment.

## Rules

- **No retries.** A wait polls a condition (`until`); nothing is run again to get a different answer. There are no known
  flakes here. If one turns up, document it where it is handled and in this file.
- **Fast:** the whole run, build included, is under a minute on a laptop; the budget is 5 minutes.
- **A usability regression is reported, not worked around.** If a hardening change blocks a step, the step fails; do not
  loosen the step. Say which step and what blocked it.
- The exit trap (`cleanup.sh`) stops a gpg-agent only for a `GNUPGHOME` inside the run's temp directory, and `GNUPGHOME` is set before
  anything that can fail, so an aborted run cannot end the user's real unlock. `cleanup_test.sh` checks the guard (it runs in CI).
- Everything lives under one temp directory (`HOME`, the hub's state, `GNUPGHOME`, the herdr socket, the repositories) and is
  removed at the end. CI sets `SMOKE_REQUIRE_GPG=1` so a runner without gpg fails step 6 instead of skipping it.

## Not covered yet

- Real herdr, claude and pi. A local-only mode that runs a throwaway `herdr --session <name>` (never the real config)
  would exercise herdr's own agent detection; it is not built.
