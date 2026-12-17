# OpenClaw sessions as agents

A comebye host can show the sessions of an OpenClaw gateway as agents, beside
its herdr panes. Each session is a card. In the app you read its
conversation, send it a prompt, stop its run, and answer the command
approvals and questions it waits on. `comebye prompt` sends it a prompt too.

comebye connects to the gateway the way OpenClaw's own Control UI does: a
WebSocket to the gateway's port, as an operator with the gateway's shared
token and a device key of its own.

## What shows

- Every agent's main session.
- Sessions comebye started.
- Any session that waits on an approval or a question.
- Conversations that are running or were active in the last 24 hours
  (`recent_hours` changes it): chat channels, threads and direct messages,
  the Control UI's sessions, the TUI and voice.
- Runs no one talks to (cron jobs, sub-agents, task flows and other
  scripted sessions) only while they wait on you. A busy gateway starts
  dozens of them.

A card is named `<gateway>-<agent>` for a main session, and
`<gateway>-<agent>-<label>` for another. Its line shows the gateway and the
session's title. Its status is working while a run is going, blocked while it
waits on an approval or a question (the line says which), and idle otherwise.
While comebye cannot reach the gateway, one card `<gateway>-gateway` says why.

The conversation is mirrored into a file in Pi's session format, under
`<state dir>/openclaw-sessions/<gateway>/<session id>.jsonl`. The chat view,
the transcript archive, search and token usage read it like any other agent's.
The file only grows. comebye never writes to the gateway's own transcripts.

## What you can do

| In the app | Through the gateway |
|---|---|
| Send a prompt | `chat.send` |
| Esc or Ctrl+C on the key pad | `chat.abort`: stops the run |
| Tap an option on an approval | `exec.approval.resolve` / `plugin.approval.resolve`: Allow once, Allow always (when the gateway offers it) or Deny |
| Tap an option on a question | `question.resolve`; Cancel the question cancels it |

The gateway only lets the device that started a run stop it, or answer its
approvals, unless the client has the admin scope. comebye asks for the
operator read, write, approvals and questions scopes, not admin. So comebye
can stop and answer:

- runs it started;
- runs that came in from a chat channel.

A run started from another operator device, such as the Control UI in a
browser, shows as blocked in comebye, but you answer it where it was started.
A question of more than one part, a multi-select question, and a secret also
show but are answered in OpenClaw.

Parking, restarting, Mark ready to remove and Make coordinator are for herdr
panes, and the menus leave them out for an OpenClaw card.

## Set up

1. Put the gateway's token in a file only you can read:

   ```sh
   mkdir -p ~/.config/comebye
   install -m 600 /dev/null ~/.config/comebye/openclaw-lab.token
   $EDITOR ~/.config/comebye/openclaw-lab.token   # gateway.auth.token
   ```

   comebye refuses a token file that its group or others can read.

2. Write `<state dir>/openclaw.json`. The default state directory is
   `~/.local/state/comebye`. To use another path, pass `-openclaw-config FILE`
   or set `COMEBYE_OPENCLAW_CONFIG`.

   ```json
   {
     "gateways": [
       {
         "name": "lab",
         "url": "ws://gateway.example.ts.net:18789",
         "token_file": "~/.config/comebye/openclaw-lab.token",
         "recent_hours": 24
       }
     ]
   }
   ```

   - `name` is a lowercase label of up to 16 characters: it starts with a
     letter, then letters, digits or `-`. It is used in card names.
   - `url` is the gateway's WebSocket: `ws://` or `wss://`, on its port
     (18789 by default).
   - `device_key`, at the top level and optional, is the device key file. It
     defaults to `<state dir>/openclaw/device.key`, which comebye creates.
     Keep the key across restarts: the gateway ties runs and approvals to it.

3. Restart comebye. Its log says `openclaw lab: connecting to ... as device
   <id>`.

4. Approve the device on the gateway host. A gateway approves a client on its
   own machine by itself. For one on another machine it waits for you, and
   the `lab-gateway` card says so:

   ```sh
   openclaw devices list
   openclaw devices approve <request id>
   ```

   comebye tries again every 10 seconds, and the sessions show once the
   device is approved.

## Notes

- comebye needs OpenClaw 2026.9 or later: gateway protocol 4.
- A gateway behind a sign-in proxy (OIDC forward-auth) refuses comebye.
  Point comebye at an address that reaches the gateway directly, such as its
  LAN or tailnet address.
- To try it without a gateway, run `env -i HOME="$HOME" PATH="$PATH" tools/uitest/dev.sh start --openclaw`.
  This starts a fake gateway, `lab`, with two sessions. Posting to
  `<openclaw-url>/control/approval` or `/control/ask` raises an approval or a
  question. The URL is in the dev directory's `openclaw-url`.
  `env -i HOME="$HOME" PATH="$PATH" DEV_OPENCLAW_CONFIG=FILE tools/uitest/dev.sh start` uses a real gateway's
  config instead.
