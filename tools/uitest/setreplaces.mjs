// Decision sets revised with `todo set create --replaces` (internal/server/todoset.go, #151): answer two
// decisions in the app, replace the set with one that keeps those two and adds a third, and the new card says
// "replaces t…" and marks both answers "carried from the earlier set"; the old set is superseded. Phone (390)
// and desktop, light and dark. Waits are on state (selectors, the item's state), never on time.
//
//   node setreplaces.mjs BASE_URL OUT_DIR
import fs from "node:fs";
import path from "node:path";
import { launch } from "./lib.mjs";

const [base, out] = process.argv.slice(2);
fs.mkdirSync(out, { recursive: true });
const D1 = { id: "D1", title: "Worker size", question: "How big is one worker?", recommend: 1, options: [{ label: "2 vCPU / 8 GiB" }, { label: "4 vCPU / 16 GiB" }] };
const D2 = { id: "D2", title: "Region", recommend: 1, options: [{ label: "us-east-1" }, { label: "eu-west-1" }] };
const D3 = { id: "D3", title: "Backups", recommend: 1, options: [{ label: "Nightly" }, { label: "Hourly" }] };
const SET = (q, decisions, replaces) => ({ question: q, kind: "decision", no_wait: true, ...(replaces ? { replaces } : {}), set: { decisions } });
const results = [];
const check = async (name, fn) => { try { await fn(); results.push([name, true, ""]); } catch (e) { results.push([name, false, String(e.message).split("\n")[0]]); } };
const post = async (b) => {
  const r = await fetch(base + "/api/todos", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(b) });
  const j = await r.json();
  if (r.status !== 201) throw new Error(`add = ${r.status} ${JSON.stringify(j)}`);
  return j.todo;
};
const get = async (id) => (await fetch(base + "/api/todos/" + id).then((r) => r.json())).todo;
const drop = (id) => fetch(base + `/api/todos/${id}/drop`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
const eq = (a, b, what) => { if (JSON.stringify(a) !== JSON.stringify(b)) throw new Error(`${what}: got ${JSON.stringify(a)}, want ${JSON.stringify(b)}`); };
const hubDraft = (id, pred) => async () => { for (let i = 0; i < 100; i++) { const t = await get(id); if (pred(t.set.draft)) return t; await new Promise((r) => setTimeout(r, 50)); } throw new Error("the hub never got the draft"); };

async function openSet(page, id, list) {
  await page.evaluate(() => { todos.loadedAt = 0; todos.openId = null; return loadTodos(); });
  await page.waitForSelector(`${list} .td-item[data-id="${id}"] .td-row`, { state: "visible" });
  await page.locator(`${list} .td-item[data-id="${id}"] .td-row`).click();
  await page.waitForSelector(`${list} .td-item.open[data-id="${id}"] .ds-set`);
}

for (const dark of [false, true]) {
  for (const width of [390, 1280]) {
    const tag = `${dark ? "dark" : "light"} ${width}`, phone = width < 500, L = phone ? "#todo" : "#p-todo", sfx = `${dark ? "dark" : "light"}-${width}`;
    const { browser, page } = await launch({ width, height: phone ? 844 : 900, dark });
    const msgs = [];
    page.on("pageerror", (e) => msgs.push(String(e)));
    let oldId, newId;
    try {
      await page.goto(base + (phone ? "/" : "/#/todo"), { waitUntil: "load" });
      await page.waitForSelector(L, { state: "attached" });
      oldId = (await post(SET("Worker plan " + tag, [D1, D2]))).id;
      if (phone) {
        await page.evaluate(() => { todos.loadedAt = 0; return loadTodos(); });
        await page.waitForSelector("#todo .td-toggle", { state: "visible" });
        if ((await page.locator("#todo .td-toggle").getAttribute("aria-expanded")) === "false") await page.locator("#todo .td-toggle").click();
      }
      await openSet(page, oldId, L);
      const it = (id) => `${L} .td-item[data-id="${id}"]`;
      const dec = (id, d) => `${it(id)} .ds-dec[data-dec="${d}"]`;
      const sw = () => page.evaluate(() => document.documentElement.scrollWidth > innerWidth);

      await check(`${tag}: answer two decisions in the app`, async () => {
        await page.locator(`${dec(oldId, "D1")} .ds-opt[data-o="2"]`).click();
        await hubDraft(oldId, (dr) => dr.choices && dr.choices.D1 && dr.choices.D1.option === 2)();
        if (phone) await page.locator(`${it(oldId)} .ds-next`).click();
        await page.waitForSelector(dec(oldId, "D2"));
        await page.locator(`${dec(oldId, "D2")} .ds-opt[data-o="2"]`).click();
        await hubDraft(oldId, (dr) => dr.choices.D2 && dr.choices.D2.option === 2)();
        await page.screenshot({ path: path.join(out, `setreplaces-before-${sfx}.png`) });
      });
      await check(`${tag}: replace the set; the old one is superseded`, async () => {
        newId = (await post(SET("Worker plan, revised " + tag, [D1, D2, D3], oldId))).id;
        const o = await get(oldId);
        eq([o.state, o.set.superseded_by], ["superseded", newId], "old set");
      });
      await check(`${tag}: the new card says replaces and marks both answers carried`, async () => {
        await openSet(page, newId, L);
        const row = await page.locator(`${it(newId)} .td-repl`).first().innerText();
        if (!row.startsWith("replaces " + oldId.slice(0, 6))) throw new Error("chip: " + row);
        if (phone) {
          // The stepper: D1 here, D2 next, then the review lists both as carried.
          await page.waitForSelector(`${dec(newId, "D1")} .td-carried`);
          await page.screenshot({ path: path.join(out, `setreplaces-carried-${sfx}.png`) });
          for (let i = 0; i < 3; i++) await page.locator(`${it(newId)} .ds-next`).click();
          await page.waitForSelector(`${it(newId)} .ds-review`);
          eq(await page.locator(`${it(newId)} .ds-review .td-carried`).count(), 2, "carried in the review");
          await page.screenshot({ path: path.join(out, `setreplaces-review-${sfx}.png`) });
        } else {
          eq(await page.locator(`${it(newId)} .td-carried`).count(), 2, "carried marks");
          eq(await page.locator(`${dec(newId, "D3")} .td-carried`).count(), 0, "D3 carried");
          if (!(await page.locator(`${dec(newId, "D1")} .ds-opt[data-o="2"]`).getAttribute("class")).includes("on")) throw new Error("D1's answer is not shown");
          await page.screenshot({ path: path.join(out, `setreplaces-carried-${sfx}.png`) });
        }
        if (!(await page.locator(`${it(newId)} .ds-st`).innerText()).includes("2/3 decided")) throw new Error("status " + (await page.locator(`${it(newId)} .ds-st`).innerText()));
        if (await sw()) throw new Error("the page scrolls sideways");
      });
      await check(`${tag}: changing a carried answer clears its mark`, async () => {
        if (phone) { await page.locator(`${it(newId)} .ds-rv[data-step="0"]`).click(); await page.waitForSelector(dec(newId, "D1")); }
        await page.locator(`${dec(newId, "D1")} .ds-opt[data-o="1"]`).click();
        await hubDraft(newId, (dr) => dr.choices.D1 && dr.choices.D1.option === 1 && !dr.choices.D1.carried)();
        await page.waitForFunction((s) => !document.querySelector(s), `${dec(newId, "D1")} .td-carried`, { timeout: 5000 });
      });
      await check(`${tag}: the old set's deep link reads superseded, read only`, async () => {
        await page.evaluate((id) => { location.hash = "#/todo/" + id; }, oldId);
        await page.waitForSelector(`${it(oldId)} .td-deepnote`, { state: "visible" });
        const n = await page.locator(`${it(oldId)} .td-deepnote`).first().innerText();
        if (!n.includes("Replaced by a revised set")) throw new Error("note: " + n);
        eq(await page.locator(`${it(oldId)} .td-drop`).count(), 0, "Drop on a superseded set");
        await page.screenshot({ path: path.join(out, `setreplaces-old-${sfx}.png`) });
      });
      await check(`${tag}: no script errors`, async () => { if (msgs.length) throw new Error(msgs.join("; ")); });
    } finally { if (newId) await drop(newId); else if (oldId) await drop(oldId); await browser.close(); }
  }
}
for (const [n, ok, why] of results) console.log(`${ok ? "PASS" : "FAIL"}  ${n}${ok ? "" : "  -- " + why}`);
process.exit(results.some((r) => !r[1]) ? 1 : 0);
