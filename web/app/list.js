// Comebye, the agent list: its rows, filters and groups, the host picker, the ledger's chips and the board. One of the
// app's plain scripts, loaded in web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ NAV_ICON Overlay UNAUTHORIZED_MSG activeMs afterInflight agentId agentsSrc api cacheCut cacheItem cacheMark
//         closePop copyBtnHtml cutOff esc escAttr fmtAgo fmtTime frozenAt isSheet ledgerSrc listedHosts lsGet lsSet
//         multiListed newerReplyHtml noteOf openPage patchHTML placePop popClosed popItems popOpened renderFleetMenu
//         renderMarkdown renderNav repoLabel reportAgeHtml sinceMs srcFail srcOk srcStale srcWaitHtml state subLine
//         takenChipHtml takenOver todosSrc vtOpenAgent whyBlocked
//   chat: openDetail openRowMenu renderDetailMenu renderDetailNote
//   todo: TODO_KIND loadTodos openPlan planFocusChanged planPhase plansOfAgent renderPlans renderTodos todoRepSig todos
//   removals: ARCHIVED_HASH arch archSrc bindParkedRows boardPark closedEntries loadArchived openParkAll parkBannerHTML
//             parked parkedSectionHTML parkedShown renderArchived
//   pages: pageHash
//   status: closeStatusScreen renderStatus statusUi testingHtml
//   summaries: sumCardHtml sumHourHtml
//   usage: loadUsageChips usageChipHtml
//   peers: fmtWhen peersHostsChanged
//   provisioning: wakeAction wakeChip wakeOf wakeWhat
//   launch: launch renderLaunchForm
"use strict";

const STATUS_ORDER = { blocked: 0, working: 1, done: 2, idle: 3, unknown: 4 };

/* ---------- host filter (hub with more than one host) ---------- */

const HOST_FILTER_KEY = "herdr-host-filter";
// The selection is a list of host names; an empty list is "all hosts". It is stored as a JSON array; the old
// single string ("all", or one host's name) still reads, as no item or as one.
function normHostFilter(v) {
  if (Array.isArray(v)) return [...new Set(v.filter((x) => typeof x === "string" && x && x !== "all"))];
  if (typeof v === "string" && v && v !== "all") return [v];
  return [];
}
function loadHostFilter() {
  let raw = null;
  try { raw = localStorage.getItem(HOST_FILTER_KEY); } catch { return []; }
  if (raw && raw[0] === "[") { try { return normHostFilter(JSON.parse(raw)); } catch { return []; } }
  return normHostFilter(raw);
}
function setHostFilter(sel) {
  state.hostFilter = normHostFilter(sel);
  try { localStorage.setItem(HOST_FILTER_KEY, JSON.stringify(state.hostFilter)); } catch {}
  renderList();
  syncListHash();
}
// hostSel is the chosen hosts that are still configured; empty means every host (also on a single-host instance).
function hostSel() {
  if (state.hostFilter === null) state.hostFilter = loadHostFilter();
  state.hostFilter = normHostFilter(state.hostFilter);
  if (!multiListed()) return [];
  return state.hostFilter.filter((n) => state.hosts.some((h) => h.name === n));
}
const hostIn = (name) => { const s = hostSel(); return !s.length || s.includes(name); };
// A host filter never hides an agent that is waiting on you.
const agentShown = (a) => hostIn(a.host) || a.agent_status === "blocked";
// hostLabel: what the picker button says: "All hosts", "lab", "lab + mac", "3 hosts".
function hostLabel() {
  const s = hostSel();
  return !s.length ? "All hosts" : s.length <= 2 ? s.join(" + ") : s.length + " hosts";
}

/* ---------- status tabs and the filter box (left nav, slice 3) ---------- */

const LIST_TAB_KEY = "herdr-list-tab", LIST_Q_KEY = "herdr-list-q", LIST_HASH = "#/list";
// A tab is a predicate over agent_status. A blocked agent is in All, Needs you and Working (it is waiting mid-job);
// Done is every agent that has stopped without waiting on you (done or idle). An unknown one shows only in All.
const LIST_TABS = [
  { key: "all", label: "All", has: () => true },
  { key: "needs", label: "Needs you", has: (a) => a.agent_status === "blocked" },
  { key: "working", label: "Working", has: (a) => a.agent_status === "working" || a.agent_status === "blocked" },
  { key: "done", label: "Done", has: (a) => a.agent_status === "done" || a.agent_status === "idle" },
];
const normTab = (t) => (LIST_TABS.some((x) => x.key === t) ? t : "all");
function listTab() {
  if (state.listTab === null) state.listTab = normTab(lsGet(LIST_TAB_KEY));
  return state.listTab;
}
function listQ() {
  if (state.listQ === null) state.listQ = (lsGet(LIST_Q_KEY) || "").slice(0, 200);
  return state.listQ;
}
// wordsMatch: every word of the box is a part of one of the fields (case does not matter). The running list and
// Recently closed both filter with it, each giving the fields it has.
function wordsMatch(fields, q) {
  const words = q.toLowerCase().split(/\s+/).filter(Boolean);
  if (!words.length) return true;
  const hay = fields.filter(Boolean).join("\n").toLowerCase();
  return words.every((w) => hay.includes(w));
}
// textMatch: the box against a running agent's name, kind, repo or branch.
function textMatch(a, q) {
  const r = repoLabel(a);
  return wordsMatch([a.name, a.terminal_title_stripped, a.display_agent, a.agent, a.pane_id, r.repo, r.branch, a.worktree && a.worktree.branch], q);
}
const filtersOn = () => listTab() !== "all" || !!listQ().trim() || hostSel().length > 0;

function setListTab(t) {
  state.listTab = normTab(t);
  lsSet(LIST_TAB_KEY, state.listTab);
  renderList();
  syncListHash();
}
function setListQ(q) {
  state.listQ = String(q).slice(0, 200);
  lsSet(LIST_Q_KEY, state.listQ);
  renderList();
  syncListHash();
}
// clearFilters resets the status tab, the box and the host selection.
function clearFilters() {
  state.listTab = "all"; state.listQ = "";
  lsSet(LIST_TAB_KEY, "all"); lsSet(LIST_Q_KEY, "");
  state.hostFilter = [];
  try { localStorage.setItem(HOST_FILTER_KEY, "[]"); } catch {}
  renderList();
  syncListHash();
}

/* ---------- group by (left nav, slice 4) ---------- */

// Each mode turns the sorted agents into [name, list] groups; a mode that does not apply (Host on one host) is not offered and the
// list falls back to Project. To add a mode, add an entry here (and its `groups`); the menu, the URL and the saved choice follow.
const LIST_GROUP_KEY = "herdr-list-group";
const GROUP_STATUS = [["Needs you", (a) => a.agent_status === "blocked"], ["Working", (a) => a.agent_status === "working"],
  ["Done", (a) => a.agent_status === "done" || a.agent_status === "idle"]];
const GROUP_MODES = [
  { key: "project", label: "Project", pins: true, groups: (list) => projectGroups(list) },
  { key: "host", label: "Host", pins: true, show: () => multiListed(), groups: (list) => hostGroups(list) },
  // Coordinator heads its own group, so the Coordinators section is not pinned above; a waiting agent is still pinned on a desktop.
  { key: "coordinator", label: "Coordinator", pins: true, pinCoords: false, show: () => hasCoordinatorView(), groups: (list) => coordinatorGroups(list) },
  { key: "status", label: "Status", pins: false, groups: (list) => statusGroups(list) },
];
const normGroup = (g) => (GROUP_MODES.some((x) => x.key === g) ? g : "project");
// listGroup is the saved choice; groupMode is the one in effect (a saved Host on a single host shows as Project, and comes back with the hosts).
function listGroup() {
  if (state.listGroup === null) state.listGroup = normGroup(lsGet(LIST_GROUP_KEY));
  return state.listGroup;
}
function groupMode() {
  const m = GROUP_MODES.find((x) => x.key === listGroup());
  return m && (!m.show || m.show()) ? m : GROUP_MODES[0];
}
function setListGroup(g) {
  state.listGroup = normGroup(g);
  lsSet(LIST_GROUP_KEY, state.listGroup);
  renderList();
  syncListHash();
}
// Collapse state is per mode: a Project group and a Host group of the same name are two keys. Project keeps the plain name it always had.
const CLOSED_GROUP = "\u001fclosed\u001f"; // groupKey("closed", …): Recently closed's own project groups
const groupKey = (mode, name) => (mode === "project" ? name : "\u001f" + mode + "\u001f" + name);
function urgentFirst(groups) {
  const rank = (list) => Math.min(...list.map(statusRank));
  const recent = (list) => Math.max(...list.map(activeMs));
  return groups.sort(([na, la], [nb, lb]) => rank(la) - rank(lb) || recent(lb) - recent(la) || na.localeCompare(nb));
}
function hostGroups(agents) {
  const groups = new Map();
  for (const a of agents) {
    const h = a.host || state.localHost || "This host";
    if (!groups.has(h)) groups.set(h, []);
    groups.get(h).push(a);
  }
  return urgentFirst([...groups.entries()]);
}
// Coordinator mode is offered when there is more than one coordinator, or any agent has an owner (the hub says so in `owner`).
// With one coordinator and nobody owned there is nothing to tell apart, as Host is not offered on one host.
const coordAgents = () => state.agents.filter((a) => isCoordinator(a));
const hasCoordinatorView = () => coordAgents().length > 1 || state.agents.some((a) => a.owner);
// coordinatorGroups: a group per coordinator (named for it, its row first, then the agents it started), then "Unowned" for the rest
// (no owner, or an owner that is not a coordinator any more). Two coordinators of one name are told apart by their host.
function coordinatorGroups(agents) {
  const coords = coordAgents();
  const label = new Map(coords.map((c) => [agentId(c), coords.filter((x) => x.name === c.name).length > 1 && c.host ? `${c.name || c.pane_id} · ${c.host}` : c.name || c.pane_id]));
  const groups = new Map(), unowned = [];
  for (const a of agents) {
    const key = isCoordinator(a) ? agentId(a) : label.has(a.owner) ? a.owner : "";
    if (!key) { unowned.push(a); continue; }
    if (!groups.has(key)) groups.set(key, []);
    const l = groups.get(key);
    if (isCoordinator(a)) l.unshift(a); else l.push(a);
  }
  const out = urgentFirst([...groups.entries()].map(([id, l]) => [label.get(id), l]));
  if (unowned.length) out.push(["Unowned", unowned]);
  return out;
}
// statusGroups: a group per status, in a fixed order; a blocked agent is in Needs you only (a group holds an agent once).
function statusGroups(agents) {
  const out = GROUP_STATUS.map(([name, has]) => [name, agents.filter(has)]);
  const other = agents.filter((a) => !GROUP_STATUS.some(([, has]) => has(a)));
  if (other.length) out.push(["Unknown", other]);
  return out.filter(([, l]) => l.length);
}

// The URL carries the view so it can be shared: #/list?tab=working&q=api&host=mac,lab (only what differs from the default).
// A screen or an agent owns the hash while it is open; the list's own hash is written when none is.
function listHash() {
  const p = new URLSearchParams();
  if (listTab() !== "all") p.set("tab", listTab());
  if (listQ().trim()) p.set("q", listQ().trim());
  const h = normHostFilter(state.hostFilter);
  if (h.length) p.set("host", h.join(","));
  if (listGroup() !== "project") p.set("group", listGroup());
  const s = p.toString();
  return s ? `${LIST_HASH}?${s}` : "";
}
const onListHash = () => location.hash === "" || location.hash === LIST_HASH || location.hash.startsWith(LIST_HASH + "?");
function syncListHash() {
  if (!onListHash()) return;
  const want = listHash();
  if (location.hash === want || (!want && location.hash === "")) return;
  history.replaceState(history.state, "", want || location.pathname + location.search);
}
// applyListHash takes the view from a #/list?... link (a missing part is its default); false when the hash is not one.
function applyListHash() {
  const h = location.hash;
  if (h !== LIST_HASH && !h.startsWith(LIST_HASH + "?")) return false;
  const qi = h.indexOf("?");
  const p = new URLSearchParams(qi < 0 ? "" : h.slice(qi + 1));
  state.listTab = normTab(p.get("tab"));
  state.listQ = (p.get("q") || "").slice(0, 200);
  state.hostFilter = normHostFilter((p.get("host") || "").split(",").filter(Boolean));
  state.listGroup = normGroup(p.get("group"));
  lsSet(LIST_GROUP_KEY, state.listGroup);
  lsSet(LIST_TAB_KEY, state.listTab); lsSet(LIST_Q_KEY, state.listQ);
  try { localStorage.setItem(HOST_FILTER_KEY, JSON.stringify(state.hostFilter)); } catch {}
  return true;
}

// renderListFilter draws the tabs' counts. The box is static markup (a poll must not take the typing from it).
function renderListFilter(base) {
  const bar = $("list-filter");
  if (!bar) return;
  const show = state.agents.length > 0;
  bar.hidden = !show;
  if (!show) return;
  const tab = listTab(), q = listQ();
  const box = $("lf-q");
  if (box.value !== q) box.value = q;
  $("lf-x").hidden = !q;
  const gm = groupMode();
  $("gb-label").textContent = gm.label;
  $("gb-btn").setAttribute("aria-label", `Group by: ${gm.label}`);
  if (gm.key !== "project") $("gb-btn").setAttribute("data-set", ""); else $("gb-btn").removeAttribute("data-set");
  if (!$("gb-pop").hidden) renderGroupMenu();
  const had = document.activeElement && document.activeElement.closest ? document.activeElement.closest("#lf-tabs .lf-tab") : null;
  patchHTML($("lf-tabs"), LIST_TABS.map((t) => {
    const n = base.filter(t.has).length;
    return `<button type="button" class="lf-tab${t.key === "needs" && n ? " nd" : ""}" data-tab="${t.key}" aria-pressed="${t.key === tab}"` +
      ` aria-label="${esc(t.label)}, ${n}"><span class="l">${esc(t.label)}</span><span class="n">${n}</span></button>`;
  }).join(""));
  if (had) { const b = $("lf-tabs").querySelector(`[data-tab="${had.dataset.tab}"]`); if (b) b.focus({ preventScroll: true }); }
}
function focusListFilter() {
  const bar = $("list-filter");
  if (!bar || bar.hidden || !bar.getClientRects().length) return false;
  if (document.body.classList.contains("list-collapsed")) setListCollapsed(false, false);
  $("lf-q").focus();
  $("lf-q").select();
  return true;
}
function renderGroupMenu() {
  const cur = groupMode().key, list = $("gb-list");
  const fid = document.activeElement && list.contains(document.activeElement) ? document.activeElement.dataset.group : null;
  list.innerHTML = GROUP_MODES.filter((m) => !m.show || m.show()).map((m) =>
    `<button type="button" class="hp-row" role="menuitemradio" aria-checked="${m.key === cur}" data-group="${m.key}"><span class="hp-box" aria-hidden="true"></span><span class="hp-name">${esc(m.label)}</span></button>`).join("");
  if (fid !== null) list.querySelector(`[data-group="${fid}"]`)?.focus({ preventScroll: true });
}
function toggleGroupMenu(show) {
  const pop = $("gb-pop");
  const open = show ?? pop.hidden;
  if (open === !pop.hidden) return;
  pop.hidden = !open;
  if (open) {
    renderGroupMenu();
    popOpened("group");
    placePop("group", $("gb-btn"));
    // Under the button on a desktop, left edge in line with the box and never off the screen.
    (pop.querySelector('[aria-checked="true"]') || popItems(pop)[0] || pop).focus?.();
  } else {
    popClosed("group");
  }
  $("gb-btn").setAttribute("aria-expanded", String(open));
}
function openGroupMenu() {
  const bar = $("list-filter");
  if (!bar || bar.hidden || !bar.getClientRects().length) return false;
  if (document.body.classList.contains("list-collapsed")) setListCollapsed(false, false);
  toggleGroupMenu(true);
  return true;
}
function initListFilter() {
  $("gb-btn").addEventListener("click", () => toggleGroupMenu());
  $("gb-list").addEventListener("click", (ev) => {
    const b = ev.target.closest(".hp-row");
    if (!b) return;
    closePop("group", true);
    setListGroup(b.dataset.group);
  });
  $("gb-pop").addEventListener("keydown", (ev) => { if (ev.key === "Tab") closePop("group", true); });
  $("lf-q").addEventListener("input", () => setListQ($("lf-q").value));
  $("lf-q").addEventListener("keydown", (ev) => {
    if (ev.isComposing) return;
    if (ev.key === "Escape") {
      ev.preventDefault();
      if ($("lf-q").value) setListQ(""); else $("lf-q").blur();
    } else if (ev.key === "Enter" || ev.key === "ArrowDown") {
      const r = document.querySelector("#agents .agent[data-id]");
      if (r) { ev.preventDefault(); r.focus({ preventScroll: false }); }
    }
  });
  $("lf-x").addEventListener("click", () => { setListQ(""); $("lf-q").focus(); });
  $("lf-tabs").addEventListener("click", (ev) => { const b = ev.target.closest(".lf-tab"); if (b) setListTab(b.dataset.tab); });
}

const hp = { open: false, q: "" };
// hostCard: one host's facts for the picker.
function hostFacts(h) {
  const agents = state.agents.filter((a) => a.host === h.name);
  return { h, n: agents.length, need: agents.some((a) => a.agent_status === "blocked"), down: !h.local && h.status !== "ok" };
}
function renderHostFilter() {
  const nav = $("host-filter");
  if (!multiListed()) { nav.hidden = true; nav.innerHTML = ""; if (hp.open) toggleHostPicker(false); return; }
  const sel = hostSel(), narrow = sel.length > 0;
  const need = state.agents.some((a) => a.agent_status === "blocked");
  const outside = narrow ? state.agents.filter((a) => a.agent_status === "blocked" && !hostIn(a.host)).length : 0;
  // Patched on every poll (the button stays the same node); the focus is kept in case it moved.
  const had = document.activeElement === $("hp-btn");
  patchHTML(nav, `<button type="button" id="hp-btn" class="hp-btn" aria-haspopup="dialog" aria-expanded="${hp.open}" aria-controls="hp-pop"` +
    `${narrow ? " data-narrow" : ""} title="Filter by host (h)">` +
    `${need ? '<span class="hp-need" aria-label="needs input"></span>' : ""}<span class="hp-label">${esc(hostLabel())}</span><span class="chev" aria-hidden="true">&#9662;</span></button>` +
    `<div class="hp-out" role="status"${outside ? "" : " hidden"}>${outside ? `<button type="button" class="hp-out-btn" id="hp-out-btn" title="Show every host"><span class="hp-need" aria-hidden="true"></span>+${outside} outside this filter</button>` : ""}</div>`);
  nav.hidden = false;
  $("hp-btn").onclick = () => toggleHostPicker();
  if ($("hp-out-btn")) $("hp-out-btn").onclick = () => { setHostFilter([]); $("hp-btn")?.focus({ preventScroll: true }); };
  if (had) $("hp-btn").focus({ preventScroll: true });
  if (hp.open) renderHostPicker();
}

// verSkewNote: how host h's version stands against the hub's, from the hub's version_skew: "newer than the hub's v1.2.0",
// "older than …", or "differs from …" when the two cannot be ordered (or a hub too old to say). hubV may be unknown.
function verSkewNote(h, hubV) {
  const words = h.version_skew === "newer" || h.version_skew === "older" ? h.version_skew + " than" : "differs from";
  return `${words} the hub's ${hubV || "version"}`;
}

// The picker's rows: an "All hosts" row, then a row per host with its need-you dot, version badge, down state and agent count.
function renderHostPicker() {
  const list = $("hp-list"), sel = hostSel(), q = hp.q.trim().toLowerCase();
  const fid = document.activeElement && list.contains(document.activeElement) ? document.activeElement.dataset.host : null;
  const local = state.hosts.find((x) => x.local);
  const rows = listedHosts().map((h) => {
    const f = hostFacts(h), on = sel.includes(h.name);
    const ver = h.version_mismatch && h.version
      ? `<span class="ver" title="${esc(h.name)} runs ${esc(h.version)}, ${esc(verSkewNote(h, local && local.version))}">${esc(h.version)}</span>` : "";
    const since = h.since ? Date.parse(h.since) : NaN;
    const right = f.down ? `down${Number.isNaN(since) ? "" : " " + fmtAgo(since)}` : h.no_agents ? "no agents here" : String(f.n);
    const hide = q && !h.name.toLowerCase().includes(q);
    // A down host is listed but cannot be picked (unless it is already picked, so it can be let go).
    const dis = f.down && !on;
    return `<button type="button" class="hp-row${f.down ? " down" : ""}" role="checkbox" aria-checked="${on}" data-host="${esc(h.name)}"` +
      `${dis ? " disabled" : ""}${hide ? " hidden" : ""}${f.down ? ` title="${esc(h.error || "This host is not reachable")}"` : ""}>` +
      `<span class="hp-box" aria-hidden="true"></span>${f.need ? '<span class="hp-need" aria-label="needs input"></span>' : '<span class="hp-need off" aria-hidden="true"></span>'}` +
      `<span class="hp-name">${esc(h.name)}</span>${ver}<span class="n">${esc(right)}</span></button>`;
  });
  const all = `<button type="button" class="hp-row hp-all" role="checkbox" aria-checked="${!sel.length}" data-host="">` +
    `<span class="hp-box" aria-hidden="true"></span><span class="hp-name">All hosts</span><span class="n">${state.agents.length}</span></button>`;
  const none = q && !listedHosts().some((h) => h.name.toLowerCase().includes(q));
  list.innerHTML = (q ? "" : all) + rows.join("") + (none ? '<div class="hp-none">No host matches</div>' : "");
  $("hp-q").hidden = listedHosts().length < 8;
  if (fid !== null) { const r = [...list.querySelectorAll(".hp-row")].find((x) => x.dataset.host === fid && !x.disabled && !x.hidden); if (r) r.focus({ preventScroll: true }); }
}
function toggleHostPick(name) {
  const sel = hostSel();
  if (!name) return setHostFilter([]);
  setHostFilter(sel.includes(name) ? sel.filter((x) => x !== name) : [...sel, name]);
}
function toggleHostPicker(show) {
  const pop = $("hp-pop");
  const open = show ?? pop.hidden;
  if (open === !pop.hidden) return;
  if (open && !multiListed()) return;
  hp.open = open;
  pop.hidden = !open;
  if (open) {
    hp.q = ""; $("hp-q").value = "";
    renderHostPicker();
    popOpened("hosts");
    placePop("hosts", $("hp-btn"));
    // On a desktop the popover sits under the left-aligned button.
    if (!isSheet()) { const r = $("hp-btn").getBoundingClientRect(); pop.style.left = Math.max(8, Math.min(innerWidth - pop.offsetWidth - 8, r.left)) + "px"; }
    const first = !$("hp-q").hidden ? $("hp-q") : (pop.querySelector('.hp-row[aria-checked="true"]:not(:disabled)') || popItems(pop)[0]);
    (first || pop).focus?.();
  } else {
    popClosed("hosts");
  }
  if ($("hp-btn")) $("hp-btn").setAttribute("aria-expanded", String(open));
}
function initHostPicker() {
  const pop = $("hp-pop");
  $("hp-list").addEventListener("click", (ev) => {
    const b = ev.target.closest(".hp-row");
    if (b && !b.disabled) toggleHostPick(b.dataset.host);
  });
  $("hp-q").addEventListener("input", () => { hp.q = $("hp-q").value; renderHostPicker(); });
  pop.addEventListener("keydown", (ev) => {
    // Enter applies (the list already follows every tick) and closes; Space toggles through the button itself.
    if (ev.key === "Enter" && !ev.isComposing && !ev.target.closest(".pop-x")) { ev.preventDefault(); closePop("hosts", true); return; }
    // A dialog traps Tab: it cycles through the search, the rows and the x.
    if (ev.key === "Tab") {
      const f = [...pop.querySelectorAll("button, input")].filter((x) => !x.disabled && !x.hidden && x.getClientRects().length);
      if (!f.length) { ev.preventDefault(); return; }
      const i = f.indexOf(document.activeElement);
      const next = ev.shiftKey ? (i <= 0 ? f.length - 1 : i - 1) : (i < 0 || i === f.length - 1 ? 0 : i + 1);
      ev.preventDefault(); f[next].focus();
    }
  });
}

function renderList() {
  // Re-rendering replaces the rows: keep the keyboard focus on the same one
  // (the desktop arrow-key browsing would otherwise lose it on every poll).
  const fid = document.activeElement && document.activeElement.closest ? document.activeElement.closest("#agents .agent[data-id]") : null;
  renderListRows();
  markSelectedRow();
  if (fid) { const r = rowFor(fid.dataset.id); if (r) r.focus({ preventScroll: true }); }
}

// emptyHtml is the one empty state: a plain line saying why nothing is shown,
// what will appear there (hint, trusted HTML) and, where it helps, the one
// action to take (act = [label, key]; a click on .empty-act[data-act=key]).
function emptyHtml(title, hint, act) {
  return `<div class="empty"><b>${esc(title)}</b>${hint ? `<span>${hint}</span>` : ""}${act ? `<button type="button" class="empty-act" data-act="${escAttr(act[1])}">${esc(act[0])}</button>` : ""}</div>`;
}

function renderListRows() {
  const wrap = $("agents");
  renderHostFilter();
  // base: what the host picker and the box leave; the tabs count it and narrow it.
  const base = state.agents.filter(agentShown).filter((a) => textMatch(a, listQ()));
  renderListFilter(base);
  const tabHas = LIST_TABS.find((t) => t.key === listTab()).has;
  const agents = base.filter(tabHas).sort((a, b) =>
    statusRank(a) - statusRank(b) ||
    // Within a status, most recently active first, so the agents that just
    // went idle sit above the ones that have been idle for days.
    activeMs(b) - activeMs(a) ||
    agentId(a).localeCompare(agentId(b)));
  const nBlocked = agents.filter((a) => a.agent_status === "blocked").length;
  const nWorking = agents.filter((a) => a.agent_status === "working").length;
  syncRail();
  // The tab title carries the count, so a background tab shows it.
  document.title = nBlocked ? `(${nBlocked}) Comebye` : "Comebye";
  // The long form on wide screens; a short one (no "agents" word, "need")
  // on a phone, where the header also holds +, the bell and the ⋯.
  patchHTML($("count"), agents.length
    ? `<span class="long">${nBlocked ? `<span class="need">${nBlocked} need${nBlocked === 1 ? "s" : ""} input</span> · ` : ""}` +
      `${nWorking ? `<span class="run">${nWorking} working</span> · ` : ""}${agents.length} agent${agents.length === 1 ? "" : "s"}</span>` +
      `<span class="short">${nBlocked ? `<span class="need">${nBlocked} need</span><span class="sep"> · </span>` : ""}` +
      `${nWorking ? `<span class="run">${nWorking} working</span><span class="sep"> · </span>` : ""}<span class="tot">${agents.length}</span></span>`
    : "");
  // Peers the hub cannot reach right now: one collapsed row each, saying
  // what broke (dns, tcp, tls, http) and since when - the hub's health
  // probe keeps the diagnosis fresh - instead of a bare error.
  const downRows = listedHosts().filter((h) => !h.local && h.status !== "ok" &&
    hostIn(h.name)).map((h) => {
    const since = h.since ? Date.parse(h.since) : NaN;
    let what;
    if (h.status === "connecting") {
      what = "connecting…";
    } else {
      what = "unreachable" + (h.class ? `: ${h.class}` : "") +
        (Number.isNaN(since) ? "" : ` (since ${fmtAgo(since)} ago)`);
    }
    const wx = wakeOf(h);
    if (wx) {
      return `
    <div class="agent host-down host-stopped ${esc(wx.kind)}" role="status" data-wk-host="${esc(h.name)}">
      <span class="dot unknown"></span>
      <div class="meta">
        <div class="name">${esc(h.name)}</div>
        <div class="sub">${esc(wakeWhat(wx))}</div>
        ${wakeAction(h, wx)}
      </div>
      <span class="status">${esc(wakeChip(wx))}</span>
    </div>`;
    }
    return `
    <div class="agent host-down" role="status" title="${esc(h.error || "")}">
      <span class="dot unknown"></span>
      <div class="meta">
        <div class="name">${esc(h.name)}</div>
        <div class="sub">${esc(what)}</div>
      </div>
      <span class="status">${h.status === "connecting" ? "…" : "down"}</span>
    </div>`;
  }).join("");
  renderRemovalBanner();
  renderFleetMenu();
  renderPlans();
  renderNav();
  renderStatus();
  if (!agents.length && !state.unauthorized && !agentsSrc.at) {
    // Nothing from the hub yet: never "No agents running" before it has said so. A link to an agent says which.
    const r = state.pendingRoute;
    patchHTML(wrap, srcWaitHtml(agentsSrc, r ? `Opening ${r.pane}…` : ""));
    return;
  }
  if (!agents.length) {
    const f = hostSel();
    const hubOnly = state.hosts.some((h) => h.local && h.no_agents);
    // A hub-only hub (no herdr) says so, instead of telling you to start an agent here.
    const here = !f.length || state.hosts.some((h) => h.local && f.includes(h.name));
    const tabLabel = LIST_TABS.find((t) => t.key === listTab()).label, qq = listQ().trim();
    const why = [listTab() !== "all" ? `status ${esc(tabLabel)}` : "", qq ? `“${esc(qq)}”` : "", f.length ? `on ${esc(f.join(" or "))}` : ""].filter(Boolean).join(", ");
    const nClosed = qq && parkedShown() ? closedEntries().length : 0; // closed agents the box finds, listed below
    patchHTML(wrap, (state.unauthorized ? `<div class="empty"><b>${esc(UNAUTHORIZED_MSG)}</b></div>`
      : hubOnly && here && !qq && listTab() === "all" ? emptyHtml("No agents here", "This hub hosts none. Agents on its peers appear as they connect.")
      : state.agents.length && filtersOn() && nClosed ? emptyHtml("No running agents match", `Nothing running for ${why}. ${nClosed} closed one${nClosed === 1 ? " does" : "s do"}, below.`, ["Clear filters", "clear-filters"])
      : state.agents.length && filtersOn() ? emptyHtml("No agents match", `Nothing for ${why}.`, ["Clear filters", "clear-filters"])
      : emptyHtml("No agents running", "Start one with the + button, and it shows up here.")) + parkedSectionHTML() + downRows);
    wrap.querySelectorAll(".proj-head").forEach((el) => { el.onclick = () => toggleProject(el.dataset.proj); });
    bindParkedRows(wrap);
    const act = wrap.querySelector(".empty-act");
    if (act) act.onclick = () => { clearFilters(); $("lf-q")?.focus({ preventScroll: true }); };
    return;
  }
  // Coordinators are pinned above the projects.
  // Desktop: the agents waiting on you sit in a group of their own at the top.
  const gm = groupMode();
  const needs = isDesktop() && gm.pins ? agents.filter((a) => a.agent_status === "blocked") : [];
  const needsSec = needs.length ? `<section class="proj needs-sec" data-key="needs" aria-label="Needs you">
    <div class="proj-head static"><span class="proj-name">Needs you</span><span class="proj-counts"><span class="need">${needs.length}</span></span></div>
    <div class="proj-body">${needs.map((a) => agentRow(a, false)).join("")}</div></section>` : "";
  const coords = gm.pins && gm.pinCoords !== false ? agents.filter((a) => isCoordinator(a) && !needs.includes(a)) : [];
  const pinned = coords.length ? `<section class="proj coord-sec" data-key="coords" aria-label="Coordinators">
    <div class="proj-head static"><span class="proj-name">Coordinators</span></div>
    <div class="proj-body">${coords.map((a) => agentRow(a, false)).join("")}</div></section>` : "";
  const rest = agents.filter((a) => !(gm.pins && gm.pinCoords !== false && isCoordinator(a)) && !needs.includes(a));
  // Patched, not replaced: a poll leaves every row it did not change the same node (patchHTML), so the handlers are
  // properties, set again on the kept rows.
  patchHTML(wrap, parkBannerHTML() + needsSec + pinned + gm.groups(rest).map(([name, list]) => projectHTML(name, list, gm.key)).join("") + parkedSectionHTML() + downRows);
  wrap.querySelectorAll(".proj-head").forEach((el) => { el.onclick = () => toggleProject(el.dataset.proj); });
  bindParkedRows(wrap);
  if ($("park-banner")) $("park-banner").onclick = openParkAll;
  wrap.querySelectorAll(".agent[data-id]").forEach((el) => {
    el.onclick = (e) => {
      const more = e.target.closest(".row-more");
      if (more) { e.stopPropagation(); openRowMenu(more); return; }
      const pc = e.target.closest(".plan-chip");
      if (pc) { e.stopPropagation(); openPlan(pc.dataset.plan); return; }
      vtOpenAgent(el.dataset.id);
    };
    el.onkeydown = (e) => {
      if (e.target.closest(".row-more")) return;
      if (e.key === "Enter" || e.key === " ") { e.preventDefault(); vtOpenAgent(el.dataset.id); }
    };
  });
}

/* ---------- desktop view (>= 1100px, see the CSS): list + agent side by side ---------- */

const desktopMQ = window.matchMedia("(min-width: 1100px)");
const isDesktop = () => desktopMQ.matches;
const rowFor = (id) => [...document.querySelectorAll("#agents .agent[data-id]")].find((r) => r.dataset.id === id);

/* Collapse the left column to a rail (desktop). Remembered per browser. The
   list is only hidden: the selected agent, a half-typed prompt and the list's
   scroll position (restored below) are kept. */
const LIST_COLLAPSED_KEY = "comebye-list-collapsed";
function syncRail() {
  const need = state.agents.filter((a) => a.agent_status === "blocked").length;
  const n = $("lr-need"), t = $("lr-todo");
  if (n) { n.hidden = !need; n.textContent = String(need); n.title = `${need} agent${need === 1 ? "" : "s"} need input`; }
  if (t) { const open = todos.on === true ? todos.open || 0 : 0; t.hidden = !open; t.textContent = String(open); t.title = `${open} to do`; }
  const r = $("list-rail");
  if (r) r.setAttribute("aria-label", "Expand the list" + (need ? `, ${need} need input` : "") + (todos.on === true && todos.open ? `, ${todos.open} to do` : ""));
}
function setListCollapsed(on, remember = true) {
  const ag = $("agents"), top = ag ? ag.scrollTop : 0;
  document.body.classList.toggle("list-collapsed", on);
  $("btn-collapse")?.setAttribute("aria-expanded", String(!on));
  $("list-rail")?.setAttribute("aria-expanded", String(!on));
  if (remember) lsSet(LIST_COLLAPSED_KEY, on ? "1" : "0");
  if (!on && ag) ag.scrollTop = top; // display:none loses it in some browsers
  if (on) syncRail();
  const f = on ? $("list-rail") : $("btn-collapse");
  if (isDesktop() && remember && f && (document.activeElement === document.body || !document.activeElement?.offsetParent)) f.focus({ preventScroll: true });
}
const toggleList = () => setListCollapsed(!document.body.classList.contains("list-collapsed"));

function markSelectedRow() {
  document.querySelectorAll("#agents .agent.selected").forEach((r) => {
    r.classList.remove("selected");
    r.removeAttribute("aria-current");
  });
  const r = state.selected && rowFor(state.selected);
  if (r) { r.classList.add("selected"); r.setAttribute("aria-current", "true"); }
}

// The single-key shortcuts (n, j, k, i, /, ?, g chords) and the Ctrl/⌘+K palette live in keys.js.

// Up/Down on a row moves to the previous/next one and opens it.
function onListArrow(ev) {
  if (!isDesktop() || (ev.key !== "ArrowDown" && ev.key !== "ArrowUp")) return;
  if (ev.altKey || ev.ctrlKey || ev.metaKey || ev.shiftKey) return;
  const cur = ev.target.closest && ev.target.closest("#agents .agent[data-id]");
  if (!cur || ev.target.closest(".row-more")) return;
  const rows = [...document.querySelectorAll("#agents .agent[data-id]")].filter((r) => r.offsetParent);
  const i = rows.indexOf(cur) + (ev.key === "ArrowDown" ? 1 : -1);
  if (i < 0 || i >= rows.length) { ev.preventDefault(); return; }
  ev.preventDefault();
  rows[i].focus();
  rows[i].scrollIntoView?.({ block: "nearest" });
  openDetail(rows[i].dataset.id);
}

// modelChipHtml: the chip naming the model a handoff's worker runs on (its entry's model; none when the worker started on its agent's own default).
function modelChipHtml(model) {
  if (!model) return "";
  return `<span class="chip line model-chip" title="${escAttr("The model this worker was started on")}">${esc(model.length > 24 ? model.slice(0, 23) + "…" : model)}</span>`;
}

// standingChipHtml: the "standing" chip (#154) on a worker with a standing role: one it declared (`comebye standing set`,
// `handoff --standing`) or a hub loop, which implies one. A standing worker is held: the hub never marks, parks, archives
// or removes it by itself. role is the role's text (the ledger entry's standing, else its loop).
function standingChipHtml(role) {
  if (!role) return "";
  return `<span class="chip line standing-chip" title="${escAttr(`Standing: ${role}. The hub never marks, parks, archives or removes it by itself; \`comebye standing clear\` ends it.`)}">standing</span>`;
}
function standingOf(e) {
  return e && e.status !== "removed" && e.status !== "failed" ? e.standing || e.loop || "" : "";
}

// planChipHtml: the "plan" chip on a planner's or shepherd's row (#151 slice 4). A click opens the plan (openPlan); the row
// itself still opens the agent.
function planChipHtml(id) {
  const x = typeof plansOfAgent === "function" ? plansOfAgent(id)[0] : null;
  if (!x) return "";
  const p = x.plan, role = x.role === "shepherd" ? "Shepherd" : "Planner";
  return `<span class="chip purple plan-chip" data-plan="${escAttr(p.id)}" title="${escAttr(`${role} of the plan “${p.title || p.id}” (${planPhase(p)}): click to open the plan`)}">plan</span>`;
}

function agentRow(a, worker) {
  const id = agentId(a);
  const marked = ledger.on === true && ledger.marked.has(id);
  const nm = a.name || a.pane_id || id;
  const old = srcStale(agentsSrc); // rows from an old answer: their times stop counting
  return `
    <div class="agent ${esc(a.agent_status)}${worker ? " worker" : ""}${marked ? " marked" : ""}" role="button" tabindex="0" data-id="${esc(id)}">
      <span class="dot ${esc(bgRunning(a) ? "waiting" : a.agent_status)}"></span>
      <div class="meta">
        <div class="name">${esc(a.name || a.terminal_title_stripped || a.display_agent || a.agent || a.pane_id)}${
          isCoordinator(a) ? `<span class="role-chip">${esc(coordChipText(a))}</span>` : ""}</div>
        ${subLine(a)}${testingHtml(a)}${noteHtml(a)}${quietMs(a) && !whyBlocked(a) ? `<div class="why stuck" title="${escAttr(quietTitle(a))}">${esc(quietText(a))}</div>` : bgRunning(a) && !whyBlocked(a) && !noteOf(a) ? `<div class="why quiet" title="${escAttr(bgTitle(a))}">${esc(bgWhy(a))}</div>` : whyBlocked(a) ? `<div class="why${cutOff(a) ? " cutoff" : ""}" title="${escAttr(whyBlocked(a))}">${esc(whyBlocked(a))}</div>` : takenOver(a) ? `<div class="why quiet">${takenChipHtml(a)}</div>` : noteOf(a) ? `<div class="why quiet" title="${escAttr(noteOf(a))}">${esc(noteOf(a))}</div>` : ""}
      </div>
      <span class="status ${esc(agentStatusCls(a))}"${bgRunning(a) ? ` title="${esc(bgTitle(a))}"` : ""}>${esc(agentStatusText(a))}${
        bgRunning(a) ? (bgSinceMs(a) ? `<br><span class="ago">${old ? frozenAt(bgSinceMs(a)) : fmtAgo(bgSinceMs(a))}</span>` : "")
        : activeMs(a) && (a.agent_status === "idle" || a.agent_status === "done")
          ? `<br><span class="ago">${old ? frozenAt(activeMs(a)) : fmtAgo(activeMs(a))}</span>`
          : a.agent_status === "working" && sinceMs(a)
            ? `<br><span class="ago">${old ? frozenAt(sinceMs(a)) : "for " + fmtAgo(sinceMs(a))}</span>` : ""}</span>${
      ledger.on === true && a.agent !== "openclaw" ? `<button type="button" class="row-more" data-menu="${esc(id)}" aria-haspopup="menu" aria-label="${esc((marked ? "Keep " : "Mark ready to remove: ") + nm)}">&#8942;</button>` : ""}
    </div>`;
}

/* ---------- projects, workers and the handoff ledger ---------- */
//
// A project is a repository. Its home agents work in the primary checkout;
// workers each have their own git worktree (~/.worktrees/<repo>/<branch>)
// and branch. The hub's ledger records the workers it handed work to
// (running -> finished, with the worker's final report) and the sessions
// marked ready to remove. The list groups agents by project: home agents
// first, then the workers, indented, each with its ledger status.

const ledgerOpt = new Overlay(); // marks and roles changed here, on the wire or just confirmed
const ledger = {
  on: null,            // null until loaded; false when the server keeps no ledger
  entries: [],
  marks: [],           // marks on agents that are not ledger workers
  byAgent: new Map(),  // agent id -> its active entry
  marked: new Map(),   // agent id -> mark ({by, reason, at})
  roles: new Map(),    // agent id -> role ({role: "coordinator", name, by, at})
  loadedAt: 0,
  timer: null,
  inflight: false,
};
// BOARD_STATUS: a handoff in one of these has a session to track and is on the board (vocab.BoardStatuses). Archived work
// is left out on purpose: the Archived view shows it.
// vocab:begin board-statuses (internal/vocab; internal/vocab/blocks_test.go compares)
const BOARD_STATUS = new Set(["running", "finished", "landing", "landed", "ready_to_remove"]);
// vocab:end board-statuses
// ~/.worktrees/<repo>/<branch>: a worker's checkout by convention.
const WT_PATH_RE = /\/\.worktrees\/([^/]+)\/([^/]+)/;

function ledgerEntry(a) { return ledger.byAgent.get(agentId(a)); }

function setLedger(d) {
  ledger.on = true;
  ledger.plans = Array.isArray(d.plans) ? d.plans : [];
  ledger.entries = Array.isArray(d.entries) ? d.entries : [];
  ledger.marks = Array.isArray(d.marks) ? d.marks : [];
  ledger.byAgent = new Map();
  ledger.marked = new Map();
  ledger.unmarked = new Map();
  ledger.kept = new Map();
  for (const e of ledger.entries) {
    if (!e || !e.agent_id || !BOARD_STATUS.has(e.status)) continue;
    ledger.byAgent.set(e.agent_id, e);
    if (e.status === "ready_to_remove") ledger.marked.set(e.agent_id, e.mark || {});
    else if (e.unmarked) ledger.unmarked.set(e.agent_id, e.unmarked);
    if (e.kept && e.status !== "ready_to_remove") ledger.kept.set(e.agent_id, e.kept);
  }
  for (const m of ledger.marks) if (m && m.agent_id) ledger.marked.set(m.agent_id, m);
  for (const u of Array.isArray(d.unmarks) ? d.unmarks : []) if (u && u.agent_id && !ledger.marked.has(u.agent_id)) ledger.unmarked.set(u.agent_id, u);
  for (const k of Array.isArray(d.kept) ? d.kept : []) if (k && k.agent_id && !ledger.marked.has(k.agent_id)) ledger.kept.set(k.agent_id, k);
  ledger.roles = new Map(d.roles && typeof d.roles === "object" ? Object.entries(d.roles) : []);
  ledger.scopesOn = !!d.scopes_on;
  ledgerOpt.each((e) => e.apply());
  planFocusChanged();
}

// redrawMarks repaints what a mark or role change shows.
function redrawMarks() {
  renderList();
  if (state.selected) renderDetailMenu();
}

// coordChipText is a coordinator row's chip: its scope too, once the hub
// checks scopes (a coordinator with none is read-only then).
function coordChipText(a) {
  const r = a && ledger.roles.get(agentId(a));
  const sc = r && r.scope;
  const sides = (sc && Array.isArray(sc.sides)) ? sc.sides : [];
  const projects = (sc && Array.isArray(sc.projects)) ? sc.projects : [];
  let text = "";
  if (sides.length === 2) text = "all";
  else if (sides.length || projects.length) text = [...sides, ...projects].join(", ");
  else if (ledger.scopesOn) text = "read-only";
  return text ? `coordinator · ${text}` : "coordinator";
}

// isCoordinator: the hub records the agent as a coordinator (and the pane
// still runs the same agent: herdr reuses pane ids).
function isCoordinator(a) {
  const r = a && ledger.roles.get(agentId(a));
  return !!r && r.role === "coordinator" && (!r.name || !a.name || r.name === a.name);
}

async function loadLedger() {
  if (ledger.on === false) return;
  if (ledger.inflight) return afterInflight(ledger, loadLedger);
  ledger.inflight = true;
  try {
    const reps = todoRepSig();
    setLedger(await api("/api/ledger"));
    srcOk(ledgerSrc);
    if (todoRepSig() !== reps) renderTodos(); // a report a to-do links to arrived or changed: its "Full report" shows it
    if (!arch.data && !arch.err) loadArchived(); // the board footer and Recently closed need it
    if (Date.now() - todos.loadedAt > 8000) loadTodos();
    loadUsageChips();
    // The server checks finished workers' worktrees in the background (for the "merged" hint): when the checks
    // are in it says changed{ledger}, and the ledger is read again.
  } catch (e) {
    if (e.status === 503) { ledger.on = false; srcOk(ledgerSrc); srcOk(todosSrc); renderTodos(); } // no state directory: no handoffs or marks here
    else if (ledger.on === true) srcFail(ledgerSrc, e); // a failed poll: Status keeps what it shows, marked as old
    else {
      // Nothing read yet: Status, To do and Archived say they cannot reach the hub (a later failed poll keeps what they show).
      srcFail(ledgerSrc, e);
      if (todos.on !== true) { srcFail(todosSrc, e); renderTodos(); }
      if (!arch.data) { srcFail(archSrc, e); renderArchived(); }
      renderStatus();
    }
  } finally {
    ledger.inflight = false;
    ledger.loadedAt = Date.now();
  }
  peersHostsChanged();
  renderList();
  if (state.selected) { renderDetailMenu(); renderDetailNote(); }
  if (launch.open) renderLaunchForm();
}

// scheduleLedger refreshes the ledger after agent updates (a worker going
// idle finishes it), at most every few seconds.
function scheduleLedger() {
  if (ledger.on === false || ledger.timer || document.hidden) return;
  const wait = Math.max(0, ledger.loadedAt + 5000 - Date.now());
  ledger.timer = setTimeout(() => { ledger.timer = null; loadLedger(); }, wait);
}

// An idle or done agent's tasks started in the background (a test run, a CI
// watch, a Monitor): the hub reads them from its session and sends them with
// the agent (a.background: kind, a short label, start). The agent is not
// finished while one runs; it wakes when the task ends.
function bgTasks(a) {
  return (a && a.background) || [];
}
// quietMs is when a working worker last wrote anything (0 when it is not marked quiet): the hub marks a
// worker "working" that has produced nothing for a long time (a.quiet_since), see quiet.go.
function quietMs(a) {
  const t = a && a.agent_status === "working" && a.quiet_since ? Date.parse(a.quiet_since) : 0;
  return Number.isNaN(t) ? 0 : t;
}
function quietText(a) { return quietMs(a) ? "quiet " + fmtAgo(quietMs(a)) : ""; }
function quietTitle(a) {
  return `Marked working, but it has written nothing to its session for ${fmtAgo(quietMs(a))} and no background task is known. It may be stuck: open it to see.`;
}
function bgRunning(a) {
  return !!a && (a.agent_status === "idle" || a.agent_status === "done") && bgTasks(a).length > 0;
}
// bgLabel names what the agent waits on: "race + uitest", "gh run +1".
function bgLabel(a) {
  const t = bgTasks(a);
  const first = t.find((x) => x.label) || t[0];
  const name = (first && first.label) || (first && first.kind) || "background task";
  return t.length > 1 ? `${name} +${t.length - 1}` : name;
}
// bgSinceMs is when the oldest running task started (0 when unknown).
function bgSinceMs(a) {
  const ts = bgTasks(a).map((x) => Date.parse(x.since)).filter((n) => !Number.isNaN(n));
  return ts.length ? Math.min(...ts) : 0;
}
function bgTitle(a) {
  const t = bgTasks(a);
  return `Not finished: ${t.length} task${t.length === 1 ? "" : "s"} running in the background (the agent wakes when ${t.length === 1 ? "it ends" : "they end"}): ` +
    t.map((x) => `${x.kind}${x.label ? " " + x.label : ""}${x.since && !Number.isNaN(Date.parse(x.since)) ? " (" + fmtAgo(Date.parse(x.since)) + ")" : ""}`).join("; ");
}
// agentStatusText is the status word of an agent: "running" while only a
// task it started in the background goes on ("waiting" is kept for an agent
// that waits on the user).
function agentStatusText(a) {
  return bgRunning(a) ? "running" : a.agent_status;
}
// agentStatusCls styles it: the quiet blue "waiting" look (hollow dot), never the orange of an agent that needs you.
function agentStatusCls(a) {
  return bgRunning(a) ? "waiting" : a.agent_status;
}
// bgWhy is the line under the name: "Running: prelanding.sh +1".
function bgWhy(a) {
  return "Running: " + bgLabel(a);
}
// statusRank orders the list: waiting agents sit between working and done.
function statusRank(a) {
  return bgRunning(a) ? 1.5 : STATUS_ORDER[a.agent_status] ?? 9;
}

const LAND_PHASE = { rebase: "rebasing", tests: "tests running", push: "pushing", ci: "pushed, CI running" };
const LAND_NOTE_STALE_MS = 20 * 60 * 1000;

// landLabel says what a handoff's landing is doing, from what the hub saw
// and what the worker said, and nothing it did not: {cls, text, title}.
function landLabel(e, a) {
  const lc = e.land_check;
  const state = lc && (lc.state || (lc.ok ? "landed" : "failed"));
  if (e.status === "landed") {
    const as = lc && lc.landed && lc.landed.length ? ` as ${lc.landed.map((x) => x.slice(0, 7)).join(", ")}` : "";
    const where = `Landed on ${(lc && lc.base) || "its base"}${as}`;
    const ci = lc && lc.ci;
    if (ci && ci.state === "running") return { cls: "landing", text: "landed, CI running", title: `${where}. CI is running for the landed commit.` };
    if (ci && ci.state === "success") return { cls: "candidate", text: "landed, CI green", title: `${where}. CI passed (${ci.runs} run${ci.runs === 1 ? "" : "s"}).` };
    if (ci && ci.state === "failure") return { cls: "failed", text: "landed, CI failed", title: `${where}. CI failed${ci.url ? ": " + ci.url : ""}.` };
    return { cls: "candidate", text: "landed", title: where + (ci && ci.state === "none" ? ". No CI run was found for the landed commit." : ".") };
  }
  if (e.status === "finished" && lc && state === "failed" && e.approval && Date.parse(lc.at) >= Date.parse(e.finished_at || 0)) {
    const why = (lc.reason || lc.verdict || "").replace(/\s+/g, " ");
    return { cls: "failed", text: "land failed" + (why ? ": " + (why.length > 64 ? why.slice(0, 63) + "…" : why) : ""), title: "The landing failed: " + (lc.verdict || why) };
  }
  if (e.status !== "landing") return null;
  const approved = e.approval ? `Landing, approved by ${e.approval.by || "?"}: ${e.approval.note || ""}` : "Landing";
  const p = e.progress;
  const idle = a && (a.agent_status === "idle" || a.agent_status === "done");
  const checked = lc ? ` Last checked ${fmtAgo(Date.now() - Date.parse(lc.at))} ago${lc.stopped ? "; the hub stopped re-checking" : ""}.` : "";
  const why = lc && lc.reason ? ` ${lc.reason}.` : "";
  const q = e.queue;
  if (q && !q.turn)
    return { cls: "queued", text: `queued #${q.position}`, title: `${approved}. Waiting for its turn to land: ${q.ahead} landing${q.ahead === 1 ? "" : "s"} ahead of it in the queue (${q.total} in all). The hub tells the worker when it is up.` };
  const now = q && q.turn ? "landing now" : "landing";
  const turnNote = q && q.turn ? ` It holds the landing slot${q.total > 1 ? `; ${q.total - 1} more wait` : ""}${q.expires_at ? `, released at ${new Date(q.expires_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })} at the latest` : ""}.` : "";
  if (a && bgRunning(a))
    return { cls: "landing", text: "landing: waiting on a background task", title: `${approved}. ${bgTitle(a)}.${checked}` };
  if (p && !(idle && Date.now() - Date.parse(p.at) > LAND_NOTE_STALE_MS)) {
    const t = LAND_PHASE[p.phase] || p.text.replace(/\s+/g, " ").slice(0, 60);
    return { cls: "landing", text: "landing: " + t, title: `${approved}. The worker's note ${fmtAgo(Date.now() - Date.parse(p.at))} ago: ${p.text}.${turnNote}${checked}` };
  }
  if (lc && state === "pending") {
    const t = lc.unpushed > 0 ? "not pushed yet" : lc.unmerged > 0 ? "not on main yet" : "checking";
    return { cls: "landing", text: q && q.turn && t !== "not pushed yet" && t !== "not on main yet" ? now : "landing: " + t, title: `${approved}.${turnNote}${why}${checked}` };
  }
  return { cls: "landing", text: now, title: approved + "." + turnNote };
}

/* ---------- progress notes ---------- */
//
// A handoff worker's latest `comebye report --progress` note shows under its
// name (list, opened agent, Status) with its age. It fades to muted when it is
// over 2 h old while the agent is still working. A working handoff worker that
// has run over 90 min with no note in the last 90 min gets a "no update" hint.
const NOTE_OLD_MS = 2 * 3600 * 1000, NOTE_QUIET_MS = 90 * 60 * 1000;

function progressNote(a) {
  const e = a && ledger.on === true ? ledgerEntry(a) : null;
  if (!e || (e.status !== "running" && e.status !== "landing")) return null;
  const working = a.agent_status === "working";
  const p = e.progress && e.progress.text ? e.progress : null;
  const at = p ? Date.parse(p.at) : NaN;
  const age = Number.isNaN(at) ? 0 : Math.max(0, Date.now() - at);
  const since = Date.parse(e.created_at);
  const last = p && !Number.isNaN(at) ? at : since;
  const noUpdate = e.status === "running" && working && !Number.isNaN(last) && Date.now() - last > NOTE_QUIET_MS && Date.now() - since > NOTE_QUIET_MS;
  if (!p && !noUpdate) return null;
  return { text: p ? p.text.replace(/\s+/g, " ") : "", at, age, old: !!p && working && age > NOTE_OLD_MS, noUpdate };
}
function noteHtml(a) {
  const n = progressNote(a);
  if (!n) return "";
  const hint = n.noUpdate ? `<span class="lg-chip nou" title="No progress note for over 90 minutes while it works.">no update</span>` : "";
  if (!n.text) return `<div class="pnote">${hint}</div>`;
  return `<div class="pnote${n.old ? " old" : ""}" title="${escAttr(n.text)}"><span class="pn-t">${esc(n.text)}</span><span class="pn-a">${esc(fmtAgo(n.at))} ago</span>${hint}</div>`;
}

// UNMARKED_CHIP_MS is how long the list shows "unmarked" where the mark was,
// after the hub took it off because the user talked to the agent.
const UNMARKED_CHIP_MS = 60 * 60 * 1000;
// UNMARKED_NOTE_MS is how long the agent's menu still says why.
const UNMARKED_NOTE_MS = 24 * 60 * 60 * 1000;

// unmarkedOf is the hub's recent unmark of agent id (within ms), or null.
function unmarkedOf(id, ms) {
  const u = ledger.unmarked && ledger.unmarked.get(id);
  if (!u || ledger.marked.has(id)) return null;
  const at = Date.parse(u.at);
  return !Number.isNaN(at) && Date.now() - at < ms ? u : null;
}

// unmarkedText says why the mark went: "Unmarked: you chatted with it at 3:04 PM".
function unmarkedText(u) {
  return u.at ? `Unmarked: you chatted with it at ${fmtTime(u.at)}` : "Unmarked: you chatted with it";
}

// keptOf is the user's keep of agent id (an unmark: nothing marks it again
// until its next round of work ends), or null.
function keptOf(id) {
  return (!ledger.marked.has(id) && ledger.kept && ledger.kept.get(id)) || null;
}

// keptText: "Kept by you at 3:04 PM: not marked again until its next round of work ends".
function keptText(k) {
  const by = !k.by || k.by === "the user" ? "you" : k.by;
  return `Kept by ${by}${k.at ? " at " + fmtTime(k.at) : ""}: not marked again until its next round of work ends`;
}

function ledgerChip(a) {
  const id = agentId(a);
  if (ledger.marked.has(id)) return '<span class="lg-chip rtr">ready to remove</span>';
  const kp = keptOf(id);
  if (kp) return `<span class="lg-chip unm" title="${escAttr(keptText(kp))}">kept</span>`;
  const um = unmarkedOf(id, UNMARKED_CHIP_MS);
  if (um) return `<span class="lg-chip unm" title="${escAttr(unmarkedText(um) + (um.mark_reason ? ". It was marked ready to remove: " + um.mark_reason : ""))}">unmarked</span>`;
  const e = ledger.byAgent.get(id);
  if (!e) return "";
  const l = landLabel(e, a);
  if (l) return `<span class="lg-chip ${l.cls}" title="${esc(l.title)}">${esc(l.text)}</span>`;
  if (e.status === "finished") {
    if (e.candidate) return '<span class="lg-chip candidate" title="Finished; its worktree is clean and merged">finished · merged</span>';
    // An empty branch is not merged work (#154): it follows the idle clock.
    const c = e.checks;
    if (c && c.exists && c.unmerged_commits === 0 && c.own_commits === 0 && !c.off_head)
      return '<span class="lg-chip finished" title="Finished with no commits of its own: nothing marks it as merged; it parks and archives by idle time">finished · no commits</span>';
    return '<span class="lg-chip finished">finished</span>';
  }
  // A running worker whose brief was never delivered looks broken, not
  // busy: the error says why (and how) it can be resent.
  if (e.status === "running" && e.error)
    return `<span class="lg-chip failed" title="${esc(e.error)}">no brief</span>`;
  return '<span class="lg-chip running">running</span>';
}

function projectOf(a) {
  // An OpenClaw gateway's sessions group under the gateway, not one group per session title.
  if (a.agent === "openclaw") return (a.state_labels && a.state_labels.openclaw_gateway) || "OpenClaw";
  return repoLabel(a).repo || "";
}

function isWorker(a) {
  return ledger.byAgent.has(agentId(a)) || !!(a.worktree && a.worktree.linked) || WT_PATH_RE.test(a.cwd || "");
}

// projectGroups splits the (sorted) agents by project: the group with the
// most urgent agent first, then the most recently active; "Other" (no
// directory) last.
function projectGroups(agents) {
  const groups = new Map();
  for (const a of agents) {
    const p = projectOf(a);
    if (!groups.has(p)) groups.set(p, []);
    groups.get(p).push(a);
  }
  const rank = (list) => Math.min(...list.map(statusRank));
  const recent = (list) => Math.max(...list.map(activeMs));
  return [...groups.entries()].sort(([na, la], [nb, lb]) =>
    (na === "") - (nb === "") || rank(la) - rank(lb) || recent(lb) - recent(la) || na.localeCompare(nb));
}

const COLLAPSED_KEY = "comebye-collapsed-projects";
let collapsedProjects = null;
function collapsed() {
  if (!collapsedProjects) {
    try { collapsedProjects = new Set(JSON.parse(localStorage.getItem(COLLAPSED_KEY) || "[]")); }
    catch { collapsedProjects = new Set(); }
  }
  return collapsedProjects;
}
function toggleProject(name) { // name is a group's collapse key (groupKey), or "Recently closed"
  if (!name) return;
  if (name.startsWith(CLOSED_GROUP) && listQ().trim()) return; // a project's closed agents stay open while the box is set
  if (name === "Recently closed" && listQ().trim()) { // while the box is set: for this search only, the saved state kept
    const q = listQ().trim();
    parked.qClosed = parked.qClosed === q ? "" : q;
    renderList();
    return;
  }
  const c = collapsed();
  if (c.has(name)) c.delete(name); else c.add(name);
  try { localStorage.setItem(COLLAPSED_KEY, JSON.stringify([...c].slice(-200))); } catch {}
  renderList();
}

function projectHTML(name, list, mode = "project") {
  const key = groupKey(mode, name);
  const open = !collapsed().has(key);
  const nBlocked = list.filter((a) => a.agent_status === "blocked").length;
  const nWorking = list.filter((a) => a.agent_status === "working").length;
  const counts = (nBlocked ? `<span class="need">${nBlocked} need${nBlocked === 1 ? "s" : ""} input</span>` : "") +
    (nWorking ? `<span class="run">${nWorking} working</span>` : "") + `<span>${list.length}</span>`;
  // Project mode seats the worktree workers after the checkout's own agents; the other modes keep the list's order.
  const home = mode === "project" ? list.filter((a) => !isWorker(a)) : list;
  const workers = mode === "project" ? list.filter(isWorker) : [];
  // Needs you (Status mode) is never folded away, as the desktop's Needs you section is not: a waiting agent stays in sight.
  if (mode === "status" && name === "Needs you") return `<section class="proj needs-sec" data-group="status" data-key="needs" aria-label="Needs you">
    <div class="proj-head static"><span class="proj-name">Needs you</span><span class="proj-counts"><span class="need">${list.length}</span></span></div>
    <div class="proj-body">${list.map((a) => agentRow(a, false)).join("")}</div></section>`;
  return `<section class="proj" data-group="${esc(mode)}" data-key="${escAttr("g:" + key)}">
    <button type="button" class="proj-head" data-proj="${esc(key)}" aria-expanded="${open}">
      <span class="proj-chev" aria-hidden="true"></span><span class="proj-name">${esc(name || "Other")}</span>
      <span class="proj-counts">${counts}</span>
    </button>
    <div class="proj-body"${open ? "" : " hidden"}>${home.map((a) => agentRow(a, false)).join("")}${workers.map((a) => agentRow(a, true)).join("")}</div>
  </section>`;
}

function renderRemovalBanner() {
  const b = $("rtr-banner");
  const n = ledger.on ? ledger.marked.size : 0;
  // On the phone, marked sessions show as the desktop nav row's trash can with its count, at the end of the filter row
  // (shown while there are agents). Otherwise the banner is the way into the page, so at zero it offers the sweep (the
  // desktop has the sidebar entry and hides both).
  const icon = $("lf-rtr");
  const iconOn = !!(icon && n && state.agents.length);
  if (icon) {
    icon.hidden = !iconOn;
    const lbl = `Ready to remove, ${n} open`;
    if (iconOn && icon.getAttribute("aria-label") !== lbl) {
      icon.setAttribute("aria-label", lbl);
      patchHTML(icon, `${NAV_ICON.removals}<span class="badge" aria-hidden="true">${n}</span>`);
    }
  }
  b.hidden = !ledger.on || iconOn;
  b.classList.toggle("quiet", !n);
  if (ledger.on) patchHTML(b, `${n ? `Ready to remove (${n})` : "Look for finished agents"}<span class="ln-chev" aria-hidden="true">›</span>`);
  renderFleetMenu();
}

/* ---------- The board: lanes from GET /api/board, at the top of Status ---------- */
//
// Everything on it comes from the hub's records (to-dos, ledger, agents,
// releases). Read-only. Needs you is open at first and is the
// same in both groupings; the rest is by status (the lanes) or by project.

const BOARD_MODE_KEY = "comebye-board-mode";
const board = { data: null, at: 0, inflight: false, mode: lsGet(BOARD_MODE_KEY) === "project" ? "project" : "status", open: new Set(["needs_you"]), projOpen: new Set() };
const BOARD_LANE_LABEL = { running: "running", waiting: "waiting", landing: "to land", reports: "to read", failed: "failed", landed: "landed", hub_did: "hub did" };
// By project, each project's items are grouped under these headings, in this order; finished work that landed or
// failed (the board's 48-hour lanes) is "Finished recently", and finished work still to land stays under its lane.
const BOARD_PROJ_GROUPS = [["Running", ["running"]], ["Waiting on others", ["waiting"]], ["Ready to land, or landing", ["landing"]], ["Reports to read", ["reports"]], ["Finished recently", ["failed", "landed"]], ["Hub did", ["hub_did"]]];

// The "new" mark: this browser remembers which item was in which lane when the
// board was last marked seen (BOARD_SEEN_KEY, {items: {id: lane}}). An item
// that is not in that snapshot is "new"; one that is in another lane is
// "moved". The first board this browser ever loads becomes the snapshot
// silently, so nothing is new on a first visit. "Mark seen" takes a new one.
const BOARD_SEEN_KEY = "comebye-board-seen";
function boardSeenLoad() {
  try {
    const v = JSON.parse(lsGet(BOARD_SEEN_KEY) || "null");
    return v && typeof v.items === "object" && v.items ? v : null;
  } catch { return null; }
}
board.seen = boardSeenLoad();

// boardSnapshot is every item of the board and its lane.
function boardSnapshot(d) {
  const items = {};
  for (const l of (d && d.lanes) || []) for (const it of l.items || []) items[it.id] = l.key;
  return { at: new Date().toISOString(), items };
}

// boardMark is "new", "moved" or "" for an item now in laneKey.
function boardMark(id, laneKey) {
  if (!board.seen) return "";
  const was = board.seen.items[id];
  return was === undefined ? "new" : was !== laneKey ? "moved" : "";
}

function boardMarkSeen() {
  if (!board.data) return;
  board.seen = boardSnapshot(board.data);
  lsSet(BOARD_SEEN_KEY, JSON.stringify(board.seen));
  for (const el of [$("ps-body"), $("ss-body"), $("sp-st")]) if (el) el._html = "";
  renderStatus();
}

async function loadBoard() {
  if (ledger.on !== true) return;
  if (board.inflight) return afterInflight(board, loadBoard);
  board.inflight = true;
  try {
    const d = await api("/api/board");
    if (d && Array.isArray(d.lanes)) {
      board.data = d;
      cacheMark("board");
      if (d.loose && arch.data && (d.loose.archived || 0) !== arch.data.count) loadArchived();
      if (!board.seen) { board.seen = boardSnapshot(d); lsSet(BOARD_SEEN_KEY, JSON.stringify(board.seen)); }
    }
  } catch { /* keep what we had */ } finally {
    board.inflight = false;
    board.at = Date.now();
  }
  renderStatus();
}

function boardItemHtml(it, laneKey, showLane) {
  const open = it.agent && isDesktop() && state.agents.some((a) => agentId(a) === it.agent) ? ` <button type="button" class="st-link" data-agent="${escAttr(it.agent)}">open</button>` : "";
  const when = it.since && fmtWhen(it.since) ? `<span class="bd-age">${esc(fmtWhen(it.since))}</span>` : "";
  const lane = showLane ? `<span class="bd-tag">${esc(BOARD_LANE_LABEL[laneKey] || "")}</span>` : "";
  const pk = boardPark(it);
  const paused = pk ? ` <span class="chip teal bd-park" title="${pk.label === "paused" ? "Parked mid-task: its pane is closed, and it comes back here when resumed." : "Its pane is closed; the work is kept."}">${esc(pk.label)}</span> <button type="button" class="st-link" data-bd-park="${escAttr(pk.rec.id)}" data-host="${escAttr(pk.host)}">resume</button>` : "";
  const mk = boardMark(it.id, laneKey);
  const mark = mk ? `<span class="bd-new" title="${mk === "new" ? "Not on the board when you last marked it seen" : "In another lane when you last marked it seen"}">${mk}</span>` : "";
  if (it.type === "todo") {
    return `<li><button type="button" class="bd-todo" data-bd-todo="${escAttr(it.id)}" aria-label="Open to-do ${escAttr(it.id)}: ${escAttr(it.title)}"><span class="td-kind">${esc(TODO_KIND[it.kind] || it.kind || "")}</span> <span class="bd-q">${esc(it.title)}</span>${mark}<code class="bd-id">${esc(it.id)}</code></button></li>`;
  }
  const pages = (it.pages || []).map((p) => `<a class="rv-page" href="${pageHash(p.id)}">${esc(p.title || p.id)}</a>`).join(" · ");
  let rep = "";
  if (it.type === "handoff" && (laneKey === "reports" || ((laneKey === "landing" || laneKey === "landed" || laneKey === "failed") && it.report))) {
    const e = it.report ? ledger.entries.find((x) => x && x.id === it.id) : null;
    const op = statusUi.open.has(it.id);
    const rpt = e && e.final_report
      ? `<details class="st-row bd-rep" data-id="${escAttr(it.id)}"${op ? " open" : ""}><summary>Read report${reportAgeHtml(e)}</summary>${op ? `<div class="st-rep">${copyBtnHtml("rep:" + it.id, e.final_report, "Copy report", "Copy report as Markdown", "cpb-rep")}</div><div class="md st-rep">${renderMarkdown(e.final_report, "board:" + it.id)}</div>${newerReplyHtml(e, "board:" + it.id)}<div class="hubchk st-rep" data-id="${escAttr(it.id)}" hidden></div>` : ""}</details>`
      : `<span class="bd-d">${it.report ? "report loading" : "no report captured"}</span>`;
    rep = laneKey === "reports" ? `<div class="bd-d">${esc(it.kind || "report")}${pages ? " · Page: " + pages : ""}</div>${rpt}` : rpt;
  }
  const usage = it.type === "handoff" || it.type === "dialog" ? usageChipHtml(it.id, true) : "";
  // The worker's latest progress note (comebye report --progress), as in the Agents list: running and landing work only.
  const ag = it.agent && it.type !== "todo" ? state.agents.find((a) => agentId(a) === it.agent) : null;
  const note = ag ? noteHtml(ag).replace("pnote", "pnote st-note") : "";
  return `<li><div class="bd-line"><b class="bd-n">${esc(it.title)}</b>${mark}${lane}${standingChipHtml(it.standing)}${modelChipHtml(it.model)}${paused}${usage}${when}${open}</div>${it.detail ? `<div class="bd-d">${esc(it.detail)}</div>` : ""}${note}${sumCardHtml(it)}${rep}</li>`;
}

// boardLaneHtml is one lane, or one project card when inner (its items under their lane headings) is given.
function boardLaneHtml(key, name, count, items, open, showLane, extra, inner) {
  if (!count) return "";
  const names = items.slice(0, 3).map((i) => i.title).join(", ") + (count > 3 ? ", …" : "");
  const fresh = items.filter((i) => boardMark(i.id, i.lane || key)).length;
  return `<details class="bd-lane${key === "needs_you" ? " need" : ""}" data-lane="${escAttr(key)}"${open ? " open" : ""}><summary><span class="bd-chip">${count}</span><span class="bd-name">${esc(name)}</span>${fresh ? `<span class="bd-new">${fresh} new</span>` : ""}<span class="bd-names">${esc(names)}</span></summary>` +
    `${inner || `<ul>${items.map((i) => boardItemHtml(i, i.lane || key, showLane)).join("")}</ul>`}${count > items.length ? `<p class="bd-more">and ${count - items.length} older not shown</p>` : ""}${extra || ""}</details>`;
}

// boardProjGroupsHtml is a project card's body: its items under the headings of BOARD_PROJ_GROUPS. Only the
// "Finished recently" group, which holds two lanes, tags each item with its lane.
function boardProjGroupsHtml(items) {
  return BOARD_PROJ_GROUPS.map(([name, keys]) => {
    const its = items.filter((i) => keys.includes(i.lane));
    return its.length ? `<div class="st-g bd-g">${esc(name)}</div><ul>${its.map((i) => boardItemHtml(i, i.lane, keys.length > 1)).join("")}</ul>` : "";
  }).join("");
}

function boardHtml() {
  const d = board.data;
  if (!d) return "";
  const lanes = d.lanes || [];
  const needs = lanes.find((l) => l.key === "needs_you") || { count: 0, items: [] };
  const rest = lanes.filter((l) => l.key !== "needs_you");
  const total = rest.reduce((n, l) => n + l.count, 0);
  const sw = ["status", "project"].map((m) => `<button type="button" data-bd-mode="${m}" aria-pressed="${board.mode === m}">${m === "status" ? "By status" : "By project"}</button>`).join("");
  let body = "";
  if (board.mode === "status") {
    body = rest.map((l) => boardLaneHtml(l.key, l.name, l.count, l.items, board.open.has(l.key), false)).join("");
  } else {
    // The project cards: the board's own items (each once), grouped by project and, inside, under the lane's heading.
    const by = new Map();
    for (const l of rest) for (const it of l.items) { if (!by.has(it.project)) by.set(it.project, []); by.get(it.project).push({ ...it, lane: l.key }); }
    body = [...by.entries()].sort((a, b) => b[1].length - a[1].length || a[0].localeCompare(b[0]))
      .map(([p, items]) => boardLaneHtml("p:" + p, p, items.length, items, board.open.has("p:" + p), true, "", boardProjGroupsHtml(items))).join("");
  }
  const loose = d.loose || {};
  // The archived count links to the Archived screen: they are in no lane.
  const foot = [loose.ready_to_remove ? esc(`${loose.ready_to_remove} ready to remove`) : "",
    loose.archived ? `<a class="bd-arch" href="${ARCHIVED_HASH}">${esc(loose.archived)} shelved</a>` : ""].filter(Boolean).join(" · ");
  const counts = rest.map((l) => `${l.count} ${BOARD_LANE_LABEL[l.key] || l.name}`).join(" · ");
  let fresh = 0;
  for (const l of lanes) for (const it of l.items || []) if (boardMark(it.id, l.key)) fresh++;
  const seen = fresh ? `<button type="button" class="bd-seen" data-bd-seen>${fresh} new or moved · Mark seen</button>` : "";
  return `<section class="bd" aria-label="Board">` +
    (needs.count ? boardLaneHtml("needs_you", "Needs you", needs.count, needs.items, board.open.has("needs_you"), false) : `<p class="bd-clear">Nothing needs you.</p>`) + sumHourHtml() +
    `<div class="bd-bar"><span class="bd-sum">${esc(total ? counts : "Nothing else in flight.")}</span><span class="bd-seg" role="group" aria-label="Group by">${sw}</span>${seen}</div>${body}` +
    (foot ? `<p class="bd-foot">${foot}</p>` : "") + `</section>`;
}

function boardGoTodo(id) {
  todos.openId = id;
  todos.follow = true;
  if (isDesktop()) openPage("todo");
  else {
    closeStatusScreen();
    $("todo")?.scrollIntoView?.({ block: "start" });
  }
  renderTodos(true);
}
// ledger and board: what Status draws.
cacheItem("ledger", {
  src: ledgerSrc,
  get: () => (ledger.on === true && (ledger.entries.length || ledger.marks.length)
    ? cacheCut({ plans: ledger.plans || [], entries: ledger.entries, marks: ledger.marks, roles: Object.fromEntries(ledger.roles) }, 4000) : null),
  put: (d) => {
    if (!d || !((Array.isArray(d.entries) && d.entries.length) || (Array.isArray(d.marks) && d.marks.length))) return false;
    setLedger(d);
  },
  drop: () => { setLedger({}); ledger.on = null; },
});
cacheItem("board", {
  has: () => board.at > 0 && !!board.data,
  get: () => (board.data ? cacheCut(board.data, 4000) : null),
  put: (d) => { if (!d || !Array.isArray(d.lanes)) return false; board.data = d; },
  drop: () => { board.data = null; },
});
