// The extension the live test gives pi: questions of each kind, in commands and in a tool.
export default function (pi) {
  pi.registerCommand("pick", { description: "asks", handler: async (_a, ctx) => {
    const c = await ctx.ui.select("Which color?", ["Red", "Green"]);
    const n = await ctx.ui.input("What name?", "a name");
    const e = await ctx.ui.editor("Edit the plan", "one\ntwo");
    ctx.ui.notify(`picked ${c} ${n} ${e}`, "info");
  } });
  pi.registerCommand("timed", { description: "asks for a second", handler: async (_a, ctx) => {
    const c = await ctx.ui.select("Quick", ["Now"], { timeout: 1000 });
    ctx.ui.notify(`timed ${c}`, "info");
  } });
  pi.registerCommand("screen", { description: "wants a screen", handler: async (_a, ctx) => {
    const r = await ctx.ui.custom(() => { throw new Error("no terminal"); });
    ctx.ui.notify(`screen ${r}`, "info");
  } });
  pi.registerCommand("fill", { description: "a template's words", handler: async (a) => { pi.sendUserMessage("Say the word " + a + " and nothing else."); } });
  pi.on("tool_call", async (event, ctx) => {
    if (event.toolName !== "bash" || !String(event.input.command).includes("GATE")) return;
    if (!(await ctx.ui.confirm("Run it?", event.input.command))) return { block: true, reason: "the user said no" };
  });
}
