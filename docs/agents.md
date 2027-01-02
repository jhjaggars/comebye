# Agents, workers and coordinators

Starting agents from the app, handing work to workers in their own worktrees, coordinators, and what the chat view shows for Claude Code.

## Launching agents

The "+" button in the list header opens a sheet to start a new agent:
choose the host (on a hub), browse to a directory (directories that agents
on that host recently ran in come first; git checkouts are marked), choose
the agent kind, and optionally give it a name and a first prompt. Launch
then:

1. opens a new herdr workspace in that directory (`workspace.create`,
   without focusing it, so the terminal you are at does not jump), labelled
   with the name or the directory's name;
2. starts the agent in the workspace's shell pane (`agent.start`, waiting
   up to 60 s for it to be ready for input);
3. gives it the first prompt, if any: for Claude Code and Pi on their own
   command line (`claude -- <prompt>`, `pi -- <prompt>`), so it cannot
   arrive before the agent reads input; for other kinds, and multi-line or
   very long prompts, with `agent.prompt` once it is up (no wait),

and the app opens the new agent's chat. The default name is the
directory's name made into a valid agent name (`my.Repo` becomes
`my-repo`), with `-2`, `-3`, ... added if an agent already has it. If the
agent fails to start, the error says so and the new workspace is left open
in herdr for you to look at (or close).

The kinds offered are the ones herdr supports whose executable is
installed on that host (on `PATH` or in `~/.local/bin`, `~/.npm-global/bin`,
`~/.bun/bin`, `~/go/bin`, `~/.cargo/bin`, `/usr/local/bin`,
`/opt/homebrew/bin`, since a systemd unit's `PATH` is minimal), plus any
kind already running there, limited to the host's allowed kinds when it
has any. The host's default agent (and its default model and thinking level)
is preselected and marked "default"; with none set, the one most running
agents use is. These are the host's settings: see
[Which agent each host starts](setup.md#which-agent-each-host-starts-host-settings).

Directories are confined to the launch roots: `-launch-root` (repeatable
or comma-separated, `COMEBYE_LAUNCH_ROOTS`, default `~/code`). Every path
is resolved (symlinks included) and must lie inside a root, for listing as
well as launching; roots that do not exist are ignored, and with none
left, or with `-launch=false`, the sheet says launching is off for that
host. Hidden directories are not listed.

**Security note:** launching does not grant anything prompting did not
already: anyone allowed to use the app can make an agent run commands as
you. The roots keep the directory browser (and where agents start) to your
checkouts rather than the whole disk; set `-launch=false` on a host where
you only want to drive existing agents.

## Projects, workers and handoffs

A **project** is a git repository. Its home agents work in the primary
checkout; **workers** each get their own git worktree at
`~/.worktrees/<repo>/<branch>` — or, with `-worktree-layout=origin`,
`~/.worktrees/<host>/<owner>/<repo>/<branch>` from the repository's origin
URL (slashes in the branch become `-`; see
[Worktree layout and git config per forge](setup.md#worktree-layout-and-git-config-per-forge)) — and a
plain herdr workspace opened in it. comebye makes, finds, lists and removes
worktrees with git itself (internal/worktree); herdr only opens a workspace
in a directory that already exists, so herdr's own window lists a worker's
workspace beside its repository's rather than nested under it. The branch
is the worker's identity.
The agent list groups agents by project (from the repository and branch git
reads in the agent's directory, a worker's ledger entry, or the worktree's
path in either shape, else the directory's name): home agents first, then the workers, indented, with
their branch and handoff status. Tap a project's heading to collapse it
(remembered per browser).

**Handing off.** In the "+" sheet, choose **Worker (new branch)**: host,
repository (the primary git checkouts in that host's launch roots), branch,
optional base (default: the repository's default branch, i.e. origin's
`HEAD`, else `main` or `master`), agent kind and a brief. The hub then, on
the owning host:

1. creates the branch's worktree with `git worktree add` (the branch is made
   from the base if it does not exist yet; with no base given, the host first
   fetches origin, for at most 20 seconds, and the branch starts from
   `origin/<default>`, not from a local copy that may be behind. If the fetch
   fails the branch starts from the local default branch, and the handoff's
   warning and the brief's "started from" line say so; a base you give is used
   as it is, with no fetch) and opens a workspace in it
   (`workspace.create`, without focusing it), or, for a branch whose worktree
   exists, finds the workspace open in it (a pane whose directory is inside
   it) or opens one;
2. starts the agent in a pane of that workspace that runs no agent
   (`agent.start`); if every pane is busy it refuses rather than start over
   a running agent;
3. sends the brief wrapped in the handoff template (`agent.prompt`): work
   only in this worktree on this branch, **commit the work on the branch**
   when done, don't merge, push or rebase unless the task or a later message
   from the coordinator says to (then exactly that, fast-forward only, never
   force, never rewriting history), and end with a final report in a fixed
   format (its Summary says which Intent the work met; the brief's Intent is
   the acceptance criteria and wins over its Spec): `## Summary`, `## Changes`, `## Verification` (grouped as
   Verified live / Unit tests only / Not verified, each defined: live is
   the real program driven as a user would, not a function called
   directly), `## Follow-ups`, `## Decisions for the user` (two or more bullets become one
   decision set waiting on the worker, one bullet one item; a section that names
   a set the worker filed files nothing; see docs/lifecycle.md). `comebye report` refuses a report with a
   section missing or a decisions section with no readable decision, and the
   hub checks it again (a landing report needs no decisions section); the
   error gives the fix and names `comebye report --as-is -`, which always goes
   through and makes the requester's notice say "sent as is: read it
   yourself". A heading level or a missing Verification group is a warning.
   `comebye report --fields FILE -` sends the decisions (in `todo set create`'s
   form) and the worker's own view of the risk as JSON fields beside the text;
   they win over the Markdown section, and the risk shows as chips on the
   question that asks the user to land (docs/lifecycle.md, "Decisions and
   risk as fields").
`comebye report --progress "TEXT"` sends a progress note: TEXT is the note
itself (a lone `-` reads it from stdin; it is never taken for a file name), and
any failure prints an error and exits non-zero. Workers post a note at each
milestone and at least hourly while working (the built-in template says so);
the app shows the latest note, with its age, under the worker's name in the
Agents list, in the opened agent's header and on the Status page. The note
fades to muted once it is over 2 h old while the agent is still working, and a
working handoff worker with no note in the last 90 min gets a "no update" hint. The final `comebye report FILE|-`
names the file it could not read and says nothing was sent. The
   template also tells the worker that the coordinator may ask it to land its
   work after the report, and that this message authorises exactly those
   steps (see **Landing**). A
   `handoff-template.md` in the state directory replaces the built-in
   template; the hub fills `{{repo}}`, `{{branch}}`, `{{brief}}`,
   `{{from}}` and `{{host}}`, the worker's host fills `{{worktree}}` and
   `{{base}}`.

**Landing.** The whole lifecycle (states, who acts, the user's
decisions) is in [lifecycle.md](lifecycle.md); this is a summary. Landing is a phase of the worker's lifecycle, done by the same
worker after the user OKs it: the worker reports (the coordinator tells the
user how it went), then on the coordinator's `comebye land AGENT --note
"<the user's OK>"` (which records the approval: the entry becomes
`landing`) it rebases
or cherry-picks onto the latest `origin/main` as plain commits (no merge
commits, none that exist only to carry a signature), re-runs the tests,
fast-forward pushes to main (never force, never rewriting pushed history),
watches CI, deletes its pushed and local branch and reports. The hub then
checks its worktree, with the approved tip as a commit that must be in the
base too: `landed` when every approved commit is there, else back to
`finished` with the verdict. Deploying is a
separate step, the user's alone: the hub refuses `--deploy` from an agent,
a coordinator included (the user runs `comebye land --deploy` from their own
terminal), and `comebye upgrade` from an agent's pane. Likewise
`comebye gpg lock`, `reset` and `remove-passkey`: a worker runs
`gpg unlock` only. Then the session is
marked for removal. Coordinators do not spawn separate landing agents.

**The landing question.** For a slice of a plan, the plan's shepherd (or
the worker) says the slice is ready with `comebye land WORKER --ready [--via
HOST]` (a worker of itself: `comebye land --ready`). The hub files the one
landing question itself, refuses a second for the slice, sends the user's
answer straight to the shepherd, and on "Land it" starts the lander
(`comebye land WORKER --via HOST`) by itself for the commit the question
showed; "Hold it" starts nothing, and a branch that moved is asked about
again. See [lifecycle.md](lifecycle.md), section 4. The worker template
tells workers not to file a landing question of their own.

**The ledger.** There is one ledger, on the hub (or on a single instance):
`ledger.json` in the state directory (mode 0600, rewritten atomically).
Each handoff is an entry: host, repository, branch, base, agent, model (and
pi's thinking level, when the handoff chose them), worktree, brief, who asked, and its status:

- `running`: the worker is at it;
- `finished`: it reported (`comebye report`), or went idle or done after
  working (its last assistant message is kept as the final report, up to
  20 kB; a worker that posted a progress note in the hour before is given 30
  minutes of quiet first, see [lifecycle.md](lifecycle.md#stopped-without-a-report)).
  It goes back to `running` if it gets more work;
  The agent that asked for the handoff gets one "worker finished" hub
  notice, and only when there is something new for it: the first time the
  worker finishes (even without reporting, so a forgetful worker surfaces
  once), then once per new `comebye report`. A worker that works, goes
  idle and works again (a watch loop) without reporting sends nothing
  more. The marker (`report_seq`, `noticed`, `notice_seq` on the entry) is
  in `ledger.json`, so a restart neither repeats nor loses a notice; a
  notice queued but never delivered before the worker resumed is not
  counted as sent. A worker that has been told once and then only goes
  idle with a changed last message is not announced again: have it
  `comebye report` what the coordinator should see. A corrected report
  filed in the same turn (the worker has not gone idle since its last
  report, no reply came after it, and it is under 5 minutes old, such as a
  re-file after the CLI's format warning) replaces the one on file and
  counts as a report, but sends no second notice: the one already sent (or
  still waiting) covers it, and `comebye read --report` shows the newest;

  **Report age.** `report_at` on the entry is when the report on file was
  written (its `comebye report`, or the finish whose last reply the hub
  took); entries from before it have none, and readers say the age is
  unknown. A turn that ends without a report while an older report is on
  file (a loop pass, a worker that finishes again, a landing turn with no
  landing report) does not replace that report: its last reply goes in
  `last_pass_report`, with `last_pass_report_at`, and readers show it under
  the report as a newer reply that is not a report. The report stays the
  one the requester was told to read and what landing, the hub's check and
  the to-dos from its decisions work from. A new report clears the newer
  reply. `comebye read ID --report` (header), `comebye ledger` (REPORT
  column; `--json` adds `report_age` and `newer_reply_age`), the app's
  report views and the hub's finished notices all say how old the report
  is;
- `landing`: the user OKed landing (`comebye land`; the `approval`
  records who relayed it, the user's words and the approved tip) and the
  worker is landing its work;
- `landed`: the hub's check found every approved commit in the base
  (`land_check`, with the SHAs it landed as and, once read, the CI of the
  landed commit). The hub checks a landing on a schedule, so this does not
  wait for the worker's report. A worker that said it was done, or stopped,
  with nothing running and its work still not in the base goes back to
  `finished` (`land_check.state` `failed`, with the reason). More work
  makes it `running` again, as a new round (see lifecycle.md, "Landing:
  what the card says");
- `ready_to_remove`: you, a coordinator or the hub marked it (who, when, why);
- `removed`: you confirmed its removal, or the hub removed it (what was
  closed and removed is recorded);
- `failed`: the worker never started (the error is recorded).

The list shows a worker's status as a chip; "finished · merged" is a hint
that its worktree is clean and merged; the hint itself marks nothing. The hub
does mark and remove by itself: it marks finished and landed work in its
scheduled sweep, and removes a marked
session once its own checks prove nothing would be lost, unless "Clean up
automatically" is off (see [Who removes a
session](lifecycle.md#who-removes-a-session)).

**Pruning.** Any session can be marked ready to remove from the ⋮ menu of
its chat or its row's menu in the list (with an optional reason), not only
workers; unmark it the same way (the review's and the menu's **Keep**): a
session you keep is not marked again by the sweep or the archive until its next round of work ends (a new report,
or work after a prompt), and its row shows *kept*. If you start talking to a marked session,
the hub unmarks it itself: a message you send from the app does, and so does
one you type in its pane (the hub reads its session to see what set it
working, and its own notices, other agents' prompts, scheduled wake-ups,
background-task notifications and hook input do not count). The list shows
*unmarked* where the mark was, the session's menu says "Unmarked: you
chatted with it at 3:04 PM", and `comebye ledger` lists it for a day. When
the hub cannot tell who started a turn (a harness whose session it cannot
read, such as OpenCode or goose) the mark stays. A "Ready to remove (N)" banner on the list opens the review: each
marked session with checks run on its host right then: uncommitted changes
(`git status --porcelain`, untracked files included), commits on its
branch that its base lacks (`git cherry` against the base and origin's copy
of it, so rebased, cherry-picked or upstream-merged work counts as merged:
the same patch-id under another SHA, whatever differs in the `index` lines,
and the review says "landed on main as 64c1774" where it finds the match),
and whether the agent is working or blocked. A branch equal to, or behind,
its base has no work of its own, so it is never "unpushed". When the
worktree is already gone, the checks fall back to the repository: the
branch if it is still there (or on origin), else the commits the ledger
recorded (SHAs in the worker's report and its marks that still resolve),
each checked against the base by ancestry or patch-id. Unmerged ones warn;
if nothing of the worker's is found anywhere the review says "the worktree
and branch were removed; nothing of it exists outside main" and does not
warn. Only a worker with no repository on record is a "cannot check". Confirm each one ("Remove anyway…" when there
are warnings), or "Remove all safe" for those without warnings.

**Asking the session.** The git checks cannot see what only the session
knows: an open PR it is watching, a loop it runs, work it was told to
keep, a follow-up it owes you. So marking a session that is idle or done
(from the app or `comebye mark`) also sends it a short prompt asking
"what is left to finish this work?". It first deletes its own scratch and
stops its own throwaway processes, without asking and after checking each is
its own (its `/tmp` and scratchpad files, pre-edit backups, stray processes
and throwaway herdr sessions; never a live resource the user asked to keep,
unpushed commits, open PRs or branches, credentials or accounts on real
systems, or anything not its own), and takes no other action. The question
carries the mark's reason, tells the session to check the live state (PRs,
git, to-dos, processes) before it answers, and includes the hub's own check of its worktree, run on its host just before
asking ("the worktree is clean and every commit of feat/x is in
origin/main (landed on origin/main as bf50213)", or the warnings), and
tells it to trust that over its memory: work rebased or cherry-picked onto
the base has new SHAs, which a session may not know. It should reply
with NOTHING LEFT, or LEFT and a list of what remains in plain words, each
saying who it waits on (the old SAFE / UNSAFE still parse); Comebye reads the
first words of its reply and shows it in the review:

- **NOTHING LEFT**: a green line, "Nothing is left to finish";
- **LEFT**: a "LEFT TO FINISH" list, so the session is not removed
  with one tap ("Remove anyway…", and left out of "Remove all safe"). Each
  item (a decision waiting on you, cleanup the agent can do, a PR, a to-do,
  commits, a resource, other) shows who it waits on, and Comebye checks each
  again when the review opens: when all of them have
  resolved (the PR merged, the to-do done) the list is only a note. When only
  cleanup or its own scratch is left, **Let it clean up** tells the session
  to do exactly that and nothing else, and report, then asks again. Comebye
  sends that go-ahead by itself, once per answer, for the scratch an answer
  still lists: a path or resource the session says is its own, or cleanup
  that names no PR, branch, push or issue, and never one it says to keep.
  Whatever else is left stays on the answer; the ask after the cleanup
  counts as one of Comebye's re-asks, so it stops at the same limit. The
  same go-ahead covers a report the session says it still owes for its task
  (`comebye report`): it is sent once per answer, even after the re-asks are
  spent, and the session is not asked the same question again first; filing
  the report ends the mark. Comebye's own asks and go-aheads wait while the
  session has a background task running or a wakeup scheduled. The
  review says how old the answer is and has a **Re-ask** on every item;
  Comebye also asks again by itself when an item changes or an unresolved
  answer older than 1 hour still holds (see `docs/lifecycle.md`, "Evidence, not memory");
- no reply within two minutes, a reply that is neither, or a restart while
  asking: a note ("did not answer", never counted as safe);
- a working or blocked session is not asked (nor one marked with
  `comebye mark --no-ask`), and the review says so.

Answering does not send you a notification. Marking again asks again; so
does `comebye reask AGENT [--item N]`.

Removing:

- closes the agent's workspace, or only its pane when other agents live in
  that workspace or it is a repository's primary workspace;
- removes the worktree only if it is clean, fully merged, not the primary
  checkout, and no other agent or workspace uses it (`git worktree remove`
  without `--force`); otherwise the worktree stays and the review says why;
- deletes the session's local branch with the worktree when every commit is in the base (so a session never lists "delete my branch" as work left: it cannot delete the branch of its own worktree); a discard deletes it as before.

**Sweeping for finished agents.** Instead of marking each finished worker
by hand, sweep (`comebye sweep`, or "Sweep for finished agents" in the
⋯ menu at the top right of the app's list). The hub looks at every ledger worker, on every
host, that is `finished`, or still `running` but whose agent has been idle
for 30 minutes (`--idle-after`; `0` turns it off), and that is not already
marked. A worker still on its task is left alone, not marked or asked: a held
one (see [lifecycle: Holds](lifecycle.md#holds): a hub loop, a background task,
a wakeup or an in-session cron, a to-do or decision set waiting on it, a queued
prompt), and one whose last turn ended without a report (the turn after its report: a
landing, a follow-up) or whose landing report is not filed yet, until its
agent has been idle as long. It never takes a coordinator, the caller itself, or a worker without
a worktree of its own. Each candidate is checked on its own host (origin is
fetched first, once for all the worktrees of a repository, so a branch merged
upstream since the last fetch counts as merged; a failing fetch is logged once a
day and the check goes on with what it has) and classified:

- **ready**: worktree clean, no unfinished rebase or merge, every commit of
  its branch is in the base and at least one of them is the branch's own,
  nothing on no remote. A
  squash-merged branch counts: its commits have no equal in the base, but
  every file it changed has the tip's content there, or `gh pr list --state
  merged --head <branch>` shows a PR whose head is the branch tip (skipped
  without `gh`). It is
  marked with a generated reason ("Sweep: finished; worktree clean; …"),
  through the normal mark, so the session is asked what is left to finish;
- **needs a look**: not marked, with why: the agent is working or blocked,
  uncommitted changes, an unfinished rebase or merge, commits on no remote,
  commits checked out in the worktree that only it holds (another branch, or a
  detached HEAD),
  commits **pushed but not merged** (an open PR is active work), a gone
  worktree whose branch or recorded commits are not in the base (a gone
  worktree with nothing unmerged is ready), or the checks failed;
- **delivered** ("work delivered in the report; branch has N local
  commits"): a research, plan, review, spike, poc, eval or test worker that
  has reported, whose branch holds work nobody meant to merge. Declared with
  `comebye handoff --purpose research|plan|review|spike|poc|eval|test`
  (`--workflow` is the same flag, `smoke` the same as `test`); without it the
  hub infers it at handoff from the branch prefix (`research/`,
  `investigate/`, `plan/`, `rfc/`, `rfc-`, `spec/`, `review/`, `audit/`,
  `spike/`, `poc/`, `proto/`, `eval/`, `test/`, `smoke/`) and records it with
  `purpose_source: branch`; an older entry with no purpose is read the same
  way. A `docs/…` branch is work to land. Never marked by a plain sweep; `--mark-delivered` (or the button in
  the app's sweep sheet) marks them as a *discard* proposal, which the removals
  review still asks you to confirm;
- **gone**: nothing is left to lose or check (the host is not in the fleet, or
  the worktree and its recorded repository both no longer exist). A plain
  sweep marks them (there is nothing to lose); removing clears the record;
- **skipped**: already marked, a coordinator, the primary checkout, no
  worktree, or a branch with **no commits of its own** ("no commits of its
  own: follows the idle clock"). An empty branch, or one that only took the
  base's new commits, is not merged work (issue #154): nothing marks it for
  that; it parks and archives by idle time. The branch's own commits are the
  ones its worktree's reflogs show it made (a commit, cherry-pick, revert or
  a rebase's replay, including the commits a `rebase` replayed onto the base)
  and the ones that landed under another SHA; a host that cannot read a
  reflog keeps the older rule. Landed work whose commits cannot be counted is
  still marked when its approved landing is on origin's default branch
  ([lifecycle](lifecycle.md#merged-needs-commits)).

Uncommitted changes name the files ("uncommitted changes (1 file: NOTES.md)").
An idle agent in a worktree of its own that has no live handoff (started by
hand, or after its handoffs failed) is swept too, with the same checks and the
same idle time; it is marked "(no handoff)".

`--dry-run` shows the same without marking. A sweep itself removes nothing:
the hub's automatic removal then takes the clean marked ones unless "Clean
up automatically" is off, and the rest appear in the removals review, where
you confirm each as usual. `--notify` (not with `--dry-run`) also prompts an idle coordinator
with the summary, so it can judge the "needs a look" ones.

**Automatic removal.** A marked worker that passes every check is removed by
the hub without your tap, so the review shows only the ones that need you.
All of these must hold, rechecked at removal time: its work is in the base
(every commit has an equivalent on `origin/<default branch>` after a fetch
that worked, or it has no commits, or its pull request was merged, or each
commit was rebased onto it under another SHA with no merge carrying work of its
own, see [lifecycle](lifecycle.md#the-scheduled-sweep); the checkout's own
`main` is not trusted); nothing is unpushed and the worktree
has no uncommitted or untracked files (ignored files do not count); the
session answered SAFE (not "did not answer", UNSAFE or unchecked); nothing
holds it (see [lifecycle: Holds](lifecycle.md#holds); a follow-up to-do is the
user's and does not count); it is not a coordinator and is not working or
blocked. Anything else stays in
the review as before. The removal keeps the worktree whenever anything is
unmerged, on the recorded branch or only on what the worktree has checked out
([lifecycle](lifecycle.md#what-the-worktree-has-checked-out)); when the worktree goes, its local branch goes with it (every commit
is in the base), and the remote branch is not touched. Each one writes an audit entry
(`worker.auto_remove`), puts "removed X automatically: landed, clean, SAFE" in
the coordinator's digest, and is listed in the review for a day with an
**Undo**. Every
automatic removal also leaves a record in Recently closed (the park record store on
the worker's host, `why: auto_removed`) with the session and launch arguments, so
you can resume the session later. Resume recreates the worktree: from the
worker's branch if it is still there, else on a new branch at the commit the
work landed in (`origin/<default>` at the removal). Undo is that resume; for an
older removal with no record it starts a fresh worker on the branch. A session
that was not running when its worktree was removed (archived, or parked by you
or by the hub) keeps its park record instead: the newest one of that session for
that worktree becomes the `auto_removed` record, so Undo and Resume bring back
its conversation too. It is kept as long as the others, counted from the
removal, and its parked scratchpad goes. A removal you confirm, or a discard,
drops the park record with the worktree, as does a host whose release is older
than this one. A worker
whose session cannot be recorded (no session file, not running, or a host too
old to keep records) is never removed by itself. A worker whose worktree is
already gone is removed when the review's own check of it shows every recorded
commit (of its branch if that is still there, else the ones the ledger kept)
in `origin/<default>`: only the session is closed and the record cleared, and
no Recently closed record is left (there is no worktree to resume in). A safety answer is not trusted for more than an hour: opening the review asks an idle session again when its UNSAFE answer is older than that (or an item it named has since changed), and an automatic removal asks again for a fresh SAFE, but only when the answer's age is all that stands in the way (not when the host's checks cannot prove the work, which a new answer cannot change). These automatic re-asks of one mark stop after three. `-auto-remove=false`
(`COMEBYE_AUTO_REMOVE=false`) turns it off on the host, and so does turning "Clean up automatically" off (Peers screen; read again right before each removal). Workers on a peer host go through
the same host routes; a peer too old to answer the origin check stays in the
review.

**Discarding.** When a marked session's worktree has work a removal would
keep (uncommitted changes, unmerged commits, commits only on what it has
checked out, an unfinished rebase or
merge), the review lists what would be lost: the unmerged commits (and how
many are on no remote, i.e. exist only there), the uncommitted files and
the branch, and offers **Discard work…**. Only after you confirm, it
closes the session, aborts the unfinished operation, removes the worktree
with `git worktree remove --force` and deletes the branch (`git branch
-D`). It is refused if the branch moved since the review (the app sends
the commit you reviewed), for a primary checkout, a worktree another agent
or workspace uses, and it never deletes the repository's default branch.
A coordinator can propose a discard (`comebye mark --discard`); the review
then says so.

**Configuration.** Workers use the launch roots and agent kinds of
[Launching agents](#launching-agents) (the repository must be a primary
checkout inside a launch root). `-worktree-root` (`COMEBYE_WORKTREE_ROOT`,
default `~/.worktrees`) is where worktrees are created; `-worktree-layout`
(`COMEBYE_WORKTREE_LAYOUT`, default `name`) picks the shape: `name` for
`<root>/<repo>/<branch>`, `origin` for `<root>/<host>/<owner>/<repo>/<branch>`
from the repository's origin URL. A repository without a usable origin gets
the `name` shape: one with no origin, a local or `file://` origin, an ssh
host alias with no dot, or a nested owner such as a GitLab subgroup. Every
host reads both shapes, whatever its own setting, so peers may differ and
worktrees made before a change keep working. To scope git config (HTTPS
fetch, SSH push) to these checkouts, see
[Worktree layout and git config per forge](setup.md#worktree-layout-and-git-config-per-forge):
an `includeIf "gitdir:~/.worktrees/"` matches none of them. Checks and removal
may also touch paths inside it, nothing else outside the launch roots. The
ledger needs the state directory (`-state-dir`); a hub runs workers on its
peers through their own `/api/worker`, `/api/checks` and `/api/remove`, so
peers need launching on and the same version.

**One worker per branch.** A handoff for a host, repository and branch
that already has a `running`, `finished`, `landing`, `landed`,
`ready_to_remove` or `archived` entry starts nothing (one `waiting` on it
is refused with 409 `branch_waiting`): it answers with that entry (`"existing": true`), and with
`"ignored"`, the `--standing`, `--loop` or `--purpose` it was given that
would have changed the entry (`comebye handoff` warns "the worker is
already running: --standing was not applied"). If that worker's agent is
gone, a new agent is started in the same worktree and the entry is
updated (`"restarted": true`): the new brief, and the `--standing`,
`--loop` and `--purpose` given; one left out keeps its earlier value.
Removed and failed entries do not count.

### Loop nudge

A worker handed off with `--loop TEXT` is meant to keep going, but a loop lives inside one turn: when the turn ends nothing wakes the worker, and the loop is dead. The hub watches such a worker (a running handoff with a loop) and acts when it is idle with nothing running:

- after **10 minutes** idle it types a nudge: you are idle, your brief says to keep this going (the loop text), start it again or file your report;
- if it is still idle **20 minutes** after the first nudge, a second;
- if it is still idle **10 minutes** after the second, it tells whoever asked for the handoff (else a coordinator) once that the loop is dead, and stops.

Working again resets the clock, as does a background task (Claude Code sessions only: the hub reads background tasks from Claude's session files). A short spell of working right after a nudge is the nudge's own answer and does not reset it. It stops when the handoff is no longer running (reported, landed, removed), and waits while the agent is blocked at a dialog, parked, or the user is typing in its box. The count is in memory: a hub restart starts it again. For pi, "idle" is "no loop": a pi worker that sleeps inside its turn (`sleep 600`) shows *working* to herdr the whole time. Hub flags `-loop-nudge-after` (10m; also the wait after the second nudge) and `-loop-nudge-again` (20m); `-loop-nudge-after 0` turns it off. Every nudge is sent through the hub's outbox under its own subject, so it goes out once, also across a restart.

A loop worker's pass end is not a finish. When it goes idle after working, the ledger keeps it **running, between passes** (`last_pass_at`), sends no "finished" notice, and the sweep skips it ("a loop worker between passes"); it also holds no slot of its repository's worker cap. Only its own `comebye report` finishes it.

**Standing loops.** A worker that runs a pass on a schedule (an hourly review, say) sits idle between passes, and the hub is its scheduler. Register it with its interval:

```sh
comebye loop set NAME --every 1h [--text "run a review pass"]    # NAME: handoff id, worker name or branch
comebye loop clear NAME                                          # back to an ordinary worker
```

`loop set` works on an existing handoff (`POST /api/handoffs/{id}/loop`, `{"every":"1h","loop":"..."}` or `{"clear":true}`); a worker the ledger already read as finished by a pass end, with no report of its own, goes back to running between passes and its pending finished notice is dropped. A standing loop gets no nudges. When its next pass is due, an interval after its last pass ended (`last_pass_at` in the ledger, so a hub restart does not reset it; before its first pass, an interval after the hub first sees it idle), the hub sends the loop text as a prompt (`Comebye (hub, loop pass): ...`) through the same sender as every hub notice, behind the same typing guard. The worker runs one pass and stops: it does not schedule a wakeup or a cron (`ScheduleWakeup`, `CronCreate`), so a pi worker can run a standing loop too. Passes never stack: none goes while the worker is working, blocked at a dialog, has a background task, or has a prompt waiting in the queue, and none within an interval of the last pass sent; a pass it did not take goes again an interval later. Each pass is sent through the outbox under its own subject, so it goes out once. `loop clear` stops them. (The steward used to be such a loop. It now has no agent: the server runs its rule-based pass as a janitor stage, `-steward CONFIG`; see `tools/steward/README.md`.) `comebye ledger` shows `loop every 1h, last pass ended 20m ago`, and the board shows it under running as *between passes*.

### Standing role

Some workers are not done when they report: a PR shepherd that checks the open
PRs every day, a planner waiting on the user's decisions. Declare what such a
worker stands by to do, at the handoff or later:

```sh
comebye handoff ... --standing "drives the open PRs; daily check" --brief brief.md
comebye standing set NAME "drives the open PRs; daily check"   # NAME: handoff id, worker name or branch
comebye standing clear NAME                                    # the job is over: the idle clock applies again
```

A standing worker is held (see *Holds* in [lifecycle.md](lifecycle.md)): the
sweep does not mark it, the hub does not park or archive it, and nothing
removes it by itself, however often it reports. A hub loop (`--loop`,
`comebye loop set`) is standing too, and `comebye loop clear` clears both;
`standing clear` on a loop worker leaves the loop, which still holds it.
`loop` and `standing`, like `release` and `cancel`, act only for the user, a
recorded coordinator, whoever asked for the handoff, its plan's owner or the
worker itself (else 403 `not_handoff_owner`). The
role is recorded on the ledger entry (`standing`); `comebye ledger` shows
`standing: TEXT`, and the Agents list and the board show a *standing* chip
(its tooltip is the role). A mark already set stays: declaring a role does not
unmark anything.

### Damaged repositories

Workers share their repository's object store with every other worktree of it. If
git reports that store damaged (objects missing, or a ref pointing at one), the host
says so: a **Repositories need repair** section at the top of the Status page, a
*repo damaged* chip on the agents working in it, and a line in the journal (again
after a day, or when the reason changes). Each entry gives the repository, the
reason, the broken ref if git named one, and how to repair it by hand: delete a
broken remote-tracking ref and fetch again, or restore missing objects with `git
fetch --refetch <remote> <branch>` from a remote that has the branch. Nothing repairs
it automatically, and the hint never suggests gc or prune.

Three things find damage: a merge check's fetch, any other git command of the
server, and a daily `git fsck --connectivity-only --no-dangling` of every repository
the host's agents have worked in, run between 02:00 and 06:00 under the same lock as
fetches (or at any hour once two days overdue). It is cheap: under a second for the
largest store measured (290,000 objects). The list survives a restart
(`repo-health.json` in the state directory), and an entry goes when a fetch, or the
next fsck, finds the store sound again. A peer's list reaches the hub with its
agents.

A stale commit-graph index is not damage. `git maintenance` prunes unreachable
commits after two weeks (its cruft repack), and a split commit-graph
(`objects/info/commit-graphs/`) keeps listing them in its older layers, so plain
`git fsck` prints `error: Could not read <sha>` and `failed to parse commit <sha>
from object database for commit-graph` though nothing is missing. The fsck runs
with `-c core.commitGraph=false`, and git output whose only complaints are those
lines is not counted as damage. When fsck finds the store sound, the host runs
`git commit-graph verify`, and if the index is stale it rebuilds it (`git
commit-graph write --reachable --split=replace`, under the same lock) and says so
in the journal. The index is only a cache of the store, so this repair is safe:
it is not gc, repack or prune, and it touches no object. If the rebuild fails, the
journal line gives the command to run by hand.

## Coordinators

**Coordinator is a role, not a process.** Any agent, of any kind, on any
host, can act as your coordinator: it turns what you ask for into
handoffs, follows the workers, proposes cleanup and tells you where things
stand. It has no memory of its own to lose: the state is the hub's ledger
and to-do list, and every action is a `comebye` command, so you can close a
coordinator and start another (of another kind, on another host) and it
picks up where the last one left off.

**Starting one.** In the "+" sheet choose **Coordinator**, a host and an
agent kind. Comebye starts an agent named `coordinator` (or
`coordinator-2`, …) in your home directory on that host (`-coordinator-dir`,
the one place outside the launch roots the app may start an agent, and
only for this preset), with a short first prompt: run
`comebye playbook --harness <kind>` and follow it. The playbook is the
single source of truth for the role's commands; your own rules stay where
they are for any session (for Claude, `~/.claude/CLAUDE.md` and its
memory), and win over the playbook. Claude Code is started with
`--allowedTools "Bash(comebye:*)"`, Pi with pi-config's coordinator
arguments (`--name <name> --no-skills --no-context-files --tools
read,grep,find,ls,bash`: no edit or write tools). The hub records the
agent as a coordinator. Any agent can be made a coordinator (or not) from
the ⋮ menu of its chat.

### Several coordinators: who hears what

You can run more than one coordinator (for instance one per project, each
with its own context). The hub does not treat them as a pool for a notice
that belongs to one of them:

- **Owned notices go to the coordinator that asked, and to nobody else.**
  A handoff's notices (finished, report N replaces, landed, landing failed,
  loop dead, blocked dialogs, and the to-do items the worker's report or a
  mark opened) go to the handoff's requester (`ReplyTo`); a plan's to its
  owner (below); a to-do answer to the coordinator the item waits on; a queued
  prompt's expiry to the coordinator that sent it. A worker that handed off
  a sub-worker is itself owned, so the notice climbs to the coordinator at
  the top. While the owner is busy the notice waits; another coordinator is
  never given it.
- **A coordinator's `comebye prompt` to an agent that is not its handoff**
  (an agent you started yourself) makes that coordinator the agent's
  *asker*, kept in `askers.json`. That agent's later notices go there until
  another coordinator prompts it. A prompt to another coordinator's
  handoff changes nothing.
- **Events nobody owns go to the main coordinator**: sweep results,
  release items, review verdicts and loop nudges whose
  owner is unknown, and to-do answers whose waiting agent no coordinator
  owns. Main is the first coordinator registered; it stays main (recorded in
  `roles.json`, so a restart keeps it) until it is removed, and then the
  oldest remaining coordinator is. Busy, parked or offline does not change
  it. `comebye coordinator main` shows it, `comebye coordinator main AGENT`
  (the user's alone) moves the mark, and `comebye agents` prints
  `coordinator (main)`. If main is busy the notice
  waits; if main is not running, any idle coordinator takes it and the
  notice says it was main's.
- **A gone owner** (its pane closed, or its role removed) falls back to
  main, and the notice names the coordinator it was meant for. For a
  handoff's finished notice the hub still waits the usual ten minutes
  before standing in.

#### A plan's shepherd

A plan with a planner and a decision set gets a **shepherd** when the user
submits the set (#151; the record and its phases are in
`docs/lifecycle.md`, *Plans*). It is a worker the hub starts on the
planner's host and repository, on branch `shepherd/<plan id>`, as a
standing loop, and it owns the plan from then on. It sleeps while the plan is quiet: the hub sends it a
pass when something changed on its plan (a hold's date passed, an answer to its own to-do that the hub does not
type into its pane), and one a day otherwise; the members' notices and messages wake it themselves
(*Plans* in `docs/lifecycle.md` has the rule).
It runs on the hub's `shepherd_model` setting, whatever model the planner used, and with no thinking level;
`comebye plan show` names it. The default has been `sonnet` since a comparison in which it met the limits
set for it and scored level with Opus at about half the cost; `comebye settings set --shepherd-model opus` goes back
(`default` returns to `sonnet`, and a bad name is refused). A planner that is not a claude agent gets a
shepherd on its planner's model and thinking level. Running shepherds keep theirs.

Its ownership:

- the members' notices (finished, landing failed, landed with red CI,
  blocked) go to it, not to the coordinator that made the plan;
- only it hands off into the plan (`handoff --plan` from anyone else is
  refused with `not_plan_owner`); it may `land` the plan's members and
  add versions to the plan's Page (not delete it);
- its brief (`internal/server/shepherd.go`) holds its rules, in one of two
  texts, chosen by whether the plan has a slice table when its first shepherd
  starts (`docs/lifecycle.md`, *Plans*, *The shepherd's rules*). **With a
  table** the hub does the bookkeeping and the rules ask only for judgement:
  start each ready slice from its stored brief, brought up to date and not
  enlarged; judge each report and say what was not checked; find out why
  something failed; answer the workers' questions the brief answers and ask
  the user the others; stay inside the plan; say what is true; and close out.
  **Without a table**, and for every plan that was already running, it also
  opens, ticks and closes the tracking issue, sets the plan's size, keeps the
  order of the slices, chooses each worker's model, counts its one nudge and
  one send-back, raises its own to-do once after 24 hours, and posts
  `report --progress` at each slice event;
- either way it **asks** about anything outside the set, a slice that failed
  twice, deploys and releases, and keeps GitHub text free of hostnames, IPs
  and private names;
- **the end**: when every slice has landed, it publishes a final version of
  the Page and reports (without a table it closes the issue and clears its
  loop too; with one the hub does). The coordinator gets "shepherd started"
  at the start and its report at the end.

For a plan with a slice table the hub also notices a **dead shepherd or
worker** and counts the plan done only when every approved slice has landed
(`docs/lifecycle.md`, *Plans*). A dead shepherd's plan goes back to the
coordinator, and the user is offered a new shepherd; a dead worker is told
to the plan's owner once.

A plan whose planner filed a **slice table** (`comebye plan slices ID
--from FILE`; `docs/lifecycle.md`, *Plans*) holds its shepherd to it: the
hub hands off only a slice the user approved (the set's submit freezes the
list; an answer marked `adds=ID` or `drops=ID` changes it), and only once
everything it waits for is met: earlier slices of the plan, a slice of
another plan (`PLAN:SLICE`), a date (`not_before`), and the hub having run
a version for some days (`hub_runs`). "Landed" is the hub's landing check,
not a report. Anything else is refused with what the slice still waits for
(with the date) and "ask the user". These waits are the hub's, not the
shepherd's: when a slice that waited becomes ready, the hub types one
notice into the shepherd's pane naming a host of the slice's list that is
up and signed in (or saying none is, and why), and the notice wakes it, so
no second pass follows; the shepherd then hands the slice off. A wait that
can never be met (the other plan was cancelled, or its slice dropped) is
told once too, and the shepherd asks the user. A shepherd keeps no wait in
its own conversation and does not message another shepherd to keep an
order between plans. `comebye plan show ID` lists each slice, its brief's
model and hosts, its state and what it waits for; `comebye version --hub`
shows when the hub first ran each version.

For such a plan the **hub keeps the tracking issue**: it creates it when
the set is submitted, from the `issue_text` the planner filed beside the
table plus a checklist of the approved slices, ticks a slice once it landed
on green CI, notes a dropped one, adds a line for an added one, closes it
when every approved slice is ticked and says on it, leaving it open, that a
cancelled plan was cancelled. Nobody else edits that checklist, and every
text it posts is checked first for the hub's host names, addresses, pane ids
and e-mail addresses (a refused text is not posted and its owner is told).
`comebye settings set --github-dry-run on` (the user's) records the gh
commands instead of running them; `plan show` lists them
(`docs/lifecycle.md`, *The tracking issue*).

For such a plan the hub also keeps the shepherd's "once" counts
(`docs/lifecycle.md`, *Plans*, *The hub counts*): one nudge to an idle
worker, then a notice to the owner if it goes idle again; one send-back per
slice with `comebye plan sendback ID --slice X --from -` (the second is
refused and the hub files one "Slice X failed twice" question for the user;
`--update` brings a branch up to date and is not counted); one reminder of
a question that waited a day.

The steward's plans check leaves a plan's tracking issue to its shepherd
while the shepherd runs. `comebye plan cancel ID` (the user, a
coordinator or the plan's owner) stops a plan: its queued handoffs fail,
it settles `partial` for good (running members keep running), the user is
pushed, and a running shepherd is told to wind up. A failed member whose work
a later handoff did under another branch name is marked with `comebye plan
replaced ID FAILED --by NEW` (the same callers; `--undo` takes it back):
it then counts for nothing and the plan shows it as replaced.

#### Sides: work and personal

When some hosts or models are work's (a work laptop, a provider your
employer pays for) and some projects are your own, the hub can keep them
apart. Every project (its folder name, the PROJECT column), host and model
gets a side, `work` or `personal`, kept on the hub in `labels.json` next to
`roles.json`. A model is labelled by a pattern `KIND[/MODEL][@HOST]` with `*`
for any text: `pi/acme/*` is every pi model of the provider acme,
`claude@laptop` is claude on the host laptop (claude's account is per
host), `codex` is codex anywhere.

An agent is **work-side** when its host or its model is work, or either is
unlabelled (fail closed); personal-side only when both are labelled
personal. The rule is one-way: a work-side agent may only touch projects
labelled work; a personal-side agent may touch anything. The hub checks it
on handoffs (the caller, and the worker it asks for on its host and model),
their release, cancel and loop, launches, prompts and queued prompts,
model switches, and reads of another agent's transcript, output, diff and
files. A refusal is `403` with code `side_crosses` and a message naming
the side and the project. The user is refused only for starting (or
switching) an agent whose own side may not work on the project.

The check is **off while there is no `labels.json`**. To turn it on, the user
labels things (`comebye labels set project my-repo personal --login ...`),
or confirms a proposal: `comebye labels propose` (anyone may run it) files
one to-do listing every project, host and model the hub has seen with a
guessed side (`--work`/`--personal KIND:NAME,...` say what is already
known). The user's `ok 1` in the app writes the guesses (lines like
`project NAME personal` after it change one), `ok 2` drops it; a
coordinator cannot relay it. `comebye labels` shows the labels and every
agent's side, `comebye agents` has a SIDE column, and `comebye labels
clear` turns the check off again. Like the agent role this is not a
security boundary: it stops a well-meaning agent on a work host or model
from touching a personal project by mistake.

**A project is its repository, not its folder.** A project label can be
pinned to the repository's git origin (`labels.json` `origins`, normalised
to `host/owner/repo`, so `git@host:o/r.git` and `https://host/o/r` are one).
A checkout whose origin is pinned is that project whatever its folder is
called, so a renamed folder does not escape a label or a scope; a checkout
with the name but another origin (or none) is a different project,
`NAME@ORIGIN`, unlabelled, and in no scope that names `NAME`, so two
same-named repositories cannot share one. A name that is not pinned, or a
checkout whose origin is not known (a host running an older comebye), is
matched by name as before. Each host stamps its agents' origin and lists its
repositories' (`GET /api/repos`); a handoff records its repository's
(`origin` on the ledger entry) and a Page its publisher's; they are resolved
when checked, so a later pin applies to what is already on file.
Existing labels are migrated by the hub: a labelled project it has seen with
exactly one origin is pinned to it (at once when labels are written, and
every few minutes); one seen with several is left by name and you get one
to-do to pick. Set or change a pin with `comebye labels origin NAME URL`
(`none` unpins it), or `comebye labels set project NAME SIDE --origin URL`.
A pin only narrows what a label covers.

**The rule's direction** is one setting, off by default: `comebye labels
rule` shows it, `comebye labels rule both --login ...` turns on the
both-ways rule (a personal-side agent may then touch only personal
projects, and an unlabelled one is closed to both sides), `comebye labels
rule one-way --login ...` turns it off. It is the user's alone. Under both
ways no coordinator may have scope `all`, so switching is refused
(`409 rule_conflicts`, listing them) while one would keep a scope the new
rule does not allow, unless the same call gives it one
(`--scope NAME=personal,OTHER=work`; `--dry-run` shows what that would hand
over). The main coordinator then covers one whole side, and a notice about a
project of the other side goes to the oldest coordinator whose scope covers
it: a main per side. Things about no project are then read by nobody but
you, in the app: the CLI reads with the agent token, so `comebye todo list`
or `comebye pages` from your own terminal counts as an agent of that
host's side and leaves them out too. Switching back to one-way needs main's scope to be `all` again, in the
same call (`comebye labels rule one-way --scope MAIN=all`); other scopes stay
as they are. A `PUT /api/labels` that changes the rule is checked the same
way.

#### Coordinator scope

Every coordinator has a **scope**, kept with its role in `roles.json`: `all`
(every project, unlabelled ones too), a side (`work` or `personal`: the
projects labelled with it), a list of projects (`project:NAME,...`), or none,
which is **read-only**. The hub checks it before the side check and the send
guard, on the same routes: a coordinator may hand off, prompt, queue for,
switch the model of, release, cancel or loop only work on projects in its
scope, and read only those agents' transcripts, output, diffs and files. A
read-only coordinator may read what its side allows and nothing else; every
write is `403 out_of_scope`. A worker's ceiling is its coordinator's scope
(the chain of requesters up to a coordinator); a worker of a read-only
coordinator is held to its own handoff's project (with no handoff of its
own, it is read-only), so narrowing a coordinator never lifts its workers'
ceiling. Prompting another coordinator is not about a project, so a scoped
coordinator may; but reading another coordinator (its output, transcript or
git state) or any other write on it covers everything that coordinator
works on, so it needs a scope that contains the other's (`out_of_scope`
otherwise: a coordinator scoped `work` does not read the main one).

The hub fails closed when it cannot tell who is asking: a request made with
the agent token that names no pane (`HERDR_PANE_ID` unset), or a pane that
runs no agent it sees, reads only what a work-side agent reads and may only
prompt a coordinator (anything else is `403 unknown_caller`; the steward
stage's prompts to its coordinator still go). That includes you at your own
terminal: without a login, `comebye ledger`, `board`, `todo list`/`show`,
`agents`, `queue`, `read`, `pages list`/`show` and `recall` there use the
agent token, show only the work side, and say so on stderr. Give them
`--login you@example.com` to read as you and see everything; with
`COMEBYE_LOGIN` set they do that by themselves when the shell is in no herdr
pane (`HERDR_PANE_ID` unset). Any request as the user, read or write
(`park`, `resume`, `restart`, `queue --release`, `peer`, `signin` and the
rest that take `--login`), from an agent's pane or a process started in one
is refused (`403 agent_origin`), so an agent cannot get your reach with
`--login`. That holds for an agent's pane on any host: with a login the CLI
still sends its pane and host, and the hub looks the pane up on that host and
on the node Tailscale Serve relayed the request from. A throwaway hub
(`-throwaway`) alone lets a held agent that is not its own act as its user
([security](security.md)), so a test suite works from inside one. Inside a herdr pane
only an explicit `--login` acts as you; `COMEBYE_LOGIN` and
`COMEBYE_TS_ALLOW_LOGIN` count only in a shell outside one. When the login only
came from `COMEBYE_LOGIN`, the command reads again with the agent token
instead. The rest is in the app, or in the commands that take `--login`
(labels, scopes, coordinators, settings). A peer's forwarded request takes its host
from the node Tailscale Serve relayed it from, not from what it claims. If
`roles.json` or `roles-retired.json` cannot be read, every agent is
read-only while labels exist (`403 roles_unreadable`) until a role is saved
again.

The same check covers the other writes about another agent's work: landing
it and its landing queue (`comebye land`, `--move`, `--skip`), marking it,
unmarking it, asking it again and letting it clean up (`comebye mark`,
`unmark`, `reask`), archiving and restoring it, and the to-do actions
(answer, done, drop, draft, submit, verdict, undo, keep, dismiss) on an item
waiting on it, by its project; `comebye todo add --waiting` naming another
agent, by that agent's project; cancelling a queued prompt (one you may not
read answers as not found; one you did not send needs a scope that covers
its target), `comebye show` and `comebye deliver` on another agent, by its
project. An item that waits on nobody or on the coordinator itself is not
about a project; one that waits on another coordinator needs a scope that
contains that coordinator's. A Page filed onto a handoff (`--handoff`)
needs that handoff to be one you may read. A new
plan has no project until handoffs join it (each is checked then), so only a
read-only coordinator is refused it. A scoped coordinator's `comebye sweep`
looks only at workers in its scope and lists the rest as skipped ("outside
your scope"); a read-only one may run `sweep --dry-run` but not mark. Filing
its own to-do (how it asks the user) is never refused.

Reads are filtered, not refused: a scoped coordinator (or a worker of one, or
any work-side agent) sees only what it may read on the ledger, the board, the
log, the to-do list, `coordinator list` (every coordinator is listed, with
only the handoffs, to-dos and plans you may read), `comebye agents` (a
coordinator out of scope keeps only its name, host and status), plans, the
prompt and landing queues, archived and parked sessions, Pages, and `comebye
recall` (sessions and threads of other projects are left out). The
coordinator's digest reads the same lists. One item asked for by id answers
as if it did not exist (`todo show`, `pages show`, `plan show`, `recall
show`), or `403 out_of_scope` like a transcript (`comebye inspect`, a hub
check). `comebye usage` covers every project, so a coordinator limited to
some names one (`--project`). A handoff `--after` a step you may not read is
refused, since that step's report would go into the new worker's prompt. A
Page takes its project when it is first published: the handoff it names,
else the publisher's worktree. Things about no project (a Page the user
published, or one from before Pages had a project; a to-do about no agent; a
hub event about several sessions) are read only with scope `all` (or, for an
agent with no scope of its own, from the personal side under the one-way
rule). So when a coordinator's scope narrows from `all`, those, and the
to-dos about agents now outside its scope, drop out of its view: that is
the rule, not a loss. They stay with the coordinators whose scope is `all`
and with you, and what it filed itself, or waits on, stays its own.

Two reads are left as they are, on purpose: `comebye usage` sums every
project, so a coordinator limited to some is refused unless it names one in
its scope (`--project NAME`); and `comebye recall --index FILE` reads a file
on the caller's own host, never the hub, so the hub has nothing to filter
(scope is not a boundary against an agent's own shell, see above).

```sh
comebye coordinator new mac-work --host office-mac --scope work --login you@example.com
comebye coordinator scope mac-work project:web-app,project:api --login you@example.com
comebye coordinator list    # SIDE and SCOPE columns
```

A scope must suit the coordinator's own side (its host and model): a
work-side coordinator can only have work projects, and asking for more is
`403 scope_crosses`, before anything starts. The app's coordinator sheet
offers only the scopes that suit the chosen host and model, and says why the
others are off. The **main coordinator** takes every notice nobody owns, so
its scope must be `all`: `coordinator main X` and narrowing main's scope are
`409 main_needs_all`. When main's role goes, the hub makes the oldest
coordinator with scope `all` main; once labels exist, it makes none main
when no coordinator has scope `all` (until you give one `all` or name one).

**Removing a coordinator, or changing its scope** (both the user's alone)
hands over what it owned, so nothing it owned becomes visible to, or
answerable by, a coordinator of another scope:

| What it owned | Removed (`comebye coordinator rm NAME`) | Scope narrowed (`coordinator scope NAME SCOPE`) |
| --- | --- | --- |
| Handoffs it asked for, with their loops | to the coordinator whose scope covers the project (main first, else the oldest); none: held | the ones the new scope leaves out: the same |
| Plans it made | to one whose scope covers every member; none: held | the same |
| Agents it prompted (their owner record) | dropped: their notices go to a coordinator in scope | the ones left out: the same |
| To-dos waiting on it | to a coordinator whose scope contains its scope; none: held | stay with it |
| Prompts it queued | held (never re-sent as someone else's) | the ones to agents left out: held |

Held is parked, never dropped. A held handoff keeps running (a queued one is
not started) with the removed coordinator's scope as its ceiling, and its
notices wait for a coordinator in scope. A held to-do keeps waiting on the
removed coordinator, read and answered only by a coordinator whose scope
contains that one's. A held queued prompt waits up to 7 days for you:
`comebye queue --release ID --login ...` sends it anyway, `comebye queue
--cancel ID` drops it (`comebye queue` shows it as "held (scope)"). Whenever
something is held you get one to-do saying what and how to let it go on;
giving a coordinator that scope (or starting one) is usually the answer, and
it then picks the held work up. The hub also checks a queued prompt from a
coordinator, and a queued handoff, again when it would go: a sender that was
removed, or a target that has left the sender's scope since, holds it the
same way.

`--dry-run` on either shows what would move and what would be held.
Narrowing that would hold anything is refused (`409 scope_would_strand`)
unless you pass `--hold`; removing always goes ahead. Widening is checked
like a new start (`scope_crosses`) and moves nothing. The pane of a removed
coordinator keeps running; it is no longer a coordinator, but it keeps the
scope it had as its own ceiling (none: read-only) while the pane runs the
same session: removing a role never widens what the running agent may do.
Give the pane a role again, or start a new session in it, to change that.
The hub remembers removed coordinators with their scope, side and session
(`roles-retired.json`).

Notices follow scope: a coordinator is told about a project only when its
scope covers it. An owner whose scope does not cover a notice's project is
passed over; the fallbacks (main, else the oldest live coordinator whose
scope covers it, and the "any idle coordinator" pool) skip coordinators out
of scope. When none covers it, the notice waits and the hub files one to-do
for you ("No coordinator's scope covers project X"). A notice about a held
handoff does not go straight to the coordinator that asked for it when that
one was removed or its scope no longer covers the project: it is routed like
an unowned one. A plan's notice is about every member's project, so its
owner, and any fallback, must cover each. A notice about no project (a
sweep summary, a removed coordinator's to-do) goes to its owner, else only to
a coordinator with scope `all` (main, under one-way); when none runs it waits
and you get a to-do.

Scope is **off while there are no labels**, like the side check. Once labels
exist, a coordinator started before scopes existed is read-only until it is
given one: the labels proposal lists such coordinators, and confirming it
gives each `all` when it is personal-side, `work` when it is work-side (a
line `coordinator NAME SCOPE` after `ok 1` says otherwise); `comebye labels
set` names the ones left read-only.

**Labels, scopes and settings are the user's alone, even with `--login`.**
The label, scope and settings writes (`PUT`/`DELETE /api/labels`, the
proposal's confirm and its `ok 1`, `POST /api/roles`, `POST /api/roles/scope`,
a coordinator launch with a scope, `PUT /api/settings` and
`PUT /api/hosts/{host}/settings`) are refused with `403 agent_origin` when the request comes from an
agent: the CLI sends the herdr pane it runs in, and the hub also looks up the
process at the other end of a loopback connection and its parents (any of
them started in a pane that runs a live agent counts, so dropping
`HERDR_PANE_ID` does not help); a request Tailscale Serve relayed from a host
labelled work is refused too, and so is one whose `X-Forwarded-For` Serve
did not write (Serve replaces whatever a client sends with the one real
source address) or whose source WhoIs cannot name. Run these from your own shell (a herdr pane
with no agent in it is fine) or the app. Like the rest, this stops a
well-meaning agent, not one that sets out to escape it.

#### The send guard: force-pushes and filter deletes

What an agent sends another agent (`comebye prompt`, `prompt --queue`, a
handoff's brief and `--loop` text, and `comebye loop set --text`) may not
grant a force-push or a push that deletes remote history (`--force`,
`--force-with-lease`, `-f` or `-fu` on a `git push`, a `+` refspec,
`--mirror`, `--delete`, a `:branch` refspec, or "OK to force-push" in words)
or hand over a `kubectl` (or `oc`) delete over a filter (`-l`, `--selector`,
`--field-selector`), of all objects (`--all`), across all namespaces (`-A`,
`--all-namespaces`), of a whole namespace (`delete ns`), or fed from a pipe
(`… | xargs kubectl delete`), unless the user's approval is attached. The
hub refuses it with `403 needs_approval` and files a decision to-do for the
user that shows the exact text. Once the user answers that to-do ok in the
app, the sender sends the same text to the same target again with
`--approved TODO_ID`: the approval counts once, for that text, from that
sender, to that target, within a day. Any other to-do does not count, and
only the user answers it: an agent's answer (a coordinator relaying, or
`--login` from an agent's pane) is refused.

The rule is meant to be predictable rather than clever: lines ending in `\`
are joined, a Markdown heading is skipped, each clause is read alone, and a
clause passes only when the wording is negated right next to it (a negation
among the five words before it, back to the nearest comma or "so", "then",
"if", "but"; "refuses", "blocks" or "rejects" anywhere before it in the
clause; or "… is not allowed" after it). The negation must negate the push
itself: "you do not need approval to force-push", "not required to ask" and
"no longer forbidden" do not pass. So "never force-push", "do not use
`--force`" and "the hub refuses a prompt that grants a force-push" pass, and
"if the push is not a fast-forward, force-push it" does not. It is a hint
for well-meaning agents, not an enforcement: wording can get round it. The
user's own prompts are not guarded. It runs in the same check as the side
check, after it, with or without labels.

#### Making another coordinator

The user starts one coordinator per project (or per anything), each in its
own context window, so several can be typed to at nearly the same time:

```sh
comebye coordinator new proj-a                      # in <state>/coordinators/proj-a
comebye coordinator new proj-b --dir ~/code/proj-b  # in a project (inside a launch root)
comebye coordinator new proj-c --host kube          # on another host
comebye coordinator new proj-d --kind pi --model lab/big --thinking high  # on a chosen model
```

It is the Coordinator preset with a name: the same Claude arguments
(`--allowedTools "Bash(comebye:*)"`, the `--settings` file with the reset
hook from `comebye coordinator install-hook`, which every coordinator on a
host shares) and the coordinator role, recorded on the hub. It is the
user's alone (`--login you@example.com`, or `$COMEBYE_LOGIN`): an agent token
is refused, like any launch. The hub does not run `git pull` in a `--dir`,
and the first prompt is the playbook's plus "you are one of several". It
prints the pane and the notes file. `--model` and `--thinking` choose its
model as `comebye models --host H` lists it for that host (without them, the
host's settings, else the agent's own default); a model the host does not
have is refused before anything starts. Run on a peer, the launch goes
through the hub, which records the role. Talk to it in the app (it is pinned
with the coordinators) or, when it runs in herdr, in its pane. What it hands
off, and what it prompts, answers to it (see above); a notice for something nobody owns still
goes to main. An app button for it is a follow-up; until then it is the CLI.

Each coordinator has its **own notes and digest**:

- Notes: the main coordinator's stay at
  `~/.local/state/comebye/coordinator/state.md`, where they always were (an
  upgrade loses nothing); another's are
  `~/.local/state/comebye/coordinators/<name>/state.md`. The file follows
  the *main* mark: if the user moves main, the new main reads the original
  file and the old one starts on its own path.
- Digest (`comebye coordinator digest`, and the fresh-start hook): its notes
  only; the board, to-dos, plans, handoffs and events that are its own
  (owner = it; main also gets what nobody owns); and one line per other
  coordinator with its open counts. A lone coordinator, or an old hub,
  gets the whole digest as before.
- `comebye coordinator list` shows each coordinator, main marked, you
  starred, with host and pane, status, open handoffs, to-dos and plans, and
  its notes file (`(on HOST)` when it is not this machine's).

**Removing one.** The user marks it ready to remove and removes it like any
agent (agents cannot mark a coordinator; removing one asks for the extra
confirmation), or clears its role (the app's menu, `POST /api/roles` with an
empty role). Its
open handoffs, to-dos and plans fall back to main by the rules above ("a gone
owner") and the notices say whose they were; its notes directory under
`coordinators/` stays on disk for the user to keep or delete. If it was
main, the oldest remaining coordinator becomes main.

**Restoring the role.** The role is recorded on the hub (`roles.json`),
keyed by the agent's pane id, with the herdr name it had then; it applies
while the pane's name is that name or herdr reports none (herdr clears
names on its own, e.g. after a restart or when it re-detects the agent).
It is hidden when the pane's name is a different one, and an agent never
claims it for itself: it is the user's alone. An agent started outside the
Coordinator preset (a pane you named `coordinator` yourself, or launched
on a peer's own app) has no record. To (re)assign it, open the agent in
the app, ⋮ menu, **Make coordinator** (`POST /api/roles` on the hub; it
replaces a stale record with the live name). Check with `comebye agents`:
its ROLE column says `coordinator`. (`comebye whoami` shows the *auth*
role, `agent`, for every agent; it never shows the coordinator role.)

Coordinators are pinned above the projects with a badge. Agents cannot
mark a coordinator ready to remove; you can, and removing one asks for an
extra confirmation ("Remove all safe" leaves it out).

**Status on demand.** There is no scheduled briefing (it was removed in
2026-11): ask the coordinator for status when you want it. It reads the
ledger, the to-do list and `comebye board`, the same lanes as the app's
Status page.

**The CLI.** The same `comebye` binary runs the command line when its
first argument is a command (`comebye` with flags, or none, is the
server). Add `--json` for machine-readable output; the exit status is 0 on
success, 1 when a call failed, 2 for a usage error. `--json` is compact
when stdout is not a terminal (piped, or read by an agent) and indented on
one.

**Lists** (`agents`, `ledger`, `log`, `parked`, `todo list`, `queue`, `land
--status`, `archived`, `pages list`, `recall` (ask, threads, todo, list,
search, commit, produced), `coordinator list`, `models`, `peer list`) print at most
`--limit N` items (default 50, `0` for all) and say how many there are: the
table ends with "N handoffs" or "50 of 135 handoffs (the newest; --limit 0
shows all)", and `--json` prints `{"items": […], "total": N, "shown": N,
"help": […]}` plus the list's extras (the ledger's `marks` and `roles`).
JSON items carry a few default fields; `--fields a,b` picks others and
`--fields all` prints every one (each list's `--help` names them). A string
over 500 characters (a brief, a final report, a to-do's context) is cut to
`{"text": "…", "truncated": true, "chars": N}`, and a table cell over 120
characters is cut too; `--full` turns the cutting off. A script that needs
everything the hub sent passes `--json --fields all --full --limit 0`.
`recall`'s `--limit` is the index's own (the most rows it returns), so its
total is what came back. An empty list says what it searched, "0 handoffs
match --active (removed and failed ones hidden)" or "0 events of kind relay
in the last 24h", with at most two `help:` lines on what to try instead;
its `--json` has `"total": 0` and the same line in `help`. With items,
`help` names the likely next command (`comebye read ID --report` for the
ledger). `board` is lanes rather than one list: an empty board prints "0
items on the board: every lane is empty", and its `--json` adds `total`
and `help` to the hub's answer.

A not-found error names the command that lists what is there: "no such
to-do item; `comebye todo list` lists them", "no agent named or with pane
id "x"; `comebye agents` lists them".

| Command | What it does |
| --- | --- |
| `comebye agents [--host H] [--long [--over 2h]] [--json [--fields F]] [--limit N] [--full]` | Every agent on every host: id, name, kind, model (ledger workers), status, project, branch, role (coordinator, worker, home; "(you)" for the caller). |
| `comebye shelved [list] \| add NAME --reason TEXT \| restore NAME [--resume]` | Finished work put away: see [lifecycle: Shelved](lifecycle.md#shelved). |
| `comebye ledger [--active \| --archived] [--json [--fields F]] [--limit N] [--full]` | The handoffs: status, host, repository, branch, worker, whether a final report was captured, marks, and hints (agent gone, uncommitted or unmerged, `candidate`). Then the other marked sessions. |
| `comebye shadow [--json] [--login L]` | How often the new session decider (`internal/lifecycle`) and the old rule were compared, since the counting began (the new decision acts for `park`, `autopark`, `archive` and `sweep`; for the removals, `autoremove`, `sweepclean` and `review`, the old rule acts; a row's step is always what the old rule said): for each site (`sweep`, `autoremove`, `sweepclean`, `archive`, `park`, `autopark`, `review`) and each step the old rule answered, the comparisons that agreed, differed and are on the written list (`explained`), and differed and are not (`unexplained`), and how many different sessions they were about (kept to 500 a row, `500+` beyond). A row never asked shows 0. They are comparisons, not events: a site that asks again every tick counts every tick, and a `decision-diff` event (`comebye log --kind decision-diff`) is logged once per key, so the two numbers differ on purpose. Nothing is counted with `session_decider: old`. On a host that is not the hub it names the hub's address: the counts are there. |
| `comebye read AGENT [--lines N]` | The agent's last N messages (default 20) as text; the terminal's output for agents without a transcript. |
| `comebye read AGENT --report` | A ledger worker's final report (AGENT may also be the entry id or branch); for any other agent, its last reply. |
| `comebye land AGENT --note "<the user's OK>" [--base main] [--deploy] [--queue]` | After the user has OKed it, record the approval (`POST /api/landings`: the entry becomes `landing`; undone if the prompt cannot be sent) and send a finished worker the standard land prompt through the normal prompt path (so the dialog guard applies, and `--queue` holds it): rebase or cherry-pick onto the latest `origin/BASE` as plain commits, re-run the tests, fast-forward push (never force), watch CI, delete the pushed and local branch, report. `--deploy` adds a deploy step; without it the worker is told not to deploy. Refused unless the agent's ledger entry is `finished` with a final report. |
| `comebye land --status [--json [--fields F]] [--limit N]`, `comebye land AGENT --skip`, `comebye land AGENT --move N` | The landing queue (one per repo and base): `--status` lists who is landing now and who waits (its `--json` items are the landings, one per agent, with `host`, `repo` and `base`); `--skip` sends a landing to the back (a turn it held passes on); `--move N` moves a waiting landing to place N. `comebye land AGENT --note …` joins the queue: a worker with landings ahead is told to wait for the hub's "You're up". |
| `comebye inspect AGENT [--diff]` | The agent's git state, checked on its own host: worktree, branch and tip, an unfinished rebase or merge, uncommitted files, commits not in the base, commits on no remote, the diff stat; `--diff` adds the diffs (128 KB each at most). It reports `merged:` (are the commits in the base?) separately from `pushed:` (are they on a remote?): pushed work is not merged, and a squash-merged PR still counts as not merged. |
| `comebye handoff start ID` | Start a handoff that is waiting for earlier steps, a hold, a cap or its host now (`POST /api/handoffs/{id}/release`; the owner, a coordinator or the user). |
| `comebye handoff --host H --repo PATH --branch B [--base X] [--kind K] [--model M] [--thinking T] [--name N] [--loop TEXT] [--standing TEXT] [--hold TEXT [--hold-until WHEN]] --brief FILE\|-` | Hand off (`POST /api/handoffs`); prints the entry, or the existing one. **`--model` is required** for a claude or pi worker (and when `--kind` is left out): without it the CLI, and the hub (400 `model_required`), refuse and say how to choose: `--model sonnet` for ordinary fixes, landers, docs, tests and research, `--model opus` for hard design, cross-cutting refactors or debugging that already defeated a Sonnet worker; other kinds start on their own default. `--thinking` and `--kind` still follow the host's settings when left out; a request's own values win. A `--kind` other than the host's default is started with a warning on stderr (and `kind_source: request` on the ledger entry); one outside the host's allowed kinds is refused (`kind_not_allowed`, 400, the entry is recorded as failed). `--model` picks the worker's model (see `comebye models`); `--thinking` is pi's level. The output says where the agent came from ("the host's default", "asked for"). `--loop TEXT` says the worker is meant to keep looping (a PR watcher, e.g. `--loop "watch PR 118 until merged or closed"`): see *Loop nudge* below. `--standing TEXT` declares a standing role: see *Standing role* below. |
| `comebye hold ID... --reason TEXT [--until WHEN]` / `comebye hold ID... --clear` | Hold queued (`waiting`) handoffs, or change or clear their hold (`POST /api/handoffs/{id}/hold`; the owner, a coordinator or the user, as for `comebye handoff start`). The reason completes "waits for ..." ("the shadow period"); WHEN is a time (`2026-12-24T22:49Z`), a date (its start) or a span from now (`7d`, `36h`), UTC unless the time has a zone. `handoff --hold TEXT --hold-until WHEN` queues a new one held. See *Held handoffs* in [lifecycle.md](lifecycle.md#held-handoffs). |
| `comebye standing set NAME TEXT` / `comebye standing clear NAME` | Declare or clear an existing handoff's standing role (id, worker name or branch; `POST /api/handoffs/{id}/standing`, `{"standing":"..."}` or `{"clear":true}`): see *Standing role*. |
| `comebye loop set NAME [--every D] [--text T]` / `comebye loop clear NAME` | Register an existing handoff (id, worker name or branch) as a loop worker, with the time between its passes, or take the loop off (`POST /api/handoffs/{id}/loop`). Its pass ends are then *between passes*, not finished: see *Loop nudge*. `loop set` prints when the next pass comes ("next pass: about 14:05 (1h after the last pass ended 5m ago)"; `--json` adds `next_pass_at`), and when that is about an interval away, a `help:` line with the `comebye prompt` that runs one now. |
| `comebye model AGENT [MODEL] [--thinking T]` | Switch a running agent's model (claude and pi; it must be idle): the agent's own `/model` (and pi's `/thinking`) is typed into its prompt (`POST .../agents/{target}/model`). For pi MODEL may be left out with `--thinking`. A worker's ledger entry follows. |
| `comebye settings [show \| set ... \| clear ...] [--host H] [--login L] [--json]` | A host's agent settings (`GET /api/settings`, `/api/hosts/{host}/settings`): what the agent kind, model and thinking level are when a request names none, and which kinds the host may start, each with where the value comes from (`setting`, `flag` for `-default-kind`/`-allowed-kinds`, or `auto`, the kind most running agents use). Anyone reads them, a coordinator any host's. `set` (`--default-kind K`, `--allow K,K` or `--allow any`, `--model KIND=M`, `--thinking pi=LEVEL`; `KIND=` clears one) and `clear [--field default-kind\|allowed\|models]` are the user's alone: they go out as the user's login (`--login`, `$COMEBYE_LOGIN`, like `peer add`) with the revision read, so two editors cannot overwrite each other. |
| `comebye summaries [--dry-run AGENT] [--login L] [--json]` | (hub) The [activity summaries](security.md#activity-summaries), the user's alone: it needs the user's login (`--login`, or `$COMEBYE_LOGIN` in the user's own terminal) and the hub refuses it from an agent's pane. Alone: whether they are on, today's input tokens against the daily cap, the homelab endpoint's state and the newest summaries, one line each (`GET /api/summaries`). `--dry-run AGENT` prints the agent's side and why, the model its text would go to (or why it would be skipped) and the fallback, whether a summary is due now, and then the exact prompt and text that would be sent (`GET /api/summaries/preview`); it sends nothing, and works while summaries are off. `comebye settings set --summaries on\|off`, `--summaries-interval MINUTES`, `--summaries-call-tokens N`, `--summaries-daily-tokens N`, `--summaries-personal` and `--summaries-work` (`homelab`, `haiku` or `none`) change them. |
| `comebye labels [show \| set KIND NAME SIDE \| propose \| confirm \| clear] [--login L] [--json]` | The sides (work or personal) of projects, hosts and models on the hub (`GET`/`PUT`/`DELETE /api/labels`), the rule, a pending proposal and each live agent's side; see [Sides](#sides-work-and-personal). Anyone reads them, and `propose [--work K:N,...] [--personal K:N,...] [--dry-run]` files one to-do with a guess for everything the hub has seen. `set` (SIDE `none` removes one), `confirm [--set "KIND NAME SIDE; ..."]` and `clear` are the user's alone (`--login`). |
| `comebye peer show NAME` | One peer as the hub sees it (status, version, address), its installed agent kinds and models, and its settings. `peer list` has a DEFAULT column with each peer's default agent (`?`: the peer is down or too old to have settings). |
| `comebye models [--host H] [--kind K] [--json [--fields F]]` | The models each installed agent kind can start with on a host (default: this one), where the list came from and which is the default (`GET /api/models`). |
| `comebye prompt AGENT TEXT\|-` | Send an agent a message. TEXT is sent as is: a TEXT that is an existing file is refused (send a file with `comebye prompt AGENT - < file`). If the agent has a dialog open (permission prompt, question, menu) the prompt is refused with `dialog_open` (exit non-zero) and nothing is typed: the host that owns the pane checks the screen right before sending. It is refused rather than held automatically, so the caller always knows the message did not arrive; use `--queue` to hold it. The hub labels what an agent sends: the target reads `From agent NAME (host/pane), not the user and not the hub: TEXT`, and TEXT whose line starts like a hub message (`Comebye (hub notice)`, `Comebye (hub relay)`) is refused. Control and escape characters are removed from any prompt. |
| `comebye attach [AGENT] [--now] [--yes]` | Take a streamed agent over in this terminal, in claude's normal interface, and hand it back by quitting ([Taking over from a terminal](#taking-over-from-a-terminal)). Waits for its turn to end; `--now` interrupts it. Asks first when a background task would be stopped (`--yes`: does not). Works from any of your machines: for an agent on another host it runs `ssh -t` there. Without AGENT, at a terminal, lists the agents to pick from. The user's alone. |
| `comebye watch AGENT [--lines N]` | A streamed agent's conversation live in this terminal, its last N messages first (default 20), until Ctrl+C. Read-only. The user's alone, on the agent's host; agents use `comebye read`. |
| `comebye reask AGENT [--item N]` | Ask a marked session again what is left to finish. The old answer stands until it replies; `comebye ledger` shows each UNSAFE answer's items as the hub last checked them, with the answer's age. |
| `comebye mark AGENT --reason R [--discard] [--no-ask] [--wait]` / `comebye unmark AGENT` | Propose a session for removal (a reason is required), or discarding its work as well; or withdraw it (unmark keeps it: nothing automatic marks it again until its next round of work ends). Marking an idle session asks it whether it is safe to remove (see below); `--wait` waits for and prints the answer, `--no-ask` skips asking. |
| `comebye scratch [--dry-run] [--json]` | Prune this host's temporary directory (see [Scratch space](#scratch-space-tmp)): scratchpads whose worktree is gone and your old `tmp.*` / `hl.*` directories, never a live agent's. `--dry-run` lists what would go, how big it is and which processes would be stopped, and changes nothing. |
| `comebye park AGENT [--dirty] [--login L]` | Close an idle agent but keep its worktree, branch and session (claude, pi, opencode, goose). The host writes a park record (`parked.json` in its state directory) before it closes the pane. A claude agent's `/tmp` scratchpad moves to disk and comes back on resume. Refused while the agent works or is blocked, has a background task, has no known session, or its worktree has uncommitted edits (`--dirty` confirms; the edits stay in place). The user's alone: pass `--login`. |
| `comebye restart AGENT [--force-schedule] [--force \| --cancel] [--login L] [--json]` | Restart an idle agent in its own pane on the same session, with the flags it was started with where they can be read (claude, pi, opencode, goose). It says when flags could not be recovered. A busy [streamed agent](#parking-and-restarting-a-streamed-agent) restarts when what it does ends (`--force`: now; `--cancel`: not at all), and a claude agent comes back in herdr or streamed as its host is set. The user's alone: pass `--login`. |
| `comebye restart --kind K --host H --all [--dry-run] [--login L] [--json]` | Restart every eligible agent of one kind on one host, one at a time (after a key rotation). Coordinators are skipped; an agent that is working, has a background task or a dialog is refused and the rest go on. One line per agent and a total; `--dry-run` lists what would happen and changes nothing. Exits 1 when any agent failed. |
| `comebye parked [--host H] [--all] [--json [--fields F]] [--limit N] [--full]` | The agents parked on a host (this one by default); `--all` adds the resumed ones, kept 30 days as history. |
| `comebye resume ID\|NAME [--host H] [--no-note] [--login L]` | Start a parked agent again: a new pane (or, streamed, its holder) in the same worktree on its own session (`claude --resume <id>`, `pi --session <path>`, `opencode -s <id>`, `goose session -r --session-id <id>`) with the arguments it was launched with, then a catch-up note saying it was parked and what to re-check. The user's alone. |

**Park and resume.** `comebye park` closes an idle agent's pane and keeps its worktree, branch and session; the app lists it under *Recently closed* on the Agents screen (every host, a host that is down greyed from the hub's last copy) with Resume and Keep (pin). A prompt queued for a parked agent (`comebye prompt NAME --queue`) waits up to 7 days and is delivered to its new pane after a resume; a to-do waiting on it shows *parked* and follows it. The hub suggests parking agents idle for a day with every guard passing (`-park-suggest-after`): a *can park* chip, a banner and a one-tap review; with `-park-mode auto` (the default) the hub parks such an agent itself once it has been idle a full day, and it shows in *Recently closed* as *parked automatically*. Park records are kept on the agent's host; resumed ones stay 30 days as history, and a ledger worker's entry records `park_history` and follows its agent to the new pane. Parked agents are not removed by age (park retention, which proposed removal after 14 days, is retired: see [lifecycle: The ladder](lifecycle.md#the-ladder)): a worker's finished session is shelved after 7 days and kept until you remove it (`comebye shelved`), and any other stays parked until you remove it; the sheet's Remove… sends one to *Ready to remove* now, and the section header shows what the closed agents keep on disk. *Recently closed* is grouped by project: a small heading per project with its count, the project with the newest closed session first and newest first inside, and what has no project last under *Other*. The project is the handoff's repo, then the record's checkout, worktree or folder, so the names are the running list's. It stays by project whatever the Group menu says (Host, Coordinator or Status group the running agents only), and a project folds on its own, apart from the running list's group of the same name. While the filter box has text it also lists the *shelved* sessions that match (the same fields as for a closed one, and the project's name), each in its project's group with a *shelved* mark; tapping one opens the Shelved screen searched for that name, where Unshelve puts it back on the board and Resume does that and reopens its pane (the same two buttons as before, with the same rules about who may press them). With the box empty shelved sessions stay out and the *N shelved* link stays. Ctrl/⌘+K finds closed sessions too: once something is typed, parked and shelved ones are listed in a *Closed* group below the live agents (name, project, branch or host), each with its project and *closed* or *shelved*, and choosing one opens what tapping its row opens. A shelved session's pane is listed on the *Shelved* screen (`#/archived`, linked from the board's footer, from *Ready to remove* and from the foot of *Recently closed*), not under *Recently closed* unless the filter box finds it (the screen groups its rows by project too): each row says why it was shelved, the commits its base lacks, what is left (follow-ups as *Owes you*) and the build output that was cleared, with Unshelve, Resume and Propose removal. A session parked in the middle of its work shows as *paused* on its board card (finished work parked shows *pane closed*), with resume.

| `comebye sweep [--dry-run] [--idle-after D] [--notify] [--mark-delivered] [--json]` | Sweep for finished workers (see [Sweeping](#projects-workers-and-handoffs)): mark the ones with nothing to lose as ready to remove, list the others with why. `--dry-run` marks nothing; `--notify` also tells an idle coordinator. |
| `comebye todo add "QUESTION" [--kind decision\|action\|followup] [--option "LABEL\|DETAIL" ... [--recommend N[,M]]] [--context FILE\|-] [--link [LABEL=]URL] [--handoff ID] [--waiting AGENT \| --no-wait]` | Put a question, a decision, something only the user can do, or a follow-up on the to-do list, with a little context (why, what yes and no do, links to the PR or report). The context is plain Markdown, as the user reads it: a JSON object (say `{"kind": …, "text": …, "detail": …}`) is refused with exit status 2 and a hint, by the CLI and by the hub (400 `context_json`), as is one given to `todo set add`, a set's `"context"` or `pages note --context`; Markdown that only contains braces or a fenced JSON block passes. It shows in the app's To do panel, so it is not lost while you field other agents' feedback. Any agent may add; a worker is by default the agent waiting on its own item, a coordinator by default names none (`--waiting AGENT` for the agent blocked on it; a worker may name itself or a coordinator only, the user and a coordinator anyone). A question with choices takes `--option "label\|detail"` (2 to 9, repeatable) and `--recommend N[,M]`; the hub also writes the numbered list and a "My recommendation: ok N" line into the context, and the app draws its buttons from the fields. `todo add` and `todo set create` end with an `Open: URL` line (and `--json` carries `url`): **when you tell the user about an item, give them that full link, not the id** (a bare `t…` id means nothing on a phone). `comebye todo link ID` prints the same URL alone. The link opens that item in the app on desktop and phone; inside an item's `--context` markdown or a `--link`, write it as `/#/todo/ID` or `#/todo/ID` (same hub) and it stays a working link. |
| `comebye todo link ID` | Print the full URL that opens one To do item (`https://HUB/#/todo/ID`), on one line; exits non-zero for an unknown id. `--json` gives `{id, url, full}`. |
| `comebye todo set create --from FILE\|- [--waiting AGENT \| --no-wait] [--link [LABEL=]URL] [--replaces ID]` | File a **decision set**: one To do card for a planning step with many decisions, instead of one loose item per question. The file is JSON: `question`, optional `context`, `decided` (what is settled), `risks` (`id`, `text`, `decisions`), `decisions` (`id`, `title`, `question`, `surface`, `one_way`, `release_early`, `after`, `options` as `label`/`detail`/`short`, `recommend` as one option number), `facts` (`id`, `text`, `test`, `affects`), `rules` (`id`, `level` block\|warn, `when` as decision id to option number, `say`, `fix`) and an optional `plan` (a plan id: the plan's handoffs, queued even without `--after`, start when the set is submitted and fail if it is dropped unanswered). The user works the draft out in the app (Accept all suggestions holds back `one_way` decisions) and presses Submit once; the answer reaches the coordinator like any answer, with the structured result on the item (`todo show ID --json`). Every decision also has an "Other…" answer the user types, and the set has a free-text note; both reach you in the answer (`**D2 Size**: Other: 4 vCPU / 32 GiB`), and in `todo show ID --json` as `draft.choices.D2.text` and `draft.note`. A `rules` entry only fires on option numbers, never on a text answer, so do not rely on a rule to catch one. A `release_early` decision is told to the coordinator as soon as the user confirms it, ahead of Submit. A decision with no `options` is answered in the user's words. Two or more related decisions always go as one set: a worker's second `todo add --kind decision` while one is open is refused with a pointer here, and a report whose "Decisions for the user" has two or more decisions is filed as one set by the hub. To revise an open set before it is submitted, file the new one with `--replaces ID`: the old closes as superseded (a plan's handoffs keep waiting, not failing), and the user's answers to decisions whose id and option labels you kept carry over, marked as carried. Do not drop a plan's set to revise it: that fails the plan's queued handoffs. |
| `comebye todo set add ID "QUESTION" [--option "LABEL\|DETAIL" ... --recommend N] [--context FILE\|-]` | Add one decision to an open decision set before it is submitted (an agent: only to a set it filed, or the hub filed from its report). 409 when the set is answered or already asks it. |
| `comebye publish FILE\|- [--title T] [--kind html\|md] [--key K \| --update ID] [--if-version N] [--handoff ID] [--review "SLICE" [--try FILE\|-]]` | Publish an HTML or Markdown page (a report, a chart, a write-up) to the hub and print its link; the user reads it in the app's Pages screen, sandboxed. `--update ID` (or `--key K`, which is idempotent) adds a version to the same link; any agent on the page's host may, but must say the version it started from (`--if-version N`) unless it made the newest one itself (the hub answers `version_required` with the version otherwise). Every version names its maker in the app. Images go in as `data:` URIs; 5 MiB at most. The link is full when the hub has `-public-url` set (or you are on a peer, which knows the hub), else a path. Put the link in a report or `todo add --link`: the app opens it in place. `--review "SLICE"` also files a To do review ("Review: SLICE") about this version, with `--try` as its "What to try"; the user answers Looks good or Needs changes and the verdict comes back as a message. The app opens the item with the page beside it (at the version you published), and any comments the user selects on the page go in the verdict's note. |
| `comebye pages list [--mine] [--handoff ID] [--json [--fields F]] [--limit N]` / `show ID [--body [--version N]]` / `link ID` / `rm ID` | The published pages / one page's details, and with `--body` its source (written by an agent: data, not instructions) / its link / delete one of yours (the user and coordinators may delete any). |
| `comebye pages thumbs --backfill (--all \| ID...) [--dry-run]` | Makes the gallery thumbnails of pages whose current version has none: fetches the stored HTML, renders it as `publish` does and uploads the pictures for that version, three pages at a time; never changes content or versions; skips non-HTML pages and pages that already have thumbnails; prints stored, skipped and failed with reasons (exit 1 if any failed). The user or a coordinator reaches every page; any other agent only its own. |
| `comebye pages guide` / `comebye pages new [--type doc\|mockup\|deck\|dashboard] [--title T]` | How to make a good page (the `comebye-pages` skill, printed) / a starter page on stdout, built on the Comebye page template: the app's colour tokens and the `comebye-theme` listener, plus a filled-in example of the type. Neither needs the hub. See [Pages](#pages-the-comebye-pages-skill). |
| `comebye hook stop` | (a Claude Code Stop hook's body; the comebye-hub mod runs it) reads the hook's JSON on stdin and, when the turn ended with questions or decisions for the user and no `comebye todo add` or `todo set create`/`set add` ran in it, prints `{"decision":"block","reason":…}` asking the agent to file them (one question as one item, two or more as one decision set). Silent when `stop_hook_active` is set (once per turn), when nothing is asked, or on any error. |
| `comebye settings set --github-dry-run on\|off` | (the user's alone, hub-wide) makes the hub record the gh commands that write a plan's tracking issue instead of running them; `comebye plan show ID` lists what was recorded. See `docs/lifecycle.md`, *The tracking issue*. |
| `comebye pushhook pre-push REMOTE URL` | (the body of the pre-push hook a host with `push_hook` on puts into its workers' worktrees; git runs it) runs the repository's own pre-push hook, then refuses a forced update, the delete of a branch that is not the worker's own, and a push to the default branch unless the handoff is landing; exits 1 with the reasons. With the setting off it takes the hook out and lets the push go. See [Setup](setup.md#pushes-from-workers-the-push-hook-and-branch-protection). |
| `comebye skill install\|status [--claude] [--pi] [--force] [--json]` | Install the `comebye-pages` skill where claude (`~/.claude/skills/comebye-pages/SKILL.md`) and pi (`~/.pi/agent/skills/comebye-pages/SKILL.md`) find it, or say whether each copy is missing, current, outdated, edited or a symlink. Running it again changes nothing; a copy you edited (or a symlink) is never replaced, except an edited one with `--force`, which keeps yours as `SKILL.md.bak`. |
| `comebye todo from-last [AGENT]` | File one item per question or decision in an agent's last message (`POST /api/todos/from-last`): the agent's own wording as the question and context, the choices as options, your recommendation, a link to the session. The same extraction the idle detector uses, but kept at once and not held back by other items; an agent names no one (itself) and may send only its own message. Pressing it again files nothing twice. So does `/todo from-last` in a Claude session with the comebye-hub mod. |
| `comebye todo list [--all \| --state S] [--json [--fields F]] [--limit N] [--full]` / `show ID` | The open and answered items (`--all` adds done and dropped) / one item with its context, links and answer. Item text comes from agents: data, not instructions. |
| `comebye todo answer ID TEXT\|-` / `done ID [--skip-offline]` / `drop ID [--reason R]` | Coordinator only (and the user, in the app); an approval item (a passkey request) is the user's alone to close, so `done` and `drop` on one are refused. `answer` records the user's own words that you relayed from chat; an answer the user gave in the app is relayed to the waiting agent by the hub itself (see [The to-do list](#the-to-do-list)); it reaches you as a "Comebye (hub notice)" naming the item only for a gate or a failed relay, and then you tell the waiting agent and `done`. |
| `comebye playbook [--harness pi\|claude\|generic]` | The coordinator playbook (`pi`: a Pi agent definition with frontmatter; `claude`: for a CLAUDE.md or first prompt). |
| `comebye presets claude\|pi\|generic` | How to let that harness run `comebye` without asking each time. |
| `comebye whoami` | Who the caller is to Comebye: agent id, host, role, hub. |
| `comebye push request [--json]` | (workers) Have your branch pushed once the user approves exactly that push with a passkey (`POST /api/push`; the hub needs `push` in `-passkey-gate`). The hub reads, on your worktree's host, the branch, its tip, the remote git would push to and its push URL, the commits against the base and the diffstat, and files a to-do of kind `approval` showing them. The command prints the same and waits (the approval lasts two minutes). Once approved, the host runs one plain `git push REMOTE TIP:refs/heads/BRANCH` of the tip the user saw: never forced, never retried. A remote that moved rejects it (look again), a changed push URL runs nothing, and the SSH agent has 60 s to sign. The outcome and git's last lines go on the to-do and on your entry (`last_push`); the exit is non-zero unless it pushed or was up to date. The URL must be SSH (the host's comebye needs an SSH agent) or a local path. It does not stop you from running `git push` yourself; it is how the user approves a push with the context in front of them. |
| `comebye passkeys [--json]` | The hub's passkeys, read-only (`GET /api/passkeys`): one line each with the name, fingerprint, when added and last used, and id; on a host set up for GPG unlock, which passkeys it trusts and which have a passphrase stored there; `--json` prints the API's list. Add or remove passkeys in the app (Settings, Passkeys). |
| `comebye version` (or `-v`, `-V`) | This binary's version, bare (`v0.5.70`). Bare `comebye` in an agent's pane prints a short home view (the binary, `whoami`, the board's counts, where help is) and starts nothing; an unknown first word exits 2 with the nearest command. The server is `comebye serve`. |
| `comebye api run FILE\|- [ARGS...]` / `api types [NAME...]` / `api --help` | Run a Python script with a read-only `comebye` module over the hub (see *Scripting the hub* below) / the records and their fields / the guide. |

**Scripting the hub (`comebye api`).** A check that reads many things
(the ledger, the to-do list, the queue, agents, a PR's checks) costs one
tool call as a script instead of one per command. `comebye api run
check.py` runs `python3` from PATH (3.8 or newer, standard library only)
with the module `comebye` importable, aimed at the same Comebye as the CLI
(`COMEBYE_URL`, `COMEBYE_STATE_DIR`) as the agent role. The token reaches
it over a private pipe, never the environment. Without `python3` the
command says so and runs nothing. The script's exit status is the
command's; a hub error ends it with one line and status 1.

```python
import comebye as cb
for e in cb.entries(status=["running", "finished"]):
    r = cb.latest_reply(e)          # the newer of final_report and last_pass_report
    print(e.agent_name, e.status, cb.ago(r.at) if r.at else "no report")
print(len(cb.todos("open")), "open to-dos")
```

Functions: `whoami`, `agents`, `agent`, `hosts`, `ledger`, `entries`,
`entry`, `latest_reply`, `marks`, `todos`, `todo_list`, `todo`, `queue`,
`pages`, `page`, `archived`, `log`, `coordinators`, `removals`, `get`
(any other GET route, as JSON), and `cb.gh.pr`, `checks`, `runs`,
`run_jobs` over the `gh` CLI. It only reads: every call is a GET, and there
are no write functions (act with the CLI). The hub does not enforce that:
the token is the agent's own. `removals()` (like `/api/releases` and
`/api/usage`) is the user's and raises `cb.Forbidden` for the agent role.
Records are strict: they have exactly the fields of the hub's Go types
(generated from them by `internal/server/apitypes_test.go`, which fails
when the types change without `go test ./internal/server -run
TestAPITypes -update-api-types`), so `todo.title` raises "Todo has no
field 'title'; did you mean 'question'". Times are timezone-aware UTC
datetimes. `comebye api --help` has the full list and a mini steward check.

AGENT is a host-qualified id (`lab/w1Q:p1`), a pane id on the local
host (`w1Q:p1`) or an agent name; a name that matches agents on several
hosts is refused with the matches listed.

The CLI talks to the local Comebye at `http://127.0.0.1:8741`
(`COMEBYE_URL` to change it) with the **agent token**: 32 random bytes
(hex) the server writes to `<state-dir>/agent-token` (mode 0600) at
startup and reuses after; the CLI reads it from the same state directory
(`COMEBYE_STATE_DIR`, default as for the server). It sends
`$HERDR_PANE_ID` (set by herdr in every pane) so actions are attributed
to the calling agent: the ledger's "from", marks' "by" and a to-do's
"created by" say `coordinator (lab/w1Q:p1)`.

### The CLI through a restart

An upgrade restarts the local Comebye, which is down for a few seconds.
A CLI call made then is sent again, for up to 20 seconds in all (waits
of 0.25 s, doubling to 2 s), only when sending it again cannot do it
twice:

- **A refused connection, for every call** (`report`, `todo add`,
  `handoff`, `prompt` and the reads alike): the request never reached
  the server.
- **A connection reset or closed before an answer, for reads only**
  (GET and HEAD: `agents`, `ledger`, `read`, `board` and the like). A
  POST, PUT or DELETE cut off that way may already have been done, so
  it is not sent again and the call fails as before.

An answer from the server, an error status included, and a timeout are
final. After the 20 seconds the call fails with "cannot reach Comebye".

**What an agent may do.** A request with the agent token gets the
restricted *agent role*. It may read (agents, hosts, transcripts and
output [on its own host, or any host for a recorded coordinator](security.md#reading-other-agents), the ledger, inspections of an agent's git state,
roles, the playbook) and take the workflow's steps: hand off, prompt an
agent, mark and unmark (proposing a discard included), add to-do items.
It cannot prompt or mark itself, must give a reason to mark,
and cannot mark a coordinator. Everything else is 403 for it: keys,
dialog answers, images, launching, the worker API, removals and their
confirmation, roles, push. **Confirming a removal is always yours**, in
the app. A worker on a tagged VM gets
[much less](security.md#what-a-tagged-worker-reaches).

**Setup per harness.**

- *Claude Code*: the Coordinator preset pre-allows `comebye`. For a
  coordinator you start yourself, `comebye presets claude` prints the
  settings snippet (`{"permissions": {"allow": ["Bash(comebye:*)"]}}`)
  for `~/.claude/settings.json` or the directory's
  `.claude/settings.local.json`, and
  `comebye playbook --harness claude > CLAUDE.md` in the coordinator's
  directory gives it the playbook at every start.
- *Pi*: `comebye playbook --harness pi > ~/code/pi-config/agents/comebye-coordinator.md`
  (or wherever your agent definitions live) makes it a Pi agent
  definition. pi-config's permission gate has no allow list to add
  `comebye` to. If your Pi has a permission gate with automatic judging
  (pi-config's has `--auto`; stock Pi has no such flag), set
  `COMEBYE_COORDINATOR_ARGS="pi=--auto"` so the Coordinator preset starts
  with it and `comebye` calls are judged rather than each waiting for you;
  `comebye presets pi` explains the other options.
- *goose*: goose has no allow list for a command prefix; its
  `GOOSE_MODE` covers every tool call (`comebye presets goose`).
- *Anything else* (Codex, OpenCode, …): start it with
  "Run `comebye playbook` and follow it", and allow shell commands
  starting with `comebye` in its permission settings
  (`comebye presets generic`).

**Hubs and peers.** The ledger, to-dos and roles live on one instance,
the hub: an instance with `-peers`, or a single instance (both keep a
ledger unless `-ledger=false`). On a **peer**, set `-hub
https://<hub>.<tailnet>.ts.net` (`COMEBYE_HUB`): it keeps no ledger, and
forwards its agents' CLI requests (everything but `whoami` and
`playbook`) to the hub over HTTPS, the same way the hub calls its peers:
Tailscale Serve on the hub attaches the peer device owner's login, so the
hub's `-ts-allow-login` must include it (with a single owner it already
does). The request is marked as forwarded, attributed to the peer's
agent (`kube/w2:p1`), and held to the agent role on the hub as well. A
coordinator on a peer thus sees and acts on the whole fleet, once the hub has
it recorded as a coordinator (reading other hosts' agents needs that). A peer
without `-hub` keeps a ledger of its own, which the hub never sees, so set
`-hub` on every peer; one with `-ledger=false` and no `-hub` answers the
CLI's ledger requests with 409 `no_hub`. `-hub` and `-peers` are
exclusive.

**Security.** The agent role keeps a well-behaved coordinator inside the
workflow and prevents accidents: it cannot close anything, type into
other agents' dialogs, or confirm its own proposals. It is **not** a
boundary against a malicious local agent: anything with a shell as your
user can read the token file, forge the Tailscale identity header on the
loopback port, or run `git` and `herdr` itself. What guards your work is
that removals are confirmed by you, in the app, after the checks. See
[SECURITY.md](../SECURITY.md).

### Fresh start: clearing a coordinator's context in place

A Claude Code coordinator's context only grows. Once it passes about 150k tokens (the hub looks every 10 minutes), and only while it is idle with nothing queued for it, the hub sends `/clear` into its pane and a `SessionStart` hook loads a digest (the board's lanes, to-dos, handoffs, recent events and the tail of its state file). Same pane, name and role. The user can also start one from the coordinator's ⋯ menu (*Fresh start…*) or with `comebye coordinator reset`. The hook is installed with `comebye coordinator install-hook`, and only the coordinator gets it. See [coordinator-reset.md](coordinator-reset.md).

### The to-do list

Open questions used to live in chat replies, where they fall through. The to-do list keeps them to the side:
each item has the question, short markdown context, a kind (decision, action
for the user, follow-up), links, the agent waiting on it and, once given, the
answer with who gave it and when. It is stored in the hub's state directory
(`todo.json`; a peer forwards to the hub as it does for the ledger).

- The user reads, answers, finishes or drops items in the app (the To do panel
  at the top of the list on the phone, the To do page on the desktop; dropping
  asks first). An answer typed there is passed on
  by the hub (relay.go): it types the user's words, labelled as the user's own
  and as typed by the hub, into the waiting agent's pane and closes the item,
  and logs a `relay` event (`comebye log`). The coordinator gets the one hub
  notice, and relays by hand with `comebye todo done ID`, only for a gate: the
  coordinator is the waiting agent; a release, approval or review item; a
  decision set with a plan, or an item about a handoff awaiting landing; an
  answer (or the option it chose) that says land, merge, push, approve, go ahead
  or start; an item nobody waits on. It also gets it when the hub could not
  relay: the agent is gone, three sends failed, or a relay queued for an agent
  at a dialog (or parked) expired (2 hours, 7 days parked). The item then stays
  answered, not closed, with a `relay-failed` event. A decision set relays the
  decisions settled ahead of Submit at once (the item stays open) and the final
  answer on Submit.
- If the user answers in chat instead, the coordinator records their words with
  `comebye todo answer ID "…"` (no notice is sent for a relayed answer).
- The playbook has the coordinator add an item the moment a question comes up.
  The panel and its badge are the live view of what waits on you.

### Pages: the comebye-pages skill

Agents publish pages for you to read in the app (`comebye publish`). To make
them good (HTML in the app's theme, mockups, diagrams and charts that work on a
phone and inside the page sandbox), the binary carries a skill:

```sh
comebye skill install                                  # once per host: claude and pi pick it up
comebye pages guide                                    # the same text, for any agent
comebye pages new --type mockup --title "New Pages screen" > page.html
comebye publish page.html --key <agent-name>-pages-screen
```

- **The skill.** It covers when to make a page, the page contract (tokens
  only, 390 px wide, no network, pinned cdnjs scripts, 5 MiB), mockup
  patterns, diagrams, charts and publishing with a stable `--key` that starts
  with the agent's name. Page and mockup source is never committed or
  pushed: it lives in the scratch directory, and the page is the
  deliverable (to change one, `comebye pages show ID --body`, edit,
  republish). claude and pi load it by its description when a task
  calls for a page. `/skill:comebye-pages` in pi forces it.
- **`skill install`** writes the skill only to those two `SKILL.md` files and
  records what it wrote in a `.comebye-installed` file beside each. So an
  upgrade updates a copy comebye wrote, and leaves a copy you edited alone.
  `skill status` says which is which.
- **The starters** are the Comebye page template with an example of their
  type: `doc` (a plan, review or report), `mockup` (proposed UI as real
  HTML/CSS, phone and desktop), `deck` (one slide per screen) and
  `dashboard` (tiles, an SVG chart, a status table).
  - Every colour is a token from `web/themes.js`. In the app's viewer, the
    page follows the theme you picked through the `comebye-theme` message.
    Opened directly, it follows the system's light or dark.
  - `internal/pageskit` tests that the template's colours are the app's, so a
    change to the Comebye themes fails the build until the template follows.

## Claude Code support

Claude Code agents (`agent: "claude"` in herdr) get the same chat view as
Pi: user prompts, assistant replies (with thinking, when Claude recorded
it), tool cards with arguments, results, errors and durations, slash
commands and their output, background-task and interrupt notes, and
compaction summaries. Subagent (sidechain) records and injected context
(`isMeta`, attachments, bookkeeping records) are left out. An unanswered
`AskUserQuestion` call drives the "needs your answer" card, and
notifications use the last assistant message and, for a permission
prompt, the tool call waiting on it.

**Trust prompt.** Claude asks "Do you trust the files in this folder?" in a
folder it has not met, and holds a brief typed at it. When comebye starts a
Claude *worker* it first records that worker's worktree (that one directory,
after checking it lies inside the launch and worktree roots) as trusted in
Claude's config (`~/.claude.json`, or `$CLAUDE_CONFIG_DIR/.claude.json`), the
entry Claude writes when you answer Yes, so a fresh host's first worker does
not stop at the prompt. Nothing else is trusted: not the worktree root, not
the repository, not a plain launch's directory (a streamed claude's launch asks
you instead: see [what it asks](#what-a-streamed-claude-asks)). If the config cannot be
written the worker starts anyway with a warning, and the brief is queued
behind the dialog as before.

**Sign-in and first-run check.** A host checks an agent kind before it starts
one (a handoff's worker or a launch): Claude must be signed in (`claude auth
status --json` says `loggedIn`) and past its first-run screens
(`hasCompletedOnboarding` in its config, which Claude writes after the
security notes), and pi must list models. A kind that is not ready is refused
with `agent_not_ready` **before any worktree or pane is made**, so a new or
restarted host never gets several panes stuck on a login screen. Only a
definite answer refuses: no `claude` on PATH, a version without `auth
status`, an unreadable config or a pi whose listing fails count as ready. The
answer is kept for a minute and dropped when you sign in from the app.

- **A handoff is held, not failed.** The hub records it as `waiting` with
  `wait_kind: not_ready` ("held: Claude: not signed in on HOST"), and files
  **one** action to-do per host, *Sign in to Claude on HOST* (or *Finish
  Claude's first-run setup on HOST*, *Set up pi's models on HOST*), with the
  steps. It asks the host again every 20 s, one held handoff at a time, and
  never while an agent on that host sits on a login or first-run screen; once
  one starts the rest follow, and the to-do closes when nothing is held there.
  `comebye handoff start ID` starts one anyway (if the check is wrong for that host);
  `comebye cancel ID` drops it. A launch from the app (or the launch API) is
  refused with the same message.
- **A login or first-run screen is "blocked", never "finished".** The host
  reads an idle (or unknown) Claude pane's screen and recognises Claude's
  login screens (login method, "Paste code here"), first-run screens (text
  style, API key found, security notes), the trust prompt and the question a
  fresh Claude opens its first session with, "Make auto mode your default
  permission mode?". The last two are answered from the app like any dialog;
  comebye never answers the auto-mode one itself. The agent is
  reported `blocked`, with `setup` (`sign_in`, `first_run`, `trust`,
  `auto_mode`) and a note the card shows ("blocked: not signed in: Claude shows its login method
  screen"). A blocked agent's turn never ends, so the ledger sends no
  "finished" notice for it.
- **The brief is kept.** Nothing is typed into those screens: the send guard
  treats them as a dialog, even for "Send anyway". A worker's brief that could
  not be sent waits on the prompt queue (on the hub when the host keeps no
  queue of its own, as a peer without a ledger does), for as long as the
  agent shows the setup screen, and goes once the agent is signed in and idle.

The host's settings (`GET /api/hosts/HOST/settings`) carry `agent_ready` (each
installed kind: `ready`, `reason`, `message`) and `tools` (`git`, `gh`: present
or missing, reported, not enforced). The **Peers** card shows them ("Claude:
not signed in · missing gh") with the orange dot, and the host's page shows a
chip per agent and a Worker tools line.

The transcripts live in `~/.claude/projects/<project>/<session-id>.jsonl`
(or under `$CLAUDE_CONFIG_DIR`). To find the right one, install herdr's
Claude Code integration (recommended):

```sh
herdr integration install claude
```

It adds a `SessionStart` hook that reports each session's id and
transcript path to herdr, so every pane maps to its own transcript, even
when several Claude agents work in the same directory. Sessions that were
already running report on their next start, resume or `/clear`.

Without a reported session, comebye falls back to the newest transcript
in the project directory for the agent's working directory (Claude names it
after the path with every non-alphanumeric character replaced by `-`). That
is only done when exactly one unreported Claude agent runs in that
directory; otherwise the transcript is ambiguous and the app shows the raw
terminal output instead. The fallback can also pick up a Claude session in
the same directory that runs outside herdr.

Claude records the conversation as a tree (rewinds and parallel tool calls
branch it); the chat view shows records in file order, so a rewound branch
stays visible. Transcripts are parsed once and then incrementally as they
grow, so large sessions stay cheap to poll.

## Claude over the stream

comebye can run a claude agent itself, without herdr: claude's stream-json
interface (`claude -p --input-format stream-json --output-format
stream-json`), one agent per holder (`internal/holder`, the
`comebye-agents` service), driven by `internal/driver/claude`. It is plan
"Drop herdr", slice H6 (issue 166), and it is off unless a host turns it on
(see *Turning it on* below). pi agents can run the same way
([Pi over the stream](#pi-over-the-stream)); what is said of a streamed agent
here goes for them too, unless that section says otherwise.

### The pinned claude

The stream has no public schema: its flags are documented, but the messages
for permissions and interrupts are not, and there is no Go SDK (the Python
and TypeScript SDKs wrap the same stream; their source is the nearest thing
to a contract). So comebye speaks it in one package, against one claude
version, and a message it does not know is logged once and passed over,
never guessed at.

- **The pin** is `Version` in `internal/driver/claude/version.go`, with the
  SHA-256 of each platform's build from that release's manifest. A streamed
  agent runs comebye's own copy, by full path, with its updater off
  (`DISABLE_AUTOUPDATER=1`): `~/.local/share/comebye/claude/<version>/claude`
  (`$COMEBYE_CLAUDE_DIR`), or in the sandbox image
  `/usr/local/lib/comebye/claude/<version>/claude`. comebye's `claude` word
  (outside the CLI's commands, like its `holder` word) looks after it:

  ```
  ~/.local/bin/comebye claude install   # download it; refuse a wrong checksum
  ~/.local/bin/comebye claude version   # the pin, recorded or not, the copy
  ~/.local/bin/comebye claude path      # where it is
  ```

  Worker VMs install it at bootstrap (when claude is one of
  their agents), the sandbox image carries it. herdr's agents keep the
  claude they have (`~/.local/bin/claude`, which updates itself).
- **The recording.** `internal/driver/claude/recorded/<version>/` holds what
  the pinned version wrote and was sent in each scenario, with the machine's
  paths and the account's connectors, plugins and other usage scopes taken
  out. The live conformance test writes it.
- **The fake claude** (`tools/smoke/fakeclaude`, or comebye's `claude fake`)
  replays those messages, so CI runs the H3 conformance suite
  (`internal/driver/drivertest`) and the scenarios on what the pinned
  version really says, with no sign-in. Words in a prompt choose what a turn
  does: `[[permission]] CMD`, `[[question]]`, `[[long]]` (works until
  interrupted), `[[background]]` (a task that wakes it), `[[say]] TEXT`,
  `/compact`; anything else is echoed. `[[questions]]` (two at once), `[[plan]]`
  and `[[two]]` (two requests at once) are not in the recording: they are
  written in the shapes the pinned version was seen to send.

### Changing the pin

A new claude version is a change of its own, tested before anything uses it:

1. Set `Version` and the checksums (from
   `https://downloads.claude.ai/claude-code-releases/<version>/manifest.json`),
   and `CLAUDE_VERSION` with its two checksums in
   `tools/worker/openshell/Dockerfile`.
2. Run the live conformance test against it, signed in to the subscription:
   `COMEBYE_CLAUDE_LIVE=1 COMEBYE_CLAUDE_RECORD=1 go test ./internal/driver/claude -run TestPinnedClaude -v`.
   It installs the new version (checking its checksum), then drives it
   through start, prompt, echo, a permission allowed and one denied, a
   question, an interrupt, a resume after its holder was stopped, `/compact`,
   a background task that wakes it, and the plan's limits, and records the
   stream.
3. Read the recording's diff: a new message type fails
   `TestRecordedMessagesAreKnown` until `protocol.go` knows it.

Until step 2 has run, `TestPinIsRecorded` fails, and a comebye built with
that pin refuses to start a streamed agent (`claude_pin_untested`). Remove the
earlier version's recording: a build reads only its own pin's.

On a host that upgrades to a comebye with a new pin:

- With `claude_stream` on, comebye installs the new copy when it starts, in the
  background. Until it is there, a new streamed agent is refused
  (`claude_not_installed`). If the download failed, run
  comebye's `claude install` (above), or apply the setting again. With the setting off,
  nothing is downloaded.
- A streamed agent that already exists moves to the new copy the next time
  its claude is started again anyway (next section). Nothing is stopped or
  restarted to move it. With the setting off nothing downloads the new copy, so
  its agents stay on theirs until something does (comebye's `claude install`,
  above).
  Earlier copies are not deleted.

### Moving an agent to the pin

An agent's command names one of comebye's copies by its full path. When the
holder starts that command again (after a reboot or a holder that was lost or
stopped, and at a hand-back from `comebye attach`), and the path is one of
comebye's copies (`<dir>/<version>/claude`) of another version than the pin, it
starts the pinned copy instead, on the same session, with the rest of the
command as it was (model, mode, arguments). An agent that is mid-turn, or idle
with its claude running, is left alone, through an upgrade of comebye too. Any
other command is left as it is.

- **Only a whole copy.** The pinned copy must be there with the pin's SHA-256.
  Else the agent comes back on the copy it had, and the next come-back looks
  again. Nothing waits for a download. When the old copy is gone and the pinned
  one is there, the pinned one is used.
- **It has to resume.** claude says nothing until it is sent something, so the
  holder asks it one thing (an interrupt, which does nothing between turns) and
  takes nothing for the agent until it answers. A claude that cannot read the
  session quits before that. When the new copy quits by itself first, or has
  not answered in two minutes, the holder starts the old copy on the same
  session. No message has reached the new one, so none is lost or sent twice.
  A claude that was killed (a signal, or an exit status of 128 and up) is not
  this: the agent ends, as any killed claude does. A sign-in problem or a usage
  limit does not stop claude from resuming: it says so at a turn.
- **Not twice.** Where the old copy then answers, the spec records the version
  (label `claude_held_back`) and that agent is not moved to it again; a later pin
  is tried afresh. Where the old copy does not answer either, the fault was not
  the version's, and nothing is recorded.
- **What says so.** The spec names the new copy once it has answered; until then
  it names the old one, so a crash at any point leaves an agent that starts.
  `claude_version` is what the running claude reports. A move and a fall-back
  are each a line in the agent's holder log (`<id>.log` in the holders
  directory), and the start events in its journal say which copy was tried.
- **Holders from before.** A holder runs the comebye it was started with. One
  started before this came does not move its agent until it is itself started
  again.

### Turning it on

The host setting `stream` chooses where this host starts new agents:

| `stream` | new claude agents | new pi agents |
| --- | --- | --- |
| `off` (the default) | herdr | herdr |
| `claude` | the stream | herdr |
| `on` | the stream | the stream |

It lives in the host's settings like the others:

```
comebye settings set --stream claude --host HOST --login you@example.com
```

or `PUT /api/settings` with `"stream": "claude"`. The older name of the setting,
`claude_stream` (`--claude-stream on`, `"claude_stream": true`), still works: on
is `claude`, or leaves `on` as it is, and off is `off`. A host that had it on is
at `claude` after an upgrade, so its pi agents stay in herdr until you choose
`on`. Either value but `off` installs the pinned claude when it is missing (checked against the pin's
SHA-256) and installs and starts the holders' service
(`~/.config/systemd/user/comebye-agents.service`, enabled with
`systemctl --user enable --now`); `comebye settings` and
`GET /api/settings` (`claude_stream`, with the choice as `mode`) say whether the
host is ready. A
throwaway or test hub runs the holders' service in its own process instead.
The service's PATH is the one herdr's panes get on a worker VM
(`~/.local/bin`, mise's shims, the system's), so an agent finds `comebye`
and its other tools by name; a `PATH` in `~/.config/comebye/env` or in a
drop-in of the unit wins. comebye looks at the installed unit each time it
starts with the setting on (so after an upgrade) and each time the setting is
applied: one that an earlier release installed is replaced and the service
restarted, with its agents running on (a new PATH reaches the agents started,
or brought back, after that); one you changed is left as it is, and the log
says so.
Off, nothing changes: claude agents start in herdr, as before, and
streamed agents already running keep running until they are removed, or go
back to herdr at their next restart or resume.

With it on, a claude launch and a claude worker (a handoff) start in a
holder in their directory or worktree, with no herdr workspace: the same
arguments (model, the worker's `--allowedTools`), hooks, mods and settings
as a herdr agent, never `--bare`. The status line, a terminal thing, is
left out. A new claude coordinator starts there too. Chat helpers still
start in herdr: a helper's token is bound to a pane. Kinds other than claude
and pi are not affected.

A streamed agent is in the same list and chat as the others, under an id
of its own (`held-…`, its `$COMEBYE_AGENT_ID`, so its comebye CLI
reports, prompts and is guarded as any agent's), with its true status:
working from the prompt it takes to its turn's result, blocked while a
permission or question waits, idle otherwise. It can be handed work,
prompted, interrupted (Esc or Ctrl+C in the app, `POST /api/agents/{target}/keys`), have a
permission or question answered in the app, and be removed (its holder
stops; its worktree is handled as a worker's). A background task it
started keeps it in the list's *background* until it ends and wakes it.
It is parked, resumed and restarted as any other
([below](#parking-and-restarting-a-streamed-agent)).

#### The permission mode it starts in

The one an interactive claude of the same user would start in, in the same
directory. On its own `claude -p`, which a streamed agent is, would start in
manual mode and ask about nearly every command where claude on a terminal
starts in auto.

| What the host's claude settings say | An interactive claude | A streamed agent |
|---|---|---|
| no `permissions.defaultMode` anywhere | auto (claude's built-in mode) | auto: comebye passes `--permission-mode auto` |
| a `defaultMode` (yours, the project's, the main checkout's `settings.local.json`, managed) | that mode | that mode: comebye passes nothing |
| `auto` in a project's own settings | not taken from there: as if it were not set | the same |
| `disableAutoMode`, or the organization or the model has no auto mode | manual | manual (claude refuses auto itself) |
| a settings file claude cannot read, or the organization's settings did not come | asks about it, or goes on without | manual or what the rest says: comebye passes nothing, and the log says why |

So comebye never turns on a mode you did not have: it passes auto only where
claude says that nothing sets a mode, and no other mode ever. It reads no
settings file itself; it asks the pinned claude for its settings in the
agent's directory (`get_settings` on the stream: no turn, hooks or MCP
servers) at each start. To have streamed agents ask, set
`"permissions": {"defaultMode": "default"}` in `~/.claude/settings.json`,
which holds for your own sessions too. An agent keeps the mode it was started
with when its holder comes back, and in a terminal (`comebye attach`).

The built-in mode is the pinned version's: check the table again when the pin
changes (`tools/livecheck/realherdr.sh check --start`). A claude older than
2.1.283 on the host may still start its own sessions in manual.

#### What a streamed claude asks

A permission, a question (`AskUserQuestion`, one or several at once) and a
plan's approval reach comebye as data, each with the id claude gave it. Several
can wait at once: a background subagent asks beside its agent.

- **Where you see it.** Each request has a to-do item of its own as soon as the
  hub sees it, whether or not you have the agent open, and the agent's chat
  shows the oldest one ("1 more after this"). Both show what is asked in full:
  the command, the file and what goes in it, every question with its options,
  the plan. An item keeps the first 32 KB of a long one and says so.
- **What you can answer.** A permission: yes, no (with a note on what to do
  instead), or, when claude offers it, a standing yes whose button says exactly
  what it allows and where that is kept. comebye offers claude's rules for that
  request, accepting edits for the session, or the folder, and never another
  permission mode. A question: one option, several where the question takes
  several, or your own words. A plan: yes, yes and accept edits for the
  session, or no with what to change.
- **Who.** You alone, as for any dialog. A coordinator's answer is refused
  (`403 request_user_only`), and agents see only that an item exists.
- **To that request or to none.** The answer names the request's id. One that
  was answered already (`409 already_answered`) or that claude gave up, as
  after an interrupt (`409 request_gone`), is refused, and is never given to
  the request that waits now.
- **A restart loses none.** The request is in the holder's journal and, since
  a journal rolls over, in `<id>.asks` beside it. An item the hub dropped while
  it could not see the agent opens again when the request is seen again; one
  you dropped stays dropped (the chat still shows it).

A streamed claude cannot ask whether you trust a folder, so comebye asks in its
place: a launch into a folder Claude's config does not trust (nor a parent of
it, nor the repository it is a worktree of) is refused with
`409 folder_not_trusted`; the app shows the question and, on your yes, sends the
launch again with `"trust": true`, which records the repository as trusted.
So each repository is asked about once per host. A worker's worktree is recorded
as above, with no question.

**A message is sent once.** A message to a streamed agent counts as sent
when claude takes it, not when its text turns up in a transcript. comebye
writes each with an id of its own (a UUID) and runs claude with
`--replay-user-messages`, so claude echoes the id when it takes the message:
at once when it is idle, at its next step while it works (until then the
message waits in claude's own queue). The agent's host keeps every message
it accepted in `messages.json` in its state directory, with its text, until
the echo, and hands over what is still there once a second and after a
restart. Before it writes a message it looks whether the agent has it: in
the holder's record of the stream (written, waiting, echoed), and, when
claude itself ended since, in claude's session file. So a message arrives
once whether comebye, the holder or claude restarts before the write, after
it or after the echo. One that claude's queue lost with the process is sent
to the claude that comes back; one whose agent is gone for a minute is
dropped. This goes for every sender: the app, `comebye prompt`, notices,
the prompt queue, a worker's brief. A sender that may ask twice passes the
id itself (`id` in `POST /api/agents/{target}/prompt`): the CLI and the app
do, and send a message again under its id when the answer was lost. There
is no input box, so nothing waits for the user to stop typing, and a notice
carries no `[notice …]` tag. A permission or question still refuses a
message (`409 dialog_open`). Agents in herdr are sent to as before.

#### Taking over from a terminal

In a terminal of your own, on any machine you use:

```
comebye attach fix-login          # wait for its turn to end, then take over
comebye attach fix-login --now    # interrupt the turn instead
comebye watch fix-login           # look on, read-only
comebye attach                    # no name: pick from the agents that can be taken over
```

The agent need not run on this machine. When it runs on another host, `attach`
and `watch` run the system's `ssh -t` to that host and the same command there,
on your terminal, so waiting for the turn, the background-task question,
`--now`, `--yes`, Ctrl+C, window resizes and the exit status all work as on the
host itself. You type no ssh command, config path or host name. Which ssh:
when the worker tool has a private config for that host
(`~/.local/state/comebye-worker/HOST/ssh_config`, moved by `XDG_STATE_HOME` or
`state_dir` in its config), `ssh -F` that file, with the host key checking it
pins; otherwise plain `ssh HOST`, so your own `~/.ssh/config` applies. Neither
gets an option that weakens host key checking. The other side runs
`.local/bin/comebye` by its path (a command given to ssh runs without a login
shell, and `~/.local/bin` is then often not on its `PATH`), with the agent's
id, and `--here`, so that it never goes on to another host by itself. The
host must be a peer the hub lists, and the id a held agent's; the agent's name
or project never reaches a command line. An agent is refused here, before any
ssh starts, and the other side refuses it again. When ssh cannot get there it
says what it tried and what to check. Without a name, at a terminal,
`attach` and `watch` list the streamed agents (name, host, status, project) and
ask for a number; not at a terminal a name is required.

By hand, the same is `ssh -t HOST .local/bin/comebye attach fix-login`.

`attach` opens claude's normal interface, the copy of claude the agent comes
back on, with the agent's own environment, on the same session: you see the conversation so far
and go on in it. Quit claude (`/exit`, or Ctrl+C twice) and the agent is
comebye's again, on the conversation as you left it. It is a switch, never two
at once: the holder's claude stops, the terminal's runs, and back.

- **While you have it** the app shows *you took over* on the agent. Messages to it, from you, agents or the hub, are
  held and sent once you hand it back, each once. The app's Esc and answers are
  refused (`409 taken_over`): the keyboard is yours. The agent counts as
  working, so nothing parks or removes it by itself, and it is never marked
  quiet. It keeps the host up for up to a day.
- **Background tasks do not survive it.** A shell command or subagent running
  in the background belongs to the claude process that started it, and ends
  with it (found with claude 2.1.352: a `sleep` was gone within a second, and the
  next claude is told that the task stopped). So `attach` lists what is running
  and asks first; a no leaves the agent as it was. The same holds the other way: what
  you start in the background in the terminal ends when you quit.
- **If the terminal dies** (the window closed, ssh dropped, `attach` killed),
  the holder ends what is left of its claude and takes the agent back by itself.
  When the network goes silently, that is when sshd notices, which its
  `ClientAliveInterval` decides; until then the agent waits for you. A holder or
  host that restarts meanwhile leaves the agent with a terminal that still has it.
- **`/clear` and `/resume`** in the terminal move the agent to another session.
  claude says so through a `SessionStart` hook that `attach` gives it, and the
  agent goes on there when you quit.
- **One terminal at a time.** A second `attach` is refused. `watch` can run
  in as many as you like, also while another terminal has the agent.
- **Yours alone.** An agent is refused: the CLI looks at the agents it was
  started from, and the holder looks at the process that asks. Agents send a
  message (`comebye prompt`) and read (`comebye read`).

Agents in herdr have no need of it: open their pane in herdr.

Who has the agent is a file lock (`<id>.term` beside the journal) that the
terminal's comebye holds from before it asks until it is done. The kernel lets
it go however that process ends, so there is no lease to renew or to forget.

#### Parking and restarting a streamed agent

Park, resume and restart, in the app and with `comebye park`, `resume` and
`restart`, do for a streamed agent what they do for one in herdr. comebye stops
the process and resumes the session (`--resume`) instead of typing `/exit` and
watching a screen.

- **Its id stays.** Parking ends claude and its holder and keeps the agent's
  files, so a resume brings it back under the same `held-…` id, and a restart
  keeps it too. Nothing starts a parked agent again but a resume: not the
  holders' service, nor a reboot. The claude it comes back on is the pinned one
  ([Moving an agent to the pin](#moving-an-agent-to-the-pin)).
- **By itself.** The idle ladder ([lifecycle](lifecycle.md#the-ladder)) parks and
  shelves a streamed agent as any other, with the same guards: never one that
  works, has a background task, waits on you, or has a message queued or not
  taken yet; nor one you took over in a terminal, or that was cut off (below).
- **A restart waits.** One asked for while the agent is in a turn, has a
  background task running or a loop or wakeup scheduled stops nothing: it waits
  for that to end, through a restart of comebye too. The list says *Restarts
  after …*. Opening *Restart…* again (or `--cancel`) calls it off, or forces it
  (*Restart now*, `--force`), and says what that cuts off. An agent in herdr that
  is working is refused, as before.

**Between herdr and the stream.** An agent comes back where its host's
`stream` setting says for its kind at that moment. On, restarting or resuming one that
was in herdr makes it streamed; off, a streamed one goes back to herdr. This is
the way in for agents that already run, and the way back: turn the setting off
and restart them. The session is the same, and the agent is told. This goes for
coordinators too, each only when you restart or resume it (a bulk restart leaves
them out). Chat helpers stay in herdr: their token is bound to a pane.

- **Never two processes on one session.** The new side starts only once the old
  one has ended. If it does not start, the agent goes back to where it was, and
  the answer says so. What can be known to fail (claude not installed, signed
  out, no session) is refused before anything stops. A move that a restart of
  comebye cuts short is finished when comebye is back, on the side it was going
  to, even when the setting was changed meanwhile: a restart takes the agent to
  where the setting now says.
- **Messages wait for it.** One sent while the agent is on its way, to its id or
  its name, is accepted (`sending`) and arrives once, where the agent runs next;
  or where it came back, when the move did not work. One to the old id follows it
  for a minute after the move. One to an agent that is parked is refused.
- **A new id.** A streamed agent's id is never a pane's, so a move changes it.
  The hub moves what it keeps for the agent to the new id: its handoff and the
  handoffs and plans that report to it, marks and keeps, queued messages, the
  to-dos it asked, proposed or waits for, its Pages (it may still delete them),
  its role, its pinned document, its summaries and a coordinator's past and due
  fresh starts. Each move is followed once
  (`agent-moves.json`), as a pane's id can be another agent's next. A link to
  the old id does not lead to the new one, and an approval you gave for a
  guarded message is asked again.

**Another model, and a fresh start.** `comebye model`, *Switch model…* and a coordinator's
[fresh start](coordinator-reset.md#over-the-stream) work on a streamed agent
while it is idle, and are refused (`409 agent_busy`) while it works.

- **The model** is changed on the session, without a restart. claude answers
  with the model it runs on, and that is what the app and the CLI show; one it
  does not know is refused (`400 unknown_model`) and the agent keeps its own. The
  new model goes into the arguments the agent is started with, so it holds
  through a restart, a park and resume, and a move to herdr and back. A `/model`
  sent as a message lasts only until the next restart.
- **`/clear`** sent as a message works too: the agent goes on in the new session.

**Cut off in the middle of a turn.** An agent whose holder died (killed, or the
machine went down) or whose claude sign-in expired during a turn is not done: it
is *blocked*, with the reason, its handoff stays running, and what it had said so
far is not taken for its report. It is told once what happened, when its claude
runs again, and goes on; after an expired sign-in only once claude is signed in
again. After a lost holder that is usually within seconds. An agent that was
between turns lost nothing and is not told.

The same holds for an agent whose claude ended by itself (a crash, a
`kill`) during a turn, but nothing starts that one again: restart it (from
the app, or `comebye restart NAME`), and it is told what happened and goes
on. It does not hold the host up meanwhile. One whose claude ended between
turns is done, as is one that was stopped or removed.

**Refused.** comebye refuses to start a streamed agent, with a message
saying why, when the pin has no recording (`claude_pin_untested`), the
pinned claude is not installed (`claude_not_installed`), the holders'
service is not running (`holders_not_running`), claude is signed out
(`claude_signed_out`), or claude reports an API key on a host that runs
on the subscription (`claude_api_key`; a key that appears only at the
session's start stops the agent at once).

**The host stays up.** A host running a streamed agent never stops as idle
under it: while it works, or has a background task running, it holds the
host (an idle hold, `stream-<id>`, renewed every minute); while it waits on
the user (a permission, a question), for up to a day from when it began to
wait; idle, done or gone, the hold is cleared. The VM's idle check
(`idle-check.sh`) and `comebye idle` honour these holds as they do every
other.

**Plan limits** come from the stream's rate-limit events (its five-hour
and seven-day windows), recorded under the account `claude auth status`
names, as the status line records a herdr agent's.

**Live check.** `tools/livecheck/realherdr.sh check --stream` drives a
real, signed-in claude (with a copy of the access token only, never the renewal
token: [test tiers](test-tiers.md#throwaway-hubs-never-reach-the-real-one)) on a throwaway hub with the setting on: a herdr
agent with it off, a handoff from brief to report, a prompt, a background
task that wakes it, a command the hub's send guard refuses, an interrupt,
a launch into a repository new to the host, a two-part question answered by its
id, the idle holds (`idle-check.sh`, dry), the refusals and the removal.
`check --stream long-start` and, an hour later, `long-end` keep one
session for over an hour and compact it. `check --stream restarts` sends
one agent 50 numbered messages while the throwaway hub is killed and
started again at random, ends claude with a message in its queue, and
counts each number in claude's own transcript. `check --takeover` takes an
agent over on a pty: it attaches, types, hands back, drops and kills the
terminal, and counts the messages sent meanwhile. `check --start` compares
the mode the pinned claude starts in on a pty with the streamed agent's, with
no mode set and with manual set, and has the agent run `comebye` by its name.
`check --park` drives the web app in a browser: it moves an agent to the stream
and back, parks, resumes and restarts a streamed one, answers a permission and a
question, restarts during a long command, kills a holder in the middle of a
turn, and kills a handed-off agent's claude in one; it switches a model, then
answers a permission and a question; and it takes a coordinator to the stream,
gives it a fresh start and takes it back.

## Pi over the stream

With the host setting `stream` at `on` ([Turning it on](#turning-it-on)), new pi
agents run in a holder too, over pi's RPC mode (`pi --mode rpc`), driven by
`internal/driver/pi`. They are in the same list and chat, under a `held-…` id, and
are handed work, prompted, interrupted, answered, parked, resumed, restarted,
taken over and moved between herdr and the stream as a streamed claude is. What
is different:

**Which pi.** comebye has no pi of its own: it runs the one the host's herdr
agents run, found on the same PATH. It supports pi 1, from 1.5.0; 1.5.0 and 1.10.0
were run against a real model. It asks `pi --version` before a start, and refuses
one that is older or of another major version, naming both (`comebye settings`
says it too). A newer 1.x runs. comebye never installs or upgrades pi.

**A message while it works** goes into pi's own follow-up queue, and pi takes it
when the turn ends. The app shows it as *sending* until pi took it. pi sets no
limit to that queue; comebye leaves at most 20 messages in it and keeps the rest
itself, in order, until there is room. While pi compacts its context, messages
wait in comebye.

**An interrupt** (Esc) takes the queue back first, then aborts the turn and
cancels what an extension asks. Messages that waited are not lost: they go in
again, in order, as the next turn.

pi runs a message twice that it is given twice, so comebye keeps what it knows of
an agent's messages beside its journal (`<id>.msgs` in the holders directory): a
journal that rolled over while a message waited neither loses it nor repeats it.

**pi's own commands** (`/model`, `/compact` and the like) belong to its terminal,
and pi over RPC would take them for words to the model, so comebye refuses them
with the way to do it: *Switch model…* for the model and the thinking level, a
take-over for the rest. An extension's commands, skills and prompt templates work.

**What extensions ask.** A yes or no, a choice, a line or a longer text
(`ctx.ui.confirm`, `select`, `input`, `editor`) blocks the agent, shows in the chat
and in To do, and is answered there by its id. One with a time limit goes away when
pi stops waiting. One that the extension gives up by itself stays until you answer
or cancel it, as pi does not say so; the answer then goes nowhere. A notification is a line in the log of the agent's output.

**An extension's own screen** (`ctx.ui.custom`) cannot be drawn over RPC: pi
answers the extension at once with nothing. comebye's extension for its pi agents
(`internal/driver/pi/comebye.ts`) makes a question of it, so the agent does not
pass over it in silence: take the agent over (`comebye attach --now NAME`) and ask
for the screen again there, or let it go on without. An extension that looks for a
terminal first (`ctx.hasUI`, `ctx.mode`) may take a way of its own. Widgets,
footers, headers and key bindings do not show. Before you turn pi on for a host,
look for `ui.custom` in the extensions it has.

**A project's own pi settings and extensions** (`.pi/`, `.agents/skills`) load
only in a project you trusted. In a terminal pi asks; over RPC it passes over them
without a word, so comebye warns when it starts an agent in such a folder. To use
them, take the agent over, run `/trust` and leave.

**Cut off.** A pi that is killed may leave the command it ran running: the note the
agent gets when it is back says so. A session file that is gone is not replaced by
an empty session: a restart is refused (`session_gone`), and a pi that its holder
brings back by itself does not start, and says why.

**Taking over** opens pi's own interface on the session. Leave with `/quit` or
Ctrl+D. After `/new` or `/resume` there, the agent comes back on the session you
left it on.

**herdr's pi extension** does nothing over RPC; the state, the session, the model
and the tokens come from the stream and the session file. Plan limits are not
known for pi, in herdr or over the stream.

**Testing.** `internal/driver/pi/fake.go` is a made-up pi (built by
`tools/smoke/fakepi`), and `internal/driver/pi/recorded` holds what real ones sent, which
the conformance tests replay against the same parser. To record a new version, with
that pi and a model of yours (names of models, folders and ids are replaced as
they are written; read the files before you commit them):

```
PI_LIVE_BIN=/path/to/pi PI_LIVE_MODEL=PROVIDER/ID PI_LIVE_RECORD=recorded/VERSION \
  go test ./internal/driver/pi -run TestLive -v
```

`tools/livecheck/realherdr.sh check --pi` drives the host's real pi, on its configured
model, through a throwaway hub: a handoff from brief to report, its queue, an
abort, an extension's questions, a model switch, a park and resume, a pi killed in
a turn, a take-over, and a move to herdr and back.

## Do not use tmux

Agents run inside herdr panes. Nesting `tmux` there breaks key handling
and screen capture, leaves orphaned sessions and can touch the wrong pane,
so the playbook and every handoff brief tell agents not to use it. To run
or test an interactive program, drive it from a script over a pty (Python's
`pty` module, or `script`). For the Comebye web UI, use the fake herdr in
`tools/devserver` with `tools/uitest`.

## Limitations

- Each comebye talks to one local herdr; other machines need their own
  comebye plus a hub (see [Multiple hosts](setup.md#multiple-hosts)). A hub
  does not chain: a peer's own peers are not shown.
- The chat view understands Pi and Claude Code session transcripts; other
  agents (and Claude agents whose transcript cannot be identified) show raw
  terminal output.
- No live terminal: output is a periodically refreshed snapshot of the pane,
  not a streamed terminal.
- Key input is limited to the whitelist; there is no free-form typing into
  dialogs.
- A worker counts as finished once comebye has seen it working and then
  idle; a worker that finishes while the hub is down stays `running` until
  it works again. Squash-merged branches look unmerged, so their worktrees
  are kept (remove them yourself).
- Designed for phone browsers; desktop browsers work but are not the focus.

## Choosing a model

The launch sheet (agent, worker and coordinator) shows a **Model** picker
under the agent kind for the kinds that take one: pi, claude, codex, gemini,
opencode and goose. Tap it for a searchable list grouped by provider, with the
host's default marked; **Default** (the first row) passes no flag, so the
agent uses its own configured model. pi also gets a **Thinking** level
(`--thinking`). A name that is not listed can be typed for the kinds whose
list is a starting point (everything but pi, whose list is exact). The last
choice per kind is remembered on the device.

Where each host's list comes from (`GET /api/models?kind=K`, cached five
minutes; `comebye models` prints it):

| Kind | Flag | List | Default |
| --- | --- | --- | --- |
| pi | `--model provider/id`, `--thinking L` | `pi --list-models` (models.json and the built-ins, the models you are signed in for); `~/.pi/agent/models.json` when pi cannot be run | `~/.pi/agent/settings.json` |
| claude | `--model` | curated: aliases (`fable`, `opus`, `sonnet`, `haiku`) and full ids; claude cannot list models | `model` in `~/.claude/settings.json` |
| codex | `-m` | codex's own `~/.codex/models_cache.json`, when it has one | `model` in `~/.codex/config.toml` |
| gemini | `-m` | curated | none known |
| opencode | `-m provider/model` | `opencode models` | none known |
| goose | `--model` (on `goose session`; the provider stays goose's configured one) | none: goose cannot list a provider's models, so only the configured model is offered and any name may be typed | `GOOSE_MODEL` in `~/.config/goose/config.yaml` |

The model is passed as arguments to `agent.start`, before the Coordinator
or worker arguments (claude's `--allowedTools` would otherwise swallow it).
The server refuses a kind that takes no model (`model_unsupported`), a name
that is not model-shaped (`bad_model`), a model pi does not have on that
host (`unknown_model`), and a thinking level for anything but pi
(`thinking_unsupported`, `bad_thinking`), before it creates a workspace or
worktree. A handoff that is refused is recorded as `failed` with the model it
asked for.

**Switching a running agent.** An agent's menu (⋮ in its view) has
**Switch model…**, the same searchable list without the Default row (a
running agent cannot go back to "no flag"), and for pi the thinking level.
It is offered for claude and pi only: both were checked to take a slash
command (`/model <name>`; pi also `/thinking <level>`). The agent must be
idle with no dialog open, and a pi model must be one pi lists on that host,
since pi opens its selector for a name it does not know. The switch is not
read back from the agent; the new model shows on the worker's ledger entry.

## goose

[goose](https://github.com/block/goose) is an agent kind like the others
(launch, `handoff --kind goose`, `--model`, park, resume, restart), with one
difference underneath: herdr neither starts goose nor recognises it in a
pane (herdr 0.9.5's `agent.start` has no goose kind), so comebye does both.
Written against goose 1.61.

- **Starting.** comebye types `goose session -n <agent>-<time>
  [--model M]` into the pane's shell (the session name keeps a later agent
  of the same name off an old session), claims the pane with herdr's
  `pane.report_agent` (source `comebye`, agent `goose`) and names it. The
  brief is then sent like any first prompt.
- **State.** Every comebye host reads each goose pane's screen about once a
  second and reports what it sees: the input box under the context meter
  (`╌╌╌ 1% 1k/128k` / `> …`) is idle, goose's `◆` select list is
  blocked, anything else is working. A prompt comebye sends counts as
  working for three seconds before the screen can say otherwise, and a
  working goose needs two idle reads in a row to turn idle. A goose
  someone started by hand in a herdr pane (`goose session …`) is picked up
  within about five seconds.
- **Prompts and dialogs.** herdr refuses `agent.prompt` and
  `agent.send_keys` for an agent it did not start, so comebye types into
  the pane (`pane.send_text`, `pane.send_keys`); multi-line text arrives as
  one message. goose's tool approval (`GOOSE_MODE` approve) shows as a
  dialog with Allow, Always Allow, Deny and Cancel. A yes/no question
  (goose's first-run "share anonymous usage data?") is shown but answered
  with the key pad. The input guard reads goose's box, so a prompt never
  lands in half-typed text.
- **Sessions.** goose keeps sessions in SQLite; comebye finds an agent's
  session from its command line and `goose session list`, and mirrors it
  as a Pi-format file under `<state dir>/goose-sessions`
  (`COMEBYE_GOOSE_MIRROR_DIR`) from `goose session export`, as it does for
  OpenCode. The chat view, `comebye read`, the archive and usage read
  that file; the context chip takes the window from goose's own meter.
  Park and resume keep the session (`goose session -r --session-id ID`);
  restart ends goose with Ctrl+D at its empty box.
- **Setup.** goose needs a working provider (`goose configure`). On a
  fresh install goose first asks whether to share usage data; answer it once
  in the app or run `goose` by hand (or set `GOOSE_TELEMETRY_ENABLED`).
  Chat about a Page is off for goose: it has no read-only mode.

## Scratch space (`/tmp`)

On many Linux hosts `/tmp` is a tmpfs, that is RAM. Agents fill it: Claude
Code keeps a scratchpad per session in `/tmp/claude-<uid>/<project>/<session>/`,
tests leave `tmp.*` / `hl.*` directories (screenshots, browser profiles,
dev-server state can be gigabytes), and a dev server started by a worker can
outlive its worktree. A full `/tmp` gets the desktop session killed by the OOM
killer, so Comebye cleans up after sessions:

- **On removal.** When a removal takes the worktree away, the session's
  scratchpad project goes too, and processes of yours still running in the
  worktree or the scratchpad (by working directory, or a path on their
  command line, such as a browser's `--user-data-dir`) are stopped, first
  with SIGTERM, then SIGKILL. Shells, `herdr`, `comebye`, `claude`, `pi` and
  `sshd` are never stopped. The removal result carries a `scratch` report. A
  worktree that stays (dirty, unmerged, in use) keeps its scratchpad.
- **Periodically** (`-scratch-prune-every`, hourly) and on demand
  (`comebye scratch`): scratchpad projects whose worktree no longer exists
  and that nothing touched for 6 hours, and your `tmp.*` / `hl.*` directories
  untouched for `-tmp-max-age` (48 hours). A directory a shell or an agent
  sits in is kept. If Comebye cannot list the live agents and worktrees,
  nothing is pruned.
- **Safety.** Only paths owned by the user running Comebye, never a symlink,
  never anything under a live agent's working directory or an existing
  worktree. Every removal is logged with its size (`scratch: …`);
  `comebye scratch --dry-run` shows what a prune would do.
- **Status** shows each host's `/tmp` usage and turns red from 80 % full.
  In a pod, `/tmp` is usually an emptyDir with a `sizeLimit`, and the
  filesystem behind it is the node's disk. Set `-tmp-limit`
  (`COMEBYE_TMP_LIMIT`) to the same value as the `sizeLimit`. Status then
  measures the bytes in `/tmp` against that limit. If the node's disk is
  past 80 % while `/tmp` is not, the card says "The disk under this host is
  N % full" and does not suggest `comebye scratch`, because scratch files
  are not what fills that disk.

What is not done: agents' `TMPDIR` is not redirected to disk. herdr's
`agent.start` takes no environment, so Comebye cannot set it per worker; to do
it for all of them, set `TMPDIR` in the environment herdr is started from.

## Linking to a to-do item

`/#/todo/<id>` opens that one item, on a desktop and on a phone, on a cold load and from inside the app. The route waits
for the list to load. A done or dropped item opens read only with a note; an unknown id shows a notice card; an item with a
Page opens the split view and a decision set opens its set card. Expanding an item by hand does not change the URL;
closing an item a link opened takes the hash back to `#/todo`. On a phone the bare `#/todo` scrolls the To do card into view.
