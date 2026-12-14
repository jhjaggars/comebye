# The steward

The steward keeps work from stalling. It looks for PRs nobody is landing, plans
with an approved slice and no worker, standing loops that stopped, prompts stuck
in the queue, failed handoffs, to-dos the user answered that nobody acted on,
maintainer comments with no reply, and hosts that are down for no good reason.
It tells the coordinator, and only the coordinator: it never files a to-do
itself. What only the user can decide goes to the coordinator marked as such,
and the coordinator handles it or turns it into a real decision for the user.

It is a script with rules, not a model. `pass.py` gathers, applies the rules in
its config, and with `--post` acts on what it found. Until #144 an agent ran it
every hour: a model read its output and a 29 KB notes file, and decided what to
send. That agent only deduplicated and applied standing rules, and a sent record
and a config do that more reliably. The coordinator is a model already, and it
checked every steward message before acting on it.

## What a pass does

```
comebye steward pass --config STEWARD.json                    # print the findings
comebye steward pass --config STEWARD.json --post --dry-run   # print what it would send
comebye steward pass --config STEWARD.json --post             # send it
comebye steward pass --config STEWARD.json --baseline         # once, at the start: record all current findings as sent
```

`comebye steward pass` runs the copy of `pass.py` built into the binary. From a
checkout, `comebye api run tools/steward/pass.py ...` runs the checkout's copy.

Each finding is tagged:

- **user**: a PR that is open with red CI, or with no worker on it. Only the
  user can decide what happens to it, but the steward does not ask them: a
  bare fact in a to-do reads as information, not a decision. `--post` puts it
  in the coordinator's message under **Needs a decision (yours to ask the
  user)**, with the PR's link, its CI and its author. The coordinator handles
  it, or asks the user one question with the options.
- **coord**: everything the coordinator can act on: start the next slice, close
  a finished issue, nudge or relay, retry a handoff.

- **info**: printed, never sent (a host without a probe, such as a laptop that
  sleeps).

`--post` sends all new findings of both kinds in **one** message, queued for
the config's `coordinator` (`comebye prompt NAME - --queue`), so the hub's
typing guard holds and nothing interrupts the user's typing. It files no
to-dos.

A finding is skipped when it is under `min_age_hours` old, when a to-do
already covers it, or when it names an id in `never_flag`. A to-do covers a
finding when it is open, or closed less than a week ago, and names the
finding's ref or URL. A finding for the user that a to-do covers is also
recorded as handled in the sent record. So once that to-do is more than a week
closed, the finding is not sent again.

**The sent record** (`sent`, `steward-sent.json` next to the config by default)
keeps each finding's key, when it was first seen and sent, how it was sent (the
queued prompt's id; a to-do's id for one filed before the steward stopped
filing them), and its reminders. A finding goes out once.
If it is still there `remind_after_hours` later, it goes out once more as a
reminder (`max_reminders`). After that it is not sent again. A finding that has
been gone for `forget_after_hours` is forgotten, and if it comes back it is new.
`--baseline` records every finding there is now as sent and already reminded,
and sends nothing. Run it once when the steward starts, or when it takes over
from one that already judged the backlog, so the first pass does not send it
all. A finding's key changes when the news changes: a plan's key names its next
slice, and a comment watch's key names the comment. So when a slice lands and
the next one waits, or a maintainer writes again, that is sent as new.

The message is plain and standalone, with full URLs:

```
Steward check, 2026-11-28 15:13 UTC. This is a rule-based check (tools/steward/pass.py), not a model: check each item before you act on it. Each item is sent once, with one reminder later if it is still true.

Needs a decision (yours to ask the user):

1. PR OWNER/REPO#150 "Faster pass" is open with red CI (3h old)
   by someone, opened 11-28 12:10Z (3h ago); CI red (test); ready; review none yet; worker: none
   https://github.com/OWNER/REPO/pull/150

New:

2. OWNER/REPO#143 Fewer loops: 5/8 slices ticked; the next unticked slice has no worker running
   next unticked: **6. One release loop.** ...; workers naming the issue: none; body says: ...
   https://github.com/OWNER/REPO/issues/143

Nothing needs a reply. For each item that needs a decision, handle it yourself if you can, or ask the user one question with the options. File a to-do for the user only for what they must decide.
```

## The checks

1. **prs**: the open PRs of each configured repo, with their age, CI, review, and
   whether a worker or a to-do is on them. `ignore_authors` (globs such as
   `app/renovate*`) are flagged only when red. With `flag_after_hours`, a repo's
   PRs (the user's own drafts, say) are flagged only when red or older than that.
2. **plans**: open issues with a `## Slices` checklist. It flags an issue
   whose slices are all ticked but which is still open. It also flags an
   unticked slice with no running worker naming the issue, unless the slice is
   marked "later", "not approved", "to be confirmed" or "on hold". Two waits
   come first:
   - the slice's age counts from the last report of a worker naming the
     issue, so a slice that just landed gives the next one `min_age_hours` to
     get its worker;
   - a worker that reported and is not landed yet keeps its slice in flight
     for `inflight_hours`.

   Only an *open* to-do covers a plan finding, and never a release or approval
   item. A release lists the issues it ships, which says nothing about the next
   slice having a worker. That is how #143 slice 6 was once hidden.

   An issue that is the tracking issue (`issue`) of a plan whose shepherd is
   running is skipped altogether: the shepherd hands off its slices, ticks
   them and closes the issue (#151; see `docs/lifecycle.md`, *Plans*). The
   pass lists it among the quiet checks ("owned by plan P (shepherd NAME)").
   Once the shepherd has ended, the issue is checked as before.
3. **agents**:
   - a standing loop overdue by a quarter of its interval, but never the
     caller's own loop;
   - a prompt queued over `queue_hours`, except prompts to the coordinator
     itself;
   - a failed handoff nobody retried;
   - a to-do the user answered whose waiting agent has not acted since. A review
     with a good verdict, or a follow-up answered "Looks good" or "ok"
     (`followup_done`), needs nothing and is skipped, and so is an item already
     `done` or `dropped`. Activity counts as acting when it comes from the
     agent, its handoff, or a later handoff on the same repo and branch. When the
     waiting agent is gone (no longer running, or its handoff removed or
     archived), the answer is the coordinator's to relay and close: the item is
     flagged once, as answered but not closed, only when it is still open after
     `answered_open_hours`.
4. **hosts**: a host down over `host_down_hours`. A host in `host_probes` has
   its probe run, and when the output matches `host_idle` (such as
   `\bStopped\b` for a VM the idle timer stopped) it is not flagged. A probed
   host that is not idle is a coord finding. A host without a probe is info only.
5. **watches**: `comment_watches` flags a maintainer's comment on a PR left
   without a reply for `stale_hours`. `run_watches` flags, once, the first green
   run of the named jobs on a branch.

### Gone, because the hub does them itself

| Old check | What covers it now |
|---|---|
| A running worker with no progress, or one whose agent is not seen | The hub's quiet mark, and its "Is NAME stuck?" to-do (`internal/server/quiet.go`) |
| An agent blocked at a dialog with no to-do | The hub's `hub-blocked` to-dos (`autotodo.go`) |
| A finished worker with decisions for the user and no to-do | The hub files the report's decisions as `hub-report` to-dos (`reportdecisions.go`) |
| Release items open over a day, and hosts on different versions | The release loop: auto rollout, and items that close themselves when every host has upgraded (`releases.go`, `rollout_auto.go`). The Releases tab shows the spread |
| A standing worker that may no longer be needed | The janitor's `stillneeded` stage: one "Is NAME still needed?" to-do after 7 days with no progress note or report (`stillneeded.go`, #154) |
| The pile-up count (finished + ready to remove) | The janitor's autoclean, autoremove, sweep and archive stages (`janitor.go`) |

Their old config keys (`quiet_hours`, `release_hours`, `decisions_window_hours`)
still load, with a warning, and are ignored.

## Where it runs

The server runs the pass as a stage of its **janitor**: hourly, 5 minutes after
start, as a niced child (`comebye steward pass --config FILE --post`) with a
10-minute limit. A run never overlaps the one before it. Its one-line summary
goes to the server's log (`journalctl --user -u comebye | grep steward:`).

The stage is **off** unless the server is started with `-steward FILE` (or
`COMEBYE_STEWARD=FILE` in `~/.config/comebye/env`). Set it only on the one host
that keeps the config and the sent record. That host also needs `gh`, signed in
and on the service's PATH, and whatever the `host_probes` run (such as `kubectl`).

It is not a standing loop. The hub sends a loop's passes as a prompt to an
agent's pane, and here there is no agent. The janitor already runs timed child
work niced, with a timeout, never twice at once, on every kind of host. So
there is no systemd timer and no cron, and the hub schedules nothing new.

## The config

Copy `config.example.json` next to where the sent record should live, outside
this repo, and fill it in. Real repos, ids and hosts stay in that private file.
Every key is optional except `coordinator`, which `--post` needs. `pass.py`'s
`DEFAULTS` lists every key and its default.

| Key | What it does |
|---|---|
| `coordinator` | The agent `--post` messages (a name or a host-qualified id) |
| `sent` | The sent record. A relative path is taken from the config's directory |
| `remind_after_hours`, `max_reminders` | One reminder, 24 hours after a finding was sent |
| `forget_after_hours` | When a gone finding is forgotten (72 hours) |
| `inflight_hours` | How long a plan's reported, unlanded worker keeps its slice in flight (24) |
| `never_flag` | Ids or refs never to flag: a to-do id, `OWNER/REPO#12`, a handoff id. Each matches as a whole ref, so `#14` does not match `#143` |
| `host_probes`, `host_idle` | A read-only command per host, and a regex: output that matches it is an idle stop |
| `followup_done` | The answers that close a follow-up with nothing to act on |
| `prs`, `plans`, `comment_watches`, `run_watches` | What to watch |
| `notes` | The model steward's notes. Without `--post`, keys found there count as covered. The no-model steward needs none |

## For the coordinator (the brief)

A steward message lists findings from fixed rules. For each one:

- **Check it before acting.** The rules see symptoms, not causes. When a
  finding looks wrong, fix the rule (this directory, with a test in `tests/`)
  or the config (`never_flag`, `host_idle`), not just the one case.
- **Act on what is yours:** start the next slice, close a finished issue,
  relay an answer, nudge or retry a worker.
- **Triage what needs a decision.** The steward files no to-dos. A PR under
  "Needs a decision" is one only the user can settle (land, fix, close or
  leave it). Settle it yourself when you can (a worker can fix red CI), or
  file the user one decision to-do with the options and your recommendation.
  Never pass the bare fact on.
- **Don't reply to the steward.** Nothing reads replies. A finding you settle
  leaves the next pass by itself. One you decide to leave gets one reminder.
  To stop even that, add its id to `never_flag`.

## Tests

`tests/pass_check.py` runs against a throwaway hub, with the fake `gh` in
`tests/fake_gh.py` and its fixtures, from `internal/cli/steward_e2e_test.go`
(`go test -run TestStewardPassAgainstAHub ./internal/cli/`). That test then
runs the built binary's `comebye steward pass --post` against the hub, and
checks the one queued message (with the PRs that need a decision in it), that
no to-do was filed, and the sent record. The server
stage's own tests are in `internal/server/steward_test.go`.
