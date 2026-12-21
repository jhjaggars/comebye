// The sleeping shepherd, live: a plan's shepherd gets no prompt from the hub while its plan is quiet, one when a member
// reports (the finished notice, which is the wake: no pass on top of it), and one pass when a hold's date passes.
//
//   SMOKE_SCRIPT=sleep.mjs tools/smoke/run.sh [OUT_DIR]      (see README.md; about two minutes)
//
// Real: the hub, the comebye CLI as each agent, the loop clock (its 10-second tick), git worktrees. Stand-ins: herdr
// (tools/smoke/fakeherdr, which logs every prompt it is typed) and the agents, played by this script.
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import net from "node:net";

const [rawBase, out] = process.argv.slice(2);
const tmp = process.env.SMOKE_TMP, bin = process.env.COMEBYE_BIN;
if (!rawBase || !out || !tmp || !bin) { console.error("sleep.mjs: run it through tools/smoke/run.sh with SMOKE_SCRIPT=sleep.mjs"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
const repo = `${tmp}/code/proj`;
const J = { "Content-Type": "application/json" };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const QUIET_MS = 35000; // three ticks of the hub's loop clock and a bit

async function until(fn, what, ms = 30000) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(150)) { const v = await fn(); if (v) return v; }
  throw new Error("timed out waiting for " + what);
}
const must = (cond, msg) => { if (!cond) throw new Error(msg); };
function rpc(method, params = {}) {
  return new Promise((resolve, reject) => {
    const c = net.createConnection(`${tmp}/h.sock`);
    let buf = "";
    c.on("connect", () => c.write(JSON.stringify({ id: "1", method, params }) + "\n"));
    c.on("data", (d) => { buf += d; if (buf.includes("\n")) { c.end(); const m = JSON.parse(buf); m.error ? reject(new Error(`${method}: ${m.error.code} ${m.error.message}`)) : resolve(m.result); } });
    c.on("error", reject);
  });
}
const get = async (p) => (await fetch(rawBase + p)).json();
const send = async (method, p, body) => { const r = await fetch(rawBase + p, { method, headers: J, body: body === undefined ? undefined : JSON.stringify(body) }); return { status: r.status, body: await r.json().catch(() => ({})) }; };
const agentNamed = async (name) => (await get("/api/agents")).agents.find((a) => a.name === name);
function cli(pane, args, input) {
  const env = { PATH: process.env.PATH, HOME: process.env.HOME, COMEBYE_URL: rawBase, COMEBYE_STATE_DIR: `${tmp}/state`, COMEBYE_LOGIN: "me@example.invalid" };
  if (pane) env.HERDR_PANE_ID = pane;
  const r = spawnSync(bin, args, { env, input, encoding: "utf8", timeout: 120000 });
  return { code: r.status, out: (r.stdout || "") + (r.stderr || "") };
}
const ok = (r, what) => { if (r.code !== 0) throw new Error(`${what}: exit ${r.code}: ${r.out.trim()}`); return r.out; };
class Agent {
  constructor(name) { this.name = name; }
  async pane() { return (await rpc("agent.get", { target: this.name })).agent.pane_id; }
  async prompts() { return (await rpc("smoke.prompts", { target: this.name })).prompts || []; }
  async idle() { await rpc("smoke.status", { target: this.name, status: "idle" }); }
  async run(args, input) { return cli(await this.pane(), args, input); }
  async gotPrompt(re, what, ms) { return until(async () => (await this.prompts()).find((p) => re.test(p)), `${this.name} to be typed ${what}`, ms); }
}
const REPORT = `## Summary\nDone.\n\n## Changes\n- x\n\n## Verification\nVerified live: by hand.\nUnit tests only: none\nNot verified: none\n\n## Follow-ups\nNone.\n\n## Decisions for the user\nNone.\n`;
const results = [];
async function check(name, fn) {
  const t0 = Date.now();
  try { await fn(); results.push(true); console.log(`ok   ${name} (${((Date.now() - t0) / 1000).toFixed(1)}s)`); }
  catch (e) { results.push(false); console.log("FAIL " + name + "\n     " + e.message); }
}
const coord = new Agent("coord"), planner = new Agent("planner"), memberA = new Agent("a");
let shep, planId, quietFrom;

await check("setup: a coordinator, a plan, two queued slices (one held for a shadow period), its decision set submitted: the shepherd starts", async () => {
  await rpc("smoke.add_agent", { name: "coord", kind: "claude", cwd: repo });
  const id = (await until(() => agentNamed("coord"), "the coordinator")).id;
  must((await send("POST", "/api/roles", { agent_id: id, role: "coordinator" })).status === 200, "role");
  await coord.idle();
  const o = ok(cli(await coord.pane(), ["plan", "create", "--title", "Sleep demo"]), "plan create");
  planId = o.match(/\b(h[0-9a-f]{8,})\b/)[1];
  const cpane = await coord.pane();
  const h = (extra, brief) => ok(cli(cpane, ["handoff", "--host", "smoke", "--repo", repo, "--kind", "claude", "--model", "sonnet", "--plan", planId, "--brief", "-", ...extra], brief), "handoff " + extra.join(" "));
  h(["--branch", "plan/sleep", "--name", "planner", "--role", "planner"], "Write the plan.\n");
  h(["--branch", "feat/a", "--name", "a", "--slice", "P1"], "Intent: slice one.\n");
  const until_ = new Date(Date.now() + 150000).toISOString().replace(/\.\d+Z$/, "Z");
  h(["--branch", "feat/b", "--name", "b", "--slice", "P2", "--hold", "the shadow period", "--hold-until", until_], "Intent: slice two, after the shadow period.\n");
  const set = await send("POST", "/api/todos", JSON.parse(JSON.stringify({ question: "Which way?", kind: "decision", set: { plan: planId, decisions: [{ id: "D1", title: "Layout", options: [{ label: "One" }, { label: "Two" }], recommend: 1 }] } })));
  must(set.status === 201, "set: " + JSON.stringify(set));
  const tid = set.body.todo.id;
  must((await send("PUT", `/api/todos/${tid}/draft`, { choices: { D1: { option: 1, confirmed: true } } })).status === 200, "draft");
  must((await send("POST", `/api/todos/${tid}/submit`)).status === 200, "submit");
  shep = new Agent("shepherd-" + planId);
  await until(() => agentNamed(shep.name), "the shepherd's agent", 40000);
  await shep.gotPrompt(/Shepherd for plan/, "its brief");
  await memberA.gotPrompt(/Intent: slice one/, "slice one's brief", 40000);
  await shep.idle(); // its first turn ends: a pass end, the clock starts
  quietFrom = Date.now();
});

await check("quiet: the plan waits and the shepherd's pane gets no prompt", async () => {
  const before = (await shep.prompts()).length;
  await sleep(QUIET_MS);
  const after = await shep.prompts();
  must(after.length === before, `the shepherd was typed ${after.length - before} prompt(s) while the plan was quiet: ${after.slice(before).map((p) => p.slice(0, 120)).join(" | ")}`);
});

await check("a member reports: the shepherd is typed exactly one prompt (the finished notice), and no pass on top of it", async () => {
  const before = (await shep.prompts()).length;
  ok(await memberA.run(["report", "-"], REPORT), "report");
  await memberA.idle();
  const n = await shep.gotPrompt(/hub notice.*feat\/a.*finished/s, "the finished notice");
  await shep.idle(); // its turn on the notice ends
  await sleep(QUIET_MS);
  const after = await shep.prompts();
  must(after.length === before + 1, `after a report the shepherd was typed ${after.length - before} prompts, want 1: ${after.slice(before).map((p) => p.slice(0, 120)).join(" | ")}`);
  must(n.includes("feat/a"), "the notice");
});

await check("a hold's date passes: the shepherd is typed exactly one pass, saying what changed", async () => {
  const before = (await shep.prompts()).length;
  const p = await shep.gotPrompt(/loop pass\): something changed on your plan: the hold on P2 \(the shadow period\) is over/, "the pass for the hold", 120000);
  await shep.idle();
  await sleep(QUIET_MS);
  const after = await shep.prompts();
  must(after.length === before + 1, `the shepherd was typed ${after.length - before} prompts, want 1: ${after.slice(before).map((x) => x.slice(0, 120)).join(" | ")}`);
  must(/do not schedule a wakeup/.test(p), "the pass text");
});

console.log(results.every(Boolean) ? "\nall checks passed" : "\nFAILED");
process.exit(results.every(Boolean) ? 0 : 1);
