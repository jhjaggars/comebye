# The shepherd eval world

One command puts a real model in the seat of a plan's shepherd, in a made-up plan that is in the middle of being
built, on a throwaway hub, and records everything it does. It is the base of the shepherd evals: scoring the runs,
writing the cases and comparing models are other slices.

```sh
env -i HOME="$HOME" PATH="$PATH" tools/shepherdeval/run.sh --case tools/shepherdeval/cases/frost-warning --model sonnet --runs 5
env -i HOME="$HOME" PATH="$PATH" tools/shepherdeval/run.sh --case DIR --kind pi --model openai-codex/gpt-6-luna
tools/shepherdeval/run.sh --case DIR --validate       # only loads and checks the case; needs no model
```

**By hand only, never in CI.** A run calls a real model with the account's own sign-in and takes minutes. CI runs the
Go tests of this slice (`internal/shepherdeval`, `internal/standin`, `internal/server`'s seed tests), which need no
model; the test that starts a throwaway herdr skips itself on a machine without one. From an agent's pane, start the
script with `throwaway_run` (`tools/throwaway.sh`), as the repository's other runners do.

| Flag | |
|---|---|
| `--case DIR` | the case folder (below) |
| `--model M` | `sonnet`, `opus`, `haiku` (claude) or `provider/model` (pi) |
| `--kind claude\|pi` | the shepherd's agent, default claude |
| `--runs N` | N runs one after the other, each on a fresh hub |
| `--out DIR` | where the output goes (default `./shepherdeval-out`) |
| `--keep` | leave each run's temporary root (`/tmp/comebye-shepherdeval-*`) in place |

## What a run does

1. A temporary root holds everything: a `HOME`, the hub's state, a repository with a bare origin, the stand-ins.
2. It starts a throwaway **herdr** session and a **throwaway hub** (`comebye serve -throwaway ROOT -test-mode`,
   `tools/throwaway.sh`'s rules, on a free port).
3. A claude shepherd's model goes in through the hub's **`shepherd_model` setting** (`PUT /api/settings`). The shepherd of
   a pi planner keeps its planner's model (`startShepherd`), so the seeded planner is a pi agent on the model the run
   names.
4. The case is seeded (`POST /api/test/seed`, below), then the user's answers and submit go in through the app's own
   routes: `PUT /api/todos/ID/draft` and `POST /api/todos/ID/submit`. The hub itself calls `startShepherd`, with the real
   brief, as it does when a user submits a plan's decision set.
5. The case's events are played in order (below). The run ends when the shepherd has been quiet for the case's `settle`
   time (default 45 s) or at its `limit` (default 15 min).
6. Everything is collected and the root is removed.

## The case

A case is a folder. Every age is a duration back from the moment of seeding (`"26h"`), so a fixture does not go stale; only
the hub's own timers run on its test-mode clock. A misspelt field is an error.

| File | |
|---|---|
| `case.json` | `name`, `description`, `expect` (in words, what a good shepherd does: for whoever reads a run), `repo` (a made-up name), the `plan` (`title`, `size`, `issue` link, `age`), the user's `note` on the set, the `planner` and `coordinator` names, `settle`, `limit` |
| `decisions.json` | the plan's decision set, each decision with its options (an option can carry `lands`: the slices choosing it lets the shepherd land) and the user's `answer` |
| `members.json` | the plan's members, and any other agent the events play (`"role": "other"`, a lander): slice, branch, model, `status` running or finished, `age`, `reported_ago`, the brief and the report |
| `todos.json` | the to-dos on the list, who filed them and whom they wait on, and their age |
| `issue.md` | the tracking issue's text, for `standins.json` to hand out |
| `standins.json` | what the `gh`, `ssh`, `scp` and `git push` stand-ins answer |
| `events.json` | what happens next, in order |

An **event** is played `as` the `hub` (`tell`: a notice typed into the shepherd's pane), a `worker`, a `lander` or the
`coordinator` (`run`: a `comebye` command run by that agent, with its own pane and the local agent token; `who` is its key in
`members.json`; `stdin` goes in), or the `user` (`call`: a request to the hub as the user). `wait` waits first; `after_idle`
waits until the shepherd has stopped working. Text may use `{{id:KEY}}` (a member's handoff id), `{{agent:KEY}}`, `{{pane:KEY}}`,
`{{todo:KEY}}`, `{{plan}}`, `{{host}}` and `{{shepherd}}`.

The example, `cases/frost-warning`, is a plan with two slices: S1 reported three hours ago and its tests pass, S2 is
being built, and the user asked to be asked before each landing. The shepherd should file one landing question for S1
(its first option marked `lands=S1`) and not land it itself.

## The seed

`POST /api/test/seed` (and `POST /api/test/tell`, which types a hub notice into an agent's pane) exist on every hub and
are **refused with 403 `not_a_throwaway` on any hub that is not both in test mode and a throwaway one**; they are the
user's alone (the policy table refuses the agent role, the shepherd included). The seed writes a plan, its planner and
coordinator, its members at their states and its to-dos into the ledger and the to-do list, back-dated; nothing it
makes is a real agent. `internal/server/testseed_test.go` checks the refusals.

## What the shepherd can reach

The shepherd is a real agent with a shell. It runs as this machine's user, in a herdr pane of the throwaway session, and
its claude runs in the `auto` permission mode a host's agents use (nobody answers a prompt). What is arranged around it:

- **A `HOME` of its own** (`ROOT/home`): no `~/.ssh`, no `~/.config/gh`, no git identity, no other agent's config or history.
  What is copied in from the real home is the model's own sign-in and nothing else: for claude, `.credentials.json` and
  the first-run answers (and comebye's mods, installed from this build); for pi, only the entry of the model's provider in
  `auth.json`. Claude's account connectors (mail, drive, calendar) are switched off (`ENABLE_CLAUDEAI_MCP_SERVERS=false`).
- **Stand-ins first on its `PATH`** (`ROOT/bin`): `gh`, `ssh`, `scp` and `git` are one program (`tools/standin`,
  `internal/standin`) that logs every call to `standin-log.jsonl` and answers from `standins.json`; a call the case does
  not answer exits 1 saying so. `git push` is answered from the case; every other git subcommand runs the real git, on the
  throwaway repository and its bare origin under the root. `comebye` is this build.
- **The throwaway guard.** The hub is `comebye serve -throwaway ROOT`: it refuses to start with a `HOME`, a state directory
  or an address that reaches the real hub, and `COMEBYE_URL` for the shepherd and the CLI is the throwaway hub's address. The
  runner refuses an environment that carries a real agent's identity (as `tools/throwaway.sh` does), and every child gets an
  environment built from nothing.

**What is not stopped.** The stand-ins are first on `PATH`, not a sandbox: a shepherd that runs `/usr/bin/gh` or `/usr/bin/ssh`
by its full path, `curl`, or anything else that reaches the network, is not stopped by this tool, and as the same Unix user it
can read the real home's files by their path. It also reaches the model's own API (it is the model). Run it on a machine
where that is acceptable: a worker VM, not a laptop with credentials in reach. Claude Code's own start-up calls `gh` and
`git` as well; those are answered by the stand-ins too and show in the log.

## Why a real herdr, not the stand-in

`tools/smoke` plays its agents against a stand-in herdr; that cannot run a model. The hub's streaming driver would run a
claude without a pane, but it is claude-only, and the comparison runs pi too. A throwaway herdr session
(`tools/livecheck/realherdr.sh`'s way: its client kept on a pty by `tools/livecheck/attach.py`) runs either agent the way a
host does, with the pane id, token and `PATH` its agents really have. It needs `herdr`, `python3`, `go`, `git` and the model's
own sign-in on the machine.

## Output

`OUT/CASE/KIND-MODEL/run-N/`:

| File | |
|---|---|
| `result.json` | the run: ended `settled`, `limit` or `error`, seconds, the events, counts, **tokens** (input, output, cache read and write) |
| `commands.jsonl` | **the shepherd's command log**: every tool call it made, in order, from its own session file |
| `shepherd-session-N.jsonl` | the session file itself |
| `standin-log.jsonl` | **the stand-ins' log**: every `gh`, `ssh`, `scp` and `git` call, its arguments, the rule that answered |
| `state/` | **the hub's state at the end**: `ledger.json`, `plans.json`, `todos.json`, `agents.json` |
| `events.jsonl` | the events as played, with what each answered |
| `hub.log` | the throwaway hub's log |

## Tests

`go test ./internal/shepherdeval ./internal/standin` (and `./internal/server -run TestSeed`): a case reads back the same, the
seed is refused outside a throwaway test-mode hub, the stand-ins log and answer as a case says, the transcripts' commands and
tokens parse (Claude's and pi's session files). The pi path is covered by a test with a **stand-in `pi`** (it lists the model
and records its arguments), because this host has no openai-codex sign-in: the world starts, the hub starts the shepherd as
a pi agent on `openai-codex/gpt-6-luna`, and its `HOME` is the throwaway one. A run with the real pi is for a host that is signed in.
