// Signing a Claude agent back in from its chat (/login): Claude's sign-in code screen shows its link over several lines
// and waits for a pasted code. The answer card must show the link whole and tappable, a sentence must be refused with
// what the screen wants (no Queue, no Send anyway), and the pasted code must reach the pane and sign it in. Its own fake
// herdr (-fixtures) and hub; the fake herdr stands in for Claude: GOOD-CODE signs the pane in, no real sign-in.
//
//   node signincode.mjs OUT_DIR       (env: COMEBYE_BIN, FAKE_HERDR; SCHEME=dark|light)
import { launch } from "./lib.mjs";
import { spawn } from "node:child_process";
import fs from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";

const [out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, fakeBin = process.env.FAKE_HERDR;
if (!bin || !fakeBin) { console.error("signincode.mjs: set COMEBYE_BIN and FAKE_HERDR"); process.exit(2); }
const dark = process.env.SCHEME !== "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "signincode-"));
const sock = path.join(work, "h.sock");
const PANE = "fx8:p1";
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const results = [];
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const freePort = () => new Promise((res) => { const s = net.createServer().listen(0, "127.0.0.1", () => { const p = s.address().port; s.close(() => res(p)); }); });
const herdr = (method, params) => new Promise((res, rej) => {
  const c = net.createConnection(sock);
  let buf = "";
  c.on("data", (b) => { buf += b; if (buf.includes("\n")) { c.end(); res(JSON.parse(buf)); } });
  c.on("error", rej);
  c.write(JSON.stringify({ id: "1", method, params }) + "\n");
});

// The link as Claude prints it on an 80-column pane: cut into lines. (Example values, no real client or state.)
const URL_ = "https://claude.ai/oauth/authorize?code=true&client_id=EXAMPLE-0000-0000-0000-EXAMPLE00000&response_type=code" +
  "&redirect_uri=https%3A%2F%2Fplatform.claude.com%2Foauth%2Fcode%2Fcallback&scope=org%3Acreate_api_key+user%3Aprofile" +
  "+user%3Ainference&code_challenge=EXAMPLEchallengeEXAMPLEchallengeEXAMPLE0123&code_challenge_method=S256&state=EXAMPLEstate";
const wrapped = URL_.match(/.{1,80}/g);
const screen = ["Welcome to Claude Code", "", " Browser didn't open? Use the URL below to sign in (c to copy)", "", ...wrapped, "",
  " Paste code here if prompted", " >", "", " esc to go back"].join("\n");

const procs = [];
let browser;
try {
  const port = await freePort();
  const base = `http://127.0.0.1:${port}`;
  const lf = fs.openSync(path.join(out, "signincode-herdr.log"), "w");
  procs.push(spawn(fakeBin, ["-sock", sock, "-dir", work, "-fixtures"], { stdio: ["ignore", lf, lf] }));
  for (let i = 0; i < 300 && !fs.existsSync(sock); i++) await sleep(100);
  const home = path.join(work, "home");
  fs.mkdirSync(home);
  const lo = fs.openSync(path.join(out, "signincode-comebye.log"), "w");
  procs.push(spawn(bin, ["serve", "-sock", sock, "-addr", `127.0.0.1:${port}`, "-insecure-no-auth", "-test-mode", "-push=false",
    "-state-dir", path.join(work, "state"), "-host-name", "uitest", "-launch-root", work],
    { env: { PATH: process.env.PATH, HOME: home }, stdio: ["ignore", lo, lo] }));
  for (let i = 0; i < 300; i++) { try { if ((await fetch(base + "/api/agents")).ok) break; } catch {} await sleep(100); }
  const agent = async () => ((await (await fetch(base + "/api/agents")).json()).agents || []).find((a) => a.pane_id === PANE);

  const set = await herdr("fake.set_screen", { target: PANE, text: screen });
  if (!set.result) throw new Error("fake.set_screen: " + JSON.stringify(set));
  for (let i = 0; i < 100; i++) { const a = await agent(); if (a && a.agent_status === "blocked") break; await sleep(200); }

  for (const width of [1280, 390]) { // the phone last: it signs the pane in
    const l = await launch({ width, height: width > 500 ? 800 : 844, dark });
    browser = l.browser;
    const page = l.page;
    await page.goto(base + "/#/agent/uitest/" + encodeURIComponent(PANE), { waitUntil: "load" });
    await check(`${width}px: the answer card shows the sign-in link whole, tappable and inside the screen`, async () => {
      const link = page.locator("#answer a.ans-link");
      await link.waitFor({ state: "visible", timeout: 15000 });
      const href = await link.getAttribute("href");
      if (href !== URL_) throw new Error("href " + href);
      if ((await link.innerText()).replace(/\s/g, "") !== URL_) throw new Error("the shown link is not whole");
      if (await link.getAttribute("target") !== "_blank") throw new Error("the link does not open a new tab");
      const g = await link.evaluate((el) => { const r = el.getBoundingClientRect(); return { left: r.left, right: r.right, w: innerWidth, scroll: document.documentElement.scrollWidth > innerWidth }; });
      if (g.left < 0 || g.right > g.w + 1 || g.scroll) throw new Error("the link overflows: " + JSON.stringify(g));
      await link.scrollIntoViewIfNeeded();
      await page.screenshot({ path: `${out}/signincode-${width}-${dark ? "dark" : "light"}.png` });
    });
    if (width !== 390) { await browser.close(); browser = null; continue; }
    await check("a sentence is refused with what the screen wants, without Queue or Send anyway", async () => {
      await page.locator("#prompt-text").click();
      await page.keyboard.type("please carry on");
      await page.evaluate(() => document.querySelector("#btn-send").click());
      await page.waitForFunction(() => /sign-in code/.test(document.querySelector("#toast")?.innerText || ""), null, { timeout: 8000 });
      const labels = await page.$$eval("#toast button", (bs) => bs.map((b) => b.textContent));
      if (labels.includes("Queue") || labels.includes("Send anyway")) throw new Error("toast buttons: " + JSON.stringify(labels));
      const a = await agent();
      if (!a || a.agent_status !== "blocked") throw new Error("the agent left the sign-in screen: " + JSON.stringify(a && a.agent_status));
    });
    await check("the pasted code reaches the pane and signs it in", async () => {
      await page.evaluate(() => setPromptValue("")); // the refused sentence came back to the box
      await page.locator("#prompt-text").click();
      await page.keyboard.type("GOOD-CODE");
      await page.evaluate(() => document.querySelector("#btn-send").click());
      let txt = "";
      for (let i = 0; i < 50; i++) {
        const r = await herdr("pane.read", { pane_id: PANE, source: "visible" });
        txt = r.result.read.text;
        if (/Login successful/.test(txt)) break;
        await sleep(200);
      }
      if (!/Login successful/.test(txt)) throw new Error("the pane still shows: " + txt.slice(-200));
      for (let i = 0; i < 50; i++) { const a = await agent(); if (a && a.agent_status !== "blocked") return; await sleep(200); }
      throw new Error("the agent is still blocked");
    });
    await browser.close(); browser = null;
  }
} catch (e) {
  results.push({ name: "setup", ok: false });
  console.log("FAIL setup: " + e.message);
} finally {
  if (browser) await browser.close().catch(() => {});
  for (const p of procs) p.kill();
  await sleep(300);
  fs.rmSync(work, { recursive: true, force: true });
}
const bad = results.filter((r) => !r.ok).length;
console.log(`signincode: ${results.length - bad}/${results.length} passed`);
process.exit(bad ? 1 : 0);
