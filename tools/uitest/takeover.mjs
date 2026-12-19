// A streamed agent the user takes over in a terminal (docs/agents.md "Taking over from a terminal"), as the app shows it:
// a real `comebye attach` on a pty (tools/livecheck/term.py), on streamasks' hub, whose claude is the fake one.
//   - the list and the chat say "you took over", and offer no Stop;
//   - a message sent from the app meanwhile is held, says so, and arrives once after the hand-back;
//   - after the hand-back the marks are gone, and what was typed in the terminal is in the chat.
// Screenshots at 390 and 1280 px.
//
//   node takeover.mjs BASE OUT_DIR ROOT COMEBYE STATE_DIR     (ROOT: the hub's launch root, with git repositories take390, take1280)
import { spawn } from "node:child_process";
import { launch } from "./lib.mjs";

const [base, out, root, comebye, stateDir] = process.argv.slice(2);
const dark = process.env.SCHEME !== "light", scheme = dark ? "dark" : "light";
let failed = 0;
async function check(name, fn) {
  try { await fn(); console.log("ok   " + name); }
  catch (e) { failed++; console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const assert = (ok, msg) => { if (!ok) throw new Error(msg); };
async function until(what, fn, ms = 20000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error("timed out waiting for " + what);
    await new Promise((r) => setTimeout(r, 100));
  }
}
async function call(method, path, body) {
  const r = await fetch(base + path, { method, headers: { "Content-Type": "application/json" }, body: body && JSON.stringify(body) });
  return { status: r.status, body: await r.json().catch(() => ({})) };
}
const agentNamed = async (name) => (await call("GET", "/api/agents")).body.agents.find((a) => a.name === name);

const cur = (await call("GET", "/api/settings")).body;
const on = await call("PUT", "/api/settings", { claude_stream: true, rev: cur.settings.rev });
if (on.status !== 200) { console.log("FAIL claude_stream: " + JSON.stringify(on)); process.exit(1); }
await until("the host to be ready for streamed agents", async () => {
  const c = (await call("GET", "/api/settings")).body.claude_stream;
  return c.state === "ready" && c.holders_running;
}, 30000);

for (const width of [390, 1280]) {
  const { browser, page } = await launch({ width, height: width > 500 ? 860 : 844, dark });
  page.setDefaultTimeout(15000);
  const name = "take" + width;
  const shot = (what) => page.screenshot({ path: `${out}/takeover-${what}-${width}-${scheme}.png` });
  const noScroll = async () => {
    const w = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    assert(w <= 0, `the page scrolls sideways by ${w}px`);
  };
  let term, drawn = "", a;
  const shows = (text) => until("the terminal to show " + text + "; it shows: " + drawn.slice(-300), async () => drawn.includes(text));
  const row = page.locator(".agent", { hasText: name }).first();

  await check(`taken over: the list and the chat say so at ${width}px`, async () => {
    const r = await call("POST", "/api/launch", { dir: `${root}/${name}`, kind: "claude", name, prompt: "[[say]] The login fix is ready to try.", trust: true });
    assert(r.status === 200, "launch: " + JSON.stringify(r));
    a = await until(name + " to be idle", async () => { const x = await agentNamed(name); return x && x.agent_status === "idle" && x; });
    term = spawn("python3", [new URL("../livecheck/term.py", import.meta.url).pathname, comebye, "attach", name],
      { env: { ...process.env, COMEBYE_STATE_DIR: stateDir, COMEBYE_URL: base, TERM: "xterm-256color" } });
    for (const s of [term.stdout, term.stderr]) s.on("data", (b) => { drawn += b; });
    await shows("in a terminal");
    await until("the hub to say it", async () => (await agentNamed(name)).taken);
    await page.goto(base + "/", { waitUntil: "load" });
    await row.locator(".taken-chip", { hasText: "you took over" }).waitFor();
    const cut = await row.locator(".taken-chip").evaluate((el) => el.getBoundingClientRect().right > el.parentElement.getBoundingClientRect().right + 1);
    assert(!cut, "the chip is cut off");
    await noScroll(); await shot("list");
    await page.evaluate((id) => openDetail(id), a.id);
    await page.locator("#d-why .taken-chip").waitFor();
    await page.waitForFunction(() => document.querySelector("#prompt-text").dataset.placeholder.includes("hand it back"));
    assert(!(await page.locator("#btn-send.stop").count()), "Send is a Stop, which could not stop it");
    await noScroll(); await shot("chat");
  });

  await check(`a message sent meanwhile is held, and says so at ${width}px`, async () => {
    await page.evaluate(() => { setPromptValue("Also check the logout page."); updateSendButton(); document.querySelector("#btn-send").click(); });
    await page.locator(".msg.pending", { hasText: "held" }).waitFor();
    await noScroll(); await shot("held");
    term.stdin.write("typed in the terminal\n");
    await shows("echo: typed in the terminal");
    assert(!/echo: Also check/.test(drawn), "the message reached the terminal's claude");
    await page.locator("#chat", { hasText: "echo: typed in the terminal" }).waitFor();
    const last = await page.evaluate(() => [...document.querySelectorAll("#chat .msg")].at(-1).textContent);
    assert(last.includes("Also check"), "what waits is not below what was said meanwhile: " + last);
    await shot("held-last");
    assert((await agentNamed(name)).taken, "no longer taken over");
  });

  await check(`handed back: the marks go, the message arrives once at ${width}px`, async () => {
    term.stdin.write("/exit\n");
    await shows("Handed back");
    const texts = async () => ((await call("GET", `/api/agents/${a.pane_id}/transcript`)).body.messages || []).map((m) => m.kind + ": " + m.text);
    await until("the answer", async () => (await texts()).some((t) => t.includes("echo: Also check")));
    const users = (await texts()).filter((t) => t.startsWith("user") && t.includes("Also check"));
    assert(users.length === 1, "it arrived " + users.length + " times");
    await page.locator("#chat", { hasText: "echo: typed in the terminal" }).waitFor();
    await page.locator("#chat", { hasText: "echo: Also check" }).waitFor();
    await until("the marks to go", async () => !(await page.locator(".taken-chip:visible, .msg.pending").count()));
    await noScroll(); await shot("back");
  });
  if (failed) console.log("the terminal: " + drawn.slice(-800));
  if (term) term.stdin.end();
  if (a) await call("POST", "/api/remove", { agent: a.pane_id, name, workspace_id: "", allow_working: true, remove_worktree: false, branch: "" });
  await browser.close();
}
process.exit(failed ? 1 : 0);
