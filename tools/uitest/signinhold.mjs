// A host whose Claude is not signed in, against the dev harness started with `dev.sh start --signed-out`
// (never the real hub): handoffs to it are held and file ONE To do; a worker that opens on Claude's login screen is
// blocked, not finished, and its brief waits; signing in releases the held handoffs one at a time and delivers the brief.
//
//   node tools/uitest/signinhold.mjs            (reads the running dev server from tools/uitest/.dev-run)
//
// 1. Four handoffs to peerbox: each answers "held", no pane is started on peerbox, one To do "Sign in to Claude on
//    peerbox". A retry pass starts nothing either.
// 2. Claude's login screen is armed in peerbox's fake herdr ($d/claude-login: what a worker shows if the check is wrong
//    or the sign-in lapsed), then Claude is signed in through the app's sign-in API (GOOD-CODE, the fake claude's).
// 3. Exactly one held handoff starts. Its pane shows the login screen: the agent is "blocked" with the setup note, its
//    ledger entry is running (not finished), its brief is in the prompt queue and not on the screen, and the other
//    three stay held while that pane shows the login screen.
// 4. The pane is signed in (fake.set_screen): the brief is delivered, the rest start one per pass, the To do closes.
import fs from "node:fs";
import net from "node:net";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const d = fs.readFileSync(path.join(here, ".dev-run"), "utf8").trim();
const base = fs.readFileSync(path.join(d, "url"), "utf8").trim();
if (!fs.existsSync(path.join(d, "signedout-on"))) { console.error("signinhold: start the dev server with `dev.sh start --signed-out`"); process.exit(2); }
const repo = path.join(d, "so-code", "proj");
const loginScreen = fs.readFileSync(path.join(here, "../../internal/dialog/testdata/claude_setup_login.txt"), "utf8");
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
let failed = 0;
const check = (ok, what) => { console.log(`${ok ? "PASS" : "FAIL"}  ${what}`); if (!ok) failed++; };
const api = async (method, p, body) => {
  const r = await fetch(base + p, { method, headers: body ? { "Content-Type": "application/json" } : {}, body: body ? JSON.stringify(body) : undefined });
  const t = await r.text();
  let j = null; try { j = JSON.parse(t); } catch {}
  return { status: r.status, body: j, text: t };
};
// One JSON-RPC call to peerbox's fake herdr.
const herdr = (method, params) => new Promise((res, rej) => {
  const c = net.createConnection(path.join(d, "peer.sock"));
  let buf = "";
  c.on("data", (b) => { buf += b; if (buf.includes("\n")) { c.end(); res(JSON.parse(buf)); } });
  c.on("error", rej);
  c.write(JSON.stringify({ id: "1", method, params }) + "\n");
});
const peerAgents = async () => (await api("GET", "/api/agents")).body.agents.filter((a) => a.host === "peerbox");
const mine = async () => (await api("GET", "/api/ledger")).body.entries.filter((e) => e.host === "peerbox" && e.branch.startsWith("si-"));
const signinTodos = async () => (await api("GET", "/api/todos?state=open")).body.todos.filter((t) => /^Sign in to Claude on peerbox$/.test(t.question));
async function until(what, fn, ms = 60000) {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) { check(false, what + " (timed out)"); return null; }
    await sleep(1000);
  }
}

const brief = (b) => `Write ${b}.txt with one line in it, then report.\nThis is the signinhold check's brief for ${b}.`;
const before = (await peerAgents()).length;

// ---- 1. held ----
const branches = ["si-a", "si-b", "si-c", "si-d"];
for (const b of branches) {
  const r = await api("POST", "/api/handoffs", { host: "peerbox", repo, branch: b, kind: "claude", model: "sonnet", brief: brief(b) });
  const e = r.body && r.body.entry;
  check(r.status === 200 && r.body.queued && r.body.held === "not_ready" && e && e.status === "waiting" && e.wait_kind === "not_ready",
    `handoff ${b} is held: ${r.status} ${e ? e.status + "/" + e.wait_kind + ": " + e.wait_note : r.text}`);
}
check((await peerAgents()).length === before, `no pane started on peerbox (${(await peerAgents()).length - before} new)`);
let todos = await signinTodos();
check(todos.length === 1 && todos[0].kind === "action", `one To do "Sign in to Claude on peerbox" (found ${todos.length})`);
if (todos[0]) console.log("      its steps: " + todos[0].context.split("\n").filter((l) => /^\d\./.test(l)).join(" | "));
await sleep(25000); // a retry pass (every 20 s) asks peerbox again
check((await mine()).every((e) => e.status === "waiting") && (await peerAgents()).length === before, "after a retry pass, still held and nothing started");
check((await signinTodos()).length === 1, "still one To do");

// ---- 2. the login screen is armed, then Claude is signed in through the app's API ----
fs.writeFileSync(path.join(d, "claude-login"), loginScreen);
const st = await api("POST", "/api/hosts/peerbox/signin", { agent: "claude" });
check(st.status === 200 || st.status === 201, `sign-in started: ${st.status} ${st.body && st.body.state}`);
const sid = st.body && st.body.id;
await until("the sign-in waits for its code", async () => (await api("GET", `/api/hosts/peerbox/signin/${sid}`)).body.state === "waiting_code");
const sc = await api("POST", `/api/hosts/peerbox/signin/${sid}/code`, { code: "GOOD-CODE" });
check(sc.status === 200, `code sent: ${sc.status}`);
await until("signed in", async () => (await api("GET", `/api/hosts/peerbox/signin/${sid}`)).body.state === "signed_in");

// ---- 3. one starts, on a login screen: blocked, not finished, brief kept ----
const first = await until("one held handoff starts", async () => (await mine()).find((e) => e.status === "running"), 45000);
if (first) {
  const a = await until("its pane reads as blocked on the login screen", async () => (await peerAgents()).find((x) => x.id === first.agent_id && x.agent_status === "blocked" && x.setup === "sign_in"), 30000);
  if (a) check(/not signed in: Claude shows its login method screen/.test(a.status_note || ""), `card note: "${a.status_note}"`);
  const q = await until("its brief waits in the prompt queue", async () => (await api("GET", "/api/queue")).body.queue.find((x) => x.agent_id === first.agent_id && x.state === "pending"), 30000);
  const screen = (await herdr("pane.read", { pane_id: first.pane_id, source: "visible" })).result.read.text;
  check(!screen.includes("signinhold check's brief"), "the brief was not typed into the login screen");
  await sleep(25000);
  const now = await mine();
  check(now.find((e) => e.id === first.id).status === "running", `its entry is ${now.find((e) => e.id === first.id).status}, not finished`);
  check(now.filter((e) => e.status === "running").length === 1, `the others stay held while a pane on peerbox shows a login screen (${now.filter((e) => e.status === "running").length} running)`);

  // ---- 4. the pane is signed in: the brief goes, the rest start, the To do closes ----
  fs.rmSync(path.join(d, "claude-login"), { force: true });
  await herdr("fake.set_screen", { target: first.pane_id, text: first.agent_name + " ready" });
  await until("the queued brief is delivered", async () => {
    const t = (await herdr("pane.read", { pane_id: first.pane_id, source: "visible" })).result.read.text;
    return t.includes("signinhold check's brief") && t.includes("Queued by the hub");
  }, 60000);
  check(true, "the brief arrived once the pane was signed in" + (q ? ` (queue item ${q.id})` : ""));
  await until("all four started", async () => (await mine()).every((e) => e.status !== "waiting"), 120000);
  await until("the To do closed", async () => (await signinTodos()).length === 0, 30000);
  const done = await mine();
  check(done.every((e) => e.status !== "waiting" && e.status !== "failed"), "all four started: " + done.map((e) => `${e.branch}=${e.status}`).join(", "));
  check((await signinTodos()).length === 0, "the To do is closed");
}
console.log(failed ? `${failed} check(s) failed` : "all checks passed");
process.exit(failed ? 1 : 0);
