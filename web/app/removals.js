// Comebye, removals: parked agents (Recently closed), Archived, the removals review and the sweep. One of the app's
// plain scripts, loaded in web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ AGENT_STATUSES afterInflight agentId api baseName cacheCut cacheItem copyBtnHtml esc escAttr fmtAgo
//         hubErrText maybeReload mdOnOpen multiListed newerReplyHtml panelFollows refreshAgents renderNav reportAgeHtml
//         srcFail srcNew srcOk srcWaitHtml state toast vtLeave
//   list: WT_PATH_RE board collapsed groupKey hostIn isCoordinator isDesktop ledger listQ listTab loadBoard loadLedger
//         renderList wordsMatch
//   pages: pageHash
//   transcripts: rcWorkHash
//   status: fillHubChecks
//   provisioning: apiWake
"use strict";

/* ---------- Park and resume: "Recently closed" on the Agents screen ---------- */
//
// Parking closes an idle agent's pane and keeps its worktree, branch and session; the host
// writes the record and the hub lists every host's (GET /api/parked/all), with a host that
// is down shown greyed from the hub's last copy. A row opens a sheet with Resume and Keep.
// qClosed is the search under which the user closed the section (not saved: clearing the box brings back their own).
const parked = { hosts: [], loaded: false, sig: "[]", sheet: false, id: "", host: "", busy: false, qClosed: "" };
const PARK_KINDS = ["claude", "pi", "opencode", "goose"];

async function loadParked() {
  try {
    const d = await api("/api/parked/all");
    const hosts = d.hosts || [];
    // Only hosts with entries count: a hub with nothing parked must not redraw the list (and
    // replace the rows under the user's hand) on every answer.
    const sig = JSON.stringify(hosts.filter((h) => (h.parked || []).length));
    parked.loaded = true;
    if (sig === parked.sig) return;
    parked.hosts = hosts; parked.sig = sig;
    renderList();
    if (parked.sheet) renderParkSheet();
  } catch { /* the list keeps what it had */ }
}

// parkedEntries are the records the host filter and the filter box show, newest first. An archived session's record
// is left out: the Archived screen lists it (the Parked list folds into it).
function parkedEntries() {
  const out = [], inArchive = archParkIds(), q = listQ();
  for (const h of parked.hosts) {
    if (!hostIn(h.host)) continue;
    for (const r of h.parked || []) if (!inArchive.has(r.id) && parkMatch(h.host, r, q)) out.push({ host: h.host, online: h.online, rec: r });
  }
  return out.sort((a, b) => Date.parse(b.rec.parked_at) - Date.parse(a.rec.parked_at));
}

// parkMatch: the filter box against a park record's name, host, kind, branch and worktree, and its handoff's repo,
// branch and purpose.
function parkMatch(host, rec, q) {
  if (!q.trim()) return true;
  const e = parkLedgerEntry(host, rec) || {};
  return wordsMatch([rec.name, host, rec.kind, rec.branch, rec.worktree && baseName(rec.worktree), e.repo_name, e.branch, e.purpose, parkProject(host, rec)], q);
}

// pathProject is the project a path names: the repo of ~/.worktrees/<repo>/<branch>, else the folder's own name.
function pathProject(p) {
  if (!p) return "";
  const m = WT_PATH_RE.exec(p);
  return m ? m[1] : baseName(p);
}
// parkProject is the project a park record belongs to, named as the running list names it: the handoff's repo_name,
// then the record's primary checkout (an automatic removal keeps it), its worktree and its folder. "" has none.
function parkProject(host, rec) {
  const e = parkLedgerEntry(host, rec);
  return (e && e.repo_name) || (rec.repo && baseName(rec.repo)) || pathProject(rec.worktree) || pathProject(rec.cwd);
}
// archProject is the same for an archived row (the hub gives the handoff's repo_name as project).
const archProject = (r) => r.project || pathProject(r.worktree);

// archFound: the filter box against an archived row, by the fields parkMatch reads and its project.
function archFound(r, q) {
  const pk = (r.archive && r.archive.park_id) ? parked.hosts.flatMap((h) => h.parked || []).find((x) => x.id === r.archive.park_id) : null;
  return wordsMatch([r.name, r.host, pk && pk.kind, r.branch, r.worktree && baseName(r.worktree), archProject(r), r.purpose], q);
}

// closedEntries is what Recently closed lists: the park records parkedEntries has, and, while the box has text, the
// archived sessions that match it too (their own screen lists them otherwise). Each has its project and its time.
function closedEntries() {
  const out = parkedEntries().map((e) => ({ ...e, project: parkProject(e.host, e.rec), at: Date.parse(e.rec.parked_at) || 0 }));
  const q = listQ();
  if (q.trim() && arch.data) {
    for (const r of arch.data.archived) {
      if (hostIn(r.host) && archFound(r, q)) out.push({ host: r.host, online: true, arch: r, project: archProject(r), at: Date.parse(r.archive.at) || 0 });
    }
  }
  return out.sort((a, b) => b.at - a.at);
}

// closedPool is every closed session the palette (Ctrl/⌘+K) can find, whatever the Agents filter says: the park
// records (archived sessions' left out) and the archived ones, each with its name, project, branch, host and time.
function closedPool() {
  const inArchive = archParkIds(), out = [];
  for (const h of parked.hosts) {
    for (const r of h.parked || []) if (!inArchive.has(r.id)) out.push({ id: r.id, host: h.host, rec: r, name: r.name, project: parkProject(h.host, r), branch: r.branch || "", at: Date.parse(r.parked_at) || 0 });
  }
  for (const r of (arch.data && arch.data.archived) || []) out.push({ id: r.id, host: r.host, arch: r, name: r.name || r.id, project: archProject(r), branch: r.branch || "", at: Date.parse(r.archive.at) || 0 });
  return out;
}

// loadClosed reads what closedPool needs that is not in yet (the palette may open before the Agents or Archived screen
// ever did), and resolves when it is.
function loadClosed() {
  const ps = [];
  if (!parked.loaded) ps.push(loadParked());
  if (!ledger.loadedAt) ps.push(loadLedger()); // the projects' names, and Archived after it
  else if (!arch.data && !arch.err && ledger.on === true) ps.push(loadArchived());
  return Promise.allSettled(ps);
}

// openClosed opens a closed session as its row does: a parked one's sheet (Resume), an archived one's screen (Unarchive).
function openClosed(c) {
  if (c.arch) openArchivedFor(c.id); else openParkSheet(c.id, c.host);
}

// byProject groups newest-first items [{project, at}] under their projects: the project with the newest item first,
// what has no project ("Other") last, the order inside kept.
function byProject(items) {
  const g = new Map();
  for (const it of items) {
    if (!g.has(it.project)) g.set(it.project, []);
    g.get(it.project).push(it);
  }
  return [...g.entries()].sort(([na, la], [nb, lb]) => (na === "") - (nb === "") || lb[0].at - la[0].at || na.localeCompare(nb));
}
// parkedShown: a status tab (Needs you, Working, Done) is about live status, which a closed agent has none of, so
// Recently closed is shown under All only.
const parkedShown = () => listTab() === "all";

// parkLedgerEntry is the ledger entry of a park record: the newest handoff of that name on that host.
function parkLedgerEntry(host, rec) {
  let best = null;
  for (const x of ledger.entries) {
    if (!x || !x.agent_name || x.agent_name !== rec.name || (x.host && host && x.host !== host)) continue;
    if (rec.worktree && x.worktree && x.worktree !== rec.worktree) continue;
    if (!best || Date.parse(x.created_at) > Date.parse(best.created_at)) best = x;
  }
  return best;
}

// PAUSED_STATES: a handoff parked in one of these was parked mid-task, so it is "paused" (it comes back
// to the board when resumed). Parked finished work just has its "pane closed".
const PAUSED_STATES = new Set(["running", "waiting", "landing"]);
function parkLabel(host, rec) {
  if (rec.why === "auto_removed") return "removed";
  const e = parkLedgerEntry(host, rec);
  return e && PAUSED_STATES.has(e.status) ? "paused" : "pane closed";
}

// boardPark is the open park record of a board item's handoff, so the card can say "paused" or
// "pane closed" and offer Resume.
function boardPark(it) {
  if (it.type !== "handoff" || !parked.hosts.length) return null;
  const e = ledger.entries.find((x) => x && x.id === it.id);
  if (!e || !e.agent_name || (it.agent && state.agents.some((a) => agentId(a) === it.agent))) return null;
  for (const h of parked.hosts) {
    if (e.host && h.host !== e.host) continue;
    const rec = (h.parked || []).find((r) => r.name === e.agent_name && !r.resumed_at && r.why !== "auto_removed" && (!r.worktree || !e.worktree || r.worktree === e.worktree));
    if (rec) return { host: h.host, rec, label: PAUSED_STATES.has(e.status) ? "paused" : "pane closed" };
  }
  return null;
}

function parkedRowHTML(e) {
  const r = e.rec, kept = r.dirty ? `<span class="chip yellow">${r.dirty_files || "some"} file${r.dirty_files === 1 ? "" : "s"} edited</span>` : '<span class="chip green">clean</span>';
  const when = fmtAgo(Date.parse(r.parked_at));
  return `<div class="agent parked-row${e.online ? "" : " offline"}" role="button" tabindex="0" data-pk="${esc(r.id)}" data-host="${esc(e.host)}">
    <span class="dot park"></span>
    <div class="meta"><div class="name">${esc(r.name)}${r.pinned ? '<span class="role-chip" title="Kept: never suggested for removal">kept</span>' : ""}</div>
      <div class="sub">${esc(e.host)} · ${esc(r.kind)} · closed ${esc(when)} ago</div>
      <div class="sub">${kept}${e.online ? "" : ' <span class="chip muted">host offline</span>'}</div></div>
    <span class="status">${esc(parkLabel(e.host, r))}</span></div>`;
}

// archivedRowHTML is an archived session found by the filter box: a tap leads to the Archived screen, where Unarchive
// and Resume are.
function archivedRowHTML(e) {
  const r = e.arch, when = r.archive.at ? `shelved ${esc(fmtAgo(Date.parse(r.archive.at)))} ago` : "shelved";
  return `<div class="agent parked-row archived-row" role="button" tabindex="0" data-arch="${esc(r.id)}" aria-label="${escAttr((r.name || r.id) + ", shelved: open it in Shelved")}">
    <span class="dot park"></span>
    <div class="meta"><div class="name">${esc(r.name || r.id)}</div>
      <div class="sub">${esc(e.host)} · ${when}</div>
      <div class="sub"><span class="chip muted">shelved</span>${r.purpose ? ` <span class="chip line">${esc(r.purpose)}</span>` : ""}</div></div>
    <span class="status">shelved</span></div>`;
}

// closedGroupHTML is one project's heading (its count, folded by the user under its own key) and its rows. While the
// box has text every group is open: the matches are what was looked for.
function closedGroupHTML(name, items, searching) {
  const key = groupKey("closed", name);
  const open = searching || !collapsed().has(key);
  return `<div class="pk-grp" data-key="${escAttr("pk:" + key)}">
    <button type="button" class="proj-head pk-head" data-proj="${esc(key)}" aria-expanded="${open}">
      <span class="proj-chev" aria-hidden="true"></span><span class="proj-name">${esc(name || "Other")}</span>
      <span class="proj-counts"><span>${items.length}</span></span>
    </button>
    <div class="pk-body"${open ? "" : " hidden"}>${items.map((e) => (e.arch ? archivedRowHTML(e) : parkedRowHTML(e))).join("")}</div></div>`;
}

function parkedSectionHTML() {
  if (!parkedShown()) return "";
  const list = closedEntries(), nArch = archCount(), q = listQ().trim();
  if (!list.length && !nArch) return "";
  const toArch = nArch ? `<a class="pk-arch" href="${ARCHIVED_HASH}">${nArch} shelved: finished work put away<span class="ln-chev" aria-hidden="true">›</span></a>` : "";
  // A search opens it (the matches are what you looked for); a click then closes it for that search only, and the
  // saved state is back once the box is cleared.
  const open = q ? parked.qClosed !== q : !collapsed().has("Recently closed");
  return `<section class="proj parked-sec" data-key="parked" aria-label="Recently closed">
    <button type="button" class="proj-head" data-proj="Recently closed" aria-expanded="${open}">
      <span class="proj-chev" aria-hidden="true"></span><span class="proj-name">Recently closed</span>
      <span class="proj-counts"><span>${q ? `${list.length} match${list.length === 1 ? "" : "es"}` : list.length}</span></span>
    </button>
    <div class="proj-body"${open ? "" : " hidden"}>${parkCostHTML(list.filter((e) => e.rec))}${byProject(list).map(([name, items]) => closedGroupHTML(name, items, !!q)).join("")}${toArch}</div></section>`;
}

function fmtBytes(n) {
  if (n >= 1e9) return (n / 1e9).toFixed(1) + " GB";
  if (n >= 1e6) return Math.round(n / 1e6) + " MB";
  return Math.max(1, Math.round(n / 1e3)) + " KB";
}

// parkCostHTML is what the closed agents keep on disk, so keeping them is a number you can see.
function parkCostHTML(list) {
  const sum = (k) => list.reduce((n, e) => n + (e.rec[k] || 0), 0);
  const wt = sum("worktree_bytes"), ses = sum("session_bytes"), pad = sum("scratch_bytes");
  if (!wt && !ses && !pad) return "";
  const parts = [wt && `${fmtBytes(wt)} of worktrees`, ses && `${fmtBytes(ses)} of sessions`, pad && `${fmtBytes(pad)} of scratchpads moved off /tmp`].filter(Boolean);
  return `<div class="pk-cost" title="What these closed agents keep on disk. Nothing removes them by age: they stay until you remove one (its Remove… sends it to Ready to remove).">${esc(list.length)} kept: ${esc(parts.join(", "))}</div>`;
}

function bindParkedRows(wrap) {
  wrap.querySelectorAll(".agent[data-pk]").forEach((el) => {
    const open = () => openParkSheet(el.dataset.pk, el.dataset.host);
    el.onclick = open; // on* properties: the list is patched, and a kept row is bound again
    el.onkeydown = (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); open(); } };
  });
  wrap.querySelectorAll(".agent[data-arch]").forEach((el) => {
    const open = () => openArchivedFor(el.dataset.arch);
    el.onclick = open;
    el.onkeydown = (e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); open(); } };
  });
}

// openArchivedFor goes to the Archived screen with its search set to the session's name, so its row is the one shown.
function openArchivedFor(id) {
  const r = arch.data && arch.data.archived.find((x) => x.id === id);
  if (!r) return;
  arch.q = r.name || r.id;
  $("ar-q").value = arch.q;
  location.hash = ARCHIVED_HASH;
}

function parkEntry(id, host) {
  const h = parked.hosts.find((x) => x.host === host);
  const rec = h && (h.parked || []).find((r) => r.id === id);
  return rec ? { host, online: h.online, rec } : null;
}

function openParkSheet(id, host) {
  if (parked.sheet) return;
  Object.assign(parked, { sheet: true, id, host, busy: false });
  history.pushState({ park: true }, "", location.href);
  $("pk-status").textContent = "";
  renderParkSheet();
  $("pk").hidden = false;
  document.body.classList.add("sheet-open");
  $("pk-go").focus();
}

function renderParkSheet() {
  const e = parkEntry(parked.id, parked.host);
  if (!e) { if (parked.sheet) closeParkSheet(); return; }
  const r = e.rec;
  $("pk-name").textContent = r.name;
  const when = new Date(r.parked_at).toLocaleString();
  const rows = [
    ["Host", e.host + (e.online ? "" : " (offline)")],
    ["Agent", r.kind],
    ["Worktree", r.worktree],
    ["Branch", r.branch || "—"],
    ["Session", r.kind === "pi" ? r.session.split("/").pop() : r.session],
    ["Closed", `${when} · ${r.why === "auto_removed" ? "removed automatically (landed, clean, SAFE); resume recreates the worktree" : r.why === "auto" ? "parked automatically" : r.why === "suggested" ? "suggested, then you parked it" : "you parked it"}`],
  ];
  if (r.dirty) rows.push(["Edits", `${r.dirty_files || "Some"} uncommitted file${r.dirty_files === 1 ? "" : "s"}, left in place`]);
  if (r.scratch_bytes) rows.push(["Scratchpad", `${(r.scratch_bytes / 1e6).toFixed(1)} MB, on disk until it resumes`]);
  $("pk-kv").innerHTML = rows.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${esc(v)}</dd>`).join("");
  $("pk-note").textContent = e.online
    ? "Resume starts it again in the same worktree on the same session, and tells the agent it was parked."
    : `${e.host} is offline, so this cannot be resumed until it is back. This is the hub's last copy of its record.`;
  $("pk-go").disabled = !e.online || parked.busy;
  $("pk-pin").disabled = !e.online || parked.busy;
  $("pk-pin").textContent = r.pinned ? "Stop keeping" : "Keep (pin)";
  $("pk-rm").disabled = parked.busy;
}

function hideParkSheet() {
  parked.sheet = false;
  $("pk").hidden = true;
  document.body.classList.remove("sheet-open");
  maybeReload();
}
function closeParkSheet() {
  if (parked.busy) return;
  if (history.state && history.state.park) history.back();
  else hideParkSheet();
}
function syncParkSheet() {
  if (parked.sheet && !(history.state && history.state.park)) hideParkSheet();
}

async function submitResume() {
  if (parked.busy) return;
  const { id, host } = parked, e = parkEntry(id, host);
  if (!e || !e.online) return;
  parked.busy = true; renderParkSheet();
  $("pk").classList.add("busy");
  $("pk-status").textContent = "Resuming…";
  try {
    const d = await apiWake(host, `/api/hosts/${encodeURIComponent(host)}/resume`, { method: "POST", body: JSON.stringify({ id }), timeout: 100000 }, (h) => { $("pk-status").textContent = `Starting ${h}…`; });
    parked.busy = false;
    $("pk").classList.remove("busy");
    closeParkSheet();
    if (d.agent && d.agent.pane_id) panelFollows(host + "/" + e.rec.pane_id, host + "/" + d.agent.pane_id);
    toast(`Resumed ${e.rec.name}` + (d.warning ? ` — ${d.warning}` : ""));
    loadParked();
  } catch (err) {
    parked.busy = false;
    $("pk").classList.remove("busy");
    $("pk-status").textContent = err.message;
    renderParkSheet();
  }
}

async function sendParkToRemoval() {
  if (parked.busy) return;
  const { id, host } = parked, e = parkEntry(id, host);
  if (!e) return;
  parked.busy = true; renderParkSheet();
  try {
    await api("/api/park/mark", { method: "POST", body: JSON.stringify({ host, id }) });
    parked.busy = false;
    closeParkSheet();
    toast(`${e.rec.name} is in Ready to remove: review it there. Nothing is deleted until you confirm.`);
    loadLedger();
  } catch (err) {
    parked.busy = false;
    $("pk-status").textContent = err.message;
    renderParkSheet();
  }
}

async function togglePin() {
  if (parked.busy) return;
  const { id, host } = parked, e = parkEntry(id, host);
  if (!e) return;
  parked.busy = true; renderParkSheet();
  try {
    await api(`/api/hosts/${encodeURIComponent(host)}/park/pin`, { method: "POST", body: JSON.stringify({ id, pinned: !e.rec.pinned }) });
    parked.sig = "";
    await loadParked();
  } catch (err) {
    $("pk-status").textContent = err.message;
  }
  parked.busy = false; renderParkSheet();
}

// canPark: an idle or done agent of a kind that can be resumed, not a coordinator.
function canPark(a) {
  return !!a && PARK_KINDS.includes(a.agent) && (a.agent_status === "idle" || a.agent_status === "done" || !!a.cut && a.agent_status === "blocked") && !isCoordinator(a) && !!a.name;
}

async function parkAgentUI(id) {
  const a = agentById(id);
  if (!canPark(a)) return;
  const url = `/api/hosts/${encodeURIComponent(a.host)}/park`;
  const body = { agent: a.pane_id, name: a.name };
  try {
    let d;
    try {
      d = await api(url, { method: "POST", body: JSON.stringify(body), timeout: 100000 });
    } catch (err) {
      if (err.code !== "dirty_worktree" || !confirm(`${a.name}: ${err.message}.\n\nPark it anyway? Its edits stay where they are.`)) throw err;
      d = await api(url, { method: "POST", body: JSON.stringify({ ...body, dirty: true }), timeout: 100000 });
    }
    toast(`Parked ${a.name}` + (d.scratch ? ` · ${d.scratch}` : ""));
    loadParked();
  } catch (err) {
    if (err.code === "dirty_worktree") return; // declined
    toast(err.message, true);
  }
}


/* ---------- suggest parking: "can park" chips and a one-tap review ---------- */
//
// The hub marks an agent that has been idle for a day with every guard passed (park_hint, see
// parksuggest.go). Nothing is parked by itself: the banner opens a list, and one tap parks the lot.
function parkHintTitle(a) {
  const since = a.park_hint && Date.parse(a.park_hint.since);
  return `Idle${since ? " for " + fmtAgo(since) : ""}, nothing running, no open question and a clean worktree: it can be parked. Park… is in its ⋯ menu.`;
}
function parkSuggestions() {
  return state.agents.filter((a) => a.park_hint && canPark(a) && hostIn(a.host))
    .sort((a, b) => Date.parse(a.park_hint.since) - Date.parse(b.park_hint.since));
}
function parkBannerHTML() {
  const n = parkSuggestions().length;
  return n ? `<button type="button" id="park-banner" class="rtr-banner quiet">${n} idle agent${n === 1 ? "" : "s"} can be parked<span class="ln-chev" aria-hidden="true">›</span></button>` : "";
}
const parkAll = { open: false, busy: false, list: [] };
function openParkAll() {
  if (parkAll.open) return;
  parkAll.open = true; parkAll.busy = false;
  // A snapshot of each agent: the list behind the sheet refreshes while it is open.
  parkAll.list = parkSuggestions().map((a) => ({ id: agentId(a), a: { host: a.host, pane_id: a.pane_id, name: a.name, agent: a.agent, since: a.park_hint.since }, on: true, state: "" }));
  history.pushState({ parkall: true }, "", location.href);
  $("ps-status").textContent = "";
  renderParkAll();
  $("ps").hidden = false;
  document.body.classList.add("sheet-open");
  $("ps-go").focus();
}
function renderParkAll() {
  $("ps-list").innerHTML = parkAll.list.map((it, i) => {
    const a = it.a;
    const nm = a.name || a.pane_id;
    const since = fmtAgo(Date.parse(a.since));
    return `<label class="ps-row"><input type="checkbox" data-i="${i}"${it.on ? " checked" : ""}${parkAll.busy || it.state === "ok" ? " disabled" : ""}>
      <span class="ps-name">${esc(nm)}</span><span class="ps-sub">${esc(a.host + " · " + a.agent + " · idle " + since)}</span>
      <span class="ps-state${it.state && it.state !== "ok" ? " bad" : ""}">${esc(it.state === "ok" ? "parked" : it.state)}</span></label>`;
  }).join("") || '<div class="ln-note">Nothing to park now.</div>';
  const n = parkAll.list.filter((x) => x.on && x.state !== "ok").length;
  $("ps-go").textContent = n ? `Park ${n} agent${n === 1 ? "" : "s"}` : "Park";
  $("ps-go").disabled = parkAll.busy || !n;
}
function closeParkAll() {
  if (parkAll.busy) return;
  if (history.state && history.state.parkall) history.back();
  else hideParkAll();
}
function hideParkAll() { parkAll.open = false; $("ps").hidden = true; document.body.classList.remove("sheet-open"); maybeReload(); }
function syncParkAll() { if (parkAll.open && !(history.state && history.state.parkall)) hideParkAll(); }
async function submitParkAll() {
  if (parkAll.busy) return;
  parkAll.busy = true; $("ps").classList.add("busy"); renderParkAll();
  let ok = 0;
  for (const it of parkAll.list) {
    if (!it.on || it.state === "ok") continue;
    const a = it.a;
    $("ps-status").textContent = `Parking ${a.name}…`;
    try {
      await api(`/api/hosts/${encodeURIComponent(a.host)}/park`, { method: "POST", body: JSON.stringify({ agent: a.pane_id, name: a.name, why: "suggested" }), timeout: 100000 });
      it.state = "ok"; ok++;
    } catch (err) { it.state = err.message; }
    renderParkAll();
  }
  parkAll.busy = false; $("ps").classList.remove("busy");
  const bad = parkAll.list.filter((x) => x.on && x.state && x.state !== "ok").length;
  $("ps-status").textContent = `Parked ${ok}${bad ? `, ${bad} could not be parked (see the list)` : ""}.`;
  renderParkAll();
  loadParked();
}

/* ---------- Archived: a screen (#/archived) ---------- */
//
// Finished work nobody will merge or look at soon, put away by the hub's sweep
// loop (or by hand): GET /api/archived (archived.go). Each row says why it was
// archived, the commits main lacks, what is left (followup items as "Owes
// you"), and the build output its archiving cleared. Nothing here deletes
// anything: Unarchive brings it back to the board, Resume also reopens its
// parked pane, and Propose removal marks it, so it goes to Ready to remove,
// is asked what is left and is checked by git there. It is reached from the
// board's footer, from Ready to remove and from Recently closed, which leaves
// out the park records of archived sessions (they are listed here).

const ARCHIVED_HASH = "#/archived";
const ARCH_FILTERS = [
  { key: "all", label: "All", ok: () => true },
  { key: "unmerged", label: "Unmerged", ok: (r) => (r.archive.unmerged || 0) > 0 },
  { key: "reports", label: "Reports", ok: (r) => !!r.report },
  { key: "left", label: "Something left", ok: (r) => (r.archive.left || []).length > 0 },
];
const arch = { route: false, data: null, err: "", q: "", filter: "all", busy: new Set(), open: new Set(), inflight: false, sig: "" };
const archSrc = srcNew("archived", () => { if (ledger.on === true) loadArchived(); else { ledger.loadedAt = 0; loadLedger(); } }, () => renderArchived());

// archCount is the number archived: the list when it is in, else the board's count.
function archCount() {
  if (arch.data) return arch.data.count || 0;
  return (board.data && board.data.loose && board.data.loose.archived) || 0;
}

// archParkIds are the park records of archived sessions: Recently closed leaves them out.
function archParkIds() {
  return new Set(((arch.data && arch.data.archived) || []).map((r) => r.archive && r.archive.park_id).filter(Boolean));
}

async function loadArchived() {
  if (ledger.on !== true) return;
  if (arch.inflight) return afterInflight(arch, loadArchived);
  arch.inflight = true;
  try {
    const d = await api("/api/archived");
    d.archived = Array.isArray(d.archived) ? d.archived : [];
    for (const r of d.archived) r.archive = r.archive || {};
    arch.data = d; arch.err = "";
    srcOk(archSrc);
  } catch (e) {
    arch.err = hubErrText(e);
    srcFail(archSrc, e);
  } finally { arch.inflight = false; }
  const sig = JSON.stringify([...archParkIds()]) + ":" + archCount();
  if (sig !== arch.sig) { arch.sig = sig; renderList(); renderNav(); }
  renderArchived();
  if (review.open) renderReviewArch();
}

// archItemText is a leftover item as a line: its text, or what it names.
function archItemText(x) {
  const what = x.type === "pr" || x.type === "issue" ? `${x.repo || ""}#${x.number || ""}` : x.type === "branch" ? (x.remote ? x.remote + "/" : "") + (x.branch || "")
    : x.type === "todo" ? x.id || "" : x.type === "path" ? x.name || "" : "";
  return [what, x.text].filter(Boolean).join(": ") || "(no detail given)";
}

function archRowHTML(r) {
  const a = r.archive, id = esc(r.id), name = esc(r.name || r.id), busy = arch.busy.has(r.id) ? " disabled" : "";
  const left = a.left || [];
  const chips = (r.purpose ? `<span class="chip line">${esc(r.purpose)}</span>` : "") + (left.length ? `<span class="chip yellow">${left.length} left</span>` : "") +
    (multiListed() && r.host ? `<span class="host-chip">${esc(r.host)}</span>` : "");
  const where = [r.project, r.branch].filter(Boolean).map(esc).join(" · ");
  const when = a.at ? `shelved ${esc(fmtAgo(Date.parse(a.at)))} ago` : "shelved";
  const commits = a.unmerged > 0 ? `${a.unmerged} commit${a.unmerged === 1 ? "" : "s"} not merged${a.unpushed > 0 ? `, ${a.unpushed} on no remote` : a.unpushed === 0 ? ", pushed" : ""}.`
    : a.unmerged === 0 ? "Nothing that its base lacks." : "";
  const build = a.build_pending ? `Its build output is cleared when ${esc(r.host)} is next up.`
    : a.build_freed ? `Freed ${esc(fmtBytes(a.build_freed))} of build output${(a.build_dirs || []).length ? ` (${a.build_dirs.map(esc).join(", ")})` : ""}.` : "";
  const disk = a.worktree_bytes ? `${esc(fmtBytes(a.worktree_bytes))} on disk.` : "";
  const facts = [commits && esc(commits), build, disk].filter(Boolean).join(" ");
  const owes = left.filter((x) => x.type === "followup" || x.type === "decision"), cant = left.filter((x) => x.type === "cleanup" || x.type === "other");
  const waits = left.filter((x) => !owes.includes(x) && !cant.includes(x));
  const line = (label, xs, cls) => xs.length ? `<div class="ar-left ${cls}"><b>${label}:</b> ${xs.map((x) => esc(archItemText(x))).join("; ")}</div>` : "";
  const e = r.report ? ledger.entries.find((x) => x && x.id === r.id) : null;
  const rep = e && e.final_report ? `<details class="rv-report" data-id="${id}"><summary>Final report${reportAgeHtml(e)}</summary><div class="md"></div>${newerReplyHtml(e, "archived:" + e.id)}</details>` : "";
  const resume = a.park_id ? `<button type="button" class="btn" data-ar="resume" data-id="${id}" aria-label="Unshelve ${name} and resume its pane"${busy}>Resume</button>` : "";
  const propose = r.agent_id ? `<button type="button" class="btn" data-ar="propose" data-id="${id}" aria-label="Propose removing ${name}"${busy}>Propose removal</button>` : "";
  return `<div class="rv-item ar-item" data-id="${id}">
    <div class="rv-top"><span class="rv-name">${name}</span>${chips}</div>
    <div class="rv-sub">${where ? where + " · " : ""}${when} · <a class="ar-tr" href="#/search/for?ledger=${encodeURIComponent(r.id)}">transcript</a></div>
    <div class="rv-reason">${esc(a.why || "Shelved.")}${facts ? " " + facts : ""}</div>
    ${line("Owes you", owes, "owes")}${line("Can’t check", cant, "cant")}${line("Waits on", waits, "waits")}${rep}
    <div class="rv-actions"><button type="button" class="btn" data-ar="restore" data-id="${id}" aria-label="Unshelve ${name}"${busy}>Unshelve</button>${resume}${propose}</div></div>`;
}

function archMatches(r, q) {
  if (!q) return true;
  const a = r.archive;
  return [r.name, r.project, r.branch, r.purpose, r.host, a.why, ...(a.left || []).map(archItemText)].some((s) => s && String(s).toLowerCase().includes(q));
}

function renderArchived() {
  if (!arch.route) return;
  const d = arch.data, rows = d ? d.archived : [];
  $("ar-sum").innerHTML = d ? `<b>${d.count} shelved</b> · ${esc(fmtBytes(d.worktree_bytes || 0))} on disk · ${esc(fmtBytes(d.build_freed || 0))} of build output freed · no source is ever deleted` : "";
  const q = arch.q.trim().toLowerCase();
  const found = rows.filter((r) => archMatches(r, q));
  $("ar-seg").innerHTML = ARCH_FILTERS.map((f) => `<button type="button" data-ar-f="${f.key}" aria-pressed="${arch.filter === f.key}">${esc(f.label)} <span class="ar-n">${found.filter(f.ok).length}</span></button>`).join("");
  const f = ARCH_FILTERS.find((x) => x.key === arch.filter) || ARCH_FILTERS[0];
  const shown = found.filter(f.ok);
  let html;
  if (!d && ledger.on === false) html = `<div class="ln-empty">Nothing is shelved here: shelving needs the hub's ledger, which this host does not keep.</div>`;
  else if (!d) html = srcWaitHtml(archSrc);
  else if (!rows.length) html = `<div class="ln-empty">Nothing is shelved. The hub shelves finished work after a week with no progress (3 days for research, plans, reviews and the like), and keeps its worktree and branch.</div>`;
  else if (!shown.length) html = `<div class="ln-empty">No shelved session matches.</div>`;
  else html = byProject(shown.map((r) => ({ r, project: archProject(r), at: Date.parse(r.archive.at) || 0 })))
    .map(([name, items]) => `<section class="ar-grp" aria-label="${escAttr(name || "Other")}"><h2 class="ar-proj"><span class="proj-name">${esc(name || "Other")}</span><span class="ar-pn">${items.length}</span></h2>${items.map((x) => archRowHTML(x.r)).join("")}</section>`).join("");
  const list = $("ar-list");
  if (list._html === html) return;
  list._html = html;
  list.innerHTML = html;
  list.querySelectorAll(".rv-report").forEach((det) => {
    const e = ledger.entries.find((x) => x && x.id === det.dataset.id);
    if (e) mdOnOpen(det, det.querySelector(".md"), e.final_report, "archived:" + e.id);
    if (arch.open.has(det.dataset.id)) det.open = true;
    det.addEventListener("toggle", () => { if (det.open) arch.open.add(det.dataset.id); else arch.open.delete(det.dataset.id); });
  });
}

function archSay(msg, isErr) { $("ar-msg").textContent = msg || ""; $("ar-msg").classList.toggle("err", !!isErr); }

async function archAct(act, id) {
  const r = arch.data && arch.data.archived.find((x) => x.id === id);
  if (!r || arch.busy.has(id)) return;
  arch.busy.add(id); renderArchived();
  const name = r.name || r.id;
  try {
    if (act === "propose") {
      await api("/api/marks", { method: "POST", body: JSON.stringify({ agent_id: r.agent_id, reason: "Proposed from the Shelved screen" }) });
      archSay(`${name} is under Ready to remove: it is asked what is left, and git decides before anything is deleted.`);
    } else {
      const d = await api("/api/archived/restore", { method: "POST", body: JSON.stringify({ ref: r.id, resume: act === "resume" }) });
      if (d.resume_error) archSay(`Unshelved ${name}, but it could not be resumed: ${d.resume_error}`, true);
      else archSay(act === "resume" ? `Unshelved ${name} and resumed its pane.` : `Unshelved ${name}: it is back on the board.`);
      if (act === "resume") { parked.sig = ""; loadParked(); }
    }
  } catch (e) {
    archSay(e.message, true);
  } finally { arch.busy.delete(id); }
  board.at = 0;
  loadLedger();
  await loadArchived();
  loadBoard();
}

function syncArchived() {
  const on = location.hash.split("?")[0] === ARCHIVED_HASH;
  const el = $("archived");
  const was = !el.hidden;
  arch.route = on;
  el.hidden = !on;
  if (!on) return;
  if (!was) {
    archSay("");
    $("ar-list")._html = "";
    loadArchived();
    ($("ar-back").offsetParent ? $("ar-back") : $("ar-body")).focus({ preventScroll: true });
  }
  renderArchived();
}

function closeArchived() {
  vtLeave(location.pathname + location.search);
}

function initArchived() {
  $("ar-back").addEventListener("click", closeArchived);
  $("archived").addEventListener("keydown", (ev) => {
    if (ev.key !== "Escape") return;
    ev.stopPropagation();
    if (ev.target.id === "ar-q" && arch.q) { arch.q = ev.target.value = ""; renderArchived(); } else closeArchived();
  });
  $("ar-q").addEventListener("input", (ev) => { arch.q = ev.target.value; renderArchived(); });
  $("ar-seg").addEventListener("click", (ev) => {
    const b = ev.target.closest("[data-ar-f]");
    if (b) { arch.filter = b.dataset.arF; renderArchived(); }
  });
  $("ar-list").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-ar]");
    if (b && !b.disabled) archAct(b.dataset.ar, b.dataset.id);
  });
}

// renderReviewArch is the "Archived (N)" link on Ready to remove.
function renderReviewArch() {
  const el = $("rv-arch");
  if (!el) return;
  const n = archCount();
  el.hidden = !n;
  el.innerHTML = n ? `<a href="${ARCHIVED_HASH}">Shelved (${n})</a><span> finished work put away, with its worktree and branch kept. Propose removal there to bring one here.</span>` : "";
}

/* ---------- Ready to remove: a page (#/remove) ---------- */
//
// The sessions marked ready to remove, each with safety checks run on its
// host just now: uncommitted changes, commits its base lacks, an agent that
// went back to work. Removing closes the session (its workspace, or only its
// pane when others share it) and removes the worktree only when it is clean
// and merged; its local branch goes with it. A session whose worktree has work a
// removal would keep can instead be discarded: the row lists what would be
// lost, and only an explicit confirmation removes the worktree anyway and
// deletes its branch. A coordinator may propose that (mark --discard); only
// this page does it. Every removal is confirmed in the row it belongs to.
//
// "Look for finished agents" (the sweep) asks the hub for a dry run, shows
// what it would mark (clean, merged, nothing unpushed) and what needs a
// look, and marks the ready ones only on its button. Marked rows appear in
// the list below it.

const REMOVE_HASH = "#/remove";
const review = { open: false, items: [], auto: [], results: new Map(), busy: false, seq: 0, askTimer: 0, sel: new Set(), confirm: null };
const sweep = { busy: false, seq: 0, data: null, marked: false, shown: false, err: "" };

// openReview goes to the page; the hash change shows it.
function openReview() {
  if (location.hash !== REMOVE_HASH) location.hash = REMOVE_HASH;
}

function showReview() {
  review.open = true;
  review.results = new Map();
  review.sel = new Set();
  review.confirm = null;
  Object.assign(sweep, { busy: false, data: null, marked: false, shown: false, err: "" });
  $("review").hidden = false;
  document.body.classList.add("has-remove");
  document.body.classList.toggle("sheet-open", !isDesktop());
  renderSweep();
  renderNav();
  loadReview();
  loadArchived();
}

function hideReview() {
  review.open = false;
  review.seq++;
  sweep.seq++;
  review.confirm = null;
  // Leaving is always possible: a check that is still running is dropped (its seq is stale), and a
  // removal that is in flight finishes on its own.
  review.busy = false;
  sweep.busy = false;
  $("review").classList.remove("busy");
  $("review").hidden = true;
  document.body.classList.remove("has-remove", "sheet-open");
  renderNav();
  maybeReload();
}

// closeReview is the phone's Back: it leaves for the list.
function closeReview() {
  vtLeave(location.pathname + location.search);
}

function syncReview() {
  const want = location.hash.split("?")[0] === REMOVE_HASH;
  if (want && !review.open) showReview();
  else if (!want && review.open) hideReview();
}

function setReviewBusy(on, text) {
  review.busy = on;
  $("review").classList.toggle("busy", on);
  $("rv-status").textContent = text || "";
  renderReview();
}

// loadReview checks the marked sessions; quiet (a refresh while a
// session is being asked whether it is safe to remove) keeps the list as
// it is meanwhile.
async function loadReview(quiet) {
  if (quiet && (review.busy || !review.open)) return;
  const seq = ++review.seq;
  if (!quiet) setReviewBusy(true, "Checking each session on its host…");
  if (!review.items.length) $("rv-list").innerHTML = "";
  let d;
  try {
    d = await api("/api/removals");
  } catch (e) {
    if (seq !== review.seq || quiet) return;
    setReviewBusy(false);
    $("rv-list").innerHTML = `<div class="ln-empty">${esc(e.message)}</div>`;
    return;
  }
  if (seq !== review.seq) return;
  review.items = Array.isArray(d.removals) ? d.removals : [];
  review.auto = Array.isArray(d.auto_removed) ? d.auto_removed : [];
  review.branches = Array.isArray(d.sweep_branches) ? d.sweep_branches : [];
  const ids = new Set(review.items.map((it) => it.id));
  for (const id of [...review.sel]) if (!ids.has(id)) review.sel.delete(id);
  if (review.confirm && !review.confirm.ids.every((id) => ids.has(id))) review.confirm = null;
  if (!quiet) setReviewBusy(false);
  renderReview();
  if (review.items.some((it) => it.mark && it.mark.ask && (it.mark.ask.state === "asking" || it.mark.ask.reasked_at || it.mark.ask.cleaning_at))) {
    clearTimeout(review.askTimer);
    review.askTimer = setTimeout(() => loadReview(true), 6000);
  }
}

// askAge says how long ago an answer was given ("6 h ago"), as the hub's own notes do.
function askAge(iso) {
  const m = Math.floor((Date.now() - Date.parse(iso)) / 60000);
  if (!(m >= 0)) return "";
  if (m < 1) return "just now";
  if (m < 60) return m + " min ago";
  if (m < 48 * 60) return Math.floor(m / 60) + " h ago";
  return Math.floor(m / 1440) + " d ago";
}

// reviewAskHTML is a marked session's answer to "what is left to finish this work?", with the age it was given and,
// when something is left, each item it named as the hub re-checked it just now (resolved, still holding, or not
// checkable), who it waits on, and a Re-ask for the item. When only cleanup the session can do itself is left, a
// "Let it clean up" button tells it to do exactly that. Its text is the session's, escaped.
const ASK_ITEM_CHIP = { resolved: "resolved", unresolved: "holds", unchecked: "can’t check" };
// Who an unresolved item of a type waits on, when the type says so.
const ASK_WAITS = { decision: "waits on you", followup: "yours to do", cleanup: "agent can do it" };
// loopNote says what the sweep loop did about an answer, and when ("the sweep, 2 h ago: deleted origin/x …").
const loopNote = (l) => l ? `<div class="rv-ask-n rv-loop">Sweep · ${esc(askAge(l.at))}: ${esc(l.text)}</div>` : "";
function reviewAskHTML(it, dis) {
  const ar = it.ask_review;
  if (!ar || ar.state !== "unsafe") return "";
  const id = esc(it.id);
  const re = ar.cleaning ? " · cleaning up…" : ar.reasking ? " · asking it again…" : "";
  const busy = !!(ar.reasking || ar.cleaning);
  const hold = ar.resolved ? "all of it is done now" : ar.stale_only ? "the sweep can finish it" : "still left";
  const rows = (ar.items || []).map((x, i) => {
    const found = (x.stale || x.state === "resolved") && x.now ? ` <span class="rv-say">${esc(x.now)}</span>` : "";
    const text = x.type === "other" || x.type === "cleanup" ? esc(x.text || "(no detail given)") + found : `<b>${esc(x.label)}</b> ${esc(x.now)}${x.text ? ` <span class="rv-say">“${esc(x.text)}”</span>` : ""}`;
    const waits = x.state !== "resolved" && x.stale ? "sweep can do it" : x.state !== "resolved" && ASK_WAITS[x.type] ? ASK_WAITS[x.type] : "";
    const chip = waits || ASK_ITEM_CHIP[x.state] || x.state;
    return `<li class="rv-ai ${esc(x.state)} t-${esc(x.type)}"><span class="rv-chip">${esc(chip)}</span><span class="rv-ai-t">${text}</span>` +
      (ar.stale_only || (it.live && !it.live.present) ? "" : `<button type="button" class="btn rv-reask" data-act="reask" data-id="${id}" data-item="${i + 1}" aria-label="Re-ask the session about item ${i + 1}"${dis || busy ? " disabled" : ""}>Re-ask</button>`) + `</li>`;
  }).join("");
  const staleN = ar.stale_only ? `<div class="rv-ask-act"><span class="rv-ask-n">Git shows every commit on that branch is already in the default branch, so removing this session deletes it first (and the sweep does it by itself when auto-delete is on).</span></div>` : "";
  const goneN = ar.only_cleanup && !ar.resolved && !ar.stale_only && it.live && !it.live.present
    ? `<div class="rv-ask-act"><span class="rv-ask-n">The agent is gone, so nothing can do this for it. The sweep checks what it can on the host; the rest is left to you.</span></div>` : "";
  const clean = ar.only_cleanup && !ar.resolved && !ar.stale_only && !(it.live && !it.live.present)
    ? `<div class="rv-ask-act"><button type="button" class="btn rv-cleanup" data-act="cleanup" data-id="${id}"${dis || busy ? " disabled" : ""}>Let it clean up</button>` +
      `<span class="rv-ask-n">Tells the session to do exactly what is listed, then asks again what is left.</span></div>` : "";
  const note = ar.reask_note ? `<div class="rv-ask-n">${esc(ar.reask_note)}</div>` : "";
  return `<div class="rv-ask ${ar.resolved ? "resolved" : "holds"}"><div class="rv-ask-h"><b>LEFT TO FINISH</b> · answered <span class="rv-age">${esc(askAge(ar.answered_at))}</span>${re} · ${hold}</div><ul class="rv-items">${rows}</ul>${clean}${goneN}${staleN}${loopNote(ar.loop)}${note}</div>`;
}

const reviewDone = (it) => !!(review.results.get(it.id) || {}).ok;
// isWorking: the agent is mid-task (or waiting on you), so removing it needs the "allow working" flag.
const reviewWorking = (it) => !!(it.live && (it.live.agent_status === "working" || it.live.agent_status === "blocked"));

function reviewItemHTML(it) {
  const res = review.results.get(it.id);
  const done = res && res.ok;
  const st = it.live && it.live.present ? (AGENT_STATUSES.has(it.live.agent_status) ? it.live.agent_status : "unknown") : "";
  const host = multiListed() && it.host ? `<span class="host-chip">${esc(it.host)}</span>` : "";
  const branch = it.branch ? `<span class="wt-chip">⑂ ${esc(it.branch)}</span>` : "";
  const status = st ? `<span class="status ${esc(st)}">${esc(st)}</span>` : '<span class="status">gone</span>';
  const where = [it.repo, it.worktree].filter(Boolean).map(esc).join(" · ");
  const m = it.mark || {};
  const marked = `Marked${m.by ? " by " + esc(m.by) : ""}${m.at ? " · " + esc(fmtAgo(Date.parse(m.at))) + " ago" : ""}${m.reason ? ": " + esc(m.reason) : ""}`;
  const c = it.checks;
  const ok = c && c.exists && !c.primary && !c.dirty && c.unmerged_commits === 0 && !c.error && !c.off_head
    ? `<li>Clean, and merged into ${esc(c.base_used || "its base")}: the worktree and its local branch will be removed</li>` : "";
  const ask = m.ask || {};
  const said = ask.state === "safe"
    ? `<li>Nothing is left to finish${ask.reason && !ask.loop ? ": " + esc(ask.reason) : ""} · answered <span class="rv-age">${esc(askAge(ask.at))}</span> ${it.live && it.live.present ? `<button type="button" class="btn rv-reask" data-act="reask" data-id="${esc(it.id)}"${review.busy || ask.reasked_at ? " disabled" : ""}>Re-ask</button>` : ""}${loopNote(ask.loop)}</li>` : "";
  // An UNSAFE answer's items are rows of their own below (reviewAskHTML): their warnings and per-item notes are not repeated.
  const askRows = !!(it.ask_review && it.ask_review.state === "unsafe");
  const warnings = (it.warnings || []).filter((w) => !(askRows && w.startsWith("the session says this is left"))).map((w) => `<li>${esc(w)}</li>`).join("");
  const notes = (it.notes || []).filter((w) => !(askRows && w.startsWith("the session listed ") && (w.includes(" as left, but it ") || w.startsWith("the session listed this as left:")))).map((w) => `<li>${esc(w)}</li>`).join("");
  const repE = it.entry_id ? ledger.entries.find((x) => x && x.id === it.entry_id) : null;
  const report = it.final_report
    ? `<details class="rv-report" data-id="${esc(it.id)}"><summary>Final report${reportAgeHtml(repE && repE.final_report === it.final_report ? repE : null)}</summary>${copyBtnHtml("rep:" + it.id, it.final_report, "Copy report", "Copy report as Markdown", "cpb-rep")}<div class="md"></div>${repE ? newerReplyHtml(repE, "rv:" + it.id) : ""}<div class="hubchk" data-id="${esc(it.id)}" hidden></div></details>` : "";
  const loss = it.discardable && !done ? lossHTML(it) : "";
  const dd = !!it.delivered_discard && !done;
  let result = "";
  if (res && res.ok) {
    const r = res.result || {};
    const closed = r.closed === "workspace" ? "Closed its workspace" : r.closed === "pane" ? "Closed its pane (the workspace has other agents or is the repository's home)" : "Nothing was open to close";
    let wt = ".";
    if (r.discarded) {
      wt = ". Discarded the worktree" + (r.branch_deleted ? ` and deleted the branch ${esc(r.branch_deleted)}.` : ".") +
        (r.kept ? `<span class="kept">${esc(r.kept)}</span>` : "");
    } else if (r.worktree_removed) wt = ". Removed the worktree" + (r.branch_deleted ? ` and its branch ${esc(r.branch_deleted)}.` : "; the branch is kept.");
    else if (r.kept) wt = `.<span class="kept">Kept the worktree: ${esc(r.kept)}</span>`;
    result = `<div class="rv-result ok">${closed}${wt}</div>`;
  } else if (res) {
    result = `<div class="rv-result err">Not removed: ${esc(res.message || res.code || "failed")}</div>`;
  }
  const dis = review.busy ? " disabled" : "";
  const cf = review.confirm && review.confirm.kind !== "bulk" && review.confirm.ids.length === 1 && review.confirm.ids[0] === it.id ? review.confirm : null;
  const name = esc(it.name || it.pane_id || it.id);
  let actions = "";
  if (done) actions = "";
  else if (cf) actions = reviewConfirmHTML(it, cf);
  else if (dd) actions = `<div class="rv-actions">
      <button type="button" class="btn danger" data-act="discard" data-id="${esc(it.id)}"${dis}>Discard work…</button>
      <button type="button" class="btn" data-act="remove" data-id="${esc(it.id)}"${dis}>Close session only…</button>
      <button type="button" class="btn" data-act="unmark" data-id="${esc(it.id)}"${dis}>Keep</button>
    </div>`;
  else actions = `<div class="rv-actions">
      <button type="button" class="btn go" data-act="remove" data-id="${esc(it.id)}"${dis}>${it.safe ? "Remove" : "Remove anyway…"}</button>
      ${it.discardable ? `<button type="button" class="btn danger" data-act="discard" data-id="${esc(it.id)}"${dis}>Discard work…</button>` : ""}
      <button type="button" class="btn" data-act="unmark" data-id="${esc(it.id)}"${dis}>Keep</button>
    </div>`;
  const role = it.coordinator ? '<span class="role-chip">coordinator</span>' : "";
  const chk = done ? "" : `<input type="checkbox" class="rv-chk" data-id="${esc(it.id)}" aria-label="Select ${name}"${review.sel.has(it.id) ? " checked" : ""}${dis}>`;
  return `<div class="rv-item${it.safe ? "" : " warn"}${done ? " done" : ""}" data-id="${esc(it.id)}">
    <div class="rv-top">${chk}<span class="rv-name">${name}</span>${role}${host}${branch}${status}</div>
    ${where ? `<div class="rv-sub">${where}</div>` : ""}
    <div class="rv-sub"><a class="rv-tr" href="${esc(rcWorkHash(it.id))}">Open the work: its transcript</a></div>
    <div class="rv-reason">${marked}</div>
    <ul class="rv-list warn">${done ? "" : warnings}</ul>
    <ul class="rv-list ok">${done ? "" : ok + said}</ul>
    <ul class="rv-list info">${done ? "" : notes}</ul>
    ${done ? "" : reviewAskHTML(it, review.busy ? " disabled" : "")}
    ${loss}${report}${actions}${result}
  </div>`;
}

// reviewConfirmHTML is the question a row asks before it removes anything.
function reviewConfirmHTML(it, cf) {
  const name = `<b>${esc(it.name || it.pane_id || it.id)}</b>`;
  let body, yes;
  if (cf.kind === "discard") {
    const c = it.checks || {};
    body = `<p>Discard ${name}? This closes the session, removes ${esc(c.path || "its worktree")} and throws away the work listed above. This cannot be undone.</p>`;
    yes = "Discard work";
  } else if (it.delivered_discard) {
    body = `<p>Close ${name} but keep its worktree? Its notes and commits stay on disk; only the session closes.</p>`;
    yes = "Close session";
  } else if (it.safe && !(it.warnings || []).length) {
    body = `<p>Remove the worktree for ${name}? The branch stays.</p>`;
    yes = "Remove";
  } else {
    const w = (it.warnings || []).map((x) => `<li>${esc(x)}</li>`).join("");
    body = `<p>${name} has work a removal keeps on disk:</p><ul>${w || "<li>its worktree is not clean and merged</li>"}</ul><p>The worktree stays; only the session closes.</p>`;
    yes = "Close session";
  }
  if (it.coordinator) body += `<p>${name} is a coordinator. Removing it closes the agent that hands off and follows your work (the ledger stays on the hub).</p>`;
  return `<div class="rv-confirm" role="group" aria-label="Confirm">${body}<div class="rv-actions">
    <button type="button" class="btn ${cf.kind === "discard" ? "danger" : "go"}" data-act="confirm-yes" data-id="${esc(it.id)}">${yes}</button>
    <button type="button" class="btn" data-act="confirm-no" data-id="${esc(it.id)}">Cancel</button></div></div>`;
}

// deliveredLinks names the Pages that capture an item's work, each a link to
// the Pages screen (page titles are agent text, escaped).
function deliveredLinks(it) {
  const pages = (it.delivered && it.delivered.pages) || [];
  return pages.map((p) => `<a class="rv-page" href="${pageHash(p.id)}">${esc(p.title || p.id)}</a>`).join(", ") || "a page";
}

// deliveredDrops is one line of what a delivered item's discard throws away.
function deliveredDrops(it) {
  const d = it.delivered || {};
  const bits = [];
  const some = (list, n) => list.slice(0, 4).map((x) => `<code>${esc(x)}</code>`).join(", ") + (n > 4 ? ", …" : "");
  if (d.files) bits.push(`${d.files} uncommitted file${d.files === 1 ? "" : "s"} (${some(d.file_list || [], d.files)})`);
  if (d.commits) bits.push(`${d.commits} unmerged commit${d.commits === 1 ? "" : "s"} (${some((d.commit_list || []).map((c) => c.replace(/^[0-9a-f]+ /, "")), d.commits)})`);
  return bits.join(" and ") || "nothing";
}

// lossHTML lists what discarding a session's worktree would throw away:
// its unmerged commits (and how many exist nowhere else), its uncommitted
// files, an unfinished rebase or merge, and the branch.
function lossHTML(it) {
  const c = it.checks || {};
  const d = c.detail || {};
  const commits = d.commits || [];
  const files = d.status || [];
  const rows = [];
  if (c.in_progress) rows.push(`<li>the unfinished ${esc(c.in_progress)} (aborted)</li>`);
  if (commits.length) {
    const only = d.unpushed > 0 ? `, ${d.unpushed} on no remote` : "";
    rows.push(`<li>${commits.length} unmerged commit${commits.length === 1 ? "" : "s"}${only}:<ul class="rv-commits">` +
      commits.slice(0, 8).map((cm) => `<li><code>${esc(cm.sha.slice(0, 9))}</code> ${esc(cm.subject)}</li>`).join("") +
      (commits.length > 8 ? `<li>… and ${commits.length - 8} more</li>` : "") + "</ul></li>");
  }
  const off = c.off_head;
  if (off && !off.branch) rows.push(`<li>${off.commits < 0 ? "any" : off.commits} commit${off.commits === 1 ? "" : "s"} on no branch (detached HEAD)</li>`);
  if (files.length) {
    rows.push(`<li>${c.dirty_files || files.length} uncommitted file${(c.dirty_files || files.length) === 1 ? "" : "s"}:<ul class="rv-commits">` +
      files.slice(0, 8).map((f) => `<li><code>${esc(f)}</code></li>`).join("") +
      (files.length > 8 ? `<li>… and more</li>` : "") + "</ul></li>");
  }
  if (c.branch) rows.push(`<li>the branch <code>${esc(c.branch)}</code></li>`);
  let proposed = it.mark && it.mark.discard ? '<div class="rv-loss-h">Proposed: discard this work</div>' : '<div class="rv-loss-h">Discarding would delete</div>';
  if (it.delivered_discard) proposed = `<div class="rv-loss-h">Captured in ${deliveredLinks(it)}. Discarding drops</div>`;
  return `<div class="rv-loss">${proposed}<ul>${rows.join("")}</ul></div>`;
}

function renderReview() {
  const list = $("rv-list");
  list.innerHTML = review.items.length ? review.items.map(reviewItemHTML).join("")
    : '<div class="ln-empty">Nothing is marked ready to remove. Mark a session from its ⋮ menu, or look for finished agents.</div>';
  list.querySelectorAll(".rv-report").forEach((d) => {
    const it = review.items.find((x) => x.id === d.dataset.id);
    if (it) mdOnOpen(d, d.querySelector(".md"), it.final_report, "report:" + it.id);
    d.addEventListener("toggle", () => { if (d.open) fillHubChecks(d); });
  });
  renderReviewBulk();
  renderReviewAuto();
  renderReviewArch();
  $("rv-sweep").disabled = review.busy || sweep.busy;
}

// The workers the hub removed on its own in the last day (every check was clean), each with an Undo that starts a
// fresh worker on the kept branch.
function renderReviewAuto() {
  const box = $("rv-auto");
  const rows = review.auto || [];
  const branches = review.branches || [];
  box.hidden = !rows.length && !branches.length;
  if (box.hidden) { box.innerHTML = ""; return; }
  const dis = review.busy ? " disabled" : "";
  const sessions = rows.map((a) => {
    const name = esc(a.name || a.entry_id);
    const host = multiListed() && a.host ? `<span class="host-chip">${esc(a.host)}</span>` : "";
    const branch = a.branch ? `<span class="wt-chip">⑂ ${esc(a.branch)}</span>` : "";
    const when = a.at ? esc(askAge(a.at)) : "";
    const how = [a.reason, a.landed].filter(Boolean).map(esc).join(" · ");
    const kept = !a.worktree_removed && a.kept ? `<div class="rv-sub">Kept the worktree: ${esc(a.kept)}</div>` : "";
    let act;
    if (a.undone_at) act = `<div class="rv-sub">Undone ${esc(askAge(a.undone_at))}${a.undo_note ? ": " + esc(a.undo_note) : ""}</div>`;
    else if (a.can_undo) act = `<div class="rv-actions"><button type="button" class="btn" data-act="autoundo" data-id="${esc(a.entry_id)}" aria-label="Undo the removal of ${name}"${dis}>Undo</button></div>`;
    else act = `<div class="rv-sub">Undo is not possible any more.</div>`;
    return `<div class="rv-item rv-auto-item" data-id="${esc(a.entry_id)}">
      <div class="rv-top"><span class="rv-name">${name}</span>${host}${branch}<span class="status">${when}</span></div>
      <div class="rv-reason">Removed automatically: ${how}</div>${a.in_recent ? '<div class="rv-sub">Its session is in Recently closed: resume it from there any time.</div>' : ""}${kept}${act}</div>`;
  }).join("");
  // Remote branches the sweep deleted, each with the SHA it was at, so it can be pushed back.
  const gone = branches.map((b) => `<div class="rv-item rv-auto-item rv-branch">
      <div class="rv-top"><span class="rv-name">origin/${esc(b.branch)}</span>${b.name ? `<span class="wt-chip">${esc(b.name)}</span>` : ""}<span class="status">${esc(askAge(b.at))}</span></div>
      <div class="rv-reason">Deleted by the sweep: every commit was already in the default branch and no pull request was open. It was at <code>${esc(b.tip)}</code>.</div>
      <div class="rv-sub">To restore: <code>${esc(b.restore)}</code></div></div>`).join("");
  box.innerHTML = (rows.length ? `<h3 class="rv-autoh">Removed automatically · last day</h3>${sessions}` : "") +
    (branches.length ? `<h3 class="rv-autoh">Remote branches deleted · last day</h3>${gone}` : "");
}

// The select-all bar: it counts the selection and removes the safe rows in it.
function reviewOpenIds() { return review.items.filter((it) => !reviewDone(it)).map((it) => it.id); }
function reviewBulkIds() {
  return review.items.filter((it) => review.sel.has(it.id) && it.safe && !it.delivered_discard && !it.coordinator && !reviewDone(it)).map((it) => it.id);
}

// Every row a removal would fully clean up: landed or merged, clean, nothing unpushed (it.safe), and not a coordinator.
function reviewSafeIds() {
  return review.items.filter((it) => it.safe && !it.delivered_discard && !it.coordinator && !reviewDone(it)).map((it) => it.id);
}

// Every row whose work is captured in Pages and that has nothing else against it: one confirmation discards them
// all. A plain removal would keep their worktrees, so they are not in "Remove all safe".
function reviewDeliveredIds() {
  return review.items.filter((it) => it.safe && it.delivered_discard && !it.coordinator && !reviewDone(it) && it.checks && it.checks.tip).map((it) => it.id);
}

function renderReviewBulk() {
  const bar = $("rv-bulk");
  const open = reviewOpenIds();
  bar.hidden = !open.length;
  if (!open.length) return;
  const sel = open.filter((id) => review.sel.has(id)).length;
  const safe = reviewBulkIds().length;
  const dis = review.busy ? " disabled" : "";
  const cf = review.confirm && review.confirm.kind === "bulk" ? review.confirm : null;
  const skipped = sel - safe;
  const allSafe = reviewSafeIds();
  const deliv = reviewDeliveredIds();
  const left = open.length - allSafe.length - deliv.length;
  const nm = (id) => { const it = review.items.find((x) => x.id === id); return esc((it && (it.name || it.pane_id)) || id); };
  const names = cf ? cf.ids.map((id) => `<li>${nm(id)}</li>`).join("") : "";
  const why = cf && cf.all
    ? (left ? ` ${left} not safe (uncommitted or unmerged work, or a coordinator) left alone, still in the list.` : "")
    : (skipped ? ` ${skipped} selected with work to keep or a coordinator are left for Remove anyway… in their rows.` : "");
  const dcf = cf && cf.discard;
  const dlist = dcf ? cf.ids.map((id) => review.items.find((x) => x.id === id)).filter(Boolean).map((it) =>
    `<li><b>${esc(it.name || it.pane_id || it.id)}</b>${it.branch ? ` <code>${esc(it.branch)}</code>` : ""}<br>Captured in ${deliveredLinks(it)}<br>Drops ${deliveredDrops(it)}</li>`).join("") : "";
  bar.innerHTML = `<label><input type="checkbox" id="rv-selall"${sel === open.length ? " checked" : ""}${dis}> Select all</label>
    <span class="rv-grow">${sel ? `${sel} selected` : `${open.length} ready`}</span>
    ${cf || !deliv.length ? "" : `<button type="button" class="btn danger" id="rv-all-deliv" data-act="bulk-deliv"${dis}>Discard all delivered (${deliv.length})</button>`}
    ${cf ? "" : `<button type="button" class="btn go" id="rv-all-safe" data-act="bulk-safe"${dis}${allSafe.length ? "" : " disabled"}>Remove all safe (${allSafe.length})</button>
    <button type="button" class="btn go" id="rv-all" data-act="bulk"${dis}${safe ? "" : " disabled"}>${safe ? `Remove selected (${safe})` : "Remove selected"}</button>`}
    ${!cf && left && allSafe.length ? `<div class="rv-note ln-note" style="flex-basis:100%">${left} not safe: left alone (use Remove anyway… in their rows).</div>` : ""}
    ${dcf ? `<div class="rv-confirm rv-dconfirm" role="group" aria-label="Confirm discard" style="flex-basis:100%"><p>Discard ${cf.ids.length} delivered session${cf.ids.length === 1 ? "" : "s"}? Each is closed, its worktree removed and its branch deleted. What they found is in the Pages named below; the files and commits listed are dropped for good. This cannot be undone.</p><ul class="rv-dlist">${dlist}</ul>
      <div class="rv-actions"><button type="button" class="btn danger" data-act="bulk-yes">Discard ${cf.ids.length}</button><button type="button" class="btn" data-act="bulk-no">Cancel</button></div></div>` : ""}
    ${cf && !dcf ? `<div class="rv-confirm" role="group" aria-label="Confirm" style="flex-basis:100%"><p>Remove the worktree${cf.ids.length === 1 ? "" : "s"} of ${cf.ids.length} session${cf.ids.length === 1 ? "" : "s"}? The branches stay.${why}</p><ul>${names}</ul>
      <div class="rv-actions"><button type="button" class="btn go" data-act="bulk-yes">Remove ${cf.ids.length}</button><button type="button" class="btn" data-act="bulk-no">Cancel</button></div></div>` : ""}`;
}

async function confirmRemovals(ids, allowWorking, coordinators = [], discard = {}) {
  if (review.busy || !ids.length) return;
  review.confirm = null;
  setReviewBusy(true, ids.length === 1 ? "Removing…" : `Removing ${ids.length} sessions…`);
  try {
    const d = await api("/api/removals/confirm", { method: "POST", body: JSON.stringify({ ids, allow_working: !!allowWorking, coordinators, discard }) });
    for (const r of d.results || []) { review.results.set(r.id, r); review.sel.delete(r.id); }
  } catch (e) {
    toast(e.message, true);
  }
  setReviewBusy(false);
  ledger.loadedAt = 0;
  loadLedger();
  refreshAgents().catch(() => {});
}

async function reviewAction(act, id, item) {
  if (review.busy) return;
  if (act === "reask") {
    // The old answer stays on the row until the session replies; the list reloads while it is asked.
    try {
      await api("/api/marks/reask", { method: "POST", body: JSON.stringify({ agent_id: id, item: Number(item) || 0 }) });
      toast("Asked the session again");
    } catch (e) {
      toast("Could not ask it again: " + e.message, true);
      return;
    }
    loadReview(true);
    return;
  }
  if (act === "cleanup") {
    try {
      await api("/api/marks/cleanup", { method: "POST", body: JSON.stringify({ agent_id: id }) });
      toast("Told the session to clean up; it will be asked what is left when it reports");
    } catch (e) {
      toast("Could not tell it to clean up: " + e.message, true);
      return;
    }
    loadReview(true);
    return;
  }
  if (act === "autoundo") {
    setReviewBusy(true, "Starting a worker on the branch again…");
    try {
      const d = await api("/api/removals/undo", { method: "POST", body: JSON.stringify({ entry_id: id }) });
      toast(d.note || "Undone");
    } catch (e) {
      toast("Could not undo: " + e.message, true);
    }
    setReviewBusy(false);
    refreshAgents().catch(() => {});
    loadReview(true);
    return;
  }
  if (act === "bulk") {
    const ids = reviewBulkIds();
    if (ids.length) { review.confirm = { ids, kind: "bulk" }; renderReview(); }
    return;
  }
  if (act === "bulk-safe") {
    const ids = reviewSafeIds();
    if (ids.length) { review.confirm = { ids, kind: "bulk", all: true }; renderReview(); }
    return;
  }
  if (act === "bulk-deliv") {
    const ids = reviewDeliveredIds();
    if (ids.length) { review.confirm = { ids, kind: "bulk", discard: true }; renderReview(); }
    return;
  }
  if (act === "bulk-no") { review.confirm = null; renderReview(); return; }
  if (act === "bulk-yes") {
    const cf = review.confirm;
    if (cf && cf.kind === "bulk" && cf.discard && cf.ids.length) {
      // Each item's own reviewed tip: a branch that moved since is refused by the host.
      const tips = {};
      for (const id of cf.ids) { const it = review.items.find((x) => x.id === id); if (it && it.checks && it.checks.tip) tips[id] = it.checks.tip; }
      confirmRemovals(cf.ids.filter((id) => tips[id]), false, [], tips);
    } else if (cf && cf.kind === "bulk" && cf.ids.length) confirmRemovals(cf.ids, false);
    return;
  }
  const it = review.items.find((x) => x.id === id);
  if (!it) return;
  if (act === "confirm-no") { review.confirm = null; renderReview(); return; }
  if (act === "remove" || act === "discard") {
    if (act === "discard") {
      const c = it.checks || {};
      if (!c.tip) { toast("Cannot discard: the worktree's tip is unknown", true); return; }
    }
    review.confirm = { ids: [id], kind: act };
    renderReview();
    return;
  }
  if (act === "confirm-yes") {
    const cf = review.confirm;
    if (!cf || cf.ids.length !== 1 || cf.ids[0] !== id) return;
    const working = reviewWorking(it);
    if (cf.kind === "discard") confirmRemovals([id], working, it.coordinator ? [id] : [], { [id]: (it.checks || {}).tip });
    else confirmRemovals([id], working, it.coordinator ? [id] : []);
    return;
  }
  if (act === "unmark") {
    // The row leaves the page now; it comes back if the request fails.
    const was = review.items.slice();
    review.items = review.items.filter((x) => x.id !== id);
    review.sel.delete(id);
    renderReview();
    try {
      await api("/api/marks/clear", { method: "POST", body: JSON.stringify({ agent_id: id }) });
    } catch (e) {
      if (review.open && !review.items.some((x) => x.id === id)) { review.items = was; renderReview(); }
      toast("Could not keep it: " + e.message, true);
      return;
    }
    ledger.loadedAt = 0;
    loadLedger();
  }
}

/* ---- the sweep, on the page ---- */

async function runSweep(dry) {
  const seq = ++sweep.seq;
  sweep.busy = true;
  sweep.dry = dry;
  sweep.shown = true;
  sweep.err = "";
  if (dry) { sweep.data = null; sweep.marked = false; }
  $("review").classList.add("busy");
  renderSweep();
  renderReview();
  try {
    const d = await api("/api/sweep", { method: "POST", body: JSON.stringify({ dry_run: dry }) });
    if (seq !== sweep.seq) return;
    sweep.data = d;
    sweep.marked = !dry;
  } catch (e) {
    if (seq !== sweep.seq) return;
    sweep.err = e.message;
    sweep.data = null;
  }
  sweep.busy = false;
  $("review").classList.toggle("busy", review.busy);
  renderSweep();
  renderReview();
  if (!dry) { ledger.loadedAt = 0; loadLedger(); loadReview(true); }
}

function renderSweep() {
  const box = $("rv-sweepbox");
  box.hidden = !sweep.shown;
  if (!sweep.shown) { box.innerHTML = ""; return; }
  if (sweep.busy) {
    box.innerHTML = `<div class="sw-box"><div class="sw-row"><span class="ln-status" style="display:inline">${sweep.dry === false ? "Marking…" : "Checking each finished worker on its host…"}</span></div></div>`;
    return;
  }
  const d = sweep.data;
  if (!d) { box.innerHTML = `<div class="sw-box"><div class="ln-empty">${esc(sweep.err || "The sweep did not run.")}</div><div class="sw-row"><button type="button" class="btn" data-act="sw-dismiss">Dismiss</button></div></div>`; return; }
  const item = (it) => `<div class="rv-item" data-sweep="${esc(it.id)}">
      <div class="rv-top"><span class="rv-name">${esc(it.name || it.id)}</span>${it.host ? `<span class="status">${esc(it.host)}</span>` : ""}${it.ad_hoc ? `<span class="status" title="started by hand: no live handoff">no handoff</span>` : ""}</div>
      ${it.branch ? `<div class="rv-sub">${esc(it.branch)}</div>` : ""}
      <div class="rv-reason">${esc(it.reason)}</div></div>`;
  // A branch with no commits of its own is not merged work (#154): listed apart
  // so the user sees why it was not marked; the rest of the skipped are counted.
  const noOwn = (it) => (it.reason || "").startsWith("no commits of its own");
  const ready = d.ready || [], look = d.needs_look || [], empty = (d.skipped || []).filter(noOwn), skipped = (d.skipped || []).filter((it) => !noOwn(it));
  const delivered = d.delivered || [], gone = d.gone || [];
  // Gone rows have nothing to lose: a plain sweep marks them with the ready ones.
  const toMark = ready.length + gone.length;
  let h = `<div class="sw-box"><div class="sw-row"><b class="rv-grow">${toMark || look.length || delivered.length ? "Finished agents" : "Sweep"}</b><button type="button" class="btn" data-act="sw-dismiss">${sweep.marked ? "Dismiss" : "Not now"}</button></div>`;
  if (!toMark && !look.length && !delivered.length && !empty.length) h += `<div class="ln-empty">No finished workers to sweep.</div>`;
  if (ready.length) h += `<div class="sw-h">${sweep.marked ? "Marked ready to remove" : "Ready to remove"} (${ready.length})</div>` + ready.map(item).join("");
  if (gone.length) h += `<div class="sw-h">Gone: nothing left to lose or check, ${sweep.marked ? "marked" : "marked with the ready ones"} (${gone.length})</div>` + gone.map(item).join("");
  // Delivered rows hold unpushed commits: never marked by the sweep itself,
  // only by this button, after the user has read them.
  if (delivered.length) h += `<div class="sw-h">Work delivered in the report; branch has local commits (${delivered.length})</div>` + delivered.map(item).join("") +
    `<div class="sw-row"><button type="button" class="btn" data-act="sw-delivered">Mark for discard: ${delivered.length}</button></div>`;
  if (look.length) h += `<div class="sw-h">Needs a look, not marked (${look.length})</div>` + look.map(item).join("");
  if (empty.length) h += `<div class="sw-h" data-sweep-empty>No commits of their own, not marked: they follow the idle clock (${empty.length})</div>` + empty.map(item).join("");
  if (skipped.length) h += `<div class="ln-note">${skipped.length} skipped (already marked, coordinators, primary checkouts).</div>`;
  if (sweep.marked) h += `<div class="sw-done">${toMark ? `Marked ${toMark} ready to remove. They are in the list below.` : "Nothing was marked."}</div>`;
  else if (toMark) h += `<div class="sw-row" style="margin-top:8px"><button type="button" class="btn go" id="sw-mark" data-act="sw-mark">Mark ${toMark} ready to remove</button></div>`;
  box.innerHTML = h + "</div>";
}

function sweepAction(act) {
  if (act === "sw-dismiss") { sweep.seq++; Object.assign(sweep, { shown: false, busy: false, data: null, marked: false }); renderSweep(); renderReview(); return; }
  if (act === "sw-mark" && !sweep.busy) runSweep(false);
  if (act === "sw-delivered") sweepMarkDelivered();
}

// sweepMarkDelivered marks every row of the delivered group for discard, one
// mark each (what `comebye mark --discard` does). Removal stays the list's:
// the row asks the user to confirm the tip.
async function sweepMarkDelivered() {
  const items = (sweep.data && sweep.data.delivered) || [];
  if (sweep.busy || !items.length) return;
  const seq = sweep.seq;
  sweep.busy = true;
  $("review").classList.add("busy");
  renderSweep();
  for (const it of items) {
    try {
      await api("/api/marks", { method: "POST", body: JSON.stringify({ agent_id: it.id, reason: "Sweep: " + it.reason, discard: true }) });
    } catch (e) { /* the refreshed sweep still lists it */ }
  }
  sweep.busy = false;
  $("review").classList.toggle("busy", review.busy);
  if (seq !== sweep.seq) return;
  ledger.loadedAt = 0; loadLedger(); loadReview(true);
  runSweep(true);
}

/* ---------- detail view ---------- */

function agentById(id) {
  return state.agents.find((a) => agentId(a) === id);
}
cacheItem("archived", {
  src: archSrc,
  get: () => (arch.data && arch.data.archived && arch.data.archived.length ? cacheCut(arch.data, 4000) : null),
  put: (d) => {
    if (!d || !Array.isArray(d.archived) || !d.archived.length) return false;
    for (const r of d.archived) r.archive = r.archive || {};
    arch.data = d; arch.err = "";
  },
  drop: () => { arch.data = null; },
});
