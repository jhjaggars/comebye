// Pages and To do with floating chrome (#142 slice 2d; index.html "Pages on floating chrome"): below 1100px the Pages
// screen's header is two glass capsules over its list, and an open Page's bar is two capsules over the Page. At 390x844
// and 844x390 (an iPhone's insets emulated), light and dark:
//   - the list: the left capsule is back, "Pages" and the count; the right one is ⋮; each button at least 44x44 and what
//     a tap at its middle hits; ⋮ opens the screen menu and back leaves Pages;
//   - the filter, the sort and the view switch start under the capsules at rest and scroll with the list, under them;
//   - an open Page: back, the title and the version at the left; About, Chat and ⋯ at the right (each 44x44 or more,
//     what a tap hits); the Page's frame starts under the capsules; About and ⋯ open their popovers; back is the list;
//   - the offline strip is a chip under (beside, in landscape) the left capsule of the list and of an open Page;
//   - To do (the card at the head of the agent list on a phone): #/todo scrolls it to just under the list's capsules;
// and at 1280 the Pages header and an open Page's bar are the desktop's as before: no fixed band, no glass, the
// wrappers laid out as if absent, the Page's bar 48px tall.
//
//   node pagesfloat.mjs BASE OUT_DIR       (env: COMEBYE_BIN, COMEBYE_STATE_DIR)
import { launch } from "./lib.mjs";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const [base, out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, stateDir = process.env.COMEBYE_STATE_DIR;
if (!bin || !stateDir) { console.error("pagesfloat.mjs: set COMEBYE_BIN and COMEBYE_STATE_DIR"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
let failed = 0;
async function check(name, fn) {
  try { await fn(); console.log("ok   " + name); }
  catch (e) { failed++; console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const IPHONE = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1";

// Enough Pages that the list scrolls on a phone, published with the real CLI; and one To do item, so the card shows.
const work = fs.mkdtempSync(path.join(os.tmpdir(), "pagesfloat-ui-"));
let pid = "";
for (let i = 1; i <= 8; i++) {
  const f = path.join(work, `p${i}.html`);
  fs.writeFileSync(f, `<!doctype html><html><head><meta charset="utf-8"><title>Float ${i}</title></head><body><h1>Float ${i}</h1><p>${"A line of text. ".repeat(40)}</p></body></html>`);
  const o = execFileSync(bin, ["publish", f, "--key", `pagesfloat-${i}`, "--title", `Float demo ${i}`], { env: { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: "fx4:p1" }, encoding: "utf8" });
  pid = o.match(/pg_[0-9a-f]{10}/)[0];
}
const todo = await (await fetch(base + "/api/todos", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ no_wait: true, kind: "decision", question: "pagesfloat: a To do item", context: "ctx" }) })).json();
if (!todo.todo) throw new Error("add: " + JSON.stringify(todo));

const rect = (page, q) => page.evaluate((q) => { const e = document.querySelector(q); if (!e || !e.getClientRects().length) return null; const r = e.getBoundingClientRect(); return { l: r.left, t: r.top, r: r.right, b: r.bottom, w: r.width, h: r.height }; }, q);
const overlap = (a, b) => Math.min(a.r, b.r) - Math.max(a.l, b.l) > 0.5 && Math.min(a.b, b.b) - Math.max(a.t, b.t) > 0.5;
const shown = (page, q) => page.evaluate((q) => [...document.querySelectorAll(q)].filter((e) => e.getClientRects().length).map((e) => e.id || (e.tagName + ":" + e.textContent.trim())), q);
const LIST = "#pages > header", VIEW = "#pgs-view > header";
async function openPages(page) {
  await page.goto(base + "/#/pages", { waitUntil: "load" });
  await page.waitForSelector("#pgs-items .pgs-card", { state: "visible" });
  await page.waitForFunction(() => /\d+ pages?/.test(document.getElementById("pgs-count").textContent));
  await page.evaluate(() => { document.querySelector("#pages .pgs-list").scrollTop = 0; });
  await page.waitForTimeout(400);
}
async function openPage(page) {
  await page.goto(base + "/#/pages/" + pid, { waitUntil: "load" });
  await page.waitForSelector("#pgs-view iframe.pgs-frame", { state: "visible" });
  await page.waitForTimeout(400);
}
// Each button: 44x44 or more, apart from the others, and what a tap at its middle hits.
async function targets(page, ids, why) {
  const boxes = [];
  for (const q of ids) {
    const b = await rect(page, q);
    if (!b) { why.push(q + " is not shown"); continue; }
    if (b.w < 44 || b.h < 44) why.push(`${q} is ${b.w}x${b.h}`);
    const hit = await page.evaluate(([q, x, y]) => { const e = document.elementFromPoint(x, y); return !!e && !!e.closest(q); }, [q, (b.l + b.r) / 2, (b.t + b.b) / 2]);
    if (!hit) why.push(`a tap at the middle of ${q} lands elsewhere`);
    for (const [p, c] of boxes) if (overlap(b, c)) why.push(`${q} and ${p} overlap`);
    boxes.push([q, b]);
  }
}
async function capsules(page, root, why, st) {
  const capL = await rect(page, root + " .fc-cap-l"), capR = await rect(page, root + " .fc-cap-r");
  if (!capL || !capR) throw new Error("no capsules: " + JSON.stringify({ capL, capR }));
  if (overlap(capL, capR)) why.push("the capsules overlap");
  if (capL.t < Math.max(12, st)) why.push(`the capsules start at ${capL.t}, inside the status bar (${st})`);
  const glass = await page.evaluate((q) => getComputedStyle(document.querySelector(q), "::before").backdropFilter, root + " .fc-cap-l");
  if (!glass || glass === "none") why.push("the left capsule has no glass");
  if (await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)) why.push("the page scrolls sideways");
  return { capL, capR };
}

for (const [width, height] of [[390, 844], [844, 390]]) {
  const land = width > height, st = land ? 0 : 47;
  for (const theme of ["light", "dark"]) {
    const tag = `${width}x${height} ${theme}`;
    const { browser: owner } = await launch({ dark: theme === "dark" });
    const ctx = await owner.newContext({ viewport: { width, height }, deviceScaleFactor: 2, isMobile: true, hasTouch: true, colorScheme: theme, userAgent: IPHONE, bypassCSP: true });
    const page = await ctx.newPage();
    const errs = [];
    page.on("pageerror", (e) => errs.push(String(e)));
    page.setDefaultTimeout(8000);
    await page.addInitScript((t) => { try { localStorage.setItem("comebye.theme", t); } catch {} }, theme);
    const cdp = await ctx.newCDPSession(page);
    await cdp.send("Emulation.setSafeAreaInsetsOverride", { insets: land ? { top: 0, bottom: 21, left: 47, right: 47 } : { top: 47, bottom: 34, left: 0, right: 0 } });
    try {
      await check(`${tag}: Pages: back, Pages and the count at the left; ⋮ at the right; 44x44, what a tap hits`, async () => {
        await openPages(page);
        const why = [];
        const left = await shown(page, LIST + " .fc-cap-l > :not(.fc-chips, .fc-sep)");
        if (!(await rect(page, LIST + " .fc-sep"))) why.push("no · between Pages and the count");
        if (!(left.length === 3 && left[0] === "pgs-back" && left[1] === "H1:Pages" && left[2] === "pgs-count")) why.push("the left capsule holds " + JSON.stringify(left));
        const right = await page.evaluate((q) => [...document.querySelectorAll(q)].filter((e) => e.getClientRects().length).map((e) => e.className), LIST + " .fc-cap-r > *");
        if (JSON.stringify(right) !== JSON.stringify(["bell scr-more"])) why.push("the right capsule holds " + JSON.stringify(right));
        await targets(page, ["#pgs-back", LIST + " .scr-more"], why);
        const { capL } = await capsules(page, LIST, why, st);
        const count = await page.evaluate(() => document.getElementById("pgs-count").textContent);
        const cb = await rect(page, "#pgs-count");
        if (!cb || cb.r > capL.r) why.push(`the count ("${count}") is not inside the left capsule`);
        if (why.length) throw new Error(why.join("\n"));
        await page.screenshot({ path: `${out}/pagesfloat-list-${width}x${height}-${theme}.png` });
      });

      await check(`${tag}: Pages: ⋮ opens the screen menu; back leaves Pages`, async () => {
        await openPages(page);
        await page.locator(LIST + " .scr-more").click();
        await page.waitForSelector("#scr-menu:not([hidden])", { timeout: 3000 });
        await page.keyboard.press("Escape");
        await page.waitForTimeout(300);
        await page.locator("#pgs-back").click();
        await page.waitForSelector("#pages", { state: "hidden", timeout: 3000 });
      });

      await check(`${tag}: Pages: the tools start under the capsules and scroll with the list, under them`, async () => {
        await openPages(page);
        const why = [];
        const caps = Math.max((await rect(page, LIST + " .fc-cap-l")).b, (await rect(page, LIST + " .fc-cap-r")).b);
        const t0 = await rect(page, "#pages .pgs-tools");
        if (t0.t < caps) why.push(`at rest the tools (${t0.t}) are under the capsules (${caps})`);
        if (t0.t > caps + 30) why.push(`at rest the tools (${t0.t}) start far below the capsules (${caps})`);
        const sy = await page.evaluate(() => { const l = document.querySelector("#pages .pgs-list"); l.scrollTop = 200; return l.scrollTop; });
        await page.waitForTimeout(300);
        if (sy < 40) throw new Error("the list does not scroll: scrollTop " + sy);
        const t1 = await rect(page, "#pages .pgs-tools");
        if (Math.abs(t0.t - t1.t - sy) > 1) why.push(`the tools moved ${t0.t - t1.t}, the list ${sy}`);
        const capL = await rect(page, LIST + " .fc-cap-l");
        if (capL.t < Math.max(12, st)) why.push("the left capsule moved with the list: " + capL.t);
        // Between the capsules a card shows: the band lies over it, nothing else.
        const under = await page.evaluate(() => {
          const l = document.querySelector("#pages > header .fc-cap-l").getBoundingClientRect(), r = document.querySelector("#pages > header .fc-cap-r").getBoundingClientRect();
          const e = document.elementFromPoint((l.right + r.left) / 2, (l.top + l.bottom) / 2);
          return e ? (e.closest(".pgs-list") ? "list" : e.closest("#pages > header") ? "header" : e.tagName) : null;
        });
        if (under !== "list") why.push("between the capsules: " + under);
        await page.screenshot({ path: `${out}/pagesfloat-scrolled-${width}x${height}-${theme}.png` });
        if (why.length) throw new Error(why.join("\n"));
      });

      await check(`${tag}: an open Page: back, title and version at the left; About, Chat and ⋯ at the right; the Page starts under them`, async () => {
        await openPage(page);
        const why = [];
        const left = await shown(page, VIEW + " .fc-cap-l > :not(.fc-chips)");
        if (!(left.length === 3 && left[0] === "pgs-vback" && /^H2:Float demo/.test(left[1]) && left[2] === "pgs-vpill")) why.push("the left capsule holds " + JSON.stringify(left));
        const right = await shown(page, VIEW + " .fc-cap-r > *");
        if (JSON.stringify(right) !== JSON.stringify(["pgs-infob", "pgs-chat", "pgs-menub"])) why.push("the right capsule holds " + JSON.stringify(right));
        await targets(page, ["#pgs-vback", "#pgs-infob", "#pgs-chat", "#pgs-menub"], why);
        const { capL, capR } = await capsules(page, VIEW, why, st);
        const f = await rect(page, "#pgs-view iframe.pgs-frame");
        if (!f || f.t < Math.max(capL.b, capR.b)) why.push(`the Page's frame starts at ${f && f.t}, under the capsules (${Math.max(capL.b, capR.b)})`);
        if (f && f.b < height - 1) why.push(`the frame ends at ${f.b}, short of the screen (${height})`);
        if (why.length) throw new Error(why.join("\n"));
        await page.screenshot({ path: `${out}/pagesfloat-page-${width}x${height}-${theme}.png` });
      });

      await check(`${tag}: an open Page: About and ⋯ open; back is the list`, async () => {
        await openPage(page);
        for (const [b, pop] of [["#pgs-infob", "#pgs-infopop"], ["#pgs-menub", "#pgs-menu"]]) {
          await page.locator(b).click();
          await page.waitForSelector(pop + ":not([hidden])", { timeout: 3000 }).catch(() => { throw new Error(`${b} does not open ${pop}`); });
          await page.keyboard.press("Escape");
          await page.waitForSelector(pop, { state: "hidden", timeout: 3000 });
        }
        await page.locator("#pgs-vback").click();
        await page.waitForSelector("#pgs-items .pgs-card", { state: "visible", timeout: 3000 });
        if (!(await rect(page, LIST + " .fc-cap-l"))) throw new Error("back from a Page: the list's capsules are not shown");
      });

      for (const [what, open, root] of [["Pages", openPages, LIST], ["an open Page", openPage, VIEW]]) {
        await check(`${tag}: ${what}: the offline strip is a chip ${land ? "beside" : "under"} the left capsule`, async () => {
          await open(page);
          await ctx.setOffline(true);
          try {
            await page.waitForFunction(() => { const h = document.getElementById("hub-strip"); return h && !h.hidden && h.dataset.kind === "offline" && h.parentElement.classList.contains("fc-chips"); }, null, { timeout: 8000 })
              .catch(async () => { throw new Error("the strip is not a chip: " + await page.evaluate(() => { const h = document.getElementById("hub-strip"); return h ? `${h.hidden} ${h.dataset.kind} in ${h.parentElement && h.parentElement.className}` : "none"; })); });
            await page.waitForTimeout(300);
            const why = [];
            const inRoot = await page.evaluate((q) => !!document.querySelector(q + " #hub-strip"), root);
            if (!inRoot) why.push("the strip is not in " + root);
            const cap = await rect(page, root + " .fc-cap-l"), capR = await rect(page, root + " .fc-cap-r"), b = await rect(page, "#hub-strip");
            if (!b) why.push("the strip is not shown");
            else {
              if (land ? b.l < cap.r || b.r > capR.l + 0.5 : b.t < cap.b || b.l < cap.l - 0.5) why.push(`the strip is not ${land ? "beside" : "under"} the left capsule: ${JSON.stringify(b)} vs ${JSON.stringify(cap)}`);
              if (b.r > width + 0.5) why.push("the strip runs off the screen: " + b.r);
              const first = await rect(page, root === LIST ? "#pages .pgs-tools" : "#pgs-view iframe.pgs-frame");
              if (!land && first.t < b.b) why.push(`at rest the content (${first.t}) is under the strip (${b.b})`);
            }
            await page.screenshot({ path: `${out}/pagesfloat-offline-${root === LIST ? "list" : "page"}-${width}x${height}-${theme}.png` });
            if (why.length) throw new Error(why.join("\n"));
          } finally { await ctx.setOffline(false); }
        });
      }

      await check(`${tag}: To do: #/todo scrolls the card to just under the list's capsules`, async () => {
        await page.goto(base + "/", { waitUntil: "load" });
        await page.waitForSelector("#todo .td-toggle", { state: "visible" });
        await page.evaluate(() => { location.hash = "#/todo"; });
        await page.waitForTimeout(800);
        const cap = Math.max((await rect(page, "#list > header .l-cap-l")).b, (await rect(page, "#list > header .l-cap-r")).b);
        const t = await rect(page, "#todo");
        if (!t || t.t < cap) throw new Error(`the To do card (${t && t.t}) is under the capsules (${cap})`);
        // A short list cannot scroll the card all the way up: then the page is at its end.
        const atEnd = await page.evaluate(() => scrollY >= document.documentElement.scrollHeight - innerHeight - 1);
        if (t.t > cap + 40 && !atEnd) throw new Error(`the To do card (${t.t}) is far below the capsules (${cap})`);
        await page.screenshot({ path: `${out}/pagesfloat-todo-${width}x${height}-${theme}.png` });
      });
      if (errs.length) throw new Error("page errors: " + errs.join(" | "));
    } catch (e) { failed++; console.log("FAIL " + tag + "\n     " + e.message); }
    finally { await owner.close(); }
  }
}

for (const theme of ["light", "dark"]) {
  await check(`1280 ${theme}: the Pages header and an open Page's bar are the desktop's as before`, async () => {
    const { browser, ctx: c0 } = await launch({ width: 1280, height: 800, dark: theme === "dark" });
    await c0.close();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, colorScheme: theme, bypassCSP: true });
    const page = await ctx.newPage();
    await page.addInitScript((t) => { try { localStorage.setItem("comebye.theme", t); } catch {} }, theme);
    try {
      const look = (q) => page.evaluate((q) => {
        const h = document.querySelector(q), cs = getComputedStyle(h);
        return { pos: cs.position, z: cs.zIndex, h: Math.round(h.getBoundingClientRect().height), band: getComputedStyle(h, "::before").content,
          wraps: [...h.querySelectorAll(":scope > .fc-cap, :scope > .fc-cap > .fc-chips")].map((e) => getComputedStyle(e).display),
          glass: getComputedStyle(h.querySelector(".fc-cap-l"), "::before").content };
      }, q);
      await page.goto(base + "/#/pages", { waitUntil: "load" });
      await page.waitForSelector("#pgs-items .pgs-card", { state: "visible" });
      const l = await look(LIST);
      if (l.pos === "fixed" || l.band !== "none" || l.glass !== "none" || l.wraps.some((d) => d !== "contents")) throw new Error("the Pages header: " + JSON.stringify(l));
      await page.screenshot({ path: `${out}/pagesfloat-list-1280-${theme}.png` });
      await page.goto(base + "/#/pages/" + pid, { waitUntil: "load" });
      await page.waitForSelector("#pgs-view iframe.pgs-frame", { state: "visible" });
      await page.waitForTimeout(300);
      const v = await look(VIEW);
      if (v.pos !== "static" || v.z !== "auto" || v.h !== 48 || v.band !== "none" || v.glass !== "none" || v.wraps.some((d) => d !== "contents")) throw new Error("the Page's bar: " + JSON.stringify(v));
      await page.screenshot({ path: `${out}/pagesfloat-page-1280-${theme}.png` });
    } finally { await browser.close(); }
  });
}

await fetch(base + `/api/todos/${todo.todo.id}/drop`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
fs.rmSync(work, { recursive: true, force: true });
console.log(failed ? `pagesfloat: ${failed} failed` : "pagesfloat: all ok");
process.exit(failed ? 1 : 0);
