// The park, resume and restart live check (tools/livecheck/realherdr.sh check --park): a real, signed-in claude, driven
// from the web app in a browser, on the throwaway hub.
//   - a herdr agent is restarted with claude_stream on (it goes to the stream), and again with it off (it is in herdr
//     again): one session, and it still knows what its first prompt told it; messages sent during each move arrive once;
//   - a streamed agent is parked and resumed: the same id, session and memory; and restarted while idle;
//   - it asks to run a command, which is answered in the app; a restart asked for while the command runs waits for it;
//   - it asks a question, which is answered in the app;
//   - its holder is killed (-9, with its claude) in the middle of a turn: it comes back and is told once;
//   - a handed-off agent's claude alone is killed in a turn: it stays cut off, its handoff running with no report,
//     until it is restarted (from the app, then with comebye restart), is told once each time and goes on.
//   - a streamed agent's model is switched in the app: claude's own transcript has the new model, one it does not know is
//     refused, it answers a permission and a question on it, and keeps it through a restart and through herdr;
//   - a coordinator begun in herdr goes to the stream, gets a fresh start in the app, shows it has the digest, and goes
//     back to herdr as the same coordinator.
// What it cannot show is a sign-in that expires (the fake claude does: tools/uitest/streampark.mjs).
//
//   node park.mjs HUB_URL REPO ROOT OUT_DIR [mover|parker|crasher|switcher|lead ...]     (default: each, one after another)
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { launch } from "../uitest/lib.mjs";

const [base, repo, root, out, ...only] = process.argv.slice(2);
if (new URL(base).port === "8741") { console.log("check: 8741 is the real hub's port"); process.exit(1); }
fs.mkdirSync(out, { recursive: true });
const t0 = Date.now();
const step = (m) => console.log(`ok: ${m} (${Math.round((Date.now() - t0) / 1000)} s)`);
const assert = (ok, m) => { if (!ok) throw new Error(m); };
async function until(what, fn, ms = 60000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error("timed out waiting for " + what);
    await new Promise((r) => setTimeout(r, 200));
  }
}
async function call(method, p, body) {
  const r = await fetch(base + p, { method, headers: { "Content-Type": "application/json" }, body: body && JSON.stringify(body) });
  return { status: r.status, body: await r.json().catch(() => ({})) };
}
const named = async (name) => ((await call("GET", "/api/agents?full=1")).body.agents || []).find((a) => a.name === name);
const isStream = (a) => (a.state_labels || {}).runtime === "stream";
const sid = (a) => a.agent_session && a.agent_session.value;
// What a real claude may ask on top, answered as a user would: its first screens in a pane (trust: yes, a default mode:
// no), and one more permission.
async function answer(x) {
  if (!x || x.agent_status !== "blocked") return;
  if (isStream(x)) {
    if (!(x.requests || []).length) return;
    await chat(x.name); const yes = page.locator("#answer .rq-opt", { hasText: /^Yes$/ }).first();
    await yes.click({ timeout: 5000 }).catch(() => {});
    return;
  }
  const d = (await call("GET", `/api/agents/${encodeURIComponent(x.pane_id)}/dialog`)).body.dialog;
  const want = x.setup === "trust" ? /^yes/i : /^no/i, i = d && d.options ? d.options.findIndex((o) => want.test(o.label)) : -1;
  if (i >= 0) await call("POST", `/api/agents/${encodeURIComponent(x.pane_id)}/answer`, { action: "select", index: i, fingerprint: d.fingerprint });
}
// settled: idle, and still idle a moment later (a first screen can come late). A brief takes claude a minute or two.
const settled = async (name) => {
  const idle = () => until(name + " to be idle", async () => { const a = await named(name); await answer(a); return a && (a.agent_status === "idle" || a.agent_status === "done") && a; }, 240000);
  await idle(); await new Promise((r) => setTimeout(r, 1500)); return idle();
};
const said = async (name) => { const a = await named(name); return a ? (await call("GET", `/api/agents/${encodeURIComponent(a.pane_id)}/transcript`)).body.messages || [] : []; };
const text = (ms, kind) => ms.filter((m) => m.kind === kind).map((m) => m.text || "").join("\n");
async function setting(on) {
  const cur = (await call("GET", "/api/settings")).body;
  const r = await call("PUT", "/api/settings", { claude_stream: on, rev: cur.settings.rev });
  assert(r.status === 200, "claude_stream: " + JSON.stringify(r));
  if (on) await until("the host to be ready for streamed agents", async () => { const c = (await call("GET", "/api/settings")).body.claude_stream; return c.state === "ready" && c.holders_running; });
}
function worktree(name) {
  const dir = path.join(path.dirname(repo), name);
  execFileSync("git", ["-C", repo, "worktree", "add", "-q", "-b", name, dir]);
  return dir;
}
const start = async (name, prompt) => {
  const r = await call("POST", "/api/launch", { dir: worktree(name), kind: "claude", name, prompt, model: "haiku", trust: true });
  assert(r.status === 200, "launch: " + JSON.stringify(r));
};
const sessionLines = (session) => {
  const dir = path.join(root, "home/.claude/projects");
  const f = fs.readdirSync(dir).map((d) => path.join(dir, d, session + ".jsonl")).find((p) => fs.existsSync(p));
  return fs.readFileSync(f, "utf8").split("\n").filter(Boolean).map((l) => { try { return JSON.parse(l); } catch { return {}; } });
};
const holder = (a) => { // the holder and its claude, from this throwaway root's own processes
  const ps = execFileSync("ps", ["-eo", "pid=,ppid=,args="]).toString().split("\n").map((l) => l.trim().match(/^(\d+)\s+(\d+)\s+(.*)$/)).filter(Boolean);
  const h = ps.find((p) => p[3].includes(root) && p[3].includes("holder run") && p[3].includes(a.pane_id));
  assert(h, "no holder of " + a.pane_id);
  const c = ps.find((p) => p[2] === h[1]);
  return { holder: +h[1], claude: c ? +c[1] : 0 };
};

const { browser, page } = await launch({ width: 390, height: 844, dark: true });
page.setDefaultTimeout(20000);
const shot = async (what) => { await page.waitForTimeout(500); await page.screenshot({ path: `${out}/live-${what}.png` }); };
const list = () => page.goto(base + "/", { waitUntil: "load" });
const menu = async (name, item) => {
  await list();
  await page.locator("#agents .agent", { hasText: name }).first().locator(".row-more").click();
  await page.locator("#row-menu " + item).click();
};
const chat = async (name) => { const a = await named(name); await list(); await page.waitForFunction((id) => !!agentById(id), a.id); await page.evaluate((id) => openDetail(id), a.id); };
const send = async (name, t) => { await chat(name); await page.locator("#prompt-text").click(); await page.keyboard.type(t); await page.click("#btn-send"); };
const restart = async (name) => {
  await menu(name, "#row-restart");
  await page.click("#rt-go");
  await page.waitForFunction(() => /^Restart(ed|s after)/.test(document.querySelector("#rt-result").textContent) || document.querySelector("#rt-result").classList.contains("rt-err"), null, { timeout: 90000 });
  return page.textContent("#rt-result");
};
// While an agent moves: messages to its old id and its name, one a second until the answer is there. Each is accepted,
// and claude's own file has each once.
const during = async (name, word, act) => {
  const a = await named(name), sent = [];
  let over = false;
  const talk = (async () => {
    await until("the restart to begin", async () => { const x = await named(name); return !x || x.pane_id !== a.pane_id || x.agent_status === "unknown"; }, 60000);
    for (let i = 0; !over && i < 20; i++) {
      const t = `Note ${word}-${i}: nothing to do. Reply with ok only.`, to = i % 2 ? name : a.pane_id;
      const r = await call("POST", `/api/agents/${encodeURIComponent(to)}/prompt`, { text: t });
      assert(r.status === 200, `a message to ${to} during the move: ${JSON.stringify(r)}`);
      sent.push(`Note ${word}-${i}:`);
      await new Promise((r) => setTimeout(r, 700));
    }
  })();
  const [out] = await Promise.all([act().finally(() => { over = true; }), talk]);
  const count = (t) => sessionLines(sid(a)).filter((r) => r.type === "user" && JSON.stringify(r.message.content).includes(t)).length;
  await until("the messages to arrive", async () => { await answer(await named(name)); return sent.every((t) => count(t) > 0); }, 120000);
  await settled(name);
  const n = sent.map(count);
  assert(sent.length && n.every((x) => x === 1), `sent during the move, arrived ${n} times`);
  return [out, sent.length];
};
const remembers = async (name, word) => {
  await settled(name);
  await send(name, "What word did my very first message ask you to remember? Answer with that word only, no tools.");
  await until(`${name} to say ${word}`, async () => { const ms = await said(name); const at = ms.findLastIndex((m) => m.kind === "user" && /very first message/.test(m.text || "")); return at >= 0 && text(ms.slice(at), "assistant").toLowerCase().includes(word); });
  await settled(name);
};

const mover = async () => {
  await start("mover", "Remember the word marigold for later. Reply with the word ready only.");
  // claude's own first screens in a pane, answered as a user would
  let a = await until("mover to be ready", async () => {
    const x = await named("mover");
    if (x && x.setup) { await answer(x); return null; }
    return x && (x.agent_status === "idle" || x.agent_status === "done") && sid(x) && /ready/i.test(text(await said("mover"), "assistant")) && x;
  });
  a = await settled("mover");
  assert(!isStream(a), "it did not start in herdr");
  const session = sid(a), pane = a.pane_id;
  await setting(true);
  let [r, n] = await during("mover", "alder", () => restart("mover"));
  assert(/Comebye streams it now/.test(r), "to the stream: " + r);
  await shot("moved-to-stream");
  a = await settled("mover");
  assert(isStream(a) && sid(a) === session && a.pane_id !== pane, "to the stream: " + JSON.stringify(a));
  await remembers("mover", "marigold");
  step(`a herdr agent went to the stream (${pane} -> ${a.pane_id}) on the same session, and remembers its first task; ${n} messages sent meanwhile arrived once each`);
  const held = a.pane_id;
  await setting(false);
  [r, n] = await during("mover", "birch", () => restart("mover"));
  assert(/It runs in herdr now/.test(r), "to herdr: " + r);
  await shot("moved-to-herdr");
  a = await settled("mover");
  assert(!isStream(a) && a.pane_id !== held, "to herdr: " + JSON.stringify(a));
  await remembers("mover", "marigold");
  a = await named("mover");
  assert(sid(a) === session, "to herdr: another session " + sid(a));
  step(`and back to herdr (${held} -> ${a.pane_id}) on the same session, and remembers its first task; ${n} messages sent meanwhile arrived once each`);
  await setting(true);
};

const parker = async () => {
  await start("parker", "Remember the word foxglove for later. Reply with the word ready only.");
  let a = await settled("parker");
  assert(isStream(a), "it did not start over the stream");
  const id = a.pane_id, session = sid(a);
  const same = (x, what) => assert(isStream(x) && x.pane_id === id && sid(x) === session, `${what}: ${x.pane_id} ${sid(x)}, was ${id} ${session}`);
  await menu("parker", "#row-park");
  const rec = await until("the park record", async () => (await call("GET", "/api/parked/all")).body.hosts.flatMap((h) => h.parked).find((p) => p.name === "parker"));
  await until("it to be gone", async () => !(await named("parker")));
  await page.evaluate(([h, i]) => loadParked().then(() => openParkSheet(i, h)), ["livecheck", rec.id]);
  await page.waitForSelector("#pk:not([hidden])"); await page.waitForTimeout(4000); await shot("parked");
  await page.click("#pk-go");
  await page.waitForSelector("#pk", { state: "hidden", timeout: 60000 });
  a = await settled("parker"); same(a, "resumed");
  await until("the catch-up note", async () => /you were parked/.test(JSON.stringify(await said("parker"))));
  await remembers("parker", "foxglove"); await shot("resumed");
  step(`parked and resumed from the app as ${id} on the same session, and remembers its first task`);

  const r = await restart("parker");
  assert(/^Restarted, on the same conversation/.test(r), "restart: " + r);
  a = await settled("parker"); same(a, "restarted");
  await remembers("parker", "foxglove");
  step("restarted from the app while idle: the same id and session");

  // A real permission request, answered in the app; the command it allows is the long one.
  const done = path.join(root, "tmp", "long-done");
  await send("parker", `Use the Bash tool to run exactly this command in the foreground, with a timeout of 120000 ms: sleep 25 && date > ${done}   Then reply with the word finished.`);
  await until("the permission request", async () => { const x = await named("parker"); return x.requests && x.requests.length; });
  await page.locator("#answer .rq-opt", { hasText: /^Yes$/ }).first().waitFor(); await shot("permission");
  await page.locator("#answer .rq-opt", { hasText: /^Yes$/ }).first().click();
  await until("the command to run", async () => { const x = await named("parker"); return x.agent_status === "working" && !(x.requests || []).length; });
  step("a real permission request was answered in the app");
  await page.waitForTimeout(3000);
  const before = holder(a).claude, w = await restart("parker");
  assert(/^Restarts after/.test(w), "it did not wait: " + w);
  assert(!fs.existsSync(done), "the command had ended already"); await shot("restart-waits");
  await page.click("#rt-close"); await page.waitForTimeout(500); await shot("restart-waits-list");
  await until("the command to end by itself", async () => fs.existsSync(done));
  await until("the restart after it", async () => { const x = await named("parker"); await answer(x); return x && !x.restart && !x.restart_waiting && (() => { try { return holder(x).claude !== before; } catch { return false; } })(); });
  a = await settled("parker"); same(a, "restarted after the command");
  await until("the note", async () => (JSON.stringify(await said("parker")).match(/you were restarted just now/g) || []).length >= 2);
  assert(!/cut off in the middle/.test(JSON.stringify(await said("parker"))), "it was told of a cut that was none");
  step(`a restart asked for during a long command waited for it (${w.trim()})`);

  await settled("parker");
  await send("parker", "Use the AskUserQuestion tool to ask me one question: which color, with the options Red and Blue. Then reply with only the color I chose.");
  await until("the question", async () => { const x = await named("parker"); return x.requests && x.requests.length; });
  await page.locator("#answer .rq-opt", { hasText: "Blue" }).first().waitFor(); await shot("question");
  await page.locator("#answer .rq-opt", { hasText: "Blue" }).first().click();
  const go = page.locator("#answer .rq-send"); if (await go.count()) await go.click();
  await until("it to say Blue", async () => { const ms = await said("parker"); const at = ms.findLastIndex((m) => m.kind === "user" && /which color/.test(m.text || "")); return /blue/i.test(text(ms.slice(at), "assistant")); });
  await settled("parker");
  step("a real question was answered in the app");

  await send("parker", "Without using any tools, write a 3000-word story about a lighthouse keeper, in full.");
  await until("it to work", async () => (await named("parker")).agent_status === "working");
  await page.waitForTimeout(4000);
  const p = holder(await named("parker"));
  process.kill(p.holder, "SIGKILL"); if (p.claude) try { process.kill(p.claude, "SIGKILL"); } catch {}
  let seen = null;
  await until("the note", async () => {
    const x = await named("parker");
    if (x && x.cut && !seen) { seen = [x.agent_status, x.status_note]; await shot("cut"); }
    return /you were cut off in the middle of a turn/.test(JSON.stringify(await said("parker")));
  });
  a = await settled("parker"); same(a, "back");
  await chat("parker"); await page.waitForTimeout(1500); await shot("after-cut");
  await page.waitForTimeout(3000);
  const notes = (await said("parker")).filter((m) => m.kind !== "assistant" && /you were cut off in the middle of a turn/.test(m.text || "")).length;
  assert(notes === 1, `told ${notes} times`);
  await remembers("parker", "foxglove");
  step(`its holder was killed in the middle of a turn: back on the same id and session, told once; the list said ${JSON.stringify(seen)} until then`);
};

const crasher = async () => {
  await setting(true);
  const name = "crasher", story = "Without using any tools, write a 3000-word story about a lighthouse keeper, in full.";
  const ho = await call("POST", "/api/handoffs", { host: "livecheck", repo, branch: "crasher-" + Date.now(), kind: "claude", model: "haiku", purpose: "test", name, brief: story });
  assert(ho.status === 200, "hand off: " + JSON.stringify(ho));
  const entry = async () => ((await call("GET", "/api/ledger")).body.entries || []).find((e) => e.id === ho.body.entry.id);
  const told = async () => (await said(name)).filter((m) => m.kind !== "assistant" && /you were cut off in the middle of a turn/.test(m.text || "")).length;
  const crash = async () => {
    await until("it to work", async () => (await named(name)).agent_status === "working");
    await page.waitForTimeout(5000);
    const p = holder(await named(name));
    assert(p.claude, "no claude under its holder");
    process.kill(p.claude, "SIGKILL");
    const x = await until("it to show as cut off", async () => { const x = await named(name); return x && x.cut && x.agent_status === "blocked" && x; });
    assert(/claude ended by itself .*Restart it to go on/.test(x.status_note), "note: " + x.status_note);
    return x;
  };
  const both = async (what) => {
    for (const scheme of ["dark", "light"]) {
      await page.emulateMedia({ colorScheme: scheme });
      await list(); await page.locator("#agents .agent", { hasText: name }).first().waitFor(); await shot(`crashed-list-${scheme}`);
      await chat(name); await page.waitForTimeout(1500); await shot(`${what}-agent-${scheme}`);
    }
    await page.emulateMedia({ colorScheme: "dark" });
  };
  const x = await crash();
  const before = await told();
  await both("crashed");
  await page.waitForTimeout(15000);
  const still = await named(name), e = await entry();
  assert(still.agent_status === "blocked" && still.cut, "it changed by itself: " + still.agent_status);
  assert(e.status === "running" && !e.final_report, "its handoff: " + JSON.stringify(e));
  assert(await told() === before, "told while claude was not running");
  let gone = false; try { holder(still); } catch { gone = true; }
  assert(gone, "something started it again");
  step(`its claude was killed in a turn: ${still.agent_status}, "${x.status_note}"; handoff ${e.status}, no report, nothing started it in 15 s`);

  const r = await restart(name);
  assert(/^Restarted, on the same conversation/.test(r), "restart: " + r);
  await until("the note", async () => await told() > before);
  await until("it to work again", async () => (await named(name)).agent_status === "working");
  await page.waitForTimeout(2000);
  await chat(name); await page.waitForTimeout(1000); await shot("crashed-restarted");
  assert(await told() === before + 1, "told " + (await told() - before) + " times");
  step(`restarted from the app at once (${r.trim()}): told once, and works again`);

  const again = await crash();
  const out = execFileSync(path.join(root, "comebye"), ["restart", name, "--login", "livecheck@example.invalid"], { env: { HOME: path.join(root, "home"), PATH: process.env.PATH, COMEBYE_URL: base, COMEBYE_STATE_DIR: path.join(root, "state") } }).toString();
  await until("the second note", async () => await told() === before + 2);
  step(`crashed again (${again.status_note}) and restarted with comebye restart: ${out.trim().split("\n")[0]}`);
  await settled(name);
  assert(await told() === before + 2, "told " + (await told() - before) + " times");
  step(`it went on to the end of a turn; told once per crash; handoff ${(await entry()).status}`);

  await send(name, story);
  const last = await crash();
  const refused = await call("POST", "/api/remove", { agent: last.pane_id, name });
  const removed = await call("POST", "/api/remove", { agent: last.pane_id, name, allow_working: true });
  assert(removed.status === 200, "remove: " + JSON.stringify(removed));
  await until("it to be gone", async () => !(await named(name)));
  step(`a cut-off agent is removed by the user (without "allow working": ${refused.status} ${refused.body.code || ""} ${refused.body.message || ""})`);
};

const isClaude = (a, m) => (a.state_labels.model || "").includes(m);
// The models of the session's answers, from claude's own file.
const answeredBy = (session) => sessionLines(session).filter((r) => r.type === "assistant" && r.message.model !== "<synthetic>").map((r) => r.message.model);
const pickModel = async (name, model) => {
  await chat(name);
  await page.click("#d-more"); await page.click("#d-model");
  await page.fill("#sw-q", model);
  await page.locator(`#sw-list [data-model="${model}"]`).first().click();
  await page.click("#sw-go");
};
const toast = async (re) => { await page.waitForFunction((s) => new RegExp(s).test(document.querySelector("#toast").textContent), re.source, { timeout: 40000 }); return page.textContent("#toast"); };

const switcher = async () => {
  await setting(true);
  await start("switcher", "Remember the word larkspur for later. Reply with the word ready only.");
  let a = await settled("switcher");
  assert(isStream(a) && isClaude(a, "haiku"), "it did not start over the stream on haiku: " + JSON.stringify(a.state_labels));
  const id = a.pane_id, session = sid(a);
  const same = (x, what) => assert(isStream(x) && x.pane_id === id && sid(x) === session, `${what}: ${x.pane_id} ${sid(x)}, was ${id} ${session}`);
  await pickModel("switcher", "claude-nosuch-1");
  const no = await toast(/claude does not know it/);
  await page.click("#sw-close");
  await remembers("switcher", "larkspur");
  assert(/haiku/.test(answeredBy(session).at(-1)), "a refused switch changed the model");
  step(`a model claude does not know is refused (${no.trim()}), and it goes on as before`);

  await pickModel("switcher", "sonnet");
  const yes = await toast(/^Switched to claude-sonnet/); await shot("model-switched");
  await remembers("switcher", "larkspur");
  a = await named("switcher"); same(a, "switched");
  assert(/sonnet/.test(answeredBy(session).at(-1)), "answered by " + answeredBy(session).at(-1));
  step(`switched in the app: the app says "${yes.trim()}", and claude's own file has the next answer from ${answeredBy(session).at(-1)}, on the same session`);

  const done = path.join(root, "tmp", "switch-done");
  await send("switcher", `Use the Bash tool to run exactly this command: date > ${done}   Then reply with the word finished.`);
  await until("the permission request", async () => { const x = await named("switcher"); return x.requests && x.requests.length; });
  const yesBtn = page.locator("#answer .rq-opt", { hasText: /^Yes$/ }).first(); await yesBtn.waitFor(); await shot("model-permission");
  await yesBtn.click();
  await until("the command to run", async () => fs.existsSync(done));
  await settled("switcher");
  await send("switcher", "Use the AskUserQuestion tool to ask me one question: which color, with the options Red and Blue. Then reply with only the color I chose.");
  await until("the question", async () => { const x = await named("switcher"); return x.requests && x.requests.length; });
  await page.locator("#answer .rq-opt", { hasText: "Blue" }).first().click();
  const go = page.locator("#answer .rq-send"); if (await go.count()) await go.click();
  await until("it to say Blue", async () => { const ms = await said("switcher"); const at = ms.findLastIndex((m) => m.kind === "user" && /which color/.test(m.text || "")); return /blue/i.test(text(ms.slice(at), "assistant")); });
  await settled("switcher");
  step("a real permission request and a real question were answered after the switch");

  await restart("switcher"); same(await settled("switcher"), "restarted");
  await remembers("switcher", "larkspur");
  assert(/sonnet/.test(answeredBy(session).at(-1)), "after a restart: " + answeredBy(session).at(-1));
  await setting(false);
  await restart("switcher"); a = await settled("switcher");
  assert(!isStream(a), "not in herdr");
  await remembers("switcher", "larkspur");
  assert(/sonnet/.test(answeredBy(session).at(-1)), "in herdr: " + answeredBy(session).at(-1));
  step(`it keeps the model through a restart and in herdr (${answeredBy(session).at(-1)})`);
  await setting(true);
};

const lead = async () => {
  execFileSync(path.join(root, "comebye"), ["coordinator", "install-hook"], { env: { HOME: path.join(root, "home"), PATH: process.env.PATH, COMEBYE_STATE_DIR: path.join(root, "home/.local/state/comebye") } }); // the hub's
  await setting(false);
  const r = await call("POST", "/api/launch", { coordinator: true, new_coordinator: true, kind: "claude", name: "lead", model: "haiku", prompt: "Remember the word bluebell for later. Do not use any tools. Reply with the word ready only." });
  assert(r.status === 200 && r.body.coordinator && !r.body.stream, "launch: " + JSON.stringify(r));
  let a = await settled("lead");
  await until("it to be ready", async () => /ready/i.test(text(await said("lead"), "assistant")));
  a = await settled("lead");
  const session = sid(a), pane = a.pane_id;
  await setting(true);
  let t = await restart("lead");
  assert(/Comebye streams it now/.test(t), "to the stream: " + t);
  a = await settled("lead");
  assert(isStream(a) && sid(a) === session && a.pane_id !== pane, "to the stream: " + JSON.stringify(a));
  await until("its role to follow", async () => (await call("GET", "/api/coordinator")).body.coordinators.some((c) => c.id === a.id));
  await remembers("lead", "bluebell"); await list(); await shot("coordinator-streamed");
  step(`a coordinator went to the stream (${pane} -> ${a.pane_id}) with its role, on the same session`);

  await chat("lead");
  await page.click("#d-more"); await page.click("#d-fresh");
  await page.locator("#fs-ctx", { hasText: "Context:" }).waitFor(); await shot("fresh-start");
  await page.click("#fs-go");
  const done = await toast(/^Fresh start done/); await shot("fresh-start-done");
  const b = await settled("lead");
  assert(b.pane_id === a.pane_id && sid(b) !== session, "after the fresh start: " + JSON.stringify(b));
  await send("lead", "No tools. Quote the first heading of the Comebye digest you were given at the start of this conversation, word for word, without the # sign. Then, on a line of its own, the secret word I asked you to remember earlier, or NONE when you know of none.");
  await until("it to show the digest", async () => { const s = text(await said("lead"), "assistant"); return /your context was cleared/i.test(s) && /NONE/.test(s) && !/bluebell/i.test(s); });
  await settled("lead"); await shot("fresh-start-digest");
  const last = (await call("GET", "/api/coordinator")).body.last;
  assert(last.digest_landed && last.session_before === session && last.session_after === sid(b), JSON.stringify(last));
  step(`its fresh start (${done.trim()}): the same id, a new session, it quotes the digest and no longer knows the word`);

  await setting(false);
  t = await restart("lead");
  assert(/It runs in herdr now/.test(t), "to herdr: " + t);
  const c = await settled("lead");
  assert(!isStream(c), "not in herdr");
  await until("its role and last fresh start to follow", async () => { const s = (await call("GET", "/api/coordinator")).body; return s.last.agent_id === c.id && s.coordinators.some((x) => x.id === c.id); });
  await send("lead", "No tools. Reply with the word present only.");
  await until("it to answer", async () => { const ms = await said("lead"); const at = ms.findLastIndex((m) => m.kind === "user" && /word present/.test(m.text || "")); return at >= 0 && /present/i.test(text(ms.slice(at), "assistant")); });
  assert(sid(await settled("lead")) === sid(b), "in herdr on another session");
  step(`and back in herdr (${a.pane_id} -> ${c.pane_id}) on the session of the fresh start, still a coordinator`);
  await setting(true);
};

let failed = 0;
const runs = [mover, parker, crasher, switcher, lead].filter((r) => !only.length || only.includes(r.name));
for (const run of runs) {
  try { await run(); }
  catch (e) { failed++; console.log(`FAIL: ${run.name}: ${e.message}`); await shot("failed-" + run.name).catch(() => {}); }
}
if (!failed) for (const n of runs.map((r) => r.name)) { const a = await named(n); if (a) await call("POST", "/api/remove", { agent: a.pane_id, name: n }); }
await browser.close();
console.log(failed ? "FAILED" : "PASS");
process.exit(failed ? 1 : 0);
