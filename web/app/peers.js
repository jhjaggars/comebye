// Comebye, Peers: each host's status and agent settings, the model field, and signing an agent in. One of the app's
// plain scripts, loaded in web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ PART_DOES agentsSrc api cacheCut cacheItem cacheMark copyText esc escAttr fmtAgo hostStatus listedHosts
//         partLabel partsOf patchHTML srcWaitHtml state toast unwatchJob vtLeave watchJob
//   list: isDesktop verSkewNote
//   status: histHtml runTick runsHtml
//   provisioning: az initAddHost initProvHosts initSizePicker loadProvHosts loadProvNodes ph phCard phHost phSpendText
//                 phVia pz pzDefaultNode renderAddHost stopAction stopOf wakeAction wakeChip wakeOf wakeWhat
//   releases: ADD_HASH OLD_PRICES_HASH RELEASES_HASH loadReleases relClick renderReleases rls
//   launch: THINKING_LEVELS modelsBase
"use strict";

/* ---------- Peers: each host's status and agent settings ---------- */
//
//   #/peers            the list
//   #/peers/<name>     one host: how the hub sees it, what it can start, and
//                      the settings it applies when a start names none
//
// The settings live on the host itself (settings.json there); the hub reads
// and writes a peer's through /api/hosts/<name>/settings. Everything shown
// here that a host or agent chose (names, models) goes through esc().
const prs = {
  route: null, seq: 0,
  info: {},      // name -> the hub's record of a peer (urls, source, added by); /api/peers, hub only
  infoAt: 0,     // when /api/peers last answered (0: not in this visit; info may be what this device saved)
  hubVersion: "",
  cfg: {},       // name -> { state: "loading"|"ok"|"old"|"err", data, err }
  cats: {},      // name -> { kind -> catalog } once loaded
  catsLoading: new Set(), // names whose catalogs are being read
  draft: null,   // the form being edited: { host, rev, default_kind, allowed: [], kinds: { kind: { model, thinking, purposes: { purpose: { model, thinking } }, pin_model, pin_thinking, pin_until } } }
  saving: false,
};
const PEER_NAME_RE = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/;

function parsePeersRoute() {
  const m = location.hash.match(/^#\/peers(?:\/([^/]+))?$/);
  if (!m) return null;
  // "~releases" cannot be a host name (PEER_NAME_RE), so the tab shares the route.
  if (m[1] === "~releases") return { name: "", tab: "releases" };
  if (m[1] === "~add") return { name: "", tab: "add" };
  return { name: m[1] && PEER_NAME_RE.test(m[1]) ? m[1] : "", tab: "hosts" };
}
function tabHash(tab) { return tab === "releases" ? RELEASES_HASH : "#/peers"; }
function peerHash(name) { return "#/peers" + (name ? "/" + name : ""); }
function isLocalHostName(name) { return !!state.localHost && name === state.localHost; }
function settingsBase(name) { return isLocalHostName(name) ? "/api/settings" : `/api/hosts/${encodeURIComponent(name)}/settings`; }

async function peersLoadInfo() {
  try {
    const r = await api("/api/peers");
    prs.info = {};
    for (const p of r.peers || []) prs.info[p.name] = p;
    prs.hubVersion = r.version || "";
    prs.infoAt = Date.now();
    cacheMark("peers");
  } catch { /* not a hub: only this host is listed */ }
}

async function peersLoadCfg(name, force) {
  const h = hostStatus(name);
  if (!h || (h.status && h.status !== "ok")) { prs.cfg[name] = { state: "down" }; return; }
  const cur = prs.cfg[name];
  if (!cur) prs.cfg[name] = { state: "loading" };
  else if (cur.state === "loading" && !force) return;
  try {
    const data = await api(settingsBase(name));
    prs.cfg[name] = { state: "ok", data };
    // A form with no edits follows the host.
    if (prs.draft && prs.draft.host === name && !draftDirty()) prs.draft = draftFrom(name, data);
  } catch (e) {
    prs.cfg[name] = e.status === 404 ? { state: "old" } : { state: "err", err: e.message };
  }
  renderPeers();
}

async function peersLoadCats(name) {
  if (prs.cats[name]) return;
  prs.cats[name] = {};
  prs.catsLoading.add(name);
  try {
    const d = await api(modelsBase(isLocalHostName(name) ? null : name));
    prs.cats[name] = Object.fromEntries((d.catalogs || []).map((c) => [c.kind, c]));
  } catch { prs.cats[name] = {}; }
  prs.catsLoading.delete(name);
  renderPeers();
}

// A hosts list that arrives (or changes) while Peers is open: draw it now, and load the settings of a host that
// was not reachable (or not known yet) when the screen opened, instead of waiting for the 20 s tick.
function peersHostsChanged() {
  if (!prs.route) return;
  for (const h of state.hosts || []) {
    const c = prs.cfg[h.name];
    if (!c || (c.state === "down" && peerStatusOf(h) === "ok")) peersLoadCfg(h.name, true);
  }
  if (!pz.nodes) loadProvNodes(false); // skipped at open while the ledger or the hosts were not loaded yet
  renderPeers();
}

function peersLoadAll() {
  loadReleases(false);
  loadProvNodes(false);
  if (pz.nodes && pz.nodes.enabled) loadProvHosts(false);
  peersLoadInfo().then(renderPeers);
  for (const h of state.hosts) peersLoadCfg(h.name);
}

function draftFrom(name, data) {
  const s = (data && data.settings) || {};
  const kinds = {};
  for (const [k, v] of Object.entries(s.kinds || {})) kinds[k] = kindDraft(v);
  return { host: name, rev: s.rev || 0, default_kind: s.default_kind || "", allowed: [...(s.allowed_kinds || [])], kinds, max_workers: s.max_workers_per_repo == null ? "" : String(s.max_workers_per_repo),
    // The scheduled sweep (sweep_loop): on unless switched off; "" minutes is the default hour. Hosts too old to have it send nothing.
    sweep_known: !!(data && data.sweep_loop && data.sweep_loop.hub), sweep_on: !(s.sweep_loop && s.sweep_loop.enabled === false), sweep_every: s.sweep_loop && s.sweep_loop.every_minutes ? String(s.sweep_loop.every_minutes) : "",
    // The automatic rollout (auto_rollout): on unless switched off; only the hub runs one.
    auto_known: !!(data && data.auto_rollout && data.auto_rollout.hub), auto_on: s.auto_rollout !== false,
    // The rollout's canary ("" the default, "none" off) and its soak in minutes ("" the default 10).
    roll_known: !!(data && data.rollout && data.rollout.hub), canary: (s.rollout && s.rollout.canary) || "", soak_min: s.rollout && s.rollout.soak_minutes ? String(s.rollout.soak_minutes) : "" };
}

// The canary in force when the field is empty: the -release-canary peer, else the release host, else none.
function canaryPlaceholder(r) {
  if (!r) return "";
  if (r.canary_from === "flag") return r.canary + " (-release-canary)";
  if (r.canary_from === "release host") return r.canary + " (the release host)";
  return "none";
}

// The purposes a handoff's model can be chosen by on a host (kindSettings.Purposes); "work" is work meant to land.
const MODEL_PURPOSES = ["work", "research", "plan", "review", "test"];

// kindDraft is one kind's settings as the form edits them: its model, and the
// models a handoff gets by purpose or by a pin (until is the time it ends, as the host sent it).
function kindDraft(v) {
  v = v || {};
  const purposes = {};
  for (const [p, m] of Object.entries(v.purposes || {})) purposes[p] = { model: (m && m.model) || "", thinking: (m && m.thinking) || "" };
  const pin = v.pin || {};
  return { model: v.model || "", thinking: v.thinking || "", purposes, pin_model: pin.model || "", pin_thinking: pin.thinking || "", pin_until: pin.until || "" };
}

// A pin's end as the last day it applies (UTC), as `comebye settings set --pin-until DATE` means a date.
function pinLastDay(until) {
  const t = until ? Date.parse(until) : NaN;
  return isNaN(t) ? "" : new Date(t - 1).toISOString().slice(0, 10);
}
function pinEndOf(day) {
  const t = day ? Date.parse(day + "T00:00:00Z") : NaN;
  return isNaN(t) ? "" : new Date(t + 86400000).toISOString().replace(".000Z", "Z");
}

function kindBody(v) {
  const out = {}, model = (v.model || "").trim(), thinking = (v.thinking || "").trim();
  if (model) out.model = model;
  if (thinking) out.thinking = thinking;
  const purposes = {};
  for (const [p, m] of Object.entries(v.purposes || {})) {
    const pm = {}, mm = (m.model || "").trim(), mt = (m.thinking || "").trim();
    if (mm) pm.model = mm;
    if (mt) pm.thinking = mt;
    if (mm || mt) purposes[p] = pm;
  }
  if (Object.keys(purposes).length) out.purposes = purposes;
  const pm = (v.pin_model || "").trim();
  if (pm) {
    out.pin = { model: pm };
    if ((v.pin_thinking || "").trim()) out.pin.thinking = v.pin_thinking.trim();
    if (v.pin_until) out.pin.until = v.pin_until;
  }
  return Object.keys(out).length ? out : null;
}

function draftBody(d) {
  const kinds = {};
  for (const [k, v] of Object.entries(d.kinds)) { const b = kindBody(v); if (b) kinds[k] = b; }
  const body = { default_kind: d.default_kind, allowed_kinds: d.allowed, kinds, rev: d.rev };
  const mw = String(d.max_workers == null ? "" : d.max_workers).trim();
  if (/^\d+$/.test(mw)) body.max_workers_per_repo = Number(mw);
  if (d.sweep_known) {
    const sl = {}, ev = String(d.sweep_every || "").trim();
    if (!d.sweep_on) sl.enabled = false;
    if (/^\d+$/.test(ev)) sl.every_minutes = Number(ev);
    body.sweep_loop = sl; // {} puts the default back
  }
  if (d.auto_known) body.auto_rollout = d.auto_on;
  if (d.roll_known) {
    const ro = {}, c = String(d.canary || "").trim(), m = String(d.soak_min || "").trim();
    if (c) ro.canary = c;
    if (/^\d+$/.test(m)) ro.soak_minutes = Number(m);
    body.rollout = ro; // {} puts the defaults back
  }
  return body;
}

function draftDirty() {
  const d = prs.draft, c = d && prs.cfg[d.host];
  if (!d || !c || c.state !== "ok") return false;
  return JSON.stringify(draftBody(d)) !== JSON.stringify(draftBody(draftFrom(d.host, c.data)));
}

function peerStatusOf(h) { return h.local ? "ok" : (h.status || "connecting"); }
function peerStatusText(h) {
  const x = wakeOf(h);
  if (x) return x.kind === "stopped" ? "Stopped" : x.kind === "starting" ? "Starting…" : "Failed to start";
  return ({ ok: "Connected", down: "Down", connecting: "Connecting" })[peerStatusOf(h)] || peerStatusOf(h);
}

function peerDefaultText(name) {
  const c = prs.cfg[name];
  if (!c || c.state !== "ok") return "";
  const e = c.data.effective || {}, k = e.default_kind;
  if (!k) return "default: not set";
  const m = ((c.data.settings || {}).kinds || {})[k];
  return "default: " + k + (m && m.model ? " · " + m.model : "");
}

// partsLine: the hub card's line for what is part of it ("with its provisioner"), or what is wrong with it.
function partsLine(h) {
  const parts = partsOf(h.name);
  if (!parts.length) return "";
  const issues = h.part_issues || [];
  if (issues.length) return `<span class="pr-meta pr-part warn" data-part-issue>${esc(issues.join("; ").replace(/^./, (c) => c.toUpperCase()))}</span>`;
  return `<span class="pr-meta pr-part">With its ${esc(parts.map((p) => p.role || "part").join(", "))} · ${esc(parts.map((p) => peerStatusText(p).toLowerCase()).join(", "))}</span>`;
}
// partsSec: the hub's page shows each part of it, with its health, version, last seen and what it does.
function partsSec(h) {
  const parts = partsOf(h.name);
  if (!parts.length) return "";
  return parts.map((p) => {
    const st = peerStatusOf(p), seen = p.last_seen || (prs.info[p.name] || {}).last_seen;
    const rows = [
      ["Name", esc(p.name)],
      ["Does", esc(PART_DOES[p.role] || "a part of this hub")],
      ["Status", `${esc(peerStatusText(p))}${p.since && st !== "ok" ? " since " + esc(fmtWhen(p.since)) : ""}${p.error ? ' <span class="warn">' + esc(p.error) + "</span>" : ""}`],
      ["Version", `${esc(p.version || "unknown")}${p.version_mismatch ? ` <span class="warn">(${esc(verSkewNote(p, h.version || prs.hubVersion))})</span>` : ""}`],
    ];
    if (seen) rows.push(["Last seen", esc(fmtWhen(seen))]);
    return `<div class="pr-sec pr-partsec" data-part="${esc(p.name)}"><h3>${esc(partLabel(p))}</h3><dl class="pr-kv">${rows.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${v}</dd>`).join("")}</dl></div>`;
  }).join("");
}

function renderPeersList() {
  const r = prs.route;
  const hosts = listedHosts();
  $("pr-count").textContent = hosts.length ? `${hosts.length} host${hosts.length === 1 ? "" : "s"}` : "";
  if (!hosts.length) { $("pr-items").innerHTML = agentsSrc.at ? '<div class="pr-empty">No hosts.</div>' : srcWaitHtml(agentsSrc); return; }
  const html = hosts.map((h) => {
    const st = peerStatusOf(h) === "ok" && (h.part_issues || []).length ? "warn" : peerStatusOf(h); // a part of it needs attention
    const mis = h.version_mismatch ? ` · <span class="warn">${esc(verSkewNote(h, prs.hubVersion))}</span>` : "";
    const def = peerDefaultText(h.name);
    const old = prs.cfg[h.name] && prs.cfg[h.name].state === "old" ? " · <span class=\"warn\">needs an upgrade for settings</span>" : "";
    return `<a class="pr-card${r.name === h.name ? " current" : ""}" href="${esc(peerHash(h.name))}" data-name="${esc(h.name)}">
      <span class="pr-name"><span class="pr-st ${esc(st)}" aria-hidden="true"></span>${esc(h.name)}${h.local ? ' <span class="pr-meta">(this host)</span>' : ""}${hostNeedsSignin(h.name) ? '<span class="pr-need" role="img" aria-label="an agent here is signed out" title="An agent on this host is signed out"></span>' : ""}</span>
      <span class="pr-meta">${esc(peerStatusText(h))} · ${esc(h.version || "version unknown")}${mis} · ${h.no_agents ? "no agents here" : (h.agents || 0) + " agent" + (h.agents === 1 ? "" : "s")}</span>
      ${partsLine(h)}${readyIssues(h.name).length ? `<span class="pr-meta warn" data-ready>${esc(readyIssues(h.name).join(" · "))}</span>` : ""}${wakeOf(h) ? `<span class="pr-meta">${esc(wakeWhat(wakeOf(h)))}</span>` : ""}${def || old ? `<span class="pr-meta">${esc(def)}${old}</span>` : ""}${phHost(h.name) && !phHost(h.name).adopted ? `<span class="pr-meta pr-spend">built from the app · ${esc(phSpendText(phHost(h.name)))}</span>` : ""}</a>${wakeOf(h) ? `<div class="wk-line" data-wk-for="${esc(h.name)}">${wakeAction(h, wakeOf(h))}</div>` : ""}${runsHtml(h)}${histHtml(h)}`;
  }).join("");
  const nudge = rls.data && rls.data.needs_you && rls.data.todo
    ? `<a class="pr-nudge" href="${RELEASES_HASH}">${esc(rls.data.todo.release.version)} needs you: ${esc(rls.data.needs_text || "see the Releases tab")} →</a>` : "";
  // Add host…: where a provisioner is set up. A build in progress says so, and the link opens its progress.
  const building = az.open && az.job && (az.job.state === "running" || az.job.state === "cleaning");
  const add = pz.nodes && pz.nodes.enabled
    ? `<a class="pr-browse" href="${ADD_HASH}" id="pr-add-host">${building ? "Adding " + esc(az.job.name || "a host") + "…" : "Add host…"}<span>${building ? "see its progress" : esc(pzDefaultNode() ? "built by " + pzDefaultNode() : "")}</span></a>` : "";
  // A provisioner's worker config whose cloud could not be read (an expired AWS login) is said here, for that config
  // only: the hosts of the other configs are listed and startable as usual.
  const cloud = ph.data && (ph.data.nodes || []).filter((n) => n.stale).map((n) => `${n.name}: ${n.stale}`);
  const cloudNote = cloud && cloud.length ? `<p class="pz-note warn pr-cloud" role="status">Not refreshed from the cloud: ${esc(cloud.join("; "))}</p>` : "";
  // The hosts the provisioners built, with their spend and Destroy…, under the list.
  const built = phCard();
  const all = add + html + cloudNote + (built ? `<div class="pr-built">${built}</div>` : "") + nudge;
  if ($("pr-items")._html !== all) { $("pr-items")._html = all; patchHTML($("pr-items"), all); }
  runTick();
}

// The Hosts | Releases tabs. The Releases tab carries an orange dot while a
// release needs the user.
function renderPeerTabs() {
  const r = prs.route, tab = r.tab || "hosts", rel = tab === "releases", add = tab === "add";
  $("peers").classList.toggle("tab-rel", rel);
  for (const b of document.querySelectorAll("#pr-tabs [data-tab]")) {
    const on = b.dataset.tab === (add ? "hosts" : tab); // Add host is a view of the Hosts tab

    b.setAttribute("aria-selected", String(on));
    b.tabIndex = on ? 0 : -1;
  }
  const need = !!(rls.data && rls.data.needs_you);
  const dot = $("pr-dot");
  dot.hidden = !need;
  dot.textContent = need ? "1" : "";
  dot.setAttribute("aria-label", need ? "a release needs you: " + (rls.data.needs_text || "") : "");
  $("pr-tab-rel").title = need ? (rls.data.needs_text || "") : "";
  $("pr-releases").hidden = !rel;
  $("pr-add").hidden = !add;
  document.querySelector("#peers .pr-panes").hidden = rel || add;
}

function fmtWhen(t) { const at = Date.parse(t); return Number.isNaN(at) ? "" : fmtAgo(at) + " ago"; }

function maxwNote(d, eff) {
  if (eff.max_workers_per_repo == null) return "This host is too old to apply a cap.";
  if (d.max_workers === "") return `Unset: the default of ${eff.max_workers_per_repo_source === "default" ? eff.max_workers_per_repo : 4} applies.`;
  return d.max_workers === "0" ? "0: no cap." : "A handoff over this waits, and starts when a worker in that repository finishes.";
}
function sweepNote(d, sw) {
  if (!d.sweep_on) return "Off: the hub still marks finished sessions as ready to remove, but removes nothing itself. You remove them in the removals review (or `comebye sweep` by hand).";
  const last = sw && sw.last_run_at ? `Last ran ${fmtWhen(sw.last_run_at)}: marked ${sw.last_marked}, ${sw.last_needs_look} need a look.` : "It has not run yet.";
  return `Removes finished sessions that have nothing to lose (clean, every commit in the default branch, nothing unpushed, checked on the host just before), and deletes their stale remote branches when git shows every commit is in the default branch and no pull request is open. Files no To do: what it did is on the board and in the removals review, and a deleted branch is logged with its SHA. Sessions that need a look stay in the review. ${last}`;
}
// ---- A model field: free text, with the host's model catalog in a list of its own (a combobox). Not a <datalist>:
// a browser filters one by what the field already holds, so a field with a model in it showed nothing else (and
// nothing at all once that model left the host's list), and Safari on iOS barely shows one. Opening the list (the
// arrow, a tap or focus, ArrowDown) shows the whole catalog with the current model marked; typing filters it.
// The open list is state (mcb), so a redraw of the screen draws it as it was; mcbPaint redraws one field in place.
const mcb = { id: "", q: null, act: -1 }; // the open field's id; q: the filter (null: everything); act: the highlighted option
const mcbReg = {};                        // field id -> { cat, saved, onPick } from its last draw
function mcbModels(id) {
  const r = mcbReg[id], cat = (r && r.cat) || {};
  const q = mcb.id === id && mcb.q ? mcb.q.trim().toLowerCase() : "";
  const terms = q.split(/\s+/).filter(Boolean);
  return (cat.models || []).filter((m) => terms.every((t) => `${m.provider || ""} ${m.id} ${m.name || ""}`.toLowerCase().includes(t)));
}
function mcbListHTML(id, value) {
  const r = mcbReg[id] || {}, cat = r.cat || {};
  if (cat.error) return `<div class="mcb-empty">Could not list the models here.</div>`;
  if (!cat.models) return `<div class="mcb-empty">Loading models…</div>`;
  const models = mcbModels(id);
  if (!models.length) return `<div class="mcb-empty">${cat.models.length ? `No model matches “${esc((mcb.q || "").trim())}”. Free text is kept as typed.` : "This host lists no models: type one."}</div>`;
  let prov = null, html = "";
  models.forEach((m, i) => {
    const p = m.provider || "";
    if (p && p !== prov) { html += `<div class="mcb-head" role="presentation">${esc(p)}</div>`; prov = p; }
    const cur = m.id === value;
    html += `<div class="mcb-opt${mcb.id === id && mcb.act === i ? " act" : ""}" role="option" id="${esc(id)}-o${i}" aria-selected="${cur}" data-mcb-opt="${esc(m.id)}">` +
      `<span class="mcb-tick" aria-hidden="true">${cur ? "✓" : ""}</span><span class="mcb-id">${esc(m.id)}</span>` +
      `${m.id === cat.default ? '<span class="mcb-badge">default</span>' : ""}</div>`;
  });
  return html;
}
// mcbWarn: a saved model the host no longer lists, with the catalog's default offered in its place.
function mcbWarnHTML(id, value) {
  const r = mcbReg[id] || {}, cat = r.cat || {};
  if (!value || value !== r.saved || !cat.models || !cat.models.length || cat.models.some((m) => m.id === value)) return "";
  const dflt = cat.default && cat.models.some((m) => m.id === cat.default) ? cat.default : "";
  return `<div class="pr-note warn mcb-warn" role="status">Not in this host's model list any more.${dflt
    ? ` Its default is <code>${esc(dflt)}</code>.<button type="button" class="mcb-use" data-mcb-use="${esc(dflt)}">Use ${esc(dflt)}</button>`
    : " Pick one from the list."}</div>`;
}
function modelCombo({ id, value, cat, saved, placeholder, attrs = "", onPick }) {
  mcbReg[id] = { cat: cat || {}, saved: saved || "", onPick };
  const open = mcb.id === id;
  const act = open && mcb.act >= 0 ? ` aria-activedescendant="${esc(id)}-o${mcb.act}"` : "";
  return `<div class="mcb" data-mcb="${esc(id)}"><div class="mcb-box">` +
    `<input type="text" id="${esc(id)}" ${attrs} value="${esc(value)}" role="combobox" aria-autocomplete="list" aria-expanded="${open}" aria-controls="${esc(id)}-list"${act} placeholder="${esc(placeholder || "")}" autocomplete="off" autocapitalize="off" spellcheck="false" maxlength="128">` +
    `<button type="button" class="mcb-arrow" tabindex="-1" aria-label="Show the models" aria-expanded="${open}" aria-controls="${esc(id)}-list" data-mcb-toggle="${esc(id)}"><svg viewBox="0 0 12 12" aria-hidden="true"><path d="M2.5 4.5 6 8l3.5-3.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/></svg></button></div>` +
    `<div class="mcb-list" id="${esc(id)}-list" role="listbox" aria-label="Models"${open ? "" : " hidden"}>${open ? mcbListHTML(id, value) : ""}</div>` +
    `<div class="mcb-warnbox" data-mcb-warn="${esc(id)}">${mcbWarnHTML(id, value)}</div></div>`;
}
// mcbPaint redraws one field's list, its open state and its warning from mcb, in place (no redraw of the screen).
function mcbPaint(id) {
  const inp = document.getElementById(id), list = document.getElementById(id + "-list");
  if (!inp || !list) return;
  const open = mcb.id === id, box = inp.closest(".mcb");
  inp.setAttribute("aria-expanded", String(open));
  box.querySelector(".mcb-arrow").setAttribute("aria-expanded", String(open));
  list.hidden = !open;
  list.innerHTML = open ? mcbListHTML(id, inp.value) : "";
  if (open && mcb.act >= 0) {
    inp.setAttribute("aria-activedescendant", `${id}-o${mcb.act}`);
    const o = document.getElementById(`${id}-o${mcb.act}`);
    if (o) o.scrollIntoView({ block: "nearest" });
  } else inp.removeAttribute("aria-activedescendant");
  if (open && mcb.act < 0 && mcb.q == null) { const cur = list.querySelector('[aria-selected="true"]'); if (cur) cur.scrollIntoView({ block: "nearest" }); }
  const w = box.querySelector("[data-mcb-warn]");
  if (w) w.innerHTML = mcbWarnHTML(id, inp.value);
}
function mcbOpen(id, q = null) {
  const was = mcb.id; mcb.id = id; mcb.q = q; mcb.act = -1;
  if (was && was !== id) mcbPaint(was);
  mcbPaint(id);
  // On a phone the list opens under the fold (and above the keyboard): bring it into view once, as it opens.
  const list = document.getElementById(id + "-list");
  if (list && !was) requestAnimationFrame(() => { if (mcb.id === id) list.scrollIntoView({ block: "nearest" }); });
}
function mcbClose() { const was = mcb.id; if (!was) return; mcb.id = ""; mcb.q = null; mcb.act = -1; mcbPaint(was); }
function mcbPick(id, model) {
  const inp = document.getElementById(id), r = mcbReg[id];
  if (!inp) return;
  inp.value = model;
  mcb.id = ""; mcb.q = null; mcb.act = -1;
  if (r && r.onPick) r.onPick(model);
  mcbPaint(id);
}
// initModelCombos binds the fields under root once (delegated, so a redrawn field needs nothing).
function initModelCombos(root) {
  const fieldOf = (t) => t && t.closest && t.closest("[data-mcb]");
  root.addEventListener("focusin", (ev) => {
    const t = ev.target;
    if (t.getAttribute && t.getAttribute("role") === "combobox" && fieldOf(t) && mcb.id !== t.id) mcbOpen(t.id);
  });
  root.addEventListener("focusout", (ev) => {
    const f = fieldOf(ev.target);
    if (f && mcb.id === f.dataset.mcb && !(ev.relatedTarget && f.contains(ev.relatedTarget))) mcbClose();
  });
  root.addEventListener("input", (ev) => {
    const t = ev.target;
    if (t.getAttribute("role") !== "combobox" || !fieldOf(t)) return;
    mcb.id = t.id; mcb.q = t.value; mcb.act = -1;
    mcbPaint(t.id);
  });
  // A press on the list or the arrow keeps the focus in the field (a blur would close the list under the finger).
  root.addEventListener("mousedown", (ev) => { if (ev.target.closest(".mcb-list, .mcb-arrow")) ev.preventDefault(); });
  root.addEventListener("click", (ev) => {
    const tg = ev.target.closest("[data-mcb-toggle]");
    if (tg) { const id = tg.dataset.mcbToggle; if (mcb.id === id) mcbClose(); else mcbOpen(id); document.getElementById(id)?.focus({ preventScroll: true }); return; }
    if (ev.target.getAttribute("role") === "combobox" && fieldOf(ev.target) && mcb.id !== ev.target.id) { mcbOpen(ev.target.id); return; } // a tap on a field whose list was closed
    const o = ev.target.closest("[data-mcb-opt]");
    if (o) { const id = fieldOf(o).dataset.mcb; mcbPick(id, o.dataset.mcbOpt); return; }
    const u = ev.target.closest("[data-mcb-use]");
    if (u) { const id = fieldOf(u).dataset.mcb; mcbPick(id, u.dataset.mcbUse); document.getElementById(id)?.focus({ preventScroll: true }); mcbClose(); }
  });
  root.addEventListener("keydown", (ev) => {
    const t = ev.target;
    if (t.getAttribute("role") !== "combobox" || !fieldOf(t)) return;
    const id = t.id, open = mcb.id === id, n = open ? mcbModels(id).length : 0;
    if (ev.key === "ArrowDown" || ev.key === "ArrowUp") {
      ev.preventDefault();
      if (!open || ev.altKey) { if (!open) mcbOpen(id); return; }
      if (!n) return;
      if (mcb.act < 0) { const at = mcbModels(id).findIndex((m) => m.id === t.value); mcb.act = at >= 0 ? at : (ev.key === "ArrowDown" ? -1 : n); }
      mcb.act = ev.key === "ArrowDown" ? Math.min(n - 1, mcb.act + 1) : Math.max(0, mcb.act - 1);
      mcbPaint(id);
    } else if ((ev.key === "Home" || ev.key === "End") && open && n && mcb.act >= 0) {
      ev.preventDefault(); mcb.act = ev.key === "Home" ? 0 : n - 1; mcbPaint(id);
    } else if (ev.key === "Enter" && open) {
      ev.preventDefault(); // never submit the form from an open list
      const m = mcbModels(id)[mcb.act];
      if (m) mcbPick(id, m.id); else mcbClose();
    } else if (ev.key === "Escape" && open) {
      ev.preventDefault(); ev.stopPropagation(); // close the list, not the screen
      mcbClose();
    } else if (ev.key === "Tab" && open) mcbClose();
  });
}

function peerSettingsForm(h, c, d) {
  const data = c.data;
  const installed = data.installed_kinds || [];
  const kindsAll = [...new Set([...installed, ...d.allowed, d.default_kind].filter(Boolean))];
  const modelKinds = data.model_kinds || [];
  const cats = prs.cats[h.name] || {};
  const eff = data.effective || {};
  const dsrc = eff.default_source === "flag" ? "Unset here: this host's -default-kind applies" : eff.default_source === "auto" ? "Unset: this host uses the kind most of its running agents use" : "";
  const sel = (k) => `<option value="${esc(k)}"${d.default_kind === k ? " selected" : ""}>${esc(k)}${installed.includes(k) ? "" : " (not installed)"}</option>`;
  const saved = Object.fromEntries(Object.entries((data.settings && data.settings.kinds) || {}).map(([k, v]) => [k, (v && v.model) || ""]));
  const lists = kindsAll.filter((k) => modelKinds.includes(k)).map((k) => {
    const v = d.kinds[k] || kindDraft(), cat = cats[k] || {};
    const pinEnded = v.pin_until && new Date(v.pin_until) <= new Date();
    const byPurpose = `<div class="pr-field"><span class="pr-lbl">For a handoff, by purpose</span><div class="pr-purposes">${MODEL_PURPOSES.map((p) =>
      `<label class="pr-purpose" for="pr-pm-${esc(k)}-${p}">${esc(p)}<input type="text" id="pr-pm-${esc(k)}-${p}" data-pmodel="${esc(k)}" data-purpose="${p}" maxlength="120" value="${esc((v.purposes[p] || {}).model || "")}" placeholder="the model above" autocomplete="off" spellcheck="false"></label>`).join("")}</div></div>
      <div class="pr-field"><span class="pr-lbl">Pin, for every handoff</span><div class="pr-purposes">
        <label class="pr-purpose" for="pr-pin-${esc(k)}">model<input type="text" id="pr-pin-${esc(k)}" data-pin="${esc(k)}" maxlength="120" value="${esc(v.pin_model)}" placeholder="no pin" autocomplete="off" spellcheck="false"></label>
        <label class="pr-purpose" for="pr-pinu-${esc(k)}">through (UTC)<input type="date" id="pr-pinu-${esc(k)}" data-pinuntil="${esc(k)}" value="${esc(pinLastDay(v.pin_until))}"></label></div>
        ${pinEnded ? `<div class="pr-note warn">This pin ended after ${esc(pinLastDay(v.pin_until))}: handoffs use the purpose's model again.</div>` : ""}</div>`;
    const think = k === "pi" ? `<div class="pr-field"><label for="pr-th-${esc(k)}">Thinking</label><select id="pr-th-${esc(k)}" data-think="${esc(k)}">
        <option value="">Agent's own${cat.default_thinking ? " (" + esc(cat.default_thinking) + ")" : ""}</option>
        ${(cat.thinking_levels || THINKING_LEVELS).map((l) => `<option value="${esc(l)}"${v.thinking === l ? " selected" : ""}>${esc(l)}</option>`).join("")}</select></div>` : "";
    return `<div class="pr-kind"><b>${esc(k)}</b><div class="pr-row">
      <div class="pr-field"><label for="pr-m-${esc(k)}">Model</label>${modelCombo({ id: "pr-m-" + k, value: v.model, cat: prs.catsLoading.has(h.name) ? {} : { models: [], ...cat }, saved: saved[k] || "", attrs: `data-model="${esc(k)}"`,
        placeholder: cat.default ? "Agent's own (" + cat.default + ")" : "Agent's own default", onPick: (m) => { if (prs.draft) { (prs.draft.kinds[k] ||= kindDraft()).model = m; refreshDirty(); } } })}</div>
      ${think}</div>${byPurpose}${cat.error ? `<div class="pr-note warn">Could not list ${esc(k)} models here: ${esc(cat.error)}</div>` : ""}</div>`;
  }).join("");
  const dirty = draftDirty();
  return `<form class="pr-form" id="pr-form" autocomplete="off">
    <div class="pr-field"><label for="pr-default">Default agent</label>
      <select id="pr-default"><option value="">No default (guess)</option>${kindsAll.map(sel).join("")}</select>
      <div class="pr-note">Used when a launch, handoff or plan step names no agent. A request that names another one still wins, with a warning.${dsrc ? " " + esc(dsrc) + "." : ""}</div></div>
    <div class="pr-field"><span class="pr-lbl" id="pr-allow-l">Allowed agents</span>
      <div class="pr-checks" role="group" aria-labelledby="pr-allow-l">${kindsAll.map((k) => `<label class="pr-check"><input type="checkbox" data-allow="${esc(k)}"${d.allowed.includes(k) ? " checked" : ""}>${esc(k)}</label>`).join("") || '<span class="pr-note">No agent is installed here.</span>'}</div>
      <div class="pr-note">${d.allowed.length ? "Only these are started here; anything else is refused." : "None ticked: any installed agent may be started."}${eff.allowed_source === "flag" && !d.allowed.length ? " This host's -allowed-kinds applies." : ""}</div></div>
    <div class="pr-field"><label for="pr-maxw">Most running workers per repository</label>
      <input type="number" id="pr-maxw" min="0" max="1000" step="1" inputmode="numeric" value="${esc(d.max_workers)}" placeholder="${esc(eff.max_workers_per_repo_source === "default" || eff.max_workers_per_repo == null ? "4 (default)" : String(eff.max_workers_per_repo))}" autocomplete="off">
      <div class="pr-note" id="pr-maxw-note">${maxwNote(d, eff)} Agents cannot change it.</div></div>
    ${d.sweep_known ? `<div class="pr-field"><span class="pr-lbl" id="pr-sweep-l">Finished sessions</span>
      <div class="pr-checks" role="group" aria-labelledby="pr-sweep-l"><label class="pr-check"><input type="checkbox" id="pr-sweep-on"${d.sweep_on ? " checked" : ""}>Clean up automatically</label>
        <label class="pr-check" for="pr-sweep-every">every <input type="number" id="pr-sweep-every" min="15" max="1440" step="5" inputmode="numeric" value="${esc(d.sweep_every)}" placeholder="60" autocomplete="off"${d.sweep_on ? "" : " disabled"}> minutes</label></div>
      <div class="pr-note" id="pr-sweep-note">${esc(sweepNote(d, data.sweep_loop))}</div></div>` : ""}
    ${d.auto_known ? `<div class="pr-field"><span class="pr-lbl" id="pr-auto-l">Releases</span>
      <div class="pr-checks" role="group" aria-labelledby="pr-auto-l"><label class="pr-check"><input type="checkbox" id="pr-auto-on"${d.auto_on ? " checked" : ""}>Roll out automatically</label></div>
      <div class="pr-note" id="pr-auto-note">${esc(d.auto_on ? "On: once a release you approved is tagged and its build is green, the hub rolls it out to every host, the hub last. Stopped machines are upgraded when they next start." : "Off: a tagged release waits for you to tap Roll out to all.")}</div></div>` : ""}
    ${d.roll_known ? `<div class="pr-field"><label for="pr-canary">Canary host</label>
      <input type="text" id="pr-canary" maxlength="64" value="${esc(d.canary)}" placeholder="${esc(canaryPlaceholder(data.rollout))}" autocomplete="off" spellcheck="false">
      <label class="pr-check" for="pr-soak">soak <input type="number" id="pr-soak" min="1" max="120" step="1" inputmode="numeric" value="${esc(d.soak_min)}" placeholder="10" autocomplete="off"> minutes</label>
      <div class="pr-note">Every rollout upgrades this host first, alone, and watches it before any other: a restart (a crash loop), a failed health check or a version that went back stops the rollout and files a To do. Empty is the default; <code>none</code> turns the canary off.</div></div>` : ""}
    ${lists ? `<div class="pr-field"><span class="pr-lbl">Model and thinking by agent</span>${lists}<div class="pr-note">Empty passes no flag: the agent uses its own setting. A handoff that names no model gets an unended pin first, then its purpose's model (work is a branch meant to land), then the model above; a model this host does not have is skipped, and the handoff says so. A request's model always wins, and the work and personal check runs on the model chosen.</div></div>` : ""}
    <div class="pr-acts"><button type="submit" class="btn primary" id="pr-save"${dirty && !prs.saving ? "" : " disabled"}>${prs.saving ? "Saving…" : "Save"}</button>
      <button type="button" class="btn" id="pr-revert"${dirty ? "" : " disabled"}>Revert</button>
      <span class="pr-note" id="pr-dirty">${dirty ? "Unsaved changes" : ""}</span></div>
  </form>`;
}

// ---- Sign an agent in on a host (internal/signin). The link comes from the host; the user opens it, copies the
// one-time code the page shows and pastes it here. Nothing is kept: the code goes to the host and out of the box.
const sis = { by: {}, watched: new Set() }; // by host: { agent, id, state, url, reason, message, method, err, copied }
const SIGNIN_STORE = "comebye.signin";
const sinBase = (host) => isLocalHostName(host) ? "/api/signin" : `/api/hosts/${encodeURIComponent(host)}/signin`;
function sinSave() {
  try { sessionStorage.setItem(SIGNIN_STORE, JSON.stringify(Object.fromEntries(Object.entries(sis.by).filter(([, v]) => v.id).map(([h, v]) => [h, { agent: v.agent, id: v.id }])))); } catch {}
}
function sinStored(host) {
  try { return (JSON.parse(sessionStorage.getItem(SIGNIN_STORE) || "{}") || {})[host] || null; } catch { return null; }
}
const sinActive = (v) => !!v && ["starting", "waiting_code", "checking"].includes(v.state);
// A call that keeps its answer's body on an error (a 409 carries the running sign-in).
async function sinCall(method, path, body) {
  try {
    const res = await fetch(path, { method, headers: { "Content-Type": "application/json" }, body: body === undefined ? undefined : JSON.stringify(body), signal: AbortSignal.timeout(15000) });
    return { status: res.status, body: await res.json().catch(() => ({})) };
  } catch (e) { return { status: 0, body: { message: e && e.name === "TimeoutError" ? "timed out — check the connection" : "could not reach the host" } }; }
}
function sinApply(host, snap) {
  const v = sis.by[host];
  if (!v || !snap) return;
  Object.assign(v, { id: snap.id, agent: snap.agent || v.agent, state: snap.state, url: snap.url || "", reason: snap.reason || "", message: snap.message || "", method: snap.method || "", code_input: snap.code_input !== false });
  v.err = "";
  sinSave();
  if (snap.state === "signed_in") peersLoadCfg(host, true); // the host probes again right after a sign-in
}
function sinFail(host, msg) {
  const v = sis.by[host];
  if (v) { v.state = "failed"; v.message = msg; v.reason = "error"; v.url = ""; sinSave(); }
}
function sinTick() {
  const hosts = Object.keys(sis.by).filter((h) => sinActive(sis.by[h]) && sis.by[h].id);
  for (const id of sis.watched) if (!hosts.some((h) => sis.by[h].id === id)) { unwatchJob(id); sis.watched.delete(id); }
  if (!hosts.length) return;
  for (const host of hosts) sinPoll(host);
}
// Each running sign-in is a job its host names (job:<id>) when its state moves.
function sinWatch() {
  for (const v of Object.values(sis.by)) if (sinActive(v) && v.id && !sis.watched.has(v.id)) { sis.watched.add(v.id); watchJob(v.id, sinTick); }
}
// The host itself says it has no such sign-in: the only answer that ends one the page holds. A 404 from the hub on the
// way (it does not know the host for a moment: "unknown_host"; "not a proxied operation") is not that, nor is a time-out
// or a 5xx. Hosts before "no_signin" answered "not_found" with the manager's own words.
function sinGone(r) {
  if (!r || r.status !== 404 || !r.body) return false;
  return r.body.code === "no_signin" || (r.body.code === "not_found" && r.body.message === "no such sign-in");
}
async function sinPoll(host) {
  const v = sis.by[host];
  if (!v || !v.id) return;
  const r = await sinCall("GET", `${sinBase(host)}/${encodeURIComponent(v.id)}`);
  if (sis.by[host] !== v) return;
  if (r.status === 200) { v.attaching = false; sinApply(host, r.body); }
  else if (sinGone(r) && v.attaching) { delete sis.by[host]; sinSave(); } // a stale record of one that ended
  else if (sinGone(r)) sinFail(host, "The sign-in is gone (the host may have restarted). Try again.");
  // anything else (a hiccup, or a 404 that is not the host's own): keep the sign-in and what is shown, and ask again.
  // A re-attach stays "attaching" until the host has answered for it.
  renderPeers();
}
async function sinStart(host, agent) {
  const v = sis.by[host] = { agent, id: "", state: "starting", url: "", reason: "", message: "", method: "", err: "", copied: false, code_input: true };
  renderPeers();
  const r = await sinCall("POST", sinBase(host), { agent });
  if (sis.by[host] !== v) { // cancelled while starting: end what it started
    if (r.status === 200 && r.body.id) sinCall("DELETE", `${sinBase(host)}/${encodeURIComponent(r.body.id)}`);
    return;
  }
  if (r.status === 200) sinApply(host, r.body);
  else if (r.status === 409 && r.body.session) sinApply(host, r.body.session); // one is already running: attach to it
  else sinFail(host, r.body.message || "Could not start the sign-in");
  if (sinActive(v)) sinWatch();
  renderPeers();
}
async function sinSend(host) {
  const v = sis.by[host], box = $("si-code");
  if (!v || !box || v.sending) return;
  const code = box.value.trim();
  if (!code) { v.err = "Paste the code first."; $("pr-view")._html = ""; renderPeers(); return; }
  v.sending = true; v.err = "";
  const r = await sinCall("POST", `${sinBase(host)}/${encodeURIComponent(v.id)}/code`, { code });
  v.sending = false;
  if (r.status !== 400) box.value = ""; // never kept here
  if (sis.by[host] !== v) return;
  if (r.status === 200) { sinApply(host, r.body); sinWatch(); }
  else if (r.status === 400) v.err = r.body.message || "That is not a code.";
  else if (r.status === 404) sinFail(host, "The sign-in is gone. Try again.");
  else v.err = r.body.message || "Could not send the code.";
  $("pr-view")._html = ""; renderPeers();
}
async function sinCancel(host) {
  const v = sis.by[host];
  if (!v) return;
  delete sis.by[host]; sinSave();
  renderPeers();
  if (v.id && sinActive(v)) await sinCall("DELETE", `${sinBase(host)}/${encodeURIComponent(v.id)}`);
  peersLoadCfg(host, true);
}
function sinClose(host) { delete sis.by[host]; sinSave(); renderPeers(); }
// Back on a host's page: re-attach to a sign-in the page started before it was left or reloaded.
function sinReattach(host) {
  if (sis.by[host]) return;
  const st = sinStored(host);
  if (!st || !st.id) return;
  sis.by[host] = { agent: st.agent, id: st.id, state: "checking", url: "", reason: "", message: "", method: "", err: "", copied: false, code_input: true, attaching: true };
  sinPoll(host).then(() => { if (sinActive(sis.by[host])) sinWatch(); });
}

// What an installed agent's row says about its sign-in: a chip tone and text, and whether to offer the button.
function agentAuthOf(d, k) {
  const a = (d.agent_auth || {})[k], r = (d.agent_ready || {})[k];
  // Signed in (or nothing to sign in to) but not ready: its first-run setup, or no models. Done on the host itself.
  if (r && !r.ready && r.reason !== "sign_in") return { tone: "orange", text: READY_REASON[r.reason] || "Not ready", can: false, title: r.message || "" };
  if (!a) return null;
  if (a.method === "api_key") return { tone: "green", text: "Key set", can: false };
  if (a.state === "signed_in") return { tone: "green", text: "Signed in" + (a.method ? " · " + a.method : ""), can: false };
  if (a.state === "signed_out") return { tone: "orange", text: "Signed out", can: !!a.can_sign_in };
  return a.can_sign_in ? { tone: "", text: "Not checked", can: true } : { tone: "", text: "", can: false }; // nothing to say of an agent with no sign-in here
}
const SIGNIN_CHIP = { starting: ["orange", "Starting…"], waiting_code: ["orange", "Waiting for the code"], checking: ["orange", "Checking…"], signed_in: ["green", "Signed in"], failed: ["red", "Failed"] };
function signinDialog(h, v) {
  const [tone, label] = SIGNIN_CHIP[v.state] || ["", v.state];
  const head = `<div class="si-head"><h4 id="si-title">Sign in to ${esc(v.agent)} on ${esc(h.name)}</h4><span class="chip ${tone}" id="si-chip" role="status">${esc(label)}${v.state === "signed_in" && v.method ? " · " + esc(v.method) : ""}</span></div>`;
  let body = "", acts = "";
  if (v.state === "starting") body = `<div class="pr-note">Asking ${esc(h.name)} for a sign-in link…</div>`;
  else if (v.state === "waiting_code") {
    body = `<div class="si-step"><span class="si-n">1</span><div class="si-col"><div>Open this link and sign in. It signs ${esc(v.agent)} in on ${esc(h.name)}.</div>
        <div class="si-link"><code id="si-url" tabindex="0">${esc(v.url)}</code><button type="button" class="btn" id="si-copy" data-si="copy">${v.copied ? "Copied" : "Copy"}</button></div>
        <a class="si-open" href="${esc(v.url)}" target="_blank" rel="noopener noreferrer">Open the link</a></div></div>
      <div class="si-step"><span class="si-n">2</span><div class="si-col"><label for="si-code">Paste the code that page shows</label>
        <div class="si-send"><input type="text" id="si-code" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false" inputmode="text" maxlength="512" placeholder="Code">
        <button type="button" class="btn primary" data-si="send"${v.sending ? " disabled" : ""}>${v.sending ? "Sending…" : "Send"}</button></div>
        ${v.err ? `<div class="pr-note warn" role="alert">${esc(v.err)}</div>` : ""}</div></div>`;
    acts = `<button type="button" class="btn" data-si="cancel">Cancel</button>`;
  } else if (v.state === "checking") {
    body = `<div class="pr-note">Checking that ${esc(v.agent)} is signed in on ${esc(h.name)}…</div>`;
    acts = `<button type="button" class="btn" data-si="cancel">Cancel</button>`;
  } else if (v.state === "signed_in") {
    body = `<div class="pr-note">${esc(v.agent)} is signed in on ${esc(h.name)}.</div>`;
    acts = `<button type="button" class="btn primary" data-si="close">Done</button>`;
  } else { // failed
    body = `<div class="pr-note err" role="alert">${esc((v.message || "The sign-in failed.").replace(/^./, (c) => c.toUpperCase()))}</div>`;
    acts = `<button type="button" class="btn primary" data-si="retry">Try again</button><button type="button" class="btn" data-si="close">Close</button>`;
  }
  if (v.state === "starting") acts = `<button type="button" class="btn" data-si="cancel">Cancel</button>`;
  return `<div class="si-dialog" role="dialog" aria-labelledby="si-title" data-state="${esc(v.state)}">${head}${body}${acts ? `<div class="si-acts">${acts}</div>` : ""}</div>`;
}
function agentRows(h, d, cats) {
  const kinds = d.installed_kinds || [];
  if (!kinds.length) return '<span class="pr-note">None found on this host.</span>';
  const v = sis.by[h.name];
  return `<div class="pr-agents">` + kinds.map((k) => {
    const ct = cats[k], au = agentAuthOf(d, k);
    const meta = [ct && ct.models ? `${ct.models.length} model${ct.models.length === 1 ? "" : "s"}` : "", ct && ct.default ? ct.default : ""].filter(Boolean).join(" · ");
    const mine = v && v.agent === k;
    let tone = au ? au.tone : "", text = au ? au.text : "";
    if (mine && v.state !== "signed_in") [tone, text] = SIGNIN_CHIP[v.state] || [tone, text];
    const btn = au && au.can && !mine && !(v && sinActive(v)) ? `<button type="button" class="btn si-btn" data-signin="${esc(k)}">Sign in</button>` : "";
    const tip = au && au.title ? ` title="${escAttr(au.title)}"` : "";
    return `<div class="pr-agent" data-agent="${esc(k)}"><div class="pa-name"><b>${esc(k)}</b>${meta ? `<span class="pr-note">${esc(meta)}</span>` : ""}</div>${text ? `<span class="chip ${tone}" data-chip="${esc(k)}"${tip}>${esc(text)}</span>` : ""}${btn}</div>`;
  }).join("") + `</div>` + (v ? signinDialog(h, v) : "");
}
// A host with an agent signed out, or whose first-run setup is not done, needs the user: the orange dot on its row in the
// list. A kind with no models only says so in the card's line (an unused pi on a host is not a reason to call the user).
function hostNeedsSignin(name) {
  const c = prs.cfg[name];
  return !!(c && c.state === "ok" && (Object.values(c.data.agent_auth || {}).some((a) => a && a.state === "signed_out" && a.method !== "api_key") ||
    Object.values(c.data.agent_ready || {}).some((r) => r && !r.ready && (r.reason === "sign_in" || r.reason === "first_run"))));
}
// What stops a host's agents taking work (readiness.go): "Claude: not signed in". Handoffs to that kind are held until it passes.
const READY_REASON = { sign_in: "Not signed in", first_run: "First-run setup not done", no_models: "No models" };
const KIND_NAME = { claude: "Claude", pi: "pi", codex: "Codex" };
function readyIssues(name) {
  const c = prs.cfg[name];
  if (!c || c.state !== "ok") return [];
  const out = Object.entries(c.data.agent_ready || {}).filter(([, r]) => r && !r.ready)
    .map(([k, r]) => `${KIND_NAME[k] || k}: ${(READY_REASON[r.reason] || "not ready").toLowerCase()}`);
  const miss = Object.entries(c.data.tools || {}).filter(([, ok]) => !ok).map(([t]) => t);
  if (miss.length) out.push("missing " + miss.join(", "));
  return out;
}
// The host page's line on the tools a worker needs there (git, gh).
function toolsLine(d) {
  const t = Object.entries(d.tools || {});
  if (!t.length) return "";
  const miss = t.filter(([, ok]) => !ok).map(([k]) => k), have = t.filter(([, ok]) => ok).map(([k]) => k);
  return `<div class="pr-sec"><h3>Worker tools</h3><div class="pr-note${miss.length ? " warn" : ""}" data-tools>${miss.length ? `Missing: ${esc(miss.join(", "))}. Workers here cannot use ${miss.length === 1 ? "it" : "them"}.` : ""}${have.length ? `${miss.length ? " " : ""}Present: ${esc(have.join(", "))}.` : ""}</div></div>`;
}

function renderPeerView() {
  const r = prs.route, view = $("pr-view");
  $("peers").classList.toggle("in-peer", !!r.name);
  if (!r.name) { view.dataset.name = ""; view._html = ""; patchHTML(view, '<div class="pr-empty" style="margin:auto;text-align:center">Pick a host from the list.</div>'); return; }
  const h = (state.hosts || []).find((x) => x.name === r.name);
  if (!h) { view.dataset.name = ""; view._html = ""; patchHTML(view, `<div class="pr-empty" style="margin:auto;text-align:center">${agentsSrc.at ? "That host is gone." : srcWaitHtml(agentsSrc)}</div>`); return; }
  const c = prs.cfg[h.name] || { state: "loading" };
  if (view.dataset.name !== h.name) { // a different host: a fresh form, and its models
    view.dataset.name = h.name;
    prs.draft = c.state === "ok" ? draftFrom(h.name, c.data) : null;
    if (c.state === "ok") peersLoadCats(h.name);
  }
  if (c.state === "ok" && (!prs.draft || prs.draft.host !== h.name)) { prs.draft = draftFrom(h.name, c.data); peersLoadCats(h.name); }
  const st = peerStatusOf(h), info = prs.info[h.name], wx = wakeOf(h);
  // A worker the cloud says is stopped is stopped, not "down, no response".
  const statusRow = wx
    ? `${wx.kind === "starting" ? "Starting" : wx.kind === "failed" ? "Stopped (failed to start)" : "Stopped"}${wx.p && wx.p.stopped_at && wx.kind !== "starting" ? " since " + esc(fmtWhen(wx.p.stopped_at)) : ""}`
    : `${esc(peerStatusText(h))}${h.since && st !== "ok" ? " since " + esc(fmtWhen(h.since)) : ""}${h.error ? ' <span class="warn">' + esc(h.error) + "</span>" : ""}`;
  const rows = [
    ["Status", statusRow],
    ["Version", `${esc(h.version || "unknown")}${h.version_mismatch ? ` <span class="warn">(${esc(verSkewNote(h, prs.hubVersion))})</span>` : ""}`],
    ["Agents", h.no_agents ? "none by design (no herdr here)" : String(h.agents || 0)],
  ];
  if (h.last_seen && !h.local) rows.push(["Last seen", esc(fmtWhen(h.last_seen))]);
  if ((h.part_issues || []).length) rows.push(["Needs attention", `<span class="warn">${esc(h.part_issues.join("; ").replace(/^./, (c) => c.toUpperCase()))}</span>`]);
  if (info) {
    rows.push(["Address", (info.urls || []).map(esc).join("<br>")]);
    rows.push(["Source", info.source === "static" ? "Static: set in the hub's -peers, changed by editing its environment" : "Added" + (info.added_by ? " by " + esc(info.added_by) : "") + (info.added_at ? " " + esc(fmtWhen(info.added_at)) : "")]);
  } else if (h.local) rows.push(["Source", "This host"]);
  let reach = "", body = "";
  if (c.state === "ok") {
    const d = c.data, l = d.launch || {};
    rows.push(["Starting agents", l.enabled ? "On" : `<span class="warn">Off: ${esc(l.reason || "not available")}</span>`]);
    const cats = prs.cats[h.name] || {};
    sinReattach(h.name);
    reach = `<div class="pr-sec"><h3>Installed agents</h3>${agentRows(h, d, cats)}</div>` + toolsLine(d);
    if (d.effective && d.effective.notice) reach += `<div class="pr-sec"><div class="pr-note warn">${esc(d.effective.notice)}</div></div>`;
    const s = d.settings || {};
    body = `<div class="pr-sec"><h3>Defaults for this host</h3>${peerSettingsForm(h, c, prs.draft)}
      <div class="pr-note">${s.rev ? "Revision " + s.rev + (s.updated_by ? " · set by " + esc(s.updated_by) : "") + (s.updated_at ? " · " + esc(fmtWhen(s.updated_at)) : "") : "Nothing has been set on this host yet."}</div></div>`;
  } else if (c.state === "old") {
    body = `<div class="pr-sec"><h3>Defaults for this host</h3><div class="pr-note warn">This host runs ${esc(h.version || "an older version")}, which has no host settings. Upgrade it to set a default agent, model and thinking level.</div></div>`;
  } else if (c.state === "down") {
    body = `<div class="pr-sec"><h3>Defaults for this host</h3><div class="pr-note">Settings are kept on the host itself, ${wx ? "which is stopped" : "which is not answering"}. They can be edited again when it is back.</div></div>`;
  } else if (c.state === "err") {
    body = `<div class="pr-sec"><h3>Defaults for this host</h3><div class="pr-note warn">${esc(c.err || "Could not read the settings")}</div></div>`;
  } else body = '<div class="pr-sec"><div class="pr-note">Loading…</div></div>';
  const head = `<div class="pr-bar"><h2><span class="pr-st ${esc(st)}" aria-hidden="true"></span>${esc(h.name)}</h2></div>
    <div class="pr-sec"><h3>Host</h3><dl class="pr-kv">${rows.map(([k, v]) => `<dt>${esc(k)}</dt><dd>${v}</dd>`).join("")}</dl></div>`;
  // Keep the focus and caret in a field being typed in across a redraw.
  const ae = document.activeElement, keep = ae && view.contains(ae) && ae.id ? { id: ae.id, s: ae.selectionStart, e: ae.selectionEnd } : null;
  const wsec = wx ? `<div class="pr-sec wk-sec"><h3>${esc(wakeChip(wx))}</h3><div class="pr-note">${esc(wakeWhat(wx))}</div>${wakeAction(h, wx)}</div>` : "";
  const sx = wx ? null : stopOf(h); // a running provisioned worker: Stop, where a stopped one has Start
  const ssec = sx ? `<div class="pr-sec wk-sec"><h3>Running</h3><div class="pr-note">${esc([sx.provider || (sx.kind !== "openshell" ? sx.kind : ""), sx.type, phVia(h.name) ? "via " + phVia(h.name) : ""].filter(Boolean).join(" · "))}</div>${stopAction(h)}</div>` : "";
  const html = head + partsSec(h) + wsec + ssec + reach + body;
  if (view._html === html) return;
  view._html = html;
  const typed = document.getElementById("si-code"), typedV = typed && view.contains(typed) ? typed.value : "";
  patchHTML(view, html);
  const again = typedV && document.getElementById("si-code");
  if (again) again.value = typedV; // the code being pasted survives a redraw (it is never kept anywhere else)
  if (keep) {
    const el = document.getElementById(keep.id);
    if (el) { el.focus(); try { if (keep.s != null) el.setSelectionRange(keep.s, keep.e); } catch {} }
  }
}

function renderPeers() {
  if (!prs.route) return;
  renderPeerTabs();
  if (prs.route.tab === "releases") { renderReleases(); return; }
  if (prs.route.tab === "add") { renderAddHost(); return; }
  renderPeersList();
  renderPeerView();
}

function syncPeers() {
  if (location.hash === OLD_PRICES_HASH) history.replaceState(null, "", location.pathname + location.search + "#/peers"); // the Prices tab is gone
  const r = parsePeersRoute();
  const el = $("peers");
  const was = !el.hidden;
  prs.route = r;
  el.hidden = !r;
  if (!r) return;
  if (!was) {
    prs.cfg = {}; prs.cats = {}; prs.draft = null; $("pr-view").dataset.name = ""; $("pr-view")._html = "";
    rls.confirm = null; $("pr-releases")._html = ""; $("pr-add")._html = "";
    peersLoadAll(); // later reads: changed{releases}, the hosts on the agents stream, and the safety poll
  }
  renderPeers();
}

function closePeers() {
  vtLeave(location.pathname + location.search);
}
function peersBack() {
  if (prs.route && prs.route.name && !isDesktop()) location.hash = "#/peers";
  else closePeers();
}

async function peersSave() {
  const d = prs.draft;
  if (!d || prs.saving || !draftDirty()) return;
  prs.saving = true;
  $("pr-view")._html = ""; renderPeers();
  try {
    const data = await api(settingsBase(d.host), { method: "PUT", body: JSON.stringify(draftBody(d)) });
    prs.cfg[d.host] = { state: "ok", data };
    prs.draft = draftFrom(d.host, data);
    toast("Saved");
  } catch (e) {
    if (e.code === "rev_conflict") {
      toast("Someone else changed these settings. Reloaded; check them and save again.", true);
      prs.draft = null;
      await peersLoadCfg(d.host, true);
    } else toast(e.message, true);
  }
  prs.saving = false;
  $("pr-view")._html = ""; renderPeers();
}

function initPeers() {
  $("pr-back").addEventListener("click", peersBack);
  $("pr-tabs").addEventListener("click", (ev) => {
    const b = ev.target.closest("[data-tab]");
    if (b) location.hash = tabHash(b.dataset.tab);
  });
  $("pr-tabs").addEventListener("keydown", (ev) => {
    if (ev.key !== "ArrowLeft" && ev.key !== "ArrowRight") return;
    ev.preventDefault();
    const tabs = [...document.querySelectorAll("#pr-tabs [data-tab]")].filter((b) => !b.hidden);
    const at = tabs.findIndex((b) => b.getAttribute("aria-selected") === "true");
    const next = tabs[Math.max(0, Math.min(tabs.length - 1, at + (ev.key === "ArrowRight" ? 1 : -1)))];
    location.hash = tabHash(next.dataset.tab);
    next.focus();
  });
  initSizePicker();
  initAddHost();
  initProvHosts();
  $("pr-releases").addEventListener("click", (ev) => {
    const b = ev.target.closest("[data-rel]");
    if (b && !b.disabled) relClick(b.dataset.rel, b.dataset.host);
  });
  $("pr-releases").addEventListener("change", (ev) => {
    // The confirm's "Skip the soak": kept on the confirm, sent with it.
    if (ev.target.matches("[data-rel-skip-soak]") && rls.confirm && rls.confirm.k === "rollout") { rls.confirm.skip_soak = ev.target.checked; renderReleases(); }
  });
  $("peers").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.stopPropagation(); peersBack(); } });
  const v = $("pr-view");
  initModelCombos(v);
  const touch = () => { v._html = ""; /* the dirty marks change; the fields keep what was typed */ };
  v.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && ev.target.id === "si-code") { ev.preventDefault(); sinSend(prs.route.name); }
  });
  v.addEventListener("input", (ev) => {
    const d = prs.draft, t = ev.target;
    if (!d) return;
    if (t.id === "pr-maxw") { d.max_workers = t.value.replace(/[^0-9]/g, ""); refreshDirty(); const n = $("pr-maxw-note"), c = prs.cfg[d.host]; if (n && c && c.data) n.textContent = maxwNote(d, c.data.effective || {}) + " Agents cannot change it."; }
    else if (t.id === "pr-sweep-every") { d.sweep_every = t.value.replace(/[^0-9]/g, ""); refreshDirty(); }
    else if (t.id === "pr-canary") { d.canary = t.value; refreshDirty(); }
    else if (t.id === "pr-soak") { d.soak_min = t.value.replace(/[^0-9]/g, ""); refreshDirty(); }
    else if (t.dataset.model) { (d.kinds[t.dataset.model] ||= kindDraft()).model = t.value; refreshDirty(); }
    else if (t.dataset.pmodel) { const kd = (d.kinds[t.dataset.pmodel] ||= kindDraft()); (kd.purposes[t.dataset.purpose] ||= { model: "", thinking: "" }).model = t.value; refreshDirty(); }
    else if (t.dataset.pin) { (d.kinds[t.dataset.pin] ||= kindDraft()).pin_model = t.value; refreshDirty(); }
  });
  v.addEventListener("change", (ev) => {
    const d = prs.draft, t = ev.target;
    if (!d) return;
    if (t.id === "pr-default") d.default_kind = t.value;
    else if (t.id === "pr-sweep-on") d.sweep_on = t.checked;
    else if (t.id === "pr-auto-on") d.auto_on = t.checked;
    else if (t.dataset.allow) d.allowed = t.checked ? [...new Set([...d.allowed, t.dataset.allow])] : d.allowed.filter((k) => k !== t.dataset.allow);
    else if (t.dataset.think) (d.kinds[t.dataset.think] ||= kindDraft()).thinking = t.value;
    else if (t.dataset.pinuntil) (d.kinds[t.dataset.pinuntil] ||= kindDraft()).pin_until = pinEndOf(t.value);
    else return;
    touch(); renderPeers();
  });
  v.addEventListener("submit", (ev) => { ev.preventDefault(); peersSave(); });
  v.addEventListener("click", (ev) => {
    const host = prs.route && prs.route.name;
    const si = ev.target.closest("[data-si], [data-signin]");
    if (si && host) {
      const a = si.dataset.signin, op = si.dataset.si, cur = sis.by[host];
      if (a) sinStart(host, a);
      else if (op === "send") sinSend(host);
      else if (op === "cancel") sinCancel(host);
      else if (op === "close") sinClose(host);
      else if (op === "retry" && cur) sinStart(host, cur.agent);
      else if (op === "copy" && cur) copyText(cur.url).then((ok) => { cur.copied = ok; toast(ok ? "Link copied" : "Could not copy: select the link and copy it", !ok); $("pr-view")._html = ""; renderPeers(); });
      return;
    }
    if (!ev.target.closest("#pr-revert")) return;
    const c = prs.cfg[prs.route.name];
    if (c && c.state === "ok") { prs.draft = draftFrom(prs.route.name, c.data); touch(); renderPeers(); }
  });
}

// refreshDirty updates the Save buttons while typing, without redrawing the
// field being typed in.
function refreshDirty() {
  const dirty = draftDirty();
  const save = $("pr-save"), rev = $("pr-revert");
  if (save) save.disabled = !dirty || prs.saving;
  if (rev) rev.disabled = !dirty;
  const n = $("pr-dirty");
  if (n) n.textContent = dirty ? "Unsaved changes" : "";
}
// peers (their versions and settings links) and releases.
cacheItem("peers", {
  has: () => prs.infoAt > 0,
  get: () => (Object.keys(prs.info || {}).length ? cacheCut({ info: prs.info, version: prs.hubVersion || "" }, 2000) : null),
  put: (d) => {
    if (!d || !d.info || typeof d.info !== "object" || !Object.keys(d.info).length) return false;
    prs.info = d.info;
    prs.hubVersion = typeof d.version === "string" ? d.version : "";
  },
  drop: () => { prs.info = {}; prs.hubVersion = ""; },
});
