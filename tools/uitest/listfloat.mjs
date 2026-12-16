// The phone's agent list with floating chrome (#142 slice 2c; index.html "The agent list on floating chrome"): below
// 1100px the list's header is two glass capsules over the list, which scrolls under them. At 390x844 and 844x390 (an
// iPhone's insets emulated), light and dark:
//   - the left capsule is the connection dot and "Comebye"; the right one is search, New and ⋮, each at least 44x44,
//     apart, and what a tap at its middle hits; the count, Commands, the theme switch and Notifications are not shown;
//   - search opens Search, New opens the New agent sheet, ⋮ opens the fleet menu, which has Commands (it opens the
//     palette), Theme and Notifications (each opens its panel);
//   - the host picker, the filter and the tabs start under the capsules at rest and scroll with the list, under them;
//   - the offline strip is a chip under the left capsule (beside it in landscape);
// and at 1280 the list's header is the desktop's as before: sticky, no glass, the wrappers laid out as if absent, its
// icons in the same order (Search is a row above the list there), and the menu without Commands.
//
//   node listfloat.mjs BASE OUT_DIR
import { launch } from "./lib.mjs";
import fs from "node:fs";

const [base, out] = process.argv.slice(2);
fs.mkdirSync(out, { recursive: true });
let failed = 0;
async function check(name, fn) {
  try { await fn(); console.log("ok   " + name); }
  catch (e) { failed++; console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const IPHONE = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1";
const RIGHT = ["btn-recall", "btn-launch", "btn-fleet"];
const GONE = ["count", "btn-cmds", "btn-collapse", "btn-theme-q", "btn-notify"];

// What starts the list: the host picker with peers, else the filter (run.sh's hub has no peers).
const TOP = "#list > main > :is(#host-filter, #list-filter):not([hidden])";
const rect = (page, q) => page.evaluate((q) => { const e = document.querySelector(q); if (!e || !e.getClientRects().length) return null; const r = e.getBoundingClientRect(); return { l: r.left, t: r.top, r: r.right, b: r.bottom, w: r.width, h: r.height }; }, q);
const overlap = (a, b) => Math.min(a.r, b.r) - Math.max(a.l, b.l) > 0.5 && Math.min(a.b, b.b) - Math.max(a.t, b.t) > 0.5;
// At rest means the hub strip is gone too: a second visit in a context first draws the list this device saved, with
// "Updating…" and then "Updated" (1.2 s) as a chip under the left capsule, and the list starts under that chip. On a
// slow runner the live answer comes late and the chip was still up when the checks below measured the list's top.
async function openList(page) {
  await page.goto(base + "/", { waitUntil: "load" });
  await page.waitForSelector("#agents .agent[data-id]");
  await page.waitForSelector("#lf-tabs", { state: "visible" });
  await page.waitForFunction(() => { const h = document.getElementById("hub-strip"); return !h || h.hidden; }, null, { timeout: 8000 });
  await page.evaluate(() => scrollTo(0, 0));
  await page.waitForTimeout(400);
}
// Open a popover or screen by a tap, check it shows, close it with Escape.
async function opens(page, sel, what) {
  await page.waitForSelector(what, { state: "visible", timeout: 3000 }).catch(() => { throw new Error(`${sel} does not open ${what}`); });
  await page.keyboard.press("Escape");
  await page.waitForTimeout(300);
}

for (const [width, height] of [[390, 844], [844, 390]]) {
  const land = width > height;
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
      await check(`${tag}: the dot and Comebye at the left; search, New and ⋮ at the right, 44x44 or more, apart, what a tap hits`, async () => {
        await openList(page);
        const why = [];
        const left = await page.evaluate(() => [...document.querySelectorAll("#list > header .l-cap-l > :not(.fc-chips)")].filter((e) => e.getClientRects().length).map((e) => e.id || e.tagName + ":" + e.textContent.trim()));
        if (JSON.stringify(left) !== JSON.stringify(["conn-list", "H1:Comebye"])) why.push("the left capsule holds " + JSON.stringify(left));
        const right = await page.evaluate(() => [...document.querySelectorAll("#list > header .l-cap-r > *")].filter((e) => e.getClientRects().length).map((e) => e.id));
        if (JSON.stringify(right) !== JSON.stringify(RIGHT)) why.push("the right capsule holds " + JSON.stringify(right));
        for (const id of GONE) if (await rect(page, "#" + id)) why.push(id + " still shows in the header");
        const boxes = {};
        for (const id of RIGHT) {
          const b = await rect(page, "#" + id);
          if (!b) { why.push(id + " is not shown"); continue; }
          boxes[id] = b;
          if (b.w < 44 || b.h < 44) why.push(`${id} is ${b.w}x${b.h}`);
          const hit = await page.evaluate(([id, x, y]) => { const e = document.elementFromPoint(x, y); return !!e && !!e.closest("#" + id); }, [id, (b.l + b.r) / 2, (b.t + b.b) / 2]);
          if (!hit) why.push(`a tap at the middle of ${id} lands elsewhere`);
        }
        const capL = await rect(page, "#list > header .l-cap-l"), capR = await rect(page, "#list > header .l-cap-r");
        if (!capL || !capR) throw new Error("no capsules: " + JSON.stringify({ capL, capR }));
        if (overlap(capL, capR)) why.push("the capsules overlap");
        for (let i = 0; i < RIGHT.length; i++) for (let j = i + 1; j < RIGHT.length; j++) if (boxes[RIGHT[i]] && boxes[RIGHT[j]] && overlap(boxes[RIGHT[i]], boxes[RIGHT[j]])) why.push(`${RIGHT[i]} and ${RIGHT[j]} overlap`);
        const st = land ? 0 : 47;
        if (capL.t < Math.max(12, st)) why.push(`the capsules start at ${capL.t}, inside the status bar (${st})`);
        const glass = await page.evaluate(() => getComputedStyle(document.querySelector("#list > header .l-cap-l"), "::before").backdropFilter);
        if (!glass || glass === "none") why.push("the left capsule has no glass");
        if (await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)) why.push("the page scrolls sideways");
        if (why.length) throw new Error(why.join("\n"));
        await page.screenshot({ path: `${out}/listfloat-${width}x${height}-${theme}.png` });
      });

      await check(`${tag}: search, New and ⋮ work; ⋮ has Commands, Theme and Notifications, and each opens`, async () => {
        await openList(page);
        await page.locator("#btn-recall").click();
        await page.waitForSelector("#recall:not([hidden])", { timeout: 3000 });
        await page.goto(base + "/", { waitUntil: "load" });
        await openList(page);
        await page.locator("#btn-launch").click();
        await opens(page, "#btn-launch", "#launch");
        await page.waitForSelector("#launch", { state: "hidden", timeout: 3000 });
        for (const [item, what] of [["f-cmds", "#palette"], ["f-theme", "#theme-panel"], ["f-notify", "#notify-panel"]]) {
          await page.locator("#btn-fleet").click();
          await page.waitForSelector("#f-menu:not([hidden])", { timeout: 3000 });
          await page.waitForSelector("#" + item, { state: "visible", timeout: 2000 }).catch(() => { throw new Error(`⋮ has no ${item}`); });
          await page.locator("#" + item).click();
          await opens(page, item, what);
          if (what === "#notify-panel") { // opened from ⋮: on the screen, not at the corner a hidden bell would put it
            await page.locator("#btn-fleet").click();
            await page.locator("#f-notify").click();
            const b = await rect(page, "#notify-panel");
            if (!b || b.t < 12 || b.l < 0 || b.r > width) throw new Error("the notifications panel is placed off: " + JSON.stringify(b));
            if (width === 390) await page.screenshot({ path: `${out}/listfloat-notify-${width}x${height}-${theme}.png` });
            await page.keyboard.press("Escape");
            await page.waitForTimeout(300);
          }
        }
        await page.locator("#btn-fleet").click();
        await page.waitForSelector("#f-menu:not([hidden])", { timeout: 3000 });
        await page.screenshot({ path: `${out}/listfloat-menu-${width}x${height}-${theme}.png` });
        await page.keyboard.press("Escape");
      });

      await check(`${tag}: the host picker, filter and tabs start under the capsules and scroll with the list, under them`, async () => {
        await openList(page);
        // run.sh's hub has a short list, and how short depends on the scripts that ran before this one (in CI's shard it
        // does not scroll): add rows enough to scroll, and stub setAgents so the next refresh does not put the server's back.
        await page.evaluate(() => {
          const a0 = state.agents[0];
          const more = Array.from({ length: 30 }, (_, i) => ({ ...a0, id: a0.host + "/fx" + (700 + i) + ":p1", pane_id: "fx" + (700 + i) + ":p1", name: "filler-" + i }));
          setAgents({ agents: [...state.agents, ...more] });
          window.setAgents = () => {};
          renderList();
          scrollTo(0, 0);
        });
        await page.waitForTimeout(400);
        const why = [];
        const cap0 = await rect(page, "#list > header .l-cap-l");
        const caps = Math.max((await rect(page, "#list > header .l-cap-l")).b, (await rect(page, "#list > header .l-cap-r")).b);
        const hp0 = await rect(page, TOP), tabs0 = await rect(page, "#lf-tabs");
        if (!hp0 || !tabs0) throw new Error("no host picker or tabs: " + JSON.stringify({ hp0, tabs0 }));
        if (hp0.t < caps) why.push(`at rest the host picker (${hp0.t}) is under the capsules (${caps})`);
        if (hp0.t > caps + 30) why.push(`at rest the host picker (${hp0.t}) starts far below the capsules (${caps})`);
        await page.evaluate(() => scrollTo(0, 300));
        await page.waitForTimeout(300);
        const sy = await page.evaluate(() => scrollY);
        if (sy < 40) throw new Error("the list does not scroll: scrollY " + sy); // run.sh's hub has a short list
        const hp1 = await rect(page, TOP), tabs1 = await rect(page, "#lf-tabs");
        if (Math.abs(hp0.t - hp1.t - sy) > 1) why.push(`the host picker moved ${hp0.t - hp1.t}, the page ${sy}`);
        if (Math.abs(tabs0.t - tabs1.t - sy) > 1) why.push(`the tabs moved ${tabs0.t - tabs1.t}, the page ${sy}`);
        // The capsules stay; a row shows under them, and between them only the band lies over it.
        const capL = await rect(page, "#list > header .l-cap-l");
        if (Math.abs(capL.t - cap0.t) > 0.5) why.push(`the left capsule moved with the list: top ${cap0.t}, then ${capL.t}`);
        const under = await page.evaluate(() => {
          const l = document.querySelector("#list > header .l-cap-l").getBoundingClientRect(), r = document.querySelector("#list > header .l-cap-r").getBoundingClientRect();
          const y = (l.top + l.bottom) / 2, x = (l.right + r.left) / 2;
          const s = document.createElement("style"); s.textContent = "#list > header::before { pointer-events: auto !important; }";
          document.head.append(s); const over = document.elementFromPoint(x, y); s.remove();
          const below = document.elementFromPoint(x, y);
          return { over: over ? (over.closest("#list > header") ? "header" : over.tagName) : null, below: below ? (below.closest("#list > main") ? "list" : below.closest("#list > header") ? "header" : below.tagName) : null };
        });
        if (under.over !== "header" || under.below !== "list") why.push("between the capsules: " + JSON.stringify(under));
        await page.screenshot({ path: `${out}/listfloat-scrolled-${width}x${height}-${theme}.png` });
        if (why.length) throw new Error(why.join("\n"));
      });

      await check(`${tag}: the offline strip is a chip ${land ? "beside" : "under"} the left capsule, and the list starts under it`, async () => {
        await openList(page);
        await ctx.setOffline(true);
        try {
          await page.waitForFunction(() => { const h = document.getElementById("hub-strip"); return h && !h.hidden && h.dataset.kind === "offline"; }, null, { timeout: 8000 });
          await page.waitForTimeout(300);
          const why = [];
          const parent = await page.evaluate(() => document.getElementById("hub-strip").parentElement.className);
          if (!parent.includes("l-chips")) why.push("the offline strip is in ." + parent);
          const cap = await rect(page, "#list > header .l-cap-l"), capR = await rect(page, "#list > header .l-cap-r"), b = await rect(page, "#hub-strip");
          if (!b) why.push("the offline strip is not shown");
          else {
            if (land ? b.l < cap.r || b.r > capR.l + 0.5 : b.t < cap.b || b.l < cap.l - 0.5) why.push(`the strip is not ${land ? "beside" : "under"} the left capsule: ${JSON.stringify(b)} vs ${JSON.stringify(cap)}`);
            if (b.r > width + 0.5) why.push("the strip runs off the screen: " + b.r);
            const hp = await rect(page, TOP);
            if (hp.t < b.b) why.push(`at rest the host picker (${hp.t}) is under the strip (${b.b})`);
          }
          await page.screenshot({ path: `${out}/listfloat-offline-${width}x${height}-${theme}.png` });
          if (why.length) throw new Error(why.join("\n"));
        } finally { await ctx.setOffline(false); }
      });
      if (errs.length) throw new Error("page errors: " + errs.join(" | "));
    } catch (e) { failed++; console.log("FAIL " + tag + "\n     " + e.message); }
    finally { await owner.close(); }
  }
}

for (const theme of ["light", "dark"]) {
  await check(`1280 ${theme}: the list's header is the desktop's as before (sticky, one bar, no capsules, every icon, no Commands in ⋮)`, async () => {
    const { browser, ctx: c0 } = await launch({ width: 1280, height: 800, dark: theme === "dark" });
    await c0.close();
    const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, colorScheme: theme, bypassCSP: true });
    const page = await ctx.newPage();
    await page.addInitScript((t) => { try { localStorage.setItem("comebye.theme", t); } catch {} }, theme);
    try {
      await page.goto(base + "/", { waitUntil: "load" });
      await page.waitForSelector("#agents .agent[data-id]");
      await page.waitForTimeout(400);
      const g = await page.evaluate(() => {
        const h = document.querySelector("#list > header"), cs = getComputedStyle(h);
        return { pos: cs.position, band: getComputedStyle(h, "::before").content,
          wraps: [...h.querySelectorAll(":scope > .fc-cap, :scope > .fc-cap > .fc-chips")].map((e) => getComputedStyle(e).display),
          glass: getComputedStyle(h.querySelector(".l-cap-l"), "::before").content,
          shown: [...h.querySelectorAll("button, .count, h1")].filter((e) => e.getClientRects().length).map((e) => e.id || e.tagName) };
      });
      const want = ["H1", "count", "btn-collapse", "btn-launch", "btn-theme-q", "btn-notify", "btn-fleet"];
      if (g.pos !== "sticky" || g.band !== "none" || g.glass !== "none" || g.wraps.some((d) => d !== "contents") || JSON.stringify(g.shown) !== JSON.stringify(want)) throw new Error(JSON.stringify(g));
      await page.screenshot({ path: `${out}/listfloat-1280-${theme}.png` });
      await page.locator("#btn-fleet").click();
      await page.waitForSelector("#f-menu:not([hidden])", { timeout: 3000 });
      if (await rect(page, "#f-cmds")) throw new Error("⋮ has Commands on the desktop");
    } finally { await browser.close(); }
  });
}

console.log(failed ? `listfloat: ${failed} failed` : "listfloat: all ok");
process.exit(failed ? 1 : 0);
