// Comebye, Status: the screen, the hub's checks, test runs and their logs. One of the app's plain scripts, loaded in
// web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ UNAUTHORIZED_MSG agentHash agentId agentsSrc api clockAt cpOut esc escAttr fmtAgo hostStatus isLocal
//         ledgerSrc lsSet multiHost openPage openPopName patchHTML ptrSync repoDamageList setUnauthorized srcStale
//         srcWaitHtml state
//   list: BOARD_MODE_KEY board boardGoTodo boardHtml boardMarkSeen emptyHtml isDesktop ledger loadBoard
//   chat: openDetail
//   removals: fmtBytes openParkSheet
//   transcripts: rcLastSeen
//   summaries: loadSums
"use strict";

// ---- Test runs (#138): a test VM reports its busy slots (tools/ci/remote.sh writes one record per run on the VM,
// internal/testruns reads them), each with the agent that started it when there was one. Shown on the VM's row in
// Peers › Hosts, with a ticking elapsed time, and on the starting agent's row ("testing on kv-a (slot 2/4)"). A host
// too old to report runs shows none.
function testRunsOf(h) {
  return h && Array.isArray(h.test_runs) ? h.test_runs.filter((r) => r && r.id && !Number.isNaN(Date.parse(r.started))) : [];
}
function runIsAgent(r, a) {
  return !!r.agent && (r.agent === agentId(a) || r.agent === `${a.host}/${a.pane_id}` || (isLocal(a) && r.agent === `${state.localHost}/${a.pane_id}`));
}
function runAgent(r) { return r.agent ? (state.agents || []).find((a) => runIsAgent(r, a)) || null : null; }
// runsOfAgent: [{host, run}] for every run the agent started, on any host.
function runsOfAgent(a) {
  const out = [];
  for (const h of state.hosts || []) for (const r of testRunsOf(h)) if (runIsAgent(r, a)) out.push({ host: h.name, run: r });
  return out;
}
// fmtRunFor: how long a run has gone, to the second: "45 s", "3 min 12 s", "1 h 04 min".
function fmtRunFor(ms) {
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return s + " s";
  if (s < 3600) return `${Math.floor(s / 60)} min ${s % 60} s`;
  return `${Math.floor(s / 3600)} h ${String(Math.floor(s / 60) % 60).padStart(2, "0")} min`;
}
const runSlot = (r) => `slot ${r.slot | 0}/${r.slots | 0}`;
// The busy slots under a host's card in Peers › Hosts. The elapsed times are filled in (and ticked) by runTick, so the
// list's HTML stays the same from one second to the next.
function runsHtml(h) {
  const runs = testRunsOf(h);
  if (!runs.length) return "";
  const li = runs.map((r) => {
    const a = runAgent(r);
    const nm = a ? (a.name || a.terminal_title_stripped || a.display_agent || a.agent || a.pane_id) : "";
    const who = a ? `<a class="tr-agent" href="${esc(agentHash(a))}">${esc(nm)}</a>` : r.agent ? `<span class="tr-agent">${esc(r.agent)}</span>` : "";
    const from = [who ? "" : r.from ? "from " + esc(r.from) : "", r.branch ? `<span class="tr-branch">${esc(r.branch)}</span>` : ""].filter(Boolean).join(" · ");
    const title = `${r.suite} run ${r.id}${r.head ? " at " + r.head.slice(0, 12) : ""}${r.from ? ", started from " + r.from : ""}`;
    return `<li class="tr-run" title="${escAttr(title)}"><span class="tr-what">${esc(r.suite || "run")} · ${esc(runSlot(r))} · <span class="tr-for" data-tr-at="${Date.parse(r.started)}"></span></span>${
      who || from ? `<span class="tr-who">${[who, from].filter(Boolean).join(" · ")}</span>` : ""}</li>`;
  }).join("");
  return `<ul class="tr-runs" aria-label="${escAttr(`Test runs on ${h.name}`)}">${li}</ul>`;
}
// runTick fills in every run's elapsed time, once a second while any is on screen; while the hosts come from an old
// answer (the hub is out of reach) it says when the run started instead of counting on.
const runTicker = { timer: 0 };
function runTick() {
  const els = document.querySelectorAll(".tr-for[data-tr-at]"), ago = document.querySelectorAll(".tr-ago[data-tr-end]");
  if (!els.length && !ago.length) { clearInterval(runTicker.timer); runTicker.timer = 0; return; }
  const old = srcStale(agentsSrc), now = Date.now();
  for (const el of els) {
    const at = +el.dataset.trAt, t = old ? "since " + clockAt(at) : fmtRunFor(now - at);
    if (el.textContent !== t) el.textContent = t;
  }
  for (const el of ago) {
    const t = fmtAgo(+el.dataset.trEnd) + " ago";
    if (el.textContent !== t) el.textContent = t;
  }
  if (!runTicker.timer) runTicker.timer = setInterval(runTick, 1000);
}
// ---- Finished runs (#138, slices 3-4): a test VM reports its last 20 (newest first), and the hub keeps them while
// the VM sleeps. Each has its exit status, how long the suite took, the node's CPU and NVMe °C at the start and the
// end, and whether the VM keeps the tail of its output ("Log" reads it from the VM, through the hub).
function testHistOf(h) {
  return h && Array.isArray(h.test_history)
    ? h.test_history.filter((r) => r && r.id && typeof r.rc === "number" && !Number.isNaN(Date.parse(r.ended))) : [];
}
// runResult: pass, fail, or stopped (the run was stopped: Ctrl-C, a dropped link, a TERM or KILL), and its words.
function runResult(r) {
  if (r.rc === 0) return { cls: "pass", text: "passed" };
  if (r.rc === 130 || r.rc === 143 || r.rc === 137) return { cls: "stop", text: `stopped (exit ${r.rc})` };
  return { cls: "fail", text: `failed (exit ${r.rc})` };
}
function runTemps(r) {
  const one = (name, a, b) => a == null && b == null ? "" : `${name} ${a == null ? "?" : a}→${b == null ? "?" : b} °C`;
  return [one("CPU", r.cpu_start, r.cpu_end), one("NVMe", r.nvme_start, r.nvme_end)].filter(Boolean).join(" · ");
}
// Whether a host's Recent runs list is open: what the user last chose for it, else open on a wide screen and closed
// on a phone.
const runHistOpen = {};
const runHistWide = () => !matchMedia("(max-width: 699px)").matches;
function histHtml(h) {
  const runs = testHistOf(h);
  if (!runs.length) return "";
  const open = h.name in runHistOpen ? runHistOpen[h.name] : runHistWide();
  const failed = runs.filter((r) => runResult(r).cls === "fail").length;
  const li = runs.map((r) => {
    const res = runResult(r), a = runAgent(r);
    const nm = a ? (a.name || a.terminal_title_stripped || a.display_agent || a.agent || a.pane_id) : "";
    const who = a ? `<a class="tr-agent" href="${esc(agentHash(a))}">${esc(nm)}</a>` : r.agent ? `<span class="tr-agent">${esc(r.agent)}</span>` : r.from ? "from " + esc(r.from) : "";
    const temps = runTemps(r);
    const title = `${r.suite} run ${r.id}${r.head ? " at " + r.head.slice(0, 12) : ""}, ${res.text}, ${runSlot(r)}${r.from ? ", started from " + r.from : ""}${r.branch ? ", " + r.branch : ""}`;
    return `<li class="tr-done ${res.cls}" title="${escAttr(title)}"><span class="tr-what"><span class="tr-res">${esc(res.cls === "pass" ? "pass" : res.cls === "stop" ? "stopped" : "fail")}</span> ${esc(r.suite || "run")} · ${esc(fmtRunFor((r.secs | 0) * 1000))} · <span class="tr-ago" data-tr-end="${Date.parse(r.ended)}">${esc(fmtAgo(Date.parse(r.ended)))} ago</span></span>${
      who || r.branch ? `<span class="tr-who">${[who, r.branch ? `<span class="tr-branch">${esc(r.branch)}</span>` : ""].filter(Boolean).join(" · ")}</span>` : ""}${
      temps ? `<span class="tr-temps">${esc(temps)}</span>` : ""}${
      r.log ? `<button type="button" class="tr-log" data-tr-host="${escAttr(h.name)}" data-tr-id="${escAttr(r.id)}" aria-label="${escAttr(`Log of ${r.suite} run, ${res.text}`)}">Log</button>` : ""}</li>`;
  }).join("");
  return `<details class="tr-hist" data-tr-hist="${escAttr(h.name)}"${open ? " open" : ""}><summary>Recent runs <span class="tr-sum">· ${runs.length}${failed ? ` · <span class="tr-nfail">${failed} failed</span>` : ""}</span></summary><ul aria-label="${escAttr(`Recent test runs on ${h.name}`)}">${li}</ul></details>`;
}
// The agent's last finished run on any host, when it has one from the last day.
function lastRunOfAgent(a) {
  let best = null;
  for (const h of state.hosts || []) for (const r of testHistOf(h)) {
    if (runIsAgent(r, a) && (!best || Date.parse(r.ended) > Date.parse(best.run.ended))) best = { host: h.name, run: r };
  }
  return best && Date.now() - Date.parse(best.run.ended) < 86400e3 ? best : null;
}

// The starting agent's row: "testing on kv-a (slot 2/4)", one line for all its runs; else its last finished run's
// result ("tests failed on kv-a · 5m ago").
function testingHtml(a) {
  const runs = runsOfAgent(a);
  if (!runs.length) {
    const l = lastRunOfAgent(a);
    if (!l) return "";
    const res = runResult(l.run);
    return `<div class="why quiet tr-last ${res.cls}" title="${escAttr(`${l.run.suite} on ${l.host}, ${res.text}, ${fmtRunFor((l.run.secs | 0) * 1000)}${l.run.branch ? ", " + l.run.branch : ""}`)}">${
      esc(`${l.run.suite || "tests"} ${res.cls === "pass" ? "passed" : res.cls === "stop" ? "stopped" : "failed"} on ${l.host} · ${fmtAgo(Date.parse(l.run.ended))} ago`)}</div>`;
  }
  const t = "testing on " + runs.map((x) => `${x.host} (${runSlot(x.run)})`).join(", ");
  return `<div class="why quiet tr-on" title="${escAttr(runs.map((x) => `${x.run.suite} on ${x.host}, ${runSlot(x.run)}${x.run.branch ? ", " + x.run.branch : ""}`).join("; "))}">${esc(t)}</div>`;
}

// Each host reports how full its temporary directory is (on many Linux hosts
// /tmp is RAM, and agents' scratch files fill it). Shown on Status, red above
// the host's own warning threshold.
function tmpHosts() { return (state.hosts || []).filter((h) => h.tmp && h.tmp.total > 0); }

// The transcript index's state, on the Status page too, so a timer that has
// stopped shows without opening Search (GET /api/recall/status, the same state
// the Search screen's "indexed N min ago" reads).
const idx = { st: null, at: 0, inflight: false };

async function loadIdx() {
  if (idx.inflight || Date.now() - idx.at < 30000) return;
  idx.inflight = true;
  try { idx.st = await api("/api/recall/status"); } catch { idx.st = null; } finally { idx.inflight = false; idx.at = Date.now(); }
  for (const el of [$("ps-body"), $("ss-body"), $("sp-st")]) if (el) el._html = "";
  renderStatus();
}

function idxCardHtml() {
  const st = idx.st;
  if (!st || !st.state || st.state === "unavailable") return "";
  const at = typeof rcLastSeen === "function" ? rcLastSeen(st) : NaN;
  const ago = Number.isNaN(at) ? "" : fmtAgo(at) + " ago";
  let msg, bad = true, head = "Transcript index";
  if (st.state === "ok") {
    bad = false;
    const hosts = (st.hosts || []).length;
    msg = `indexed ${ago || "just now"} · ${st.sessions} ${st.sessions === 1 ? "session" : "sessions"}${hosts ? ` on ${hosts} ${hosts === 1 ? "host" : "hosts"}` : ""}`;
  } else if (st.state === "stale") { head = "Transcript index is not updating"; msg = `last indexed ${ago || "a long time ago"}: the timer may have stopped. Search shows older results.`; }
  else if (st.state === "missing") { head = "No transcript index"; msg = "This host has not built one yet. The timer (comebye archive index --all-hosts --if-changed) builds it."; }
  else { head = "Transcript index is out of date"; msg = "It is an older version: the next comebye archive index rebuilds it."; }
  return `<section class="st-proj${bad ? " hot" : ""}" aria-label="Transcript index"><div class="st-ph">${esc(head)}</div><div class="st-row idx-row"><span class="st-m${bad ? " warn" : ""}">${esc(msg)}</span></div></section>`;
}

function tmpCardHtml() {
  const hs = tmpHosts();
  if (!hs.length) return "";
  // Two different problems: the temporary directory itself filling up (agents' scratch files, which
  // `comebye scratch` clears), and, for a size-limited directory such as a pod's emptyDir, the disk under
  // it filling up for other reasons, which scratch cleanup does not touch.
  const full = hs.some((h) => h.tmp.warn);
  const disk = hs.filter((h) => h.tmp.limited && h.tmp.disk_warn && !h.tmp.warn);
  const hot = full || disk.length > 0;
  const name = (h) => (multiHost() ? h.name : "this host");
  const rows = hs.map((h) => {
    const t = h.tmp;
    const pct = Math.min(100, Math.max(0, t.used_pct));
    const kind = t.limited ? " (volume)" : t.tmpfs ? " (RAM)" : "";
    const dw = t.limited && t.disk_warn && !t.warn;
    return `<div class="st-row tmp-row${t.warn ? " warn" : ""}"><span class="st-n">${esc(multiHost() ? h.name : "This host")}</span><span class="st-m">${esc(t.path)}${kind}</span>` +
      `<span class="tmp-meter" role="img" aria-label="${pct}% used"><i style="width:${pct}%"></i></span>` +
      `<span class="st-r${t.warn ? " warn" : ""}">${pct}% of ${esc(fmtBytes(t.total))}</span></div>` +
      (dw ? `<div class="st-hint tmp-disk">The ${esc(fmtBytes(t.disk_total))} disk under it is ${Math.min(100, Math.max(0, t.disk_pct))}% full, and temporary files are not what fills it: free space on the machine or node it runs on.</div>` : "");
  }).join("");
  const hint = full ? `<div class="st-hint">Nearly full: agents' scratch files are filling it. <code>comebye scratch --dry-run</code> lists what can go.</div>` : "";
  const head = full ? "Temporary space is nearly full"
    : disk.length === 1 ? `The disk under ${name(disk[0])} is ${Math.min(100, Math.max(0, disk[0].tmp.disk_pct))}% full`
    : disk.length ? "Disks under some hosts are nearly full" : "Temporary space";
  return `<section class="st-proj${hot ? " hot tmp-hot" : ""}" aria-label="Temporary space"><div class="st-ph">${esc(head)}</div>${rows}${hint}</section>`;
}

// repoDamageOf is the damaged repository an agent works in, if any.
function repoDamageOf(a) {
  const h = (a.host && hostStatus(a.host)) || (state.hosts || []).find((x) => x.local);
  if (!h || !h.repo_damage || !h.repo_damage.length) return null;
  const dir = (a.worktree && a.worktree.checkout) || a.cwd || "";
  if (!dir) return null;
  for (const d of h.repo_damage) {
    for (const w of (d.worktrees && d.worktrees.length ? d.worktrees : [d.path])) {
      if (w && (dir === w || dir.startsWith(w.replace(/\/+$/, "") + "/"))) return d;
    }
  }
  return null;
}

/* ---------- the Status screen (phone) ---------- */
//
// On the phone, Status (the board and the project cards, statusHTML) is a
// screen to the right of the list, reached by the ⋯ menu's Status item; the
// back button or the browser's back returns. Its URL is #/status, the
// desktop Status page's own, so back and reload behave. There is no
// sideways gesture. On the desktop the Status page fills the main pane
// instead, and this screen stays closed.

const sts = { open: false, pushed: false, inited: false };
const STATUS_HASH = "#/status";

const reducedMotion = () => !!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;

// setStatusScreenOpen slides the screen in or out and keeps the focus and
// the inert state right.
function setStatusScreenOpen(open, animate) {
  const p = $("st-screen");
  const was = sts.open;
  sts.open = open;
  p.classList.toggle("anim", !!animate && !reducedMotion());
  p.style.transform = "";
  p.classList.toggle("open", open);
  p.inert = !open;
  ptrSync();
  if (open && !was) {
    const el = $("ss-body");
    if (el) el._html = "";
    renderStatus();
    // Focus the screen itself (no ring), so a keyboard user tabs on from its top.
    p.focus?.({ preventScroll: true });
  } else if (!open && was) {
    // Hand the focus back to where the user came from.
    if (p.contains(document.activeElement)) $("btn-fleet").focus?.({ preventScroll: true });
  }
}

function openStatusScreen(animate = true) {
  if (isDesktop()) { openPage("status"); return; }
  if (sts.open || state.selected != null || ledger.on === false) return;
  setStatusScreenOpen(true, animate);
  if (location.hash !== STATUS_HASH) {
    // A history entry, so the phone's back gesture returns to the list.
    history.pushState(null, "", STATUS_HASH);
    sts.pushed = true;
  }
}

function closeStatusScreen() {
  if (!sts.open || isDesktop()) return;
  setStatusScreenOpen(false, true);
  if (sts.pushed) { sts.pushed = false; history.back(); }
  else if (location.hash === STATUS_HASH) history.replaceState(null, "", location.pathname + location.search);
}

// syncStatusScreen follows the URL on the phone (back, forward, a cold start
// on #/status) and keeps the screen closed on the desktop.
function syncStatusScreen() {
  const want = !isDesktop() && location.hash === STATUS_HASH && state.selected == null && ledger.on !== false;
  if (want === sts.open) return;
  if (!want) sts.pushed = false;
  setStatusScreenOpen(want, sts.inited && !isDesktop());
}

function anotherLayerOpen() {
  if (openPopName()) return true;
  return !!document.querySelector('[role="dialog"]:not([hidden]), dialog[open]');
}

function initStatusScreen() {
  $("ss-back").addEventListener("click", closeStatusScreen);
  $("st-screen").addEventListener("keydown", (ev) => { if (ev.key === "Escape" && !anotherLayerOpen()) { ev.stopPropagation(); closeStatusScreen(); } });
  syncStatusScreen();
  sts.inited = true;
}

// ---- A finished test run's log (#138 slice 4): the tail of its output that the VM keeps (256 KiB at most), read
// through the hub from the VM, so only while the VM is up. Opens scrolled to the end, where a failure usually is.
const runLog = { open: false, seq: 0 };
function testRunOf(host, id) {
  const h = (state.hosts || []).find((x) => x.name === host);
  return testHistOf(h).find((r) => r.id === id) || null;
}
async function openRunLog(host, id) {
  if (runLog.open) return;
  const r = testRunOf(host, id);
  runLog.open = true;
  const seq = ++runLog.seq;
  history.pushState({ runlog: true }, "", location.href);
  const res = r ? runResult(r) : null;
  $("tl-title").textContent = r ? `${r.suite || "Run"} on ${host}` : `Run on ${host}`;
  $("tl-meta").textContent = r ? [res.text, fmtRunFor((r.secs | 0) * 1000), `${fmtAgo(Date.parse(r.ended))} ago`, r.branch, r.head && r.head.slice(0, 12)].filter(Boolean).join(" · ") : id;
  $("tl-meta").className = "tl-meta" + (res ? " " + res.cls : "");
  $("tl-pre").textContent = "";
  $("tl-pre").hidden = true;
  $("tl-status").textContent = "Loading the log…";
  $("tl").classList.add("busy");
  $("tl").hidden = false;
  document.body.classList.add("sheet-open");
  $("tl-close").focus();
  let text = "", err = "";
  try {
    const res = await fetch(`/api/hosts/${encodeURIComponent(host)}/test-runs/${encodeURIComponent(id)}/log`, { signal: AbortSignal.timeout(25000) });
    if (res.status === 401) { setUnauthorized(true); throw new Error(UNAUTHORIZED_MSG); }
    if (!res.ok) {
      let b = {};
      try { b = await res.json(); } catch {}
      const down = b.code === "host_unreachable" || b.code === "host_timeout" || ((state.hosts || []).find((x) => x.name === host) || {}).status === "down";
      throw new Error(down ? `${host} is not answering (a test VM sleeps when idle): the log is kept on the VM, so it shows once the VM is up.` : b.message || res.statusText);
    }
    text = await res.text();
  } catch (e) {
    err = e && e.name === "TimeoutError" ? `${host} did not answer in time.` : e instanceof TypeError ? "Can't reach the hub — check the connection." : e.message;
  }
  if (!runLog.open || seq !== runLog.seq) return;
  $("tl").classList.remove("busy");
  if (err) { $("tl-status").textContent = err; return; }
  $("tl-status").textContent = text ? `The last ${fmtBytes(new Blob([text]).size)} of what the suite printed.` : "The suite printed nothing.";
  $("tl-pre").textContent = text;
  $("tl-pre").hidden = !text;
  const body = $("tl-body");
  body.scrollTop = body.scrollHeight;
}
function hideRunLog() {
  runLog.open = false;
  $("tl").hidden = true;
  $("tl").classList.remove("busy");
  $("tl-pre").textContent = "";
  document.body.classList.remove("sheet-open");
}
function closeRunLog() {
  if (history.state && history.state.runlog) history.back();
  else hideRunLog();
}
function syncRunLog() {
  if (runLog.open && !(history.state && history.state.runlog)) hideRunLog();
}

/* ---------- Status: the board, with what needs repair above it ---------- */
//
// Every item on the page is the hub's board (GET /api/board, docs/board.md):
// the app keeps no rules of its own about what is in progress, blocked or
// finished, so the page and `comebye board` always agree, and each item is
// shown once. By status it is the lanes; by project it is a card per project
// with the lanes as headings.

const statusUi = { open: new Set() }; // the reports opened in place, by entry id

// statusSum is the line at the top: repairs, and the board's own counts. It says nothing is waiting on you only
// when the board's Needs you lane is empty.
function statusSum(dmg) {
  const d = board.data;
  const count = (k) => ((d && d.lanes) || []).reduce((n, l) => n + (l.key === k ? l.count || 0 : 0), 0);
  const nRun = count("running"), nYou = count("needs_you");
  const parts = [dmg.length ? `${dmg.length} ${dmg.length === 1 ? "repository needs" : "repositories need"} repair` : "",
    nRun ? `${nRun} in progress` : "", nYou ? `${nYou} waiting on you` : ""].filter(Boolean);
  if (!d) return parts.join(" · ") || "Reading the board…";
  return parts.join(" · ") || "Nothing in progress, and nothing is waiting on you.";
}

function statusHTML() {
  if (ledger.on === false) return emptyHtml("Status is not available here", "It needs the hub's ledger, which this host does not keep.");
  if (ledger.on !== true) return srcWaitHtml(ledgerSrc);
  const dmg = repoDamageList();
  const sum = statusSum(dmg);
  const repair = dmg.length ? `<section class="st-proj hot st-repair" aria-label="Repositories need repair"><div class="st-ph">Repositories need repair</div>${dmg.map(({ host, d }) => {
    const n = state.agents.filter((a) => repoDamageOf(a) === d).length;
    const since = Date.parse(d.since);
    return `<div class="st-row"><span class="st-n">${esc(multiHost() ? `${host} · ${d.repo}` : d.repo)}</span><span class="st-m warn">${esc(d.reason)}${d.ref ? ` at <code>${esc(d.ref)}</code>` : ""}</span><span class="st-r">${Number.isNaN(since) ? "" : "since " + esc(fmtAgo(since)) + " ago"}</span>` +
      `<div class="st-hint">${esc(d.hint)}</div><div class="st-m">${esc(d.path)} · found by ${esc(d.source)}${n ? ` · ${n} ${n === 1 ? "agent works" : "agents work"} in it` : ""}</div></div>`;
  }).join("")}</section>` : "";
  return `<div class="st"><p class="st-sum">${esc(sum)}</p>${repair}${tmpCardHtml()}${idxCardHtml()}${boardHtml()}</div>`;
}

/* ---------- hub-checked block beside a report ---------- */
// What the hub could look up about a worker's work (commits named, pushed, CI of the head, the worktree), and the
// claims of the report that contradict it. Fetched when a report is opened, kept for a minute.
const hubChk = new Map(); // entry id -> { at, data, busy }
const HUBCHK_MARK = { ok: "✓", warn: "!", bad: "✗", info: "·" };

function hubChkHTML(h) {
  if (!h || (!h.items.length && !h.note)) return "";
  const n = h.contradictions || 0;
  const head = n ? `${n} claim${n === 1 ? "" : "s"} in the report contradict${n === 1 ? "s" : ""} what the hub found` : "Hub-checked";
  const rows = h.items.map((i) => `<li class="${escAttr(i.state)}"><span class="hc-m" aria-hidden="true">${HUBCHK_MARK[i.state] || "·"}</span><span>${i.state === "bad" ? '<span class="vh">Contradicts: </span>' : ""}${esc(i.text)}</span></li>`).join("");
  return `<div class="hc-h">${esc(head)}</div>${h.note ? `<div class="hc-n">${esc(h.note)}</div>` : ""}<ul>${rows}</ul><div class="hc-cp">${cpOut(".hubchk", "Copy", "Copy the hub's checks")}</div>`;
}

function showHubChk(id) {
  const c = hubChk.get(id);
  const html = c && c.data ? hubChkHTML(c.data) : "";
  const bad = c && c.data && c.data.contradictions > 0;
  for (const el of document.querySelectorAll(`.hubchk[data-id="${CSS.escape(id)}"]`)) {
    el.innerHTML = html;
    el.classList.toggle("bad", !!bad);
    el.hidden = !html;
  }
}

function fillHubChecks(root) {
  for (const el of root.querySelectorAll(".hubchk[data-id]")) {
    const id = el.dataset.id;
    const c = hubChk.get(id);
    if (c && c.data) showHubChk(id);
    if (c && (c.busy || Date.now() - c.at < 60000)) continue;
    hubChk.set(id, { ...c, busy: true });
    api(`/api/ledger/${encodeURIComponent(id)}/hubcheck`)
      .then((data) => hubChk.set(id, { at: Date.now(), data }))
      .catch(() => hubChk.set(id, { at: Date.now(), data: c && c.data }))
      .finally(() => showHubChk(id));
  }
}

// renderStatus fills the desktop page, on the phone the Status screen, and the Status tab of the side panel beside an
// agent's chat (sidepanel.js, #sp-st: the desktop's links in the desktop's split, the phone screen's in the phone's sheet).
function renderStatus() {
  const side = window.SP && window.SP.statusShown() ? $("sp-st") : null;
  for (const [el, desktop] of [[$("ps-body"), true], [$("ss-body"), false], [side, isDesktop()]]) {
    if (!el) continue;
    if (el === side) { /* shown whenever the panel is */ } else if (desktop && state.view !== "status") continue; // only the page on screen
    else if (!desktop && !sts.open) continue;
    if (Date.now() - board.at > 20000) loadBoard();
    loadIdx();
    loadSums();
    const html = statusHTML();
    if (el._html === html) continue;
    el._html = html;
    const sc = el.closest(".page-body, .ss-body, .sp-body");
    const y = sc ? sc.scrollTop : 0;
    const key = el.contains(document.activeElement) ? document.activeElement.dataset.bk : "";
    patchHTML(el, html);
    fillHubChecks(el);
    if (sc) sc.scrollTop = y;
    if (key) el.querySelector(`[data-bk="${key}"]`)?.focus({ preventScroll: true });
  }
}

function onStatusClick(ev) {
  const g = ev.target.closest("[data-go]"), a = ev.target.closest("[data-agent]");
  const bm = ev.target.closest("[data-bd-mode]"), bt = ev.target.closest("[data-bd-todo]"), bp = ev.target.closest("[data-bd-park]");
  if (bp) openParkSheet(bp.dataset.bdPark, bp.dataset.host);
  else if (bm) {
    board.mode = bm.dataset.bdMode === "project" ? "project" : "status";
    lsSet(BOARD_MODE_KEY, board.mode);
    for (const el of [$("ps-body"), $("ss-body"), $("sp-st")]) if (el) el._html = "";
    renderStatus();
  } else if (ev.target.closest("[data-bd-seen]")) boardMarkSeen();
  else if (bt) boardGoTodo(bt.dataset.bdTodo);
  else if (g) openPage(g.dataset.go);
  else if (a) openDetail(a.dataset.agent);
}

// An opened report is kept across re-renders, and rendered when first opened.
function onStatusToggle(ev) {
  const d = ev.target;
  if (d.matches && d.matches("details.bd-lane")) {
    if (d.open === board.open.has(d.dataset.lane)) return;
    if (d.open) board.open.add(d.dataset.lane); else board.open.delete(d.dataset.lane);
    for (const el of [$("ps-body"), $("ss-body"), $("sp-st")]) if (el) el._html = "";
    renderStatus();
    return;
  }
  if (!d.matches || !d.matches("details.st-row")) return;
  if (d.open === statusUi.open.has(d.dataset.id)) return; // a re-rendered <details open> fires toggle too: not a change
  if (d.open) statusUi.open.add(d.dataset.id); else statusUi.open.delete(d.dataset.id);
  for (const el of [$("ps-body"), $("ss-body"), $("sp-st")]) if (el) el._html = "";
  renderStatus();
}
