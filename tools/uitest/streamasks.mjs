// What a streamed claude asks, answered in the browser (web/app/requests.js), on a hub whose claude is the fake one
// (tools/smoke/fakeclaude) with claude_stream on: a repository new to the host is asked about once; a permission, a
// question of two parts, a plan and two requests at once, each in the chat's answer card and in To do, answered from
// either; an answer that comes too late says so. No key pad, no sideways scroll; screenshots at 390 and 1280 px.
//
//   node streamasks.mjs BASE OUT_DIR ROOT       (ROOT: the hub's launch root, with git repositories new390 and new1280)
import { launch } from "./lib.mjs";

const [base, out, root] = process.argv.slice(2);
const dark = process.env.SCHEME !== "light";
const scheme = dark ? "dark" : "light";
const results = [];
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
async function until(what, fn, ms = 15000) {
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
const requestsOf = async (a) => (await call("GET", `/api/agents/${a.pane_id}/dialog`)).body.requests || [];

const cur = (await call("GET", "/api/settings")).body;
const on = await call("PUT", "/api/settings", { claude_stream: true, rev: cur.settings.rev });
if (on.status !== 200) { console.log("FAIL claude_stream: " + JSON.stringify(on)); process.exit(1); }
await until("the host to be ready for streamed agents", async () => {
  const c = (await call("GET", "/api/settings")).body.claude_stream;
  return c.state === "ready" && c.holders_running;
}, 30000);

for (const width of [390, 1280]) {
  const { browser, page } = await launch({ width, height: width > 500 ? 860 : 844, dark });
  const dir = `${root}/new${width}`, made = [];
  const shot = (name) => page.screenshot({ path: `${out}/streamasks-${name}-${width}-${scheme}.png` });
  const noScroll = async () => {
    const w = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    if (w > 0) throw new Error(`the page scrolls sideways by ${w}px`);
  };
  const start = async (name, prompt) => {
    const r = await call("POST", "/api/launch", { dir, kind: "claude", name, prompt });
    if (r.status !== 200) throw new Error("launch: " + JSON.stringify(r));
    made.push(name);
    return until(name + " to ask", async () => { const a = await agentNamed(name); return a && a.requests && a.requests.length && a; });
  };
  const openChat = async (a) => {
    // openDetail does nothing for an agent the page has not heard of yet (its list comes over the event stream, a
    // moment behind the hub's own answer), and a streamed agent's card shows only once its record says blocked.
    await page.waitForFunction((id) => { const x = agentById(id); return !!x && x.agent_status === "blocked"; }, a.id, { timeout: 30000 });
    await page.evaluate((id) => openDetail(id), a.id);
    await page.locator("#answer .rq").first().waitFor({ state: "visible", timeout: 10000 });
  };
  const todoOf = (a, request) => until("the to-do of " + a.name, async () =>
    (await call("GET", "/api/todos")).body.todos.find((t) => t.dialog && t.dialog.request && t.dialog.request.request === request));
  const openTodo = async (t) => {
    await page.goto(`${base}/#/todo/${t.id}`, { waitUntil: "load" });
    const form = page.locator(`.rq[data-todo="${t.id}"]:visible`);
    await form.waitFor({ timeout: 10000 });
    return form;
  };
  const saidIn = (a, re) => until(`${a.name} to say ${re}`, async () => {
    const ms = (await call("GET", `/api/agents/${a.pane_id}/transcript`)).body.messages || [];
    return ms.some((m) => m.kind === "assistant" && re.test(m.text || ""));
  });

  await check(`a repository new to the host is asked about once, in the launch sheet at ${width}px`, async () => {
    await page.goto(base + "/", { waitUntil: "load" });
    const asked = [];
    let yes = false;
    page.on("dialog", (d) => { asked.push(d.message()); return yes ? d.accept() : d.dismiss(); });
    await page.evaluate(() => openLaunch());
    await page.locator("#ln-go").waitFor({ state: "visible", timeout: 10000 });
    const fill = async () => {
      await page.evaluate(([d]) => { launch.dir = d; launch.kind = "claude"; renderLaunchForm(); }, [dir]);
      await page.locator("#ln-name").fill("first" + width);
      await page.locator("#ln-prompt").fill("hello");
      await page.locator("#ln-go").click();
    };
    await fill();
    await until("the question", async () => asked.length === 1);
    if (!/Trust this folder/.test(asked[0]) || !asked[0].includes("new" + width)) throw new Error("asked: " + asked[0]);
    await page.waitForFunction(() => !launch.busy);
    if (await agentNamed("first" + width)) throw new Error("it started after a no");
    yes = true;
    await fill();
    await until("the agent", () => agentNamed("first" + width));
    made.push("first" + width);
    if (asked.length !== 2) throw new Error(`asked ${asked.length} times`);
  });

  await check(`a permission in the chat: the command, no key pad, a no with a note at ${width}px`, async () => {
    const a = await start("perm" + width, "[[permission]] make release-" + width);
    await openChat(a);
    const card = page.locator("#answer"), t = await card.innerText();
    if (!/Allow Bash\?/.test(t) || !t.includes("make release-" + width)) throw new Error("card: " + t);
    if (await card.locator(".pad, details").count()) throw new Error("a key pad is shown");
    await noScroll(); await shot("chat-permission");
    await card.locator(".rq-note").fill("not today");
    await card.locator(".rq-opt", { hasText: /^Yes$/ }).first().click();
    await card.locator(".rq-err").waitFor({ timeout: 3000 }); // the note would be lost with a yes
    await card.locator(".rq-opt", { hasText: /^No$/ }).click();
    await saidIn(a, /denied: make release/);
    await card.waitFor({ state: "hidden", timeout: 10000 });
    const item = (await call("GET", "/api/todos?state=all")).body.todos.find((x) => x.dialog && x.dialog.request && x.dialog.request.request === a.requests[0]);
    if (!item || item.state !== "done" || item.answer.text !== "No: not today") throw new Error("its to-do: " + JSON.stringify(item));
  });

  await check(`two questions in To do: one choice in my own words, several picks at ${width}px`, async () => {
    const a = await start("ask" + width, "[[questions]]");
    const t = await todoOf(a, a.requests[0]);
    const form = await openTodo(t);
    const send = form.locator(".rq-send");
    if (!(await send.isDisabled())) throw new Error("Send is on with nothing answered");
    const color = form.locator('.rq-part[data-part="0"]'), extras = form.locator('.rq-part[data-part="1"]');
    await color.locator(".rq-opt", { hasText: "Red" }).click();
    await color.locator(".rq-text").pressSequentially("Teal");
    if (await color.locator('.rq-opt[aria-checked="true"]').count()) throw new Error("a pick and own words are both set");
    if ((await color.locator(".rq-text").inputValue()) !== "Teal") throw new Error("typing was lost to a redraw");
    await extras.locator(".rq-opt", { hasText: "Tests" }).click();
    await extras.locator(".rq-opt", { hasText: "CI" }).click();
    await noScroll(); await shot("todo-question");
    await send.click();
    await saidIn(a, /"Which color\?":"Teal"/);
    await saidIn(a, /"Which extras\?":"Tests, CI"/);
    await until("the item to close", async () => (await call("GET", "/api/todos?state=all")).body.todos.find((x) => x.id === t.id).state === "done");
  });

  await check(`a plan reads as Markdown in To do and in the chat, approved there at ${width}px`, async () => {
    const a = await start("plan" + width, "[[plan]]");
    const form = await openTodo(await todoOf(a, a.requests[0]));
    if (!(await form.locator(".rq-plan h1", { hasText: "Add a license" }).count())) throw new Error("the plan is not rendered: " + await form.innerHTML());
    await noScroll(); await shot("todo-plan");
    await openChat(a);
    await page.locator("#answer .rq-plan h1").waitFor({ timeout: 5000 });
    await shot("chat-plan");
    await page.locator("#answer .rq-opt", { hasText: "accept edits" }).click();
    await saidIn(a, /plan: .*"allow".*acceptEdits/);
  });

  await check(`two requests at once: each has its item, and a late answer says so at ${width}px`, async () => {
    const a = await start("two" + width, "[[two]]");
    const both = await until("both requests", async () => { const q = await requestsOf(a); return q.length === 2 && q; });
    await openChat(a);
    await page.locator("#answer .ans-head", { hasText: "1 more after this" }).waitFor({ timeout: 10000 });
    const second = await todoOf(a, both[1].request);
    await todoOf(a, both[0].request);
    const form = await openTodo(second);
    if (!/subagent asks/.test(await form.innerText())) throw new Error("it does not say who asks: " + await form.innerText());
    // Answered elsewhere while this form is open (the page hears nothing of it): the late tap is refused, in words.
    await page.route(/\/api\/(events|todos(\?|$))/, (r) => r.abort());
    const r = await call("POST", `/api/agents/${a.pane_id}/answer`, { request: both[1].request, action: "select", index: 1 });
    if (r.status !== 200) throw new Error("answer: " + JSON.stringify(r));
    await form.locator(".rq-opt", { hasText: /^Yes$/ }).first().click();
    await form.locator(".rq-err", { hasText: "already answered" }).waitFor({ timeout: 5000 });
    await page.unroute(/\/api\/(events|todos(\?|$))/);
    const left = await requestsOf(a);
    if (left.length !== 1 || left[0].request !== both[0].request) throw new Error("the first request was touched: " + JSON.stringify(left));
    await page.goto(base + "/", { waitUntil: "load" });
    await openChat(a);
    await page.locator("#answer .rq-opt", { hasText: /^Yes$/ }).first().click();
    await saidIn(a, /first: .*"allow"[\s\S]*second: .*"deny"/);
  });

  for (const name of made) {
    const a = await agentNamed(name);
    if (a) await call("POST", "/api/remove", { agent: a.pane_id, name, allow_working: true });
  }
  await browser.close();
}
const bad = results.filter((r) => !r.ok).length;
console.log(`${results.length - bad}/${results.length} streamasks checks passed`);
process.exit(bad ? 1 : 0);
