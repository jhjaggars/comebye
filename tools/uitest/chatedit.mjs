// The chat may edit its Page, with the user's grant (issue #164, slice 3). A chat started on a Page shows a
// "Let it edit" switch on its strip; the switch calls /grant and the hub keeps it on the chat's record. With it off,
// the helper's `comebye pages edit` is refused (403 edit_not_granted); with it on, the edit makes a new version that
// the strip announces as "Page is now vN, by <chat> · Restore vN-1", and the viewer's version menu labels "by <chat>
// for you". Restore (on the strip, and in the viewer's menu for an older version) publishes a copy as a new version.
// The helper is a fake-herdr agent; its edits run through the real CLI as that pane.
//
//   node chatedit.mjs BASE OUT_DIR       (env: COMEBYE_BIN, COMEBYE_STATE_DIR, SCHEME)
import { launch } from "./lib.mjs";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const [base, out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, stateDir = process.env.COMEBYE_STATE_DIR;
if (!bin || !stateDir) { console.error("chatedit.mjs: set COMEBYE_BIN and COMEBYE_STATE_DIR"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
const dark = process.env.SCHEME !== "light";
const scheme = dark ? "dark" : "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "chatedit-ui-"));
const results = [];
const J = { "Content-Type": "application/json" };
const cli = (pane, args, input) => {
  const env = { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: pane };
  try { return { code: 0, out: execFileSync(bin, args, { env, input, encoding: "utf8", stdio: ["pipe", "pipe", "pipe"] }) }; }
  catch (e) { return { code: e.status, out: String(e.stdout || ""), err: String(e.stderr || "") }; }
};
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const pageOf = async (id) => (await (await fetch(base + "/api/pages/" + id)).json()).page;

for (const width of [1280, 390]) {
  const tag = `${width} (${scheme})`;
  const TITLE = `Spare parts ${width}`;
  const f = path.join(work, `spares-${width}.html`);
  fs.writeFileSync(f, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>${TITLE}</title></head><body style="font:16px/1.5 sans-serif;margin:16px"><h1>${TITLE}</h1><table><tr><td>Power supply</td><td>1</td></tr></table></body></html>`);
  const pub = cli("w5:p1", ["publish", f, "--key", `uitest-chatedit-${width}-${Date.now()}`]);
  const pageId = (pub.out.match(/pg_[0-9a-f]{10}/) || [])[0];
  if (!pageId) throw new Error("publish failed: " + JSON.stringify(pub));
  const start = await (await fetch(base + `/api/pages/${pageId}/chat`, { method: "POST", headers: J, body: JSON.stringify({ kind: "claude" }) })).json();
  if (!start.agent || !start.agent.pane_id) throw new Error("the chat did not start: " + JSON.stringify(start));
  const pane = start.agent.pane_id, agentId = start.agent.id || ("devbox/" + pane);
  const row = '[{"old":"<td>Power supply</td><td>1</td></tr>","new":"<td>Power supply</td><td>1</td></tr><tr><td>Case fan</td><td>2</td></tr>"}]';

  const { browser, page } = await launch({ width, height: width > 500 ? 800 : 844, dark, bypassCSP: false });
  const errs = [];
  page.on("pageerror", (e) => errs.push(String(e)));
  try {
    const openChat = async () => {
      await page.goto(base + "/", { waitUntil: "load" });
      await page.waitForSelector(`.agent[data-id="${start.agent.id}"]`, { state: "attached", timeout: 15000 });
      await page.locator(`#agents .agent[data-id="${start.agent.id}"], #p-agents .agent[data-id="${start.agent.id}"]`).first().click();
      await page.waitForSelector("#d-chatstrip:not([hidden]) .cs-edit", { timeout: 15000 });
    };

    await check(`switch at ${tag}: the strip has "Let it edit", off, and the helper's edit is refused`, async () => {
      await openChat();
      const g = await page.evaluate(() => {
        const s = document.getElementById("d-chatstrip"), b = s.querySelector(".cs-edit"), r = b.getBoundingClientRect(), sr = s.getBoundingClientRect();
        return { checked: b.getAttribute("aria-checked"), role: b.getAttribute("role"), text: b.innerText.trim(), h: r.height, right: r.right, sright: sr.right,
          over: document.documentElement.scrollWidth > innerWidth || s.scrollWidth > s.clientWidth + 1 };
      });
      if (g.checked !== "false" || g.role !== "switch" || g.text !== "Let it edit") throw new Error("switch: " + JSON.stringify(g));
      if (g.h < 32 || g.right > g.sright + 0.5 || g.over) throw new Error("switch box or overflow: " + JSON.stringify(g));
      const r = cli(pane, ["pages", "edit", pageId, "--if-version", "1"], row);
      if (r.code === 0 || !/Let it edit/.test(r.err)) throw new Error("the edit was not refused: " + JSON.stringify(r));
      if ((await pageOf(pageId)).version !== 1) throw new Error("a refused edit published");
      await page.screenshot({ path: `${out}/chatedit-off-${width}-${scheme}.png` });
    });

    await check(`grant at ${tag}: a tap turns the switch on through /grant, and the helper's edit makes v2 "by <chat>"`, async () => {
      const posts = [];
      page.on("request", (q) => { if (/\/grant$/.test(q.url())) posts.push(q.postData()); });
      await page.locator("#d-chatstrip .cs-edit").click();
      await page.waitForSelector('#d-chatstrip .cs-edit[aria-checked="true"]', { timeout: 8000 });
      if (posts.length !== 1 || JSON.parse(posts[0]).edit !== true) throw new Error("grant posts: " + JSON.stringify(posts));
      const opts = await (await fetch(base + `/api/pages/${pageId}/chat-options`)).json();
      if (!opts.existing || opts.existing.edit !== true) throw new Error("the hub did not keep the grant: " + JSON.stringify(opts.existing));
      const r = cli(pane, ["pages", "edit", pageId, "--if-version", "1"], row);
      if (r.code !== 0 || !/is now version 2/.test(r.out)) throw new Error("the granted edit failed: " + JSON.stringify(r));
      const v2 = (await pageOf(pageId)).versions.find((v) => v.n === 2);
      if (!v2 || v2.via !== "chat" || !/^chat-/.test(v2.by)) throw new Error("v2: " + JSON.stringify(v2));
      await page.evaluate(() => refreshAgents());
      await page.waitForSelector("#d-chatstrip .cs-ed", { timeout: 15000 });
      const g = await page.evaluate(() => { const s = document.getElementById("d-chatstrip"); return { text: s.querySelector(".cs-ed").innerText.replace(/\s+/g, " ").trim(), over: document.documentElement.scrollWidth > innerWidth || s.scrollWidth > s.clientWidth + 1, rh: s.querySelector(".cs-restore").getBoundingClientRect().height }; });
      if (!/^Page is now v2, by chat-\S+ · Restore v1$/.test(g.text) || g.over || g.rh < 32) throw new Error("edited line: " + JSON.stringify(g));
      await page.screenshot({ path: `${out}/chatedit-v2-${width}-${scheme}.png` });
    });

    await check(`viewer at ${tag}: the version menu says "by <chat> for you", and an older version offers Restore`, async () => {
      await page.goto(base + `/#/pages/${pageId}/1`, { waitUntil: "load" });
      await page.waitForSelector("#pgs-view iframe.pgs-frame", { timeout: 15000 });
      await page.locator("#pgs-menub").click();
      await page.waitForSelector("#pgs-menu:not([hidden])");
      const opts = await page.locator("#pgs-ver option").allTextContents();
      if (!/^v2 \(latest\) · by chat-\S+ for you · /.test(opts[0] || "")) throw new Error("versions: " + JSON.stringify(opts));
      const rb = page.locator("#pgs-restore");
      if (!(await rb.isVisible()) || (await rb.innerText()).trim() !== "Restore v1") throw new Error("no Restore v1 in the menu");
      await page.screenshot({ path: `${out}/chatedit-menu-${width}-${scheme}.png` });
      await rb.click();
      for (const end = Date.now() + 8000; Date.now() < end && (await pageOf(pageId)).version !== 3; await sleep(150));
      const p = await pageOf(pageId), v3 = p.versions.find((v) => v.n === 3);
      if (!v3 || v3.via !== "restore" || v3.from !== 1) throw new Error("v3: " + JSON.stringify(v3));
      const b1 = (await (await fetch(base + `/api/pages/${pageId}?body=1&version=1`)).json()).body;
      const b3 = (await (await fetch(base + `/api/pages/${pageId}?body=1&version=3`)).json()).body;
      if (b1 !== b3) throw new Error("v3 is not a copy of v1");
      const pill = async () => (await page.locator("#pgs-vpill").innerText().catch(() => "")).trim();
      for (const end = Date.now() + 8000; Date.now() < end && (await pill()) !== "v3"; await sleep(150));
      if ((await pill()) !== "v3") throw new Error("the viewer is not on v3: " + await page.locator("#pgs-vpill").innerText());
      // The newest version is shown: no Restore for it.
      await page.locator("#pgs-menub").click();
      if (await page.locator("#pgs-restore").isVisible()) throw new Error("Restore offered for the newest version");
      const o3 = await page.locator("#pgs-ver option").allTextContents();
      if (!/^v3 \(latest\) · restored v1 · /.test(o3[0] || "")) throw new Error("versions after restore: " + JSON.stringify(o3));
    });

    await check(`strip restore at ${tag}: Restore on the strip makes a copy of the version before the chat's`, async () => {
      const r = cli(pane, ["pages", "edit", pageId, "--if-version", "3"], row);
      if (r.code !== 0) throw new Error("edit: " + JSON.stringify(r));
      await openChat();
      await page.waitForSelector("#d-chatstrip .cs-restore", { timeout: 15000 });
      const t = (await page.locator("#d-chatstrip .cs-restore").innerText()).trim();
      if (t !== "Restore v3") throw new Error("button: " + t);
      await page.locator("#d-chatstrip .cs-restore").click();
      await page.waitForSelector("#d-chatstrip .cs-ed", { state: "detached", timeout: 8000 });
      const p = await pageOf(pageId), v5 = p.versions.find((v) => v.n === 5);
      if (p.version !== 5 || !v5 || v5.via !== "restore" || v5.from !== 3) throw new Error("v5: " + JSON.stringify(v5));
      await page.screenshot({ path: `${out}/chatedit-restored-${width}-${scheme}.png` });
    });

    await check(`revoke at ${tag}: turning the switch off refuses the next edit`, async () => {
      await page.locator("#d-chatstrip .cs-edit").click();
      await page.waitForSelector('#d-chatstrip .cs-edit[aria-checked="false"]', { timeout: 8000 });
      const r = cli(pane, ["pages", "edit", pageId, "--if-version", "5"], row);
      if (r.code === 0 || !/Let it edit/.test(r.err)) throw new Error("not refused after revoke: " + JSON.stringify(r));
      if (errs.length) throw new Error("page errors: " + errs.join("; "));
    });
  } finally { await browser.close(); }
}

const failed = results.filter((r) => !r.ok).length;
console.log(`chatedit: ${results.length - failed}/${results.length} passed`);
process.exit(failed ? 1 : 0);
