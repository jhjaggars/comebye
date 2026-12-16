# Claude Code mods

`comebye mod` ships small [Claude Code mods](https://code.claude.com/docs) with the binary: a status band, instant commands and a guard (`comebye-hub`), and an early-access coordinator window (`comebye-coord-window`). They are **early warnings and conveniences only**: the guard refuses a handful of commands the worker brief forbids, and nothing here replaces the sandbox. They need Claude Code 2.1.321 or newer, whose mod API is early access; the Claude agents only.

## Install

```sh
comebye mod install                       # comebye-hub
comebye mod install --with coord-window   # also the coordinator window (the user's step, on the coordinator's host)
comebye mod status                        # files current/outdated/edited, marketplace, installed plugins
comebye mod uninstall                     # only what comebye wrote
```

`install` writes the embedded mods to `~/.local/share/comebye/mods` (`--dir`, or `$XDG_DATA_HOME/comebye/mods`), adds that folder as the local marketplace **`comebye-mods`** and installs `comebye-hub@comebye-mods` with `claude plugin …`. Claude reads a plugin whose marketplace entry is a relative path from the folder itself, so a newer comebye only rewrites files; run `/reload-plugins` in a running Claude. `comebye upgrade` does that itself, with the **new** binary, through `comebye mod install --if-installed`: it refreshes the files only where mods were installed before (a folder comebye wrote), runs no `claude` command, never installs anything on a host that has none, and keeps edited copies. A failure there is a warning; the upgrade stands.

- Idempotent. A file you edited is left alone (`--force` replaces it and keeps yours as `.bak`); a file an older comebye wrote is updated.
- It only touches its own folder, the marketplace `comebye-mods` and the plugins `…@comebye-mods`. Other plugins and marketplaces are never listed for change, updated or removed. `--no-claude` writes or reads the folder only.
- Nothing is written to `~/.claude/settings.json` except what `claude plugin marketplace add` and `claude plugin install` write themselves.

## comebye-hub

**The band.** One quiet line above the prompt, drawn only when something is pending: to-dos waiting on this agent, hub notices queued for it, its handoff's landing or CI state, and for a coordinator the open to-dos. It asks `comebye mod band --json` (which uses the agent's token through the normal CLI; no new API) every 30 seconds (`poll_seconds`, at least 30) and after a turn or a command. After three failures in a row (not an agent, no server) it asks every tenth tick.

**Instant commands**, no model turn; the comebye CLI's output is shown to you: `/todo` (list; `/todo add …`, `/todo show ID`), `/handoff …`, `/show FILE`, `/queue`, `/ledger`. Arguments are split with shell-like quoting and passed as they are, with no shell. Output is cut at 6,000 characters.

**The Stop reminder.** When a turn ends with questions or decisions for the user (`comebye hook stop` reads the last message the way the hub's idle detector does) and the agent filed no to-do in that turn (`comebye todo add`, `comebye todo set create` or `comebye todo set add`), the Stop hook blocks the stop once with a short note listing what it found, so the agent files them before it stops: one question as one item (`todo add`, choices as `--option`, its pick as `--recommend`), two or more as one decision set (`todo set create --from -`), never one item per question. The Stop that follows a reminder (`stop_hook_active`) is never blocked, so it cannot loop; a message without questions, a failing `comebye` or a transcript it cannot read gives silence. `comebye hook stop` also works as a plain settings hook (`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"comebye hook stop"}]}]}}`), and is what a Pi extension would call from its end-of-turn event with `{"last_assistant_message": "..."}` on stdin (Pi has no equivalent in this repository; its extension API is outside it).

**The guard** refuses the commands the worker brief forbids, and the refusal names the alternative: `git gc --prune=now` (or `all`), `git prune` with `--expire=now` or no `--expire` (the same thing), `git reflog expire --expire=now` (or `--expire-unreachable=now`), each of which can delete objects another worktree sharing the object store still needs, and `tmux` (drive the program over a pty instead). A dry run (`-n`), a grace period (`--prune=2.weeks.ago`) and other subcommands (`git remote prune`, `git fetch --prune`, `git worktree prune`) run. Only Claude workers have the mod; other agent kinds keep the rule in their brief. For the rest it only warns: a toast and a line in the band for 2 minutes. Intent rules the sandbox cannot see: `git add -A` / `.`, a force-push, `gh pr comment|merge`, and a push to an owner that is not yours (`own_owners`, comma-separated; empty: only a remote named `upstream`). Quoted text is ignored by both, so a commit message that mentions a command runs.

## comebye-coord-window (early access, a coordinator)

A pilot beside [coord-reset](coordinator-reset.md), which stays the fallback. Past `trim_tokens` (default 120,000) at the end of a turn, and at most every `cooldown_minutes` (20), it asks for one `$.session.compact()` and answers it itself, with no summarizer call: the `comebye coordinator digest` plus the last `keep_turns` (10) prompts and everything after them, cut at a prompt so a tool call stays with its result. The pane, the session and the id stay; nothing is cleared. Each trim rewrites the prompt cache once, which is why it trims in steps, not every turn. `/window` shows its state (sizes only).

It does nothing unless the agent is a coordinator, Claude Code is 2.1.321 or newer, and nothing above it takes over compaction: if a managed profile (sec-default) skips user compaction hooks, the engine compacts normally once, the mod sees its hook did not run and turns itself off for the session. It is **only installed on the live coordinator by the user**.
