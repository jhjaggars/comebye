// To-dos link back to the agents they name (proposed_by, internal/server/proposer.go): one link per agent, the agent the item
// waits on, else the one that proposed it; both only when they differ. The hub's ledger was written by planfix.mjs and its
// todo.json and roles.json by this script (seed) before it started (run.sh): the planner fix-detail-menu runs on fx3:p1, and
// plan-cache (fx97:p9) is gone. Through the real CLI, the planner reports (the hub files its decisions as a set, then one more
// as a single item), files an action of its own and a Page review; the coordinator files a set for the plan (nothing waits)
// and an item that waits on the planner. Checks, at each width:
//   - an item the planner waits on itself: one link (Waiting), which opens its session (Open session stays, as on main);
//   - the hub's report decisions, single and set (list, phone steps): one link, the worker, not the hub;
//   - a gone agent: an item that waits on it links its transcript, and so does one only proposed by it (no Waiting);
//   - a coordinator's item that waits on the worker: Waiting the worker and From the coordinator;
//   - the plan focus's Decide panel (From, nothing waits) and the split review mode (the meta line).
//
//   node proposer.mjs seed STATE_DIR HOST    (before the hub starts)
//   node proposer.mjs BASE OUT_DIR           (env: COMEBYE_BIN, COMEBYE_STATE_DIR, SCHEME, WIDTHS)
import { launch } from "./lib.mjs";
import { PLAN_LIVE, PLANNER_LIVE, PLANNER_GONE, PLANNER_PANE } from "./planfix.mjs";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export const GONE_ID = "t9a9e000001"; // seeded: proposed by a gone agent, nothing waits
export const GONE_WAIT_ID = "t9a9e000002"; // seeded: waits on a gone agent
const PLANNER_NAME = "fix-detail-menu", COORD_PANE = "fx4:p1";

if (process.argv[2] === "seed") {
  const [dir, host] = process.argv.slice(3);
  const now = new Date().toISOString();
  // An item from before proposers were recorded: only created_by_id names the agent, and the handoff link its work.
  const it = { id: GONE_ID, question: "Keep the old cache layer behind a flag?", kind: "decision", state: "open", created_at: now, updated_at: now,
    created_by: `plan-cache (${host}/fx97:p9)`, created_by_id: `${host}/fx97:p9`, source: "agent",
    options: [{ label: "Keep it" }, { label: "Remove it" }], links: [{ label: "Transcript", handoff: PLANNER_GONE, kind: "transcript" }] };
  fs.mkdirSync(dir, { recursive: true });
  // An item that waits on the gone agent (its own question): Waiting links the transcript.
  const it2 = { ...it, id: GONE_WAIT_ID, question: "Drop the cache warm-up cron?", waiting: { id: `${host}/fx97:p9`, name: "plan-cache" } };
  fs.writeFileSync(path.join(dir, "todo.json"), JSON.stringify({ version: 1, items: [it, it2] }));
  // The fixture coordinator lab (fx4:p1) is the coordinator: it may file an item that waits on a worker.
  fs.writeFileSync(path.join(dir, "roles.json"), JSON.stringify({ [`${host}/${COORD_PANE}`]: { role: "coordinator", name: "lab", at: now, main: true } }));
  console.log(`proposer fixtures: ${GONE_ID} (proposer gone) in ${dir}/todo.json`);
  process.exit(0);
}

const [base, out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, stateDir = process.env.COMEBYE_STATE_DIR;
if (!bin || !stateDir) { console.error("proposer.mjs: set COMEBYE_BIN and COMEBYE_STATE_DIR"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
const dark = process.env.SCHEME !== "light";
const tag0 = dark ? "dark" : "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "proposer-ui-"));

// cli runs comebye as the agent in pane; input is its stdin.
function cli(pane, args, input) {
  return execFileSync(bin, args, { input, env: { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: pane }, encoding: "utf8" });
}
const idIn = (s) => { const m = s.match(/\bt[0-9a-f]{10}\b/); if (!m) throw new Error("no to-do id in: " + s); return m[0]; };
const todosAll = async () => (await (await fetch(base + "/api/todos?state=all")).json()).todos;

const results = [];
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
async function until(page, fn, arg, opts = {}) {
  const end = Date.now() + (opts.timeout || 8000);
  for (;;) {
    if (await page.evaluate(fn, arg)) return;
    if (Date.now() > end) throw new Error("timed out waiting for " + String(fn).slice(0, 140));
    await page.waitForTimeout(50);
  }
}

// The items, filed once through the real CLI (the report first: it folds the worker's own open decisions into what it files).
const ids = {};
await check("the items are filed through the CLI", async () => {
  cli(PLANNER_PANE, ["report", "-"], "## Summary\nWrote the cache plan.\n\n## Changes\n- docs/plan.md\n\n## Verification\nVerified live: none\nUnit tests only: none\nNot verified: none\n\n## Follow-ups\nNone.\n\n## Decisions for the user\n1. Which store backs the cache?\n   1. Redis - one more service\n   2. SQLite - on disk\n   Recommend: 2\n2. Ship the warm-up job now?\n   1. Yes\n   2. Later\n");
  cli(PLANNER_PANE, ["report", "-"], "## Summary\nOne more thing.\n\n## Changes\n- docs/plan.md\n\n## Verification\nVerified live: none\nUnit tests only: none\nNot verified: none\n\n## Follow-ups\nNone.\n\n## Decisions for the user\n1. Keep the old metrics names?\n   1. Keep\n   2. Rename\n   Recommend: 1\n");
  const all = await todosAll();
  const rep = all.filter((t) => t.source === "hub-report");
  ids.set = rep.find((t) => t.set) && rep.find((t) => t.set).id;
  ids.rep = rep.find((t) => !t.set) && rep.find((t) => !t.set).id;
  if (!ids.set || !ids.rep) throw new Error("report items: " + JSON.stringify(rep.map((t) => [t.id, t.question, !!t.set])));
  // An action, not a decision: the report's open decision is the planner's one decision (a second goes in a set).
  ids.own = idIn(cli(PLANNER_PANE, ["todo", "add", "Sign claude in on the build host so the cache job can run", "--kind", "action"]));
  const sf = path.join(work, "set.json");
  fs.writeFileSync(sf, JSON.stringify({ question: "Plan focus: 2 decisions", plan: PLAN_LIVE, decisions: [
    { id: "D1", title: "Where the focus lives", recommend: 1, options: [{ label: "A tab beside the chat" }, { label: "A screen of its own" }] },
    { id: "D2", title: "Who opens the issue", recommend: 1, options: [{ label: "The shepherd" }, { label: "The coordinator" }] }] }));
  ids.plan = idIn(cli(COORD_PANE, ["todo", "set", "create", "--from", sf, "--no-wait"]));
  const pg = path.join(work, "demo.html");
  fs.writeFileSync(pg, `<!doctype html><html><head><meta charset="utf-8"><title>Cache demo</title></head><body style="font:20px system-ui;margin:24px"><h1>Cache demo</h1><p>Before and after.</p></body></html>`);
  cli(PLANNER_PANE, ["publish", pg, "--title", "Cache demo", "--review", "the cache slice"]);
  ids.review = (await todosAll()).find((t) => t.kind === "review" && t.state === "open").id;
  ids.coord = idIn(cli(COORD_PANE, ["todo", "add", "Is the cache plan still wanted?", "--kind", "decision", "--option", "Yes", "--option", "No", "--waiting", (await todosAll()).find((t) => t.id === ids.own).waiting.id]));
  ids.gone = GONE_ID;
  ids.goneWait = GONE_WAIT_ID;
  const byId = Object.fromEntries((await todosAll()).map((t) => [t.id, t]));
  for (const [k, id] of Object.entries(ids)) {
    const p = byId[id] && byId[id].proposed_by;
    if (!p) throw new Error(`${k} ${id}: no proposed_by`);
    if (k === "plan" && p.id.endsWith("/" + COORD_PANE)) continue;
    if (k === "gone" || k === "goneWait" ? !p.gone || !p.derived || p.handoff !== PLANNER_GONE : p.gone) throw new Error(`${k} ${id}: proposed_by ${JSON.stringify(p)}`);
    if (k === "set" || k === "rep") { if (p.handoff !== PLANNER_LIVE || p.name !== PLANNER_NAME) throw new Error(`${k}: proposed_by ${JSON.stringify(p)}`); }
  }
});

for (const width of (process.env.WIDTHS || "390,1280").split(",").map(Number)) {
  const phone = width < 500, tag = `${width}px ${tag0}`, shot = (n) => `${out}/proposer-${width}-${tag0}-${n}.png`;
  const { browser, page } = await launch({ width, height: phone ? 844 : 800, dark, bypassCSP: false });
  page.setDefaultTimeout(8000);
  const errs = [];
  page.on("pageerror", (e) => errs.push(String(e)));
  const cold = async (hash) => { await page.goto("about:blank"); await page.goto(base + "/" + hash, { waitUntil: "load" }); };
  const noOverflow = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1);
  // from: what the open item shows: its From links (text, href, gone) and whether it has an Open session button.
  const from = (scope, id) => page.evaluate(([sc, id]) => {
    const its = [...document.querySelectorAll(`${sc} .td-item[data-id="${id}"]`)];
    const vis = (e) => !!(e.offsetWidth || e.offsetHeight);
    const all = (sel) => its.flatMap((it) => [...it.querySelectorAll(sel)]).filter(vis);
    return { links: all(".td-alink").map((a) => ({ role: a.dataset.role, text: a.textContent.trim(), href: a.getAttribute("href"), gone: a.classList.contains("gone") })),
      open: all(".td-open").length };
  }, [scope, id]);
  const openItem = async (id) => {
    await cold("#/todo/" + id);
    await page.waitForSelector(`.td-item[data-id="${id}"] .td-panel .td-alink`, { state: "attached", timeout: 15000 });
    await until(page, (id) => [...document.querySelectorAll(`.td-item[data-id="${id}"] .td-alink`)].some((e) => e.offsetWidth), id);
  };
  // want: every visible agent link has this role and names this agent; and the number of Open session buttons (one, as on main:
  // the link goes to the agent, the button to its session with the prompt focused; greyed when it has gone).
  const want = (f, role, text, { gone = false, open = 1 } = {}) => {
    if (!f || !f.links.length) throw new Error("no agent link: " + JSON.stringify(f));
    if (!f.links.every((l) => l.role === role && l.text.includes(text) && l.gone === gone)) throw new Error(`agent links ${JSON.stringify(f.links)}, want only ${role} "${text}"${gone ? " (gone)" : ""}`);
    if (f.open !== open) throw new Error(`${f.open} Open session buttons, want ${open}`);
  };
  try {
    await check(`${tag}: an item the agent waits on itself: one link, and it opens the session`, async () => {
      await openItem(ids.own);
      const f = await from("", ids.own);
      want(f, "Waiting", PLANNER_NAME);
      if (!f.links[0].href.startsWith("#/agent/")) throw new Error("href " + f.links[0].href);
      if (!(await noOverflow())) throw new Error("the page scrolls sideways");
      await page.screenshot({ path: shot("live") });
      await page.locator(`.td-item[data-id="${ids.own}"] .td-alink:visible`).first().click();
      await until(page, (pane) => location.hash.endsWith(encodeURIComponent(pane)), PLANNER_PANE);
      await until(page, () => document.activeElement && document.activeElement.id === "prompt-text");
    });

    await check(`${tag}: waiting on a gone agent links its transcript and says so`, async () => {
      await openItem(ids.goneWait);
      const f = await from("", ids.goneWait);
      want(f, "Waiting", "plan-cache", { gone: true });
      if (f.links[0].href !== "#/search/for?ledger=" + PLANNER_GONE || !f.links[0].text.includes("gone, open transcript")) throw new Error(JSON.stringify(f.links));
      await page.screenshot({ path: shot("gonewait") });
      await page.locator(`.td-item[data-id="${ids.goneWait}"] .td-alink:visible`).first().click();
      await until(page, () => location.hash.startsWith("#/search/"));
    });

    await check(`${tag}: proposed by a gone agent, nothing waiting: From links its transcript (an item from before proposers were recorded)`, async () => {
      await openItem(ids.gone);
      const f = await from("", ids.gone);
      want(f, "From", "plan-cache", { gone: true });
      if (f.links[0].href !== "#/search/for?ledger=" + PLANNER_GONE) throw new Error(JSON.stringify(f.links));
      await page.screenshot({ path: shot("gone") });
    });

    await check(`${tag}: the hub's report decision links the worker once`, async () => {
      await openItem(ids.rep);
      want(await from("", ids.rep), "Waiting", PLANNER_NAME);
      await page.screenshot({ path: shot("report") });
    });

    await check(`${tag}: the report's decision set links the worker once${phone ? " on the phone's steps" : ""}`, async () => {
      await openItem(ids.set);
      want(await from("", ids.set), "Waiting", PLANNER_NAME);
      if (phone && !(await page.locator(`.td-item[data-id="${ids.set}"] .ds-dots`).count())) throw new Error("not the stepper");
      if (!(await noOverflow())) throw new Error("the page scrolls sideways");
      await page.screenshot({ path: shot("set") });
    });

    await check(`${tag}: the coordinator's item that waits on the worker links both`, async () => {
      await openItem(ids.coord);
      const f = await from("", ids.coord);
      const w = f.links.filter((l) => l.role === "Waiting"), fr = f.links.filter((l) => l.role === "From");
      if (!w.length || !fr.length || !w.every((l) => l.text.includes(PLANNER_NAME)) || !fr.every((l) => l.text.includes("lab")) || f.links.some((l) => l.gone) || f.open !== 1) throw new Error(JSON.stringify(f));
      await page.screenshot({ path: shot("coord") });
    });

    await check(`${tag}: the plan focus's Decide panel links the coordinator (nothing waits)`, async () => {
      await cold("#/plan/" + PLAN_LIVE);
      await page.waitForSelector("#sp .pf-title", { state: "visible", timeout: 15000 });
      await page.locator('#sp [data-pf-part="decide"]').click();
      await until(page, (id) => [...document.querySelectorAll(`#sp .pf-dec .td-item[data-id="${id}"] .td-alink`)].some((e) => e.offsetWidth), ids.plan);
      // Open plan is hidden inside that plan's own focus (#151), so no open button shows here.
      want(await from("#sp .pf-dec", ids.plan), "From", "lab", { open: 0 });
      await page.screenshot({ path: shot("planfocus") });
    });

    await check(`${tag}: the split review mode links the worker`, async () => {
      await cold("#/todo/" + ids.review);
      if (phone) { // the phone's split shows the Page first: the Verdict tab has the item
        await page.waitForSelector('[data-rs-tab="decide"]', { state: "visible", timeout: 15000 });
        await page.locator('[data-rs-tab="decide"]').click();
      }
      await until(page, (id) => [...document.querySelectorAll(`.td-item[data-id="${id}"] .td-alink`)].some((e) => e.offsetWidth), ids.review, { timeout: 15000 });
      const inSplit = await page.evaluate((id) => !!document.querySelector(`#rs-side .td-item[data-id="${id}"]`), ids.review);
      want(await from(inSplit ? "#rs-side" : "", ids.review), "Waiting", PLANNER_NAME);
      if (!phone && !inSplit) throw new Error("the review did not open in the split");
      await page.screenshot({ path: shot("review") });
    });

    if (errs.length) throw new Error("page errors: " + errs.join("; "));
  } catch (e) {
    results.push({ name: `proposer ${tag}: ${e.message.split("\n")[0]}`, ok: false }); console.log("FAIL " + tag + " " + e.message);
  } finally {
    await browser.close();
  }
}
const bad = results.filter((r) => !r.ok).length;
console.log(`\n${results.length - bad}/${results.length} proposer checks passed`);
process.exit(bad ? 1 : 0);
