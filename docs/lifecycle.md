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
grading, marking and removal), **workflows** that say which parts of it a
handoff uses, **typed waits** that say when something may start, and a
**backlog** on the hub that holds the work before it starts. Once work stops,
**one ladder by idle time** (active → parked after a day → archived after 7
days, 3 for reports → removed by the user) puts it away, and **one hold set**
stops that ladder for anything still in use ([The ladder](#the-ladder)). Items marked **(planned)** are
decided but not built yet; see [Build order](#build-order).

## Who acts

- **The user** decides: what to build, whether to land, whether to deploy,
  and every removal the hub cannot prove safe (confirmed in the app), and
  whether the hub removes the safe ones itself (see [Who removes a
  session](#who-removes-a-session)). Blocked dialogs are theirs to answer.
- **The coordinator** owns the backlog: it turns requests into backlog
  items and handoffs, picks each handoff's workflow, reads reports, files
  follow-ups, relays the user's decisions with `comebye` commands, starts
  approved items when their waits are met, and proposes cleanup. It never
  edits code, lands, approves or removes on its own.
- **The worker** (a task worker: one handoff, one branch, one worktree)
  does the work, reports, and after the user's OK lands its own work.
- **The hub** stores the ledger and the backlog, records the states and
  their history, captures reports, evaluates waits, runs the git checks,
  asks sessions what is left to finish before they are removed, and notifies the
  coordinator. It never lands or approves anything by itself. It does mark
  and remove: see the next section.

### Who removes a session

The hub marks finished work ready to remove by itself (the scheduled sweep,
and the auto clean-up of landed, CI-green work), and removes a marked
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
| `waiting` | `comebye handoff --after STEP` | coordinator | every STEP reported (hub starts it), `comebye release`, or `cancel`/a failed step |
| `running` | the handoff started the worker; or a finished/landed worker got more work | hub | the worker runs `comebye report`, or goes idle after working (hub takes its last reply) |
| `finished` | the worker reported | worker, hub | `comebye land` → `landing`; more work → `running`; mark → `ready_to_remove` |
| `landing` | `comebye land WORKER --note "<the user's OK>"` | coordinator, after the user OKs | the hub finds every approved commit in `origin/<base>` (`landed`), or the worker has said it is done or stopped with nothing running and the work is not there (back to `finished`, "land failed") |
| `landed` | the hub's check found every approved commit in `origin/<base>` (it polls while the entry is landing; the worker's landing report is not needed) | hub | mark/sweep → `ready_to_remove`; more work → `running` (a new round) |
| `ready_to_remove` | `comebye mark`, `comebye sweep`, the hub's scheduled sweep, or the app | coordinator, user, hub | unmark (Keep) → back, kept until its next round of work ends (see [Holds](#holds)); the user confirms, or the hub proves it safe ([Who removes a session](#who-removes-a-session)) → `removed` |
| `archived` | finished work put away: the sweep loop after 7 days without progress (3 for research, plan, review, spike, poc, eval and test work) or once a LEFT answer outlasts the hub's re-asks, or `comebye archived add` (see [Archived](#archived)) | hub, coordinator, user | `comebye archived restore`, a resume, a report, a progress note or a new commit → back to `finished` (or `running`); its work found landed → marked |
| `removed` | the user confirmed the removal in the app, or the hub removed it ([Who removes a session](#who-removes-a-session)) | user, hub | (final) |
| `failed` | the worker never started | hub | (final) |
| `lost` | the worker's host was removed from the hub, or its name taken over by another machine (a reused spot-worker name), before the work was reported. Entries follow one *instance* of a host (the hub's peer registry: a UUID, or the cloud instance id `worker create` records), so the new machine's panes never move an old entry. The branch and brief remain; `error` says why | hub | (final) |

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
| **parked** | idle a full day with a clean worktree and every park guard passing (`-park-mode auto`, the default; `suggest` only offers it) | hub (`autopark` stage) | worktree, branches, session; the pane is closed. *Recently closed*, Resume |
| **archived** | finished work with no progress for 7 days (`sweep_loop.archive_after_days`), 3 for reports (research, plan, review, spike, poc, eval and test work); see [Archived](#archived) | hub (`archive` stage) | worktree source, branches, transcript, scratchpad, a park record; only regenerable build output is cleared |
| **removed** | the user confirms in the removals review, or the hub proves it safe ([Who removes a session](#who-removes-a-session)) | user, hub | nothing on the host (the worktree is kept whenever anything is not provably in the base) |

- **The holds.** Anything in the [hold set](#holds) stops every clock on the
  ladder: a held agent is not parked, archived, marked or removed by itself,
  however long it sits. A standing agent quiet for a week is asked about once
  ([Still needed?](#still-needed)), never moved.
- **The fast path.** Landed work with commits of its own (one or more, every
  one in `origin/<default>`), CI green, a clean worktree and a SAFE answer is
  still marked and removed automatically (`autoclean`, `autoremove`), listed in
  the review for a day with an **Undo**. A branch with no commits of its own is
  not landed work: it follows the clock **(planned: #154, slice 4)**.
- **Archived work that never lands is kept** until the user removes it. Git
  still decides: the archive's daily proof sends work that landed since down
  the normal path (mark, proof, removal). Nothing removes archived work by age.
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
auto clean-up's mark, the archive clock, the archive's daily proof (work that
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
  the answer to the hub (`cron` on the agent record);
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
clock"), the auto clean-up does not mark it, and the archive's daily proof
leaves it archived. It follows the idle clock (park, then archive) like any
other idle work. Landed work with its own commits is removed automatically as
before, with the 24 h Undo. Nothing already marked is unmarked by this rule.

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

### Archived

Finished work that nobody is going to merge or look at soon is **archived**
(`internal/server/archived.go`): one name for finished work put away, with
parking as the mechanism under it. An archived session leaves the board's lanes
(the footer counts it: `loose.archived`), the removals review and the sweep's
"needs a look" count. It keeps its worktree source (dirty and untracked files
included), its local and remote branches, its transcript and its scratchpad;
its pane is parked, with a park record, so it can be resumed. Only regenerable
build output inside the worktree is cleared, and the bytes freed are recorded.

- **Who and when.** The janitor's archive stage, right after each sweep marks and cleans, with "Clean up
  automatically" on and its own setting `sweep_loop.archive_after_days`
  (default 7, 1 to 90; delivered kinds at most 3). It archives a session that is
  finished, or marked with a LEFT answer that is still unsettled (no re-ask or
  clean-up under way) or as delivered (a discard proposal), and whose last
  activity is older than that: the report, the latest progress note, the mark
  and its answer, a landing, a resume or a restore. Never a coordinator, a
  session without a worktree of its own (a home checkout), an agent that is
  working or blocked, a held one (see [Holds](#holds)), a pinned park record,
  or a member of a plan with steps still waiting.
- **When the re-asks run out.** A marked session whose LEFT answer came back
  after the hub's last automatic re-ask (`reaskMax`, 3) is archived at the next
  step, without waiting out the clock, when its items, re-typed and re-checked,
  are settled except for `cleanup`, `other` and `followup` ones, and `path`
  ones the session calls its own scratch that the hub looked at and found still
  there: nothing the hub can check or that is still moving. Those items go onto
  `archive.left` and show on its row (`comebye archived`, the app). An open
  `pr`, `todo` or `decision` item, or one the hub still checks (`branch`, any
  other `path`, a scratch `path` it could not check, `issue`, `resource`,
  `commits`), keeps it in the review, as before, until it settles or the clock
  runs out. No To do is filed for what is left. The other guards above still
  apply.
- **By hand.** The user or a coordinator archives at once with `comebye archived add NAME --reason "…"` (an agent never
  archives itself).
- **What it does, in order.** It checks the worktree on its host (read-only: the
  tip, the commits not in the base and those on no remote); parks the pane when
  the agent is live and idle (`parkAgent`, a dirty tree allowed, since nothing in
  it is removed); clears the build output over the host call `POST
  /api/buildout/clear`; then sets the status, moving the mark (if any) into the
  archive record, so the review forgets it but the "what is left" answer
  survives as `archive.left`. On a host that does not answer, the entry is
  archived at once and the clearing waits (`build_pending`) until the host is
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
  archived entry whose host answers. Work that has landed since (someone merged
  the PR) is unarchived and marked, and goes down the normal path: mark, proof,
  removal. A new commit on the branch brings it back to `finished`.
- **It comes back by itself** when its agent is resumed or works again (a new
  round), reports, or sends a progress note. `comebye archived restore NAME`
  returns it to the state it was archived from (its mark is not restored);
  `--resume` also resumes the parked pane.
- **Kept until you remove it.** Archived work that never lands stays archived:
  nothing removes it by age (park retention, which proposed removal after 14
  days, is retired; see [The ladder](#the-ladder)).
- **A host that gets destroyed.** A provisioned host is destroyed 3 days after it
  stops (`destroy_after_hours`), and its sessions are saved first, but not its
  worktrees. While an archived worktree on it has commits on no remote (or not
  known), the hub asks the host's provisioner to hold that timer
  (`POST /api/provisioner/host/hold`, 48 hours, renewed at every sweep) and logs
  "held the destroy timer of HOST" once; it lifts the hold when nothing there
  needs it. A destroy the user asks for in the app is not held.
- **What you see.** `comebye archived` lists them (name, project, branch, when,
  why, commits not in main, what is left, disk used, build output freed);
  `comebye ledger --archived` shows the entries; the "Hub did" line says
  "archived N sessions (…), freed X of build output", and the log has an
  `archive` event for each.

## Workflows

The workflow is a property of the handoff (`comebye handoff --workflow
TYPE`, recorded on the ledger entry and on its backlog item). Built today:
`--workflow` is an alias of `--purpose`, which takes the report-only kinds
(research, plan, review, spike, poc, eval, test; `smoke` is `test`) and is
recorded as the entry's `purpose`. Left out, the hub infers it from the
branch prefix and records `purpose_source: branch` (or `none`: work meant to
land); `ledger.EffectivePurpose` reads it, with the prefix as the fallback
for older entries. Every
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

The hub derives a **phase** from the record and its sets:

```
drafting → deciding → building → done | partial
```

- **drafting**: no decision set yet (or every set was dropped). The
  coordinator creates the plan first, without `--size`, then hands the
  planner off into it.
- **deciding**: a set naming the plan is open. Member handoffs queue; the
  planner is not a member and starts at once.
- **building**: a set was submitted, or the plan was made with a size and
  handed off without a set. On submit a plan without a size takes the
  number of handoffs queued on it; `plan size` corrects it.
- **done** or **partial**: it settled.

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
standing loop with a pass every 2 hours as a backstop, so the sweep leaves
it alone between passes; it is not a member. When it starts, the planner
gets one note naming it and the coordinator gets "shepherd started".

The plan has **one owner** at a time: the coordinator that made it while
it is drafting or deciding, the shepherd from the set's submit for as long
as its worker runs, through the plan settling (members report before they
land); once it is gone, the coordinator again. The members'
notices (finished, landing failed, landed with red CI, blocked) go to the
owner, and `handoff --plan P` from any other agent is refused (403
`not_plan_owner`, naming the owner). The shepherd may also `land` its own
plan's members, which is otherwise the user's or a coordinator's, and add
versions to its plan's Page (`publish --update`, for the final version;
not delete it), which is otherwise the publisher's.

**The shepherd's rules** are in its brief (`shepherdRules` in
`internal/server/shepherd.go`; summarised in `docs/agents.md`, *A plan's
shepherd*):

- **First**: it opens the tracking issue from the Page's slices (unless
  the plan has one) and records it with `plan link P --issue URL`, then
  sets the plan's size to the number of approved slices (`plan size P N`),
  since a settled plan does not grow.
- **Building**: one fresh worker per slice, in the Page's order, each with
  an Intent/Spec brief; it lands each slice on green CI when the set
  approved landing, ticks it on the issue, and posts `report --progress`
  at each slice event. It nudges an idle worker once and sends a worker
  back once (red CI, a review comment); a slice that fails twice, anything
  outside the set, deploys and releases go to the user as to-dos. A to-do
  of its own unanswered for 24 hours is raised once.
- **The end**: when every slice has landed, it closes the issue, publishes
  a final version of the Page, reports (`report -`) and clears its loop.
  The plan settled `done` when its last member reported; the shepherd's
  report is what tells the coordinator that it all landed.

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

A plan never settles before building, nor while its size is unknown.
`plan show`, `--json` and `GET /api/plans` carry every field and the
phase; `plan link P` prints the plan's address in the app.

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

## 1. Handoff

Sections 1 to 6 describe the `feature` workflow in full. The other
workflows use the same steps, minus the ones the table above leaves out.

The coordinator writes a brief with two headed fields, Intent (the user's
own ask, the acceptance criteria) and Spec (goal, context, constraints, what
is out of scope, definition of done); the worker's report says in its Summary
which intent it met. The coordinator picks the workflow, and runs `comebye handoff --workflow TYPE`
(usually as `comebye backlog start ID`). The hub creates the worktree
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

`comebye report` checks the format. A report missing a section, or the
three Verification groups, is still accepted, but the command warns the
worker on stderr so it can send a corrected report; a second `comebye
report` replaces the first while the entry is `finished`.

*Decided:* strict definitions, with each item saying how it was verified;
warn about a malformed report, don't refuse it.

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

The original worker lands its own work. There are no separate landing or
merge agents. `comebye land` is refused unless the entry is `finished` with
a report, and it sends the standard land prompt:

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

**Signed commits.** The worker signs as the repository's git config says
(`commit.gpgsign`). If signing fails because the host's GPG key is locked,
it runs `comebye gpg unlock` (one "GPG is locked on HOST" item for the user's
passkey, never a duplicate; see [security.md](security.md)), waits until
`comebye gpg status` says unlocked and retries. If signing still fails, it
stops and reports rather than pushing unsigned commits or adding merge commits
to carry a signature.

**Land modes (planned).** A repository can say how its work lands, in the
same file (`.comebye.toml`, `land = "push" | "pr" | "none"`); with no file
it is `push`:

- `push`: the flow above;
- `pr`: push the branch, open a PR, and watch it until it merges. The
  worker stays alive as the PR's watcher, and the entry is `landed` once
  the PR's commits are in the base;
- `none`: workers stop at `finished`; the user lands.

*Decided:* the original worker lands with plain commits, fast-forward only;
a per-repository land mode in a versioned file; workers sign as git is
configured to, and stop if signing fails; `landed` requires the hub's
check, not just the worker's word.

## 5. Deploy

Deploying is separate from landing and happens only when the user asks.

**Batched deploys (planned).** Workers land without deploying. When the
user says "deploy", the coordinator files (or starts) one `deploy`
workflow item covering everything landed since the last one, with the
recipe from the repository's `.comebye.toml`. It waits for the user's OK
(a `human` wait) and green CI on the base (see [Workflows](#workflows)),
so one approval covers the batch. The deploy report must show the new SHA running (a version or
health check). The hub records the deployed SHA and the one before it, and
a rollback redeploys the recorded previous SHA.

Until that is built: land each worker without `--deploy`. When the user
asks to deploy, the coordinator prompts one landed worker (or the home
session) to deploy the latest main as the project's docs describe, and to
report the deployed SHA and its health check. That is one deploy, with its
approvals, for the whole batch. `comebye land WORKER --deploy` still adds a
deploy step to a single landing.

*Decided:* batched and triggered by the user, approved once; rollback to
the recorded previous SHA. The second interview made it the `deploy`
workflow, gated by `human` and `ci_green` waits.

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
followup items is archived: see [Archived](#archived)). A working or blocked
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
**(planned)** The history counts rounds and keeps every round's report.
Follow-ups that the user wants handled later go into the backlog as
`proposed` items instead.

*Decided:* back to running as a new round, rather than a new handoff.

## 8. Long-running roles

Task workers have a branch, a report and a landing. Standing roles do not:

- **coordinator**: never marked by agents, never swept, removed only by
  the user (with an extra confirmation);
- **home session**: an agent in a repository's primary checkout. It is
  never swept or removed by a sweep. **(planned)** The ledger and the app
  flag a home session whose checkout has uncommitted or unpushed changes;
  the coordinator asks the user whether to commit it, hand it off or leave
  it. Comebye never commits there itself;
- **standing workers**: a worker handed off with `--standing TEXT` (or
  given a role later with `comebye standing set`, or a loop) stands by: a PR
  shepherd, a planner waiting on decisions. It is held (see [Holds](#holds)):
  never parked, archived, swept or removed by itself. After 7 days without a
  progress note or a report the hub asks once whether it is still needed
  ([Still needed?](#still-needed));
- **reviewers and watchers** are now workflows (`review`, `watch`): a
  review is a standing entry tied to the work it reviews, and a watch is a
  hub wait, not an idle session. Neither is swept while it is open.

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

- **Stalled (planned):** a running worker with no turn and no note for
  30 minutes is flagged `stalled`. The coordinator reads what it is doing and
  sends one nudge ("report, or say what you are waiting for"), then tells
  the user. Today `comebye sweep` already lists such workers as "needs a
  look".
- **Blocked:** a permission prompt or a question waits for the user. The
  coordinator tells them and never answers it.
- **Interrupted:** the agent is gone (a restart, a crash). A new handoff
  for the same branch restarts an agent in the same worktree and keeps the
  entry.
- **Prompt refused:** a plain prompt to a session with a dialog open is
  refused (`dialog_open`); `--queue` holds it on the hub for up to two
  hours. **(planned)** When a queued prompt expires undelivered, the hub
  tells its sender; for a `land` prompt it says the worker is still
  `finished`, so the coordinator asks the user again or retries.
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

*Decided:* the hub flags stalls and the coordinator nudges once; the
sender is told when a queued prompt expires.

## Commands by step

| Step | Command | Who |
| --- | --- | --- |
| file work | `comebye backlog add …` (planned); the user's requests are approved at once | coordinator |
| approve an item | Approve in the app; `comebye backlog approve ID --note "<user's words>"` (planned) | user (coordinator relays) |
| start work | `comebye backlog start ID` (planned), or `comebye handoff --workflow TYPE [--wait …] [--ref R] --host H --repo R --branch B --brief FILE` | coordinator |
| progress, re-prime | `comebye note "…"`, `comebye task` (planned) | worker |
| report | `comebye report [--outcome done\|needs-input\|blocked\|failed] -` (`--outcome` planned) | worker |
| meet a human wait | Approve in the app; `comebye approve ID --note "…"` (planned) | user (coordinator relays) |
| review | `comebye read ID --report`, `comebye inspect ID` | coordinator |
| approve and land | `comebye land WORKER --note "<user's OK>" [--queue]` | coordinator, after the user's OK |
| deploy | a `deploy` workflow item (planned); `comebye land WORKER --deploy` today | coordinator, after the user asks |
| propose removal | `comebye mark WORKER --reason R`, `comebye sweep` | coordinator |
| remove | the removals review in the app | user |

## Build order

Built on the `design/agent-lifecycle` branch:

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
