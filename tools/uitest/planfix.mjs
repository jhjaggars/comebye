// Plan fixtures (#151): writes into a hub's ledger file, before that hub starts, two plans with planners:
//   PLAN_LIVE  "Plan focus": its planner is the fixture worker fix-detail-menu (pane w3:p1), so the Plan tab shows
//              beside that agent's chat;
//   PLAN_GONE  "Old cache plan": its planner's agent is gone (w97:p9), so #/plan/<id> opens the plan full screen.
// The planner is a handoff (a ledger entry); a plan names it by its handoff id. The Page and the set come later, through
// the hub's API (seed.mjs for dev.sh, planfocus.mjs for the test): a Page published with plan=PLAN_LIVE, and a decision
// set naming the plan.
//
//   node planfix.mjs LEDGER_JSON HOST      (HOST: the hub's -host-name, the first part of an agent id)
import fs from "node:fs";
import { fileURLToPath } from "node:url";

export const PLAN_LIVE = "h5eed0000a01", PLAN_GONE = "h5eed0000a02";
export const PLANNER_LIVE = "h5eed0000b01", PLANNER_GONE = "h5eed0000b02";
export const PLANNER_PANE = "w3:p1";

export function addPlans(file, host) {
  let d = { version: 1, entries: [], marks: [] };
  try { d = JSON.parse(fs.readFileSync(file, "utf8")); } catch {}
  d.entries = (d.entries || []).filter((e) => e.id !== PLANNER_LIVE && e.id !== PLANNER_GONE);
  d.plans = (d.plans || []).filter((p) => p.id !== PLAN_LIVE && p.id !== PLAN_GONE);
  const now = Date.now(), iso = (ms) => new Date(now - ms).toISOString();
  const entry = (id, branch, name, agent, status, ago) => ({ id, host, repo: "/home/u/code/comebye", repo_name: "comebye", branch, kind: "claude",
    purpose: "plan", agent_name: name, agent_id: `${host}/${agent}`, worktree: `/home/u/.worktrees/comebye/${branch.replace("/", "-")}`,
    brief: "fixture: write the plan", status, created_at: iso(ago) });
  d.entries.push(entry(PLANNER_LIVE, "fix-detail-menu", "fix-detail-menu", PLANNER_PANE, "running", 40 * 60e3));
  d.entries.push(entry(PLANNER_GONE, "plan/cache", "plan-cache", "w97:p9", "finished", 26 * 3600e3));
  d.plans.push({ id: PLAN_LIVE, title: "Plan focus", size: 0, by: "laharl", created_at: iso(45 * 60e3), planner: PLANNER_LIVE,
    issue: "https://github.com/example/repo/issues/151" });
  d.plans.push({ id: PLAN_GONE, title: "Old cache plan", size: 0, by: "laharl", created_at: iso(27 * 3600e3), planner: PLANNER_GONE });
  fs.writeFileSync(file, JSON.stringify(d));
}

if (process.argv[1] && fileURLToPath(import.meta.url) === fs.realpathSync(process.argv[1])) {
  const [file, host] = process.argv.slice(2);
  if (!file || !host) { console.error("usage: planfix.mjs LEDGER_JSON HOST"); process.exit(2); }
  addPlans(file, host);
  console.log(`plan fixtures: ${PLAN_LIVE} (planner on ${PLANNER_PANE}), ${PLAN_GONE} (planner gone) in ${file}`);
}
