// The day-in-the-life smoke driver (see README.md). run.sh starts a throwaway hub, a stand-in herdr and a bare origin,
// then runs this against them:
//
//   node day.mjs BASE OUT_DIR       (env: SMOKE_TMP, COMEBYE_BIN, COMEBYE_URL, PAGES_URL, GNUPGHOME, CHROME)
//
// Real: the hub, the comebye CLI (as each agent, with its pane id and the local agent token), git (real worktrees, a real
// bare origin), gpg, and headless Chrome at phone width with a virtual authenticator. Stand-ins: herdr (tools/smoke/fakeherdr)
// and the agents (this script plays the coordinator and the workers, reading what the hub typed into their panes).
import { launch } from "../uitest/lib.mjs";
import { PASS, requireThrowawayGnupg, gpgInstalled, throwawayKey, addAuth, noDesktop } from "../uitest/gpghelp.mjs";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import net from "node:net";
import path from "node:path";

const [rawBase, out] = process.argv.slice(2);
const tmp = process.env.SMOKE_TMP, bin = process.env.COMEBYE_BIN, gnupg = process.env.GNUPGHOME;
if (!rawBase || !out || !tmp || !bin) { console.error("day.mjs: run it through tools/smoke/run.sh"); process.exit(2); }
requireThrowawayGnupg("day.mjs", gnupg);
fs.mkdirSync(out, { recursive: true });
const base = rawBase.replace("127.0.0.1", "localhost"); // WebAuthn needs a secure context: localhost is one
const repo = `${tmp}/code/proj`, origin = `${tmp}/origin.git`;
const J = { "Content-Type": "application/json" };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// dumpState writes what is needed to see why a check failed (agents, the ledger, to-dos and what each stand-in was typed) to
// OUT/state-<tag>.txt. It runs only after a failure and never throws.
async function dumpState(tag) {
  try {
    const lines = [];
    const agents = await get("/api/agents").then((r) => r.agents).catch((e) => String(e));
    lines.push("agents: " + JSON.stringify(agents, null, 1));
    lines.push("ledger: " + JSON.stringify(await get("/api/ledger").catch((e) => String(e)), null, 1));
    lines.push("coordinators: " + JSON.stringify(await get("/api/coordinators").catch((e) => String(e)), null, 1));
    lines.push("log: " + JSON.stringify(await get("/api/log?since=1h").catch((e) => String(e)), null, 1));
    lines.push("todos: " + JSON.stringify(await get("/api/todos?state=all").catch((e) => String(e)), null, 1));
    for (const a of Array.isArray(agents) ? agents : []) {
      const r = await rpc("smoke.prompts", { target: a.name }).catch(() => null);
      if (r) lines.push(`--- prompts typed to ${a.name} (${a.pane_id}):\n` + (r.prompts || []).map((p, i) => `[${i}] ${p.slice(0, 400)}`).join("\n"));
    }
    fs.writeFileSync(`${out}/state-${tag}.txt`, lines.join("\n\n") + "\n");
  } catch { /* a failed dump must never fail the run */ }
}

// ---- checks -----------------------------------------------------------------------------------------------------
const results = [];
let shotPage = null;
async function check(name, fn) {
  const t0 = Date.now();
  try { await fn(); results.push({ name, ok: true }); console.log(`ok   ${name} (${((Date.now() - t0) / 1000).toFixed(1)}s)`); return true; }
  catch (e) {
    results.push({ name, ok: false });
    if (shotPage) await shotPage.screenshot({ path: `${out}/FAIL-${results.length}.png` }).catch(() => {});
    await dumpState(`FAIL-${results.length}`);
    console.log("FAIL " + name + "\n     " + String(e.stack && !/^Error: /.test(String(e)) ? e.stack : e.message).split("\n").join("\n     "));
    return false;
  }
}
// until polls a condition (a wait, not a retry: nothing is run again to get a different answer).
async function until(fn, what, ms = 20000) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(150)) { const v = await fn(); if (v) return v; }
  throw new Error("timed out waiting for " + what);
}
const must = (cond, msg) => { if (!cond) throw new Error(msg); };

// ---- the stand-in herdr (its smoke.* methods) and the hub ------------------------------------------------------
function rpc(method, params = {}, sock = `${tmp}/h.sock`) {
  return new Promise((resolve, reject) => {
    const c = net.createConnection(sock);
    let buf = "";
    c.on("connect", () => c.write(JSON.stringify({ id: "1", method, params }) + "\n"));
    c.on("data", (d) => { buf += d; if (buf.includes("\n")) { c.end(); const m = JSON.parse(buf); m.error ? reject(new Error(`${method}: ${m.error.code} ${m.error.message}`)) : resolve(m.result); } });
    c.on("error", reject);
  });
}
const get = async (p) => (await fetch(rawBase + p)).json();
const post = async (p, body) => { const r = await fetch(rawBase + p, { method: "POST", headers: J, body: JSON.stringify(body || {}) }); return { status: r.status, body: await r.json().catch(() => ({})) }; };
const agentsNow = async () => (await get("/api/agents")).agents;
const agentNamed = async (name) => (await agentsNow()).find((a) => a.name === name);
const statusOf = async (name) => { const a = await agentNamed(name); return a && (a.agent_status || a.status); };
const todoList = async (state = "all") => (await get("/api/todos?state=" + state)).todos;
const todoById = async (id) => (await get("/api/todos/" + id)).todo;

// cli runs the real comebye CLI as the agent in `pane` (what an agent's shell does), or as the user (pane null, with a login).
// at: the host the agent runs on (the second host's agents talk to their own instance, as on a peer).
function cli(pane, args, input, at = { url: rawBase, state: `${tmp}/state` }) {
  const env = { PATH: process.env.PATH, HOME: process.env.HOME, GNUPGHOME: gnupg, COMEBYE_URL: at.url, COMEBYE_STATE_DIR: at.state, COMEBYE_LOGIN: "me@example.invalid" };
  if (pane) env.HERDR_PANE_ID = pane;
  const r = spawnSync(bin, args, { env, input, encoding: "utf8", timeout: 120000 });
  return { code: r.status, out: (r.stdout || "") + (r.stderr || ""), stdout: r.stdout || "" };
}
const ok = (r, what) => { if (r.code !== 0) throw new Error(`${what}: exit ${r.code}: ${r.out.trim()}`); return r.out; };
const git = (dir, ...args) => { const r = spawnSync("git", ["-C", dir, ...args], { encoding: "utf8" }); if (r.status !== 0) throw new Error(`git ${args.join(" ")}: ${r.stderr}`); return r.stdout.trim(); };

// A stand-in agent: its pane is found by name (a resume gives it a new one).
// host is "smoke" (the hub's own) or "lab" (the second host, step 8).
class Agent {
  constructor(name, host = "smoke") {
    this.name = name;
    this.sock = host === "lab" ? `${tmp}/lab.sock` : `${tmp}/h.sock`;
    this.at = host === "lab" ? { url: process.env.LAB_URL, state: `${tmp}/lab/state` } : undefined;
  }
  async pane() { return (await rpc("agent.get", { target: this.name }, this.sock)).agent.pane_id; }
  // An agent not yet typed anything has no prompts: the stand-in herdr sends null for its empty list.
  async prompts() { return (await rpc("smoke.prompts", { target: this.name }, this.sock)).prompts || []; }
  async argv() { return (await rpc("pane.process_info", { pane_id: await this.pane() }, this.sock)).process_info.foreground_processes[0].argv; }
  // The turn ends: what a real agent's status does when it stops (herdr reports idle).
  async idle() { await rpc("smoke.status", { target: this.name, status: "idle" }, this.sock); }
  async working() { await rpc("smoke.status", { target: this.name, status: "working" }, this.sock); }
  async run(args, input) { return cli(await this.pane(), args, input, this.at); }
  async gotPrompt(re, what, ms) { return until(async () => (await this.prompts()).find((p) => re.test(p)), `${this.name} to be typed ${what}`, ms); }
}
const REPORT = (summary, changes) => `## Summary\n${summary}\n\n## Changes\n${changes}\n\n## Verification\nVerified live: the stand-in worker ran the steps by hand.\nUnit tests only: none\nNot verified: none\n\n## Follow-ups\nNone.\n\n## Decisions for the user\nNone.\n`;

const coord = new Agent("coord"), coord2 = new Agent("coord2");
const worker1 = new Agent("one"), worker2 = new Agent("two");
const WT = (b) => `${tmp}/worktrees/proj/${b}`;

// ---- the browser: a phone, the real Content-Security-Policy ---------------------------------------------------
const { browser, ctx, page } = await launch({ width: 390, height: 844, dark: process.env.SCHEME !== "light", bypassCSP: false });
shotPage = page;
const pageErrors = [], consoleErrors = [];
page.on("pageerror", (e) => pageErrors.push(String(e)));
const failedLoads = [];
page.on("response", (r) => { if (r.status() >= 400) failedLoads.push(`${r.status()} ${r.request().method()} ${r.url().replace(/^https?:\/\/[^/]+/, "")}`); });
page.on("console", (m) => { if (m.type() === "error") consoleErrors.push(m.text()); });
const shot = (name) => page.screenshot({ path: `${out}/${name}.png` });
const noScroll = async (what) => { const g = await page.evaluate(() => ({ sw: document.documentElement.scrollWidth, iw: innerWidth })); must(g.sw <= g.iw, `${what}: the page scrolls sideways (${g.sw} > ${g.iw})`); };
const phoneTodo = async () => {
  await page.goto(base + "/", { waitUntil: "load" });
  await page.waitForSelector("#todo .td-toggle", { state: "visible", timeout: 15000 });
  if ((await page.locator("#todo .td-toggle").getAttribute("aria-expanded")) === "false") await page.locator("#todo .td-toggle").click();
  await page.evaluate(() => loadTodos());
};
const openItem = async (id) => {
  await phoneTodo();
  const sel = `#todo .td-item[data-id="${id}"]`;
  await page.waitForSelector(`${sel} .td-row`, { state: "visible", timeout: 15000 });
  if (!(await page.locator(`${sel}.open`).count())) await page.locator(`${sel} .td-row`).click();
  return sel;
};

// =====================================================================================================================
// Setup: a coordinator is running, and the user made it the coordinator (the app's "Make coordinator").
await check("setup: a coordinator agent runs and the hub knows it as the coordinator", async () => {
  await rpc("smoke.add_agent", { name: "coord", kind: "claude", cwd: repo });
  await until(() => agentNamed("coord"), "the hub to see the coordinator");
  const id = (await agentNamed("coord")).id;
  const r = await post("/api/roles", { agent_id: id, role: "coordinator" });
  must(r.status === 200 && r.body.roles?.[id]?.role === "coordinator", "role: " + JSON.stringify(r));
  await coord.idle();
  // A second coordinator, registered later and idle: notices that belong to "coord" must never reach it.
  await rpc("smoke.add_agent", { name: "coord2", kind: "claude", cwd: repo });
  await until(() => agentNamed("coord2"), "the hub to see the second coordinator");
  const id2 = (await agentNamed("coord2")).id;
  const r2 = await post("/api/roles", { agent_id: id2, role: "coordinator" });
  must(r2.status === 200 && r2.body.roles?.[id2]?.role === "coordinator", "role 2: " + JSON.stringify(r2));
  must(r2.body.roles?.[id].main === true && !r2.body.roles?.[id2].main, "main is not the first coordinator: " + JSON.stringify(r2.body.roles));
  await coord2.idle();
});

// ---- 1. The user starts a worker; it reports; the coordinator is told ------------------------------------------------
let h1;
await check("1. the user's ask becomes a handoff: the worker starts on its own branch in a real git worktree and is told its task", async () => {
  const r = cli(await coord.pane(), ["handoff", "--host", "smoke", "--repo", repo, "--branch", "feat/hello", "--name", "one", "--kind", "claude", "--model", "sonnet", "--brief", "-"],
    "Intent: add hello.txt saying hi. Report when it is done.\n");
  const o = ok(r, "handoff");
  must(/Handed off feat\/hello/.test(o) && !/warning:/.test(o), "handoff said: " + o);
  h1 = o.match(/entry:\s+(h[0-9a-f]+)/)[1];
  must(git(WT("feat-hello"), "rev-parse", "--abbrev-ref", "HEAD") === "feat/hello", "the worktree is not on feat/hello");
  must(git(repo, "worktree", "list").includes("feat-hello"), "git does not list the worktree");
  const p = await worker1.gotPrompt(/handed this task by coord/, "its brief");
  must(/add hello\.txt/.test(p), "the brief lost the user's ask: " + p.slice(0, 300));
  await until(async () => (await statusOf("one")) === "working", "the worker to start its turn on the brief");
});

await check("1. the worker commits and reports; the hub marks it finished and types the finished notice into the coordinator's pane", async () => {
  fs.writeFileSync(`${WT("feat-hello")}/hello.txt`, "hi\n");
  git(WT("feat-hello"), "add", "hello.txt"); git(WT("feat-hello"), "commit", "-qm", "add hello.txt");
  const o = ok(await worker1.run(["report", "-"], REPORT("Added hello.txt.", "- hello.txt")), "report");
  must(!/warning:/.test(o), "the report was not in the handoff's format: " + o);
  await worker1.idle();
  await until(async () => (await get("/api/ledger")).entries?.find((e) => e.id === h1 && e.status === "finished") || (await get("/api/ledger")).ledger?.find?.((e) => e.id === h1 && e.status === "finished"), "the ledger entry to be finished").catch(async (e) => { throw new Error(e.message + ": " + JSON.stringify(await get("/api/ledger")).slice(0, 400)); });
  const n = await coord.gotPrompt(/\(hub notice\).*feat\/hello.*finished/s, "the finished notice");
  must(n.includes(h1), "the notice does not name the handoff " + h1);
  must(!((await coord2.prompts()) || []).some((p) => /hub notice/.test(p)), "the other coordinator was typed a notice that is coord's");
  await coord.idle(); // the coordinator's turn on the notice ends
  const rd = ok(cli(await coord.pane(), ["read", h1, "--report"]), "read --report");
  must(/Added hello\.txt/.test(rd), "the coordinator cannot read the report: " + rd.slice(0, 200));
});

// ---- 2. A worker files a decision; the user answers it on the phone; the answer reaches the worker; the item closes ----
let t2;
await check("2. a second worker, mid-task, files a decision to-do (with buttons) and it shows on the phone", async () => {
  ok(cli(await coord.pane(), ["handoff", "--host", "smoke", "--repo", repo, "--branch", "feat/two", "--name", "two", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Intent: add a second file. Ask the user which greeting to use.\n"), "handoff two");
  await worker2.gotPrompt(/handed this task by coord/, "its brief");
  await until(() => agentNamed("two"), "the hub to list the second worker"); // a real worker takes longer than this to ask
  const o = ok(await worker2.run(["todo", "add", "Which greeting should the second file use?", "--kind", "decision", "--waiting", "two",
    "--option", "hi|keep it short", "--option", "hello|say the whole word", "--recommend", "1", "--context", "-"], "The first file says hi. The user picks for the second."), "todo add");
  t2 = o.match(/Added (t[0-9a-f]{10})/)[1];
  const sel = await openItem(t2);
  await page.waitForSelector(`${sel}.open .td-opt[data-n="1"]`, { state: "visible", timeout: 8000 });
  await noScroll("to do card");
  await shot("2-todo-card-390");
});
await check("2. the user taps a choice in the app; the hub types the answer, labelled as the user's, into the worker; the item closes", async () => {
  await page.evaluate(() => { CHOICE_UNDO_MS = 300; });
  await page.locator(`#todo .td-item[data-id="${t2}"] .td-opt[data-n="1"]`).click();
  const it = await until(async () => { const t = await todoById(t2); return t.state === "done" && t; }, "the item to close");
  must(it.answer.text === "ok 1" && it.answer.via === "app" && it.closed_by === "hub", "item: " + JSON.stringify(it.answer) + " closed_by " + it.closed_by);
  const p = await worker2.gotPrompt(/\(hub relay\)/, "the relay");
  must(/Their words: "ok 1"/.test(p) && /user's own answer/.test(p), "the relay is not labelled as the user's own words: " + p);
  must(!(await get("/api/todos?state=open")).todos.some((t) => t.id === t2), "the item is still open");
  await shot("2-todo-closed-390");
  await worker2.idle();
});

// ---- 2b. A worker files its questions AND lists them in its report: the user sees one item ---------------------------
await check("2b. a worker that files its questions and lists them in its report leaves one to-do (the report's set) on the phone", async () => {
  ok(cli(await coord.pane(), ["handoff", "--host", "smoke", "--repo", repo, "--branch", "feat/three", "--name", "three", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Intent: ask the user two things.\n"), "handoff three");
  const worker3 = new Agent("three");
  await worker3.gotPrompt(/handed this task by coord/, "its brief");
  await until(() => agentNamed("three"), "the hub to list the third worker");
  const add = (q) => worker3.run(["todo", "add", q, "--kind", "decision", "--waiting", "three", "--option", "yes|first", "--option", "no|second"], "");
  ok(await add("Should the export keep the CSV format?"), "todo add");
  // A second loose decision is refused: two or more go as one set.
  const second = await add("Which compression for the archive?");
  must(second.code !== 0 && /todo set create/.test(second.out), "the second self-filed decision was not refused with the set pointer: " + second.out);
  must((await todoList("open")).filter((t) => t.waiting?.name === "three").length === 1, "the one self-filed item is not open");
  const rep = REPORT("Asked two things.", "- none").replace("## Decisions for the user\nNone.\n",
    "## Decisions for the user\n1. Keep the CSV format for exports?\n   1. Yes - keep\n   2. No - drop\n   Recommend: 1\n2. Which compression, gzip or zstd?\n   1. gzip - common\n   2. zstd - smaller\n   Recommend: 2\n");
  ok(await worker3.run(["report", "-"], rep), "report");
  await worker3.idle();
  await coord.gotPrompt(/\(hub notice\).*feat\/three.*finished/s, "the finished notice of the third worker");
  await coord.idle();
  const mine = (await todoList("open")).filter((t) => t.waiting?.name === "three");
  must(mine.length === 1 && mine[0].set && mine[0].set.decisions.length === 2, "open items for the worker: " + JSON.stringify(mine.map((t) => t.question)));
  const dropped = (await todoList("dropped")).filter((t) => t.waiting?.name === "three");
  must(dropped.length === 1 && dropped.every((t) => t.drop_reason.includes(mine[0].id)), "the self-filed item was not folded into the set: " + JSON.stringify(dropped.map((t) => t.drop_reason)));
  await phoneTodo();
  await page.waitForSelector(`#todo .td-item[data-id="${mine[0].id}"] .td-row`, { state: "visible", timeout: 15000 });
  const rows = await page.locator("#todo .td-item", { hasText: "three" }).count();
  must(rows === 1, `the To do panel shows ${rows} items for the worker, want 1`);
  await shot("2b-one-item-390");
  // The user is done with it, so the board in step 7 has nothing needing them.
  must((await post(`/api/todos/${mine[0].id}/drop`, {})).status === 200, "drop the set");
});

// ---- 3. Landing -------------------------------------------------------------------------------------------------------
let t3;
await check("3. the coordinator asks the user to OK the landing; the user answers in the app; the coordinator is told", async () => {
  const o = ok(cli(await coord.pane(), ["todo", "add", "Land feat/hello on main?", "--kind", "decision", "--waiting", "coord",
    "--option", "Land it|push the work to main", "--option", "Not yet|leave it as it is", "--recommend", "1", "--context", "-"],
    "one added hello.txt (saying hi). Landing pushes it to main."), "todo add");
  t3 = o.match(/Added (t[0-9a-f]{10})/)[1];
  const sel = await openItem(t3);
  await page.waitForSelector(`${sel}.open .td-opt[data-n="1"]`, { state: "visible", timeout: 8000 });
  await shot("3-land-ok-390");
  await page.locator(`${sel} .td-opt[data-n="1"]`).click();
  await until(async () => (await todoById(t3)).state === "answered", "the answer to be recorded");
  const n = await coord.gotPrompt(/the user answered to-do item\(s\) /, "the answer notice");
  must(n.includes(t3), "the notice does not name " + t3);
  must(!((await coord2.prompts()) || []).some((p) => /hub notice/.test(p)), "the other coordinator was typed coord's to-do answer");
});
await check("3. the coordinator relays the OK with `comebye land`; the worker is told, labelled as an agent's, to push to main", async () => {
  ok(cli(await coord.pane(), ["todo", "done", t3]), "todo done");
  ok(cli(await coord.pane(), ["land", "one", "--note", 'the user tapped "Land it" (ok 1) in the app']), "land");
  await coord.idle();
  const p = await worker1.gotPrompt(/the user has OKed landing/, "the land prompt");
  must(/From agent coord .*not the user and not the hub/.test(p), "the land prompt does not say who it is from: " + p.slice(0, 200));
  must(/git push origin HEAD:main/.test(p), "the land prompt does not say how to push");
  must((await agentNamed("one")).id, "agent missing");
});
await check("3. the worker lands to the bare origin; the hub sees it and the board shows it landed", async () => {
  await worker1.working();
  const wt = WT("feat-hello");
  git(wt, "fetch", "-q", "origin"); git(wt, "rebase", "-q", "origin/main");
  must(git(wt, "log", "--merges", "origin/main..HEAD") === "", "merge commits");
  git(wt, "push", "-q", "origin", "HEAD:main");
  const tip = git(wt, "rev-parse", "HEAD");
  must(git(origin, "rev-parse", "main") === tip, "the bare origin's main is not the worker's tip");
  must(git(origin, "show", "main:hello.txt") === "hi", "origin has no hello.txt");
  ok(await worker1.run(["report", "-"], REPORT("Landed hello.txt on main.", `- pushed ${tip.slice(0, 7)} to origin main`)), "landing report");
  await worker1.idle();
  const b = await until(async () => { const r = cli(await coord.pane(), ["board"]); return /landed, recent \(1\)\n- one \[landed\]/.test(r.stdout) && r.stdout; }, "the board to show one landed");
  must(!/ready to land, or landing \(\d+\)\n(- .*\n)*- one /.test(b), "board still lists it as ready to land:\n" + b);
  await page.goto(base + "/", { waitUntil: "load" });
  const row = await until(async () => { const t = await page.locator("#agents").innerText().catch(() => ""); return /landed/i.test(t) && t; }, "the app's agent list to say landed").catch(() => null);
  await shot("3-landed-390");
  must(row, "the app's agent list never said landed");
});

// ---- 4. A Page, and "Chat about this" ---------------------------------------------------------------------------------
let pageId;
await check("4. the worker publishes a Page; the user opens it in the viewer on the phone: it renders in the frame, in the app's theme from the first visible frame, in the app's theme from the first visible frame", async () => {
  // The page is the Comebye page template (what `comebye pages new` prints, with its theme listener) with a recorder in the head
  // that samples its own background on every frame, so the check can see whether the first paint was in the app's theme.
  const RECORDER = `<script>window.__s=[];(function t(){var b=document.body;window.__s.push({body:!!b,bg:b?getComputedStyle(b).backgroundColor:"",vis:getComputedStyle(document.documentElement).visibility});if(window.__s.length<600)requestAnimationFrame(t)})();</script>`;
  const f = `${tmp}/report-page.html`;
  let html = ok(cli(await worker1.pane(), ["pages", "new", "--title", "Hello report"]), "pages new");
  html = html.replace("<head>", "<head>\n" + RECORDER).replace("</main>", `<p id="p">hello.txt says hi, and it is on main.</p></main>`);
  must(html.includes('id="p"'), "the template has no <main> to put the text in");
  fs.writeFileSync(f, html);
  const o = ok(await worker1.run(["publish", f, "--key", "smoke-day-report"]), "publish");
  pageId = o.match(/pg_[0-9a-f]{10}/)[0];
  await page.goto(base + "/#/pages/" + pageId, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 10000 });
  const fr = await until(() => page.frames().find((x) => x.url().includes("/p/" + pageId)), "the page frame");
  await fr.waitForSelector("#p", { timeout: 10000 });
  must(/hello\.txt says hi/.test(await fr.locator("#p").innerText()), "the page text is not in the frame");
  await noScroll("page viewer");
  await shot("4-page-390");
  // No theme flash: every frame the user could see (the page stays hidden until the app's theme arrives) is in the app's theme,
  // although the page itself defaults to the device's scheme.
  await sleep(800);
  const smp = (await fr.evaluate(() => window.__s)).filter((x) => x.body && x.vis !== "hidden");
  must(smp.length > 0, "no visible frame was sampled");
  const lum = (rgb) => { const m = String(rgb).match(/[\d.]+/g).map(Number); return 0.2126 * m[0] + 0.7152 * m[1] + 0.0722 * m[2]; };
  const dark = process.env.SCHEME !== "light";
  const flash = smp.filter((x) => (lum(x.bg) < 128) !== dark);
  must(flash.length === 0, `${flash.length} of ${smp.length} visible frames painted outside the app's theme; first: ${JSON.stringify(flash[0])}`);
});
await check("4. the user taps \"Chat about this\"; the hub starts a read-only claude helper and opens its conversation", async () => {
  await page.waitForSelector("#pgs-chat", { timeout: 8000 });
  const before = new Set((await agentsNow()).map((a) => a.id));
  const resp = page.waitForResponse((r) => /\/api\/pages\/[^/]+\/chat$/.test(r.url()), { timeout: 20000 });
  await page.click("#pgs-chat");
  const r = await resp;
  must(r.status() === 200, "POST chat answered " + r.status() + ": " + (await r.text()).slice(0, 300));
  const body = await r.json();
  const name = body.name || body.agent?.name;
  must(name, "no helper in the answer: " + JSON.stringify(body));
  const helper = new Agent(name);
  const a = await until(async () => (await agentsNow()).find((x) => x.name === name && !before.has(x.id)), "the helper to show in the agent list");
  must(a.agent === "claude" || a.kind === "claude", "the helper is not a claude: " + JSON.stringify(a));
  await helper.gotPrompt(new RegExp(pageId), "the page it is to read", 15000);
  const argv = (await helper.argv()).join(" ");
  // Held to its allow-list (#164 slice 4): dontAsk refuses what is not on it, --restricted keeps its file tools in its
  // scratch directory, and --tools gives it no Edit or Write.
  must(/--permission-mode dontAsk/.test(argv) && /--restricted/.test(argv) && /--tools Bash,Read,Grep,Glob,WebSearch,WebFetch /.test(argv) && !/comebye read:/.test(argv), "the helper is not held to its allow-list: " + argv);
  const hash = "#/agent/" + encodeURIComponent(await helper.pane());
  await until(async () => (await page.evaluate(() => location.hash)) === hash, `the app to open the helper's conversation (${hash})`, 8000);
  await shot("4-chat-390");
});

// ---- 5. Park and resume a worker; restart an idle one ---------------------------------------------------------------------
await check("5. the user parks the second worker (idle, answered): its pane closes, its worktree, branch and session stay", async () => {
  await until(async () => (await statusOf("two")) === "idle", "two to be idle");
  const pane = await worker2.pane();
  const o = ok(cli(null, ["park", "two"]), "park");
  const pk = o.match(/pk_[0-9a-f]+/)[0];
  await until(async () => !(await agentNamed("two")), "the parked agent to leave the agent list");
  await rpc("agent.get", { target: pane }).then(() => { throw new Error("its pane is still open"); }, () => {});
  must(fs.existsSync(WT("feat-two")) && git(WT("feat-two"), "rev-parse", "--abbrev-ref", "HEAD") === "feat/two", "the worktree or branch is gone");
  const l = ok(cli(await coord.pane(), ["parked"]), "parked");
  must(l.includes(pk) && /feat\/two/.test(l), "parked lists: " + l);
  check.pk = pk;
});
await check("5. the user resumes it: a new pane on the same session, in the same worktree, and it is told what happened", async () => {
  const o = ok(cli(null, ["resume", check.pk, "--host", "smoke"]), "resume");
  must(/Resumed two as smoke\/w\d+:p1/.test(o), "resume said: " + o);
  const a = await until(() => agentNamed("two"), "the agent to be back");
  must(a.cwd === WT("feat-two") || (a.worktree?.checkout || "").endsWith("feat-two") || (a.cwd || "").endsWith("feat-two"), "not in the same worktree: " + a.cwd);
  const argv = await worker2.argv();
  must(argv.includes("--resume") && /^5a0c0de0-/.test(argv[argv.indexOf("--resume") + 1]), "not on its session: " + argv.join(" "));
  await worker2.gotPrompt(/you were parked .* and resumed just now/s, "the catch-up note");
  await worker2.idle();
});
await check("5. the user restarts the idle worker: same pane, same name, same session and flags, and it did not lose its worktree", async () => {
  await until(async () => (await statusOf("two")) === "idle", "two to be idle");
  const pane = await worker2.pane(), before = await worker2.argv();
  const o = ok(cli(null, ["restart", "two"]), "restart");
  const a = await until(() => agentNamed("two"), "the agent to be back");
  must(a.pane_id === pane, `it moved from ${pane} to ${a.pane_id}: ${o}`);
  const after = await worker2.argv();
  must(JSON.stringify(after) === JSON.stringify(before), `flags changed:\n  ${before.join(" ")}\n  ${after.join(" ")}`);
  must(fs.existsSync(WT("feat-two")), "the worktree is gone");
});

// ---- 6. GPG unlock with a passkey -------------------------------------------------------------------------------------------
if (!gpgInstalled()) {
  // A machine without gpg skips step 6 and says so; CI sets SMOKE_REQUIRE_GPG, so a runner image that loses gpg is a failure, not a quiet skip.
  await check("6. gpg and its preset tool are installed (SMOKE_REQUIRE_GPG)", async () => {
    must(!process.env.SMOKE_REQUIRE_GPG, "gpg, gpg-connect-agent, gpgconf or gpg-preset-passphrase is missing");
    console.log("     skipped step 6: gpg is not installed on this machine");
  });
} else {
  const env = noDesktop({ ...process.env, GNUPGHOME: gnupg });
  const FPR = throwawayKey(env);
  const coordPane = await coord.pane();
  const cdp = await ctx.newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await addAuth(cdp, true);
  let item;
  await check("6. a passkey is registered (virtual authenticator with PRF) and `comebye gpg setup` files the set-up item", async () => {
    await page.goto(base + "/#/settings", { waitUntil: "load" });
    await page.waitForSelector("#sx-name", { timeout: 8000 });
    await page.fill("#sx-name", "Smoke phone");
    await page.click("#sx-add");
    await page.waitForSelector(".sx-card[data-fp]", { timeout: 10000 });
    const r = cli(coordPane, ["gpg", "setup", "--key", FPR, "--host", "smoke", "--yes"]);
    must(r.code === 0 && /Filed "Set up GPG unlock on smoke"/.test(r.out), "setup: " + r.out);
    item = await until(async () => (await todoList("open")).find((t) => t.kind === "approval" && /^Set up GPG unlock on smoke/.test(t.question)), "the set-up item");
  });
  await check("6. The passkey and the passphrase set it up and unlock for 8 hours; the key signs with no prompt; the item closes", async () => {
    const sel = await openItem(item.id);
    await page.waitForSelector(`${sel}.open .gu-card`, { state: "visible", timeout: 8000 });
    await until(() => page.evaluate((s) => !/Reading the request/.test(document.querySelector(s)?.innerText || "Reading the request"), sel), "the card to read the request");
    await noScroll("gpg card");
    await shot("6-gpg-card-390");
    await page.locator(`${sel} .ap-confirm`).check();
    await page.locator(`${sel} .ap-pass`).fill(PASS);
    await page.locator(`${sel} .ap-go`).click();
    await until(async () => (await todoById(item.id)).state === "done", "the item to close", 30000);
    const st = JSON.parse(cli(coordPane, ["gpg", "status", "--json"]).stdout);
    must(!st.locked && st.has_blob, "status: " + JSON.stringify(st));
    const left = Date.parse(st.unlocked_until) - Date.now();
    must(left > 7.9 * 3600e3 && left < 8.01 * 3600e3, "the unlock is not 8 hours: " + left / 3600e3);
    const sg = spawnSync("gpg", ["--batch", "--pinentry-mode", "error", "-u", FPR, "--clearsign"], { env, input: "x", encoding: "utf8" });
    must(sg.status === 0 && /BEGIN PGP SIGNED MESSAGE/.test(sg.stdout), "sign: " + sg.stderr);
  });
}

// ---- 7. What the coordinator sees ------------------------------------------------------------------------------------------
await check("2 coordinators: the first registered is main; the user marks the other main with `comebye coordinator main`, and `comebye agents` says which", async () => {
  let o = ok(cli(await coord.pane(), ["coordinator", "main"]), "coordinator main");
  must(/main coordinator: coord /.test(o), "main before: " + o);
  must(/coord\s.*coordinator \(main\)/.test(ok(cli(await coord.pane(), ["agents"]), "agents")), "agents does not mark coord main");
  ok(cli(null, ["coordinator", "main", "coord2"]), "mark main as the user");
  o = ok(cli(await coord.pane(), ["coordinator", "main"]), "coordinator main");
  must(/main coordinator: coord2 /.test(o), "main after: " + o);
  const rows = ok(cli(await coord.pane(), ["agents"]), "agents").split("\n");
  must(/^\S+\s+coord2\s.*coordinator \(main\)/.test(rows.find((r) => /\scoord2\s/.test(r)) || ""), "agents row of coord2: " + rows.join("|"));
  must(!/coordinator \(main\)/.test(rows.find((r) => /\scoord\s/.test(r)) || ""), "coord is still shown as main");
});
await check("7. `comebye board` shows what happened: one landed, two still on it, nothing needing the user", async () => {
  const b = ok(cli(await coord.pane(), ["board"]), "board");
  must(/landed, recent \(1\)\n- one \[landed\]/.test(b), "board has no landed one:\n" + b);
  must(/needs you \(0\)/.test(b), "board says something needs the user:\n" + b);
  must(/- two\b/.test(b), "board does not list two:\n" + b);
});
await check("7. `comebye log` lists what the hub did itself: the relay of the user's answer and the landing", async () => {
  const l = ok(cli(await coord.pane(), ["log", "--since", "1h"]), "log");
  must(/relay\s+relayed .* → two \("ok 1"\)/.test(l), "no relay in the log:\n" + l);
  must(/landed\s+handoff h[0-9a-f]+ \(branch feat\/hello .* landed on origin\/main/.test(l), "no landing in the log:\n" + l);
});
await check("7. `comebye coordinator digest` carries the handoffs, the board and what the hub handled", async () => {
  const d = ok(cli(await coord.pane(), ["coordinator", "digest"]), "digest");
  must(/feat\/hello reported \(status now landed\)/.test(d), "digest has no landed handoff:\n" + d);
  must(/handed off `h[0-9a-f]+` proj feat\/two/.test(d), "digest does not know the second handoff:\n" + d);
  // coord is not main here (coord2 is): its digest holds its own work, so the landing of its worker. The relay of the user's
  // answer was about a to-do waiting on a pane that is gone (the worker was parked and resumed), which nobody owns now: main's.
  must(/## The hub handled since your last turn/.test(d) && /\[landed\]/.test(d), "digest has no hub-handled section:\n" + d);
  const dm = ok(cli(await coord2.pane(), ["coordinator", "digest"]), "main digest");
  must(/\[relay\]/.test(dm), "main's digest does not have the relay nobody owns:\n" + dm);
});

await check("another coordinator: `comebye coordinator new` starts one with its own digest and notes; main's notes path is unchanged", async () => {
  const o = ok(cli(null, ["coordinator", "new", "proj-a", "--kind", "claude"]), "coordinator new");
  must(/Started coordinator proj-a/.test(o), "new said: " + o);
  const projA = new Agent("proj-a");
  await until(() => agentNamed("proj-a"), "the hub to see proj-a");
  must((await agentNamed("proj-a")).cwd === `${tmp}/state/coordinators/proj-a`, "proj-a's directory: " + (await agentNamed("proj-a")).cwd);
  const roles = (await get("/api/roles")).roles;
  const id = (await agentNamed("proj-a")).id;
  must(roles[id]?.role === "coordinator" && !roles[id].main, "proj-a's role: " + JSON.stringify(roles[id]));
  const list = ok(cli(await coord2.pane(), ["coordinator", "list"]), "coordinator list");
  must(/^coord2 \*\s+main\s.*\/coordinator\/state\.md/m.test(list), "list does not show main with the unchanged path:\n" + list);
  must(new RegExp(`^proj-a\\s.*${tmp}/state/coordinators/proj-a/state\\.md`, "m").test(list), "list does not show proj-a with its own state file:\n" + list);
  // Each one's digest names its own notes; proj-a's is scoped and says who else there is.
  fs.mkdirSync(`${tmp}/state/coordinators/proj-a`, { recursive: true });
  fs.writeFileSync(`${tmp}/state/coordinators/proj-a/state.md`, "## proj-a\n- proj-a's own note\n");
  const da = ok(cli(await projA.pane(), ["coordinator", "digest"]), "proj-a digest");
  must(da.includes(`${tmp}/state/coordinators/proj-a/state.md`) && da.includes("proj-a's own note"), "proj-a's digest has not its own notes:\n" + da.slice(0, 600));
  must(/one of several coordinators/.test(da) && /coord2 \(main\): \d+ handoffs/.test(da), "proj-a's digest is not scoped:\n" + da.slice(0, 600));
  must(!/feat\/hello/.test(da) && !/feat\/two/.test(da), "proj-a's digest carries main's handoffs:\n" + da);
  const dm = ok(cli(await coord2.pane(), ["coordinator", "digest"]), "main digest");
  must(dm.includes(`${tmp}/state/coordinator/state.md`) && !dm.includes("coordinators/proj-a") && !/proj-a's own note/.test(dm), "main's digest paths:\n" + dm.slice(0, 600));
  must(/the main coordinator/.test(dm) && /- proj-a: 0 handoffs/.test(dm), "main's digest does not summarise proj-a:\n" + dm.slice(0, 600));
  // A name that is taken is refused, and nothing else is started.
  const again = cli(null, ["coordinator", "new", "proj-a", "--kind", "claude"]);
  must(again.code !== 0 && /already running/.test(again.out), "a second proj-a: " + again.out);
});

// ---- 8. A worker that cannot push is landed through a lander on another host ---------------------------------------------
// The second host "lab" is a peer whose clone cannot push. A plan's set lets the user's answer land slice V1 only. The
// coordinator lands V1 with `comebye land WORKER --via smoke`: the hub checks the permission, records the approved commit,
// queues it and starts a lander on smoke from its fixed template; the stand-in lander pushes to the bare origin and the hub
// shows the slice landed. V2, which no answer allowed, is refused with the reason.
const labWT = (b) => `${tmp}/lab/worktrees/proj/${b}`;
const via1 = new Agent("via", "lab"), via2 = new Agent("viatwo", "lab");
let viaPlan, viaTip, lander;
const entryOf = async (name) => ((await get("/api/ledger")).entries || []).filter((e) => e.agent_name === name || e.agent_id?.endsWith("/" + name)).pop();
await check("8. a plan whose set lets the user's answer land slice V1 only; two workers on the second host (which cannot push) build V1 and V2 and report", async () => {
  const o = ok(cli(await coord.pane(), ["plan", "create", "--title", "Land through another host"]), "plan create");
  viaPlan = (o.match(/Plan (\S+) created/) || [])[1];
  must(viaPlan, "plan create said: " + o);
  const r = await post("/api/todos", { question: "How do we land it?", kind: "decision", set: { plan: viaPlan, decisions: [
    { id: "D1", title: "Files", options: [{ label: "One file each" }, { label: "One file" }], recommend: 1 },
    { id: "LAND", title: "Landing", options: [{ label: "Land V1 when it is done", lands: ["V1"] }, { label: "Ask me before each landing" }], recommend: 1 }] } });
  must(r.status === 201 || r.status === 200, "set: " + JSON.stringify(r));
  const id = (r.body.todo || r.body).id;
  const d = await fetch(rawBase + `/api/todos/${id}/draft`, { method: "PUT", headers: J, body: JSON.stringify({ choices: { D1: { option: 1, confirmed: true }, LAND: { option: 1, confirmed: true } } }) });
  must(d.status === 200, "draft: " + d.status + " " + (await d.text()));
  const sb = await post(`/api/todos/${id}/submit`, {});
  must(sb.status === 200, "submit: " + JSON.stringify(sb));
  const plan = (await get("/api/plans/" + viaPlan)).plan;
  must(plan.land_rule === "answers" && JSON.stringify(plan.land_perms.map((p) => p.slices)) === '[["V1"]]', "plan permissions: " + JSON.stringify(plan));
  for (const [w, branch, slice, file] of [[via1, "feat/via", "V1", "via.txt"], [via2, "feat/via2", "V2", "via2.txt"]]) {
    ok(cli(await coord.pane(), ["handoff", "--host", "lab", "--repo", `${tmp}/lab/code/proj`, "--branch", branch, "--name", w.name, "--kind", "claude", "--model", "sonnet",
      "--plan", viaPlan, "--slice", slice, "--brief", "-"], `Intent: add ${file}. You cannot push from this host: commit and report.\n`), "handoff " + w.name);
    await w.gotPrompt(/handed this task by coord/, "its brief");
    const wt = labWT(branch.replace("/", "-"));
    fs.writeFileSync(`${wt}/${file}`, "via\n");
    git(wt, "add", file); git(wt, "commit", "-qm", "add " + file);
    const push = spawnSync("git", ["-C", wt, "push", "-q", "origin", "HEAD:refs/heads/" + branch], { encoding: "utf8" });
    must(push.status !== 0, "the second host could push: it must not");
    ok(await w.run(["report", "-"], REPORT(`Added ${file}; it could not be pushed from here.`, `- ${file}`)), "report " + w.name);
    await w.idle();
    await until(async () => (await entryOf(w.name))?.status === "finished", w.name + "'s entry to be finished");
  }
  viaTip = git(labWT("feat-via"), "rev-parse", "HEAD");
});
await check("8. `comebye land viatwo --via smoke`: no answer of the user's allowed slice V2, so the hub refuses and says why", async () => {
  const r = cli(await coord.pane(), ["land", (await entryOf("viatwo")).agent_id, "--via", "smoke", "--note", "the coordinator thinks it is fine"]);
  console.log("     $ comebye land viatwo --via smoke --note …\n     " + r.out.trim().split("\n").join("\n     ") + `\n     (exit ${r.code})`);
  must(r.code !== 0 && /land_not_covered/.test(r.out) && /slice V2/.test(r.out), "not refused with the reason: " + r.out);
  must((await entryOf("viatwo")).status === "finished", "V2's entry changed");
});
await check("8. `comebye land via --via smoke`: the hub records the approved commit and starts a lander on smoke, on sonnet, from its template; the worker is not told to land", async () => {
  const r = cli(await coord.pane(), ["land", (await entryOf("via")).agent_id, "--via", "smoke", "--commit", viaTip, "--note", 'the user chose "Land V1 when it is done"']);
  console.log("     $ comebye land via --via smoke --commit " + viaTip.slice(0, 12) + " --note …\n     " + r.out.trim().split("\n").join("\n     "));
  must(r.code === 0 && r.out.includes("approved commit " + viaTip.slice(0, 12)), "land --via: " + r.out);
  const e = await entryOf("via");
  must(e.status === "landing" && e.approval.tip === viaTip && e.approval.via === "smoke", "entry: " + JSON.stringify(e.approval));
  const a = await until(async () => (await agentsNow()).find((x) => /^lander-/.test(x.name || "")), "the lander to start on smoke", 30000);
  lander = new Agent(a.name);
  const brief = await lander.gotPrompt(/You are a lander/, "its brief");
  must(brief.includes(viaTip) && /slice V1 of plan/.test(brief) && /git range-diff/.test(brief), "the lander's brief: " + brief.slice(0, 400));
  must((await lander.argv()).join(" ").includes("sonnet"), "the lander is not on sonnet: " + (await lander.argv()).join(" "));
  const le = (await get("/api/ledger")).entries.find((x) => x.lands === e.id);
  must(le && le.branch === "land/feat/via" && le.host === "smoke", "the lander's entry: " + JSON.stringify(le));
  must(!(await via1.prompts()).some((p) => /OKed landing|You're up/.test(p)), "the worker was told to land");
  // A second landing of the same slice while this one runs is refused.
  const again = cli(await coord.pane(), ["land", (await entryOf("via")).agent_id, "--via", "smoke", "--note", "again"]);
  must(again.code !== 0 && /already_landing|slice_landing/.test(again.out), "a second landing of V1: " + again.out);
});
await check("8. the stand-in lander fetches the branch, rebases as plain commits, pushes to the bare origin and reports; the hub shows the slice landed", async () => {
  await lander.working();
  const wt = `${tmp}/worktrees/proj/land-feat-via`;
  // The fetch from the worker's host: both stand-in hosts are on this machine, so a plain fetch of its worktree.
  git(wt, "fetch", "-q", labWT("feat-via"), "feat/via");
  must(git(wt, "rev-parse", "FETCH_HEAD") === viaTip, "the fetched tip is not the approved commit");
  git(wt, "reset", "-q", "--hard", viaTip);
  git(wt, "fetch", "-q", "origin"); git(wt, "rebase", "-q", "origin/main");
  const rd = git(wt, "range-diff", `${git(wt, "merge-base", viaTip, "origin/main")}..${viaTip}`, "origin/main..HEAD");
  must(rd.split("\n").every((l) => / = /.test(l)), "the rebase changed more than line positions:\n" + rd);
  must(git(wt, "log", "--merges", "origin/main..HEAD") === "", "merge commits");
  git(wt, "push", "-q", "origin", "HEAD:main");
  const sha = git(wt, "rev-parse", "HEAD");
  must(git(origin, "show", "main:via.txt") === "via", "origin has no via.txt");
  ok(await lander.run(["report", "-"], REPORT("Landed slice V1 on main.", `- pushed ${sha.slice(0, 7)} to origin main`)), "lander report");
  await lander.idle();
  const e = await until(async () => { const x = await entryOf("via"); return x?.status === "landed" && x; }, "the hub to see slice V1 landed", 60000);
  console.log(`     ledger: via (slice V1) ${e.status}, landed as ${(e.land_check?.landed || []).map((x) => x.slice(0, 7)).join(", ")}`);
  const b = ok(cli(await coord.pane(), ["board"]), "board");
  must(/- via \[landed\]/.test(b), "the board does not show via landed:\n" + b);
  must((await entryOf("viatwo")).status === "finished", "V2 changed");
});

// ---- 9. A plan's slices are data ---------------------------------------------------------------------------------------------
// The planner files the slice table; the user's set approves it (P3 is optional and left out); the shepherd's handoffs are
// held to it: an unapproved slice and one whose earlier slice has not landed are refused with the reason, the first slice goes.
let plan8, shep8;
// The tracking issue (slice M6): the hub makes it from the planner's text and a checklist of the approved slices, ticks a slice when it
// has landed on green CI, and closes it when every approved slice is ticked. gh is the logging stand-in (run.sh): its log is the proof.
const ISSUE_TEXT = "The plan's slices are data the hub reads.\n\nThe hub keeps this issue: nobody ticks it by hand.";
const issueBody = () => ISSUE_TEXT + "\n\n## Slices\n\n- [ ] <!-- comebye:slice=P1 --> **P1** Store the table\n- [ ] <!-- comebye:slice=P2 --> **P2** Guard the handoffs\n\n<!-- comebye:plan=" + plan8 + " -->"; // the marker is how a repeated create finds the issue
const ghLog = () => (fs.existsSync(`${tmp}/tools/calls.jsonl`) ? fs.readFileSync(`${tmp}/tools/calls.jsonl`, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l)) : []);
const ghWrites = () => ghLog().filter((c) => c.tool === "gh" && c.args[0] === "issue" && c.args[1] !== "view");
// What the stand-in answers `gh issue view` with: the issue as it stands (the stand-in keeps no state of its own).
const serveIssue = (body, state = "OPEN") => fs.writeFileSync(`${tmp}/tools/issue-view.json`, JSON.stringify({ body, state, comments: [] }));
const showCall = (c) => console.log("     $ gh " + c.args.map((a) => (/[\s"]/.test(a) ? JSON.stringify(a) : a)).join(" ") + (c.stdin ? "   <<< (body-file)\n" + c.stdin.split("\n").map((l) => "       | " + l).join("\n") : ""));
await check("9. the stand-in planner files the plan's slice table with `comebye plan slices`; `plan show` lists each slice as proposed", async () => {
  const o = ok(cli(await coord.pane(), ["plan", "create", "--title", "Slices as data"]), "plan create");
  plan8 = o.match(/Plan (\S+) created/)[1];
  ok(cli(await coord.pane(), ["handoff", "--plan", plan8, "--role", "planner", "--host", "smoke", "--repo", repo, "--branch", "plan/slices", "--name", "planner", "--kind", "claude", "--model", "sonnet", "--brief", "-"],
    "Intent: plan the slices. File the slice table and the decision set.\n"), "handoff planner");
  const planner = new Agent("planner");
  await planner.gotPrompt(/handed this task by coord/, "its brief");
  await until(() => agentNamed("planner"), "the hub to list the planner");
  const table = { issue_text: ISSUE_TEXT, slices: [
    { id: "P1", title: "Store the table", model: "opus", hosts: ["smoke"], intent: "Keep the slices as data.", spec: "Write slices.go." },
    { id: "P2", title: "Guard the handoffs", waits_for: ["P1"], intent: "Refuse what the user did not approve." },
    { id: "P3", title: "Show it on the card", waits_for: ["P2"], optional: true, intent: "The card lists each slice." },
  ] };
  const f = ok(await planner.run(["plan", "slices", plan8, "--from", "-"], JSON.stringify(table)), "plan slices");
  must(/slice table filed \(3 slices: P1, P2, P3\)/.test(f), "plan slices said: " + f);
  const bad = await planner.run(["plan", "slices", plan8, "--from", "-"], JSON.stringify({ slices: [{ id: "P1", title: "a", waits_for: ["P2"] }, { id: "P2", title: "b", waits_for: ["P1"] }] }));
  must(bad.code !== 0 && /circle: P1 → P2 → P1/.test(bad.out), "a cycle was not refused with the reason: " + bad.out);
  const s = ok(cli(await coord.pane(), ["plan", "show", plan8]), "plan show");
  must(/slices \(approved: not yet/.test(s) && /P1  proposed  Store the table \(opus; on smoke\)/.test(s) && /P3  proposed  Show it on the card \(optional\)\n +waits for slice P2 to land/.test(s), "plan show:\n" + s);
  console.log("     " + s.trim().split("\n").join("\n     "));
  const set = { question: "Which slices do we build?", plan: plan8, decisions: [
    { id: "D1", title: "The card", options: [{ label: "Not now", detail: "leave P3 out" }, { label: "Build it", adds: ["P3"] }], recommend: 1 },
    { id: "LAND", title: "Landing", options: [{ label: "Land P1 and P2 when each is done", lands: ["P1", "P2"] }, { label: "Ask me before each landing" }], recommend: 1 },
  ] };
  const so = ok(await planner.run(["todo", "set", "create", "--from", "-", "--no-wait"], JSON.stringify(set)), "set create");
  check.set8 = so.match(/(t[0-9a-f]{10})/)[1];
  ok(await planner.run(["report", "-"], REPORT("Filed the slice table and the set.", "- none")), "planner report");
  await planner.idle();
});
await check("9. the user submits the set: the approved list is frozen (P3 left out) and the plan's size is set from it", async () => {
  serveIssue(issueBody()); // what `gh issue view` answers once the hub has made the issue
  must((await fetch(`${rawBase}/api/todos/${check.set8}/draft`, { method: "PUT", headers: J, body: JSON.stringify({ choices: { D1: { option: 1, confirmed: true }, LAND: { option: 1, confirmed: true } } }) })).status === 200, "draft");
  const r = await post(`/api/todos/${check.set8}/submit`, {});
  must(r.status === 200, "submit: " + JSON.stringify(r));
  const j = JSON.parse(ok(cli(await coord.pane(), ["plan", "show", plan8, "--json"]), "plan show --json")).plan;
  must(JSON.stringify(j.approved) === '["P1","P2"]' && j.size === 2 && j.approved_at, "approved: " + JSON.stringify({ a: j.approved, s: j.size }));
  must(JSON.stringify(j.slices.map((s) => s.state)) === '["ready","waiting","dropped"]', "states: " + JSON.stringify(j.slices.map((s) => [s.id, s.state])));
  must(j.slices[0].intent === "Keep the slices as data.", "plan show --json has no brief: " + JSON.stringify(j.slices[0]));
  shep8 = new Agent("shepherd-" + plan8);
  await until(() => agentNamed("shepherd-" + plan8), "the hub to list the shepherd");
  await shep8.gotPrompt(/Shepherd for plan/, "its brief");
});
await check("9. the shepherd hands off an unapproved slice (P3): refused, saying it is not approved and to ask the user", async () => {
  const r = await shep8.run(["handoff", "--plan", plan8, "--slice", "P3", "--host", "smoke", "--repo", repo, "--branch", "feat/p3", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Build P3.\n");
  must(r.code !== 0 && /slice P3 of plan \S+ is not approved \(approved: P1, P2\)/.test(r.out) && /Ask the user/.test(r.out), "P3: " + r.out);
  console.log("     " + r.out.trim());
});
await check("9. the shepherd hands off P2 before P1 has landed: refused, saying what it waits for", async () => {
  const r = await shep8.run(["handoff", "--plan", plan8, "--slice", "P2", "--host", "smoke", "--repo", repo, "--branch", "feat/p2", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Build P2.\n");
  must(r.code !== 0 && /slice P2 of plan \S+ still waits for: slice P1 to land/.test(r.out) && /ask the user/.test(r.out), "P2: " + r.out);
  console.log("     " + r.out.trim());
});
await check("9. the shepherd hands off P1: it goes; `plan show` and the plan card at 390px show P1 handed off, P2 waiting, P3 dropped", async () => {
  ok(await shep8.run(["handoff", "--plan", plan8, "--slice", "P1", "--host", "smoke", "--repo", repo, "--branch", "feat/p1", "--name", "p1w", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Build P1.\n"), "handoff P1");
  await new Agent("p1w").gotPrompt(/handed this task by/, "its brief");
  const s = ok(cli(await coord.pane(), ["plan", "show", plan8]), "plan show");
  must(/slices \(approved: P1, P2\)/.test(s) && /P1  handed off  Store the table/.test(s) && /P2  waiting  Guard the handoffs\n +waits for slice P1 to land\n/.test(s) && /P3  dropped  Show it on the card/.test(s), "plan show:\n" + s);
  console.log("     " + s.trim().split("\n").join("\n     "));
  await page.goto(base + "/", { waitUntil: "load" });
  const card = `#plans .plan:has(a.plan-title[data-plan="${plan8}"])`;
  // The card is a short overview: its chevron opens it, with the slice table.
  await page.waitForSelector(`${card} button.plan-chev`, { state: "visible", timeout: 15000 });
  await page.locator(`${card} button.plan-chev`).click();
  await page.waitForSelector(`${card} .plan-slices .ps-dropped`, { state: "visible", timeout: 15000 });
  const rows = await page.locator(`${card} .plan-slices .ps`).allInnerTexts();
  must(rows.length === 3 && /P1[\s\S]*handed off/.test(rows[0]) && /P2[\s\S]*Waits for slice P1 to land[\s\S]*waiting/.test(rows[1]) && /P3[\s\S]*dropped/.test(rows[2]), "card rows: " + JSON.stringify(rows));
  await page.locator(card).scrollIntoViewIfNeeded();
  await noScroll("plan card");
  await page.locator(card).screenshot({ path: `${out}/9-plan-slices-390-dark.png` });
  await page.emulateMedia({ colorScheme: "light" });
  await sleep(300);
  await page.locator(card).screenshot({ path: `${out}/9-plan-slices-390-light.png` });
  await page.emulateMedia({ colorScheme: process.env.SCHEME === "light" ? "light" : "dark" });
});
// The hub counts (M8): the plan's owner sends P1's worker back twice. The worker gets one message; the second is refused and
// the hub files one question for the user, "Slice P1 failed twice", waiting on the owner; a repeat names the open one.
await check("9. the owner sends P1's worker back twice: it gets one message, the second is refused, and one question waits in To do", async () => {
  const w = new Agent("p1w");
  const a = ok(await shep8.run(["plan", "sendback", plan8, "--slice", "P1", "--from", "-"], "CI is red: TestStore fails after the rebase.\n"), "first send-back");
  must(/Slice P1: Sent back/.test(a), "send-back said: " + a);
  await w.gotPrompt(/sends your work on slice P1 back[\s\S]*CI is red: TestStore fails/, "the send-back");
  const b = await shep8.run(["plan", "sendback", plan8, "--slice", "P1", "--from", "-"], "Now the lint check fails.\n");
  must(b.code !== 0 && /one send-back per slice/.test(b.out) && /slice P1 failed twice/.test(b.out), "second send-back: " + b.out);
  const c = await shep8.run(["plan", "sendback", plan8, "--slice", "P1", "--from", "-"], "again\n");
  const qs = (await todoList("all")).filter((t) => t.source === "hub-slice-failed");
  must(qs.length === 1 && qs[0].state === "open" && qs[0].options.length === 4, "to-dos: " + JSON.stringify(qs));
  must(c.code !== 0 && c.out.includes(qs[0].id) && /already has a question open/.test(c.out), "third send-back: " + c.out);
  const sent = (await w.prompts()).filter((p) => /sends your work on slice P1 back/.test(p));
  must(sent.length === 1, "the worker was sent back " + sent.length + " times");
  console.log("     refused: " + b.out.trim());
  console.log("     to do: " + qs[0].id + " " + JSON.stringify({ question: qs[0].question, waiting: qs[0].waiting && qs[0].waiting.name, options: qs[0].options.map((o) => o.label + (o.drops ? " [drops=" + o.drops + "]" : "")), recommend: qs[0].recommend }));
});

// The hub keeps the issue. P1 is handed off already (above); the shepherd lands it, its CI is green, the hub ticks it; then P2 the same,
// and the hub ticks it and closes the issue. The stand-in gh logs every call; nothing reaches GitHub.
let p1w = new Agent("p1w"), p2w;
const buildAndLand = async (w, slice, branch, file) => {
  const wt = WT(branch.replace("/", "-"));
  fs.writeFileSync(`${wt}/${file}`, slice + "\n");
  git(wt, "add", file); git(wt, "commit", "-qm", "add " + file);
  ok(await w.run(["report", "-"], REPORT(`Built ${slice}.`, `- ${file}`)), "report " + w.name);
  await w.idle();
  await until(async () => (await entryOf(w.name))?.status === "finished", w.name + "'s entry to be finished");
  const r = ok(await shep8.run(["land", w.name, "--note", `the user's answer lets slice ${slice} land`]), "land " + w.name);
  await shep8.idle();
  await w.gotPrompt(/the user has OKed landing/, "the land prompt");
  await w.working();
  git(wt, "fetch", "-q", "origin"); git(wt, "rebase", "-q", "origin/main");
  git(wt, "push", "-q", "origin", "HEAD:main");
  ok(await w.run(["report", "-"], REPORT(`Landed ${slice} on main.`, `- pushed ${git(wt, "rev-parse", "--short", "HEAD")} to origin main`)), "landing report " + w.name);
  await w.idle();
  const e = await until(async () => { const x = await entryOf(w.name); return x?.land_check?.state === "landed" && x?.land_check?.ci?.state === "success" && x; }, `the hub to see ${slice} landed with green CI`, 90000);
  console.log(`     ledger: ${w.name} (slice ${slice}) landing check ${e.land_check.state}, CI ${e.land_check.ci.state}`);
};
await check("9. the hub made the tracking issue when the set was submitted: the planner's text and a checklist of the approved slices (not P3), once", async () => {
  const c = await until(() => ghWrites().find((x) => x.args[1] === "create"), "the hub's `gh issue create`");
  showCall(c);
  must(c.args.includes("--repo") && c.args[c.args.indexOf("--repo") + 1] === "github.com/smoke/proj", "the repository: " + c.args.join(" "));
  must(c.stdin === issueBody(), "the issue's text:\n" + c.stdin);
  must(ghWrites().length === 1, "the hub wrote more than the create: " + JSON.stringify(ghWrites().map((x) => x.args.slice(0, 2))));
  const j = JSON.parse(ok(cli(await coord.pane(), ["plan", "show", plan8, "--json"]), "plan show --json")).plan;
  must(j.issue === "https://github.com/smoke/proj/issues/1" && j.issue_sync.own, "the plan's issue: " + JSON.stringify([j.issue, j.issue_sync]));
  const s = ok(cli(await coord.pane(), ["plan", "show", plan8]), "plan show");
  must(/issue: made and kept by the hub/.test(s), "plan show:\n" + s);
});
await check("9. P1 is built and landed by the shepherd, CI is green: the hub ticks P1 and nothing else, and does not close the issue", async () => {
  await buildAndLand(p1w, "P1", "feat/p1", "p1.txt");
  const e = await until(() => ghWrites().find((x) => x.args[1] === "edit"), "the hub's `gh issue edit`");
  showCall(e);
  must(e.stdin === issueBody().replace("- [ ] <!-- comebye:slice=P1", "- [x] <!-- comebye:slice=P1"), "the edited issue:\n" + e.stdin);
  await sleep(1500);
  must(ghWrites().map((x) => x.args[1]).join() === "create,edit", "writes: " + ghWrites().map((x) => x.args.slice(0, 2).join(" ")));
  serveIssue(e.stdin); // the issue as the hub left it
});
await check("9. P2 the same: the hub ticks it, then closes the issue with its fixed comment", async () => {
  ok(await shep8.run(["handoff", "--plan", plan8, "--slice", "P2", "--host", "smoke", "--repo", repo, "--branch", "feat/p2", "--name", "p2w", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Build P2.\n"), "handoff P2");
  p2w = new Agent("p2w");
  await p2w.gotPrompt(/handed this task by/, "its brief");
  await until(() => agentNamed("p2w"), "the hub to list the worker");
  await buildAndLand(p2w, "P2", "feat/p2", "p2.txt");
  const cl = await until(() => ghWrites().find((x) => x.args[1] === "close"), "the hub's `gh issue close`");
  const edits = ghWrites().filter((x) => x.args[1] === "edit");
  showCall(edits[1]); showCall(cl);
  must(edits.length === 2 && edits[1].stdin === issueBody().replaceAll("- [ ] <!--", "- [x] <!--"), "the second edit:\n" + edits[1]?.stdin);
  must(/Every approved slice of this plan has landed on green CI/.test(cl.args.join(" ")), "the closing comment: " + cl.args.join(" "));
  await sleep(1500);
  must(ghWrites().map((x) => x.args[1]).join() === "create,edit,edit,close", "writes: " + ghWrites().map((x) => x.args.slice(0, 2).join(" ")));
  console.log("     every gh write of the hub, in order: " + ghWrites().map((x) => "gh " + x.args.slice(0, 2).join(" ")).join(", "));
});

// The dry run: with the user's setting on, the hub records what it would have written and runs none of it.
await check("9. with `settings set --github-dry-run on` (the user's) a second plan's issue is recorded by the hub, not created: `plan show` lists the command, gh is not called", async () => {
  const agentTry = cli(await coord.pane(), ["settings", "set", "--github-dry-run", "on"]);
  must(agentTry.code !== 0, "an agent set the dry run: " + agentTry.out);
  ok(cli(null, ["settings", "set", "--github-dry-run", "on"]), "settings set (the user)");
  const before = ghWrites().length;
  const o = ok(cli(await coord.pane(), ["plan", "create", "--title", "Dry run"]), "plan create");
  const dry = o.match(/Plan (\S+) created/)[1];
  ok(cli(await coord.pane(), ["handoff", "--plan", dry, "--role", "planner", "--host", "smoke", "--repo", repo, "--branch", "plan/dry", "--name", "planner2", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Intent: plan it.\n"), "handoff planner2");
  const pl = new Agent("planner2");
  await pl.gotPrompt(/handed this task by coord/, "its brief");
  await until(() => agentNamed("planner2"), "the hub to list the planner");
  ok(await pl.run(["plan", "slices", dry, "--from", "-"], JSON.stringify({ issue_text: "Dry text.", slices: [{ id: "D1", title: "Only slice" }] })), "plan slices");
  const so = ok(await pl.run(["todo", "set", "create", "--from", "-", "--no-wait"], JSON.stringify({ question: "Go?", plan: dry, decisions: [{ id: "D1", title: "Go", options: [{ label: "Go" }, { label: "No" }], recommend: 1 }] })), "set create");
  const id = so.match(/(t[0-9a-f]{10})/)[1];
  must((await fetch(`${rawBase}/api/todos/${id}/draft`, { method: "PUT", headers: J, body: JSON.stringify({ choices: { D1: { option: 1, confirmed: true } } }) })).status === 200, "draft");
  must((await post(`/api/todos/${id}/submit`, {})).status === 200, "submit");
  const s = await until(() => { const r = ok(cli(null, ["plan", "show", dry]), "plan show"); return /github dry run: 1 command/.test(r) && r; }, "plan show to list the recorded command");
  console.log("     " + s.trim().split("\n").filter((l) => /dry run|gh issue|\|/.test(l)).join("\n     "));
  must(/gh issue create --repo github.com\/smoke\/proj --title Dry run --body-file -/.test(s) && /\| - \[ \] <!-- comebye:slice=D1 --> \*\*D1\*\* Only slice/.test(s), "plan show:\n" + s);
  await sleep(1500);
  must(ghWrites().length === before, "gh was called in dry-run: " + JSON.stringify(ghWrites().slice(before)));
  ok(cli(null, ["settings", "set", "--github-dry-run", "off"]), "settings set off");
});

// ---- 10. One landing question per slice; the user's "Land it" on the phone starts the landing by itself ---------------------------
// A plan with a running shepherd (a stand-in on smoke) and a worker on the second host for slice V3. The shepherd says the slice
// is ready (`comebye land WORKER --ready --via smoke`); the hub files the one question, a second is refused, the user taps "Land it"
// on the phone, and the hub starts the lander. The stand-in herdr's log shows that nothing was typed into the coordinator or the
// shepherd before the lander was: the answer did not travel through them.
const worker9 = new Agent("ninth", "lab");
let plan9, shep9, q9, tip9, lander9, tapLine;
const logLines = () => fs.readFileSync(`${out}/fakeherdr.log`, "utf8").split("\n").filter(Boolean);
await check("10. a plan with a running shepherd; a worker on the second host builds slice V3 and reports", async () => {
  // Earlier steps left idle agents in proj on smoke: lift the per-repository worker cap for this step (a host setting, 0 is none).
  const cur = (await get("/api/settings")).settings || {};
  const put = await fetch(rawBase + "/api/settings", { method: "PUT", headers: J, body: JSON.stringify({ ...cur, max_workers_per_repo: 0 }) });
  must(put.status === 200, "settings: " + put.status + " " + (await put.text()));
  const o = ok(cli(await coord.pane(), ["plan", "create", "--title", "One question per slice"]), "plan create");
  plan9 = (o.match(/Plan (\S+) created/) || [])[1];
  must(plan9, "plan create said: " + o);
  ok(cli(await coord.pane(), ["handoff", "--host", "smoke", "--repo", repo, "--branch", "plan/ninth", "--name", "planner9", "--kind", "claude", "--model", "sonnet", "--plan", plan9, "--role", "planner", "--brief", "-"], "Write the plan.\n"), "planner");
  const r = await post("/api/todos", { question: "How do we land the ninth slice?", kind: "decision", set: { plan: plan9, decisions: [
    { id: "D1", title: "Files", options: [{ label: "One file each" }, { label: "One file" }], recommend: 1 },
    { id: "LAND", title: "Landing", options: [{ label: "Ask me before each landing" }, { label: "Never land" }], recommend: 1 }] } });
  must(r.status === 201 || r.status === 200, "set: " + JSON.stringify(r));
  const id = (r.body.todo || r.body).id;
  const d = await fetch(rawBase + `/api/todos/${id}/draft`, { method: "PUT", headers: J, body: JSON.stringify({ choices: { D1: { option: 1, confirmed: true }, LAND: { option: 1, confirmed: true } } }) });
  must(d.status === 200, "draft: " + d.status + " " + (await d.text()));
  must((await post(`/api/todos/${id}/submit`, {})).status === 200, "submit");
  await until(() => agentNamed("shepherd-" + plan9), "the hub to list the shepherd", 30000);
  shep9 = new Agent("shepherd-" + plan9);
  await shep9.gotPrompt(/./, "its brief");
  ok(await shep9.run(["handoff", "--host", "lab", "--repo", `${tmp}/lab/code/proj`, "--branch", "feat/ninth", "--name", worker9.name, "--kind", "claude", "--model", "sonnet",
    "--plan", plan9, "--slice", "V3", "--brief", "-"], "Intent: add ninth.txt. You cannot push from this host: commit and report.\n"), "handoff ninth");
  await worker9.gotPrompt(/handed this task by/, "its brief");
  const wt = labWT("feat-ninth");
  fs.writeFileSync(`${wt}/ninth.txt`, "ninth\n");
  git(wt, "add", "ninth.txt"); git(wt, "commit", "-qm", "add ninth.txt");
  tip9 = git(wt, "rev-parse", "HEAD");
  ok(await worker9.run(["report", "-"], REPORT("Added ninth.txt; it could not be pushed from here.", "- ninth.txt")), "report ninth");
  await worker9.idle();
  await until(async () => (await entryOf("ninth"))?.status === "finished", "ninth's entry to be finished");
});
await check("10. the shepherd runs `comebye land WORKER --ready --via smoke`: the hub files the one landing question, and refuses a second naming it", async () => {
  await shep9.idle();
  await shep9.gotPrompt(/\(hub notice\).*feat\/ninth.*finished/s, "the finished notice of slice V3");
  await shep9.idle();
  const res = await shep9.run(["land", (await entryOf("ninth")).agent_id, "--ready", "--via", "smoke"]);
  console.log("     $ comebye land ninth --ready --via smoke\n     " + res.out.trim().split("\n").join("\n     "));
  must(res.code === 0 && /Asked the user to land/.test(res.out), "ready: " + res.out);
  const open = (await todoList("open")).filter((t) => t.source === "hub-landing");
  must(open.length === 1, "open landing questions: " + open.length);
  q9 = open[0];
  must(q9.land.slice === "V3" && q9.land.tip === tip9 && q9.land.via === "smoke" && q9.waiting.name === shep9.name, "the question: " + JSON.stringify({ land: q9.land, waiting: q9.waiting }));
  must(/What the report says it did/.test(q9.context) && /The hub checked itself/.test(q9.context) && /not stated|own view of the risk/.test(q9.context), "the question's context: " + q9.context);
  must(q9.options.length === 2 && JSON.stringify(q9.options[0].lands) === '["V3"]' && !q9.options[1].lands, "the options' marks: " + JSON.stringify(q9.options));
  const again = await shep9.run(["land", (await entryOf("ninth")).agent_id, "--ready"]);
  console.log("     $ comebye land ninth --ready   (again)\n     " + again.out.trim().split("\n").join("\n     "));
  must(again.code !== 0 && /already_asked/.test(again.out) && again.out.includes(q9.id), "a second question: " + again.out);
  must((await todoList("open")).filter((t) => t.source === "hub-landing").length === 1, "a second question was filed");
});
await check("10. the user opens the question on the phone and taps \"Land it\"; a lander starts on smoke by itself", async () => {
  const sel = await openItem(q9.id);
  await page.waitForSelector(`${sel}.open .td-opt[data-n="1"]`, { state: "visible", timeout: 8000 });
  await noScroll("landing question card");
  await shot("10-landing-question-390");
  tapLine = logLines().length; // everything the stand-in herdr logs from here on is after the tap
  await page.evaluate(() => { CHOICE_UNDO_MS = 300; });
  await page.locator(`#todo .td-item[data-id="${q9.id}"] .td-opt[data-n="1"]`).click();
  const a = await until(async () => (await agentsNow()).find((x) => /^lander-/.test(x.name || "") && x.name !== lander?.name), "the lander to start on smoke", 40000);
  lander9 = new Agent(a.name);
  const brief = await lander9.gotPrompt(/You are a lander/, "its brief");
  must(brief.includes(tip9) && /slice V3 of plan/.test(brief), "the lander's brief: " + brief.slice(0, 300));
  const e = await entryOf("ninth");
  must(e.status === "landing" && e.approval.tip === tip9 && e.approval.via === "smoke", "entry: " + JSON.stringify(e.approval));
  const plan = (await get("/api/plans/" + plan9)).plan;
  must(plan.land_perms.some((p) => p.slices.includes("V3") && p.todo === q9.id), "the plan has no permission for V3 from the question: " + JSON.stringify(plan.land_perms));
  await page.waitForSelector(`#todo .td-item[data-id="${q9.id}"]`, { state: "detached", timeout: 15000 }).catch(() => {});
  await shot("10-after-land-it-390");
});
await check("10. nothing was typed into the coordinator or the shepherd before the lander was; the shepherd is told afterwards what the hub did", async () => {
  const lines = logLines();
  const landerAt = lines.findIndex((l, i) => i >= tapLine && new RegExp(`prompt #\\d+ typed into ${lander9.name} .*# Lander: land`).test(l));
  must(landerAt >= 0, "the lander's brief is not in the stand-in herdr's log after the tap");
  const toThem = new RegExp(`prompt #\\d+ typed into (${coord.name}|${coord2.name}|${shep9.name}) `);
  const early = lines.map((l, i) => [l, i]).filter(([l, i]) => i >= tapLine && i < landerAt && toThem.test(l));
  console.log(`     stand-in herdr log, from the tap (line ${tapLine + 1}) to the lander's brief (line ${landerAt + 1}): ${landerAt - tapLine} lines, ${early.length} typed into a coordinator or the shepherd`);
  for (const l of lines.slice(tapLine, landerAt + 1)) console.log("     | " + l.slice(0, 190));
  must(early.length === 0, "something was typed into a coordinator or the shepherd before the lander: " + early.map(([l]) => l).join("\n"));
  const told = await shep9.gotPrompt(/\(hub relay\).*landing question/s, "the relay of the answer");
  console.log("     the shepherd was then typed: " + told.split("\n").slice(0, 3).join(" | ").slice(0, 300));
  must(/started the lander/.test(told) && /do not land this slice yourself/.test(told), "the shepherd's relay: " + told);
  const closed = await until(async () => { const t = await todoById(q9.id); return t.state === "done" && t; }, "the question to close");
  must(closed.answer.via === "app", "the answer: " + JSON.stringify(closed.answer));
  const typedToCoords = [...(await coord.prompts()), ...(await coord2.prompts())].filter((p) => p.includes(q9.id));
  must(typedToCoords.length === 0, "the coordinator was told of the landing question: " + typedToCoords[0]);
  await lander9.working(); await lander9.idle(); // let the stand-in lander rest: the run does not follow this landing to the end
});


// ---- 11. Waits are the hub's ------------------------------------------------------------------------------------------------
// Plan A has slices X1 and X2 (X2 waits for X1); plan B's table has slices that wait for A's X1 (PLAN:SLICE), a date and a hub
// release. A wrong reference is refused when the table is filed; the shepherd's handoff is refused with what the slice still waits
// for; when X1 lands, the hub types ONE "ready" notice into each owner's pane (B's Q1 and A's own X2), naming a host, and no pass follows.
let planA, planB, shepA, shepB;
const mkPlan = async (title, branch, pname, table, badTables = []) => {
  const o = ok(cli(await coord.pane(), ["plan", "create", "--title", title]), "plan create");
  const plan = o.match(/Plan (\S+) created/)[1];
  ok(cli(await coord.pane(), ["handoff", "--plan", plan, "--role", "planner", "--host", "smoke", "--repo", repo, "--branch", branch, "--name", pname, "--kind", "claude", "--model", "sonnet", "--brief", "-"],
    "Intent: plan the slices. File the slice table and the decision set.\n"), "handoff planner");
  const planner = new Agent(pname);
  await until(() => agentNamed(pname), "the hub to list the planner");
  await planner.gotPrompt(/handed this task by coord/, "its brief");
  for (const [waits, want] of badTables) {
    const bad = await planner.run(["plan", "slices", plan, "--from", "-"], JSON.stringify({ slices: [{ id: "Q1", title: "a", waits_for: waits(plan) }] }));
    must(bad.code !== 0 && want.test(bad.out), "a wrong wait was not refused with the reason: " + bad.out);
    console.log("     " + bad.out.trim());
  }
  ok(await planner.run(["plan", "slices", plan, "--from", "-"], JSON.stringify(table(plan))), "plan slices");
  const set = { question: "Which slices do we build?", plan, decisions: [{ id: "D1", title: "Go", options: [{ label: "Build all" }, { label: "Wait" }], recommend: 1 }] };
  const so = ok(await planner.run(["todo", "set", "create", "--from", "-", "--no-wait"], JSON.stringify(set)), "set create");
  const id = so.match(/(t[0-9a-f]{10})/)[1];
  ok(await planner.run(["report", "-"], REPORT("Filed the slice table and the set.", "- none")), "planner report");
  await planner.idle();
  must((await fetch(`${rawBase}/api/todos/${id}/draft`, { method: "PUT", headers: J, body: JSON.stringify({ choices: { D1: { option: 1, confirmed: true } } }) })).status === 200, "draft");
  must((await post(`/api/todos/${id}/submit`, {})).status === 200, "submit");
  await until(() => agentNamed("shepherd-" + plan), "the hub to list the shepherd");
  const shep = new Agent("shepherd-" + plan);
  await shep.gotPrompt(/Shepherd for plan/, "its brief");
  return { plan, shep };
};
await check("11. plan A (X1, then X2) and plan B (waits for A's X1 by PLAN:SLICE, a date and a release); wrong references are refused with the reason", async () => {
  // Step 10 left its landing unfinished and the hub lands one slice at a time: the stand-in lander ends it, as step 8's does.
  {
    const wt9 = `${tmp}/worktrees/proj/${(await entryOf(lander9.name)).branch.replace("/", "-").replace("/", "-")}`;
    await lander9.working();
    git(wt9, "fetch", "-q", labWT("feat-ninth"), "feat/ninth");
    git(wt9, "reset", "-q", "--hard", tip9);
    git(wt9, "fetch", "-q", "origin"); git(wt9, "rebase", "-q", "origin/main");
    git(wt9, "push", "-q", "origin", "HEAD:main");
    ok(await lander9.run(["report", "-"], REPORT("Landed slice V3 on main.", "- pushed ninth.txt")), "lander report");
    await lander9.idle();
    await until(async () => (await entryOf("ninth"))?.land_check?.state === "landed", "the hub to see V3 landed", 60000);
  }
  ({ plan: planA, shep: shepA } = await mkPlan("Waits A", "plan/waits-a", "plannera", () => ({ slices: [
    { id: "X1", title: "The base", hosts: ["smoke"], intent: "Land first." },
    { id: "X2", title: "After the base", waits_for: ["X1"], hosts: ["smoke"], intent: "Then this." },
  ] })));
  ({ plan: planB, shep: shepB } = await mkPlan("Waits are the hub's", "plan/waits-b", "plannerb", (me) => ({ slices: [
    { id: "Q1", title: "Build on the base", waits_for: [planA + ":X1"], not_before: "2026-01-01", hosts: ["smoke"], intent: "Start once A's X1 landed." },
    { id: "Q2", title: "After the freeze", not_before: "2030-01-01", hosts: ["smoke"], intent: "Not before the date." },
    { id: "Q3", title: "After a soak", hub_runs: { version: "v1.0.0", days: 7 }, hosts: ["smoke"], intent: "After the hub ran v1.0.0 for a week." },
  ] }), [[() => [planA + ":X9"], /has no slice X9/], [(me) => [me + ":Q1"], /without the plan/], [() => ["nope:Q1"], /there is no plan nope/]]));
  const s = ok(cli(await coord.pane(), ["plan", "show", planB]), "plan show");
  must(/Q1  waiting/.test(s) && /waits for slice X1 of plan \S+ to land \(Waits A\)/.test(s) && /met: the date 1 Jan 2026/.test(s) && /Q2  waiting[^\n]*\n +waits for the date 1 Jan 2030/.test(s) && /Q3  waiting[^\n]*\n +waits for the hub to have run v1\.0\.0 or newer for 7 days/.test(s), "plan show:\n" + s);
  console.log("     " + s.trim().split("\n").join("\n     "));
  await page.goto(base + "/", { waitUntil: "load" });
  const card = `#plans .plan:has(a.plan-title[data-plan="${planB}"])`;
  await page.waitForSelector(`${card} button.plan-chev`, { state: "visible", timeout: 15000 });
  await page.locator(`${card} button.plan-chev`).click();
  await page.waitForSelector(`${card} .plan-slices .ps-waiting`, { state: "visible", timeout: 15000 });
  const rows = await page.locator(`${card} .plan-slices .ps`).allInnerTexts();
  must(rows.length === 3 && /Q1[\s\S]*Waits for slice X1 of plan[\s\S]*waiting/.test(rows[0]) && /Q2[\s\S]*1 Jan 2030/.test(rows[1]) && /Q3[\s\S]*v1\.0\.0 or newer for 7 days/.test(rows[2]), "card rows: " + JSON.stringify(rows));
  await page.locator(card).scrollIntoViewIfNeeded();
  await noScroll("plan card with waits");
  await page.locator(card).screenshot({ path: `${out}/11-waits-390-dark.png` });
  await page.emulateMedia({ colorScheme: "light" });
  await sleep(300);
  await page.locator(card).screenshot({ path: `${out}/11-waits-390-light.png` });
  await page.emulateMedia({ colorScheme: process.env.SCHEME === "light" ? "light" : "dark" });
});
await check("11. the shepherd hands off Q1 while A's X1 has not landed: refused, saying what it still waits for", async () => {
  const r = await shepB.run(["handoff", "--plan", planB, "--slice", "Q1", "--host", "smoke", "--repo", repo, "--branch", "feat/q1", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Build Q1.\n");
  must(r.code !== 0 && /slice Q1 of plan \S+ still waits for: slice X1 of plan \S+ to land/.test(r.out) && !/the date 1 Jan 2026/.test(r.out), "Q1: " + r.out);
  console.log("     " + r.out.trim());
});
await check("11. X1 of plan A lands: the hub tells each owner once that the slice is ready (Q1 of plan B, X2 of plan A), naming a host, and sends no pass", async () => {
  ok(await shepA.run(["handoff", "--plan", planA, "--slice", "X1", "--host", "smoke", "--repo", repo, "--branch", "feat/x1", "--name", "xw", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Build X1.\n"), "handoff X1");
  const w = new Agent("xw");
  await until(() => agentNamed("xw"), "the hub to list xw");
  await w.gotPrompt(/handed this task by/, "its brief");
  const wt = WT("feat-x1");
  fs.writeFileSync(`${wt}/x1.txt`, "x1\n");
  git(wt, "add", "x1.txt"); git(wt, "commit", "-qm", "add x1.txt");
  ok(await w.run(["report", "-"], REPORT("Added x1.txt.", "- x1.txt")), "xw report");
  await w.idle();
  await until(async () => (await entryOf("xw"))?.status === "finished", "xw's entry to be finished");
  // The coordinator relays the landing (a shepherd lands only what an answer allowed); the worker is told to push.
  ok(cli(await coord.pane(), ["land", (await entryOf("xw")).agent_id, "--note", "the user said land X1"]), "land xw");
  await w.gotPrompt(/the user has OKed landing/, "the land prompt");
  await w.working();
  git(wt, "fetch", "-q", "origin"); git(wt, "rebase", "-q", "origin/main");
  git(wt, "push", "-q", "origin", "HEAD:main");
  await w.idle();
  await shepA.idle(); await shepB.idle(); // the shepherds sleep: the notice is typed into an idle pane
  await until(async () => (await entryOf("xw"))?.land_check?.state === "landed", "the hub to see X1 landed", 60000);
  const q1 = await shepB.gotPrompt(/slice Q1 of plan \S+ .*is ready/, "the ready notice for Q1", 30000);
  await shepA.idle(); // its turn on the landing notice ended
  await shepA.gotPrompt(/slice X2 of plan \S+ .*is ready/, "the ready notice for X2", 30000);
  must(/Host smoke is up/.test(q1) && /handoff --plan \S+ --slice Q1/.test(q1), "Q1's notice: " + q1);
  await shepA.idle(); await shepB.idle();
  await sleep(25000); // two more ticks of the hub's clock
  const count = async (a, re) => (await a.prompts()).filter((p) => re.test(p)).length;
  must(await count(shepB, /slice Q1 of plan \S+ .*is ready/) === 1 && await count(shepA, /slice X2 of plan \S+ .*is ready/) === 1, "a ready notice was typed more than once");
  must(await count(shepB, /Run one pass now/) === 0 && await count(shepA, /Run one pass now/) === 0, "a pass followed a ready notice");
  const v = ok(cli(null, ["version", "--hub"]), "version --hub");
  console.log("     " + q1.replace(/\n/g, " ").slice(0, 400) + "\n     $ comebye version --hub\n     " + v.trim().split("\n").join("\n     "));
  const s = ok(cli(await coord.pane(), ["plan", "show", planB]), "plan show");
  must(/Q1  ready/.test(s) && /Q2  waiting/.test(s), "plan show after the landing:\n" + s);
});

// ---- 12. A dead shepherd is noticed, and done means landed --------------------------------------------------------------------
// Plan C has slices Y1 and Y2. Its shepherd hands off Y1 and its pane is closed: the hub gives the plan back to the coordinator, tells
// it once and offers the user a new shepherd. The coordinator hands off Y2, whose pane is closed too (told once), and then again. The
// user starts a new shepherd from the to-do. The plan reads built after the last report and done only after the last landing.
let planC, shepC, shepC2, goneItem;
const planJSON = async () => JSON.parse(ok(cli(await coord.pane(), ["plan", "show", planC, "--json"]), "plan show --json")).plan;
const cardC = () => `#plans .plan:has(a.plan-title[data-plan="${planC}"])`;
// The plan card, closed and opened, dark and light, at phone width.
const cardShots = async (tag, expect) => {
  for (const scheme of ["dark", "light"]) {
    await page.emulateMedia({ colorScheme: scheme });
    await page.goto(base + "/", { waitUntil: "load" });
    await page.waitForSelector(`${cardC()} button.plan-chev`, { state: "visible", timeout: 30000 });
    if ((await page.locator(`${cardC()} .plan-slices .ps`).first().isVisible().catch(() => false))) await page.locator(`${cardC()} button.plan-chev`).click();
    await page.locator(cardC()).scrollIntoViewIfNeeded();
    const closed = await page.locator(cardC()).innerText();
    must(expect.test(closed), `the closed card (${tag}): ${closed}`);
    await noScroll("plan card " + tag);
    await page.locator(cardC()).screenshot({ path: `${out}/12-${tag}-closed-390-${scheme}.png` });
    await page.locator(`${cardC()} button.plan-chev`).click();
    await page.waitForSelector(`${cardC()} .plan-slices .ps`, { state: "visible", timeout: 15000 });
    await noScroll("opened plan card " + tag);
    await page.locator(cardC()).screenshot({ path: `${out}/12-${tag}-opened-390-${scheme}.png` });
    if (scheme === "light") console.log(`     card (${tag}): ` + (await page.locator(cardC()).innerText()).replace(/\n+/g, " | "));
  }
  await page.emulateMedia({ colorScheme: process.env.SCHEME === "light" ? "light" : "dark" });
};
const startWorker = async (slice, name, branch, by = coord) => {
  ok(cli(await by.pane(), ["handoff", "--plan", planC, "--slice", slice, "--host", "smoke", "--repo", repo, "--branch", branch, "--name", name, "--kind", "claude", "--model", "sonnet", "--brief", "-"], `Build ${slice}.\n`), "handoff " + name);
  const w = new Agent(name);
  await until(() => agentNamed(name), "the hub to list " + name);
  await w.gotPrompt(/handed this task by/, "its brief");
  return w;
};
const reportWork = async (w, branch, file) => {
  const wt = WT(branch.replace("/", "-"));
  fs.writeFileSync(`${wt}/${file}`, file + "\n");
  git(wt, "add", file); git(wt, "commit", "-qm", "add " + file);
  ok(await w.run(["report", "-"], REPORT(`Added ${file}.`, `- ${file}`)), "report " + w.name);
  await w.idle();
  await until(async () => (await entryOf(w.name))?.status === "finished", w.name + "'s entry to be finished");
};
const landWork = async (w, branch) => {
  await w.idle();
  ok(cli(await coord.pane(), ["land", (await entryOf(w.name)).agent_id, "--note", "the user said land it"]), "land " + w.name);
  await w.gotPrompt(/the user has OKed landing/, "the land prompt", 40000);
  await w.working();
  const wt = WT(branch.replace("/", "-"));
  git(wt, "fetch", "-q", "origin"); git(wt, "rebase", "-q", "origin/main");
  git(wt, "push", "-q", "origin", "HEAD:main");
  ok(await w.run(["report", "-"], REPORT("Landed on main.", "- pushed")), "landing report " + w.name);
  await w.idle();
  await until(async () => { const x = await entryOf(w.name); return x?.land_check?.state === "landed" && x?.land_check?.ci?.state === "success"; }, w.name + " landed with green CI", 90000);
};
// The coordinator's turns end while the hub waits to type a notice: a stand-in stays "working" until told otherwise.
const coordGets = (re, what) => until(async () => { await coord.idle(); return (await coord.prompts()).find((p) => re.test(p)); }, "coord to be typed " + what, 150000);
const toldCoord = async (re) => (await coord.prompts()).filter((p) => re.test(p)).length;
const hubLog = (re) => fs.readFileSync(`${out}/comebye.log`, "utf8").split("\n").filter((l) => re.test(l));
let y1;
await check("12. the shepherd's pane is closed: the plan is back with the coordinator, who is told once, and one to-do offers a new shepherd", async () => {
  // The stand-in's earlier agents are at rest; this plan's own count against the per-repository cap, lifted in step 10.
  ({ plan: planC, shep: shepC } = await mkPlan("A shepherd that dies", "plan/dies", "plannerc", () => ({ slices: [
    { id: "Y1", title: "The first half", hosts: ["smoke"], intent: "One half." },
    { id: "Y2", title: "The second half", hosts: ["smoke"], intent: "The other." },
  ] })));
  ok(await shepC.run(["handoff", "--plan", planC, "--slice", "Y1", "--host", "smoke", "--repo", repo, "--branch", "feat/y1", "--name", "y1w", "--kind", "claude", "--model", "sonnet", "--brief", "-"], "Build Y1.\n"), "handoff Y1");
  y1 = new Agent("y1w");
  await until(() => agentNamed("y1w"), "the hub to list y1w");
  await y1.gotPrompt(/handed this task by/, "its brief");
  await y1.working();
  await cardShots("building", /Building · 0 of 2 landed/);
  await coord.idle();
  await rpc("pane.close", { pane_id: await shepC.pane() });
  const told = await coordGets(/the shepherd of plan "A shepherd that dies"[^\n]*is gone without a report/, "the hand-back notice");
  console.log("     the coordinator was typed: " + told.split("\n")[0]);
  goneItem = await until(async () => (await todoList("open")).find((t) => t.source === "hub-shepherd-gone"), "the to-do offering a new shepherd", 30000);
  console.log("     to do: " + goneItem.id + " " + goneItem.question + "\n       " + goneItem.context.split("\n").join("\n       "));
  const j = await planJSON();
  must(!j.shepherd && j.shepherd_gone?.todo === goneItem.id, "the plan: " + JSON.stringify({ s: j.shepherd, g: j.shepherd_gone }));
  const s = ok(cli(await coord.pane(), ["plan", "show", planC]), "plan show");
  must(/shepherd gone: shepherd-\S+; the plan is back with its coordinator/.test(s), "plan show:\n" + s);
  for (const scheme of ["light", "dark"]) {
    await page.emulateMedia({ colorScheme: scheme });
    const sel = await openItem(goneItem.id);
    await page.waitForSelector(`${sel}.open .td-opt[data-n="1"]`, { state: "visible", timeout: 8000 });
    await noScroll("shepherd-gone to-do");
    await page.locator(sel).screenshot({ path: `${out}/12-todo-390-${scheme}.png` });
  }
});
await check("12. the coordinator may hand off again; that worker's pane is closed: it is told once, and hands the slice to a fresh worker", async () => {
  await coord.idle();
  const dead = await startWorker("Y2", "y2dead", "feat/y2");
  await dead.working();
  await coord.idle();
  await rpc("pane.close", { pane_id: await dead.pane() });
  const told = await coordGets(/the worker of slice Y2 of plan \S+ .*is gone without a report/, "the dead worker notice");
  console.log("     the coordinator was typed: " + told.split("\n")[0].slice(0, 300));
  await coord.idle();
  await sleep(25000); // more looks of the hub
  must(await toldCoord(/the worker of slice Y2 of plan/) === 1, "the dead worker was told more than once");
  must(await toldCoord(/the shepherd of plan "A shepherd that dies"/) === 1, "the hand-back was told more than once");
  must((await todoList("all")).filter((t) => t.source === "hub-shepherd-gone").length === 1, "more than one to-do");
});
let y2;
await check("12. the user taps \"Start a new shepherd\": one starts on its own branch, told where the plan stands", async () => {
  await coord.idle();
  y2 = await startWorker("Y2", "y2w", "feat/y2b");
  await cardShots("gone", /Building · 0 of 2 landed[\s\S]*shepherd gone/);
  await openItem(goneItem.id);
  await page.evaluate(() => { CHOICE_UNDO_MS = 300; });
  await page.locator(`#todo .td-item[data-id="${goneItem.id}"] .td-opt[data-n="1"]`).click();
  await until(() => agentNamed(`shepherd-${planC}-2`), "the hub to list the new shepherd", 40000);
  shepC2 = new Agent(`shepherd-${planC}-2`);
  const brief = await shepC2.gotPrompt(/Shepherd for plan/, "its brief");
  must(/## Where the plan stands/.test(brief) && /Y1/.test(brief) && /Y2/.test(brief), "the rebuilt brief: " + brief);
  console.log("     " + brief.slice(brief.indexOf("## Where the plan stands")).split("\n").slice(0, 30).join("\n     "));
  const e = await entryOf(`shepherd-${planC}-2`);
  must(e.branch === `shepherd/${planC}-2`, "its branch: " + e.branch);
  await until(async () => !(await planJSON()).shepherd_gone, "the plan to forget the dead shepherd", 40000);
  await shepC2.idle();
});
await check("12. a worker stops without a report and its pane is closed: the plan reads building until a fresh worker reports", async () => {
  const phaseIs = async (want, what) => {
    const j = await until(async () => { const j = await planJSON(); return j.phase === want && j; }, `the plan to read ${want} ${what}`, 150000);
    const y = j.slices.find((s) => s.id === "Y2");
    console.log(`     plan show ${what}: phase ${j.phase}, Y2 ${y.state}${y.worker_gone ? ", no worker" : ""}`);
    return y;
  };
  await reportWork(y1, "feat/y1", "y1.txt");
  await y2.working();
  await y2.idle();
  await until(async () => (await entryOf("y2w"))?.status === "finished", "y2w, stopped, to be finished");
  must((await phaseIs("built", "while y2w is still there, its last reply taken")).state === "reported", "Y2 is not reported");
  await shepC2.idle();
  await rpc("pane.close", { pane_id: await y2.pane() });
  const gone = await phaseIs("building", "after y2w's pane is closed");
  must(gone.state === "handed_off" && gone.worker_gone, "Y2: " + JSON.stringify(gone));
  await cardShots("no-report", /Building · 0 of 2 landed[\s\S]*1 with no worker/);
  await shepC2.idle();
  y2 = await startWorker("Y2", "y2c", "feat/y2c", shepC2);
  must((await phaseIs("building", "while the fresh y2c works")).state === "handed_off", "Y2 is not handed off");
  await reportWork(y2, "feat/y2c", "y2.txt");
  await phaseIs("built", "after y2c reports");
});
await check("12. both slices are reported: the plan reads built; after one landing still built; done only after the last", async () => {
  const built = await until(async () => { const j = await planJSON(); return j.phase === "built" && j; }, "the plan to read built", 30000);
  must(built.state === "open", "state: " + built.state);
  await cardShots("built", /Built · 0 of 2 landed/);
  await landWork(y1, "feat/y1");
  const half = await planJSON();
  must(half.phase === "built" && half.state === "open", "after one landing: " + half.phase + " " + half.state);
  await cardShots("built-half", /Built · 1 of 2 landed/);
  await landWork(y2, "feat/y2c");
  await until(async () => (await planJSON()).phase === "done", "the plan to be done", 30000);
  await until(async () => !(await todoList("open")).some((t) => t.source === "hub-shepherd-gone"), "no to-do about the shepherd left open", 30000);
  await cardShots("done", /Done · 2 of 2 landed/);
});
await check("12. the new shepherd reports: the hub ends its loop", async () => {
  must((await entryOf(`shepherd-${planC}-2`)).loop, "it had no loop");
  ok(await shepC2.run(["report", "-"], REPORT("Both slices landed.", "- none")), "shepherd report");
  await shepC2.idle();
  await until(async () => !(await entryOf(`shepherd-${planC}-2`)).loop, "the loop to be cleared", 40000);
  console.log("     hub log:\n     " + hubLog(new RegExp("plan " + planC + ":")).join("\n     "));
});

await check("the browser run was clean: no page errors", async () => { must(pageErrors.length === 0, pageErrors.join("; ")); });
await check("the browser run was clean: no failed loads and no console errors from the app", async () => {
  // Two things are expected and are not the app's fault: this Chrome does not know the CSP directive 'webrtc' the app sends on
  // purpose (the starters check tolerates it the same way), and the transcript index has no session for the helper that Chat
  // about this just started (404 on /api/recall/sessions/...). A load that failed is told apart by its URL (failedLoads).
  const loads = failedLoads.filter((l) => !/^404 GET \/api\/recall\/sessions\//.test(l));
  const bad = consoleErrors.filter((t) => !/Unrecognized Content-Security-Policy directive 'webrtc'/.test(t) && !/^Failed to load resource/.test(t));
  must(loads.length === 0 && bad.length === 0, `failed loads: ${loads.join(", ") || "none"}; console errors: ${bad.slice(0, 5).join("; ") || "none"}`);
});

await browser.close();
const bad = results.filter((r) => !r.ok).length;
console.log(`day: ${results.length - bad}/${results.length} passed`);
process.exit(bad ? 1 : 0);
