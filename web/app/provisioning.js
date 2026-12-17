// Comebye, provisioning: provisioners, provisioned hosts, waking and stopping workers, and the Add host wizard. One of
// the app's plain scripts, loaded in web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ api esc escAttr fmtAgo hostOf hostStatus multiHost state toast toastActions unwatchJob watchJob
//   list: ledger renderList
//   chat: renderDetail
//   removals: agentById
//   peers: peerStatusOf prs renderPeers
//   launch: launch launchHostStopped openLaunch renderLaunchHosts renderLaunchStopped setLaunchHost
"use strict";


/* ---------- Provisioners: who can build a host, and the sizes the Add host wizard offers ---------- */
//
// The hub asks a provisioner (a peer that holds cloud credentials;
// -provision-host sets the default) for two things: which credentials it has
// (present or missing, never a value) and its price list, which the wizard's
// size step reads. The hub caches both for five minutes; Recheck and Refresh
// ask again now. The price a spot launch pays is read live at the review step
// (the plan's spot_now), not from this list.
const pz = {
  nodes: null, nodesErr: "", loadingNodes: false,
  via: "", region: "", kind: "aws", small: false, sort: "price",
  cat: null, catErr: "", catKey: "", loading: false, loadingKey: "", seq: 0,
};
const PZ_CREDS = [
  ["aws", "AWS", "aws login"], ["gcp", "Google Cloud", "gcloud auth login"], ["tailnet", "Tailscale OAuth client", ""],
  ["openshell", "OpenShell gateway", "openshell gateway login"], ["kubevirt", "KubeVirt cluster", ""], ["ssh", "ssh key", ""],
];
const PZ_BANDS = { "<5%": 0, "5-10%": 1, "10-15%": 2, "15-20%": 3, ">20%": 4 };

// The region a node builds a kind of host in: the AWS config's region, or the region of the gcp config's zone.
function pzKindRegion(n, kind) {
  const pf = n && n.preflight;
  if (!pf) return "";
  if (kind === "gcp") return pf.gcp_zone ? pf.gcp_zone.replace(/-[a-z]$/, "") : "";
  return pf.region || "";
}
function pzDefaultNode() { const n = pz.nodes; return n ? (n.default || ((n.nodes || [])[0] || {}).name || "") : ""; }
function pzNode(name) { return ((pz.nodes && pz.nodes.nodes) || []).find((n) => n.name === name); }

async function loadProvNodes(force) {
  if (pz.loadingNodes || ledger.on !== true || !multiHost()) return;
  pz.loadingNodes = true;
  try {
    pz.nodes = force
      ? await api("/api/provision/refresh", { method: "POST", headers: { "X-Comebye-Csrf": (pz.nodes && pz.nodes.csrf) || "" }, body: JSON.stringify({ what: "nodes" }), timeout: 70000 })
      : await api("/api/provision/nodes", { timeout: 70000 });
    pz.nodesErr = "";
    if (!pz.via || !pzNode(pz.via)) pz.via = pzDefaultNode();
    const n = pzNode(pz.via);
    if (n && !pz.region) pz.region = (n.preflight && n.preflight.region) || "";
  } catch (e) {
    pz.nodesErr = e.message || "failed";
    if (e.code === "csrf") { pz.nodes = null; }
  } finally { pz.loadingNodes = false; }
  if (pz.nodes && pz.nodes.enabled) { azResume(); if (!ph.data) loadProvHosts(false); }
  renderPeers();
}

function pzCatPath(extra) {
  const q = new URLSearchParams({ kind: pz.kind, via: pz.via, region: pz.region });
  if (pz.small) q.set("small", "1");
  if (extra) for (const [k, v] of Object.entries(extra)) q.set(k, v);
  return "/api/provision/catalog?" + q;
}

async function loadProvCatalog(force) {
  const n = pzNode(pz.via);
  if (!n || !pz.region) return;
  const key = [pz.via, pz.kind, pz.region, pz.small].join("|");
  if (!force && pz.catKey === key && pz.cat && Date.now() - pz.cat._at < 60000) return;
  if (pz.loading && pz.loadingKey === key) return; // already asking this very question
  const seq = ++pz.seq; // an answer to a question the user has moved on from is dropped
  pz.loading = true; pz.loadingKey = key; pz.catErr = "";
  renderPeers();
  let res = null, err = null;
  try {
    res = force
      ? await api("/api/provision/refresh", { method: "POST", headers: { "X-Comebye-Csrf": (pz.nodes && pz.nodes.csrf) || "" }, body: JSON.stringify({ what: "catalog", via: pz.via, kind: pz.kind, region: pz.region, small: pz.small }), timeout: 340000 })
      : await api(pzCatPath(), { timeout: 340000 });
  } catch (e) { err = e; }
  if (seq !== pz.seq) return;
  if (res) { res._at = Date.now(); pz.cat = res; pz.catKey = key; }
  else {
    pz.catErr = err.code === "too_soon" ? "Prices were refreshed a moment ago: wait a few seconds." : err.code === "creds_expired" ? "creds_expired" : (err.message || "failed");
    if (err.code !== "too_soon") { pz.cat = null; pz.catKey = ""; }
  }
  pz.loading = false; pz.loadingKey = "";
  renderPeers();
}

function pzMoney(p) { return p == null ? "–" : "$" + (p >= 0.1 ? p.toFixed(3) : p.toFixed(4)); }
function pzAge(iso) { const t = Date.parse(iso); return Number.isNaN(t) ? "" : fmtAgo(t) + " ago"; }

function pzCredRows(n) {
  const pf = n.preflight;
  if (!pf) return `<p class="pz-note warn">${n.state === "offline" ? esc(n.name) + " is offline." : "No answer yet."} ${esc(n.error || "")}</p>`;
  return `<dl class="pz-creds">${PZ_CREDS.filter(([k]) => k !== "kubevirt" || pf.kubevirt).map(([k, label, fix]) => {
    const c = pf[k] || { state: "error" };
    const word = ({ ok: "present", missing: "missing", expired: "expired", error: "could not check" })[c.state] || c.state;
    const hint = c.state === "expired" && fix ? ` On ${esc(n.name)}, run <code>${esc(fix)}</code>.` : "";
    return `<dt>${esc(label)}</dt><dd class="pz-state ${esc(c.state)}">${esc(word)}</dd><dd class="pz-note">${esc(c.note || "")}${c.note && hint ? "." : ""}${hint}</dd>`;
  }).join("")}</dl>`;
}

function pzSortRows(rows) {
  const by = {
    price: (a, b) => (a.estimate_spot_usd_hour ?? 9e9) - (b.estimate_spot_usd_hour ?? 9e9),
    ondemand: (a, b) => (a.on_demand_usd_hour ?? 9e9) - (b.on_demand_usd_hour ?? 9e9),
    vcpu: (a, b) => b.vcpu - a.vcpu, memory: (a, b) => b.memory_gib - a.memory_gib,
    stops: (a, b) => (PZ_BANDS[a.interruption] ?? 9) - (PZ_BANDS[b.interruption] ?? 9),
  }[pz.sort] || (() => 0);
  return [...rows].sort((a, b) => (b.selectable - a.selectable) || by(a, b) || a.type.localeCompare(b.type));
}

function pzRow(r) {
  const spec = `<span class="pz-cell"><span class="pz-lb">vCPU</span>${r.vcpu}</span><span class="pz-cell"><span class="pz-lb">Memory</span>${r.memory_gib} GiB</span><span class="pz-cell"><span class="pz-lb">Arch</span>${esc(r.arch || "?")}</span>`;
  const prices = `<span class="pz-cell"><span class="pz-lb">Spot from</span>${pzMoney(r.spot_min_usd_hour)}</span><span class="pz-cell"><span class="pz-lb">On-demand</span>${pzMoney(r.on_demand_usd_hour)}</span><span class="pz-cell"><span class="pz-lb">Stops</span>${esc(r.interruption || "–")}</span><span class="pz-cell"><span class="pz-lb">≈ per hour</span><b>${pzMoney(r.estimate_spot_usd_hour)}</b></span>`;
  const tags = r.gpus ? `<span class="pz-tag">${r.gpus} GPU</span>` : "";
  return `<div class="pz-item${r.selectable ? "" : " off"}"><button type="button" class="pz-row" data-az-pick="${escAttr(r.type)}" aria-pressed="${az.type === r.type}"${r.selectable ? "" : " disabled"}>
    <span class="pz-type">${esc(r.type)}${tags}</span>${spec}${prices}</button>${r.note && az.type === r.type ? `<p class="pz-note warn az-rownote">${esc(r.note)}</p>` : ""}</div>`;
}

// The Add host view (#/peers/~add): the wizard, opened from the hosts list.
function renderAddHost() {
  const el = $("pr-add");
  let html;
  if (ledger.on !== true || !multiHost()) html = '<div class="pr-empty">Hosts are added on a hub with peers.</div>';
  else if (!pz.nodes) html = `<div class="pr-empty">${pz.nodesErr ? "Could not load: " + esc(pz.nodesErr) : "Loading…"}</div>`;
  else if (!pz.nodes.enabled) html = `<div class="pz-wrap"><div class="pz-card"><h3>No provisioner</h3><p class="pz-note">No peer here can add a host yet. Start a peer that holds the cloud login with <code>-provision-config</code> (the worker tool's config), and set <code>COMEBYE_PROVISION_HOST</code> on the hub to make it the default.</p></div></div>`;
  else if (!az.open) { azStart(""); return; } // opening the view starts the wizard (azStart draws it)
  else {
    html = azBody();
    if (az.step === 2 && !pz.cat && !pz.loading && !pz.catErr && pz.via && pz.region) setTimeout(() => loadProvCatalog(false), 0);
  }
  if (el._html !== html) {
    const keep = document.activeElement && el.contains(document.activeElement) ? document.activeElement.id || document.activeElement.dataset.azPick : "";
    const top = el.scrollTop;
    el._html = html; el.innerHTML = html; el.scrollTop = top;
    if (keep) {
      const f = el.querySelector("#" + CSS.escape(keep)) || el.querySelector(`[data-az-pick="${CSS.escape(keep)}"]`);
      if (f) f.focus({ preventScroll: true });
    }
  }
}

function pzCatalog(n) {
  const d = pz.cat, c = d.catalog;
  const stale = d.stale || c.degraded;
  const expired = (d.stale || "").startsWith("creds_expired") || c.degraded === "creds_expired";
  const banner = stale ? `<div class="pz-card pz-warn"><p class="pz-note warn">Prices from ${esc(pzAge(d.fetched_at) || "earlier")}: ${expired ? esc(n.name) + "'s AWS login expired. On " + esc(n.name) + ", run <code>aws login</code>, then Refresh." : "the last refresh failed (" + esc((d.stale || c.degraded).replace(/^creds_expired: ?/, "")) + ")."}</p></div>` : "";
  const rows = pzSortRows(c.rows || []);
  const src = c.sources || {};
  const SRC = { types: "Specs", on_demand: "On-demand", spot_price: "Spot (region)", spot_zones: "Spot per zone", spot_advisor: "Stops", placement: "Capacity" };
  const srcLine = ["types", "on_demand", "spot_price", "spot_zones", "spot_advisor"].filter((k) => src[k]).map((k) => {
    const x = src[k], gone = x.state === "missing";
    const why = gone && x.error === "creds_expired" ? ` (needs an AWS login on ${n.name})` : gone && k === "spot_zones" ? ` (needs an AWS login on ${n.name})` : "";
    return `<li><b>${SRC[k]}</b>: ${esc(x.source || "")}${gone ? " · unavailable" + esc(why) : " · " + esc(pzAge(x.fetched_at))}</li>`;
  }).join("");
  const est = c.estimate || {};
  return `${banner}<div class="pz-card"><h3>Choose a size · ${esc(c.region)}</h3>
    <div class="pz-bar">
      <div class="pz-field"><label for="pz-sort">Sort by</label><select id="pz-sort">${[["price", "Cheapest (spot, estimated)"], ["ondemand", "Lowest on-demand"], ["vcpu", "Most vCPU"], ["memory", "Most memory"], ["stops", "Fewest interruptions"]].map(([v, l]) => `<option value="${v}"${pz.sort === v ? " selected" : ""}>${l}</option>`).join("")}</select></div>
      <label class="pz-check"><input type="checkbox" id="pz-small"${pz.small ? " checked" : ""}>Show small sizes${d.hidden_small ? ` (${d.hidden_small} hidden)` : ""}</label>
      <button type="button" class="btn" id="pz-refresh"${pz.loading ? " disabled" : ""}>${pz.loading ? "Refreshing…" : "Refresh prices"}</button></div>
    <p class="pz-note">Hidden by default: under ${d.min_vcpu} vCPU or ${d.min_memory_gib} GiB, too small for an agent host. ≈ per hour is the lowest spot price plus ${pzMoney(est.ipv4_usd_hour)} for the public IPv4 and ${est.disk_gb || 0} GB of disk. ${pz.kind === "gcp" ? "Google Cloud prices are estimates from a built-in list, not live: a Spot VM is priced at about 40% of on-demand, and Google changes that without notice. Sessions do not survive a stop." : "Spot is the market price and sessions do not survive a stop. Arm (Graviton) types boot the arm64 Debian image."}</p>
    <div class="pz-head" aria-hidden="true"><span>Type</span><span>vCPU</span><span>Memory</span><span>Arch</span><span>Spot from</span><span>On-demand</span><span>Stops</span><span>≈ per hour</span></div>
    <div class="pz-list">${rows.map((r) => pzRow(r)).join("") || '<p class="pz-note">No sizes match.</p>'}</div>
    <details class="pz-src"><summary>Where each column comes from (through ${esc(n.name)}, ${esc(pzAge(d.fetched_at))})</summary><ul class="pz-note">${srcLine}</ul>
    <p class="pz-note">Specs, on-demand prices and the interruption band need no AWS login: they are AWS's public data. The region-wide spot price is from the feed behind AWS's spot-pricing page, which AWS does not document. Per-zone spot prices come from ${esc(n.name)}'s AWS login when it has one, and the review step reads the spot price again, live, for the size and zone chosen.</p></details></div>`;
}

// The wizard's node and size steps: Recheck, the sort, small sizes and Refresh prices.
function initSizePicker() {
  const el = $("pr-add");
  el.addEventListener("change", (ev) => {
    const t = ev.target;
    if (t.id === "pz-sort") pz.sort = t.value;
    else if (t.id === "pz-small") { pz.small = t.checked; loadProvCatalog(false); }
    else return;
    renderPeers();
  });
  el.addEventListener("click", (ev) => {
    const b = ev.target.closest("button");
    if (!b || b.disabled) return;
    if (b.id === "pz-recheck") loadProvNodes(true);
    else if (b.id === "pz-refresh") loadProvCatalog(true);
  });
}


/* ---------- Hosts built from the app: spend, and Destroy… ---------- */
//
// GET /api/provision/hosts: every host a provisioner built, with what it has
// cost so far (the provisioner's estimate from the cloud's launch and stop
// times, never the cloud's bill) and a total. Destroy… asks the node that
// built the host to save its sessions, then remove the VM, its tailnet node
// and its peer entry; the name is typed to confirm.
const ph = { data: null, err: "", loading: false, dest: null, watching: "", polling: false };

function phMoney(v) { return v == null ? "–" : "$" + (v >= 100 ? v.toFixed(0) : v >= 0.1 ? v.toFixed(2) : v.toFixed(3)); }
function phHost(name) { return ph.data && (ph.data.hosts || []).find((h) => h.name === name && h.state !== "destroyed") || null; }
// phVia is the node to name for a start or a stop: the one that lists the host, or "" when more than one does, so
// the hub chooses (the one that is up; of two, the dedicated in-cluster provisioner) and nobody has to pick.
function phVia(name) {
  const vias = new Set(((ph.data && ph.data.hosts) || []).filter((h) => h.name === name && h.state !== "destroyed").map((h) => h.via));
  return vias.size === 1 ? [...vias][0] || "" : "";
}

// phEnsure loads what the provisioners say about their hosts without the Peers screen being open, so that a
// session on a host that is down can say it is stopped. Asked again after half a minute if it did not come; an ask
// that ended with no answer (a failed or skipped nodes read, a failed hosts read) is asked again sooner, backing off
// from 2 s to that half minute while a host is down, whether or not a session stays open.
function phEnsure(retry) {
  if (ph.data || ph.asking) return;
  if (!retry && (ph.retryTimer || Date.now() - (ph.askedAt || 0) < 30000)) return;
  clearTimeout(ph.retryTimer); ph.retryTimer = 0;
  ph.asking = true; ph.askedAt = Date.now();
  (async () => {
    try {
      if (!pz.nodes) await loadProvNodes(false);
      if (pz.nodes && pz.nodes.enabled) await loadProvHosts(false);
    } catch (e) { /* a plain "unreachable" then */ }
    ph.asking = false;
    if (provUnknown() && state.hosts.some((h) => !h.local && h.status !== "ok")) {
      ph.backoff = Math.min((ph.backoff || 1000) * 2, 30000);
      ph.retryTimer = setTimeout(() => { ph.retryTimer = 0; phEnsure(true); }, ph.backoff);
    } else ph.backoff = 0;
    wakeRedraw();
  })();
}

// provUnknown: the provisioners have not said yet whether a host that is down is one they can start: no hosts
// answer yet, the nodes read failed, or it was skipped because the ledger had not loaded. False once they answered,
// and when no answer can be had (no ledger, one host, or no provisioner set up).
function provUnknown() {
  if (ph.data) return false;
  if (ph.asking) return true;
  if (ledger.on === false || (ledger.on === true && !multiHost())) return false;
  return pz.nodes ? !!pz.nodes.enabled : true;
}

async function loadProvHosts(force) {
  if (ledger.on !== true || !multiHost() || !(pz.nodes && pz.nodes.enabled)) return;
  // A read asked for while one is in flight (a job that just ended) runs after it: the one in flight may have left
  // before the change, and no poll comes to read it later.
  if (ph.loading) { ph.again = true; ph.againForce = ph.againForce || !!force; return; }
  ph.loading = true;
  try {
    ph.data = await api("/api/provision/hosts" + (force ? "?refresh=1" : ""), { timeout: 120000 });
    ph.err = "";
    wk.wakes = ph.data.wakes || {};
    if (Object.values(wk.wakes).some((w) => w.state === "starting")) wakeStartPoll(); // a wake begun elsewhere, or before a reload
  } catch (e) { ph.err = e.message || "failed"; }
  ph.loading = false;
  wakeRedraw();
  if (ph.again) { const f = ph.againForce; ph.again = ph.againForce = false; loadProvHosts(f); }
}

function phSpendText(h) {
  const sp = h.spend || {};
  if (h.adopted) return "spend n/a (made with the worker tool)";
  if (h.kind === "openshell" || h.kind === "kubevirt") return h.state === "destroyed" ? "not priced" : h.kind === "kubevirt" ? "not priced (cluster)" : "not priced (sandbox)";
  if (h.state === "destroyed") return `final bill ≈ ${phMoney(sp.usd)}`;
  return `≈ ${phMoney(sp.usd)} so far`;
}

function phRow(h) {
  const sp = h.spend || {};
  const live = h.state !== "destroyed" && h.state !== "gone";
  const burn = live && sp.usd_hour ? ` · ≈ ${phMoney(sp.usd_hour)}/h now` : "";
  const pct = h.budget_cap_usd > 0 ? Math.round(100 * (sp.usd || 0) / h.budget_cap_usd) : 0;
  const what = [h.kind === "openshell" ? "OpenShell sandbox" : h.kind === "kubevirt" ? "KubeVirt VM" : h.type, h.kind === "openshell" || h.kind === "kubevirt" ? "" : h.mode === "spot" ? "spot" : "on-demand", h.via, h.budget_cap_usd > 0 && h.state !== "destroyed" ? `cap ${phMoney(h.budget_cap_usd)} · ${pct}% used` : ""].filter(Boolean).join(" · ");
  const note = h.state === "destroyed"
    ? `Destroyed ${pzAge(h.destroyed)}.${h.data_disk_kept ? (h.kind === "kubevirt" ? " Its data disk was kept on the cluster's storage." : ` Its ${h.data_disk_gb} GB data disk was kept and goes on costing about ${phMoney(h.data_disk_gb * (h.disk_usd_gb_month || 0.08))} a month (not in this bill).`) : ""}`
    : h.state === "stopped" ? `${h.cap_stopped ? "Stopped at its budget cap " + pzAge(h.cap_stopped) : "Stopped" + (h.stopped_at ? " " + pzAge(h.stopped_at) : "")}; only its disks cost now.${h.destroy_due ? " Destroyed automatically " + (Date.parse(h.destroy_due) > Date.now() ? "in " + fmtAgo(Date.now() - (Date.parse(h.destroy_due) - Date.now())) : "now") + "." : ""}`
    : "";
  const fail = h.destroy_failed ? `<p class="pz-note warn" role="alert">The last destroy did not finish: ${esc(h.destroy_failed)}</p>` : "";
  const dest = ph.dest && ph.dest.name === h.name ? phDestroyPanel(h) : "";
  const btn = live && h.state !== "destroying" && !dest && !h.adopted ? `<button type="button" class="btn danger" data-ph-destroy="${escAttr(h.name)}">Destroy…</button>` : "";
  return `<li class="ph-row" data-ph="${escAttr(h.name)}"><div class="ph-line"><span class="ph-name">${esc(h.name)}</span><span class="ph-chip ${esc(h.state)}">${esc(h.state)}</span>
    <span class="ph-spend">${esc(phSpendText(h))}</span></div>
    <div class="ph-meta">${esc(what)}${esc(burn)}${h.price_from_cloud || h.kind === "openshell" || h.kind === "kubevirt" ? "" : " · price estimated"}</div>
    ${note ? `<div class="ph-meta">${esc(note)}</div>` : ""}${fail}${btn}${dest}</li>`;
}

function phDestroyPanel(h) {
  const d = ph.dest;
  if (d.job) return phDestroyProgress(h);
  const ok = d.confirm === h.name && !d.busy;
  const stopped = h.state === "stopped";
  return `<div class="ph-dest" role="group" aria-label="Destroy ${escAttr(h.name)}">
    <p class="pz-note">This saves ${esc(h.name)}'s sessions to the archive, then removes the ${h.kind === "openshell" ? "sandbox" : "VM"}, its tailnet node and its entry on the hub. If the sessions cannot be saved, nothing is destroyed. A destroyed host cannot be brought back.</p>
    ${h.kind === "openshell" ? "" : h.kind === "kubevirt" ? `<label class="pz-check"><input type="checkbox" id="ph-del"${d.del ? " checked" : ""}>Also delete the data disk (kept unless you tick this; it stays on the cluster's storage)</label>` : `<label class="pz-check"><input type="checkbox" id="ph-del"${d.del ? " checked" : ""}>Also delete the ${h.data_disk_gb} GB data disk (kept, it costs about ${phMoney(h.data_disk_gb * (h.disk_usd_gb_month || 0.08))} a month)</label>`}
    <label class="pz-check"><input type="checkbox" id="ph-lose"${d.lose ? " checked" : ""}>Do not save its sessions: they are lost${stopped ? ". A stopped host cannot be read, so this is needed" : ""}</label>
    <div class="pz-field"><label for="ph-confirm">Type <b>${esc(h.name)}</b> to confirm</label><input class="az-in" id="ph-confirm" value="${escAttr(d.confirm)}" autocomplete="off" autocapitalize="none" spellcheck="false"></div>
    ${d.err ? `<p class="pz-note warn" role="alert">${esc(d.err)}</p>` : ""}
    <div class="ph-acts"><button type="button" class="btn" id="ph-cancel">Cancel</button><button type="button" class="btn danger" id="ph-go"${ok ? "" : " disabled"}>${d.busy ? "Starting…" : "Destroy " + esc(h.name)}</button></div></div>`;
}

function phDestroyProgress(h) {
  const j = ph.dest.job;
  const running = j.state === "running";
  const log = (ph.dest.items || []).slice(-60).map((i) => esc(i.msg || "")).filter(Boolean).join("\n");
  let head;
  if (running) head = `<p class="pz-note" role="status">Destroying ${esc(h.name)}… saving its sessions first.</p>`;
  else if (j.state === "ok") head = `<div class="az-dry" role="status"><b>${esc(h.name)} is destroyed.</b> Its bill is final.</div>`;
  else head = `<div class="pz-card pz-warn" role="alert"><b>Not destroyed.</b> ${esc(j.msg || "The destroy did not finish.")}<br><span class="pz-note">Nothing more is billed than before; ${esc(h.name)} is still on the list. Fix the cause and try again.</span></div>`;
  return `<div class="ph-dest">${head}<details class="pz-src"${running ? " open" : ""}><summary>The provisioner's log</summary><pre class="az-plan ph-log">${log || "(nothing yet)"}</pre></details>
    ${running ? "" : '<div class="ph-acts"><button type="button" class="btn" id="ph-close">Close</button></div>'}</div>`;
}

function phCard() {
  if (!pz.nodes || !pz.nodes.enabled) return "";
  const d = ph.data;
  if (!d) return ph.err ? `<div class="pz-card pz-warn"><h3>Hosts built here</h3><p class="pz-note warn">Could not load: ${esc(ph.err)}</p></div>` : "";
  const hosts = d.hosts || [];
  if (!hosts.length && !ph.err) return "";
  const t = d.total || {};
  const old = (d.nodes || []).filter((n) => n.error);
  const age = Math.max(0, ...(d.nodes || []).map((n) => n.age_s || 0));
  return `<div class="pz-card" id="ph-card"><h3>Hosts built here</h3>
    <div class="ph-total" role="status"><b>≈ ${phMoney(t.usd)}</b> spent so far across ${hosts.length} host${hosts.length === 1 ? "" : "s"}${t.usd_hour ? ` · running now ≈ ${phMoney(t.usd_hour)}/h` : ""}</div>
    ${old.map((n) => `<p class="pz-note warn">${esc(n.name)}: ${esc(n.error)}. These figures are ${age >= 90 ? Math.round(age / 60) + " minutes" : "a moment"} old.</p>`).join("")}
    <ul class="ph-list">${hosts.map(phRow).join("")}</ul>
    <p class="pz-note">Spend is about right, not a bill: the cloud's launch and stop times, times the price recorded when the host launched, plus the public IPv4 while it runs and the disks. Updated every few minutes${age ? " (this view is " + (age >= 90 ? Math.round(age / 60) + " min" : age + " s") + " old)" : ""}.</p>
    <div class="pz-bar"><button type="button" class="btn" id="ph-refresh"${ph.loading ? " disabled" : ""}>${ph.loading ? "Refreshing…" : "Refresh spend"}</button></div></div>`;
}

async function phSubmit() {
  const d = ph.dest;
  if (!d || d.busy) return;
  d.busy = true; d.err = ""; renderPeers();
  try {
    const j = await api(`/api/provision/hosts/${encodeURIComponent(d.name)}/destroy`, { method: "POST", headers: azCsrf(), body: JSON.stringify({ via: (phHost(d.name) || {}).via || "", confirm: d.confirm, delete_data_disk: !!d.del, lose_sessions: !!d.lose }), timeout: 60000 });
    d.job = j; d.items = j.items || []; d.cursor = j.next || 0;
    phStartPoll();
  } catch (e) { d.err = e.message || "failed"; }
  d.busy = false;
  renderPeers();
}

function phStartPoll() { const d = ph.dest; if (d && d.job) { ph.watching = d.job.id; watchJob(d.job.id, phPoll); } }
function phStopPoll() { if (ph.watching) unwatchJob(ph.watching); ph.watching = ""; }
async function phPoll() {
  const d = ph.dest;
  if (!d || !d.job || ph.polling) { if (!d || !d.job) phStopPoll(); return; }
  ph.polling = true;
  try {
    const j = await api(`/api/provision/jobs/${encodeURIComponent(d.job.id)}?after=${d.cursor}`, { timeout: 20000 });
    d.items = d.items.concat(j.items || []); d.cursor = j.next; d.job = { ...d.job, state: j.state, msg: j.msg };
    if (j.state !== "running") {
      phStopPoll();
      ph.polling = false;
      await loadProvHosts(true);
    }
  } catch (e) { /* the next tick tries again */ }
  ph.polling = false;
  renderPeers();
}

function initProvHosts() {
  const el = $("pr-items"); // the "Hosts built here" card sits under the hosts list
  el.addEventListener("click", (ev) => {
    const b = ev.target.closest("button");
    if (!b || b.disabled) return;
    if (b.dataset.phDestroy) { ph.dest = { name: b.dataset.phDestroy, confirm: "", del: false, lose: (phHost(b.dataset.phDestroy) || {}).state === "stopped", busy: false, err: "", job: null, items: [], cursor: 0 }; renderPeers(); const c = $("ph-confirm"); if (c) c.focus(); }
    else if (b.id === "ph-cancel" || b.id === "ph-close") { ph.dest = null; renderPeers(); }
    else if (b.id === "ph-go") phSubmit();
    else if (b.id === "ph-refresh") loadProvHosts(true);
  });
  el.addEventListener("input", (ev) => {
    const t = ev.target;
    if (!ph.dest || ph.dest.job) return;
    if (t.id === "ph-confirm") { ph.dest.confirm = t.value; const go = $("ph-go"); if (go) go.disabled = !(ph.dest.confirm === ph.dest.name && !ph.dest.busy); }
    else if (t.id === "ph-del") ph.dest.del = t.checked;
    else if (t.id === "ph-lose") ph.dest.lose = t.checked;
  });
}

/* ---------- Stopped workers: a Start button (issue #66) ---------- */
//
// A worker that powered itself off is a provisioned host the cloud says is
// STOPPED: not a dead network. The hub knows it from the provisioners' look at
// their hosts (ph.data) and keeps a wake book (starting, up, failed) with the
// tool's own step line. Start asks the node that can start it; the page reads
// GET /api/provision/wake every moment or two until the host is up. A host
// stopped at its budget cap asks first: starting it again costs money.
const wk = { wakes: {}, confirm: "", busy: {}, err: {}, polling: false };

// wakeOf says what the hub knows of a peer that is not up: a stopped worker, one
// being started, or one that failed to start. null: an ordinary host.
function wakeOf(h) {
  if (!h || h.local || peerStatusOf(h) === "ok") return null;
  const w = wk.wakes[h.name], p = phHost(h.name);
  if (w && w.state === "starting") return { kind: "starting", step: w.step || "starting", w, p };
  if (!p || p.state !== "stopped") return null;
  if (w && w.state === "failed") return { kind: "failed", reason: w.reason || "it did not start", w, p };
  return { kind: "stopped", w, p };
}

function wakeWhat(x) {
  const p = x.p || {};
  const bits = [p.provider || (p.kind && p.kind !== "openshell" ? p.kind : ""), p.type];
  if (x.kind === "stopped") return `${p.cap_stopped ? "stopped at its budget cap " + pzAge(p.cap_stopped) : "idle off" + (p.stopped_at ? " " + pzAge(p.stopped_at) : "")}${bits.filter(Boolean).length ? " · " + bits.filter(Boolean).join(" · ") : ""}`;
  if (x.kind === "starting") return x.step;
  return `failed to start: ${x.reason}`;
}

function wakeChip(x) { return x.kind === "stopped" ? (x.p && x.p.cap_stopped ? "stopped: cap" : "stopped") : x.kind === "starting" ? "starting…" : "failed to start"; }

// The button (or the confirmation) for one host.
function wakeAction(h, x) {
  const n = escAttr(h.name);
  if (x.kind === "starting") return `<div class="wk-prog" role="status"><span class="wk-spin" aria-hidden="true"></span><span>${esc(x.step)}</span></div>`;
  if (wk.confirm === h.name) {
    const p = x.p || {}, cap = p.cap_stopped ? `stopped at its $${(p.budget_cap_usd || 0).toFixed(2)} budget cap, with about ${phMoney((p.spend || {}).usd)} spent` : "due to be destroyed";
    return `<div class="wk-confirm" role="alertdialog" aria-label="Start ${n}"><p class="pz-note warn">${esc(h.name)} was ${esc(cap)}. Starting it again costs more${p.cap_stopped ? ", and the cap will stop it again" : ""}. Start it anyway?</p>
      <div class="wk-acts"><button type="button" class="btn" data-wk-no="1">Cancel</button><button type="button" class="btn primary" data-wk-yes="${n}">Start anyway</button></div></div>`;
  }
  const err = wk.err[h.name] ? `<p class="pz-note warn" role="alert">${esc(wk.err[h.name])}</p>` : "";
  return `${err}<button type="button" class="btn wk-start" data-wk-start="${n}"${wk.busy[h.name] ? " disabled" : ""}>${wk.busy[h.name] ? "Starting…" : x.kind === "failed" ? "Start again" : "Start"}</button>`;
}

// The hub's book of host starts says job:wake when a start moves.
function wakeStartPoll() { watchJob("wake", wakePoll); }
async function wakePoll() {
  if (wk.polling) return;
  wk.polling = true;
  try {
    const d = await api("/api/provision/wake", { timeout: 20000 });
    wk.wakes = d.wakes || {};
    if (!Object.values(wk.wakes).some((w) => w.state === "starting")) {
      unwatchJob("wake");
      wk.polling = false;
      await loadProvHosts(true);
    }
  } catch (e) { /* the next tick tries again */ }
  wk.polling = false;
  wakeRedraw();
}

// launchHostSync: the picked host of the launch sheet came up (its folders load) or is still stopped (the note follows the wake).
function launchHostSync() {
  if (!launch.open || !launch.host) return;
  if (!launch.opts && !launchHostStopped(launch.host) && (hostStatus(launch.host) || {}).status === "ok" && $("ln-list").querySelector("[data-wk-launch]")) setLaunchHost(launch.host);
  else if (launchHostStopped(launch.host)) renderLaunchStopped(launch.host);
}

function wakeRedraw() {
  if (launch.open) {
    // The launch picker: tags follow the wake, and a host that came up loads its folders.
    renderLaunchHosts();
    launchHostSync();
  }
  if (state.selected && !agentById(state.selected) && (ph.data || ph.asking || !provUnknown())) renderDetail(); // a session of a host that is down: stopped, or not
  renderWakeBanner();
  if (typeof renderList === "function") renderList();
  if (prs.route) renderPeers();
}

async function wakeStart(name, confirmed) {
  const p = phHost(name);
  if (!confirmed && p && (p.cap_stopped || (p.destroy_due && Date.parse(p.destroy_due) <= Date.now()))) { wk.confirm = name; wakeRedraw(); return; }
  wk.confirm = ""; wk.busy[name] = true; wk.err[name] = ""; wakeRedraw();
  try {
    const d = await api(`/api/provision/hosts/${encodeURIComponent(name)}/start`, { method: "POST", headers: azCsrf(), body: JSON.stringify({ via: phVia(name), confirm_cap: !!confirmed }), timeout: 60000 });
    if (d.wake) wk.wakes[name] = d.wake;
    wakeStartPoll();
  } catch (e) {
    if (e.code === "needs_confirm") wk.confirm = name; else wk.err[name] = e.message || "failed";
  }
  wk.busy[name] = false;
  wakeRedraw();
}

// wakeWaitFor follows the wake of host until it is up (the call that began it
// answered 202 host_waking). It throws with the reason when it fails.
async function wakeWaitFor(host, first) {
  if (first) wk.wakes[host] = first;
  wakeStartPoll();
  wakeRedraw();
  const until = Date.now() + 14 * 60 * 1000;
  for (;;) {
    await new Promise((r) => setTimeout(r, 1500));
    let d;
    try { d = await api("/api/provision/wake", { timeout: 20000 }); } catch (e) { if (Date.now() > until) throw e; continue; }
    wk.wakes = d.wakes || wk.wakes;
    const w = wk.wakes[host];
    if (w && w.state === "up") { wakeRedraw(); return; }
    if (!w || w.state === "failed") { wakeRedraw(); throw new Error(`could not start ${host}: ${(w && w.reason) || "it did not start"}`); }
    if (Date.now() > until) throw new Error(`${host} did not start in time`);
  }
}

// apiWake is api() for an action on a worker that may be stopped: the hub
// answers 202 host_waking and starts it, this shows "starting kv1…" while it
// boots, then repeats the action. onWait says it is waiting (the caller shows it).
async function apiWake(host, path, opts, onWait) {
  let d = await api(path, opts);
  if (d && d.code === "host_waking") {
    if (onWait) onWait(host);
    await wakeWaitFor(host, d.wake);
    d = await api(path, opts);
  }
  return d;
}

// The banner above the composer of a session on a stopped worker. Opening the
// session does not start the host: this is how you do, or you just send.
function renderWakeBanner() {
  const el = $("wk-banner");
  if (!el) return;
  // The session may be gone from the list because its host is down: the id still names the host.
  const a = state.selected ? agentById(state.selected) : null;
  if (a) state.selName = a.name || "";
  const hn = state.selected ? hostOf(state.selected) : null;
  const h = hn ? hostStatus(hn) : null;
  if (h && !h.local && peerStatusOf(h) !== "ok") phEnsure();
  const x = h ? wakeOf(h) : null;
  if (!x) { el.hidden = true; el.textContent = ""; el.className = "wk-banner"; return; }
  // Keep a button that is being pressed: only redraw when the state changed.
  const key = [h.name, x.kind, x.step || x.reason || "", wk.confirm === h.name, !!wk.busy[h.name], wk.err[h.name] || ""].join("|");
  if (el.dataset.key === key && !el.hidden) return;
  el.dataset.key = key;
  el.hidden = false;
  el.className = "wk-banner " + x.kind;
  const title = x.kind === "starting" ? `Starting ${h.name}…` : x.kind === "failed" ? `${h.name} did not start` : `${h.name} is stopped. Start it?`;
  const sub = x.kind === "stopped" ? `Sending a message starts it (about 2 minutes) and your text is kept. ${state.selName ? state.selName + " may not survive the power-off: if it does not, you can resume or launch it again." : ""}` : x.kind === "failed" ? x.reason : "";
  el.innerHTML = `<p class="wk-title">${esc(title)}</p>${sub ? `<p class="wk-sub">${esc(sub)}</p>` : ""}${wakeAction(h, x)}`;
}

// A session that did not survive the power-off: said plainly, with a way on.
function sessionGoneToast(e, host) {
  const acts = [];
  if (e.parkId) acts.push({ label: "Resume", fn: () => apiWake(host, `/api/hosts/${encodeURIComponent(host)}/resume`, { method: "POST", body: JSON.stringify({ id: e.parkId }), timeout: 100000 }).then(() => toast("resumed"), (x) => toast(x.message, true)) });
  else acts.push({ label: "Launch again", fn: () => openLaunch() });
  toastActions(e.message, acts, 30000);
}

document.addEventListener("click", (ev) => {
  const b = ev.target.closest && ev.target.closest("[data-wk-start],[data-wk-yes],[data-wk-no]");
  if (!b || b.disabled) return;
  ev.preventDefault(); ev.stopPropagation();
  if (b.dataset.wkStart) wakeStart(b.dataset.wkStart, false);
  else if (b.dataset.wkYes) wakeStart(b.dataset.wkYes, true);
  else { wk.confirm = ""; wakeRedraw(); }
}, true);

/* ---------- Running workers: a Stop button ---------- */
//
// The counterpart of Start: a provisioned worker the cloud says is running can be
// stopped from its page, disks kept (POST /api/provision/hosts/{name}/stop). It
// asks first: whatever runs on the worker stops with it. The hub answers with a
// job, which the page follows until it ends; then Start is offered again.
const sp = { confirm: "", busy: {}, err: {}, jobs: {}, polling: false };

// stopOf: the provisioner's record of a peer that is up and running, so it can be stopped. null otherwise.
function stopOf(h) {
  if (!h || h.local || peerStatusOf(h) !== "ok") return null;
  const p = phHost(h.name);
  return p && p.state === "running" ? p : null;
}

function stopAction(h) {
  const n = escAttr(h.name), j = sp.jobs[h.name];
  if (j && j.state === "running") return `<div class="wk-prog" role="status"><span class="wk-spin" aria-hidden="true"></span><span>${esc(j.step || "stopping " + h.name)}</span></div>`;
  if (sp.confirm === h.name) {
    const ag = h.agents ? `Its ${h.agents} agent${h.agents === 1 ? "" : "s"} stop with it.` : "Nothing is running on it.";
    return `<div class="wk-confirm" role="alertdialog" aria-label="Stop ${n}"><p class="pz-note warn">Stop ${esc(h.name)}? ${esc(ag)} Its disks are kept, and Start brings it back.</p>
      <div class="wk-acts"><button type="button" class="btn" data-sp-no="1">Cancel</button><button type="button" class="btn danger" data-sp-yes="${n}">Stop it</button></div></div>`;
  }
  const done = j && j.state !== "running" ? (j.state === "ok" ? `<p class="pz-note" role="status">Stopped.</p>` : `<p class="pz-note warn" role="alert">The stop did not finish: ${esc(j.msg || j.state)}</p>`) : "";
  const err = sp.err[h.name] ? `<p class="pz-note warn" role="alert">${esc(sp.err[h.name])}</p>` : "";
  return `${done}${err}<button type="button" class="btn sp-stop" data-sp-stop="${n}"${sp.busy[h.name] ? " disabled" : ""}>${sp.busy[h.name] ? "Stopping…" : "Stop"}</button>`;
}

async function stopHost(name) {
  sp.confirm = ""; sp.busy[name] = true; sp.err[name] = ""; delete sp.jobs[name]; wakeRedraw();
  try {
    const d = await api(`/api/provision/hosts/${encodeURIComponent(name)}/stop`, { method: "POST", headers: azCsrf(), body: JSON.stringify({ via: phVia(name) }), timeout: 60000 });
    sp.jobs[name] = { id: d.id, state: d.state, msg: d.msg, cursor: d.next || 0, step: "" };
    watchJob(d.id, stopPoll);
  } catch (e) { sp.err[name] = e.message || "failed"; }
  sp.busy[name] = false;
  wakeRedraw();
}

async function stopPoll() {
  if (sp.polling) return;
  sp.polling = true;
  let open = false, ended = false;
  for (const [name, j] of Object.entries(sp.jobs)) {
    if (j.state !== "running") continue;
    try {
      const v = await api(`/api/provision/jobs/${encodeURIComponent(j.id)}?after=${j.cursor}`, { timeout: 20000 });
      const last = (v.items || []).filter((it) => it.msg).pop();
      sp.jobs[name] = { ...j, state: v.state, msg: v.msg, cursor: v.next, step: last ? last.msg : j.step };
      if (v.state === "running") open = true; else ended = true;
    } catch (e) { open = true; /* the next tick tries again */ }
  }
  for (const j of Object.values(sp.jobs)) if (j.state !== "running") unwatchJob(j.id);
  sp.polling = false;
  if (ended) await loadProvHosts(true);
  wakeRedraw();
}

document.addEventListener("click", (ev) => {
  const b = ev.target.closest && ev.target.closest("[data-sp-stop],[data-sp-yes],[data-sp-no]");
  if (!b || b.disabled) return;
  ev.preventDefault(); ev.stopPropagation();
  if (b.dataset.spStop) { sp.confirm = b.dataset.spStop; sp.err[sp.confirm] = ""; wakeRedraw(); }
  else if (b.dataset.spYes) stopHost(b.dataset.spYes);
  else { sp.confirm = ""; wakeRedraw(); }
}, true);

/* ---------- Add host: the wizard (Peers → Prices → Add host…) ---------- */
//
// node → size → options → review → progress, with the cost on every step.
// The hub validates and forwards to the provisioner (POST /api/provision/plan,
// POST /api/provision, GET /api/provision/jobs/{id}); credentials never come
// here. On a provisioner in dry-run mode every step runs, the stages are
// listed as planned, and nothing is created.
const az = {
  open: false, step: 1, type: "", spec: null, plan: null, planErr: "", planning: false, ack: false,
  key: "", submitting: false, err: "", job: null, cursor: 0, items: [], watching: "", polling: false, acting: false,
};
const AZ_STEPS = ["Node", "Size", "Options", "Review", "Progress"];
const AZ_STAGES = { sandbox: "Sandbox", settings: "Settings", network: "Network", ssh_key: "ssh key", data_disk: "Data disk", instance: "Instance", ssh: "ssh reach", bootstrap: "Bootstrap", tailnet: "Tailnet", agents: "Agents", hub: "Joins the hub", destroy: "Clean up", create: "Create", config: "Config" };
const AZ_NAME = /^[a-z][a-z0-9-]{0,28}[a-z0-9]$/;
const AZ_JOB_KEY = "comebye.addhost.job";

function azDefaults(type, kind) {
  if (kind === "openshell" || kind === "kubevirt") return { kind, name: "", idle_minutes: 120, destroy_after_hours: 72 };
  return { kind: kind === "gcp" ? "gcp" : "aws", name: "", type: type || "", spot: true, zone: "", boot_disk_gb: 20, data_disk_gb: 50, idle_minutes: 120, max_run: "24h", budget_cap_usd: 10, destroy_after_hours: 72 };
}
// A sandbox and a KubeVirt VM are made from the node's own config: no size, disks or price to pick.
function azSandbox() { return !!(az.spec && (az.spec.kind === "openshell" || az.spec.kind === "kubevirt")); }
function azKube() { return !!(az.spec && az.spec.kind === "kubevirt"); }
// What a node can build now: its kinds, from the preflight (a kind whose login is missing is disabled, with why).
function azKinds(n) { return (n && n.kinds) || [{ kind: "aws", label: "AWS spot or on-demand VM", ok: true }]; }
function azGCE() { return !!(az.spec && az.spec.kind === "gcp"); }
function azCsrf() { return { "X-Comebye-Csrf": (pz.nodes && pz.nodes.csrf) || "" }; }
function azRow() { const c = pz.cat && pz.cat.catalog; return c ? (c.rows || []).find((r) => r.type === az.spec.type) : null; }
function azNode() { return pzNode(pz.via); }
function azDry() { const n = azNode(); return !!(n && n.preflight && n.preflight.dry_run); }

function azStart(type) {
  az.open = true; az.step = type ? 3 : 1; az.type = type || "";
  az.spec = azDefaults(type, type ? "aws" : (az.spec && az.spec.kind) || "aws"); az.plan = null; az.planErr = ""; az.ack = false; az.key = ""; az.err = ""; az.job = null; az.cursor = 0; az.items = [];
  const n = azNode();
  pz.kind = az.spec.kind === "gcp" ? "gcp" : "aws";
  const own = pzKindRegion(n, pz.kind);
  if (own) pz.region = own;
  renderPeers();
}
function azClose() {
  az.open = false; azStopPoll();
  if (pz.kind !== "aws") { pz.kind = "aws"; pz.cat = null; pz.catKey = ""; const own = pzKindRegion(azNode(), "aws"); if (own) pz.region = own; }
  try { localStorage.removeItem(AZ_JOB_KEY); } catch (e) { /* storage may be unavailable */ }
  if (prs.route && prs.route.tab === "add") { location.hash = "#/peers"; return; } // back to the hosts it was opened from
  renderPeers();
}

// The estimate of the cost footer, from the cached price list (the review step
// shows the provisioner's own figure).
function azCost() {
  const r = azRow(), c = pz.cat && pz.cat.catalog, sp = az.spec;
  if (!r || !c) return null;
  const e = c.estimate || {};
  const extra = (e.ipv4_usd_hour || 0) + (sp.boot_disk_gb + sp.data_disk_gb) * (e.disk_usd_gb_month || 0) / 730;
  let base = sp.spot ? ((sp.zone && r.spot_usd_hour && r.spot_usd_hour[sp.zone] != null) ? r.spot_usd_hour[sp.zone] : r.spot_min_usd_hour) : r.on_demand_usd_hour;
  if (base == null) return null;
  const hour = base + extra;
  return { hour, day: hour * 24, hours: sp.budget_cap_usd / hour };
}
function azFoot() {
  if (azSandbox()) return `<b>no per-hour price</b><small>${azKube() ? "a KubeVirt VM runs on the cluster's own capacity" : "an OpenShell sandbox runs on the gateway's own capacity"}</small>`;
  const c = azCost(), sp = az.spec;
  const cost = c
    ? `<b>≈ ${pzMoney(c.hour)}/h · $${c.day.toFixed(2)}/day</b><small>${sp.spot ? (azGCE() ? "Spot VM, estimated" : "spot, market price") : "on-demand"} · the $${sp.budget_cap_usd} cap lasts about ${c.hours >= 100 ? Math.round(c.hours) : c.hours.toFixed(1)} h</small>`
    : `<b>≈ – /h</b><small>${sp.type ? "no price for " + esc(sp.type) : "choose a size to see the cost"}</small>`;
  return cost;
}
function azUpdateFoot() { const el = $("az-cost"); if (el) el.innerHTML = azFoot(); }

function azSteps() {
  const steps = azSandbox() ? AZ_STEPS.map((l) => (l === "Size" ? (azKube() ? "KubeVirt" : "Sandbox") : l)) : AZ_STEPS;
  return `<ol class="az-steps" aria-label="Steps">${steps.map((l, i) => `<li class="${i + 1 === az.step ? "on" : i + 1 < az.step ? "done" : ""}"${i + 1 === az.step ? ' aria-current="step"' : ""}>${i + 1}. ${l}</li>`).join("")}</ol>`;
}

// A sandbox has no size to pick: the step shows what the node will make it from.
function azSandboxCard(n) {
  if (azKube()) {
    const kv = (n && n.preflight && n.preflight.kubevirt) || {};
    return `<div class="pz-card"><h3>KubeVirt VM on ${esc(n ? n.name : "the node")}</h3>
    <dl class="az-kv"><dt>Cluster</dt><dd>${esc(kv.note || kv.state || "not checked")}</dd></dl>
    <p class="pz-note">Its size, disks, image and namespace are ${esc(n ? n.name : "the node")}'s own settings (its KubeVirt worker config), not chosen here. A KubeVirt VM has no price: the namespace's quota and the provisioner's host-count cap hold it. Its sessions are saved before it is destroyed, and its data disk is kept unless you ask to delete it.</p></div>`;
  }
  const os = (n && n.preflight && n.preflight.openshell) || {};
  const row = (k, v) => (v ? `<dt>${k}</dt><dd>${esc(v)}</dd>` : "");
  return `<div class="pz-card"><h3>OpenShell sandbox on ${esc(n ? n.name : "the node")}</h3>
    <dl class="az-kv">${row("Gateway", os.gateway)}${row("Workspace", os.workspace)}${row("Image", os.image)}${row("Policy", os.policy)}${row("CPU", os.cpu)}${row("Memory", os.memory)}${os.sandboxes != null ? row("Already there", os.sandboxes + " sandbox" + (os.sandboxes === 1 ? "" : "es") + " on the gateway") : ""}</dl>
    <p class="pz-note">These are ${esc(n ? n.name : "the node")}'s own settings; the gateway and the image are chosen in its worker config, not here. A sandbox has no machine type, disks or price, and the gateway reports its health and version but no capacity or quota (the count above is all it offers): if it is full, the create fails with the gateway's own error. Its sessions are saved before it is destroyed, like a VM's.</p></div>`;
}

function azBody() {
  const n = azNode(), sp = az.spec;
  let main = "", next = "", back = "", can = true;
  if (az.step === 1) {
    const nodes = (pz.nodes && pz.nodes.nodes) || [];
    const dry = azDry();
    main = `<div class="pz-card"><h3>Which node builds it</h3><div class="pz-bar"><div class="pz-field"><label for="az-via">Node</label><select id="az-via">${nodes.map((x) => `<option value="${escAttr(x.name)}"${x.name === pz.via ? " selected" : ""}>${esc(x.name)}${x.default ? " (default)" : ""}${x.state === "ok" ? "" : " · " + esc(x.state)}</option>`).join("")}</select></div>
      <button type="button" class="btn" id="pz-recheck"${pz.loadingNodes ? " disabled" : ""}>${pz.loadingNodes ? "Checking…" : "Recheck"}</button></div>
      <fieldset class="az-kinds"><legend class="pz-note">What to build</legend>${azKinds(n).map((k) => `<label class="pz-check"><input type="radio" name="az-kind" value="${escAttr(k.kind)}"${sp.kind === k.kind ? " checked" : ""}${k.ok ? "" : " disabled"}>${esc(k.label)}${k.ok ? "" : ` <span class="pz-note warn">(${esc(k.why || "not available")})</span>`}</label>`).join("")}</fieldset>
      ${n ? pzCredRows(n) : ""}
      <p class="pz-note">${azKube() ? "A KubeVirt VM is made on the node's own cluster, not in a cloud region." : azSandbox() ? "A sandbox is made on the node's OpenShell gateway, not in a cloud region." : `Builds in <b>${esc(pzKindRegion(n, azGCE() ? "gcp" : "aws") || pz.region || "?")}</b>, this node's own ${azGCE() ? "zone's region" : "region"}.`} The credentials stay on ${esc(n ? n.name : "the node")}; this page only learns whether each is present.</p>
      ${dry ? `<div class="az-dry"><b>Dry run.</b> ${esc(n.name)} is set to plan only: every step below works, and the stages show as planned, but nothing is created and no cost is incurred.</div>` : ""}</div>`;
    const kk = azKinds(n).find((k) => k.kind === sp.kind);
    can = !!n && n.state === "ok" && (!kk || kk.ok);
    next = azKube() ? "KubeVirt →" : azSandbox() ? "Sandbox →" : "Size →";
  } else if (az.step === 2 && azSandbox()) {
    back = "← Node"; next = "Options →"; can = true;
    main = azSandboxCard(n);
  } else if (az.step === 2) {
    back = "← Node"; next = "Options →"; can = !!az.type;
    if (pz.loading && !pz.cat) main = `<div class="pz-card"><p class="pz-note">Fetching prices from ${esc(n ? n.name : "the node")}… the first fetch downloads AWS's public price list and can take a minute.</p></div>`;
    else if (pz.catErr && !pz.cat) main = `<div class="pz-card pz-warn"><h3>Prices unavailable</h3><p class="pz-note warn">${esc(pz.catErr === "creds_expired" ? "the price list could not be read" : pz.catErr)}</p><div class="pz-bar"><button type="button" class="btn" id="pz-refresh">Try again</button></div></div>`;
    else if (pz.cat && n) main = pzCatalog(n);
    else main = '<div class="pz-card"><p class="pz-note">Loading…</p></div>';
  } else if (az.step === 3 && azSandbox()) {
    back = azKube() ? "← KubeVirt" : "← Sandbox"; next = "Review →";
    const bad = sp.name && !AZ_NAME.test(sp.name);
    can = AZ_NAME.test(sp.name);
    const num = (id, label, v, min, max, hint) => `<div class="pz-field"><label for="${id}">${label}</label><input class="az-in" id="${id}" type="number" inputmode="decimal" min="${min}" max="${max}" value="${escAttr(v)}"><small class="pz-note">${hint}</small></div>`;
    main = `<div class="pz-card"><h3>${azKube() ? "KubeVirt VM" : "Sandbox"} on ${esc(pz.via)}</h3><div class="az-grid">
      <div class="pz-field az-wide"><label for="az-name">Name</label><input class="az-in${bad ? " bad" : ""}" id="az-name" value="${escAttr(sp.name)}" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="${azKube() ? "e.g. kv-2" : "e.g. sandbox-1"}"><small class="pz-note${bad ? " warn" : ""}">2 to 30 lowercase letters, digits and dashes. It becomes the host's name in Comebye.</small></div>
      ${num("az-idle", "Stop after idle (minutes)", sp.idle_minutes, 5, 1440, azKube() ? "Default 120. Its disks are kept." : "Default 120. Its volume is kept.")}
      ${num("az-destroy", "Destroy after stopped (hours)", sp.destroy_after_hours, 1, 720, "Default 72 (3 days). The provisioner then starts it, saves its sessions and destroys it; if it cannot, nothing is destroyed.")}
      </div></div>`;
  } else if (az.step === 3) {
    back = "← Size"; next = "Review →";
    const r = azRow();
    const zones = r && r.spot_usd_hour ? Object.keys(r.spot_usd_hour).sort() : [];
    const bad = sp.name && !AZ_NAME.test(sp.name);
    can = AZ_NAME.test(sp.name) && sp.budget_cap_usd >= 1;
    const num = (id, label, v, min, max, hint) => `<div class="pz-field"><label for="${id}">${label}</label><input class="az-in" id="${id}" type="number" inputmode="decimal" min="${min}" max="${max}" value="${escAttr(v)}"><small class="pz-note">${hint}</small></div>`;
    main = `<div class="pz-card"><h3>${esc(sp.type)} on ${esc(pz.via)}</h3><div class="az-grid">
      <div class="pz-field az-wide"><label for="az-name">Name</label><input class="az-in${bad ? " bad" : ""}" id="az-name" value="${escAttr(sp.name)}" autocomplete="off" autocapitalize="none" spellcheck="false" placeholder="e.g. build-box"><small class="pz-note${bad ? " warn" : ""}">2 to 30 lowercase letters, digits and dashes. It becomes the host's name in Comebye.</small></div>
      <div class="pz-field"><label for="az-spot">Pricing</label><select id="az-spot"><option value="1"${sp.spot ? " selected" : ""}>${azGCE() ? "Spot VM" : "Spot"} (cheaper, can be reclaimed)</option><option value="0"${sp.spot ? "" : " selected"}>On-demand</option></select><small class="pz-note">${sp.spot ? "A reclaim stops the host (disks kept) and agent sessions end." : "Full price, not reclaimed."}</small></div>
      <div class="pz-field"><label for="az-zone">Zone</label><select id="az-zone"><option value="">The node's default</option>${zones.map((z) => `<option value="${escAttr(z)}"${sp.zone === z ? " selected" : ""}>${esc(z)} · ${pzMoney(r.spot_usd_hour[z])}</option>`).join("")}</select><small class="pz-note">${zones.length ? "Spot price per zone." : azGCE() ? "Leave it on the node's zone." : "Zone prices need an AWS login on the node."}</small></div>
      ${num("az-boot", "Boot disk (GB)", sp.boot_disk_gb, 10, 200, "10 to 200")}
      ${num("az-data", "Data disk (GB)", sp.data_disk_gb, 10, 1000, "Kept when the host is destroyed unless you delete it.")}
      ${num("az-idle", "Stop after idle (minutes)", sp.idle_minutes, 5, 1440, "Default 120. Disks are kept.")}
      ${num("az-budget", "Budget cap ($)", sp.budget_cap_usd, 1, 100, "Required. You get a to-do at 80%; at 100% the provisioner stops the host, disks kept. A cap never destroys.")}
      ${num("az-destroy", "Destroy after stopped (hours)", sp.destroy_after_hours, 1, 720, "Default 72 (3 days). The provisioner then starts it, saves its sessions and destroys it; if it cannot, nothing is destroyed.")}
      </div></div>`;
  } else if (az.step === 4) {
    back = "← Options"; next = azDry() ? "Run dry run" : "Create host";
    main = azReview();
    can = !!az.plan && az.plan.ok && az.plan.ready && az.ack && !az.submitting;
  } else {
    main = azProgress();
    next = ""; back = "";
  }
  const foot = az.step === 5 ? "" : `<div class="az-foot"><div class="az-cost" id="az-cost">${azFoot()}</div><div class="az-acts">
    <button type="button" class="btn" id="az-cancel">Cancel</button>${back ? `<button type="button" class="btn" id="az-back">${back}</button>` : ""}
    ${next ? `<button type="button" class="btn primary" id="az-next"${can ? "" : " disabled"}>${next}</button>` : ""}</div></div>`;
  return `<div class="pz-wrap az-wrap"><div class="pz-card az-head"><h3>Add a host${azDry() ? " · dry run" : ""}</h3>${azSteps()}</div>${main}${az.err ? `<div class="pz-card pz-warn"><p class="pz-note warn" role="alert">${esc(az.err)}</p></div>` : ""}${foot}</div>`;
}

function azReview() {
  const sp = az.spec, n = azNode(), p = az.plan;
  const os = (n && n.preflight && n.preflight.openshell) || {};
  const kvp = (n && n.preflight && n.preflight.kubevirt) || {};
  const kv = azKube() ? `<dl class="az-kv"><dt>Node</dt><dd>${esc(pz.via)} · cluster ${esc(kvp.note || kvp.state || "?")}</dd><dt>Name</dt><dd>${esc(sp.name)}</dd><dt>Made from</dt><dd>the node's KubeVirt config (image, size, disks)</dd>
    <dt>Safety</dt><dd>stops after ${sp.idle_minutes} min idle · destroyed ${sp.destroy_after_hours} h after it stops · no budget cap (nothing here is priced; the namespace quota and the host cap hold it)</dd></dl>` : azSandbox() ? `<dl class="az-kv"><dt>Node</dt><dd>${esc(pz.via)} · gateway ${esc(os.gateway || "?")}</dd><dt>Name</dt><dd>${esc(sp.name)}</dd><dt>Made from</dt><dd>${esc(os.image || "the node's image")}${os.cpu || os.memory ? " · " + esc([os.cpu && os.cpu + " CPU", os.memory].filter(Boolean).join(", ")) : ""}</dd>
    <dt>Safety</dt><dd>stops after ${sp.idle_minutes} min idle · destroyed ${sp.destroy_after_hours} h after it stops · no budget cap (nothing here is priced)</dd></dl>` : `<dl class="az-kv"><dt>Node</dt><dd>${esc(pz.via)} · ${esc(pz.region)}</dd><dt>Name</dt><dd>${esc(sp.name)}</dd><dt>Size</dt><dd>${esc(sp.type)}, ${sp.spot ? "spot" : "on-demand"}${sp.zone ? ", " + esc(sp.zone) : ""}</dd>
    <dt>Disks</dt><dd>${sp.boot_disk_gb} GB boot + ${sp.data_disk_gb} GB data</dd><dt>Safety</dt><dd>stops after ${sp.idle_minutes} min idle · budget cap $${sp.budget_cap_usd} · destroyed ${sp.destroy_after_hours} h after it stops</dd></dl>`;
  let body;
  if (az.planning) body = '<p class="pz-note">Asking ' + esc(pz.via) + ' for the plan…</p>';
  else if (az.planErr) body = `<p class="pz-note warn" role="alert">${esc(az.planErr)}</p><div class="pz-bar"><button type="button" class="btn" id="az-replan">Try again</button></div>`;
  else if (p) {
    const c = p.cost;
    body = `${p.dry_run ? '<div class="az-dry"><b>Dry run.</b> This runs the tool\'s plan and reports every stage as planned. Nothing is created.</div>' : ""}
      ${c && c.mode === "sandbox" ? `<div class="az-big"><b>no per-hour price</b><span class="pz-note"> ${esc(c.basis || "")}</span></div>` : c ? `<div class="az-big"><b>≈ ${pzMoney(c.usd_hour)}/h · $${Number(c.usd_day).toFixed(2)}/day</b><span class="pz-note"> ${esc(c.basis || "")}${c.mode === "spot" && c.on_demand_usd_hour ? ` · on-demand would be ${pzMoney(c.on_demand_usd_hour)}/h` : ""}</span></div>` : '<p class="pz-note warn">The provisioner could not price this size.</p>'}
      ${p.spot_now ? azSpotNow(p.spot_now, false) : ""}
      ${(p.warnings || []).map((w) => `<p class="pz-note warn">${esc(w)}</p>`).join("")}
      ${p.refused ? `<p class="pz-note warn" role="alert"><b>Refused:</b> ${esc(p.refused)}</p>` : ""}
      ${!p.ready ? `<p class="pz-note warn" role="alert">${esc(pz.via)} cannot build now: ${esc((p.missing || []).join(", "))}. Fix it on ${esc(pz.via)} and Recheck.</p>` : ""}
      <details class="pz-src"><summary>The plan, in the tool's words</summary><pre class="az-plan">${esc(p.plan && p.plan.text || "")}</pre></details>
      <label class="pz-check az-ack"><input type="checkbox" id="az-ack"${az.ack ? " checked" : ""}>${p.dry_run ? "I understand this is a dry run." : azKube() ? "I understand this creates a VM on the cluster." : azSandbox() ? "I understand this creates a sandbox on the gateway." : `I understand this creates cloud resources that cost money${c ? " (up to about $" + Number(c.usd_day).toFixed(2) + " a day)" : ""}.`}</label>`;
  } else body = "";
  return `<div class="pz-card"><h3>Review</h3>${kv}${body}</div>`;
}

// The spot price an AWS spot request pays now, read live by the provisioner (the plan's or the job's spot_now): per
// hour, next to on-demand, and a day of it. A price that could not be read says so; nothing waits on it.
function azSpotNow(q, launched) {
  const where = q.zone ? ` in ${esc(q.zone)}` : "";
  const od = q.on_demand_usd_hour ? `on-demand ${pzMoney(q.on_demand_usd_hour)}/h` : "on-demand price unavailable";
  if (q.unavailable || !q.spot_usd_hour) {
    return `<div class="az-spotnow warn" role="status"><b>Spot price now${where}: price unavailable</b><span class="pz-note">${esc(q.unavailable || "")}${q.on_demand_usd_hour ? " · " + od : ""}. ${launched ? "The launch went ahead at the market price." : "It does not hold the create up; the budget cap still applies."}</span></div>`;
  }
  const less = q.on_demand_usd_hour > q.spot_usd_hour ? `, ${Math.round(100 * (1 - q.spot_usd_hour / q.on_demand_usd_hour))}% less` : "";
  return `<div class="az-spotnow" role="status"><b>${launched ? "Launched at" : "Spot price now"}: ${pzMoney(q.spot_usd_hour)}/h${where}</b><span class="pz-note">${od}${less} · about $${Number(q.spot_usd_day || q.spot_usd_hour * 24).toFixed(2)}/day for the instance. ${launched ? "" : "Read from AWS just now; the spot price moves, up to on-demand."}</span></div>`;
}

async function azPlan() {
  if (az.planning) return;
  az.planning = true; az.planErr = ""; az.plan = null; az.ack = false;
  renderPeers();
  try {
    const sp = azSpecOut();
    const r = await api("/api/provision/plan", { method: "POST", headers: azCsrf(), body: JSON.stringify({ via: pz.via, region: pz.region, spec: sp }), timeout: 120000 });
    az.plan = r; if (r.csrf && pz.nodes) pz.nodes.csrf = r.csrf;
  } catch (e) { az.planErr = e.field ? `${e.message}` : (e.message || "failed"); }
  az.planning = false;
  renderPeers();
}

function azSpecOut() {
  const s = az.spec;
  if (s.kind === "openshell" || s.kind === "kubevirt") return { kind: s.kind, name: s.name, idle_minutes: s.idle_minutes, destroy_after_hours: s.destroy_after_hours };
  const o = { ...s };
  if (!o.zone) delete o.zone;
  return o;
}

async function azSubmit() {
  if (az.submitting) return;
  if (!az.key) az.key = "k" + Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, "0")).join("");
  az.submitting = true; az.err = "";
  renderPeers();
  try {
    const j = await api("/api/provision", { method: "POST", headers: azCsrf(), body: JSON.stringify({ via: pz.via, region: pz.region, spec: azSpecOut(), key: az.key, ack: az.ack }), timeout: 120000 });
    azTakeJob(j, true);
    az.step = 5;
    try { localStorage.setItem(AZ_JOB_KEY, j.id); } catch (e) { /* storage may be unavailable */ }
    azStartPoll();
  } catch (e) { az.err = e.message || "failed"; }
  az.submitting = false;
  renderPeers();
}

function azTakeJob(j, reset) {
  if (reset) { az.items = []; az.cursor = 0; }
  if (j.csrf && pz.nodes) pz.nodes.csrf = j.csrf;
  az.job = j;
  for (const it of j.items || []) { if (it.seq > az.cursor) { az.items.push(it); az.cursor = it.seq; } }
  if (j.spec && (!az.spec || az.spec.name !== j.spec.name)) az.spec = { ...azDefaults(), ...j.spec, zone: j.spec.zone || "" };
}
function azStopPoll() { if (az.watching) unwatchJob(az.watching); az.watching = ""; }
function azStartPoll() {
  azStopPoll();
  if (!az.job) return;
  az.watching = az.job.id;
  watchJob(az.job.id, azPoll);
}
async function azPoll() {
  if (az.polling || !az.job || !az.open) return;
  az.polling = true;
  try {
    const j = await api(`/api/provision/jobs/${encodeURIComponent(az.job.id)}?after=${az.cursor}`, { timeout: 20000 });
    azTakeJob(j, false);
    if (j.state !== "running" && j.state !== "cleaning") { azStopPoll(); if (!j.dry_run) loadProvHosts(true); } // a built host is on the books now
    renderPeers();
  } catch (e) { /* the next tick asks again */ }
  az.polling = false;
}

// Stage states from the journal: the last event of each stage.
function azStageStates() {
  const m = {};
  let attempt = az.job ? az.job.attempt : 1;
  for (const it of az.items) if (it.kind === "event" && it.attempt === attempt) m[it.stage] = it;
  return m;
}
const AZ_FAIL = {
  spot_capacity: "The cloud has no spot capacity for this size right now.",
  creds_expired: "The cloud login on the provisioner expired. Run aws login (or gcloud auth login, or openshell gateway login) on it, then Retry.",
  quota: "The cloud account's quota for this size is used up.",
  bootstrap_failed: "The host was created but setting it up failed.",
  needs_input: "The tool wanted to ask a question, and it cannot here.",
  other: "The build failed.",
};
function azProgress() {
  const j = az.job;
  if (!j) return '<div class="pz-card"><p class="pz-note">Starting…</p></div>';
  const st = azStageStates();
  const stages = (j.stages || []).filter((s) => !(s === "data_disk" && false));
  const rows = stages.map((s) => {
    const e = st[s];
    const cls = !e ? "" : e.state === "ok" ? "ok" : e.state === "failed" ? "fail" : e.state === "planned" ? "plan" : "run";
    const word = !e ? "waiting" : ({ ok: "done", failed: "failed", planned: "planned (dry run)", running: "running" })[e.state];
    return `<li class="az-st ${cls}"><span class="az-ic" aria-hidden="true">${cls === "ok" ? "✓" : cls === "fail" ? "!" : cls === "plan" ? "·" : cls === "run" ? "…" : ""}</span><b>${esc(AZ_STAGES[s] || s)}</b><small>${esc(word)}${e && e.msg ? " · " + esc(e.msg) : ""}</small></li>`;
  }).join("");
  const log = az.items.filter((i) => i.kind === "log").slice(-80).map((i) => esc(i.msg)).join("\n");
  let head, acts = "";
  const running = j.state === "running" || j.state === "cleaning";
  if (running) head = `<p class="pz-note" role="status">${j.state === "cleaning" ? "Cleaning up…" : j.dry_run ? "Planning (dry run)…" : "Building…"}</p>`;
  else if (j.state === "ok") head = j.dry_run
    ? `<div class="az-dry" role="status"><b>Dry run finished.</b> Every stage was planned; nothing was created. The real create is off on ${esc(j.via)}.</div>`
    : `<div class="pz-card az-ok" role="status"><b>${esc(j.name)} is built.</b> It joins the hub as a peer in a moment.</div>`;
  else if (j.state === "cleaned") head = `<div class="az-dry" role="status"><b>Cleaned up.</b> ${j.dry_run ? "Nothing had been created." : "What the failed attempt made was removed."}</div>`;
  else {
    const alt = j.alternatives, zs = (alt && alt.zones) || [];
    head = `<div class="pz-card pz-warn" role="alert"><b>${j.state === "interrupted" ? "Interrupted." : "Failed."}</b> ${esc(AZ_FAIL[j.class] || AZ_FAIL.other)}${j.zone ? " (" + esc(j.zone) + ")" : ""}<br><span class="pz-note">${esc(j.msg || "")}</span></div>`;
    acts = `<div class="pz-bar az-recover">
      ${j.can_retry ? '<button type="button" class="btn primary" data-az-act="retry">Retry</button>' : ""}
      ${j.class === "spot_capacity" && zs.length ? `<div class="pz-field"><label for="az-altzone">Try another zone</label><select id="az-altzone">${zs.map((z) => `<option>${esc(z)}</option>`).join("")}</select></div><button type="button" class="btn" data-az-act="zone">Use it</button>` : ""}
      ${j.class === "spot_capacity" && alt && alt.on_demand ? '<button type="button" class="btn" data-az-act="ondemand">Switch to on-demand</button>' : ""}
      ${j.can_cleanup ? '<button type="button" class="btn danger" data-az-act="cleanup">Clean up</button>' : ""}</div>`;
  }
  const off = j.offline ? `<p class="pz-note warn">${esc(j.offline)}</p>` : "";
  const done = !running;
  return `<div class="pz-card"><h3>${esc(j.name)} · ${esc(j.via)}${j.attempt > 1 ? " · attempt " + j.attempt : ""}</h3>${head}${off}${j.spot_now ? azSpotNow(j.spot_now, !j.dry_run) : ""}<ol class="az-stages">${rows}</ol>${acts}
    <details class="pz-src"${log && !done ? " open" : ""}><summary>The provisioner's log</summary><pre class="az-plan">${log || "(nothing yet)"}</pre></details>
    ${done ? '<div class="pz-bar"><button type="button" class="btn" id="az-done">Close</button></div>' : ""}</div>`;
}

async function azAct(act) {
  if (az.acting || !az.job) return;
  az.acting = true; az.err = "";
  const id = encodeURIComponent(az.job.id);
  try {
    let j;
    if (act === "retry" || act === "cleanup") j = await api(`/api/provision/jobs/${id}/${act}`, { method: "POST", headers: azCsrf(), body: "{}", timeout: 60000 });
    else {
      const body = act === "ondemand" ? { spot: false } : { zone: ($("az-altzone") || {}).value || "" };
      j = await api(`/api/provision/jobs/${id}/change`, { method: "POST", headers: azCsrf(), body: JSON.stringify(body), timeout: 60000 });
      az.spec = { ...azDefaults(), ...j.spec, zone: j.spec.zone || "" };
      azTakeJob(j, true);
      try { localStorage.setItem(AZ_JOB_KEY, j.id); } catch (e) { /* storage may be unavailable */ }
    }
    if (act === "retry" || act === "cleanup") azTakeJob(j, false);
    azStartPoll();
  } catch (e) { az.err = e.message || "failed"; }
  az.acting = false;
  renderPeers();
}

function azResume() {
  let id = "";
  try { id = localStorage.getItem(AZ_JOB_KEY) || ""; } catch (e) { return; }
  if (!id || az.open) return;
  api(`/api/provision/jobs/${encodeURIComponent(id)}`, { timeout: 20000 }).then((j) => {
    az.open = true; az.step = 5; az.spec = { ...azDefaults(), ...j.spec, zone: j.spec.zone || "" };
    pz.via = j.via; azTakeJob(j, true);
    if (j.state === "running" || j.state === "cleaning") azStartPoll();
    renderPeers();
  }).catch(() => { try { localStorage.removeItem(AZ_JOB_KEY); } catch (e) { /* ignore */ } });
}

function initAddHost() {
  const el = $("pr-add");
  el.addEventListener("click", (ev) => {
    const b = ev.target.closest("button");
    if (!b || b.disabled) return;
    if (b.id === "az-cancel" || b.id === "az-done") azClose();
    else if (b.id === "az-back") {
      az.step = Math.max(1, az.step - 1); az.err = ""; renderPeers();
    } else if (b.id === "az-next") {
      az.err = "";
      if (az.step === 4) { azSubmit(); return; }
      az.step++;
      if (az.step === 4) { renderPeers(); azPlan(); return; }
      renderPeers();
    } else if (b.id === "az-replan") azPlan();
    else if (b.dataset.azPick) {
      az.type = b.dataset.azPick; az.spec.type = az.type; az.spec.zone = ""; renderPeers();
    } else if (b.dataset.azAct) azAct(b.dataset.azAct);
  });
  const edit = (ev) => {
    const t = ev.target;
    if (!az.open || !az.spec) return;
    const n = (v) => (v === "" ? 0 : Number(v));
    if (t.name === "az-kind") {
      const keep = az.spec.name; az.spec = azDefaults("", t.value); az.spec.name = keep; az.type = ""; az.plan = null;
      pz.kind = t.value === "gcp" ? "gcp" : "aws"; pz.cat = null; pz.catKey = ""; pz.catErr = "";
      const own = pzKindRegion(azNode(), pz.kind); if (own) pz.region = own;
      renderPeers(); return;
    }
    if (t.id === "az-via") { pz.via = t.value; const nd = azNode(); pz.region = pzKindRegion(nd, pz.kind) || pz.region; pz.cat = null; pz.catKey = ""; renderPeers(); return; }
    if (t.id === "az-name") { az.spec.name = t.value.trim().toLowerCase(); const nameBad = !!az.spec.name && !AZ_NAME.test(az.spec.name); t.classList.toggle("bad", nameBad); if (t.nextElementSibling) t.nextElementSibling.classList.toggle("warn", nameBad); const nb = $("az-next"); if (nb) nb.disabled = !(AZ_NAME.test(az.spec.name) && (azSandbox() || az.spec.budget_cap_usd >= 1)); return; }
    if (t.id === "az-spot") az.spec.spot = t.value === "1";
    else if (t.id === "az-zone") az.spec.zone = t.value;
    else if (t.id === "az-boot") az.spec.boot_disk_gb = n(t.value);
    else if (t.id === "az-data") az.spec.data_disk_gb = n(t.value);
    else if (t.id === "az-idle") az.spec.idle_minutes = n(t.value);
    else if (t.id === "az-budget") az.spec.budget_cap_usd = n(t.value);
    else if (t.id === "az-destroy") az.spec.destroy_after_hours = n(t.value);
    else if (t.id === "az-ack") { az.ack = t.checked; const nb = $("az-next"); if (nb) nb.disabled = !(az.plan && az.plan.ok && az.plan.ready && az.ack && !az.submitting); return; }
    else return;
    azUpdateFoot();
    if (t.tagName === "SELECT") renderPeers();
  };
  el.addEventListener("input", edit);
  el.addEventListener("change", edit);
}
