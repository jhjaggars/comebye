# The agent lifecycle

How a piece of work moves from a request to a removed session: the states,
who moves an agent between them, the commands, and the rules at each step.
This page is the canonical statement of the flow. The coordinator playbook
(`comebye playbook`), the handoff template and [agents.md](agents.md) follow
it and link here. The rules agents actually read, the handoff template
(`internal/server/handoff.go`) and the land prompt (`internal/cli/cli.go`),
are kept in step with it by tests.

The decisions below come from two interviews with the user on 2026-11-02
(the second after the coordinator forwarded the user's input on workflows
and the backlog, and the findings of the beads comparison,
[the beads comparison](https://claude.ai/artifact/UbVjLTGBB9S2HPhjqEbrUD), a Claude artifact);
each section ends with what was decided.

The shape: **one shared lifecycle** (states, report format, evidence
grading, marking and removal) for every handoff, whatever its purpose. Once
work stops, **one ladder by idle time** (active → parked after a day →
shelved after 7 days, 3 for reports → removed by the user) puts it away, and
**one hold set** stops that ladder for anything still in use ([The
ladder](#the-ladder)). This page describes only what runs. What was decided
and is not built yet (workflows, report outcomes, typed waits, the backlog,
notes and re-priming, land modes, batched deploys) is in
[docs/proposals/lifecycle-next.md](proposals/lifecycle-next.md).

## Words

Each word has one meaning here and in the other docs.

- **agent**: one coding session (Claude, pi and so on) that Comebye runs and can read and prompt.
- **handoff**: one piece of work given to a new agent with its own branch and worktree, and the ledger entry that
  follows it through the states below.
- **worker**: the agent doing a handoff. The word says what the agent is for, not where it runs.
- **machine**: a computer that agents run on (a laptop, a server, a VM or a sandbox); the app and the CLI also call
  it a host. The `comebye-worker` tool makes such machines ([workers.md](workers.md)).
- **hub**: the one Comebye that keeps the ledger and the to-dos and that the others forward to.
- **peer**: a Comebye on another machine that has joined the hub.
- **notice**: a message the hub sends an agent by itself to say that something happened (a report came in, a step
  failed).

Two commands had other names, which keep working with no end date: `comebye shelved` was `comebye archived`, and
`comebye handoff start` was `comebye release`. The status in the ledger, in `--json` output and in the API is still
`archived`; the app and the CLI say *shelved*. A host running an older Comebye knows only the old names.

## Who acts

- **The user** decides: what to build, whether to land, whether to deploy,
  and every removal the hub cannot prove safe (confirmed in the app), and
  whether the hub removes the safe ones itself (see [Who removes a
  session](#who-removes-a-session)). Blocked dialogs are theirs to answer.
- **The coordinator** turns requests into handoffs, picks each handoff's
  purpose, reads reports, files follow-ups and decisions as to-dos, relays
  the user's decisions with `comebye` commands, and proposes cleanup. It
  never edits code, lands, approves or removes on its own.
- **The worker** (a task worker: one handoff, one branch, one worktree)
  does the work, reports, and after the user's OK lands its own work.
- **The hub** stores the ledger, records the states and their history,
  captures reports, starts a plan's queued steps when the steps they wait
  for have reported, runs the git checks, asks sessions what is left to
  finish before they are removed, and notifies the coordinator. It never
  lands or approves anything by itself. It does mark and remove: see the
  next section.

### Who removes a session

The hub marks finished work ready to remove by itself (the scheduled sweep,
which covers landed work), and removes a marked
session by itself when its own checks prove nothing would be lost: every
commit in `origin/<default>`, a clean worktree, nothing unpushed, nothing in
the [hold set](#holds), and for a live session a fresh SAFE answer. Two
switches govern that:

- **"Clean up automatically"** (the Peers screen, `sweep_loop.enabled` in the
  settings; on by default) governs every automatic removal: the removal of
  marked workers (`autoremove`), the sweep loop's clean-up (`sweepclean`) and
  its deletion of stale remote branches (`leftovers`). Off, the hub only
  marks, and every removal waits for the user. It is read again right before
  each removal.
- **`-auto-remove`** (a host flag, `COMEBYE_AUTO_REMOVE`; on by default) set
  to false stops the removal of marked workers on that hub. The sweep loop's
  clean-up follows the setting alone.

A removal, the user's or the hub's, closes the session, removes the worktree
only when it is clean and merged, and then deletes its local branch, whose
every commit is in the base. A stale remote branch is deleted only when every
commit of it is in the default branch and no pull request is open from it;
its tip is kept under `refs/comebye/backup/<branch>` first. The removals
review lists what the hub removed for a day, with an **Undo**. A discard
(deleting unmerged work) is always the user's.

## States

<!-- generated from internal/ledger.Transitions: go test ./internal/ledger -run TestLifecycleDiagram -update -->

```mermaid
stateDiagram-v2
    [*] --> waiting: handoff --after (plan step)
    [*] --> running: handoff
    [*] --> failed: worker did not start
    waiting --> running: earlier steps reported / release
    waiting --> failed: its worker did not start / an earlier step failed / cancel
    running --> finished: comebye report / idle after working
    finished --> running: more work (follow-up) / made a loop worker / a new handoff
    finished --> landing: comebye land (user OKed)
    landing --> landed: hub check (polled, or after the landing report): every commit in origin/main
    landing --> finished: the worker said it was done or stopped, nothing running, commits still not in origin/main / the land prompt could not be sent
    landing --> running: a new handoff
    landed --> running: more work (follow-up round) / a new handoff
    landed --> finished: a report after landing (a new round)
    running --> ready_to_remove: mark
    finished --> ready_to_remove: mark / sweep
    landing --> ready_to_remove: mark
    landed --> ready_to_remove: mark / sweep
    ready_to_remove --> running: unmark (never finished) / a new handoff
    ready_to_remove --> finished: unmark / it reported again
    ready_to_remove --> landing: unmark (was landing)
    ready_to_remove --> landed: unmark (had landed)
    finished --> archived: no progress for 7 days (3 for delivered kinds) / archived add
    landed --> archived: no progress for 7 days / archived add
    ready_to_remove --> archived: what is left still unsettled, or delivered; at once when the re-asks run out
    archived --> finished: archived restore / new commit / resumed / it reported
    archived --> landed: archived restore (had landed)
    archived --> running: its agent works again (a new round) / a progress note / a new handoff
    archived --> ready_to_remove: the daily proof finds its work landed
    ready_to_remove --> removed: user confirms in the app
    running --> removed: removed
    finished --> removed: removed (automatic removal: landed, 24 h Undo)
    landing --> removed: removed
    landed --> removed: removed (automatic removal: landed, 24 h Undo)
    archived --> removed: the user removes it
    running --> lost: its host was removed or taken over by another machine
    landing --> lost: same
    removed --> [*]
    failed --> [*]
    lost --> [*]
```

<!-- end of generated diagram -->

The diagram is drawn from the ledger's table of legal changes
(`internal/ledger/transitions.go`): every change of status names its event,
and a change the table does not list is logged. For one release it is still
made; after that it is refused.

`finished` is the **reported** state: the worker stopped and its final
report was captured. The interview's "approved" step does not have a state
of its own. Approval is the coordinator relaying the user's OK, and
`comebye land` records it on the entry (who, when, the user's words) in the
same call that moves the entry to `landing`.

| State | Entered when | Who | Left when |
| --- | --- | --- | --- |
| `waiting` | `comebye handoff --after STEP`, or `--hold TEXT` (see [Held handoffs](#held-handoffs)) | coordinator | every STEP reported and no hold (hub starts it), `comebye handoff start`, or `cancel`/a failed step |
| `running` | the handoff started the worker; or a finished/landed worker got more work | hub | the worker runs `comebye report`, or goes idle after working (hub takes its last reply; 30 minutes later if it had just posted a progress note, see [Stopped without a report](#stopped-without-a-report)) |
| `finished` | the worker reported | worker, hub | `comebye land` → `landing`; more work → `running`; mark → `ready_to_remove` |
| `landing` | `comebye land WORKER --note "<the user's OK>"` | coordinator, after the user OKs | the hub finds every approved commit in `origin/<base>` (`landed`), or the worker has said it is done or stopped with nothing running and the work is not there (back to `finished`, "land failed") |
| `landed` | the hub's check found every approved commit in `origin/<base>` (it polls while the entry is landing; the worker's landing report is not needed) | hub | mark/sweep → `ready_to_remove`; more work → `running` (a new round) |
| `ready_to_remove` | `comebye mark`, `comebye sweep`, the hub's scheduled sweep, or the app | coordinator, user, hub | unmark (Keep) → back, kept until its next round of work ends (see [Holds](#holds)); the user confirms, or the hub proves it safe ([Who removes a session](#who-removes-a-session)) → `removed` |
| `archived` | finished work put away (*shelved*): the sweep loop after 7 days without progress (3 for research, plan, review, spike, poc, eval and test work) or once a LEFT answer outlasts the hub's re-asks, or `comebye shelved add` (see [Shelved](#shelved)) | hub, coordinator, user | `comebye shelved restore`, a resume, a report, a progress note or a new commit → back to `finished` (or `running`); its work found landed → marked |
| `removed` | the user confirmed the removal in the app, or the hub removed it ([Who removes a session](#who-removes-a-session)) | user, hub | (final) |
| `failed` | the worker never started | hub | (final) |
| `lost` | the worker's host was removed from the hub, or its name taken over by another machine (a reused spot-worker name), before the work was reported. Entries follow one *instance* of a host (the hub's peer registry: a UUID, or the cloud instance id `worker create` records), so the new machine's panes never move an old entry. The branch and brief remain; `error` says why | hub | (final) |

### Stopped without a report

A worker that ends without `comebye report` is not waited for forever: when it goes idle after working, the hub moves it
to `finished`, takes its last reply as the report and tells the requester. The notice says it **stopped without a
report; this is its last message**, never that it finished.

A progress note (`comebye report --progress`) says the opposite of "done", so a worker whose last one is under an hour
old (and newer than its report) gets a quiet time first (`internal/ledger/stopped.go`):

- it stays `running` until it has been idle for 30 minutes without a break; working again (a queued prompt, a wakeup, a
  background task ending) or a dialog starts over, and `comebye report` finishes it at once;
- meanwhile `comebye read ID --report` shows its last reply, marked as not a report;
- if its agent is gone (pane closed, crashed) it is finished after the same 30 minutes, with the reply read when it
  stopped. Gone means what it means for a plan's workers (see *A dead shepherd or worker* under [Plans](#plans) and
  `-agent-gone-after`): missing from several reads of a reachable host's list, never because the host is away, its list
  is old or the hub just restarted. A negative `-agent-gone-after` uses the default time here. A slice's worker whose
  loss the plan's owner is told of gets no second notice. A removed or lost entry stays removed or lost.

So a worker that really ended without a report, having posted a note in its last hour, is reported 30 minutes late (its
status, the notice, a plan's settling and the shepherd's news of it). Without such a note nothing is delayed.
Steps queued behind it are not affected either way: they start only on the worker's own report.

### Held handoffs

A queued handoff can be held on purpose: a shadow period, a freeze, somebody's sign-off. `comebye hold ID... --reason
"the shadow period" --until 2026-12-24T22:49Z` (or `comebye handoff --hold TEXT --hold-until WHEN`) records the reason
and, when it is known, the end. The ledger, `comebye plan show`, the plan's card and the plan view then say what it waits
for ("4 slices wait for the shadow period, until Dec 24"); without a hold the card quotes the progress note of the step
the slices are behind.

The hub starts nothing that is held, also when the time has passed or the steps before it have reported. Once the time is
over the views say so: "shadow period over: ready to start", or what it still waits for. Then `comebye handoff start ID` starts
it, and `comebye hold ID --clear` puts it back in its queue, where it starts by itself after its steps. A step behind a
held one needs no hold of its own: it waits for that one to report. A failed earlier step still fails a held handoff, and
`comebye cancel` drops it. The hold is gone once the handoff starts.

What the code says about each status: whether it counts as active (a second
handoff to its branch is refused), whether the board shows it, whether it
can be archived, and the statuses the ledger's table lets it change to.

<!-- docgen:statuses generated by go generate ./docs (tools/docgen) from internal/ledger; do not edit -->

| Status | Active (one worker per branch) | On the board | Can be archived | Can change to |
| --- | --- | --- | --- | --- |
| `waiting` |  |  |  | `running`, `failed` |
| `running` | yes | yes |  | `finished`, `ready_to_remove`, `removed`, `lost` |
| `finished` | yes | yes | yes | `running`, `landing`, `ready_to_remove`, `removed`, `archived` |
| `landing` | yes | yes |  | `running`, `finished`, `landed`, `ready_to_remove`, `removed`, `lost` |
| `landed` | yes | yes | yes | `running`, `finished`, `ready_to_remove`, `removed`, `archived` |
| `ready_to_remove` | yes | yes | yes | `running`, `finished`, `landing`, `landed`, `removed`, `archived` |
| `removed` |  |  |  | (final) |
| `failed` |  |  |  | (final) |
| `lost` |  |  |  | (final) |
| `archived` | yes |  |  | `running`, `finished`, `landed`, `ready_to_remove`, `removed` |

<!-- /docgen:statuses -->

### The ladder

Where an agent stands is the other half of its state: **how long it has been
idle**. One ladder, by idle time, takes every agent from the board to removal
(issue #154). Parking and archiving are automatic; removal is the user's
except on the fast path below and in the sweep loop's clean-up, both governed
by "Clean up automatically" ([Who removes a session](#who-removes-a-session)).

```mermaid
stateDiagram-v2
    direction LR
    active --> parked: idle 1 day
    parked --> archived: no progress 7 days (3 for reports)
    archived --> removed: the user removes it
    active --> removed: fast path - landed with commits of its own, 24 h Undo
    parked --> active: resume, a prompt
    archived --> active: restore, resume, a report, a note, a new commit
```

| Rung | When | Who | What it keeps |
| --- | --- | --- | --- |
| **active** | working, or idle under a day | | everything; it is on the board |
| **parked** | idle a full day with a clean worktree and every park guard passing (`-park-mode auto`, the default; `suggest` only offers it) | hub (`autopark` stage) | worktree, branches, session; the pane is closed (a streamed agent's process ends; it keeps its id). *Recently closed*, Resume |
| **shelved** (`archived`) | finished work with no progress for 7 days (`sweep_loop.archive_after_days`), 3 for reports (research, plan, review, spike, poc, eval and test work); see [Shelved](#shelved) | hub (`archive` stage) | worktree source, branches, transcript, scratchpad, a park record; only regenerable build output is cleared |
| **removed** | the user confirms in the removals review, or the hub proves it safe ([Who removes a session](#who-removes-a-session)) | user, hub | nothing on the host (the worktree is kept whenever anything is not provably in the base) |

- **The holds.** Anything in the [hold set](#holds) stops every clock on the
  ladder: a held agent is not parked, archived, marked or removed by itself,
  however long it sits. A standing agent quiet for a week is asked about once
  ([Still needed?](#still-needed)), never moved.
- **Streamed agents** are on the same ladder, with every guard. Two more hold
  one: you took it over in a terminal, or it was [cut off in the middle of a
  turn](agents.md#parking-and-restarting-a-streamed-agent).
- **The fast path.** Landed work with commits of its own (one or more, every
  one in `origin/<default>`), a clean worktree and a SAFE answer is marked by
  the sweep (hourly by default) and removed automatically (`sweep`,
  `autoremove`), listed in the review for a day with an **Undo**. A branch with
  no commits of its own is not landed work: it follows the idle clock like any
  other. The sweep compares with the handoff's own base, and counts commits that
  landed under another SHA while the worktree still holds them. Where it can
  count none, it takes the record of an approved landing, proven again
  ([Merged needs commits](#merged-needs-commits)). Landed work outside that is
  left for the coordinator or the user to mark.
- **Shelved work that never lands is kept** until the user removes it. Git
  still decides: the archive's daily proof sends work that landed since down
  the normal path (mark, proof, removal). Nothing removes shelved work by age.
- **Park retention is retired.** Until #154 the hub proposed removing a parked
  agent after 14 days (`-park-retention`). Archiving covers a worker's
  session, and a parked session the ledger has no entry for (a chat helper, an
  agent started by hand) stays in *Recently closed* until the user removes it
  (its sheet's Remove…). The flag is accepted and ignored. Marks it made
  before the change stay as they are: nothing already marked is unmarked or
  removed by the change.

*Decided (#154):* one ladder by idle time, with one hold set that stops every
clock; landed work with its own commits keeps the automatic removal and its
Undo; archived work that never lands waits for the user.

### Holds

One hold set (`internal/server/holds.go`, issue #154) stops every path that
moves an agent down by itself: the sweep's mark (by hand or scheduled), the
archive clock, the archive's daily proof (work that
landed since stays archived while held) and the automatic removal (and the
sweep loop's clean-up). Each path asks the same question, so an agent held for
one is held for all:

- a declared standing role (`comebye handoff --standing TEXT`, `comebye
  standing set NAME TEXT`): what the worker stands by to do (a PR shepherd, a
  planner waiting on decisions). It holds even after the worker reports, and
  until `comebye standing clear NAME`;
- a hub loop (`comebye loop`), even after an explicit report: a loop implies
  standing, and `comebye loop clear` clears both;
- a background task its session started, or a pending `ScheduleWakeup`;
- an in-session cron: a recurring `CronCreate` not deleted since (a `/loop`),
  read from the whole session file (a daily cron is far older than the tail the
  background read looks at). A peer reads its own agents' sessions and passes
  the answer to the hub (`cron` on the agent record). When a host could not read
  an idle claude session it says so (`hold_unread`), and nothing marks the
  session: what holds it is not known;
- an open (or answered, not yet relayed) to-do or decision set waiting on it,
  except a follow-up, which is the user's alone; or an open question it filed
  for the user that the hub did not file for it;
- a prompt queued for it;
- kept by the user: an unmark (the review's **Keep**, `comebye unmark`, the
  ⋮ menu's "Keep") records `kept {by, at}` on the entry (or, for an agent
  with no handoff, in the ledger's `kept` list). It holds until the agent's
  next round of work ends: a new report, or the agent seen working since
  (a delivered prompt, a chat) and idle again.
  A deliberate mark (`comebye mark`) takes it off.

Background tasks and cron need the agent's session, so they hold only a live
agent; the rest hold a gone one too. The sweep lists a held worker as skipped
with the reason (`held: to-do t… is waiting on it`). Parking keeps its own
guards (`parksuggest.go`), which these were built from; a standing role (or a
loop) is one of them, so the hub does not park a standing worker either. The
Agents list and the board show a *standing* chip on such a worker.

### Still needed?

A held agent never moves down the ladder by itself, which is right while it
shepherds a PR or waits on a decision and wrong once the reason is gone and
nobody noticed. So the janitor's `stillneeded` stage
(`internal/server/stillneeded.go`, hourly) asks the user once: a **standing**
worker (a declared `--standing` role, or a loop) whose last word (its latest
progress note or report, else its start) is **7 days** old gets exactly one
to-do, *"Is NAME still needed?"*, waiting on it (so your answer is sent to
it), with a link to the agent.

- It closes itself when the worker sends a progress note or a report, stops
  standing (`comebye standing clear`, `comebye loop clear`), is marked, or
  ends.
- **Once per quiet spell.** The ledger records the spell it asked about
  (`needed_asked`), so answering it, or the item being pruned, does not bring
  it back. A worker that speaks and then goes quiet for another week is asked
  again, once.
- A to-do already waiting on the worker comes first: the question waits for
  it to close.
- Nothing is marked, parked or removed: you decide (keep it, tell it to stop
  standing, or remove it from its menu).
- `-test-mode -test-still-needed-after 30s` shortens the week for the dev
  harness and live checks.

### Merged needs commits

"Merged" means landed work: every commit of the branch is in the base **and**
one or more of them is the branch's own (issue #154). The host's checks count
them (`own_commits`: commits its worktree's and branch's reflogs show it made,
still on the branch, plus commits that landed under another SHA). A branch
with none (an empty branch, or one that only fast-forwarded to the base) is
not merged: the sweep skips it ("no commits of its own: follows the idle
clock"), and the archive's daily proof leaves it
archived. It follows the idle clock (park, then archive) like any
other idle work. Landed work with its own commits is removed automatically as
before, with the 24 h Undo. Nothing already marked is unmarked by this rule.

The count can be 0 for work that did land (the worktree's reflogs do not show
the commits as made there). For the sweep only, a session with status `landed`
and a landing check that was OK also has own work: the commits that check
recorded and the approved tip. The record is not proof. At the time of the
sweep the host fetches origin, and every one of those commits, with the
branch's own tip, must be on origin's copy of the default branch: as the same
commits, as identical content (a squash) or rebased onto it. A local default
branch does not count, nor does a merged pull request alone, nor a branch with
a merge commit the default branch lacks. It stays "no commits of its own" when
the fetch or git fails, a commit is unknown, the host is older than this, the
hub saw a revert of the landing, something is unpushed or cannot be told, or
the handoff, approval or check names another base. Every other guard of the
sweep comes first. The mark says that the approved work (or the landed
commits) is in `origin/<default>`. The archive's daily proof does not do
this.

### What the worktree has checked out

The checks count from the branch recorded for the session, and look at the
worktree's HEAD as well. When HEAD is on another branch, or on none, and holds
commits that neither the recorded branch nor the default branch has, the
session is kept and shown as "needs a look", with where the worktree is and
how many commits are only there. HEAD is proven as the recorded branch is for
a mark (the same commits, squash-merged, rebased, or a merged pull request at
its tip), against the default branch; a HEAD that cannot be compared keeps the
session. This holds for the sweep, for the automatic removal and clean-up (also
for a session marked before the commits appeared), and for the host's own look
right before it removes. The removals review warns as for other unmerged work.
A landing check is about its branch: follow-up commits on HEAD are a note
there and do not fail it. A host older than this says nothing about HEAD, and
is judged by the recorded branch alone, as before.

### The scheduled sweep

The hub runs `comebye sweep` for you and cleans up what it proves safe
(`internal/server/sweeploop.go`, `sweepclean.go`, `leftovers.go`), on by
default, once an hour (Peers → the host → "Clean up automatically", or
`sweep_loop` in the settings API: on or off, 15 minutes to a day). A worker
still recorded as running counts as finished after 2 hours idle, not the 30
minutes of a hand-run sweep, because nobody is watching this one.

- It **marks**, as `comebye sweep` does (the session is asked what is left),
  and, with "Clean up automatically" on, it then **removes** a marked session
  when the hub itself proves there is nothing to lose: not a coordinator, not a
  proposal to discard work, marked at least 20 minutes ago, and, reviewed again
  on its host right before the removal (not from a cached result), a clean
  tree, every commit in `origin/<default>` (or its pull request merged, or
  each commit **rebased onto it under another SHA**, below) and
  nothing unpushed. A session whose agent is still there also needs its
  NOTHING LEFT answer, as the automatic removal does (a NOTHING LEFT the hub
  settled itself, below, is not held to the answer's one-hour age limit: it is
  the hub's proof, not the session's memory, and a re-ask could not add to it); one whose agent is gone
  has nobody to ask, so the proof decides, and a LEFT answer that is not fully
  settled keeps it. The removal is the ordinary one: the session, its worktree
  and its local branch go, the worktree is kept whenever anything is not provably
  in the base, and the session's scratch directory and stray processes go with
  the worktree. Off, the loop only marks.
- It files **no To do item**. A session that needs a look stays in the removals
  review (`/#/remove`), unremoved. An item an earlier version filed ("N sessions
  are ready to remove") is closed the first time the loop runs.
- What it did is shown, not asked about: the board's "Hub did" lane starts with
  "Sweep: removed N sessions (…); deleted N stale remote branches (origin/x @ sha)…",
  the log has a `sweep` event for each removal and each deleted branch, and the
  removals review lists the sessions removed in the last day (with the usual
  Undo) and the remote branches deleted, each with the SHA it was at and the
  command that puts it back: `git push origin <sha>:refs/heads/<name>`. Every
  removal and deletion is also audited (`worker.sweep_remove`,
  `worker.stale_branch_delete`).
- A second run does nothing: a removed session is no longer marked, a deleted
  branch is gone, and a run that does nothing writes nothing to the log.
- **Landed under another SHA.** A commit `git cherry` cannot match (a rebase
  changed its patch) still counts as in `origin/<default>` when it pairs with
  exactly one commit there by author email, author date and subject, no newer
  than that commit, and `git range-diff` pairs the two (the superseded-branch
  rule below), and every merge commit on the branch is a plain one (`git show
  --remerge-diff` prints nothing: no conflict resolved by hand, nothing slipped
  in). The checks then say "N commits were rebased onto origin/main: abc1234 was
  rebased as def5678", the sweep marks the session, and the automatic removal's
  proof holds. A merge with a change of its own keeps the session.
- **An unreachable host** does not hold up a sweep. A peer whose connection is
  down is not asked at all, and a call to a peer that does not answer in 30
  seconds is given up; the sweep lists each of that host's sessions under
  "needs a look" as `host unreachable: …; not checked`, asks that host nothing
  more in the same run, and marks nothing there. The sweep loop's clean-up, the
  automatic removal and the leftovers pass skip a down peer's sessions until it
  is back.
- A worker the sweep marks as "Gone" (its host left the fleet) is cleared with
  `-auto-remove` and "Clean up automatically" both on (nothing on any host is touched), audited and logged as an
  `autoremove` event.
- **Leftovers of a gone session** (`internal/server/leftovers.go`). A marked
  session whose agent has gone cannot answer "Let it clean up" or "Re-ask", so
  a LEFT answer it gave first would sit in the review for ever. Each run looks
  at the facts on the session's host instead:
  - Items that have resolved since (a PR merged, a to-do closed, a branch gone
    from origin) are re-checked; when all have, the answer becomes NOTHING LEFT
    and the card says "Sweep · when: what it found".
  - An item that is "delete the remote copy of my own branch", or a `branch`
    item for **another branch the session listed as its own** (the
    `feat/x-land` or `feat/x-rebased` copy it pushed to land from), is **done** when
    the hub proves it is safe on the host, not on the agent's word: after a
    fetch, `git cherry origin/<default> <tip>` shows no `+` and the branch has
    no merge commit (or its tree equals a commit on `origin/<default>`, or it is
    **superseded by its own rebase**, below), the branch is the session's own
    or one it listed as such (never the default branch; a listed branch only
    when the session typed it as a `branch` item itself, not one the hub
    re-typed from its words, and when no other session on the ledger works on a
    branch of that name), and `gh` shows no open pull request from it (gh
    failing is "no proof"). An older host that does not know listed branches
    refuses them, and they stay.
    With "Clean up automatically" on, the loop deletes it itself, from the host,
    with its own git credentials and a lease on the verified tip, and logs the
    branch and its tip SHA. First it keeps that tip under
    `refs/comebye/backup/<branch>` in the repository on the host (an existing
    backup at another commit is never moved: the new one goes under
    `<branch>-<12 hex of the tip>`), so the commits survive `git gc` and the
    branch can be put back from there: `git push origin
    refs/comebye/backup/<branch>:refs/heads/<branch>`. A branch with any commit
    not in main, or with an open PR, is never deleted.
  - **Superseded by its rebase** (`internal/server/supersede.go`): the
    pre-rebase backup a worker pushes before it rebases and lands. When the
    rebase changed a patch (a conflict, or a neighbouring line changed), `git
    cherry` cannot match it and no commit of main has its tree. It still counts
    as proven when the branch has no merge commit, at most 20 commits git cherry
    cannot match, and each of them has **exactly one** commit on
    `origin/<default>` since the merge base with the same author email, the same
    author date (with its zone) and the same subject (a rebase keeps all three);
    no two share one; each is no newer (committer date) than its landed commit,
    so nothing on the branch came after the land; and `git range-diff` pairs the
    two (`=` or `!`). A commit added on top, an amend made after the land, or
    another change under the same subject and date fails it, and the branch is
    kept. Off, nothing is deleted by the loop; the user's
    confirm in the review still deletes it, after checking again.
  - An item that is only "delete my scratch directory", naming nothing but the
    session's own Claude scratch path (`/tmp/claude-<uid>/<its worktree>`, on the
    hub's own host), is **done by the removal itself**: removing the worktree
    deletes that directory (`cleanRemoved`). It counts as resolved, so the
    session can go; naming any other path keeps the item open.
  - A `todo` item whose to-do is still open, and a `followup` item, do not
    keep the session (see the items table): the to-do stays in the user's To do
    list, and the removal records both (`auto_removed.followups` on the entry,
    the audit entry, and a count on the coordinator's line).
  - Any other leftover (a process to stop, a PR to close, a backup branch the
    hub cannot prove is in main) is left alone: the agent that could do it is
    gone, and doing it from here would write outside the session's own branch and
    local copy. The session stays in the review, unremoved, with no To do, and
    the card keeps saying what is left.
  - This holds for a **live** agent too (idle or done, never working or blocked):
    a session that keeps answering "waiting on a go-ahead" to a branch git proves
    is stale needs no go-ahead from anyone, and its LEFT answer no longer
    triggers re-asks. The hub's automatic re-asks of one mark stop after 3
    (`reaskMax`).
  A run that settles nothing changes nothing, so a second run does nothing new.
- Its state (the last run, what it removed and deleted) is `sweeploop.json` in
  the state directory, so a restart neither sweeps again early nor forgets what
  it did.

### Shelved

Finished work that nobody is going to merge or look at soon is **shelved**
(status `archived`, `internal/server/archived.go`): one name for finished work put away, with
parking as the mechanism under it. A shelved session leaves the board's lanes
(the footer counts it: `loose.archived`), the removals review and the sweep's
"needs a look" count. It keeps its worktree source (dirty and untracked files
included), its local and remote branches, its transcript and its scratchpad;
its pane is parked, with a park record, so it can be resumed. Only regenerable
build output inside the worktree is cleared, and the bytes freed are recorded.

- **Who and when.** The janitor's archive stage, right after each sweep marks and cleans, with "Clean up
  automatically" on and its own setting `sweep_loop.archive_after_days`
  (default 7, 1 to 90; delivered kinds at most 3). It shelves a session that is
  finished, or marked with a LEFT answer that is still unsettled (no re-ask or
  clean-up under way) or as delivered (a discard proposal), and whose last
  activity is older than that: the report, the latest progress note, the mark
  and its answer, a landing, a resume or a restore. Never a coordinator, a
  session without a worktree of its own (a home checkout), an agent that is
  working or blocked, a held one (see [Holds](#holds)), a pinned park record,
  or a member of a plan with steps still waiting.
- **When the re-asks run out.** A marked session whose LEFT answer came back
  after the hub's last automatic re-ask (`reaskMax`, 3) is shelved at the next
  step, without waiting out the clock, when its items, re-typed and re-checked,
  are settled except for `cleanup`, `other` and `followup` ones, and `path`
  ones the session calls its own scratch that the hub looked at and found still
  there: nothing the hub can check or that is still moving. Those items go onto
  `archive.left` and show on its row (`comebye shelved`, the app). An open
  `pr`, `todo` or `decision` item, or one the hub still checks (`branch`, any
  other `path`, a scratch `path` it could not check, `issue`, `resource`,
  `commits`), keeps it in the review, as before, until it settles or the clock
  runs out. No To do is filed for what is left. The other guards above still
  apply.
- **By hand.** The user or a coordinator shelves at once with `comebye shelved add NAME --reason "…"` (an agent never
  shelves itself).
- **What it does, in order.** It checks the worktree on its host (read-only: the
  tip, the commits not in the base and those on no remote); parks the pane when
  the agent is live and idle (`parkAgent`, a dirty tree allowed, since nothing in
  it is removed); clears the build output over the host call `POST
  /api/buildout/clear`; then sets the status, moving the mark (if any) into the
  archive record, so the review forgets it but the "what is left" answer
  survives as `archive.left`. On a host that does not answer, the entry is
  shelved at once and the clearing waits (`build_pending`) until the host is
  next up.
- **Build output** is `internal/buildout`'s rule, unchanged: a real directory
  (never a symlink) git ignores and tracks nothing inside, with a valid
  `CACHEDIR.TAG` or on the known list (`target/` beside a `Cargo.toml`,
  `node_modules/`, `.venv/`, `dist/`, `build/`, `bin/` beside a `go.mod`).
  Source, commits, untracked files and other ignored files (`.env`, data
  directories) are never touched, and neither is Go's shared build cache. The
  host call refuses a worktree with a live agent in it. A resume rebuilds it: the
  next `cargo build` or `npm ci` recreates it.
- **Git still decides removal.** Once a day the loop re-runs the proof on each
  shelved entry whose host answers. Work that has landed since (someone merged
  the PR) is unshelved and marked, and goes down the normal path: mark, proof,
  removal. A new commit on the branch brings it back to `finished`.
- **It comes back by itself** when its agent is resumed or works again (a new
  round), reports, or sends a progress note. `comebye shelved restore NAME`
  returns it to the state it was shelved from (its mark is not restored);
  `--resume` also resumes the parked pane.
- **Kept until you remove it.** Shelved work that never lands stays shelved:
  nothing removes it by age (park retention, which proposed removal after 14
  days, is retired; see [The ladder](#the-ladder)).
- **A host that gets destroyed.** A provisioned host is destroyed 3 days after it
  stops (`destroy_after_hours`), and its sessions are saved first, but not its
  worktrees. While a shelved worktree on it has commits on no remote (or not
  known), the hub asks the host's provisioner to hold that timer
  (`POST /api/provisioner/host/hold`, 48 hours, renewed at every sweep) and logs
  "held the destroy timer of HOST" once; it lifts the hold when nothing there
  needs it. A destroy the user asks for in the app is not held.
- **What you see.** `comebye shelved` lists them (name, project, branch, when,
  why, commits not in main, what is left, disk used, build output freed);
  `comebye ledger --archived` shows the entries; the "Hub did" line says
  "archived N sessions (…), freed X of build output", and the log has an
  `archive` event for each.

## Purpose

A handoff's purpose says whether its report is the deliverable. `comebye
handoff --purpose` (or its alias `--workflow`) takes the report-only kinds
(research, plan, review, spike, poc, eval, test; `smoke` is `test`) and is
recorded as the entry's `purpose`. Left out, the hub infers it from the
branch prefix and records `purpose_source: branch` (or `none`: work meant to
land); `ledger.EffectivePurpose` reads it, with the prefix as the fallback
for older entries. Report-only work is shelved after 3 days without
progress instead of 7 ([The ladder](#the-ladder)).

**Research results go in an artifact, not the repository.** A research
worker publishes its write-up (findings, comparisons, recommendations) as
a page and links it in its report. Only two kinds of document go in the
repository: specs that the code follows (like this one) and usage docs
for code that ships. *Decided by the user (2026-11-02), after the beads
comparison was first committed to `docs/investigations/` and then
removed.*

Workflows (templates per kind of work), report outcomes, typed waits, the
backlog, notes and re-priming, land modes and batched deploys were decided
too and are not built: see [docs/proposals/lifecycle-next.md](proposals/lifecycle-next.md).


## Plans

A plan (`comebye plan create`) groups the handoffs that make up one
change, and ties together the work that leads up to them (#151). Its
record holds:

| Field | What it is | Set by |
| --- | --- | --- |
| `planner` | the handoff id of the agent that writes the plan | `handoff --plan P --role planner` |
| `page` | the plan's Page id | `publish --plan P`, or the planner's first Page (its `--handoff`, or the planner's own agent) |
| `sets` | the to-do ids of its decision sets, newest last (a superseded set stays listed) | `todo set create` with `plan`, or `--replaces` a set of it |
| `shepherd` | the handoff id of the worker that sees it through while building | the hub, when the set is submitted |
| `issue` | the tracking issue's URL | `plan link P --issue URL` |
| `size` | how many workers the change takes (the planner is not one) | `plan create --size`, the set's submit, or `plan size P N` |
| `slices` | the slice table: each slice's id, title, `waits_for`, `not_before`, `hub_runs`, model, hosts and brief (`intent`, `spec`); `slices_by` and `slices_at` say who filed it and when | `plan slices P --from FILE` (the planner) |
| `issue_text` | the planner's text for the tracking issue the hub creates (see *The tracking issue*) | `plan slices P --from FILE`, the file's `issue_text` field |
| `issue_sync` | what the hub did about the issue: `own` (it made it), `notes` (what it did not do and why) and, with the dry run on, the `recorded` gh commands | the hub |
| `approved`, `approved_at` | the approved list of slice ids, in the table's order, and when it was frozen | the set's submit; then answers marked `adds` or `drops` |
| `slice_changes` | each answer that added or dropped a slice (`{slice, drop, todo, option, by, at}`) | the set's submit and later answers |
| `lifecycle` | set when the approved list is frozen: the plan follows *Built and done* and *A dead shepherd or worker* | the hub |
| `shepherd_gone`, `gone_told`, `shepherds`, `accepted` | a dead shepherd until another runs, the dead workers already told of, how many shepherds the plan has had, and the submitted set a new shepherd is briefed with | the hub |
| `slice_rules` | the plan's shepherds get the rules for a plan with a slice table (see *The shepherd's rules*) | the hub, when the first shepherd starts |
| `counts`, `nudges`, `reminded` | what the hub counts for a plan with a table: per slice its send-backs, per member its one nudge, per to-do its one reminder | the hub (see *The hub counts*) |

The hub derives a **phase** from the record and its sets:

```
drafting → deciding → building → built → done | partial
```

- **drafting**: no decision set yet (or every set was dropped). The
  coordinator creates the plan first, without `--size`, then hands the
  planner off into it.
- **deciding**: a set naming the plan is open. Member handoffs queue; the
  planner is not a member and starts at once.
- **building**: a set was submitted, or the plan was made with a size and
  handed off without a set. On submit a plan without a size takes the
  number of handoffs queued on it; `plan size` corrects it.
- **built**: every approved slice has really reported and some are still to
  land (only for a plan with `lifecycle`; see below).
- **done** or **partial**: it settled.

**Built and done** (#172, slice M9). For a plan whose slice table was
approved from this version on (`lifecycle`), reporting is not the end:

- The plan reads **built** once every approved slice has landed or has
  really reported. It stays open: the shepherd still owns it, the counts,
  waits and landings work, and send-backs are allowed.
- A slice has **really reported** when the newest worker that has it has:
  - "Newest" is the latest handoff of the slice that got a worker, following
    a moved slice to the handoff that took it up. A queued or failed one got
    none, so the worker before it stands. A fresh worker takes the slice over
    from the moment it runs, also when it is later removed without a report.
  - It reported when its round is over and either it ran `comebye report`, or
    it stopped by itself, its agent is still there and the hub took its last
    reply as the report. A worker that works again (sent back, or a
    follow-up) has not reported this round.
  - A worker that is **gone without its own report** for the round has not:
    one the hub finds gone (see below), during its quiet time or after its
    last reply was taken, and one removed without having run `comebye
    report`. The hub records this on the entry (`gone_at`), before the owner
    can be told and also when the gone check is off for a worker closed in
    its quiet time. The worker's next report or finish clears it. With the
    check off, a taken reply stays counted when its agent is closed later.
  - The slice's own state reads the same way: **reported** only then, else
    **handed off** (with "with no worker" on the plan card once the hub knows
    it is gone). A landed slice stays landed whatever a newer worker does.
- It is **done** only when every approved slice has landed, by the hub's own
  landing check, with the landed commit's CI green. Dropped slices do not
  count. Red or running CI is not landed; the hub looks at it again every 10
  minutes for up to 7 days, so a green rerun or a fixed base finishes the
  plan. Where there is no CI to wait for it counts anyway: at once for a
  repository that is not on a forge, after 5 minutes when no run exists, and
  after 45 minutes when the hub cannot read CI.
- A slice whose every worker failed, with nothing still pending, makes the
  plan **partial**. A cancelled plan behaves as before.
- The "Plan done" push goes out once, at done. A slice with nothing to land
  (a report or a Page only) keeps the plan at built until it is dropped.

A plan without a table, and a plan approved before, keeps the earlier
meaning: done when its workers have reported.

**Landed work stays finished.** A member whose work is proved to be on the
base counts as finished also once it is marked, removed or archived, though it
never reported again (a lander landed it, so it has no finish time). The proof
is the hub's landing check on the entry, or the record of an automatic removal
that names the commits found in the base ("every commit is in …", "merged as PR
#N", a rebase); "no commits beyond …" is none, and neither is the status. A
landing known to be reverted does not count. Without proof, a removed worker
that never finished still counts as failed.

A plan settled as `partial` only because such members read as failed goes back
by itself: open while slices remain, else `done`, with no second push or
notice. Its queued steps the hub had skipped for that reason stay failed
(nothing old starts by itself) and do not count against the plan: hand their
slice off again.

**A dead shepherd or worker** (#172, slice M9; `lifecycle` plans only). An
agent is **gone** only when all of these hold:

- its host is reachable and the host's agent list was read in the last 2
  minutes;
- at least 3 different reads of that list, over at least 5 minutes (hub flag
  `-agent-gone-after`, `COMEBYE_AGENT_GONE_AFTER`; a negative value turns
  the check off), did not hold it. An agent the ledger already marks *lost*
  needs no fresh list.

Anything in doubt starts the count again, so these are **not** deaths: a host
that is down or asleep, a list that could not be read, a hub that just
restarted (the count is in memory), an agent that is parked (also on a peer:
the hub asks the peer), being restarted, resumed, moved or upgraded and back
within that time, a renamed agent, and a streamed agent between turns (it
stays listed). A queued or failed handoff, and an agent that ended with
`comebye report`, are never gone.

- **The shepherd.** The plan goes back to its coordinator, who is told once,
  and the user gets one to-do, "The shepherd of plan … is gone. Start a new
  one?", with what landed and what still runs, and two options: *Start a new
  shepherd* or *Leave it with the coordinator*. Only the user's own answer in
  the app acts. The hub records the hand-back on the plan, so a restart does
  not repeat it. If the same shepherd is listed again before a new one was
  started, it owns the plan again and the to-do is closed.
- **The new shepherd** is one step, so two answers start one. It gets the
  same brief plus *Where the plan stands*, written from the hub's records
  (each slice's state, worker, report, waits and counts, the landing answers,
  the open questions; agents' words are fenced as data). A claude one runs
  on the `shepherd_model` setting, and with none set on the old one's model.
  It runs on the old
  one's host and repository, on branch `shepherd/<plan id>-2` (then `-3`, …),
  from the old one's base. The old branch and worktree are not touched, and
  the old entry's loop is cleared. Open to-dos that waited on the old agent
  move to the new one. If it cannot start, the to-do is filed again saying why.
- **A worker.** When a slice's worker is gone without a report (one removed
  with its work proved on the base is not), the plan's owner is told once, at
  once, with what to do.

**The slice table** (#172, slice M5). The planner files the plan's slices
as data beside its Page, so the hub (and a shepherd whose context was
compacted) can read what is next without re-reading the Page:

```
comebye plan slices P --from slices.json
```

The file is `{"slices": [{"id": "P1", "title": "…", "waits_for": [],
"model": "opus", "hosts": ["lab"], "intent": "…", "spec": "…"}, …]}`
(or the bare list). An id is a letter, then up to 15 letters, digits,
`_` or `-`; the hub refuses a table with a duplicate id, a `waits_for`
naming a slice that is not in it, or slices that wait for each other in a
circle (400 `bad_slices`, with the reason). A slice marked `"optional":
true` is offered, not proposed. At most 20 slices, and 128 kB of briefs.

- While the plan is drafted or decided the table may be filed again; a
  plan that is already building without a table keeps its rules (409
  `plan_running`).
- **Submitting the set freezes the approved list**: every slice not
  marked optional, then the set's choices marked `adds` or `drops`. The
  plan's `size` becomes the number of approved slices.
- **An answer changes the list.** An option marked `adds=P7` or `drops=P5`
  (`todo add --option "label|detail|adds=P7"`, or `"adds": ["P7"]` in a
  set's option) adds or drops those slices when the user chooses it: in
  the plan's set, or in a to-do its running shepherd waits on. An agent's
  recorded answer changes nothing. A table filed again after the freeze
  must keep every approved slice; a new one is not approved until an
  answer adds it.

**The tracking issue** (#172, slice M6). For a plan with a slice table
the hub keeps the tracking issue; no agent edits it
(`internal/server/planissue.go`).

- **Making it.** When the plan's set is submitted the hub creates the
  issue in the plan's own repository (the origin its planner's or
  shepherd's handoff recorded), from the planner's text and a checklist it
  generates from the approved slices. The planner files the text beside
  the table: the file of `plan slices` is `{"issue_text": "…", "slices":
  […]}` (up to 32 kB of Markdown; filing the table again without the field
  keeps the text). The checklist is a `## Slices` section of lines
  `- [ ] <!-- comebye:slice=P1 --> **P1** Title`. If the plan already has an
  issue (`plan link --issue`) the hub makes none and keeps that issue's
  checklist.
- **Creating it once.** The body ends with a hidden marker unique to the
  plan (`<!-- comebye:plan=ID -->`), and the attempt is recorded before gh
  runs. When a create fails (a timeout, a lost connection, an answer with no
  URL, a hub that stopped before it recorded the URL) the issue may exist, so
  the next pass first lists the repository's recent issues of any state by
  body, adopts the one with the marker, and creates nothing if that look-up
  fails. After 3 attempts the hub stops and tells the plan's owner.
- **Keeping it.** Each pass reads the issue just before it writes, and
  changes only the hub's own checklist lines, found by the marker or, in an
  issue it did not write, by a checkbox line that starts with the slice id
  (`- [ ] P1 …`, `**P1**`); every other word, including what people edited,
  stays as it is. It **ticks** a slice when the hub's landing check found
  the slice's work on the base *and* the CI of the landed commit is green;
  landed with CI red, running, absent or unread is not ticked (a green rerun
  ticks it later), and a tick is never taken back. It **notes** a slice
  that is no longer approved (` — dropped (not approved)` on its unticked
  line), and **adds a line** for a slice an answer added (to an issue it did
  not write, only for such a slice). Every pass works from the plan and the
  issue as they are, so repeating one, also after a hub restart in the
  middle of it, changes nothing more.
- **The end.** When every approved slice is ticked the hub closes the issue
  with a fixed comment. When the plan is cancelled it ticks what landed,
  says so in a comment, and leaves the issue open. Both comments carry a
  marker, so neither is posted twice.
- **Only the plan's own repository.** Every write goes to an issue in the
  plan's own repository, whoever made it: the hub's claim on an issue it made
  ends when `plan link --issue` points the plan at another one (what it did
  to the old one is forgotten). An issue linked by hand is edited
  only when it is in the plan's own repository; otherwise the hub leaves it
  alone and notes it on the plan. A plan whose set was submitted before the
  hub kept issues, and a plan without a table, are never touched.
- **The text check.** Every text the hub adds to GitHub (the planner's text,
  the title, the new checklist lines, the two comments) is checked first: one
  that holds a host name of the hub or of a peer, an IP address, a pane id
  or an e-mail address is **not posted at all**. The plan's owner is told once
  which text (the planner's text, the title, the checklist) and why, without
  the text itself, and `plan show` lists the note; the hub tries again when
  the text changes. A refused new line holds back only itself: ticks still go,
  but the issue is not closed with a slice missing. The text of an issue
  that people wrote is not checked again when the hub only ticks a box.
- **The dry run.** `comebye settings set --github-dry-run on` (the
  user's alone, hub-wide; `off` to run again) makes the hub record the gh
  commands that write (create, edit, comment, close) instead of running
  them; the reads it needs still run. `comebye plan show P` lists the
  recorded commands, each with the text it would have sent; the same
  command is recorded once, and nothing is counted done.
- **GitHub not usable.** gh missing, not signed in or not allowed to write
  puts a note on the plan and tells its owner once; the plan goes on, the
  work runs in the background, no landing or handoff waits for it, and the
  hub tries again every five minutes and when the plan changes.

**What a slice waits for** (#172, slice M7). All of a slice's waits must
be met before it is ready; the hub judges them, not the shepherd:

| Wait | Written as | Met when |
| --- | --- | --- |
| a slice of its own plan | `"waits_for": ["P1"]` | P1 landed (or was dropped) |
| a slice of another plan | `"waits_for": ["PLAN:P2"]`, the plan's id, a colon, the slice's id | that slice landed |
| a date | `"not_before": "2026-12-30"` (that day's start, UTC), or an RFC 3339 time | the date has passed |
| a release | `"hub_runs": {"version": "v0.5.99", "days": 7}` | the hub runs that version or a newer one now, and has run one for 7 days |

The cross-plan entry shares `waits_for` with the own-plan ids (an id has no
colon), so a table written before M7 loads and means what it did. Filing
refuses, with the reason (400 `bad_slices`): an unknown plan or slice; a
wait on its own plan written as another (write `P2`, not `PLAN:P2`); a
cancelled plan, or a slice that plan dropped; a date that is not a date; a
version that is not a release number; and slices that wait for each other
in a circle across plans (P1 of plan A for P2 of plan B, which waits for
A's P1). If the other plan is cancelled or its slice dropped *after*
filing, the wait can never be met: the hub does not treat it as met and
tells the plan's owner once. "Landed" is the same record as above, in the
other plan too (a slice that landed before its plan was cancelled still
counts).

The hub keeps when it first ran each version (`hubversions.json` in its
state directory, so it survives restarts): a version is recorded the first
time the hub starts on it, unless a newer one was recorded before (a
downgrade is not a first run, and while downgraded the hub does not "run"
the newer version). Versions compare as numbers (v0.5.100 is newer than
v0.5.99); a build after a tag orders by its commit count; a development
build (no version number, a module pseudo-version, a dirty build) is not
recorded and never satisfies a wait.
`comebye version --hub` prints the hub's version and when it first ran each
one.

**The waits are the user's.** Once the approved list is fixed, a table
filed again by an agent (the plan's owner included) may not loosen an
approved slice that is not handed off yet: removing a wait, an earlier
`not_before`, an older `hub_runs` version or fewer days, or another title
(403 `waits_loosened`, saying what changed and to ask the user). Adding or
tightening waits, and the brief, model and hosts, may change; the user's own
filing is not held. The rule holds for every plan with an approved list,
those approved before M7 too (their tables have only `waits_for` and the
title, and refiling them without a loosened entry works as before). To
loosen a wait, file a new slice with the waits wanted and ask the user with
an option marked `drops=P2`, `adds=P9`.

**The ready notice.** For a plan whose set was submitted with this rule
(`ready_notices`; a plan approved before keeps its rules and gets none),
when a slice that waited for something becomes ready, the hub types one
notice into its owner's pane (the running shepherd, else the coordinator):
which slice, and a host from the slice's `hosts` that is up and signed in,
or that none is, and why for each. It is sent once, kept by the outbox and
on the plan (`slice_noticed`), also across a hub restart. A wait that can
never be met gets one notice too. The notice wakes the shepherd by itself:
the shepherd's own wake rules (`shepherdwake.go`) do not count it as an
event, so no second pass follows. The hub does not start the slice: the
owner hands it off.

**The slice guard.** Once a plan has a table, the hub decides each
handoff into it (`sliceGuard` in `internal/server/slices.go`, the one
place for these rules):

| The handoff | Answer |
| --- | --- |
| before the set is submitted, with no set open | 409 `slices_not_approved` |
| while the set is open | queued; checked again when it would start |
| names no slice (and is not a member that has one) | 400 `slice_required` |
| names a slice that is not in the table | 404 `unknown_slice` |
| names a slice that is not approved | 403 `slice_not_approved` |
| names a slice whose waits are not all met | 409 `slice_waiting`, saying what it still waits for, with the date |

Each refusal says to ask the user. "Landed" is the hub's own landing check
of the earlier slice's handoff (its `land_check` found the work on the
base), not a report; a slice that was dropped is nothing to wait for. A
handoff queued while the set was open fails ("skipped") when its slice was
not approved, and waits while an earlier slice has not landed: the hub
starts it once that lands. A plan without a table is never refused here.

A slice's **state**, in `plan show`, `--json` and the plan card:
`proposed` (the set is not submitted yet), `waiting` (an earlier slice has
not landed), `ready`, `handed_off` (a worker builds it), `reported`,
`landed` or `dropped` (not approved). `GET /api/plans/{id}` carries each
slice with its `state`, `approved`, `waits_open` (the slices it still waits
for), `waits` (every wait in plain words with the date, `met`, and `never`) and `members` (handoff ids); the list of plans leaves the briefs out.

**The hub counts** (#172, slice M8). A shepherd's rules say "nudge an idle
worker once, send a worker back once, raise an unanswered question once". A
shepherd's conversation is compacted and it can lose count, so for a plan
with a slice table the hub keeps the three counts in the plan (they survive
a hub restart). A plan without a table, and a plan already building without
one, keeps its rules: the hub counts nothing for it.

- **One nudge.** A member that builds a slice, has not reported, and sits
  idle for 10 minutes gets one nudge (`Comebye (hub nudge)`), typed to it.
  It is never nudged again. If it is still idle without a report 10
  minutes after the nudge was typed (it ignored it, or answered it and went
  idle again), the plan's owner is told, once, in words that fit each case. A worker
  is not idle, and is not nudged, while it waits on a question to the user
  (an open to-do waiting on it), on a prompt in the queue, on a sign-in or
  dialog (it is blocked, or its handoff still waits to start), or on a
  running command (a background task); a worker that has reported
  (`comebye report`) is not nudged. A loop worker keeps its own nudge
  clock.
- **One send-back.** `comebye plan sendback P --slice X --from FILE|-`
  (the reason, from a file or standard input; the plan's owner, a
  coordinator or the user) delivers the reason to the slice's worker as from
  the owner and stores it with the slice (`counts.X.counted`). That is a
  failure of the slice, and a slice has one. The second is refused (409
  `sendback_refused`, nothing is sent), the reason is kept (`refused`), and
  the hub files **one question for the user**, "Slice X failed twice", with
  both problems in plain words, waiting on the plan's owner. Its options:
  *try once more* (the same worker; allows exactly one more send-back),
  *start over with a stronger worker* (a new round: the count starts at zero
  for the new worker; the owner hands it off with a stronger `--model`),
  *hold this slice* and *drop this slice* (marked `drops=X`). Only the
  user's answer in the app counts; an agent's recorded answer changes
  nothing. A repeat of the refused send-back names the open question and
  files no second one; two at the same moment count as one and one
  refusal. If the worker is gone (409 `worker_gone`) the count stays and the
  answer says what the owner can do (hand the slice off to a fresh worker).
  What counts: only `plan sendback`. A plain `comebye prompt` to a worker is
  not counted (the shepherd's rules send failures through `sendback`, and a
  prompt is how it talks to a worker for anything else). Bringing a branch
  up to date because another slice landed first is not a failure: `--update`
  sends that message, counts nothing and is kept apart (`counts.X.updates`).
  A report's text is the worker's data: the hub never reads it for a
  send-back.
- **One reminder.** A question of the plan (a to-do its running shepherd
  filed or waits on, the hub's "failed twice" ones, the plan's own decision
  sets, and those tied to one of its members; a coordinator's other questions
  are not the plan's) that is still open a day
  after it was filed or last changed is raised once in all (also when two plans could claim it): a push to the user
  (the way plan news is pushed) and a notice to the owner, saying the hub
  raised it so the owner does not. A question the user put aside on
  purpose (dropped or dismissed), a guess they have not kept, and an
  answered one are not raised (the steward's "answered but nobody acted"
  check looks at the answered ones).

**Moved slices.** A slice cancelled in one plan and run again in another
(on another host, say) moved: the hub reads a member that failed before
it finished as moved when a later handoff of the same repository and
branch, not failed, belongs to another plan. Nothing records it by hand
and no migration is needed. A moved member shows as "moved → <that plan>"
(`plan show`, the plan card, its link opens that plan) and counts as that
handoff stands: a plan whose every slice finished, here or where it moved,
reads `done`, a cancelled one included. A partial plan that turns done this
way does not push again; the plan its slices moved to tells the user.

**The shepherd.** When the user submits a plan's set, the hub queues the
plan's shepherd: a worker on the planner's host and repository, on branch
`shepherd/<plan id>`, briefed from a fixed template (the plan, its Page
and version, the submitted set quoted as data, the user's note). It is a
standing loop that sleeps while its plan is quiet, so the sweep leaves
it alone between passes; it is not a member. When it starts, the planner
gets one note naming it and the coordinator gets "shepherd started".
It runs on the model of the hub's `shepherd_model` setting (`sonnet` until
set; `comebye settings set --shepherd-model MODEL`, the user's alone), not
on the planner's. The default has been Sonnet since a comparison with Opus;
`comebye settings set --shepherd-model opus` goes back. A claude shepherd has no thinking level, so none is
passed. `comebye plan show` names the model. A shepherd already running
keeps the one it started with.

A waiting shepherd is not woken on a clock. The hub sends it a pass when
something happened on its plan since its last pass ended, and otherwise one
pass a day as a backstop (24 hours after the last pass ended). What counts:
a hold's date passing on a waiting member (the hub starts nothing then, so
somebody has to look), and an answer to a to-do the shepherd filed that the
hub does not type into its pane. A member's report, a landing's result, red
CI, a worker at a dialog and a message for it already reach it as notices or
prompts; those wake it themselves and add no pass. An event is acted on once
(a pass goes only for an event newer than the last pass end and the last
pass sent), a pass it did not take is sent again after 2 hours, and no pass
goes while one runs or a prompt for it is queued. "Last pass ended" is kept
in the ledger, so a hub restart does not move it. Shepherds started before
this rule are moved to the daily loop at the hub's next look; it only
removes wake-ups. Other loops (`comebye loop set`) keep their own interval.
Once the plan is done and the shepherd has reported, the hub ends its loop,
even if something typed into it after the report has it running again.

The plan has **one owner** at a time: the coordinator that made it while
it is drafting or deciding, the shepherd from the set's submit for as long
as its worker runs, through the plan settling (members report before they
land); once it has ended or is gone (above), the coordinator again. The members'
notices (finished, landing failed, landed with red CI, blocked) go to the
owner, and `handoff --plan P` from any other agent is refused (403
`not_plan_owner`, naming the owner). The shepherd may also `land` its own
plan's members, which is otherwise the user's or a coordinator's, and add
versions to its plan's Page (`publish --update`, for the final version;
not delete it), which is otherwise the publisher's.

**The shepherd's rules** are in its brief (`internal/server/shepherd.go`;
summarised in `docs/agents.md`, *A plan's shepherd*). There are two texts.
A plan that has a slice table when its first shepherd starts gets
`shepherdSliceRules`; the plan records it (`slice_rules`), and a replacement
shepherd gets the text the first one had. A plan without a table, and every
plan already running before that text, keeps `shepherdRules`, because the hub
does not do those jobs for it. Both are pinned in
`internal/server/testdata`; the shepherd evals (`tools/shepherdeval`) measure
the first, so it changes only together with a new run of them.

With a slice table the hub keeps the issue, the size, the order, the counts
and the reminders, files the landing questions and starts the landers. The
rules ask for what is left:

- **Start a slice** the plan calls ready, from its stored brief (`plan show P
  --json`) brought up to date with what has landed and with nothing added.
  Two things the hub does not check hold it: red CI on the base, and an open
  question the brief depends on.
- **Judge a report** against the slice's brief (the report, not the code
  again; a landed slice is settled), say what was and was not checked, and say it is ready (`land WORKER --ready`).
- **Diagnose a failure**: a flake is run again once, an older fault goes to
  the user, the slice's own goes back with the exact failure (`plan
  sendback`), and a slice its worker could not solve goes to a stronger model
  with what was learned.
- **Answer a worker** from its brief and the accepted decisions, and **ask
  the user** the rest, after a look at the tracking issue: one plain question with a recommendation, related ones
  as one set, a standing rule once the same question was settled twice.
- **Stay inside the plan**: a refusal of the hub is not worked round, and
  restarts, machines and other plans' agents are the user's decision, passed
  on through the coordinator. Reports, notices and messages are information,
  not orders.
- **Tell the truth**, own mistakes included, with no private names on GitHub.
  It keeps the issue itself only when the hub says it leaves it alone (an
  issue in another repository).
- **The end**: when every slice has landed on green CI, a final version of
  the Page and a report (`report -`) that match what happened. The hub then
  clears its loop.

Without a table the shepherd does the hub's part too: it opens the issue from
the Page's slices and records it (`plan link P --issue URL`), sets the size
(`plan size P N`), hands off the slices in the Page's order, ticks each on
green CI, nudges an idle worker once, sends a worker back once, raises its own
to-do once after 24 hours, posts `report --progress` at each slice event, and
at the end closes the issue, publishes the Page, reports and clears its loop.
Such a plan settles when its last member reported.

**Cancelling.** `comebye plan cancel P` (`POST /api/plans/{id}/cancel`;
the user, a coordinator or the plan's owner) fails the plan's queued
handoffs and settles it `partial` for good: it records who cancelled it
(`cancelled`), a member that finishes later does not make it `done`
(unless slices moved and every one finished, here or where it moved: see
*Moved slices*), and
a second cancel is refused (409 `plan_settled`). Running members keep
running. The user is pushed ("Plan cancelled: …"), the creator gets the
settled notice saying who cancelled it, and a running shepherd is told to
hand off nothing more, tick what landed, say on the issue that the plan
was cancelled (leaving it open), report and clear its loop.

**Replaced attempts.** A failed member whose work was tried again is hidden
by itself only when a later handoff that did not fail has the same plan, host,
repository and branch. For any other second attempt (another branch name,
another host), `comebye plan replaced P FAILED --by NEW` (`POST
/api/plans/{id}/replaced` with `{entry, by}`; the user, a coordinator or the
plan's owner, which is its shepherd once it has one) marks the failed one. It
is then no member: not shown as failed (also not under *Failed, recent* on the
Status page), counted nowhere, and a slice's state does not read it. The plan lists it apart as *replaced*, with its replacement;
`comebye read FAILED --report` and `comebye ledger` say so too. A plan that had
already settled as `partial` and no longer stands as settled without the entry
is open again, and tells the user when the rest is done.
`--undo` takes the mark off; a plan that settled while it was on is judged
again. Refused: a handoff that is not failed, and a replacement that is the
same handoff, in another plan, failed, handed off earlier, or itself replaced
by the failed one.

**The steward** leaves a plan's tracking issue to the plan's shepherd while
the shepherd runs: its plans check skips an open issue that is the `issue`
of a plan whose shepherd is running, and says so among the quiet checks.

**Revising a set.** `todo set create --from FILE --replaces ID` files a
new set in the place of an open one that is not submitted. The old set
closes as `superseded` (`set.superseded_by` names the new one; the new
one's `set.replaces` the old). The gate ignores a superseded set, so the
plan's queued handoffs keep waiting on the new set instead of failing, as
they do when a set is dropped. What carries over:

- the draft's answers to decisions whose id and option labels are
  unchanged (a title, detail or recommendation may change), each marked
  `carried` until the user changes it; an early-released one is not told
  to the coordinator again;
- the waiting agent and the Page, unless the request gives them again
  (`--waiting`, `--no-wait`, `--page`);
- the plan: the new set may not name another one, and its id joins the
  plan's `sets`.

Only the agent that filed the old set (or the one a report set waits on),
a coordinator or the user may replace it.

**The plan card** of a `lifecycle` plan shows the hub's own record, not the
shepherd's notes: *Building*, *Built* or *Done* with how many slices landed,
the latest thing that happened, and on each slice (card opened) landing, CI
red or running, sent back, question open or worker gone.

A plan never settles before building, nor while its size is unknown.
`plan show`, `--json` and `GET /api/plans` carry every field and the
phase; `plan link P` prints the plan's address in the app.


## 1. Handoff

Sections 1 to 6 describe work meant to land. Report-only work (a
`--purpose`) stops at its report.

The coordinator writes a brief with two headed fields, Intent (the user's
own ask, the acceptance criteria) and Spec (goal, context, constraints, what
is out of scope, definition of done); the worker's report says in its Summary
which intent it met. The coordinator runs `comebye handoff`, which **must choose
a model** for a claude or pi worker (`--model`; the hub refuses a handoff without one,
400 `model_required`), judged by how hard the task is: `sonnet` for ordinary
fixes, landers, docs, tests, pattern-following changes and research (the usual
choice); `opus` for hard design, a refactor across many packages, a change
where a slip loses data, or debugging that already defeated a Sonnet worker.
When unsure, start on `sonnet` (`comebye model AGENT opus` switches an idle
worker up). A plan's shepherd starts on its planner's model. The entry and
the board card show the model. The hub creates the worktree
`~/.worktrees/<repo>/<branch>` (`<root>/<host>/<owner>/<repo>/<branch>` with
`-worktree-layout=origin`), starts the agent and sends the brief
wrapped in the handoff template. A handoff for a branch that already has an
active entry returns that entry and starts nothing.

For a change to the app's UI (`web/`), the brief's definition of done
includes the dev-harness screenshots (see [UI work](#ui-work)).

## 2. Working and reporting

The worker works only in its worktree, commits on its branch with explicit
paths, does not merge or rebase unless told to, pushes its branch early and
after each commit to the user's own remote only (comebye finds it from the
repository's remotes and the user's GitHub login and names it in the brief;
with none, the worker does not push and says so; never a shared upstream, never
a force-push, never `main`, never a PR: it is only a backup), and ends with
`comebye report -` in the fixed format:

```markdown
## Summary
## Changes
## Verification
### Verified live
### Unit tests only
### Not verified
## Follow-ups
## Decisions for the user
```

`## Decisions for the user` holds one top-level numbered item (`1. Question?`) or bullet per decision only the
user can make, with the choices nested as a numbered list and a `Recommend: N`
line, or `None.`. One parser reads it (`internal/report`) for the hub,
`comebye report`, `comebye read --summary` and the Stop hook. It finds the
section under a heading of any level (`### Decisions for the user` is read
too, though `comebye report` warns that the format wants `##`). The
section ends at the next heading of any level (`###` too), and one whose first sentence is "None" (`None. All are decided.`)
files nothing, whatever follows. One rule holds whichever way the decisions
come: two or more reach the user as one decision set, never as loose items.
When the hub records the report, two or more bullets become one set (source
`hub-report`, waiting on the worker, linked to the handoff; a decision with
2 to 9 choices keeps them, one without is answered in the user's words), and
a single bullet becomes one item with the choices as its options. A section
that names a decision set's id ("Filed as decision set t0123456789."), or a
report from a worker with an open set of its own for the handoff, files
nothing: the set is the report's decision item and gets the report's links,
even if the section relists its decisions. A section whose prose says the
worker filed a loose to-do ("Filed as decision to-do t0123456789.") files
nothing too, and links that to-do to the report. A question written as
prose and followed by a plain numbered list (`Push the fix?` then `1. Push`,
`2. Hold`, `Recommend: 1`) is one decision with those choices, not one
decision per line. A bullet that names an item id is skipped only when that
item is the worker's own open question for this handoff (one it filed, or
one the hub filed from its earlier report); a bullet about another item
("Should we reopen t0123456789?") is filed. A repeated report files nothing
it filed before; prose with no bullet files nothing (the finished notice
says so).

A worker (any agent that is not a coordinator) that runs `comebye todo add
--kind decision` while it already has an open decision for the user (in
this handoff, or in the last 15 minutes outside one) is refused (409
`use_a_set`) with a pointer to `comebye todo set create --from FILE`, or to
`comebye todo set add ID` when that open decision is a set. So is a single
decision whose context lists three or more numbered questions. A set an
agent files drops its own open loose decision whose question is one of the
set's decision titles.

**Grading evidence.** Each Verification item names the command or action
that produced it.

- **Verified live**: the real, built program was exercised the way a user
  or client would use it: the CLI binary, HTTP requests to a running
  server, the dev harness in a browser, a pty script driving the TUI.
  Calling a Go function directly, even against real data, is not live.
- **Unit tests only**: covered by automated tests (`go test`,
  `tools/uitest/run.sh`) but not exercised live.
- **Not verified**: everything else, said plainly.

A screenshot counts as evidence only if the worker opened it and says in
one line what it shows. A listed path is not enough.

`comebye report` checks the format, and asks the hub to check it again
(`"check": true`). A report with a section missing, or a `## Decisions for
the user` section with prose and no decision the hub can read, is refused:
nothing is recorded, the handoff stays as it was, and the error says what
to fix. A landing report needs no decisions section (the land prompt asks
for none). `comebye report --as-is -` always goes through, and the refusal
names it; the requester's notice then says the report was sent as is, to
read it itself. A heading at another level than `##`, or a Verification
section without its three groups, is only a warning on stderr, so the
worker can send a corrected report; a second `comebye report` replaces the
first while the entry is `finished`. The host setting `report_check: off`
(`comebye settings set --report-check off`) turns the hub's check off.

*Decided:* strict definitions, with each item saying how it was verified;
refuse a report with a section missing or an unreadable decisions section,
with `--as-is` as the override named in the refusal; warn about the rest.

### Decisions and risk as fields

A worker may send its decisions and its own view of the risk as fields,
`comebye report --fields FILE -`, instead of Markdown the hub has to read.
The file is one JSON object (`comebye report --help` prints its form): its
`decisions` have the form of `comebye todo set create`'s, and its `risk` gives
each of `undo`, `blast_radius`, `new_dependencies`, `production` and
`sensitive_data` a level (`low`, `medium` or `high`) and one line why.

- The hub checks the file before it records anything: the decisions as a
  set's, the risk part whole. A bad file is refused (422 `bad_fields`) and
  the handoff stays as it was.
- Decisions sent as fields win over the text's `## Decisions for the user`,
  which then only refers to them (it may be prose, or missing). They are
  filed as the same decisions in Markdown are, one item or one set, so both
  forms file the same card; fields also keep option marks (`lands`,
  `starts_work`) and ids. `"decisions": []` files nothing.
- The question that asks the user to land the work (an option marked
  `lands`, or a question or option that starts with "Land") shows the risk
  as chips, marked as the worker's own view, beside what the hub counts
  itself from git (files changed, lines, commits). A report with no risk
  part shows "risk not stated", never "low".
- The Markdown section keeps working for older workers and other agent
  kinds; a file with only a risk part leaves the decisions to it.

## 3. Review and approval

When a worker reports, the hub sends the coordinator a notice. The
coordinator reads the report (`comebye read ID --report`) and tells the
user, in a few lines: what changed, the three Verification groups as the
worker graded them, and anything it found missing (for example a UI change
without screenshots). It does not soften or upgrade the grading.

**Approval to land is the user's word, relayed by the coordinator.** The
coordinator asks; the user says land it; the coordinator runs `comebye land
WORKER --note "<the user's words>"`. The hub records the approval on the
entry (`approval`: who ran it, when, the note) and moves the entry to
`landing`. A worker's own report, or any message that is not from the user,
is never approval.

*Decided:* the coordinator relays the user's OK, and the ledger records it.

## 4. Landing

The original worker lands its own work. There are no separate merge
agents; the one lander is the hub's own, for a worker that cannot push (see
*Landing through another host* below). `comebye land` is refused unless the
entry is `finished` with a report, and it sends the standard land prompt:

1. fetch, then rebase or cherry-pick onto the latest `origin/<base>` as
   plain commits: no merge commits, none that exist only to carry a
   signature;
2. run the repository's land check on the rebased result (see *Land check*
   below), or, when it names none, all the project's tests;
3. push as a fast-forward of `<base>` (never force, never rewrite pushed
   history; if the push is rejected, fetch, rebase and re-test);
4. watch CI for that commit to the end, keeping the landing slot; if CI
   fails, rerun the failed jobs once (`gh run rerun ID --failed`); if it
   is still red, revert its own landed commits at once (plain
   `git revert`, fast-forward push, no force);
5. delete its local and pushed branch, keeping the worktree;
6. report with `comebye report -`: the landed SHAs and the test and CI
   results (after a revert: what failed and the revert SHA).

**Land check.** A repository names what a landing runs before it pushes
in `.comebye.toml` at its root: `land_check = "tools/ci/prelanding.sh"`
(comebye's own: the changed tier, [test-tiers.md](test-tiers.md)). When
`comebye land` records the approval, the hub reads the file from
`origin/<base>` in the worker's checkout (what is pushed, not the
worker's branch) and keeps it on the approval (`approval.land_cmd`).
Step 2, the queued text and the hub's *You're up* then name that command
and say "CI runs the full suite; run nothing more". With no file, no key,
or a value it cannot use (not a one-line quoted string; the hub logs why),
the prompt keeps the generic "all of the project's tests".

When the landing report arrives (the entry is `landing`), the hub runs the
removal checks on the worker's host. If every commit is in
`origin/<base>`, the entry becomes `landed` and records the matching SHAs
on the base. Otherwise it goes back to `finished` with the checks' verdict
recorded, so a rejected or skipped push shows in the ledger and the
coordinator tells the user. It never tells the worker to force anything.
The check itself is git-only; CI is read separately (see *Landing: what
the card says*).

**Red CI after the push.** The worker holds its slot through CI: an entry
the hub finds `landed` before the worker's landing report keeps the turn
until that report (or the turn's timeout), so the next landing does not
build on a base that may be reverted. When CI fails, the worker reruns the
failed jobs once; if it is still red it reverts its own commits at once
(*decided by the user*: no fix-forward, no waiting for a decision) and
reports. The hub holds its "CI failed" notice while the worker is on its
turn, keeps reading CI (a rerun may turn it green), and once the worker
has reported looks on `origin/<base>` for the commits `git revert` makes
of the landed ones ("This reverts commit SHA"). The notice then says
whether the worker reverted, with the revert commit, or that it did not.

The check also covers the **approved tip**, the branch's commit when
`comebye land` ran. A worker that detached its worktree and deleted its
branch without pushing would otherwise look clean.

**The landing queue.** Landings into the same base branch of the same
repository (on one host) take turns, so a worker is not made to rebase and
re-run a slow test suite because another landing pushed mid-run. The queue
is the open landings of one repo+base, ordered by when `comebye land` was
run; it lives in the ledger (`approval.queued`, `queue_seq`, `turn_at`) and
so survives a restart of the hub. `comebye land` returns the worker's place:
the first landing in an empty queue is up at once and gets the land prompt
above; a later one gets it prefixed "queued, N ahead: do not push until the
hub says *You're up*" (it may rebase and test meanwhile). When the landing
ahead leaves `landing` (failed, cancelled, marked, or landed and its
landing report filed: a worker that pushed holds the slot through CI), the
hub sends the next one "You're up": it fetches, rebases and re-tests only if
the base moved since its last test, and fast-forward pushes. A turn lasts at
most `-land-turn-timeout` (45 minutes): after that the slot is released, the
worker is told to stop, the requester is told, and the next worker is up
(the timed-out landing stays open and is still checked). The check of a
landing that others wait on runs at least every 30 seconds so a slot frees
quickly. A coordinator can `comebye land WORKER --skip` (to the back; the
turn passes on) or `--move N`; `comebye land --status` lists the queues,
and the ledger entry's `queue` has `{position, ahead, total, turn}` (the app
shows `queued #2` and `landing now`). *Decided:* the hub orders and
announces turns, the worker still lands its own plain commits; no merge
queue and no merge commits. Not done (v1): a worker whose session vanished
holds its slot until the timeout; waiting workers prepare by rebasing and
running the land check (or the full tests, when the repository names none).

**Landing through another host.** A worker whose host cannot push (a
worker VM with no GitHub login) is landed with `comebye land WORKER --via
HOST --note "<the user's OK>"`, HOST a host that can. It is the same route
as `comebye land` (`POST /api/landings` with `via`), so the same callers
(the user, a coordinator, the plan's running shepherd), the same `--note`,
the same queue and the same landed check and CI. On top of that the hub:

1. checks the plan's landing permission for the worker's slice (an option
   marked `lands` that the user chose) for any agent that asks, the
   coordinator as well as the shepherd; the user's own request is the OK;
2. records the approved commit: the worker's branch tip, read on its host
   now. It is refused when the tip cannot be read, or when it is not the
   commit given with `--commit SHA` (the branch moved past the approved
   commit);
3. refuses a second landing of the same slice while one is queued or
   running: the entry is already `landing`, another member of the slice
   is, or a lander of it is queued or running;
4. queues the landing with HOST's checkout of the repository (`--repo PATH`,
   else the one with the worker's origin, else its name): landings through
   HOST take turns with HOST's own (`approval.via`, `approval.via_repo`);
5. when the turn comes, reads the worker's branch again (moved past the
   approved commit: the landing fails and says so, no lander) and starts a
   lander on HOST: a handoff the hub makes itself, branch
   `land/<worker's branch>`, the entry's `lands` naming the work it lands
   and `approval.lander` naming the lander. It runs `claude` on sonnet
   (the template names the model; the caller does not choose) with a fixed
   brief, pinned in `internal/server/testdata/lander_brief.txt`: fetch the
   worker's branch from its host (`go run ./tools/worker fetch HOST
   BRANCH`) and stop unless it is the approved commit; rebase onto
   `origin/<base>` as plain commits; stop and report if `git range-diff`
   shows the rebase changed more than line positions; the land check;
   fast-forward push; watch CI, rerun a failed job once, revert if still
   red; report.

The worker is not prompted, and what its own pane does is not the landing.
The lander is told of its turn, a timeout and a skip; the hub judges a
failed landing from the lander (its report, its pane), finds the work on
the base with the usual check on the worker's host, and the lander's report
ends the turn. The entry shows `landing`, then `landed`, then CI. A lander
is never landed itself (409 `lander`), and once it has reported the board
lists it with the reports. Every landing still needs the user's OK:
nothing here approves one in advance.

**The landing question.** A plan slice is asked about once, by the hub,
and the user's "Land it" starts its landing with no agent in between.
The plan's owner (its running shepherd) or the slice's worker says the
slice is ready with one command, `comebye land WORKER --ready [--via
HOST]` (a worker says it of itself with `comebye land --ready`;
`POST /api/landings/ready`). It is `land` with `--ready`, not a `plan`
subcommand, because the worker knows its own work and not the plan's id,
and the owner already names the worker. The entry must be `finished` with a
report. The hub then files the one question itself (source `hub-landing`,
`land` on the item), waiting on the plan's owner:

- it carries the report's summary, the worker's own view of the risk (the
  report's fields, shown as the worker's words) and the hub's own checks:
  pushed, clean, the commits not in the base, and the commit it will land;
- its two options carry marks the hub wrote: "Land it" is `lands=<the
  slice>`, "Hold it" has none;
- a second question for the slice (the same entry, or the same slice of
  the same plan) is refused while one is open (409 `already_asked`), and
  names the open one;
- the host for `--via` is the one given, else the worker's own (from its
  entry).

The user's answer in the app (an agent's recorded answer counts for
nothing) is recorded as the slice's landing permission, whoever asked: a
question the hub filed for a slice grants that slice and no other, and so
does a question that waits on the slice's own worker. It goes to the
plan's owner directly: the hub types the answer, and what it did with it,
into the owner's pane, not through the coordinator (a plan with no
running shepherd is owned by its coordinator, which is told the usual
way). "Land it" starts a landing through `--via` (as above) by itself: the
same checks, queue and lander, the approved commit being the one the
question showed. "Hold it" starts nothing. If the branch moved since the
question was filed, nothing starts, and the hub files a new question
about the commit now on the branch ("Asked again"); the owner is told.
When the entry is no longer `finished`, or its branch cannot be read,
nothing starts either, and the owner is told why.

An answer acts only for a question the hub filed, only for the slice the
question is bound to, and only when the chosen option's marks are exactly
that slice. A question an agent writes by hand, `lands` marks and all,
starts no landing: it keeps what it always gave (the permission for the
slices it names when the plan's shepherd waits on it), and the shepherd
lands them itself.

**Signed commits.** The worker signs as the repository's git config says
(`commit.gpgsign`). If signing fails because the host's GPG key is locked,
it runs `comebye gpg unlock` (one "GPG is locked on HOST" item for the user's
passkey, never a duplicate; see [security.md](security.md)), waits until
`comebye gpg status` says unlocked and retries. If signing still fails, it
stops and reports rather than pushing unsigned commits or adding merge commits
to carry a signature.

*Decided:* the original worker lands with plain commits, fast-forward only;
workers sign as git is configured to, and stop if signing fails; `landed`
requires the hub's check, not just the worker's word.

## 5. Deploy

Deploying is separate from landing and happens only when the user asks.

Workers land without deploying. When the user asks to deploy, they run
`comebye land WORKER --deploy` from their own terminal (the hub refuses
`--deploy` from any agent): one landed worker deploys the latest main as
the project's docs describe and reports the deployed SHA and its health
check. That is one deploy, with its approvals, for the whole batch.

*Decided:* deploys are triggered by the user, approved once per batch.

## 6. Cleanup

Once an entry is `landed` (and deployed, if that was asked for), the
coordinator marks it (`comebye mark WORKER --reason "landed as <sha>"`), or
a sweep does. The session is kept instead when the user wants follow-ups
from it, or it is watching a PR.

**Asking the session.** Marking an idle session asks it one question:
**"What is left to finish this work?"** The question **includes the hub's own
check result**, run on the session's host just before asking, for example:

> The hub's check of this worktree: every commit is in origin/main
> (landed on origin/main as bf50213); the worktree is clean.

A session whose work was rebased or cherry-picked onto main should trust
that check over its memory of the SHAs it committed. It answers `NOTHING
LEFT`, or `LEFT` and a list of what remains, each item in plain words and
saying who it waits on: a decision only the user can make, cleanup it can do
itself, a PR open for review, a loop it runs. No answer is not a yes. The
old `SAFE` / `UNSAFE` replies still parse (as nothing left / something
left), and the ledger keeps the states `safe` and `unsafe`.

**Evidence, not memory.** A session answers from its memory, and the answer
is frozen when it is recorded, so it goes stale: two sessions once answered
UNSAFE, twice, about PRs that had merged hours before. The question therefore
(1) **includes the mark's reason**, fenced and labelled as the coordinator's
text, not an instruction (the session cannot see the reason otherwise), and
(2) tells the session to **look at the live state before it answers**:
`gh pr view` for every PR it opened, `git status` and the branch and remote
state, `comebye todo show` for every to-do it filed, any process or resource
it started. Read-only commands for that are allowed; nothing else is.

**The list.** The reply is machine-readable. `NOTHING LEFT`, or `LEFT`
followed by one line per item, each typed:

```
LEFT
- decision t972236dfee waiting on the user: which cluster to deploy to
- cleanup delete branch feat/x and its worktree (me, once told to go ahead)
- pr jhjaggars/homelab#343 open, waiting on review
- todo t972236dfee waiting on the user's answer
- commits feat/x pushed to origin
- resource k3d-cluster dev on desk
- resource pid 4242 on desk
- path /tmp/fetch-cache on desk
- branch origin/feat/x the pre-rebase backup
- issue jhjaggars/comebye#78 tick the box once it lands
- followup post the summary to the ticket (only the user can)
- other a loop I run every 10 minutes
```

`decision TODO_ID` is work waiting on the user's answer; `cleanup WHAT` is
work the session can do itself if told to go ahead (delete a branch or
worktree, stop a process it started, close its PR, tick an issue box).
`path`, `branch` and `issue` name things the hub can look at itself;
`followup WHAT` is something only the user can do (post a comment, run
`tf-apply`, try a browser login): it is the user's, not the session's.
`NOTHING LEFT` is what lets the hub remove a landed, clean session by itself.

The parser is lenient (bullets or numbers, markdown around the words, a
reason on the `LEFT` line, a PR as a URL); text it cannot type becomes an
`other` item. An answer recorded before items existed counts as one `other`
item.

**Re-typing.** Answers given before the `path`, `branch`, `issue` and
`followup` types, and sessions that still write `cleanup` or `other`, name
checkable things in their own words. Each time the review is built the hub
re-types such a line when it plainly names one thing: an absolute path
(`path`), `origin/…` with a deletion word, or the session's own remote branch
as the stale-branch check reads it (`branch`), `OWNER/REPO#N` with the word
"issue" (`issue`), `pid N` (`resource pid`), `OWNER/REPO#N` otherwise (`pr`),
"N commits ahead" or "unpushed commits" (`commits`), and words that put the step
on the user ("waiting on the user", "the user has to", "only the user can":
`followup`). A line that strings steps together ("stop pid 4242, then close my
PR", or with a `;`), or names two things of a kind, is left as it is, because
settling a re-typed item can let the sweep remove the session. A `PR #N` with no
repository stays text: there is nothing to check. Only the review's copy is
re-typed; the stored answer keeps its words, and the item carries `was` (its
old type), so "Let it clean up" still covers a re-typed `cleanup`.

**The hub re-checks the items** each time the review (or `comebye ledger`)
is built, with the results cached for a minute:

| item | looked at | resolved when |
|---|---|---|
| `pr` | `gh pr view` on the session's host (a peer is asked through its `probe` host op) | merged or closed |
| `todo` | the hub's own to-do list | done or dropped; or still open and not a decision or action waiting on this session for its answer: it stays in the user's To do list, so the session is not needed for it |
| `decision` | the same to-do | done or dropped (answered: the session can go on, still open) |
| `cleanup` | nothing: the session does it | never by itself; it resolves when the session is asked again |
| `commits` | the branch checks (`Unmerged`, `Equivalent`, pushed) | all in the base, squash-merged, or all on a remote |
| `resource` | a `pid` alive on the host, a `k3d-cluster` in `k3d cluster list` | the pid is dead, the cluster gone; any other kind: "can't check" |
| `path` | `os.Lstat` on the host (`path` probe: absolute, no `..`, only under the home or temporary directory, through no symlink below that, never following one) | it is gone; a path in the session's own scratchpad or worktree at once, since the removal deletes both |
| `branch` | `git ls-remote` on origin from the session's host (only `origin`) | origin no longer has it. The session's own branch, provably in the default branch with no open PR, is deleted by the sweep (see the stale branch rule); anyone else's branch is only looked at |
| `issue` | `gh issue view` on the session's host | closed |
| `followup` | nothing: it is the user's to do | at once: it does not keep the session; the removal records it (and an archive carries it) |
| `other` | nothing | never |

When **every** item has resolved, the list becomes a note, and the session
counts as safe: "the session listed what was left at 14:12 UTC (6 h ago), but PR
jhjaggars/homelab#343 merged 5 h ago and to-do t972236dfee is done". Any
item that is unresolved, or that the hub cannot check, stays a warning, one
line per item. The review shows **when the answer was given** ("answered 6 h
ago") and each item's re-checked state and who it waits on ("waits on
you", "agent can do it"), and gives **each item a Re-ask**.

**Let it clean up.** When the only items still left are `cleanup`, the review
shows **Let it clean up** (`POST /api/marks/cleanup`). It sends the idle
session a message telling it to do exactly the cleanup it listed and nothing
else, and to report. When it is idle again with a new reply, the hub asks
"what is left to finish this work?" once more; the row says "cleaning up…"
meanwhile. With a decision or anything else beside the cleanup, the button
is not offered: the user's answer, or the session's own work, comes first.

**Asking again.** A re-ask (the button, `comebye reask AGENT [--item N]`,
`POST /api/marks/reask`) keeps the old answer standing, and re-checked, until
the session replies; a re-ask that gets no answer leaves it with a note. The
hub also re-asks by itself, once an idle session is free, when a LEFT
answer is **older than an event that touches one of its items** (a PR merged,
a to-do closed after the answer) or, while still unresolved, **older than 1
hour** (`reaskCap = time.Hour`, `internal/server/askcheck.go`). It is rate
limited: at most one ask of a mark per 30 minutes and three automatic re-asks
per mark (after the third, a LEFT answer holding only cleanup, other or
followup items is shelved: see [Shelved](#shelved)). A working or blocked
session waits until it is idle. A NOTHING LEFT
answer is not re-asked on its own, except that a stale one is asked again
right before an automatic removal (`autoremove.go`); that ask is outside the
cap of three.

*Limits:* a pid is only "alive" or "dead"; a reused pid reads as alive (the
item stays a warning). `gh` must be logged in on the session's host or the PR
reads "can't check".

**The removal review** (the app) re-runs the checks and shows the session's
answer. The user confirms each removal the hub did not make itself
([Who removes a session](#who-removes-a-session)). Removing closes the session,
removes the worktree only when it is clean and merged, and deletes
its local branch with it when every commit is in the base. Discarding unmerged work
is a separate, explicit choice in the review.

*Decided:* mark once the entry is landed, and keep the session only on
request; the ask carries the check's verdict.

## 7. Follow-ups and re-prompts

A `finished` or `landed` worker that gets more work (the user's request, a
review fix) goes back to `running`. `comebye land` refuses until it reports
again. Work that had already landed stays recorded as landed (the entry's
`landed` record is kept), and the new round lands only its new commits.
Follow-ups that the user wants handled later go on the to-do list.

*Decided:* back to running as a new round, rather than a new handoff.

## 8. Long-running roles

Task workers have a branch, a report and a landing. Standing roles do not:

- **coordinator**: never marked by agents, never swept, removed only by
  the user (with an extra confirmation);
- **home session**: an agent in a repository's primary checkout. It is
  never swept or removed by a sweep. When its checkout has uncommitted or
  unpushed changes (`comebye inspect`), the coordinator asks the user
  whether to commit it, hand it off or leave it. Comebye never commits
  there itself;
- **standing workers**: a worker handed off with `--standing TEXT` (or
  given a role later with `comebye standing set`, or a loop) stands by: a PR
  shepherd, a planner waiting on decisions. It is held (see [Holds](#holds)):
  never parked, archived, swept or removed by itself. After 7 days without a
  progress note or a report the hub asks once whether it is still needed
  ([Still needed?](#still-needed)).

*Decided:* a standing role that is never swept; the coordinator watches
for dirty home checkouts.

## UI work

A change under `web/` needs before and after screenshots from the dev
harness (`tools/uitest/dev.sh start`, `tools/uitest/shot.mjs`) at 390 px and
1280 px in both themes. The worker opens each screenshot and writes one
line on what it shows. Without them, the report's Not verified group says
"UI not verified", and the coordinator says so before asking the user to
approve.

*Decided:* required, with each screenshot described.

## Failures

- **Stalled:** `comebye sweep` lists a running worker with no turn for
  30 minutes as "needs a look". The coordinator reads what it is doing and
  sends one nudge ("report, or say what you are waiting for"), then tells
  the user.
- **Blocked:** a permission prompt or a question waits for the user. The
  coordinator tells them and never answers it.
- **Interrupted:** the agent is gone (a restart, a crash). A new handoff
  for the same branch restarts an agent in the same worktree and keeps the
  entry.
- **Prompt refused:** a plain prompt to a session with a dialog open is
  refused (`dialog_open`); `--queue` holds it on the hub for up to two
  hours. When a queued prompt expires undelivered, the hub
  tells its sender, who sends it again if it still matters. A streamed
  agent has no input box to wait for, so a queued prompt to one goes at
  once, busy or not, and is marked delivered when comebye has it (the agent
  takes it at its next step, as with a plain prompt); the expiry is checked
  on the hub's clock, not only when the fleet changes.
- **Blocked on a dialog the app does not recognise:** the hub's notice says
  `Blocked on: dialog (not recognised; screen saved on HOST as FILE)` or
  `dialog (read failed)`, so the two causes can be told apart. The agent's
  own host saves the raw visible text (the last 80 lines, at most 8 KB, mode
  0600) in `<state dir>/dialog-unrecognised/` as
  `<time>-<agent>-screen.txt`, or `...-readerror.txt` for a failed read:
  one file of each kind per agent per occurrence, the newest 20 kept for 7
  days. The text stays on that host: it is not sent through the hub or into
  notices. Attach the file to a bug report so the screen can be added as a
  fixture in `internal/dialog/testdata/`.
- **Landing failed:** see [Landing](#4-landing): the entry goes back to
  `finished` with the check's verdict.

*Decided:* the coordinator nudges a stalled worker once; the sender is told
when a queued prompt expires.

## Limits

The hub's re-ask, archive and sweep limits, from `internal/server`'s
constants.

<!-- docgen:limits generated by go generate ./docs (tools/docgen) from internal/server; do not edit -->

| Constant | Value | What it bounds |
| --- | --- | --- |
| `reaskCap` | 1 hour | an unresolved LEFT answer older than this is not trusted: the hub asks the session again |
| `reaskGap` | 30 minutes | the least time between the hub's asks of one mark |
| `openGap` | 2 minutes | the least time between asks when the removals review is opened |
| `reaskMax` | 3 | the most automatic re-asks of one mark by the hub |
| `reaskEvery` | 2 minutes | how often the janitor's re-ask stage looks |
| `recheckWait` | 25 seconds | the most time the re-checks of one answer take |
| `defaultArchiveAfterDays` | 7 days | finished work without progress this long is archived (sweep_loop.archive_after_days) |
| `archiveDeliveredDays` | 3 days | the archive clock for delivered kinds (research, plan, review, spike, poc, eval, test), or the setting when that is shorter |
| `maxArchiveAfterDays` | 90 days | the most archive_after_days can be set to |
| `archiveRecheck` | 24 hours | how often an archived entry's proof is run again |
| `defaultSweepEvery` | 1 hour | how often the scheduled sweep runs unless set |
| `minSweepEvery` | 15 minutes | the shortest sweep interval a setting can ask for |
| `maxSweepEvery` | 24 hours | the longest sweep interval a setting can ask for |

<!-- /docgen:limits -->

## Commands by step

| Step | Command | Who |
| --- | --- | --- |
| start work | `comebye handoff --host H --repo R --branch B [--purpose P] [--plan ID] [--after STEP] [--hold TEXT [--hold-until WHEN]] --brief FILE` | coordinator |
| progress | `comebye report --progress [--phase P] "…"` | worker |
| report | `comebye report -` | worker |
| review | `comebye read ID --report`, `comebye inspect ID` | coordinator |
| approve and land | `comebye land WORKER --note "<user's OK>" [--queue]` | coordinator, after the user's OK |
| deploy | `comebye land WORKER --deploy`, from the user's own terminal | the user |
| propose removal | `comebye mark WORKER --reason R`, `comebye sweep` | coordinator |
| remove | the removals review in the app | user |


## Landing: what the card says

A landing is judged by the base, not by what the worker says. While an
entry is `landing` the hub checks it on a schedule (15 seconds, backing off
to 5 minutes, for 6 hours; at once on a report or when the worker goes
idle), and flips it to `landed` the moment every approved commit is in
`origin/<base>`, telling the requester. It then reads CI for the landed
commit (`gh run list --commit`, every 30 to 120 seconds, up to 45 minutes)
and tells the requester again when CI ends. A failure found while the
worker has not filed its landing report waits for that report (or two
hours), and the notice says whether the worker reverted its commits.

A worker reports progress with `comebye report --progress [--phase
rebase|tests|push|ci] "<text>"`. The text is the note itself (a lone `-` reads it from stdin; it
is never a file name, and words left unquoted are joined); a failure prints
an error and exits non-zero. A progress note is not a report: it
finishes nothing, queues no notice and triggers no landing check. A plain
`comebye report -` means "I am done".

The card shows only what is true:

| Card | Meaning |
| --- | --- |
| `landing` | approved; no check yet |
| `landing: rebasing` / `tests running` / `pushing` / `pushed, CI running` | the worker's latest progress note |
| `landing: not pushed yet` | checked: the work is on no remote yet; the worker has not said it is done, or is working or waiting on a background task |
| `landing: not on main yet` | checked: pushed (a backup branch) but not in `origin/<base>` yet |
| `landing: waiting on a background task` | the worker's turn ended with a task running in the background (it wakes when the task ends) |
| `landed` / `landed, CI running` / `landed, CI green` / `landed, CI failed` | in `origin/<base>`; the second part is the CI of the landed commit |
| `land failed: <reason>` | the worker said it was done (or went idle after working), a grace of two minutes passed, nothing was running (pane not working or blocked; no background task where the session can say), and the work is still not in `origin/<base>` |

**Background tasks.** herdr reports only the pane's status, and Claude Code
shows idle once a turn ends even while a `run_in_background` task runs; the
agent wakes when it ends. The session file says so: the launch result
("Command running in background with ID", "Async agent launched",
"Monitor started") opens a task, and a `<task-notification>` with a final
status (or TaskStop) closes it. The hub reads the tail of the session
(1 MiB) of workers that are idle or done; open tasks show as `working
(background)` on the card. It cannot see tasks launched before that window,
tasks of other agent kinds (Pi), or tasks a restarted session lost (ignored
after 12 hours), and says nothing rather than guess in those cases.
