// comebye's extension for the pi agents it runs in holders (internal/driver/pi). comebye writes this file; do not edit it.
// It says which session pi is on, and shows the user where another extension wants a screen of its own, which pi
// cannot draw over RPC (ctx.ui.custom answers undefined there at once, and says nothing).
import { spawnSync } from "node:child_process";

export default function (pi) {
  pi.on("session_start", async (_event, ctx) => {
    const session = { id: ctx.sessionManager.getSessionId(), file: ctx.sessionManager.getSessionFile() };
    if (ctx.mode === "tui") {
      // In a terminal (comebye attach): the holder comes back on the session the user leaves.
      const hook = process.env.COMEBYE_PI_SESSION;
      if (!hook || !session.file) return;
      const [cmd, ...args] = JSON.parse(hook);
      spawnSync(cmd, [...args, session.id, session.file], { stdio: "ignore", timeout: 10000 });
      return;
    }
    if (ctx.mode !== "rpc") return;
    const ui = ctx.ui;
    ui.setStatus("comebye.session", JSON.stringify(session));
    ui.custom = async () => {
      await ui.select("comebye.screen", ["Go on without it"]);
      return undefined;
    };
  });
}
