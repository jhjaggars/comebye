// Decision sets in the To do panel (internal/server/todoset.go): the card on
// desktop, the stepper and its review screen on a phone, Accept all with
// one-way doors held back, live conflicts and their fix, the draft kept on
// the hub across a reload, and Submit; then quick picks while a save is slow,
// late or refused, and a second device. Each check files its own set.
//
//   node decisionsets.mjs BASE_URL OUT_DIR
import fs from "node:fs";
import path from "node:path";
import { launch } from "./lib.mjs";

const [base, out] = process.argv.slice(2);
fs.mkdirSync(out, { recursive: true });
const SET = (q) => ({
  question: q, kind: "decision", no_wait: true,
  set: {
    decided: ["S3 protocol, no vendor SDK"],
    risks: [{ id: "R1", text: "Old data lost or half-copied", decisions: ["D3"] }],
    decisions: [
      { id: "D1", title: "Where tenants live", surface: "store", release_early: true, recommend: 1, options: [{ label: "One bucket, a prefix per tenant", short: "1 bucket" }, { label: "A bucket per tenant", short: "bucket each" }] },
      { id: "D3", title: "How existing data moves", surface: "migrator", one_way: true, recommend: 1, options: [{ label: "Dual-write for one release", short: "dual-write" }, { label: "Big-bang cutover", short: "big-bang" }] },
      { id: "D6", title: "Rollout", surface: "rollout", recommend: 1, options: [{ label: "Flag per tenant", short: "per-tenant flag" }, { label: "All at once", short: "all at once" }] },
    ],
    facts: [{ id: "F1", text: "Strong read-after-write?", test: "loop on staging", affects: ["D1"] }],
    rules: [
      { id: "r1", level: "block", when: { D3: 2, D6: 1 }, say: "Big-bang cannot sit behind a per-tenant flag.", fix: { decision: "D3", option: 1 } },
      { id: "r2", level: "warn", when: { D1: 2, D6: 2 }, say: "All at once with a bucket each is heavy." },
    ],
  },
});
const results = [];
const check = async (name, fn) => { try { await fn(); results.push([name, true, ""]); } catch (e) { results.push([name, false, String(e.message).split("\n")[0]]); } };
const post = async (b) => (await fetch(base + "/api/todos", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(b) }).then((r) => r.json())).todo;
const get = async (id) => (await fetch(base + "/api/todos/" + id).then((r) => r.json())).todo;
const drop = (id) => fetch(base + `/api/todos/${id}/drop`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
const eq = (a, b, what) => { if (JSON.stringify(a) !== JSON.stringify(b)) throw new Error(`${what}: got ${JSON.stringify(a)}, want ${JSON.stringify(b)}`); };

async function openSet(page, id, list) {
  await page.evaluate(() => { todos.loadedAt = 0; todos.openId = null; return loadTodos(); });
  await page.waitForSelector(`${list} .td-item[data-id="${id}"] .td-row`, { state: "visible" });
  await page.locator(`${list} .td-item[data-id="${id}"] .td-row`).click();
  await page.waitForSelector(`${list} .td-item.open[data-id="${id}"] .ds-set`);
}
const status = (page, list, id) => page.locator(`${list} .td-item[data-id="${id}"] .ds-st`).innerText();
const settle = (page) => page.waitForTimeout(250); // the save and the redraw

for (const dark of [false, true]) {
  const tag = dark ? "dark" : "light";
  const { browser, ctx, page } = await launch({ width: 1280, dark });
  const msgs = [];
  page.on("pageerror", (e) => msgs.push(String(e)));
  try {
    await page.goto(base + "/#/todo", { waitUntil: "load" });
    await page.waitForSelector("#p-todo", { state: "visible" });
    const L = "#p-todo";
    let id;
    await check(`${tag} desktop: the card shows the decided list, risks, every decision and the facts`, async () => {
      id = (await post(SET("Desktop set " + tag))).id;
      await openSet(page, id, L);
      const it = `${L} .td-item[data-id="${id}"]`;
      eq(await page.locator(`${it} .ds-dec`).count(), 3, "decisions");
      eq(await page.locator(`${it} .ds-risk`).count(), 1, "risks");
      eq(await page.locator(`${it} .ds-fact`).count(), 1, "facts");
      const txt = await page.locator(it).innerText();
      for (const w of ["S3 protocol", "UNBLOCKS NOW", "ONE-WAY DOOR", "0/3 decided", "Fact F1 unknown"]) if (!txt.toUpperCase().includes(w.toUpperCase())) throw new Error("missing " + w);
    });
    await check(`${tag} desktop: Accept all fills what is empty and holds back the one-way door`, async () => {
      const it = `${L} .td-item[data-id="${id}"]`;
      await page.locator(`${it} .ds-all`).click(); await settle(page);
      eq(await page.locator(`${it} .ds-opt.on:not(.pend)`).count(), 2, "confirmed picks");
      eq(await page.locator(`${it} .ds-opt.pend`).count(), 1, "pending (one-way) picks");
      if (!(await status(page, L, id)).includes("2/3 decided")) throw new Error("status " + (await status(page, L, id)));
      if (!(await page.locator(`${it} .ds-submit`).isDisabled())) throw new Error("Submit was open with a door unconfirmed");
      await page.screenshot({ path: path.join(out, `decisionset-${tag}-1280.png`) });
      await page.locator(`${it} .ds-confirm`).click(); await settle(page);
      eq(await page.locator(`${it} .ds-submit`).isDisabled(), false, "Submit enabled after confirming");
    });
    await check(`${tag} desktop: a blocking conflict shows, locks Submit, and its fix clears it`, async () => {
      const it = `${L} .td-item[data-id="${id}"]`;
      await page.locator(`${it} .ds-dec[data-dec="D3"] .ds-opt[data-o="2"]`).click(); await settle(page);
      if (!(await status(page, L, id)).includes("1 blocking")) throw new Error("no blocking chip: " + (await status(page, L, id)));
      eq(await page.locator(`${it} .ds-note.block`).count(), 2, "banner on both decisions");
      eq(await page.locator(`${it} .ds-submit`).isDisabled(), true, "Submit locked");
      await page.locator(`${it} .ds-dec[data-dec="D3"] .ds-fix`).click(); await settle(page);
      if (!(await status(page, L, id)).includes("0 conflicts")) throw new Error("not cleared: " + (await status(page, L, id)));
    });
    await check(`${tag} desktop: a warning shows but does not stop Submit`, async () => {
      const it = `${L} .td-item[data-id="${id}"]`;
      await page.locator(`${it} .ds-dec[data-dec="D1"] .ds-opt[data-o="2"]`).click();
      await page.locator(`${it} .ds-dec[data-dec="D6"] .ds-opt[data-o="2"]`).click(); await settle(page);
      if (!(await status(page, L, id)).includes("1 warning")) throw new Error("status " + (await status(page, L, id)));
      eq(await page.locator(`${it} .ds-submit`).isDisabled(), false, "Submit open");
    });
    await check(`${tag} desktop: the draft is on the hub and survives a reload`, async () => {
      const t = await get(id);
      eq(t.set.draft.choices.D1, { option: 2, confirmed: true }, "hub D1");
      await page.reload({ waitUntil: "load" });
      await openSet(page, id, L);
      eq(await page.locator(`${L} .td-item[data-id="${id}"] .ds-dec[data-dec="D1"] .ds-opt.on`).getAttribute("data-o"), "2", "D1 after reload");
    });
    await check(`${tag} desktop: Mark known is saved, and Submit answers the item with the structured result`, async () => {
      const it = `${L} .td-item[data-id="${id}"]`;
      await page.locator(`${it} .ds-fk`).click(); await settle(page);
      eq((await get(id)).set.draft.facts, { F1: true }, "fact");
      await page.locator(`${it} .ds-submit`).click();
      await page.waitForFunction((i) => { const t = todos.items.find((x) => x.id === i); return t && t.state === "answered"; }, id, { timeout: 5000 });
      const t = await get(id);
      eq(t.state, "answered", "state");
      eq(t.set.result.warnings.map((w) => w.rule), ["r2"], "recorded warnings");
      eq(t.set.result.decisions.D1.suggested, false, "D1 was an override");
      eq(t.set.result.facts.F1, "known", "fact in result");
    });
    drop(id);
    await check(`${tag} desktop: no script errors`, async () => { if (msgs.length) throw new Error(msgs.join("; ")); });
  } finally { await browser.close(); }

  const m = await launch({ width: 390, dark });
  const pmsgs = [];
  m.page.on("pageerror", (e) => pmsgs.push(String(e)));
  try {
    await m.page.goto(base + "/", { waitUntil: "load" });
    const L = "#todo";
    let id;
    await m.page.waitForSelector("#todo", { state: "attached" });
    await check(`${tag} phone: the set is a stepper, one decision at a time, with dots`, async () => {
      id = (await post(SET("Phone set " + tag))).id;
      await m.page.evaluate(() => { todos.loadedAt = 0; return loadTodos(); });
      await m.page.waitForSelector("#todo .td-toggle", { state: "visible" });
      if ((await m.page.locator("#todo .td-toggle").getAttribute("aria-expanded")) === "false") await m.page.locator("#todo .td-toggle").click();
      await openSet(m.page, id, L);
      const it = `${L} .td-item[data-id="${id}"]`;
      eq(await m.page.locator(`${it} .ds-dec`).count(), 1, "one decision shown");
      eq(await m.page.locator(`${it} .ds-dots button`).count(), 4, "dots (3 + review)");
      await m.page.screenshot({ path: path.join(out, `decisionset-${tag}-390.png`) });
    });
    await check(`${tag} phone: Next walks through, a pick is saved, and the review lists every answer`, async () => {
      const it = `${L} .td-item[data-id="${id}"]`;
      await m.page.locator(`${it} .ds-opt[data-o="1"]`).click(); await settle(m.page);
      await m.page.locator(`${it} .ds-next`).click(); await settle(m.page);
      eq(await m.page.locator(`${it} .ds-dec`).getAttribute("data-dec"), "D3", "step 2");
      await m.page.locator(`${it} .ds-next`).click(); await settle(m.page);
      await m.page.locator(`${it} .ds-next`).click(); await settle(m.page);
      eq(await m.page.locator(`${it} .ds-rv`).count(), 3, "review rows");
      if (!(await m.page.locator(`${it} .ds-review`).innerText()).includes("1 bucket")) throw new Error("D1 missing from the review");
      eq((await get(id)).set.draft.choices.D1, { option: 1, confirmed: true }, "hub D1");
      await m.page.screenshot({ path: path.join(out, `decisionset-${tag}-390-review.png`) });
    });
    await check(`${tag} phone: no horizontal scroll, and Accept all then Submit on the review screen`, async () => {
      const it = `${L} .td-item[data-id="${id}"]`;
      if (await m.page.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw new Error("the page scrolls sideways");
      await m.page.locator(`${it} .ds-all`).click(); await settle(m.page);
      eq(await m.page.locator(`${it} .ds-submit`).isDisabled(), true, "one-way door held back");
      await m.page.locator(`${it} .ds-rv`).nth(1).click(); await settle(m.page);
      await m.page.locator(`${it} .ds-confirm`).click(); await settle(m.page);
      await m.page.locator(`${it} .ds-next`).click(); await settle(m.page); await m.page.locator(`${it} .ds-next`).click(); await settle(m.page);
      await m.page.locator(`${it} .ds-submit`).click();
      await m.page.waitForFunction((i) => { const t = todos.items.find((x) => x.id === i); return t && t.state === "answered"; }, id, { timeout: 5000 });
    });
    drop(id);
    await check(`${tag} phone: no script errors`, async () => { if (pmsgs.length) throw new Error(pmsgs.join("; ")); });
  } finally { await m.browser.close(); }
}

// A hub-made set from a report: its links (the Page first, "Full report" opens the stored report in place, the transcript last) and a
// side panel that stays inside the window at common desktop widths and on a phone.
const LINKSET = (q) => ({ ...SET(q), links: [
  { label: "Page: Review to-do UX", url: "http://127.0.0.1:1/p/pg_454cbc823b" },
  { label: "Full report", handoff: "hfb35bacd8016", kind: "report" },
  { label: "Transcript", handoff: "hfb35bacd8016", kind: "transcript" }] });
for (const dark of [false, true]) {
  const tag = dark ? "dark" : "light";
  for (const w of [390, 1280, 1440, 1600, 2000]) {
    const { browser, page } = await launch({ width: w, height: w < 500 ? 844 : 900, dark });
    const msgs = [];
    page.on("pageerror", (e) => msgs.push(String(e)));
    let id;
    try {
      const phone = w < 500, L = phone ? "#todo" : "#p-todo";
      await page.goto(base + (phone ? "/" : "/#/todo"), { waitUntil: "load" });
      await page.waitForSelector(L, { state: "attached" });
      // A stand-in handoff with a report, in the page only; kept across a read of the hub's own ledger (a changed{ledger}).
      // Put in before the item is filed, so the item is drawn with its report known. And only once no ledger read is on the
      // wire: loadLedger runs setLedger(await api(...)), which takes the setLedger of before the wait, so a read the page
      // started at load and the hub answers after this would put the hub's ledger back without the report (seen on CI).
      await page.evaluate(async () => {
        for (let i = 0; i < 200 && (ledger.on !== true || ledger.inflight); i++) await new Promise((r) => setTimeout(r, 25));
        const add = () => { if (!(ledger.entries || []).some((e) => e.id === "hfb35bacd8016")) (ledger.entries = ledger.entries || []).push({ id: "hfb35bacd8016", final_report: "## Summary\nMockup is the Page. REPORT-BODY-MARK" }); };
        add();
        if (!window.__keepRep) { window.__keepRep = true; const setLedger0 = setLedger; window.setLedger = (d) => { setLedger0(d); add(); }; }
      });
      id = (await post(LINKSET(`Linked set ${tag} ${w}`))).id;
      if (phone) {
        await page.evaluate(() => { todos.loadedAt = 0; return loadTodos(); });
        await page.waitForSelector("#todo .td-toggle", { state: "visible" });
        if ((await page.locator("#todo .td-toggle").getAttribute("aria-expanded")) === "false") await page.locator("#todo .td-toggle").click();
      }
      await openSet(page, id, L);
      const it = `${L} .td-item[data-id="${id}"]`;
      await check(`${tag} ${w}: links read Page first, "Full report" has no duplicated handoff, the report opens in place`, async () => {
        const links = phone ? `${it} .td-links a` : `${it} .td-dlinks a`;
        await page.waitForFunction((sel) => [...document.querySelectorAll(sel)].some((a) => a.innerText === "Full report"), links, { timeout: 5000 }).catch(() => {});
        const txt = await page.locator(links).allInnerTexts();
        eq(txt, ["Page: Review to-do UX", "Full report", "Transcript"], "link labels");
        if ((await page.locator(it).innerText()).includes("(handoff")) throw new Error("a link still says (handoff …)");
        await page.locator(`${links}`).nth(1).click(); await settle(page);
        if (!(await page.locator(`${it} details.td-rep[open]`).innerText()).includes("REPORT-BODY-MARK")) throw new Error("the report did not open in place");
      });
      await check(`${tag} ${w}: the answer panel fits the window (Accept all, Submit, Done, Drop)`, async () => {
        const r = await page.evaluate((sel) => {
          const bar = document.querySelector(sel + " .ds-bar").getBoundingClientRect();
          const bs = ["ds-all", "ds-submit", "td-done", "td-drop"].map((c) => { const e = document.querySelector(sel + " .ds-bar ." + c).getBoundingClientRect(); return [c, Math.round(e.left), Math.round(e.right)]; });
          return { vw: innerWidth, sw: document.documentElement.scrollWidth, bar: [Math.round(bar.left), Math.round(bar.right)], bs };
        }, it);
        if (r.sw > r.vw) throw new Error("the page scrolls sideways " + JSON.stringify(r));
        for (const [c, l, rt] of r.bs) if (l < r.bar[0] - 1 || rt > r.bar[1] + 1 || rt > r.vw) throw new Error(`${c} sticks out: ` + JSON.stringify(r));
        await page.screenshot({ path: path.join(out, `decisionset-links-${tag}-${w}.png`) });
      });
      await check(`${tag} ${w}: no script errors`, async () => { if (msgs.length) throw new Error(msgs.join("; ")); });
    } finally { if (id) drop(id); await browser.close(); }
  }
}
// Quick picks on a slow connection. The draft's saves and the list's reads pass a gate in the page: a held save has
// reached the hub and its answer waits (the moment in which a pick was once lost); a slow one takes 300 ms.
for (const dark of [false, true]) {
  for (const w of [390, 1280]) {
    const phone = w < 500, tag = `${dark ? "dark" : "light"} ${w} slow`, L = phone ? "#todo" : "#p-todo";
    const { browser, page } = await launch({ width: w, height: phone ? 844 : 900, dark });
    const msgs = [], ids = [], STEP = { D1: 0, D3: 1, D6: 2 };
    page.on("pageerror", (e) => msgs.push(String(e)));
    const until = async (what, pred) => { for (let i = 0; i < 200; i++) { if (await pred()) return; await new Promise((r) => setTimeout(r, 25)); } throw new Error("never: " + what); };
    // The gate is around the page's own fetch. save: open, slow, held (the hub has it, its answer waits), fail, failheld;
    // lists held: what the hub had then, answered late.
    const gate = (o) => page.evaluate((x) => { Object.assign(window.__gate, x); }, o);
    const heldN = () => page.evaluate(() => window.__gate.held.length);
    const heldIs = (n, what) => until(what, async () => (await heldN()) === n);
    const free = () => page.evaluate(() => { window.__gate.held.shift()(); }); // answers the oldest held save
    const open = () => page.evaluate(() => { const g = window.__gate; g.save = g.lists = "open"; for (const r of g.held.splice(0).concat(g.heldLists.splice(0))) r(); });
    const quiet = () => until("the page has saved everything", () => page.evaluate(() => !todos.setQ.size && !todos.setBusy.size));
    try {
      await page.addInitScript(() => {
        const g = window.__gate = { save: "open", lists: "open", held: [], heldLists: [], sent: [], submits: 0 };
        const real = window.fetch.bind(window), wait = (ms) => new Promise((r) => setTimeout(r, ms)), hold = (q) => new Promise((r) => q.push(r));
        window.fetch = async (url, o = {}) => {
          const u = new URL(url && url.url || url, location.href).pathname;
          if (/^\/api\/todos\/[^/]+\/submit$/.test(u)) g.submits++;
          if (u === "/api/todos" && g.lists === "held" && (!o.method || o.method === "GET")) { const r = await real(url, o); await hold(g.heldLists); return r; }
          if (!/^\/api\/todos\/[^/]+\/draft$/.test(u)) return real(url, o);
          const m = g.save;
          g.sent.push(JSON.parse(o.body));
          if (m === "failheld") await hold(g.held);
          if (m === "fail" || m === "failheld") throw new TypeError("Failed to fetch");
          if (m === "slow") await wait(150);
          const r = await real(url, o);
          if (m === "slow") await wait(150);
          if (m === "held") await hold(g.held);
          return r;
        };
      });
      await page.goto(base + (phone ? "/" : "/#/todo"), { waitUntil: "load" });
      await page.waitForSelector(L, { state: "attached" });
      let id, it;
      const start = async (what) => {
        await open(); await page.evaluate(() => { window.__gate.sent = []; });
        ids.push(id = (await post(SET(`Slow set ${tag} ${what}`))).id);
        it = `${L} .td-item[data-id="${id}"]`;
        await page.evaluate(() => { todos.loadedAt = 0; return loadTodos(); });
        if (phone) {
          await page.waitForSelector("#todo .td-toggle", { state: "visible" });
          if ((await page.locator("#todo .td-toggle").getAttribute("aria-expanded")) === "false") await page.locator("#todo .td-toggle").click();
        }
        await openSet(page, id, L);
      };
      const step = (i) => page.locator(`${it} .ds-dots button`).nth(i).click();
      const pick = async (d, o) => { if (phone) await step(STEP[d]); await page.locator(`${it} .ds-dec[data-dec="${d}"] .ds-opt[data-o="${o}"]`).click(); };
      // What the screen shows, decision by decision.
      const shown = async () => {
        const r = {};
        for (const d of Object.keys(STEP)) {
          if (phone) await step(STEP[d]);
          const on = page.locator(`${it} .ds-dec[data-dec="${d}"] .ds-opt.on`);
          r[d] = (await on.count()) ? Number(await on.getAttribute("data-o")) : 0;
        }
        return r;
      };
      const hub = async () => { const c = (await get(id)).set.draft.choices || {}; return Object.fromEntries(Object.keys(STEP).map((d) => [d, (c[d] || {}).option || 0])); };
      const hubIs = (want) => until("the hub has " + JSON.stringify(want), async () => JSON.stringify(await hub()) === JSON.stringify(want));
      const submit = async () => { if (phone) await step(3); await page.locator(`${it} .ds-submit`).click(); };
      const answered = () => until("the set is answered", async () => (await get(id)).state === "answered");

      await check(`${tag}: a second pick stays when the first save is answered, and a third made then keeps it`, async () => {
        await start("picks"); await gate({ save: "held" });
        await pick("D1", 2);
        await heldIs(1, "the first save is out");
        await pick("D6", 2);
        eq(await shown(), { D1: 2, D3: 0, D6: 2 }, "both picks at once");
        await free(); // the first save's answer knows nothing of D6
        await heldIs(1, "the second save is out");
        eq(await shown(), { D1: 2, D3: 0, D6: 2 }, "after the first answer");
        await page.screenshot({ path: path.join(out, `decisionset-slow-${dark ? "dark" : "light"}-${w}.png`) });
        await pick("D3", 1);
        await free();
        await heldIs(1, "the third save is out");
        eq(await shown(), { D1: 2, D3: 1, D6: 2 }, "after the second answer");
        await open();
        await hubIs({ D1: 2, D3: 1, D6: 2 });
        eq(await shown(), { D1: 2, D3: 1, D6: 2 }, "after every answer");
      });
      await check(`${tag}: a changed mind keeps the last pick, and a list read before the save does not undo it`, async () => {
        await start("change"); await gate({ save: "held" });
        await pick("D1", 1);
        await heldIs(1, "the first save is out");
        await pick("D1", 2);
        await page.evaluate(() => { todos.loadedAt = 0; return loadTodos(); }); // the hub's list still says 1
        eq(await shown(), { D1: 2, D3: 0, D6: 0 }, "after a read of the list");
        await free();
        await heldIs(1, "the second save is out");
        eq(await shown(), { D1: 2, D3: 0, D6: 0 }, "after the first answer");
        await open(); await hubIs({ D1: 2, D3: 0, D6: 0 });
        // A list read before a save and answered after it.
        await gate({ lists: "held" });
        await page.evaluate(() => { todos.loadedAt = 0; loadTodos(); });
        await until("the list is read", () => page.evaluate(() => window.__gate.heldLists.length));
        await pick("D6", 1); await hubIs({ D1: 2, D3: 0, D6: 1 });
        await quiet();
        await open();
        await page.waitForFunction(() => !todos.inflight);
        eq(await shown(), { D1: 2, D3: 0, D6: 1 }, "after the late list");
      });
      await check(`${tag}: quick picks with 300 ms saves and Submit at once send every pick, with its warning`, async () => {
        await start("submit"); await gate({ save: "slow" });
        await pick("D1", 2); await pick("D3", 1); await pick("D6", 2);
        await submit(); await answered();
        const r = (await get(id)).set.result;
        eq(Object.fromEntries(Object.entries(r.decisions).map(([k, v]) => [k, v.option])), { D1: 2, D3: 1, D6: 2 }, "submitted");
        eq((r.warnings || []).map((x) => x.rule), ["r2"], "warnings");
      });
      await check(`${tag}: a pick on a screen behind another device's keeps both, and the last pick on one decision wins`, async () => {
        await start("devices");
        const other = async (choices) => {
          const rev = (await get(id)).set.draft.rev;
          const r = await fetch(base + `/api/todos/${id}/draft`, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ rev, choices }) });
          eq(r.status, 200, "the other device's save"); return rev;
        };
        await page.waitForFunction(() => !todos.inflight);
        await gate({ lists: "held" }); // this page does not hear of the other device's picks
        const old = await other({ D1: { option: 1, confirmed: true }, D3: { option: 1, confirmed: true } });
        eq(await shown(), { D1: 0, D3: 0, D6: 0 }, "the page is behind");
        await pick("D6", 2);
        await hubIs({ D1: 1, D3: 1, D6: 2 });
        await quiet();
        eq(await shown(), { D1: 1, D3: 1, D6: 2 }, "the page after its save");
        const sent = await page.evaluate(() => window.__gate.sent);
        if (!sent.length || sent.some((b) => typeof b.rev !== "number")) throw new Error("a save went out without the draft's revision");
        await other({ D1: { option: 1, confirmed: true }, D3: { option: 2, confirmed: true }, D6: { option: 2, confirmed: true } });
        await pick("D1", 2);
        await hubIs({ D1: 2, D3: 2, D6: 2 });
        const r = await fetch(base + `/api/todos/${id}/draft`, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ rev: old, choices: {} }) });
        eq([r.status, (await r.json()).code], [409, "draft_changed"], "a save on an old revision");
        await hubIs({ D1: 2, D3: 2, D6: 2 });
        await open();
      });
      await check(`${tag}: a save that fails takes a pick back and says so; with a newer pick waiting, both are saved`, async () => {
        await start("failure"); await gate({ save: "fail" });
        await pick("D1", 2);
        await page.waitForFunction(() => /^Not saved: /.test(document.getElementById("toast").textContent) && !todos.setQ.size);
        eq(await shown(), { D1: 0, D3: 0, D6: 0 }, "what is not saved is not shown");
        await gate({ save: "failheld" });
        await pick("D1", 2);
        await heldIs(1, "the save is out");
        await pick("D6", 2); await gate({ save: "open" }); await free();
        await hubIs({ D1: 2, D3: 0, D6: 2 });
        eq(await shown(), { D1: 2, D3: 0, D6: 2 }, "both");
      });
      await check(`${tag}: Submit is not sent when the pick before it could not be saved`, async () => {
        await pick("D3", 1); await hubIs({ D1: 2, D3: 1, D6: 2 });
        await gate({ save: "failheld", submits: 0 });
        await pick("D1", 1);
        await heldIs(1, "the save is out");
        await submit(); await free();
        await quiet();
        eq([await page.evaluate(() => window.__gate.submits), (await get(id)).state], [0, "open"], "submits sent, state");
        await open();
      });
      await check(`${tag}: no script errors`, async () => { if (msgs.length) throw new Error(msgs.join("; ")); });
    } finally { for (const i of ids) drop(i); await browser.close(); }
  }
}
for (const [n, ok, why] of results) console.log(`${ok ? "PASS" : "FAIL"}  ${n}${ok ? "" : "  -- " + why}`);
process.exit(results.some((r) => !r[1]) ? 1 : 0);
