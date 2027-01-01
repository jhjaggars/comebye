// Comebye, To do: the items, review cards and the split review, decision sets, plans, approvals, push cards and GPG
// unlock. One of the app's plain scripts, loaded in web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ Overlay PAGE_ID_PAT TODO_ID_PAT TODO_ID_RE afterInflight agentHash agentId agentsSrc api cacheCut cacheItem
//         copyBtnHtml copyText esc escAttr floatMq fmtAgo frozenAt hubBlocked ledgerSrc lsGet lsSet newerReplyHtml
//         patchHTML pollMs renderInline renderMarkdown renderNav reportAgeHtml route setView srcDown srcFail srcOk
//         srcQuietHtml srcStale srcWaitHtml state syncScreens toast toastAction todoDeepClean todoDeepResolve todosSrc
//         vtLeave whyBlocked
//   list: BOARD_STATUS bgRunning emptyHtml isDesktop landLabel ledger progressNote quietMs quietTitle syncRail
//   chat: closeDetail openChatPick openDetail renderPlanStrip
//   requests: reqHtml reqTodos
//   removals: agentById
//   pages: pageFrameHtml pageFrameWire pageHash pagesLoad pagesSrc pgc pgcItems pgcKey pgcOpen pgcRender pgs
//          pgsMarkOpened pgsPlanSync pgsScheme
//   transcripts: rcSearchHash rcWorkHash
//   status: anotherLayerOpen hubChk renderStatus showHubChk
//   releases: relPingHtml rls
//   settings: SX_NO_PRF sx sxAssert sxB64 sxCall sxLoad sxSupported sxWebAuthnMsg
//   launch: pagesChat pgsChatGate pgsChatOff
"use strict";
// renderPlans shows the plans (several workers, one change) that are open
// or settled within the last day, one short card each: how far it is, what it
// waits on, who works and what needs the user (planOverview). The slices show
// when it is opened. The hub pushes when a plan settles; this is for looking.
const PLAN_SHOWN_MS = 24 * 3600 * 1000;
const planOpen = new Set(); // plans whose card is expanded (the page's own state)

// Dismissed plans are kept per browser (localStorage, by plan id): the hub
// has no per-user state, and a dismissal is a view preference.
const PLAN_DISMISSED_KEY = "comebye.plans.dismissed";
const planDismissed = new Set((() => {
  try { const a = JSON.parse(localStorage.getItem(PLAN_DISMISSED_KEY)); return Array.isArray(a) ? a.filter((x) => typeof x === "string") : []; } catch { return []; }
})());
function savePlanDismissed() {
  // Forget ids the ledger no longer has, so the list cannot grow for ever.
  const known = new Set((ledger.plans || []).map((p) => p && p.id));
  if (ledger.on === true && known.size) for (const id of [...planDismissed]) if (!known.has(id)) planDismissed.delete(id);
  try { localStorage.setItem(PLAN_DISMISSED_KEY, JSON.stringify([...planDismissed])); } catch {}
}

// planGone: a settled plan with every member landed or removed has nothing
// left to look at. A partial plan ("needs a look") is never hidden by itself.
function planAllGone(p) {
  return p.state === "done" && p.members.length > 0 && p.members.every((m) => m.status === "landed" || m.status === "removed" || m.outcome === "moved");
}

// A moved member (its slice was cancelled here and run again in another plan) leads to that plan, not to its own
// transcript: planMovedLabel is "moved → <that plan>", and planMovedThere says how the slice stands there.
function planMovedLabel(m) { return "moved → " + (m.moved_to.plan_title || m.moved_to.plan); }
function planMovedThere(m) {
  const o = m.moved_to.outcome;
  return o === "ok" ? "finished there" : o === "failed" ? "failed there too" : "still at work there";
}

// planMemberTarget says where a member leads: its agent while that is still
// running, else the archived session in Search (the worker was removed).
function planMemberTarget(m) {
  const a = m.agent_id ? agentById(m.agent_id) : null;
  if (a) return { hash: agentHash(a), live: a, tip: `Open ${m.repo_name || "?"}/${m.branch}` };
  return { hash: m.id ? "#/search/for?ledger=" + encodeURIComponent(m.id) : rcSearchHash(m.branch || m.repo_name || "", {}), live: null, tip: "This agent is gone: open its archived transcript" };
}

// planReplacedRows: the failed handoffs marked as replaced (`comebye plan replaced`), as rows under the members: what
// replaced each. They are not members: no count holds them. A row opens the replaced handoff's transcript.
function planReplacedRows(p) {
  return (p.replaced || []).map((m) => {
    const by = (m.by_branch || m.by) + (m.by_host && m.by_host !== m.host ? " on " + m.by_host : "");
    return `<li class="pm-rp" data-key="pmr:${escAttr(m.id)}"><a class="pm gone" href="#/search/for?ledger=${encodeURIComponent(m.id)}" title="This handoff failed and was replaced: open its transcript"><span class="pm-name">${esc(m.repo_name || "?")}/${esc(m.branch)}</span><span class="pm-replaced">replaced</span></a><div class="pm-detail">Replaced by ${esc(by)} (${esc(m.by)})</div></li>`;
  }).join("");
}

function planMemberHtml(m, p, open) {
  if (m.outcome === "moved" && m.moved_to) {
    const mv = m.moved_to, bad = mv.outcome === "failed";
    const tip = `${planMovedLabel(m)}: ${planMovedThere(m)}. Open that plan`;
    const detail = open ? `<div class="pm-detail">${esc(m.host || "")}${m.host ? " · " : ""}cancelled here, run again${mv.host ? " on " + esc(mv.host) : ""}: ${esc(planMovedThere(m))}</div>` : "";
    return `<li><a class="pm pm-mv" href="#/plan/${escAttr(encodeURIComponent(mv.plan))}" title="${escAttr(tip)}"><span class="pm-name">${esc(m.repo_name || "?")}/${esc(m.branch)}</span><span class="pm-moved${bad ? " bad" : ""}">${esc(planMovedLabel(m))}</span></a>${detail}</li>`;
  }
  const t = planMemberTarget(m);
  // The outcome is what the member reported; the live status is what it does now.
  let live = "";
  if (m.followup === "landing") live = `<span class="pm-live landing">landing</span>`;
  else if (t.live && t.live.agent_status === "working" && m.outcome !== "pending") live = `<span class="pm-live working">working</span>`;
  const e = open ? ledger.entries.find((x) => x.id === m.id) : null;
  const when = e && Date.parse(e.created_at) ? ` · ${m.status === "waiting" ? "queued" : "started"} ${fmtAgo(Date.parse(e.created_at))} ago` : "";
  const hold = open ? planHold(m) : null;
  const trans = m.id && t.live ? ` · <a class="pm-tr" href="#/search/for?ledger=${encodeURIComponent(m.id)}">Transcript</a>` : "";
  const detail = open ? `<div class="pm-detail">${esc(m.host || "")}${m.host ? " · " : ""}${m.status === "waiting" ? "" : esc(m.status)}${esc(m.status === "waiting" ? when.replace(/^ · /, "") : when)}${hold ? `<div class="pm-hold">${esc(holdRow(hold, planAfter(m)))}</div>` : ""}${trans}${e && e.final_report ? `<details class="pm-rep"><summary>Report${reportAgeHtml(e)}</summary>${copyBtnHtml("rep:" + e.id, e.final_report, "Copy report", "Copy report as Markdown", "cpb-rep")}<div class="md">${renderMarkdown(e.final_report, "pm" + e.id)}</div>${newerReplyHtml(e, "pm" + e.id)}</details>` : ""}</div>` : "";
  return `<li data-key="pm:${escAttr(m.id || "")}"><a class="pm${t.live ? "" : " gone"}" href="${esc(t.hash)}" title="${esc(t.tip)}"><span class="pm-name">${esc(m.repo_name || "?")}/${esc(m.branch)}</span><span class="pm-${esc(m.outcome)}">${esc(m.outcome === "pending" ? (m.status === "waiting" ? (hold ? (hold.over ? "queued" : "held") : "queued") : m.status) : m.outcome)}</span>${live}</a>${detail}</li>`;
}

// What the plan card says at a glance (planOverview): how far the plan is, what it waits on, who works, what needs the
// user. The whole plan is one tap away (#/plan/<id>: its Page, its decisions, every slice).
const planShort = (m) => String((m && m.branch) || (m && m.id) || "?").replace(/^.*\//, "");
const planNames = (xs) => { const n = xs.map(planShort); return n.length > 3 ? n.slice(0, 2).join(", ") + " and " + (n.length - 2) + " more" : n.length > 1 ? n.slice(0, -1).join(", ") + " and " + n[n.length - 1] : n[0] || ""; };
const planNote = (e) => (e && e.progress && e.progress.text ? e.progress.text.replace(/\s+/g, " ").trim() : "");
const planSlices = (n, one, many) => n + (n === 1 ? " slice " + one : " slices " + many);

// planHold: a queued slice's hold, or null: {reason, until (ms, or NaN), over, blocked}. Its time passing is judged here,
// so it shows without an answer from the hub; blocked is the hub saying that something else still keeps it waiting. holdOver: "shadow period over", the reason without its article.
function planHold(m) {
  const e = m && planEntry(m.id), h = m && m.status === "waiting" ? m.hold || (e && e.hold) : null;
  if (!h || !h.reason) return null;
  const until = Date.parse(h.until || "");
  return { reason: h.reason, until, over: !!h.over || until <= Date.now(), blocked: !!h.over && h.ready === false };
}
const holdOver = (h) => h.reason.replace(/^(the|an?)\s+/i, "") + " over";
// holdUntil: ", until Dec 24" (the time when it is today, the year when it is another); full adds the time of day.
function holdUntil(h, full) {
  if (Number.isNaN(h.until)) return "";
  const d = new Date(h.until), now = new Date(), hm = d.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
  if (d.toDateString() === now.toDateString()) return ", until " + hm + (full ? " today" : "");
  return ", until " + d.toLocaleDateString(undefined, { month: "short", day: "numeric", ...(d.getFullYear() === now.getFullYear() ? {} : { year: "numeric" }) }) + (full ? ", " + hm : "");
}
// holdRow: the hold of one slice in its own row; after: the names of the steps it is still queued behind.
function holdRow(h, after) {
  if (!h.over) return "held for " + h.reason + holdUntil(h, true) + (after ? "; queued behind " + after : "");
  return holdOver(h) + (after ? "; waits for " + after : h.blocked ? "; still waiting to start" : ": ready to start");
}
// planHoldTick draws the plans again when the next hold's time passes: nothing else changes then.
let planHoldTimer = 0;
function planHoldTick() {
  clearTimeout(planHoldTimer);
  const next = (ledger.plans || []).flatMap((p) => (p && p.state === "open" && p.members) || []).map(planHold).filter((h) => h && !h.over && !Number.isNaN(h.until)).map((h) => h.until);
  if (next.length) planHoldTimer = setTimeout(() => planFocusChanged(), Math.min(Math.max(Math.min(...next) - Date.now(), 0) + 500, 2 ** 31 - 1));
}

// planNeeds: what of this plan waits on the user, the open to-dos first (its decision set, or one its agents wait on), then
// an agent at a dialog that no to-do covers: {text, hash, tip}, or null. Only an agent still on the board is matched: the
// pane of a removed one may be another agent's by now.
function planNeeds(p) {
  const ids = new Set();
  for (const x of [...p.members, planEntry(p.shepherd), planEntry(p.planner)]) if (x && x.agent_id && BOARD_STATUS.has(x.status)) ids.add(x.agent_id);
  const asked = new Set([p.shepherd_gone && p.shepherd_gone.todo, ...(p.slices || []).map((s) => s.question)].filter(Boolean));
  const mine = (t) => (t.set && t.set.plan ? t.set.plan === p.id : asked.has(t.id) || !!(t.waiting && ids.has(t.waiting.id)));
  const tds = todos.on === true ? todos.items.filter((t) => t.state === "open" && !(t.set && t.set.submitted_at) && mine(t)) : [];
  if (tds.length) return { text: tds.length === 1 ? "1 to-do for you" : tds.length + " to-dos for you", hash: "#/todo/" + tds[0].id, tip: tds.map((t) => t.question).join("\n") };
  const stuck = [...ids].map((id) => agentById(id)).filter((a) => a && a.agent_status === "blocked");
  if (!stuck.length) return null;
  return { text: stuck.length === 1 ? "1 agent is blocked" : stuck.length + " agents are blocked", hash: agentHash(stuck[0]), tip: stuck.map((a) => (a.name || agentId(a)) + ": " + (whyBlocked(a) || "blocked")).join("\n") };
}

// planWaits: what the plan waits on, in words. A queued slice waits for the step at the head of its queue (not for the
// queued one before it). A held one, or one behind a held one, waits for what the hold says, until its time; once that is
// over it is ready to start, which somebody does. With no hold, a step that is idle itself says why in its progress note,
// and so does the shepherd for slices nobody was given yet.
function planWaits(p, total) {
  const by = new Map(p.members.map((m) => [m.id, m]));
  const find = (id) => by.get(id) || planEntry(id);
  const agentOf = (m) => (m && m.agent_id ? agentById(m.agent_id) : null);
  const busy = (m) => { const a = agentOf(m); return !!a && (a.agent_status === "working" || a.agent_status === "blocked" || bgRunning(a)); };
  const over = (m) => m.outcome === "ok" || m.outcome === "failed" || m.outcome === "moved" || !!m.final_report || /^(finished|landing|landed|ready_to_remove|removed|failed)$/.test(m.status);
  const heads = (m, seen = new Set()) => {
    const out = new Map(), e = planEntry(m.id);
    for (const id of m.after || (e && e.after) || []) {
      const x = find(id);
      if (!x || seen.has(id) || over(x)) continue;
      seen.add(id);
      const hold = planHold(x);
      const up = x.status === "waiting" && !(hold && !hold.over) ? heads(x, seen) : null;
      if (up && up.size) for (const [k, v] of up) out.set(k, v); else out.set(id, x);
    }
    return out;
  };
  const groups = new Map(), holding = new Set();
  let tellWhy = false;
  for (const m of p.members) {
    if (m.status !== "waiting" || over(m)) continue;
    const hs = [...heads(m).values()], e = planEntry(m.id), own = planHold(m);
    const hold = own && !own.over ? own : hs.length === 1 ? planHold(hs[0]) : null;
    let why = "to start";
    hs.forEach((h) => holding.add(h.id));
    if (hold && !hold.over) why = "for " + hold.reason + holdUntil(hold);
    else if (hs.length) {
      const idle = hs.length === 1 && !busy(hs[0]), note = idle ? planNote(planEntry(hs[0].id)) : "";
      if (idle && !note) tellWhy = true;
      why = "for " + planNames(hs) + (note ? ": " + note : "");
    } else if (planPhase(p) === "deciding") why = "for the plan's decisions";
    else if (e && e.wait_kind === "cap") why = "for a free worker slot";
    else if (e && e.wait_note) why = "to start: " + e.wait_note;
    const past = own && own.over ? holdOver(own) : "", k = [past, why, own && own.blocked].join("\n");
    const g = groups.get(k) || { past, why, n: 0, ready: !!past && why === "to start" && !own.blocked };
    g.n++;
    groups.set(k, g);
  }
  // A hold's end is said once, before the slices it was for.
  let lastPast = "";
  const out = [...groups.values()].sort((a, b) => (a.past < b.past ? 1 : a.past > b.past ? -1 : 0)).map((g) => {
    const lead = g.past && g.past !== lastPast ? g.past + ": " : "";
    lastPast = g.past;
    return lead + (g.ready ? planSlices(g.n, "", "") + "ready to start" : planSlices(g.n, "waits ", "wait ") + g.why);
  });
  // A slice at rest that holds nobody up, and that no to-do explains.
  const rest = p.members.filter((m) => m.status === "running" && !over(m) && !busy(m) && !holding.has(m.id) &&
    !(todos.on === true && todos.items.some((t) => t.state === "open" && t.waiting && t.waiting.id === m.agent_id)));
  if (rest.length === 1) { const n = planNote(planEntry(rest[0].id)); out.push(planShort(rest[0]) + (agentOf(rest[0]) ? " is idle" : " has no agent") + (n ? ": " + n : "")); }
  else if (rest.length) out.push(rest.length + " slices are idle: " + planNames(rest));
  const left = p.state === "open" ? total - p.members.length : 0;
  if (left > 0 && planPhase(p) === "building") { out.push(planSlices(left, "is", "are") + " not handed off yet"); tellWhy = true; }
  const said = tellWhy ? planNote(planEntry(p.shepherd)) : "";
  return out.join("; ") + (said ? ". Shepherd: " + said : "");
}

// planProgress: how far the slices of a plan the hub follows are, from the hub's own events (never an agent's notes):
// {landed, total, line}. A slice has landed once its landed commit's CI is not red or running.
function planProgress(p) {
  const ss = (p.slices || []).filter((s) => s.approved);
  const n = (f) => ss.filter(f).length;
  const landed = n((s) => s.state === "landed" && !s.ci);
  const held = p.members.filter((m) => m.status === "waiting" && (planHold(m) || {}).over === false).length;
  const parts = [
    [n((s) => s.landing), "landing"],
    [n((s) => s.ci === "running"), "waiting for CI"],
    [n((s) => s.ci === "red"), "with red CI"],
    [n((s) => s.state === "reported" && !s.landing), "reported"],
    [n((s) => s.state === "handed_off" && !s.worker_gone), "handed off"],
    [n((s) => s.worker_gone), "with no worker"],
    [held, "held"],
    [n((s) => s.state === "ready"), "ready"],
    [n((s) => s.state === "waiting"), "waiting"],
    [n((s) => s.sent_back && s.state !== "landed"), "sent back"],
    [n((s) => s.question), "with a question open"],
  ].filter(([c]) => c).map(([c, what]) => c + " " + what);
  return { landed, total: ss.length, line: parts.join(" · ") };
}

// planOverview: {state, bad, waits, work, needs} for the card. "landed" only when every finished slice is known to have
// landed; a plan whose slices only report (or whose landing the hub did not see) says "finished".
function planOverview(p) {
  const ph = planPhase(p), ms = p.members;
  const total = Math.max(p.size || 0, ms.length);
  const landed = (m) => { const e = planEntry(m.id), lc = e && e.land_check; return m.status === "landed" || !!(lc && (lc.state || (lc.ok ? "landed" : "")) === "landed"); };
  const ok = ms.filter((m) => m.outcome === "ok");
  const word = p.done === ok.length && ok.every(landed) ? "landed" : "finished";
  const failed = ms.filter((m) => m.outcome === "failed").length;
  const gone = p.shepherd_gone && p.state !== "done" ? (p.shepherd_gone.replacing ? "new shepherd starting" : "shepherd gone") : "";
  if (p.lifecycle && ph !== "drafting" && ph !== "deciding") {
    const pr = planProgress(p);
    const lead = p.state === "done" ? "Done" : p.state === "partial" ? "Needs a look" : ph === "built" ? "Built" : "Building";
    return { state: lead + " · " + pr.landed + " of " + pr.total + " landed", bad: [failed && p.state !== "done" ? failed + " failed" : "", gone].filter(Boolean).join(" · "),
      waits: p.state === "done" ? "" : pr.line, work: "", needs: planNeeds(p) };
  }
  const follow = [p.landing ? p.landing + " landing" : "", p.working ? p.working + " working" : ""].filter(Boolean).join(", ");
  const count = follow || (total ? p.done + " of " + total + " " + word : "");
  const lead = p.state === "done" ? "Done" : p.state === "partial" ? "Needs a look" : ph === "drafting" ? "Drafting" : ph === "deciding" ? "Deciding" : "";
  const state = [lead, lead === "Drafting" || lead === "Deciding" ? "" : count].filter(Boolean).join(" · ") || "Building";
  const open = p.state === "open";
  const busy = open ? ms.filter((m) => { const a = m.agent_id && BOARD_STATUS.has(m.status) ? agentById(m.agent_id) : null; return a && (a.agent_status === "working" || bgRunning(a)); }) : [];
  return { state, bad: failed ? failed + " failed" : "", waits: open ? planWaits(p, total) : "", work: busy.length ? "Working: " + planNames(busy) : "", needs: planNeeds(p) };
}

// The plan's slice table (#172, slice M5): each slice the planner filed, in its order, with where it stands. The hub
// computes the state: proposed (the set is not submitted yet), waiting (an earlier slice has not landed), ready, handed
// off, reported, landed (the hub's landing check found it on the base) or dropped (not approved).
const SLICE_STATE = { proposed: "proposed", waiting: "waiting", ready: "ready", handed_off: "handed off", reported: "reported", landed: "landed", dropped: "dropped" };
function planSliceTableHtml(p) {
  const ss = Array.isArray(p.slices) ? p.slices : [];
  if (!ss.length) return "";
  const rows = ss.map((s) => {
    const st = SLICE_STATE[s.state] || s.state || "";
    // What it still waits for (M7): slices of its plan or another's, a date, a hub version. Short is for the row,
    // Text (plain words, with the date) for the tooltip; an older hub sends only waits_open.
    const ws = Array.isArray(s.waits) ? s.waits.filter((w) => !w.met) : (s.waits_open || []).map((r) => ({ short: r, text: "slice " + r + " to land" }));
    const open = s.state === "waiting" || s.state === "proposed" ? ws : [];
    const waits = open.length ? "Waits for " + open.map((w) => w.text).join("; ") : "";
    const tip = [`${s.id}: ${s.title}`, st, open.length ? "waits for " + open.map((w) => w.text).join("; ") : "", s.model || "", (s.hosts || []).length ? "on " + s.hosts.join(", ") : "", s.optional ? "optional" : ""].filter(Boolean).join(" · ");
    const marks = [s.landing ? "landing" : "", s.ci === "red" ? "CI red" : s.ci === "running" ? "CI running" : "", s.sent_back && s.state !== "landed" ? "sent back" : "", s.question ? "question open" : "", s.worker_gone ? "worker gone" : ""].filter(Boolean);
    const ev = marks.map((m) => `<span class="ps-ev${m === "CI red" || m === "worker gone" ? " bad" : ""}">${esc(m)}</span>`).join("");
    return `<li class="ps ps-${escAttr(s.state || "")}" title="${escAttr([tip, ...marks].join(" · "))}"><span class="ps-id">${esc(s.id)}</span><span class="ps-t">${esc(s.title)}</span>${waits ? `<span class="ps-w">${esc(waits)}</span>` : ""}${ev}<span class="ps-st">${esc(st)}</span></li>`;
  }).join("");
  return `<ul class="plan-slices" aria-label="Slices">${rows}</ul>`;
}

function planCardHtml(p) {
  const open = planOpen.has(p.id), settled = p.state !== "open", ph = planPhase(p);
  const early = !settled && (ph === "drafting" || ph === "deciding");
  const o = planOverview(p), nm = p.members.length, ns = (p.slices || []).length, created = Date.parse(p.created_at);
  const href = "#/plan/" + escAttr(encodeURIComponent(p.id));
  // The title opens the plan's focus (#/plan/<id>); the chevron shows and hides the slices.
  const chev = nm || ns || (p.replaced || []).length ? `<button type="button" class="plan-chev" data-plan-tog="${esc(p.id)}" aria-expanded="${open}" aria-label="${escAttr((open ? "Hide" : "Show") + " the slices of " + p.title)}" title="${open ? "Hide the slices" : "Show the slices"}"><span aria-hidden="true">${open ? "▾" : "▸"}</span></button>` : "";
  let body = "";
  if (open) {
    // Opened, the card lists what is left; the finished slices of a plan under way are on the plan itself.
    const rows = p.state === "done" ? p.members : p.members.filter((m) => m.outcome !== "ok"), hid = nm - rows.length;
    body = `<div class="plan-meta">${[p.moved ? `${p.moved} moved to another plan` : "", created ? `started ${fmtAgo(created)} ago` : "", p.by ? `by ${esc(p.by)}` : ""].filter(Boolean).join(" · ")}</div>
      ${planSliceTableHtml(p)}
      ${rows.length || (p.replaced || []).length ? `<ul class="plan-members">${rows.map((m) => planMemberHtml(m, p, true)).join("")}${planReplacedRows(p)}</ul>` : ""}
      <a class="plan-all" href="${href}" data-plan="${esc(p.id)}">${hid ? `Open the whole plan (${hid} finished slice${hid === 1 ? "" : "s"} not shown)` : "Open the whole plan"} <span aria-hidden="true">›</span></a>`;
  }
  return `<div class="plan ${esc(p.state)}${open ? "" : " collapsed"}${settled ? " settled" : ""}${early ? " early" : ""}" data-phase="${esc(ph)}" data-key="plan:${esc(p.id)}">
      <div class="plan-tl">${chev}<a class="plan-title" href="${href}" data-plan="${esc(p.id)}" title="${esc(p.title + "\nOpen the plan: its Page, decisions and slices")}">${p.state === "done" ? `<span class="plan-check" aria-hidden="true">✓</span> ` : ""}${esc(p.title)}</a></div>
      ${settled ? `<button type="button" class="plan-x" data-dismiss="${esc(p.id)}" aria-label="Dismiss this plan" title="Dismiss (hides it in this browser)">×</button>` : ""}
      <div class="plan-line"><span class="plan-state">${esc(o.state)}</span>${o.bad ? `<span class="plan-bad">${esc(o.bad)}</span>` : ""}${o.needs ? `<a class="plan-need" href="${escAttr(o.needs.hash)}" title="${escAttr(o.needs.tip)}">${esc(o.needs.text)} <span aria-hidden="true">›</span></a>` : ""}</div>
      ${o.waits ? `<div class="plan-wait" title="${escAttr(o.waits)}">${esc(o.waits)}</div>` : ""}
      ${o.work ? `<div class="plan-work" title="${escAttr(o.work)}">${esc(o.work)}</div>` : ""}
      ${body}
    </div>`;
}

function renderPlans() {
  const el = $("plans");
  if (!el) return;
  const now = Date.now();
  const shown = (ledger.on === true && Array.isArray(ledger.plans) ? ledger.plans : []).filter((p) => {
    if (!p || !Array.isArray(p.members)) return false;
    if (p.state === "open") return true;
    if (planDismissed.has(p.id)) return false;
    if (planAllGone(p)) return false;
    const at = Date.parse(p.settled_at);
    return !Number.isNaN(at) && now - at < PLAN_SHOWN_MS;
  });
  el.hidden = !shown.length;
  planHoldTick();
  const html = shown.map(planCardHtml).join("");
  if (el._html === html) return;
  el._html = html;
  const reps = [...el.querySelectorAll("li[data-key] .pm-rep[open]")].map((d) => d.closest("li").dataset.key);
  patchHTML(el, html); // patched, so the focus and a tap in progress stay
  for (const k of reps) { const d = el.querySelector(`li[data-key="${CSS.escape(k)}"] .pm-rep`); if (d) d.open = true; }
}

function initPlans() {
  $("plans").addEventListener("click", (ev) => {
    const x = ev.target.closest("button.plan-x");
    if (x) {
      x.blur(); // its card goes: the focus must not pass to the next one
      planDismissed.add(x.dataset.dismiss);
      savePlanDismissed();
      renderPlans();
      return;
    }
    const t = ev.target.closest("a.plan-title, a.plan-all");
    if (t && !ev.metaKey && !ev.ctrlKey && !ev.shiftKey && ev.button === 0) { ev.preventDefault(); openPlan(t.dataset.plan); return; }
    const b = ev.target.closest("button.plan-chev");
    if (!b) return;
    const id = b.dataset.planTog;
    if (planOpen.has(id)) planOpen.delete(id); else planOpen.add(id);
    renderPlans();
  });
}


// openPlan: where every entry point to a plan leads (#151 slice 4): To do's Open plan, the plan card's title, the Pages
// viewer's chip, the Agents chip, Ctrl K's Plans… and the phone's plan strip. #/plan/<id>, which route() takes up: the
// plan's current agent with the Plan tab, or the plan full screen when that agent is gone. A split review gives way first.
function openPlan(id) {
  if (!id) return;
  rsLeave();
  const h = "#/plan/" + encodeURIComponent(id);
  if (location.hash === h) route(); else location.hash = h;
}
// planOfPage: the plan whose Page pid is (the newest such plan), or null.
function planOfPage(pid) {
  if (!pid || ledger.on !== true) return null;
  return (ledger.plans || []).filter((p) => p && p.page === pid).sort((a, b) => String(b.created_at).localeCompare(String(a.created_at)))[0] || null;
}

/* ---------- the plan focus (#151 slice 3): the Plan tab beside a planner's or shepherd's chat, and #/plan/<id> ---------- */
//
// One plan in one view: a header (the title, a stepper of the hub's phase, links to the plan's Page, its set, its issue
// and its id), then three parts: Page (the plan's newest Page in the Pages frame, with "vN is out · reload"), Decide (the
// open set's panel, the split review mode's todoItemHtml(asPanel)) and Slices (the members, as on the plan card). It is
// drawn by planFocusDraw into a host: the side panel's body (sidepanel.js, the Plan tab) or the full-screen #planf, which
// #/plan/<id> opens when the plan's current agent is gone. An agent is a plan's planner or shepherd by its handoff id
// (its active ledger entry), never by its pane.
const PLAN_PHASES = ["drafting", "deciding", "building", "done"];
const PLAN_PHASES_LANDED = ["drafting", "deciding", "building", "built", "done"]; // a plan the hub follows (M9)
const pfPart = new Map();     // plan id -> the part the user picked (none: the phase picks)
const pfFetched = new Map();  // set id -> the item, read once when it is not on the To do list any more
const plf = { id: "", mode: "", timer: null }; // the full-screen view: mode "wait" (the ledger or the agents not read yet) or "gone"

function planById(id) { return (ledger.plans || []).find((p) => p && p.id === id) || null; }
function planEntry(id) { return id ? (ledger.entries || []).find((e) => e && e.id === id) || null : null; }
// planPhase: the hub's phase; an older hub has none, so the state stands in.
function planPhase(p) { return p.phase || (p.state && p.state !== "open" ? p.state : p.size ? "building" : "drafting"); }
// The plans agent id is the planner or the shepherd of, newest first, with the role. Matched on the handoff id of its
// active ledger entry: a pane a new agent took over is not the plan's.
function plansOfAgent(id) {
  const e = id && ledger.byAgent.get(id);
  if (!e || ledger.on !== true) return [];
  const out = [];
  for (const p of ledger.plans || []) {
    if (!p) continue;
    if (p.shepherd && p.shepherd === e.id) out.push({ plan: p, role: "shepherd" });
    else if (p.planner && p.planner === e.id) out.push({ plan: p, role: "planner" });
  }
  const open = (x) => (x.plan.state === "open" ? 1 : 0);
  return out.sort((a, b) => open(b) - open(a) || String(b.plan.created_at).localeCompare(String(a.plan.created_at)));
}
// planCurrent: whose chat the plan is: the shepherd's once it is building (when it has one), the planner's before. A
// shepherd that never started (no entry, or one that failed) leaves the plan the planner's.
function planCurrent(p) {
  const ph = planPhase(p), se = planEntry(p.shepherd);
  const role = se && BOARD_STATUS.has(se.status) && (ph === "building" || ph === "built" || ph === "done" || ph === "partial") ? "shepherd" : "planner";
  const handoff = role === "shepherd" ? p.shepherd : p.planner || "";
  const e = planEntry(handoff);
  const a = e && e.agent_id && BOARD_STATUS.has(e.status) ? agentById(e.agent_id) : null;
  return { role, handoff, entry: e, agent: a || null, name: (e && (e.agent_name || e.branch)) || (a && a.name) || "" };
}
function planDefaultPart(p) {
  const ph = planPhase(p);
  return ph === "drafting" ? "page" : ph === "deciding" ? "decide" : "slices";
}
// planSetItem: the set the Decide part shows: the newest open one, else the newest the app can read.
function planSetItem(p) {
  const ids = (p.sets || []).slice().reverse();
  const items = ids.map((id) => todos.items.find((t) => t.id === id) || pfFetched.get(id)).filter(Boolean);
  const newest = ids[0];
  if (newest && todos.on === true && !items.some((t) => t.id === newest) && !pfFetched.has(newest)) {
    pfFetched.set(newest, null);
    api("/api/todos/" + encodeURIComponent(newest)).then((j) => { if (j && j.todo) { pfFetched.set(newest, j.todo); planFocusChanged(); } }, () => {});
  }
  return items.find((t) => t.state === "open") || items[0] || null;
}
const planIssueLabel = (u) => { const m = /\/(?:issues|pull)\/(\d+)/.exec(u || ""); return m ? "Issue #" + m[1] : "Issue"; };

function planHeadHtml(p, part, ctx) {
  const ph = planPhase(p), partial = ph === "partial";
  const phases = p.lifecycle ? PLAN_PHASES_LANDED : PLAN_PHASES, last = phases.length - 1;
  const cur = partial ? last : Math.max(0, phases.indexOf(ph));
  const labels = phases.map((x) => x[0].toUpperCase() + x.slice(1));
  if (partial) labels[last] = "Needs a look";
  const steps = labels.map((l, i) => `<li class="${i < cur ? "past" : i === cur ? "cur" : ""}${i === last && partial ? " partial" : ""}"${i === cur ? ' aria-current="step"' : ""}>${esc(l)}</li>`).join("");
  const pg = p.page && pgs.items.find((x) => x.id === p.page);
  const set = (p.sets || [])[p.sets ? p.sets.length - 1 : 0];
  const links = [
    p.page ? `<a class="pf-l" href="${escAttr(pageHash(p.page))}" title="Open the plan's Page on the Pages screen">${esc(pg ? "Page v" + pg.version : "Page")}</a>` : "",
    set ? `<a class="pf-l" href="/#/todo/${escAttr(set)}" title="The plan's decision set in To do">Set</a>` : "",
    /^https?:\/\//i.test(p.issue || "") ? `<a class="pf-l" href="${escAttr(p.issue)}" target="_blank" rel="noopener noreferrer" title="${escAttr(p.issue)}">${esc(planIssueLabel(p.issue))} ↗</a>` : "",
    `<a class="pf-l pf-id" href="#/plan/${escAttr(p.id)}" title="This plan's link">plan <code>${esc(p.id)}</code></a>`,
  ].filter(Boolean).join("");
  const set0 = planSetItem(p);
  const open = set0 && set0.state === "open" && !set0.set?.submitted_at;
  const nm = (p.members || []).length;
  const tab = (k, l, extra) => `<button type="button" role="tab" data-pf-part="${k}" aria-selected="${part === k}" tabindex="${part === k ? 0 : -1}">${esc(l)}${extra || ""}</button>`;
  return `<div class="pf-top"><h2 class="pf-title">${esc(p.title || p.id)}</h2>${ctx.who ? `<span class="pf-who">${esc(ctx.who)}</span>` : ""}</div>
    <ol class="pf-steps" aria-label="Phase">${steps}</ol>
    <div class="pf-links">${links}</div>
    ${ctx.gone ? `<div class="pf-gone" role="note">${ctx.gone}</div>` : ""}
    <div class="pf-tabs" role="tablist" aria-label="Plan">${tab("page", "Page")}${tab("decide", "Decide", open ? '<span class="pf-dot" aria-label="(open)"></span>' : "")}${tab("slices", "Slices", nm ? `<span class="pf-n">${nm}</span>` : "")}</div>`;
}

function planPagePart(box, p, s) {
  const pg = p.page && pgs.items.find((x) => x.id === p.page);
  if (pg) {
    const ver = s.ver && s.ver <= pg.version ? s.ver : pg.version, key = pg.id + "/" + ver;
    s.ver = ver;
    if (s.frameKey !== key || !box.querySelector("iframe.pgs-frame")) {
      s.frameKey = key; box._html = "";
      box.innerHTML = `<div class="pf-pgbar"></div><div class="pf-pgv"><div class="pgs-sel" id="pgs-sel" hidden></div><div class="pgs-body">${pageFrameHtml(pg, ver)}<aside class="pgs-tray" id="pgs-tray" aria-label="Comments" hidden></aside></div></div>`;
      pageFrameWire(box);
      pgcOpen(pg, ver);
      if (ver === pg.version) pgsMarkOpened(pg);
    }
    patchHTML(box.querySelector(".pf-pgbar"), `<span class="pf-pgt" title="${escAttr(pg.title || pg.id)}">${esc(pg.title || pg.id)}</span>` +
      (ver < pg.version ? `<button type="button" class="pf-reload" title="Show the newest version">v${pg.version} is out · reload</button>` : `<span class="pgs-pill cur pf-ver">v${ver}</span>`) +
      `<a class="pf-pgfull" href="${escAttr(pageHash(pg.id, ver < pg.version ? ver : 0))}" title="Open this Page on the Pages screen">Full screen</a>`);
    return;
  }
  s.frameKey = ""; s.ver = 0;
  const html = pgs.err ? `<div class="empty" role="status">${esc(pgs.err)}</div>`
    : !pgs.loaded ? srcWaitHtml(pagesSrc)
    : !p.page ? `<div class="empty" role="status"><b>No Page yet.</b><br>The planner's first <code>comebye publish</code> becomes the plan's Page.</div>`
    : `<div class="empty" role="status"><b>The plan's Page is not on this hub's list.</b><br>It may have been deleted.</div>`;
  if (box._html !== html) { box._html = html; box.innerHTML = html; }
  if (!pgs.loaded && !pgs.err && !srcDown(pagesSrc) && !s.pgLoading) { s.pgLoading = true; pagesLoad().finally(() => { s.pgLoading = false; }); }
}

function planDecidePart(box, p, s, force) {
  const t = planSetItem(p);
  if (!t) {
    s.sig = "";
    const id = (p.sets || [])[(p.sets || []).length - 1];
    const html = todos.on !== true ? srcWaitHtml(todosSrc)
      : !id ? `<div class="empty" role="status"><b>No decision set yet.</b><br>When the planner files one with <code>comebye todo set create</code> naming this plan, it opens here.</div>`
      : `<div class="empty" role="status">Reading the set… <a href="/#/todo/${escAttr(id)}">Open it in To do</a></div>`;
    if (box._html !== html) { box._html = html; box.innerHTML = html; }
    return;
  }
  if (!box.querySelector(":scope > .pf-dec")) { box._html = ""; box.innerHTML = `<div class="pf-dec"></div>`; s.sig = ""; }
  const side = box.firstElementChild;
  const ae = document.activeElement;
  const typing = side.contains(ae) && /^(TEXTAREA|INPUT)$/.test(ae.tagName);
  const sig = JSON.stringify([t, todoDraft(t.id), todos.pend.busy(t.id), todos.setBusy.has(t.id), todos.setStep.get(t.id), [...todos.setOther], pgsScheme(), srcStale(todosSrc)]);
  if (force === true || (sig !== s.sig && !typing)) { s.sig = sig; todoPaint(side, todoItemHtml(t, "pf", true)); }
}

function planSlicesPart(box, p) {
  const ph = planPhase(p);
  const html = ph === "building" || ph === "built" || ph === "done" || ph === "partial" || p.shepherd ? planBuildingHtml(p) : planSlicesEarlyHtml(p);
  if (box._html !== html) { box._html = html; patchHTML(box, html); }
}
function planSlicesEarlyHtml(p) {
  const ms = p.members || [], table = planSliceTableHtml(p);
  return ms.length || (p.replaced || []).length
    ? `<div class="pf-sl">${table}<div class="plan-meta">${p.done} of ${p.size || ms.length} finished</div><ul class="plan-members">${ms.map((m) => planMemberHtml(m, p, true)).join("")}${planReplacedRows(p)}</ul></div>`
    : table ? `<div class="pf-sl">${table}<div class="plan-meta">Proposed: the user approves the slices when the plan's set is submitted.</div></div>`
    : `<div class="empty" role="status"><b>No slices yet.</b><br>The plan's workers show up here once its set is accepted.</div>`;
}

// The building phase (#151 slice 7): the shepherd (its latest progress note, and Ask the shepherd), the tracking issue,
// a count by state, then each member with its live state and its marks (stalled; open to-dos it waits on).
function planBuildingHtml(p) {
  const ms = p.members || [];
  const rows = ms.map((m) => planSliceRow(m));
  const n = (k) => rows.filter((r) => r.kind === k).length;
  const counts = [["landed", "landed"], ["landing", "landing"], ["working", "in progress"], ["finished", "finished, not landed"], ["queued", "queued"], ["moved", "moved"], ["failed", "failed"]]
    .map(([k, l]) => (n(k) ? `<span class="pfs-c pfs-c-${k}">${n(k)} ${l}</span>` : "")).filter(Boolean).join(" · ");
  const marks = rows.filter((r) => r.stalled).length, asks = rows.reduce((s, r) => s + r.todos, 0);
  const need = [marks ? `${marks} stalled` : "", asks ? `${asks} to-do${asks === 1 ? "" : "s"} waiting on you` : ""].filter(Boolean).join(" · ");
  const list = ms.length || (p.replaced || []).length
    ? `<ul class="plan-members pfs-list">${rows.map((r) => r.html).join("")}${planReplacedRows(p)}</ul>`
    : `<div class="empty pfs-none" role="status"><b>No slices handed off yet.</b><br>The shepherd hands off one worker per slice.</div>`;
  return `<div class="pf-sl pfs">${planShepherdHtml(p)}${planSliceTableHtml(p)}
    <div class="plan-meta pfs-meta">${p.lifecycle ? planProgress(p).landed + " of " + planProgress(p).total + " landed" : p.done + " of " + (p.size || ms.length) + " finished"}${counts ? " · " + counts : ""}${need ? `<span class="pfs-need"> · ${esc(need)}</span>` : ""}</div>
    ${list}</div>`;
}

function planShepherdHtml(p) {
  const issue = /^https?:\/\//i.test(p.issue || "")
    ? `<a class="pfs-issue pf-l" href="${escAttr(p.issue)}" target="_blank" rel="noopener noreferrer" title="${escAttr(p.issue)}">Tracking ${esc(planIssueLabel(p.issue).replace(/^Issue/, "issue"))} ↗</a>`
    : `<span class="pfs-noissue">No tracking issue yet: the shepherd opens it first.</span>`;
  if (!p.shepherd) {
    if (p.shepherd_gone) {
      const t = p.shepherd_gone.todo;
      return `<section class="pfs-shep" aria-label="Shepherd"><div class="pfs-sh1"><span class="pfs-shl">Shepherd</span><span class="pfs-shn">${esc(p.shepherd_gone.name || "the shepherd")}</span><span class="chip red">gone</span></div>
      <div class="pfs-note muted">The coordinator has the plan.${t ? ` <a href="#/todo/${escAttr(t)}">Start a new shepherd?</a>` : ""}</div><div class="pfs-iss">${issue}</div></section>`;
    }
    return `<section class="pfs-shep" aria-label="Shepherd"><div class="pfs-sh1"><span class="pfs-shl">Shepherd</span><span class="pfs-shn">none</span></div>
      <div class="pfs-note muted">No shepherd: the coordinator sees this plan through.</div><div class="pfs-iss">${issue}</div></section>`;
  }
  const c = planCurrent(p), e = c.entry, a = c.role === "shepherd" ? c.agent : null;
  let st = "", why = "";
  if (!e) st = `<span class="chip muted">not read yet</span>`;
  else if (e.status === "failed") { st = `<span class="chip red">could not start</span>`; why = e.error || ""; }
  else if (e.status === "waiting") st = `<span class="chip orange">starting</span>`;
  else if (!a) st = `<span class="chip muted">${e.status === "running" ? "gone" : esc(e.status)}</span>`;
  else if (a.agent_status === "working") st = `<span class="chip">working</span>`;
  else if (a.agent_status === "blocked") st = `<span class="chip orange" title="${escAttr(whyBlocked(a))}">blocked</span>`;
  else st = `<span class="chip muted" title="It wakes on the plan's events, and every ${esc(String((e.loop_every_minutes || 120) / 60))} h">between passes</span>`;
  const name = (a && a.name) || c.name || "the shepherd";
  const who = a ? `<a class="pfs-shn" href="${escAttr(agentHash(a))}" title="Open the shepherd's chat">${esc(name)}</a>`
    : e && e.id ? `<a class="pfs-shn" href="#/search/for?ledger=${encodeURIComponent(e.id)}" title="The shepherd is not running: open its transcript">${esc(name)}</a>` : `<span class="pfs-shn">${esc(name)}</span>`;
  const pn = e && e.progress && e.progress.text ? e.progress : null;
  const at = pn ? Date.parse(pn.at) : NaN;
  const note = why ? `<div class="pfs-note bad">${esc(why)}</div>`
    : pn ? `<div class="pfs-note" title="${escAttr(pn.text)}"><span class="pfs-nt">${esc(pn.text.replace(/\s+/g, " "))}</span>${Number.isNaN(at) ? "" : `<span class="pfs-na">${esc(fmtAgo(at))} ago</span>`}</div>`
    : `<div class="pfs-note muted">No progress note yet.</div>`;
  const ask = `<button type="button" class="pf-ask"${a ? "" : " disabled"} title="${escAttr(a ? "Type to the shepherd in its chat" : "The shepherd is not running")}">Ask the shepherd</button>`;
  return `<section class="pfs-shep" aria-label="Shepherd"><div class="pfs-sh1"><span class="pfs-shl">Shepherd</span>${who}${st}${ask}</div>${note}<div class="pfs-iss">${issue}</div></section>`;
}

// planAfter: the branches of the steps a queued slice is still behind, or "".
function planAfter(m) {
  const e = planEntry(m.id);
  return (m.after || (e && e.after) || []).map((id) => planEntry(id)).filter((x) => x && !x.final_report && !/^(finished|landed|landing)$/.test(x.status)).map((x) => x.branch || x.id).join(", ");
}

// planSliceRow: one member of a building plan: {kind, stalled, todos, html}. kind is its state for the count.
function planSliceRow(m) {
  const t = planMemberTarget(m), a = t.live, e = planEntry(m.id);
  const status = (e && e.status) || m.status;
  let kind = "working", chip = "", sub = "", held = false;
  const ll = e && (status === "landed" || status === "landing" || status === "finished") ? landLabel(e, a) : null;
  if (m.outcome === "moved" && m.moved_to) {
    kind = "moved";
    chip = `<a class="chip ${m.moved_to.outcome === "failed" ? "red" : "teal"} pfs-mv" href="#/plan/${escAttr(encodeURIComponent(m.moved_to.plan))}" title="${escAttr("Open that plan")}">${esc(planMovedLabel(m))}</a>`;
    sub = "Cancelled here and run again" + (m.moved_to.host ? " on " + m.moved_to.host : "") + ": " + planMovedThere(m) + ".";
  } else if (m.outcome === "failed") {
    kind = "failed";
    chip = `<span class="chip red">failed</span>`;
    sub = e && e.error ? e.error : status === "removed" ? "Removed before it finished." : "";
  } else if (status === "landed" || status === "landing") {
    kind = status;
    chip = `<span class="chip ${status === "landed" ? (ll && ll.cls === "failed" ? "red" : "green") : "teal"}" title="${escAttr(ll ? ll.title : "")}">${esc(ll ? ll.text : status)}</span>`;
  } else if (status === "waiting") {
    kind = "queued";
    const after = planAfter(m), hold = planHold(m);
    chip = `<span class="chip orange">${hold && !hold.over ? "held" : "queued"}</span>`;
    held = !!hold;
    sub = hold ? holdRow(hold, after) : after ? "waits for " + after : e && e.wait_note ? e.wait_note : "waits for its turn";
  } else if (m.outcome === "ok") {
    kind = "finished";
    chip = ll && ll.cls === "failed" ? `<span class="chip red" title="${escAttr(ll.title)}">${esc(ll.text)}</span>` : `<span class="chip green">finished</span>`;
  } else if (a && a.agent_status === "working") {
    chip = `<span class="chip">working</span>`;
  } else if (a && a.agent_status === "blocked") {
    chip = `<span class="chip orange" title="${escAttr(whyBlocked(a))}">blocked</span>`;
  } else {
    chip = `<span class="chip muted">${a ? "idle" : "gone"}</span>`;
  }
  // Marks: stalled (quiet on its screen, no note for long, or blocked on a dialog), and the open to-dos it waits on.
  const pn = a ? progressNote(a) : null;
  const quiet = a ? quietMs(a) : 0;
  const stall = kind === "working" && a ? (whyBlocked(a) ? whyBlocked(a) : quiet ? quietTitle(a) : pn && pn.noUpdate ? "No progress note for over 90 minutes while it works." : "") : "";
  const tds = m.agent_id && todos.on === true ? todos.items.filter((x) => x.state === "open" && x.waiting && x.waiting.id === m.agent_id) : [];
  const marks = (stall ? `<span class="chip yellow pfs-stall" title="${escAttr(stall)}">stalled</span>` : "") +
    (tds.length ? `<a class="chip purple pfs-todo" href="#/todo/${escAttr(tds[0].id)}" title="${escAttr(tds.map((x) => x.question).join("\n"))}">${tds.length} to-do${tds.length === 1 ? "" : "s"}</a>` : "");
  if (!sub && kind === "working" && e && e.progress && e.progress.text) sub = e.progress.text.replace(/\s+/g, " ") + " · " + fmtAgo(Date.parse(e.progress.at)) + " ago";
  const when = e && Date.parse(e.created_at) ? `${kind === "queued" ? "queued" : "started"} ${fmtAgo(Date.parse(e.created_at))} ago` : "";
  const trans = m.id && m.agent_id ? ` · <a class="pm-tr" href="#/search/for?ledger=${encodeURIComponent(m.id)}">Transcript</a>` : "";
  const rep = e && e.final_report ? `<details class="pm-rep"><summary>Report${reportAgeHtml(e)}</summary>${copyBtnHtml("rep:" + e.id, e.final_report, "Copy report", "Copy report as Markdown", "cpb-rep")}<div class="md">${renderMarkdown(e.final_report, "pm" + e.id)}</div>${newerReplyHtml(e, "pm" + e.id)}</details>` : "";
  const html = `<li class="pfs-m pfs-${kind}" data-member="${escAttr(m.id || "")}"><div class="pfs-row"><a class="pm${a ? "" : " gone"}" href="${escAttr(t.hash)}" title="${escAttr(t.tip)}"><span class="pm-name">${esc(m.repo_name || "?")}/${esc(m.branch)}</span></a>${chip}${marks}</div>` +
    (sub ? `<div class="pfs-sub${kind === "failed" ? " bad" : held ? " held" : ""}" title="${escAttr(sub)}">${esc(sub)}</div>` : "") +
    `<div class="pm-detail">${esc(m.host || "")}${m.host && when ? " · " : ""}${esc(when)}${trans}${rep}</div></li>`;
  return { kind, stalled: !!stall, todos: tds.length, html };
}

// planAsk: "Ask the shepherd": its chat, with the input focused (on a phone the sheet closes, as it covers the input).
function planAsk(p) {
  const c = planCurrent(p);
  if (c.role !== "shepherd" || !c.agent) return;
  const aid = agentId(c.agent);
  const focus = () => {
    if (window.SP && !isDesktop() && window.SP.isOpen()) window.SP.toggle(false);
    const box = $("prompt-text");
    if (!box) return;
    box.focus();
    const sel = getSelection(), r = document.createRange();
    r.selectNodeContents(box); r.collapse(false); sel.removeAllRanges(); sel.addRange(r);
  };
  if (state.selected === aid && !plf.route) { focus(); return; }
  if (window.SP) window.SP.besideNext(aid, "plan", p.id);
  location.hash = agentHash(c.agent);
  const end = Date.now() + 3000;
  const wait = () => {
    if (state.selected === aid && $("prompt-text") && $("prompt-text").offsetParent) { focus(); return; }
    if (Date.now() < end) requestAnimationFrame(wait);
  };
  requestAnimationFrame(wait);
}

// planFocusDraw draws plan id into host (made once, then patched: the Page frame and a typed answer stay). ctx: who (a line
// under the title), gone (HTML: the agent has gone, with its transcript).
function planFocusDraw(host, id, ctx = {}, force) {
  if (!host) return;
  let s = host._pf;
  if (!s || s.id !== id || !host.querySelector(":scope > .pf")) {
    s = host._pf = { id, part: "", frameKey: "", ver: 0, sig: "" };
    host.innerHTML = `<div class="pf" data-plan="${escAttr(id)}"><div class="pf-hd"></div><div class="pf-part"></div></div>`;
  }
  host._pfCtx = ctx;
  if (!host._pfBound) { host._pfBound = true; planFocusBind(host); }
  const p = planById(id);
  const box = host.querySelector(".pf-part");
  if (!p) {
    host.querySelector(".pf-hd").replaceChildren();
    const html = ledger.on !== true ? srcWaitHtml(ledgerSrc) : `<div class="empty" role="status"><b>No plan ${esc(id)} here.</b><br>It may have been cleared, or it is on another hub.</div>`;
    if (box._html !== html) { box._html = html; box.innerHTML = html; s.part = ""; }
    return;
  }
  const part = pfPart.get(id) || planDefaultPart(p);
  patchHTML(host.querySelector(".pf-hd"), planHeadHtml(p, part, ctx));
  if (s.part !== part) { s.part = part; s.frameKey = ""; s.sig = ""; box._html = ""; box.replaceChildren(); box.dataset.part = part; }
  if (part === "page") planPagePart(box, p, s);
  else if (part === "decide") planDecidePart(box, p, s, force);
  else planSlicesPart(box, p);
}
function planFocusBind(host) {
  const redraw = () => planFocusDraw(host, host._pf.id, host._pfCtx);
  host.addEventListener("click", (ev) => {
    const tb = ev.target.closest("[data-pf-part]");
    if (tb) { pfPart.set(host._pf.id, tb.dataset.pfPart); redraw(); host.querySelector(`[data-pf-part="${tb.dataset.pfPart}"]`)?.focus({ preventScroll: true }); return; }
    if (ev.target.closest(".pf-reload")) { host._pf.ver = 0; redraw(); return; }
    if (ev.target.closest(".pf-ask")) { const p = planById(host._pf.id); if (p) planAsk(p); return; }
    if (ev.target.closest(".pf-dec")) onTodoClick(ev);
  });
  // The part tabs answer the arrows as a tab strip does.
  host.addEventListener("keydown", (ev) => {
    const tb = ev.target.closest && ev.target.closest("[data-pf-part]");
    if (!tb || (ev.key !== "ArrowRight" && ev.key !== "ArrowLeft")) return;
    ev.preventDefault(); ev.stopPropagation();
    const ks = ["page", "decide", "slices"], k = ks[(ks.indexOf(tb.dataset.pfPart) + (ev.key === "ArrowRight" ? 1 : 2)) % 3];
    pfPart.set(host._pf.id, k); redraw();
    host.querySelector(`[data-pf-part="${k}"]`)?.focus({ preventScroll: true });
  });
  host.addEventListener("input", (ev) => { if (ev.target.closest(".pf-dec")) onTodoInput(ev); });
  host.addEventListener("change", (ev) => { if (ev.target.closest(".pf-dec")) onTodoChange(ev); });
}

// planFocusChanged: the ledger, the To do list or the Pages list changed: the Plan tab and the full-screen view follow,
// and a #/plan/<id> waiting for them is taken up.
function planFocusChanged(force) {
  if (plf.mode === "wait" && parsePlanRoute() !== null) planRouteResolve();
  renderPlans();
  pgsPlanSync();
  renderPlanStrip();
  if (plf.route) renderPlanScreen(force);
  if (window.SP && window.SP.planChanged) window.SP.planChanged(force);
}

// #/plan/<id>: the plan's current agent with the Plan tab open; with that agent gone, the plan full screen, with its
// transcript. Taken up once the ledger and the agents are read.
function parsePlanRoute() {
  const m = location.hash.match(/^#\/plan\/([^/?]+)$/);
  if (!m) return null;
  try { return decodeURIComponent(m[1]); } catch { return m[1]; }
}
function planRouteResolve() {
  const id = parsePlanRoute();
  if (id === null) return false;
  const ready = ledger.on === true && !!agentsSrc.at;
  if (!ready && ledger.on !== false) { plf.id = id; plf.mode = "wait"; syncScreens(); return true; }
  const p = ready ? planById(id) : null;
  const c = p && planCurrent(p);
  if (c && c.agent) {
    plf.id = ""; plf.mode = "";
    const aid = agentId(c.agent);
    history.replaceState(null, "", agentHash(c.agent));
    syncScreens();
    if (window.SP) window.SP.besideNext(aid, "plan", p.id);
    if (state.selected === aid) { if (window.SP) window.SP.show("plan", p.id); } else openDetail(aid);
    return true;
  }
  // Gone, or no such plan: the full screen says which.
  plf.id = id; plf.mode = "gone";
  if (state.selected) closeDetail();
  if (isDesktop()) setView(null);
  syncScreens();
  return true;
}
function syncPlanScreen() {
  const el = $("planf");
  if (!el) return;
  const id = parsePlanRoute();
  if (id === null || id !== plf.id) { plf.id = ""; plf.mode = ""; }
  const on = !!plf.mode;
  const was = !el.hidden;
  plf.route = on;
  el.hidden = !on;
  if (!on) {
    clearInterval(plf.timer); plf.timer = null;
    if (was) { $("pf-body").replaceChildren(); $("pf-body")._pf = null; }
    return;
  }
  // The Page part reads the Pages list as often as the Pages screen does (a new version offers its reload).
  if (!plf.timer) plf.timer = setInterval(() => { if (!document.hidden && plf.route && (pgs.loaded || !srcDown(pagesSrc))) pagesLoad(); }, pollMs(20000, 1000));
  renderPlanScreen();
  if (!was) ($("pf-back").offsetParent ? $("pf-back") : $("pf-body")).focus({ preventScroll: true });
}
function renderPlanScreen(force) {
  if (!plf.route) return;
  const p = planById(plf.id), c = p && planCurrent(p);
  let gone = "";
  if (plf.mode === "gone" && c) {
    const who = c.name ? `${c.role === "shepherd" ? "The shepherd" : "The planner"} (${esc(c.name)})` : c.role === "shepherd" ? "The shepherd" : "The planner";
    gone = c.handoff
      ? `${who} is no longer running. <a class="pf-tr" href="#/search/for?ledger=${encodeURIComponent(c.handoff)}">Open its transcript</a>`
      : "No agent is writing this plan yet.";
  }
  planFocusDraw($("pf-body"), plf.id, { gone }, force);
}
function initPlanScreen() {
  $("d-planstrip").addEventListener("click", (ev) => {
    const b = ev.target.closest(".pls-open");
    if (b && window.SP) window.SP.show("plan", b.dataset.plan);
  });
  $("pf-back").addEventListener("click", () => vtLeave(location.pathname + location.search));
  $("planf").addEventListener("keydown", (ev) => {
    if (ev.key !== "Escape" || anotherLayerOpen() || /^(TEXTAREA|INPUT)$/.test(ev.target.tagName)) return;
    ev.stopPropagation();
    vtLeave(location.pathname + location.search);
  });
}


/* ---------- the to-do panel ---------- */
//
// Questions and decisions the user has to deal with, and follow-ups, that
// coordinators and workers put on the hub's to-do list (`comebye todo`).
// The panel sits at the top of the list on the phone; on a wide screen it is the
// To do page, in the main pane. Answering is the user's
// action here: the hub then tells the coordinator, who relays the words to
// the agent that waits. Every string comes from an agent (the question, the
// context, the links) and is escaped or sanitized; links must be http(s).

// One item is open at a time (an accordion). The open item, the answered
// group's fold and the drafts are the page's own state; drafts are kept in
// localStorage so an unsent answer survives a reload, and outlive an item
// that is closed or answered elsewhere until the user discards them.
const TODO_FOLDED_KEY = "comebye-todo-folded";
const TODO_DRAFTS_KEY = "comebye.todo.drafts";
const TODO_KIND = { decision: "decision", action: "for you", followup: "follow-up", release: "release", review: "review", approval: "approve" };
const todos = { on: null, items: [], open: 0, answered: 0, loadedAt: 0, inflight: false,
  openId: null, lastId: null, nxt: null, ansOpen: false, seen: new Map(), order: [], follow: false,
  drafts: loadTodoDrafts(), pend: new Overlay(),
  deep: null, deepId: null, deepHash: null, pin: null, notice: null };

const TODO_SELF_RE = new RegExp(`^#/todo/${TODO_ID_PAT}$`);
const TODO_LINK_RE = new RegExp(`^/#/(agent/[^\\s]+|pages/${PAGE_ID_PAT}|todo/${TODO_ID_PAT}|remove)$`);
function todoLinkHref(u) {
  u = u || "";
  if (TODO_SELF_RE.test(u)) return "/" + u; // same hub: opens in the app
  return /^https?:\/\//i.test(u) || TODO_LINK_RE.test(u) ? u : "";
}
const todoRepOpen = new Set(); // items whose "Full report" is expanded: a redraw keeps it
// The provenance chip: items the hub filed itself say so (and why).
const TODO_SOURCE = { "hub-quiet": "auto · quiet", "hub-blocked": "auto · blocked", "hub-question": "auto · question", "hub-report": "from report", "hub-sweep": "auto · sweep" };
function todoSrcChip(t) {
  const label = TODO_SOURCE[t.source];
  return (label ? `<span class="td-chip td-src" title="Filed by the hub, not by an agent or a person">${esc(label)}</span>` : "") +
    (t.suggested && t.state === "open" ? `<span class="td-chip td-sug" title="The hub guessed this from the agent's last message: keep it or dismiss it">suggested</span>` : "");
}

// A revised decision set (todo set create --replaces) names the set it replaced: a chip on the row, a link in the open card.
function todoReplChip(t, asLink) {
  const id = t.set && t.set.replaces;
  if (!id || !TODO_ID_RE.test(id)) return "";
  const tip = `This set revises ${id}: answers to decisions that did not change carried over`;
  return asLink ? `<a class="td-chip td-repl" href="#/todo/${id}" title="${escAttr(tip)}">replaces ${esc(id.slice(0, 6))}…</a>`
    : `<span class="td-chip td-repl" title="${escAttr(tip)}">replaces ${esc(id.slice(0, 6))}…</span>`;
}
// todoClosedNote: the read-only line of a closed item a deep link opened.
function todoClosedNote(t) {
  if (t.state === "superseded") return "Replaced by a revised set" + (t.set && t.set.superseded_by ? " (" + t.set.superseded_by + ")" : "") + ". Read only.";
  if (t.state === "dropped") return "Dropped" + (t.drop_reason ? ": " + t.drop_reason : "") + ". Read only.";
  if (t.state === "done") return todoSentTo(t) ? "Sent to " + todoSentTo(t) + ". Read only." : "Done. Read only.";
  return "Already answered. Read only.";
}
const todoClosed = (t) => t.state === "done" || t.state === "dropped" || t.state === "superseded";

// drafts: item id -> { text, q }; q is the question, for a draft whose item is gone.
function loadTodoDrafts() {
  const m = new Map();
  try {
    const d = JSON.parse(lsGet(TODO_DRAFTS_KEY) || "{}");
    for (const [id, v] of Object.entries(d || {})) {
      if (v && typeof v.text === "string" && v.text.trim()) m.set(id, { text: v.text, q: String(v.q || "") });
    }
  } catch {}
  return m;
}
function saveTodoDrafts() { lsSet(TODO_DRAFTS_KEY, JSON.stringify(Object.fromEntries(todos.drafts))); }
function todoDraft(id) { const d = todos.drafts.get(id); return d ? d.text : ""; }

async function loadTodos() {
  // No ledger here (it answered 503): no To do either. Not read yet: wait for it (todos.on stays unknown).
  if (ledger.on !== true) { if (ledger.on === false) { todos.on = false; renderTodos(); todoDeepResolve(); } return; }
  if (todos.inflight) return afterInflight(todos, loadTodos);
  todos.inflight = true;
  try {
    const d = await api("/api/todos");
    srcOk(todosSrc);
    todos.on = true;
    todos.items = (Array.isArray(d.todos) ? d.todos : []).map(setLay);
    todos.open = d.open | 0;
    todos.answered = d.answered | 0;
    // A done or dropped item a deep link opened is not in the list: keep it while it is the open one.
    if (todos.pin && todos.openId === todos.pin.id && !todos.items.some((x) => x.id === todos.pin.id)) todos.items.push(setLay(todos.pin));
    // A push this page approved or denied closes, and leaves the list: read it by itself while it is the open one, so its
    // card follows the push to the result.
    for (const id of [...pcStay]) {
      if (todos.items.some((x) => x.id === id)) continue;
      if (todos.openId !== id) { pcStay.delete(id); continue; }
      const j = await api("/api/todos/" + encodeURIComponent(id)).catch(() => null);
      if (j && j.todo && j.todo.id === id) todos.items.push(j.todo);
    }
    todoReapply();
  } catch (e) {
    if (e.status === 503 || e.status === 404) { todos.on = false; srcOk(todosSrc); }
    else srcFail(todosSrc, e);
    // Otherwise keep what we had: a failed poll should not make the panel blink.
  } finally {
    todos.inflight = false;
    todos.loadedAt = Date.now();
  }
  renderTodos();
  todoDeepResolve();
}

function todoCountText() {
  const p = [];
  if (todos.open) p.push(`${todos.open} open`);
  if (todos.answered) p.push(`${todos.answered} answered`);
  return p.join(" · ");
}

// Open items first; the answered ones wait in their own group at the bottom.
function todoOrder() {
  return todos.items.filter((t) => t.state === "open").concat(todos.items.filter((t) => t.state !== "open"));
}

// The next open item after id, in the order the list showed (wrapping to
// the top), or null when nothing else is open.
function todoNextOpen(id, order) {
  const open = todoOrder().filter((t) => t.state === "open" && t.id !== id).map((t) => t.id);
  const at = order.indexOf(id);
  for (let k = 1; k <= order.length; k++) {
    const x = order[(at + k + order.length) % order.length];
    if (open.includes(x)) return x;
  }
  return open[0] || null;
}

function todoOrphans() {
  if (todos.on !== true) return [];
  const ids = new Set(todos.items.map((t) => t.id));
  return [...todos.drafts].filter(([id, d]) => !ids.has(id) && d.text.trim());
}

function todoKeptHtml(id, text, label) {
  return `<div class="td-kept" data-kept="${escAttr(id)}"><div class="td-kept-h">${esc(label)}</div>
      <textarea class="td-kept-t" rows="2" readonly aria-label="Your unsent answer">${esc(text)}</textarea>
      <div class="td-acts"><button type="button" class="td-copy">Copy</button><button type="button" class="td-discard">Discard</button></div></div>`;
}

// todoRecommended finds the recommendation line ("I recommend ok 2",
// "Recommendation: **1**", "recommend 1+3", "recommend option 2": bold markers
// are fine) and returns the option numbers it names that exist.
function todoRecommended(lines, n) {
  for (const l0 of lines) {
    const l = String(l0).replace(/[*_`]/g, "");
    const NUMS = "(\\d+(?:\\s*(?:\\+|,|and|&)\\s*\\d+)*)";
    // "ok 1+2" anywhere after "recommend", or the number right after it.
    const m = new RegExp("recommend[^\\n]*?\\bok\\s+" + NUMS, "i").exec(l) ||
      new RegExp("recommend\\w*\\s*(?:[:=\\-\u2013\\u2014]|is)?\\s*(?:options?\\s+|choice\\s+|#\\s*)?" + NUMS, "i").exec(l);
    if (!m) continue;
    const nums = m[1].split(/\s*(?:\+|,|and|&)\s*/).map(Number).filter((x) => x >= 1 && x <= n);
    if (nums.length) return nums;
  }
  return [];
}
// Choices a question offers: the numbered list in its context ("1. **Mint a key** ..."),
// 2 to 9 items counted from 1. rec holds the numbers a "recommend... ok 1+2" line names.
function todoOptions(ctx) {
  const lines = String(ctx || "").split("\n");
  let opts = [];
  let inCode = false;
  for (const l of lines) {
    if (/^\s*```/.test(l)) { inCode = !inCode; continue; }
    const m = !inCode && /^ {0,3}(\d{1,2})[.)]\s+(.+)$/.exec(l);
    if (!m) continue;
    const n = Number(m[1]);
    if (n === 1) opts = [];
    if (n !== opts.length + 1) continue;
    const b = /\*\*([^*]+)\*\*/.exec(m[2]);
    let label = (b ? b[1] : m[2]).replace(/[*_`~]/g, "").replace(/\[([^\]]*)\]\([^)]*\)/g, "$1").trim().replace(/[.:;,]+$/, "");
    if (label.length > 42) label = label.slice(0, 40).trimEnd() + "…";
    opts.push({ n, label });
  }
  if (opts.length < 2 || opts.length > 9) return { opts: [], rec: [] };
  const rec = todoRecommended(lines, opts.length);
  return { opts, rec };
}
// The choices of an item: its options and recommend fields when it has them
// (2 to 9), else whatever the context's Markdown list yields.
function todoItemOptions(t) {
  const o = t && t.options;
  if (Array.isArray(o) && o.length >= 2 && o.length <= 9) {
    const opts = o.map((x, i) => {
      let label = String((x && x.label) || "").replace(/[*_`~]/g, "").trim();
      if (label.length > 42) label = label.slice(0, 40).trimEnd() + "…";
      // lands: the plan slices choosing it lets the shepherd land (shown on the button).
      const lands = Array.isArray(x && x.lands) ? x.lands.map(String).slice(0, 5) : [];
      return { n: i + 1, label, detail: String((x && x.detail) || ""), lands };
    });
    const rec = [...new Set((Array.isArray(t.recommend) ? t.recommend : []).map(Number))].filter((n) => n >= 1 && n <= opts.length).sort((a, b) => a - b);
    return { opts, rec };
  }
  return todoOptions(t && t.context);
}
// The numbers picked in an answer box that holds "ok 1+2".
function todoPicked(text) {
  const m = /^\s*ok\s+(\d+(?:\+\d+)*)\s*$/i.exec(text || "");
  return m ? m[1].split("+").map(Number) : [];
}
function todoOptsHtml(t) {
  const { opts, rec } = todoItemOptions(t);
  if (!opts.length) return "";
  const picked = todoPicked(todoDraft(t.id));
  return `<div class="td-opts" role="group" aria-label="Choices">` + opts.map((o) =>
    `<button type="button" class="td-opt${rec.includes(o.n) ? " rec" : ""}${picked.includes(o.n) ? " on" : ""}" data-n="${o.n}" aria-pressed="${picked.includes(o.n)}" title="${escAttr(o.detail ? `${o.detail} (sends “ok ${o.n}” now; Shift-click to combine choices first)` : `Sends “ok ${o.n}” now (Shift-click to combine choices first)`)}"><kbd>${o.n}</kbd><span>${esc(o.label)}${o.lands && o.lands.length ? ` · lands ${esc(o.lands.join(", "))}` : ""}</span></button>`).join("") +
    (rec.length ? `<button type="button" class="td-opt td-rec" data-fill="ok ${rec.join("+")}" title="Sends “ok ${rec.join("+")}” now"><span>Send the recommendation: ok ${rec.join("+")}</span></button>` : "") + `<span class="td-opts-hint">Click a choice to send it · Shift-click to combine, then Answer</span></div>`;
}
function todoSyncOpts(item, text) {
  const picked = todoPicked(text);
  item.querySelectorAll(".td-opt[data-n]").forEach((b) => {
    const on = picked.includes(Number(b.dataset.n));
    b.classList.toggle("on", on);
    b.setAttribute("aria-pressed", String(on));
  });
}
// True while a Shift+digit key adds a pick: the keys stay with the list, not the box.
let todoKeyPick = false;
// Puts text in an item's answer box as if typed, and leaves the cursor there.
function todoFill(item, text, focus = !todoKeyPick) {
  const box = item.querySelector(".td-text");
  if (!box) return;
  box.value = text;
  box.dispatchEvent(new Event("input", { bubbles: true }));
  if (focus) box.focus({ preventScroll: true });
  box.setSelectionRange(box.value.length, box.value.length);
}

// ---- risk chips (t.risk, internal/server/reportfields.go: TodoRisk) ----
// A question that asks the user to land a worker's work shows the worker's own view of the risk (from `comebye report
// --fields`) as chips, said to be its view, and beside it what the hub counts itself from git (its hub check of the
// handoff). A report with no risk part says "risk not stated", never "low".
const RISK_KINDS = [["undo", "undo"], ["blast_radius", "blast radius"], ["new_dependencies", "new dependencies"], ["production", "production"], ["sensitive_data", "sensitive data"]];
const RISK_LEVELS = ["low", "medium", "high"];
function todoRiskHtml(r) {
  const st = r.stated;
  let chips, whys = "";
  if (!st) chips = `<span class="rk-chip rk-none">risk not stated</span>`;
  else {
    chips = RISK_KINDS.map(([k, label]) => {
      const it = st[k];
      const lv = it && RISK_LEVELS.includes(it.level) ? it.level : "";
      return lv ? `<span class="rk-chip rk-${lv}" title="${escAttr(it.why || "")}">${esc(label)} <b>${esc(lv)}</b></span>` : `<span class="rk-chip rk-none">${esc(label)}: not stated</span>`;
    }).join("");
    whys = `<ul class="rk-why">${RISK_KINDS.filter(([k]) => st[k] && st[k].why).map(([k, label]) => `<li><span>${esc(label)}:</span> ${esc(st[k].why)}</li>`).join("")}</ul>`;
  }
  return `<div class="td-risk" role="group" aria-label="Risk of landing">
      <div class="rk-h">Risk <span class="rk-src">the worker's own view</span></div>
      <div class="rk-chips">${chips}</div>${whys}
      ${r.handoff ? `<div class="rk-hub" data-hc="${escAttr(r.handoff)}">${riskCountsHtml(hubChk.get(r.handoff))}</div>` : ""}</div>`;
}
// What the hub counted itself in the handoff's change, from its hub check.
function riskCountsHtml(c) {
  const h = c && c.data;
  const head = `<span class="rk-src">hub-counted</span> `;
  if (!h) return head + (c ? "could not count" : "counting…");
  const n = h.counts;
  if (!n) return head + esc(h.note || "no change to count");
  const plural = (k, w) => `${k} ${w}${k === 1 ? "" : "s"}`;
  return head + `<span class="rk-n">${esc(plural(n.files_changed, "file"))} changed</span> · <span class="rk-n">+${n.insertions} −${n.deletions}</span> · <span class="rk-n">${esc(plural(n.commits, "commit"))}</span>`;
}
function fillRiskCounts(root) {
  for (const el of root.querySelectorAll(".rk-hub[data-hc]")) {
    const id = el.dataset.hc;
    const c = hubChk.get(id);
    if (c && (c.busy || Date.now() - c.at < 60000)) continue;
    hubChk.set(id, { ...c, busy: true });
    api(`/api/ledger/${encodeURIComponent(id)}/hubcheck`)
      .then((data) => hubChk.set(id, { at: Date.now(), data }))
      .catch(() => hubChk.set(id, { at: Date.now(), data: c && c.data }))
      .finally(() => {
        for (const x of document.querySelectorAll(`.rk-hub[data-hc="${CSS.escape(id)}"]`)) x.innerHTML = riskCountsHtml(hubChk.get(id));
        showHubChk(id);
      });
  }
}

// pfx keeps element ids apart: the same item is drawn in the phone card
// and on the desktop page.
// ---- review cards (kind "review", internal/server/review.go) ----
// A review is about a Page version: the card shows the hub's thumbnail of it, what to try, and two buttons. Looks good
// closes the item at once and the hub holds the message to the worker for the Undo window (review.verdict.undo_until,
// the hub's clock, not a timer here); Needs changes takes a note and a kind and files a Fix item.
const REVIEW_KINDS = [["fix", "Fix: it is wrong"], ["idea", "Idea for later"], ["looks_off", "Looks off"]];
todos.rv = new Map();      // item id -> { kind } while the Needs changes note is open
todos.rvBusy = new Set();  // item ids whose verdict is on the wire
function todoIsReview(t) { return t.kind === "review" && !!t.page; }
function reviewThumbHtml(t) {
  const p = t.page, sc = pgsScheme(), have = p.thumbs || [];
  const use = have.includes(sc) ? sc : have[0];
  const src = use && p.thumb_url ? p.thumb_url.replace("{scheme}", use) : "";
  const href = todoLinkHref(p.url);
  const pic = src ? `<img class="rv-img" src="${escAttr(src)}" alt="" decoding="async" loading="lazy">` : `<span class="rv-nopic">No preview yet</span>`;
  const title = esc(p.title || p.id);
  const tag = href ? `a href="${escAttr(href)}" title="Open the demo"` : "div";
  return `<div class="rv-page"><${tag} class="rv-thumb${src ? " has-img" : ""}">${pic}</${href ? "a" : "div"}>
      <div class="rv-pinfo"><b class="rv-ptitle">${title}</b><span class="rv-pver">v${p.version}${p.by ? ` · by ${esc(p.by)}` : ""}</span>${href ? `<a class="rv-open" href="${escAttr(href)}">Open demo ↗</a>` : ""}</div></div>`;
}
// Where the verdict goes, in words (the hub's rule: the publisher if its pane is in the fleet, else a coordinator).
function reviewRouteLine(t) {
  const p = t.page, ag = p.agent && agentById(p.agent);
  const who = p.by || "the worker";
  return ag
    ? `Goes to ${esc(who)}, who is still running. If that worker is gone, it goes to the coordinator.`
    : `${esc(who)} is no longer running, so this goes to the coordinator.`;
}
function reviewDoneHtml(t) {
  const rv = t.review || {}, v = rv.verdict, r = rv.route;
  if (!v) return "";
  let line = "";
  if (r) {
    const to = r.name ? esc(r.name) : "the " + esc(r.via || "coordinator");
    line = r.state === "sent" ? `Told ${to}.` : r.state === "expired" ? "Nobody could be told. The verdict is on record." : "Telling " + (r.name ? to : "the worker or the coordinator") + " when the Undo time ends.";
  }
  const fix = rv.fix_id ? ` A Fix item (${esc(rv.fix_id)}) is filed for the coordinator.` : "";
  return `<div class="rv-done">${line}${fix}</div>`;
}
const RV_CHAT_TITLE = "Start a read-only chat with a helper that has read this Page";
function reviewBarHtml(t) {
  if (t.page && !pgsChatOff.has(t.page.id)) setTimeout(() => pgsChatGate(t.page.id), 0); // asked once per Page; a refused kind greys the button
  const st = todos.rv.get(t.id), busy = todos.rvBusy.has(t.id) ? " disabled" : "";
  const stale = t.review && t.review.stale ? `<div class="rv-stale">Waiting for 3 days or more.</div>` : "";
  const kinds = st ? `<div class="rv-note"><div class="seg sm rv-kinds" role="group" aria-label="What kind of note">${REVIEW_KINDS.map(([k, l]) => `<button type="button" class="rv-kind" data-k="${k}" aria-pressed="${st.kind === k}">${esc(l)}</button>`).join("")}</div>
      <textarea class="td-text rv-text" id="rv-note-${escAttr(t.id)}" rows="3" maxlength="4000" placeholder="What should change? (optional)" aria-label="Note for the worker">${esc(todoDraft(t.id))}</textarea>
      <div class="td-acts"><button type="button" class="rv-send"${busy}>Send: Needs changes</button><button type="button" class="rv-cancel">Cancel</button></div></div>` : "";
  return `<div class="td-form rv-bar">${stale}
      <div class="rv-btns"><button type="button" class="btn primary rv-good"${busy} title="Closes the item. You can undo for a few seconds. Key: 1"><kbd>1</kbd> ✓ Looks good</button><button type="button" class="btn warn rv-chg" aria-expanded="${!!st}"${busy} title="Add a note and file a Fix item. Key: 2"><kbd>2</kbd> ✎ Needs changes</button><span class="rv-chatrow"><button type="button" class="btn rv-chat" data-page="${escAttr(t.page.id)}"${busy}${pgs.chatBusy ? ' aria-busy="true"' : ""}${pgsChatOff.get(t.page.id) ? ` aria-disabled="true" title="${escAttr(pgsChatOff.get(t.page.id))}"` : ` title="${RV_CHAT_TITLE}"`}>💬 Chat about this</button><button type="button" class="btn rv-chatpick" data-page="${escAttr(t.page.id)}"${busy} aria-label="Chat with another agent" title="Pick the host, agent and model for the chat">▾</button></span></div>
      ${kinds}
      <div class="rv-foot"><div class="rv-route">${reviewRouteLine(t)}</div><div class="td-acts">${todoOpenBtn(t)}<button type="button" class="td-drop">Drop</button></div></div></div>`;
}

// reviewVerdict sends the verdict. The hub closes the item and holds the message to the worker until the Undo window
// ends, so Undo is a second request inside that window; the toast counts down to review.verdict.undo_until.
async function reviewVerdict(id, verdict, item) {
  const t = todos.items.find((x) => x.id === id);
  if (!t || t.state !== "open" || todos.rvBusy.has(id)) return;
  if (hubBlocked()) return;
  const box = item && item.querySelector(".rv-text");
  const st = todos.rv.get(id);
  const note = rsJoin(t, box ? box.value.trim() : todoDraft(id).trim(), RS_LIMIT.note);
  if (note === null) return;
  const body = { verdict, note };
  if (verdict === "changes") body.kind = (st && st.kind) || "fix";
  const next = todoNextOpen(id, todoOrder().map((x) => x.id));
  const hadFocus = todoHasFocus();
  todos.rvBusy.add(id);
  renderTodos(true);
  let r;
  try {
    r = await api(`/api/todos/${encodeURIComponent(id)}/verdict`, { method: "POST", body: JSON.stringify(body) });
  } catch (e) {
    todos.rvBusy.delete(id);
    renderTodos(true);
    toast("Not sent: " + e.message, true);
    return;
  }
  todos.rvBusy.delete(id);
  todos.rv.delete(id);
  todos.drafts.delete(id); saveTodoDrafts();
  rsNotesSent(t);
  if (todos.openId === id) { todos.openId = next; if (next) todos.lastId = next; todos.follow = hadFocus; }
  const i = todos.items.findIndex((x) => x.id === id);
  if (i >= 0 && r && r.todo) todos.items[i] = r.todo;
  todos.loadedAt = 0;
  const done = r && r.todo, until = done && done.review && done.review.verdict && done.review.verdict.undo_until ? Date.parse(done.review.verdict.undo_until) : NaN;
  if (verdict === "good" && !Number.isNaN(until) && until > Date.now()) {
    flushChoiceUndo();
    toastAction("Looks good. The worker is told in a moment", "Undo", () => reviewUndo(id), until - Date.now());
  } else {
    toast(verdict === "good" ? "Looks good" : "Needs changes sent. A Fix item is filed.");
  }
  await loadTodos();
}
async function reviewUndo(id) {
  try {
    await api(`/api/todos/${encodeURIComponent(id)}/undo`, { method: "POST", body: "{}" });
    toast("Taken back. The review is open again.");
    todos.openId = id; todos.lastId = id;
  } catch (e) {
    toast("Too late to undo: " + e.message, true);
  }
  todos.loadedAt = 0;
  await loadTodos();
}

// ---- split review mode (issue #17, slice 3b) ----
// An item about a Page (a review, or a decision set from a report) opens with the Page beside it: the Page in a frame on
// the left, the item's own panel (the verdict, the decisions or the answer box) on the right. On a phone the two are
// tabs of one full-screen card. The frame opens the version the item was filed with (t.page.version). The Pages
// comments strip and tray (pgc*) work on that frame, and what the user selected and noted goes with the answer: into
// the verdict's note, the answer's text or the set's submit. On the desktop the card covers the To do page; the open
// item is still todos.openId, so j and k step through the items and Escape closes it (see onTodoKey).
const rs = { el: null, key: "", tab: "page", sig: "", loading: false };
const RS_LIMIT = { note: 1900, answer: 3800 }; // bytes: the hub cuts a verdict note at 2 KiB and an answer at 4 KiB
function rsWants(t) { return !!t && !!t.page && todos.on === true && (!isDesktop() || state.view === "todo"); }
function rsItem() { const t = todos.openId && todos.items.find((x) => x.id === todos.openId); return rsWants(t) ? t : null; }
function rsActive() { return !!rs.el && !rs.el.hidden; }

// The comments the user selected on this item's Page version and has not sent yet.
function rsNotes(t) {
  if (!t || !t.page || pgc.id !== t.page.id || pgc.ver !== t.page.version) return [];
  return pgcItems();
}
function rsNotesText(t) {
  const n = rsNotes(t);
  if (!n.length) return "";
  const q = (x) => (x.length > 90 ? x.slice(0, 89) + "…" : x);
  return `On the Page (v${t.page.version}):\n` + n.map((c) => `- “${q(c.quote)}”: ${c.note}`).join("\n");
}
const rsBytes = (x) => new TextEncoder().encode(x).length;
// withNotes joins the typed text and the Page notes; null (and a toast) when they will not fit.
function rsJoin(t, typed, limit) {
  const n = rsNotesText(t);
  const all = typed && n ? typed + "\n\n" + n : typed || n;
  if (rsBytes(all) > limit) { toast("Too long to send with the answer: shorten the notes, or send the comments on their own from the Page.", true); return null; }
  return all;
}
function rsNotesSent(t) {
  if (!t || !t.page || pgc.id !== t.page.id) return;
  pgc.drafts.delete(pgcKey());
  pgcRender();
}
function rsNotesHtml(t) {
  const n = rsNotes(t).length;
  return `<div class="rs-notes" id="rs-notes"${n ? "" : " hidden"}>${n ? `${n} comment${n === 1 ? "" : "s"} on the Page ${n === 1 ? "goes" : "go"} with your answer.` : ""}</div>`;
}
// Called when the comments change: refresh the line in the side panel without a redraw.
function rsNotesRefresh() {
  const el = $("rs-notes"), t = rsItem();
  if (!el || !t) return;
  const n = rsNotes(t).length;
  el.hidden = !n;
  el.textContent = n ? `${n} comment${n === 1 ? "" : "s"} on the Page ${n === 1 ? "goes" : "go"} with your answer.` : "";
  const tab = rs.el && rs.el.querySelector('[data-rs-tab="decide"] .rs-n');
  if (tab) { tab.hidden = !n; tab.textContent = String(n); }
}

function rsEnsure() {
  if (rs.el) return rs.el;
  const el = document.createElement("div");
  el.id = "rs"; el.className = "rs"; el.hidden = true;
  el.setAttribute("role", "region"); el.setAttribute("aria-label", "Review with the Page");
  el.addEventListener("click", (ev) => {
    if (ev.target.closest(".rs-back")) { todoCollapse(); return; }
    const tb = ev.target.closest("[data-rs-tab]");
    if (tb) { rs.tab = tb.dataset.rsTab; el.dataset.tab = rs.tab; for (const b of el.querySelectorAll("[data-rs-tab]")) b.setAttribute("aria-pressed", String(b === tb)); return; }
    onTodoClick(ev);
  });
  el.addEventListener("input", onTodoInput);
  el.addEventListener("change", onTodoChange);
  rs.el = el;
  return el;
}

// leave: the app is going somewhere else (a page, an agent), so the history entry the split pushed becomes an ordinary one
// (replaceState) instead of being popped: a history.back() here would run after the navigation's own pushState and undo it.
function rsTeardown(leave) {
  if (!rs.el) return;
  if (!rs.el.hidden) {
    rs.el.hidden = true; rs.el.replaceChildren(); rs.key = ""; rs.sig = ""; pgc.split = false;
    if (window.SP) window.SP.pageRefocus(); // the comments were the split's: back to the side panel's page, if it shows one
    if (history.state && history.state.rs) { // the entry the split pushed
      if (leave) history.replaceState(null, "", location.href); else history.back();
    }
  }
}
// rsLeave closes the split because something else is opening (an agent, another page). The item is closed too, so coming back to
// the list does not put the split up again; the unsent answer and notes stay (todoDraft, the Page comments).
function rsLeave() {
  if (!rsActive()) return;
  if (todos.openId) todos.lastId = todos.openId;
  todos.openId = null;
  rsTeardown(true);
}
// On a phone the split sits under the app's header, so the header's buttons (commands, search, the fleet menu) stay reachable.
function rsPlace() {
  if (!rs.el) return;
  const h = !isDesktop() && document.querySelector("#list > header");
  // Below 1100px the header is a thin band with the capsules floating under it (index.html "Floating chrome"): under them.
  let y = h ? h.getBoundingClientRect().bottom : 0;
  if (h && floatMq.matches) for (const c of h.querySelectorAll(":scope > .fc-cap")) y = Math.max(y, c.getBoundingClientRect().bottom + 6);
  rs.el.style.top = h ? Math.max(0, Math.round(y)) + "px" : "";
}
// The split pushes one history entry when it opens, so the phone's Back closes it (route() calls this). Stepping to another
// item with j and k keeps the one entry.
function syncSplit() {
  if (rsActive() && !(history.state && history.state.rs)) todoCollapse();
}

function renderSplit(force) {
  const t = rsItem();
  if (!t) { rsTeardown(); return; }
  const el = rsEnsure(), p = t.page, ver = p.version, key = p.id + "/" + ver;
  const host = isDesktop() ? $("p-todo") : document.body;
  if (el.parentElement !== host) { host.append(el); rs.key = ""; }
  el.classList.toggle("on-phone", !isDesktop());
  rsPlace();
  if (!pgs.loaded) {
    // pgs.pagesUrl (a separate origin for pages, if any) comes with the Pages list.
    // A failed read is not tried again by itself (Try again does): no loop of requests to a hub that is not answering.
    if (!rs.loading && !srcDown(pagesSrc)) { rs.loading = true; pagesLoad().finally(() => { rs.loading = false; renderSplit(true); }); }
    if (el.hidden && !(history.state && history.state.rs)) history.pushState({ rs: true }, "", location.href); // Back closes it even while the Pages load
    const w = `<div class="pgs-pick">${srcWaitHtml(pagesSrc)}</div>`;
    if (el.hidden || el._wait !== w) { el._wait = w; el.innerHTML = w; }
    el.hidden = false; rs.key = "";
    rsPlace();
    return;
  }
  const first = el.hidden || rs.key !== key;
  if (first) {
    if (!(history.state && history.state.rs)) history.pushState({ rs: true }, "", location.href);
    el.hidden = false;
    rs.key = key; rs.sig = "";
    el.dataset.tab = rs.tab;
    const href = todoLinkHref(p.url);
    const title = esc(p.title || p.id);
    el.innerHTML = `<div class="rs-bar">
        <button type="button" class="rs-back btn sm" aria-label="Back to the list" title="Back to the list (Esc)"><svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true"><path d="m15 5-7 7 7 7" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg><span class="rs-backt">To do</span></button>
        <h2 class="rs-title">${title}</h2><span class="pgs-pill">v${ver}</span>
        ${href ? `<a class="rs-open" href="${escAttr(href)}" target="_blank" rel="noopener" title="Open the Page on its own">Open ↗</a>` : ""}
        <span class="seg sm rs-tabs" role="group" aria-label="Show"><button type="button" data-rs-tab="page" aria-pressed="${rs.tab === "page"}">Page</button><button type="button" data-rs-tab="decide" aria-pressed="${rs.tab === "decide"}">${esc(t.set ? "Decide" : t.kind === "review" ? "Verdict" : "Answer")}<span class="rs-n" hidden></span></button></span>
      </div>
      <div class="rs-cols"><section class="rs-page" aria-label="The Page"><div class="pgs-sel" id="pgs-sel" hidden></div><div class="rs-body">${pageFrameHtml(p, ver)}<aside class="pgs-tray" id="pgs-tray" aria-label="Comments" hidden></aside></div></section>
        <section class="rs-side" id="rs-side" aria-label="${escAttr(TODO_KIND[t.kind] || "item")}"></section></div>`;
    pageFrameWire(el);
    pgcOpen(p, ver, true);
  }
  const side = $("rs-side");
  const typing = side.contains(document.activeElement) && /^(TEXTAREA|INPUT)$/.test(document.activeElement.tagName);
  const sig = JSON.stringify([t, todos.rv.get(t.id), todos.rvBusy.has(t.id), todoDraft(t.id), todos.pend.busy(t.id), [...(todos.setBusy.has(t.id) ? [1] : [])], todos.setStep.get(t.id), [...todos.setOther], pgsScheme(), rs.tab, todoRepSig()]);
  if (first || force === true || (sig !== rs.sig && !typing)) {
    rs.sig = sig;
    todoPaint(side, todoItemHtml(t, "rs", true));
    rsNotesRefresh();
  }
}

// A thumbnail that fails to load gives way to the placeholder.
document.addEventListener("error", (ev) => {
  const im = ev.target;
  if (!im || !im.classList || !im.classList.contains("rv-img")) return;
  const box = im.parentElement;
  im.replaceWith(Object.assign(document.createElement("span"), { className: "rv-nopic", textContent: "No preview yet" }));
  if (box) box.classList.remove("has-img");
}, true);

// The agent an item is about, for its "Open session" button: the one it is waiting on, else the one that filed it, else the one
// running the handoff it links to. null when the item names none. live is the agent in the fleet now (not one that has gone,
// or that a restarted host has replaced); why is the plain reason there is no session to open.
function todoSessionAgent(t) {
  const cands = [];
  const add = (id, name) => { if (id && !cands.some((c) => c.id === id)) cands.push({ id, name: name || "" }); };
  if (t.waiting && t.waiting.id && !t.waiting.gone) add(t.waiting.id, t.waiting.name);
  add(t.created_by_id, t.created_by);
  for (const l of t.links || []) {
    const e = l.handoff ? (ledger.entries || []).find((x) => x.id === l.handoff) : null;
    if (e && e.agent_id) add(e.agent_id, e.name || e.branch);
  }
  if (!cands.length) return t.waiting && t.waiting.id ? { id: t.waiting.id, name: t.waiting.name || "", live: false, why: `${t.waiting.name || "The agent"} is no longer running, so there is no session to open.` } : null;
  const c = cands.find((x) => agentById(x.id));
  if (c) return { id: c.id, name: c.name, live: true, why: "" };
  return { ...cands[0], live: false, why: `${cands[0].name || "The agent"} is no longer running, so there is no session to open.` };
}
// todoAgentRef: where an agent's link on a to-do leads: its session while it runs, else its transcript (handoff, the work it did
// on this item, else its latest one). parked (its pane closed, it resumes later) is neither: the name stays plain.
function todoAgentRef(id, name, gone, handoff, parked) {
  const a = !gone ? agentById(id) : null;
  name = name || (a && a.name) || id;
  if (a) return { id, name, live: true, hash: agentHash(a) };
  if (parked) return { id, name, live: false, parked: true };
  return { id, name, live: false, hash: handoff ? "#/search/for?ledger=" + encodeURIComponent(handoff) : rcWorkHash(id) };
}
// todoAgents: the agents a to-do names, one link each: the agent it waits on, else the one that proposed it (proposed_by,
// proposer.go: the agent that filed it, or the worker whose report, question or held-back send the hub filed it for). Both
// only when they differ (a coordinator's item that waits on a worker, a worker's that waits on the coordinator).
function todoAgents(t) {
  const w = t.waiting && t.waiting.id ? t.waiting : null, p = t.proposed_by && t.proposed_by.id ? t.proposed_by : null;
  const out = [];
  if (w) out.push({ role: "Waiting", ref: todoAgentRef(w.id, w.name, w.gone, p && p.id === w.id ? p.handoff : "", w.parked) });
  if (p && (!w || p.id !== w.id)) out.push({ role: "From", ref: todoAgentRef(p.id, p.name, p.gone, p.handoff) });
  return out;
}
// todoAgentLinkHtml: one agent's link. A running agent's opens its session with the prompt focused, as "Open session" does; a
// gone one's opens its transcript and says so; a parked one's name is plain, with its chip.
function todoAgentLinkHtml(e, label) {
  const r = e.ref, txt = esc(r.name), pre = esc(label);
  if (r.parked) return `${pre}<span class="td-alink parked">${txt}</span> <span class="chip teal" title="Its pane is closed. Whatever is sent to it waits and is delivered when it is resumed.">parked</span>`;
  const why = e.role === "From" ? "proposed this item" : "is the agent this item waits on";
  return r.live
    ? `${pre}<a class="td-alink" data-role="${e.role}" href="${escAttr(r.hash)}" data-agent="${escAttr(r.id)}" title="${escAttr(`${r.name} ${why}: open its session to read it and type to it`)}">${txt} ↗</a>`
    : `${pre}<a class="td-alink gone" data-role="${e.role}" href="${escAttr(r.hash)}" title="${escAttr(`${r.name} ${why} and is no longer running: open its transcript`)}">${txt}<span class="td-fgone"> · gone, open transcript</span></a>`;
}
// The button: it opens that agent's session with the prompt box focused, and leaves the item as it is. With no live agent it is
// greyed (still reachable by keyboard, so its reason can be read) and says why.
function todoOpenBtn(t) {
  // A set that names a plan opens the plan instead (#151): the planner's chat with the Plan tab, its Page beside the set.
  const pid = t.set && t.set.plan;
  if (pid) return `<button type="button" class="td-open td-plan" data-plan="${escAttr(pid)}" title="${escAttr("Open the plan" + (planById(pid) ? " “" + planById(pid).title + "”" : "") + ": its Page, this set and its slices, beside the planner's chat. This item stays open.")}">Open plan</button>`;
  const s = todoSessionAgent(t);
  if (!s) return "";
  return s.live
    ? `<button type="button" class="td-open" data-agent="${escAttr(s.id)}" title="${escAttr(`Open ${s.name || "the agent"}'s session to read it and type to it. This item stays open.`)}">Open session</button>`
    : `<button type="button" class="td-open" aria-disabled="true" data-why="${escAttr(s.why)}" title="${escAttr(s.why)}">Open session</button>`;
}
// todoOpenSession: the same view as opening the agent from the list, then the prompt box.
function todoOpenSession(btn) {
  if (btn.dataset.plan) { openPlan(btn.dataset.plan); return; }
  if (btn.getAttribute("aria-disabled") === "true") { toast(btn.dataset.why || "That agent is no longer running.", true); return; }
  const id = btn.dataset.agent;
  if (!agentById(id)) { toast("That agent is no longer running, so there is no session to open.", true); return; }
  rsLeave(); // the split's history entry must not be popped after the agent route is pushed
  openDetail(id);
  requestAnimationFrame(() => { const p = $("prompt-text"); if (p && p.offsetParent) p.focus(); });
}

// mainCoordinatorRole: the hub's role for the main coordinator ({id, role}), or null with no coordinator at all. The hub marks
// one main (liveRoles falls back to the first live one when none is marked); a role can outlive its agent.
function mainCoordinatorRole() {
  const cs = [...ledger.roles].filter(([, r]) => r && r.role === "coordinator");
  const m = cs.find(([, r]) => r.main) || cs.find(([id]) => agentById(id)) || cs[0];
  return m ? { id: m[0], name: m[1].name || "" } : null;
}
// openMainCoordinator (`g c`): the main coordinator's session, as clicking its row does, with the prompt focused. A new history
// entry (openDetail pushes), so Back returns to where you were. With the main coordinator gone it says so and stays put.
function openMainCoordinator() {
  const m = mainCoordinatorRole();
  if (!m) { toast("No coordinator is running", true); return; }
  if (!agentById(m.id)) { toast(`The main coordinator${m.name ? " (" + m.name + ")" : ""} is no longer running`, true); return; }
  rsLeave();
  openDetail(m.id);
  requestAnimationFrame(() => { const p = $("prompt-text"); if (p && p.offsetParent) p.focus(); });
}

// The hub's own relay of an answer (relay.go): a closed item it relayed says where the answer went,
// so "done" does not read as an answer that was dropped.
function todoSentTo(t) {
  const r = t.relay;
  return r && r.state === "delivered" && t.state === "done" ? r.to || (t.waiting && (t.waiting.name || t.waiting.id)) || "the agent" : "";
}
function todoStateChip(t) {
  if (t.push && t.approval) return pcChip(t);
  const to = todoSentTo(t);
  if (to) return `<span class="td-chip st-answered" title="The hub typed your answer into ${escAttr(to)}'s pane">${esc("Sent to " + to)}</span>`;
  if (t.state === "superseded") return `<span class="td-chip td-repl" title="A revised set replaced this one">superseded</span>`;
  return `<span class="td-chip st-answered">${esc(t.state === "open" ? "answered" : t.state)}</span>`;
}
function todoRelayNote(t) {
  const r = t.relay;
  if (!r) return "";
  const at = Date.parse(r.at), ago = Number.isNaN(at) ? "" : ` ${fmtAgo(at)} ago`;
  if (todoSentTo(t)) return `Sent to ${todoSentTo(t)} by the hub${ago}${r.notice ? `; it reached the agent's transcript (notice ${r.notice})` : ""}.`;
  if (r.state === "queued" && t.state === "answered") return "Queued by the hub: it is typed when the agent can take it.";
  if (r.state === "gaveup" && t.state === "answered") return "The hub could not pass it on; the coordinator relays it.";
  return "";
}

// asPanel: only the panel, for the split review mode's side (the Page is beside it, so no row and no thumbnail).
function todoItemHtml(t, pfx, asPanel) {
  const at = Date.parse(t.created_at);
  // While the list is old its ages stop counting: "at 14:02", not a "7m" that moves on an answer that is not live.
  const old = srcStale(todosSrc);
  const age = Number.isNaN(at) ? "" : old ? frozenAt(at) : fmtAgo(at);
  const who = t.waiting ? t.waiting.name || t.waiting.id : "";
  const open = asPanel || todos.openId === t.id;
  const inSplit = !asPanel && rsWants(t); // the panel is in the split view, not under the row
  const ans = t.state !== "open";
  const draft = todoDraft(t.id).trim() !== "";
  const rid = `${pfx}-row-${t.id}`, pid = `${pfx}-panel-${t.id}`;
  const chips = `<span class="td-chip td-draft"${draft ? "" : " hidden"}>draft</span>` + todoSrcChip(t) + todoReplChip(t, false) +
    (ans ? todoStateChip(t) : `<span class="td-chip st-open">open</span>`) +
    (todos.pend.busy(t.id) ? `<span class="td-chip st-sending">sending…</span>` : "") +
    (t.kind === "review" && !ans && t.review && t.review.stale ? `<span class="td-chip st-warn" title="Open for 3 days or more">stale</span>` : "");
  let panel = "";
  if (open && !inSplit) {
    const ags = todoAgents(t);
    const meta = [...ags.map((e) => todoAgentLinkHtml(e, e.role === "Waiting" ? "waiting: " : "from ")), !ags.some((e) => e.role === "Waiting") && who && esc(`waiting: ${who}`), age && `<span class="td-mage" data-at="${at}">${esc(age)}</span>`].filter(Boolean).join(" · ");
    const repEntry = (l) => (ledger.entries || []).find((x) => x.id === l.handoff);
    // "Full report" is the hub's stored final report, shown in place; the transcript is a link of its own.
    const isRep = (l) => l.handoff && !l.url && (l.kind === "report" || (!l.kind && /^Full report/.test(l.label || "")));
    let repLink = null;
    // An item's Page comes first, in every layout, unless links already has it.
    const pgHref = t.page ? todoLinkHref(t.page.url) : "";
    const pgLink = pgHref && !(t.links || []).some((l) => l.url === t.page.url || l.url === pgHref) ? `<a class="td-pglink" href="${escAttr(pgHref)}">${esc("Page: " + (t.page.title || t.page.id))}</a>` : "";
    const links = (pgLink ? [pgLink] : []).concat((t.links || []).map((l) => {
      if (isRep(l)) {
        const e = repEntry(l);
        if (e && e.final_report) { repLink = { l, e }; return `<a href="#" class="td-reptog" role="button">${esc(l.label.replace(/\s*\(handoff [^)]*\)/g, "") || "Full report")}</a>`; }
      }
      const href = todoLinkHref(l.url);
      const label = l.label || l.url || `handoff ${l.handoff}`;
      return href
        ? (href.startsWith("/#/") ? `<a href="${escAttr(href)}">${esc(label)}</a>` : `<a href="${escAttr(href)}" target="_blank" rel="noopener noreferrer">${esc(label)}</a>`)
        : l.handoff ? `<a class="td-tr" href="#/search/for?ledger=${encodeURIComponent(l.handoff)}" title="Open that handoff's transcript">${esc(l.kind === "transcript" || isRep(l) ? (l.kind === "transcript" ? label : "Transcript") : label.includes(l.handoff) ? label : `${label} (handoff ${l.handoff})`)}</a>`
        : `<span>${esc(label)}</span>`;
    }));
    const repBody = repLink ? `<details class="td-rep"${todoRepOpen.has(t.id) ? " open" : ""}><summary>Full report${reportAgeHtml(repLink.e)}</summary>${copyBtnHtml("rep:" + repLink.e.id, repLink.e.final_report, "Copy report", "Copy report as Markdown", "cpb-rep")}<div class="md">${renderMarkdown(repLink.e.final_report, "todorep:" + t.id)}</div>${newerReplyHtml(repLink.e, "todorep:" + t.id)}</details>` : "";
    const a = t.answer;
    const aAt = a ? Date.parse(a.at) : NaN;
    const answered = a
      ? `<div class="td-answer"><div class="td-answer-h">${esc(a.via === "relay" ? "Answer, relayed by " : "Your answer, ")}${a.via === "relay" ? esc(a.by) + " " : ""}${Number.isNaN(aAt) ? "" : old ? esc(frozenAt(aAt)) : esc(fmtAgo(aAt)) + " ago"}</div>
          <div class="td-answer-t">${renderInline(a.text)}</div>
          <div class="td-wait">${esc(todoRelayNote(t) || (t.state === "answered" && a.via === "app" ? "Waiting for the coordinator to pass it on." : ""))}</div></div>` : "";
    const nx = todos.nxt && todos.nxt !== t.id ? todos.items.find((x) => x.id === todos.nxt) : null;
    const agentId = t.waiting && t.waiting.id;
    const strip = `<div class="td-strip">
        ${ags.map((e) => `<div><span class="td-sl">${e.role}</span><span class="td-sv">${e.role === "Waiting" ? '<span class="td-adot"></span>' : ""}${todoAgentLinkHtml(e, "")}</span></div>`).join("")}
        ${age ? `<div><span class="td-sl">Asked</span><span class="td-sv td-asked" data-at="${at}">${esc(old ? age : age + " ago")}</span></div>` : ""}
        ${links.length ? `<div><span class="td-sl">Links</span><span class="td-sv td-dlinks">${links.join("")}</span></div>` : ""}</div>`;
    const dhead = `<div class="td-dh"><div class="td-dtop"><span class="td-kind">${esc(TODO_KIND[t.kind] || t.kind)}</span>${todoSrcChip(t)}${todoReplChip(t, true)}${ans ? todoStateChip(t) : `<span class="td-chip st-open">open</span>`}</div>
        <h3 class="td-dtitle">${t.push ? esc(pcTitle(t)) : renderInline(t.question.replace(/\s*\n\s*/g, " "), false)}</h3>${strip}</div>`;
    const isRel = t.kind === "release" && !!t.release;
    const after = ans || isRel || todoIsReview(t) || t.kind === "approval" ? "" : `<div class="td-after">${who ? (t.dialog && t.dialog.request ? `Goes straight to ${esc(who)}. ` : `Goes to ${esc(who)} through the coordinator. `) : ""}${nx ? `Next: ${esc(nx.question.replace(/\s*\n\s*/g, " ").slice(0, 70))}` : "That clears the queue."}</div>`;
    const kept = ans && draft ? todoKeptHtml(t.id, todoDraft(t.id), "Not sent: this was answered before you sent yours.") : "";
    const busy = "";
    const isRev = todoIsReview(t);
    const isAp = t.kind === "approval" && !!t.approval;
    const rq = t.dialog && t.dialog.request; // what a streamed agent waits on, answered by its id (requests.js)
    const form = ans || isRel || isRev || isAp || rq ? ""
      : `<textarea class="td-text" id="${pfx}-answer-${escAttr(t.id)}" rows="2" maxlength="4000" placeholder="Your answer" aria-label="Your answer">${esc(todoDraft(t.id))}</textarea>`;
    panel = `<div class="td-panel" id="${escAttr(pid)}" role="region" aria-labelledby="${escAttr(rid)}">
        ${dhead}
        <div class="td-scroll">
          ${ans && todos.deepId === t.id ? `<div class="td-deepnote" role="note">${esc(todoClosedNote(t))}${t.state === "superseded" && t.set && TODO_ID_RE.test(t.set.superseded_by || "") ? ` <a href="#/todo/${t.set.superseded_by}">Open the revised set</a>` : ""}</div>` : ""}
          ${meta ? `<div class="td-meta">${meta}</div>` : ""}
          ${isRel ? relPingHtml(t) : ""}
          ${asPanel ? rsNotesHtml(t) : ""}
          ${isRev && !asPanel ? reviewThumbHtml(t) : ""}
          ${isRev && t.context ? `<div class="rv-tryh">What to try</div>` : ""}
          ${t.risk ? todoRiskHtml(t.risk) : ""}
          ${t.set ? setBodyHtml(t) : rq ? reqHtml(rq, { todo: t.id }, ans) : t.push ? pushCardHtml(t) : t.context ? `<div class="md td-ctx">${renderMarkdown(t.context, "todo:" + t.id + ":" + t.updated_at)}</div>` : ""}
          ${links.length ? `<div class="td-links">${links.join("")}</div>` : ""}
          ${repBody}
          <div class="td-cprow">${copyBtnHtml("todo:" + t.id, t.question + (t.context ? "\n\n" + t.context : ""), "Copy question and context", "Copy the question and its context as Markdown")}</div>
          ${answered}${kept}${isRev && ans ? reviewDoneHtml(t) : ""}
        </div>
        ${t.set ? setBarHtml(t) : isAp && t.push ? pushBarHtml(t) : isAp ? approvalBarHtml(t) : isRev && !ans ? reviewBarHtml(t) : `<div class="td-form">${ans || isRel || rq ? "" : todoOptsHtml(t)}${form}
          ${ans || isRel || rq ? "" : sttStatusHtml("todo:" + t.id)}
          <div class="td-acts">
            ${ans || isRel || rq ? "" : sttMicHtml("todo:" + t.id)}
            ${t.suggested && !ans ? `<button type="button" class="td-keep" title="Make this a real item">Keep</button><button type="button" class="td-dismiss" data-why="not_a_question">Not a question</button><button type="button" class="td-dismiss" data-why="already_handled">Already handled</button>` : ""}
            ${ans || isRel || rq ? "" : `<button type="button" class="td-answer-btn"${busy}>Answer</button>`}
            ${todoOpenBtn(t)}
            ${todoClosed(t) || rq ? "" : `<button type="button" class="td-done"${busy}>Done</button>`}
            ${todoClosed(t) ? "" : `<button type="button" class="td-drop"${busy}>Drop</button>`}
          </div>${after}
        </div>`}
      </div>`;
  }
  if (asPanel) return `<div class="td-item td-${esc(t.kind)}${ans ? " answered" : ""} open" data-id="${escAttr(t.id)}">${panel}</div>`;
  return `<div class="td-item td-${esc(t.kind)}${ans ? " answered" : ""}${open ? " open" : ""}${todos.pend.busy(t.id) ? " sending" : ""}" data-id="${escAttr(t.id)}">
      <button type="button" class="td-row" id="${escAttr(rid)}" aria-expanded="${open}"${open && !inSplit ? ` aria-controls="${escAttr(pid)}"` : ""}>
        <span class="td-kind">${esc(TODO_KIND[t.kind] || t.kind)}</span><span class="td-q">${t.push ? esc(pcTitle(t)) : renderInline(t.question.replace(/\s*\n\s*/g, " "), false)}</span>${!open && !ans && todos.nxt === t.id ? `<span class="td-nx">Next up</span>` : ""}
        <span class="td-rm"><span class="td-who">${esc(who)}</span><span class="td-age"${age ? ` data-at="${at}"` : ""}>${esc(age)}</span><span class="td-chips">${chips}</span></span>
        <span class="td-chev" aria-hidden="true"></span>
      </button>${panel}
    </div>`;
}

// ---- decision sets (todoset.go) ----
// One item with N decisions. The draft lives on the hub (t.set.draft) so the
// phone and the desktop agree; every change is shown and saved at once, in order. The
// rules are evaluated here as the hub does (the hub has the last word on
// Submit). On a phone the set is a stepper with a review screen; on the
// desktop it is the whole list.
todos.setStep = new Map(); // item id -> index; D.length is the review screen
todos.setQ = new Map();    // item id -> the promise of the saves under way
todos.setOps = new Map();  // item id -> changes the hub has not confirmed, oldest first
todos.setBase = new Map(); // item id -> the newest draft the hub sent
todos.setBusy = new Set();
todos.setOther = new Set(); // "item:decision" whose "Other" box is open
todos.setText = new Map();  // "item:decision" or "item:#note" -> text typed and not yet saved

function setChoices(t) { return (t.set.draft && t.set.draft.choices) || {}; }
function setFacts(t) { return (t.set.draft && t.set.draft.facts) || {}; }
function setConflicts(t) {
  const ch = setChoices(t);
  return (t.set.rules || []).filter((r) => Object.entries(r.when).every(([d, o]) => (ch[d] || {}).option === o));
}
function setMissing(t) {
  const ch = setChoices(t);
  return t.set.decisions.filter((d) => !(ch[d.id] && (ch[d.id].option || ch[d.id].text) && ch[d.id].confirmed));
}
function setDone(t) { return t.set.decisions.length - setMissing(t).length; }
function setLocked(t) { return t.state !== "open" || !!t.set.submitted_at; }
function setBlockers(t) { return setConflicts(t).filter((r) => r.level === "block"); }

function setOptHtml(t, d, i) {
  const c = setChoices(t)[d.id], sel = c && c.option === i + 1, pend = sel && !c.confirmed, o = d.options[i];
  return `<button type="button" class="ds-opt${sel ? " on" : ""}${pend ? " pend" : ""}" role="radio" aria-checked="${!!sel}" data-d="${escAttr(d.id)}" data-o="${i + 1}"${setLocked(t) ? " disabled" : ""}>
      <span class="ds-dot" aria-hidden="true"></span><span class="ds-ot"><b>${esc(o.label)}</b>${o.detail ? `<small>${esc(o.detail)}</small>` : ""}</span>
      <span class="ds-oc">${i + 1 === d.recommend ? `<span class="td-chip st-answered">suggested</span>` : ""}${pend ? `<span class="td-chip td-draft">confirm</span>` : ""}</span></button>`;
}

// The "Other…" choice of a decision: the user's own words, which confirm the decision.
function setOtherHtml(t, d) {
  const c = setChoices(t)[d.id], key = t.id + ":" + d.id, txt = c && c.text, editing = todos.setOther.has(key), lock = setLocked(t);
  const val = todos.setText.has(key) ? todos.setText.get(key) : txt || "";
  return `<button type="button" class="ds-opt ds-other${txt ? " on" : ""}" role="radio" aria-checked="${!!txt}" data-d="${escAttr(d.id)}" data-other="1"${lock ? " disabled" : ""}>
      <span class="ds-dot" aria-hidden="true"></span><span class="ds-ot"><b>Other…</b><small>${txt ? esc(txt) : "Write your own answer"}</small></span><span class="ds-oc"></span></button>` +
    (editing && !lock ? `<div class="ds-obox"><textarea class="ds-text" rows="2" maxlength="500" data-d="${escAttr(d.id)}" placeholder="Your answer for ${escAttr(d.id)}" aria-label="Your own answer for ${escAttr(d.id)} ${escAttr(d.title)}">${esc(val)}</textarea>
      <button type="button" class="ds-use" data-d="${escAttr(d.id)}">${txt ? "Update answer" : "Use this answer"}</button></div>` : "");
}

function setDecHtml(t, d, compact) {
  const ch = setChoices(t)[d.id], rules = setConflicts(t).filter((r) => d.id in r.when);
  const bad = rules.some((r) => r.level === "block");
  const facts = (t.set.facts || []).filter((f) => (f.affects || []).includes(d.id) && !setFacts(t)[f.id]);
  const notes = rules.map((r) => `<div class="ds-note ${r.level}"><span><b>${r.level === "block" ? "Conflict" : "Heads up"}:</b> ${esc(r.say)}</span>${r.fix && !setLocked(t) ? `<button type="button" class="ds-fix" data-r="${escAttr(r.id)}">${esc(setFixLabel(t, r.fix))}</button>` : ""}</div>`).join("") +
    facts.map((f) => `<div class="ds-note fact"><span><b>Fact ${esc(f.id)} unknown.</b> ${esc(f.text)}</span></div>`).join("") +
    (ch && ch.option && !ch.confirmed && d.one_way ? `<div class="ds-note warn"><span>Suggested, not yet confirmed. A one-way door needs your explicit yes.</span><button type="button" class="ds-confirm" data-d="${escAttr(d.id)}"${setLocked(t) ? " disabled" : ""}>Confirm</button></div>` : "");
  return `<div class="ds-dec${bad ? " bad" : rules.length ? " warn" : ""}${ch && ch.confirmed ? " done" : ""}" data-dec="${escAttr(d.id)}">
      <h4><span class="ds-id">${esc(d.id)}</span>${esc(d.title)}</h4>
      <div class="ds-chips">${ch && ch.carried ? `<span class="td-chip td-carried" title="Your answer from the set this one replaced: the decision and its options did not change">carried from the earlier set</span>` : ""}${d.one_way ? `<span class="td-chip st-warn">one-way door</span>` : ""}${d.release_early ? `<span class="td-chip st-answered">unblocks now${(t.set.released || []).includes(d.id) ? " · sent" : ""}</span>` : ""}${(d.after || []).length ? `<span class="td-chip">after ${esc(d.after.join(", "))}</span>` : ""}${d.surface ? `<span class="td-chip st-surf">changes: ${esc(d.surface)}</span>` : ""}</div>
      ${!compact && d.question ? `<div class="ds-q">${esc(d.question)}</div>` : ""}
      <div class="ds-opts" role="radiogroup" aria-label="${escAttr(d.title)}">${d.options.map((_, i) => setOptHtml(t, d, i)).join("")}${setOtherHtml(t, d)}</div>${notes}</div>`;
}

function setFixLabel(t, fix) {
  const d = t.set.decisions.find((x) => x.id === fix.decision);
  return d ? `Set ${d.id} to “${d.options[fix.option - 1].short || d.options[fix.option - 1].label}”` : "Fix";
}

function setStatusHtml(t) {
  const n = setDone(t), N = t.set.decisions.length, bl = setBlockers(t).length, wn = setConflicts(t).length - bl;
  return `<span class="td-chip ${n === N ? "st-answered" : "st-open"}">${n}/${N} decided</span><span class="td-chip ${bl ? "st-err" : wn ? "st-warn" : "st-answered"}">${bl ? `${bl} blocking` : wn ? `${wn} warning${wn > 1 ? "s" : ""}` : "0 conflicts"}</span>` +
    `<span class="td-chip">${t.state === "superseded" ? "replaced by a revised set" : t.state !== "open" ? "submitted" : "draft saved on the hub"}</span>${t.set.plan && !t.set.submitted_at ? `<span class="td-chip st-surf" title="The plan's waiting handoffs start when you submit">plan waits on this</span>` : ""}`;
}

function setBarHtml(t) {
  const lock = setLocked(t), miss = setMissing(t), bl = setBlockers(t);
  const why = lock ? "" : miss.length ? `${miss.length} still to decide or confirm` : bl.length ? "Fix the blocking conflict first" : "";
  return `<div class="td-form ds-bar"><div class="ds-st">${setStatusHtml(t)}</div>
    <div class="td-acts"><button type="button" class="ds-all"${lock ? " disabled" : ""}>Accept all suggestions</button>
    <button type="button" class="ds-submit td-answer-btn"${lock || why ? " disabled" : ""}${why ? ` title="${escAttr(why)}"` : ""}>Submit to agent</button>
    ${todoOpenBtn(t)}${todoClosed(t) ? "" : `<button type="button" class="td-done">Done</button><button type="button" class="td-drop">Drop</button>`}</div>${why ? `<div class="td-after">${esc(why)}. Held-back one-way doors wait for you; warnings do not stop Submit.</div>` : ""}</div>`;
}

function setBodyHtml(t) {
  const S = t.set, risks = (S.risks || []).map((r) => `<div class="ds-risk"><b>${esc(r.id)}</b><span>${esc(r.text)}</span>${(r.decisions || []).map((x) => `<button type="button" class="ds-rk" data-go="${escAttr(x)}">${esc(x)}</button>`).join("")}</div>`).join("");
  const decided = (S.decided || []).length ? `<div class="ds-h">Already decided</div><ul class="ds-ul">${S.decided.map((x) => `<li>${esc(x)}</li>`).join("")}</ul>` : "";
  const facts = (S.facts || []).length ? `<div class="ds-h">Facts nobody has yet</div>` + S.facts.map((f) => {
    const known = !!setFacts(t)[f.id];
    return `<div class="ds-fact${known ? " known" : ""}"><div><b>${esc(f.id)}</b> ${esc(f.text)} <span class="td-chip ${known ? "st-answered" : "st-warn"}">${known ? "known" : "unknown"}</span></div>
      ${f.test ? `<div class="ds-q">Cheapest test: ${esc(f.test)}</div>` : ""}<div class="ds-chips">${(f.affects || []).length ? `<span class="td-chip td-sug">affects ${esc(f.affects.join(", "))}</span>` : ""}<button type="button" class="ds-fk" data-f="${escAttr(f.id)}"${setLocked(t) ? " disabled" : ""}>${known ? "Mark unknown" : "Mark known"}</button></div></div>`;
  }).join("") : "";
  const step = todos.setStep.get(t.id) ?? 0, N = S.decisions.length;
  let decs;
  if (isDesktop()) decs = `<div class="ds-h">Decisions</div><div class="ds-list">${S.decisions.map((d) => setDecHtml(t, d, false)).join("")}</div>`;
  else if (step >= N) decs = `<div class="ds-dots">${setDotsHtml(t, step)}</div><div class="ds-h">Review</div><div class="ds-review">${S.decisions.map((d, i) => {
    const c = setChoices(t)[d.id];
    return `<button type="button" class="ds-rv" data-step="${i}"><b>${esc(d.id)}</b><span>${c && c.text ? "Other: " + esc(c.text) : c && c.option ? esc(d.options[c.option - 1].short || d.options[c.option - 1].label) + (c.confirmed ? "" : " (confirm)") : "<i>open</i>"}${c && c.carried ? ` <span class="td-chip td-carried" title="Carried from the earlier set">carried</span>` : ""}</span></button>`;
  }).join("")}</div>${setConflicts(t).map((r) => `<div class="ds-note ${r.level}"><span><b>${r.level === "block" ? "Conflict" : "Heads up"}:</b> ${esc(r.say)}</span></div>`).join("")}${setNoteHtml(t)}`;
  else decs = `<div class="ds-dots">${setDotsHtml(t, step)}</div>${setDecHtml(t, S.decisions[step], true)}
      <div class="ds-nav"><button type="button" class="ds-back" data-step="${step - 1}"${step ? "" : " disabled"}>Back</button><button type="button" class="ds-next" data-step="${step + 1}">${step === N - 1 ? "Review" : "Next"}</button></div>`;
  const wide = isDesktop() || step >= N;
  return `<div class="ds-set">${isDesktop() || step === 0 ? `${decided}${risks ? `<div class="ds-h">Biggest risks</div>${risks}` : ""}` : ""}${decs}${wide ? facts : ""}${isDesktop() ? setNoteHtml(t) : ""}</div>`;
}

// A free-text note for anything that is not one decision.
function setNoteHtml(t) {
  const key = t.id + ":#note", lock = setLocked(t), saved = (t.set.draft && t.set.draft.note) || "";
  const val = todos.setText.has(key) ? todos.setText.get(key) : saved;
  if (lock && !saved) return "";
  return `<div class="ds-h">Your note</div><textarea class="ds-text ds-notebox" rows="3" maxlength="2000" data-note="1" placeholder="Anything that is not one decision (optional)" aria-label="Your note on the whole set"${lock ? " disabled" : ""}>${esc(val)}</textarea>`;
}

function setDotsHtml(t, step) {
  const ch = setChoices(t);
  return t.set.decisions.map((d, i) => `<button type="button" aria-label="Go to ${escAttr(d.id)}" data-step="${i}" class="${i === step ? "cur" : ch[d.id] && ch[d.id].confirmed ? "ok" : ""}"></button>`).join("") +
    `<button type="button" aria-label="Review" data-step="${t.set.decisions.length}" class="${step >= t.set.decisions.length ? "cur" : ""}"></button>`;
}

// A change the hub has not confirmed is a patch in todos.setOps ({ choices, facts, note }, or fill: choices for the
// decisions with no answer yet), laid over the hub's last known draft (todos.setBase) whenever an item arrives: the
// answer to an earlier save, or a list read, never takes a newer pick off the screen. One save is out at a time.

// setPatched is draft d with the patches on top.
function setPatched(d, ops) {
  const r = { ...d, choices: { ...(d && d.choices) }, facts: { ...(d && d.facts) } };
  for (const o of ops) {
    for (const [k, c] of Object.entries(o.fill || {})) if (!r.choices[k]) r.choices[k] = c;
    Object.assign(r.choices, o.choices);
    for (const [k, known] of Object.entries(o.facts || {})) if (known) r.facts[k] = true; else delete r.facts[k];
    if (o.note !== undefined) r.note = o.note;
  }
  return r;
}

// setLay readies an item that came from the hub. One read before a save and answered after it carries an older draft:
// the newer one stays.
function setLay(t) {
  if (!t || !t.set) return t;
  const had = todos.setBase.get(t.id);
  if (had && t.set.draft && had.rev >= t.set.draft.rev) t.set.draft = had;
  else todos.setBase.set(t.id, t.set.draft);
  const ops = todos.setOps.get(t.id);
  if (ops && ops.length && !setLocked(t)) t.set.draft = setPatched(t.set.draft, ops);
  return t;
}

// setTake puts an item the hub just sent in its place in the list.
function setTake(it) {
  const i = todos.items.findIndex((x) => x.id === it.id);
  setLay(it);
  if (i >= 0) todos.items[i] = it;
}

// Sends what is waiting, until nothing is. Each save is the whole draft on the revision it was made from: when another
// device saved first the hub refuses it (draft_changed), and the patches go on top of that device's draft. Resolves to
// false when a change could not be saved.
async function setFlush(id) {
  const ops = todos.setOps.get(id), path = `/api/todos/${encodeURIComponent(id)}`;
  let ok = true, behind = 0;
  while (ops.length) {
    const n = ops.length, sent = ops.slice(), loud = sent.some((o) => !o.quiet);
    try {
      const base = todos.setBase.get(id), d = setPatched(base, sent);
      const r = await api(path + "/draft", { method: "PUT", body: JSON.stringify({ rev: base && base.rev, choices: d.choices, facts: d.facts, ...(sent.some((o) => o.note !== undefined) ? { note: d.note } : {}) }) });
      ops.splice(0, n);
      behind = 0;
      if (r.todo) setTake(r.todo);
    } catch (e) {
      let err = e;
      if (e.code === "draft_changed" && behind++ < 5) {
        try {
          const r = await api(path);
          todos.setBase.delete(id); // the hub's word, whatever its revision
          setTake(r.todo);
          continue;
        } catch (e2) { err = e2; }
      }
      if (ops.length > n) continue; // something newer waits: it goes out with these
      ops.splice(0, n);
      ok = false;
      const t = todos.items.find((x) => x.id === id);
      if (t && t.set && todos.setBase.get(id)) t.set.draft = todos.setBase.get(id);
      toast("Not saved: " + err.message, true);
      todos.loadedAt = 0; await loadTodos();
    }
    if (loud) renderTodos(true);
  }
  todos.setOps.delete(id); todos.setQ.delete(id);
  return ok;
}

// Shows a change to the draft now and saves it.
function setEdit(t, op) {
  if (!todos.setBase.has(t.id)) todos.setBase.set(t.id, t.set.draft);
  t.set.draft = setPatched(t.set.draft, [op]);
  if (!op.quiet) renderTodos(true);
  if (!todos.setOps.has(t.id)) todos.setOps.set(t.id, []);
  todos.setOps.get(t.id).push(op);
  if (!todos.setQ.has(t.id)) todos.setQ.set(t.id, setFlush(t.id));
}
function setPick(t, d, choice) { setEdit(t, { choices: { [d]: choice } }); }

// Keeps the user's note at once (no redraw: they may be about to tap Submit).
function setSaveNote(t, text) {
  todos.setText.delete(t.id + ":#note");
  setEdit(t, { note: text, quiet: true });
}

function setAcceptAll(t) {
  setEdit(t, { fill: Object.fromEntries(t.set.decisions.filter((d) => d.recommend).map((d) => [d.id, { option: d.recommend, confirmed: !d.one_way }])) });
}

async function setSubmit(t) {
  if (todos.setBusy.has(t.id)) return;
  if (hubBlocked()) return;
  todos.setBusy.add(t.id);
  try {
    if ((await todos.setQ.get(t.id)) === false) return; // a pick was not saved, and the toast said so: never submit without it
    const note = rsJoin(t, "", RS_LIMIT.note);
    if (note === null) return;
    await api(`/api/todos/${encodeURIComponent(t.id)}/submit`, { method: "POST", body: JSON.stringify(note ? { note } : {}) });
    rsNotesSent(t);
    toast("Submitted. The coordinator will pass it on.");
  } catch (e) {
    toast("Not submitted: " + e.message, true);
  } finally {
    todos.setBusy.delete(t.id);
  }
  todos.loadedAt = 0; await loadTodos();
}

// Clicks inside a set. Returns true when it handled one.
function setClick(ev, t) {
  const el = ev.target;
  const opt = el.closest(".ds-opt");
  if (opt && opt.dataset.other) {
    const key = t.id + ":" + opt.dataset.d;
    if (!opt.disabled) {
      if (todos.setOther.has(key) && !(setChoices(t)[opt.dataset.d] || {}).text) todos.setOther.delete(key); else todos.setOther.add(key);
      renderTodos(true);
      const box = el.closest(".ds-dec") && el.closest(".ds-dec").querySelector(".ds-text");
      if (box) box.focus();
    }
    return true;
  }
  if (opt) {
    if (!opt.disabled) { todos.setOther.delete(t.id + ":" + opt.dataset.d); todos.setText.delete(t.id + ":" + opt.dataset.d); setPick(t, opt.dataset.d, { option: Number(opt.dataset.o), confirmed: true }); }
    return true;
  }
  const use = el.closest(".ds-use");
  if (use) {
    const box = use.parentElement.querySelector(".ds-text"), text = box ? box.value.trim() : "";
    const key = t.id + ":" + use.dataset.d;
    if (text) { todos.setOther.delete(key); todos.setText.delete(key); setPick(t, use.dataset.d, { text, confirmed: true }); }
    return true;
  }
  const cf = el.closest(".ds-confirm");
  if (cf) { const c = setChoices(t)[cf.dataset.d]; if (c) setPick(t, cf.dataset.d, { ...c, confirmed: true }); return true; }
  const fix = el.closest(".ds-fix");
  if (fix) {
    const r = t.set.rules.find((x) => x.id === fix.dataset.r);
    if (r && r.fix) setPick(t, r.fix.decision, { option: r.fix.option, confirmed: true });
    return true;
  }
  const fk = el.closest(".ds-fk");
  if (fk) { setEdit(t, { facts: { [fk.dataset.f]: !setFacts(t)[fk.dataset.f] } }); return true; }
  if (el.closest(".ds-all")) { setAcceptAll(t); return true; }
  if (el.closest(".ds-submit")) { setSubmit(t); return true; }
  const st = el.closest("[data-step]");
  if (st) { todos.setStep.set(t.id, Math.max(0, Math.min(t.set.decisions.length, Number(st.dataset.step)))); renderTodos(true); return true; }
  const go = el.closest(".ds-rk");
  if (go) {
    const i = t.set.decisions.findIndex((d) => d.id === go.dataset.go);
    if (!isDesktop() && i >= 0) { todos.setStep.set(t.id, i); renderTodos(true); return true; }
    const card = el.closest(".td-item").querySelector(`.ds-dec[data-dec="${CSS.escape(go.dataset.go)}"]`);
    if (card) {
      card.classList.add("flash");
      card.scrollIntoView?.({ block: "nearest" });
      setTimeout(() => card.classList.remove("flash"), 1400);
    }
    return true;
  }
  return false;
}

function todoListHtml(pfx) {
  todos.nxt = todoNextOpen(todos.openId, todoOrder().map((t) => t.id));
  const opens = todos.items.filter((t) => t.state === "open");
  const done = todos.items.filter((t) => t.state !== "open");
  let h = todos.notice ? `<div class="td-notice" role="status"><span>${esc(todos.notice.text)}</span><button type="button" class="td-notice-x btn sm">Back to the list</button></div>` : "";
  h += todoOrphans().map(([id, d]) => todoKeptHtml(id, d.text, `Not sent: “${d.q || id}” was closed before you answered.`)).join("");
  h += opens.map((t) => todoItemHtml(t, pfx)).join("");
  if (!opens.length) h += `<div class="td-none">${done.length ? "Nothing else is waiting on you." : "Nothing is waiting on you."}</div>`;
  if (done.length) {
    const drafts = done.some((t) => todoDraft(t.id).trim());
    h += `<button type="button" class="td-g" aria-expanded="${todos.ansOpen}"${todos.ansOpen ? ` aria-controls="${pfx}-ans"` : ""}>Answered, being passed on <span class="td-gn">${done.length}</span>${
      drafts ? `<span class="td-chip td-draft">draft</span>` : ""}<span class="td-chev" aria-hidden="true"></span></button>`;
    if (todos.ansOpen) h += `<div class="td-ans" id="${pfx}-ans">${done.map((t) => todoItemHtml(t, pfx)).join("")}</div>`;
  }
  return h;
}

function todoHasFocus() {
  const a = document.activeElement;
  return !!a && [$("todo"), $("pt-body")].some((el) => el && el.contains(a));
}
function todoRowIn(el, id) { return id ? el.querySelector(`.td-item[data-id="${CSS.escape(id)}"] > .td-row`) : null; }

// pcStay: push items this page approved or denied. They stay open where they are, so the card shows how the push went.
const pcStay = new Set();

// A refresh closed the open item, or someone else answered it: open the
// next one, as after the user's own answer. Its draft stays in
// todos.drafts, shown on the answered item or as a kept answer.
function todoFollowRefresh() {
  let moved = false;
  const id = todos.openId;
  if (id && todos.on === true && !todos.pend.busy(id)) {
    const t = todos.items.find((x) => x.id === id);
    // A push this page approved or denied stays open where it is, in the closed group, so its card shows the result.
    if (t && t.state !== "open" && pcStay.has(id)) todos.ansOpen = true;
    else if (!t || (todos.seen.get(id) === "open" && t.state !== "open")) {
      const kept = todoDraft(id).trim() !== "";
      todos.openId = todoNextOpen(id, todos.order);
      if (todos.openId) todos.lastId = todos.openId;
      todos.follow = todoHasFocus();
      moved = true;
      const mine = guItems.has(id) || reqTodos.has(id); // closed by this page's own passkey prompt or answer: no "elsewhere" notice
      if (!mine && (todos.follow || (isDesktop() && state.view === "todo"))) {
        toast((t ? "That item was answered elsewhere." : "That item was closed elsewhere.") + (kept ? " Your unsent answer is kept." : ""));
      }
    }
  }
  todos.seen = new Map(todos.items.map((x) => [x.id, x.state]));
  todos.order = todoOrder().map((x) => x.id);
  return moved;
}

// Redraws a list and puts back what a redraw loses: the scroll positions and
// the keyboard focus (the same control of the same item, or the open row).
function todoPaint(el, html) {
  const a = document.activeElement;
  const had = !!a && a !== el && el.contains(a);
  let sel = null;
  if (had && a.classList[0]) {
    const h = a.closest("[data-kept], [data-id]");
    sel = (h ? (h.dataset.kept ? `[data-kept="${CSS.escape(h.dataset.kept)}"] ` : `[data-id="${CSS.escape(h.dataset.id)}"] `) : "") + "." + a.classList[0];
  }
  const top = el.scrollTop;
  const inner = el.querySelector(".td-item.open .td-scroll");
  const innerId = inner && inner.closest(".td-item").dataset.id, innerTop = inner ? inner.scrollTop : 0;
  patchHTML(el, html);
  fillRiskCounts(el);
  if (typeof sttSync === "function") sttSync(); // the mic buttons just drawn show the current state
  el.scrollTop = top;
  const ni = el.querySelector(".td-item.open .td-scroll");
  if (ni && ni.closest(".td-item").dataset.id === innerId) ni.scrollTop = innerTop;
  // Follow the open item only from inside the list (or from nowhere): never take focus from elsewhere.
  const follow = todos.follow && (had || document.activeElement === document.body);
  if (!had && !follow) return;
  const target = follow ? todoRowIn(el, todos.openId) || el.querySelector(".td-g") : (sel && el.querySelector(sel)) || todoRowIn(el, todos.openId);
  if (target) {
    target.focus({ preventScroll: true });
    if (follow) target.scrollIntoView?.({ block: "nearest" });
  }
}

// todoRepSig: the reports in the ledger that to-dos link to (by handoff), and their versions. It is part of what
// renderTodos and the split view compare before drawing, and a ledger read that changes it draws To do again: an
// item drawn before its handoff's report was read would otherwise keep showing its "Full report" link as a second
// "Transcript".
function todoRepSig() {
  const ids = new Set();
  for (const t of todos.items || []) for (const l of t.links || []) if (l && l.handoff && !l.url) ids.add(l.handoff);
  if (!ids.size) return "";
  return (ledger.entries || []).filter((e) => e && ids.has(e.id) && e.final_report)
    .map((e) => [e.id, e.report_seq, e.report_at, e.final_report.length, e.last_pass_report_at].join("|")).sort().join(",");
}

function renderTodos(force) {
  const main = $("todo"), page = $("pt-body");
  const moved = todoFollowRefresh();
  // A forced redraw, or one that moves to another item, goes ahead even while the user types.
  const again = !!force || moved || todos.follow;
  const show = todos.on === true && (todos.items.length > 0 || todoOrphans().length > 0 || !!todos.notice);
  // Not read yet (todos.on unknown, and the hub keeps a ledger): the phone's card and the page say so, never "nothing".
  const wait = todos.on == null && ledger.on !== false;
  // On the phone the agents list under the card says it once for both, while it has nothing either.
  const waitHtml = !wait ? "" : !isDesktop() && !agentsSrc.at ? srcQuietHtml(todosSrc) : srcWaitHtml(todosSrc, "", isDesktop() ? 3 : 1);
  if (main) { main.hidden = !show && !wait; main.classList.toggle("td-wait", wait); }
  if (wait && main) {
    const wsig = "wait:" + waitHtml;
    if (main.dataset.sig !== wsig) {
      main.dataset.sig = wsig;
      main.innerHTML = `<div class="td-head"><span class="td-toggle"><span class="td-title">To do</span></span></div><div class="td-list">${waitHtml}</div>`;
    }
  } else if (!show && main) { main.innerHTML = ""; delete main.dataset.sig; }
  const folded = lsGet(TODO_FOLDED_KEY) === "1";
  const sig = JSON.stringify([folded, srcStale(todosSrc), todos.openId, todos.ansOpen, todos.pend.busyKeys(), [...todos.drafts.keys()], [...gu].map(([k, v]) => [k, v.st, v.msg, apBusy.has(k)]), [...apBusy],
    todos.items.map((t) => [t.id, t.state, t.updated_at, t.question, t.approval && t.approval.state, t.approval && t.approval.id, t.review && t.review.stale, t.review && t.review.route && t.review.route.state, t.page && (t.page.thumbs || []).length]), [...todos.rv], [...todos.rvBusy], pgsScheme(), rls.loadedAt, todoRepSig()]);
  // The age moves between renders; a typed answer must not be lost to one.
  const typing = (el) => el && ((el.contains(document.activeElement) && (document.activeElement.classList.contains("td-text") || document.activeElement.classList.contains("ds-text"))) || [...el.querySelectorAll(".ap-pass")].some((p) => p.value));
  if (show && main && (again || (main.dataset.sig !== sig && !typing(main)))) {
    main.dataset.sig = sig;
    todoPaint(main, `<div class="td-head"><button type="button" class="td-toggle" aria-expanded="${!folded}">
        <span class="proj-chev" aria-hidden="true"></span><span class="td-title">To do</span><span class="td-count">${esc(todoCountText())}</span></button></div>
      <div class="td-list"${folded ? " hidden" : ""}>${todoListHtml("tdc")}</div>`);
  }
  renderNav();
  renderStatus();
  syncRail();
  // The desktop page: the same items without the fold, and an empty note.
  if (page) {
    $("pt-count").textContent = show ? todoCountText() : "";
    const keys = $("pt-keys");
    if (keys) keys.hidden = !show;
    const psig = show ? "p" + sig : wait ? "wait:" + waitHtml : "empty";
    if (again || (page.dataset.sig !== psig && !typing(page))) {
      page.dataset.sig = psig;
      todoPaint(page, wait && !show ? waitHtml : show ? `<div class="td-list">${todoListHtml("tdp")}</div><div class="tds-none"><b>${todos.open ? `${todos.open} waiting on you` : "Nothing is waiting on you"}</b><span>Pick a question on the left, or press <kbd>j</kbd>.</span>${todos.nxt ? `<button type="button" class="td-start">Start with the first</button>` : ""}</div>` : emptyHtml("Nothing is waiting on you", "When a coordinator needs an answer, the question appears here."));
    }
  }
  renderSplit(!!force);
  planFocusChanged(!!force);
  todos.follow = false;
}

// The list the user sees: the To do page on desktop, the card on a phone.
function todoListEl() { return isDesktop() ? $("pt-body") : $("todo"); }

// Opens one item (closing the one that was open) and focuses its row, or
// its answer box with to = "box".
function todoExpand(id, to) {
  if (todos.deepId && todos.deepId !== id) todoDeepClean();
  todos.notice = null;
  todos.openId = id;
  if (id) todos.lastId = id;
  renderTodos(true);
  if (rsActive()) {
    // The item is in the split view: its answer box, or the Back button.
    const box = to === "box" && rs.el.querySelector(".td-text");
    const f = box || rs.el.querySelector(".rs-back");
    if (f) f.focus({ preventScroll: true });
    return;
  }
  const el = todoListEl();
  const row = el && todoRowIn(el, id);
  if (!row) return;
  const box = to === "box" && row.parentElement.querySelector(".td-text");
  if (box) {
    box.focus({ preventScroll: true });
    box.setSelectionRange(box.value.length, box.value.length);
    box.scrollIntoView?.({ block: "nearest" });
    return;
  }
  row.focus({ preventScroll: true });
  row.scrollIntoView?.({ block: isDesktop() ? "nearest" : "start" });
}
function todoCollapse() {
  if (rsActive() && history.state && history.state.rs) { history.back(); return; } // popstate closes it, see syncSplit
  if (todos.openId) todos.lastId = todos.openId;
  if (todos.deepId) todoDeepClean();
  todos.openId = null;
  renderTodos(true);
  const el = todoListEl();
  const row = el && todoRowIn(el, todos.lastId);
  if (row) row.focus({ preventScroll: true });
}

// todoApply makes an action true in the local list: done and drop take the
// item off it, an answer moves it to the answered group.
function todoApply(id, what, body) {
  const t = todos.items.find((x) => x.id === id);
  if (!t || t.state !== "open") return;
  if (what === "answer") {
    t.state = "answered";
    t.answer = { text: body.text, via: "app", by: "", at: new Date().toISOString() };
    t.updated_at = t.answer.at;
    todos.open = Math.max(0, todos.open - 1);
    todos.answered++;
  } else {
    todos.items = todos.items.filter((x) => x.id !== id);
    todos.open = Math.max(0, todos.open - 1);
  }
}

// A refresh brings the server's list, which has not heard of an action
// still on the wire (or just confirmed): lay those actions over it again.
function todoReapply() {
  todos.pend.each((e, id) => todoApply(id, e.what, e.body));
}

// todoAct: the item leaves the open list in this frame, the POST goes out
// behind it. On failure it comes back, open, with the draft in its box.
async function todoAct(id, what, body, opts = {}) {
  if (todos.pend.busy(id)) return; // already on its way
  if (hubBlocked()) return; // the typed answer stays
  const t = todos.items.find((x) => x.id === id);
  if (!t) return;
  if (opts.undoMs) flushChoiceUndo(); // one undo window at a time: an earlier one ends now
  const next = todoNextOpen(id, todoOrder().map((x) => x.id));
  const hadFocus = todoHasFocus();
  const prev = { item: JSON.parse(JSON.stringify(t)), draft: todos.drafts.get(id), open: todos.open, answered: todos.answered, at: todos.items.indexOf(t) };
  todos.pend.add(id, { what, body });
  todoApply(id, what, body);
  todos.drafts.delete(id);
  saveTodoDrafts();
  // Focus moves on to the next open item, as the list closes this one.
  if (todos.openId === id) {
    todos.openId = next;
    if (next) todos.lastId = next;
    todos.follow = hadFocus;
  }
  renderTodos(true);
  // Puts the item back as it was. keepText: the typed answer comes back in its box
  // (a failed send), not just the draft it had before (an undo).
  const restore = (keepText) => {
    todos.pend.drop(id);
    todos.items = todos.items.filter((x) => x.id !== id);
    todos.items.splice(Math.min(prev.at, todos.items.length), 0, setLay(prev.item));
    todos.open = prev.open; todos.answered = prev.answered;
    const keep = prev.draft || (keepText && what === "answer" && body && body.text ? { text: body.text, q: prev.item.question } : null);
    if (keep) { todos.drafts.set(id, keep); saveTodoDrafts(); }
    todos.openId = id; todos.lastId = id;
    todos.seen.set(id, "open");
    renderTodos(true);
  };
  let started = false;
  const send = async (keepalive) => {
    if (started) return;
    started = true;
    try {
      await api(`/api/todos/${encodeURIComponent(id)}/${what}`, { method: "POST", body: JSON.stringify(body || {}), keepalive: !!keepalive });
      todos.pend.settle(id);
      toast(what === "answer" ? (prev.item.dialog ? "Sent to the agent's dialog." : prev.item.land ? "Answered. The hub acts on it and tells the plan's owner." : "Answered. The coordinator will pass it on.") : what === "done" ? "Marked done" : what === "dismiss" ? "Dismissed" : "Dropped");
    } catch (e) {
      // Put it back as it was, with the typed answer, so a second try is one tap.
      restore(true);
      toast((what === "answer" ? "Not sent: " : "Not done: ") + e.message, true);
      return;
    }
    todos.loadedAt = 0;
    await loadTodos();
  };
  if (opts.undoMs) {
    // The item is answered on screen now; the request goes out when the window ends,
    // on Undo it never does, and leaving the page inside the window sends it at once.
    const u = {
      id,
      timer: setTimeout(() => u.flush(), opts.undoMs),
      flush(keepalive) { clearTimeout(u.timer); if (todos.undo === u) todos.undo = null; return send(keepalive); },
      undo() { clearTimeout(u.timer); if (todos.undo === u) todos.undo = null; started = true; restore(false); },
    };
    todos.undo = u;
    toastAction(`Sent: ${body.text}`, "Undo", () => u.undo(), opts.undoMs);
    return;
  }
  await send(false);
}

// flushChoiceUndo ends the undo window now, sending what is waiting in it.
function flushChoiceUndo(keepalive) {
  const u = todos.undo;
  if (!u) return;
  const el = $("toast");
  if (el.classList.contains("act")) el.className = "";
  return u.flush(keepalive);
}
for (const ev of ["pagehide", "beforeunload"]) window.addEventListener(ev, () => flushChoiceUndo(true));
document.addEventListener("visibilitychange", () => { if (document.hidden) flushChoiceUndo(true); });

// A choice (a button, the recommendation, a digit key) sends that answer at once,
// with an undo window. Shift adds to a pending combination instead of sending (the
// Answer button then sends it). Typed free text is never replaced or sent by a
// choice: the choice goes in front of it, and Answer sends the lot.
let CHOICE_UNDO_MS = 5000; // let: the uitest shortens it
function todoChoose(item, text, shift) {
  const box = item.querySelector(".td-text");
  if (!box) return;
  const id = item.dataset.id;
  const typed = box.value.trim();
  const pending = todoPicked(box.value);
  if (typed && !pending.length) {
    todoFill(item, text + " " + typed);
    toast(`Added “${text}” to the front of your answer. Press Answer to send it.`);
    return;
  }
  const picks = todoPicked(text);
  let combo = pending;
  if (picks.length > 1 && !pending.length) combo = picks; // the recommendation: ok 1+3
  else for (const n of picks) if (!combo.includes(n)) combo = combo.concat(n);
  combo = combo.slice().sort((a, b) => a - b);
  if (shift) { todoFill(item, "ok " + combo.join("+")); return; }
  todoAct(id, "answer", todoAnswerBody(todos.items.find((x) => x.id === id), "ok " + combo.join("+")), { undoMs: CHOICE_UNDO_MS });
}

// todoAnswerBody is the answer sent to the hub: an "ok N" answer to an item
// with options also carries the choice ({"choice":[2],"text":"ok 2"}), so the
// hub reads the options' marks (does it start work, does it allow landing)
// rather than guess from words. A list in the context is no option list: the
// hub takes no choice for it.
function todoAnswerBody(t, text) {
  const n = todoPicked(text);
  return n.length && t && Array.isArray(t.options) && t.options.length ? { choice: n, text } : { text };
}

// todoKeep makes a suggestion a real item: it stays, the "suggested" marks go.
async function todoKeep(id) {
  const t = todos.items.find((x) => x.id === id);
  if (!t || !t.suggested || todos.pend.busy(id)) return;
  t.suggested = false;
  renderTodos(true);
  try {
    await api(`/api/todos/${encodeURIComponent(id)}/keep`, { method: "POST", body: "{}" });
  } catch (e) {
    t.suggested = true;
    renderTodos(true);
    toast("Not kept: " + e.message, true);
    return;
  }
  todos.loadedAt = 0;
  await loadTodos();
}

// reviewNote opens the Needs changes note (a second press closes it).
function reviewNote(id, item) {
  if (todos.rv.has(id)) { todos.rv.delete(id); renderTodos(true); return; }
  todos.rv.set(id, { kind: "fix" });
  renderTodos(true);
  const box = document.querySelector(`.td-item[data-id="${CSS.escape(id)}"] .rv-text`);
  if (box) box.focus();
}

function todoAnswer(id, box) {
  const it = box && box.closest(".td-item"), rt = it && todos.items.find((x) => x.id === it.dataset.id);
  if (rt && todoIsReview(rt)) { reviewVerdict(rt.id, "changes", it); return; }
  const t = todos.items.find((x) => x.id === id);
  const text = rsJoin(t, box ? box.value.trim() : "", RS_LIMIT.answer);
  if (text === null) return;
  if (!text) { toast("Write your answer first", true); return; }
  todoAct(id, "answer", todoAnswerBody(t, text)); // on a failed send the text comes back in the box, the notes in it
  rsNotesSent(t);
}

function todoCopy(ta) {
  copyText(ta.value).then((ok) => {
    if (ok) { toast("Copied"); return; }
    ta.focus(); ta.select(); toast("Selected: copy it with your keyboard");
  });
}

function onTodoClick(ev) {
  if (ev.target.closest(".td-toggle")) {
    lsSet(TODO_FOLDED_KEY, lsGet(TODO_FOLDED_KEY) === "1" ? "0" : "1");
    renderTodos(true);
    return;
  }
  if (ev.target.closest(".td-notice-x")) { todos.notice = null; renderTodos(true); return; }
  if (ev.target.closest(".td-g")) {
    todos.ansOpen = !todos.ansOpen;
    const cur = todos.items.find((t) => t.id === todos.openId);
    if (!todos.ansOpen && cur && cur.state !== "open") todos.openId = null;
    renderTodos(true);
    return;
  }
  const kept = ev.target.closest("[data-kept]");
  if (kept) {
    if (ev.target.closest(".td-copy")) todoCopy(kept.querySelector(".td-kept-t"));
    else if (ev.target.closest(".td-discard")) { todos.drafts.delete(kept.dataset.kept); saveTodoDrafts(); renderTodos(true); }
    return;
  }
  if (ev.target.closest(".td-start")) {
    const first = todoOrder().find((t) => t.state === "open");
    if (first) todoExpand(first.id);
    return;
  }
  const item = ev.target.closest(".td-item");
  if (!item || ev.target.closest(".rq")) return; // a request's form answers for itself (requests.js)
  const id = item.dataset.id;
  const ob = ev.target.closest(".td-open, .td-alink[data-agent]");
  if (ob) { if (ob.tagName === "A") { if (ev.ctrlKey || ev.metaKey || ev.shiftKey || ev.button) return; ev.preventDefault(); } todoOpenSession(ob); return; }
  if (ev.target.closest(".td-alink.gone")) rsLeave(); // the transcript route replaces the split's history entry
  const ag = ev.target.closest(".td-agent");
  if (ag) { rsLeave(); openDetail(ag.dataset.agent); return; }
  if (ev.target.closest(".td-reptog")) {
    ev.preventDefault();
    const d = item.querySelector("details.td-rep");
    if (d) { d.open = true; todoRepOpen.add(id); d.scrollIntoView({ block: "nearest" }); }
    return;
  }
  if (ev.target.closest(".td-rep > summary")) { const d = ev.target.closest(".td-rep"); if (d.open) todoRepOpen.delete(id); else todoRepOpen.add(id); }
  if (ev.target.closest(".ap-go")) { approvalGo(id, item); return; }
  if (ev.target.closest(".pc-deny")) { pushDeny(id, item); return; }
  if (ev.target.closest(".ap-no")) { todoAct(id, "drop"); return; } // "Not now": no confirm box, the hub denies the request
  if (ev.target.closest(".rv-good")) { reviewVerdict(id, "good", item); return; }
  if (ev.target.closest(".rv-chg")) { reviewNote(id, item); return; }
  if (ev.target.closest(".rv-chatpick")) { const tt = todos.items.find((x) => x.id === id); if (tt && tt.page) openChatPick(tt.page.id, false); return; }
  if (ev.target.closest(".rv-chat")) { const tt = todos.items.find((x) => x.id === id); if (tt && tt.page) pagesChat(false, tt.page.id); return; }
  const rk = ev.target.closest(".rv-kind");
  if (rk) { const st = todos.rv.get(id); if (st) { st.kind = rk.dataset.k; renderTodos(true); } return; }
  if (ev.target.closest(".rv-send")) { reviewVerdict(id, "changes", item); return; }
  if (ev.target.closest(".rv-cancel")) { todos.rv.delete(id); renderTodos(true); return; }
  const setT = todos.items.find((x) => x.id === id);
  if (setT && setT.set && !ev.target.closest(".td-row, .td-agent, .td-open, .td-alink, .td-done, .td-drop") && setClick(ev, setT)) return;
  const opt = ev.target.closest(".td-opt");
  if (opt) {
    if (!item.querySelector(".td-text")) return;
    if (opt.dataset.fill) { todoChoose(item, opt.dataset.fill, ev.shiftKey); return; }
    const box = item.querySelector(".td-text"), n = Number(opt.dataset.n);
    const picked = todoPicked(box.value);
    // A button already in the pending combination, shift-clicked, leaves it.
    if (ev.shiftKey && picked.includes(n)) {
      const rest = picked.filter((x) => x !== n);
      todoFill(item, rest.length ? "ok " + rest.join("+") : "");
      return;
    }
    todoChoose(item, "ok " + n, ev.shiftKey);
    return;
  }
  if (ev.target.closest(".td-row")) {
    if (todos.openId === id) todoCollapse(); else todoExpand(id);
    return;
  }
  const t = todos.items.find((x) => x.id === id);
  if (!t) return;
  if (ev.target.closest(".td-answer-btn")) {
    todoAnswer(id, item.querySelector(".td-text"));
  } else if (ev.target.closest(".td-keep")) {
    todoKeep(id);
  } else if (ev.target.closest(".td-dismiss")) {
    todoAct(id, "dismiss", { reason: ev.target.closest(".td-dismiss").dataset.why || "other" });
  } else if (ev.target.closest(".td-done")) {
    todoAct(id, "done");
  } else if (ev.target.closest(".td-drop")) {
    if (!confirm(`Drop this item?\n\n${t.question}\n\nIt leaves the list and nobody is told.`)) return;
    todoAct(id, "drop");
  }
}

// A typed answer is kept per item (and across reloads), and marks the row.
function onTodoInput(ev) {
  const sb = ev.target.closest && ev.target.closest(".ds-text");
  if (sb) { // a decision set's own words: kept in the page until they are used or saved
    const it = sb.closest(".td-item");
    if (it) todos.setText.set(it.dataset.id + ":" + (sb.dataset.note ? "#note" : sb.dataset.d), sb.value);
    return;
  }
  const ck = ev.target.closest && ev.target.closest(".ap-confirm");
  if (ck) { const it = ck.closest(".td-item"); const ti = it && todos.items.find((x) => x.id === it.dataset.id); if (ti && ti.approval) guState(ti.approval.id).ok = ck.checked; return; }
  if (ev.target.closest && ev.target.closest(".ap-pass")) return; // never a draft: the passphrase lives in its input and nowhere else
  const box = ev.target.closest && ev.target.closest(".td-text");
  const item = box && box.closest(".td-item");
  if (!item) return;
  const id = item.dataset.id;
  const t = todos.items.find((x) => x.id === id);
  if (box.value.trim()) todos.drafts.set(id, { text: box.value, q: t ? t.question : "" });
  else todos.drafts.delete(id);
  saveTodoDrafts();
  todoSyncOpts(item, box.value);
  const chip = item.querySelector(".td-row .td-draft");
  if (chip) chip.hidden = !box.value.trim();
}

// The note on a decision set is kept when the box is left.
function onTodoChange(ev) {
  const nb = ev.target.closest && ev.target.closest(".ds-notebox");
  const item = nb && nb.closest(".td-item");
  const t = item && todos.items.find((x) => x.id === item.dataset.id);
  if (t && t.set && !setLocked(t) && nb.value.trim() !== ((t.set.draft && t.set.draft.note) || "")) setSaveNote(t, nb.value.trim());
}

// Keys. Ctrl/Cmd+Enter sends from any answer box. On the desktop To do page:
// ↑/↓ or j/k open the next or previous item, Enter goes to its answer box,
// Esc leaves the box and then closes the item.
function onTodoKey(ev) {
  if (ev.defaultPrevented || ev.isComposing) return;
  const el = ev.target;
  if (el.classList && el.classList.contains("ap-pass")) {
    if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); const it = el.closest(".td-item"); if (it) approvalGo(it.dataset.id, it); }
    return;
  }
  const ds = el.closest && el.closest(".ds-text:not(.ds-notebox)");
  if (ds && ev.key === "Enter" && !ev.shiftKey && !ev.altKey && !ev.isComposing) { ev.preventDefault(); const u = ds.parentElement.querySelector(".ds-use"); if (u) u.click(); return; }
  const box = el.closest && el.closest(".td-text");
  if (box && ev.key === "Enter" && (ev.ctrlKey || ev.metaKey) && !ev.altKey && !ev.shiftKey) {
    ev.preventDefault();
    todoAnswer(box.closest(".td-item").dataset.id, box);
    return;
  }
  const sp = rsActive() ? rs.el : null; // the split review mode is open: its side panel is where the item is
  if (sp && ev.key === "Escape" && !ev.altKey && !ev.ctrlKey && !ev.metaKey && !anotherLayerOpen() && sp.contains(el)) {
    // Escape in order: the comment being written, then the answer box, then the card.
    if (el.id === "pgs-note") { ev.preventDefault(); $("pgs-notecancel")?.click(); sp.querySelector(".rs-back")?.focus(); return; }
    if (box) { ev.preventDefault(); sp.querySelector(".rs-back")?.focus(); return; }
  }
  if (!isDesktop() || state.view !== "todo" || anotherLayerOpen()) return;
  if (ev.altKey || ev.ctrlKey || ev.metaKey || (ev.shiftKey && !/^Digit[1-9]$/.test(ev.code))) return;
  const page = $("pt-body");
  if (!page || !(el === document.body || page.contains(el) || (sp && sp.contains(el)))) return;
  const k = ev.key;
  const cont = sp || page; // where the open item's buttons are
  if (box) {
    if (k === "Escape") {
      ev.preventDefault();
      const row = todoRowIn(page, box.closest(".td-item").dataset.id);
      if (row) row.focus();
    }
    return;
  }
  if (el.closest("input, textarea, select, a, [contenteditable]")) return;
  if (k === "ArrowDown" || k === "j" || k === "ArrowUp" || k === "k") {
    ev.preventDefault();
    const rows = [...page.querySelectorAll(".td-row")];
    const ids = rows.map((r) => r.closest(".td-item").dataset.id);
    if (!rows.length) return;
    const down = k === "ArrowDown" || k === "j";
    let i = rows.indexOf(el);
    if (i < 0) i = ids.indexOf(todos.openId || todos.lastId);
    i = i < 0 ? (down ? 0 : rows.length - 1) : i + (down ? 1 : -1);
    if (i >= 0 && i < rows.length) todoExpand(ids[i]);
  } else if ((k === "1" || k === "2") && todos.openId && !ev.shiftKey && (() => { const t = todos.items.find((x) => x.id === todos.openId); return t && t.state === "open" && todoIsReview(t); })()) {
    // On a review, 1 is Looks good and 2 opens the Needs changes note.
    ev.preventDefault();
    const it = cont.querySelector(`.td-item[data-id="${CSS.escape(todos.openId)}"]`);
    if (k === "1") reviewVerdict(todos.openId, "good", it); else reviewNote(todos.openId, it);
  } else if ((/^[1-9]$/.test(k) || (ev.shiftKey && /^Digit[1-9]$/.test(ev.code))) && todos.openId) {
    // 1-9 sends that choice; Shift+1-9 adds it to a pending combination.
    const d = ev.shiftKey ? ev.code.slice(5) : k;
    const b = cont.querySelector(`.td-item[data-id="${CSS.escape(todos.openId)}"] .td-opt[data-n="${d}"]`);
    if (b) { ev.preventDefault(); todoKeyPick = true; try { b.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, shiftKey: ev.shiftKey })); } finally { todoKeyPick = false; } }
  } else if (k === "Enter") {
    if (el.closest(".td-acts, .td-g, .td-kept")) return; // a button does what it says
    const row = el.closest(".td-row");
    const id = row ? row.closest(".td-item").dataset.id : todos.openId || todos.lastId;
    if (!id) return;
    ev.preventDefault();
    todoExpand(id, todos.openId === id ? "box" : undefined);
  } else if (k === "Escape" && todos.openId) {
    ev.preventDefault();
    todoCollapse();
  }
}

/* ---------- approval items in To do ---------- */
//
// A to-do of kind "approval" waits for the user's passkey. Slice 1 shows what
// is asked and the Approve with passkey button, which answers the hub's
// challenge. (What an unlock does with it comes later: the item closes when the
// hub accepts the assertion.)

const apBusy = new Set();

function approvalBarHtml(t) {
  const a = t.approval;
  if (guIs(a)) return guBarHtml(t);
  const left = Date.parse(a.expires_at) - Date.now();
  const line = a.state !== "pending" ? `This request is ${esc(a.state)}.` : left > 0 ? `Waiting for your passkey. The request lasts until ${esc(new Date(a.expires_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" }))}.` : "This request expired. Ask again from the host.";
  const can = a.state === "pending" && left > 0 && !apBusy.has(a.id);
  return `<div class="td-form ap-card" data-ap="${escAttr(a.id)}"><div class="sx-note" role="status">${line}</div>
    <div class="td-acts"><button type="button" class="ap-go td-answer-btn"${can ? "" : " disabled"}>${apBusy.has(a.id) ? "Waiting for your passkey…" : "Approve with passkey"}</button><button type="button" class="ap-no">Not now</button></div></div>`;
}

async function approvalGo(id, item) {
  const bar = item.querySelector("[data-ap]");
  const apid = bar && bar.dataset.ap;
  if (!apid || apBusy.has(apid)) return;
  const ti = todos.items.find((x) => x.approval && x.approval.id === apid);
  if (ti && guIs(ti.approval)) { guGo(apid, item, ti.approval); return; }
  if (ti && ti.push) pcStay.add(ti.id); // the card stays and follows the push
  apBusy.add(apid);
  renderTodos(true);
  try {
    if (!sx.csrf) await sxLoad();
    await sxAssert(apid);
    toast("Approved");
  } catch (e) {
    toast(e.message || "Not approved", true);
  } finally {
    apBusy.delete(apid);
    await loadTodos();
    if (ti && ti.push) pcShowResult(ti.id);
  }
}

/* ---------- the push approval card (issue #3, slice 5c) ---------- */
//
// A worker's `comebye push request` files an approval item with t.push: what the hub read on the worktree's host
// (pushgate.go). The card shows it all before the passkey: host, repository, branch, the pinned tip, the remote and its
// URL, the commits and the diffstat, the exact text the passkey approves, and the machine whose SSH agent signs. Approve
// with passkey or Deny; once acted on, the item keeps its place and the card follows the push to its result.

const PC_OUT = {
  pushed: ["pushed", "st-answered", "Pushed"],
  up_to_date: ["up to date", "st-answered", "Already there"],
  rejected: ["rejected", "st-err", "Rejected: the remote has moved"],
  refused: ["nothing ran", "st-err", "Nothing ran"],
  timeout: ["stopped", "st-err", "Stopped"],
  failed: ["failed", "st-err", "Failed"],
};
const PC_LAPSE = 120e3; // the hub's gateUse: an approval not spent by then never runs
const pcLapseTimers = new Map();

const PC_SHOW = 8; // commits listed before the rest fold away
const pcCommitsHtml = (cs, from, n = Infinity) => `<ol class="pc-commits">${cs.slice(from, from + n).map((c) =>
  `<li><code title="${escAttr(c.sha)}">${esc(c.sha.slice(0, 7))}</code><span>${esc(c.subject)}</span></li>`).join("")}</ol>`;
const pcTitle = (t) => `Push ${t.push.branch} to ${t.push.remote}`;
const pcShort = (sha) => String(sha || "").slice(0, 12);

// pcPhase is where a push item stands: ask (waiting for the passkey), lapsed (expired or never ran), denied, approved
// (waiting for the worker's call), running, or done (t.push.result).
function pcPhase(t) {
  const p = t.push, a = t.approval;
  if (p.result) return "done";
  if (p.started_at) return "running";
  if (a.state === "approved") {
    const at = Date.parse(t.closed_at || t.updated_at);
    return Number.isNaN(at) || Date.now() - at < PC_LAPSE ? "approved" : "lapsed";
  }
  if (a.state === "denied") return "denied";
  if (a.state === "expired" || Date.parse(a.expires_at) <= Date.now() || (a.state === "pending" && t.state !== "open")) return "expired";
  return "ask";
}

function pcChip(t) {
  const ph = pcPhase(t);
  if (ph === "done") { const o = PC_OUT[t.push.result.outcome] || PC_OUT.failed; return `<span class="td-chip ${o[1]}">${esc(o[0])}</span>`; }
  if (ph === "running") return `<span class="td-chip st-surf">pushing…</span>`;
  if (ph === "approved") return `<span class="td-chip st-surf">approved</span>`;
  if (ph === "denied") return `<span class="td-chip st-err">denied</span>`;
  if (ph === "lapsed") return `<span class="td-chip st-warn">never ran</span>`;
  if (ph === "expired") return `<span class="td-chip st-warn">expired</span>`;
  return `<span class="td-chip st-open">open</span>`;
}

// pcStatHtml draws git's --stat lines as a table: the path, the count and its bar of + and -.
function pcStatHtml(stat) {
  let rows = [];
  const sums = [];
  for (const raw of String(stat || "").split("\n")) {
    const l = raw.trim();
    if (!l) continue;
    const m = l.match(/^(.+?)\s*\|\s*(\d+|Bin\b.*?)\s*([+-]*)$/);
    if (!m) { sums.push(l); continue; }
    const plus = (m[3].match(/\+/g) || []).length, minus = (m[3].match(/-/g) || []).length;
    rows.push({ f: m[1], n: m[2], plus, minus });
  }
  // The bar: git's own scale (its count of + and -), drawn as two blocks in proportion, the longest the column's width.
  const most = Math.max(1, ...rows.map((r) => r.plus + r.minus));
  rows = rows.map((r) => `<li><span class="pc-sf">${esc(r.f)}</span><span class="pc-sn">${esc(r.n)}</span><span class="pc-sb" aria-hidden="true">${
    r.plus ? `<i class="pc-add" style="width:${(100 * r.plus / most).toFixed(1)}%"></i>` : ""}${r.minus ? `<i class="pc-del" style="width:${(100 * r.minus / most).toFixed(1)}%"></i>` : ""}</span></li>`);
  return (rows.length ? `<ul class="pc-stat">${rows.join("")}</ul>` : "") + sums.map((x) => `<div class="pc-sum">${esc(x)}</div>`).join("");
}

function pushCardHtml(t) {
  const p = t.push, host = esc(p.host), wait = p.sign_wait || 60;
  const n = (p.commits || []).length + (p.more || 0);
  const text = t.approval.subject || String(t.question || "").replace(/^Approve: /, "");
  // Once acted on, what came of it leads the card.
  let h = `<div class="pc-card" data-pc="${escAttr(t.id)}">${pcResultHtml(t)}
    <dl class="pc-grid">
      <dt>Host</dt><dd><b>${host}</b></dd>
      <dt>Repository</dt><dd>${esc(p.repo)}</dd>
      <dt>Branch</dt><dd><code>${esc(p.branch)}</code></dd>
      <dt>Tip</dt><dd><code class="pc-tip" title="${escAttr(p.tip)}">${esc(pcShort(p.tip))}</code> <span class="pc-pin">pinned: this commit is what is pushed</span></dd>
      <dt>Remote</dt><dd><code>${esc(p.remote)}</code> <span class="pc-url">${esc(p.url)}</span></dd>
    </dl>`;
  if (p.base || n) {
    h += `<div class="pc-sec"><div class="pc-h">${n} ${n === 1 ? "commit" : "commits"}${p.base ? ` not in <code>${esc(p.base)}</code>` : ""}</div>
      ${pcCommitsHtml(p.commits || [], 0, PC_SHOW)}${(p.commits || []).length > PC_SHOW
        ? `<details class="pc-fold"><summary>${(p.commits || []).length - PC_SHOW} more</summary>${pcCommitsHtml(p.commits, PC_SHOW)}</details>` : ""}${
        p.more ? `<div class="pc-more">and ${p.more} more, not listed</div>` : ""}</div>`;
  }
  if (p.diffstat) h += `<div class="pc-sec"><div class="pc-h">Changes</div>${pcStatHtml(p.diffstat)}</div>`;
  h += `<div class="pc-sec pc-who">${p.url_kind === "file"
    ? `<p><b>${host}</b> runs the push. The remote is a path on ${host}, so no SSH agent is asked.</p>`
    : `<p><b>${host}</b> runs the push, signed by the SSH agent of ${host}'s comebye. That agent may ask you to confirm: it has ${wait} seconds to sign.</p>`}
    <p class="pc-how">One plain <code>git push ${esc(p.remote)} ${esc(pcShort(p.tip))}:refs/heads/${esc(p.branch)}</code>, run once: never forced, never retried. If the remote has moved, it fails and you look again.</p>
    <div class="pc-exact"><span>Your passkey approves exactly</span><code>${esc(text)}</code></div></div>`;
  return h + `</div>`;
}

// pcResultHtml is what came of the item, kept on it once acted on.
function pcResultHtml(t) {
  const p = t.push, a = t.approval, host = esc(p.host), ph = pcPhase(t);
  if (ph === "done") {
    const r = p.result, o = PC_OUT[r.outcome] || PC_OUT.failed;
    const at = Date.parse(r.at);
    const line = r.outcome === "pushed" ? `${esc(pcShort(r.tip))} is on <code>${esc(r.branch)}</code> at ${esc(r.remote)}.`
      : r.outcome === "up_to_date" ? `${esc(r.remote)} already had <code>${esc(r.branch)}</code> at ${esc(pcShort(r.tip))}: nothing to push.`
      : r.outcome === "rejected" ? `${esc(r.remote)} refused it: someone pushed to <code>${esc(r.branch)}</code> first. Nothing was forced or retried.`
      : r.outcome === "refused" ? "The push could not run as you approved it, so nothing ran."
      : r.outcome === "timeout" ? "The SSH agent did not sign in time, or the push ran too long, so it was stopped."
      : "git did not finish the push.";
    return `<div class="pc-res ${r.ok ? "ok" : "bad"}" role="status"><div class="pc-rh"><b>${esc(o[2])}</b>${Number.isNaN(at) ? "" : ` <span class="pc-at">${esc(fmtAgo(at))} ago</span>`}</div>
      <p>${line}</p>${(r.lines || []).length ? `<pre class="pc-git">${esc(r.lines.join("\n"))}</pre>` : ""}</div>`;
  }
  if (ph === "running") return `<div class="pc-res run" role="status"><div class="pc-rh"><b>Pushing</b></div><p>${host} is pushing now.${p.url_kind === "file" ? "" : ` If its SSH agent asks, confirm there.`}</p></div>`;
  if (ph === "approved") return `<div class="pc-res run" role="status"><div class="pc-rh"><b>Approved</b></div><p>The push starts on ${host} when the worker's request comes back.</p></div>`;
  if (ph === "lapsed") return `<div class="pc-res bad" role="status"><div class="pc-rh"><b>Never ran</b></div><p>You approved it, but the worker's request did not come back within two minutes. Nothing was pushed; the worker can ask again.</p></div>`;
  if (ph === "denied") return `<div class="pc-res bad" role="status"><div class="pc-rh"><b>Denied</b></div><p>${a.note && a.note !== "denied" ? esc(a.note) + ". " : ""}Nothing was pushed.</p></div>`;
  if (ph === "expired") return `<div class="pc-res bad" role="status"><div class="pc-rh"><b>Expired</b></div><p>The request ran out before it was approved. Nothing was pushed; the worker can ask again.</p></div>`;
  return "";
}

function pushBarHtml(t) {
  const a = t.approval, ph = pcPhase(t), busy = apBusy.has(a.id);
  if (ph === "approved" && !pcLapseTimers.has(t.id)) {
    const left = PC_LAPSE - (Date.now() - Date.parse(t.closed_at || t.updated_at)) + 500;
    pcLapseTimers.set(t.id, setTimeout(() => renderTodos(true), Math.max(left, 0)));
  }
  if (ph !== "ask") return "";
  const until = esc(new Date(a.expires_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" }));
  return `<div class="td-form ap-card pc-bar" data-ap="${escAttr(a.id)}"><div class="sx-note" role="status">${busy ? "Waiting for your passkey…" : `Waiting for your passkey. The request lasts until ${until}.`}</div>
    <div class="td-acts"><button type="button" class="ap-go td-answer-btn"${busy ? " disabled" : ""}>${busy ? "Waiting for your passkey…" : "Approve with passkey"}</button><button type="button" class="pc-deny"${busy ? " disabled" : ""}>Deny</button></div></div>`;
}

async function pushDeny(id, item) {
  const bar = item.querySelector("[data-ap]");
  const apid = bar && bar.dataset.ap;
  if (!apid || apBusy.has(apid)) return;
  pcStay.add(id);
  apBusy.add(apid);
  renderTodos(true);
  try {
    if (!sx.csrf) await sxLoad();
    await sxCall("POST", `/api/approvals/${encodeURIComponent(apid)}/respond`, { deny: true });
    toast("Denied: nothing is pushed");
  } catch (e) {
    toast(e.message || "Not denied", true);
  } finally {
    apBusy.delete(apid);
    todos.loadedAt = 0;
    await loadTodos();
    pcShowResult(id);
  }
}

// pcShowResult brings the result at the head of push item id's card into view.
function pcShowResult(id) {
  for (const el of document.querySelectorAll(`.td-item[data-id="${CSS.escape(id)}"] .pc-res`)) {
    const sc = el.closest(".td-scroll");
    if (sc && sc.scrollHeight > sc.clientHeight) sc.scrollTop = 0;
    el.scrollIntoView?.({ block: "nearest" });
  }
}

/* ---------- GPG unlock (issue #3, slice 3) ---------- */
//
// The items "GPG is locked on HOST" (action gpg-unlock), "Set up GPG unlock
// on HOST" (gpg-setup) and "Add a passkey to GPG unlock on HOST"
// (gpg-add-passkey: the set-up card again, for the passkey the request names). The host made a signed request; this page checks what
// it can of it (unlockcrypto.js), asks the passkey for an assertion with a PRF salt
// that names the host and its keys, derives K from the PRF output, seals K to
// the request's one-use key and posts the assertion and the sealed K. At setup
// it also encrypts the typed passphrase under K (the blob) and posts that. The
// hub relays everything to the host, which checks it again itself and unlocks.
//
// Secrets: the passphrase sits in its input until the passkey has answered, then
// is read once and the input is emptied; the PRF output and K are typed arrays
// that are zeroed as soon as they are used. Nothing is put in storage, in a
// draft or in the DOM, and the hub is never sent any of them in the clear.
// Any passkey with PRF; PRF required: with no PRF result nothing is sent.

const GU_ACTIONS = new Set(["gpg-unlock", "gpg-setup", "gpg-add-passkey"]);
const guSetup = (a) => a.action === "gpg-setup" || a.action === "gpg-add-passkey"; // the passphrase is typed
const GU_LIFE = "8 hours"; // fixed on the host; the card says so and has no picker
const guIs = (a) => !!a && GU_ACTIONS.has(a.action);
const guItems = new Set(); // to-do ids whose passkey prompt this page is answering now
const gu = new Map(); // approval id -> { st: idle|loading|ready|err, d, info, err, ok, msg }

function guState(id) {
  let g = gu.get(id);
  if (!g) { g = { st: "idle", ok: false, msg: "", err: "" }; gu.set(id, g); }
  return g;
}

async function guLoad(id) {
  const g = guState(id);
  if (g.st !== "idle") return;
  g.st = "loading";
  try {
    const d = await api(`/api/approvals/${encodeURIComponent(id)}`);
    g.d = d;
    g.info = await CBUnlock.checkRequest(d.approval.request, d.challenge, d.approval.host, d.rp_id, Math.floor(Date.now() / 1000));
    g.st = "ready";
  } catch (e) { g.st = "err"; g.err = e.message || "The request could not be read."; }
  for (const k of [...gu.keys()]) if (!todos.items.some((t) => t.approval && t.approval.id === k)) gu.delete(k);
  renderTodos();
}

// guHostMsg words what a host refused, for the user and not a developer.
function guHostMsg(m, host) {
  m = String(m || "");
  if (/does not unlock the key/.test(m)) return "That passphrase is not the key's, so nothing was stored or unlocked. Run `comebye gpg unlock` on " + host + " and try again.";
  if (/not one this host trusts/.test(m)) return host + " does not trust that passkey. Run `comebye gpg setup` there to pin it.";
  if (/unknown, already used|expired/.test(m)) return "This request is used up or has expired. Run `comebye gpg unlock` on " + host + " for a new one.";
  if (/does not open the stored passphrase|cannot be read/.test(m)) return "This passkey is not the one the passphrase was stored with. Use that passkey, or run `comebye gpg reset` on " + host + " and set up again.";
  if (/another address than this hub/.test(m)) return "The passkey was used on another address than the hub's. Open the app at the hub's own address and try again.";
  if (/no passphrase is stored/.test(m)) return "No passphrase is stored on " + host + " yet. Run `comebye gpg setup` there.";
  return m;
}

function guErrMsg(e, host) {
  if (e && e.code === "host_refused") return guHostMsg(e.message, host);
  if (e && (e.name === "NotAllowedError" || e.name === "AbortError" || e.name === "InvalidStateError")) return sxWebAuthnMsg(e);
  return (e && e.message) || "Not unlocked.";
}

// guRich escapes a message and shows its `commands` as code.
const guRich = (m) => esc(m).replace(/`([^`]+)`/g, "<code>$1</code>");

function guBarHtml(t) {
  const a = t.approval, g = guState(a.id), setup = guSetup(a), add = a.action === "gpg-add-passkey";
  const left = Date.parse(a.expires_at) - Date.now();
  const pending = a.state === "pending" && left > 0;
  if (pending) guLoad(a.id);
  const busy = apBusy.has(a.id);
  const at = (iso) => esc(new Date(iso).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }));
  const host = esc(a.host);
  let h = `<div class="td-form ap-card gu-card" data-ap="${escAttr(a.id)}" data-gu="${setup ? "setup" : "unlock"}">`;
  h += `<p class="sx-note gu-life">${add ? `Adds a passkey to GPG unlock on <b>${host}</b>: stores the passphrase of its GPG key sealed under that passkey, then unlocks it.` : setup ? `Stores the passphrase of the GPG key on <b>${host}</b> sealed under your passkey, then unlocks it.` : `Unlocks the GPG key on <b>${host}</b>.`} The unlock lasts <b>${GU_LIFE}</b>, then it locks again.</p>`;
  if (a.state === "denied" && a.note) {
    h += `<p class="sx-msg err" role="alert">Not unlocked. ${guRich(guHostMsg(a.note, a.host))}</p>
      <div class="td-acts"><button type="button" class="ap-no">Dismiss</button></div></div>`;
    return h;
  }
  if (!pending) {
    h += a.action === "gpg-unlock" && (a.state === "expired" || a.state === "pending")
      ? `<p class="sx-note" role="status">That request ran out. ${host} sends a fresh one within a minute and this item keeps its place; if nothing comes, run <code>comebye gpg unlock</code> there.</p>
      <div class="td-acts"><button type="button" class="ap-no">Not now</button></div></div>`
      : `<p class="sx-note" role="status">This request is ${esc(a.state === "pending" ? "expired" : a.state)}. Run <code>comebye gpg unlock</code> on ${host} for a new one.</p>
      <div class="td-acts"><button type="button" class="ap-no">Dismiss</button></div></div>`;
    return h;
  }
  if (g.st === "err") {
    h += `<p class="sx-msg err" role="alert">${guRich(g.err)}</p><div class="td-acts"><button type="button" class="ap-no">Dismiss</button></div></div>`;
    return h;
  }
  if (setup && g.st === "ready") {
    h += `<div class="gu-fp"><span class="sx-note">Host key fingerprint (from the request)</span><code class="sx-fp gu-fpv">${esc(g.info.fingerprint)}</code></div>
      <label class="gu-check"><input type="checkbox" class="ap-confirm"${g.ok ? " checked" : ""}> <span>It matches what <code>comebye gpg setup</code> printed on ${host}</span></label>
      <label class="sx-note" for="gu-pass-${escAttr(a.id)}">Passphrase of the GPG key</label>
      <input type="password" class="ap-pass" id="gu-pass-${escAttr(a.id)}" autocomplete="off" autocapitalize="off" autocorrect="off" spellcheck="false" enterkeyhint="go" maxlength="1024" aria-describedby="gu-pn-${escAttr(a.id)}">
      <p class="sx-note" id="gu-pn-${escAttr(a.id)}">Typed once. It is encrypted here under a key only your passkey can make; neither this app nor the hub keeps it.</p>`;
  }
  if (g.st === "ready") {
    const names = guCreds(g.d, g.info).map((c) => c.name).filter(Boolean);
    if (names.length) h += `<p class="sx-note gu-keys">${names.length > 1 ? "Passkeys" : "Passkey"} that can answer: ${names.map((n) => `<b>${esc(n)}</b>`).join(", ")}</p>`;
  }
  h += `<div class="sx-note" role="status">${g.st === "loading" || g.st === "idle" ? "Reading the request…" : `Waiting for your passkey. The request lasts until ${at(a.expires_at)}.`}</div>`;
  if (g.msg) h += `<p class="sx-msg err" role="alert">${guRich(g.msg)}</p>`;
  h += `<div class="td-acts"><button type="button" class="ap-go td-answer-btn"${g.st === "ready" && !busy ? "" : " disabled"}>${busy ? "Waiting for your passkey…" : add ? "Add passkey" : setup ? "Set up with passkey" : "Unlock with passkey"}</button><button type="button" class="ap-no">Not now</button></div></div>`;
  return h;
}

// guCreds is the passkeys this request may be answered with: the ones the
// host's signed request names (creds), with the hub's names for them; a host
// from before creds gets every registered passkey, as before.
function guCreds(d, info) {
  const known = d.credentials || [];
  if (!info || !info.creds) return known;
  return info.creds.map((id) => ({ id, name: (known.find((c) => c.id === id) || {}).name || "" }));
}

// guRepaint redraws the list and puts back what is typed in the passphrase
// box (a redraw makes a new one): the secret moves from the old input to the
// new, never anywhere else.
function guRepaint(apid) {
  const sel = `.gu-card[data-ap="${CSS.escape(apid)}"] .ap-pass`;
  const typed = [...document.querySelectorAll(sel)].map((e) => e.value).find(Boolean) || "";
  renderTodos(true);
  if (typed) for (const e of document.querySelectorAll(sel)) e.value = typed;
}

async function guGo(apid, item, a) {
  const g = guState(apid);
  if (apBusy.has(apid)) return;
  const setup = guSetup(a);
  const say = (m) => { g.msg = m; guRepaint(apid); };
  if (g.st !== "ready") { say(g.st === "err" ? g.err : "Still reading the request: try again in a moment."); return; }
  const box = item.querySelector(".ap-pass");
  if (setup) {
    if (!g.ok) { say("Compare the fingerprint with the terminal first, then tick the box."); return; }
    if (!box || !box.value) { say("Type the passphrase of the GPG key."); return; }
  }
  if (!sxSupported()) { say("This browser cannot use a passkey here: it needs a secure (https) address."); return; }
  const btn = item.querySelector(".ap-go");
  apBusy.add(apid);
  guItems.add(item.dataset.id);
  g.msg = "";
  if (btn) { btn.disabled = true; btn.textContent = "Waiting for your passkey…"; } // in place: a redraw would lose the typed passphrase
  let prf = null, k = null, pass = null;
  try {
    const { d, info } = g;
    if (!sx.csrf) await sxLoad();
    const salt = await CBUnlock.prfSalt(info.host, info.keygrips);
    let cred;
    try {
      cred = await navigator.credentials.get({ publicKey: {
        challenge: CBUnlock.unb64(d.challenge), rpId: d.rp_id, userVerification: "required", timeout: 60000,
        allowCredentials: guCreds(d, info).map((c) => ({ type: "public-key", id: CBUnlock.unb64(c.id) })),
        extensions: { prf: { eval: { first: salt } } },
      } });
    } catch (e) { throw new Error(sxWebAuthnMsg(e)); }
    if (!cred) throw new Error("No passkey answered.");
    const ext = cred.getClientExtensionResults ? cred.getClientExtensionResults() : {};
    const first = ext.prf && ext.prf.results && ext.prf.results.first;
    if (!first) throw new Error(SX_NO_PRF + " Nothing was sent.");
    prf = new Uint8Array(first);
    k = await CBUnlock.deriveK(prf);
    CBUnlock.wipe(prf);
    const body = {
      credential_id: sxB64(cred.rawId), client_data_json: sxB64(cred.response.clientDataJSON),
      authenticator_data: sxB64(cred.response.authenticatorData), signature: sxB64(cred.response.signature),
      sealed: await CBUnlock.seal(info.curve, info.pub, info.challenge, k),
    };
    if (setup) {
      pass = new TextEncoder().encode(box.value);
      box.value = "";
      body.blob = await CBUnlock.encryptBlob(k, info.host, info.keygrips, pass);
    }
    const res = await sxCall("POST", `/api/approvals/${encodeURIComponent(apid)}/respond`, body);
    const until = res.unlocked_until ? new Date(res.unlocked_until).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : "";
    const added = a.action === "gpg-add-passkey" ? "Passkey added. " : "";
    toast(added + (until ? `Unlocked until ${until}` : "Unlocked"));
    gu.delete(apid);
  } catch (e) {
    if (window.__guDebug) console.log("guGo failed:", e && e.name, e && e.message);
    g.msg = guErrMsg(e, a.host);
  } finally {
    CBUnlock.wipe(prf); CBUnlock.wipe(k); CBUnlock.wipe(pass);
    prf = k = pass = null; // the typed passphrase was emptied from its input when read; a cancelled passkey prompt keeps what was typed
    await loadTodos(); // still busy: the item this answer just closed is not "closed elsewhere"
    guItems.delete(item.dataset.id);
    apBusy.delete(apid);
    guRepaint(apid);
  }
}
// todos: the open ones, and the last 20 answered (the first to go when the store is full).
const todoSaved = (lean) => {
  const open = todos.items.filter((t) => t && t.state === "open");
  const rest = lean ? [] : todos.items.filter((t) => t && t.state !== "open").slice(0, 20);
  return open.length || rest.length ? { todos: cacheCut(open.concat(rest), 4000), open: todos.open, answered: todos.answered } : null;
};
cacheItem("todos", {
  src: todosSrc,
  get: () => (todos.on === true ? todoSaved(false) : null),
  lean: () => (todos.on === true ? todoSaved(true) : null),
  put: (d) => {
    if (!d || !Array.isArray(d.todos) || !d.todos.length) return false;
    todos.on = true;
    todos.items = d.todos;
    todos.open = d.open | 0;
    todos.answered = d.answered | 0;
  },
  drop: () => { todos.on = null; todos.items = []; todos.open = 0; todos.answered = 0; },
});
