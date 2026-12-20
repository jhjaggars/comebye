# The board

`GET /api/board` is a read-only view that the app draws at the top of the
Status page (on the phone, the Status screen). It is built only from records
the hub already holds: the to-do list, the ledger, the fleet's agents and the
release items. Nothing is stored, and nothing is guessed. The coordinator's
fresh-start digest carries the same lanes.

`comebye board [--json]` prints it as plain text lanes (one short line per item: title, status, age).

Who may read it: the user, and agents with the agent role (the coordinator
reads it when you ask for status); a tagged worker may not.

## Lane rules

Every item is in at most one lane, and the lane is the whole rule.

| Lane | An item is here when |
| --- | --- |
| **Needs you** (`needs_you`) | an open to-do item, other than a tagged release (below); or a ledger entry in state `running` or `landing` whose agent is, right now, blocked on a dialog (`herdr` status `blocked`), shown as type `dialog` (its `state` says which). Oldest first. An `answered` item is the coordinator's to relay, so it is not here. |
| **Running** (`running`) | a ledger entry in state `running` whose agent is not blocked on a dialog. |
| **Waiting on others** (`waiting`) | a ledger entry in state `waiting` (queued behind earlier steps, and the detail names them; else the detail says why it waits, such as a free slot or a host's sign-in), or an open release item in state `tagged` that is not dismissed (the tag is out and the hosts are upgrading; the Releases tab says what is next). |
| **Ready to land, or landing** (`landing`) | a ledger entry in state `landing` whose agent is not blocked on a dialog; or in state `finished` with no report-only purpose (`research`, `plan`, `review`, `spike`, `poc`, `eval` or `test`, declared or from the branch prefix; `docs/` is work to land) and no mark: work that is meant to merge and has not. A finished one has `report` when a report was captured. |
| **Reports to read** (`reports`) | a ledger entry in state `finished` with a report-only purpose (declared at handoff, else from the branch prefix: `research/`, `plan/`, `poc/`, `eval/`, `test/` and the rest, see the sweep in [agents](agents.md)) and no mark: its work is the report, so it is a card with its purpose (`kind`), `report` (a final report was captured) and the `pages` published for it. The app opens the report in place and links each Page. Newest first. |
| **Failed, recent** (`failed`) | a ledger entry in state `failed` (the worker never started, or was lost before it reported) whose finish time (else creation) is within 48 hours. The detail is its error; `report` says a report was captured. |
| **Landed, recent** (`landed`) | a ledger entry in state `landed`, or `ready_to_remove` after it had landed (`marked_from`), whose landing check (else finish time) is within 48 hours, so work that finished days ago and landed today is here. `report` says a report was captured. |
| **Hub did** (`hub_did`) | the hub's event log (`comebye log`) has an event from the last 24 hours. The count is all of them; the items are the newest five, as one line each (kind in `kind`). A day with none has no lane. These are notices the hub no longer types into the coordinator's pane: work that landed (CI not failed), automatic parks, removals and cleanups, sessions a scheduled sweep marked, dialogs that cleared, prompts held for typing. While the scheduled sweep is on, the lane's first line says when it last ran and what it removed, deleted and marked ("Sweep: removed 3 sessions (a, b, c); deleted 1 stale remote branch (origin/x @ 1a2b3c4); 28 need a look"), even on a day with nothing else. |

Left out on purpose, and counted in `loose`: `ready_to_remove` (marked
entries that never landed; `loose.reports` is kept for older readers and is always 0). A lane lists at most 40 items, newest first (Needs you: oldest first); `count` is the full number, and the app says "and N older not shown" when they differ. `lost` and `removed` entries, and `failed` ones older
than 48 hours, are not on the board.

**What the board cannot know.** "Waiting on others" is only what the records
say. A pull request waiting for `/lgtm`, an RFC that must come first, or an
idea parked on purpose is not a field; the coordinator says so when it gives
you status.

**A tagged release needing the user** ("press Bump hub") is a release item,
so it sits under *Waiting on others* here. The Releases tab, and the orange
dot, are the live source for what the user must do next.

## In the app

The Status page is the board (above it, only what needs repair, the scratch
space and the transcript index; in it, the hub summaries when they are on): the app has no rules of
its own about what is in progress or finished, so it and `comebye board`
always agree, and each item is shown once. The line at the top counts the
board's Running and Needs you lanes.

### Hub summaries

When the hub's [activity summaries](security.md#activity-summaries) are on,
Status also shows them. They are **hints from a model**: one line it wrote from
an agent's recent activity, which can be wrong or late. A summary never changes
an agent's state, a lane, a count or a to-do, and never sends a push; it is not
part of `GET /api/board` or `comebye board`. The app joins it to a card by the
agent's id.

- **The line on a card** is under the worker's own progress note, in muted
  text, tagged *hub summary* with its age: what the agent is doing, what it
  finished, and "looks stuck" or "looks like it is waiting on you" when the
  model thought so. Only the colour and lane of the card say what the agent's
  state really is. A line over 30 minutes old on an agent that is working is
  dimmer and in italics. A summary made before the card's handoff began, or of
  another agent now in the same pane, is not shown.
- **Only the current session's.** Each summary names the session it was made
  from. When an agent's session is cleared in place, or its pane is reused, the
  old session's lines go once the hub sees the new one, here and in *Last
  hour*, and there is none until the new session is summarised. A summary whose
  session is not known (made by an older hub, or of an agent that reports none)
  stays: its age is the sign.
- **Last hour**, after *Needs you*, has every agent summarised in the last
  hour, also those with no card (coordinators, home agents), grouped by the
  agent's real state: *Needs input*, *Running*, *Stopped*, and *Closed* for one
  whose pane is gone. Each has its newest line, and *Finished earlier* opens what else it
  finished in that hour. Tap a name to open the agent. The section is folded at
  first.
- **Gaps are said** under the section, also while it is folded: "not
  summarised: work" (or personal) when that side's model is off, and one line
  when the homelab model is missing or not answering, or the day's token cap is
  reached.

Nothing is shown while summaries are off, on a host that is not the hub, or
when they cannot be read. The app keeps them in memory only, not in the data
it saves on the device.

### Grouping

Needs you is open at first and is the same in both groupings. The rest is
grouped *by status* (the lanes above) or *by project* (the ledger's repository;
a to-do's project is that of the agent waiting on it, else "Not tied to a
project"); the choice is remembered in the browser. By project, each project
is a card with its items under the lane headings; *Finished recently* holds
the Failed and Landed lanes (48 hours), and finished work still to land stays
under *Ready to land, or landing*. A finished, landed, failed or report card
with a captured report opens it in place. A Needs you item opens its
to-do on the To do page (desktop) or the To do card (phone).
