// A streamed coordinator and the model switch of a streamed agent, from the app (docs/coordinator-reset.md "Over the
// stream", docs/agents.md "Claude over the stream"), on streamasks' hub, whose claude is the fake one:
//   - Switch model…: the sheet says how, and the toast has the model claude answered with; one claude does not know is
//     refused, and the agent keeps its own;
//   - a coordinator over the stream is marked as one; Fresh start… clears it, and the digest is in its new session;
//   - it can be restarted from the list.
// Screenshots at 390 and 1280 px.
//
//   node streamcoord.mjs BASE OUT_DIR
import { launch } from "./lib.mjs";

const [base, out] = process.argv.slice(2);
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
const agentNamed = async (name) => (await call("GET", "/api/agents?full=1")).body.agents.find((a) => a.name === name);
const session = (a) => a.agent_session && a.agent_session.value;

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
  const name = "lead" + width;
  const shot = async (what) => { await page.waitForTimeout(400); await page.screenshot({ path: `${out}/streamcoord-${what}-${width}-${scheme}.png` }); };
  const noScroll = async () => {
    const w = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    assert(w <= 0, `the page scrolls sideways by ${w}px`);
  };
  // The list follows a change by 0.4 s, and by up to 2 s when more events come (internal/state): what a change did is
  // read from it only once it shows the change, shown, which seen says.
  const settled = (shown = "", seen = () => true) => until(`the list to show ${name} idle${shown}`, async () => {
    const x = await agentNamed(name);
    return x && (x.agent_status === "idle" || x.agent_status === "done") && seen(x) && x;
  });
  const say = async (text) => {
    const x = await agentNamed(name), r = await call("POST", `/api/agents/${encodeURIComponent(x.pane_id)}/prompt`, { text });
    assert(r.status === 200, "prompt: " + JSON.stringify(r));
    await page.waitForTimeout(300);
    return settled();
  };
  const menu = async (item) => { await page.click("#d-more"); await page.click(item); };
  const toast = (re) => page.waitForFunction((s) => new RegExp(s).test(document.querySelector("#toast").textContent), re.source, { timeout: 40000 });
  let a;

  await check(`a coordinator over the stream at ${width}px`, async () => {
    const r = await call("POST", "/api/launch", { coordinator: true, new_coordinator: true, kind: "claude", name, model: "haiku", prompt: "[[say]] The board is quiet." });
    assert(r.status === 200 && r.body.stream && r.body.coordinator, "launch: " + JSON.stringify(r));
    a = await settled();
    await say("[[tokens]] 160000");
    await page.goto(base + "/", { waitUntil: "load" });
    await page.locator("#agents .agent", { hasText: name }).first().locator(".role-chip").waitFor();
    await noScroll(); await shot("list");
    await page.evaluate((id) => openDetail(id), a.id);
    await page.locator("#chat", { hasText: "The board is quiet." }).waitFor();
  });

  await check(`its model is switched at ${width}px, and claude says which it runs on`, async () => {
    const pick = async (model) => {
      await menu("#d-model");
      assert(/goes on with the same conversation/.test(await page.textContent("#sw-note")), "the note");
      await page.fill("#sw-q", model);
      await page.locator(`#sw-list [data-model="${model}"]`).click();
    };
    const was = (await settled(" and its model", (x) => x.state_labels.model)).state_labels.model;
    await pick("claude-nosuch-1");
    await page.click("#sw-go");
    await toast(/claude-nosuch-1/);
    assert(await page.isVisible("#switch"), "the sheet closed on a refusal");
    await page.click("#sw-close");
    await page.waitForSelector("#switch", { state: "hidden" });
    await pick("sonnet"); await noScroll(); await shot("model");
    await page.click("#sw-go");
    await toast(/^Switched to claude-sonnet-fake/); await shot("model-done");
    await page.waitForSelector("#switch", { state: "hidden" });
    await say("[[say]] Still here.");
    const b = await settled(` on another model than ${was}`, (x) => x.state_labels.model !== was);
    assert(b.state_labels.model === "claude-sonnet-fake" && session(b) === session(a), JSON.stringify(b.state_labels));
  });

  await check(`a fresh start at ${width}px: a new session with the digest, the same agent`, async () => {
    await menu("#d-fresh");
    await page.locator("#fs-ctx", { hasText: "Context: 160k tokens." }).waitFor();
    assert(/goes on in a new session/.test(await page.textContent("#fs-note")), "the note");
    await page.evaluate(() => { $("toast").className = ""; }); // it would cover the button in the shot
    await noScroll(); await shot("fresh");
    await page.click("#fs-go");
    await toast(/^Fresh start done \(was 160k tokens\)/);
    await shot("fresh-done");
    const b = await settled(` on another session than ${session(a)}`, (x) => session(x) !== session(a));
    assert(b.pane_id === a.pane_id && session(b) !== session(a), "on " + session(b));
    const last = (await call("GET", "/api/coordinator")).body.last;
    assert(last.digest_landed && last.session_after === session(b) && last.agent_id === b.id, JSON.stringify(last));
    assert(b.state_labels.model === "claude-sonnet-fake", "the fresh start lost the model");
    a = b;
  });

  await check(`the coordinator is restarted from the list at ${width}px`, async () => {
    await page.goto(base + "/", { waitUntil: "load" });
    await page.locator("#agents .agent", { hasText: name }).first().locator(".row-more").click();
    await page.click("#row-menu #row-restart");
    const asked = Date.now();
    await page.click("#rt-go");
    await page.waitForFunction(() => document.querySelector("#rt-result").textContent === "Restarted, on the same conversation.", null, { timeout: 40000 });
    // The note it is given once it is back is newer than the click.
    const b = await settled(" and active since its restart", (x) => Date.parse(x.last_active) > asked);
    assert(b.pane_id === a.pane_id && session(b) === session(a), "another agent");
  });
  await browser.close();
}
process.exit(failed ? 1 : 0);
