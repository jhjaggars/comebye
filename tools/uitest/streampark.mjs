// Parking, resuming and restarting a streamed agent from the app (docs/agents.md "Parking and restarting a streamed
// agent"), on streamasks' hub, whose claude is the fake one:
//   - Park… closes it and the Parked list has it; Resume brings it back under the same id, on the same conversation;
//   - Restart… does the same at once while it is idle; while it works the restart waits, the sheet and the list say for
//     what, and it is called off or forced;
//   - one that was cut off shows why, has no answer card, and its composer is open.
// Screenshots at 390 and 1280 px.
//
//   node streampark.mjs BASE OUT_DIR ROOT     (ROOT: the hub's launch root, with linked worktrees park390, park1280)
import { launch } from "./lib.mjs";

const [base, out, root] = process.argv.slice(2);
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
  const name = "park" + width;
  const shot = async (what) => { await page.waitForTimeout(400); await page.screenshot({ path: `${out}/streampark-${what}-${width}-${scheme}.png` }); };
  const noScroll = async () => {
    const w = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    assert(w <= 0, `the page scrolls sideways by ${w}px`);
  };
  const row = page.locator("#agents .agent", { hasText: name }).first();
  const status = async (st) => until(`${name} to be ${st}`, async () => { const x = await agentNamed(name); return x && x.agent_status === st && x; });
  const settled = () => until(name + " to be idle", async () => { const x = await agentNamed(name); return x && (x.agent_status === "idle" || x.agent_status === "done") && x; });
  const menu = async (item) => { await row.locator(".row-more").click(); await page.locator("#row-menu " + item).click(); };
  const say = async (text) => { const x = await agentNamed(name); const r = await call("POST", `/api/agents/${encodeURIComponent(x.pane_id)}/prompt`, { text }); assert(r.status === 200, "prompt: " + JSON.stringify(r)); };
  let a;

  await check(`parked and resumed at ${width}px: the same id and conversation`, async () => {
    const r = await call("POST", "/api/launch", { dir: `${root}/${name}`, kind: "claude", name, prompt: "[[say]] The login fix is ready to try.", trust: true });
    assert(r.status === 200, "launch: " + JSON.stringify(r));
    a = await settled();
    await page.goto(base + "/", { waitUntil: "load" });
    await row.waitFor();
    await menu("#row-park");
    const rec = await until("the park record", async () => (await call("GET", "/api/parked/all")).body.hosts.flatMap((h) => h.parked).find((p) => p.name === name));
    assert(rec.pane_id === a.pane_id, "parked as " + rec.pane_id);
    await until("it to be gone", async () => !(await agentNamed(name)));
    await page.evaluate(([host, id]) => loadParked().then(() => openParkSheet(id, host)), [a.host || "uitest", rec.id]);
    await page.waitForSelector("#pk:not([hidden])");
    await page.evaluate(() => { $("toast").className = ""; }); // it would cover Resume in the shot
    await noScroll(); await shot("parked");
    await page.click("#pk-go");
    await page.waitForSelector("#pk", { state: "hidden", timeout: 40000 });
    const b = await settled();
    assert(b.pane_id === a.pane_id, `resumed as ${b.pane_id}, was ${a.pane_id}`);
    assert(b.session === a.session, "another session");
    await page.evaluate((id) => openDetail(id), b.id);
    await page.locator("#chat", { hasText: "The login fix is ready to try." }).waitFor();
    await page.locator("#chat", { hasText: "you were parked" }).waitFor();
    await noScroll(); await shot("resumed");
  });

  await check(`restarted at ${width}px: the same id, and it says so`, async () => {
    await page.goto(base + "/", { waitUntil: "load" });
    await menu("#row-restart");
    assert(/waits until that ends/.test(await page.textContent("#rt-note")), "the note");
    assert(!(await page.isVisible("#rt-cancel")), "Call it off is shown with nothing to call off");
    await page.click("#rt-go");
    await page.waitForFunction(() => document.querySelector("#rt-result").textContent === "Restarted, on the same conversation.");
    assert(!(await page.isVisible("#rt-cancel")), "Call it off is shown after the restart");
    await page.click("#rt-go");
    const b = await settled();
    assert(b.pane_id === a.pane_id && b.session === a.session, "another agent: " + JSON.stringify(b));
  });

  await check(`a restart waits at ${width}px: the sheet and the list say for what; it is called off, and forced`, async () => {
    await say("[[long]] build the release");
    await status("working");
    await menu("#row-restart");
    await page.click("#rt-go");
    await page.waitForFunction(() => /^Restarts after .*Restarting it now (loses|cuts that off)/.test(document.querySelector("#rt-result").textContent));
    const h = await page.evaluate(() => ["rt-go", "rt-cancel"].map((id) => document.getElementById(id).getBoundingClientRect().height));
    assert(width > 500 || h.every((x) => x >= 44), "buttons of " + h);
    await noScroll(); await shot("waits");
    await page.click("#rt-close");
    await row.locator(".why", { hasText: "Restarts after" }).waitFor();
    await noScroll(); await shot("waits-list");
    await menu("#row-restart");
    await page.click("#rt-cancel");
    await page.waitForFunction(() => /Called off/.test(document.querySelector("#rt-result").textContent));
    assert(!(await page.isVisible("#rt-cancel")), "Call it off is shown once it was called off");
    await until("it to be called off", async () => !(await agentNamed(name)).restart_waiting);
    await page.click("#rt-go");
    assert((await agentNamed(name)).agent_status === "working", "it no longer works");
    await menu("#row-restart");
    await page.click("#rt-go");
    await page.waitForFunction(() => document.querySelector("#rt-go").textContent === "Restart now");
    await page.click("#rt-go");
    await page.waitForFunction(() => /^Restarted, on the same conversation\./.test(document.querySelector("#rt-result").textContent), null, { timeout: 40000 });
    await page.click("#rt-go");
    const b = await settled();
    assert(b.pane_id === a.pane_id, "another id");
  });

  await check(`cut off at ${width}px: it says why, asks for no answer, and takes a message`, async () => {
    await say("[[expired]]");
    const b = await status("blocked");
    assert(b.cut && b.cut.kind === "sign_in", JSON.stringify(b));
    await row.locator(".why", { hasText: "cut off in the middle of a turn" }).waitFor();
    await noScroll(); await shot("cut-list");
    await page.evaluate((id) => openDetail(id), b.id);
    await page.locator("#d-why", { hasText: "cut off in the middle of a turn" }).waitFor();
    assert(!(await page.locator("#answer").isVisible()), "an answer card with nothing to answer");
    assert(await page.locator("#prompt-text").isVisible(), "no composer");
    await noScroll(); await shot("cut");
  });
  await browser.close();
}
process.exit(failed ? 1 : 0);
