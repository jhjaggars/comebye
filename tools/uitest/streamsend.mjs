// Sending to a streamed agent (claude over the stream): the app gives each message an id, and sends a message whose answer
// was lost again under the same id, so the host makes no second copy. The fixture agent alpha (fx1:p1) is marked as
// streamed in the hub's answers; its prompt route is answered here.
//   - a message carries a UUID; two different sends carry two;
//   - a send whose connection drops puts the text back in the box, and Send again posts the same id;
//   - once it went out, the same text typed again is a new message (a new id);
//   - an agent in herdr gets no id.
//
//   node streamsend.mjs BASE OUT_DIR      (env: SCHEME; BASE is a fixture hub)
import { launch, clickStable } from "./lib.mjs";
import fs from "node:fs";
import path from "node:path";

const [base, out] = process.argv.slice(2);
fs.mkdirSync(out, { recursive: true });
const tag = process.env.SCHEME !== "light" ? "dark" : "light";
let failed = 0;
const errors = [];
const { browser, page } = await launch({ dark: tag === "dark" });
page.setDefaultTimeout(8000);
page.on("pageerror", (e) => errors.push("pageerror: " + e.message));
async function check(name, fn) {
  try { await fn(); console.log("ok   " + name); }
  catch (e) {
    failed++; console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     "));
    await page.screenshot({ path: path.join(out, `streamsend-fail-${tag}-${failed}.png`) }).catch(() => {});
  }
}
const assert = (ok, msg) => { if (!ok) throw new Error(msg); };

let streamed = true, drop = false;
const sent = [];
await page.route(/\/api\/agents(\?|$)/, async (r) => {
  const res = await r.fetch();
  const body = await res.json();
  for (const a of body.agents || []) if (streamed && a.pane_id === "fx1:p1") a.state_labels = { ...a.state_labels, runtime: "stream" };
  await r.fulfill({ response: res, json: body });
});
await page.route(/\/prompt$/, async (r) => {
  sent.push(JSON.parse(r.request().postData()));
  if (drop) { drop = false; return r.abort("connectionreset"); }
  await r.fulfill({ json: { agent: {}, message: { id: sent.at(-1).id, state: "sent" } } });
});
const open = async () => {
  await page.goto(base + "/#/agent/" + encodeURIComponent("fx1:p1"), { waitUntil: "load" });
  await page.reload({ waitUntil: "load" });
  await page.waitForFunction((s) => document.body.classList.contains("has-detail") && ((agentById(state.selected) || {}).state_labels || {}).runtime === (s ? "stream" : undefined), streamed);
};
const send = async (text) => {
  const n = sent.length;
  if (text) await page.evaluate((t) => setPromptValue(t), text);
  await page.evaluate(() => updateSendButton());
  await clickStable(page, "#btn-send");
  for (let i = 0; i < 100 && sent.length === n; i++) await page.waitForTimeout(50);
  assert(sent.length === n + 1, "the send posted " + (sent.length - n) + " times");
  await page.waitForFunction(() => state.sending === 0);
  return sent.at(-1);
};
const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

await check("a message to a streamed agent carries its own id", async () => {
  await open();
  const a = await send("first"), b = await send("second");
  assert(uuid.test(a.id) && uuid.test(b.id) && a.id !== b.id, JSON.stringify([a, b]));
});
await check("a send whose answer is lost is back in the box, and goes out again under the same id", async () => {
  drop = true;
  const a = await send("lost and sent again");
  assert((await page.evaluate(() => promptValue())).trim() === "lost and sent again", "the text is not back in the box");
  const b = await send("");
  assert(a.id === b.id && b.text === a.text, JSON.stringify([a, b]));
  const c = await send("lost and sent again");
  assert(c.id !== a.id, "the same text sent later on purpose has the old id");
});
await check("an agent in herdr gets no id", async () => {
  streamed = false;
  await open();
  const a = await send("plain");
  assert(!("id" in a) && a.text === "plain", JSON.stringify(a));
});
await check("no page errors", async () => { assert(errors.length === 0, errors.join("\n")); });
await browser.close();
process.exit(failed ? 1 : 0);
