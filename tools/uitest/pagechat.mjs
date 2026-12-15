// Page chat v2, slice 1 (issue #164): the Page beside its chat. "Chat about this" opens the helper's conversation with
// the side panel open on Pages, showing the helper's Page: beside the chat on a desktop, in the bottom sheet at half
// height on a phone (its handle drags it to full height). The frame follows the Page: publishing v2 reloads it. The
// hub marks the helper from its roles (the test hub takes the role through POST /api/roles); the chat route itself is
// answered by the script (its tests are in internal/server/chat_test.go). The "Chat about this" button's own checks
// (the toast, the refusals, the picker) are the pagechat part of pagereplyjourney.mjs.
//
//   node pagechat.mjs BASE OUT_DIR       (env: COMEBYE_BIN, COMEBYE_STATE_DIR, SCHEME)
import { launch, settled } from "./lib.mjs";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const [base, out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, stateDir = process.env.COMEBYE_STATE_DIR;
if (!bin || !stateDir) { console.error("pagechat.mjs: set COMEBYE_BIN and COMEBYE_STATE_DIR"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
const dark = process.env.SCHEME !== "light";
const scheme = dark ? "dark" : "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "pagechat-panel-"));
const results = [];
const env = { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: "w5:p1" };
const J = { "Content-Type": "application/json" };
const TITLE = "Garage failover drill";
const key = "uitest-pagechat-panel-" + Date.now();
const publish = (n) => {
  const f = path.join(work, "p.html");
  fs.writeFileSync(f, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>${TITLE}</title></head><body style="font:16px/1.5 sans-serif;margin:16px"><h1>${TITLE}</h1><p>Version ${n}.</p><p data-revision="${n}">Two seconds of slack${n > 1 ? ", now three" : ""}.</p></body></html>`);
  return execFileSync(bin, ["publish", f, "--key", key, "--title", TITLE], { env, encoding: "utf8" }).match(/pg_[0-9a-f]{10}/)[0];
};
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}

const pageId = publish(1);
const { agents } = await (await fetch(base + "/api/agents")).json();
const helper = agents.find((a) => a.name === "alpha");
if (!helper) throw new Error("fixture agent alpha missing");
const setRole = (role) => fetch(base + "/api/roles", { method: "POST", headers: J, body: JSON.stringify({ agent_id: helper.id, role, page: pageId }) }).then((r) => r.json());
await setRole("chat");
let version = 1;

try {
  for (const width of [1280, 390]) {
    const tag = `${width} (${scheme})`;
    const { browser, page } = await launch({ width, height: width > 500 ? 800 : 844, dark, bypassCSP: false });
    const errs = [];
    page.on("pageerror", (e) => errs.push(String(e)));
    await page.route(/\/api\/pages\/[^/]+\/chat$/, (r) => r.fulfill({ json: { agent: { pane_id: helper.pane_id, name: helper.name }, name: helper.name, page: pageId, version: 1, reused: "open" } }));
    await page.route(/\/api\/pages\/[^/]+\/chat-options$/, (r) => r.fulfill({ json: { ok: true, kind: "claude" } }));
    const frameSrc = () => page.evaluate(() => document.querySelector("#sp-body iframe.pgs-frame")?.getAttribute("src") || "");
    const waitSrc = async (re, ms = 15000) => {
      const end = Date.now() + ms;
      while (Date.now() < end) { if (re.test(await frameSrc())) return; await page.waitForTimeout(100); }
      throw new Error("the panel's frame is " + JSON.stringify(await frameSrc()) + ", wanted " + re);
    };
    const geom = () => page.evaluate(() => {
      const r = (el) => { if (!el) return null; const b = el.getBoundingClientRect(); return { l: b.left, t: b.top, w: b.width, h: b.height, r: b.right, b: b.bottom }; };
      const sp = document.getElementById("sp");
      return { sp: r(sp), shown: !!sp && getComputedStyle(sp).display !== "none", main: r(document.querySelector("#detail > main")), chat: r(document.getElementById("chat")),
        tab: document.querySelector("#sp .sp-tab[aria-selected=true]")?.dataset.tab, vw: innerWidth, vh: innerHeight,
        strip: document.querySelector("#d-chatstrip .cs-open")?.textContent.trim(), scroll: document.documentElement.scrollWidth > innerWidth + 1 };
    });
    try {
      await check(`pagechat at ${tag}: "Chat about this" opens the helper's chat with its Page beside it`, async () => {
        await page.goto(base + "/#/pages/" + pageId, { waitUntil: "load" });
        await page.waitForSelector("#pgs-chat", { timeout: 8000 });
        await settled(page);
        await page.click("#pgs-chat");
        await page.waitForSelector("#detail.sp-open #sp-body iframe.pgs-frame", { timeout: 15000 });
        await waitSrc(new RegExp(`/p/${pageId}/${version}$`));
        const g = await geom();
        if (g.tab !== "pages") throw new Error("the panel's tab: " + g.tab);
        if (g.strip !== "Hide page") throw new Error("the strip's toggle: " + g.strip);
        if (g.scroll) throw new Error("the screen scrolls sideways");
        if (width > 500) {
          if (!(g.sp.l >= g.main.r - 1 && g.sp.w > 300 && g.main.w > 400)) throw new Error("not side by side: " + JSON.stringify(g));
        } else {
          const frac = g.sp.h / g.vh;
          if (frac < 0.45 || frac > 0.55) throw new Error("the sheet is not at half height: " + frac.toFixed(2));
          if (Math.abs(g.sp.b - g.vh) > 1 || g.sp.w !== g.vw) throw new Error("the sheet is not at the bottom: " + JSON.stringify(g.sp));
        }
        await settled(page);
        await page.waitForTimeout(400); // the frame paints its page
        await page.screenshot({ path: `${out}/pagechat-beside-${width}-${scheme}.png` });
      });

      await check(`pagechat at ${tag}: publishing v2 reloads the frame, and Changes outlines what changed`, async () => {
        publish(++version);
        await waitSrc(new RegExp(`/p/${pageId}/${version}$`));
        const pill = (await page.locator("#sp-pgv").textContent()).trim();
        if (pill !== "v" + version) throw new Error("pill: " + pill);
        await page.waitForSelector("#sp-pgchg", { timeout: 8000 });
        await page.click("#sp-pgchg");
        if ((await page.getAttribute("#sp-pgchg", "aria-pressed")) !== "true") throw new Error("Changes is not pressed");
        await page.waitForTimeout(400);
        await page.screenshot({ path: `${out}/pagechat-v2-${width}-${scheme}.png` });
        // A version after that keeps Changes on.
        publish(++version);
        await waitSrc(new RegExp(`/p/${pageId}/${version}$`));
        await page.waitForSelector("#sp-pgchg", { timeout: 8000 });
        if ((await page.getAttribute("#sp-pgchg", "aria-pressed")) !== "true") throw new Error("Changes went off with the new version");
      });

      if (width < 500) {
        await check(`pagechat at ${tag}: the sheet's handle drags it to full height, and a tap brings it back to half`, async () => {
          const h = await page.locator("#sp-handle").boundingBox();
          if (!h) throw new Error("no handle");
          const x = h.x + h.width / 2, y = h.y + h.height / 2;
          await page.mouse.move(x, y);
          await page.mouse.down();
          for (let i = 1; i <= 8; i++) await page.mouse.move(x, y - (i * 380) / 8);
          await page.mouse.up();
          let g = await geom();
          if (g.sp.h / g.vh < 0.9) throw new Error("not at full height: " + (g.sp.h / g.vh).toFixed(2));
          await page.screenshot({ path: `${out}/pagechat-full-${width}-${scheme}.png` });
          await page.locator("#sp-handle").click();
          g = await geom();
          if (Math.abs(g.sp.h / g.vh - 0.5) > 0.05) throw new Error("a tap did not bring it to half: " + (g.sp.h / g.vh).toFixed(2));
        });
      }

      await check(`pagechat at ${tag}: reopening the helper from the Agents list opens its Page beside the chat again`, async () => {
        await page.click("#detail .sp-x");
        await page.goto(base + "/", { waitUntil: "load" });
        const row = page.locator(`#agents .agent[data-id="${helper.id}"], #p-agents .agent[data-id="${helper.id}"]`).first();
        await row.waitFor({ state: "attached", timeout: 15000 });
        await row.scrollIntoViewIfNeeded();
        await row.click();
        await page.waitForSelector("#detail.sp-open #sp-body iframe.pgs-frame", { timeout: 15000 });
        await waitSrc(new RegExp(`/p/${pageId}/${version}$`));
        if ((await geom()).tab !== "pages") throw new Error("not on Pages");
      });
      if (errs.length) throw new Error("page errors: " + errs.join("; "));
    } catch (e) {
      results.push({ name: `pagechat at ${tag}: ${String(e.message).split("\n")[0]}`, ok: false }); console.log("FAIL " + tag + " " + e.message);
    } finally {
      await browser.close();
    }
  }
} finally {
  await setRole("").catch(() => {});
  fs.rmSync(work, { recursive: true, force: true });
}
const bad = results.filter((r) => !r.ok).length;
console.log(`\n${results.length - bad}/${results.length} page chat panel checks passed`);
process.exit(bad ? 1 : 0);
