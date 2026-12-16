# The lifecycle, next

Status: decided, not built. These are the parts of the agent lifecycle that
the user decided in two interviews on 2026-11-02 and that comebye does not do
yet. [lifecycle.md](../lifecycle.md) describes only what runs; when a part
below is built, its text moves back there as a plain statement and leaves
this page.

What runs today in their place:

- The workflow is `--purpose` (`--workflow` is its alias): the report-only
  kinds, with no templates, waits or per-workflow cleanup.
- A report has no outcome: the coordinator reads it.
- `--after STEP` within a plan is the only wait.
- There is no backlog: the coordinator files work as handoffs, and the
  user's decisions as to-dos.
- Progress is `comebye report --progress`.
- `.comebye.toml` names only `land_check`; every repository lands by push.
- A deploy is `comebye land WORKER --deploy`, run by the user.

The shape decided: **workflows** that say which parts of the shared
lifecycle a handoff uses, **typed waits** that say when something may start,
and a **backlog** on the hub that holds the work before it starts.

## Workflows

The workflow is a property of the handoff (`comebye handoff --workflow
TYPE`, recorded on the ledger entry and on its backlog item). Every
workflow uses the shared parts: the report format and evidence grading,
the report outcome, waits, history and notes, marking and removal. A
workflow says which of the rest applies:

| Workflow | Branch / worktree | Done means | Report adds | Lands | Lifetime | Default waits | Cleanup |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `feature` | worktree on a new branch | landed (or reported, for land `none`) | the usual sections | `main` (`pr`, `none` per repository) | task | none | mark once landed |
| `test` | worktree, detached at the base | reported with an outcome | what ran, the command, the result | none, unless it committed (then as feature) | ephemeral | none | sweep-ready once the coordinator has read the report |
| `research` | worktree, detached at the base; a branch only if it commits | reported, with the results published as an artifact | findings, sources, recommendation, the artifact's link | only if it committed code or a spec | task | none | mark once read (or landed) |
| `review` | worktree on the reviewed branch, or none for a PR ref | the reviewed work landed with the review approved | `approve` or `changes-requested`, findings | none | standing, linked to the reviewed entry or PR | `step` on the reviewed entry, per round | mark when the reviewed work has landed |
| `watch` | none: the hub watches | the watched thing settled (PR merged or closed, CI finished, timer) | only what changed | none | standing on the hub; an agent only to act on a change | `pr_merged`, `ci_green` or `timer` | ends by itself when the wait settles |
| `deploy` | worktree detached at the deployed SHA | the new SHA is running and healthy | deployed and previous SHAs, the health check | none | task | `human` (the user's OK) and `ci_green` on the base | mark after the report |

**Defining a workflow.** A workflow is a markdown template, like the
handoff template: built in, and replaceable or added to with a
`workflows/<name>.md` in the state directory. Its frontmatter holds the
fields the hub's shared state machine reads (`lands: main|pr|none`,
`worktree: branch|detached|none`, `lifetime: task|standing|ephemeral`,
`report_sections`, `default_waits`); its body is the brief scaffold that
the handoff template wraps around the coordinator's brief. Adding a
workflow means adding a file; only a new kind of wait or state needs code.

**Choosing one.** The coordinator picks the workflow from the user's call
to action ("spin up an agent to…", "start looking into…", "keep an eye
on…", "deploy…") and passes `--workflow`. When it is left out, the hub
uses `feature` (today's behaviour) and the handoff's answer says so. The
ledger and the app show each handoff's workflow.

**Worktrees.** Every handoff that runs an agent gets its own worktree, so
nothing touches the primary checkout. `test` and `research` start detached
at the base; a worker that commits creates its branch, and its work then
lands as a feature's would.

**Research results go in an artifact, not the repository.** A `research`
worker publishes its write-up (findings, comparisons, recommendations) as
a private Claude artifact and links it in its report. A worker without an
Artifact tool writes the write-up as an HTML file and gives the
coordinator its path to publish. Only two kinds of document go in the
repository: specs that the code follows (like this one) and usage docs
for code that ships. *Decided by the user (2026-11-02), after the beads
comparison was first committed to `docs/investigations/` and then
removed.*

**Review rounds.** A review is a standing entry linked to the reviewed
entry (or a PR, by `--ref`). Each round: the reviewer reports with outcome
`done` and a verdict of approve or changes-requested; the coordinator
forwards the findings to the worker; the worker's next report starts the
next review round. The rounds are recorded in both entries' history. The
review ends when it approved and the reviewed work has landed. Agents do
not prompt each other directly.

**Watches.** The hub evaluates the watch's waits itself (`gh` on the
entry's host). No session sits idle polling. When a wait settles, the hub
tells the coordinator, or starts the successor that waits on it (for
example a `test` handoff that reads the failed CI logs and reports).

**Deploys.** Deploys are batched: one deploy item covers everything
landed since the last one. It waits for the user's OK (a `human` wait,
their words recorded) and for CI green on the base, deploys the latest
base, verifies health and reports the deployed SHA and the previous one.
A rollback is a new deploy item for the previous SHA, which needs the
user's OK too.

*Decided:* workflows are templates plus a small table in code; build
order `test`, `research`, `review`, then `watch` and `deploy`; the
coordinator infers the workflow from the user's request (the hub falls
back to `feature`); a worktree always, with a branch only if the work
commits; reviews go through the coordinator, with rounds recorded;
watches are hub waits, with an agent only to act on a change; deploys
wait for the user's OK and green CI, one approval per batch.


## Report outcome

Every report carries an outcome: `comebye report --outcome
done|needs-input|blocked|failed` (default `done`). It is recorded on the
entry and shown in the ledger, the app and the callback.

- `done`: the work is finished as briefed. Only `done` meets a `step`
  wait, so only it releases successors.
- `needs-input`: the worker stopped for a question. The coordinator asks
  the user before anything else.
- `blocked`: something outside the worker stops it (access, a broken
  dependency). The coordinator tells the user what is needed.
- `failed`: it tried and could not. This meets `step_failed` waits, so a
  fixer step can start.

*Decided:* an explicit `--outcome` flag. It replaces guessing whether a
finished worker "may have stopped to ask".

## Typed waits

A wait says when a handoff, or a backlog item, may start. `Entry.Waits`
replaces `--after` (`After` is migrated to `step` waits, and `--after X`
stays as an alias for `--wait step:X`):

| Kind | Met when | Fails when |
| --- | --- | --- |
| `step:ID` | that plan member reported with outcome `done` | it failed or was removed unfinished |
| `step_failed:ID` | that member reported `failed` or `blocked` | it reported `done` (the waiter is skipped, not failed) |
| `human:"what"` | the user's OK: Approve in the app, or `comebye approve ID --note "<their words>"` relayed by the coordinator | never: it waits |
| `pr_merged:owner/repo#N` | the PR merged | it was closed without merging |
| `ci_green:BRANCH` | the latest CI run on the branch succeeded | it failed (unless the wait says `retry`) |
| `timer:2h` or an RFC 3339 time | the time has passed | never |

A met wait records when, and for `human` who relayed it and the user's
words. The hub evaluates waits on every ledger update; external kinds run
`gh` on the entry's host at most every two minutes, and an error (gh
missing, not logged in) shows on the wait and never counts as met. The
ledger, the app and `comebye plan show` say why something waits ("waits
for PR #42 to merge, checked 1 min ago"; "waits for your OK: deploy to
prod"). When a `human` wait is the only one left, the user gets one push
notification.

**Landing approval is a `human` wait.** `comebye land --note` stays the
coordinator's one verb: it records the user's OK as a met `human` wait on
the landing (who, when, their words) and sends the land prompt. Approving
in the app, or `comebye approve`, meets the same wait, and the coordinator
then sends `land`.

*Decided:* typed waits, with the kinds above; keep `land --note` and
record it as a `human` wait.

## The backlog

The backlog is the work that has not started yet, and the record of what
became of it. It lives **on the hub** (`backlog.json` in the state
directory, beside the ledger), spans every host and repository, and
outlives any one coordinator: a new coordinator reads it and carries on.

```
proposed → approved → started → done
    ↓          ↓
 dropped    dropped (the user only)
```

An item has a title, a brief, a workflow, a priority (0 to 4), waits, an
optional `--ref`, its origin (the user, the coordinator, or a follow-up of
entry X), optional host, repo and branch until it starts, the handoffs it
became (one per round), and its history.

**Who does what.**

- **The coordinator owns it.** It is the only agent that writes it. It
  creates and edits items, sets priorities, links handoffs, reports and
  follow-ups to them, starts approved items, and marks them done. Workers
  never write it: they report, add notes and list follow-ups, and the
  coordinator folds those in. (This is a playbook rule until the hub can
  tell a coordinator from other agents reliably.)
- **Only the user approves.** `proposed` becomes `approved` only on the
  user's word: Approve in the app, or `comebye backlog approve ID --note
  "<their words>"` relayed by the coordinator (the hub refuses an agent's
  approve without a note). **A direct request is an approval**: when the
  user asks for something, the coordinator records the item as `approved`
  with the user's words.
- **Approving is the OK to start.** The coordinator starts an approved
  item as soon as its waits are met, in priority order, with no second
  OK, and tells the user. `comebye backlog ready` lists them;
  `comebye backlog start ID` fills in host, repo and branch and makes an
  ordinary handoff with the item's workflow and waits. An item still
  missing a host or repo when it becomes ready is not started: the
  coordinator asks the user.
- **Dropping.** The coordinator may drop its own items while they are
  `proposed`. Dropping an approved item needs the user.
- **In the app**, the user sees the whole backlog and can approve, drop
  and reprioritise items. Creating and editing items stays with the
  coordinator.
- **Done.** The coordinator sets `done` when the handoff's work has landed,
  or, for workflows that don't land, when its report is `done` and read.

**Where items come from:** the user's requests (approved at once), the
coordinator's own proposals, and the Follow-ups of each report, which the
coordinator reads and files as `proposed`, linked to the entry. A report
is the worker's data: nothing is started because a report says so.

**Status comes from it.** The app renders the backlog live from
`backlog.json`: what waits for the user's approval, what is ready, what is
running, waiting (and on what), landed, deployed and done. When the user
asks for status, the coordinator adds short commentary with links to
items; it no longer restates every status.

**Plans.** Items with `step` waits between them can start together as a
plan (`backlog start --plan`), so a chain runs while the coordinator is
idle.

*Decided:* on the hub, owned by the coordinator, beads at most as an
optional bridge later; only the user approves, and approving is the OK to
start; a direct request counts as approval, with the user's words; the
coordinator may drop its own unapproved items, not approved ones; a ready
item without a host or repo is not started; the user approves, drops and
reprioritises in the app; the hub renders the backlog, and the
coordinator adds prose; the coordinator files follow-ups.


## History, notes and re-priming

- **History.** Every entry and backlog item keeps an append-only event
  list: state changes and who caused them, prompts sent, notes, reports
  (every round's report is kept, not only the last), wait results and
  landing checks. Rounds are counted from it.
- **Notes.** Workers post progress with `comebye note "…"`. It is meant
  for long work and review rounds; notes show in the ledger and the app.
- **Stalled.** A running worker with no turn and no note for 30 minutes is
  flagged `stalled`. The coordinator reads it and sends one nudge, then
  tells the user.
- **Re-priming.** `comebye task` prints the worker's own brief, workflow,
  place in its plan, waits and notes. The handoff template tells a worker
  to run it whenever it has lost context (after a compaction).
- **`--ref`.** An optional opaque reference on a handoff or backlog item
  (`owner/repo#42`, a bead id), shown in the ledger, app and
  callback, and linked when it looks like a GitHub issue or PR.

*Decided:* history, notes, a stalled flag based on notes and turns,
`comebye task`, and an opaque `--ref`.

## Rounds

The history counts rounds and keeps every round's report. Follow-ups that
the user wants handled later go into the backlog as `proposed` items.

## Land modes

A repository can say how its work lands, in the
same file (`.comebye.toml`, `land = "push" | "pr" | "none"`); with no file
it is `push`:

- `push`: the flow above;
- `pr`: push the branch, open a PR, and watch it until it merges. The
  worker stays alive as the PR's watcher, and the entry is `landed` once
  the PR's commits are in the base;
- `none`: workers stop at `finished`; the user lands.

*Decided:* a per-repository land mode in a versioned file.

## Batched deploys

Workers land without deploying. When the
user says "deploy", the coordinator files (or starts) one `deploy`
workflow item covering everything landed since the last one, with the
recipe from the repository's `.comebye.toml`. It waits for the user's OK
(a `human` wait) and green CI on the base (see [Workflows](#workflows)),
so one approval covers the batch. The deploy report must show the new SHA running (a version or
health check). The hub records the deployed SHA and the one before it, and
a rollback redeploys the recorded previous SHA.

*Decided:* batched and triggered by the user, approved once; rollback to
the recorded previous SHA. The second interview made it the `deploy`
workflow, gated by `human` and `ci_green` waits.

## Long-running roles

- **Home sessions.** The ledger and the app flag a home session whose
  checkout has uncommitted or unpushed changes; the coordinator asks the
  user whether to commit it, hand it off or leave it. Comebye never commits
  there itself. (Today the coordinator checks with `comebye inspect`.)
- **Reviewers and watchers** become workflows (`review`, `watch`): a
  review is a standing entry tied to the work it reviews, and a watch is a
  hub wait, not an idle session. Neither is swept while it is open.

## Failures

- **Stalled:** a running worker with no turn and no note for 30 minutes is
  flagged `stalled`. The coordinator reads what it is doing and sends one
  nudge ("report, or say what you are waiting for"), then tells the user.
- **An expired land prompt:** the sender's notice that a queued prompt
  expired says, for a `land` prompt, that the worker is still `finished`,
  so the coordinator asks the user again or retries.

*Decided:* the hub flags stalls and the coordinator nudges once.

## Commands

| Step | Command | Who |
| --- | --- | --- |
| file work | `comebye backlog add …`; the user's requests are approved at once | coordinator |
| approve an item | Approve in the app; `comebye backlog approve ID --note "<user's words>"` | user (coordinator relays) |
| start work | `comebye backlog start ID`, or `comebye handoff --workflow TYPE [--wait …] [--ref R] …` | coordinator |
| progress, re-prime | `comebye note "…"`, `comebye task` | worker |
| report | `comebye report [--outcome done\|needs-input\|blocked\|failed] -` | worker |
| meet a human wait | Approve in the app; `comebye approve ID --note "…"` | user (coordinator relays) |
| deploy | a `deploy` workflow item | coordinator, after the user asks |

## Build order

Already built (on the `design/agent-lifecycle` branch, now on main):

- the removal ask carries the hub's check verdict;
- the `landing` and `landed` states, `comebye land --note` recording the
  approval, and the hub's landed check (including the approved tip);
- `comebye report` warning on a malformed report; the evidence grades in
  the handoff template; a test keeping the template and the land prompt
  in step;
- the app's landing, landed and land-failed chips.

Next, each as its own handoff (*decided:* foundations first):

1. the workflow field and the template mechanism, with `test` and
   `research` (detached worktrees, branch on first commit, ephemeral
   cleanup);
2. `comebye report --outcome`;
3. typed waits (`step`, `step_failed`, `human`, `timer`), migrating
   `--after`, with landing approval stored as a `human` wait, and
   `comebye approve`;
4. history, `comebye note`, `comebye task`, `--ref`, the `stalled` flag;
5. the backlog: the store, `comebye backlog …`, the app's backlog view
   with approve, drop and reprioritise, and the board rendered from it;
6. the `review` workflow with recorded rounds;
7. `pr_merged` and `ci_green` waits (`gh` on the entry's host), then the
   `watch` and batched `deploy` workflows, with rollback;
8. land modes `pr` and `none` (`.comebye.toml`), expired-queue notices,
   dirty-home flags.

The beads bridge (an import, or `on_close` hooks into comebye) stays
optional and later.
