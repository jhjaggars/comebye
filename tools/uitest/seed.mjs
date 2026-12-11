// Puts the dev server's ledger into the states the fixtures need, through
// the app's own API: a coordinator, a session marked ready to remove, the
// plan planfix.mjs wrote its Page and its decision set, and a to-do from a member of its building plan (#151).
// Run by dev.sh after the server is up: node seed.mjs BASE
import { PLAN_LIVE } from "./planfix.mjs";
const base = process.argv[2];
async function call(method, path, body) {
  const r = await fetch(base + path, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
  if (!r.ok) throw new Error(`${method} ${path}: ${r.status} ${await r.text()}`);
  return r.json().catch(() => ({}));
}
const { agents } = await call("GET", "/api/agents");
const id = (name) => {
  const a = agents.find((x) => x.name === name);
  if (!a) throw new Error("fixture agent missing: " + name);
  return a.id;
};
await call("POST", "/api/roles", { agent_id: id("lab"), role: "coordinator" });
await call("POST", "/api/marks", { agent_id: id("old-worker"), reason: "merged; safe to remove", by: "lab" });
// The plan's Page (published by its planner, fix-detail-menu) and its open decision set.
const page = (v) => `<!doctype html><html><head><meta charset="utf-8"><title>Plan focus</title></head><body style="font:16px system-ui;margin:24px;max-width:46em">
<h1>Plan focus</h1><p>Version ${v}. A Plan tab beside the planner's chat: the Page, the open set and the slices.</p>
<h2>Slices</h2><ol><li>The plan's links</li><li>Set revisions</li><li>The Plan tab</li></ol></body></html>`;
await call("POST", "/api/pages", { key: "plan-focus", title: "Plan focus", body: page(1), plan: PLAN_LIVE });
await call("POST", "/api/todos", { no_wait: true, kind: "decision", question: "Plan focus: 2 decisions", set: { plan: PLAN_LIVE, decisions: [
  { id: "D1", title: "Where the focus lives", surface: "web", recommend: 1, options: [{ label: "A tab beside the chat", short: "tab" }, { label: "A screen of its own", short: "screen" }] },
  { id: "D2", title: "Who opens the issue", surface: "process", recommend: 1, options: [{ label: "The shepherd", short: "shepherd" }, { label: "The coordinator", short: "coordinator" }] } ] } });
// The building plan's member cache-metrics waits on the user.
await call("POST", "/api/todos", { no_wait: true, kind: "decision", question: "Which cache metrics should be exported?", context: "Hit rate and size, or latency histograms too?", waiting: id("cache-metrics") });
console.log("seeded: coordinator lab, mark old-worker, the plan's Page and set, a building plan member's to-do");
