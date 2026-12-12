// The push approval card (issue #3, slice 5c), against a hub started with -passkey-gate push whose launch root is a
// push fixture (pushfix.mjs, DIR). The fixture worker's `comebye push request` is played by requestPush (the same calls,
// as the CLI); Chrome's virtual authenticator stands in for the user's passkey, so the hub's real checks and a real
// git push (to a file:// remote) run. In each of SCHEMES (default "dark light"), at 1280 and 390:
//   - the card, before the passkey: host, repository, branch, the pinned tip, the remote and its URL, the commits, the
//     diffstat, the exact text the passkey approves, and the machine that runs the push (no SSH agent for a path);
//   - Approve with passkey: the request is sent again, the host pushes once, and the item stays open with "Pushed" and
//     git's lines; the remote has the approved tip;
//   - Deny: the item stays open with "Denied", the retry is refused and nothing is pushed;
//   - a remote that moved: the push is rejected, the card says so, and the remote keeps the other commit.
//
//   node pushcard.mjs BASE OUT_DIR       (env: PUSH_DIR, the fixture's DIR; PUSH_HOST, the hub's -host-name; SCHEMES)
//
// WebAuthn needs a registrable host name: the page is opened as localhost (the hub allows that under -test-mode).
import { launch } from "./lib.mjs";
import { requestPush, resetRemote, addCommit, moveRemote, remoteTip, BRANCH } from "./pushfix.mjs";
import fs from "node:fs";

const [rawBase, out] = process.argv.slice(2);
const base = rawBase.replace("127.0.0.1", "localhost");
const dir = process.env.PUSH_DIR, host = process.env.PUSH_HOST || "devbox";
if (!dir || !out) { console.error("pushcard.mjs: node pushcard.mjs BASE OUT_DIR (env PUSH_DIR)"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
const schemes = (process.env.SCHEMES || "dark light").split(/\s+/).filter(Boolean);
const results = [];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const getJ = async (p) => (await fetch(base + p)).json();
async function until(fn, what, ms = 15000) {
  const t0 = Date.now();
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() - t0 > ms) throw new Error("timed out waiting for " + what);
    await sleep(150);
  }
}

const { browser, ctx, page } = await launch({ width: 1280, height: 900, dark: schemes[0] !== "light" });
page.on("pageerror", (e) => console.log("     pageerror: " + e));
let tag = schemes[0];
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); await page.screenshot({ path: `${out}/push-FAIL-${results.length}-${tag}.png` }).catch(() => {}); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const cdp = await ctx.newCDPSession(page);
await cdp.send("WebAuthn.enable");
await cdp.send("WebAuthn.addVirtualAuthenticator", { options: {
  protocol: "ctap2", ctap2Version: "ctap2_1", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true,
  automaticPresenceSimulation: true, hasPrf: true } });

await check("push: a passkey is registered in Settings", async () => {
  const keys = async () => (await getJ("/api/passkeys"));
  for (const k of (await keys()).passkeys) await fetch(base + "/api/passkeys/" + k.id, { method: "DELETE", headers: { "X-Comebye-Csrf": (await keys()).csrf } });
  await page.goto(base + "/#/settings", { waitUntil: "load" });
  await page.waitForSelector("#sx-name", { timeout: 10000 });
  await page.fill("#sx-name", "Test passkey");
  await page.click("#sx-add");
  await page.waitForSelector(".sx-card[data-fp]", { timeout: 10000 });
});

// ask files the push (as the CLI does) and opens its item in To do; the request goes on waiting for the passkey.
async function ask() {
  let filed = null;
  const req = requestPush(base, (b) => { filed = b; });
  const res = { req };
  const first = await Promise.race([req.then((r) => ({ early: r })), until(() => filed, "the push approval")]);
  if (first && first.early) throw new Error("the push was not gated: " + JSON.stringify(first.early));
  const t = await until(async () => ((await getJ("/api/todos")).todos || []).find((x) => x.approval && x.approval.id === filed.approval.id), "the item");
  await page.goto(base + "/#/todo", { waitUntil: "load" });
  await page.evaluate(() => loadTodos());
  const row = `#p-todo .td-item[data-id="${t.id}"] .td-row`;
  await page.waitForSelector(row, { state: "visible", timeout: 15000 });
  if ((await page.getAttribute(row, "aria-expanded")) !== "true") await page.locator(row).click();
  await page.waitForSelector(`#p-todo .td-item.open[data-id="${t.id}"] .pc-card`, { state: "visible", timeout: 8000 });
  return Object.assign(res, { t, text: filed.text });
}
const sel = (t) => `#p-todo .td-item.open[data-id="${t.id}"]`;
const card = (t) => page.evaluate((s) => {
  const el = document.querySelector(s);
  if (!el) return null;
  const q = (x) => el.querySelector(x);
  return { grid: q(".pc-grid") && q(".pc-grid").innerText, commits: [...el.querySelectorAll(".pc-commits li")].map((li) => li.innerText),
    stat: [...el.querySelectorAll(".pc-stat .pc-sf")].map((x) => x.textContent), sum: (q(".pc-sum") || {}).textContent,
    who: (q(".pc-who p") || {}).textContent, exact: (q(".pc-exact code") || {}).textContent, res: q(".pc-res") && q(".pc-res").innerText,
    resCls: q(".pc-res") && q(".pc-res").className, go: !!q(".ap-go"), deny: !!q(".pc-deny"), chip: (q(".td-dh .td-chip:last-child") || {}).textContent,
    title: (q(".td-dtitle") || {}).textContent };
}, sel(t));
async function shots(name, t) {
  await page.screenshot({ path: `${out}/${name}-1280-${tag}.png` });
  await page.setViewportSize({ width: 390, height: 844 });
  await sleep(250);
  const sw = await page.evaluate(() => document.documentElement.scrollWidth);
  await page.screenshot({ path: `${out}/${name}-390-${tag}.png` });
  if (t) await page.locator(`.td-item.open[data-id="${t.id}"]:visible`).first().screenshot({ path: `${out}/${name}-390-whole-${tag}.png` }); // the whole card, buttons and all
  await page.setViewportSize({ width: 1280, height: 900 });
  await sleep(150);
  if (sw > 390) throw new Error(`${name}: the page scrolls sideways at 390 (${sw})`);
}

for (const scheme of schemes) {
  tag = scheme;
  await page.emulateMedia({ colorScheme: scheme === "light" ? "light" : "dark" });
  resetRemote(dir);
  const tip = addCommit(dir, `a change seen in ${scheme}`);

  let a = null;
  await check(`push (${tag}): the card shows host, repository, branch, the pinned tip, the remote, the commits and the diffstat`, async () => {
    a = await ask();
    const c = await card(a.t);
    const want = [host, "proj", BRANCH, tip.slice(0, 12), "origin", "file://"];
    if (!c.grid || want.some((w) => !c.grid.includes(w))) throw new Error("grid: " + JSON.stringify(c.grid));
    if (c.title !== `Push ${BRANCH} to origin`) throw new Error("title: " + c.title);
    if (c.commits.length < 4 || !c.commits.some((x) => x.includes("fetch: a retry budget per request")) || !c.commits[0].includes(tip.slice(0, 7))) throw new Error("commits: " + JSON.stringify(c.commits));
    if (!c.stat.some((x) => x.includes("internal/fetch/budget.go")) || !/files? changed/.test(c.sum || "")) throw new Error("stat: " + JSON.stringify([c.stat, c.sum]));
    if (!c.who.includes(host + " runs the push") || !/no SSH agent is asked/.test(c.who)) throw new Error("who: " + c.who);
    if (c.exact !== a.text || !a.text.includes(tip)) throw new Error("exact: " + c.exact + " vs " + a.text);
    if (!c.go || !c.deny) throw new Error("buttons: " + JSON.stringify(c));
    await shots("push-card", a.t);
  });

  await check(`push (${tag}): Approve with passkey pushes the pinned tip once; the card stays and shows the result`, async () => {
    if (!a) throw new Error("no item");
    await page.locator(`${sel(a.t)} .ap-go`).click();
    const r = await a.req;
    if (r.status !== 200 || !r.body.push || r.body.push.outcome !== "pushed" || r.body.push.tip !== tip) throw new Error(JSON.stringify(r));
    if (remoteTip(dir) !== tip) throw new Error("remote at " + remoteTip(dir));
    const c = await until(async () => { const c = await card(a.t); return c && c.res && /Pushed/.test(c.res) ? c : null; }, "the result on the card");
    if (!/ok/.test(c.resCls) || c.chip !== "pushed" || c.go || c.deny || !/new branch/.test(c.res)) throw new Error(JSON.stringify(c));
    await shots("push-pushed");
  });

  await check(`push (${tag}): Deny refuses the push; the card stays and says nothing was pushed`, async () => {
    const before = remoteTip(dir);
    addCommit(dir, `a change denied in ${scheme}`);
    const d = await ask();
    await page.locator(`${sel(d.t)} .pc-deny`).click();
    const r = await d.req;
    if (r.status !== 403 || remoteTip(dir) !== before) throw new Error(JSON.stringify(r) + " remote at " + remoteTip(dir));
    const c = await until(async () => { const c = await card(d.t); return c && c.res && /Denied/.test(c.res) ? c : null; }, "Denied on the card");
    if (!/Nothing was pushed/.test(c.res) || c.chip !== "denied" || c.go || c.deny) throw new Error(JSON.stringify(c));
    await shots("push-denied");
  });

  await check(`push (${tag}): a remote that moved rejects the push; the card says so and shows git's lines`, async () => {
    moveRemote(dir);
    const other = remoteTip(dir);
    addCommit(dir, `a change rejected in ${scheme}`);
    const j = await ask();
    await page.locator(`${sel(j.t)} .ap-go`).click();
    const r = await j.req;
    if (r.status !== 200 || r.body.push.outcome !== "rejected" || remoteTip(dir) !== other) throw new Error(JSON.stringify(r));
    const c = await until(async () => { const c = await card(j.t); return c && c.res && /Rejected/.test(c.res) ? c : null; }, "Rejected on the card");
    if (!/bad/.test(c.resCls) || c.chip !== "rejected" || !/rejected/.test(c.res)) throw new Error(JSON.stringify(c));
    await shots("push-rejected");
  });
}

await browser.close();
const bad = results.filter((r) => !r.ok).length;
console.log(`pushcard: ${results.length - bad}/${results.length} passed`);
process.exit(bad ? 1 : 0);
