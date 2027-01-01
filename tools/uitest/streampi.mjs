// A streamed pi agent in the app (docs/agents.md "Pi over the stream"), on streamasks' hub, whose pi is the fake one
// (tools/smoke/fakepi), with stream on:
//   - it works, its chat shows what it said, and a message sent meanwhile goes into its queue and arrives once;
//   - what an extension asks is answered from the chat and from To do: yes or no, one of several, a line, a longer text;
//   - an extension that wants its own screen says so, with the way out;
//   - one the user takes over in a terminal says so, and is back on the session it was left on.
// Screenshots at 390 and 1280 px.
//
//   node streampi.mjs BASE OUT_DIR ROOT COMEBYE STATE_DIR     (ROOT: the hub's launch root, with git repositories pi390, pi1280)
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
const on = await call("PUT", "/api/settings", { stream: "on", rev: cur.settings.rev });
if (on.status !== 200) { console.log("FAIL stream: " + JSON.stringify(on)); process.exit(1); }
await until("the host to be ready for streamed agents", async () => {
  const c = (await call("GET", "/api/settings")).body.claude_stream;
  return c.state === "ready" && c.holders_running && c.mode === "on" && c.pi && !c.pi.message;
}, 30000);

for (const width of [390, 1280]) {
  const { browser, page } = await launch({ width, height: width > 500 ? 860 : 844, dark });
  page.setDefaultTimeout(15000);
  const name = "pi" + width;
  const shot = (what) => page.screenshot({ path: `${out}/streampi-${what}-${width}-${scheme}.png` });
  const noScroll = async () => {
    const w = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    assert(w <= 0, `the page scrolls sideways by ${w}px`);
  };
  let a, term, drawn = "";
  const messages = async () => (await call("GET", `/api/agents/${a.pane_id}/transcript`)).body.messages || [];
  const said = (text) => until("it to say " + text, async () => (await messages()).some((m) => m.kind === "assistant" && (m.text || "").includes(text)));
  const send = (text) => call("POST", `/api/agents/${a.pane_id}/prompt`, { text });
  const status = (s) => until(`it to be ${s}`, async () => (await agentNamed(name)).agent_status === s);
  const openChat = async () => {
    await page.goto(base + "/", { waitUntil: "load" });
    await page.waitForFunction((id) => !!agentById(id), a.id);
    await page.evaluate((id) => openDetail(id), a.id);
  };
  // asks sends text, whose turn asks, and returns the form in the chat's answer card, once the page's list has it.
  const asks = async (text) => {
    await status("idle");
    await send(text);
    await status("blocked");
    await page.waitForFunction((id) => agentById(id).agent_status === "blocked", a.id);
    const form = page.locator("#answer .rq").first();
    await form.waitFor();
    return form;
  };

  await check(`a streamed pi works, and a message sent meanwhile arrives once at ${width}px`, async () => {
    const r = await call("POST", "/api/launch", { dir: `${root}/${name}`, kind: "pi", name, prompt: "[[say]] The login fix is ready to try." });
    assert(r.status === 200 && r.body.stream === true, "launch: " + JSON.stringify(r));
    a = await until(name + " to be idle", async () => { const x = await agentNamed(name); return x && x.agent_status === "idle" && x; });
    assert(a.agent === "pi" && a.state_labels.runtime === "stream", JSON.stringify(a));
    await openChat();
    await page.locator("#chat", { hasText: "The login fix is ready to try." }).waitFor();
    await send("[[long]] npm test");
    await status("working");
    await page.waitForFunction((id) => agentById(id).agent_status === "working", a.id);
    await page.evaluate(() => { setPromptValue("Also check the logout page."); updateSendButton(); document.querySelector("#btn-send").click(); });
    await page.locator("#chat .msg.pending", { hasText: "Also check the logout page." }).waitFor();
    await noScroll(); await shot("working");
    await call("POST", `/api/agents/${a.pane_id}/keys`, { keys: ["esc"] }); // stopped: the message is the next turn
    await said("echo: Also check the logout page.");
    const n = (await messages()).filter((m) => m.kind === "user" && (m.text || "").includes("Also check")).length;
    assert(n === 1, `it arrived ${n} times`);
  });

  await check(`an extension's yes or no, and one of several, from the chat at ${width}px`, async () => {
    let form = await asks("[[ask]] make deploy");
    assert(await form.locator(".rq-opt").count() === 2 && !(await form.locator(".rq-note").count()) && !(await form.locator(".rq-no").count()), "the options are not yes and no alone");
    assert(!(await page.locator("#answer .pad").count()), "a key pad for an agent with no terminal");
    await noScroll(); await shot("confirm");
    await form.locator(".rq-opt", { hasText: "Yes" }).click();
    await said("allowed");
    form = await asks("[[select]]");
    assert((await form.locator(".rq-opt").allTextContents()).join() === "Red,Green,Blue", "the options: " + (await form.locator(".rq-opt").allTextContents()).join());
    await noScroll(); await shot("select");
    await form.locator(".rq-opt", { hasText: "Green" }).click();
    await said("answered Green");
    form = await asks("[[select]]");
    await form.locator(".rq-no", { hasText: "Cancel" }).click();
    await said("cancelled");
  });

  await check(`a line in the chat, and a longer text in To do at ${width}px`, async () => {
    let form = await asks("[[text]]");
    assert(await form.locator(".rq-send").isDisabled(), "an empty answer can be sent");
    await form.locator("input.rq-text").fill("Ada");
    await form.locator(".rq-send").click();
    await said("answered Ada");
    await asks("[[editor]]");
    const id = await page.locator("#answer .rq").first().getAttribute("data-rq");
    const t = await until("the to-do", async () => (await call("GET", "/api/todos")).body.todos.find((t) => t.dialog && t.dialog.request && t.dialog.request.request === id));
    await page.goto(`${base}/#/todo/${t.id}`, { waitUntil: "load" });
    form = page.locator(`.rq[data-todo="${t.id}"]:visible`);
    const box = form.locator("textarea.rq-text");
    await box.waitFor();
    assert((await box.inputValue()).includes("\n"), "the text to change is not there: " + await box.inputValue());
    await noScroll(); await shot("editor");
    await box.fill("first\nsecond");
    await form.locator(".rq-send").click();
    await said("answered first\nsecond");
  });

  await check(`an extension's own screen says so, with the way out at ${width}px`, async () => {
    await openChat();
    const form = await asks("[[screen]]");
    await form.getByText("comebye attach --now").waitFor();
    await noScroll(); await shot("screen");
    await form.locator(".rq-opt", { hasText: "Go on without it" }).click();
    await said("answered Go on without it");
  });

  await check(`taken over in a terminal, and back on the session it was left on at ${width}px`, async () => {
    await status("idle");
    term = spawn("python3", [new URL("../livecheck/term.py", import.meta.url).pathname, comebye, "attach", name],
      { env: { ...process.env, COMEBYE_STATE_DIR: stateDir, COMEBYE_URL: base, TERM: "xterm-256color" } });
    for (const s of [term.stdout, term.stderr]) s.on("data", (b) => { drawn += b; });
    const shows = (text) => until("the terminal to show " + text + "; it shows: " + drawn.slice(-300), async () => drawn.includes(text));
    await shows("on session");
    await until("the hub to say it", async () => (await agentNamed(name)).taken);
    await page.locator("#d-why .taken-chip").waitFor();
    await noScroll(); await shot("taken");
    term.stdin.write("/new\n");
    await shows("new session");
    term.stdin.write("typed in the new session\n");
    await shows("echo: typed in the new session");
    await send("sent from the app meanwhile");
    term.stdin.write("/quit\n");
    await shows("Handed back");
    await said("echo: sent from the app meanwhile");
    const ms = (await messages()).map((m) => m.text || "");
    assert(ms.some((m) => m.includes("typed in the new session")) && !ms.some((m) => m.includes("The login fix")), "not on the session it was left on: " + ms.join(" | "));
    await until("the mark to go", async () => !(await page.locator(".taken-chip:visible").count()));
  });
  if (failed) console.log("the terminal: " + drawn.slice(-800));
  if (term) term.stdin.end();
  if (a) await call("POST", "/api/remove", { agent: a.pane_id, name, workspace_id: "", allow_working: true, remove_worktree: false, branch: "" });
  await browser.close();
}
process.exit(failed ? 1 : 0);
