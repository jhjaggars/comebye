// Comebye, Summaries on Status: the hub's activity summaries (GET /api/summaries) as a line on an agent's card and as
// the "Last hour" section. One of the app's plain scripts, loaded in web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: afterInflight agentId api esc escAttr fmtAgo state
//   list: bgRunning board ledger projectOf
//   status: renderStatus statusUi
"use strict";

/* ---------- Summaries on Status (docs/board.md "Hub summaries") ---------- */
//
// A summary is a hint: a small model's one-line reading of what an agent did lately. It is shown and nothing else. It
// sets no state, lane, count, to-do or push, and no other part of the app reads it.
// - Its text is model output made from agents' text: always escaped, never Markdown, HTML or a link.
// - It is kept in memory only, never on the device (the board beside it is; a summary says more about the work).
// - The flag (stuck, waiting) is words in the muted line. The agent's real state is the app's own (agent_status).
// - Nothing is drawn while summaries are off, on a host that is not the hub (404), or when the read fails.
const SUM_HOUR_MS = 3600 * 1000, SUM_OLD_MS = 30 * 60 * 1000;
const SUM_GAP_MS = 20000, SUM_NONE_MS = 5 * 60 * 1000; // as the board's; after a 404, which only a restart changes
const SUM_FLAG = { stuck: "looks stuck", waiting: "looks like it is waiting on you" };
const SUM_LANE = "last_hour"; // the section's key among the board's open lanes: folded at first
const sums = { data: null, by: new Map(), conf: null, at: 0, none: false, inflight: false }; // by: agent id -> its summaries, newest first

// loadSums reads them when they are due. renderStatus calls it on every draw of Status, as it does for the board.
async function loadSums() {
  if (ledger.on !== true || sums.inflight || Date.now() - sums.at < (sums.none ? SUM_NONE_MS : SUM_GAP_MS)) return;
  sums.inflight = true;
  let data = null, conf = null;
  sums.none = false;
  try {
    const d = await api("/api/summaries");
    if (d && Array.isArray(d.summaries) && d.status && d.status.on) {
      conf = (await api("/api/settings")).summaries || {};
      data = d;
    }
  } catch (e) { data = null; sums.none = e.status === 404; } finally {
    Object.assign(sums, { data, by: sumIndex(data), conf, inflight: false, at: Date.now() });
  }
  renderStatus();
}

function sumIndex(d) {
  const by = new Map();
  for (const s of d ? d.summaries : []) {
    if (!s || !s.agent || typeof s.doing !== "string" || Number.isNaN(Date.parse(s.at))) continue;
    if (!by.has(s.agent)) by.set(s.agent, []);
    by.get(s.agent).push(s);
  }
  for (const l of by.values()) l.sort((x, y) => Date.parse(y.at) - Date.parse(x.at));
  return by;
}

// sumsSoon reads them again where Status is on screen: the hub has new ones, or the setting changed here.
function sumsSoon() {
  if (sums.none) return;
  if (sums.inflight) { afterInflight(sums, () => { sums.at = 0; return loadSums(); }); return; }
  sums.at = 0;
  renderStatus();
}

// sumSameAgent: a live agent is the one a ledger entry is about, not a later one in the same pane (herdr reuses pane ids).
function sumSameAgent(a, e) { return !e.agent_name || !a.name || e.agent_name === a.name; }

// sumsOf: an agent's summaries, newest first; a is the live agent, if there is one. Those made before its handoff began
// are an earlier agent's in the same pane, and those of another session are from before it was cleared. Where either
// session is not known (an older hub's summary, an agent that reports none) the summary stays.
function sumsOf(id, a) {
  const e = ledger.byAgent.get(id), from = e ? Date.parse(e.created_at) : NaN, now = a && a.session;
  return (sums.by.get(id) || []).filter((s) => !(Date.parse(s.at) < from) && !(now && s.session && s.session !== now));
}

// sumLineHtml is one summary as a muted line: the tag, what it does, what it finished, the flag in words, the age.
function sumLineHtml(s, a) {
  const at = Date.parse(s.at);
  const old = !!a && a.agent_status === "working" && Date.now() - at > SUM_OLD_MS;
  const parts = ['<span class="sum-tag">hub summary</span>', `<bdi class="sum-t">${esc(s.doing)}</bdi>`,
    s.finished ? `finished: <bdi class="sum-f">${esc(s.finished)}</bdi>` : "",
    Object.hasOwn(SUM_FLAG, s.flag) ? `<span class="sum-flag">${SUM_FLAG[s.flag]}</span>` : "",
    `<span class="sum-a">${esc(fmtAgo(at))} ago</span>`].filter(Boolean);
  return `<div class="sum-line${old ? " old" : ""}" title="A model's reading of the agent's recent activity: a hint, not its state">${parts.join(" · ")}</div>`;
}

// sumCardHtml is the line on a board card, under the worker's own note: the newest summary of the agent the card names,
// while that agent is still the one in the pane.
function sumCardHtml(it) {
  if (!sums.data || !it.agent || (it.type !== "handoff" && it.type !== "dialog")) return "";
  const a = state.agents.find((x) => agentId(x) === it.agent), e = ledger.byAgent.get(it.agent);
  if (!a || !e || e.id !== it.id || !sumSameAgent(a, e)) return "";
  const s = sumsOf(it.agent, a)[0];
  return s ? sumLineHtml(s, a) : "";
}

// sumGroup is the agent's real state as the app knows it, never the summary's flag.
const SUM_GROUPS = ["Needs input", "Running", "Stopped", "State not known", "Closed"];
function sumGroup(a) {
  if (!a) return "Closed";
  if (a.agent_status === "blocked") return "Needs input";
  if (a.agent_status === "working" || bgRunning(a)) return "Running";
  return a.agent_status === "idle" || a.agent_status === "done" ? "Stopped" : "State not known";
}

// sumNotes: what is missing from the section, and why.
function sumNotes() {
  const c = sums.conf, st = sums.data.status, h = st.homelab || {}, out = [];
  const off = [c.work === "none" || c.work === "haiku" ? "work" : "", c.personal === "none" ? "personal" : ""].filter(Boolean); // work never goes to Haiku
  if (off.length) out.push("not summarised: " + off.join(", "));
  if (st.state === "capped") out.push("Today's token cap is reached: no new summaries until midnight.");
  const lab = [c.personal === "homelab" ? "personal" : "", c.work === "homelab" ? "work" : ""].filter(Boolean);
  if (lab.length && !h.configured) out.push(`No homelab model is set up on the hub: ${lab.join(" and ")} agents are not summarised.`);
  else if (lab.length && h.down) {
    out.push("The homelab model is not answering: " + [c.personal === "homelab" ? "Haiku stands in for personal agents" : "", c.work === "homelab" ? "work agents wait" : ""].filter(Boolean).join(", ") + ".");
  }
  return out;
}

function sumRowHtml(id, list, a) {
  const e = ledger.byAgent.get(id) || ledger.entries.filter((x) => x && x.agent_id === id).pop();
  const name = (a && (a.name || a.terminal_title_stripped || a.display_agent || a.agent)) || (e && e.agent_name) || id;
  const project = (a ? projectOf(a) : e && e.repo_name) || "";
  // What it finished earlier in the hour, each once, and not what the newest line already says.
  const key = (t) => t.trim().toLowerCase(), seen = new Set([key(list[0].finished || "")]);
  const before = list.slice(1).filter((s) => s.finished && !seen.has(key(s.finished)) && seen.add(key(s.finished)));
  const did = "sum:" + id, open = statusUi.open.has(did);
  const more = before.length ? `<details class="st-row sum-more" data-id="${escAttr(did)}"${open ? " open" : ""}><summary>Finished earlier · ${before.length}</summary>${open
    ? before.map((s) => `<div class="sum-line"><bdi class="sum-f">${esc(s.finished)}</bdi> · <span class="sum-a">${esc(fmtAgo(Date.parse(s.at)))} ago</span></div>`).join("") : ""}</details>` : "";
  const nm = a ? `<button type="button" class="st-link sum-open" data-agent="${escAttr(id)}" aria-label="Open ${escAttr(name)}">${esc(name)}</button>` : `<b class="bd-n">${esc(name)}</b>`;
  return `<li data-key="sum:${escAttr(id)}"><div class="bd-line">${nm}${project ? `<span class="sum-p">${esc(project)}</span>` : ""}</div>${sumLineHtml(list[0], a)}${more}</li>`;
}

// sumHourHtml is the "Last hour" section, after Needs you: every agent summarised in the last hour, with a card or not,
// by its real state. Folded at first, so the board below stays in reach; what is missing is said even when folded.
function sumHourHtml() {
  if (!sums.data) return "";
  const from = Date.now() - SUM_HOUR_MS, groups = new Map(SUM_GROUPS.map((g) => [g, []]));
  let n = 0;
  for (const id of sums.by.keys()) {
    const a = state.agents.find((x) => agentId(x) === id);
    const list = sumsOf(id, a).filter((s) => Date.parse(s.at) >= from);
    if (!list.length) continue;
    groups.get(sumGroup(a)).push(sumRowHtml(id, list, a));
    n++;
  }
  const shown = [...groups].filter(([, rows]) => rows.length);
  const notes = sumNotes().map((t) => `<p class="sum-note">${esc(t)}</p>`).join("");
  const body = n ? `<details class="bd-lane" data-lane="${SUM_LANE}"${board.open.has(SUM_LANE) ? " open" : ""}><summary><span class="bd-chip">${n}</span><span class="bd-name">Last hour</span><span class="bd-names">${
    esc(shown.map(([g, rows]) => `${rows.length} ${g.toLowerCase()}`).join(" · "))}</span></summary>${
    shown.map(([g, rows]) => `<div class="st-g bd-g">${esc(g)}</div><ul>${rows.join("")}</ul>`).join("")}</details>`
    : `<p class="sum-note"><b>Last hour</b> · ${sums.by.size ? "no agent was summarised in the last hour." : "no summaries yet."}</p>`;
  return `<section class="sum-hour" aria-label="Last hour">${body}${notes}</section>`;
}
