// Comebye, Transcripts: searching and reading archived sessions. One of the app's plain scripts, loaded in web.Shell's
// order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ agentHash api fmtAgo renderMarkdown renderNav state toast vtLeave
//   list: isDesktop ledger
//   removals: agentById
//   pages: pageHash
"use strict";

/* ---------- transcripts: search and read archived sessions ---------- */

// #/search?q=...               the Search page: the newest sessions until there is a query
// #/search/<host>/<kind>/<id>?seq=N&sub=S&q=...   one session, at a match
// (#/transcripts and #/session/... are the old forms and redirect.)
// On the desktop it is a page beside the agent list, results and session side by
// side (stacked in a narrow pane); on the phone it covers the app.
// All text comes from agents and tools: snippets and output go in as text nodes,
// messages through renderMarkdown. Filters may be remembered in localStorage;
// queries and transcript text never are.
const RC_FILTERS_KEY = "comebye.recall.filters";
const RC_PAGE = 100;
const rc = {
  q: "", filters: {}, res: null, loading: false, facets: null, status: null, err: "",
  ctl: null, timer: null, more: false, route: null,
  sess: null, sessKey: "", msgs: [], before: false, after: false, sessErr: "", sessLoading: false,
  hits: [], hitAt: -1, open: new Set(), prod: new Map(),
  scope: {}, scopeKey: "", thread: null, threadErr: "",
};

function rcLoadFilters() {
  try { return JSON.parse(localStorage.getItem(RC_FILTERS_KEY)) || {}; } catch { return {}; }
}
function rcSaveFilters() {
  try { localStorage.setItem(RC_FILTERS_KEY, JSON.stringify(rc.filters)); } catch {}
}

function parseRecallRoute() {
  const h = location.hash;
  const [path, qs] = h.slice(1).split("?");
  const p = new URLSearchParams(qs || "");
  // #/transcripts and #/session/... are the old forms of these two: saved links and
  // notifications still carry them, and syncRecall rewrites them.
  // agent= and ledger= narrow the list to one agent's or one handoff's sessions.
  if (path === "/search" || path === "/transcripts") return { q: p.get("q") || "", agent: p.get("agent") || "", ledger: p.get("ledger") || "", legacy: path === "/transcripts" };
  // #/search/for?ledger=<handoff> or ?agent=<id> is a link from another screen: it goes to the
  // one session that work made, or to its thread when there are several.
  if (path === "/search/for") {
    const link = { agent: p.get("agent") || "", ledger: p.get("ledger") || "" };
    return link.agent || link.ledger ? { q: "", link } : null;
  }
  const tm = path.match(/^\/search\/thread\/(t-[0-9a-f]{8})$/);
  if (tm) return { q: p.get("q") || "", thread: tm[1] };
  const m = path.match(/^\/(search|session)\/([^/]+)\/([^/]+)\/([^/]+)$/);
  if (!m) return null;
  try {
    const seq = p.get("seq");
    return { q: p.get("q") || "", legacy: m[1] === "session", session: { host: decodeURIComponent(m[2]), kind: decodeURIComponent(m[3]), id: decodeURIComponent(m[4]) },
      seq: seq !== null && /^-?\d+$/.test(seq) ? Number(seq) : null, sub: p.get("sub") || "" };
  } catch { return null; }
}

function rcSearchHash(q, scope = rc.scope) {
  const parts = [];
  if (q) parts.push("q=" + encodeURIComponent(q));
  if (scope && scope.agent) parts.push("agent=" + encodeURIComponent(scope.agent));
  if (scope && scope.ledger) parts.push("ledger=" + encodeURIComponent(scope.ledger));
  return "#/search" + (parts.length ? "?" + parts.join("&") : "");
}
function rcThreadHash(id, q) { return "#/search/thread/" + encodeURIComponent(id) + (q ? "?q=" + encodeURIComponent(q) : ""); }
// rcWorkHash is the link to an agent's transcript. An agent id is reused for later work, so the
// agent's latest handoff is the better key when the ledger knows it.
function rcWorkHash(agentId) {
  const mine = (ledger.entries || []).filter((e) => e.agent_id === agentId).sort((a, b) => String(b.created_at).localeCompare(String(a.created_at)));
  return "#/search/for?" + (mine.length ? "ledger=" + encodeURIComponent(mine[0].id) : "agent=" + encodeURIComponent(agentId));
}
const rcDetail = (r) => !!(r && (r.session || r.thread || r.link));
function rcSessionHash(s, o = {}) {
  const p = new URLSearchParams();
  if (o.seq !== undefined && o.seq !== null) p.set("seq", o.seq);
  if (o.sub) p.set("sub", o.sub);
  if (o.q) p.set("q", o.q);
  const qs = p.toString();
  return `#/search/${encodeURIComponent(s.host)}/${encodeURIComponent(s.kind)}/${encodeURIComponent(s.id)}${qs ? "?" + qs : ""}`;
}

// syncRecall follows the hash: route() calls it.
function syncRecall() {
  let r = parseRecallRoute();
  if (r && r.legacy) {
    const h = r.session ? rcSessionHash(r.session, { seq: r.seq, sub: r.sub, q: r.q }) : rcSearchHash(r.q, {});
    history.replaceState(history.state, "", location.pathname + location.search + h);
    r = parseRecallRoute();
  }
  const el = $("recall");
  const was = !el.hidden;
  rc.route = r;
  el.hidden = !r;
  document.body.classList.toggle("has-recall", !!r);
  if (was !== !!r) renderNav();
  if (!r) {
    if (rc.ctl) rc.ctl.abort();
    rc.sess = null; rc.sessKey = ""; rc.msgs = []; rc.hits = [];
    return;
  }
  const detail = rcDetail(r);
  el.classList.toggle("in-session", detail);
  // The list keeps the narrowing of the last list route while a session or thread is read.
  if (!detail) rc.scope = { agent: r.agent || "", ledger: r.ledger || "" };
  else if (!was) rc.scope = {};
  const scopeKey = (rc.scope.agent || "") + "|" + (rc.scope.ledger || "");
  if (!was) {
    rc.filters = rcLoadFilters();
    rcLoadMeta();
  }
  if (!was || scopeKey !== rc.scopeKey) renderRecallFilters();
  const input = $("rc-q");
  if (document.activeElement !== input || !was) input.value = r.q;
  // Opened afresh with no query, the list of recent sessions may have moved on.
  if (r.q !== rc.q || !rc.res || (!was && !r.q) || scopeKey !== rc.scopeKey) {
    rc.q = r.q;
    rc.scopeKey = scopeKey;
    rcSearch();
  }
  if (r.session) rcOpenSession(r);
  else if (r.thread) rcOpenThread(r);
  else if (r.link) rcOpenLink(r);
  else { $("rc-session").replaceChildren(rcEmptySession()); rc.sessKey = ""; }
  if (!was && !detail && isDesktop()) input.focus();
}

function rcEmptySession() {
  const d = document.createElement("div");
  d.className = "rc-empty rc-pick";
  d.textContent = "Choose a result to read that session.";
  return d;
}

async function rcLoadMeta() {
  try {
    rc.status = await api("/api/recall/status");
  } catch (e) {
    rc.status = { state: "unavailable" };
  }
  renderRecallFresh();
  renderRecallResults();
  if (rc.status.state !== "ok" && rc.status.state !== "stale") return;
  try {
    rc.facets = await api("/api/recall/facets");
    renderRecallFilters();
  } catch {}
}

// rcLastSeen is when the index was last known current. Its content can be hours
// old with the timer still looking every few minutes.
function rcLastSeen(st) {
  const built = Date.parse(st.built_at || ""), checked = Date.parse(st.checked_at || "");
  return Number.isNaN(checked) || checked < built ? built : checked;
}

function renderRecallFresh() {
  const st = rc.status;
  const el = $("rc-fresh");
  if (!st) { el.textContent = ""; return; }
  const at = rcLastSeen(st);
  el.textContent = Number.isNaN(at) ? "" : `indexed ${fmtAgo(at)} ago`;
  el.classList.toggle("warn", st.state === "stale");
}

const RC_WHEN = { "": "Any time", "7": "Last 7 days", "30": "Last 30 days", "90": "Last 90 days" };
const RC_IN = { "": "Anywhere", said: "Said", commands: "Commands", output: "Output" };
const RC_SORT = { "": "Best match", new: "Newest" };

function rcSelect(key, label, options) {
  const s = document.createElement("select");
  s.className = "rc-chip" + (rc.filters[key] ? " on" : "");
  s.setAttribute("aria-label", label);
  s.dataset.key = key;
  for (const [value, text] of options) {
    const o = document.createElement("option");
    o.value = value; o.textContent = text;
    s.append(o);
  }
  // A remembered value the index no longer has.
  if (rc.filters[key] && !options.some(([v]) => v === rc.filters[key])) {
    const o = document.createElement("option");
    o.value = rc.filters[key]; o.textContent = rc.filters[key];
    s.append(o);
  }
  s.value = rc.filters[key] || "";
  return s;
}

function renderRecallFilters() {
  const f = rc.facets || { hosts: [], kinds: [], projects: [] };
  const opt = (all, list) => [["", all], ...list.map((x) => [x.value, `${x.value} (${x.n})`])];
  const scope = [];
  if (rc.scope.agent || rc.scope.ledger) {
    const b = document.createElement("button");
    b.type = "button"; b.className = "rc-chip on"; b.id = "rc-unscope";
    b.textContent = (rc.scope.ledger ? "This handoff only" : "This agent only") + " ×";
    b.title = "Show every session again";
    scope.push(b);
  }
  $("rc-filters").replaceChildren(
    ...scope,
    rcSelect("role", "Where the words are", Object.entries(RC_IN)),
    rcSelect("when", "When", Object.entries(RC_WHEN)),
    rcSelect("host", "Host", opt("Any host", f.hosts)),
    rcSelect("kind", "Agent", opt("Any agent", f.kinds)),
    rcSelect("project", "Project", opt("Any project", f.projects)),
    rcSelect("sort", "Order", Object.entries(RC_SORT)),
  );
  rcSyncFilters();
}

// rcWork says whether the list shows threads (Work) rather than messages.
const rcWork = () => !!rc.q && rc.filters.mode === "work";

// Where the words are, and best match, mean nothing until there are words, and a thread has neither.
function rcSyncFilters() {
  for (const s of $("rc-filters").querySelectorAll('[data-key="role"], [data-key="sort"]')) s.hidden = !rc.q || rcWork();
  const tabs = $("rc-tabs");
  tabs.hidden = !rc.q;
  for (const b of tabs.querySelectorAll("button")) b.setAttribute("aria-selected", String((b.dataset.mode === "work") === rcWork()));
}

function rcParams(skip) {
  const p = new URLSearchParams({ limit: "20" });
  if (rc.q) p.set("q", rc.q);
  if (rcWork()) p.set("mode", "work");
  const f = rc.filters;
  for (const k of rc.q ? (rcWork() ? ["host", "kind", "project"] : ["role", "host", "kind", "project", "sort"]) : ["host", "kind", "project"]) if (f[k]) p.set(k, f[k]);
  if (rc.scope.agent) p.set("agent", rc.scope.agent);
  if (rc.scope.ledger) p.set("ledger", rc.scope.ledger);
  if (f.when) p.set("since", new Date(Date.now() - Number(f.when) * 86400000).toISOString().slice(0, 10));
  if (skip) p.set("skip", String(skip));
  return p;
}

async function rcSearch(more = false) {
  if (rc.ctl) rc.ctl.abort();
  rcSyncFilters();
  const ctl = new AbortController();
  rc.ctl = ctl;
  rc.loading = !more; rc.more = more; rc.err = "";
  if (!more) renderRecallResults();
  try {
    const have = more ? (rc.res.threads || rc.res.hits).length : 0;
    const d = await api((rc.q ? "/api/recall/search?" : "/api/recall/recent?") + rcParams(have), { signal: ctl.signal });
    if (rc.ctl !== ctl) return;
    d.recent = !rc.q;
    if (more) {
      if (d.threads) rc.res.threads.push(...d.threads); else rc.res.hits.push(...d.hits);
      rc.res.total = d.total;
    } else rc.res = d;
  } catch (e) {
    if (e.aborted || rc.ctl !== ctl) return;
    rc.err = e.message || "the search failed";
    if (!more) rc.res = null;
  }
  rc.loading = false; rc.more = false;
  renderRecallResults();
}

// rcMarked turns text with \x02 and \x03 around matches into text nodes and <mark>s.
function rcMarked(text) {
  const out = document.createDocumentFragment();
  for (const [i, part] of String(text ?? "").split(/[\x02\x03]/).entries()) {
    if (!part) continue;
    if (i % 2) {
      const m = document.createElement("mark");
      m.textContent = part;
      out.append(m);
    } else out.append(document.createTextNode(part));
  }
  return out;
}

function rcTag(text, cls) {
  const t = document.createElement("span");
  t.className = "rc-tag " + cls;
  t.textContent = text;
  return t;
}

const RC_VERDICT = { landed: "t-green", open: "t-blue", reported: "t-blue", unlanded: "t-orange", abandoned: "t-muted", failed: "t-red" };

function rcDate(iso) {
  const t = Date.parse(iso || "");
  if (Number.isNaN(t)) return "";
  const d = new Date(t);
  const opts = { month: "short", day: "numeric" };
  if (d.getFullYear() !== new Date().getFullYear()) opts.year = "numeric";
  return d.toLocaleDateString(undefined, opts);
}

// rcWhen is a date with the time, for a list where the newest are hours apart.
function rcWhen(iso) {
  const t = Date.parse(iso || "");
  if (Number.isNaN(t)) return "";
  return `${rcDate(iso)}, ${new Date(t).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" })}`;
}

function rcMetaLine(s, when = rcDate) {
  return [s.host, s.kind, s.repo, s.branch, when(s.started || s.ended)].filter(Boolean).join(" · ");
}

function rcVerdictTag(v) {
  return v && v !== "unknown" && RC_VERDICT[v] ? rcTag(v, RC_VERDICT[v]) : null;
}

// What a session made, as the words a chip says.
const RC_PRODUCED = { commit: ["commit", "commits"], page: ["Page", "Pages"], pr: ["PR", "PRs"], issue: ["issue", "issues"], comment: ["comment", "comments"], release: ["release", "releases"], image: ["image", "images"] };
const RC_PRODUCED_ORDER = ["page", "pr", "issue", "commit", "release", "image", "comment"];

function rcProducedLabel(type, n) {
  const w = RC_PRODUCED[type];
  return w ? (n === undefined ? w[0] : `${n} ${w[n === 1 ? 0 : 1]}`) : String(type);
}

// rcProducedChips is the chip line of a result row: what the session made.
function rcProducedChips(counts) {
  const kinds = RC_PRODUCED_ORDER.filter((t) => counts && counts[t]);
  if (!kinds.length) return null;
  const d = document.createElement("div");
  d.className = "rc-foot rc-made";
  for (const t of kinds) d.append(rcTag(rcProducedLabel(t, counts[t]), "t-purple"));
  return d;
}

function rcCard(h) {
  const a = document.createElement("a");
  a.className = "rc-card";
  a.href = rcSessionHash(h, { seq: h.seq, sub: h.sub, q: rc.q });
  a.dataset.key = `${h.host}/${h.kind}/${h.id}`;
  const title = document.createElement("div");
  title.className = "rc-title";
  title.textContent = h.title || h.id;
  const meta = document.createElement("div");
  meta.className = "rc-meta";
  // A recent session was not matched by anything, so it has no match to place.
  const recent = h.matches === undefined;
  meta.textContent = rcMetaLine(h, recent ? rcWhen : rcDate);
  a.append(title, meta);
  if (h.snippet) {
    const sn = document.createElement("div");
    sn.className = "rc-snip";
    sn.append(rcMarked(h.snippet));
    a.append(sn);
  }
  const foot = document.createElement("div");
  foot.className = "rc-meta rc-foot";
  const where = { result: " in output", tool: " in commands" }[h.role] || "";
  foot.append(document.createTextNode(recent
    ? `${h.messages} ${h.messages === 1 ? "message" : "messages"}`
    : `${h.matches} ${h.matches === 1 ? "match" : "matches"}${where}`));
  const v = rcVerdictTag(h.verdict);
  if (v) foot.append(v);
  if (h.secrets) foot.append(rcTag("possible secret", "t-orange"));
  a.append(foot);
  const made = rcProducedChips(h.produced);
  if (made) a.append(made);
  return a;
}

// rcProducedCard is an artifact a query named, with the session and turn that made it.
function rcProducedCard(it) {
  const a = document.createElement("a");
  a.className = "rc-card rc-prod";
  a.href = rcSessionHash(it.session, { seq: it.seq, sub: it.sub });
  a.dataset.key = `${it.session.host}/${it.session.kind}/${it.session.id}`;
  const title = document.createElement("div");
  title.className = "rc-title";
  const ref = it.type === "commit" ? it.ref.slice(0, 12) : it.ref;
  title.append(rcTag(rcProducedLabel(it.type), "t-purple"), document.createTextNode(" " + ref));
  if (it.type === "commit" && it.rel && it.rel !== "made") title.append(document.createTextNode(` (${it.rel})`));
  a.append(title);
  if (it.title) {
    const t = document.createElement("div");
    t.className = "rc-snip";
    t.textContent = it.title;
    a.append(t);
  }
  const by = document.createElement("div");
  by.className = "rc-meta";
  by.textContent = `by ${it.session.title || it.session.id} · turn ${it.seq} · ${rcMetaLine(it.session)}`;
  a.append(by);
  const foot = document.createElement("div");
  foot.className = "rc-meta rc-foot";
  if (it.type === "commit" && it.verdict && it.verdict !== "unchecked") {
    const v = it.verdict === "landed" ? "landed" + (it.landed_as ? " as " + it.landed_as.slice(0, 8) : "") : it.verdict === "notinmain" ? "not on main" : it.verdict;
    foot.append(rcTag(v, it.verdict === "landed" ? "t-green" : it.verdict === "notinmain" ? "t-orange" : "t-muted"));
  }
  if (it.pr) foot.append(rcTag("PR " + it.pr, "t-blue"));
  const open = document.createElement("span");
  open.className = "rc-openat";
  open.textContent = `Open at turn ${it.seq} ▸`;
  foot.append(open);
  a.append(foot);
  return a;
}

function rcCommitCard(c) {
  const a = document.createElement("a");
  a.className = "rc-card";
  a.href = rcSessionHash(c);
  const title = document.createElement("div");
  title.className = "rc-title";
  title.textContent = c.title || c.id;
  const meta = document.createElement("div");
  meta.className = "rc-meta";
  meta.textContent = rcMetaLine(c);
  const sn = document.createElement("div");
  sn.className = "rc-snip";
  sn.textContent = `${c.rel} ${c.sha.slice(0, 12)}${c.subject ? " " + c.subject : ""}`;
  a.append(title, meta, sn);
  return a;
}

function rcNotice(text, code) {
  const d = document.createElement("div");
  d.className = "rc-empty";
  d.textContent = text;
  if (code) {
    const c = document.createElement("code");
    c.textContent = code;
    d.append(document.createTextNode(" "), c);
  }
  return d;
}

function renderRecallResults() {
  const list = $("rc-results");
  const st = rc.status;
  const kids = [];
  if (st && st.state === "stale") {
    const at = rcLastSeen(st);
    const d = rcNotice(`The index was last built ${Number.isNaN(at) ? "a while" : fmtAgo(at)} ago, so recent sessions are missing.`);
    d.classList.add("warn");
    kids.push(d);
  }
  if (st && st.state === "missing") kids.push(rcNotice("This host has no transcript index yet. Build it with", "comebye archive index"));
  else if (st && st.state === "outdated") kids.push(rcNotice("The index is from an older version. The next hourly build replaces it, or run", "comebye archive index"));
  else if (st && st.state === "unavailable") kids.push(rcNotice("The index could not be read. Is sqlite3 installed on this host?"));
  else if (rc.err) { const d = rcNotice(rc.err); d.classList.add("warn"); kids.push(d); }
  else if (rc.loading) kids.push(rcNotice(rc.q ? "Searching…" : "Loading…"));
  else if (rc.res) {
    const count = document.createElement("div");
    count.className = "rc-count";
    const sessions = rc.res.total === 1 ? "1 session" : `${rc.res.total} sessions`;
    count.textContent = rc.res.recent ? `${sessions}, newest first` : sessions;
    if (rc.res.recent) {
      const tip = document.createElement("div");
      tip.className = "rc-count";
      tip.textContent = `Search what agents said, ran and got back. Put a phrase in "quotes"; a commit's SHA also works.`;
      kids.push(tip);
    }
    kids.push(count);
    if (rc.res.threads) count.textContent = rc.res.total === 1 ? "1 piece of work" : `${rc.res.total} pieces of work`;
    const made = rc.res.produced || [];
    if (made.length) {
      const sec = document.createElement("div");
      sec.className = "rc-sec"; sec.id = "rc-produced";
      sec.textContent = "Produced";
      kids.push(sec);
      for (const it of made) kids.push(rcProducedCard(it));
      if (rc.res.hits.length) {
        const h2 = document.createElement("div");
        h2.className = "rc-sec";
        h2.textContent = "Sessions that mention it";
        kids.push(h2);
      }
    } else for (const c of rc.res.commits || []) kids.push(rcCommitCard(c));
    for (const t of rc.res.threads || []) kids.push(rcThreadCard(t));
    for (const h of rc.res.hits || []) kids.push(rcCard(h));
    if (!rc.res.total && !(rc.res.commits || []).length && !made.length) kids.push(rcNotice(rc.res.recent ? "No sessions match these filters." : rc.res.threads ? "No piece of work is about those words. Work looks for any of the topic words, in a brief, a report or the messages; Messages needs all of them." : "Nothing matches. Filters narrow this too, and only the start and end of long output is indexed."));
    if ((rc.res.threads || rc.res.hits).length < rc.res.total) {
      const b = document.createElement("button");
      b.type = "button"; b.className = "btn rc-more"; b.id = "rc-more";
      b.textContent = rc.more ? "Loading…" : "More";
      b.disabled = rc.more;
      kids.push(b);
    }
  }
  list.replaceChildren(...kids);
  rcMarkCurrent();
}

function rcMarkCurrent() {
  const r = rc.route;
  const key = r && r.session ? `${r.session.host}/${r.session.kind}/${r.session.id}` : r && r.thread ? "thread/" + r.thread : "";
  for (const c of document.querySelectorAll("#rc-results .rc-card")) c.classList.toggle("current", !!key && c.dataset.key === key);
}

// rcSpan says how long a piece of work took: "2 h 10 min".
function rcSpan(a, b) {
  const ms = Date.parse(b || "") - Date.parse(a || "");
  if (!(ms > 60000)) return "";
  const m = Math.round(ms / 60000);
  if (m < 60) return `${m} min`;
  if (m < 2880) return `${Math.floor(m / 60)} h${m % 60 ? ` ${m % 60} min` : ""}`;
  return `${Math.round(m / 1440)} days`;
}

// rcThreadCard is one piece of work in the Work tab.
function rcThreadCard(t) {
  const a = document.createElement("a");
  a.className = "rc-card rc-thread";
  a.href = rcThreadHash(t.id, rc.q);
  a.dataset.key = "thread/" + t.id;
  const title = document.createElement("div");
  title.className = "rc-title";
  title.textContent = t.title || t.id;
  const meta = document.createElement("div");
  meta.className = "rc-meta";
  meta.textContent = [t.hosts, t.branches, rcDate(t.started)].filter(Boolean).join(" · ");
  a.append(title, meta);
  const text = t.outcome || t.brief;
  if (text) {
    const sn = document.createElement("div");
    sn.className = "rc-snip";
    sn.textContent = text;
    a.append(sn);
  }
  const foot = document.createElement("div");
  foot.className = "rc-meta rc-foot";
  foot.append(document.createTextNode(`${t.sessions} ${t.sessions === 1 ? "session" : "sessions"}`));
  const v = rcVerdictTag(t.verdict);
  if (v) foot.append(v);
  a.append(foot);
  return a;
}

/* thread page and links */

// How an outcome's kind reads as a chip. Every outcome also says where it came from.
const RC_OUTCOME = {
  report: ["report", "t-blue"], "commit-landed": ["landed", "t-green"], "commit-notinmain": ["not on main", "t-orange"],
  "commit-unknown": ["commit", "t-muted"], "commit-unchecked": ["commit", "t-muted"], "pr-merged": ["PR merged", "t-green"],
  "pr-open": ["PR open", "t-blue"], "pr-closed": ["PR closed", "t-muted"], doc: ["Page", "t-purple"], deploy: ["deploy", "t-blue"],
  decision: ["decision", "t-blue"], abandoned: ["abandoned", "t-muted"], unmerged: ["unmerged", "t-orange"], handoff: ["handoff", "t-muted"],
};

async function rcOpenThread(r) {
  rcMarkCurrent();
  const key = "thread|" + r.thread;
  if (key === rc.sessKey) return;
  rc.sessKey = key;
  rc.sess = null; rc.msgs = []; rc.hits = []; rc.thread = null; rc.threadErr = "";
  $("rc-session").replaceChildren(rcNotice("Loading…"));
  try {
    const d = await api("/api/recall/threads/" + encodeURIComponent(r.thread));
    if (rc.sessKey !== key) return;
    rc.thread = d;
  } catch (e) {
    if (rc.sessKey !== key) return;
    rc.threadErr = e.code === "no_thread" ? "This piece of work isn't in the index. It was rebuilt since the link was made, or it hasn't been indexed yet." : (e.message || "the thread could not be read");
  }
  renderRecallThread();
}

function renderRecallThread() {
  const box = $("rc-session");
  const r = rc.route;
  if (!r || !r.thread) return;
  if (rc.threadErr) { box.replaceChildren(rcNotice(rc.threadErr)); return; }
  const t = rc.thread;
  if (!t) return;
  const body = document.createElement("div");
  body.className = "rc-sbody rc-threadpage";
  const title = document.createElement("h2");
  title.className = "rc-stitle"; title.textContent = t.title || t.id;
  const meta = document.createElement("div");
  meta.className = "rc-meta";
  meta.textContent = [t.hosts, t.branches, rcDate(t.started), rcSpan(t.started, t.ended)].filter(Boolean).join(" · ");
  const v = rcVerdictTag(t.verdict);
  if (v) { meta.append(" "); meta.append(v); }
  body.append(title, meta);
  const sec = (name) => {
    const h = document.createElement("div");
    h.className = "rc-sec"; h.textContent = name;
    body.append(h);
  };
  if (t.brief) {
    sec("Brief · from the handoff");
    const md = document.createElement("div");
    md.className = "md rc-brief";
    md.innerHTML = renderMarkdown(t.brief, "rcb" + t.id);
    body.append(md);
  }
  const outs = t.outcomes || [];
  if (outs.length) {
    sec("How it ended");
    const ul = document.createElement("ul");
    ul.className = "rc-outcomes";
    for (const o of outs) {
      const li = document.createElement("li");
      const [label, cls] = RC_OUTCOME[o.kind] || [o.kind, "t-muted"];
      const head = document.createElement("div");
      head.className = "rc-ohead";
      head.append(rcTag(label, cls));
      if (o.ref) {
        const c = document.createElement("code");
        c.textContent = /^[0-9a-f]{40}$/.test(o.ref) ? o.ref.slice(0, 12) : o.ref;
        head.append(" ", c);
      }
      li.append(head);
      if (o.kind === "report" && o.text) {
        const d = document.createElement("details");
        d.className = "rc-report";
        const sm = document.createElement("summary");
        sm.textContent = "Final report";
        const md = document.createElement("div");
        md.className = "md";
        md.innerHTML = renderMarkdown(o.text, "rco" + t.id);
        d.append(sm, md);
        li.append(d);
      } else if (o.text) {
        const x = document.createElement("div");
        x.className = "rc-otext"; x.textContent = o.text;
        li.append(x);
      }
      if (o.source) {
        const src = document.createElement("div");
        src.className = "rc-meta";
        src.textContent = "source: " + o.source;
        li.append(src);
      }
      ul.append(li);
    }
    body.append(ul);
  } else if (t.outcome) {
    sec("How it ended");
    const x = document.createElement("div");
    x.className = "rc-otext"; x.textContent = t.outcome;
    body.append(x);
  }
  const sessions = t.sessions || [];
  sec(sessions.length === 1 ? "Session" : `Sessions (${sessions.length})`);
  for (const s of sessions) {
    const a = document.createElement("a");
    a.className = "rc-card";
    a.href = rcSessionHash(s, { q: r.q });
    const st = document.createElement("div");
    st.className = "rc-title"; st.textContent = s.title || s.id;
    const sm = document.createElement("div");
    sm.className = "rc-meta"; sm.textContent = [s.host, s.kind, rcWhen(s.started)].filter(Boolean).join(" · ");
    a.append(st, sm);
    body.append(a);
  }
  box.replaceChildren(body);
  box.scrollTop = 0;
}

// rcOpenLink follows a link from another screen: to the session that work made, to its thread when
// several did, and otherwise says it is not there yet. The link's own history entry is replaced.
async function rcOpenLink(r) {
  const key = "for|" + r.link.agent + "|" + r.link.ledger;
  if (key === rc.sessKey) return;
  rc.sessKey = key;
  rc.sess = null; rc.msgs = []; rc.hits = [];
  const box = $("rc-session");
  box.replaceChildren(rcNotice("Finding the transcript…"));
  let d;
  try {
    d = await api("/api/recall/sessions?" + (r.link.ledger ? "ledger=" + encodeURIComponent(r.link.ledger) : "agent=" + encodeURIComponent(r.link.agent)));
  } catch (e) {
    if (rc.sessKey !== key) return;
    box.replaceChildren(rcNotice(e.code === "no_index" ? "This host has no transcript index yet." : (e.message || "the transcript could not be looked up")));
    return;
  }
  if (rc.sessKey !== key) return;
  const list = d.sessions || [];
  let h = "";
  if (list.length === 1) h = rcSessionHash(list[0]);
  else if (list.length > 1 && d.thread_id) h = rcThreadHash(d.thread_id);
  else if (list.length > 1) h = rcSearchHash("", r.link);
  if (h) {
    history.replaceState(history.state, "", location.pathname + location.search + h);
    syncRecall();
    return;
  }
  const entry = r.link.ledger ? (ledger.entries || []).find((e) => e.id === r.link.ledger) : null;
  const live = agentById(r.link.agent || (entry && entry.agent_id) || "");
  const kids = [rcNotice("This work isn't in the transcript index yet. A session is indexed after it has been archived, which happens about every hour.")];
  if (live) {
    const open = document.createElement("button");
    open.type = "button"; open.className = "btn rc-openagent"; open.id = "rc-open";
    open.dataset.hash = agentHash(live);
    open.textContent = "Open the live agent";
    kids.push(open);
  }
  box.replaceChildren(...kids);
}

/* session view */

function rcSessionURL(r) {
  const s = r.session;
  return `/api/recall/sessions/${encodeURIComponent(s.host)}/${encodeURIComponent(s.kind)}/${encodeURIComponent(s.id)}`;
}

async function rcFetchPage(r, opts) {
  const p = new URLSearchParams({ limit: String(RC_PAGE) });
  if (r.sub) p.set("sub", r.sub);
  if (r.q) p.set("q", r.q);
  for (const [k, v] of Object.entries(opts)) p.set(k, v);
  return api(rcSessionURL(r) + "?" + p);
}

async function rcOpenSession(r) {
  rcMarkCurrent();
  const key = `${r.session.host}/${r.session.kind}/${r.session.id}|${r.sub}|${r.q}`;
  if (key === rc.sessKey) {
    if (r.seq !== null) rcShowSeq(r.seq);
    return;
  }
  rc.sessKey = key;
  rc.sess = null; rc.msgs = []; rc.hits = []; rc.hitAt = -1; rc.sessErr = ""; rc.open = new Set(); rc.prod = new Map();
  rc.sessLoading = true;
  renderRecallSession();
  try {
    const d = await rcFetchPage(r, r.seq !== null ? { seq: r.seq, dir: "around" } : {});
    if (rc.sessKey !== key) return;
    rc.sess = d; rc.msgs = d.messages; rc.before = d.before; rc.after = d.after;
  } catch (e) {
    if (rc.sessKey !== key) return;
    rc.sessErr = e.code === "no_session" ? "This session isn't in the index. It was deleted, or it hasn't been indexed yet." : (e.message || "the session could not be read");
  }
  rc.sessLoading = false;
  renderRecallSession();
  if (!rc.sessErr) rcLoadProduced(r, key);
  if (r.q && !rc.sessErr) {
    try {
      const d = await api(rcSessionURL(r) + "/hits?q=" + encodeURIComponent(r.q));
      if (rc.sessKey !== key) return;
      rc.hits = d.hits.filter((h) => h.sub === r.sub).map((h) => h.seq);
      rc.otherHits = d.hits.length - rc.hits.length;
      rc.hitAt = r.seq !== null ? rc.hits.indexOf(r.seq) : -1;
    } catch {}
    renderRecallFind();
  }
  if (r.seq !== null) rcShowSeq(r.seq);
}

// rcLoadProduced fetches what the session made and marks the turns that made it. The
// transcript reads fine without it: a failure leaves the turns as they were.
async function rcLoadProduced(r, key) {
  try {
    const d = await api(rcSessionURL(r) + "/produced");
    if (rc.sessKey !== key) return;
    const by = new Map();
    for (const it of d.produced || []) {
      if ((it.sub || "") !== r.sub || (it.type === "commit" && it.rel === "seen")) continue;
      if (!by.has(it.seq)) by.set(it.seq, []);
      by.get(it.seq).push(it);
    }
    rc.prod = by;
    renderRecallMessages();
    if (r.seq !== null && rc.current === r.seq) {
      const el = document.querySelector(`#rc-session [data-seq="${r.seq}"]`);
      if (el) el.scrollIntoView({ block: "center" });
    }
  } catch {}
}

function rcMerge(list, older) {
  return older ? [...list, ...rc.msgs] : [...rc.msgs, ...list];
}

async function rcLoadSide(older) {
  const r = rc.route;
  if (!r || !r.session || !rc.msgs.length) return;
  const key = rc.sessKey;
  const edge = older ? rc.msgs[0].seq : rc.msgs[rc.msgs.length - 1].seq;
  const box = $("rc-session");
  const before = box.scrollHeight - box.scrollTop;
  try {
    const d = await rcFetchPage(r, { seq: edge, dir: older ? "before" : "after" });
    if (rc.sessKey !== key) return;
    rc.msgs = rcMerge(d.messages, older);
    if (older) rc.before = d.before; else rc.after = d.after;
  } catch (e) { toast(e.message || "could not load more", true); return; }
  renderRecallMessages();
  if (older) box.scrollTop = box.scrollHeight - before;
}

// rcShowSeq scrolls to a message, loading the page around it if needed, and
// opens the tool card that holds it.
async function rcShowSeq(seq) {
  const r = rc.route;
  if (!r || !r.session) return;
  const want = (rc.showing = (rc.showing || 0) + 1); // only the latest tap wins
  if (!rc.msgs.some((m) => m.seq === seq)) {
    const key = rc.sessKey;
    try {
      const d = await rcFetchPage(r, { seq, dir: "around" });
      if (rc.sessKey !== key || rc.showing !== want) return;
      rc.msgs = d.messages; rc.before = d.before; rc.after = d.after;
    } catch (e) { toast(e.message || "could not load that message", true); return; }
  }
  rc.current = seq;
  const m = rc.msgs.find((x) => x.seq === seq);
  if (m && m.role === "result" && m.tool_id) rc.open.add(m.tool_id);
  if (m && m.role === "tool") rc.open.add(m.tool_id || "seq" + m.seq);
  if (m && m.role === "result" && !m.tool_id) rc.open.add("seq" + m.seq);
  renderRecallMessages();
  const el = document.querySelector(`#rc-session [data-seq="${seq}"]`);
  if (el) el.scrollIntoView({ block: "center" });
}

function renderRecallFind() {
  const bar = $("rc-find");
  const r = rc.route;
  if (!bar || !r || !r.q) return;
  const count = bar.querySelector(".rc-find-n");
  const n = rc.hits.length;
  let text = n ? `${rc.hitAt >= 0 ? rc.hitAt + 1 : "–"} of ${n}${n >= 500 ? "+" : ""}` : "no matches here";
  if (rc.otherHits) text += ` · ${rc.otherHits} elsewhere`;
  count.textContent = text;
  for (const b of bar.querySelectorAll("button")) b.disabled = !n;
}

function rcStep(d) {
  const n = rc.hits.length;
  if (!n) return;
  // From no current match, down goes to the first and up to the last.
  rc.hitAt = rc.hitAt < 0 ? (d > 0 ? 0 : n - 1) : (rc.hitAt + d + n) % n;
  renderRecallFind();
  rcShowSeq(rc.hits[rc.hitAt]);
}

// rcLiveAgent is the running agent that holds this session, if there is one.
function rcLiveAgent(s) {
  return state.agents.find((a) => {
    // The app's agent records carry the session's id as `session` (never agent_session, which the hub does not serve).
    return a.session && String(a.session) === s.id && (a.host || state.localHost) === s.host;
  });
}

function renderRecallSession() {
  const box = $("rc-session");
  const r = rc.route;
  if (!r || !r.session) return;
  if (rc.sessErr) { box.replaceChildren(rcNotice(rc.sessErr)); return; }
  if (!rc.sess) { box.replaceChildren(rcNotice(rc.sessLoading ? "Loading…" : "")); return; }
  const s = rc.sess.session;
  const kids = [];
  if (r.q) {
    const bar = document.createElement("div");
    bar.id = "rc-find"; bar.className = "rc-find";
    const term = document.createElement("span");
    term.className = "rc-find-q"; term.textContent = r.q;
    const n = document.createElement("span");
    n.className = "rc-find-n"; n.setAttribute("aria-live", "polite");
    const up = document.createElement("button");
    up.type = "button"; up.className = "rc-step"; up.id = "rc-prev"; up.textContent = "↑"; up.setAttribute("aria-label", "Previous match");
    const down = document.createElement("button");
    down.type = "button"; down.className = "rc-step"; down.id = "rc-next"; down.textContent = "↓"; down.setAttribute("aria-label", "Next match");
    bar.append(term, n, up, down);
    kids.push(bar);
  }
  const body = document.createElement("div");
  body.className = "rc-sbody";
  const title = document.createElement("h2");
  title.className = "rc-stitle"; title.textContent = s.title || s.id;
  const meta = document.createElement("div");
  meta.className = "rc-meta";
  meta.textContent = `${rcMetaLine(s)} · ${s.messages} messages`;
  const v = rcVerdictTag(s.verdict);
  if (v) { meta.append(" "); meta.append(v); }
  body.append(title, meta);
  const live = rcLiveAgent(s);
  if (live) {
    const open = document.createElement("button");
    open.type = "button"; open.className = "btn rc-openagent"; open.id = "rc-open";
    open.dataset.hash = agentHash(live);
    open.textContent = "Open agent";
    body.append(open);
  }
  if (rc.sess.subs.length || s.thread_id) {
    const subs = document.createElement("nav");
    subs.className = "rc-subs"; subs.setAttribute("aria-label", rc.sess.subs.length ? "Subagents and thread" : "Thread");
    const link = (label, sub) => {
      const a = document.createElement("a");
      a.href = rcSessionHash(s, { sub, q: r.q });
      a.textContent = label;
      a.className = "rc-chip" + (sub === r.sub ? " on" : "");
      return a;
    };
    if (s.thread_id) {
      const t = document.createElement("a");
      t.href = rcThreadHash(s.thread_id, r.q);
      t.className = "rc-chip"; t.id = "rc-thread-link";
      t.textContent = "The whole piece of work ▸";
      subs.append(t);
    }
    if (rc.sess.subs.length) subs.append(link("Main thread", ""));
    for (const x of rc.sess.subs) subs.append(link(`Subagent ${x.id.slice(0, 8)} (${x.messages})`, x.id));
    body.append(subs);
  }
  if (s.secrets) {
    const w = document.createElement("div");
    w.className = "rc-secret";
    w.textContent = `${s.secrets === 1 ? "A possible secret was" : s.secrets + " possible secrets were"} masked in this session. Masking can miss things, so treat what's here as sensitive.`;
    body.append(w);
  }
  const clipped = document.createElement("div");
  clipped.className = "rc-meta rc-clipnote";
  clipped.textContent = "This view shows the indexed text: long messages and tool output are clipped. The archive holds them in full.";
  body.append(clipped);
  const list = document.createElement("div");
  list.id = "rc-msgs"; list.className = "rc-msgs";
  body.append(list);
  kids.push(body);
  box.replaceChildren(...kids);
  box.scrollTop = 0;
  renderRecallMessages();
  renderRecallFind();
}

// rcHighlightText wraps the matched words in a rendered, sanitized message: it
// only touches text nodes, so no markup comes from the transcript's text.
function rcHighlightText(root, terms) {
  if (!terms.size) return;
  const list = [...terms].slice(0, 20).map((t) => t.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  const re = new RegExp(list.join("|"), "gi");
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const nodes = [];
  while (walker.nextNode()) nodes.push(walker.currentNode);
  for (const n of nodes) {
    const t = n.nodeValue;
    re.lastIndex = 0;
    if (!re.test(t)) continue;
    re.lastIndex = 0;
    const f = document.createDocumentFragment();
    let at = 0, m;
    while ((m = re.exec(t))) {
      if (!m[0]) break;
      f.append(document.createTextNode(t.slice(at, m.index)));
      const mk = document.createElement("mark");
      mk.textContent = m[0];
      f.append(mk);
      at = m.index + m[0].length;
    }
    f.append(document.createTextNode(t.slice(at)));
    n.replaceWith(f);
  }
}

function rcTerms(text) {
  const out = new Set();
  String(text).split(/[\x02\x03]/).forEach((p, i) => { if (i % 2 && p) out.add(p.toLowerCase()); });
  return out;
}

function rcPlain(text) { return String(text ?? "").replace(/[\x02\x03]/g, ""); }

function rcClipNote(m, kept) {
  if (!m.full_len) return null;
  const d = document.createElement("div");
  d.className = "rc-note";
  d.textContent = `Clipped: ${kept} of ${m.full_len.toLocaleString("en-US")} bytes kept.`;
  return d;
}

function rcSecretNote(m) {
  if (!m.secret) return null;
  const d = document.createElement("div");
  d.className = "rc-secret";
  d.textContent = "A possible secret was masked here.";
  return d;
}

function rcMessage(m) {
  const d = document.createElement("div");
  d.dataset.seq = m.seq;
  if (m.role === "handoff") {
    d.className = "rc-handoff";
    const det = document.createElement("details");
    det.open = m.seq === rc.current;
    const sum = document.createElement("summary");
    sum.textContent = "Handoff brief · from the ledger";
    const body = document.createElement("div");
    body.className = "md";
    body.innerHTML = renderMarkdown(rcPlain(m.text));
    rcHighlightText(body, rcTerms(m.text));
    det.append(sum, body);
    d.append(det);
  } else {
    d.className = "rc-msg " + (m.role === "user" ? "rc-user" : "rc-asst");
    const body = document.createElement("div");
    body.className = "md";
    body.innerHTML = renderMarkdown(rcPlain(m.text));
    rcHighlightText(body, rcTerms(m.text));
    d.append(body);
    const n = rcClipNote(m, "the first 4,000");
    if (n) d.append(n);
  }
  const s = rcSecretNote(m);
  if (s) d.append(s);
  if (m.seq === rc.current) d.classList.add("cur");
  return d;
}

// rcToolCard shows a tool call on one line; opening it shows the output as text.
function rcToolCard(call, result) {
  const id = (call && call.tool_id) || (result && result.tool_id) || "seq" + (call || result).seq;
  const det = document.createElement("details");
  det.className = "rc-tool";
  det.open = rc.open.has(id);
  det.dataset.tool = id;
  const sum = document.createElement("summary");
  const text = rcPlain(call ? call.text : "");
  const sp = text.indexOf(" ");
  const nm = document.createElement("span");
  nm.className = "rc-tname";
  nm.textContent = call ? (sp < 0 ? text : text.slice(0, sp)) : "Output";
  const ar = document.createElement("span");
  ar.className = "rc-targs";
  ar.textContent = call && sp >= 0 ? text.slice(sp + 1) : "";
  const st = document.createElement("span");
  st.className = "rc-tstate " + (result ? (result.is_err ? "t-red" : "t-green") : "t-muted");
  st.textContent = result ? (result.is_err ? "error" : "ok") : "";
  sum.append(nm, ar, st);
  det.append(sum);
  if (call) {
    const args = document.createElement("pre");
    args.className = "rc-args";
    args.dataset.seq = call.seq;
    const rawSp = call.text.indexOf(" ");
    args.append(rcMarked(rawSp < 0 ? call.text : call.text.slice(rawSp + 1)));
    det.append(args);
    if (call.seq === rc.current) { args.classList.add("cur"); }
    const s = rcSecretNote(call);
    if (s) det.append(s);
  }
  if (result) {
    const out = document.createElement("pre");
    out.className = "rc-out";
    out.dataset.seq = result.seq;
    out.append(rcMarked(result.text));
    if (result.seq === rc.current) out.classList.add("cur");
    det.append(out);
    const n = rcClipNote(result, "the first and last 1,500");
    if (n) det.append(n);
    const s = rcSecretNote(result);
    if (s) det.append(s);
  }
  det.addEventListener("toggle", () => { if (det.open) rc.open.add(id); else rc.open.delete(id); });
  const made = [call, result].filter(Boolean).flatMap((m) => rc.prod.get(m.seq) || []);
  if (!made.length) return det;
  const wrap = document.createElement("div");
  wrap.append(det);
  const line = document.createElement("div");
  line.className = "rc-made rc-madeline";
  for (const it of made) line.append(rcMadeChip(it));
  wrap.append(line);
  return wrap;
}

// rcMadeChip is what a turn made: a Page opens in Pages, a PR or issue on GitHub (by the
// URL its own output gave); a commit says where it landed.
function rcMadeChip(it) {
  let el;
  if (it.type === "page") {
    el = document.createElement("a");
    el.href = pageHash(it.ref);
  } else if (it.url && /^https:\/\/github\.com\//.test(it.url)) {
    el = document.createElement("a");
    el.href = it.url; el.target = "_blank"; el.rel = "noopener noreferrer";
  } else el = document.createElement("span");
  el.className = "rc-pchip";
  let t = `${rcProducedLabel(it.type)} ${it.type === "commit" ? it.ref.slice(0, 8) : it.ref}`;
  if (it.type === "page" && it.detail) t += ` · ${it.detail}`;
  if (it.type === "commit" && it.verdict && it.verdict !== "unchecked") t += it.verdict === "landed" ? ` · landed${it.landed_as ? " as " + it.landed_as.slice(0, 8) : ""}` : it.verdict === "notinmain" ? " · not on main" : ` · ${it.verdict}`;
  if (it.type === "commit" && it.pr) t += ` · ${it.pr}`;
  el.textContent = t;
  return el;
}

function renderRecallMessages() {
  const list = $("rc-msgs");
  if (!list) return;
  const results = new Map();
  for (const m of rc.msgs) if (m.role === "result" && m.tool_id) results.set(m.tool_id, m);
  const calls = new Set();
  for (const m of rc.msgs) if (m.role === "tool" && m.tool_id) calls.add(m.tool_id);
  const kids = [];
  if (rc.before) {
    const b = document.createElement("button");
    b.type = "button"; b.className = "btn rc-more"; b.id = "rc-earlier"; b.textContent = "Earlier messages";
    kids.push(b);
  }
  for (const m of rc.msgs) {
    if (m.role === "tool") kids.push(rcToolCard(m, m.tool_id ? results.get(m.tool_id) : null));
    else if (m.role === "result") {
      if (!m.tool_id || !calls.has(m.tool_id)) kids.push(rcToolCard(null, m)); // its call is on another page
    } else kids.push(rcMessage(m));
  }
  if (rc.after) {
    const b = document.createElement("button");
    b.type = "button"; b.className = "btn rc-more"; b.id = "rc-later"; b.textContent = "Later messages";
    kids.push(b);
  }
  list.replaceChildren(...kids);
}

// openRecall opens the Transcripts screen, at the last search if there was one.
function openRecall() { location.hash = rcSearchHash(rc.q, {}); }

function closeRecall() {
  vtLeave(location.pathname + location.search);
}

function rcBack() {
  const r = rc.route;
  if (rcDetail(r) && !isDesktop()) location.hash = rcSearchHash(r.q);
  else closeRecall();
}

function initRecall() {
  $("btn-recall").addEventListener("click", openRecall);
  $("rc-back").addEventListener("click", rcBack);
  $("rc-q").addEventListener("input", (ev) => {
    clearTimeout(rc.timer);
    const v = ev.target.value;
    rc.timer = setTimeout(() => {
      const r = rc.route;
      if (!r || v.trim() === rc.q) return;
      if (v.length > 500) return;
      rc.q = v.trim();
      // Replaces the entry, so back leaves the search rather than stepping through each word.
      if (!rcDetail(r)) history.replaceState(null, "", location.pathname + location.search + rcSearchHash(rc.q));
      rcSearch();
    }, 300);
  });
  $("rc-form").addEventListener("submit", (ev) => {
    ev.preventDefault();
    clearTimeout(rc.timer);
    const v = $("rc-q").value.trim();
    if (rcDetail(rc.route) && !isDesktop()) { location.hash = rcSearchHash(v); return; }
    if (v !== rc.q) { rc.q = v; history.replaceState(null, "", location.pathname + location.search + rcSearchHash(rc.q)); rcSearch(); }
    $("rc-q").blur();
  });
  $("rc-filters").addEventListener("click", (ev) => {
    if (ev.target.closest("#rc-unscope")) location.hash = rcSearchHash(rc.q, {});
  });
  $("rc-tabs").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-mode]");
    if (!b || (b.dataset.mode === "work") === rcWork()) return;
    if (b.dataset.mode === "work") rc.filters.mode = "work"; else delete rc.filters.mode;
    rcSaveFilters();
    rcSearch();
  });
  $("rc-filters").addEventListener("change", (ev) => {
    const k = ev.target.dataset.key;
    if (!k) return;
    if (ev.target.value) rc.filters[k] = ev.target.value; else delete rc.filters[k];
    ev.target.classList.toggle("on", !!ev.target.value);
    rcSaveFilters();
    rcSearch();
  });
  $("rc-results").addEventListener("click", (ev) => {
    if (ev.target.closest("#rc-more") && !rc.more) { rc.more = true; renderRecallResults(); rcSearch(true); }
  });
  $("rc-session").addEventListener("click", (ev) => {
    if (ev.target.closest("#rc-earlier")) rcLoadSide(true);
    else if (ev.target.closest("#rc-later")) rcLoadSide(false);
    else if (ev.target.closest("#rc-prev")) rcStep(-1);
    else if (ev.target.closest("#rc-next")) rcStep(1);
  });
  // Esc clears the query; with nothing to clear it does nothing (Back is the way out).
  $("recall").addEventListener("keydown", (ev) => {
    if (ev.key !== "Escape" || ev.defaultPrevented) return;
    const q = $("rc-q");
    ev.preventDefault();
    if (ev.target !== q || !q.value) return;
    ev.stopPropagation();
    clearTimeout(rc.timer);
    q.value = "";
    rc.q = "";
    if (rc.route && !rcDetail(rc.route)) history.replaceState(null, "", location.pathname + location.search + rcSearchHash(""));
    rcSearch();
  });
  $("rc-session").addEventListener("click", (ev) => {
    const b = ev.target.closest("#rc-open");
    if (b) location.hash = b.dataset.hash;
  });
}
