// Comebye, Pages: the list, one page in its sandboxed frame, its comments and its links. One of the app's plain
// scripts, loaded in web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ PAGE_ID_PAT PAGE_ID_RE POPS agentId api cacheCut cacheItem copyText esc escAttr floatWatch fmtAgo
//         hubErrText lsGet lsSet patchHTML placePop popClosed popItems popOpened route srcFail srcNew srcOk srcStart
//         srcWaitHtml state stripSoon toast vtLeave
//   list: LIST_COLLAPSED_KEY isDesktop ledger ledgerEntry setListCollapsed
//   chat: openChatPick pageRestore pgsVerMaker
//   todo: openPlan planFocusChanged planOfPage planPhase renderSplit rs rsNotesRefresh
//   transcripts: rcSessionHash rcSessionURL
//   settings: CT
//   launch: pagesChat pgsChatGate
"use strict";

/* ---------- Pages: reports agents publish (comebye publish) ---------- */

// #/pages                  the list
// #/pages/<id>[/<n>]       one page (version n, default the newest)
// A page is code an agent wrote, so it is only ever shown in an iframe with
// sandbox="allow-scripts" (no allow-same-origin): its scripts run, but in an
// opaque origin that cannot read this app, its API, cookies or storage, and
// the server's Content-Security-Policy on /p/ forbids fetches, forms, popups and navigating this window. A link to another
// site opens through the "Leaving Comebye" sheet (pageOpenMessage). Everything about it that this screen
// prints (title, publisher) is agent text, escaped.
const pgs = { items: [], loaded: false, err: "", q: "", route: null, ctl: null, publicUrl: "", pagesUrl: "", frameKey: "", frameVer: 0, focus: false, frameFollow: false, reload: false, made: new Map(), body: null, bodyTimer: null, bodySeq: 0,
  view: lsGet("comebye.pgs.view") === "list" || (lsGet("comebye.pgs.view") !== "grid" && matchMedia("(max-width: 699px)").matches) ? "list" : "grid", sort: ["updated", "opened", "title"].includes(lsGet("comebye.pgs.sort")) ? lsGet("comebye.pgs.sort") : "updated",
  chip: "all", opened: null, prev: new Map(), prevQ: [], prevBusy: 0, io: null, prevRaf: 0 };

// What the user has opened, per device: id -> { v: newest version seen, at: ms }.
// The hub never learns it. The first time Pages loads, every page already there
// counts as seen, so only pages published or republished after that carry the
// "new" / "updated" dot. Capped at 500 ids; storage that throws is only a lost memory.
const PGS_OPENED_KEY = "comebye.pgs.opened";
function pgsOpenedInit() {
  if (pgs.opened) return;
  let o = null;
  try { o = JSON.parse(lsGet(PGS_OPENED_KEY)); } catch {}
  if (o && typeof o === "object" && !Array.isArray(o)) { pgs.opened = o; return; }
  pgs.opened = {};
  for (const p of pgs.items) pgs.opened[p.id] = { v: p.version, at: 0 };
  pgsOpenedSave();
}
function pgsOpenedSave() {
  const ids = Object.keys(pgs.opened);
  if (ids.length > 500) {
    ids.sort((x, y) => (pgs.opened[y].at || 0) - (pgs.opened[x].at || 0));
    pgs.opened = Object.fromEntries(ids.slice(0, 500).map((id) => [id, pgs.opened[id]]));
  }
  lsSet(PGS_OPENED_KEY, JSON.stringify(pgs.opened));
}
// pgsMarkOpened: the newest version of a page was shown (an older version does not count).
function pgsMarkOpened(p) {
  pgsOpenedInit();
  const o = pgs.opened[p.id];
  if (o && o.v >= p.version && o.at) return;
  pgs.opened[p.id] = { v: p.version, at: Date.now() };
  pgsOpenedSave();
}
// pgsDot: "new" (never opened), "updated" (a newer version than the one opened), or "".
function pgsDot(p) {
  const o = pgs.opened && pgs.opened[p.id];
  if (!pgs.opened) return "";
  return !o ? "new" : o.v < p.version ? "updated" : "";
}

// The preview of a page: its skeleton (title is the card's own), made by the hub
// once per version and fetched when the card scrolls into view. The text is the
// page's own, so it is escaped here like every other agent text. Keyed by
// id@version: a republish is a new key, and the old one is never asked again.
function pgsSkelHtml(sk) {
  if (!sk || sk === "loading") return "";
  if (sk === "none" || (!sk.lead && !(sk.heads || []).length && !(sk.flags || []).length)) return `<span class="pgs-nopv">No preview</span>`;
  return `<span class="pgs-sk">${sk.lead ? `<span class="pgs-lead">${esc(sk.lead)}</span>` : ""}${(sk.heads || []).length ? `<span class="pgs-heads">${sk.heads.slice(0, 3).map((h) => `<span>${esc(h)}</span>`).join("")}</span>` : ""}${(sk.flags || []).length ? `<span class="pgs-flags">${sk.flags.map((f) => `<span>${esc(f)}</span>`).join("")}</span>` : ""}</span>`;
}
// The card's html holds only an empty thumb: pgsFill puts the skeleton in after a draw, and, for a version that has
// one, the thumbnail the publisher's Chrome made (an <img> from the hub, one per scheme; the one for the current
// theme shows). A skeleton or an image arriving never redraws the list.
const pgsScheme = () => { const t = window.ComebyeThemes && ComebyeThemes.byId[document.documentElement.getAttribute("data-theme")]; return t && t.mode === "dark" ? "dark" : "light"; };
function pgsThumbs(p) {
  const v = (p.versions || []).find((x) => x.n === p.version);
  return v && v.thumbs ? v.thumbs : [];
}
function pgsThumb(p) {
  return `<span class="pgs-thumb empty" data-prev="${esc(p.id + "@" + p.version)}" data-th="${esc(pgsThumbs(p).join(" "))}" aria-hidden="true"><span class="pgs-skw"></span></span>`;
}
function pgsThumbSrc(key, scheme) {
  const [id, v] = key.split("@");
  return "/api/pages/" + encodeURIComponent(id) + "/thumb?v=" + encodeURIComponent(v) + "&scheme=" + scheme;
}
// pgsImgs: put the thumbnail of the current scheme in each thumb that has one (the other scheme's if only one was made);
// an image that fails to load goes, and the skeleton shows.
function pgsImgs() {
  const sc = pgsScheme();
  for (const el of document.querySelectorAll("#pgs-items .pgs-thumb[data-th], #sp-pgl .pgs-thumb[data-th]")) {
    const have = el.dataset.th.split(" ").filter(Boolean);
    let img = el.querySelector("img.pgs-img");
    if (!have.length || el._noimg === el.dataset.prev) { if (img) img.remove(); el.classList.remove("has-img"); continue; }
    const use = have.includes(sc) ? sc : have[0];
    if (!img) {
      img = document.createElement("img");
      img.className = "pgs-img";
      img.alt = "";
      img.decoding = "async";
      img.setAttribute("loading", "lazy");
      img.addEventListener("error", () => { el._noimg = el.dataset.prev; img.remove(); el.classList.remove("has-img"); });
      el.appendChild(img);
    }
    const src = pgsThumbSrc(el.dataset.prev, use);
    if (img.getAttribute("src") !== src) img.setAttribute("src", src);
    el.classList.add("has-img");
  }
}
function pgsFill() {
  for (const el of document.querySelectorAll("#pgs-items .pgs-thumb, #sp-pgl .pgs-thumb")) {
    const sk = pgs.prev.get(el.dataset.prev);
    const empty = !sk || sk === "loading" || sk === "none";
    el.classList.toggle("empty", empty);
    const h = pgsSkelHtml(sk);
    if (el._sk !== h) { el._sk = h; el.firstElementChild.innerHTML = h; }
  }
  pgsImgs();
}
function pgsWantPreview(key) {
  if (pgs.prev.has(key)) return;
  pgs.prev.set(key, "loading");
  pgs.prevQ.push(key);
  pgsPump();
}
function pgsPump() {
  while (pgs.prevBusy < 4 && pgs.prevQ.length) {
    const key = pgs.prevQ.shift(), [id, v] = key.split("@");
    pgs.prevBusy++;
    api("/api/pages/" + encodeURIComponent(id) + "/preview?v=" + encodeURIComponent(v))
      .then((r) => pgs.prev.set(key, r && r.preview ? r.preview : "none"))
      .catch(() => pgs.prev.set(key, "none"))
      .finally(() => {
        pgs.prevBusy--;
        if (!pgs.prevRaf) pgs.prevRaf = requestAnimationFrame(() => { pgs.prevRaf = 0; if (pgs.route || $("sp-pgl")) pgsFill(); });
        pgsPump();
      });
  }
}
// pgsWatch: ask for the preview of every card on screen (and a screenful beyond), and no other.
function pgsWatch() {
  const thumbs = document.querySelectorAll("#pgs-items .pgs-thumb");
  if (typeof IntersectionObserver !== "function") { thumbs.forEach((el) => pgsWantPreview(el.dataset.prev)); return; }
  if (!pgs.io) {
    pgs.io = new IntersectionObserver((es) => {
      for (const e of es) if (e.isIntersecting) { pgs.io.unobserve(e.target); pgsWantPreview(e.target.dataset.prev); }
    }, { root: $("pgs-list-pane"), rootMargin: "300px 0px" });
  }
  thumbs.forEach((el) => { if (!pgs.prev.has(el.dataset.prev)) pgs.io.observe(el); });
}

function parsePagesRoute() {
  const m = location.hash.match(/^#\/pages(?:\/([^/]+)(?:\/(\d+))?)?$/);
  if (!m) return null;
  if (m[1] === undefined) return { id: "", ver: 0 };
  return PAGE_ID_RE.test(m[1]) ? { id: m[1], ver: m[2] ? Number(m[2]) : 0 } : { id: "", ver: 0 };
}

function pageHash(id, ver) { return "#/pages/" + id + (ver ? "/" + ver : ""); }

// pageFromUrl: a link to one of this hub's pages (/p/<id>) goes to the
// Pages screen instead of a new tab.
function pageFromUrl(href) {
  let u;
  try { u = new URL(href, location.href); } catch { return null; }
  if (u.origin !== location.origin && !(pgs.publicUrl && u.origin === pgs.publicUrl) && !(pgs.pagesUrl && u.origin === pgs.pagesUrl)) return null;
  const m = u.pathname.match(new RegExp(`^/p/(${PAGE_ID_PAT})(?:/v?(\\d+))?$`));
  return m ? { id: m[1], ver: m[2] ? Number(m[2]) : 0 } : null;
}

const pagesSrc = srcNew("pages", () => pagesLoad(), () => {
  if (pgs.route) renderPages();
  if (window.SP) window.SP.pagesChanged();
  if (rs.el && !rs.el.hidden) renderSplit(true);
  planFocusChanged();
}, true);
async function pagesLoad() {
  srcStart(pagesSrc);
  try {
    const r = await api("/api/pages");
    pgs.items = r.pages || [];
    try { pgs.publicUrl = r.public_url ? new URL(r.public_url).origin : ""; } catch { pgs.publicUrl = ""; }
    pgs.pagesUrl = r.pages_url || ""; // pages served from an origin of their own (-pages-listen), or ""
    pgs.err = ""; pgs.pollErr = "";
    pgsOpenedInit();
    pgs.loaded = true;
    srcOk(pagesSrc);
  } catch (e) {
    // 503 is the hub's answer (Pages are off). Anything else is no answer: a list already read stays on screen.
    if (e.status === 503) { pgs.err = "Pages are off on this hub."; pgs.loaded = true; srcOk(pagesSrc); }
    else { pgs.pollErr = hubErrText(e); srcFail(pagesSrc, e); }
  }
  pgs.at = Date.now();
  if (pgs.route) renderPages();
  if (window.SP) window.SP.pagesChanged(); // the Pages tab beside an agent's chat reads the same list
  planFocusChanged(); // and so do the Plan tab and #/plan/<id>
}

// The search box's has:script term (also what the Interactive chip toggles): only the pages that run JavaScript.
// pgsQuery splits it from the words, which match the list's metadata and, on the hub, the pages' text.
const PGS_SCRIPT = "has:script";
function pgsQuery(q) {
  const words = String(q || "").trim().split(/\s+/).filter(Boolean);
  const rest = words.filter((w) => w.toLowerCase() !== PGS_SCRIPT);
  return { script: rest.length !== words.length, text: rest.join(" ") };
}

function pagesFiltered() {
  const pq = pgsQuery(pgs.q), q = pq.text.toLowerCase();
  let a = pgs.items;
  if (pq.script) a = a.filter((p) => p.script);
  if (pgs.chip === "rev") a = a.filter((p) => p.version > 1);
  else if (pgs.chip !== "all") a = a.filter((p) => p.host === pgs.chip);
  if (q) a = a.filter((p) => [p.title, p.by, p.host, p.id, p.key, p.kind, p.handoff].some((v) => String(v || "").toLowerCase().includes(q)));
  const upd = (p) => Date.parse(p.updated_at) || 0;
  const at = (p) => (pgs.opened && pgs.opened[p.id] && pgs.opened[p.id].at) || 0;
  if (pgs.sort === "title") return a.slice().sort((x, y) => String(x.title).localeCompare(String(y.title)) || upd(y) - upd(x));
  if (pgs.sort === "opened") return a.slice().sort((x, y) => at(y) - at(x) || upd(y) - upd(x));
  return a.slice().sort((x, y) => upd(y) - upd(x));
}

// agentPages: the Pages an agent published, newest first, for the Pages tab of the side panel beside its chat (sidepanel.js).
// A page records its publisher's fleet id ("host/pane", page.agent) and, when the publisher passed --handoff, the handoff it
// is about (page.handoff). A page belongs to the agent when
//   - it names the agent's current handoff, whichever pane published it: a worker restarted or resumed in another pane keeps its
//     handoff, so its earlier Pages stay with it; or
//   - its publisher is this pane, it names no other handoff, and (when the agent has a handoff) it was made after that handoff
//     started: a pane id is reused, and a page an earlier agent in the same pane published is that agent's, not this one's.
// A page published from an earlier pane without --handoff cannot be told apart from anyone else's, so it is not shown.
function agentPages(a) {
  if (!a) return [];
  const ref = String(agentId(a)).includes("/") ? agentId(a) : (a.host || state.localHost || "") + "/" + a.pane_id;
  const mine = (ledger.entries || []).filter((e) => e && e.agent_id === agentId(a)).sort((x, y) => String(y.created_at).localeCompare(String(x.created_at)));
  const e = ledgerEntry(a) || mine[0] || null;
  const since = e ? Date.parse(e.created_at) || 0 : 0;
  return pgs.items.filter((p) => (e && p.handoff === e.id) || (p.agent === ref && !p.handoff && (!e || (Date.parse(p.created_at) || 0) >= since)))
    .sort((x, y) => (Date.parse(y.updated_at) || 0) - (Date.parse(x.updated_at) || 0));
}

// The filter chips: all, the pages with more than one version, and one per host.
function pagesChips() {
  const hosts = [...new Set(pgs.items.map((p) => p.host).filter(Boolean))].sort();
  if (pgs.chip !== "all" && pgs.chip !== "rev" && !hosts.includes(pgs.chip)) pgs.chip = "all";
  const cs = [["all", "All " + pgs.items.length], ["rev", "Revised"], ...hosts.map((h) => [h, h])];
  const js = pgs.items.some((p) => p.script) || pgsQuery(pgs.q).script;
  return cs.map(([k, label]) => `<button type="button" class="pgs-chip" data-chip="${esc(k)}" aria-pressed="${pgs.chip === k}">${esc(label)}</button>`).join("")
    + (js ? `<button type="button" class="pgs-chip" data-script="1" aria-pressed="${pgsQuery(pgs.q).script}" title="Pages that run JavaScript (the search term ${PGS_SCRIPT})">Interactive</button>` : "");
}

// pgsMarked is a snippet from the hub, as HTML: text with \x02 and \x03 around the matched words,
// escaped first, so nothing in a page's text can become markup here.
function pgsMarked(text) {
  return String(text || "").split(/[\x02\x03]/).map((part, i) => (i % 2 ? `<mark>${esc(part)}</mark>` : esc(part))).join("");
}

// pagesBodySearch asks the hub which pages' text holds the words (the user's alone; it reads
// each page's newest version). The list filter above works on the metadata we already have, so
// this only adds the "In page text" section, a moment after typing stops.
function pagesBodySearch() {
  clearTimeout(pgs.bodyTimer);
  const q = pgs.q.trim();
  const seq = ++pgs.bodySeq;
  // has:script alone is the list's own filter: there is no text to look for
  if (pgsQuery(q).text.length < 2) { if (pgs.body) { pgs.body = null; renderPages(); } return; }
  pgs.bodyTimer = setTimeout(async () => {
    try {
      const d = await api("/api/pages?q=" + encodeURIComponent(q));
      if (seq !== pgs.bodySeq) return;
      pgs.body = { q, matches: d.matches || [], partial: !!d.partial };
    } catch {
      if (seq !== pgs.bodySeq) return;
      pgs.body = null; // refused or too fast: the titles still filter
    }
    renderPages();
  }, 350);
}

function pageSize(n) {
  return n >= 1048576 ? (n / 1048576).toFixed(1) + " MiB" : n >= 1024 ? (n / 1024).toFixed(1) + " KiB" : n + " B";
}

function pageAgo(t) { const at = Date.parse(t); return Number.isNaN(at) ? "" : fmtAgo(at) + " ago"; }

// pgsGroup splits a list sorted by "updated" into Today / Yesterday / Earlier. Under any other sort, or when everything falls in
// one group, there are no headings: a lone "Today" says nothing.
function pgsGroup(list) {
  if (pgs.sort !== "updated") return [{ label: "", items: list }];
  const d0 = new Date(); d0.setHours(0, 0, 0, 0);
  const t0 = d0.getTime(), day = 86400000, groups = [];
  for (const p of list) {
    const at = Date.parse(p.updated_at) || 0, label = at >= t0 ? "Today" : at >= t0 - day ? "Yesterday" : "Earlier";
    const g = groups[groups.length - 1];
    if (g && g.label === label) g.items.push(p); else groups.push({ label, items: [p] });
  }
  return groups.length > 1 ? groups : [{ label: "", items: list }];
}

// A card reads top down: the preview, the title, who made it, when and which version. The "new" / "updated" dot sits on the
// card's corner; the size and kind are in the viewer's (i). The Pages list draws it, and so does the Pages tab of the side
// panel beside an agent's chat (sidepanel.js), in the list's rows layout.
function pgsCardHtml(p, current) {
  const dot = pgsDot(p), rev = p.updated_at !== p.created_at;
  return `<a class="pgs-card${current ? " current" : ""}" href="${esc(pageHash(p.id))}" data-id="${esc(p.id)}">${pgsThumb(p)}${dot ? `<span class="pgs-dot">${dot}</span>` : ""}<span class="pgs-txt">
        <span class="pgs-title">${esc(p.title)}</span>
        <span class="pgs-line"><span class="pgs-by">${esc(p.by)}</span>${p.host ? `<span class="pgs-meta">${esc(p.host)}</span>` : ""}</span>
        <span class="pgs-line"><span class="pgs-meta" title="${esc(new Date(p.updated_at).toLocaleString())}">${rev ? "updated " : ""}${esc(pageAgo(p.updated_at))}</span><span class="pgs-tags">${p.script ? `<span class="pgs-pill pgs-js" title="Runs JavaScript">JS</span>` : ""}<span class="pgs-pill">v${p.version}</span></span></span></span></a>`;
}

function renderPages() {
  const r = pgs.route;
  if (!r) return;
  const list = pagesFiltered();
  $("pgs-count").textContent = pgs.loaded && !pgs.err ? `${pgs.items.length} page${pgs.items.length === 1 ? "" : "s"}` : "";
  let html;
  if (pgs.err) html = `<div class="pgs-empty">${esc(pgs.err)}</div>`;
  else if (!pgs.loaded) html = srcWaitHtml(pagesSrc);
  else if (!pgs.items.length) html = `<div class="pgs-empty pgs-zero"><span class="pgs-zsk" aria-hidden="true"><i class="a"></i><i></i><i></i><i></i></span><b>No pages yet</b><span>An agent publishes one when it has something to show you: a plan, a mockup, a report.</span><button type="button" class="btn cp" data-copy="comebye publish report.html" aria-label="Copy the command"><code>comebye publish report.html</code></button><span class="pgs-meta">A <code>.md</code> file works too.</span></div>`;
  else {
    const card = (p) => pgsCardHtml(p, p.id === r.id);
    const body = pgs.body && pgs.body.q === pgs.q.trim() ? pgs.body.matches.filter((m) => pgs.items.some((p) => p.id === m.id)) : [];
    const hit = (m) => {
      const p = pgs.items.find((x) => x.id === m.id);
      return `<a class="pgs-hit${p.id === r.id ? " current" : ""}" href="${esc(pageHash(p.id, m.version))}" data-id="${esc(p.id)}">
      <span class="pgs-title">${esc(p.title)}</span>
      <span class="pgs-meta">v${m.version} · ${m.count} ${m.count === 1 ? "match" : "matches"}</span>
      <span class="pgs-snip">${pgsMarked(m.snippet)}</span></a>`;
    };
    if (!list.length && !body.length) html = `<div class="pgs-empty">No page matches “${esc(pgs.q)}”.</div>`;
    else {
      html = "";
      if (body.length) html += `<div class="pgs-sec">Titles${list.length ? "" : ": none"}</div>`;
      html += pgsGroup(list).map((g) => (g.label ? `<div class="pgs-sec">${esc(g.label)}</div>` : "") + g.items.map(card).join("")).join("");
      if (body.length) html += `<div class="pgs-sec" id="pgs-intext">In page text · ${body.length}${pgs.body.partial ? "+" : ""}</div>` + body.map(hit).join("");
    }
  }
  const items = $("pgs-items");
  items.className = pgs.view === "list" ? "pgs-rows" : "pgs-grid";
  const chips = pgs.loaded && !pgs.err && pgs.items.length ? pagesChips() : "";
  if ($("pgs-chips")._html !== chips) { $("pgs-chips")._html = chips; $("pgs-chips").innerHTML = chips; }
  $("pgs-chips").hidden = !chips;
  for (const b of document.querySelectorAll("#pgs-views button")) b.setAttribute("aria-pressed", String(b.dataset.view === pgs.view));
  if ($("pgs-sort").value !== pgs.sort) $("pgs-sort").value = pgs.sort;
  if (items._html !== html) {
    // A card that has focus keeps it across a redraw (previews arriving redraw the list).
    const f = document.activeElement, fid = f && items.contains(f) && f.dataset ? f.dataset.id : "", fcls = f && f.classList && f.classList.contains("pgs-hit") ? ".pgs-hit" : ".pgs-card";
    items._html = html; items.innerHTML = html;
    if (fid) { const again = items.querySelector(fcls + '[data-id="' + fid + '"]'); if (again) again.focus({ preventScroll: true }); }
  }
  pgsFill();
  pgsWatch();
  renderPageView();
}

// The two popovers of the viewer bar are static elements (index.html), registered with the shared popover rules (POPS).
function pgsFillPops(p, ver, r, opts, many) {
  $("pgs-prov").textContent = `Published by ${p.by}${p.host ? " on " + p.host : ""}${p.tagged ? " (a worker node)" : ""} · ${pageAgo(p.created_at)}${p.updated_at !== p.created_at ? ", updated " + pageAgo(p.updated_at) : ""} · ${p.kind} · ${pageSize(p.size)}${p.handoff ? " · handoff " + p.handoff : ""}`;
  const v = $("pgs-vrow"), sel = $("pgs-ver");
  v.hidden = !many;
  if (sel._html !== opts) { sel._html = opts; sel.innerHTML = opts; }
  // Restore: an older version, shown now, becomes the newest (a copy: nothing is deleted).
  const rb = $("pgs-restore"), old = ver < p.version && (p.versions || []).some((x) => x.n === ver);
  rb.hidden = !old;
  if (old) { rb.textContent = `Restore v${ver}`; rb.dataset.n = String(ver); }
  const made = pgsVerMaker((p.versions || []).find((x) => x.n === ver));
  if (made) $("pgs-prov").textContent += ` · v${ver} ${made}`;
  $("pgs-open").href = pgs.pagesUrl + "/p/" + p.id + (r.ver ? "/" + r.ver : "");
}

function pgsPop(name, show) {
  const el = $(POPS[name].id), btn = POPS[name].trigger();
  const open = show ?? el.hidden;
  if (open === !el.hidden) return;
  el.hidden = !open;
  if (open) { popOpened(name); placePop(name, btn); popItems(el)[0]?.focus(); }
  else popClosed(name);
  if (btn) btn.setAttribute("aria-expanded", String(open));
}

// Focus: read with the list out of the way. It reuses the list's own collapse (the [ key and its rail), but only for as long
// as the reader stays on a page: the browser's remembered choice is never touched, and leaving the page puts the list back.
function pagesFocus(on) {
  if (on === pgs.focus || !isDesktop()) return;
  pgs.focus = on;
  setListCollapsed(on ? true : lsGet(LIST_COLLAPSED_KEY) === "1", false);
  $("pgs-focus")?.setAttribute("aria-pressed", String(on));
}

function renderPageView() {
  const r = pgs.route, view = $("pgs-view");
  $("pages").classList.toggle("in-page", !!(r && r.id));
  if (!r || !r.id) {
    pgsPop("pgsmenu", false); pgsPop("pgsinfo", false); pagesFocus(false);
    if (view.dataset.id) { view.replaceChildren(); view.dataset.id = ""; pgs.frameKey = ""; }
    if (!view.firstChild) view.innerHTML = `<div class="pgs-pick">Pick a page from the list.</div>`;
    return;
  }
  const p = pgs.items.find((x) => x.id === r.id);
  if (!p) {
    pgs.frameKey = "";
    view.dataset.id = "";
    view.innerHTML = `<div class="pgs-pick">${pgs.loaded ? "That page is gone." : srcWaitHtml(pagesSrc)}</div>`;
    return;
  }
  // The frame keeps the version it opened. When the agent publishes a newer
  // one while the viewer follows the latest, a pill offers it instead of
  // swapping the page under the reader; clicking it reloads the frame.
  let ver = r.ver || p.version, newer = 0;
  if (view.dataset.id === p.id && pgs.frameFollow && !r.ver && !pgs.reload && pgs.frameVer && pgs.frameVer < p.version) { newer = p.version; ver = pgs.frameVer; }
  pgs.reload = false;
  if (ver === p.version) pgsMarkOpened(p);
  const key = p.id + "/" + ver;
  const vers = (p.versions || []).slice().reverse();
  const opts = vers.map((v) => `<option value="${v.n}"${v.n === ver ? " selected" : ""}>v${v.n}${v.n === p.version ? " (latest)" : ""}${pgsVerMaker(v) ? " · " + esc(pgsVerMaker(v)) : ""} · ${esc(pageAgo(v.at))}</option>`).join("");
  // The slim bar: back, title, version, then (i) for who made it and the sandbox note, focus, and ⋯ for the actions. What the
  // two popovers hold is filled in below (they are static, so a refresh of the bar does not close one).
  const ICON = {
    back: '<svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><path d="m15 5-7 7 7 7" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg>',
    info: '<svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><circle cx="12" cy="12" r="8.5" fill="none" stroke="currentColor" stroke-width="1.8"/><path d="M12 11v5M12 8h.01" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/></svg>',
    focus: '<svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><rect x="3.5" y="4.5" width="17" height="15" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.8"/><path d="M9.5 4.5v15M16 9.5l-2.5 2.5 2.5 2.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>',
    chat: '<svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H11l-5 4v-4h-.5A1.5 1.5 0 0 1 4 14.5z" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"/></svg>',
    more: '<svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><circle cx="5" cy="12" r="1.5" fill="currentColor"/><circle cx="12" cy="12" r="1.5" fill="currentColor"/><circle cx="19" cy="12" r="1.5" fill="currentColor"/></svg>',
  };
  // Below 1100px the bar floats over the Page as two capsules (index.html "Floating chrome", #pgs-view is .fc): back, the
  // title and the version at the left (the offline strip hangs under them), the Page's own actions at the right.
  const bar = `<header class="pgs-bar"><div class="fc-cap fc-cap-l">
    <button type="button" class="pgs-ib" id="pgs-vback" aria-label="Back to Pages">${ICON.back}</button>
    <h2 class="pgs-t">${esc(p.title)}</h2>
    ${newer ? `<button type="button" class="btn sm pgs-new" id="pgs-new">v${newer} is out · reload</button>` : `<span class="pgs-pill${ver === p.version ? " cur" : ""}" id="pgs-vpill">v${ver}${ver < p.version ? " · older" : ""}</span>`}
    <div class="fc-chips"></div></div>
    <span class="pgs-sp"></span>
    <div class="fc-cap fc-cap-r"><button type="button" class="pgs-ib" id="pgs-infob" aria-label="About this page" aria-haspopup="dialog" aria-controls="pgs-infopop" aria-expanded="${!$("pgs-infopop").hidden}">${ICON.info}</button>
    <button type="button" class="pgs-ib pgs-chatb" id="pgs-chat" aria-label="Chat about this page" title="Chat about this page: start a read-only helper">${ICON.chat}<span class="pgs-chatl">Chat</span></button>
    <button type="button" class="pgs-ib pgs-focusb" id="pgs-focus" aria-label="Focus: hide the list" aria-pressed="${pgs.focus}" title="Focus: hide the list ( [ )">${ICON.focus}</button>
    <button type="button" class="pgs-ib" id="pgs-menub" aria-label="More" aria-haspopup="menu" aria-controls="pgs-menu" aria-expanded="${!$("pgs-menu").hidden}">${ICON.more}</button></div></header>`;
  pgsFillPops(p, ver, r, opts, vers.length > 1);
  if (view.dataset.id === p.id && pgs.frameKey === key) {
    // Same page and version: refresh the bar only, so the page keeps its state.
    view.querySelector(".pgs-bar").outerHTML = bar;
    floatWatch(view); stripSoon(); // the new bar's capsules, and the offline strip back under them
    pgsPlanSync();
    pagesMade(p.id, ver);
    pgsChatGate(p.id);
    return;
  }
  pgsPop("pgsmenu", false); pgsPop("pgsinfo", false);
  view.dataset.id = p.id;
  pgs.frameKey = key;
  pgs.frameVer = ver;
  pgs.frameFollow = !r.ver;
  view.innerHTML = bar + `<div class="pgs-planrow" hidden></div><div class="pgs-sel" id="pgs-sel" hidden></div><div class="pgs-body">${pageFrameHtml(p, ver)}<aside class="pgs-tray" id="pgs-tray" aria-label="Comments" hidden></aside></div>`;
  floatWatch(view); stripSoon();
  pgsPlanSync();
  pageFrameWire(view);
  pgcOpen(p, ver);
  pagesMade(p.id, ver);
  pgsChatGate(p.id);
}

// pgsPlanSync: under the viewer's bar, "Plan: <title> ▸" when the Page shown is a plan's Page (#151 slice 4): it leads to the
// plan's focus, where the Page sits beside the planner's chat and the plan's decisions. Called on each draw and when the
// ledger changes (planFocusChanged), as the plan may be read after the Page.
function pgsPlanSync() {
  const row = document.querySelector("#pgs-view .pgs-planrow"), r = pgs.route;
  if (!row) return;
  const p = r && r.id ? planOfPage(r.id) : null;
  const html = p ? `<a class="pgs-plan" href="#/plan/${escAttr(encodeURIComponent(p.id))}" data-plan="${escAttr(p.id)}" title="${escAttr("Open the plan “" + p.title + "”: this Page beside the planner's chat, with its decisions and slices")}"><span class="pgs-plank">Plan:</span> <span class="pgs-plant">${esc(p.title || p.id)}</span> <span class="pgs-planph">· ${esc(planPhase(p))}</span> <span aria-hidden="true">▸</span></a>` : "";
  if (row._html !== html) { row._html = html; row.innerHTML = html; }
  row.hidden = !p;
}

// The frame a page is shown in, wherever it is shown: the Pages viewer, the review split (#rs) and the Pages tab of the side
// panel (sidepanel.js). allow="clipboard-write": a page's Copy button may write the clipboard (on a click; it can never read it).
function pageFrameHtml(p, ver) {
  return `<iframe class="pgs-frame" style="color-scheme:${pgsScheme()}" sandbox="allow-scripts" allow="clipboard-write" referrerpolicy="no-referrer" title="${escAttr(p.title || p.id)}" data-by="${escAttr(p.by || "")}" src="${escAttr((pgs.pagesUrl || "") + "/p/" + p.id + "/" + ver)}"></iframe>`;
}
// pageFrameWire: the frame in el gets the app's theme and the comment marks once it loads.
function pageFrameWire(el) {
  const fr = el.querySelector("iframe.pgs-frame");
  if (!fr) return;
  fr.addEventListener("load", sendPageTheme);
  fr.addEventListener("load", pgcMarks);
}

// The session that made a version of a page: the transcript index knows, from the
// publish command's output, so this works for old pages too. The strip is the app's, outside the
// page's sandbox, and stays hidden when the index has nothing (or is off): the page reads the same.
const PGS_MADE_TTL = 60000;
async function pagesMade(id, ver) {
  let c = pgs.made.get(id);
  if (!c || Date.now() - c.at > PGS_MADE_TTL) {
    c = { at: Date.now(), items: [] };
    pgs.made.set(id, c);
    try { c.items = ((await api("/api/recall/produced?ref=" + encodeURIComponent(id))).produced || []).filter((x) => x.type === "page" && x.ref === id); } catch { c.items = []; }
  }
  const box = $("pgs-made");
  const r = pgs.route;
  if (!box || !r || r.id !== id || ((r.ver || (pgs.items.find((x) => x.id === id) || {}).version) !== ver)) return;
  const hasStamp = (((pgs.items.find((x) => x.id === id) || {}).versions || []).find((v) => v.n === ver) || {}).session;
  if (!c.items.length && !hasStamp) { box.hidden = true; box.replaceChildren(); return; }
  // Each version names its own session: a key can gather versions from several.
  const want = "version " + ver;
  const it = c.items.find((x) => x.detail === want);
  // The hub's publish stamp names the session when the index has not matched the publish command
  // (a session not archived yet); the link is only offered once the index has that session.
  const pg = pgs.items.find((x) => x.id === id);
  const stamp = !it && pg && ((pg.versions || []).find((v) => v.n === ver) || {}).session;
  if (stamp) {
    c.stamps = c.stamps || new Map();
    const k = stamp.host + "/" + stamp.kind + "/" + stamp.id;
    if (!c.stamps.has(k)) {
      c.stamps.set(k, null);
      try { c.stamps.set(k, await api(rcSessionURL({ session: stamp }) + "?limit=1")); } catch { c.stamps.set(k, false); }
      if ($("pgs-made") !== box || !pgs.route || pgs.route.id !== id) return;
    }
  }
  const stamped = stamp && c.stamps.get(stamp.host + "/" + stamp.kind + "/" + stamp.id);
  const kids = [];
  if (stamped) {
    const t = document.createElement("span");
    t.className = "pgs-madetxt";
    t.textContent = `Made in ${(stamped.session && stamped.session.title) || stamp.id} · ${stamp.host} · ${pageAgo(pg.updated_at)}`;
    const a = document.createElement("a");
    a.className = "btn pgs-opensess"; a.id = "pgs-opensess";
    a.href = rcSessionHash(stamp);
    a.textContent = "Open session ▸";
    kids.push(t, a);
  } else if (it) {
    const t = document.createElement("span");
    t.className = "pgs-madetxt";
    t.textContent = `Made in ${it.session.title || it.session.id} · ${it.session.host} · turn ${it.seq} · ${pageAgo(it.ts)}`;
    const a = document.createElement("a");
    a.className = "btn pgs-opensess"; a.id = "pgs-opensess";
    a.href = rcSessionHash(it.session, { seq: it.seq, sub: it.sub });
    a.textContent = "Open session ▸";
    kids.push(t, a);
  } else if (!c.items.length) {
    box.hidden = true; box.replaceChildren(); return;
  } else {
    const t = document.createElement("span");
    t.className = "pgs-madetxt";
    t.textContent = "No session found for this version. Other versions: " + c.items.map((x) => (x.detail || "").replace("version ", "v")).filter(Boolean).join(", ") + ".";
    kids.push(t);
  }
  box.replaceChildren(...kids);
  box.hidden = false;
}

// The page's frame is an opaque origin, so it cannot read this app's theme.
// The app hands it the colours instead: a message {type:"comebye-theme",
// scheme:"light"|"dark", tokens:{"--bg":"#...", ...}} after the frame loads
// and whenever the theme changes. Colours only, nothing else; the target
// origin is "*" because an opaque origin cannot be named. A page that does not
// listen ignores it. It also says font:"serif"|"sans" (the Font setting); the Markdown shell follows it.
function pageThemeMessage() {
  const t = window.ComebyeThemes && ComebyeThemes.byId[document.documentElement.getAttribute("data-theme")];
  if (!t) return null;
  const tokens = {};
  for (const k of Object.keys(t.vars)) tokens["--" + k] = String(t.vars[k]);
  // The depth tokens follow the Surfaces setting: under Flat they are the plain panel, border and shadow colours.
  const dt = CT.depthTokens(t.vars);
  for (const k of Object.keys(dt)) tokens["--" + k] = String(dt[k]);
  return { type: "comebye-theme", scheme: t.mode, font: CT.fontChoice() === "serif" ? "serif" : "sans", tokens };
}

function pageFrames() { return document.querySelectorAll("#pgs-view iframe.pgs-frame, #rs iframe.pgs-frame, #sp-body iframe.pgs-frame"); }

function sendPageTheme() {
  if (pgs.route) pgsImgs();
  // The frame element's own color-scheme is what a browser takes as the frame's prefers-color-scheme: set it
  // on every theme change, so a page that never listens (or has not yet) still paints in the app's mode.
  const sc = pgsScheme();
  for (const fr of pageFrames()) if (fr.style.colorScheme !== sc) fr.style.colorScheme = sc;
  const m = pageThemeMessage();
  if (!m) return;
  for (const fr of pageFrames()) if (fr.contentWindow) fr.contentWindow.postMessage(m, "*");
}

// A page says {type:"comebye-page-ready"} as soon as its script runs (before its images load), and gets the
// theme at once; the send on the frame's load stays as the fallback. No data in the message: only the type is read.
window.addEventListener("message", (e) => {
  if (!e.data || typeof e.data !== "object" || e.data.type !== "comebye-page-ready") return;
  if (e.origin !== "null" && !(pgs.pagesUrl && e.origin === pgs.pagesUrl)) return;
  const m = pageThemeMessage();
  if (!m) return;
  for (const fr of pageFrames()) if (fr.contentWindow && e.source === fr.contentWindow) { fr.style.colorScheme = pgsScheme(); fr.contentWindow.postMessage(m, "*"); }
});

// Every theme change (picker, preview, the OS scheme under System) sets data-theme.
new MutationObserver(sendPageTheme).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme", "data-font", "data-depth"] });

// ---- Comments on a page ----
// The page is untrusted code in a sandboxed frame. The hub adds a small script
// to every page it serves that reports the text the user selects:
//   {type:"comebye-selection", v:1, quote, before, after}   (all strings)
// That is the only thing a page can tell this app, and it is checked here, not
// believed: the message must come from the frame this app opened, carry exactly
// these keys with strings within the limits, and arrive no faster than 10 a
// second. It has no recipient and no page id: the comments go to the page the
// viewer shows, and the hub sends them to that page's publisher. Page text is
// put in the DOM with textContent only. See docs/security.md.
const PGC = { quote: 500, around: 80, note: 1000, max: 20, burst: 10 };
const pgc = { split: false, id: "", ver: 0, title: "", by: "", sel: null, composing: false, busy: false, drafts: new Map(), seen: [], sent: [], revs: 0, chg: false };

function pgcClean(s, n) {
  return String(s).replace(/[\u0000-\u001f\u007f-\u009f]/g, " ").replace(/\s+/g, " ").trim().slice(0, n);
}

// The strict schema: null for anything else.
function pageSelectionMessage(d) {
  if (!d || typeof d !== "object" || Array.isArray(d)) return null;
  const keys = Object.keys(d);
  if (keys.length !== 5 || !["type", "v", "quote", "before", "after"].every((k) => keys.includes(k))) return null;
  if (d.type !== "comebye-selection" || d.v !== 1) return null;
  if (typeof d.quote !== "string" || typeof d.before !== "string" || typeof d.after !== "string") return null;
  if (d.quote.length > PGC.quote * 2 || d.before.length > PGC.around * 2 || d.after.length > PGC.around * 2) return null;
  return { quote: pgcClean(d.quote, PGC.quote), before: pgcClean(d.before, PGC.around), after: pgcClean(d.after, PGC.around) };
}

// {type:"comebye-revisions", v:1, count}: how many blocks of the page carry a
// data-revision mark (an agent's note of what it changed). Exactly those keys.
function pageRevisionsMessage(d) {
  if (!d || typeof d !== "object" || Array.isArray(d)) return null;
  const keys = Object.keys(d);
  if (keys.length !== 3 || !["type", "v", "count"].every((k) => keys.includes(k))) return null;
  if (d.type !== "comebye-revisions" || d.v !== 1 || !Number.isInteger(d.count) || d.count < 0 || d.count > 10000) return null;
  return { count: d.count };
}

// The Page menu offers to outline what the agent marked as changed in this version.
function pgcChgItem() {
  if (window.SP) window.SP.pagesBar(); // the side panel's Changes button
  const b = $("pgs-chg");
  if (!b) return;
  b.hidden = !(pgc.revs > 0 && pgc.ver > 1);
  b.textContent = pgc.chg ? "Hide change highlights" : "Highlight what changed in v" + pgc.ver;
}

// pgcKeepChanges: the frame of a new version keeps "Changes" on (the side panel follows a chat helper's Page).
function pgcKeepChanges(fr) {
  if (!fr) return;
  pgc.chg = true;
  fr.addEventListener("load", () => { if (fr.contentWindow && pgc.chg) fr.contentWindow.postMessage({ type: "comebye-changes", v: 1, on: true, since: Math.max(0, pgc.ver - 1) }, "*"); }, { once: true });
  pgcChgItem();
}

function pgcToggleChanges() {
  const fr = pgcFrame();
  if (!fr || !fr.contentWindow) return;
  pgc.chg = !pgc.chg;
  fr.contentWindow.postMessage({ type: "comebye-changes", v: 1, on: pgc.chg, since: Math.max(0, pgc.ver - 1) }, "*");
  pgcChgItem();
}

// The viewer the comments work on: the review split, else the Pages screen, else the side panel's Pages tab (sidepanel.js). The
// strip and tray (#pgs-sel, #pgs-tray) are found by id, and the three containers come in that order in the document, so the
// first of each id is the one beside this frame.
function pgcFrame() { return document.querySelector("#rs:not([hidden]) iframe.pgs-frame") || document.querySelector("#pgs-view iframe.pgs-frame") || document.querySelector("#sp-body iframe.pgs-frame"); }

window.addEventListener("message", (e) => {
  const fr = pgcFrame();
  if (!fr || !fr.contentWindow || e.source !== fr.contentWindow) return; // not the frame this app opened
  // A sandboxed frame has the opaque origin "null"; one served from the pages origin may name it.
  if (e.origin !== "null" && !(pgs.pagesUrl && e.origin === pgs.pagesUrl)) return;
  const now = Date.now();
  pgc.seen = pgc.seen.filter((t) => now - t < 1000);
  if (pgc.seen.length >= PGC.burst) return;
  pgc.seen.push(now);
  const rv = pageRevisionsMessage(e.data);
  if (rv) { pgc.revs = rv.count; pgcChgItem(); return; }
  const m = pageSelectionMessage(e.data);
  if (!m) return;
  if (pgc.composing) return; // keep the text being commented while the user types
  pgc.sel = m.quote ? m : null;
  pgcRender();
});

// ---- Links in a page: "Leaving Comebye" ----
// The frame may not open a tab (no allow-popups: security review F7). The hub's script in the page stops a click on a link
// to another site and asks: {type:"comebye-open", v:1, url}. That is a request, not a command: it counts only from a frame
// this app loaded, only while the user's click is still live (navigator.userActivation.isActive), once per activation,
// with an http(s) or mailto URL under 2 KB, and all it does is show this sheet. The link opens from the user's tap on
// Open in browser, noopener and noreferrer, so the new tab has no handle on the app.
const LK_MAX = 2048;
const lk = { open: false, url: "", armed: true, poll: 0 };

function pageOpenMessage(d) {
  if (!d || typeof d !== "object" || Array.isArray(d)) return null;
  const keys = Object.keys(d);
  if (keys.length !== 3 || !["type", "v", "url"].every((k) => keys.includes(k))) return null;
  if (d.type !== "comebye-open" || d.v !== 1 || typeof d.url !== "string" || !d.url || d.url.length >= LK_MAX) return null;
  let u;
  try { u = new URL(d.url); } catch { return null; }
  if (u.protocol === "mailto:") return { url: u.href, host: decodeURIComponent(u.pathname || "").slice(0, 200) || "an email", mail: true };
  if ((u.protocol !== "http:" && u.protocol !== "https:") || !u.host) return null;
  return { url: u.href, host: u.host, mail: false };
}

// One sheet per activation: after one is accepted, the next waits until the activation it came on has ended, or the user
// has gone back into the page (focus leaves this window for the frame). Otherwise a page could answer the tap on Cancel,
// itself an activation of this window, with a new sheet.
function lkRearm() {
  clearInterval(lk.poll);
  lk.poll = setInterval(() => {
    if (lk.open) return;
    if (!navigator.userActivation || !navigator.userActivation.isActive) { lk.armed = true; clearInterval(lk.poll); }
  }, 250);
}
window.addEventListener("blur", () => { if (!lk.open && document.activeElement && document.activeElement.matches && document.activeElement.matches("iframe.pgs-frame")) { lk.armed = true; clearInterval(lk.poll); } });

window.addEventListener("message", (e) => {
  if (!e.data || typeof e.data !== "object" || e.data.type !== "comebye-open") return;
  // Any frame pageFrameHtml made (the Pages screen, the review split, the side panel, a plan's Page tab), nothing else.
  const fr = [...document.querySelectorAll("iframe.pgs-frame")].find((f) => f.contentWindow && e.source === f.contentWindow);
  if (!fr) return; // not a frame this app loaded
  if (e.origin !== "null" && !(pgs.pagesUrl && e.origin === pgs.pagesUrl)) return;
  if (!navigator.userActivation || !navigator.userActivation.isActive) return; // no click behind it
  if (lk.open || !lk.armed) return;
  const m = pageOpenMessage(e.data);
  if (!m) return;
  lk.armed = false;
  lkShow(m, fr.getAttribute("title") || "", fr.dataset.by || "");
});

function lkShow(m, title, by) {
  const d = $("lk");
  if (!d) return;
  lk.open = true; lk.url = m.url;
  $("lk-host").textContent = m.host;
  $("lk-url").textContent = m.url;
  $("lk-from").textContent = (title ? "From the page “" + title + "”" : "From a page") + (by ? ", published by " + by : "") + ".";
  $("lk-go").textContent = m.mail ? "Open in mail" : "Open in browser";
  $("lk-copy").textContent = m.mail ? "Copy address" : "Copy link";
  $("lk-copy").dataset.copy = m.mail ? m.host : m.url;
  if (d.showModal) { if (!d.open) d.showModal(); } else d.setAttribute("open", "");
  $("lk-cancel").focus();
}

function lkClose() {
  const d = $("lk");
  if (d && d.open) { if (d.close) d.close(); else d.removeAttribute("open"); }
}
function lkClosed() {
  if (!lk.open) return;
  lk.open = false; lk.url = "";
  // Leave focus in this window, so the next tap in the page is seen (blur) and re-arms the sheet.
  if (document.activeElement && document.activeElement.matches && document.activeElement.matches("iframe.pgs-frame")) document.activeElement.blur();
  lkRearm();
}

function lkWire() {
  const d = $("lk");
  if (!d) return;
  d.addEventListener("close", lkClosed);
  d.addEventListener("keydown", (e) => { if (e.key === "Escape") e.stopPropagation(); }); // the dialog's own Escape, nobody else's
  d.addEventListener("click", (e) => { if (e.target === d) lkClose(); }); // the backdrop
  $("lk-cancel").addEventListener("click", lkClose);
  $("lk-go").addEventListener("click", () => {
    const url = lk.url;
    lkClose();
    if (!url) return;
    if (/^mailto:/i.test(url)) { location.href = url; return; }
    window.open(url, "_blank", "noopener,noreferrer");
  });
  $("lk-copy").addEventListener("click", () => {
    const t = $("lk-copy").dataset.copy || lk.url;
    lkClose();
    if (t) copyText(t).then((ok) => toast(ok ? "Copied" : "Could not copy", !ok));
  });
}
lkWire();

function pgcKey() { return pgc.id + "/" + pgc.ver; }
function pgcItems() { return pgc.drafts.get(pgcKey()) || []; }

function pgcOpen(p, ver, split) {
  Object.assign(pgc, { id: p.id, ver, title: p.title, by: p.by, split: !!split, sel: null, composing: false, busy: false, seen: [], sent: [], revs: 0, chg: false });
  pgcRender();
  pgcLoad();
  pgcChgItem();
}

// The comments already sent on this page, with their status (hub: open, or
// addressed once a newer version no longer has the quoted text).
async function pgcLoad() {
  const id = pgc.id;
  try {
    const r = await api("/api/pages/" + encodeURIComponent(id) + "/comments");
    if (pgc.id !== id) return;
    pgc.sent = Array.isArray(r.comments) ? r.comments : [];
  } catch { return; }
  pgcRender();
}

// Tell the page which quotes to mark. The page does the marking (it alone can
// see its own text); it takes these only from this app's window and treats
// them as text to find, never as markup.
function pgcMarks() {
  const fr = pgcFrame();
  if (!fr || !fr.contentWindow) return;
  const quotes = pgc.sent.filter((c) => c.status === "open").map((c) => c.quote).concat(pgcItems().map((c) => c.quote)).slice(0, 40);
  fr.contentWindow.postMessage({ type: "comebye-marks", v: 1, quotes }, "*");
}

function pgcReveal(quote) {
  const fr = pgcFrame();
  if (fr && fr.contentWindow) fr.contentWindow.postMessage({ type: "comebye-reveal", v: 1, quote }, "*");
}

function pgcEl(tag, cls, text) {
  const el = document.createElement(tag);
  if (cls) el.className = cls;
  if (text != null) el.textContent = text;
  return el;
}

// pgcDrawStrip fills the strip for the selection: the quote and Comment, or the note box while composing.
function pgcDrawStrip(strip) {
  const q = pgcEl("span", "pgs-selq", "“" + pgc.sel.quote + "”");
  q.title = pgc.sel.quote;
  if (!pgc.composing) {
    const b = pgcEl("button", "btn primary", "Comment");
    b.type = "button"; b.id = "pgs-addc";
    b.addEventListener("click", () => { pgc.composing = true; pgcRender(); });
    strip.append(q, b);
  } else {
    const ta = pgcEl("textarea");
    ta.id = "pgs-note"; ta.maxLength = PGC.note; ta.rows = 3; ta.placeholder = "Your comment on this text";
    ta.setAttribute("aria-label", "Your comment on the selected text");
    const add = pgcEl("button", "btn primary", "Add"), cancel = pgcEl("button", "btn", "Cancel");
    add.type = cancel.type = "button"; add.id = "pgs-noteadd"; cancel.id = "pgs-notecancel";
    const done = () => {
      const note = ta.value.trim();
      if (!note || pgcItems().length >= PGC.max) return;
      const list = pgcItems().slice();
      list.push({ quote: pgc.sel.quote, before: pgc.sel.before, after: pgc.sel.after, note });
      pgc.drafts.set(pgcKey(), list);
      pgc.sel = null; pgc.composing = false; pgcRender();
    };
    add.addEventListener("click", done);
    cancel.addEventListener("click", () => { pgc.composing = false; pgc.sel = null; pgcRender(); });
    ta.addEventListener("keydown", (ev) => { if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey)) { ev.preventDefault(); done(); } });
    const row = pgcEl("div", "pgs-selrow"); row.append(add, cancel);
    strip.append(q, ta, row);
    setTimeout(() => ta.focus(), 0);
  }
}

function pgcRender() {
  const strip = $("pgs-sel"), tray = $("pgs-tray");
  if (!strip || !tray) return;
  const items = pgcItems();
  // The strip: the selected text and what to do with it. Drawn again only when the selection or the composing state
  // changed: a redraw for anything else (the sent comments arriving, a draft added) between the press and the release
  // of Comment put a new button under the release, the browser then fired no click, and the tap was lost.
  const stripKey = pgc.sel ? JSON.stringify([pgc.sel.quote, pgc.sel.before, pgc.sel.after, !!pgc.composing]) : "";
  if (strip._key !== stripKey) {
    strip._key = stripKey;
    strip.replaceChildren();
    strip.hidden = !pgc.sel;
    if (pgc.sel) pgcDrawStrip(strip);
  }
  // The tray: the comments to send, Send, and below them what was sent. Patched, not rebuilt (#139 slice 5): a redraw
  // that changed nothing touches nothing. Rebuilt on every pgcRender (a selection, the sent comments arriving), it put a
  // relayout under a press on Comment in the strip above the Page's frame, and the release went to the frame.
  tray.hidden = items.length === 0 && pgc.sent.length === 0;
  rsNotesRefresh();
  pgcMarks();
  if (tray.hidden) { tray.replaceChildren(); return; }
  let html = "";
  if (items.length) html += `<h3>To send · ${items.length}</h3>`;
  items.forEach((c, i) => {
    html += `<div class="pgs-cmt" data-key="d${i}"><button class="pgs-cmtx" type="button" data-pgc-rm="${i}" aria-label="Remove comment ${i + 1}">×</button>`
      + `<div class="pgs-cmtq">“${esc(c.quote)}”</div><div class="pgs-cmtn">${esc(c.note)}</div></div>`;
  });
  if (items.length) {
    html += `<button class="btn primary" type="button" id="pgs-sendc"${pgc.busy ? " disabled" : ""}>${esc(pgc.busy ? "Sending…" : "Send to " + (pgc.by || "publisher"))}</button>`
      + `<div class="pgs-cmthint">${pgc.split ? "Or leave them: they go with your answer on the right. Send files one To do item and messages the page’s publisher." : "Files one To do item and messages the page’s publisher."}</div>`;
  }
  if (pgc.sent.length) {
    html += `<h3 class="pgs-senth">Sent · ${pgc.sent.length}</h3>`;
    for (const c of pgc.sent.slice().reverse()) {
      const done = c.status === "addressed";
      html += `<div class="pgs-cmt sent" data-key="s${esc(c.id)}"><button class="pgs-cmtx" type="button" data-pgc-forget="${esc(c.id)}" aria-label="Forget this comment">×</button>`
        + `<button class="pgs-cmtq link" type="button" data-pgc-show="${esc(c.id)}" title="Show it in the page">“${esc(c.quote)}”</button>`
        + `<div class="pgs-cmtn">${esc(c.note)}</div>`
        + `<div class="pgs-cmtmeta"><span class="chip ${done ? "green" : "yellow"}">${done ? "addressed" : "open"}</span><span>v${esc(String(c.version))}</span></div></div>`;
    }
  }
  patchHTML(tray, html);
  tray.onclick = pgcTrayClick;
}
// pgcTrayClick: the tray's buttons, by what they carry (the tray is patched, so its buttons have no handlers of their own).
async function pgcTrayClick(ev) {
  const b = ev.target.closest("button");
  if (!b || !ev.currentTarget.contains(b)) return;
  if (b.id === "pgs-sendc") { pgcSend(); return; }
  if (b.dataset.pgcRm != null) { const l = pgcItems().slice(); l.splice(+b.dataset.pgcRm, 1); pgc.drafts.set(pgcKey(), l); pgcRender(); return; }
  const id = b.dataset.pgcForget || b.dataset.pgcShow, c = id && pgc.sent.find((x) => x.id === id);
  if (!c) return;
  if (b.dataset.pgcShow) { pgcReveal(c.quote); return; }
  try { await api("/api/pages/" + encodeURIComponent(pgc.id) + "/comments/" + encodeURIComponent(c.id), { method: "DELETE" }); } catch (e) { toast("Could not remove it: " + (e && e.message ? e.message : e), true); return; }
  pgc.sent = pgc.sent.filter((x) => x.id !== c.id); pgcRender();
}

async function pgcSend() {
  const items = pgcItems();
  if (!items.length || pgc.busy) return;
  const key = pgcKey(), id = pgc.id, ver = pgc.ver;
  pgc.busy = true; pgcRender();
  try {
    const r = await api("/api/pages/" + encodeURIComponent(id) + "/comments", { method: "POST", body: JSON.stringify({ version: ver, comments: items }) });
    pgc.drafts.delete(key);
    pgcLoad();
    toast(r && r.sent === "queued" ? `Sent ${items.length} comment${items.length === 1 ? "" : "s"}: in To do and queued to the publisher` : (r && r.note) || "Saved in To do");
  } catch (e) {
    toast("Could not send the comments: " + (e && e.message ? e.message : e), true);
  }
  pgc.busy = false;
  if (pgcKey() === key) pgcRender();
}

// syncPages follows the hash: route() calls it.
function syncPages() {
  const r = parsePagesRoute();
  const el = $("pages");
  const was = !el.hidden, prev = pgs.route;
  pgs.route = r;
  el.hidden = !r;
  pagesStamp(r, was, prev);
  if (!r) {
    pgsPop("pgsmenu", false); pgsPop("pgsinfo", false); pagesFocus(false);
    $("pgs-view").replaceChildren(); $("pgs-view").dataset.id = ""; pgs.frameKey = "";
    if (was && window.SP) window.SP.pageRefocus(); // the comments were the Pages viewer's: back to the panel's page, if it shows one
    return;
  }
  if (!was) {
    $("pgs-q").value = pgs.q;
    pagesLoad(); // later reads: changed{pages} and the safety poll

  } else if (r.id && !pgs.items.some((p) => p.id === r.id)) {
    pagesLoad(); // a page published since the list was read
  }
  renderPages();
}

// Where did this history entry's page come from? Stamped once into the entry's own state (pgFrom), so it survives Back, Forward,
// a reload and the replaceState calls that keep history.state: "app" (arrived from another screen: Back returns there),
// "gallery" (from the list, or hopping between pages beside it: Back is the list), "cold" (the first screen this tab ever showed:
// nothing in the app to go back to).
function pagesStamp(r, was, prev) {
  const seen = pgs.booted; pgs.booted = true;
  if (!r || !r.id || (history.state && history.state.pgFrom)) return;
  const from = !seen ? "cold" : was ? "gallery" : "app";
  history.replaceState({ ...(history.state || {}), pgFrom: from }, "", location.href);
}
// pagesUnwind leaves a page: Back to the screen it was opened from, or to the gallery (replacing the page's entry, so the
// history shrinks instead of piling a gallery entry on top of the page).
function pagesUnwind() {
  if (history.state && history.state.pgFrom === "app") { history.back(); return; }
  vtLeave("#/pages");
}

function closePages() {
  vtLeave(location.pathname + location.search);
}

// Back from a page is the gallery; back from the gallery is the way out, on a phone. In the pane (desktop) the nav is the way out.
function pagesBack() {
  if (pgs.route && pgs.route.id) pagesUnwind();
  else if (!isDesktop()) closePages();
}

async function pagesDelete() {
  const r = pgs.route, p = r && pgs.items.find((x) => x.id === r.id);
  if (!p || !confirm(`Delete “${p.title}”?\n\nThis removes the page and all ${(p.versions || []).length} kept version(s) for good.`)) return;
  try {
    await api("/api/pages/" + encodeURIComponent(p.id), { method: "DELETE" });
    pgs.items = pgs.items.filter((x) => x.id !== p.id);
    toast("Deleted");
    pagesUnwind();
  } catch (e) { toast(e.message, true); }
}

function initPages() {
  $("pgs-back").addEventListener("click", pagesBack);
  $("pgs-q").addEventListener("input", (ev) => { pgs.q = ev.target.value; renderPages(); pagesBodySearch(); });
  $("pgs-sort").addEventListener("change", (ev) => { pgs.sort = ev.target.value; lsSet("comebye.pgs.sort", pgs.sort); renderPages(); });
  $("pgs-views").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-view]");
    if (!b) return;
    pgs.view = b.dataset.view; lsSet("comebye.pgs.view", pgs.view); renderPages();
  });
  $("pgs-chips").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-chip]");
    if (!b) return;
    pgs.chip = b.dataset.chip; renderPages();
  });
  $("pgs-chips").addEventListener("click", (ev) => { // Interactive: add or remove has:script in the search box
    if (!ev.target.closest("button[data-script]")) return;
    const pq = pgsQuery(pgs.q);
    pgs.q = pq.script ? pq.text : (PGS_SCRIPT + " " + pq.text).trim();
    $("pgs-q").value = pgs.q;
    renderPages(); pagesBodySearch();
  });
  $("pages").addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && (!$("pgs-menu").hidden || !$("pgs-infopop").hidden)) return; // the popover answers it
    if (ev.key === "Escape") { ev.stopPropagation(); pagesBack(); }
  });
  $("pages").addEventListener("change", (ev) => {
    if (ev.target.id !== "pgs-ver" || !pgs.route) return;
    pgsPop("pgsmenu", false);
    const p = pgs.items.find((x) => x.id === pgs.route.id), n = Number(ev.target.value);
    history.replaceState(history.state, "", pageHash(pgs.route.id, p && n === p.version ? 0 : n));
    pgs.reload = true; // an explicit pick loads that version, pill or not
    route();
  });
  $("pages").addEventListener("click", async (ev) => {
    if (ev.target.closest("#pgs-vback")) { pagesBack(); return; }
    if (ev.target.closest("#pgs-menub")) { pgsPop("pgsmenu"); return; }
    if (ev.target.closest("#pgs-infob")) { pgsPop("pgsinfo"); return; }
    if (ev.target.closest("#pgs-focus")) { pagesFocus(!pgs.focus); return; }
    if (ev.target.closest("#pgs-chatpick")) { pgsPop("pgsmenu", false); openChatPick(pgs.route && pgs.route.id, false); return; }
    if (ev.target.closest("#pgs-chatnew")) { pgsPop("pgsmenu", false); pagesChat(true); return; }
    if (ev.target.closest("#pgs-chat, #pgs-chatmi")) { pgsPop("pgsmenu", false); pagesChat(); return; }
    if (ev.target.closest("#pgs-chg")) { pgsPop("pgsmenu", false); pgcToggleChanges(); return; }
    if (ev.target.closest("#pgs-del")) { pgsPop("pgsmenu", false); pagesDelete(); return; }
    if (ev.target.closest("#pgs-restore")) {
      pgsPop("pgsmenu", false);
      const id = pgs.route && pgs.route.id, n = Number($("pgs-restore").dataset.n);
      if (!id || !n) return;
      try {
        const r = await pageRestore(id, n);
        toast(`Restored v${n} as v${r.page.version}`);
        await pagesLoad();
        history.replaceState(history.state, "", pageHash(id, 0));
        pgs.reload = true;
        route();
      } catch (e) { toast(e.message, true); }
      return;
    }
    if (ev.target.closest("#pgs-new")) { pgs.reload = true; renderPageView(); return; }
    const pl = ev.target.closest("a.pgs-plan");
    if (pl && !ev.metaKey && !ev.ctrlKey && !ev.shiftKey && ev.button === 0) { ev.preventDefault(); openPlan(pl.dataset.plan); return; }
    if (!ev.target.closest("#pgs-copy")) return;
    pgsPop("pgsmenu", false);
    const r = pgs.route, base = pgs.pagesUrl || pgs.publicUrl || location.origin;
    const link = base + "/p/" + r.id + (r.ver ? "/" + r.ver : "");
    if (await copyText(link)) toast("Link copied"); else toast(link);
  });
  // A link in a report or to-do item to one of this hub's pages
  // opens it here.
  document.addEventListener("click", (ev) => {
    if (ev.defaultPrevented || ev.button !== 0 || ev.metaKey || ev.ctrlKey || ev.shiftKey) return;
    const a = ev.target.closest && ev.target.closest("a[href]");
    if (!a || a.closest("#pages") || a.getAttribute("target") === "_blank" && a.id === "pgs-open") return;
    const pg = pageFromUrl(a.href);
    if (!pg) return;
    ev.preventDefault();
    location.hash = pageHash(pg.id, pg.ver);
  });
}
// pages: the list only (titles, authors, dates), never a page's body.
cacheItem("pages", {
  src: pagesSrc,
  get: () => (pgs.loaded && !pgs.err && pgs.items.length ? { pages: cacheCut(pgs.items, 2000), public_url: pgs.publicUrl, pages_url: pgs.pagesUrl } : null),
  put: (d) => {
    if (!d || !Array.isArray(d.pages) || !d.pages.length) return false;
    pgs.items = d.pages;
    pgs.publicUrl = typeof d.public_url === "string" ? d.public_url : "";
    pgs.pagesUrl = typeof d.pages_url === "string" ? d.pages_url : "";
    pgsOpenedInit();
    pgs.loaded = true;
  },
  drop: () => { pgs.items = []; pgs.loaded = false; },
});
