// Plan fixtures (#151): writes into a hub's ledger file, before that hub starts, two plans with planners:
//   PLAN_LIVE  "Plan focus": its planner is the fixture worker fix-detail-menu (pane fx3:p1), so the Plan tab shows
//              beside that agent's chat;
//   PLAN_GONE  "Old cache plan": its planner's agent is gone (fx97:p9), so #/plan/<id> opens the plan full screen.
//   PLAN_BUILD "Cache layer": building (a size and members, no set), with a running shepherd on fx60:p1 and a member in
//              each state: landed, working (fx61:p1, with a note), stalled (fx62:p1, working with no note for hours),
//              asking (fx63:p1, idle; the test files a to-do from it), queued behind two others, and failed. Its panes
//              come from the fake herdr's -plan-agents.
//   PLAN_HELD  "Review fixes: the remaining slices": 28 slices, 23 landed, one idle while its shadow period runs (fx64:p1,
//              its note says until when), and four queued behind it. The compact plan card's case.
//   PLAN_OVER  "Rules rollout": one slice landed, two held for a shadow period whose time has passed: ready to start, and
//              the hub starts neither.
// The planner is a handoff (a ledger entry); a plan names it by its handoff id. The Page and the set come later, through
// the hub's API (seed.mjs for dev.sh, planfocus.mjs for the test): a Page published with plan=PLAN_LIVE, and a decision
// set naming the plan.
//
//   node planfix.mjs LEDGER_JSON HOST      (HOST: the hub's -host-name, the first part of an agent id)
import fs from "node:fs";
import { fileURLToPath } from "node:url";

export const PLAN_LIVE = "h5eed0000a01", PLAN_GONE = "h5eed0000a02";
export const PLANNER_LIVE = "h5eed0000b01", PLANNER_GONE = "h5eed0000b02";
export const PLANNER_PANE = "fx3:p1";
export const PLAN_BUILD = "h5eed0000a03", SHEPHERD = "h5eed0000c01", SHEPHERD_PANE = "fx60:p1";
// The building plan's members, by state: [handoff id, branch, pane or "" (no agent), status].
export const BUILD_MEMBERS = {
  landed: ["h5eed0000d01", "cache-config", "fx99:p1", "landed"],
  working: ["h5eed0000d02", "cache-store", "fx61:p1", "running"],
  stalled: ["h5eed0000d03", "cache-evict", "fx62:p1", "running"],
  asking: ["h5eed0000d04", "cache-metrics", "fx63:p1", "running"],
  queued: ["h5eed0000d05", "cache-docs", "", "waiting"],
  failed: ["h5eed0000d06", "cache-warmup", "", "failed"],
};
export const ASKING_PANE = "fx63:p1";
// A plan whose slices moved: PLAN_MOVED "Lifecycle ladder" finished its first slice; its other two were cancelled
// (failed, never started) and run again in PLAN_MOVED_TO "Lifecycle ladder on kv1", where both finished. The ledger
// was written as the hub left it before moves were read (PLAN_MOVED partial): the hub reads it as done.
export const PLAN_MOVED = "h5eed0000a04", PLAN_MOVED_TO = "h5eed0000a05";
export const MOVED_MEMBERS = { kept: "h5eed0000e01", moved: ["h5eed0000e02", "h5eed0000e03"], there: ["h5eed0000e04", "h5eed0000e05"] };
// The held plan: HELD_LANDED slices landed, HELD_STEP idle until its shadow period ends, HELD_QUEUED wait for it.
export const PLAN_HELD = "h5eed0000a06", HELD_STEP = "h5eed0000f00", HELD_LANDED = 23;
export const HELD_QUEUED = ["decider-switch", "decider-cleanup", "old-rules-out", "decider-docs"];
export const heldUntil = () => new Date(Date.now() + 4 * 86400e3).toLocaleDateString("en-US", { month: "short", day: "numeric" });
export const PLAN_OVER = "h5eed0000a07", OVER_LANDED = "h5eed0000f50", OVER_HELD = ["h5eed0000f51", "h5eed0000f52"];
const heldId = (i) => "h5eed0001f" + String(i).padStart(2, "0");
const BUILD_IDS = [HELD_STEP, OVER_LANDED, ...OVER_HELD, ...Array.from({ length: HELD_LANDED + HELD_QUEUED.length }, (_, i) => heldId(i)), SHEPHERD, "h5eed0000b03", ...Object.values(BUILD_MEMBERS).map((m) => m[0]), MOVED_MEMBERS.kept, ...MOVED_MEMBERS.moved, ...MOVED_MEMBERS.there];

export function addPlans(file, host) {
  let d = { version: 1, entries: [], marks: [] };
  try { d = JSON.parse(fs.readFileSync(file, "utf8")); } catch {}
  d.entries = (d.entries || []).filter((e) => e.id !== PLANNER_LIVE && e.id !== PLANNER_GONE && !BUILD_IDS.includes(e.id));
  d.plans = (d.plans || []).filter((p) => ![PLAN_LIVE, PLAN_GONE, PLAN_BUILD, PLAN_MOVED, PLAN_MOVED_TO, PLAN_HELD, PLAN_OVER].includes(p.id));
  const now = Date.now(), iso = (ms) => new Date(now - ms).toISOString();
  const entry = (id, branch, name, agent, status, ago) => ({ id, host, repo: "/home/u/code/comebye", repo_name: "comebye", branch, kind: "claude",
    purpose: "plan", agent_name: name, agent_id: `${host}/${agent}`, worktree: `/home/u/.worktrees/comebye/${branch.replace("/", "-")}`,
    brief: "fixture: write the plan", status, created_at: iso(ago) });
  d.entries.push(entry(PLANNER_LIVE, "fix-detail-menu", "fix-detail-menu", PLANNER_PANE, "running", 40 * 60e3));
  d.entries.push(entry(PLANNER_GONE, "plan/cache", "plan-cache", "fx97:p9", "finished", 26 * 3600e3));
  d.plans.push({ id: PLAN_LIVE, title: "Plan focus", size: 0, by: "lab", created_at: iso(45 * 60e3), planner: PLANNER_LIVE,
    issue: "https://github.com/example/repo/issues/151" });
  d.plans.push({ id: PLAN_GONE, title: "Old cache plan", size: 0, by: "lab", created_at: iso(27 * 3600e3), planner: PLANNER_GONE });
  addBuilding(d, host, iso);
  addMoved(d, host, iso);
  addHeld(d, host, iso);
  fs.writeFileSync(file, JSON.stringify(d));
}

// The building plan is in a repository of its own: its running members would otherwise fill the hub's per-repository
// worker cap, and the shepherd that PLAN_LIVE's submitted set starts would queue instead of failing.
function addBuilding(d, host, iso) {
  const entry = (id, branch, pane, status, ago, more = {}) => ({ id, host, repo: "/home/u/code/cachesvc", repo_name: "cachesvc", branch, kind: "claude",
    agent_name: branch, ...(pane ? { agent_id: `${host}/${pane}` } : {}), worktree: `/home/u/.worktrees/cachesvc/${branch.replace("/", "-")}`,
    brief: "fixture: " + branch, status, created_at: iso(ago), ...more });
  const M = BUILD_MEMBERS;
  // The planner wrote the plan and reported; its pane is gone.
  d.entries.push(entry("h5eed0000b03", "plan/cache-layer", "fx96:p9", "finished", 5 * 3600e3, { purpose: "plan", finished_at: iso(4 * 3600e3), final_report: "## Summary\nThe cache plan: six slices." }));
  d.entries.push(entry(SHEPHERD, "shepherd/" + PLAN_BUILD, SHEPHERD_PANE, "running", 3.5 * 3600e3, { loop: "shepherd of plan " + PLAN_BUILD, loop_every_minutes: 120, agent_name: "plan-shepherd",
    progress: { text: "cache-config landed on green CI; cache-store and cache-evict are working, cache-docs waits for them", at: iso(18 * 60e3) } }));
  const mem = (k, ago, more) => d.entries.push(entry(M[k][0], M[k][1], M[k][2], M[k][3], ago, { plan_id: PLAN_BUILD, ...more }));
  mem("landed", 3.4 * 3600e3, { finished_at: iso(2.5 * 3600e3), final_report: "## Summary\nThe cache config: one file, read at start.", report_seq: 1, report_source: "explicit", report_at: iso(2.5 * 3600e3),
    land_check: { at: iso(2 * 3600e3), ok: true, state: "landed", base: "main", landed: ["4f1c2a9b0d3e"], ci: { state: "success", runs: 1 } } });
  mem("working", 2 * 3600e3, { progress: { text: "running go test -race ./...", at: iso(6 * 60e3) } });
  mem("stalled", 3.3 * 3600e3, {});
  mem("asking", 3.2 * 3600e3, { progress: { text: "asked which metrics to export", at: iso(25 * 60e3) } });
  mem("queued", 3.1 * 3600e3, { after: [M.working[0], M.stalled[0]] });
  mem("failed", 3 * 3600e3, { error: "the worktree could not be made: branch cache-warmup already exists" });
  d.plans.push({ id: PLAN_BUILD, title: "Cache layer", size: 6, by: "lab", created_at: iso(5.2 * 3600e3), planner: "h5eed0000b03",
    shepherd: SHEPHERD, issue: "https://github.com/example/repo/issues/160" });
}

// The moved plan's members are in a repository of their own too (laddersvc), none of them running.
function addMoved(d, host, iso) {
  const M = MOVED_MEMBERS;
  const entry = (id, h, plan, branch, status, ago, more = {}) => d.entries.push({ id, host: h, repo: "/home/u/code/laddersvc", repo_name: "laddersvc", branch, kind: "claude",
    agent_name: branch.replace(/^.*\//, ""), worktree: `/home/u/.worktrees/laddersvc/${branch.replace("/", "-")}`, brief: "fixture: " + branch,
    status, created_at: iso(ago), plan_id: plan, ...more });
  const done = (ago) => ({ finished_at: iso(ago), final_report: "## Summary\nDone.", report_seq: 1, report_source: "explicit", report_at: iso(ago) });
  // Ready to remove, not removed: a done plan with every member gone (or moved) leaves the card list.
  entry(M.kept, host, PLAN_MOVED, "feat/hold-set", "ready_to_remove", 5 * 3600e3, done(4.5 * 3600e3));
  entry(M.moved[0], host, PLAN_MOVED, "feat/unmark-keeps", "failed", 5 * 3600e3, { error: "cancelled: running it on kv1", after: [M.kept] });
  entry(M.moved[1], host, PLAN_MOVED, "feat/lifecycle-ladder", "failed", 5 * 3600e3, { error: "cancelled: running it on kv1", after: [M.moved[0]] });
  entry(M.there[0], "kv1", PLAN_MOVED_TO, "feat/unmark-keeps", "removed", 4 * 3600e3, done(3 * 3600e3));
  entry(M.there[1], "kv1", PLAN_MOVED_TO, "feat/lifecycle-ladder", "removed", 4 * 3600e3, { ...done(2 * 3600e3), after: [M.there[0]] });
  d.plans.push({ id: PLAN_MOVED, title: "Lifecycle ladder", size: 3, by: "lab", created_at: iso(5.5 * 3600e3), outcome: "partial", settled_at: iso(4.2 * 3600e3), notified: true });
  d.plans.push({ id: PLAN_MOVED_TO, title: "Lifecycle ladder on kv1", size: 2, by: "lab", created_at: iso(4.1 * 3600e3), outcome: "done", settled_at: iso(2 * 3600e3), notified: true });
}

// The held plan's members are in a repository of their own too (fixsvc); only HELD_STEP has an agent.
// Its queued slices carry no hold: the card quotes the note (planfocus.mjs holds them through the API). PLAN_OVER's do.
function addHeld(d, host, iso) {
  const entry = (id, branch, status, ago, more = {}) => d.entries.push({ id, host, repo: "/home/u/code/fixsvc", repo_name: "fixsvc", branch, kind: "claude",
    agent_name: branch.replace(/^.*\//, ""), worktree: `/home/u/.worktrees/fixsvc/${branch.replace("/", "-")}`, brief: "fixture: " + branch,
    status, created_at: iso(ago), plan_id: PLAN_HELD, ...more });
  const H = 3600e3;
  for (let i = 0; i < HELD_LANDED; i++) {
    const at = (90 - 2 * i) * H;
    entry(heldId(i), `fix/review-${String(i + 1).padStart(2, "0")}`, "landed", at + 3 * H, { finished_at: iso(at), final_report: "## Summary\nFixed.", report_seq: 1, report_source: "explicit", report_at: iso(at),
      land_check: { at: iso(at - H / 2), ok: true, state: "landed", base: "main", landed: ["4f1c2a9b0d3e"], ci: { state: "success", runs: 1 } } });
  }
  entry(HELD_STEP, "refactor/decider-shadow", "running", 80 * H, { agent_id: `${host}/fx64:p1`, progress: { text: `shadow period until ${heldUntil()}: old and new decider run side by side`, at: iso(5 * H) } });
  HELD_QUEUED.forEach((b, i) => entry(heldId(HELD_LANDED + i), "refactor/" + b, "waiting", 79 * H, { after: [i ? heldId(HELD_LANDED + i - 1) : HELD_STEP] }));
  d.plans.push({ id: PLAN_HELD, title: "Review fixes: the remaining slices", size: HELD_LANDED + 1 + HELD_QUEUED.length, by: "lab", created_at: iso(94 * H),
    issue: "https://github.com/example/repo/issues/170" });
  const over = (id, branch, status, more) => entry(id, branch, status, 60 * H, { plan_id: PLAN_OVER, repo: "/home/u/code/rulesvc", repo_name: "rulesvc", ...more });
  over(OVER_LANDED, "feat/rules-shadow", "landed", { finished_at: iso(50 * H), final_report: "## Summary\nBoth rule sets run.", report_seq: 1, report_source: "explicit", report_at: iso(50 * H),
    land_check: { at: iso(49 * H), ok: true, state: "landed", base: "main", landed: ["4f1c2a9b0d3e"], ci: { state: "success", runs: 1 } } });
  OVER_HELD.forEach((id, i) => over(id, ["feat/rules-switch", "feat/rules-docs"][i], "waiting", { after: [OVER_LANDED], hold: { reason: "the shadow period", until: iso(2 * H), by: "lab", at: iso(50 * H) } }));
  d.plans.push({ id: PLAN_OVER, title: "Rules rollout", size: 3, by: "lab", created_at: iso(61 * H) });
}

if (process.argv[1] && fileURLToPath(import.meta.url) === fs.realpathSync(process.argv[1])) {
  const [file, host] = process.argv.slice(2);
  if (!file || !host) { console.error("usage: planfix.mjs LEDGER_JSON HOST"); process.exit(2); }
  addPlans(file, host);
  console.log(`plan fixtures: ${PLAN_LIVE} (planner on ${PLANNER_PANE}), ${PLAN_GONE} (planner gone) in ${file}`);
}
