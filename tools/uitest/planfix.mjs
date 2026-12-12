// Plan fixtures (#151): writes into a hub's ledger file, before that hub starts, two plans with planners:
//   PLAN_LIVE  "Plan focus": its planner is the fixture worker fix-detail-menu (pane fx3:p1), so the Plan tab shows
//              beside that agent's chat;
//   PLAN_GONE  "Old cache plan": its planner's agent is gone (fx97:p9), so #/plan/<id> opens the plan full screen.
//   PLAN_BUILD "Cache layer": building (a size and members, no set), with a running shepherd on fx60:p1 and a member in
//              each state: landed, working (fx61:p1, with a note), stalled (fx62:p1, working with no note for hours),
//              asking (fx63:p1, idle; the test files a to-do from it), queued behind two others, and failed. Its panes
//              come from the fake herdr's -plan-agents.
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
const BUILD_IDS = [SHEPHERD, "h5eed0000b03", ...Object.values(BUILD_MEMBERS).map((m) => m[0])];

export function addPlans(file, host) {
  let d = { version: 1, entries: [], marks: [] };
  try { d = JSON.parse(fs.readFileSync(file, "utf8")); } catch {}
  d.entries = (d.entries || []).filter((e) => e.id !== PLANNER_LIVE && e.id !== PLANNER_GONE && !BUILD_IDS.includes(e.id));
  d.plans = (d.plans || []).filter((p) => p.id !== PLAN_LIVE && p.id !== PLAN_GONE && p.id !== PLAN_BUILD);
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

if (process.argv[1] && fileURLToPath(import.meta.url) === fs.realpathSync(process.argv[1])) {
  const [file, host] = process.argv.slice(2);
  if (!file || !host) { console.error("usage: planfix.mjs LEDGER_JSON HOST"); process.exit(2); }
  addPlans(file, host);
  console.log(`plan fixtures: ${PLAN_LIVE} (planner on ${PLANNER_PANE}), ${PLAN_GONE} (planner gone) in ${file}`);
}
