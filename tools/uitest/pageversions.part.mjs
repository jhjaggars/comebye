// Who made each version: a Page that two agents on one host have added versions to lists each version with the
// agent that made it, in the version menu and in the (i) popover. An agent that did not make the newest version is
// refused unless it says the version it started from (--if-version), with a message that names it.
//
//   (a part of pagereplyjourney.mjs) pageversions BASE OUT_DIR       (env: COMEBYE_BIN, COMEBYE_STATE_DIR, SCHEME)
//
// A part of pagereplyjourney.mjs (journey.mjs): the script as it was, as the body of run(process).
import { launch } from "./lib.mjs";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export async function run(process) {
const [base, out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, stateDir = process.env.COMEBYE_STATE_DIR;
if (!bin || !stateDir) { console.error("pageversions.mjs: set COMEBYE_BIN and COMEBYE_STATE_DIR"); process.exit(2); }
const dark = process.env.SCHEME !== "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "pageversions-ui-"));
const results = [];
const cliAs = (pane, args) => {
  const env = { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: pane };
  try { return { code: 0, out: execFileSync(bin, args, { env, encoding: "utf8", stdio: ["pipe", "pipe", "pipe"] }).trim(), err: "" }; }
  catch (e) { return { code: e.status, out: String(e.stdout || ""), err: String(e.stderr || "") }; }
};
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false, err: e.message }); console.log("FAIL " + name + "\n     " + e.message.split("\n").join("\n     ")); }
}
const f = path.join(work, "p.html");
const write = (t) => fs.writeFileSync(f, `<!doctype html><html><head><meta charset="utf-8"><title>Cabin plan</title><meta name="viewport" content="width=device-width,initial-scale=1"></head><body style="font:16px/1.5 sans-serif;margin:16px"><h1>Cabin plan</h1><p>${t}</p></body></html>`);
const stamp = Date.now();

for (const width of [1280, 390]) {
  const tag = `${width} (${dark ? "dark" : "light"})`;
  const key = `uitest-versions-${width}-${stamp}`;
  write("Order the stove first.");
  const first = cliAs("fx5:p1", ["publish", f, "--key", key]);
  const id = (first.out.match(/pg_[0-9a-f]{10}/) || [])[0];
  if (!id) throw new Error("publish failed: " + JSON.stringify(first));

  await check(`versions: a second agent is told to say its version, then adds one at ${tag}`, async () => {
    write("Order the stove first, then the chimney.");
    const no = cliAs("fx6:p1", ["publish", f, "--update", id]);
    if (no.code === 0 || !/version 1/.test(no.err) || !/--if-version 1/.test(no.err)) throw new Error("not refused with the version: " + JSON.stringify(no));
    const yes = cliAs("fx6:p1", ["publish", f, "--update", id, "--if-version", "1"]);
    if (yes.code !== 0) throw new Error("refused with the version: " + JSON.stringify(yes));
    const again = cliAs("fx5:p1", ["publish", f, "--key", key]);
    if (again.code === 0) throw new Error("the first publisher went over another's version without saying so");
  });

  const { browser, page } = await launch({ width, height: width > 500 ? 800 : 844, dark, bypassCSP: false });
  await check(`versions: the version menu and the (i) popover name who made each version at ${tag}`, async () => {
    await page.goto(base + "/#/pages/" + id, { waitUntil: "load" });
    await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
    await page.waitForFunction(() => document.querySelectorAll("#pgs-ver option").length >= 2, null, { timeout: 8000 });
    const opts = await page.locator("#pgs-ver option").allTextContents();
    if (opts.length !== 2 || !opts.every((o) => / · by /.test(o))) throw new Error("options: " + JSON.stringify(opts));
    if (new Set(opts.map((o) => o.split(" · ")[1])).size !== 2) throw new Error("both versions name the same maker: " + JSON.stringify(opts));
    await page.click("#pgs-infob");
    await page.waitForSelector("#pgs-infopop:not([hidden])");
    const prov = await page.locator("#pgs-prov").textContent();
    if (!/ by /.test(prov)) throw new Error("popover: " + prov);
    const over = await page.evaluate(() => document.documentElement.scrollWidth > innerWidth);
    if (over) throw new Error("horizontal overflow");
    await page.waitForTimeout(500); // the sheet slides in
    await page.screenshot({ path: `${out}/versions-${width}-${dark ? "dark" : "light"}.png` });
  });
  await browser.close();
}

fs.rmSync(work, { recursive: true, force: true });
const failed = results.filter((r) => !r.ok);
console.log(`pageversions: ${results.length - failed.length}/${results.length} passed`);
process.exit(failed.length ? 1 : 0);
}
