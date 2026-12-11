// Passkey gates on peers and removals (issue #3, slice 5d), against a hub started with
// -passkey-gate peer-add,peer-remove,remove. Chrome's virtual authenticator (CDP WebAuthn, PRF on) stands in for
// the user's passkey, so the real navigator.credentials, the hub's real checks and the real CLI all run.
//   - Ready to remove: confirming a removal opens the passkey sheet with the action's exact text; Cancel does
//     nothing; Approve with passkey sends the confirm again with the approval and the session goes.
//   - The CLI: `comebye peer add` and `comebye peer remove` wait while the approval they filed in To do is
//     answered there, then finish.
//
//   node passkeygate.mjs BASE OUT_DIR       (env: COMEBYE_BIN; SCHEME)
//
// WebAuthn needs a registrable host name: the page is opened as localhost (the hub allows that under -test-mode).
import { launch } from "./lib.mjs";
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

const [rawBase, out] = process.argv.slice(2);
const base = rawBase.replace("127.0.0.1", "localhost");
const bin = process.env.COMEBYE_BIN;
if (!bin || !out) { console.error("passkeygate.mjs: node passkeygate.mjs BASE OUT_DIR (env COMEBYE_BIN)"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
const dark = process.env.SCHEME !== "light";
const tag = dark ? "dark" : "light";
const results = [];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const J = { "Content-Type": "application/json" };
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

const { browser, ctx, page } = await launch({ width: 1280, height: 800, dark });
page.on("pageerror", (e) => console.log("     pageerror: " + e));
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); await page.screenshot({ path: `${out}/gate-FAIL-${results.length}-${tag}.png` }).catch(() => {}); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const cdp = await ctx.newCDPSession(page);
await cdp.send("WebAuthn.enable");
await cdp.send("WebAuthn.addVirtualAuthenticator", { options: {
  protocol: "ctap2", ctap2Version: "ctap2_1", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true,
  automaticPresenceSimulation: true, hasPrf: true } });

await check(`gate (${tag}): a passkey is registered in Settings`, async () => {
  const keys = async () => (await getJ("/api/passkeys"));
  for (const k of (await keys()).passkeys) await fetch(base + "/api/passkeys/" + k.id, { method: "DELETE", headers: { "X-Comebye-Csrf": (await keys()).csrf } });
  await page.goto(base + "/#/settings", { waitUntil: "load" });
  await page.waitForSelector("#sx-name", { timeout: 10000 });
  await page.fill("#sx-name", "Test passkey");
  await page.click("#sx-add");
  await page.waitForSelector(".sx-card[data-fp]", { timeout: 10000 });
});

// The removal: a session marked ready to remove, confirmed in Ready to remove.
const { agents } = await getJ("/api/agents");
const victim = agents.find((a) => a.name === "ctx-none"); // a fixture agent with no worktree: its removal closes the pane
await fetch(base + "/api/marks", { method: "POST", headers: J, body: JSON.stringify({ agent_id: victim.id, reason: "merged; safe to remove", by: "uitest" }) });
const marked = async () => (await getJ("/api/removals")).removals.some((r) => r.id === victim.id);

const openGate = async () => {
  await page.goto(base + "/", { waitUntil: "load" });
  await until(() => page.evaluate(() => typeof ledger !== "undefined" && ledger.on === true), "the ledger");
  await page.evaluate(() => openReview());
  const rm = `#review [data-act="remove"][data-id="${victim.id}"]`;
  await page.waitForSelector(rm, { state: "visible", timeout: 15000 });
  await page.locator(rm).last().click();
  const yes = `#review [data-act="confirm-yes"][data-id="${victim.id}"]`;
  await page.waitForSelector(yes, { state: "visible", timeout: 8000 });
  if (!fs.existsSync(`${out}/gate-confirm-1280-${tag}.png`)) await page.screenshot({ path: `${out}/gate-confirm-1280-${tag}.png` });
  await page.locator(yes).click();
  await page.waitForSelector("#gate:not([hidden]) #gt-go", { timeout: 10000 });
};

await check(`gate (${tag}): confirming a removal asks for the passkey, with the action's exact text`, async () => {
  if (!(await until(marked, "the mark"))) throw new Error("not marked");
  await openGate();
  const g = await page.evaluate(() => ({ title: document.querySelector("#gt-title").textContent, text: document.querySelector("#gt-text").textContent, focus: document.activeElement && document.activeElement.id }));
  if (!g.text.startsWith("remove " + victim.id) || !/^Remove 1 session/.test(g.title) || g.focus !== "gt-go") throw new Error(JSON.stringify(g));
  await page.screenshot({ path: `${out}/gate-remove-1280-${tag}.png` });
  await page.setViewportSize({ width: 390, height: 844 });
  await sleep(200);
  const sw = await page.evaluate(() => document.documentElement.scrollWidth);
  if (sw > 390) throw new Error("the sheet scrolls sideways at 390: " + sw);
  await page.screenshot({ path: `${out}/gate-remove-390-${tag}.png` });
  await page.setViewportSize({ width: 1280, height: 800 });
});

await check(`gate (${tag}): Cancel does nothing and says so`, async () => {
  await page.click("#gt-no");
  await page.waitForSelector("#gate[hidden]", { state: "attached", timeout: 5000 });
  await until(() => page.evaluate(() => /Not approved/.test(document.querySelector("#toast").textContent)), "the toast");
  if (!(await marked())) throw new Error("the session went without the passkey");
});

await check(`gate (${tag}): Approve with passkey sends the confirm again, once, and the session goes`, async () => {
  await openGate();
  await page.click("#gt-go");
  await page.waitForSelector("#gate[hidden]", { state: "attached", timeout: 15000 });
  await until(async () => !(await marked()), "the removal").catch(async (e) => {
    throw new Error(e.message + "; the row says: " + JSON.stringify(await page.evaluate((id) => review.results.get(id), victim.id)));
  });
  const r = await page.evaluate((id) => review.results.get(id), victim.id);
  if (!r || !r.ok) throw new Error("result: " + JSON.stringify(r));
  await page.screenshot({ path: `${out}/gate-removed-1280-${tag}.png` });
});

// The CLI: it files the approval in To do and waits; the app answers it there.
const cliEnv = { ...process.env, COMEBYE_URL: rawBase, COMEBYE_LOGIN: "me@example.com", COMEBYE_STATE_DIR: fs.mkdtempSync(path.join(os.tmpdir(), "gate-cli-")) };
delete cliEnv.HERDR_PANE_ID;
const cli = (...args) => {
  const p = spawn(bin, args, { env: cliEnv });
  let so = "", se = "";
  p.stdout.on("data", (d) => (so += d));
  p.stderr.on("data", (d) => (se += d));
  const done = new Promise((res) => p.on("exit", (code) => res({ code, so, se })));
  return { done, err: () => se };
};
const approveInTodo = async (prefix, shot, c) => {
  const t = await until(async () => ((await getJ("/api/todos")).todos || []).find((x) => x.kind === "approval" && x.state === "open" && x.question.startsWith("Approve: " + prefix)), "the approval item")
    .catch((e) => { throw new Error(e.message + "; the CLI said: " + c.err()); });
  await page.goto(base + "/#/todo", { waitUntil: "load" });
  await page.evaluate(() => loadTodos());
  const row = `#p-todo .td-item[data-id="${t.id}"] .td-row`;
  await page.waitForSelector(row, { state: "visible", timeout: 15000 });
  await page.locator(row).click();
  const go = `#p-todo .td-item.open[data-id="${t.id}"] .ap-go`;
  await page.waitForSelector(go, { state: "visible", timeout: 8000 });
  if (shot) await page.screenshot({ path: `${out}/${shot}-${tag}.png` });
  await page.locator(go).click();
  return t;
};

await check(`gate (${tag}): comebye peer add waits for the passkey in To do, then adds the peer`, async () => {
  const c = cli("peer", "add", "gatebox", "http://127.0.0.1:9");
  const t = await approveInTodo("peer-add gatebox http://127.0.0.1:9", "gate-cli-peeradd-todo", c);
  const r = await c.done;
  if (r.code !== 0 || !/Peer gatebox added/.test(r.so) || !/Needs your passkey: approve "peer-add gatebox http:\/\/127\.0\.0\.1:9"/.test(r.se) || !r.se.includes(t.id)) throw new Error(JSON.stringify(r));
  if (!(await getJ("/api/peers")).peers.some((p) => p.name === "gatebox")) throw new Error("no peer gatebox");
});

await check(`gate (${tag}): comebye peer remove waits for the passkey in To do, then removes the peer`, async () => {
  const c = cli("peer", "remove", "gatebox");
  await approveInTodo("peer-remove gatebox", null, c);
  const r = await c.done;
  if (r.code !== 0 || !/Peer gatebox removed/.test(r.so)) throw new Error(JSON.stringify(r));
  if ((await getJ("/api/peers")).peers.some((p) => p.name === "gatebox")) throw new Error("gatebox still listed");
});

await browser.close();
const bad = results.filter((r) => !r.ok).length;
console.log(`passkeygate: ${results.length - bad}/${results.length} passed`);
process.exit(bad ? 1 : 0);
