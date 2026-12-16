// OpenClaw sessions as agents (docs/openclaw.md), against a hub connected to the fake gateway
// (tools/devserver -openclaw-fake). The list shows the gateway's sessions as cards with no row menu; the chat
// shows the session's history and a prompt's reply; the ⋯ menu leaves out what only a pane can do; a command
// approval and a question show as the answer card (no key pad), and answering them reaches the gateway.
// No sideways scroll; screenshots at 390 and 1280 px.
//
//   node openclaw.mjs BASE OUT_DIR GATEWAY_CONTROL_URL       (env: SCHEME)
import { launch, settled } from "./lib.mjs";

const [base, out, control] = process.argv.slice(2);
const dark = process.env.SCHEME !== "light";
const scheme = dark ? "dark" : "light";
const results = [];
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const post = async (path) => (await fetch(control + path, { method: "POST" })).json();
const gwState = async () => (await fetch(control + "/control/state")).json();
async function until(what, fn, ms = 8000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error("timed out waiting for " + what);
    await new Promise((r) => setTimeout(r, 100));
  }
}

for (const width of [390, 1280]) {
  const { browser, page } = await launch({ width, height: width > 500 ? 860 : 844, dark });
  const noScroll = async () => {
    const w = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
    if (w > 0) throw new Error(`the page scrolls sideways by ${w}px`);
  };
  const row = (name) => page.locator(".agent", { has: page.locator(".name", { hasText: new RegExp("^" + name + "$") }) });
  const chat = () => page.locator("#chat").innerText();

  await check(`the gateway's sessions are cards at ${width}px: kind, gateway and title, no row menu`, async () => {
    await page.goto(base + "/", { waitUntil: "load" });
    await row("lab-main").waitFor({ timeout: 15000 });
    await row("lab-main-groceries").waitFor({ timeout: 5000 });
    const sub = await row("lab-main").locator(".sub").innerText();
    if (!/lab: main/.test(sub) || !/openclaw/.test(sub)) throw new Error("card line: " + sub);
    if (await row("lab-main").locator(".row-more").count()) throw new Error("an OpenClaw card has the row menu (Mark ready to remove)");
    // Grouped by project, a gateway's sessions are one group named for the gateway.
    const groups = await page.evaluate(() => [...document.querySelectorAll(".agent")].filter((r) => /^lab-main/.test(r.querySelector(".name")?.textContent || ""))
      .map((r) => r.closest("section.proj")?.dataset.key || ""));
    if (groups.length !== 2 || groups.some((g) => g !== "g:lab")) throw new Error("the gateway's sessions are not one group g:lab: " + JSON.stringify(groups));
    await noScroll();
  });

  await check(`the chat shows the history, and a prompt gets its reply at ${width}px`, async () => {
    await row("lab-main").click();
    await until("the history", async () => /Two meetings/.test(await chat()));
    const text = `hello from the browser at ${width}`;
    await page.locator("#prompt-text").click();
    await page.keyboard.type(text);
    await page.locator("#btn-send").click();
    await until("the reply", async () => (await chat()).includes("echo: " + text), 15000);
    await noScroll();
  });

  await check(`the ⋯ menu leaves out Mark ready to remove and Make coordinator at ${width}px`, async () => {
    await page.locator("#d-more").click();
    await page.locator("#d-menu").waitFor({ state: "visible", timeout: 3000 });
    const shown = await page.evaluate(() => ["d-mark", "d-role"].filter((id) => !document.getElementById(id).hidden));
    if (shown.length) throw new Error("shown: " + shown.join(", "));
    await page.keyboard.press("Escape");
    await page.locator("#d-menu").waitFor({ state: "hidden", timeout: 3000 });
  });

  await check(`a command approval is the answer card; Allow once runs the command at ${width}px`, async () => {
    const cmd = `make deploy-${width}`;
    await post("/control/approval?command=" + encodeURIComponent(cmd));
    const card = page.locator("#answer");
    await card.waitFor({ state: "visible", timeout: 10000 });
    await until("the command in the card", async () => (await card.innerText()).includes(cmd));
    const t = await card.innerText();
    if (!/Command approval/.test(t) || !/Allow once/.test(t) || !/Deny/.test(t)) throw new Error("card: " + t);
    if (/More keys/.test(t)) throw new Error("the card offers the key pad");
    if (await card.locator(".opt.cancel").count()) throw new Error("a separate cancel button next to Deny");
    if (await page.locator("#keypad").isVisible()) throw new Error("a key strip shows under the card: a session has no keys");
    await until("the blocked line", async () => (await page.evaluate(() => document.body.innerText)).includes(`approval (${cmd})`));
    await settled(page);
    await page.screenshot({ path: `${out}/openclaw-approval-${width}-${scheme}.png` });
    await noScroll();
    await card.locator("button.opt", { hasText: "Allow once" }).click();
    await until("the decision", async () => (await gwState()).approval === "allow-once");
    await card.waitFor({ state: "hidden", timeout: 10000 });
    // The tool run shows folded ("Ran a command", its command and output behind a tap), then the closing reply.
    await until("the tool run and the reply after it in the chat", async () => {
      const t = await chat();
      return t.lastIndexOf("Ran a command") > t.lastIndexOf(`hello from the browser at ${width}`) && t.lastIndexOf("done") > t.lastIndexOf("Ran a command");
    }, 15000);
  });

  await check(`a question is the answer card with a Cancel; picking an option answers it at ${width}px`, async () => {
    await post("/control/ask?question=" + encodeURIComponent(`Which color at ${width}?`));
    const card = page.locator("#answer");
    await card.waitFor({ state: "visible", timeout: 10000 });
    await until("the question", async () => (await card.innerText()).includes(`Which color at ${width}?`));
    if (!(await card.locator(".opt.cancel", { hasText: "Cancel the question" }).count())) throw new Error("no Cancel the question button");
    await settled(page);
    await page.screenshot({ path: `${out}/openclaw-question-${width}-${scheme}.png` });
    await card.locator("button.opt", { hasText: "Blue" }).click();
    await until("the answer", async () => (await gwState()).question?.answer === "Blue");
    await card.waitFor({ state: "hidden", timeout: 10000 });
    await noScroll();
  });
  await browser.close();
}
const bad = results.filter((r) => !r.ok).length;
console.log(`${results.length - bad}/${results.length} openclaw checks passed`);
process.exit(bad ? 1 : 0);
