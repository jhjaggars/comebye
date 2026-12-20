// The plan focus (#151 slice 3): the Plan tab beside a planner's chat, and #/plan/<id>. The hub's ledger was written by
// planfix.mjs before it started (run.sh): PLAN_LIVE, whose planner is the fixture worker on fx3:p1, and PLAN_GONE, whose
// planner's agent is gone. Here the planner publishes the plan's Page with the real CLI, and each width files a decision
// set naming the plan. Checks, at each width:
//   - the tab shows only on a plan's agent (not on the coordinator), and D and the arrows work on it as on the others;
//   - #/plan/<id> from a cold load opens the planner with the Plan tab: header, stepper, links;
//   - Submit from Decide submits the set (the hub says so);
//   - a shepherd that never started (the fixture's cannot) leaves the plan the planner's;
//   - a new version of the Page offers "vN is out · reload", and the reload shows it;
//   - #/plan/<id> with the planner gone opens the plan full screen, with a link to its transcript;
//   - every entry point (#151 slice 4) lands on the same place, the planner's chat with the Plan tab: To do's Open plan,
//     the plan card's title, the Pages viewer's "Plan: …" chip, the planner's "plan" chip in Agents, Ctrl K's Plans…,
//     and on a phone the plan chip, a glass chip in the row under the chat's left capsule (#142; it opens the sheet on Plan);
//   - a plan whose slices moved to another plan (PLAN_MOVED): the hub reads it as done, and its card says done, each
//     moved slice "moved → <the other plan>" (no "failed"), a link to that plan;
//   - a long plan whose last slices are held (PLAN_HELD): its card is a few lines that say how far it is and what it waits
//     on until when; opened, it lists what is left and links to the whole plan; its text meets AA; a plan with an open
//     to-do links to it;
//   - the same plan with a hold on its queued slices (`comebye hold`): the card and the plan's rows say the hold's reason and
//     until when instead of the note, and the note again once it is cleared; a hold whose time has passed (PLAN_OVER) says
//     "shadow period over", ready to start, with nothing started, and one that passes while the page is open says so by itself;
//   - the CLI: `todo set create` naming the plan and `plan link` print the plan's URL;
//   - a building plan (PLAN_BUILD, #151 slice 7): #/plan/<id> opens its shepherd's chat (not the planner's), the stepper
//     on Building, and Slices shows the shepherd's latest note, the tracking issue and each member's live state (landed,
//     working, stalled, a to-do waiting on it, queued with what it waits for, failed); Ask the shepherd focuses the chat
//     input (on a phone the sheet closes off it).
//
//   node planfocus.mjs BASE OUT_DIR       (env: COMEBYE_BIN, COMEBYE_STATE_DIR, SCHEME, WIDTHS)
import { launch } from "./lib.mjs";
import { PLAN_LIVE, PLAN_GONE, PLANNER_GONE, PLANNER_PANE, PLAN_BUILD, SHEPHERD_PANE, BUILD_MEMBERS, ASKING_PANE, PLAN_MOVED, PLAN_MOVED_TO, MOVED_MEMBERS, PLAN_HELD, HELD_LANDED, HELD_QUEUED, heldUntil, PLAN_OVER, OVER_HELD } from "./planfix.mjs";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const [base, out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, stateDir = process.env.COMEBYE_STATE_DIR;
if (!bin || !stateDir) { console.error("planfocus.mjs: set COMEBYE_BIN and COMEBYE_STATE_DIR"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
const dark = process.env.SCHEME !== "light";
const tag0 = dark ? "dark" : "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "planfocus-ui-"));
const J = { "Content-Type": "application/json" };

// The planner publishes: its first Page becomes the plan's Page (the hub matches the publishing agent to the planner's handoff).
let ver = 0;
function publish() {
  ver++;
  const f = path.join(work, "plan.html");
  fs.writeFileSync(f, `<!doctype html><html><head><meta charset="utf-8"><title>Plan focus</title></head><body style="font:20px system-ui;margin:24px"><h1>Plan focus</h1><p id="v">Version ${ver}</p><ol><li>The plan's links</li><li>Set revisions</li><li>The Plan tab</li></ol></body></html>`);
  const o = execFileSync(bin, ["publish", f, "--key", "planfocus", "--title", "Plan focus"], { env: { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: PLANNER_PANE }, encoding: "utf8" });
  return o.match(/pg_[0-9a-f]{10}/)[0];
}
const plan = async (id) => (await (await fetch(base + "/api/plans/" + id)).json()).plan;
const getTodo = async (id) => (await (await fetch(base + "/api/todos/" + id)).json()).todo;
async function addSet(width) {
  const r = await (await fetch(base + "/api/todos", { method: "POST", headers: J, body: JSON.stringify({ no_wait: true, kind: "decision", question: `Plan focus (${width}px): 2 decisions`, set: { plan: PLAN_LIVE, decisions: [
    { id: "D1", title: "Where the focus lives", surface: "web", recommend: 1, options: [{ label: "A tab beside the chat", short: "tab" }, { label: "A screen of its own", short: "screen" }] },
    { id: "D2", title: "Who opens the issue", surface: "process", recommend: 1, options: [{ label: "The shepherd", short: "shepherd" }, { label: "The coordinator", short: "coordinator" }] } ] } }) })).json();
  if (!r.todo) throw new Error("set: " + JSON.stringify(r));
  return r.todo;
}

// Polls a page function with evaluate: waitForFunction compiles its predicate with eval, which the app's CSP can refuse.
async function until(page, fn, arg, opts = {}) {
  const end = Date.now() + (opts.timeout || 8000);
  for (;;) {
    if (await page.evaluate(fn, arg)) return;
    if (Date.now() > end) throw new Error("timed out waiting for " + String(fn).slice(0, 140));
    await page.waitForTimeout(50);
  }
}
async function untilNode(fn, what, timeout = 8000) {
  const end = Date.now() + timeout;
  for (;;) {
    if (await fn()) return;
    if (Date.now() > end) throw new Error("timed out waiting for " + what);
    await new Promise((r) => setTimeout(r, 100));
  }
}
const results = [];
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}

// A member of the building plan asks the user something: its to-do is the member's mark in Slices.
const askTodo = execFileSync(bin, ["todo", "add", "Which cache metrics should be exported?", "--kind", "decision", "--waiting", "uitest/" + ASKING_PANE],
  { env: { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: ASKING_PANE }, encoding: "utf8" }).match(/t[0-9a-f]{10}/)[0];

const pageId = publish();
await check("the planner's first Page is the plan's Page", async () => {
  const p = await plan(PLAN_LIVE);
  if (!p || p.page !== pageId) throw new Error(`plan.page = ${p && p.page}, want ${pageId}`);
});

for (const width of (process.env.WIDTHS || "390,1280").split(",").map(Number)) {
  const phone = width < 500, tag = `${width}px ${tag0}`, shot = (n) => `${out}/planfocus-${width}-${tag0}-${n}.png`;
  const set = await addSet(width);
  const { browser, page } = await launch({ width, height: phone ? 844 : 800, dark, bypassCSP: false });
  page.setDefaultTimeout(8000);
  const errs = [];
  page.on("pageerror", (e) => errs.push(String(e)));
  const cold = async (hash) => {
    await page.goto("about:blank");
    await page.goto(base + "/" + hash, { waitUntil: "load" });
  };
  const noOverflow = () => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1);
  const selTab = () => page.evaluate(() => document.querySelector("#sp .sp-tab[aria-selected=true]")?.dataset.tab);
  try {
    await check(`${tag}: #/plan/<id> from a cold load opens the planner with the Plan tab`, async () => {
      await cold("#/plan/" + PLAN_LIVE);
      await until(page, (pane) => location.hash === "#/agent/" + encodeURIComponent(pane), PLANNER_PANE, { timeout: 15000 });
      await page.waitForSelector("#sp .pf-title", { state: "visible" });
      if ((await selTab()) !== "plan") throw new Error("the Plan tab is not the one shown");
      const h = await page.evaluate(() => {
        const q = (s) => document.querySelector("#sp " + s);
        return { title: q(".pf-title").textContent, cur: q(".pf-steps li.cur")?.textContent, steps: document.querySelectorAll("#sp .pf-steps li").length,
          links: [...document.querySelectorAll("#sp .pf-links a")].map((a) => [a.textContent.trim(), a.getAttribute("href")]),
          sheet: getComputedStyle(document.getElementById("sp")).position };
      });
      if (h.title !== "Plan focus") throw new Error("title " + h.title);
      // The hub's phase: deciding at the first width, building once a set of this plan was submitted (the width before).
      const ph = (await plan(PLAN_LIVE)).phase, label = { drafting: "Drafting", deciding: "Deciding", building: "Building", done: "Done" }[ph];
      if (h.steps !== 4 || h.cur !== label) throw new Error(`stepper: ${h.steps} steps, current ${h.cur}, the hub's phase ${ph}`);
      const want = [["Page v" + ver, "#/pages/" + pageId], ["Set", "/#/todo/" + set.id], ["Issue #151 ↗", "https://github.com/example/repo/issues/151"], ["plan " + PLAN_LIVE, "#/plan/" + PLAN_LIVE]];
      if (JSON.stringify(h.links) !== JSON.stringify(want)) throw new Error("links " + JSON.stringify(h.links));
      if (phone !== (h.sheet === "fixed")) throw new Error(`the panel's position is ${h.sheet} at ${width}px (a phone has the bottom sheet)`);
      if (!(await noOverflow())) throw new Error("the page scrolls sideways");
      await page.screenshot({ path: shot("decide") });
    });

    await check(`${tag}: the Plan tab shows only on a plan's agent; D and the arrows work on it`, async () => {
      const tabs = () => page.evaluate(() => [...document.querySelectorAll("#sp .sp-tab")].filter((t) => !t.hidden).map((t) => t.dataset.tab).join(" "));
      if ((await tabs()) !== "doc diff status pages settings plan") throw new Error("planner's tabs: " + (await tabs()));
      // The arrows: from Plan, right wraps to Doc, left comes back.
      await page.locator("#sp-tab-plan").focus();
      await page.keyboard.press("ArrowRight");
      if ((await selTab()) !== "doc") throw new Error("ArrowRight from Plan went to " + (await selTab()));
      await page.keyboard.press("ArrowLeft");
      if ((await selTab()) !== "plan") throw new Error("ArrowLeft from Doc went to " + (await selTab()));
      // D closes the panel and opens it again on Plan (from the chat, not a field).
      await page.locator("#sp-tab-plan").evaluate((b) => b.blur());
      await page.keyboard.press("d");
      await until(page, () => !document.getElementById("detail").classList.contains("sp-open"));
      await page.keyboard.press("d");
      await until(page, () => document.getElementById("detail").classList.contains("sp-open"));
      if ((await selTab()) !== "plan") throw new Error("D reopened on " + (await selTab()));
      // The coordinator is no plan's agent: no Plan tab, and the arrows skip it.
      await page.evaluate(() => { location.hash = "#/agent/fx4%3Ap1"; });
      await until(page, () => state.selected && state.selected.endsWith("/fx4:p1"));
      if (!(await page.evaluate(() => document.getElementById("detail").classList.contains("sp-open")))) await page.keyboard.press("d");
      await until(page, () => document.getElementById("detail").classList.contains("sp-open"));
      if ((await tabs()) !== "doc diff status pages settings") throw new Error("coordinator's tabs: " + (await tabs()));
      await page.locator("#sp-tab-" + (await selTab())).click();
      await page.locator("#sp-tab-settings").click();
      await page.locator("#sp-tab-settings").focus();
      await page.keyboard.press("ArrowRight");
      if ((await selTab()) !== "doc") throw new Error("ArrowRight from Settings went to " + (await selTab()) + " on the coordinator");
    });

    // Each entry point, from a fresh load of where it lives, lands on the planner with the Plan tab showing this plan.
    const landed = async (what) => {
      await until(page, (pane) => location.hash === "#/agent/" + encodeURIComponent(pane), PLANNER_PANE, { timeout: 15000 }).catch(async () => { throw new Error(`${what}: the hash is ${await page.evaluate(() => location.hash)}`); });
      await page.waitForSelector("#sp .pf-title", { state: "visible" }).catch(() => { throw new Error(what + ": no Plan tab"); });
      const t = await page.evaluate(() => [document.querySelector("#sp .sp-tab[aria-selected=true]")?.dataset.tab, document.querySelector("#sp .pf-title")?.textContent, document.getElementById("detail").classList.contains("sp-open")]);
      if (t[0] !== "plan" || t[1] !== "Plan focus" || !t[2]) throw new Error(`${what}: ${JSON.stringify(t)}`);
      if (!(await noOverflow())) throw new Error(what + ": the page scrolls sideways");
    };
    const listHash = phone ? "" : "#/status";
    await check(`${tag}: To do's Open plan, on a set that names the plan, lands on the planner with the Plan tab`, async () => {
      await cold(phone ? "" : "#/todo");
      const it = `${phone ? "#todo" : "#p-todo"} .td-item[data-id="${set.id}"]`;
      if (phone) {
        await page.waitForSelector("#todo .td-toggle", { state: "visible", timeout: 15000 });
        if ((await page.locator("#todo .td-toggle").getAttribute("aria-expanded")) === "false") await page.locator("#todo .td-toggle").click();
      }
      await page.waitForSelector(`${it} .td-row`, { state: "visible", timeout: 15000 });
      if (!(await page.locator(`${it}.open`).count())) await page.locator(`${it} .td-row`).click();
      const b = page.locator(`${it} .td-open`);
      await b.waitFor({ state: "visible" });
      if ((await b.innerText()).trim() !== "Open plan") throw new Error("the button says " + (await b.innerText()));
      await page.screenshot({ path: shot("todo-openplan") });
      await b.click();
      await landed("Open plan");
    });
    await check(`${tag}: the plan card's title lands on the planner with the Plan tab; the card says where the plan stands`, async () => {
      await cold(listHash);
      const t = page.locator(`#plans a.plan-title[data-plan="${PLAN_LIVE}"]`);
      await t.waitFor({ state: "visible", timeout: 15000 });
      const st = (await page.locator(`#plans .plan:has([data-plan="${PLAN_LIVE}"]) .plan-state`).innerText()).trim().toLowerCase();
      const ph = (await plan(PLAN_LIVE)).phase;
      if (ph === "building" ? !/^(building|\d+ of \d+ (landed|finished))$/.test(st) : !st.startsWith(ph)) throw new Error(`the card says ${st}, the hub's phase is ${ph}`);
      await page.locator("#plans").screenshot({ path: shot("card") });
      await t.click();
      await landed("the plan card");
    });
    await check(`${tag}: a plan whose slices moved to another plan reads done; each moved slice links to that plan`, async () => {
      const p = await plan(PLAN_MOVED);
      const mv = p.members.filter((m) => m.outcome === "moved");
      if (p.state !== "done" || p.done !== 3 || p.moved !== 2 || mv.length !== 2 || mv.some((m) => m.moved_to.plan !== PLAN_MOVED_TO || m.moved_to.outcome !== "ok"))
        throw new Error("the hub's plan: " + JSON.stringify(p));
      await cold(listHash);
      const card = page.locator(`#plans .plan:has([data-plan="${PLAN_MOVED}"])`);
      await card.waitFor({ state: "visible", timeout: 15000 });
      const st = (await card.locator(".plan-state").innerText()).trim().toLowerCase();
      if (!st.startsWith("done")) throw new Error("the card says " + st);
      await card.locator("button.plan-chev").click();
      await card.locator("a.pm-mv").first().waitFor({ state: "visible" });
      const rows = await card.evaluate((c) => ({ failed: c.querySelectorAll(".pm-failed").length, meta: c.querySelector(".plan-meta")?.textContent,
        mv: [...c.querySelectorAll("a.pm-mv")].map((a) => [a.getAttribute("href"), a.querySelector(".pm-moved").textContent]) }));
      const want = JSON.stringify([0, [["#/plan/" + PLAN_MOVED_TO, "moved → Lifecycle ladder on kv1"], ["#/plan/" + PLAN_MOVED_TO, "moved → Lifecycle ladder on kv1"]]]);
      if (JSON.stringify([rows.failed, rows.mv]) !== want) throw new Error("rows: " + JSON.stringify(rows));
      if (!/3 of 3 finished$/.test(st) || !/^2 moved to another plan/.test(rows.meta || "")) throw new Error("meta: " + rows.meta);
      if (!(await noOverflow())) throw new Error("the page scrolls sideways");
      await card.screenshot({ path: shot("moved-card") });
      await card.locator("a.pm-mv").first().click();
      await until(page, (id) => location.hash.includes(encodeURIComponent(id)) || location.hash.startsWith("#/plan/" + id), PLAN_MOVED_TO);
    });
    await check(`${tag}: a long plan held for a shadow period is a few lines that say so; opened, it lists what is left`, async () => {
      await cold(listHash);
      const card = page.locator(`#plans .plan[data-key="plan:${PLAN_HELD}"]`);
      await card.waitFor({ state: "visible", timeout: 15000 });
      const total = HELD_LANDED + 1 + HELD_QUEUED.length;
      await until(page, (k) => /shadow period/.test(document.querySelector(`#plans [data-key="${k}"] .plan-wait`)?.textContent || ""), "plan:" + PLAN_HELD);
      const r = await card.evaluate((c) => ({ h: c.getBoundingClientRect().height, rows: c.querySelectorAll(".pm").length, state: c.querySelector(".plan-state").textContent, wait: c.querySelector(".plan-wait").textContent, need: !!c.querySelector(".plan-need") }));
      if (r.rows || r.h > 110) throw new Error("collapsed: " + JSON.stringify(r));
      if (r.state !== `${HELD_LANDED} of ${total} landed`) throw new Error("state " + r.state);
      if (!r.wait.startsWith(`${HELD_QUEUED.length} slices wait for decider-shadow: shadow period until ${heldUntil()}`)) throw new Error("waits: " + r.wait);
      if (r.need) throw new Error("it says it needs the user");
      await card.scrollIntoViewIfNeeded();
      await card.screenshot({ path: shot("held-card") });
      await card.locator("button.plan-chev").click();
      await card.locator("a.pm").first().waitFor({ state: "visible" });
      const names = await card.locator(".pm-name").allInnerTexts();
      if (names.length !== 1 + HELD_QUEUED.length || names.some((n) => /review-/.test(n))) throw new Error("opened, it lists " + names.join(", "));
      const low = await card.evaluate((c) => {
        const rgb = (s) => (s.match(/[\d.]+/g) || []).map(Number), lum = (v) => { const [r, g, b] = v.map((x) => { x /= 255; return x <= 0.03928 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
        const bg = rgb(getComputedStyle(c).backgroundColor);
        if (bg.length < 3 || (bg.length > 3 && bg[3] < 1)) return ["the card's background is " + getComputedStyle(c).backgroundColor];
        return [...c.querySelectorAll("a, span, div")].filter((e) => [...e.childNodes].some((n) => n.nodeType === 3 && n.nodeValue.trim())).map((e) => {
          const a = lum(rgb(getComputedStyle(e).color).slice(0, 3)), b = lum(bg.slice(0, 3));
          return [e.className + " " + e.textContent.slice(0, 20), (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)];
        }).filter(([, k]) => k < 4.5);
      });
      if (low.length) throw new Error("text under 4.5:1: " + JSON.stringify(low));
      if (!(await noOverflow())) throw new Error("the page scrolls sideways");
      await card.screenshot({ path: shot("held-card-open") });
      await card.locator("a.plan-all").click();
      await page.waitForSelector("#planf .pfs-list", { state: "visible" });
      const all = await page.locator("#planf .pfs-m").count();
      if (all !== total) throw new Error(`the whole plan lists ${all} slices, not ${total}`);
      await until(page, () => document.getAnimations().every((a) => a.playState !== "running" || a.effect?.getComputedTiming().iterations === Infinity)); // slid in
      await page.screenshot({ path: shot("held-plan") });
    });
    const cli = (...a) => execFileSync(bin, a, { env: { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, COMEBYE_LOGIN: "me@example.com" }, encoding: "utf8" });
    const waits = (id) => page.evaluate((k) => document.querySelector(`#plans [data-key="${k}"] .plan-wait`)?.textContent || "", "plan:" + id);
    const waitsFor = (id, want, timeout) => until(page, ([k, w]) => document.querySelector(`#plans [data-key="${k}"] .plan-wait`)?.textContent === w, ["plan:" + id, want], { timeout }).catch(async () => { throw new Error(`the card waits "${await waits(id)}", not "${want}"`); });
    const settled = () => until(page, () => document.getAnimations().every((a) => a.playState !== "running" || a.effect?.getComputedTiming().iterations === Infinity));
    await check(`${tag}: a hold on the queued slices is what the card and the plan say, not the note; cleared, the note is back`, async () => {
      const ids = (await plan(PLAN_HELD)).members.filter((m) => m.status === "waiting").map((m) => m.id);
      const end = new Date(Date.now() + 6 * 86400e3), day = end.toLocaleDateString("en-US", { month: "short", day: "numeric", ...(end.getFullYear() === new Date().getFullYear() ? {} : { year: "numeric" }) });
      await cold(listHash);
      await until(page, (k) => /^4 slices wait for decider-shadow/.test(document.querySelector(`#plans [data-key="${k}"] .plan-wait`)?.textContent || ""), "plan:" + PLAN_HELD);
      try {
        const said = cli("hold", ...ids, "--reason", "the shadow period", "--until", end.toISOString());
        if (!/held for the shadow period until \d{4}-/.test(said)) throw new Error("comebye hold: " + said);
        await waitsFor(PLAN_HELD, `${HELD_QUEUED.length} slices wait for the shadow period, until ${day}`); // without a reload
        const card = page.locator(`#plans .plan[data-key="plan:${PLAN_HELD}"]`);
        await card.scrollIntoViewIfNeeded();
        await card.screenshot({ path: shot("hold-card") });
        await card.locator("button.plan-chev").click();
        await card.locator(".pm-hold").first().waitFor({ state: "visible" });
        if ((await card.locator(".pm-hold").count()) !== ids.length) throw new Error("opened, not every held slice says so");
        await card.screenshot({ path: shot("hold-card-open") });
        await card.locator("a.plan-all").click();
        await page.waitForSelector("#planf .pfs-sub.held", { state: "visible" });
        const rows = await page.locator("#planf .pfs-sub.held").evaluateAll((els) => els.map((e) => [e.textContent, e.scrollWidth <= e.clientWidth, e.closest("li").querySelector(".chip").textContent]));
        if (rows.length !== ids.length || rows.some(([t, fits, chip]) => !t.startsWith(`held for the shadow period, until ${day}, `) || !fits || chip !== "held")) throw new Error("rows: " + JSON.stringify(rows));
        if (!(await noOverflow())) throw new Error("the page scrolls sideways");
        await page.locator("#planf .pfs-sub.held").last().scrollIntoViewIfNeeded();
        await settled();
        await page.screenshot({ path: shot("hold-plan") });
      } finally { cli("hold", ...ids, "--clear"); }
      await cold(listHash);
      await until(page, (k) => /^4 slices wait for decider-shadow: shadow period/.test(document.querySelector(`#plans [data-key="${k}"] .plan-wait`)?.textContent || ""), "plan:" + PLAN_HELD);
    });
    await check(`${tag}: a hold whose time has passed says it is over and ready to start, and nothing started; one passing now says so by itself`, async () => {
      await cold(listHash);
      await waitsFor(PLAN_OVER, "shadow period over: 2 slices ready to start");
      const card = page.locator(`#plans .plan[data-key="plan:${PLAN_OVER}"]`);
      await card.scrollIntoViewIfNeeded();
      await card.screenshot({ path: shot("hold-over-card") });
      await card.locator("a.plan-title").click();
      await page.waitForSelector("#planf .pfs-sub.held", { state: "visible" });
      const rows = await page.locator("#planf .pfs-sub.held").allTextContents();
      if (JSON.stringify(rows) !== JSON.stringify(OVER_HELD.map(() => "shadow period over: ready to start"))) throw new Error("rows: " + JSON.stringify(rows));
      await settled();
      await page.screenshot({ path: shot("hold-over-plan") });
      const was = (await plan(PLAN_OVER)).members.find((m) => m.id === OVER_HELD[1]).hold;
      if (!was || !was.over || !was.ready) throw new Error("the hub's hold: " + JSON.stringify(was));
      const r = await fetch(`${base}/api/handoffs/${OVER_HELD[1]}/hold`, { method: "POST", headers: J, body: JSON.stringify({ reason: "the second look", until: new Date(Date.now() + 12e3).toISOString() }) });
      if (!r.ok) throw new Error("hold: " + r.status + " " + (await r.text()));
      await cold(listHash);
      await until(page, (k) => /1 slice waits for the second look, until \d/.test(document.querySelector(`#plans [data-key="${k}"] .plan-wait`)?.textContent || ""), "plan:" + PLAN_OVER);
      await waitsFor(PLAN_OVER, "shadow period over: 1 slice ready to start; second look over: 1 slice ready to start", 20000);
      const m = (await plan(PLAN_OVER)).members.filter((x) => OVER_HELD.includes(x.id));
      if (m.some((x) => x.status !== "waiting")) throw new Error("a held slice started: " + JSON.stringify(m));
      // Back to the fixture's hold text for the next width: over in a moment.
      await fetch(`${base}/api/handoffs/${OVER_HELD[1]}/hold`, { method: "POST", headers: J, body: JSON.stringify({ reason: "the shadow period", until: new Date(Date.now() + 1500).toISOString() }) });
    });
    await check(`${tag}: a plan card links to the to-do that waits on the user`, async () => {
      await cold(listHash);
      const need = page.locator(`#plans .plan[data-key="plan:${PLAN_BUILD}"] a.plan-need`);
      await need.waitFor({ state: "visible", timeout: 15000 });
      if (!/^1 to-do for you/.test(await need.innerText())) throw new Error("the link says " + (await need.innerText()));
      await need.click();
      await until(page, (id) => [...document.querySelectorAll(`.td-item.open[data-id="${id}"]`)].some((e) => e.offsetWidth), askTodo);
    });
    await check(`${tag}: the planner's "plan" chip in Agents lands there too (and the coordinator has none)`, async () => {
      await cold(listHash);
      const chip = page.locator(`#agents .agent[data-id="uitest/${PLANNER_PANE}"] .plan-chip`);
      await chip.waitFor({ state: "visible", timeout: 15000 });
      if (await page.locator('#agents .agent[data-id="uitest/fx4:p1"] .plan-chip').count()) throw new Error("a plan chip on the coordinator");
      await chip.scrollIntoViewIfNeeded();
      await page.locator(`#agents .agent[data-id="uitest/${PLANNER_PANE}"]`).screenshot({ path: shot("agents-chip") });
      await chip.click();
      await landed("the plan chip");
    });
    await check(`${tag}: the Pages viewer's "Plan: …" chip on the plan's Page lands there too`, async () => {
      await cold("#/pages/" + pageId);
      const c = page.locator("#pgs-view .pgs-plan");
      await c.waitFor({ state: "visible", timeout: 15000 });
      const txt = (await c.innerText()).replace(/\s+/g, " ").trim();
      if (!/^Plan: Plan focus · \w+ ▸$/.test(txt)) throw new Error("the chip says " + txt);
      const bb = await c.boundingBox();
      if (!bb || bb.x < 0 || bb.x + bb.width > width + 0.5) throw new Error("the chip is outside the viewport");
      await page.screenshot({ path: shot("pages-chip") });
      await c.click();
      await landed("the Pages chip");
    });
    await check(`${tag}: Ctrl K, Plans…, the plan lands there too`, async () => {
      await cold(listHash);
      await page.waitForSelector("#agents .agent[data-id]", { state: "visible", timeout: 15000 });
      await page.keyboard.press("Control+k");
      await page.waitForSelector("#palette:not([hidden]) #pal-q", { state: "visible" });
      await page.keyboard.type("Plans");
      await until(page, () => /Plans…/.test(document.querySelector("#pal-list .pal-it.sel, #pal-list .pal-it[aria-selected=true]")?.textContent || ""));
      await page.keyboard.press("Enter");
      await until(page, () => /Plan focus/.test(document.getElementById("pal-list").textContent));
      await page.screenshot({ path: shot("ctrlk") });
      await page.keyboard.type("focus");
      await page.keyboard.press("Enter");
      await landed("Ctrl K");
    });
    if (phone) await check(`${tag}: the plan chip under the chat's left capsule opens the sheet on Plan`, async () => {
      await cold("#/agent/" + encodeURIComponent(PLANNER_PANE));
      const strip = page.locator("#d-planstrip .pls-open");
      await strip.waitFor({ state: "visible", timeout: 15000 });
      if (await page.evaluate(() => document.getElementById("detail").classList.contains("sp-open"))) await page.keyboard.press("d");
      await until(page, () => !document.getElementById("detail").classList.contains("sp-open"));
      const g = await page.evaluate(() => {
        const s = document.querySelector("#d-planstrip").getBoundingClientRect(), b = document.querySelector("#d-planstrip .pls-open");
        const el = document.querySelector("#d-planstrip"), cap = document.querySelector("#detail > header .fc-cap-l").getBoundingClientRect();
        const pad = parseFloat(getComputedStyle(document.getElementById("chat")).paddingTop);
        return { h: b.getBoundingClientRect().height, w: s.width, left: s.left, top: s.top, bottom: s.bottom, capB: cap.bottom, pad, row: el.parentElement.id, last: !el.nextElementSibling,
          txt: b.innerText.replace(/\s+/g, " ").trim(), lines: [...b.children].every((c) => c.getBoundingClientRect().height < 30) };
      });
      if (!/^Plan Plan focus \w+ · /.test(g.txt) || !g.lines || g.h > 52 || g.left < 0 || g.left + g.w > width) throw new Error("the chip: " + JSON.stringify(g));
      // A chip in the row that hangs under the left capsule (last in it), not a bar: the chat starts under it.
      if (g.row !== "d-chips" || !g.last || g.top < g.capB || g.pad < g.bottom) throw new Error("the chip is not in the hanging row: " + JSON.stringify(g));
      await page.screenshot({ path: shot("strip") });
      await strip.click();
      await landed("the plan strip");
      await page.screenshot({ path: shot("strip-sheet") });
    });
    else await check(`${tag}: no plan strip on a desktop (the Plan tab is beside the chat)`, async () => {
      await cold("#/agent/" + encodeURIComponent(PLANNER_PANE));
      await page.waitForSelector("#detail", { state: "visible", timeout: 15000 });
      await until(page, () => !!document.querySelector("#sp .sp-tab"));
      if (await page.locator("#d-planstrip").isVisible()) throw new Error("a plan strip at " + width);
    });

    await check(`${tag}: Submit from Decide submits the set`, async () => {
      await cold("#/plan/" + PLAN_LIVE);
      await page.waitForSelector("#sp .pf-title", { state: "visible", timeout: 15000 });
      await page.locator('#sp [data-pf-part="decide"]').click();
      const item = `#sp .pf-dec .td-item[data-id="${set.id}"]`;
      await page.waitForSelector(`${item} .ds-all`, { state: "visible" });
      await page.locator(`${item} .ds-all`).click();
      await untilNode(async () => { const t = await getTodo(set.id); return Object.keys((t.set.draft && t.set.draft.choices) || {}).length === 2; }, "the draft to hold both answers");
      const sub = page.locator(`${item} .ds-submit`);
      await until(page, (s) => { const b = document.querySelector(s); return b && !b.disabled; }, `${item} .ds-submit`);
      await sub.click();
      await untilNode(async () => !!(await getTodo(set.id)).set.submitted_at, "the hub to record the submit");
      await until(page, (s) => !document.querySelector(s), `${item} .ds-submit:not([disabled])`); // the panel shows it as sent
      await page.screenshot({ path: shot("submitted") });
    });

    // The fixture planner's repository is not there, so the shepherd the submit queued cannot start: the hub forgets it,
    // and the plan stays the planner's, in the hub and in the app (planCurrent) even for a plan that still names one.
    await check(`${tag}: a shepherd that never started leaves the plan the planner's`, async () => {
      let failed = null;
      await untilNode(async () => {
        const l = await (await fetch(base + "/api/ledger")).json();
        failed = (l.entries || []).find((e) => e.branch === "shepherd/" + PLAN_LIVE && e.status === "failed");
        return failed && !(await plan(PLAN_LIVE)).shepherd;
      }, "the shepherd to fail and the plan to forget it", 15000);
      await page.evaluate(() => loadLedger());
      await until(page, (id) => (ledger.entries || []).some((e) => e.id === id), failed.id);
      const cur = await page.evaluate(([pid, sid]) => {
        const p = planById(pid);
        return [sid, "hnever0000000"].map((sh) => { const c = planCurrent({ ...p, shepherd: sh, phase: "building" }); return c.role + " " + (c.agent ? c.agent.id : "-"); });
      }, [PLAN_LIVE, failed.id]);
      for (const c of cur) if (!c.startsWith("planner ") || !c.endsWith("/" + PLANNER_PANE)) throw new Error("planCurrent with a shepherd that never started: " + cur.join(", "));
      await cold("#/plan/" + PLAN_LIVE);
      await until(page, (pane) => location.hash === "#/agent/" + encodeURIComponent(pane), PLANNER_PANE, { timeout: 15000 });
    });

    await check(`${tag}: a new version of the Page offers a reload`, async () => {
      await page.locator('#sp [data-pf-part="page"]').click();
      const fr = () => page.evaluate(() => document.querySelector("#sp .pf-pgv iframe.pgs-frame")?.getAttribute("src") || "");
      await until(page, () => !!document.querySelector("#sp .pf-pgv iframe.pgs-frame"));
      const v0 = ver;
      if (!(await fr()).endsWith(`/p/${pageId}/${v0}`)) throw new Error("frame " + (await fr()));
      if (publish() !== pageId) throw new Error("a new Page, not a new version");
      await page.evaluate(() => pagesLoad());
      await page.waitForSelector("#sp .pf-reload", { state: "visible" });
      const say = await page.locator("#sp .pf-reload").textContent();
      if (say !== `v${ver} is out · reload`) throw new Error("reload says " + say);
      if (!(await fr()).endsWith(`/${v0}`)) throw new Error("the frame moved before the reload: " + (await fr()));
      await page.screenshot({ path: shot("reload") });
      await page.locator("#sp .pf-reload").click();
      await until(page, (v) => (document.querySelector("#sp .pf-pgv iframe.pgs-frame")?.getAttribute("src") || "").endsWith("/" + v), ver);
      if ((await page.locator("#sp .pf-ver").textContent()) !== "v" + ver) throw new Error("the pill does not say v" + ver);
      if (await page.locator("#sp .pf-reload").count()) throw new Error("the reload offer stayed");
    });

    await check(`${tag}: with the planner gone, #/plan/<id> opens the plan full screen with its transcript`, async () => {
      await cold("#/plan/" + PLAN_GONE);
      await page.waitForSelector("#planf .pf-gone", { state: "visible", timeout: 15000 });
      const g = await page.evaluate(() => ({ hash: location.hash, title: document.querySelector("#planf .pf-title")?.textContent, sel: state.selected,
        tr: document.querySelector("#planf .pf-gone a.pf-tr")?.getAttribute("href"), box: document.getElementById("planf").getBoundingClientRect().toJSON() }));
      if (g.hash !== "#/plan/" + PLAN_GONE) throw new Error("hash " + g.hash);
      if (g.title !== "Old cache plan") throw new Error("title " + g.title);
      if (g.sel) throw new Error("an agent is open: " + g.sel);
      if (g.tr !== "#/search/for?ledger=" + PLANNER_GONE) throw new Error("transcript link " + g.tr);
      if (phone ? g.box.left !== 0 || g.box.width !== width : g.box.width < 600) throw new Error("not full screen: " + JSON.stringify(g.box));
      if (!(await noOverflow())) throw new Error("the page scrolls sideways");
      await page.screenshot({ path: shot("gone") });
      await page.locator("#planf a.pf-tr").click();
      await until(page, () => location.hash.startsWith("#/search/"));
      if (await page.locator("#planf").isVisible()) throw new Error("the plan screen stayed over the transcript");
    });


    await check(`${tag}: a building plan opens its shepherd's chat, with Slices: live states, marks, the note and the issue`, async () => {
      await cold("#/plan/" + PLAN_BUILD);
      await until(page, (pane) => location.hash === "#/agent/" + encodeURIComponent(pane), SHEPHERD_PANE, { timeout: 15000 });
      await page.waitForSelector("#sp .pfs-shep", { state: "visible" });
      if ((await selTab()) !== "plan") throw new Error("the Plan tab is not the one shown");
      const g = await page.evaluate(() => {
        const q = (s) => document.querySelector("#sp " + s);
        const rows = {};
        for (const li of document.querySelectorAll("#sp li.pfs-m")) rows[li.dataset.member] = {
          chip: li.querySelector(".pfs-row > .chip")?.textContent, stall: !!li.querySelector(".pfs-stall"),
          todo: li.querySelector(".pfs-todo")?.getAttribute("href") || "", todoText: li.querySelector(".pfs-todo")?.textContent || "",
          sub: li.querySelector(".pfs-sub")?.textContent || "" };
        return { chat: document.getElementById("d-title")?.textContent, sel: state.selected, cur: q(".pf-steps li.cur")?.textContent,
          part: q(".pf-tabs [aria-selected=true]")?.dataset.pfPart, who: q(".pfs-shn")?.textContent, note: q(".pfs-nt")?.textContent,
          issue: q(".pfs-issue")?.getAttribute("href"), ask: !!q(".pf-ask") && !q(".pf-ask").disabled, meta: q(".pfs-meta")?.textContent, rows };
      });
      if (g.chat !== "plan-shepherd" || !String(g.sel).endsWith("/" + SHEPHERD_PANE)) throw new Error(`the chat shown is ${g.chat} (${g.sel}), not the shepherd's`);
      if (g.cur !== "Building" || g.part !== "slices") throw new Error(`stepper on ${g.cur}, part ${g.part}`);
      if (g.who !== "plan-shepherd" || !/cache-config landed on green CI/.test(g.note || "")) throw new Error(`shepherd box: ${g.who}, note ${g.note}`);
      if (g.issue !== "https://github.com/example/repo/issues/160") throw new Error("tracking issue " + g.issue);
      if (!g.ask) throw new Error("no enabled Ask the shepherd");
      if (!/1 of 6 finished/.test(g.meta) || !/1 stalled/.test(g.meta) || !/1 to-do waiting on you/.test(g.meta)) throw new Error("meta: " + g.meta);
      const M = BUILD_MEMBERS, r = (k) => g.rows[M[k][0]] || {};
      const bad = [];
      if (r("landed").chip !== "landed, CI green") bad.push("landed: " + r("landed").chip);
      if (r("working").chip !== "working" || r("working").stall || !/go test -race/.test(r("working").sub)) bad.push("working: " + JSON.stringify(r("working")));
      if (r("stalled").chip !== "working" || !r("stalled").stall) bad.push("stalled: " + JSON.stringify(r("stalled")));
      if (r("asking").todo !== "#/todo/" + askTodo || r("asking").todoText !== "1 to-do") bad.push("asking: " + JSON.stringify(r("asking")));
      if (r("queued").chip !== "queued" || r("queued").sub !== "waits for cache-store, cache-evict") bad.push("queued: " + JSON.stringify(r("queued")));
      if (r("failed").chip !== "failed" || !/already exists/.test(r("failed").sub)) bad.push("failed: " + JSON.stringify(r("failed")));
      if (bad.length) throw new Error(bad.join("\n"));
      if (!(await noOverflow())) throw new Error("the page scrolls sideways");
      await page.screenshot({ path: shot("building") });
      await page.locator("#sp li.pfs-m").last().scrollIntoViewIfNeeded();
      await page.screenshot({ path: shot("building-members") });
    });

    await check(`${tag}: Ask the shepherd focuses the chat input${phone ? " (the sheet closes)" : ""}`, async () => {
      await page.locator("#sp .pfs-shep").scrollIntoViewIfNeeded();
      await page.locator("#sp .pf-ask").click();
      await until(page, () => document.activeElement?.id === "prompt-text");
      const open = await page.evaluate(() => window.SP.isOpen());
      if (phone === open) throw new Error(`the panel is ${open ? "open" : "closed"} at ${width}px`);
      if (!String(await page.evaluate(() => state.selected)).endsWith("/" + SHEPHERD_PANE)) throw new Error("not on the shepherd's chat");
      await page.keyboard.type("How is cache-evict doing?");
      await page.screenshot({ path: shot("ask") });
    });


    if (errs.length) throw new Error("page errors: " + errs.join("; "));
  } catch (e) {
    results.push({ name: `planfocus ${tag}: ${e.message.split("\n")[0]}`, ok: false }); console.log("FAIL " + tag + " " + e.message);
  } finally {
    await browser.close();
  }
}
// The CLI: a set naming the plan prints the plan's link after the item's, and plan link prints it.
await check("the CLI: todo set create naming the plan, and plan link, print the plan's URL", async () => {
  const env = { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: PLANNER_PANE };
  const f = path.join(work, "set.json");
  fs.writeFileSync(f, JSON.stringify({ question: "Plan focus: the CLI's link", plan: PLAN_LIVE, decisions: [{ id: "D1", title: "Which", recommend: 1, options: [{ label: "This", short: "this" }, { label: "That", short: "that" }] }] }));
  const o = execFileSync(bin, ["todo", "set", "create", "--from", f, "--no-wait"], { env, encoding: "utf8" });
  if (!new RegExp(`^Plan: \\S*/#/plan/${PLAN_LIVE}$`, "m").test(o)) throw new Error("todo set create said: " + o);
  const l = execFileSync(bin, ["plan", "link", PLAN_LIVE], { env, encoding: "utf8", stdio: ["ignore", "pipe", "ignore"] });
  if (!l.trim().endsWith("/#/plan/" + PLAN_LIVE)) throw new Error("plan link said: " + l);
});
const bad = results.filter((r) => !r.ok).length;
console.log(`\n${results.length - bad}/${results.length} plan focus checks passed`);
process.exit(bad ? 1 : 0);
