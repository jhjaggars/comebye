/* Comebye: a phone app for herdr. Vanilla JS, no build step. */
// The app is plain scripts in web/app/, loaded one after another in web.Shell's order (web/assets.go): this one first,
// with what every screen shares (the API, the hub's event stream, saved state, routing, the menus), then one script per
// screen, and launch.js last. They share the page's global scope, so a name declared at the top level of one script is
// seen by the others. Code that runs while a script loads uses only names from that script and the ones before it.
"use strict";

const $ = (id) => document.getElementById(id);
// Id patterns, unanchored: a Page id and a to-do id (vocab.PageIDPattern and vocab.TodoIDPattern).
// vocab:begin id-patterns (internal/vocab; internal/vocab/blocks_test.go compares)
const PAGE_ID_PAT = "pg_[0-9a-f]{10}", TODO_ID_PAT = "t[0-9a-f]{10}";
// vocab:end id-patterns
const PAGE_ID_RE = new RegExp(`^${PAGE_ID_PAT}$`), TODO_ID_RE = new RegExp(`^${TODO_ID_PAT}$`);
// TODO_INAPP_RE: a link to a To do item on this same hub (/#/todo/<id> or #/todo/<id>).
const TODO_INAPP_RE = new RegExp(`^/?#/todo/${TODO_ID_PAT}$`);
const state = {
  agents: [],          // current agent list from the server (every host's, on a hub)
  listTab: null,       // the status tab: all | needs | working | done (loaded lazily)
  listQ: null,         // the filter box's text (loaded lazily)
  listGroup: null,     // how the list is grouped: project | host | status (loaded lazily)
  hostFilter: null,    // the chosen host names, [] for all (loaded lazily); only used with more than one host
  hosts: [],           // per-host status from the server; one entry unless this is a hub
  localHost: null,     // name of the server's own host
  selected: null,      // id ("<host>/<pane>") of the agent being viewed
  es: null,            // EventSource
  pollTimer: null,     // transcript/output auto-poll while detail view is open
  pollUntil: 0,        // poll regardless of agent status until this time (ms): set by a send
  sending: 0, // prompts on the wire
  chat: null,          // chat view state: { rendered: Set<id>, skip, more, terminal: bool }
  ask: null,           // pending ask_user_question from the transcript, if any
  lastStatus: null,    // status of the viewed agent at the previous SSE event
  lastEventAt: 0,      // Date.now() of the last SSE open/event (incl. server ping heartbeats)
  retryTimer: null,    // pending SSE reconnect
  retryDelay: 1000,    // reconnect backoff, doubles up to 30s, reset on success
  watchdog: null,      // stale-connection / liveness timer
  unauthorized: false, // last API call got 401 (Tailscale login not allowlisted)
  pendingRoute: null,  // {host, pane} from #/agent/... waiting for the agent list to arrive
  pushedRoute: false,  // openDetail pushed a history entry (back pops it)
  opened: false,       // the desktop's cold-start choice (openToSomething) has been made
  view: null,          // desktop only: the page filling the main pane ("status", "todo"), or null for an agent / nothing
};

// Below 1100px a screen with class="fc" (the agent's chat) has its header float over it as two capsules (index.html
// "Floating chrome", floatSync).
const floatMq = matchMedia("(max-width: 1099px)");

// ---- The press layer (#135): every tappable thing shows that it is pressed while the finger (or mouse button) is down,
// as native lists and buttons do. One capture-phase listener adds .is-pressed to the nearest tappable element; the CSS
// (index.html, "Press layer") draws it as a 10% --text layer over the element's own background, so it works on every
// kind, theme and state (a blocked row's orange too) without per-component rules.
// - Inside something that scrolls, a touch waits PRESS_DELAY ms first, and moving the finger or any scroll cancels it,
//   so starting a scroll is not a press. Elsewhere (and with a mouse) it shows at once.
// - It stays at least PRESS_MIN ms, so a quick tap is still seen, then .is-released fades it out (180 ms in the CSS).
const PRESS_SEL = 'button, a[href], summary, [role="button"], [role="tab"], [role="menuitem"], [role="option"], .agent';
const PRESS_SKIP = ':disabled, [aria-disabled="true"], .agent.host-down, input, select, textarea';
const PRESS_DELAY = 60, PRESS_MIN = 100, PRESS_FADE = 180, PRESS_SLOP = 10;
const press = { el: null, id: -1, x: 0, y: 0, at: 0, timer: 0 };
function pressScrolls(el) { // is el inside something the finger could be starting to scroll?
  for (let n = el.parentElement; n && n !== document.body && n !== document.documentElement; n = n.parentElement) {
    const cs = getComputedStyle(n);
    if (/auto|scroll/.test(cs.overflowY) && n.scrollHeight > n.clientHeight + 1) return true;
    if (/auto|scroll/.test(cs.overflowX) && n.scrollWidth > n.clientWidth + 1) return true;
  }
  const s = document.scrollingElement;
  return !!s && s.scrollHeight > s.clientHeight + 1;
}
// A redraw can replace the element under the finger: the agent list re-renders its rows on every poll, so a poll that
// lands while a row is held (or fading) would drop the layer, and a later timer would act on a detached element. Each
// element that carries the layer is tracked with a key (its tag, first class and data-id, data-name, data-key or id);
// while any is tracked, a MutationObserver moves the layer to the element that replaced it, and pressNow() follows the
// move. An element with no key cannot be found again, and its layer goes with it.
const pressMoved = new WeakMap(), pressLive = new Map(); // replaced -> replacement; element carrying the layer -> key
let pressMo = null;
const pressNow = (el) => { while (el && pressMoved.has(el)) el = pressMoved.get(el); return el; };
function pressKey(el) {
  for (const a of ["data-id", "data-name", "data-key", "id"]) {
    const v = el.getAttribute(a);
    if (v) return `${el.localName}${el.classList[0] && !el.classList[0].startsWith("is-") ? "." + CSS.escape(el.classList[0]) : ""}[${a}="${CSS.escape(v)}"]`;
  }
  return "";
}
function pressTrack(el) {
  if (pressLive.has(el)) return;
  pressLive.set(el, pressKey(el));
  if (!pressMo) { pressMo = new MutationObserver(pressFollow); pressMo.observe(document.body, { childList: true, subtree: true }); }
}
function pressUntrack(el) {
  pressLive.delete(el);
  if (!pressLive.size && pressMo) { pressMo.disconnect(); pressMo = null; }
}
function pressFollow() {
  for (const [el, key] of [...pressLive]) {
    if (el.isConnected) continue;
    pressUntrack(el);
    const n = key && document.querySelector(key);
    if (!n || n === el) continue;
    pressMoved.set(el, n);
    for (const c of ["is-pressed", "is-released"]) if (el.classList.contains(c)) n.classList.add(c);
    if (press.el === el) press.el = n;
    pressTrack(n);
  }
}
function pressShow(el) { el = pressNow(el); el.classList.remove("is-released"); el.classList.add("is-pressed"); press.at = performance.now(); pressTrack(el); }
function pressFade(el) {
  el = pressNow(el);
  if (el === press.el) return; // pressed again meanwhile: that press owns it now
  el.classList.remove("is-pressed");
  el.classList.add("is-released");
  setTimeout(() => { const n = pressNow(el); if (n !== press.el) { n.classList.remove("is-released"); pressUntrack(n); } }, PRESS_FADE + 40);
}
function pressEnd(cancel) {
  const el = press.el;
  if (!el) return;
  press.el = null; press.id = -1;
  if (press.timer) { // released before the delay ran out
    clearTimeout(press.timer); press.timer = 0;
    if (cancel) { pressUntrack(el); return; } // a scroll: never shown
    pressShow(el); // a quick tap: show it now, for PRESS_MIN
  }
  const left = cancel ? 0 : PRESS_MIN - (performance.now() - press.at);
  if (left > 0) setTimeout(() => pressFade(el), left); else pressFade(el);
}
// A pointerdown during a screen change (#135 slice 5): the transition's overlay is what the browser hit-tests, so
// the event comes to the page root. End the transition (vtFlush) and send the event on to what is under the finger,
// so the press layer and every other listener see the real target. Registered before the press listener on purpose.
addEventListener("pointerdown", (ev) => {
  if (!vt.pend && !vt.cur) return;
  vtFlush();
  const t = ev.target;
  if (t !== document.documentElement && t !== document.body) return;
  const el = document.elementFromPoint(ev.clientX, ev.clientY);
  if (!el || el === t) return;
  ev.stopImmediatePropagation();
  el.dispatchEvent(new PointerEvent("pointerdown", ev));
}, { capture: true });
addEventListener("pointerdown", (ev) => {
  if (!ev.isPrimary || ev.button > 0) return;
  pressEnd(true);
  const el = ev.target.closest?.(PRESS_SEL);
  if (!el || el.matches(PRESS_SKIP) || el.closest("[inert]")) return;
  Object.assign(press, { el, id: ev.pointerId, x: ev.clientX, y: ev.clientY });
  pressTrack(el); // from now, so a redraw during the delay below is followed too
  if (ev.pointerType === "touch" && pressScrolls(el)) press.timer = setTimeout(() => { press.timer = 0; pressShow(el); }, PRESS_DELAY);
  else pressShow(el);
}, { capture: true, passive: true });
addEventListener("pointermove", (ev) => {
  if (press.el && ev.pointerId === press.id && Math.hypot(ev.clientX - press.x, ev.clientY - press.y) > PRESS_SLOP) pressEnd(true);
}, { capture: true, passive: true });
addEventListener("pointerup", (ev) => { if (ev.pointerId === press.id) pressEnd(false); }, true);
addEventListener("pointercancel", (ev) => { if (ev.pointerId === press.id) pressEnd(true); }, true); // the browser took the gesture (a pan)
addEventListener("scroll", () => { if (press.el) pressEnd(true); }, { capture: true, passive: true });
// iOS Safari applies :active only to elements with a touch listener; one passive no-op lets the remaining :active rules work there.
addEventListener("touchstart", () => {}, { passive: true });

// ---- The return mark (#135 slice 3): back on a list from a row you opened, that row is briefly marked, as iOS
// deselects the cell you came back from. A tap on a row in one of RET_LISTS remembers it. Once the list has gone from
// the screen (the detail, a page or the next palette step covered it or took its place) and comes back, the row gets
// .was-open: a 16% --blue layer drawn like the press layer, held a moment and faded out (index.html, "Return mark").
// - Nothing changes when the list never left the screen: on a wide layout the open row already shows as selected.
// - Shown or not is a hit test, so a list hidden by display:none and one covered by an overlay read the same.
// - It is one-shot: a re-render or a poll of the list never marks it again (one that lands during the fade keeps
//   the fade going on the new element). The scroll position is the list's own; the row is scrolled into view only
//   when it is off screen.
const RET_LISTS = [
  { sel: "#agents .agent", attr: "data-id" },
  { sel: "#todo .td-item, #pt-body .td-item", attr: "data-id", mark: ":scope > .td-row" },
  { sel: ".pgs-card", attr: "data-id" },
  { sel: ".pr-card", attr: "data-name" },
  { sel: ".ar-item", attr: "data-id" },
  { sel: "#pal-list .pal-it", attr: "data-key", live: () => !$("palette").hidden }, // closing the palette forgets it
];
const RET_MS = 1000, RET_REDUCED_MS = 600;
const ret = { want: null, on: null, pend: null };
function retFind(w) {
  for (const el of document.querySelectorAll(w.list.sel)) {
    if (el.getAttribute(w.list.attr) !== w.key) continue;
    const m = w.list.mark ? el.querySelector(w.list.mark) : el;
    if (m) return m;
  }
  return null;
}
// retShown: is el on the screen, not hidden or covered? Off screen (scrolled away) counts as shown when the part of
// the list that is on screen is not covered: the nearest ancestor with something on screen is hit-tested.
function retShown(el) {
  if (!el || !el.isConnected || !el.getClientRects().length) return false;
  for (let n = el; n && n !== document.body; n = n.parentElement) {
    const v = retVisible(n);
    if (!v) continue;
    const hit = document.elementFromPoint((v.l + v.r) / 2, (v.t + v.b) / 2);
    return !!hit && n.contains(hit);
  }
  return false;
}
// retVisible is the part of el on the screen, clipped by the viewport and by every ancestor that clips (a scroller), or null.
function retVisible(el) {
  const r = el.getBoundingClientRect();
  let l = Math.max(r.left, 0), t = Math.max(r.top, 0), rt = Math.min(r.right, innerWidth), b = Math.min(r.bottom, innerHeight);
  for (let n = el.parentElement; n && n !== document.body && n !== document.documentElement; n = n.parentElement) {
    const cs = getComputedStyle(n);
    if (cs.overflowX === "visible" && cs.overflowY === "visible") continue;
    const c = n.getBoundingClientRect();
    l = Math.max(l, c.left); t = Math.max(t, c.top); rt = Math.min(rt, c.right); b = Math.min(b, c.bottom);
  }
  return rt - l >= 1 && b - t >= 1 ? { l, t, r: rt, b } : null;
}
// retCheck marks the remembered row if it is back on the screen after being away, and says whether it did.
function retCheck() {
  const w = ret.want;
  if (!w) return false;
  if (vt.cur || vt.pend) return false; // a screen change in progress hit-tests as its overlay: look once it ends (vtRun)
  if (w.list.live && !w.list.live()) { ret.want = null; return false; }
  const el = retFind(w);
  if (!retShown(el)) { w.away = true; return false; }
  if (!w.away) return false;
  ret.want = null;
  // Already shown as selected (a layout that keeps the open row selected): it needs no second mark.
  if (el.matches('.selected, .current, [aria-current="page"], [aria-current="true"]')) return true;
  retMark(w, el);
  return true;
}
function retMark(w, el) {
  retClear();
  const reduced = matchMedia("(prefers-reduced-motion: reduce)").matches;
  const r = el.getBoundingClientRect(), v = retVisible(el);
  if (!v || v.b - v.t < r.height / 2) el.scrollIntoView({ block: "nearest" }); // off screen, or mostly
  const on = { w, el, at: performance.now(), mo: null, timer: 0 };
  ret.on = on;
  el.classList.add("was-open");
  // A re-render during the mark: put it on the new element, as far into the fade as the old one was.
  on.mo = new MutationObserver(() => {
    if (on.el.isConnected) return;
    const n = retFind(w);
    if (!n) return;
    on.el = n;
    n.style.animationDelay = -(performance.now() - on.at) + "ms";
    n.classList.add("was-open");
  });
  on.mo.observe(document.body, { childList: true, subtree: true });
  on.timer = setTimeout(retClear, reduced ? RET_REDUCED_MS : RET_MS + 50);
}
function retClear() {
  const on = ret.on;
  if (!on) return;
  ret.on = null;
  clearTimeout(on.timer);
  on.mo.disconnect();
  on.el.classList.remove("was-open");
  on.el.style.animationDelay = "";
}
// A check now and over the next second: a list (or a detail) can draw a little after the click, key or history step.
function retSoon() {
  if (!ret.want && !ret.on) return;
  requestAnimationFrame(() => requestAnimationFrame(retTick));
  for (const ms of [150, 400, 1000]) setTimeout(retTick, ms);
}
function retTick() {
  const on = ret.on;
  if (on && on.w.list.live && !on.w.list.live()) retClear(); // its list closed during the mark (the palette)
  retCheck();
}
// A tap on a row is remembered once the tap has done its work: a tap that brings the last row back (a step's Cancel
// in the palette, which is a row of its own) marks that row, and is not remembered. The capture listener notes the
// row; the bubble listener, which runs after the row's own handlers in the same task, takes it, so a key pressed right
// after (Esc back in the palette) already finds it. A handler that stops the click's propagation leaves it to the
// fallback two frames on.
function retTake(next) {
  if (!next || ret.pend !== next) return;
  ret.pend = null;
  if (!retCheck()) ret.want = next;
  retSoon();
}
addEventListener("click", (ev) => {
  const t = ev.target;
  let next = null;
  if (t && t.closest) for (const list of RET_LISTS) {
    const row = t.closest(list.sel);
    const key = row && row.getAttribute(list.attr);
    if (key) { next = { list, key, away: false }; break; }
  }
  ret.pend = next;
  if (!next) { retSoon(); return; }
  requestAnimationFrame(() => requestAnimationFrame(() => retTake(next)));
}, true);
addEventListener("click", () => retTake(ret.pend));
addEventListener("popstate", retSoon);
addEventListener("hashchange", retSoon);
addEventListener("keydown", retSoon, true);

/* ---------- keyed patching (#139 slice 4) ---------- */
//
// patchHTML(el, html) makes el's children match html without replacing what stayed the same. Each new child takes the
// old node with its key (its tag and the first of data-key, data-id, data-name or id) or, with no key, the next old
// node of its tag that has none; its attributes and text are updated in place and it is patched down the tree. Only the
// children that came or went are added or removed, and the fewest are moved (the longest run already in order stays).
// A keyed node that moved to another parent (a row whose status moved it to another group) is moved, not rebuilt.
// So a poll that changes one row leaves every other row the same node: focus, a scroller's place, an open menu, the
// press layer and the return mark ride through it, and a click whose press and release straddle a redraw still lands.
// - Classes in PATCH_KEEP are the app's, not the markup's, and stay on a kept node (and so does the return mark's style).
// - A form control shows what the markup says (its value, checked or selected), as a new one would, except the control
//   that has the focus (or the select whose option it is): what is being typed or picked there is kept.
// - Bind handlers with on* properties (el.onclick = …) after a patch, or once on the container: a kept node is bound
//   again on every redraw, and addEventListener would stack them.
const PATCH_KEEP = ["is-pressed", "is-released", "was-open"];
const PATCH_KEYS = ["data-key", "data-id", "data-name", "id"];
function patchHTML(el, html) {
  const t = el.ownerDocument.createElement("template");
  t.innerHTML = html;
  patchKids(el, t.content, patchPool(el));
  return el;
}
// patchPool: the keyed nodes under el whose key is there once, for a move to another parent. key -> node; a node taken
// is deleted from it.
function patchPool(el) {
  const pool = new Map(), dup = new Set();
  const walk = (n) => {
    for (const c of n.childNodes) {
      if (c.nodeType !== 1) continue;
      const k = patchKey(c);
      if (k) { if (pool.has(k)) dup.add(k); else pool.set(k, c); }
      walk(c);
    }
  };
  walk(el);
  for (const k of dup) pool.delete(k);
  return pool;
}
function patchKey(n) {
  if (n.nodeType !== 1) return "";
  for (const a of PATCH_KEYS) { const v = n.getAttribute(a); if (v) return n.localName + " " + a + "=" + v; }
  return "";
}
// patchKids makes el's children the children of from (a node or fragment, emptied as its children are taken).
function patchKids(el, from, pool = new Map()) {
  const doc = el.ownerDocument, focus = doc.activeElement;
  const old = [...el.childNodes], want = [...from.childNodes];
  const keyed = new Map(), loose = new Map(); // key -> old index; tag -> old indexes with no key, in order
  old.forEach((n, i) => {
    const k = patchKey(n);
    if (k && !keyed.has(k)) { keyed.set(k, i); return; }
    const s = n.nodeType === 1 ? n.localName : "#" + n.nodeType;
    if (!loose.has(s)) loose.set(s, []);
    loose.get(s).push(i);
  });
  const took = new Array(want.length).fill(-1), used = new Set(), moved = new Map(); // j -> a node from elsewhere
  want.forEach((n, j) => {
    const k = patchKey(n);
    let i = k ? keyed.get(k) : undefined;
    if (i === undefined || used.has(i)) {
      const q = k ? null : loose.get(n.nodeType === 1 ? n.localName : "#" + n.nodeType);
      i = q && q.length ? q.shift() : -1;
    }
    if (i >= 0) { took[j] = i; used.add(i); pool.delete(patchKey(old[i])); return; }
    const m = k && pool.get(k);
    if (m && !m.contains(el)) { moved.set(j, m); pool.delete(k); }
  });
  old.forEach((n, i) => { if (!used.has(i) && n.parentNode === el) el.removeChild(n); });
  // The kept nodes already in order: the longest increasing run of their old places.
  const stay = new Set(patchRun(took.filter((i) => i >= 0)));
  let next = null;
  for (let j = want.length - 1; j >= 0; j--) {
    const i = took[j];
    let n;
    if (i >= 0) { n = old[i]; patchNode(n, want[j], pool); } else if (moved.has(j)) { n = moved.get(j); patchNode(n, want[j], pool); } else n = want[j];
    if (i < 0 || !stay.has(i)) el.insertBefore(n, next);
    next = n;
  }
  // A move takes the focus away in some browsers: give it back.
  if (focus && focus !== doc.activeElement && focus.isConnected && el.contains(focus) && focus.focus) focus.focus({ preventScroll: true });
}
// patchRun is the longest increasing subsequence of xs (distinct numbers), as values.
function patchRun(xs) {
  const tails = [], prev = new Array(xs.length);
  xs.forEach((x, k) => {
    let lo = 0, hi = tails.length;
    while (lo < hi) { const m = (lo + hi) >> 1; if (xs[tails[m]] < x) lo = m + 1; else hi = m; }
    prev[k] = lo ? tails[lo - 1] : -1;
    tails[lo] = k;
  });
  const out = [];
  for (let k = tails.length ? tails[tails.length - 1] : -1; k >= 0; k = prev[k]) out.push(xs[k]);
  return out.reverse();
}
function patchNode(a, b, pool) {
  if (a.nodeType !== 1) { if (a.nodeValue !== b.nodeValue) a.nodeValue = b.nodeValue; return; }
  const keep = PATCH_KEEP.filter((c) => a.classList.contains(c));
  const tag = a.localName;
  for (const { name, value } of [...b.attributes]) {
    let v = value;
    if (name === "class" && keep.length) v = [...new Set([...value.split(/\s+/).filter(Boolean), ...keep])].join(" ");
    if (a.getAttribute(name) !== v) a.setAttribute(name, v);
  }
  for (const { name } of [...a.attributes]) {
    if (b.hasAttribute(name)) continue;
    if (name === "class" && keep.length) { const v = keep.join(" "); if (a.getAttribute("class") !== v) a.setAttribute("class", v); continue; }
    if (name === "style" && keep.includes("was-open")) continue;
    a.removeAttribute(name);
  }
  if (tag === "template") { if (a.innerHTML !== b.innerHTML) a.innerHTML = b.innerHTML; return; }
  patchKids(a, b, pool);
  if (tag !== "input" && tag !== "option" && tag !== "textarea") return;
  const busy = a.ownerDocument.activeElement;
  if (tag === "option") {
    const sel = b.hasAttribute("selected");
    if (a.parentNode !== busy && a.parentNode?.parentNode !== busy && a.selected !== sel) a.selected = sel; // (optgroup)
    return;
  }
  if (a === busy) return;
  if (tag === "textarea") { if (a.value !== a.textContent) a.value = a.textContent; return; }
  const v = b.getAttribute("value") ?? "";
  if (a.type !== "file" && a.value !== v) a.value = v;
  const c = b.hasAttribute("checked");
  if (a.checked !== c) a.checked = c;
}

/* ---------- helpers ---------- */

const UNAUTHORIZED_MSG = "Not authorized: open this from a device logged into an allowed Tailscale account";

// The server authenticates by Tailscale identity (set by Tailscale Serve), so
// there is nothing to log in to: a 401 just means this device's account is
// not on the allowlist. Show that in the list's empty state.
function setUnauthorized(on) {
  if (state.unauthorized === on) return;
  state.unauthorized = on;
  if (on) cacheForget("401"); // this login is not allowed (any more): what this device saved goes
  renderList();
}

// A request that never answers (the phone changed networks or woke from
// sleep; the connection is half-dead) must fail rather than hang: a hung
// refreshOutput() pins the terminal view and a hung prompt POST leaves
// state.sending set, so the send button stays dead until the app is killed.
const API_TIMEOUT_MS = 30000;

// The "settled" signal, for the browser tests only (#139 slice 5). tools/uitest/lib.mjs sets window.__cbSettle before
// the app loads (an init script); without it this is null and nothing below runs, so a user's app is unchanged.
// The app is settled when no fetch is in flight (its body read too), no redraw is pending (no DOM change for two
// frames, no hold from a deferred render), and no finite animation or view transition is running. Infinite ones (a
// spinner) do not count. While it is not settled one animation frame at a time checks again; once settled nothing
// runs until the next fetch, DOM change or animation. It shows as:
//   <html data-settled="1|0">;  window.__cb.settles, a count of the times it became settled;
//   a "cb:settled" event on window each time;  window.__cb.settled(timeout): a promise that resolves (true) at once
//   when settled, else at the next settle, or (false) after timeout ms.
// settleHold() returns a release function: a render deferred by a timer holds the signal off until it ran.
const settle = (() => {
  if (!window.__cbSettle) return null;
  const root = document.documentElement;
  const s = { holds: 0, settled: false, settles: 0, quiet: 0, raf: 0, dirty: true, held: new Map(), last: "" };
  // what last kept it from settling, for a test's report when settled() times out: a DOM change's target, a held fetch
  const desc = (n) => { const e = n && n.nodeType === 1 ? n : n && n.parentElement; return e ? e.tagName.toLowerCase() + (e.id ? "#" + e.id : "") + (typeof e.className === "string" && e.className ? "." + e.className.trim().split(/\s+/)[0] : "") : "?"; };
  const finite = () => document.getAnimations().some((a) => {
    if (a.playState !== "running") return false;
    const end = a.effect && a.effect.getComputedTiming().endTime;
    return Number.isFinite(end);
  });
  const tick = () => {
    s.raf = 0;
    if (s.holds || s.dirty || finite()) { s.quiet = 0; s.dirty = false; s.raf = requestAnimationFrame(tick); return; }
    if (++s.quiet < 2) { s.raf = requestAnimationFrame(tick); return; }
    s.settled = true; s.settles++;
    root.dataset.settled = "1";
    dispatchEvent(new Event("cb:settled"));
  };
  const mark = () => {
    s.dirty = true; s.quiet = 0;
    if (s.settled) { s.settled = false; root.dataset.settled = "0"; }
    if (!s.raf) s.raf = requestAnimationFrame(tick);
  };
  let hid = 0;
  const hold = (what = "hold") => {
    const id = ++hid; s.holds++; s.held.set(id, what); mark();
    let done = false;
    return () => { if (done) return; done = true; s.holds--; s.held.delete(id); mark(); };
  };
  // a fetch counts until its promise settles, and the body read after it until that settles too
  const ofetch = window.fetch;
  window.fetch = function (...a) {
    const release = hold("fetch " + String(a[0] && a[0].url || a[0]).replace(location.origin, "").slice(0, 60));
    const p = ofetch.apply(this, a);
    p.then(release, release);
    return p;
  };
  for (const m of ["json", "text", "blob", "arrayBuffer", "formData"]) {
    const orig = Response.prototype[m];
    Response.prototype[m] = function (...a) { const release = hold("body " + (this.url || "").replace(location.origin, "").slice(0, 60)); const p = orig.apply(this, a); p.then(release, release); return p; };
  }
  // Element.animate and a view transition start without a DOM change the observer would see
  const oanim = Element.prototype.animate;
  Element.prototype.animate = function (...a) { s.last = "animate " + desc(this); mark(); return oanim.apply(this, a); };
  if (document.startViewTransition) {
    const ovt = document.startViewTransition;
    document.startViewTransition = function (...a) {
      const release = hold("view transition"), vt = ovt.apply(this, a);
      vt.finished.then(release, release);
      return vt;
    };
  }
  new MutationObserver((recs) => {
    const r = recs.find((r) => !(r.target === root && r.attributeName === "data-settled"));
    if (r) { s.last = r.type + " " + desc(r.target) + (r.attributeName ? "[" + r.attributeName + "]" : ""); mark(); }
  }).observe(root, { subtree: true, childList: true, attributes: true, characterData: true });
  addEventListener("transitionrun", (e) => { s.last = "transition " + e.propertyName + " " + desc(e.target); mark(); }, true);
  addEventListener("animationstart", (e) => { s.last = "animation " + e.animationName + " " + desc(e.target); mark(); }, true);
  root.dataset.settled = "0";
  mark();
  window.__cb = {
    get settles() { return s.settles; },
    get pending() { return s.holds; },
    get isSettled() { return s.settled; },
    state: () => ({ settled: s.settled, pending: s.holds, quiet: s.quiet, animating: document.getAnimations().filter((a) => a.playState === "running" && a.effect && Number.isFinite(a.effect.getComputedTiming().endTime)).map((a) => (a.animationName || a.transitionProperty || "anim") + " " + desc(a.effect.target)), held: [...s.held.values()], last: s.last }),
    settled: (timeout = 5000) => s.settled ? Promise.resolve(true) : new Promise((res) => {
      const t = setTimeout(() => { removeEventListener("cb:settled", on); res(false); }, timeout);
      const on = () => { clearTimeout(t); res(true); };
      addEventListener("cb:settled", on, { once: true });
    }),
    hold,
  };
  return s;
})();
const settleHold = () => (settle ? window.__cb.hold() : () => {});

// Test mode (hub flag -test-mode, browser tests and the dev server): poll every 300 ms instead of
// every 3 to 20 s. A normal hub answers {} and nothing changes. pollMs(n) is n unless test mode says otherwise.
let TEST_POLL_MS = 0;
const testReady = fetch("/api/test-mode").then((r) => (r.ok ? r.json() : {})).then((j) => { TEST_POLL_MS = (j && j.poll_ms) | 0; }).catch(() => {});
// test is the interval to use in test mode when 300 ms is too fast for what the screen shows (the side panel's refusal message is cleared by the next poll).
const pollMs = (n, test) => (TEST_POLL_MS ? test || TEST_POLL_MS : n);
window.pollMs = pollMs;
const POLL_AFTER_SEND_MS = 120000; // keep polling this long after a send, whatever the status says

// anySignal aborts when any of the signals does (AbortSignal.any needs iOS 17.4).
function anySignal(signals) {
  if (AbortSignal.any) return AbortSignal.any(signals);
  const c = new AbortController();
  for (const s of signals) {
    if (s.aborted) { c.abort(s.reason); break; }
    s.addEventListener("abort", () => c.abort(s.reason), { once: true });
  }
  return c.signal;
}

async function api(path, opts = {}) {
  const { timeout = API_TIMEOUT_MS, _gated, ...init } = opts;
  // A write while the hub can't be reached is not sent (the buttons say so; this catches keys and timers too).
  if (init.method && init.method !== "GET" && init.method !== "HEAD" && typeof hubOff === "function" && hubOff()) {
    const n = new Error(hubOffWhy().replace(/\.$/, "") + " — not sent");
    n.network = true;
    n.hubOff = true;
    throw n;
  }
  let res;
  try {
    res = await fetch(path, {
      ...init,
      signal: init.signal ? anySignal([init.signal, AbortSignal.timeout(timeout)]) : AbortSignal.timeout(timeout),
      headers: { "Content-Type": "application/json", ...(init.headers || {}) },
    });
  } catch (e) {
    if (e && e.name === "TimeoutError") { const t = new Error("timed out — check the connection"); t.timeout = true; throw t; }
    if (e && e.name === "AbortError") { e.aborted = true; throw e; }
    // fetch's own words ("Failed to fetch", "Load failed", "NetworkError when…") say nothing: say what happened.
    if (e instanceof TypeError) {
      const n = new Error(navigator.onLine === false ? "offline — check the connection" : "can't reach the hub — check the connection");
      n.network = true;
      throw n;
    }
    throw e;
  }
  // An "immutable" response (a page's preview for one version) is kept by the browser for a year and
  // replayed with the X-App-Version of the build that first fetched it: not the server's version now.
  if (!/\bimmutable\b/.test(res.headers.get("Cache-Control") || "")) noteVersion(res.headers.get("X-App-Version"));
  if (res.status === 401) {
    setUnauthorized(true);
    const err = new Error(UNAUTHORIZED_MSG);
    err.status = 401;
    throw err;
  }
  if (!res.ok) {
    let detail = res.statusText, code = "", parkId = "", body = null;
    try {
      body = await res.json();
      detail = body.message || body.code || detail;
      code = body.code || "";
      parkId = body.park_id || "";
    } catch {}
    // A passkey gate (#3): the hub wants the user's passkey for exactly this action. Ask for it, then send the
    // same call once more with the approval. A second 428 on that retry is an error, not another prompt.
    if (res.status === 428 && !_gated && body && body.approval && body.approval.id && /^approval_(required|pending)$/.test(code)) {
      await gateApprove(body);
      return api(path, { ...opts, _gated: true, headers: { ...(init.headers || {}), Approval: body.approval.id } });
    }
    const err = new Error(detail);
    err.status = res.status;
    err.code = code;
    err.parkId = parkId;
    throw err;
  }
  return res.json();
}

let toastTimer = null;
function toast(msg, isError = false) {
  const el = $("toast");
  el.textContent = msg;
  el.className = "show" + (isError ? " error" : "");
  clearTimeout(toastTimer);
  // An error stays longer and carries a Copy button: it is the text one pastes
  // into a chat or an issue, and it is gone before it can be selected.
  if (isError && msg) {
    const b = document.createElement("button");
    b.type = "button"; b.className = "toast-act"; b.textContent = "Copy";
    b.onclick = () => copyText(msg).then((ok) => { b.textContent = ok ? "Copied" : "Not copied"; clearTimeout(toastTimer); toastTimer = setTimeout(() => (el.className = ""), 1500); });
    el.append(" ", b);
  }
  toastTimer = setTimeout(() => (el.className = ""), isError && msg ? 6000 : 2600);
}

// toastActions: a toast with several buttons, on screen for ms.
function toastActions(msg, actions, ms) {
  const el = $("toast");
  el.textContent = "";
  el.append(msg);
  for (const a of actions) {
    const b = document.createElement("button");
    b.type = "button"; b.className = "toast-act"; b.textContent = a.label;
    b.onclick = () => { el.className = ""; a.fn(); };
    el.append(" ", b);
  }
  el.className = "show act error refusal";
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (el.className = ""), ms);
}

// toastAction: a toast with one button (Undo), on screen for ms.
function toastAction(msg, label, onClick, ms) {
  const el = $("toast");
  el.textContent = "";
  const b = document.createElement("button");
  b.type = "button"; b.className = "toast-act"; b.textContent = label;
  b.onclick = () => { el.className = ""; onClick(); };
  el.append(msg + " · ", b);
  el.className = "show act";
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => (el.className = ""), ms);
}

// ---- optimistic actions ----
//
// A tap must look done within a frame, whatever the network does: the app
// changes its own state first, sends the request behind it, and rolls back
// with an error if the request fails. Refreshes (polls, SSE) re-fetch the
// server's view, which has not heard of the tap yet, so the pending change
// is an Overlay: it is re-applied to every refresh until the server shows it
// (or SETTLE_MS after the request was confirmed), so nothing flickers back.
const SETTLE_MS = 6000;

class Overlay {
  constructor() { this.m = new Map(); }
  // busy: the request is still on the wire (a double submit is refused);
  // has also covers the settle window, where only refreshes need covering.
  busy(key) { const e = this.m.get(key); return !!e && e.until === Infinity; }
  busyKeys() { return [...this.m].filter(([, e]) => e.until === Infinity).map(([k]) => k); }
  has(key) { return this.m.has(key); }
  // add registers a pending change; reapply(fn) runs fn(entry, key) for each.
  add(key, entry) { this.m.set(key, { ...entry, until: Infinity }); }
  // settle: the request was confirmed; keep covering refreshes that were
  // already on the wire for a while longer.
  settle(key) { const e = this.m.get(key); if (e) e.until = Date.now() + SETTLE_MS; this.wake(key); }
  drop(key) { this.m.delete(key); this.wake(key); }
  // idle resolves once nothing for the key is on the wire (at once if nothing is).
  idle(key) {
    if (!this.busy(key)) return Promise.resolve();
    return new Promise((res) => { (this.w || (this.w = new Map())).set(key, [...((this.w.get(key)) || []), res]); });
  }
  wake(key) { const ws = this.w && this.w.get(key); if (ws) { this.w.delete(key); ws.forEach((r) => r()); } }
  each(fn) {
    const now = Date.now();
    for (const [k, e] of this.m) {
      if (e.until < now) this.m.delete(k);
      else fn(e, k);
    }
  }
}

// flash gives a pressed button an instant, quiet "taken" cue (it needs no
// network): used where the change the tap causes is not drawn at once.
function flash(el) {
  if (!el) return;
  el.classList.remove("flash");
  void el.offsetWidth; // restart the animation
  el.classList.add("flash");
  setTimeout(() => el.classList.remove("flash"), 500);
}

// esc escapes text for HTML, quotes included, so it is also safe inside a
// quoted attribute (agent data from a hub peer is untrusted).
function esc(s) {
  return String(s ?? "").replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;").replace(/'/g, "&#39;");
}

function baseName(p) {
  if (!p) return "";
  return p.split("/").filter(Boolean).pop() || p;
}

// repoLabel returns the agent's repository context: a worktree chip
// (repo + branch) when the workspace is a linked checkout, else the repo
// name or cwd basename.
function repoLabel(a) {
  // An OpenClaw session has no checkout: its gateway and its title.
  if (a.agent === "openclaw") {
    const gw = (a.state_labels && a.state_labels.openclaw_gateway) || "OpenClaw";
    return { repo: gw + (a.terminal_title_stripped ? ": " + a.terminal_title_stripped : "") };
  }
  if (a.worktree && a.worktree.repo) {
    if (a.worktree.linked && a.worktree.branch) {
      return { repo: a.worktree.repo, branch: a.worktree.branch };
    }
    return { repo: a.worktree.repo };
  }
  // No checkout info from herdr: a handed-off worker's ledger entry, or the
  // ~/.worktrees/<repo>/<branch> convention.
  const e = ledgerEntry(a);
  if (e && e.repo_name) return { repo: e.repo_name, branch: e.branch };
  const m = WT_PATH_RE.exec(a.cwd || "");
  if (m) return { repo: m[1], branch: m[2] };
  return { repo: baseName(a.cwd) };
}

// whyBlocked is what a blocked agent waits on, as the hub read it from its
// screen ("blocked: permission prompt (git push origin x)"); "" until read.
function whyBlocked(a) {
  const b = a && a.agent_status === "blocked" && a.blocked_on;
  if (!(b && b.label) && a && a.agent_status === "blocked" && a.agent === "openclaw" && a.status_note) return a.status_note;
  // A login, first-run or trust screen (the host read it off the pane): say which, ahead of any dialog label.
  if (a && a.agent_status === "blocked" && a.setup && a.status_note) return "blocked: " + a.status_note;
  return b && b.label ? "blocked: " + b.label : "";
}
// noteOf: herdr said blocked but the screen shows no dialog and a running step.
function noteOf(a) {
  return a && a.agent_status === "working" && a.status_note ? "working (" + a.status_note + ")" : "";
}

function subLine(a) {
  const { repo, branch } = repoLabel(a);
  const kindEl = a.agent ? `<span class="kind">· ${esc(a.agent)}</span>` : "";
  const hostEl = multiListed() && a.host ? `<span class="host-chip">${esc(a.host)}</span>` : "";
  const repoEl = `<span class="repo">${esc(repo)}</span>`;
  const chip = branch ? `<span class="wt-chip">⑂ ${esc(branch)}</span>` : "";
  const d = repoDamageOf(a);
  const dmg = d ? `<span class="lg-chip failed rd-chip" title="${escAttr(`${d.repo}: ${d.reason}. ${d.hint}`)}">repo damaged</span>` : "";
  const ch = a.chat ? `<span class="chip purple chat-chip" title="${escAttr((a.chat.writable ? "A helper about " : "A read-only helper about ") + (a.chat.title ? "“" + a.chat.title + "”" : "a Page"))}">chat</span>${a.chat.writable ? '<span class="chip cp-rwchip" title="Started with the read-only check overridden: this helper can change files and run commands.">not read-only</span>' : ""}` : "";
  const pk = a.park_hint ? `<span class="chip teal can-park" title="${escAttr(parkHintTitle(a))}">can park</span>` : "";
  return `<div class="sub">${hostEl}${repoEl}${chip}${kindEl}${dmg}${ch}${planChipHtml(agentId(a))}${standingChipHtml(standingOf(ledgerEntry(a)))}${pk}${ledgerChip(a)}${(ledgerEntry(a) && usageChipHtml(ledgerEntry(a).id, false)) || ""}</div>`;
}

/* ---------- damaged repositories ---------- */
//
// Each host reports the repositories whose object store git found damaged (a
// failed fetch, another git command, or the daily fsck), with the checkouts that
// share them and how to repair them by hand. Nothing repairs them by itself.

function repoDamageList() {
  const out = [];
  for (const h of state.hosts || []) for (const d of h.repo_damage || []) out.push({ host: h.name, local: !!h.local, d });
  return out;
}

/* ---------- hosts and agent identity ---------- */
//
// Pane IDs are only unique per host, so agents are keyed by their
// host-qualified `id` ("<host>/<pane>"). The server's own agents use the
// original /api/agents/<pane> routes; a hub's peer agents go through
// /api/hosts/<host>/agents/<pane>, which the hub proxies to that peer.

function agentId(a) { return a.id || a.pane_id; }

function isLocal(a) {
  return !a.host || !state.localHost || a.host === state.localHost;
}

// multiHost: this hub has peers (the Peers screen, prices and releases follow it). multiListed: more than one host is
// listed, so the host filter, the launch picker and the host chips on agents are worth showing.
function multiHost() { return state.hosts.length > 1; }
function multiListed() { return listedHosts().length > 1; }

// The hub's provisioner (the peer that creates and stops worker VMs) is part of the hub: the hub says so (part_of),
// and the app shows it inside the hub's entry, not as a host of its own. state.hosts still holds every instance.
function isPart(h) { return !!h.part_of && (state.hosts || []).some((x) => x.name === h.part_of && x !== h); }
function listedHosts() { return (state.hosts || []).filter((h) => !isPart(h)); }
function partsOf(name) { return (state.hosts || []).filter((h) => h.part_of === name && isPart(h)); }
const PART_DOES = { provisioner: "creates and stops worker VMs" };
function partLabel(p) { return p.role ? p.role.charAt(0).toUpperCase() + p.role.slice(1) : "Part"; }

// agentPath is the API base for one agent.
function agentPath(a) {
  const pane = encodeURIComponent(a.pane_id);
  return isLocal(a) ? `/api/agents/${pane}` : `/api/hosts/${encodeURIComponent(a.host)}/agents/${pane}`;
}

// agentHash is the deep link: #/agent/<pane> for the server's own agents
// (as before), #/agent/<host>/<pane> for a peer's.
function agentHash(a) {
  const pane = encodeURIComponent(a.pane_id);
  return "#/agent/" + (isLocal(a) ? pane : encodeURIComponent(a.host) + "/" + pane);
}

// pathFor is agentPath for an agent id; it throws (inside the callers'
// try blocks) when the agent has gone away.
function pathFor(id) {
  const a = agentById(id);
  if (!a) {

    const err = new Error("agent is gone");
    err.status = 410;
    throw err;
  }
  return agentPath(a);
}

// pathForSend is pathFor for a message: a session on a worker that powered off is no longer listed
// (its host is down), but a message to it starts the worker: the hub does that (host_waking).
function pathForSend(id) {
  if (!agentById(id) && stoppedSession(id)) {
    const h = hostOf(id);
    return `/api/hosts/${encodeURIComponent(h)}/agents/${encodeURIComponent(id.slice(h.length + 1))}`;
  }
  return pathFor(id);
}

function hostOf(id) {
  const i = (id || "").indexOf("/");
  return i > 0 ? id.slice(0, i) : null;
}

function hostStatus(name) { return state.hosts.find((h) => h.name === name); }

// setAgents applies an /api/agents answer or an SSE agents event.
// Statuses are used as class names and compared everywhere: anything else
// (a misbehaving hub peer) is shown as "unknown".
const AGENT_STATUSES = new Set(["idle", "working", "blocked", "done", "unknown"]);

function setAgents(d) {
  const first = !agentsSrc.at;
  srcOk(agentsSrc);
  if (first && !isDesktop()) setTimeout(renderTodos, 0); // the phone's To do card stops leaning on the list's "Reaching the hub…"
  state.agents = Array.isArray(d.agents) ? d.agents : [];
  for (const a of state.agents) {
    if (!AGENT_STATUSES.has(a.agent_status)) a.agent_status = "unknown";
  }
  if (Array.isArray(d.hosts)) {
    state.hosts = d.hosts;
    const local = d.hosts.find((h) => h.local);
    state.localHost = local ? local.name : null;
  }
  if (state.selected) {
    // a host that came up (or went down) changes the banner; a stopped session that is listed again is live
    if (state.stoppedOpen && agentById(state.selected)) { state.stoppedOpen = false; openDetail(state.selected); }
    renderWakeBanner();
  }
  launchHostSync(); // the host picked in the launch sheet joined the hub: its folders load
}

function fmtTime(iso) {
  if (!iso) return "";
  try {
    return new Date(iso).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
  } catch { return ""; }
}

function fmtMs(ms) {
  if (!ms) return "";
  if (ms < 1000) return ms + "ms";
  if (ms < 60000) return (ms / 1000).toFixed(1) + "s";
  return Math.round(ms / 60000) + "m";
}

/* ---------- markdown (vendored marked + DOMPurify) ---------- */
//
// Agent text is untrusted. marked (CommonMark + GFM) turns it into HTML and
// DOMPurify then cleans that HTML against a small allowlist, so whatever
// the parser lets through (raw HTML, odd URLs) is still only inert markup.
// Every caller gets a sanitized string; if either library failed to load,
// the text is shown escaped instead (never unsanitized HTML).

// Longer texts are shown as plain text: parsing is fast, but a megabyte of
// markup in one bubble is not worth the layout cost on a phone.
const MD_MAX_CHARS = 100000;

// Raw HTML an agent writes inline is kept only for these tags (DOMPurify
// still strips their attributes); any other tag, e.g. the `<String>` in
// "Vec<String>" or a <script>, is shown as literal text rather than eaten.
const MD_RAW_TAGS = new Set(("b i em strong u s del ins mark sub sup small kbd code pre br hr p " +
  "ul ol li blockquote details summary dl dt dd h1 h2 h3 h4 h5 h6 table thead tbody tr th td span div").split(" "));

const MD_PURIFY = {
  ALLOWED_TAGS: ["a", "b", "blockquote", "br", "code", "dd", "del", "details", "div", "dl", "dt", "em",
    "h1", "h2", "h3", "h4", "h5", "h6", "hr", "i", "input", "ins", "kbd", "li", "mark", "ol", "p", "pre",
    "s", "small", "span", "strong", "sub", "summary", "sup", "table", "tbody", "td", "th", "thead", "tr", "u", "ul"],
  ALLOWED_ATTR: ["href", "title", "class", "align", "start", "type", "checked", "disabled"],
  // Only absolute web and mail links; anything else (javascript:, data:,
  // relative paths that would land on this app) loses its href.
  // The one exception is a link to a To do item on this same hub
  // (/#/todo/<id> or #/todo/<id>): it stays, and opens in the app.
  ALLOWED_URI_REGEXP: /^(?:(?:https?:|mailto:)|\/?#\/todo\/t[0-9a-f]{10}$)/i, // a literal: app_test.go pins the sanitizer
  // DOMPurify checks every attribute value not listed as URI-safe against
  // that regexp; these never hold URLs, so exempt them.
  ADD_URI_SAFE_ATTR: ["align", "start", "type", "checked", "disabled"],
  ALLOW_DATA_ATTR: false,
  ALLOW_ARIA_ATTR: false,
};

let mdLib = null; // { marked instance } once set up; false if unavailable

function mdSetup() {
  if (mdLib !== null) return mdLib;
  const M = window.marked, P = window.DOMPurify;
  if (!M || !M.Marked || !P || !P.sanitize || !P.isSupported) return (mdLib = false);

  P.addHook("afterSanitizeAttributes", (node) => {
    const tag = node.nodeName;
    if (node.hasAttribute("class")) {
      // Keep only the classes this code emits (code languages, the table
      // wrapper); agent HTML must not borrow the app's own UI classes.
      const keep = node.getAttribute("class").split(/\s+/).filter((c) => /^(language-[\w+#.-]+|md-table)$/.test(c));
      if (keep.length) node.setAttribute("class", keep.join(" "));
      else node.removeAttribute("class");
    }
    if (tag === "A") {
      const href = node.getAttribute("href");
      const inApp = href != null && TODO_INAPP_RE.test(href);
      if (href != null && !inApp && !/^(?:https?:|mailto:)/i.test(href)) {
        node.removeAttribute("href"); // belt and braces with ALLOWED_URI_REGEXP
      }
      if (inApp) {
        node.removeAttribute("target"); // same tab: the hash change opens the item
        node.removeAttribute("rel");
      } else if (node.hasAttribute("href")) {
        node.setAttribute("target", "_blank");
        node.setAttribute("rel", "noopener noreferrer");
      }
    } else if (tag === "INPUT") {
      // Only GFM task-list boxes: read-only checkboxes.
      if (node.getAttribute("type") !== "checkbox") { node.remove(); return; }
      node.setAttribute("disabled", "");
    }
    for (const a of ["type", "checked", "disabled"]) {
      if (tag !== "INPUT" && node.hasAttribute(a)) node.removeAttribute(a);
    }
    if (tag !== "OL" && node.hasAttribute("start")) node.removeAttribute("start");
  });

  const m = new M.Marked({ gfm: true, breaks: true, async: false });
  const base = new M.Renderer();
  m.use({
    renderer: {
      html(token) {
        const t = token.text;
        if (/^\s*<!--[\s\S]*-->\s*$/.test(t)) return ""; // comments stay hidden
        const tags = [...t.matchAll(/<\/?([A-Za-z][\w-]*)/g)].map((x) => x[1].toLowerCase());
        if (!/<!--|<!|<\?/.test(t) && tags.length && tags.every((n) => MD_RAW_TAGS.has(n))) return t;
        return esc(t).replace(/\n/g, token.block ? "<br>" : "\n");
      },
      // Remote images are blocked by the CSP anyway: show a link instead.
      image(token) {
        const label = "🖼 " + (token.text || token.href || "image");
        if (!/^https?:/i.test(token.href || "")) return esc(label);
        return `<a href="${escAttr(token.href)}">${esc(label)}</a>`;
      },
      // Tables scroll sideways inside their own box, never the page.
      table(token) {
        return `<div class="md-table">${base.table.call(this, token)}</div>`;
      },
    },
  });
  // Titles and answers: raw HTML is shown as text, never interpreted.
  const inline = new M.Marked({ gfm: true, breaks: true, async: false });
  inline.use({ renderer: { html: (token) => esc(token.text) } });
  return (mdLib = { m, P, inline });
}

function escAttr(s) {
  return String(s ?? "").replace(/&/g, "&amp;").replace(/"/g, "&quot;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

// mdCache memoizes rendered HTML by message so reopening a chat or loading
// earlier pages does not parse the same long messages again.
const mdCache = new Map();
const MD_CACHE_MAX = 400;

// ---- copy buttons on code blocks ----
//
// Every fenced block gets a strip above it: the language on the left, a Copy
// button on the right. The strip is added to the already sanitized HTML (so
// DOMPurify needs no <button>), and the cached HTML keeps it. The button
// copies the block's own text when it is pressed (never the label, never a
// line number): see codeBlockText.
const COPY_ICON = '<svg viewBox="0 0 16 16" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><rect x="5.5" y="5.5" width="8" height="8" rx="1.5"/><path d="M10.5 3.5v-.2A1.3 1.3 0 0 0 9.2 2H3.8A1.8 1.8 0 0 0 2 3.8v5.4A1.3 1.3 0 0 0 3.3 10.5h.2"/></svg>';
const COPY_SHELLS = /^(sh|bash|shell|console|zsh)$/;

// copyWorthy: does an inline code span hold a value worth a tap to copy? A SHA
// (7-40 hex with a digit and a letter), a to-do or handoff id (t + 10 hex), a
// path or branch (starts with / ~/ ./, or has a / and no space), or an error
// line. Anything else (a word in code font) stays plain text.
function copyWorthy(s) {
  if (!s || s.length > 300 || /\n/.test(s)) return false;
  if (/^[0-9a-f]{7,40}$/.test(s) && /\d/.test(s) && /[a-f]/.test(s)) return true;
  if (TODO_ID_RE.test(s)) return true;
  if (/^(error|fatal|panic|warning)\b[: ]/i.test(s)) return true;
  if (/\s/.test(s)) return false;
  if (/^(\/|~\/|\.\/)[^/\s]/.test(s)) return true;
  return /^[\w.@+-]+(\/[\w.@+%=,:~-]+)+\/?$/.test(s) || /^https?:\/\/\S+$/.test(s);
}

function addCopyStrips(html) {
  if (!html.includes("<pre") && !html.includes("<code")) return html;
  const t = document.createElement("template");
  t.innerHTML = html;
  for (const c of t.content.querySelectorAll("code")) {
    if (c.closest("pre, a, .cp") || !copyWorthy(c.textContent)) continue;
    c.classList.add("cp");
    c.tabIndex = 0;
    c.setAttribute("role", "button");
    c.setAttribute("aria-label", "Copy " + c.textContent);
  }
  for (const pre of t.content.querySelectorAll("pre")) {
    const code = pre.firstElementChild;
    if (!code || code.tagName !== "CODE" || pre.parentElement && pre.parentElement.classList.contains("cb")) continue;
    const lang = ((/(?:^|\s)language-([\w+#.-]+)/.exec(code.className) || [])[1] || "").toLowerCase();
    const box = document.createElement("div");
    box.className = "cb";
    if (lang) box.dataset.lang = lang;
    box.innerHTML = `<div class="cb-bar"><span class="cb-lang">${esc(lang)}</span>` +
      `<button type="button" class="cb-copy" aria-label="Copy ${lang ? esc(lang) + " " : ""}code">${COPY_ICON}<span class="cb-t">Copy</span></button></div>`;
    pre.replaceWith(box);
    box.append(pre);
  }
  return t.innerHTML;
}

// codeBlockText is exactly what the block holds: its text with one trailing
// newline dropped. In a shell block, a leading "$ " is removed only when every
// non-blank line has one, so a block that mixes commands and output is copied whole.
function codeBlockText(box) {
  const code = box.querySelector("pre > code") || box.querySelector("pre");
  let t = code.textContent.replace(/\n$/, "");
  if (COPY_SHELLS.test(box.dataset.lang || "")) {
    const lines = t.split("\n"), real = lines.filter((l) => l.trim() !== "");
    if (real.length && real.every((l) => l.startsWith("$ "))) t = lines.map((l) => (l.startsWith("$ ") ? l.slice(2) : l)).join("\n");
  }
  return t;
}

// copyText writes text to the clipboard from inside a tap or key press:
// navigator.clipboard where it exists (https or localhost) and is allowed, then
// execCommand("copy") on an off-screen textarea (font-size 16px so iOS does not
// zoom; setSelectionRange because select() alone does nothing there).
// Resolves true or false; never rejects.
function copyText(text) {
  const legacy = () => {
    const ta = document.createElement("textarea");
    ta.value = text; ta.readOnly = true; ta.setAttribute("aria-hidden", "true");
    ta.style.cssText = "position:fixed;top:0;left:0;width:1px;height:1px;opacity:0;font-size:16px";
    document.body.append(ta);
    const keep = document.activeElement;
    ta.focus(); ta.select(); ta.setSelectionRange(0, text.length);
    let ok = false;
    try { ok = document.execCommand("copy"); } catch { ok = false; }
    ta.remove();
    if (keep && keep.focus) try { keep.focus({ preventScroll: true }); } catch {}
    return ok;
  };
  if (window.isSecureContext && navigator.clipboard && navigator.clipboard.writeText) {
    let p;
    try { p = navigator.clipboard.writeText(text); } catch { p = null; }
    if (p) return p.then(() => true, () => legacy());
  }
  return Promise.resolve(legacy());
}

let copyLive = null;
function copyAnnounce(msg) {
  if (!copyLive) {
    copyLive = document.createElement("div");
    copyLive.className = "sr-only";
    copyLive.setAttribute("role", "status");
    copyLive.setAttribute("aria-live", "polite");
    document.body.append(copyLive);
  }
  copyLive.textContent = "";
  setTimeout(() => { copyLive.textContent = msg; }, 30); // a change, so a repeat is read again
}

// A value that copies on a tap: inline code that looks like a SHA, a path or an
// id (copyWorthy), or any element with class "cp" (copies its data-copy, or its
// text). It shows a check for 1.5 s.
function copyTap(el) {
  const text = el.dataset.copy != null ? el.dataset.copy : el.textContent.trim();
  copyText(text).then((ok) => {
    clearTimeout(el._t);
    el.dataset.state = ok ? "ok" : "fail";
    if (ok) copyAnnounce("Copied " + (text.length > 60 ? "to clipboard" : text));
    else toast("Could not copy", true);
    el._t = setTimeout(() => { delete el.dataset.state; }, 1500);
  });
}
document.addEventListener("click", (ev) => {
  const cp = ev.target.closest && ev.target.closest(".cp");
  if (cp) { ev.preventDefault(); ev.stopPropagation(); copyTap(cp); }
}, true);
document.addEventListener("keydown", (ev) => {
  if (ev.key !== "Enter" && ev.key !== " ") return;
  const cp = ev.target.closest && ev.target.closest(".cp");
  if (cp && cp.getAttribute("role") === "button") { ev.preventDefault(); copyTap(cp); }
});

// A button that copies something bigger than its neighbourhood: a whole message,
// a report, a to-do's question and context. The Markdown source is kept here by
// key (the page renders the key, not the text), so a long report is not
// repeated in the DOM. copyBtnHtml registers the text and returns the button.
const copySrc = new Map();
function copyBtnHtml(key, text, label, aria, cls) {
  copySrc.delete(key); copySrc.set(key, text);
  if (copySrc.size > 3000) copySrc.delete(copySrc.keys().next().value);
  return `<button type="button" class="cpb${cls ? " " + cls : ""}" data-copy-key="${escAttr(key)}" aria-label="${escAttr(aria || label)}">${esc(label)}</button>`;
}
// cpOut: a Copy button for text that is already on the page (a tool call, a
// log, a snapshot). sel is a CSS selector, looked up from the button outwards:
// the nearest ancestor that is, or contains, a match. The text is what the user
// sees (innerText: line breaks and all), minus the button itself.
function cpOut(sel, label, aria) {
  return `<button type="button" class="cpb cpb-out" data-copy-target="${escAttr(sel)}" aria-label="${escAttr(aria || label)}">${esc(label)}</button>`;
}
function copyTargetText(b) {
  let el = null;
  for (let n = b.parentElement; n && !el; n = n.parentElement) el = n.matches(b.dataset.copyTarget) ? n : n.querySelector(b.dataset.copyTarget);
  if (!el) return null;
  const hid = [...el.querySelectorAll('.cpb, [aria-hidden="true"]')].filter((x) => !x.hidden);
  hid.forEach((x) => { x.hidden = true; });
  const t = el.innerText;
  hid.forEach((x) => { x.hidden = false; });
  return t.replace(/\n+$/, "");
}
document.addEventListener("click", (ev) => {
  const b = ev.target.closest && ev.target.closest(".cpb");
  if (!b) return;
  ev.preventDefault(); ev.stopPropagation(); // inside a <summary> this must not toggle it
  const text = b.dataset.copyTarget ? copyTargetText(b) : copySrc.get(b.dataset.copyKey);
  if (text == null) { toast("Nothing to copy: reload the page", true); return; }
  if (text === "") { toast("Nothing to copy yet"); return; }
  if (b.dataset.label == null) b.dataset.label = b.textContent;
  copyText(text).then((ok) => {
    clearTimeout(b._t);
    b.dataset.state = ok ? "ok" : "fail";
    b.textContent = ok ? "Copied" : "Not copied";
    if (ok) copyAnnounce("Copied to clipboard"); else toast("Could not copy", true);
    b._t = setTimeout(() => { delete b.dataset.state; b.textContent = b.dataset.label; }, 1500);
  });
}, true);

document.addEventListener("click", (ev) => {
  const btn = ev.target.closest && ev.target.closest(".cb-copy");
  if (!btn) return;
  const box = btn.closest(".cb");
  if (!box) return;
  const label = btn.querySelector(".cb-t");
  const reset = () => { delete btn.dataset.state; label.textContent = "Copy"; };
  copyText(codeBlockText(box)).then((ok) => {
    clearTimeout(btn._t);
    if (ok) {
      btn.dataset.state = "ok"; label.textContent = "Copied";
      copyAnnounce("Copied to clipboard");
      btn._t = setTimeout(reset, 1500);
    } else {
      // Select the block so the system Copy menu is one tap away.
      const r = document.createRange(); r.selectNodeContents(box.querySelector("pre"));
      const sel = getSelection(); sel.removeAllRanges(); sel.addRange(r);
      btn.dataset.state = "fail"; label.textContent = "Not copied";
      toast("Could not copy: the code is selected, use Copy from the menu", true);
      copyAnnounce("Could not copy. The code is selected.");
      btn._t = setTimeout(reset, 2500);
    }
  });
});

// renderMarkdown returns sanitized HTML for untrusted markdown text.
// max raises the size limit for a caller that shows a whole document (the
// Doc panel); chat text keeps MD_MAX_CHARS.
function renderMarkdown(src, key, max = MD_MAX_CHARS) {
  src = String(src ?? "");
  const hit = key && mdCache.get(key);
  if (hit && hit.src === src) return hit.html;
  let html;
  const lib = src.length <= max ? mdSetup() : false;
  if (!lib) {
    html = `<div class="md-plain">${esc(src)}</div>`;
  } else {
    try {
      html = addCopyStrips(lib.P.sanitize(lib.m.parse(src), MD_PURIFY));
    } catch {
      html = `<div class="md-plain">${esc(src)}</div>`;
    }
  }
  if (key) {
    mdCache.delete(key);
    if (mdCache.size >= MD_CACHE_MAX) mdCache.delete(mdCache.keys().next().value);
    mdCache.set(key, { src, html });
  }
  return html;
}

// renderInline returns sanitized HTML for a short text shown inside a line
// or a box (a to-do title, an answer): code spans, bold/italic, strikethrough
// and links, no block elements. Single newlines stay line breaks. Escaped
// text when the libraries are missing.
// links=false drops the anchors but keeps their text (a title sits inside a
// <button>, where a link must not be).
const MD_INLINE_TAGS = ["b", "br", "code", "del", "em", "i", "s", "strong"];
function renderInline(src, links = true) {
  src = String(src ?? "");
  const lib = src.length <= MD_MAX_CHARS ? mdSetup() : false;
  if (!lib) return esc(src);
  try {
    return lib.P.sanitize(lib.inline.parseInline(src), { ...MD_PURIFY, ALLOWED_TAGS: links ? ["a", ...MD_INLINE_TAGS] : MD_INLINE_TAGS });
  } catch {
    return esc(src);
  }
}

// mdOnOpen fills a <details> body with rendered markdown the first time it
// is opened: thinking and compaction summaries are usually never opened.
function mdOnOpen(details, target, text, key) {
  details.addEventListener("toggle", () => {
    if (!details.open || target.dataset.md) return;
    target.dataset.md = "1";
    target.innerHTML = renderMarkdown(text, key);
  });
}

/* ---------- agent list ---------- */

function activeMs(a) {
  const t = a.last_active ? Date.parse(a.last_active) : NaN;
  return Number.isNaN(t) ? 0 : t;
}

// sinceMs is when the agent entered its current status (0 if unknown).
function sinceMs(a) {
  const t = a && a.status_since ? Date.parse(a.status_since) : NaN;
  return Number.isNaN(t) ? 0 : t;
}

// fmtClock renders an elapsed time as m:ss (h:mm:ss past an hour).
function fmtClock(ms) {
  const s = Math.max(0, Math.floor(ms / 1000));
  const two = (n) => String(n).padStart(2, "0");
  if (s >= 3600) return `${Math.floor(s / 3600)}:${two(Math.floor(s / 60) % 60)}:${two(s % 60)}`;
  return `${Math.floor(s / 60)}:${two(s % 60)}`;
}

// fmtAgo renders a compact elapsed time: 45s, 12m, 3h, 2d.
function fmtAgo(ms) {
  const s = Math.max(0, Math.round((Date.now() - ms) / 1000));
  if (s < 60) return s + "s";
  if (s < 3600) return Math.floor(s / 60) + "m";
  if (s < 86400) return Math.floor(s / 3600) + "h";
  return Math.floor(s / 86400) + "d";
}

// reportAgeText says how old a ledger entry's report is ("report 3 from 2h ago"), so a reader can tell an old
// report from a new one. Empty without a report.
function reportAgeText(e) {
  if (!e || !e.final_report) return "";
  const what = e.report_source !== "explicit" ? "last reply, taken as its report," : e.report_seq > 1 ? `report ${e.report_seq}` : "report";
  const at = Date.parse(e.report_at || "");
  return Number.isNaN(at) ? `${what} age unknown` : `${what} from ${fmtAgo(at)} ago`;
}

// newerReplyMs is when the worker's last reply kept beside its report (a loop pass, or a turn that ended without
// a report) was written, when that is newer than the report; NaN otherwise.
function newerReplyMs(e) {
  if (!e || !e.last_pass_report) return NaN;
  const p = Date.parse(e.last_pass_report_at || ""), r = Date.parse(e.report_at || "");
  return Number.isNaN(p) || (!Number.isNaN(r) && p <= r) ? NaN : p;
}

// reportAgeHtml is the report's age as a quiet chip for a report's summary line, with the newer reply's age.
function reportAgeHtml(e) {
  const t = reportAgeText(e);
  if (!t) return "";
  const n = newerReplyMs(e);
  return ` <span class="rep-age">${esc(t)}${Number.isNaN(n) ? "" : ` · newer reply ${esc(fmtAgo(n))} ago`}</span>`;
}

// newerReplyHtml shows the newer reply under the report, labelled as not being a report.
function newerReplyHtml(e, key) {
  const n = newerReplyMs(e);
  if (Number.isNaN(n)) return "";
  return `<div class="rep-newer"><div class="rep-newer-h">Newer: its last reply, ${esc(fmtAgo(n))} ago (a turn that ended without a report; not a report)</div><div class="md">${renderMarkdown(e.last_pass_report, "newer:" + key)}</div></div>`;
}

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

/* ---------- honest loading: has the hub answered yet? ---------- */
//
// Each list a screen draws comes from a source: { at, err, since }. at is when the hub last answered
// (0: not yet in this visit), err is why the last try failed, since is when the current wait began.
// A screen draws its rows when it has them; its empty state only once the hub has answered (at > 0);
// and otherwise srcWaitHtml: skeleton rows while trying, then "Can't reach the hub" with Try again
// after a failure or SRC_GIVEUP_MS without an answer. A failed poll after an answer changes nothing
// on screen: the rows already loaded stay. (The offline strip and saved state build on these records.)
const SRC_GIVEUP_MS = 10000;
const srcs = new Map(); // name -> source, for the Try again buttons

// srcNew makes (or, for the same name, replaces) a source. retry asks again; redraw repaints the screens that show it.
// The wait counts from now, or for a lazy source (read only when its screen opens) from its first read (srcStart).
function srcNew(name, retry, redraw, lazy) {
  const s = { name, at: 0, err: "", since: Date.now(), started: !lazy, retry, redraw, timer: null, saved: false, waiters: [] };
  const old = srcs.get(name);
  if (old) clearTimeout(old.timer);
  srcs.set(name, s);
  return s;
}
function srcStart(s) { if (!s.started) { s.started = true; s.since = Date.now(); srcArm(s); } }
// srcArm repaints when the wait runs out, so a screen never sits on its skeleton.
function srcArm(s) {
  if (s.timer || !s.started || s.at || !s.redraw) return;
  s.timer = setTimeout(() => { s.timer = null; if (!s.at) s.redraw(); }, Math.max(0, s.since + SRC_GIVEUP_MS - Date.now()) + 50);
}
// A fresh answer replaces one shown from what this device saved (saved), and is saved in turn (cacheFresh).
function srcOk(s) { s.at = Date.now(); s.err = ""; s.saved = false; clearTimeout(s.timer); s.timer = null; stripSoon(); cacheFresh(s); srcWake(s, null); }
// srcFail notes why the last try failed. Before any answer the screen says so; after one it keeps its rows, marked as old.
function srcFail(s, e) { s.err = hubErrText(e); stripSoon(); srcWake(s, e || { network: true }); }
// srcNext: a promise of s's next answer (null) or failure (the error), for a refresh that waits on it (hubRefresh).
function srcNext(s) { return new Promise((ok) => s.waiters.push(ok)); }
function srcWake(s, e) { const w = s.waiters; if (!w.length) return; s.waiters = []; for (const ok of w) ok(e); }
// srcDown: nothing has come from the hub, and the last try failed or has taken too long.
function srcDown(s) { return !s.at && (!!s.err || (s.started && Date.now() - s.since >= SRC_GIVEUP_MS)); }
// srcAgain: Try again. The wait starts over, so the skeleton shows while the new try is out.
function srcAgain(s) {
  s.err = ""; s.since = Date.now(); s.started = true;
  clearTimeout(s.timer); s.timer = null;
  if (s.redraw) s.redraw();
  if (s.retry) s.retry();
  stripSoon();
}

// hubErrText is why a request to the hub failed, in words (never a bare "Failed to fetch").
function hubErrText(e) {
  if (!e) return navigator.onLine === false ? "This device is offline." : "The connection to the hub failed.";
  if (e.status === 401) return UNAUTHORIZED_MSG;
  if (e.network) return navigator.onLine === false ? "This device is offline." : "The connection to the hub failed.";
  if (e.timeout) return "The hub did not answer in time.";
  if (e.status >= 500) return `The hub answered ${e.status}${e.message && e.message !== String(e.status) ? ": " + e.message : ""}.`;
  return String((e && e.message) || e || "failed");
}

// ---- Saved state (#136 slice 4) ----
//
// The last good answer of each list (agents and hosts, To do, Status's ledger and board, Pages' list, peers, releases,
// archived, usage) is kept on this device in IndexedDB, one record per list, so opening the app shows them at once:
// marked old (srcStale, the strip's "Updating… · list from 2 h ago") until the hub's fresh answer replaces them.
// - Never saved: transcripts, page bodies, or anything else not in that list. Long strings are cut.
// - Per hub, since IndexedDB is per origin; per user, since every record carries the viewer /api/version named
//   (an HMAC of the login, viewer.go). Another viewer, a 401, or Settings › Forget saved data empties the store.
// - Caps: 512 KB a record (a bigger one is not kept), 2 MB in all (answered to-dos go first, then the board, then the
//   oldest record), 7 days (an older record is deleted, not shown). Writes: at most one per list every 10 s, and all
//   that are waiting when the page is hidden.
// - A real empty state still waits for a fresh answer: an empty list is never saved, and never shown from here.
// - Storage that fails (private mode, quota, IndexedDB missing, blocked or throwing) only means nothing is saved:
//   every call here swallows its errors, and the app works as it did without it.
const CACHE_DB = "comebye-cache", CACHE_STORE = "src";
const CACHE_MAX = 2 << 20, CACHE_REC_MAX = 512 << 10, CACHE_AGE_MS = 7 * 86400000, CACHE_GAP_MS = 10000, CACHE_OPEN_MS = 3000;
const cache = {
  db: null,           // Promise of the IDBDatabase, or of null when there is none to be had
  off: false,         // storage failed: nothing is read or written for the rest of this visit
  viewer: "",         // who /api/version says is asking; nothing is written until it is known
  items: new Map(),   // name -> { name, src, get, put, drop, lean, has, saved }
  dirty: new Set(),   // names with a fresh answer not written yet
  last: new Map(),    // name -> when it was last written
  sizes: new Map(),   // name -> { size, at } of what the store holds
  timer: null, flushing: false, gen: 0,
};
// cacheItem registers a list. get() is what to save (null: nothing, and the record goes); put(data) shows a saved
// answer (false when it would show nothing); drop() forgets one that was shown; lean(data) is a smaller version for
// when the store is full; has() says a fresh answer is already in (default: its source has answered).
function cacheItem(name, o) { cache.items.set(name, { name, src: null, lean: null, has: null, ...o, saved: false }); }
// cacheCut is v with every string cut to n characters (and a depth limit): an agent's blocked reason, a report.
function cacheCut(v, n, depth = 0) {
  if (typeof v === "string") return v.length > n ? v.slice(0, n) + "…" : v;
  if (!v || typeof v !== "object" || depth > 8) return v;
  if (Array.isArray(v)) return v.map((x) => cacheCut(x, n, depth + 1));
  const o = {};
  for (const [k, x] of Object.entries(v)) o[k] = cacheCut(x, n, depth + 1);
  return o;
}
function cacheDb() {
  if (cache.off) return Promise.resolve(null);
  if (!cache.db) {
    cache.db = new Promise((resolve) => {
      let done = false, timer = 0;
      const end = (db) => {
        if (done) { try { if (db) db.close(); } catch {} return; }
        done = true;
        clearTimeout(timer);
        if (!db) cache.off = true;
        resolve(db);
      };
      timer = setTimeout(() => end(null), CACHE_OPEN_MS); // blocked by another tab, or a browser that never answers
      try {
        const rq = indexedDB.open(CACHE_DB, 1);
        rq.onupgradeneeded = () => { try { rq.result.createObjectStore(CACHE_STORE, { keyPath: "name" }); } catch {} };
        rq.onsuccess = () => {
          const db = rq.result;
          db.onversionchange = () => { try { db.close(); } catch {} cache.db = null; };
          end(db);
        };
        rq.onerror = (ev) => { try { ev.preventDefault(); } catch {} end(null); };
      } catch { end(null); } // no indexedDB at all, or a SecurityError
    });
  }
  return cache.db;
}
// cacheTx runs fn(store) in one transaction; it resolves with what fn returned (a box its callbacks fill), or null
// when anything failed. It never rejects.
async function cacheTx(mode, fn) {
  const db = await cacheDb();
  if (!db) return null;
  return new Promise((resolve) => {
    try {
      const tx = db.transaction(CACHE_STORE, mode);
      const box = fn(tx.objectStore(CACHE_STORE)) || {};
      tx.oncomplete = () => resolve(box);
      tx.onerror = (ev) => { try { ev.preventDefault(); } catch {} };
      tx.onabort = () => resolve(null); // quota, or the store went away
    } catch { resolve(null); }
  });
}
function cacheRec(it, data, viewer) {
  let json;
  try { json = JSON.stringify(data); } catch { return null; }
  if (typeof json !== "string") return null;
  return { name: it.name, viewer, at: (it.src && it.src.at) || Date.now(), json, size: new TextEncoder().encode(json).length };
}
// cacheFresh: s has a fresh answer; its list is written (within the 10 s gap).
function cacheFresh(s) {
  for (const it of cache.items.values()) if (it.src === s) cacheMark(it.name);
}
// cacheMark: the list name has a fresh answer that is not a source's (the board, peers).
function cacheMark(name) {
  const it = cache.items.get(name);
  if (!it) return;
  it.saved = false;
  if (cache.off) return;
  cache.dirty.add(name);
  cacheSchedule();
}
function cacheSchedule() {
  if (cache.timer || !cache.dirty.size || cache.off) return;
  let at = Infinity;
  for (const n of cache.dirty) at = Math.min(at, (cache.last.get(n) || 0) + CACHE_GAP_MS);
  cache.timer = setTimeout(() => { cache.timer = null; cacheFlush(false); }, Math.max(300, at - Date.now()));
}
// cacheFlush writes the lists that have waited out their gap (all of them when the page is being hidden).
async function cacheFlush(all) {
  if (cache.off || cache.flushing || !cache.viewer || state.unauthorized || !cache.dirty.size) return;
  cache.flushing = true;
  try {
    const db = await cacheDb();
    if (!db) return;
    const now = Date.now(), viewer = cache.viewer, gen = cache.gen;
    const due = [...cache.dirty].filter((n) => all || now - (cache.last.get(n) || 0) >= CACHE_GAP_MS);
    if (!due.length || gen !== cache.gen) return;
    const puts = new Map(), dels = new Set();
    for (const n of due) {
      cache.dirty.delete(n);
      cache.last.set(n, now);
      const it = cache.items.get(n);
      let data = null;
      try { data = it.get(); } catch { data = null; }
      let rec = data == null ? null : cacheRec(it, data, viewer);
      if (rec && rec.size > CACHE_REC_MAX && it.lean) { const l = it.lean(data); rec = l == null ? null : cacheRec(it, l, viewer); }
      if (rec && rec.size <= CACHE_REC_MAX) puts.set(n, rec); else dels.add(n);
    }
    // Over 2 MB in all: answered to-dos go first, then the board, then the oldest record.
    const sizes = new Map(cache.sizes);
    for (const n of dels) sizes.delete(n);
    for (const [n, r] of puts) sizes.set(n, { size: r.size, at: r.at });
    const total = () => { let t = 0; for (const v of sizes.values()) t += v.size; return t; };
    const evict = (n) => { sizes.delete(n); puts.delete(n); dels.add(n); };
    if (total() > CACHE_MAX && sizes.has("todos")) {
      const it = cache.items.get("todos");
      let l = null;
      try { l = it.lean(it.get()); } catch { l = null; }
      const r = l == null ? null : cacheRec(it, l, viewer);
      if (r && r.size < sizes.get("todos").size) { puts.set("todos", r); dels.delete("todos"); sizes.set("todos", { size: r.size, at: r.at }); }
    }
    if (total() > CACHE_MAX && sizes.has("board")) evict("board");
    while (total() > CACHE_MAX && sizes.size) {
      let old = null;
      for (const [n, v] of sizes) if (!old || v.at < sizes.get(old).at) old = n;
      evict(old);
    }
    const box = await cacheTx("readwrite", (st) => {
      for (const n of dels) st.delete(n);
      for (const r of puts.values()) st.put(r);
    });
    if (box && gen === cache.gen) cache.sizes = sizes;
  } finally {
    cache.flushing = false;
    cacheSchedule();
  }
}
// cacheRestore (on open) shows what was saved for the lists the hub has not answered yet, marked old.
async function cacheRestore() {
  const gen = cache.gen;
  const box = await cacheTx("readonly", (st) => { const b = {}; const rq = st.getAll(); rq.onsuccess = () => { b.value = rq.result; }; return b; });
  if (!box || !Array.isArray(box.value) || gen !== cache.gen) return;
  const now = Date.now(), gone = [], shown = [];
  const viewers = new Set(box.value.map((r) => r && r.viewer));
  if (viewers.size > 1 || (cache.viewer && !viewers.has(cache.viewer) && box.value.length)) { cacheClear(); return; } // not one person's: forget it all
  for (const r of box.value) {
    const it = r && cache.items.get(r.name);
    if (!it || typeof r.json !== "string" || !(r.at > 0) || now - r.at > CACHE_AGE_MS || r.at > now + 300000) { if (r && r.name != null) gone.push(r.name); continue; }
    cache.sizes.set(r.name, { size: r.size || r.json.length, at: r.at });
    if (it.has ? it.has() : it.src && it.src.at > 0) continue; // the hub was quicker
    let ok = false;
    try { ok = it.put(JSON.parse(r.json)) !== false; } catch { ok = false; }
    if (!ok) continue;
    it.saved = true;
    const s = it.src;
    if (s) { s.at = r.at; s.saved = true; s.err = ""; clearTimeout(s.timer); s.timer = null; }
    shown.push(it);
  }
  if (gone.length) cacheTx("readwrite", (st) => { for (const n of gone) st.delete(n); });
  if (shown.length) cacheRedraw();
}
function cacheRedraw() {
  for (const s of srcs.values()) if (s.redraw) { try { s.redraw(); } catch {} }
  try { renderTodos(true); renderStatus(); peersHostsChanged(); renderNav(); } catch {}
  stripSoon();
}
// cacheDropShown takes away what was shown from the store (another viewer's, or forgotten on a 401): those screens
// wait for the hub again, or say they can't reach it.
function cacheDropShown() {
  let any = false;
  for (const it of cache.items.values()) {
    if (!it.saved) continue;
    any = true;
    it.saved = false;
    try { it.drop(); } catch {}
    const s = it.src;
    if (s && s.saved) {
      s.saved = false; s.at = 0;
      if (!hub.up) s.err = hubErrText(null);
    }
  }
  if (any) cacheRedraw();
}
// cacheClear empties the store and stops what was waiting to be written.
function cacheClear() {
  cache.gen++;
  cache.dirty.clear();
  cache.sizes.clear();
  clearTimeout(cache.timer); cache.timer = null;
  return cacheTx("readwrite", (st) => { st.clear(); });
}
// cacheForget: a 401 (this login is no longer allowed), or Settings › Forget saved data.
function cacheForget(why) {
  if (why === "401") cache.viewer = "";
  cacheDropShown();
  return cacheClear();
}
// cacheViewer: /api/version named who is asking. What was saved for someone else is forgotten, and from now on
// what this viewer reads is saved. A hub that names no viewer (an older one) gets nothing saved.
function cacheViewer(v) {
  if (!v || typeof v !== "string" || v === cache.viewer) return;
  cache.viewer = v;
  const gen = cache.gen;
  cacheTx("readonly", (st) => { const b = {}; const rq = st.getAll(); rq.onsuccess = () => { b.value = rq.result; }; return b; }).then((box) => {
    if (!box || gen !== cache.gen || cache.viewer !== v) return;
    const recs = Array.isArray(box.value) ? box.value : [];
    if (recs.some((r) => !r || r.viewer !== v)) {
      cacheDropShown();
      cacheClear().then(() => { for (const it of cache.items.values()) if (it.has ? it.has() : it.src && it.src.at > 0) cacheMark(it.name); });
    } else cacheSchedule();
  });
  cacheSchedule();
}
// cacheBytes: how much the store holds, for Settings.
function cacheBytes() { let t = 0; for (const v of cache.sizes.values()) t += v.size; return t; }

// ---- The offline strip and old rows (#136 slice 2) ----
//
// One quiet strip under the header of the screen you are on, while that screen shows rows from an answer that is not
// live: "Offline · list from 12 min ago · Retry" (the device is offline), "Can't reach the hub · …" (the live connection
// is lost), "Not updating · …" (this screen's own read failed), "Updating… · …" (the link is back, this screen's fresh
// answer is not in yet), then "Updated" for a moment. A screen with nothing to show says so in its body (srcWaitHtml):
// no strip. A drop shorter than STRIP_BLIP_MS shows nothing, so a normal reconnect never flickers. Old rows lose their
// live colour and their times freeze (.stale), so nothing looks live that isn't.
const STRIP_BLIP_MS = 8000, STRIP_BACK_MS = 1200, STRIP_TICK_MS = 30000;
const hub = {
  up: true,        // the live connection (the event stream, or a read of the hub) works, as far as we know
  downAt: 0,       // when it was lost
  lostAt: 0,       // when the last loss that counted (past the blip, or offline) began: answers older are old
  kind: "",        // what the strip shows now ("" when hidden)
  backUntil: 0,    // "Updated" shows until then
  tryUntil: 0,     // Retry was pressed: "Trying…" until then, or until an answer
  timer: null, tick: null, soon: false, stale: new Map(),
};
// hubLost: the live connection is gone, past a blip (or the device itself says it is offline).
function hubLost() { return !hub.up && (navigator.onLine === false || Date.now() - hub.downAt >= STRIP_BLIP_MS); }
// srcStale: s has rows from the hub, but they are not live: its last read failed, the connection is lost, or the
// answer predates the last loss and no fresh one has come since, or it is what this device saved (no answer this visit).
function srcStale(s) { return !!s && s.at > 0 && (!!s.err || s.saved || hubLost() || s.at < hub.lostAt); }
function hubUp() {
  if (hub.up) return;
  hub.up = true;
  hub.tryUntil = 0;
  if (hub.lostAt) {
    // Back after a real loss: ask again for what the screens show, so each one's old marking clears with its own answer.
    for (const s of [ledgerSrc, todosSrc, stripView().src]) if (s !== agentsSrc && s.started && s.at && s.at < hub.lostAt && s.retry) s.retry();
  }
  stripSync();
}
function hubDown() {
  // A Retry that fails at once still shows "Trying…" for its 2 s, so the tap is seen to have done something.
  if (hub.up) { hub.up = false; hub.downAt = Date.now(); }
  clearTimeout(hub.timer);
  hub.timer = setTimeout(stripSync, Math.max(0, hub.downAt + STRIP_BLIP_MS - Date.now()) + 20);
  stripSync();
}
// stripAgo: "just now", "12 min ago", "14:02" (today) or "Mon 14:02".
function stripAgo(at) {
  const s = (Date.now() - at) / 1000;
  if (s < 60) return "just now";
  if (s < 3600) return Math.floor(s / 60) + " min ago";
  return clockAt(at);
}
function clockAt(ms) {
  const d = new Date(ms), hm = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return d.toDateString() === new Date().toDateString() ? hm : d.toLocaleDateString([], { weekday: "short" }) + " " + hm;
}
// frozenAt is a row's time while it is old: "at 14:02" instead of a count that keeps moving.
function frozenAt(ms) { return "at " + clockAt(ms); }

// stripView: the header of the screen in front (the widest header on top), and the source its rows come from.
const STRIP_SRC = [["#st-screen, #p-status", "ledger", "status"], ["#p-todo", "todos", "to-dos"], ["#pages", "pages", "pages"],
  ["#peers", "agents", "hosts"], ["#usage", "usage", "usage"], ["#archived", "archived", "archive"]];
function stripView() {
  let best = null, bw = 0;
  for (const h of document.querySelectorAll("header")) {
    if (h.closest("[hidden], [inert], .attach-menu, dialog")) continue;
    const r = h.getBoundingClientRect();
    if (r.width < 1 || r.height < 1 || r.bottom <= 0 || r.top >= innerHeight || r.right <= 0 || r.left >= innerWidth) continue;
    const top = document.elementFromPoint(Math.min(innerWidth - 1, Math.max(0, r.left + r.width / 2)), Math.min(innerHeight - 1, Math.max(0, r.top + r.height / 2)));
    if (!top || !h.contains(top)) continue;
    if (r.width > bw) { best = h; bw = r.width; }
  }
  const hit = best && STRIP_SRC.find(([sel]) => best.closest(sel));
  return { header: best, src: (hit && srcs.get(hit[1])) || agentsSrc, noun: hit ? hit[2] : "list" };
}
// todoAgesSync sets the To do ages in place, frozen or counting: a list that is not redrawn (an answer being typed
// in it) still stops counting when it goes old.
function todoAgesSync() {
  const old = srcStale(todosSrc);
  for (const e of document.querySelectorAll(".td-age[data-at], .td-mage[data-at], .td-asked[data-at]")) {
    const at = Number(e.dataset.at), a = old ? frozenAt(at) : fmtAgo(at);
    const t = e.classList.contains("td-asked") && !old ? a + " ago" : a;
    if (e.textContent !== t) e.textContent = t;
  }
}
// stripListShown: the agents list is on screen beside another (a desktop's left column, not collapsed).
function stripListShown() {
  const el = $("agents");
  if (!el || el.offsetParent === null) return false;
  const r = el.getBoundingClientRect();
  return r.width > 1 && r.height > 1 && r.right > 0 && r.left < innerWidth;
}
function stripSoon() {
  if (hub.soon) return;
  hub.soon = true;
  setTimeout(() => { hub.soon = false; stripSync(); }, 0);
}
// STALE_VIEWS: the containers whose rows go plain while their source is old.
const STALE_VIEWS = [["agents", "agents"], ["pr-items", "agents"], ["todo", "todos"], ["pt-body", "todos"], ["ss-body", "ledger"], ["ps-body", "ledger"],
  ["pgs-items", "pages"], ["us-view", "usage"], ["ar-list", "archived"], ["pr-releases", "releases"]];
function stripSync() {
  if (typeof agentsSrc === "undefined") return;
  const now = Date.now();
  if (hubLost() && hub.lostAt !== hub.downAt) hub.lostAt = hub.downAt;
  hubGateSync();
  // Old rows: plain colours, frozen times. The agents list is drawn again when that changes (its times are in the markup).
  for (const [id, name] of STALE_VIEWS) {
    const el = $(id), on = srcStale(srcs.get(name));
    if (el) el.classList.toggle("stale", on);
  }
  const listOld = srcStale(agentsSrc);
  if (hub.stale.get("agents") !== listOld) { hub.stale.set("agents", listOld); renderList(); }
  // The To do list's ages ("7m") freeze while it is old, and count again with a fresh answer.
  const todoOld = srcStale(todosSrc);
  if (hub.stale.get("todos") !== todoOld) { hub.stale.set("todos", todoOld); if (typeof renderTodos === "function" && todos.on === true) { renderTodos(); todoAgesSync(); } }
  if (window.SP && window.SP.hubChanged) window.SP.hubChanged();
  const v = stripView(), s = v.src;
  let kind = "";
  if (s.at) {
    if (hubLost()) kind = navigator.onLine === false ? "offline" : "down";
    else if (s.err) kind = "stuck";
    else if (s.at < hub.lostAt || s.saved) kind = "updating";
  }
  if (!kind && hub.kind && hub.kind !== "back") hub.backUntil = now + STRIP_BACK_MS;
  if (!kind && hub.backUntil > now) kind = "back";
  hub.kind = kind;
  let el = $("hub-strip");
  if (!el) {
    el = document.createElement("div");
    el.id = "hub-strip";
    el.className = "hub-strip";
    el.setAttribute("role", "status");
    el.setAttribute("aria-live", "polite");
    el.addEventListener("click", (ev) => { if (ev.target.closest("button")) stripRetry(); });
  }
  if (!kind || !v.header) {
    el.hidden = true;
    el.dataset.kind = "";
  } else {
    const trying = hub.tryUntil > now;
    const what = { offline: "Offline", down: "Can’t reach the hub", stuck: "Not updating", updating: "Updating…", back: "Updated" }[kind];
    // When the whole link is out, the agents list beside this screen (a desktop's left column) is old too: say both.
    let noun = v.noun, from = s.at;
    if ((kind === "offline" || kind === "down") && s !== agentsSrc && agentsSrc.at && isDesktop() && stripListShown()) { noun = "list and " + noun; from = Math.min(from, agentsSrc.at); }
    const age = kind === "back" ? "" : ` · <span class="hs-age">${esc(noun)} from ${esc(stripAgo(from))}</span>`;
    const btn = kind === "back" || kind === "updating" ? "" : `<button type="button" class="hs-retry"${trying ? " disabled" : ""}>${trying ? "Trying…" : "Retry"}</button>`;
    const html = `<span class="hs-dot" aria-hidden="true"></span><span class="hs-text"><b>${what}</b>${age}</span>${btn}`;
    if (el.dataset.html !== html) { el.dataset.html = html; el.innerHTML = html; }
    el.dataset.kind = kind;
    el.title = kind === "stuck" || kind === "down" ? s.err || "" : "";
    el.hidden = false;
    // Under the header, in the flow: it pushes the rows down rather than covering them; under a sticky header it sticks too.
    // Over a screen with floating chrome it is one of the chips under the left capsule (index.html "Floating chrome"),
    // before the ones that stay last (.fc-chip-end: the plan chip).
    const chips = floatMq.matches && v.header.querySelector(".fc-chips");
    if (chips) { const end = chips.querySelector(":scope > .fc-chip-end"); if (el.parentNode !== chips || (end && el.nextElementSibling !== end)) chips.insertBefore(el, end); }
    else if (v.header.nextElementSibling !== el) v.header.after(el);
    const sticky = getComputedStyle(v.header).position === "sticky";
    el.style.top = sticky ? v.header.offsetHeight + "px" : "";
    el.classList.toggle("sticky", sticky);
  }
  if (!el.isConnected) document.body.appendChild(el);
  // The age counts while the strip shows; "Updated" folds away on its own.
  clearTimeout(hub.tick);
  hub.tick = kind ? setTimeout(stripSync, kind === "back" ? Math.max(0, hub.backUntil - now) + 20 : hub.tryUntil > now ? hub.tryUntil - now + 20 : STRIP_TICK_MS) : null;
}
// stripRetry: the strip's Retry asks again now, without the reconnect backoff: the live connection and this screen's list.
function stripRetry() {
  hub.tryUntil = Date.now() + 2000;
  hubRefresh([stripView().src]);
  stripSync();
}
// hubRefresh asks again now, without the reconnect backoff: the live connection, the agents, and each list in list.
// The strip's Retry, ⋮ › Refresh and a pull all use it. It resolves once every one has answered (null) or one has
// failed (its error, for hubErrText); a list that has not answered in HUB_REFRESH_MS counts as failed. Each answer
// goes through srcOk as any other does, so it is saved (cacheFresh) and the strip's age starts again from it.
const HUB_REFRESH_MS = 12000;
function hubRefresh(list) {
  state.retryDelay = 1000;
  connectEvents();
  const waits = [refreshAgents().then(() => null, (e) => { agentsFailed(e); return e || { network: true }; })];
  for (const s of new Set(list)) {
    if (!s || s === agentsSrc || !s.retry) continue;
    waits.push(srcNext(s));
    s.retry();
  }
  const late = new Promise((ok) => setTimeout(() => ok({ timeout: true }), HUB_REFRESH_MS));
  return Promise.race([Promise.all(waits).then((r) => r.find(Boolean) || null), late]);
}

// ---- Pull to refresh (#136 slice 6) ----
//
// On a phone, pulling down at the top of the agents list, Status, Pages, Peers (hosts or releases), Usage or Archived
// asks the hub again (hubRefresh, as the strip's Retry does). A ring under the header fills as the finger pulls and
// pulses once at PTR_ARM px, where letting go refreshes; short of it nothing happens. Let go past it and the ring holds
// at PTR_HOLD px and spins until the screen's lists have answered, for at least PTR_SPIN ms so a quick answer is still
// seen. A failure says why in a toast (the strip says it too), and the rows that were there stay. The chat, Search,
// Settings, a page being read, menus and sheets, and the desktop never pull. Each screen's ⋮ › Refresh does the same.
// - The touch listeners are passive: nothing is prevented. At the top a screen has nothing to scroll up to, and
//   html.ptr-on (set only while one of these screens is in front, ptrSync) turns off the browser's own bounce and
//   its own pull to refresh, so this ring is the only thing that moves.
// - The pull gets heavier as it goes: the ring's offset is PTR_MAX·(1−e^(−d/PTR_MAX)) for d px of finger travel.
// - Arming also buzzes (haptic(8)) on Android when Settings › Vibrate is on (#135 slice 6); otherwise nothing.
const PTR_MAX = 140, PTR_ARM = 64, PTR_HOLD = 48, PTR_SPIN = 500, PTR_SLOP = 10, PTR_SIZE = 36;
// Each screen that pulls: the element that scrolls (the list's is the document), and the lists it shows beside the
// agents (which every refresh reads). The To do list, Status's ledger and Archived come only from a hub with a ledger.
const PTR_VIEWS = [
  { sel: "#list", doc: true, srcs: () => (ledger.on === true ? [todosSrc] : []) },
  { sel: "#ss-body", srcs: () => [ledgerSrc, ...(ledger.on === true ? [todosSrc] : [])] },
  { sel: "#pages .pgs-list", srcs: () => [pagesSrc] },
  { sel: "#peers .pr-list", srcs: () => [] },
  { sel: "#pr-releases", srcs: () => [rlsSrc] },
  { sel: "#us-body", srcs: () => [usageSrc] },
  { sel: "#ar-body", srcs: () => (ledger.on === true ? [archSrc] : [ledgerSrc]) },
];
const PTR_SKIP = "input, textarea, select, [contenteditable]:not([contenteditable='false']), .attach-menu, .pop, dialog, [role='dialog'], #keybar";
const ptr = { at: null, tgt: null, id: -1, x0: 0, y0: 0, base: 0, top: 0, pulling: false, off: 0, armed: false, busy: false, runs: 0, el: null };
// ptrFront: is one of the pulling screens in front (a phone, no agent open, no screen of another kind over it)?
function ptrFront() {
  if (isDesktop() || state.selected != null || rc.route || sx.route || review.open) return false;
  if (pgs.route && pgs.route.id) return false; // a page being read
  return true;
}
function ptrSync() {
  document.documentElement.classList.toggle("ptr-on", ptrFront());
  const m = $("scr-menu"); // its screen went away under it (back, a route): close it
  if (m && !m.hidden && !(scrMenu.from && scrMenu.from.closest("#st-screen.open, .screen:not([hidden])") && m.getClientRects().length)) toggleScreenMenu(false);
}
// ptrFind: the pulling screen a touch on t starts in, if it is at its top (and so is everything between t and it).
function ptrFind(t) {
  if (!t || !t.closest || !ptrFront() || t.closest(PTR_SKIP)) return null;
  for (const v of PTR_VIEWS) {
    const root = t.closest(v.sel);
    if (!root) continue;
    if (root.closest("[hidden], [inert]") || !root.getClientRects().length) return null;
    const scroller = v.doc ? document.scrollingElement : root;
    return ptrAtTop(t, root, scroller) ? { v, root, scroller } : null;
  }
  return null;
}
function ptrAtTop(t, root, scroller) {
  if (scroller.scrollTop > 0) return false;
  for (let n = t; n && n !== root; n = n.parentElement) if (n.scrollTop > 0) return false;
  return true;
}
// ptrViewIn: the pulling view shown in a screen (for its ⋮ › Refresh): Peers shows its hosts or its releases.
function ptrViewIn(screen) {
  for (const v of PTR_VIEWS) {
    const root = screen.matches(v.sel) ? screen : screen.querySelector(v.sel);
    if (root && !root.closest("[hidden]") && root.getClientRects().length) return v;
  }
  return null;
}
function ptrEl() {
  if (ptr.el) return ptr.el;
  const el = document.createElement("div");
  el.id = "ptr"; el.className = "ptr"; el.hidden = true;
  el.setAttribute("aria-hidden", "true");
  el.innerHTML = '<svg viewBox="0 0 24 24" aria-hidden="true"><circle class="ptr-track" cx="12" cy="12" r="9"/><circle class="ptr-fill" cx="12" cy="12" r="9" pathLength="100"/></svg>';
  document.body.appendChild(el);
  return (ptr.el = el);
}
// ptrEdge: the top of the pulling screen's rows on screen (under its header, and under the strip on the list).
function ptrEdge(at) {
  if (!at.v.doc) return at.root.getBoundingClientRect().top;
  let y = 0;
  for (const e of [at.root.querySelector(":scope > header"), $("hub-strip")]) if (e && !e.hidden && at.root.contains(e)) y = Math.max(y, e.getBoundingClientRect().bottom);
  return y;
}
// ptrDraw puts the ring off px below the edge (hidden above it at 0); fill is how far to the arm point, 0..1.
function ptrDraw(off, fill) {
  const el = ptrEl();
  el.style.transform = `translateY(${Math.round(ptr.top + off - PTR_SIZE)}px)`;
  el.style.opacity = String(Math.min(1, off / PTR_HOLD));
  el.querySelector(".ptr-fill").style.strokeDashoffset = String(100 * (1 - Math.max(0, Math.min(1, fill))));
}
function ptrHide() {
  const el = ptrEl();
  el.classList.remove("spin", "armed");
  el.classList.add("settle");
  ptrDraw(0, 0);
  el.dataset.state = "";
  clearTimeout(ptr.hideTimer);
  ptr.hideTimer = setTimeout(() => { if (!ptr.pulling && !ptr.busy) el.hidden = true; }, 220);
}
// ptrRun refreshes what the view shows. pulled: the ring spins (at least PTR_SPIN ms); otherwise (⋮ › Refresh) a toast
// says it is under way. Either way a failure is said in words.
async function ptrRun(v, pulled) {
  if (ptr.busy) return;
  ptr.busy = true;
  ptr.runs++;
  const t0 = performance.now(), el = ptrEl();
  if (pulled) {
    el.classList.remove("armed");
    el.classList.add("settle", "spin");
    el.dataset.state = "spin";
    ptrDraw(PTR_HOLD, 1);
  } else toast("Refreshing…");
  let err = null;
  try { err = await hubRefresh(v.srcs()); } catch (e) { err = e || { network: true }; }
  const left = PTR_SPIN - (performance.now() - t0);
  if (pulled && left > 0) await new Promise((ok) => setTimeout(ok, left));
  ptr.busy = false;
  if (pulled) ptrHide();
  if (err) toast("Couldn’t refresh · " + hubErrText(err));
  else if (!pulled) toast("Refreshed");
  stripSync();
}
// The move, end and cancel listeners go on the touch's own target, where the browser sends them for the rest of the
// touch: a poll that redraws the rows under the finger (the list's, Releases') takes that element out of the document,
// and an event on an element out of the document never reaches window.
const PTR_TOUCH = { passive: true };
addEventListener("touchstart", (ev) => {
  ptrSync();
  if (ptr.busy || ev.touches.length !== 1) { ptrLetGo(false); return; }
  const at = ptrFind(ev.target);
  if (!at) return;
  ptrLetGo(false);
  const t = ev.touches[0], tgt = ev.target;
  Object.assign(ptr, { at, tgt, id: t.identifier, x0: t.clientX, y0: t.clientY, pulling: false, off: 0, armed: false });
  tgt.addEventListener("touchmove", ptrMove, PTR_TOUCH);
  tgt.addEventListener("touchend", ptrEnd, PTR_TOUCH);
  tgt.addEventListener("touchcancel", ptrCancel, PTR_TOUCH);
}, PTR_TOUCH);
function ptrMove(ev) {
  if (!ptr.at) return;
  const t = [...ev.touches].find((x) => x.identifier === ptr.id);
  if (!t || ev.touches.length !== 1) { ptrLetGo(false); return; }
  const dx = t.clientX - ptr.x0, dy = t.clientY - ptr.y0;
  if (!ptr.pulling) {
    if (Math.abs(dx) > PTR_SLOP && Math.abs(dx) > Math.abs(dy)) { ptrLetGo(false); return; } // a sideways swipe
    if (dy < -PTR_SLOP) { ptrLetGo(false); return; } // a scroll down the list
    if (dy <= PTR_SLOP) return;
    if (!ptrAtTop(ptr.tgt, ptr.at.root, ptr.at.scroller)) { ptrLetGo(false); return; } // it scrolled after all
    ptr.pulling = true;
    ptr.base = ptr.y0 + PTR_SLOP;
    ptr.top = ptrEdge(ptr.at);
    const el = ptrEl();
    clearTimeout(ptr.hideTimer);
    el.classList.remove("settle", "spin", "armed");
    el.dataset.state = "pull";
    el.hidden = false;
  }
  const d = Math.max(0, t.clientY - ptr.base);
  ptr.off = PTR_MAX * (1 - Math.exp(-d / PTR_MAX));
  ptrDraw(ptr.off, ptr.off / PTR_ARM);
  const armed = ptr.off >= PTR_ARM;
  if (armed !== ptr.armed) {
    ptr.armed = armed;
    ptr.el.classList.toggle("armed", armed); // the pulse: letting go now refreshes
    ptr.el.dataset.state = armed ? "armed" : "pull";
    if (armed) haptic(8); // and on Android, with Settings › Vibrate on, a short buzz (inside the touch, as vibrate needs)
  }
}
function ptrEnd(ev) { if (ptr.at && ![...ev.touches].some((x) => x.identifier === ptr.id)) ptrLetGo(true); }
function ptrCancel() { ptrLetGo(false); }
// ptrLetGo ends a pull: past the arm point (and not cancelled) it refreshes, otherwise the ring goes back up.
function ptrLetGo(go) {
  const at = ptr.at, pulled = ptr.pulling, armed = ptr.armed, tgt = ptr.tgt;
  ptr.at = null; ptr.tgt = null; ptr.pulling = false; ptr.armed = false;
  if (tgt) {
    tgt.removeEventListener("touchmove", ptrMove, PTR_TOUCH);
    tgt.removeEventListener("touchend", ptrEnd, PTR_TOUCH);
    tgt.removeEventListener("touchcancel", ptrCancel, PTR_TOUCH);
  }
  if (!at || !pulled) return;
  if (go && armed) ptrRun(at.v, true); else ptrHide();
}

// The screens' ⋮ menu (Status, Pages, Peers, Usage, Archived on a phone): Refresh, as a pull does. One menu, moved
// into the .screen whose ⋮ opened it so it stacks with that screen; it closes when that screen goes (ptrSync).
const scrMenu = { from: null };
function toggleScreenMenu(show, btn) {
  const el = $("scr-menu");
  const open = show ?? (el.hidden || btn !== scrMenu.from); // another screen's ⋮ moves it there
  if (open === !el.hidden && (!open || btn === scrMenu.from)) return;
  if (open) {
    if (!el.hidden) toggleScreenMenu(false);
    scrMenu.from = btn;
    // Inside a .screen, to stack with it; Status (#st-screen) sits under the sheet backdrop, so there it stays on body.
    const host = btn.closest(".screen") || document.body;
    if (el.parentElement !== host) host.appendChild(el);
    el.hidden = false;
    popOpened("screen");
    placePop("screen", btn);
    btn.setAttribute("aria-expanded", "true");
    popItems(el)[0]?.focus();
  } else {
    el.hidden = true;
    popClosed("screen");
    if (scrMenu.from) scrMenu.from.setAttribute("aria-expanded", "false");
  }
}
document.addEventListener("click", (ev) => {
  const b = ev.target.closest && ev.target.closest(".scr-more");
  if (b) { ev.stopPropagation(); toggleScreenMenu(undefined, b); return; }
  if (ev.target.closest && ev.target.closest("#scr-refresh")) {
    const screen = scrMenu.from && scrMenu.from.closest(".screen, #st-screen"), v = screen && ptrViewIn(screen);
    toggleScreenMenu(false);
    if (v) ptrRun(v, false);
  }
});

// ---- Actions while offline (#136 slice 3) ----
//
// While the strip says "Offline" or "Can't reach the hub" (hubLost), every action that writes to the hub is shown as
// unavailable, with the reason, instead of being left to fail: its buttons get aria-disabled and a title, a tap says why,
// and the composer and an open to-do say it in words. Nothing is queued. What is typed stays where it is (the composer,
// a to-do's answer box), and the actions come back by themselves when the connection does. The app's own disabled
// states are left alone: this only adds aria-disabled, and takes away only what it added.
const HUB_WRITE_SEL = [
  // the composer: send (and Stop), the dialog card's choices and keys, images, keys, a queued prompt's cancel
  "#btn-send", "#answer button.opt", "#answer .pad button[data-key]", "#attach-paste", "#attach-pick", "#attach-keys", "#keypad button[data-key]", ".q-cancel",
  // To do: answer, choices, done, drop, keep, dismiss; decision sets; reviews; approvals
  ".td-answer-btn", ".td-opt", ".td-done", ".td-drop", ".td-keep", ".td-dismiss",
  ".ds-opt", ".ds-use", ".ds-all", ".ds-confirm", ".ds-fix", ".rv-good", ".rv-send", ".rv-chat", ".rv-chatpick", ".ap-go", ".ap-no", ".pc-deny",
  // Releases: Upgrade, Roll out, Deploy, Approve, Dismiss and their confirmations (Refresh and Cancel only read or close)
  "[data-rel]:not([data-rel='refresh']):not([data-rel='cancel'])",
  // hosts: Start, Stop, destroy, provisioning
  "[data-wk-start]", "[data-wk-yes]", "[data-sp-stop]", "[data-sp-yes]", "[data-ph-destroy]", "[data-az-act]",
  // an agent: mark, park, restart, fresh start, switch model, coordinator; new agents and chats
  "#row-mark", "#row-park", "#row-restart", "#d-mark", "#d-role", "#d-fresh", "#d-model",
  "#mk-go", "#pk-go", "#pk-rm", "#pk-pin", "#ps-go", "#rt-go", "#fs-go", "#sw-go", "#ln-go", "#cp-go",
  // marks and removals, the sweep, the archive
  "[data-act='unmark']", "[data-mb='unmark']", "[data-act='remove']", "[data-act='discard']", "[data-act='bulk-yes']",
  "[data-act='reask']", "[data-act='cleanup']", "[data-act='autoundo']", "[data-act='sw-delivered']", "[data-ar]", "#rv-sweep",
  // Pages: comments sent to the publisher, chats about a page, delete
  "#pgs-sendc", ".pgs-cmt.sent .pgs-cmtx", "#pgs-chatmi", "#pgs-chatnew", "#pgs-chatpick", "#pgs-del",
  // settings that the hub keeps: peers, prices, notifications
  "#pr-save", "[data-sx='remove-go']", "form[data-sx-form] button[type='submit']", "#us-saveprices", "#us-resetprices",
  "#notify-enable", "#notify-test", "#notify-disable",
].join(", ");
// Where the reason shows in words, besides the buttons: under the composer, and under an open to-do's buttons.
const HUB_NOTE_AT = [[".prompt", "Your message stays here. Send it when the hub is back."], ["#answer .ans-opts", "Choose when the hub is back."], [".td-panel .td-acts", "Your answer stays here. Send it when the hub is back."]];
const hubGate = { off: false, obs: null, queued: false };
function hubOff() { return typeof agentsSrc !== "undefined" && hubLost(); }
function hubOffWhy() {
  return navigator.onLine === false ? "Offline: this needs the hub." : "Can’t reach the hub: this needs it.";
}
// hubBlocked: a write tried while the hub can't be reached is not sent; it says why instead. True when it was stopped.
function hubBlocked() {
  if (!hubOff()) return false;
  toast(hubOffWhy() + " It comes back when the connection does.", true);
  return true;
}
function hubGateSweep() {
  hubGate.queued = false;
  const off = hubGate.off, why = hubOffWhy();
  if (off) {
    for (const el of document.querySelectorAll(HUB_WRITE_SEL)) {
      if (el.dataset.hubOff === why) continue;
      if (!("hubOff" in el.dataset)) {
        if (el.getAttribute("aria-disabled") === "true") continue; // the app's own: not ours to take back
        el.dataset.hubTitle = el.getAttribute("title") || "";
      }
      el.dataset.hubOff = why;
      el.setAttribute("aria-disabled", "true");
      el.title = why;
    }
    for (const [sel, say] of HUB_NOTE_AT) {
      for (const at of document.querySelectorAll(sel)) {
        const n = at.nextElementSibling;
        if (n && n.classList.contains("hub-off-note")) { if (n.textContent !== why + " " + say) n.textContent = why + " " + say; continue; }
        const d = document.createElement("div");
        d.className = "hub-off-note";
        d.setAttribute("role", "note");
        d.textContent = why + " " + say;
        at.after(d);
      }
    }
  } else {
    for (const el of document.querySelectorAll("[data-hub-off]")) {
      el.removeAttribute("aria-disabled");
      if (el.dataset.hubTitle) el.title = el.dataset.hubTitle; else el.removeAttribute("title");
      delete el.dataset.hubOff;
      delete el.dataset.hubTitle;
    }
    for (const n of document.querySelectorAll(".hub-off-note")) n.remove();
  }
}
// hubGateSync follows the strip: on while the hub can't be reached, off (at once, no reload) when it is back.
function hubGateSync() {
  const off = hubOff();
  document.documentElement.classList.toggle("hub-off", off);
  if (off === hubGate.off && !off) return;
  hubGate.off = off;
  if (off && !hubGate.obs) {
    // Screens redrawn while offline (a to-do opened, a poll's answer) get the same marking before they are painted.
    hubGate.obs = new MutationObserver(() => { if (!hubGate.queued) { hubGate.queued = true; queueMicrotask(hubGateSweep); } });
    hubGate.obs.observe(document.body, { childList: true, subtree: true });
  } else if (!off && hubGate.obs) { hubGate.obs.disconnect(); hubGate.obs = null; }
  hubGateSweep();
}
// A tap on a write action while offline does nothing but say why (before the action's own handler can run).
for (const type of ["click", "submit"]) {
  window.addEventListener(type, (ev) => {
    if (!hubGate.off || !ev.target || !ev.target.closest) return;
    const el = type === "submit" ? ev.submitter : ev.target.closest(HUB_WRITE_SEL);
    if (!el || !el.matches || !el.matches(HUB_WRITE_SEL)) return;
    ev.preventDefault();
    ev.stopImmediatePropagation();
    hubBlocked();
  }, true);
}

// srcWaitHtml is what a screen shows while it has nothing from s: skeleton rows, or, once the wait is over, why and Try again.
// title (optional) names what is waited for ("Opening alpha…"); rows is how many skeleton rows (3).
function srcWaitHtml(s, title, rows = 3) {
  if (srcDown(s)) {
    return `<div class="empty src-down" role="alert" data-src-state="down"><b>Can’t reach the hub</b><span>${esc(s.err || `No answer in ${SRC_GIVEUP_MS / 1000} seconds.`)}</span>` +
      `<button type="button" class="empty-act src-retry" data-src="${escAttr(s.name)}">Try again</button></div>`;
  }
  srcArm(s);
  const row = `<div class="skel-row"><i></i><span><b></b><b></b></span></div>`;
  // It shows 300 ms into the wait (a quick answer never flashes it), however often the screen is redrawn meanwhile.
  const delay = Math.max(0, 300 - (Date.now() - s.since));
  return `<div class="src-wait" role="status" data-src-state="wait" style="animation-delay:${delay}ms">${title ? `<div class="src-title">${esc(title)}</div>` : ""}${row.repeat(rows)}<div class="src-note">Reaching the hub…</div></div>`;
}

// srcQuietHtml is srcWaitHtml without words: one skeleton row, for a card whose screen already says
// "Reaching the hub…" or "Can't reach the hub" once (the phone's To do card above the agents list).
function srcQuietHtml(s) {
  const down = srcDown(s);
  if (!down) srcArm(s);
  const delay = Math.max(0, 300 - (Date.now() - s.since));
  return `<div class="src-wait src-quiet${down ? " down" : ""}" role="status" aria-label="${down ? "Not loaded" : "Loading"}" data-src-state="${down ? "down" : "wait"}" style="animation-delay:${delay}ms"><div class="skel-row"><i></i><span><b></b><b></b></span></div></div>`;
}

document.addEventListener("click", (ev) => {
  const b = ev.target.closest && ev.target.closest("button.src-retry[data-src]");
  const s = b && srcs.get(b.dataset.src);
  if (!s) return;
  ev.preventDefault();
  ev.stopPropagation();
  srcAgain(s);
});

// The agents list (and the hosts with it): the event stream, and /api/agents on open and resume.
const agentsSrc = srcNew("agents", () => {
  state.retryDelay = 1000;
  connectEvents();
  refreshAgents().catch(agentsFailed);
}, () => { renderList(); if (prs.route) renderPeers(); });
// The ledger (Status, Archived, roles) and the To do list, which is read once the ledger has answered.
const ledgerSrc = srcNew("ledger", () => { ledger.loadedAt = 0; loadLedger(); }, () => renderStatus());
const todosSrc = srcNew("todos", () => { todos.loadedAt = 0; if (ledger.on === true) loadTodos(); else loadLedger(); }, () => renderTodos(true));
// agentsFailed notes why the agents could not be read, while none have come yet.
function agentsFailed(e) {
  setConn(false);
  if (agentsSrc.at) return;
  srcFail(agentsSrc, e);
  agentsSrc.redraw();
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
    const nClosed = qq && parkedShown() ? parkedEntries().length : 0; // closed agents the box finds, listed below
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
        ${subLine(a)}${testingHtml(a)}${noteHtml(a)}${quietMs(a) && !whyBlocked(a) ? `<div class="why stuck" title="${escAttr(quietTitle(a))}">${esc(quietText(a))}</div>` : bgRunning(a) && !whyBlocked(a) && !noteOf(a) ? `<div class="why quiet" title="${escAttr(bgTitle(a))}">${esc(bgWhy(a))}</div>` : whyBlocked(a) ? `<div class="why" title="${escAttr(whyBlocked(a))}">${esc(whyBlocked(a))}</div>` : noteOf(a) ? `<div class="why quiet" title="${escAttr(noteOf(a))}">${esc(noteOf(a))}</div>` : ""}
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
    if (c && c.exists && c.unmerged_commits === 0 && c.own_commits === 0)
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

/* ---------- small helpers: browser storage, times ---------- */

function lsGet(k) { try { return localStorage.getItem(k); } catch { return null; } }
function lsSet(k, v) { try { localStorage.setItem(k, v); } catch {} }


/* ---------- marking a session ready to remove (detail view menu) ---------- */

function renderDetailMenu() {
  // The "⋯" is always there: it is the only way to mark, switch the model
  // or change the role. Items that need the ledger wait for it (disabled)
  // or, when this hub keeps none, give way to a note.
  const can = !!state.selected && switchable(agentById(state.selected));
  const lon = ledger.on === true && !!state.selected;
  const off = ledger.on === false;
  syncMenuExtras();
  $("d-model").hidden = !can;
  // An OpenClaw session is not a pane: nothing to remove, and it cannot coordinate.
  const oc = agentById(state.selected)?.agent === "openclaw";
  for (const id of ["d-mark", "d-role"]) { $(id).hidden = off || oc; $(id).disabled = !lon; }
  $("d-transcript").hidden = !lon;
  const st = $("d-mark-state");
  if (!lon) {
    $("d-fresh").hidden = true;
    renderMarkBar(null);
    st.hidden = !off;
    st.textContent = off ? "Marking and roles are not available on this hub" : "";
    if (!off) { $("d-mark").textContent = "Mark ready to remove… (loading)"; $("d-role").textContent = "Make coordinator (loading)"; }
    return;
  }
  const m = ledger.marked.get(state.selected);
  $("d-mark").textContent = m ? "Keep (unmark this session)" : "Mark ready to remove…";
  renderMarkBar(m);
  const um = m ? null : unmarkedOf(state.selected, UNMARKED_NOTE_MS);
  const kp = m ? null : keptOf(state.selected);
  st.hidden = !m && !um && !kp;
  if (m) st.textContent = "Marked ready to remove" + (m.reason ? ": " + m.reason : "");
  else if (kp) st.textContent = keptText(kp);
  else if (um) st.textContent = unmarkedText(um);
  const coord = isCoordinator(agentById(state.selected));
  $("d-role").textContent = coord ? "Not coordinator" : "Make coordinator";
  $("d-fresh").hidden = !(coord && agentById(state.selected)?.agent === "claude");
}

// toggleRole makes the viewed agent a coordinator (pinned in the list,
// its removal asks twice, agents cannot mark it), or not.
async function toggleRole() {
  const id = state.selected;
  toggleDetailMenu(false);
  if (!id || ledgerOpt.busy("role:" + id)) return;
  const a = agentById(id);
  const coord = isCoordinator(a);
  const was = ledger.roles.get(id);
  const want = coord ? "" : "coordinator";
  if (coord) {
    // Removing a coordinator hands its work over: show what moves first.
    let h = null;
    try {
      h = (await api("/api/roles", { method: "POST", body: JSON.stringify({ agent_id: id, role: "", dry_run: true }) })).handover;
    } catch (e) {
      toast("Could not preview the removal: " + e.message, true);
      return;
    }
    if (h && (h.moved.length || h.held.length)) {
      const line = (it) => `• ${it.what}${it.to ? " → " + it.to : ""}`;
      const text = [`Remove ${a?.name || id} as a coordinator?`];
      if (h.moved.length) text.push("", "Handed over:", ...h.moved.slice(0, 12).map(line));
      if (h.held.length) text.push("", "Held (no coordinator in its scope; you get a to-do):", ...h.held.slice(0, 12).map(line));
      if (!confirm(text.join("\n"))) return;
    }
  }
  const apply = () => { if (want) ledger.roles.set(id, { role: want, name: a ? a.name || "" : "", by: "app", at: new Date().toISOString() }); else ledger.roles.delete(id); };
  ledgerOpt.add("role:" + id, { apply });
  apply();
  redrawMarks();
  try {
    const d = await api("/api/roles", { method: "POST", body: JSON.stringify({ agent_id: id, role: want }) });
    ledger.roles = new Map(d.roles && typeof d.roles === "object" ? Object.entries(d.roles) : []);
    ledgerOpt.settle("role:" + id);
    ledgerOpt.each((e) => e.apply());
    toast(coord ? "No longer a coordinator" : "Now a coordinator");
  } catch (e) {
    ledgerOpt.drop("role:" + id);
    if (was) ledger.roles.set(id, was); else ledger.roles.delete(id);
    toast("Could not change the role: " + e.message, true);
  }
  redrawMarks();
}

function toggleDetailMenu(show) {
  const menu = $("d-menu");
  const open = show ?? menu.hidden;
  if (open === !menu.hidden) return;
  menu.hidden = !open;
  if (open) { renderDetailMenu(); if (ledger.on !== true && ledger.on !== false) loadLedger(); popOpened("detail"); popItems(menu)[0]?.focus(); }
  else popClosed("detail");
  $("d-more").setAttribute("aria-expanded", String(open));
}

// Marking: the detail view's bar and menu, and each row's menu, all end in
// markAgent (ask for an optional reason in a sheet) or unmarkAgent. Marking
// only proposes: the session is asked, and the user confirms in the review.

function renderMarkBar(m) {
  const bar = $("d-markbar");
  const show = ledger.on === true && !!state.selected && !!m;
  bar.hidden = !show;
  if (!show) { bar.innerHTML = ""; return; }
  // Marking lives in the "⋯" menu; the bar only appears once marked.
  bar.innerHTML = `<span class="lg-chip rtr">ready to remove</span><span class="mb-why">${esc(m.reason || "no reason given")}</span><button type="button" class="btn" data-mb="unmark">Keep</button>`;
}

function detailTranscript() {
  const id = state.selected;
  toggleDetailMenu(false);
  if (id) location.hash = rcWorkHash(id);
}

function toggleMark() {
  const id = state.selected;
  toggleDetailMenu(false);
  if (!id) return;
  if (ledger.marked.has(id)) unmarkAgent(id);
  else openMark(id);
}

const unmarkWaiting = new Set(); // agents whose Unmark is waiting for their mark request

async function unmarkAgent(id) {
  const key = "mark:" + id;
  // Unmark tapped while the mark's request is still on the wire: wait for it (the badge is already
  // showing) rather than dropping the tap, then unmark if the mark held. A second tap during the wait
  // is the same wait, so only the first goes on.
  if (ledgerOpt.busy(key)) {
    if (unmarkWaiting.has(id)) return;
    unmarkWaiting.add(id);
    await ledgerOpt.idle(key);
    unmarkWaiting.delete(id);
    if (!ledger.marked.has(id) || ledgerOpt.busy(key)) return;
  }
  const was = ledger.marked.get(id);
  const apply = () => ledger.marked.delete(id);
  ledgerOpt.add(key, { apply });
  apply();
  redrawMarks();
  try {
    await api("/api/marks/clear", { method: "POST", body: JSON.stringify({ agent_id: id }) });
    ledgerOpt.settle(key);
    toast("Kept: not marked again until its next round of work ends");
  } catch (e) {
    ledgerOpt.drop(key);
    if (was) ledger.marked.set(id, was);
    redrawMarks();
    toast("Could not keep it: " + e.message, true);
    return;
  }
  ledger.loadedAt = 0;
  await loadLedger();
}

const mk = { open: false, id: "", busy: false };

function openMark(id) {
  if (mk.open) return;
  const a = agentById(id);
  Object.assign(mk, { open: true, id, busy: false });
  history.pushState({ mark: true }, "", location.href);
  $("mk-name").textContent = a ? (a.name || a.pane_id || id) : id;
  $("mk-reason").value = "";
  $("mk-status").textContent = "";
  $("mk-go").disabled = false;
  $("mk").hidden = false;
  document.body.classList.add("sheet-open");
  $("mk-reason").focus();
}

function hideMark() {
  mk.open = false;
  $("mk").hidden = true;
  document.body.classList.remove("sheet-open");
  maybeReload();
}

function closeMark() {
  if (mk.busy) return;
  if (history.state && history.state.mark) history.back();
  else hideMark();
}

function syncMark() {
  if (mk.open && !(history.state && history.state.mark)) hideMark();
}

async function submitMark() {
  if (mk.busy) return;
  const id = mk.id;
  const reason = $("mk-reason").value.trim();
  const key = "mark:" + id;
  // The sheet closes and the agent shows as marked now; the request follows.
  const apply = () => ledger.marked.set(id, { agent_id: id, reason, by: "app", at: new Date().toISOString(), pending: true });
  ledgerOpt.add(key, { apply });
  apply();
  closeMark();
  redrawMarks();
  toast("Marked ready to remove");
  let d;
  try {
    d = await api("/api/marks", { method: "POST", body: JSON.stringify({ agent_id: id, reason }) });
    ledgerOpt.settle(key);
  } catch (e) {
    ledgerOpt.drop(key);
    ledger.marked.delete(id);
    redrawMarks();
    toast("Could not mark: " + e.message, true);
    // Reopen the sheet with the reason, so a second try is one tap.
    setTimeout(() => {
      if (mk.open) return;
      openMark(id);
      $("mk-reason").value = reason;
      $("mk-status").textContent = e.message;
    }, 200);
    return;
  }
  if (d && d.mark && d.mark.ask && d.mark.ask.state === "asking") toast("Marked ready to remove; asking the session what is left to finish");
  ledger.loadedAt = 0;
  await loadLedger();
}

/* ---------- restart in place: end the agent's program and start it again in its pane ---------- */
//
// POST /api/hosts/{host}/restart (internal/server/restart.go). Only an idle or done agent of a kind the hub can
// start again. The hub refuses, and closes nothing, for a working agent, a background task, an open dialog
// and (claude) a scheduled loop or wakeup; those come back as plain sentences, shown in the sheet.
const RESTART_KINDS = ["claude", "pi", "opencode", "goose"];
// canRestart: like canPark, but an unnamed agent can be restarted too (the hub names it for the moment).
function canRestart(a) {
  return !!a && RESTART_KINDS.includes(a.agent) && (a.agent_status === "idle" || a.agent_status === "done") && !isCoordinator(a);
}

// The sentences for the refusals; any other code shows the hub's own message.
const RESTART_REFUSALS = {
  agent_working: "It is working; restart it when it is idle",
  background_task: "A background task is running, and a restart would stop it. Restart it when that has finished",
  dialog_open: "A dialog is open in its pane; answer it first",
  kind_not_restartable: "Only claude, pi, opencode and goose agents can be restarted",
  restart_running: "A restart of this pane is already under way",
};
function restartRefusalText(err) {
  const known = RESTART_REFUSALS[err.code];
  if (known) return known;
  const m = String(err.message || "Could not restart");
  return m.charAt(0).toUpperCase() + m.slice(1);
}

const rt = { open: false, id: "", busy: false, force: false, done: false };

function openRestart(id) {
  if (rt.open) return;
  const a = agentById(id);
  if (!canRestart(a)) return;
  Object.assign(rt, { open: true, id, busy: false, force: false, done: false });
  history.pushState({ restart: true }, "", location.href);
  $("rt-name").textContent = a.name || a.pane_id || id;
  $("rt-result").textContent = "";
  $("rt-result").className = "ln-note";
  $("rt-status").textContent = "";
  $("rt-go").textContent = "Restart";
  $("rt-go").disabled = false;
  $("rt").classList.remove("busy");
  $("rt").hidden = false;
  document.body.classList.add("sheet-open");
  $("rt-go").focus();
}

function hideRestart() {
  rt.open = false;
  $("rt").hidden = true;
  document.body.classList.remove("sheet-open");
  maybeReload();
}

function closeRestart() {
  if (rt.busy) return;
  if (history.state && history.state.restart) history.back();
  else hideRestart();
}

function syncRestart() {
  if (rt.open && !(history.state && history.state.restart)) hideRestart();
}

async function submitRestart() {
  if (rt.busy) return;
  if (rt.done) { closeRestart(); return; }
  const a = agentById(rt.id);
  if (!a) { $("rt-status").textContent = "That agent is gone"; return; }
  rt.busy = true;
  $("rt").classList.add("busy");
  $("rt-go").disabled = true;
  $("rt-result").textContent = "";
  $("rt-status").textContent = "Ending it and starting it again… this takes up to half a minute";
  try {
    const body = { agent: a.pane_id, name: a.name || "" };
    if (rt.force) body.force_schedule = true;
    const d = await api(`/api/hosts/${encodeURIComponent(a.host)}/restart`, { method: "POST", body: JSON.stringify(body), timeout: 60000 });
    rt.busy = false; rt.done = true;
    $("rt").classList.remove("busy");
    $("rt-status").textContent = "";
    const parts = ["Restarted in the same pane, on the same conversation."];
    if (d && d.args_from === "session") parts.push("Its start flags could not be recovered, so it came back with the conversation alone: a model or setting it was started with may need setting again.");
    if (d && d.warning) parts.push(d.warning);
    $("rt-result").textContent = parts.join(" ");
    $("rt-result").className = "ln-note rt-ok" + (d && d.args_from === "session" ? " rt-warn" : "");
    $("rt-go").textContent = "Done";
    $("rt-go").disabled = false;
    $("rt-go").focus();
  } catch (e) {
    rt.busy = false;
    $("rt").classList.remove("busy");
    $("rt-status").textContent = "";
    $("rt-result").textContent = restartRefusalText(e);
    $("rt-result").className = "ln-note rt-err";
    // A loop or wakeup is the user's call: offer to restart anyway, which ends it.
    if (e.code === "schedule_pending" || e.code === "schedule_uncertain") {
      rt.force = true;
      $("rt-go").textContent = "Restart anyway";
    }
    $("rt-go").disabled = false;
  }
}

/* ---------- fresh start: clear the coordinator's context in place ---------- */
//
// The hub sends /clear into the coordinator's pane and a SessionStart hook
// loads a digest (see docs/coordinator-reset.md). The sheet shows how large
// the context is and whether the hook is there, then asks the hub. The hub
// refuses while the coordinator is working or blocked, or while it holds a
// message for it, and says why.

const fs = { open: false, id: "", busy: false };

function fmtTokens(n) { return n >= 1000 ? Math.round(n / 1000) + "k" : String(n); }

async function openFresh() {
  const id = state.selected;
  toggleDetailMenu(false);
  if (!id || fs.open) return;
  const a = agentById(id);
  Object.assign(fs, { open: true, id, busy: false });
  history.pushState({ fresh: true }, "", location.href);
  $("fs-name").textContent = a ? (a.name || a.pane_id || id) : id;
  $("fs-ctx").textContent = "Reading its context size…";
  $("fs-status").textContent = "";
  $("fs-go").disabled = false;
  $("fs").classList.remove("busy");
  $("fs").hidden = false;
  document.body.classList.add("sheet-open");
  $("fs-go").focus();
  try {
    const d = await api("/api/coordinator?refresh=1");
    if (!fs.open || fs.id !== id) return;
    const c = (d.coordinators || []).find((x) => x.id === id);
    const parts = [];
    if (c && c.context) {
      parts.push("Context: " + fmtTokens(c.context.tokens) + " tokens.");
      if (!c.context.hook_active) {
        parts.push("This session was not started with the reset hook, so the hub will refuse: run comebye coordinator install-hook, then start the coordinator again.");
        $("fs-go").disabled = true;
      }
    } else if (c && c.error) parts.push("Could not read its context: " + c.error);
    if (d.threshold > 0) parts.push("The hub clears it by itself, when it is idle, once its context passes " + fmtTokens(d.threshold) + " tokens.");
    else parts.push("The automatic fresh start is off.");
    if (d.last) parts.push("Last fresh start: " + new Date(d.last.at).toLocaleString() + " (" + d.last.trigger + ").");
    $("fs-ctx").textContent = parts.join(" ");
  } catch (e) {
    if (fs.open) $("fs-ctx").textContent = "Could not read its context: " + e.message;
  }
}

function hideFresh() {
  fs.open = false;
  $("fs").hidden = true;
  document.body.classList.remove("sheet-open");
  maybeReload();
}

function closeFresh() {
  if (fs.busy) return;
  if (history.state && history.state.fresh) history.back();
  else hideFresh();
}

function syncFresh() {
  if (fs.open && !(history.state && history.state.fresh)) hideFresh();
}

async function submitFresh() {
  if (fs.busy) return;
  const id = fs.id;
  fs.busy = true;
  $("fs-go").disabled = true;
  $("fs").classList.add("busy");
  $("fs-status").textContent = "Clearing the context…";
  try {
    const d = await api("/api/coordinator/reset", { method: "POST", body: JSON.stringify({ agent_id: id }) });
    fs.busy = false;
    $("fs").classList.remove("busy");
    closeFresh();
    if (d && d.digest_landed === false) toast("Cleared, but the digest was not seen in the new session: look at the pane", true);
    else toast("Fresh start done" + (d && d.tokens ? " (was " + fmtTokens(d.tokens) + " tokens)" : ""));
  } catch (e) {
    fs.busy = false;
    $("fs").classList.remove("busy");
    $("fs-go").disabled = false;
    $("fs-status").textContent = e.message;
  }
}

// The row menu: one popover, outside the list so a re-render keeps it.
function openRowMenu(btn) {
  const id = btn.dataset.menu;
  const menu = $("row-menu");
  if (!menu.hidden && menu.dataset.id === id) { closeRowMenu(); return; }
  menu.dataset.id = id;
  $("row-transcript").dataset.hash = rcWorkHash(id);
  $("row-park").hidden = !canPark(agentById(id));
  $("row-restart").hidden = !canRestart(agentById(id));
  $("row-mark").textContent = ledger.marked.has(id) ? "Keep (unmark this session)" : "Mark ready to remove…";
  menu.hidden = false;
  popOpened("row");
  const r = btn.getBoundingClientRect();
  const w = menu.offsetWidth;
  menu.style.left = Math.max(8, Math.min(innerWidth - w - 8, r.right - w)) + "px";
  const below = r.bottom + 4;
  menu.style.top = (below + menu.offsetHeight > innerHeight ? Math.max(8, r.top - menu.offsetHeight - 4) : below) + "px";
  $("row-mark").focus();
}

function closeRowMenu() { const m = $("row-menu"); if (m.hidden) return; m.hidden = true; popClosed("row"); }

function rowMenuTranscript() {
  const hash = $("row-transcript").dataset.hash;
  closeRowMenu();
  if (hash) location.hash = hash;
}

function rowMenuMark() {
  const id = $("row-menu").dataset.id;
  closeRowMenu();
  if (!id) return;
  if (ledger.marked.has(id)) unmarkAgent(id);
  else openMark(id);
}

/* ---------- the header's fleet menu ("⋯" at the top right of the list) ---------- */
//
// Fleet-wide actions, always one tap away: the sweep, the removals review,
// Status (on the phone),
// the notifications panel and a refresh. It reuses the agent view's menu
// styles; the items that need the ledger wait for it ("(loading)") or, on a
// hub that keeps none, give way to a note.

function renderFleetMenu() {
  const lon = ledger.on === true;
  const off = ledger.on === false;
  const loading = !lon && !off;
  const sfx = loading ? " (loading)" : "";
  const note = $("f-note");
  note.hidden = !off;
  note.textContent = off ? "Removals and Status are not available on this hub" : "";
  for (const id of ["f-status", "f-pages", "f-usage", "f-peers", "f-settings"]) { $(id).hidden = off; $(id).disabled = !lon; }
  $("f-peers").hidden = off || !multiHost();
  $("f-notify-val").textContent = ({ on: "On", off: "Off" })[pushState()] || "";
  applyTheme();
}

/* ---------- popovers: one set of rules for every ⋯ menu ---------- */
//
// The fleet menu, the agent menu, a row's menu, the theme picker and the
// notifications are popovers, and on a phone (<= 600px) bottom sheets. Each
// opens and closes through its own function; these rules are shared:
//   - one is open at a time (opening one closes the rest);
//   - Escape closes it and puts the focus back on the button that opened it;
//   - a click outside it (on a sheet, its backdrop), or its ×, closes it;
//   - ↑ ↓ Home End move between its items;
//   - a sheet also closes on a swipe down from its handle or title.

const POPS = {
  fleet: { id: "f-menu", close: () => toggleFleetMenu(false), trigger: () => $("btn-fleet") },
  detail: { id: "d-menu", close: () => toggleDetailMenu(false), trigger: () => $("d-more") },
  row: { id: "row-menu", close: () => closeRowMenu(), trigger: () => [...document.querySelectorAll(".row-more")].find((b) => b.dataset.menu === $("row-menu").dataset.id) },
  // The palette and the shortcut sheet (keys.js) are popovers too: one manager closes the others, answers
  // Esc (the palette's esc goes back a step first) and puts the focus back. noSheet: no phone backdrop.
  palette: { id: "palette", noSheet: true, close: () => window.CMDK && CMDK.close(false), trigger: () => window.CMDK && CMDK.from(), esc: () => !!(window.CMDK && CMDK.back()) },
  cheats: { id: "cheats", noSheet: true, close: () => window.CMDK && CMDK.closeCheats(false), trigger: () => window.CMDK && CMDK.cheatFrom() },
  group: { id: "gb-pop", close: () => toggleGroupMenu(false), trigger: () => $("gb-btn") },
  hosts: { id: "hp-pop", close: () => toggleHostPicker(false), trigger: () => $("hp-btn") },
  theme: { id: "theme-panel", close: () => toggleThemePanel(false), trigger: () => sxRow("theme") || $("btn-fleet") },
  pgsmenu: { id: "pgs-menu", close: () => pgsPop("pgsmenu", false), trigger: () => $("pgs-menub") },
  pgsinfo: { id: "pgs-infopop", close: () => pgsPop("pgsinfo", false), trigger: () => $("pgs-infob") },
  screen: { id: "scr-menu", close: () => toggleScreenMenu(false), trigger: () => scrMenu.from },
  // Below 1100px the bell is not in the header (#142 slice 2c): the panel opens from ⋮'s Notifications, and the focus goes back to ⋮.
  notify: { id: "notify-panel", close: () => toggleNotifyPanel(false), trigger: () => $("btn-notify").getClientRects().length ? $("btn-notify") : $("btn-fleet") },
};
const sheetMQ = window.matchMedia("(max-width: 600px)");
const isSheet = () => sheetMQ.matches;
let clickNow = null; // the click being dispatched: a popover it opens must not be closed by that same click
let popOpenedBy = null;
document.addEventListener("click", (ev) => { clickNow = ev; }, true);

const openPopName = () => Object.keys(POPS).find((n) => !$(POPS[n].id).hidden) || "";
// popItems are the things the arrow keys move between (visible, enabled; the × is not one).
const popItems = (el) => [...el.querySelectorAll("button:not(.pop-x), select")].filter((b) => !b.disabled && !b.hidden && b.getClientRects().length);
function syncSheet() {
  // A drag set animation:none on its sheet so the slide-in would not fight it; a hidden sheet gets it back for its next opening.
  for (const p of Object.values(POPS)) if ($(p.id).hidden) $(p.id).style.animation = "";
  $("sheet-bk").hidden = !(isSheet() && Object.values(POPS).some((p) => !p.noSheet && !$(p.id).hidden)); }
function popOpened(name) {
  popOpenedBy = clickNow;
  for (const n of Object.keys(POPS)) if (n !== name) POPS[n].close();
  syncSheet();
}
function popClosed(name) {
  if (name === "theme") { CT.apply(); themeHint(""); } // a preview ends with the picker
  syncSheet();
}
function closePop(name, focus) {
  const t = POPS[name].trigger();
  POPS[name].close();
  if (focus && t && t.isConnected) t.focus();
}
// placePop puts a popover under its button (right edges aligned); a sheet needs no place.
function placePop(name, anchor) {
  const el = $(POPS[name].id);
  el.style.left = el.style.top = el.style.maxHeight = "";
  if (isSheet() || !anchor) return;
  const r = anchor.getBoundingClientRect(), w = el.offsetWidth;
  let top = r.bottom + 4, room = innerHeight - top - 8;
  // A button low on the screen (a row at the foot of Settings): open upward when that has more room.
  if (room < Math.min(el.scrollHeight, 280) && r.top - 12 > room) { room = Math.min(el.scrollHeight, r.top - 12); top = r.top - 4 - room; }
  el.style.left = Math.max(8, Math.min(innerWidth - w - 8, r.right - w)) + "px";
  el.style.top = top + "px";
  el.style.maxHeight = Math.max(160, room) + "px";
}

function initPopovers() {
  document.addEventListener("keydown", (ev) => {
    const name = openPopName();
    if (!name) return;
    const el = $(POPS[name].id);
    // A popover with steps (the palette) answers Esc itself first: it goes back one step.
    if (ev.key === "Escape") { ev.preventDefault(); ev.stopPropagation(); if (POPS[name].esc && POPS[name].esc()) return; closePop(name, true); return; }
    if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(ev.key) || !el.contains(document.activeElement)) return;
    if (document.activeElement.tagName === "SELECT") return;
    const items = popItems(el);
    if (!items.length) return;
    ev.preventDefault();
    const i = items.indexOf(document.activeElement);
    const next = ev.key === "Home" ? 0 : ev.key === "End" ? items.length - 1
      : ev.key === "ArrowDown" ? (i + 1) % items.length : (i < 0 ? items.length - 1 : (i - 1 + items.length) % items.length);
    items[next].focus();
  }, true);
  document.addEventListener("click", (ev) => {
    const name = openPopName();
    if (!name || ev === popOpenedBy) return;
    const t = ev.target;
    if (!t.isConnected) return; // the click re-rendered its own target
    if ($(POPS[name].id).contains(t)) return;
    const trig = POPS[name].trigger();
    if (trig && trig.contains(t)) return;
    if (name === "row" && t.closest(".row-more")) return;
    POPS[name].close();
  });
  for (const p of Object.values(POPS)) {
    $(p.id).addEventListener("click", (ev) => {
      if (!ev.target.closest(".pop-x")) return;
      ev.stopPropagation();
      closePop(Object.keys(POPS).find((n) => POPS[n] === p), true);
    });
  }
  sheetMQ.addEventListener?.("change", syncSheet);

  // Swipe down on a sheet's handle or title: it follows the finger, then
  // closes on distance or speed, or springs back.
  let g = null;
  // reset leaves animation alone: clearing it on a sheet that is still open replays the slide-in (syncSheet restores it once the sheet is hidden).
  const reset = (pop) => { pop.style.transform = ""; pop.style.transition = ""; };
  document.addEventListener("pointerdown", (ev) => {
    if (!isSheet() || ev.button > 0) return;
    const h = ev.target.closest(".pop .grab, .pop .pop-head");
    if (!h || ev.target.closest("button, select")) return;
    const pop = h.closest(".pop");
    g = { pop, y0: ev.clientY, t0: ev.timeStamp, dy: 0, id: ev.pointerId };
    h.setPointerCapture?.(ev.pointerId);
    pop.style.transition = "none";
    pop.style.animation = "none";
  });
  document.addEventListener("pointermove", (ev) => {
    if (!g || ev.pointerId !== g.id) return;
    g.dy = Math.max(0, ev.clientY - g.y0);
    g.pop.style.transform = "translateY(" + g.dy + "px)";
  });
  const end = (ev) => {
    if (!g || ev.pointerId !== g.id) return;
    const { pop, dy, t0 } = g;
    g = null;
    const fast = dy > 24 && dy / Math.max(1, ev.timeStamp - t0) > 0.5;
    const ms = reducedMotion() ? 0 : 180;
    pop.style.transition = ms ? "transform 0.18s ease-out" : "none";
    if (dy > 70 || fast) {
      pop.style.transform = "translateY(105%)";
      const name = Object.keys(POPS).find((n) => $(POPS[n].id) === pop);
      setTimeout(() => { if (name) closePop(name, true); reset(pop); }, ms);
    } else {
      pop.style.transform = "";
      setTimeout(() => reset(pop), ms);
    }
  };
  document.addEventListener("pointerup", end);
  document.addEventListener("pointercancel", end);
}

function toggleFleetMenu(show, focus) {
  const menu = $("f-menu");
  const open = show ?? menu.hidden;
  if (open === !menu.hidden) return;
  menu.hidden = !open;
  if (open) {
    renderFleetMenu();
    if (ledger.on !== true && ledger.on !== false) loadLedger();
    popOpened("fleet");
    if (focus !== false) (popItems(menu)[0] || menu).focus?.();
  } else {
    popClosed("fleet");
  }
  $("btn-fleet").setAttribute("aria-expanded", String(open));
}

function fleetAction(fn) {
  return () => { toggleFleetMenu(false); fn(); };
}

// fleetRefresh: the list's ⋮ › Refresh, as a pull on the list does (and the ledger, for the board and Status beside it).
function fleetRefresh() {
  ledger.loadedAt = 0;
  ptrRun({ srcs: () => [...(ledger.on !== false ? [ledgerSrc] : []), ...PTR_VIEWS[0].srcs()] }, false);
}

/* ---------- routing: #/agent/[<host>/]<pane> deep links (notification taps) ---------- */

// parseRoute reads #/agent/<pane> (the server's own host, as in older
// links) or #/agent/<host>/<pane>; each part is URI-encoded.
function parseRoute() {
  const m = location.hash.match(/^#\/agent\/(?:([^/]+)\/)?([^/]+)$/);
  if (!m) return null;
  try {
    return { host: m[1] ? decodeURIComponent(m[1]) : null, pane: decodeURIComponent(m[2]) };
  } catch { return null; }
}

// #/todo/<id> opens one To do item; the bare #/todo on a phone scrolls the To do card into view (on a desktop it is the page).
// The route is held in todos.deep until the list has loaded (todoDeepResolve, from loadTodos and from route).
function parseTodoRoute() {
  const m = location.hash.match(/^#\/todo(?:\/([^/?]*))?$/);
  if (!m) return null;
  if (m[1] === undefined) return isDesktop() ? null : { id: "" };
  try { return { id: decodeURIComponent(m[1]) }; } catch { return { id: m[1] }; }
}
// Takes the hash back to the plain page once the item the link opened is closed, so a reload does not reopen it.
function todoDeepClean() {
  todos.deepId = null; todos.deepHash = null; todos.pin = null;
  if (location.hash.startsWith("#/todo/")) history.replaceState(history.state, "", isDesktop() ? PAGE_HASH.todo : location.pathname + location.search);
}
function todoDeepNotice(id, text) {
  todos.deep = null; todos.deepHash = null;
  todos.notice = { id, text };
  history.replaceState(history.state, "", isDesktop() ? PAGE_HASH.todo : location.pathname + location.search);
  renderTodos(true);
  const el = isDesktop() ? $("pt-body") : $("todo");
  if (el && !isDesktop()) el.scrollIntoView?.({ block: "start" });
}
function todoDeepResolve() {
  const d = todos.deep;
  if (!d) return;
  if (todos.on === false && ledger.on === false) { if (d.id) todoDeepNotice(d.id, "To do is not available on this hub."); else todos.deep = null; return; }
  if (todos.on !== true) return; // the list has not arrived: keep the route
  if (!d.id) { // the bare #/todo on a phone
    todos.deep = null;
    $("todo")?.scrollIntoView?.({ block: "start" });
    return;
  }
  const bad = () => todoDeepNotice(d.id, `No to-do ${d.id.length > 24 ? d.id.slice(0, 24) + "…" : d.id} here. It may have been cleared, or it is on another hub.`);
  if (!TODO_ID_RE.test(d.id)) { bad(); return; }
  const t = todos.items.find((x) => x.id === d.id);
  if (!t) {
    if (d.fetching) return;
    d.fetching = true;
    api("/api/todos/" + d.id).then((j) => {
      if (todos.deep !== d) return;
      if (j && j.todo && j.todo.id === d.id) { todos.pin = j.todo; todos.items.push(j.todo); d.fetching = false; todoDeepResolve(); } else bad();
    }, (e) => { if (todos.deep !== d) return; if (e && (e.status === 404 || e.status === 400)) bad(); else d.fetching = false; /* a failed fetch retries on the next poll */ });
    return;
  }
  todos.deep = null;
  todos.notice = null;
  todos.deepId = t.id; todos.deepHash = location.hash;
  if (t.state !== "open") todos.ansOpen = true;
  todos.openId = t.id; todos.lastId = t.id; todos.follow = true;
  if (!isDesktop()) { lsSet(TODO_FOLDED_KEY, "0"); closeStatusScreen(); }
  renderTodos(true);
  if (!rsActive()) {
    const el = todoListEl(), row = el && todoRowIn(el, t.id);
    if (row) row.scrollIntoView?.({ block: isDesktop() ? "nearest" : "start" });
  }
}

function routedAgent(r) {
  return state.agents.find((a) => a.pane_id === r.pane &&
    (r.host && r.host !== state.localHost ? a.host === r.host : isLocal(a)));
}

// route syncs the view to the URL hash. An agent that is not in the list
// yet (cold start from a notification) is opened once the list arrives.
// syncScreens follows the hash for every screen (.screen: Search, Pages, Peers, Usage, Ready to remove). The one place that
// knows the set: route(), openDetail and openPage call it, so an agent or a page replacing a screen in the pane (and the other
// way round) never leaves one showing. has-screen is what #detail-empty waits for; the nav's active row follows.
function syncScreens() {
  syncRecall();
  syncPages();
  syncPeers();
  syncUsage();
  syncSettings();
  syncReview();
  syncArchived();
  syncPlanScreen();
  document.body.classList.toggle("has-screen", !!(rc.route || pgs.route || prs.route || us.route || sx.route || review.open || arch.route || plf.route));
  renderNav();
  ptrSync();
}

/* ---------- View Transitions between screens (#135 slice 5) ---------- */
//
// A screen change (list -> agent, Back, Pages, Settings, Search ...) runs inside document.startViewTransition where the
// browser has it: a 200 ms slide on a phone (forward from the right, back to the right), a 120 ms cross-fade on the
// desktop, where the list stays put beside the pane. No API or reduced motion: the update runs at once, as before.
// Input is never held up: ::view-transition takes no pointer events (index.html), so a tap goes to the live page under
// it, and any pointerdown or key during a transition skips to its end, running a pending update first, so what the tap
// or key acts on is the new screen. The phone's Status screen has its own slide and is left out.
const vt = { cur: null, pend: null, kind: "", inUpdate: false, hash: null, gestureAt: -1e9, in: null, scroll: new Map() };
const VT_GESTURE_MS = 400;
const vtSupported = () => typeof document.startViewTransition === "function";
// vtKey is the screen a hash names: its path without a query, so typing a search does not count as a screen change.
const vtKey = (h) => (h || "").split("?")[0].replace(/^#\/?$/, "");
// vtDepth orders screens so a step to a shallower one slides back: the list, then a screen, then an item on it.
function vtDepth(k) {
  if (!k || k === LIST_HASH) return 0;
  const n = k.replace(/^#\/?/, "").split("/").filter(Boolean);
  if (n[0] === "agent") return 1;
  return Math.min(n.length, 2);
}
// vtRun runs update inside a view transition going dir ("fwd", "back"), or at once when there is none to run.
// The update runs a frame later, after the browser has restored the scroll position for a history step
// (on a page that did not yet show the list): so the window's scroll is kept per screen here, and put back on the way back.
function vtRun(dir, update, kind = "", from = vt.hash) {
  if (vt.inUpdate) { update(); return; }
  vtFlush();
  if (!vtSupported() || reducedMotion() || document.visibilityState !== "visible") { update(); return; }
  const root = document.documentElement;
  if (from != null) vt.scroll.set(from, scrollY);
  let done = false;
  const run = () => {
    if (done) return;
    done = true;
    if (vt.pend === run) { vt.pend = null; vt.kind = ""; }
    vt.inUpdate = true;
    try {
      update();
      const y = dir === "back" ? vt.scroll.get(vtKey(location.hash)) : undefined;
      if (y !== undefined && scrollY !== y) scrollTo(scrollX, y);
    } catch (e) { setTimeout(() => { throw e; }); } // still a page error, not a rejected promise
    finally { vt.inUpdate = false; }
  };
  vt.pend = run; vt.kind = kind;
  root.dataset.vt = isDesktop() ? "fade" : dir;
  let t;
  try { t = document.startViewTransition(run); } catch { run(); delete root.dataset.vt; return; }
  vt.cur = t;
  const end = () => { if (vt.cur === t) { vt.cur = null; delete root.dataset.vt; retSoon(); } }; // the return mark waited for it
  t.finished.then(end, end);
  t.ready.catch(() => {}); t.updateCallbackDone.catch(() => {});
}
// vtFlush ends the transition in hand: its update runs now if it has not, and the animation skips to its end.
function vtFlush() {
  if (vt.pend) vt.pend();
  if (vt.cur) { try { vt.cur.skipTransition(); } catch {} }
}
addEventListener("keydown", () => { if (vt.pend || vt.cur) vtFlush(); }, true);
// A screen change animates only when the user asked for it in the app: a click, tap or key whose handlers changed the
// URL or stepped back in history (a row, the app's Back, a link, a screen's close). The browser's or the system's Back
// (iOS draws its own swipe), a script setting the hash, and a click that changed nothing change the screen at once.
// vt.in is the click or key being handled; vtGestureEnd, after its handlers (or from the route it caused, whichever
// comes first), arms vt.gestureAt when it navigated, and the next screen change takes it.
function vtGestureStart(ev) { vt.in = { href: location.href, back: false, ev }; setTimeout(vtGestureEnd); } // the timer: a handler that stopped the event
function vtGestureEnd() {
  const g = vt.in;
  if (!g) return;
  vt.in = null;
  if (!g.taken && (g.back || location.href !== g.href)) vt.gestureAt = performance.now();
}
function vtTakeGesture() {
  // Inside the click's own handlers (its eventPhase is not NONE while it is dispatched; a hash set there fires popstate at
  // once): this change is the one it asked for.
  if (vt.in && vt.in.ev && vt.in.ev.eventPhase !== 0) { vt.in.taken = true; return true; }
  // A click that is over but not yet ended (its handler stopped it; the timer has not run): what changed the URL since
  // cannot be told apart from its own change, so it is no gesture.
  vt.in = null;
  const ok = performance.now() - vt.gestureAt < VT_GESTURE_MS;
  vt.gestureAt = -1e9;
  return ok;
}
for (const ev of ["click", "keydown"]) { addEventListener(ev, vtGestureStart, true); addEventListener(ev, vtGestureEnd); }
for (const m of ["back", "go"]) {
  const o = history[m];
  history[m] = function (...a) { if (vt.in) vt.in.back = true; return o.apply(this, a); };
}
// vt.hash is the screen on show: the app's own pushState and replaceState keep it, so a popstate or hashchange compares
// the screen it brings with the one it leaves.
for (const m of ["pushState", "replaceState"]) {
  const o = history[m];
  history[m] = function (...a) { const r = o.apply(this, a); vt.hash = vtKey(location.hash); return r; };
}
// vtRoute is route() for Back, Forward and a hash link. popstate and hashchange both come for one step: the second
// finds the first's update still pending and leaves it, since route() reads the URL when it runs.
function vtRoute() {
  if (vt.pend && vt.kind === "route") return;
  const to = vtKey(location.hash), from = vt.hash == null ? to : vt.hash;
  vt.hash = to;
  const status = !isDesktop() && (from === STATUS_HASH || to === STATUS_HASH); // it slides itself
  // A step that keeps the screen (a menu or sheet closing through history) leaves the gesture for the change it made.
  if (from === to || status || !vtTakeGesture()) { vtFlush(); route(); return; }
  vtRun(vtDepth(to) < vtDepth(from) ? "back" : "fwd", route, "route", from);
}
// vtLeave is a screen's own Back or close that replaces the URL instead of stepping back in history (Pages, Search,
// Settings ...): it slides back when the user asked for it.
// The URL changes at once, as before; only the redraw waits for the transition, and route() reads the URL when it runs,
// so a later step (a hash set meanwhile) is never undone by this one.
function vtLeave(url) {
  const asked = vtTakeGesture(), from = vt.hash;
  vtFlush();
  history.replaceState(null, "", url);
  if (asked) vtRun("back", route, "route", from); else route();
}
// vtOpenAgent is a tap or Enter on an agent row.
function vtOpenAgent(id) {
  const a = agentById(id), hash = a && agentHash(a);
  if (!hash || location.hash === hash || !vtSupported() || reducedMotion()) { vtRun("fwd", () => openDetail(id)); return; }
  // The history entry now, as openDetail would make it; the redraw follows in the transition. A step taken meanwhile
  // (Back) finds the entry in place.
  vtFlush();
  const from = vt.hash;
  history.pushState(null, "", hash);
  state.pushedRoute = true;
  // Left again before the redraw (Back while it was pending): the route that came with it has the say.
  vtRun("fwd", () => { if (location.hash !== hash) return; if (state.selected !== id) openDetail(id); syncScreens(); }, "", from);
}

/* ---------- #/debug/sharp: an on-device test of iOS's top-edge blur (linked from nowhere) ----------
   The installed iOS app's top bars are soft and Chrome cannot show it. This page covers the app with rows of the same
   bold label and a 2px black stem, every 12px from the top of the page to 156px, in six columns that differ by one
   property each: in flow, position: fixed, position: sticky, will-change: transform, under a backdrop-filter ancestor,
   and a 0.5px offset. One screenshot shows whether softness follows the height on the screen (every column alike,
   fading with y) or a property (one column soft). Under the grid: the numbers that say whether the page runs under the
   status bar. ?bar=1 adds a full-width solid fixed bar at the top, the box WebKit takes its top edge colour from. */
const DBG_SHARP = "#/debug/sharp";
function syncDebugSharp() {
  const on = location.hash.split("?")[0] === DBG_SHARP;
  let el = $("dbg-sharp");
  document.body.classList.toggle("dbg-sharp", on);
  if (!on) { el?.remove(); return; }
  const bar = /[?&]bar=1\b/.test(location.hash);
  const ys = []; for (let y = 0; y <= 156; y += 12) ys.push(y);
  const rows = (dy = 0) => ys.map((y) => `<span class="dbs-row" style="top:${y + dy}px"><i></i>Hg ${y}</span>`).join("");
  const cols = ["flow", "fixed", "sticky", "will-chg", "backdrop", "+0.5px"];
  if (!el) { el = document.createElement("div"); el.id = "dbg-sharp"; document.body.append(el); }
  // The fixed column's rows hang from a fixed box placed over its own (empty) flex slot.
  el.innerHTML = `${bar ? '<div class="dbs-bar"></div>' : ""}
    <div class="dbs-grid">${cols.map((n, i) => i === 1 ? `<div class="dbs-col dbs-c1"><div class="dbs-fixed">${rows()}</div></div>`
      : `<div class="dbs-col dbs-c${i}">${rows(i === 5 ? 0.5 : 0)}</div>`).join("")}</div>
    <div class="dbs-info">
      <div class="dbs-names">${cols.map((n) => `<span>${n}</span>`).join("")}</div>
      <pre id="dbs-nums"></pre>
      <p><a href="${bar ? DBG_SHARP : DBG_SHARP + "?bar=1"}">${bar ? "without" : "with"} a solid fixed bar at the top</a> · <a href="#/list">back to the list</a></p>
      <span class="dbs-probe"></span>
    </div>`;
  requestAnimationFrame(() => {
    const p = el.querySelector(".dbs-probe"), cs = p && getComputedStyle(p), vv = window.visualViewport;
    const meta = document.querySelector('meta[name="apple-mobile-web-app-status-bar-style"]');
    const st = matchMedia("(display-mode: standalone)").matches;
    const r0 = el.querySelector(".dbs-c0 .dbs-row")?.getBoundingClientRect();
    $("dbs-nums").textContent = [
      `standalone ${st} · navigator.standalone ${navigator.standalone}`,
      `status-bar-style meta ${meta ? meta.content : "none"}`,
      `safe-area top ${cs?.paddingTop} bottom ${cs?.paddingBottom}`,
      `inner ${innerWidth}×${innerHeight} · screen ${screen.width}×${screen.height} · dpr ${devicePixelRatio}`,
      `outer ${outerWidth}×${outerHeight} · client ${document.documentElement.clientWidth}×${document.documentElement.clientHeight}`,
      `visualViewport ${vv ? `${Math.round(vv.width)}×${Math.round(vv.height)} top ${vv.offsetTop}` : "none"} · scrollY ${scrollY}`,
      `first row at ${r0 ? r0.top : "?"} · bar ${bar}`,
      navigator.userAgent,
    ].join("\n");
  });
}

function route() {
  syncDebugSharp();
  syncScreens();
  syncStatusScreen();
  syncSubview();
  syncLaunch();
  syncMark();
  syncRestart();
  syncParkSheet();
  syncRunLog();
  syncParkAll();
  syncSplit();
  syncFresh();
  syncSwitch();
  syncChatPick();
  if (planRouteResolve()) return;
  const r = parseRoute();
  if (!r) {
    state.pendingRoute = null;
    if (applyListHash()) renderList(); else syncListHash();
    if (state.selected) closeDetail();
    if (isDesktop()) setView(viewFromHash()); // the hash names the page
    // A todo link is taken up once per hash: Back out of the split view lands on the same hash and must not reopen the item.
    const td = parseTodoRoute();
    if (!td) todos.deepHash = null;
    else if (location.hash !== todos.deepHash) { todos.deep = td; todos.deepId = null; todos.deepHash = null; todoDeepResolve(); }
    return;
  }
  const a = routedAgent(r);
  if (a && state.selected === agentId(a)) return;
  if (a) { state.pendingRoute = null; openDetail(agentId(a)); }
  else { state.pendingRoute = r; if (!agentsSrc.at) renderList(); } // the list says which agent it is opening
}

// applyPendingRoute runs after each authoritative agent list.
function applyPendingRoute() {
  if (plf.mode === "wait" && parsePlanRoute() !== null) { planRouteResolve(); return; }
  const r = state.pendingRoute;
  if (!r) { openToSomething(); return; }
  const a = routedAgent(r);
  if (a) { state.pendingRoute = null; openDetail(agentId(a)); return; }
  const h = r.host && hostStatus(r.host);
  if (h && h.status === "connecting") return; // the hub has not reached that peer yet; wait
  if (h && h.status === "down") {
    // A stopped worker: its sessions are not listed, but opening one is only a read (the Start banner).
    if (wakeOf(h)) { state.pendingRoute = null; openStoppedSession(r.host, r.pane); return; }
    if (!ph.data && !r.looked) { r.looked = true; loadProvHosts(false).then(() => applyPendingRoute()); return; }
  }
  state.pendingRoute = null;
  toast(h && h.status === "down" ? `${r.host} is unreachable${h.class ? `: ${h.class}` : ""}` : "that agent is gone", true);
  history.replaceState(null, "", location.pathname + location.search);
}

/* ---------- pages (desktop): Status, To do, Search fill the main pane ---------- */
//
// One selection fills one pane: an agent (state.selected) or a page
// (state.view), never both. The pages are only a desktop thing; below
// 1100px the hash routes do nothing new and the phone flow is unchanged.

const PAGE_HASH = { status: "#/status", todo: "#/todo" };
const viewFromHash = () => (isDesktop() ? Object.keys(PAGE_HASH).find((k) => PAGE_HASH[k] === (location.hash.startsWith("#/todo/") ? PAGE_HASH.todo : location.hash)) || null : null);

// setView shows a page (or none) without touching the history.
function setView(v) {
  state.view = isDesktop() ? v : null;
  for (const k of ["status", "todo"]) document.body.classList.toggle("view-" + k, state.view === k);
  document.body.classList.toggle("has-page", !!state.view);
  syncStatusScreen();
  renderNav();
  renderStatus();
  if (state.view === "todo") renderTodos(); else rsLeave();
}

// openPage replaces the agent in the main pane with a page. Leaving the
// agent goes through closeDetail, which stops the polling and clears
// presence: otherwise the server keeps holding notifications for an agent
// that is no longer on screen.
function openPage(v) {
  if (!isDesktop()) return;
  if (state.selected != null) closeDetail();
  const hash = PAGE_HASH[v] || "";
  if (location.hash !== hash && (hash || location.hash)) history.pushState(null, "", hash || location.pathname + location.search);
  syncScreens();
  setView(v);
  // Focus left on the row or button that was in use (an agent row, say) stays there when the page
  // replaces the agent, so a key such as j lands outside the page and the page's own keys
  // (onTodoKey) ignore it. The keyboard route (g t) never clicks into the page: park focus on the body.
  const ae = document.activeElement;
  if (ae && ae !== document.body && ae.closest && ae.closest("#agents, #nav, #detail")) ae.blur();
}

// On a cold start the desktop opens to something: an agent that is waiting
// on you if there is one, otherwise the Status page. A deep link or a
// page's own hash wins, and it happens once.
function openToSomething() {
  if (state.opened || !isDesktop() || state.pendingRoute) return;
  state.opened = true;
  if (state.selected || state.view || (location.hash && !onListHash())) return;
  const w = document.querySelector("#agents .agent.blocked[data-id]");
  if (w) { openDetail(w.dataset.id); return; }
  if (ledger.on !== false) {
    history.replaceState(null, "", PAGE_HASH.status);
    setView("status");
  }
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
  return `<li><div class="bd-line"><b class="bd-n">${esc(it.title)}</b>${mark}${lane}${standingChipHtml(it.standing)}${paused}${usage}${when}${open}</div>${it.detail ? `<div class="bd-d">${esc(it.detail)}</div>` : ""}${note}${rep}</li>`;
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
    loose.archived ? `<a class="bd-arch" href="${ARCHIVED_HASH}">${esc(loose.archived)} archived</a>` : ""].filter(Boolean).join(" · ");
  const counts = rest.map((l) => `${l.count} ${BOARD_LANE_LABEL[l.key] || l.name}`).join(" · ");
  let fresh = 0;
  for (const l of lanes) for (const it of l.items || []) if (boardMark(it.id, l.key)) fresh++;
  const seen = fresh ? `<button type="button" class="bd-seen" data-bd-seen>${fresh} new or moved · Mark seen</button>` : "";
  return `<section class="bd" aria-label="Board">` +
    (needs.count ? boardLaneHtml("needs_you", "Needs you", needs.count, needs.items, board.open.has("needs_you"), false) : `<p class="bd-clear">Nothing needs you.</p>`) +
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

/* ---------- Passkey gates (issue #3, slice 5) ---------- */
//
// With -passkey-gate, the hub answers some of the user's own actions (adding or removing a peer, removing
// sessions) 428 approval_required: it opened an approval bound to the action's exact text, which the hub
// wrote. api() calls gateApprove, which shows that text and asks for the passkey; when the passkey has
// answered, api() sends the same call again with the approval. Cancel ends the call with an error and
// nothing is done (the approval runs out by itself).

const gate = { cur: null }; // { body, resolve, reject, busy, err }

// gateWhat says in words what a gate text does ("remove A,B discard=A@tip working").
function gateWhat(text) {
  const f = String(text || "").split(" "), act = f[0];
  const one = (n, w) => `${n} ${w}${n === 1 ? "" : "s"}`;
  if (act === "peer-add") return `Add the peer ${f[1]}${f.slice(3).some((x) => x.startsWith("tag=")) ? " with a tag" : ""}`;
  if (act === "peer-remove") return `Remove the peer ${f[1]}`;
  if (act === "push") return `Push ${f[3] || "a branch"}`;
  if (act === "remove") {
    const ids = (f[1] || "").split(",").filter(Boolean);
    const dis = f.find((x) => x.startsWith("discard="));
    const n = dis ? dis.slice(8).split(",").length : 0;
    let w = `Remove ${one(ids.length, "session")}`;
    if (n) w += `, discarding the work of ${n}`;
    if (f.includes("working")) w += ", closing any that are working";
    return w;
  }
  return "Approve this action";
}

function gateRender() {
  const el = $("gate"), g = gate.cur;
  if (!el) return;
  if (!g) { el.hidden = true; el.innerHTML = ""; return; }
  const a = g.body.approval, until = new Date(a.expires_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" });
  el.innerHTML = `<div class="pal gt-box" role="document">
    <h2 id="gt-title">${esc(gateWhat(g.body.text))}</h2>
    <p class="sx-note">This needs your passkey. It approves exactly this, once, until ${esc(until)}:</p>
    <code class="gt-text" id="gt-text">${esc(g.body.text)}</code>
    ${g.err ? `<p class="sx-msg err" role="alert">${esc(g.err)}</p>` : `<p class="sx-note" role="status">${g.busy ? "Waiting for your passkey…" : "Nothing is done until you approve."}</p>`}
    <div class="gt-acts"><button type="button" class="btn primary" id="gt-go"${g.busy ? " disabled" : ""}>${g.busy ? "Waiting for your passkey…" : "Approve with passkey"}</button><button type="button" class="btn" id="gt-no">Cancel</button></div>
  </div>`;
  el.hidden = false;
  $("gt-go").addEventListener("click", gateGo);
  $("gt-no").addEventListener("click", () => gateEnd(new Error("Not approved: nothing was done.")));
  if (!g.busy) $("gt-go").focus({ preventScroll: true });
}

function gateEnd(err) {
  const g = gate.cur;
  if (!g) return;
  gate.cur = null;
  gateRender();
  if (err) g.reject(err); else g.resolve();
}

async function gateGo() {
  const g = gate.cur;
  if (!g || g.busy) return;
  if (!sxSupported()) { g.err = "This browser cannot use a passkey here: it needs a secure (https) address."; gateRender(); return; }
  g.busy = true; g.err = ""; gateRender();
  try {
    if (!sx.csrf) await sxLoad();
    const res = await sxAssert(g.body.approval.id);
    if (!res.approval || res.approval.state !== "approved") throw new Error("The passkey did not approve.");
    if (gate.cur === g) gateEnd(null);
  } catch (e) {
    if (gate.cur !== g) return;
    g.busy = false; g.err = e.message || "Not approved."; gateRender();
  }
}

// gateApprove resolves once the user approved body's approval with the passkey; rejects when they cancel.
function gateApprove(body) {
  if (gate.cur) gateEnd(new Error("Not approved: another action asked for the passkey."));
  return new Promise((resolve, reject) => {
    gate.cur = { body, resolve, reject, busy: false, err: "" };
    gateRender();
  });
}

/* ---------- the page rows above the agent list (desktop) ---------- */
//
// One table; a row is a page (openPage) or an action (a dialog).

const NAV_ICON = {
  status: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 6h16M4 12h10M4 18h13"/><circle cx="19" cy="12" r="1.5"/></svg>',
  todo: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="m8 12 3 3 5-6"/></svg>',
  search: '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="7"/><path d="m20 20-4-4"/></svg>',
  pages: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M7 3h7l5 5v13H7z"/><path d="M14 3v5h5M10 13h6M10 17h6"/></svg>',
  usage: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M5 20V10M12 20V4M19 20v-7"/></svg>',
  // A gear: eight teeth on a ring, the hub a circle (the old rays read as brightness).
  settings: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M10.31 5.21L10.47 2.83 13.53 2.83 13.69 5.21A7 7 0 0 1 15.61 6L17.4 4.43 19.57 6.6 18 8.39A7 7 0 0 1 18.79 10.31L21.17 10.47 21.17 13.53 18.79 13.69A7 7 0 0 1 18 15.61L19.57 17.4 17.4 19.57 15.61 18A7 7 0 0 1 13.69 18.79L13.53 21.17 10.47 21.17 10.31 18.79A7 7 0 0 1 8.39 18L6.6 19.57 4.43 17.4 6 15.61A7 7 0 0 1 5.21 13.69L2.83 13.53 2.83 10.47 5.21 10.31A7 7 0 0 1 6 8.39L4.43 6.6 6.6 4.43 8.39 6A7 7 0 0 1 10.31 5.21z"/><circle cx="12" cy="12" r="3"/></svg>',
  peers: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="6" rx="1.5"/><rect x="3" y="14" width="18" height="6" rx="1.5"/><path d="M7 7h.01M7 17h.01"/></svg>',
  removals: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/></svg>',
  archived: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="5" rx="1"/><path d="M5 9v10h14V9M10 13h4"/></svg>',
};
const NAV_ROWS = [
  { key: "status", label: "Status", show: () => ledger.on === true },
  { key: "todo", label: "To do", show: () => todos.on === true, count: () => todos.open },
  { key: "search", label: "Search", show: () => true, open: () => openRecall(), on: () => !!rc.route },
  { key: "pages", label: "Pages", show: () => ledger.on === true, open: () => { location.hash = "#/pages"; }, on: () => !!pgs.route }, // a screen of its own, like Transcripts
  { key: "usage", label: "Usage", show: () => ledger.on === true, open: () => { location.hash = "#/usage"; }, on: () => !!us.route }, // tokens spent, by kind, model, project and handoff
  { key: "peers", label: "Peers", show: () => ledger.on === true && multiHost(), open: () => { location.hash = "#/peers"; }, on: () => !!prs.route, odot: () => relNeedsYou() }, // the hosts and what each starts by default
  { key: "settings", label: "Settings", show: () => ledger.on === true, open: () => { location.hash = "#/settings"; }, on: () => sx.route }, // the passkeys
  // Hidden at zero, except while you are on it.
  { key: "removals", label: "Ready to remove", show: () => ledger.on === true && (ledger.marked.size > 0 || review.open), count: () => ledger.marked.size, open: () => openReview(), on: () => review.open },
  // Finished work put away: no badge (nothing there waits on you).
  { key: "archived", label: "Archived", show: () => ledger.on === true && (archCount() > 0 || arch.route), open: () => { location.hash = ARCHIVED_HASH; }, on: () => arch.route },
];

function renderNav() {
  const el = $("nav");
  if (!el) return;
  const rows = NAV_ROWS.filter((r) => r.show());
  const html = rows.map((r) => {
    const n = r.count ? r.count() : 0;
    const on = r.on ? r.on() : state.view === r.key;
    const tip = n ? `${r.label}, ${n} open` : r.label;
    return `<button type="button" class="nv${on ? " on" : ""}" data-page="${r.key}" data-tip="${escAttr(r.label)}" aria-label="${escAttr(tip)}"${on ? ' aria-current="page"' : ""}>${NAV_ICON[r.key]}${
      n ? `<span class="badge" aria-hidden="true">${n}</span>` : r.odot && r.odot() ? `<span class="bdot bdot-o" role="img" aria-label="a release needs you: ${escAttr((rls.data && rls.data.needs_text) || "")}"></span>` : r.dot && r.dot() ? '<span class="bdot" aria-label="new"></span>' : ""}</button>`;
  }).join("");
  if (el.dataset.sig !== html) { el.dataset.sig = html; patchHTML(el, html); }
}

function onNavClick(ev) {
  const b = ev.target.closest("button[data-page]");
  const r = b && NAV_ROWS.find((x) => x.key === b.dataset.page);
  if (!r) return;
  if (r.open) r.open(); else openPage(r.key);
}

function openDetail(id) {
  const a = agentById(id);
  if (!a) return;
  setView(null);
  resetTerminalView();
  const hash = agentHash(a);
  if (location.hash !== hash) {
    // A history entry, so the phone's back gesture returns to the list.
    history.pushState(null, "", hash);
    state.pushedRoute = true;
    syncScreens(); // a screen that follows the hash gives way
  }
  state.selected = id;
  state.chat = null;
  clearTimeout(chatRetryTimer);
  state.ask = null;
  state.lastStatus = a.agent_status || null;
  $("list").style.display = "none";
  $("detail").style.display = "flex";
  document.body.classList.add("has-detail");
  markSelectedRow();
  renderDetail();
  loadChat().then(refreshStatusLine);
  startPolling();
  reportPresence();
  if (window.SP) window.SP.onAgent(id);
}

function closeDetail() {
  state.stoppedOpen = false;
  toggleKeypad(false);
  toggleDetailMenu(false);
  closeActivityPanel();
  hideSubview();
  clearInterval(activity.timer);
  activity.timer = null;
  activity.seenAt = 0;
  const header = document.querySelector("#detail header");
  if (header) header.classList.remove("busy");
  state.selected = null;
  state.chat = null;
  clearTimeout(chatRetryTimer);
  state.ask = null;
  state.pushedRoute = false;
  if (window.SP) window.SP.onAgent(null);
  resetTerminalView();
  if (parseRoute()) history.replaceState(null, "", location.pathname + location.search);
  stopPolling();
  updateAnswerCard();
  $("detail").style.display = "none";
  $("list").style.display = "block";
  document.body.classList.remove("has-detail");
  markSelectedRow();
  reportPresence();
  maybeReload(); // a deploy noticed while on the detail view
}

// A chat helper's conversation starts with a strip: what it is about, a toggle for its Page in the side panel
// beside the chat (sidepanel.js; on a phone, the sheet over it), and the user's "Let it edit" switch (issue #164,
// slice 3): the hub keeps the grant on the chat's record and checks it on every edit. When the chat's edit is the
// Page's newest version, a line under it says so and offers Restore of the version before. The toggle never leaves the chat.
function renderChatStrip(a) {
  const el = $("d-chatstrip");
  if (!el) return;
  if (!el.dataset.bound) {
    el.dataset.bound = "1";
    el.addEventListener("click", (ev) => { if (ev.target.closest(".cs-open") && window.SP) window.SP.pageToggle(); });
  }
  const c = a && a.chat && PAGE_ID_RE.test(a.chat.page || "") ? a.chat : null;
  if (!c) { el.hidden = true; el.innerHTML = ""; return; }
  if (!el.dataset.wired) { el.dataset.wired = "1"; el.addEventListener("click", chatStripClick); }
  el.dataset.agent = a.id;
  const title = c.title || "this Page", on = !!c.edit, ed = c.edited && c.edited.n ? c.edited : null;
  const sw = `<button type="button" class="cs-edit" role="switch" aria-checked="${on}" title="${on ? "This chat may publish new versions of the Page. Tap to stop it." : "Let this chat publish new versions of the Page when you ask it to. Every version is kept, and Restore undoes one."}"><span class="cs-knob" aria-hidden="true"></span>Let it edit</button>`;
  const edLine = ed ? `<div class="cs-ed" role="status">Page is now v${ed.n}, by ${esc(ed.by || "this chat")}${ed.prev ? ` <span class="cs-sep" aria-hidden="true">·</span> <button type="button" class="cs-restore" data-n="${ed.prev}">Restore v${ed.prev}</button>` : ""}</div>` : "";
  const html = `<span class="cs-ico" aria-hidden="true"></span><span class="cs-t">Chat about <b>${esc(title)}</b></span>${c.writable ? '<span class="chip cp-rwchip" title="Started with the read-only check overridden: this helper can change files and run commands.">not read-only</span>' : ""}<span class="cs-sep" aria-hidden="true">·</span><button type="button" class="cs-open" aria-controls="sp" aria-expanded="${!!(window.SP && window.SP.pageShown())}">${window.SP && window.SP.pageShown() ? "Hide page" : "Show page"}</button>${sw}${edLine}`;
  if (el.innerHTML !== html) el.innerHTML = html;
  el.hidden = false;
}

// The plan chip (#151 slice 4, #142): on a phone, a purple glass chip in the row that hangs under the chat's left capsule
// (after the blocked reason, the note and the offline strip) of a planner or shepherd: the plan's title, its phase and
// a count (the set's decisions while deciding, the slices once building). A tap opens the bottom sheet on the Plan tab.
// On a desktop the Plan tab sits beside the chat, so there is no chip.
function planStripCount(p) {
  const ph = planPhase(p);
  if (ph === "drafting") { const pg = p.page && pgs.items.find((x) => x.id === p.page); return pg ? "Page v" + pg.version : p.page ? "Page" : "no Page yet"; }
  if (ph === "deciding") { const t = planSetItem(p); return t && t.set ? `${setDone(t)}/${t.set.decisions.length} decided` : "set to decide"; }
  return `${p.done || 0} of ${p.size || (p.members || []).length} slices`;
}
function renderPlanStrip() {
  const el = $("d-planstrip");
  if (!el) return;
  const x = !isDesktop() && state.selected ? plansOfAgent(state.selected)[0] : null;
  if (!x) { if (!el.hidden) { el.hidden = true; el.innerHTML = ""; el._html = ""; } return; }
  const p = x.plan, ph = planPhase(p), cnt = planStripCount(p);
  const html = `<button type="button" class="pls-open" data-plan="${escAttr(p.id)}" aria-label="${escAttr(`Plan: ${p.title || p.id}, ${ph}, ${cnt}. Open the Plan tab`)}"><span class="pls-ico" aria-hidden="true"></span><span class="pls-k" aria-hidden="true">Plan</span><span class="pls-t" aria-hidden="true">${esc(p.title || p.id)}</span><span class="pls-m" aria-hidden="true">${esc(ph)} · ${esc(cnt)}</span><span class="pls-go" aria-hidden="true">›</span></button>`;
  if (el._html !== html) { el._html = html; el.innerHTML = html; }
  el.hidden = false;
}

async function chatStripClick(ev) {
  const el = $("d-chatstrip"), a = agentById(el.dataset.agent), c = a && a.chat;
  if (!c) return;
  const sw = ev.target.closest(".cs-edit"), rb = ev.target.closest(".cs-restore");
  if (sw) {
    const want = !c.edit;
    sw.disabled = true;
    try {
      await api("/api/pages/" + encodeURIComponent(c.page) + "/grant", { method: "POST", body: JSON.stringify({ edit: want }) });
      c.edit = want;
      toast(want ? "This chat may now edit the Page when you ask it to" : "This chat can no longer edit the Page");
    } catch (e) { toast(e.message, true); }
    sw.disabled = false;
    renderChatStrip(a);
    return;
  }
  if (rb) {
    const n = Number(rb.dataset.n);
    rb.disabled = true;
    try {
      const r = await pageRestore(c.page, n);
      c.edited = null;
      toast(`Restored v${n} as v${r.page.version}`);
    } catch (e) { toast(e.message, true); rb.disabled = false; return; }
    renderChatStrip(a);
    refreshAgents().catch(() => {});
  }
}

// pageRestore publishes a copy of version n of a page as its newest version (the user's alone; nothing is deleted).
async function pageRestore(id, n) {
  const r = await api("/api/pages/" + encodeURIComponent(id) + "/restore", { method: "POST", body: JSON.stringify({ n }) });
  pagesLoad().catch(() => {});
  return r;
}

// pgsVerMaker: how a version was made, as the version menu and the (i) popover say it ("" for a plain publish).
function pgsVerMaker(v) {
  if (!v) return "";
  if (v.via === "chat") return `by ${(v.by || "a chat").replace(/ \(.*\)$/, "")} for you`;
  if (v.via === "restore") return v.from ? `restored v${v.from}` : "restored";
  return "";
}

function renderDetailNote() {
  const el = $("d-note"), a = agentById(state.selected);
  if (!el) return;
  el.innerHTML = a ? noteHtml(a) : "";
  el.hidden = !el.innerHTML;
}

// A session on a worker that is stopped: not listed (a host that is down lists nothing), but
// opening it is a read, not a start: the header, a note, the Start banner and the composer.
function stoppedSession(id) {
  const h = hostOf(id), st = h && hostStatus(h);
  return !!id && !agentById(id) && !!st && !st.local && peerStatusOf(st) !== "ok" && (!!wakeOf(st) || (!ph.data && ph.asking)); // (until the provisioners are heard from, assume it)
}

function openStoppedSession(host, pane) {
  setView(null);
  resetTerminalView();
  const hash = "#/agent/" + encodeURIComponent(host) + "/" + encodeURIComponent(pane);
  if (location.hash !== hash) {
    history.pushState(null, "", hash);
    state.pushedRoute = true;
    syncScreens();
  }
  state.selected = host + "/" + pane;
  state.stoppedOpen = true;
  state.chat = null;
  clearTimeout(chatRetryTimer);
  state.ask = null;
  state.lastStatus = null;
  $("list").style.display = "none";
  $("detail").style.display = "flex";
  document.body.classList.add("has-detail");
  markSelectedRow();
  renderDetail();
  loadChat();
}

function renderStoppedDetail() {
  const id = state.selected, host = hostOf(id);
  state.stoppedOpen = true;
  stopPolling(); // nothing to poll while the host is off; openDetail starts it again when the session is listed
  $("d-title").textContent = state.selName || id.slice(host.length + 1);
  $("d-subtitle").textContent = `${host} · stopped`;
  // Not a live status: the host is off, so the chip says so, not what the agent last did.
  const ds = $("d-status");
  ds.textContent = "stopped";
  ds.title = "The host is off: this session is not running";
  ds.className = "status stopped";
  renderDotRing();
  $("d-usage").innerHTML = ""; $("d-usage").hidden = true;
  renderWakeBanner();
  loadChat();
}

function renderDetail() {
  renderWakeBanner();
  const a = agentById(state.selected);
  if (!a) {
    if (stoppedSession(state.selected)) { renderStoppedDetail(); return; }
    const h = hostStatus(hostOf(state.selected));
    if (h && !h.local && h.status !== "ok") toast(`${h.name} is unreachable${h.class ? `: ${h.class}` : ""}`, true);
    closeDetail();
    return;
  }
  $("d-title").textContent = a.name || a.terminal_title_stripped || a.display_agent || a.agent || a.pane_id;
  let sub;
  if (a.worktree && a.worktree.repo) {
    sub = a.worktree.repo +
      (a.worktree.branch ? " ⑂ " + a.worktree.branch : "") +
      " — " + a.worktree.checkout;
  } else {
    sub = (a.cwd || a.pane_id) + (a.agent ? " · " + a.agent : "");
  }
  if (multiListed() && a.host) sub = a.host + " · " + sub;
  $("d-subtitle").textContent = sub;
  const ue = ledgerEntry(a), uc = $("d-usage");
  uc.innerHTML = ue ? usageChipHtml(ue.id, true) : "";
  uc.hidden = !uc.innerHTML;
  const st = $("d-status");
  st.textContent = bgRunning(a) ? "running" + (bgSinceMs(a) ? " · " + fmtAgo(bgSinceMs(a)) : "") : a.agent_status;
  st.className = "status " + agentStatusCls(a);
  st.title = bgRunning(a) ? bgTitle(a) : "";
  renderCtxChip(); // and the dot and ring
  const why = $("d-why"), wt = whyBlocked(a) || (quietMs(a) ? quietText(a) : "") || noteOf(a) || (bgRunning(a) ? bgWhy(a) : "");
  why.classList.toggle("quiet", !whyBlocked(a) && !quietMs(a));
  why.classList.toggle("stuck", !whyBlocked(a) && !!quietMs(a));
  why.textContent = wt;
  why.title = quietMs(a) && !whyBlocked(a) ? quietTitle(a) : bgRunning(a) && !whyBlocked(a) && !noteOf(a) ? bgTitle(a) : wt;
  why.hidden = !wt;
  renderDetailNote();
  renderChatStrip(a);
  renderPlanStrip();
  updateAnswerCard();
  updateSendButton();
  renderActivity();
  renderDetailMenu();
  if (sw.open) renderSwitch(); // the agent may have gone idle (or busy) meanwhile
  refreshQueued();
}

/* ---------- context usage chip ---------- */
//
// The transcript response carries how full the agent's context window is
// (the input plus cache tokens of its latest reply, and the model's window
// when it is known). The chip rides on the chat's own poll, so it costs no
// request of its own. Nothing known, nothing shown.

const CTX_WARN = 0.8, CTX_DANGER = 0.95;

function fmtCtxTokens(n) {
  if (n >= 1e6) return (n / 1e6).toFixed(2).replace(/\.?0+$/, "") + "M";
  return n >= 1000 ? Math.round(n / 1000) + "k" : String(n);
}

function ctxLevel(c) {
  if (!c || !c.window) return "";
  const f = c.tokens / c.window;
  return f >= CTX_DANGER ? "red" : f >= CTX_WARN ? "yellow" : "muted";
}

// A short, readable model name for the header chip. Claude ids become
// "Opus 5.5"; anything else keeps its last path segment minus a trailing
// date or build stamp ("gateway/rits/deepseek-ai/DeepSeek-V4.1-Flash-1017"
// is "DeepSeek-V4.1-Flash"). The full provider/model stays in the tooltip.
function shortModel(id) {
  const raw = String(id || "").trim();
  if (!raw) return "";
  const last = raw.split("/").filter(Boolean).pop() || raw;
  const cap = (w) => w.charAt(0).toUpperCase() + w.slice(1);
  let m = /^claude-(opus|sonnet|haiku|fable)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?(?:\[[^\]]*\])?$/i.exec(last);
  if (m) return cap(m[1].toLowerCase()) + " " + m[2] + (m[3] ? "." + m[3] : "");
  m = /^claude-(\d+)(?:-(\d{1,2}))?-(opus|sonnet|haiku)(?:-\d{8})?$/i.exec(last);
  if (m) return cap(m[3].toLowerCase()) + " " + m[1] + (m[2] ? "." + m[2] : "");
  const t = last.replace(/-(?:\d{8}|\d{4})$/, "");
  return t || last;
}

// What the transcript reports it is using, else the model the agent was
// launched with (the ledger entry of a handed-off worker).
function agentModel() {
  const c = state.chat && state.chat.ctx;
  if (c && c.model) return { model: c.model, provider: c.provider || "" };
  const a = state.selected && agentById(state.selected);
  const e = a && ledgerEntry(a);
  if (e && e.model) return { model: e.model, provider: "" };
  return null;
}

function modelFull(m) { return (m.provider && !m.model.startsWith(m.provider + "/") ? m.provider + "/" : "") + m.model; }

function ctxDetail(c) {
  const m = agentModel();
  const parts = [];
  if (c && c.tokens > 0) parts.push(c.window
    ? `Context: ${c.tokens.toLocaleString()} of ${c.window.toLocaleString()} tokens (${Math.round((c.tokens / c.window) * 100)}%)`
    : `Context: ${c.tokens.toLocaleString()} tokens (the model's window is not known)`);
  if (m) parts.push("Model: " + modelFull(m));
  const comp = c && c.compacted ? Date.parse(c.compacted) : NaN;
  if (!isNaN(comp)) parts.push(`compacted ${fmtAgo(comp)} ago (${new Date(comp).toLocaleString()})`);
  return parts.join(" · ");
}

function renderCtxChip() {
  const el = $("d-ctx"), me = $("d-modelchip");
  const c = state.chat && state.chat.ctx;
  const m = agentModel();
  const detail = ctxDetail(c);
  if (m) {
    me.textContent = shortModel(m.model);
    me.title = detail;
    me.setAttribute("aria-label", detail);
    me.hidden = false;
  } else { me.hidden = true; me.textContent = ""; }
  renderDotRing();
  syncMenuExtras();
  if (!c || !(c.tokens > 0)) { el.hidden = true; el.textContent = ""; el.dataset.level = ""; return; }
  const lvl = ctxLevel(c);
  el.className = "chip d-ctx " + (lvl || "muted");
  el.dataset.level = lvl;
  const tok = fmtCtxTokens(c.tokens);
  el.innerHTML = c.window
    ? `ctx ${Math.round((c.tokens / c.window) * 100)}%<span class="ctx-tok"> · ${tok}</span>`
    : `ctx ${tok}`;
  el.title = detail;
  el.setAttribute("aria-label", detail);
  el.hidden = false;
}

// ctxPct is the share of the window in use, 0-100, or null when the tokens or the window are not known.
function ctxPct(c) {
  return c && c.tokens > 0 && c.window ? Math.max(0, Math.min(100, Math.round((c.tokens / c.window) * 100))) : null;
}

// renderDotRing draws the slim header's status (below 1100px): the list's dot for the status, the word in its
// aria-label, and the context used as a ring around it, toned like the chip (muted, warning from 80%, danger from 95%).
function renderDotRing() {
  const wrap = $("d-dot"), dot = $("d-dot-in"), st = $("d-status");
  const word = st.textContent.trim();
  dot.className = "dot " + (st.className.split(/\s+/).find((k) => k && k !== "status") || "idle"); // renderDetail's status class
  const c = state.chat && state.chat.ctx, pct = ctxPct(c), lvl = ctxLevel(c);
  wrap.classList.toggle("has-ctx", pct !== null);
  wrap.classList.remove("ctx-yellow", "ctx-red");
  if (lvl === "yellow" || lvl === "red") wrap.classList.add("ctx-" + lvl);
  wrap.dataset.ctx = pct === null ? "" : String(pct);
  $("d-ring-fill").setAttribute("stroke-dasharray", `${pct || 0} 100`);
  const label = "Status: " + (word || "unknown") + (pct !== null ? `; context ${pct}% used` : "");
  wrap.setAttribute("aria-label", label);
  wrap.title = st.title ? st.title + (pct !== null ? ` · context ${pct}% used` : "") : label;
}

// syncMenuExtras fills the menu items that stand in for the header controls below 1100px: the model on a line at
// the top, the terminal switch (as the header button would label it), Refresh, and the context used.
function syncMenuExtras() {
  const m = agentModel(), ml = $("d-mx-model");
  ml.hidden = !m;
  ml.textContent = m ? shortModel(m.model) : "";
  ml.title = m ? "Model: " + modelFull(m) : "";
  ml.setAttribute("aria-label", m ? "Model: " + shortModel(m.model) + ". Show the details" : "Model");
  const b = $("btn-terminal"), t = $("d-mx-term");
  t.hidden = b.hidden;
  t.textContent = b.getAttribute("aria-label") || "Show raw terminal";
  const c = state.chat && state.chat.ctx, pct = ctxPct(c), x = $("d-mx-ctx");
  x.hidden = !(c && c.tokens > 0);
  x.textContent = pct !== null ? `Context ${pct}% used` : c && c.tokens > 0 ? `Context ${fmtCtxTokens(c.tokens)} tokens used` : "";
  x.dataset.level = ctxLevel(c);
}

for (const id of ["d-ctx", "d-modelchip"]) {
  $(id).addEventListener("click", () => {
    const d = ctxDetail(state.chat && state.chat.ctx);
    if (d) toast(d);
  });
}

/* ---------- queued prompts ---------- */
//
// Prompts an agent (or `comebye prompt --queue`) parked on the hub for this
// agent: they are sent once it is idle with no question open. Shown above
// the composer with a way to withdraw each one.

const queued = { id: null, at: 0, items: [], busy: false, gone: new Set() };

function renderQueued() {
  const el = $("queued");
  const items = queued.id === state.selected ? queued.items : [];
  el.hidden = items.length === 0;
  if (!items.length) { el.textContent = ""; return; }
  // The head of the queue is "held" when the agent is free but someone has
  // text in its input box: it goes out once that box has been empty for a
  // few seconds, and the prompts behind it wait for it. A prompt held for
  // scope (scope_held: its sender is not a coordinator of this agent)
  // waits for the user to release it (its to-do), however long that takes;
  // each such row says so, and the head says why the queue waits.
  const typing = items.some((q) => q.held), scope = items.some((q) => q.scope_held);
  const why = scope ? "held: outside its scope, waiting for your release" : typing ? "held: someone is typing in this agent's input box; sent once it is empty" : "sent when the agent is free";
  el.innerHTML = `<div class="q-head">${items.length} queued — ${why}</div>` +
    items.map((q) => `<div class="q-item${typing || q.scope_held ? " q-held" : ""}"${q.scope_held ? ` title="${escAttr("Held: " + q.scope_held)}"` : ""}><span class="q-text" title="${escAttr(q.text)}">${esc(q.from)}: ${esc(q.text)}</span>` +
      `<button type="button" class="btn q-cancel" data-qid="${escAttr(q.id)}">Cancel</button></div>`).join("");
}

async function refreshQueued(force = false) {
  const id = state.selected;
  if (!id || queued.busy) return;
  if (!force && queued.id === id && Date.now() - queued.at < 4000) return;
  queued.busy = true;
  try {
    const r = await api(`/api/queue?agent=${encodeURIComponent(id)}`);
    if (id === state.selected) { queued.id = id; queued.items = (r.queue || []).filter((q) => !queued.gone.has(q.id)); }
  } catch {
    if (id === state.selected) { queued.id = id; queued.items = []; } // no hub or no queue: nothing to show
  } finally {
    queued.busy = false;
    queued.at = Date.now();
    renderQueued();
  }
}

document.addEventListener("click", async (ev) => {
  const b = ev.target.closest && ev.target.closest("#queued .q-cancel");
  if (!b) return;
  const qid = b.dataset.qid;
  if (queued.gone.has(qid)) return;
  // The prompt leaves the list now; a refresh that still has it (it was
  // fetched before the DELETE) must not bring it back.
  queued.gone.add(qid);
  queued.items = queued.items.filter((q) => q.id !== qid);
  renderQueued();
  try {
    await api(`/api/queue/${encodeURIComponent(qid)}`, { method: "DELETE" });
    setTimeout(() => queued.gone.delete(qid), SETTLE_MS);
  } catch (e) {
    queued.gone.delete(qid);
    toast("could not cancel: " + e.message, true);
  }
  refreshQueued(true);
});

/* ---------- chat view (Pi session transcript) ---------- */

async function loadChat(reset = true) {
  if (!state.selected) return;
  const pane = state.selected;
  if (stoppedSession(pane)) { // nothing to read: the host is off
    state.chat = { rendered: new Set(), skip: 0, more: false, terminal: false, pending: state.chat && state.chat.pending || [], from: "", running: [], ctx: null };
    $("chat").innerHTML = `<div class="wk-gone"><p><strong>${esc(hostOf(pane))} is stopped.</strong> This session's messages show again once it is up.</p></div>`;
    return;
  }
  if (reset) {
    state.chat = { rendered: new Set(), skip: 0, more: false, terminal: false, pending: [], from: "", running: [], ctx: null };
    $("chat").innerHTML = "";
    renderCtxChip();
  }
  const chat = state.chat;
  try {
    // Polls ask only for what can have changed (?from=, see renderTranscript),
    // and the browser revalidates by ETag, so an unchanged transcript costs
    // a bodiless 304. The newest window is always skip=0: "Load earlier"
    // pages are fetched separately.
    const from = !reset && chat.from ? `&from=${encodeURIComponent(chat.from)}` : "";
    const a0 = agentById(pane);
    const doneAtStart = a0 && a0.agent_status === "done" ? a0.status_since || "" : null; // the final message cannot be older than this read
    const t = await api(`${pathFor(pane)}/transcript?limit=100${from}`);
    if (state.selected !== pane || !state.chat) return;
    renderTranscript(t, reset);
    syncTermButton();
    if (doneAtStart !== null) markSeen(pane, doneAtStart);
  } catch (e) {
    if (e.status === 404) {
      // No Pi session (or it is gone): fall back to raw pane output.
      chat.terminal = true;
      chat.auto = true; // the automatic fallback: the transcript is retried until it exists
      chat.ctx = null;
      renderCtxChip();
      showTerminal();
      refreshOutput();
      scheduleChatRetry();
    } else {
      toast("transcript failed: " + e.message, true);
    }
  }
}

// One button flips between the views: "Show raw terminal" over a chat, "Show
// chat" over a raw view chosen by hand. Hidden in the automatic fallback
// (there is no transcript to go back to).
const TERM_ICON = {
  term: '<svg viewBox="0 0 24 24" aria-hidden="true"><rect x="3" y="4" width="18" height="16" rx="2.5"/><path d="m7 9 3 3-3 3M13 15h4"/></svg>',
  chat: '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H11l-5 4v-4h-.5A1.5 1.5 0 0 1 4 14.5z"/></svg>',
};
function syncTermButton() {
  const b = $("btn-terminal"), chat = state.chat;
  if (!chat || chat.auto) { b.hidden = true; syncMenuExtras(); return; }
  const label = chat.terminal ? "Show chat" : "Show raw terminal";
  b.setAttribute("aria-label", label);
  b.title = label;
  const k = chat.terminal ? "chat" : "term";
  if (b.dataset.icon !== k) { b.innerHTML = TERM_ICON[k]; b.dataset.icon = k; }
  b.hidden = false;
  syncMenuExtras();
}

// markSeen tells the hub the user has the finished agent's latest message on
// screen, so it shows idle instead of done (herdr's "done" clears only when
// its own TUI focuses the pane). Only from the visible tab, and only for a
// read that began after the agent was done; once per done spell.
const seenSent = new Map();
function markSeen(id, stamp) {
  if (document.hidden || state.selected !== id) return;
  const a = agentById(id);
  if (!a || a.agent_status !== "done" || (a.status_since || "") !== stamp) return;
  if (seenSent.get(id) === stamp) return;
  seenSent.set(id, stamp);
  fetch(`${agentPath(a)}/seen`, { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" })
    .catch(() => { if (seenSent.get(id) === stamp) seenSent.delete(id); });
}

function showTerminal() {
  $("chat").style.display = "none";
  // "Show chat" only where a transcript exists: a raw view chosen by hand over a loaded chat.
  syncTermButton();
  $("output").style.display = "block";
  $("btn-copy-screen").hidden = false;
}

// While a view sits in the automatic terminal fallback (no session yet, or an
// agent just restarted), ask for the transcript again: every 3 s for the first
// minute, then every 20 s, and at once when the agent's status changes. The
// first 200 switches to the chat without a reselect. A terminal the user chose
// by hand is never switched back.
let chatRetryTimer = null;
function scheduleChatRetry() {
  clearTimeout(chatRetryTimer);
  chatRetryTimer = null;
  const chat = state.chat;
  if (!state.selected || !chat || !chat.terminal || !chat.auto) return;
  if (!chat.retryFrom) chat.retryFrom = Date.now();
  const delay = Date.now() - chat.retryFrom < 60000 ? 3000 : 20000;
  chatRetryTimer = setTimeout(() => retryTranscript(), delay);
}

async function retryTranscript() {
  clearTimeout(chatRetryTimer);
  chatRetryTimer = null;
  const pane = state.selected;
  const chat = state.chat;
  if (!pane || !chat || !chat.terminal || !chat.auto) return;
  if (document.hidden) return scheduleChatRetry();
  try {
    const t = await api(`${pathFor(pane)}/transcript?limit=100`);
    if (state.selected !== pane || state.chat !== chat || !chat.terminal || !chat.auto) return;
    // A session exists now: back to the chat view, without the key strip the raw screen may have shown.
    chat.terminal = false;
    chat.auto = false;
    setAutoKeys(false);
    if (outputAbort) outputAbort.abort();
    outputAbort = null;
    outputBusy = false;
    $("output").style.display = "none";
    $("output").textContent = "";
    $("btn-copy-screen").hidden = true;
    copySrc.delete("term-screen");
    $("chat").style.display = "";
    $("chat").innerHTML = "";
    chat.rendered = new Set();
    chat.from = "";
    chat.skip = 0;
    renderTranscript(t, true);
    syncTermButton();
    refreshStatusLine();
  } catch (e) {
    if (state.selected === pane && state.chat === chat) scheduleChatRetry();
  }
}

function renderTranscript(t, reset) {
  const chatEl = $("chat");
  const chat = state.chat;
  const atBottom = chatEl.scrollHeight - chatEl.scrollTop - chatEl.clientHeight < 80;
  const spot = reset ? null : readingSpot(chatEl); // the poll's own changes (a fold, a new marker) must not move it

  if (reset) chatEl.innerHTML = "";
  // More describes the newest window; once earlier pages are loaded it is
  // loadEarlier's to track. A partial response carries no new information.
  if (!t.partial && chat.skip === 0) chat.more = t.more;
  state.ask = t.ask || null;
  updateAnswerCard();
  updateSendButton(); // an open question turns Stop back into Send

  // "Load earlier" affordance sits at the top of the transcript.
  let earlier = chatEl.querySelector(".load-earlier");
  if (chat.more && !earlier) {
    earlier = document.createElement("button");
    earlier.className = "load-earlier";
    earlier.textContent = "Load earlier";
    earlier.addEventListener("click", loadEarlier);
    chatEl.prepend(earlier);
  }
  if (!chat.more && earlier) earlier.remove();

  let appended = false;
  for (const m of t.messages) {
    if (chat.rendered.has(m.id)) {
      // A tool call may have gained its result since it was rendered.
      if (m.kind === "tool") patchToolCard(m);
      continue;
    }
    chat.rendered.add(m.id);
    appendMessage(chatEl, m, chat);
    appended = true;
    if (m.kind === "user") settlePending(m.text);
  }
  renderPending();

  if (t.messages.length) {
    chat.last = t.messages[t.messages.length - 1];
    // The next poll starts at the oldest message that can still change (a
    // tool call waiting for its result, a subagent still running), else at
    // the newest one.
    chat.from = (t.messages.find(stillChanging) || chat.last).id;
  }
  // Running subagents are counted over the whole session, so even a
  // partial response carries the current list.
  chat.running = t.running_subagents || [];
  chat.thinking = t.thinking || null;
  chat.ctx = t.context || null;
  renderCtxChip();
  renderActivity();
  ensureSubagentTicker();

  chatEl.appendChild(jumpAnchor()); // keep the jump button last
  if (appended && (atBottom || reset)) chatEl.scrollTop = chatEl.scrollHeight;
  else if (spot) restoreReading(chatEl, spot);
  updateJump();
}

let jumpEl = null;
function jumpAnchor() {
  if (!jumpEl) {
    jumpEl = document.createElement("div");
    jumpEl.className = "jump-anchor hidden";
    jumpEl.innerHTML = '<button class="jump-btn" type="button" aria-label="Jump to latest">&#8595; Latest</button>';
    jumpEl.firstChild.addEventListener("click", () => {
      const c = $("chat");
      c.scrollTo({ top: c.scrollHeight, behavior: "smooth" });
    });
    $("chat").addEventListener("scroll", updateJump, { passive: true });
  }
  return jumpEl;
}
function updateJump() {
  if (!jumpEl) return;
  const c = $("chat");
  jumpEl.classList.toggle("hidden", c.scrollHeight - c.scrollTop - c.clientHeight <= 120);
}

/* ---------- activity (the agent is working) ---------- */
//
// While the agent works: a row at the bottom of the chat with a pulsing
// dot, how long it has been working and what it is doing now (the tool it
// is running, else thinking), and a moving bar under the header that stays
// visible when the chat is scrolled up. Blocked agents get the answer
// card instead.

const activity = { timer: null, seenAt: 0, pane: null, open: false, panelTimer: null, panelTicks: 0, panelSig: "", subSteps: new Map(), status: null, statusPane: null };

function isWorking(a) { return !!a && a.agent_status === "working" && !state.ask; }

// activityStep describes what the agent is doing: the tool it is running
// (from the newest message), else what its own status line says
// ("Compacting conversation", the current todo), else thinking. The status
// line's placeholder verbs ("Shimmying…") count as thinking.
function activityStep() {
  const m = state.chat && state.chat.last;
  if (m && m.kind === "tool" && toolRunning(m)) {
    return { verb: "Running", what: m.tool || "a tool", detail: m.args || "" };
  }
  const st = agentStatusLine();
  if (st && !st.generic) return { verb: st.text, what: "", detail: "" };
  return { verb: "Thinking", what: "", detail: "" };
}

function agentStatusLine() {
  return activity.statusPane === state.selected ? activity.status : null;
}

// refreshStatusLine fetches the selected agent's status line (GET
// /activity) while it works. The poll calls it alongside the transcript.
async function refreshStatusLine() {
  const pane = state.selected;
  if (!isWorking(agentById(pane)) || !state.chat || state.chat.terminal) return;
  let st = null;
  try {
    st = (await api(`${pathFor(pane)}/activity`)).activity || null;
  } catch { /* an older host without /activity: keep the transcript's view */ }
  if (state.selected !== pane) return;
  activity.status = st;
  activity.statusPane = pane;
  renderActivity();
}

function workingSince(a) {
  const t = sinceMs(a);
  if (t) return t;
  // An older server without status_since: time from when we saw it.
  if (activity.pane !== state.selected || !activity.seenAt) {
    activity.pane = state.selected;
    activity.seenAt = Date.now();
  }
  return activity.seenAt;
}

// runningSubagents is how many of the session's subagents are still running.
function runningSubagents() {
  const chat = state.chat;
  return chat && !chat.terminal && chat.running ? chat.running.length : 0;
}

function subagentCount(n) { return n + " subagent" + (n === 1 ? "" : "s"); }

// renderActivity also shows background subagents: a line in the row while
// the agent works, and a compact row of its own while the agent is idle
// (or blocked) and they are still running.
function renderActivity() {
  const a = agentById(state.selected);
  const working = isWorking(a);
  const subs = runningSubagents();
  const header = document.querySelector("#detail header");
  if (header) header.classList.toggle("busy", working);
  const chatEl = $("chat");
  if (state.chat && !state.chat.terminal) syncLiveRuns(chatEl, working);
  let row = chatEl.querySelector(".activity");
  if (!working) { activity.seenAt = 0; activity.status = null; clearInterval(activity.timer); activity.timer = null; }
  if (!state.chat || state.chat.terminal || (!working && !subs)) {
    syncLiveThinking(chatEl, false, null);
    if (row) row.remove();
    closeActivityPanel();
    return;
  }
  if (!row) {
    row = document.createElement("div");
    row.className = "activity";
    // Tapping the row opens a panel with the full current step, the
    // latest thinking and what each running subagent is doing.
    row.setAttribute("role", "button");
    row.tabIndex = 0;
    row.innerHTML = '<span class="dot working" aria-hidden="true"></span>' +
      '<span class="act-verb"></span><span class="act-what"></span>' +
      '<span class="act-time"></span><span class="act-chev" aria-hidden="true"></span>' +
      '<span class="act-detail"></span><span class="act-subs"></span>' +
      '<div class="act-panel" hidden></div>';
    row.addEventListener("click", (ev) => {
      if (ev.target.closest(".act-panel")) return;
      toggleActivityPanel();
    });
    row.addEventListener("keydown", (ev) => {
      if (ev.target !== row || (ev.key !== "Enter" && ev.key !== " ")) return;
      ev.preventDefault();
      toggleActivityPanel();
    });
  }
  const anchor = chatEl.querySelector(".jump-anchor");
  if (row.nextSibling !== anchor || row.parentNode !== chatEl) chatEl.insertBefore(row, anchor);
  row.classList.toggle("idle", !working);
  const step = working ? activityStep() : { verb: subagentCount(subs) + " running", what: "", detail: "" };
  // While the "Thinking…" line shows above it, the row would only repeat it: it keeps the timer.
  row.classList.toggle("thought", syncLiveThinking(chatEl, working && step.verb === "Thinking", row));
  row.querySelector(".act-verb").textContent = step.verb;
  row.querySelector(".act-what").textContent = step.what;
  row.querySelector(".act-detail").textContent = step.detail;
  row.querySelector(".act-detail").hidden = !step.detail;
  const subsEl = row.querySelector(".act-subs");
  subsEl.textContent = working && subs ? "Running " + subagentCount(subs) : "";
  subsEl.hidden = !(working && subs);
  row.setAttribute("aria-expanded", String(activity.open));
  row.setAttribute("aria-label", (working ? "Agent activity" : subagentCount(subs) + " running") + (activity.open ? ", tap to collapse" : ", tap for details"));
  row.classList.toggle("open", activity.open);
  renderActivityPanel(row, working);
  if (!working) { row.querySelector(".act-time").textContent = ""; return; }
  tickActivity();
  if (!activity.timer) activity.timer = setInterval(tickActivity, 1000);
}

/* The activity panel */

function toggleActivityPanel() {
  activity.open = !activity.open;
  activity.panelSig = "";
  if (activity.open) {
    activity.panelTicks = 0;
    clearInterval(activity.panelTimer);
    activity.panelTimer = setInterval(panelTick, 1000);
    fetchSubagentSteps();
  } else {
    clearInterval(activity.panelTimer);
    activity.panelTimer = null;
  }
  renderActivity();
}

function closeActivityPanel() {
  activity.open = false;
  activity.panelSig = "";
  activity.subSteps.clear();
  clearInterval(activity.panelTimer);
  activity.panelTimer = null;
}

// panelTick keeps the panel's subagent timers live and refreshes what each
// subagent is doing every few seconds (ETag-revalidated, so cheap).
function panelTick() {
  const row = $("chat").querySelector(".activity");
  if (!activity.open || !row) { closeActivityPanel(); return; }
  if (document.hidden) return;
  row.querySelectorAll(".ap-sub-time[data-since]").forEach((el) => {
    const t = Date.parse(el.dataset.since);
    el.textContent = Number.isNaN(t) ? "" : fmtClock(Date.now() - t);
  });
  if (++activity.panelTicks % 5 === 0) fetchSubagentSteps();
}

// describeStep is a one-line account of a transcript message.
function describeStep(m) {
  if (!m) return "";
  if (m.kind === "tool") {
    const verb = m.subagent ? (m.subagent.status === "running" ? "Running subagent" : "Ran subagent")
      : toolRunning(m) ? "Running" : m.err ? "Failed" : "Ran";
    return `${verb} ${m.tool || "tool"}${m.args ? " · " + m.args : ""}`;
  }
  if (m.kind === "assistant") return "Said: " + String(m.text || "").replace(/\s+/g, " ").trim();
  if (m.kind === "user") return "Started: " + String(m.text || "").replace(/\s+/g, " ").trim();
  return "";
}

async function fetchSubagentSteps() {
  const chat = state.chat;
  const pane = state.selected;
  if (!activity.open || !chat || !pane) return;
  await Promise.all((chat.running || []).filter((s) => s.agent_id).map(async (s) => {
    try {
      const t = await api(`${pathFor(pane)}/subagents/${encodeURIComponent(s.agent_id)}/transcript?limit=4`);
      const last = t.messages[t.messages.length - 1];
      const step = describeStep(last);
      const thinking = t.thinking && t.thinking.text ? t.thinking.text : "";
      activity.subSteps.set(s.agent_id, { step, thinking });
    } catch {} // the row keeps its last known step
  }));
  if (state.selected === pane && activity.open) renderActivity();
}

function renderActivityPanel(row, working) {
  const panel = row.querySelector(".act-panel");
  panel.hidden = !activity.open;
  if (!activity.open) return;
  const chat = state.chat;
  const subs = chat.running || [];
  const step = working ? activityStep() : null;
  const th = working ? chat.thinking : null;
  const sig = JSON.stringify([step, th, subs, [...activity.subSteps]]);
  if (sig === activity.panelSig) return;
  activity.panelSig = sig;
  let html = "";
  if (step) {
    html += `<div class="ap-sec"><div class="ap-h">Now</div><div class="ap-now"><b>${esc(step.verb)}</b>${step.what ? " " + esc(step.what) : ""}</div>` +
      (step.detail ? `<pre class="ap-args">${esc(step.detail)}</pre>` : "") + "</div>";
    html += '<div class="ap-sec"><div class="ap-h">Thinking' +
      (th && th.time ? ` <span class="ap-ago">${esc(fmtAgo(Date.parse(th.time)))} ago</span>` : "") + "</div>" +
      (th ? `<div class="ap-think md">${renderMarkdown(th.text, "live-thinking")}</div>`
        : '<div class="ap-empty">No thinking recorded since your last message.</div>') + "</div>";
  }
  if (subs.length) {
    html += `<div class="ap-sec"><div class="ap-h">${esc(subagentCount(subs.length))} running</div>` + subs.map((s) => {
      const info = activity.subSteps.get(s.agent_id) || {};
      return '<div class="ap-sub">' +
        `<div class="ap-sub-top"><span class="ap-sub-name">${esc(s.description || "Subagent")}</span>` +
        `<span class="ap-sub-time" data-since="${esc(s.since || "")}"></span></div>` +
        `<div class="ap-sub-step">${esc(info.step || (s.agent_id ? "…" : "steps unavailable"))}</div>` +
        (info.thinking ? `<div class="ap-sub-think">${esc(info.thinking.replace(/\s+/g, " ").slice(-240))}</div>` : "") +
        (s.agent_id ? `<button type="button" class="btn ap-steps" data-agent="${esc(s.agent_id)}">View steps</button>` : "") +
        "</div>";
    }).join("") + "</div>";
  }
  panel.innerHTML = html;
  panel.querySelectorAll(".ap-steps").forEach((b) => b.addEventListener("click", () => {
    const s = subs.find((x) => x.agent_id === b.dataset.agent);
    if (s) openSubviewInfo({ agent_id: s.agent_id, description: s.description, status: "running" });
  }));
  panelTick();
}

function tickActivity() {
  const a = agentById(state.selected);
  const row = $("chat").querySelector(".activity");
  if (!row || !isWorking(a)) return;
  const st = agentStatusLine();
  row.querySelector(".act-time").textContent = fmtClock(Date.now() - workingSince(a)) + (st && st.detail ? " · " + st.detail : "");
}

// toolMeta is one call's status: its duration, "failed" for a result that is
// an error, or still running.
function toolMeta(m) {
  if (m.err) return "failed" + (m.ms ? " · " + fmtMs(m.ms) : "");
  return m.ms ? fmtMs(m.ms) : (m.result ? "ran" : "running…");
}

// toolRunning: a call still waiting for its result.
function toolRunning(m) { return !m.result && !m.err && !m.ms; }

// toolResultText is a call's output: empty while the call runs, so a result
// that arrives later is not mistaken for a final "(no output)".
function toolResultText(m) {
  return m.result || (toolRunning(m) ? "" : "(no output)");
}

// stillChanging: a message a later poll may update.
function stillChanging(m) {
  if (m.kind !== "tool") return false;
  return m.subagent ? m.subagent.status === "running" : toolRunning(m);
}

/* ---------- tool runs: consecutive tool calls as one quiet line ---------- */
//
// A run of tool calls is one grey line ("Ran 3 commands, edited 2 files ›").
// Tapping it opens a compact list; tapping a row opens that call's input and
// output. TOOL_KINDS maps a tool's name (lower-cased) to what it does, for
// Claude's names (Bash, Read, Edit, Grep, WebFetch, mcp__server__tool…), Pi's
// (bash, read, edit, find, ls…), opencode's and goose's (shell, edit, write,
// tree); any other tool is "other".
const TOOL_KINDS = {
  bash: "command", bashoutput: "command", killshell: "command", killbash: "command", shell: "command", exec: "command", run: "command",
  read: "read", notebookread: "read", view: "read", cat: "read",
  edit: "edit", multiedit: "edit", notebookedit: "edit", patch: "edit", apply_patch: "edit", str_replace: "edit",
  write: "write", create: "write",
  grep: "search", glob: "search", find: "search", ls: "search", tree: "search", list: "search", search: "search", toolsearch: "search",
  websearch: "websearch", web_search: "websearch",
  webfetch: "webfetch", web_fetch: "webfetch", fetch: "webfetch",
  task: "agent", agent: "agent",
  todowrite: "plan", todoread: "plan", update_plan: "plan", exitplanmode: "plan",
};
function toolKind(name) {
  const n = String(name || "").toLowerCase();
  if (n.startsWith("mcp__") || n.startsWith("mcp_")) return "mcp";
  return TOOL_KINDS[n] || "other";
}
// kind -> [phrase for one, phrase for many ("%n" is the count), row verb, row verb while running].
const TOOL_PHRASES = {
  command: ["ran a command", "ran %n commands", "Ran", "Running"],
  read: ["read a file", "read %n files", "Read", "Reading"],
  edit: ["edited a file", "edited %n files", "Edited", "Editing"],
  write: ["wrote a file", "wrote %n files", "Wrote", "Writing"],
  search: ["ran a search", "ran %n searches", "Searched", "Searching"],
  websearch: ["searched the web", "searched the web %n times", "Searched the web", "Searching the web"],
  webfetch: ["fetched a page", "fetched %n pages", "Fetched", "Fetching"],
  agent: ["ran a subagent", "ran %n subagents", "Ran subagent", "Running subagent"],
  plan: ["updated the plan", "updated the plan %n times", "Updated plan", "Updating plan"],
  mcp: ["called an MCP tool", "called %n MCP tools", "Called", "Calling"],
  other: ["used a tool", "used %n tools", "Used", "Using"],
};
// toolRowVerb: the word in front of a call in the list.
function toolRowVerb(m) {
  const p = TOOL_PHRASES[toolKind(m.tool)];
  return toolRunning(m) ? p[3] : p[2];
}
// toolRunSummary describes a run of calls (the messages, in order): the
// phrase, how many failed, whether one is still running, and the first line
// of the last call's output when that call failed.
function toolRunSummary(calls) {
  const counts = new Map();
  let failed = 0, running = 0;
  for (const m of calls) {
    const k = toolKind(m.tool);
    counts.set(k, (counts.get(k) || 0) + 1);
    if (m.err) failed++;
    else if (toolRunning(m)) running++;
  }
  // When every call is of an unnamed kind, "used 4 tools" reads better than "used 4 other tools".
  const parts = [];
  for (const [k, n] of counts) parts.push(TOOL_PHRASES[k][n === 1 ? 0 : 1].replace("%n", n));
  let text = parts.join(", ");
  text = text.charAt(0).toUpperCase() + text.slice(1);
  const last = calls[calls.length - 1];
  let peek = "";
  if (last && last.err) {
    const line = String(last.result || "").split("\n").map((l) => l.trim()).find((l) => l) || "";
    peek = line || "failed";
  }
  return { text, failed, running, peek };
}

/* ---------- keyboard and screen readers for the lines ---------- */
//
// Every line (a run, a subagent, a thought) is a real <button> with aria-expanded and aria-controls. Up and Down
// move between the lines and the rows of open runs, Home and End to the first and last, Enter and Space are the
// button's own. Esc closes what is open and returns focus to its line; at a line that is shut it does nothing, so
// the app's own Esc (leaving the prompt, closing a sheet) is untouched. Letter keys (j, k, g, ...) are keys.js's
// and arrow keys outside these lines are not touched. Nothing here is a live region: a run changes every few
// seconds, so one polite status line says only that a call failed or a subagent finished, at most once a moment.

let trUid = 0;
const trId = (p) => p + "-" + (++trUid);

// toolStops: the focusable lines and rows of the chat, in reading order (those that are on screen).
function toolStops(chatEl) {
  return [...chatEl.querySelectorAll(".tr-line, .tr-row")].filter((b) => !b.closest("[hidden]") && !b.hidden);
}

function onToolKey(ev) {
  if (ev.altKey || ev.ctrlKey || ev.metaKey || ev.shiftKey || ev.isComposing || ev.defaultPrevented) return;
  const chatEl = ev.currentTarget, t = ev.target;
  if (!t.closest) return;
  const k = ev.key;
  const stop = t.closest(".tr-line, .tr-row");
  if (stop && (k === "ArrowDown" || k === "ArrowUp" || k === "Home" || k === "End")) {
    const stops = toolStops(chatEl), i = stops.indexOf(stop);
    if (i < 0) return;
    const j = k === "Home" ? 0 : k === "End" ? stops.length - 1 : i + (k === "ArrowDown" ? 1 : -1);
    // At either end the key is the page's: it scrolls.
    if (j < 0 || j >= stops.length || j === i) return;
    ev.preventDefault();
    stops[j].focus();
    stops[j].scrollIntoView?.({ block: "nearest" });
    return;
  }
  if (k !== "Escape") return;
  // Esc: the innermost open thing around the focus closes, and the focus goes to its own line.
  const item = t.closest(".tr-item"), run = t.closest(".toolrun"), sub = t.closest(".subrun"), th = t.closest(".thinking");
  if (item && !item.querySelector(".tr-detail").hidden) {
    ev.preventDefault(); ev.stopPropagation();
    toggleToolRow(item, false);
    item.querySelector(".tr-row").focus();
  } else if (run && !run.querySelector(".tr-list").hidden) {
    ev.preventDefault(); ev.stopPropagation();
    run._manual = false;
    setRunOpen(run, false);
    run.querySelector(".tr-line").focus();
  } else if ((sub || th) && t.closest(".sa-body, .think-body, .tr-line")) {
    const root = sub || th, line = root.querySelector(".tr-line");
    if (line.getAttribute("aria-expanded") !== "true") return;
    ev.preventDefault(); ev.stopPropagation();
    line.click();
    line.focus();
  }
}

// The status line: calls that failed and subagents that finished, coalesced.
let toolSay = [], toolSayTimer = null;
function announceTools(text) {
  toolSay.push(text);
  if (toolSayTimer) return;
  toolSayTimer = setTimeout(() => {
    toolSayTimer = null;
    const live = $("tool-live");
    const t = toolSay.slice(-3).join(". ");
    toolSay = [];
    if (live) live.textContent = t;
  }, 1200);
}

function toggleToolRow(item, open) {
  const row = item.querySelector(".tr-row"), det = item.querySelector(".tr-detail");
  det.hidden = !open;
  row.setAttribute("aria-expanded", String(open));
}

function renderToolRun() {
  const d = document.createElement("div");
  d.className = "toolrun";
  d._calls = [];
  const lid = trId("trl"), pid = trId("trp");
  d.innerHTML =
    `<button type="button" class="tr-line" aria-expanded="false" aria-controls="${lid}"><span class="tr-dot" aria-hidden="true"></span>` +
    `<span class="tr-txt"></span><span class="tr-bad"></span><span class="tr-chev" aria-hidden="true">›</span></button>` +
    `<div class="tr-peek" id="${pid}" hidden></div><div class="tr-list" id="${lid}" role="group" aria-label="Tool calls" hidden><button type="button" class="tr-row tr-more" hidden></button></div>`;
  const line = d.querySelector(".tr-line"), list = d.querySelector(".tr-list");
  line.addEventListener("click", () => {
    // The user's own open or close is kept for this run and beats the live rule.
    d._manual = list.hidden;
    setRunOpen(d, list.hidden);
  });
  d.querySelector(".tr-more").addEventListener("click", () => { d._all = true; applyRunCap(d); });
  if (CT.openTools()) setRunOpen(d, true); // Open by default: the first state only; a click sets _manual
  return d;
}

// setRunOpen opens or closes a run's list.
function setRunOpen(run, open) {
  const list = run.querySelector(".tr-list"), line = run.querySelector(".tr-line");
  list.hidden = !open;
  line.setAttribute("aria-expanded", String(open));
}

// A run of more than TOOL_RUN_CAP calls lists only its newest TOOL_RUN_SHOW
// (the live tail is the point), behind a "Show N more" for the rest.
const TOOL_RUN_CAP = 25, TOOL_RUN_SHOW = 6;
function applyRunCap(run) {
  const items = run.querySelectorAll(".tr-item"), more = run.querySelector(".tr-more");
  const hide = !run._all && items.length > TOOL_RUN_CAP ? items.length - TOOL_RUN_SHOW : 0;
  items.forEach((it, i) => { it.hidden = i < hide; });
  more.hidden = !hide;
  more.textContent = hide ? "Show " + hide + " more" : "";
}

// isLiveRun: the run is the latest thing in the conversation and either a
// call in it is running or the agent is still working (nothing but the
// activity row, the queued messages and the jump button follow it).
function isLiveRun(run, working) {
  if (run._calls.some(toolRunning)) return true;
  if (!working) return false;
  for (let e = run.nextElementSibling; e; e = e.nextElementSibling) {
    if (e.classList.contains("activity") || e.classList.contains("live") || e.classList.contains("jump-anchor") || e.classList.contains("pending")) continue;
    return false;
  }
  return true;
}

// syncLiveRuns opens the live run and folds the ones that are not live any
// more, except where the user chose (run._manual). A fold keeps the reading
// position: it follows the bottom when the user is there, else holds the
// first message in view where it was.
function readingSpot(chatEl) {
  const top = chatEl.getBoundingClientRect().top;
  let anchor = null;
  // The first element that starts inside the view, so a change in the one cut by the top edge is
  // compensated for too; failing that, the first one in view.
  for (const el of chatEl.children) if (el.getBoundingClientRect().top >= top - 1) { anchor = el; break; }
  if (!anchor) for (const el of chatEl.children) if (el.getBoundingClientRect().bottom > top + 1) { anchor = el; break; }
  return { anchor, was: anchor ? anchor.getBoundingClientRect().top : 0 };
}
function restoreReading(chatEl, spot) {
  if (spot.anchor && spot.anchor.isConnected) chatEl.scrollTop += spot.anchor.getBoundingClientRect().top - spot.was;
}
function syncLiveRuns(chatEl, working) {
  const todo = [];
  for (const run of chatEl.querySelectorAll(":scope > .toolrun")) {
    const want = run._manual !== undefined ? run._manual : CT.openTools() || isLiveRun(run, working);
    if (want !== !run.querySelector(".tr-list").hidden) todo.push([run, want]);
  }
  if (!todo.length) return;
  const following = chatEl.scrollHeight - chatEl.scrollTop - chatEl.clientHeight < 80;
  const spot = readingSpot(chatEl);
  for (const [run, want] of todo) setRunOpen(run, want);
  if (following) chatEl.scrollTop = chatEl.scrollHeight;
  else restoreReading(chatEl, spot);
  updateJump();
}

function toolRowEl(m) {
  const item = document.createElement("div");
  item.className = "tr-item";
  item.dataset.id = m.id;
  const did = trId("trd");
  item.innerHTML =
    `<button type="button" class="tr-row" aria-expanded="false" aria-controls="${did}"><span class="tr-v"></span><span class="tr-o"></span><span class="tr-st"></span></button>` +
    `<div class="tr-detail" id="${did}" role="group" aria-label="Call details" hidden>` +
    `<div class="tr-diffbox" hidden><div class="tr-lab"><span class="df-title">Changes</span>${cpOut(".df-raw", "Copy", "Copy the diff")}</div><div class="tr-diff" tabindex="0" role="region" aria-label="Changes"></div><pre class="df-raw" hidden></pre></div>` +
    `<div class="tr-inbox"><div class="tr-lab"><span>Input</span>${cpOut(".toolargs", "Copy", "Copy what the agent ran")}</div><pre class="tr-pre toolargs" tabindex="0" role="region" aria-label="Input"></pre></div>` +
    `<div class="tr-lab"><span>Output</span>${cpOut(".toolresult", "Copy", "Copy the result")}</div><pre class="tr-pre toolresult" tabindex="0" role="region" aria-label="Output"></pre>` +
    `</div>`;
  const row = item.querySelector(".tr-row"), det = item.querySelector(".tr-detail");
  row.addEventListener("click", () => toggleToolRow(item, det.hidden));
  fillToolRow(item, m);
  return item;
}

// ---- diffs: an Edit, MultiEdit or Write call shows what it changed ----
const DIFF_CTX = 2;        // unchanged lines kept around a change
const DIFF_WRITE_LINES = 14; // a Write of a new file shows its first lines
const DIFF_MAX_CELLS = 250000; // past this, old and new are not matched line by line

// diffLines compares two arrays of lines and returns [{t:" "|"-"|"+", s}] (LCS; a long pair is all removed then all added).
function diffLines(a, b) {
  let top = 0;
  while (top < a.length && top < b.length && a[top] === b[top]) top++;
  let bot = 0;
  while (bot < a.length - top && bot < b.length - top && a[a.length - 1 - bot] === b[b.length - 1 - bot]) bot++;
  const ma = a.slice(top, a.length - bot), mb = b.slice(top, b.length - bot);
  const out = a.slice(0, top).map((s) => ({ t: " ", s }));
  if (ma.length * mb.length > DIFF_MAX_CELLS) {
    for (const s of ma) out.push({ t: "-", s });
    for (const s of mb) out.push({ t: "+", s });
  } else {
    const n = ma.length, m = mb.length, w = m + 1;
    const L = new Uint32Array((n + 1) * w);
    for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--) L[i * w + j] = ma[i] === mb[j] ? L[(i + 1) * w + j + 1] + 1 : Math.max(L[(i + 1) * w + j], L[i * w + j + 1]);
    let i = 0, j = 0;
    while (i < n || j < m) {
      if (i < n && j < m && ma[i] === mb[j]) { out.push({ t: " ", s: ma[i] }); i++; j++; }
      else if (j >= m || (i < n && L[(i + 1) * w + j] >= L[i * w + j + 1])) out.push({ t: "-", s: ma[i++] });
      else out.push({ t: "+", s: mb[j++] });
    }
  }
  for (const s of a.slice(a.length - bot)) out.push({ t: " ", s });
  return out;
}
function splitLines(t) {
  if (!t) return [];
  const l = t.split("\n");
  if (l[l.length - 1] === "") l.pop();
  return l;
}
// editRows turns an edit into display rows: {t, s} lines and {gap:n} for hidden unchanged lines.
function editRows(e) {
  const rows = [];
  if (e.write) {
    const lines = splitLines((e.edits[0] && e.edits[0].new) || "");
    for (const s of lines.slice(0, DIFF_WRITE_LINES)) rows.push({ t: "+", s });
    if (lines.length > DIFF_WRITE_LINES) rows.push({ more: lines.length - DIFF_WRITE_LINES });
    return rows;
  }
  e.edits.forEach((x, k) => {
    if (k) rows.push({ sep: true });
    const d = diffLines(splitLines(x.old), splitLines(x.new));
    const keep = new Array(d.length).fill(false);
    d.forEach((r, i) => { if (r.t !== " ") for (let j = Math.max(0, i - DIFF_CTX); j <= Math.min(d.length - 1, i + DIFF_CTX); j++) keep[j] = true; });
    let hidden = 0;
    d.forEach((r, i) => {
      if (keep[i]) { if (hidden) { rows.push({ gap: hidden }); hidden = 0; } rows.push(r); } else hidden++;
    });
    if (hidden) rows.push({ gap: hidden });
  });
  return rows;
}
function editPlain(e, rows) {
  const out = ["--- " + (e.path || "file"), "+++ " + (e.path || "file")];
  for (const r of rows) {
    if (r.sep) out.push("@@");
    else if (r.gap) out.push("@@ " + r.gap + " unchanged lines @@");
    else if (r.more) out.push("… " + r.more + " more lines");
    else out.push(r.t + r.s);
  }
  if (e.truncated) out.push("… cut: the change is longer than the app keeps");
  return out.join("\n");
}
function fillDiff(item, m) {
  const box = item.querySelector(".tr-diffbox");
  const key = m.edit ? JSON.stringify(m.edit) : "";
  box.hidden = !m.edit;
  item.querySelector(".tr-inbox").hidden = !!m.edit;
  if (item._edit === key) return;
  item._edit = key;
  const view = item.querySelector(".tr-diff"), raw = item.querySelector(".df-raw");
  view.textContent = "";
  raw.textContent = "";
  if (!m.edit) return;
  const e = m.edit, rows = editRows(e);
  const mk = (cls, sign, text) => {
    const d = document.createElement("div");
    d.className = "df-l " + cls;
    const g = document.createElement("span");
    g.className = "df-g"; g.setAttribute("aria-hidden", "true"); g.textContent = sign;
    const t = document.createElement("span");
    t.className = "df-t"; t.textContent = text;
    d.append(g, t);
    return d;
  };
  const note = (text) => { const d = document.createElement("div"); d.className = "df-note"; d.textContent = text; return d; };
  item.querySelector(".df-title").textContent = (e.write ? "New file " : "Changes ") + (e.path ? e.path.split("/").slice(-2).join("/") : "");
  for (const r of rows) {
    if (r.sep) view.append(note("⋯"));
    else if (r.gap) view.append(note(r.gap + " unchanged line" + (r.gap === 1 ? "" : "s")));
    else if (r.more) view.append(note(r.more + " more line" + (r.more === 1 ? "" : "s")));
    else view.append(mk(r.t === "+" ? "add" : r.t === "-" ? "del" : "ctx", r.t === " " ? "" : r.t, r.s));
  }
  if (e.edits.length && e.edits.some((x) => x.all)) view.append(note("replaces every match"));
  if (e.truncated) view.append(note("cut: the change is longer than the app keeps"));
  raw.textContent = editPlain(e, rows);
}

// fillToolRow sets (or refreshes) a row from its message; the text is only
// touched when it changed, so an open row keeps its scroll and selection.
function fillToolRow(item, m) {
  const set = (el, t) => { if (el.textContent !== t) el.textContent = t; };
  item.classList.toggle("bad", !!m.err); // !!: the server omits err when false
  item.classList.toggle("running", toolRunning(m));
  set(item.querySelector(".tr-v"), toolRowVerb(m));
  set(item.querySelector(".tr-o"), m.args || m.tool || "tool");
  set(item.querySelector(".tr-st"), toolMeta(m));
  set(item.querySelector(".toolargs"), (m.tool ? m.tool + (m.args ? " " : "") : "") + (m.args || ""));
  fillDiff(item, m);
  const out = item.querySelector(".toolresult");
  set(out, toolResultText(m));
  out.classList.toggle("err", !!m.err);
}

// updateToolRun recomputes a run's line from its calls.
function updateToolRun(run) {
  const s = toolRunSummary(run._calls);
  const set = (el, t) => { if (el.textContent !== t) el.textContent = t; };
  const line = run.querySelector(".tr-line");
  set(run.querySelector(".tr-txt"), s.text);
  set(run.querySelector(".tr-bad"), s.failed ? s.failed + " failed" : "");
  run.querySelector(".tr-dot").className = "tr-dot" + (s.running ? " run" : "");
  const peek = run.querySelector(".tr-peek");
  set(peek, s.peek);
  peek.hidden = !s.peek;
  line.setAttribute("aria-label", s.text + (s.failed ? ", " + s.failed + " failed" : "") + (s.running ? ", still running" : ""));
  // The red first line of the last call's error is read after the name, while it is shown.
  if (s.peek) line.setAttribute("aria-describedby", peek.id); else line.removeAttribute("aria-describedby");
}

// addRunCall puts a call at the end (or, for earlier messages, the start) of a run.
function addRunCall(run, m, front) {
  const list = run.querySelector(".tr-list");
  const item = toolRowEl(m);
  if (front) { list.querySelector(".tr-more").after(item); run._calls.unshift(m); } else { list.appendChild(item); run._calls.push(m); }
  applyRunCap(run);
  updateToolRun(run);
}

// appendMessage renders m into parent. Consecutive plain tool calls share one
// run (ctx.run); anything else, a subagent card included, ends it.
function appendMessage(parent, m, ctx) {
  if (m.kind === "tool" && !isSubagentCard(m)) {
    if (!ctx.run || ctx.run.parentNode !== parent) { ctx.run = renderToolRun(); parent.appendChild(ctx.run); }
    addRunCall(ctx.run, m, false);
    return;
  }
  ctx.run = null;
  parent.appendChild(renderMessage(m));
}

function patchToolCard(m, root = $("chat")) {
  const el = root.querySelector(`[data-id="${CSS.escape(m.id)}"]`);
  if (!el) return;
  if (el.classList.contains("subrun")) { patchSubagentCard(el, m); return; }
  const run = el.closest(".toolrun");
  fillToolRow(el, m);
  if (run) {
    const i = run._calls.findIndex((c) => c.id === m.id);
    if (i >= 0 && !run._calls[i].err && m.err) announceTools("A tool call failed: " + (m.args || m.tool || "tool"));
    if (i >= 0) run._calls[i] = m;
    updateToolRun(run);
  }
}

/* ---------- thinking: a quiet line that opens to the thinking text ---------- */

// thoughtLabel: "Thought for 12s" when the server could tell how long, else "Thought".
function thoughtLabel(ms) {
  const s = Math.round((ms || 0) / 1000);
  if (s < 1) return "Thought";
  return "Thought for " + (s < 60 ? s + "s" : Math.floor(s / 60) + "m " + (s % 60) + "s");
}

// renderThinking builds the line; the text is rendered as markdown the first
// time it is opened. live: the agent is still thinking.
function renderThinking(text, ms, key, live) {
  const d = document.createElement("div");
  d.className = "thinking" + (live ? " live" : "");
  d._key = key;
  d._text = text;
  const bid = trId("thk");
  d.innerHTML =
    `<button type="button" class="tr-line" aria-expanded="false" aria-controls="${bid}"><span class="tr-dot" aria-hidden="true"></span>` +
    '<span class="tr-txt"></span><span class="tr-chev" aria-hidden="true">›</span></button>' +
    `<div class="think-body md" id="${bid}" hidden></div>`;
  d.querySelector(".tr-txt").textContent = live ? "Thinking…" : thoughtLabel(ms);
  d.querySelector(".tr-dot").className = "tr-dot" + (live ? " run" : "");
  const line = d.querySelector(".tr-line"), body = d.querySelector(".think-body");
  line.addEventListener("click", () => {
    const open = body.hidden;
    d._manual = open; // the user's own open or close beats the default
    body.hidden = !open;
    line.setAttribute("aria-expanded", String(open));
    if (open) fillThinking(d);
  });
  if (CT.openThink()) { body.hidden = false; line.setAttribute("aria-expanded", "true"); fillThinking(d); }
  return d;
}
// A change to Open by default in another tab reaches lines already on screen that the user has not toggled.
window.addEventListener("storage", (e) => {
  if (e.key !== CT.KEY_OPEN) return;
  for (const root of [$("chat"), $("sv-chat")]) {
    if (!root) continue;
    for (const d of root.querySelectorAll(".thinking")) {
      if (d._manual !== undefined) continue;
      const body = d.querySelector(".think-body"), on = CT.openThink();
      body.hidden = !on; d.querySelector(".tr-line").setAttribute("aria-expanded", String(on));
      if (on) fillThinking(d);
    }
  }
  const c = $("chat"), sv = $("sv-chat");
  if (c) syncLiveRuns(c, !!activity.seenAt);
  if (sv) for (const run of sv.querySelectorAll(".toolrun")) if (run._manual === undefined) setRunOpen(run, CT.openTools());
});
function fillThinking(d) {
  const body = d.querySelector(".think-body");
  if (body.dataset.md === d._text) return;
  body.dataset.md = d._text;
  body.innerHTML = renderMarkdown(d._text, d._key);
}

// syncLiveThinking keeps one "Thinking…" line above the activity row while the
// agent is thinking, which opens to the latest thought; it goes when the agent
// moves on (the finished thought is then the "Thought for Ns" line). Returns
// whether the line shows.
function syncLiveThinking(chatEl, show, row) {
  let el = chatEl.querySelector(":scope > .thinking.live");
  const th = show && state.chat && state.chat.thinking;
  if (!th || !th.text) { if (el) el.remove(); return false; }
  if (!el) el = renderThinking(th.text, 0, "live-thinking", true);
  if (el._text !== th.text) {
    el._text = th.text;
    if (!el.querySelector(".think-body").hidden) fillThinking(el);
  }
  if (el.nextSibling !== row || el.parentNode !== chatEl) chatEl.insertBefore(el, row);
  return true;
}

/* ---------- subagent lines (Claude's Agent/Task calls) ---------- */
//
// A subagent call is its own grey line, in the tool runs' style, never part
// of a run: an "agent" tag, what it is for (its description) and its status,
// ticking while it runs. Opened, it shows its type, the agent's report as
// markdown and the prompt it was given, and "View steps" opens the
// subagent's own transcript.

function isSubagentCard(m) {
  return m.kind === "tool" && (!!m.subagent || m.tool === "Agent" || m.tool === "Task");
}

// subagentInfo is the server's description, or one made up from a plain
// tool card (an agent the server does not parse as one, e.g. Pi's).
function subagentInfo(m) {
  if (m.subagent) return m.subagent;
  return {
    description: m.args,
    status: toolRunning(m) ? "running" : m.err ? "failed" : "completed",
    report: m.err ? "" : m.result,
  };
}

function subagentMeta(m) {
  const s = subagentInfo(m);
  if (s.status === "running") {
    const t = m.time ? Date.parse(m.time) : NaN;
    return "running" + (Number.isNaN(t) ? "…" : " · " + fmtClock(Date.now() - t));
  }
  const parts = [s.status === "completed" ? "done" : s.status];
  if (s.dur_ms) parts.push(fmtMs(s.dur_ms));
  if (s.tool_uses) parts.push(s.tool_uses + " tool" + (s.tool_uses === 1 ? "" : "s"));
  return parts.join(" · ");
}

function renderSubagentCard(m) {
  const d = document.createElement("div");
  d.className = "subrun";
  d.dataset.id = m.id;
  const bid = trId("sab");
  d.innerHTML =
    `<button type="button" class="tr-line sa-line" aria-expanded="false" aria-controls="${bid}"><span class="tr-dot" aria-hidden="true"></span>` +
    '<span class="sa-tag">agent</span><span class="tr-txt sa-desc"></span><span class="sa-meta"></span>' +
    '<span class="tr-chev" aria-hidden="true">›</span></button>' +
    `<div class="sa-body" id="${bid}" role="group" aria-label="Subagent details" hidden><div class="sa-flags"></div><div class="sa-report"></div>' +
    '<button type="button" class="sa-steps" hidden>View steps ›</button>' +
    '<details class="sa-prompt"><summary>Prompt</summary><div class="sa-prompt-text"></div></details>' +
    '<pre class="tr-pre toolresult err" tabindex="0" role="region" aria-label="Error"></pre></div>`;
  // The report is rendered when the line is first opened (most never are).
  const line = d.querySelector(".sa-line"), body = d.querySelector(".sa-body");
  line.addEventListener("click", () => {
    const open = body.hidden;
    body.hidden = !open;
    line.setAttribute("aria-expanded", String(open));
    if (open) fillSubagentReport(d);
  });
  patchSubagentCard(d, m);
  return d;
}

function patchSubagentCard(el, m) {
  const s = subagentInfo(m);
  const was = el._m ? subagentInfo(el._m).status : "";
  el._m = m; // for the ticker and "View steps"
  const running = s.status === "running";
  if (was === "running" && !running) announceTools("Subagent " + (s.description || m.args || "") + " " + (s.status === "completed" ? "finished" : s.status));
  const bad = !!m.err || s.status === "failed" || s.status === "killed";
  el.classList.toggle("running", running);
  el.classList.toggle("err", bad);
  el.querySelector(".tr-dot").className = "tr-dot" + (running ? " run" : "");
  const desc = s.description || m.args || "";
  const set = (e, t) => { if (e.textContent !== t) e.textContent = t; };
  set(el.querySelector(".sa-desc"), desc || "Subagent");
  const flags = [s.type || m.tool || "", s.background ? "bg" : "", s.worktree ? "⑂ worktree" : ""].filter(Boolean);
  set(el.querySelector(".sa-flags"), flags.join(" · "));
  set(el.querySelector(".sa-meta"), subagentMeta(m));
  el.querySelector(".sa-line").setAttribute("aria-label", "Subagent: " + (desc || "subagent") + ", " + subagentMeta(m));
  el.querySelector(".sa-steps").hidden = !s.agent_id;
  const prompt = el.querySelector(".sa-prompt");
  prompt.hidden = !s.prompt;
  const promptText = prompt.querySelector(".sa-prompt-text");
  if (promptText.textContent !== (s.prompt || "")) promptText.textContent = s.prompt || "";
  // An errored call has no report, just the error.
  set(el.querySelector(".toolresult"), m.err ? m.result || "" : "");
  const report = s.report || "";
  if (el._report !== report || el._running !== running) {
    el._report = report;
    el._running = running;
    el.querySelector(".sa-report").dataset.md = "";
    if (!el.querySelector(".sa-body").hidden) fillSubagentReport(el);
  }
  for (const e of subview.stack) {
    if (e.id && e.id === s.agent_id) { e.info = s; if (e === subviewTop()) renderSubviewHeader(); }
  }
}

function fillSubagentReport(el) {
  const target = el.querySelector(".sa-report");
  if (target.dataset.md) return;
  target.dataset.md = "1";
  const report = el._report;
  target.classList.toggle("md", !!report);
  target.classList.toggle("sa-none", !report);
  if (report) target.innerHTML = renderMarkdown(report, "sa:" + el.dataset.id);
  else target.textContent = el._running ? "Working… its report shows here when it finishes." : el._m && el._m.err ? "" : "No report.";
}

// A running subagent's clock ticks once a second while any is on screen.
let subagentTimer = null;
function ensureSubagentTicker() {
  if (subagentTimer || !document.querySelector(".subrun.running")) return;
  subagentTimer = setInterval(() => {
    if (document.hidden) return;
    const cards = document.querySelectorAll(".subrun.running");
    if (!cards.length) { clearInterval(subagentTimer); subagentTimer = null; return; }
    for (const el of cards) if (el._m) el.querySelector(".sa-meta").textContent = subagentMeta(el._m);
  }, 1000);
}

/* ---------- subagent steps (a subagent's own transcript) ---------- */
//
// "View steps" covers the chat with the subagent's transcript, polled while
// the subagent runs. Each one opened pushes a history entry, so Back (the
// button or the phone's gesture) returns to the chat or the parent agent.

const subview = {
  stack: [],     // [{ id: agentId, info: SubagentInfo }], innermost last
  rendered: null,
  from: "",
  timer: null,
  seq: 0,        // bumped per view, so a slow answer for an old one is dropped
};

function subviewTop() { return subview.stack[subview.stack.length - 1] || null; }

function openSubview(m) { openSubviewInfo(subagentInfo(m)); }

function openSubviewInfo(s) {
  if (!s.agent_id || !state.selected) return;
  subview.stack.push({ id: s.agent_id, info: s });
  history.pushState({ subagent: s.agent_id, depth: subview.stack.length }, "", location.href);
  showSubview();
}

function showSubview() {
  const top = subviewTop();
  if (!top) { hideSubview(); return; }
  subview.seq++;
  subview.rendered = new Set();
  subview.from = "";
  $("sv-chat").innerHTML = "";
  $("subview").hidden = false;
  renderSubviewHeader();
  loadSubview(true);
  clearInterval(subview.timer);
  subview.timer = setInterval(() => {
    const t = subviewTop();
    if (!document.hidden && t && t.info.status === "running") loadSubview(false);
  }, 4000);
}

function hideSubview() {
  subview.stack = [];
  subview.seq++;
  clearInterval(subview.timer);
  subview.timer = null;
  $("subview").hidden = true;
  $("sv-chat").innerHTML = "";
}

// syncSubview follows the history: popping an entry closes its view.
function syncSubview() {
  const st = history.state;
  const depth = st && st.subagent ? st.depth || 0 : 0;
  if (subview.stack.length <= depth) return;
  subview.stack.length = depth;
  if (depth) showSubview(); else hideSubview();
}

function renderSubviewHeader() {
  const top = subviewTop();
  if (!top) return;
  const s = top.info;
  $("sv-title").textContent = s.description || "Subagent";
  const status = s.status === "completed" ? "done" : s.status || "";
  $("sv-subtitle").textContent = [s.type, status].filter(Boolean).join(" · ");
}

async function loadSubview(reset) {
  const top = subviewTop();
  const pane = state.selected;
  if (!top || !pane) return;
  const seq = subview.seq;
  const el = $("sv-chat");
  try {
    const from = !reset && subview.from ? `&from=${encodeURIComponent(subview.from)}` : "";
    const t = await api(`${pathFor(pane)}/subagents/${encodeURIComponent(top.id)}/transcript?limit=100${from}`);
    if (seq !== subview.seq) return;
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
    if (reset && t.more) {
      const n = document.createElement("div");
      n.className = "note";
      n.textContent = "Earlier steps are not shown";
      el.appendChild(n);
    }
    let appended = false;
    for (const m of t.messages) {
      if (subview.rendered.has(m.id)) {
        if (m.kind === "tool") patchToolCard(m, el);
        continue;
      }
      subview.rendered.add(m.id);
      appendMessage(el, m, subview);
      appended = true;
    }
    if (t.messages.length) subview.from = (t.messages.find(stillChanging) || t.messages[t.messages.length - 1]).id;
    if (appended && (atBottom || reset)) el.scrollTop = el.scrollHeight;
    ensureSubagentTicker();
  } catch (e) {
    if (seq !== subview.seq || !reset) return;
    const n = document.createElement("div");
    n.className = "note";
    n.textContent = e.status === 404 ? "This subagent's steps are not available." : "Could not load the steps: " + e.message;
    el.appendChild(n);
  }
}

/* ---------- sent-but-not-yet-seen prompts ---------- */
//
// A prompt sent while the agent works is queued by the agent and reaches
// the transcript only when it is taken up (Claude: at the next step; Pi:
// as a steering message). Until then it is shown as a "queued" bubble, so
// it never looks lost; it settles when a user message with the same text
// appears.

const normText = (s) => String(s || "").replace(/\s+/g, " ").trim();

function addPending(text) {
  if (!state.chat || state.chat.terminal) return null;
  const p = { text, at: Date.now() };
  state.chat.pending.push(p);
  renderPending();
  const c = $("chat");
  c.scrollTop = c.scrollHeight;
  return p;
}

function dropPending(p) {
  if (!state.chat || !p) return;
  state.chat.pending = state.chat.pending.filter((x) => x !== p);
  renderPending();
}

function settlePending(text) {
  const chat = state.chat;
  if (!chat || !chat.pending.length) return;
  const t = normText(text);
  const i = chat.pending.findIndex((p) => normText(p.text) === t);
  if (i >= 0) chat.pending.splice(i, 1);
}

function renderPending() {
  const chatEl = $("chat");
  chatEl.querySelectorAll(".msg.pending").forEach((el) => el.remove());
  const chat = state.chat;
  if (!chat || chat.terminal) return;
  const a = agentById(state.selected);
  const working = a && (a.agent_status === "working" || a.agent_status === "blocked");
  // Once the agent is idle, anything still unmatched after a minute was
  // rendered differently (a slash command, say) or not recorded: drop it.
  if (!working) chat.pending = chat.pending.filter((p) => Date.now() - p.at < 60000);
  // Keep them above the activity row and the jump button.
  const before = chatEl.querySelector(".activity") || chatEl.querySelector(".jump-anchor");
  for (const p of chat.pending) {
    const div = document.createElement("div");
    div.className = "msg user pending";
    div.innerHTML = `<div class="bubble">${esc(p.text)}</div>` +
      `<div class="msgtime">${p.sending ? (p.waking ? "starting " + esc(p.waking) + "…" : "sending…") : working ? "queued — the agent picks it up at its next step" : "sent"}</div>`;
    chatEl.insertBefore(div, before);
  }
}

// originChip: the label of a message the user did not write.
function originChip(m) {
  if (m.origin === "agent") {
    const n = String(m.origin_name || "").replace(/\s*\(.*$/, "").trim();
    return "agent" + (n ? " " + n : "");
  }
  return "hub";
}

// renderOriginLine: a hub, relay or agent-sent message as a quiet line that
// opens to its full text.
function renderOriginLine(m) {
  const d = document.createElement("details");
  d.className = "msg sys origin-" + m.origin;
  const one = String(m.text || "").replace(/\s+/g, " ").trim();
  d.innerHTML = `<summary><span class="ochip"></span><span class="otxt"></span></summary><div class="obody"></div>` +
    (m.time ? `<div class="msgtime">${esc(fmtTime(m.time))}</div>` : "");
  d.querySelector(".ochip").textContent = originChip(m);
  d.querySelector(".otxt").textContent = one;
  d.querySelector(".obody").textContent = m.text || "";
  return d;
}

function renderMessage(m) {
  switch (m.kind) {
    case "user": {
      // Text the hub typed (a notice, a relayed answer) or another agent sent
      // is a quiet line with a chip, never the user's bubble. The server
      // decides from its own record (m.origin), not from the text.
      if (m.origin === "hub" || m.origin === "relay" || m.origin === "agent") return renderOriginLine(m);
      const div = document.createElement("div");
      div.className = "msg user";
      div.innerHTML = `<div class="bubble">${esc(m.text)}</div>` +
        (m.time || m.text ? `<div class="msgtime">${m.time ? esc(fmtTime(m.time)) : ""}${m.text ? copyBtnHtml("msg:" + m.id, m.text, "Copy", "Copy message", "cpb-msg") : ""}</div>` : "");
      return div;
    }
    case "assistant": {
      const wrap = document.createDocumentFragment();
      if (m.think) {
        wrap.appendChild(renderThinking(m.think, m.think_ms, "t:" + m.id));
      }
      const div = document.createElement("div");
      div.className = "msg assistant";
      div.innerHTML = `<div class="bubble md">${renderMarkdown(m.text, "a:" + m.id)}</div>` +
        (m.time || m.text ? `<div class="msgtime">${m.time ? esc(fmtTime(m.time)) + (m.model ? " · " + esc(m.model) : "") : ""}${m.text ? copyBtnHtml("msg:" + m.id, m.text, "Copy", "Copy message", "cpb-msg") : ""}</div>` : "");
      wrap.appendChild(div);
      return wrap;
    }
    case "tool": {
      if (isSubagentCard(m)) return renderSubagentCard(m);
      const run = renderToolRun();
      addRunCall(run, m, false);
      return run;
    }
    case "note": {
      const div = document.createElement("div");
      div.className = "note";
      div.textContent = m.note;
      return div;
    }
    case "compaction": {
      const d = document.createElement("details");
      d.className = "compaction";
      d.innerHTML = `<summary class="note">✂ context compacted — tap for summary</summary>` +
        `<div class="note md"></div>`;
      mdOnOpen(d, d.querySelector("div.note"), m.note, "c:" + m.id);
      return d;
    }
    default:
      return document.createTextNode("");
  }
}

async function loadEarlier() {
  const chat = state.chat;
  if (!chat || !chat.more) return;
  chat.skip += 100;
  const chatEl = $("chat");
  const prevHeight = chatEl.scrollHeight;
  try {
    const t = await api(`${pathFor(state.selected)}/transcript?limit=100&skip=${chat.skip}`);
    // Prepend older messages without disturbing what is already rendered.
    const frag = document.createDocumentFragment();
    const ctx = { run: null };
    for (const m of t.messages) {
      if (chat.rendered.has(m.id)) continue;
      chat.rendered.add(m.id);
      appendMessage(frag, m, ctx);
    }
    const earlier = chatEl.querySelector(".load-earlier");
    // A run cut by the page boundary continues in the run already on screen.
    const after = earlier ? earlier.nextElementSibling : chatEl.firstElementChild;
    if (ctx.run && after && after.classList.contains("toolrun")) {
      for (const m of [...ctx.run._calls].reverse()) addRunCall(after, m, true);
      ctx.run.remove();
    }
    chatEl.insertBefore(frag, earlier || jumpEl);
    chat.more = t.more;
    if (!t.more && earlier) earlier.remove();
    chatEl.scrollTop += chatEl.scrollHeight - prevHeight; // keep viewport stable
  } catch (e) {
    chat.skip -= 100;
    toast("could not load earlier messages", true);
  }
}

/* ---------- raw terminal fallback ---------- */

let outputBusy = false;
let outputAbort = null; // cancels the in-flight read when the view changes agent

// resetTerminalView puts the detail pane back to its initial look and drops
// any read in flight. Without it, an agent opened after one that fell back
// to the raw view inherited the hidden chat and the previous agent's text.
function resetTerminalView() {
  if (outputAbort) outputAbort.abort();
  outputAbort = null;
  outputBusy = false;
  $("output").textContent = "";
  $("output").style.display = "none";
  $("btn-copy-screen").hidden = true;
  copySrc.delete("term-screen");
  $("chat").style.display = "";
  $("btn-terminal").hidden = true;
  $("d-mx-term").hidden = true;
  setAutoKeys(false); // the strip was for the previous agent's screen
}

async function refreshOutput(force) {
  if (!state.selected || !(state.chat && state.chat.terminal)) return;
  if (outputBusy && force === true && outputAbort) outputAbort.abort(), outputBusy = false; // a post-send read must not be skipped behind a hung one
  if (outputBusy) return; // the 4s poll must not stack reads behind a slow one
  outputBusy = true;
  const pane = state.selected;
  const ctl = outputAbort = new AbortController();
  try {
    const read = await api(`${pathFor(pane)}/output?lines=400`, { signal: ctl.signal, cache: "no-store" });
    // The user may have switched agents while this was in flight.
    if (state.selected !== pane || !state.chat || !state.chat.terminal) return;
    const el = $("output");
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 60;
    el.textContent = read.text || "(no output)";
    copySrc.set("term-screen", (read.text || "").replace(/\n+$/, "")); // the plain text the hub read, for Copy screen
    setAutoKeys(screenWantsKeys(read.text));
    if (atBottom) el.scrollTop = el.scrollHeight;
  } catch (e) {
    if (e.aborted || state.selected !== pane) return;
    if (e.status === 404) { toast("agent is gone", true); closeDetail(); }
    else toast("read failed: " + e.message, true);
  } finally {
    if (outputAbort === ctl) { outputAbort = null; outputBusy = false; }
  }
}

function startPolling() {
  stopPolling();
  // A chat has no timer: the agent's host says transcript:<id> when the session file grows (onTranscriptChanged).
  // Only a terminal agent's raw screen has no file to watch, so it alone is read on a timer while the agent is
  // active, and for a while after anything is sent (the status can lag a send).
  state.pollTimer = setInterval(() => {
    if (document.hidden || !(state.chat && state.chat.terminal)) return; // resume() refreshes when visible again
    const a = agentById(state.selected);
    if (a && (a.agent_status === "working" || a.agent_status === "blocked" || Date.now() < state.pollUntil)) refreshOutput();
  }, 4000);
}

// onTranscriptChanged: the open agent's session file grew. Read the new messages (append-only; they diff in by
// id), the status line, and the answer card's dialog.
function onTranscriptChanged(id) {
  if (document.hidden || !state.selected || state.selected !== id) return;
  if (state.chat && !state.chat.terminal) { loadChat(false); refreshStatusLine(); }
  answerRefresh();
}

function stopPolling() {
  clearInterval(state.pollTimer);
  state.pollTimer = null;
}

/* ---------- "needs your answer" card ---------- */
//
// Shown while the agent waits on a dialog: herdr reports `blocked` (Pi's
// permission gate, Claude Code's permission prompt, other hook- or
// screen-reported prompts), or the Pi transcript has an unanswered
// ask_user_question call (that dialog does not flip herdr to `blocked`, so
// the status alone would miss it).
//
// The server recognizes the dialog (GET /dialog: question, options, which
// row is highlighted, a content fingerprint) and the card shows one big
// button per option. A tap POSTs /answer with the fingerprint; the server
// re-reads the screen and refuses with 409 if the dialog changed, else
// sends the keys computed from the current highlight. "More keys…" keeps
// the raw key pad and a live screen snapshot as the fallback for dialogs
// it does not recognize. Nothing here ever sends a key without a tap.

// Pad layout: [label, key]. Keys must be in the server whitelist.
const PAD_KEYS = [
  ["↑", "up"], ["↓", "down"], ["←", "left"], ["→", "right"],
  ["Tab", "tab"], ["Space", "space"], ["Esc", "esc"], ["Enter", "enter"],
  ["1", "1"], ["2", "2"], ["3", "3"], ["4", "4"],
];

const answer = {
  on: false,       // the card is shown: the dialog is read again on the agent's changes
  shown: false,
  sig: "",         // last rendered card signature
  pane: null,      // pane the dialog below belongs to
  dialog: null,    // last GET /dialog result (null: none recognized)
  loaded: false,   // a /dialog response has arrived for this pane
  inflight: false, // taps are being sent (answer.queue is not empty)
  queue: [],       // taps already shown on the card, sent one at a time: {action, index, label, want}
  server: null,    // the last dialog the server reported (what a failed tap rolls back to)
  hold: null,      // after a sent tap: {fp, until}: refreshes still showing that dialog are stale
  err: "",         // why the last tap failed (shown on the card until the next tap)
  moreOpen: false, // "More keys…" disclosure state (kept across re-renders)
  snapText: "loading screen…",
};

function needsAnswer(a) {
  if (!a) return false;
  if (a.agent_status === "blocked") return true;
  // Claude's AskUserQuestion does not reliably flip herdr to "blocked" (a
  // finished-looking coordinator sat on a multi-select), so an open question
  // counts whatever the status. A stale one (nothing on screen) is hidden by
  // staleQuestion() once the dialog read comes back empty.
  return !!state.ask;
}

// staleQuestion: the transcript says a question is open, the agent is not
// working or blocked, and no dialog is on its screen (the session was
// killed mid-question). Nothing to answer; the card stays hidden.
function staleQuestion(a) {
  return answer.loaded && !(answer.dialog && answer.dialog.options && answer.dialog.options.length) &&
    a.agent_status !== "blocked" && a.agent_status !== "working";
}

function updateAnswerCard() {
  const el = $("answer");
  const a = agentById(state.selected);
  if (!needsAnswer(a)) {
    if (answer.shown) { el.style.display = "none"; el.innerHTML = ""; }
    answer.shown = false;
    answer.sig = "";
    answer.dialog = null;
    answer.loaded = false;
    answer.pane = null;
    answer.queue = []; answer.inflight = false; answer.hold = null; answer.err = ""; answer.server = null;
    stopAnswerPoll();
    return;
  }
  if (answer.pane !== state.selected) {
    answer.pane = state.selected;
    answer.dialog = null;
    answer.loaded = false;
    answer.queue = []; answer.inflight = false; answer.hold = null; answer.err = ""; answer.server = null;
    answer.moreOpen = false;
    answer.snapText = "loading screen…";
  }
  renderAnswerCard(a);
  el.style.display = staleQuestion(a) ? "none" : "block";
  answer.shown = true;
  startAnswerPoll();
}

// renderAnswerCard re-renders only when what it shows changed, so focus and
// the disclosure state survive SSE updates and polls.
function renderAnswerCard(a) {
  const el = $("answer");
  const d = answer.dialog;
  const sig = JSON.stringify([answer.loaded, d && d.fingerprint, d && d.selected, d && d.insert, d && d.options && d.options.map((o) => (o.checked ? 1 : 0)).join(""),
    answer.queue.map((q) => q.action + q.index), answer.hold && answer.hold.index, answer.err, a.agent_status, a.state_labels, state.ask && state.ask.tool_call_id]);
  // A live note (the auto-block countdown) ticks without re-rendering the card.
  const noteEl = el.querySelector(".ans-note");
  if (noteEl && d && d.note && noteEl.textContent !== d.note) noteEl.textContent = d.note;
  if (answer.shown && sig === answer.sig) return;
  answer.sig = sig;
  el.innerHTML = answerCardHTML(a, d);
  el.querySelectorAll(".pad .btn").forEach((b) =>
    b.addEventListener("click", () => padPress(b.dataset.key, b.textContent, b)));
  el.querySelectorAll("button.opt").forEach((b) =>
    b.addEventListener("click", () => tapAnswer(b.dataset.action, Number(b.dataset.i))));
  const more = el.querySelector("details.ans-more");
  if (more) more.addEventListener("toggle", () => {
    answer.moreOpen = more.open;
    if (more.open) refreshSnapshot();
  });
}

function answerCardHTML(a, d) {
  let html = '<div class="ans-head">Needs your answer</div>';
  const usable = d && d.options && d.options.length;
  if (usable) {
    if (d.header) html += `<span class="ans-chip">${esc(d.header)}</span>`;
    if (d.title) html += `<div class="ans-title">${esc(d.title)}</div>`;
    if (d.detail) html += cpOut(".ans-detail", "Copy", "Copy the details") + `<pre class="ans-detail">${esc(d.detail)}</pre>`;
    if (d.note) html += `<div class="ans-note" role="status">${esc(d.note)}</div>`;
    if (d.question) html += `<div class="ans-q">${esc(d.question)}</div>`;
    const h = dialogHints(d);
    if (h.set) html += `<div class="ans-hint">${esc(h.set)}</div>`;
    html += '<div class="ans-opts">';
    // Taps already made show as chosen at once (pend: the first one still in
    // flight); while a single-shot answer is out, the other options hold still.
    const oneShot = answer.queue.some((q) => q.action !== "toggle") || (answer.hold && answer.hold.action !== "toggle" && answer.hold.fp === d.fingerprint);
    const stateOf = (i, action) => {
      const k = answer.queue.findIndex((q) => q.index === i && (q.action === "toggle") === (action === "toggle"));
      const held = answer.hold && answer.hold.fp === d.fingerprint && answer.hold.index === i && action !== "toggle";
      return (k >= 0 || held ? " chosen" : "") + (k === 0 ? " pend" : "") + (oneShot ? " locked" : "");
    };
    d.options.forEach((o, i) => {
      const cur = i === d.selected ? " cur" : "";
      const desc = o.description ? `<span class="opt-desc">${esc(o.description)}</span>` : "";
      if (o.role === "other") {
        html += `<div class="opt-note">✎ ${esc(o.label)} <span class="opt-desc">${esc(h.other)}</span></div>`;
        return;
      }
      if (o.role === "chat") {
        html += `<div class="opt-note">💬 ${esc(o.label)} <span class="opt-desc">${esc(h.chat)}</span></div>`;
        return;
      }
      if (!d.answerable || d.insert) {
        html += `<div class="opt ro${cur}"><span class="opt-label">${esc(o.label)}</span>${desc}</div>`;
        return;
      }
      if (o.role === "next") {
        // Zero ticks is a valid answer: say so, so "Next" is never a mystery.
        const none = !d.options.some((x) => x.checked);
        const word = o.label === "Submit" ? "Submit" : "Next";
        html += `<button type="button" class="opt submit${cur}${stateOf(i, "submit")}" data-action="submit" data-i="${i}"><span class="opt-label">${word}${none ? " with none selected" : ""}</span></button>`;
        return;
      }
      const box = d.multi ? `<span class="opt-box">${o.checked ? "☑" : "☐"}</span>` : "";
      html += `<button type="button" class="opt${cur}${o.checked ? " checked" : ""}${stateOf(i, d.multi ? "toggle" : "select")}" data-action="${d.multi ? "toggle" : "select"}" data-i="${i}"` +
        `${i === d.selected ? ' aria-current="true"' : ""}>${box}<span class="opt-label">${esc(o.label)}</span>${desc}</button>`;
    });
    html += "</div>";
    if (d.insert) {
      // A text field in vim INSERT mode swallows arrows and Enter. One Esc
      // leaves it; a second would cancel the whole question, so only this
      // button sends it, and only while the field is focused.
      html += '<div class="ans-hint">A text field is focused (INSERT mode), so the options cannot be used yet.</div>' +
        `<button type="button" class="opt submit${stateOf(-1, "reset")}" data-action="reset" data-i="-1"><span class="opt-label">Leave the text field (one Esc)</span></button>`;
    } else if (d.cancel_label) {
      html += `<button type="button" class="opt cancel${stateOf(-1, "cancel")}" data-action="cancel" data-i="-1">${esc(h.cancel)}</button>`;
    }
    if (answer.err) html += `<div class="ans-err" role="alert">${esc(answer.err)}</div>`;
    if (h.after) html += `<div class="ans-hint">${esc(h.after)}</div>`;
  } else if (!answer.loaded) {
    html += '<div class="ans-hint">Reading the dialog…</div>';
  } else {
    const label = (a.state_labels && a.state_labels.blocked) || "";
    html += `<div class="ans-hint">${label ? esc(label) + " — " : ""}the agent is waiting on a dialog this app doesn't recognize. Use the keys below; the screen shows the current highlight.</div>`;
  }
  // An OpenClaw session has no keys to press: its answers go to the gateway.
  if (usable && d.source === "openclaw") {
    if (!d.answerable) html += '<div class="ans-hint">Answer this one in OpenClaw.</div>';
    return html;
  }
  // The key pad and snapshot: primary when nothing usable was recognized,
  // otherwise tucked under "More keys…".
  const open = !usable ? answer.loaded : (answer.moreOpen || !d.answerable);
  html += `<details class="ans-more"${open ? " open" : ""}><summary>More keys…</summary>`;
  html += `<div class="ans-hint">${esc(dialogHints(usable ? d : null).pad)}</div>`;
  html += '<div class="pad">' + PAD_KEYS.map(([label, key]) =>
    `<button type="button" class="btn${key === "esc" ? " warn" : ""}" data-key="${esc(key)}">${esc(label)}</button>`).join("") + "</div>";
  html += cpOut("#answer-snap", "Copy screen", "Copy what the agent's terminal shows") + `<pre class="snap" id="answer-snap">${esc(answer.snapText)}</pre></details>`;
  return html;
}

// dialogHints words the card's help text for the dialog at hand: Pi's
// questionnaire, permission gate and selector, Claude Code's permission
// prompt and AskUserQuestion, or anything else. Where a dialog's keys are
// not pinned down (Claude's multi-question navigation, unknown agents) the
// wording stays neutral rather than guessing.
function dialogHints(d) {
  const kind = d ? d.kind : "";
  const agent = d ? d.agent || "" : "";
  const pi = agent === "pi" || kind.startsWith("pi_");
  const claude = agent === "claude" || kind.startsWith("claude_");
  const h = {
    set: "",
    other: "Free-text answer: type it at the desk, or use More keys….",
    cancel: "Esc · Cancel",
    chat: "",
    after: "",
    pad: "Use the keys below and check the screen: it shows the current highlight.",
  };
  if (!d) return h;
  if (d.questions > 1) {
    h.set = pi
      ? `One of ${d.questions} questions: answering moves to the next one, then a review to submit.`
      : `One of ${d.questions} questions: tap an option here; use More keys… for anything else.`;
  }
  if (d.source === "openclaw") {
    h.cancel = d.cancel_label || "Cancel";
    return h;
  }
  switch (kind) {
    case "pi_gate":
      h.cancel = "Esc · Block";
      h.pad = "↑/↓ choose, Enter selects, Esc blocks.";
      break;
    case "pi_select":
      h.pad = "↑/↓ choose, Enter selects, Esc cancels.";
      break;
    case "pi_question":
      h.cancel = "Esc · Cancel the question";
      h.pad = "↑/↓ move (wraps), Enter picks, Space ticks in multi-select, Tab switches questions, Esc cancels.";
      break;
    case "claude_trust":
      h.cancel = "Esc · Exit Claude";
      h.pad = "↑/↓ choose, Enter confirms, Esc exits Claude.";
      break;
    case "claude_permission":
      h.cancel = "Esc · Tell Claude what to do instead";
      h.pad = "Press an option's number, or ↑/↓ then Enter; Esc cancels.";
      break;
    case "claude_safeguard":
      h.cancel = "Esc · Stop here, on the same model";
      h.pad = "Press an option's number, or ↑/↓ then Enter; Esc stops the turn without switching.";
      break;
    case "claude_question":
      h.cancel = d.multi ? "Esc · Cancel the question (discards answers on every tab)" : "Esc · Cancel";
      h.chat = "ends the question to talk it over; not an answer";
      h.pad = "↑/↓ move, Space ticks, Enter on Next continues; Esc cancels. Check the screen below.";
      break;
    case "confirm":
      h.pad = "Answer with the buttons above; the keys below move or interrupt.";
      break;
    case "ask":
      h.pad = pi
        ? "↑/↓ move (wraps), Enter picks, Space ticks in multi-select, Tab switches questions, Esc cancels."
        : "Check the screen below for the highlight, then use ↑/↓ and Enter; Esc cancels.";
      break;
  }
  if (!d.answerable) {
    h.after = "Tap-to-answer isn't available for this dialog: use More keys… and check the screen.";
  } else if (d.multi) {
    h.after = "Tap options to tick them, then Submit selection.";
  } else if (claude && kind === "claude_question") {
    h.after = "Tap an option; use More keys… for anything else.";
  }
  return h;
}

const KEY_GLYPH = { up: "↑", down: "↓", enter: "Enter", esc: "Esc", space: "Space" };
const ANSWER_HOLD_MS = 3500; // how long a refresh that still shows the old dialog is taken as stale

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// tapAnswer: the tap shows on the card in this frame (a toggled box flips, a
// chosen option takes the chosen look); the request goes out behind it. Taps
// are sent one at a time, each quoting the dialog as the server last showed it,
// so ticking several boxes quickly all land. A single-shot answer (select,
// submit, cancel) locks the card until it is confirmed or rolled back.
function tapAnswer(action, index) {
  const d = answer.dialog;
  const pane = state.selected;
  if (!d || !pane) return;
  if (answer.queue.some((q) => q.action !== "toggle")) return; // an answer is already on its way
  const h = answer.hold;
  if (h && h.action !== "toggle" && h.fp === d.fingerprint && Date.now() < h.until) return; // sent; waiting for the screen
  const o = d.options && d.options[index];
  const op = { action, index, label: o ? o.label : "", want: null };
  if (action === "toggle") {
    if (!o) return;
    o.checked = !o.checked;
    op.want = !!o.checked;
  }
  answer.err = "";
  answer.hold = null;
  answer.queue.push(op);
  answer.inflight = true;
  const a = agentById(pane);
  if (a) renderAnswerCard(a);
  pumpAnswers(pane);
}

async function postAnswer(pane, op, fingerprint) {
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), API_TIMEOUT_MS);
  try {
    const res = await fetch(`${pathFor(pane)}/answer`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ action: op.action, index: op.index, fingerprint }),
      signal: ctl.signal,
    });
    let body = {};
    try { body = await res.json(); } catch {}
    return { res, body };
  } finally {
    clearTimeout(timer);
  }
}

// freshDialog waits (a few tries) for the screen to show a dialog other than
// the one with this fingerprint: the previous tap has to land first.
async function freshDialog(pane, fp) {
  for (let i = 0; i < 6; i++) {
    await sleep(i ? 350 : 200);
    if (state.selected !== pane) return null;
    try {
      const r = await api(`${pathFor(pane)}/dialog`);
      if (r.dialog && r.dialog.fingerprint !== fp) return r.dialog;
      if (!r.dialog) return null;
    } catch { return null; }
  }
  return null;
}

async function pumpAnswers(pane) {
  if (answer.pumping) return;
  answer.pumping = true;
  let fail = "";
  let sentLast = null;
  try {
    while (answer.queue.length && state.selected === pane && answer.pane === pane) {
      const op = answer.queue[0];
      const base = answer.server || answer.dialog;
      let fp = base && base.fingerprint;
      let attempt = 0;
      for (;;) {
        let r;
        try { r = await postAnswer(pane, op, fp); }
        catch (e) { fail = e && e.name === "AbortError" ? "timed out — check the connection" : (e && e.message) || "network error"; break; }
        if (state.selected !== pane) return;
        const { res, body } = r;
        if (res.status === 401) { setUnauthorized(true); fail = UNAUTHORIZED_MSG; break; }
        if (res.ok) { sentLast = { op, fp, keys: body.keys || [] }; break; }
        // A toggle can be sent again against the dialog as it is now, when it is
        // the same question and the box still needs flipping (the previous tap
        // had not landed yet, or two taps raced).
        const nd = body.dialog;
        const retryable = op.action === "toggle" && attempt < 3 && (
          (res.status === 409 && body.code === "dialog_changed" && nd && nd.options && nd.options[op.index] &&
            nd.options[op.index].label === op.label && !!nd.options[op.index].checked !== op.want) ||
          (res.status === 409 && body.code === "duplicate"));
        if (retryable) {
          attempt++;
          if (body.code === "duplicate") { const f = await freshDialog(pane, fp); if (!f) { fail = "already answered"; break; } fp = f.fingerprint; answer.server = f; }
          else { fp = nd.fingerprint; answer.server = nd; }
          continue;
        }
        if (res.status === 409 && body.code === "dialog_changed") { fail = "the question changed — check it again"; if (nd) answer.server = nd; }
        else if (res.status === 409 && body.code === "duplicate") { fail = "already answered"; }
        else if (res.status === 409 && body.code === "no_dialog") { fail = "the dialog is gone"; answer.server = null; answer.gone = true; }
        else { fail = "answer failed: " + (body.message || body.code || res.statusText); if (body.dialog !== undefined) answer.server = body.dialog; }
        break;
      }
      if (fail) break;
      answer.queue.shift();
      if (answer.queue.length) {
        // Next tap: quote the dialog as it is once this one has landed.
        const f = await freshDialog(pane, fp);
        if (!f) { fail = "the question changed — check it again"; break; }
        answer.server = f;
      }
    }
  } finally {
    answer.pumping = false;
  }
  if (state.selected !== pane || answer.pane !== pane) return;
  const a = agentById(pane);
  if (fail) {
    // Roll back to what the server showed, with the reason on the card.
    const gone = answer.gone; answer.gone = false;
    answer.queue = [];
    answer.inflight = false;
    answer.hold = null;
    answer.err = fail;
    toast(fail, true);
    answer.dialog = gone ? null : answer.server ? JSON.parse(JSON.stringify(answer.server)) : answer.dialog;
    if (a) { renderAnswerCard(a); if (gone) { $("answer").style.display = staleQuestion(a) ? "none" : "block"; } }
    setTimeout(refreshDialog, 300);
    return;
  }
  answer.inflight = false;
  if (sentLast) {
    toast("sent " + sentLast.keys.map((k) => KEY_GLYPH[k] || k).join(" "));
    // Until the screen shows something else, a refresh that still has this
    // dialog is the tap not having landed yet, not a rollback.
    answer.hold = { fp: sentLast.fp, index: sentLast.op.index, action: sentLast.op.action, until: Date.now() + ANSWER_HOLD_MS };
    if (a) renderAnswerCard(a); // the spinner stops; the option stays chosen
    for (const ms of [400, 1500, ANSWER_HOLD_MS + 100]) setTimeout(refreshDialog, ms);
    if (answer.moreOpen) setTimeout(refreshSnapshot, 450);
    state.pollUntil = Date.now() + POLL_AFTER_SEND_MS;
    if (state.chat && !state.chat.terminal) setTimeout(() => loadChat(false), 800);
  }
}

const cloneDialog = (d) => (d ? JSON.parse(JSON.stringify(d)) : d);

function setDialog(pane, d) {
  if (state.selected !== pane || answer.pane !== pane) return;
  answer.server = cloneDialog(d);
  // Taps in flight own what the card shows; a refresh that still carries the
  // dialog a tap was sent against has not heard of it yet: neither may undo it.
  if (answer.queue.length) return;
  const h = answer.hold;
  if (h) {
    if (d && d.fingerprint === h.fp && Date.now() < h.until) return;
    answer.hold = null;
  }
  answer.dialog = d;
  answer.loaded = true;
  const a = agentById(pane);
  if (a && needsAnswer(a)) {
    renderAnswerCard(a);
    $("answer").style.display = staleQuestion(a) ? "none" : "block";
  }
}

async function refreshDialog() {
  const pane = state.selected;
  if (!pane || !answer.shown || answer.inflight) return;
  try {
    const res = await api(`${pathFor(pane)}/dialog`);
    if (answer.inflight) return; // an answer started meanwhile; its result wins
    setDialog(pane, res.dialog || null);
  } catch (e) {
    if (e.status === 404) return; // agent gone; the SSE list update closes the view
    setDialog(pane, null); // fall back to the pad
  }
}

async function padPress(key, label, btn) {
  await sendKeys([key], label, btn);
  setTimeout(refreshSnapshot, 350);
  setTimeout(refreshDialog, 400);
}

async function refreshSnapshot() {
  const pane = state.selected;
  if (!pane || !$("answer-snap")) return;
  try {
    const read = await api(`${pathFor(pane)}/output?source=visible`);
    if (state.selected !== pane) return;
    answer.snapText = (read.text || "").replace(/\s+$/, "") || "(blank screen)";
  } catch (e) {
    answer.snapText = "screen read failed: " + e.message;
  }
  const el = $("answer-snap");
  if (!el) return;
  el.textContent = answer.snapText;
  el.scrollTop = el.scrollHeight; // dialogs render at the bottom of the screen
}

// The card reads the dialog when it opens, and again when the agent's record on the stream changes (a dialog
// comes and goes with herdr's status) or its transcript grows (transcript:<id>), and after each key: no timer.
function startAnswerPoll() {
  if (answer.on) return;
  answer.on = true;
  refreshDialog();
  refreshSnapshot();
}

// answerRefresh reads the shown card's dialog again (and the screen under More keys, when that is open).
function answerRefresh() {
  if (!answer.on || document.hidden) return;
  refreshDialog();
  const more = document.querySelector("#answer details.ans-more");
  if (more && more.open) refreshSnapshot();
}

function stopAnswerPoll() {
  answer.on = false;
}

/* ---------- actions ---------- */

// While the agent works and nothing is typed, Send becomes Stop (Esc,
// which interrupts both Pi and Claude Code). Typed text keeps it Send, so
// a prompt can still be queued mid-turn. An open questionnaire has its
// own cancel button in the answer card.
function stopMode() {
  const a = agentById(state.selected);
  return !!a && a.agent_status === "working" && !state.ask && !state.sending &&
    !promptValue().trim();
}

const SEND_ICON = '<svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true">' +
  '<path d="M12 19V5M5.5 11.5 12 5l6.5 6.5" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/></svg>';

function updateSendButton() {
  const btn = $("btn-send");
  const stop = stopMode();
  // The stop glyph is a CSS square (an emoji ⏹ renders inconsistently).
  btn.innerHTML = stop ? '<span class="stop-glyph" aria-hidden="true"></span>' : SEND_ICON;
  btn.classList.toggle("stop", stop);
  btn.setAttribute("aria-label", stop ? "Stop the agent (Esc)" : "Send prompt");
  // While the agent works, a sent prompt waits for its next step.
  const a = agentById(state.selected);
  $("prompt-text").dataset.placeholder = a && a.agent_status === "working" && !state.ask
    ? "Queue a message for its next step…" : "Send a prompt…";
}

// echoInOutput shows a sent prompt in the raw view at once; the next read
// replaces it with what the pane really shows.
function echoInOutput(text) {
  if (!state.chat || !state.chat.terminal) return;
  const el = $("output");
  el.textContent += "\n> " + text;
  el.scrollTop = el.scrollHeight;
}

// refreshView re-fetches the current agent's view from scratch: drops any
// read in flight, reconnects the live stream and reloads chat or output.
function refreshView() {
  if (!state.selected) return;
  const terminal = !!(state.chat && state.chat.terminal);
  if (outputAbort) outputAbort.abort();
  outputAbort = null;
  outputBusy = false;
  state.sending = 0;
  updateSendButton();
  state.retryDelay = 1000;
  connectEvents();
  refreshAgents().catch(() => setConn(false));
  if (terminal) {
    $("output").textContent = "";
    refreshOutput();
  } else {
    loadChat(true).then(refreshStatusLine);
  }
  toast("refreshing…");
}

// sendPrompt: the message leaves the box and shows in the transcript (as
// "sending…") in this frame; the POST goes out behind it, in order, and a
// failure puts the text back in the box with the error. Several messages can
// be typed and sent while earlier ones are still on the wire.
let sendChain = Promise.resolve();

function sendPrompt() {
  const text = promptValue().trim();
  if (!text) return;
  if (hubBlocked()) return; // the text stays in the box
  const cur = agentById(state.selected);
  if (state.ask && cur && cur.agent_status === "working") {
    // herdr only refuses prompts while `blocked`; an open questionnaire
    // reports `working`, and pasted text + Enter would land in the dialog.
    // (The server refuses with 409 dialog_open for any other status when the
    // question is really on screen.)
    toast("answer the question first (or Esc to cancel it)", true);
    return;
  }
  const pane = state.selected;
  let path;
  try { path = pathForSend(pane); } catch (e) { toast("prompt failed: " + e.message, true); return; }
  state.sending++;
  setPromptValue("");
  // Shown before the POST returns: a fast transcript poll may already
  // carry the message, and settling needs the bubble to exist.
  const pending = addPending(text);
  if (pending) pending.sending = true;
  renderPending();
  const terminal = !!(state.chat && state.chat.terminal);
  if (terminal) echoInOutput(text);
  updateSendButton();
  sendChain = sendChain.then(() => postPrompt({ text, pane, path, pending, terminal }));
}

// refusalNote: what a 409 from the prompt route means, said plainly. The
// server's message names the cause (the text in the box, the dialog).
function refusalNote(e) {
  const m = e.message || "";
  if (e.code === "input_busy") return "Not sent: " + m.replace(/^held: /, "");
  if (e.code === "dialog_open") return "Not sent: the agent is waiting at a dialog. Answer it first, or queue the message.";
  if (e.code === "agent_blocked") return "Not sent: the agent says it is waiting for input. Answer it, or queue the message.";
  return "Not sent: " + (m || "the agent refused the message");
}

// refusalActions: "Send anyway" where the server allows it (a held box, an
// unrecognised wait), and "Queue" (delivered when the agent is free).
function refusalActions(e, job) {
  const acts = [];
  const forceable = e.code === "input_busy" || e.code === "agent_blocked" || e.code === "dialog_open";
  if (forceable && e.code !== "dialog_open") acts.push({ label: "Send anyway", fn: () => resendPrompt(job, true) });
  const a = agentById(job.pane);
  if (a) acts.push({ label: "Queue", fn: () => queuePrompt(job, a) });
  return acts;
}

async function resendPrompt(job, force) {
  const { text, pane, path } = job;
  try {
    await api(`${path}/prompt`, { method: "POST", body: JSON.stringify({ text, force }) });
    if (state.selected === pane && promptValue().trim() === text.trim()) setPromptValue("");
    toast("sent");
    state.pollUntil = Date.now() + POLL_AFTER_SEND_MS;
  } catch (e) {
    toast(refusalNote(e) + (e.status === 409 ? "" : " (" + e.message + ")"), true);
  }
}

async function queuePrompt(job, a) {
  try {
    await api("/api/queue", { method: "POST", body: JSON.stringify({ agent: agentId(a), name: a.name || "", text: job.text }) });
    if (state.selected === job.pane && promptValue().trim() === job.text.trim()) setPromptValue("");
    toast("queued: it is sent when the agent is free");
    refreshQueued(true);
  } catch (e) {
    toast("could not queue: " + e.message, true);
  }
}

async function postPrompt(job) {
  const { text, pane, path, pending, terminal } = job;
  try {
    // A stopped worker is started by the send (the hub answers 202 host_waking); the text waits here.
    await apiWake(hostOf(pane), `${path}/prompt`, { method: "POST", body: JSON.stringify({ text }) }, (h) => { if (pending) { pending.waking = h; renderPending(); } });
    if (pending) delete pending.waking;
    if (pending) { pending.sending = false; if (state.selected === pane) renderPending(); }
    state.pollUntil = Date.now() + POLL_AFTER_SEND_MS;
    if (state.selected !== pane) return;
    // The transcript poll picks the message up too.
    if (state.chat && !state.chat.terminal) setTimeout(() => loadChat(false), 800);
    else setTimeout(() => refreshOutput(true), 600);
  } catch (e) {
    if (state.selected === pane) {
      dropPending(pending);
      if (terminal) refreshOutput(true); // replaces the echo with what the pane shows
      // Back in the box, ready to send again (ahead of anything typed since).
      const now = promptValue();
      setPromptValue(now.trim() ? text + "\n" + now : text);
    }
    if (e.code === "session_gone") {
      sessionGoneToast(e, hostOf(pane));
    } else if (e.status === 409 && e.code !== "wake_limit" && e.code !== "needs_confirm" && e.code !== "host_stopped") {
      toastActions(refusalNote(e), refusalActions(e, job), 20000);
    } else {
      toast("prompt failed: " + e.message + (state.selected === pane ? " — your message is back in the box" : ""), true);
    }
  } finally {
    state.sending = Math.max(0, state.sending - 1);
    updateSendButton();
  }
}

/* ---------- images ---------- */
//
// A pasted or picked image is uploaded to the agent's host, which returns
// a file path; the path goes into the prompt, and Claude Code and Pi read
// the image from it. Large images are downscaled first.

const IMAGE_MAX_SIDE = 2000;
const IMAGE_KEEP_BYTES = 2 << 20; // smaller images are sent as they are

async function imageDataURL(file) {
  let blob = file;
  try {
    const bmp = await createImageBitmap(file);
    const scale = Math.min(1, IMAGE_MAX_SIDE / Math.max(bmp.width, bmp.height));
    if (scale < 1 || file.size > IMAGE_KEEP_BYTES || !/^image\/(png|jpeg|gif|webp)$/.test(file.type)) {
      const c = document.createElement("canvas");
      c.width = Math.round(bmp.width * scale);
      c.height = Math.round(bmp.height * scale);
      c.getContext("2d").drawImage(bmp, 0, 0, c.width, c.height);
      blob = await new Promise((res) => c.toBlob(res, "image/jpeg", 0.9)) || file;
    }
    bmp.close && bmp.close();
  } catch {} // undecodable here: let the server judge the original
  return new Promise((res, rej) => {
    const r = new FileReader();
    r.onload = () => res(r.result);
    r.onerror = () => rej(r.error || new Error("could not read image"));
    r.readAsDataURL(blob);
  });
}

/* ---------- composer ---------- */
//
// The prompt box is a contenteditable <div>: iOS offers Paste for an
// image-only clipboard (a screenshot) only on rich editors, never on a
// <textarea>. Its content is kept plain text: pastes and drops insert
// text only, and images become uploads.

function promptValue() {
  // innerText maps <div>/<br> line breaks to "\n"; NBSPs from editing
  // become plain spaces.
  return $("prompt-text").innerText.replace(/\u00a0/g, " ").replace(/\n$/, "");
}

function setPromptValue(s) {
  $("prompt-text").textContent = s;
  updateSendButton();
}

// selectionInComposer reports whether the caret is in the composer.
function selectionInComposer() {
  const sel = window.getSelection();
  return !!sel && sel.rangeCount > 0 && $("prompt-text").contains(sel.anchorNode);
}

// insertPlain inserts text at the caret (as typing would, so undo works),
// or appends it when the caret is elsewhere.
function insertPlain(text) {
  const el = $("prompt-text");
  if (!selectionInComposer()) {
    el.focus();
    const r = document.createRange();
    r.selectNodeContents(el);
    r.collapse(false);
    const sel = window.getSelection();
    sel.removeAllRanges();
    sel.addRange(r);
  }
  if (!document.execCommand("insertText", false, text)) {
    const sel = window.getSelection();
    const r = sel.getRangeAt(0);
    r.deleteContents();
    const node = document.createTextNode(text);
    r.insertNode(node);
    r.setStartAfter(node);
    r.collapse(true);
    sel.removeAllRanges();
    sel.addRange(r);
  }
  normalizeComposer();
  updateSendButton();
}

// normalizeComposer keeps the composer plain: no stray markup (an image
// a browser inserted on its own), and truly empty when blank so the
// placeholder shows.
function normalizeComposer() {
  const el = $("prompt-text");
  if (el.querySelector("img, picture, video, iframe, object, embed, svg, a, table")) {
    el.textContent = promptValue();
  }
  if (!el.textContent && el.innerHTML) el.innerHTML = "";
}

// textBeforeCaret is the composer text up to the caret (all of it when
// the caret is elsewhere, since insertPlain then appends).
function textBeforeCaret() {
  if (!selectionInComposer()) return promptValue();
  const el = $("prompt-text");
  const at = window.getSelection().getRangeAt(0);
  const r = document.createRange();
  r.selectNodeContents(el);
  r.setEnd(at.startContainer, at.startOffset);
  return r.toString();
}

// insertPromptText inserts a word (an image path) with spaces around it.
function insertPromptText(text) {
  const before = textBeforeCaret();
  insertPlain((before && !/\s$/.test(before) ? " " : "") + text + " ");
}

// imageFiles collects image files from a paste/drop DataTransfer.
function imageFiles(dt) {
  if (!dt) return [];
  const files = [...(dt.files || [])].filter((f) => f.type.startsWith("image/"));
  if (!files.length) {
    for (const it of dt.items || []) {
      if (it.kind === "file" && it.type.startsWith("image/")) {
        const f = it.getAsFile();
        if (f) files.push(f);
      }
    }
  }
  return files;
}

function onComposerPaste(ev) {
  ev.preventDefault(); // never let rich content in
  const images = imageFiles(ev.clipboardData);
  if (images.length) { attachImages(images); return; }
  const text = ev.clipboardData ? ev.clipboardData.getData("text/plain") : "";
  if (text) insertPlain(text);
}

function onComposerDrop(ev) {
  ev.preventDefault();
  const images = imageFiles(ev.dataTransfer);
  if (images.length) { attachImages(images); return; }
  const text = ev.dataTransfer ? ev.dataTransfer.getData("text/plain") : "";
  if (text) insertPlain(text);
}

// The + menu: "Paste image" reads the clipboard (iOS then shows its own
// Paste bubble), "Choose photo…" opens the picker. Both run straight from
// a tap, which both APIs require.
function toggleAttachMenu(show) {
  const m = $("attach-menu");
  m.hidden = show === undefined ? !m.hidden : !show;
  $("btn-attach").setAttribute("aria-expanded", String(!m.hidden));
}

// The Keys… pad: raw keys for screens the app does not recognize. Ctrl+C
// is here, not in plain sight: Stop (Esc) is the way to interrupt, and two
// Ctrl+C presses exit Claude Code.
const KEYPAD_KEYS = [...PAD_KEYS.slice(0, 8), ["Ctrl+C", "ctrl+c"], ...PAD_KEYS.slice(8, 11)];

function toggleKeypad(show) {
  const pad = $("keypad");
  if (!pad.firstChild) {
    pad.innerHTML = KEYPAD_KEYS.map(([label, key]) =>
      `<button type="button" class="btn${key === "esc" ? " warn" : key === "ctrl+c" ? " danger" : ""}" data-key="${esc(key)}">${esc(label)}</button>`).join("");
  }
  if (show === undefined && !pad.hidden && pad.classList.contains("auto")) {
    // The automatic Esc/Enter strip is showing: Keys… widens it to the full pad.
    pad.classList.remove("auto");
    pad.dataset.manual = "1";
    return;
  }
  pad.hidden = show === undefined ? !pad.hidden : !show;
  pad.classList.remove("auto");
  if (pad.hidden) delete pad.dataset.manual; else pad.dataset.manual = "1";
}

// A screen that ends in a prompt-like footer ("enter to select · esc to
// cancel", "(y/n)", "Trust project folder?") is waiting for a key even when
// no dialog was recognised and the agent reads idle: show a compact
// ↑ ↓ Esc Enter strip without anyone having to find Keys….
const KEY_FOOTER = /(\benter\b[^\n]{0,24}\b(select|confirm|accept|submit|continue)|\besc(ape)?\b[^\n]{0,24}\b(cancel|close|back|dismiss|exit)|\(y\/n\)|\[y\/n\]|\btrust\b[^\n]{0,40}\?|press (enter|any key)|↑\/↓|↑↓)/i;
function screenWantsKeys(text) {
  const tail = String(text || "").split("\n").filter((l) => l.trim()).slice(-8).join("\n");
  return KEY_FOOTER.test(tail);
}
function setAutoKeys(on) {
  const pad = $("keypad");
  // An OpenClaw session has no screen: its approvals and questions are the answer card.
  if (agentById(state.selected)?.agent === "openclaw") on = false;
  if (pad.dataset.manual) return; // the user opened the full pad themselves
  if (on) toggleKeypad(true), delete pad.dataset.manual, pad.classList.add("auto");
  else if (pad.classList.contains("auto")) { pad.hidden = true; pad.classList.remove("auto"); }
}

function pasteImageFromClipboard() {
  toggleAttachMenu(false);
  if (!navigator.clipboard || !navigator.clipboard.read) {
    toast("this browser cannot read images from the clipboard — use Choose photo", true);
    return;
  }
  navigator.clipboard.read().then(async (items) => {
    for (const item of items) {
      const type = item.types.find((t) => t.startsWith("image/"));
      if (type) {
        const blob = await item.getType(type);
        await attachImages([new File([blob], "pasted." + type.split("/")[1], { type })]);
        return;
      }
    }
    toast("no image on the clipboard", true);
  }).catch((e) => {
    if (e && e.name === "NotAllowedError") return; // the Paste bubble was dismissed
    toast("could not read the clipboard: " + (e && e.message || e), true);
  });
}

async function attachImages(files) {
  const images = [...files].filter((f) => f && f.type && f.type.startsWith("image/"));
  if (!images.length || !state.selected) return false;
  const pane = state.selected;
  for (const f of images) {
    toast("uploading image…");
    try {
      const data = await imageDataURL(f);
      const r = await api(`${pathFor(pane)}/image`, { method: "POST", body: JSON.stringify({ data }) });
      if (state.selected !== pane) return true;
      insertPromptText(r.path);
      toast("image attached");
    } catch (e) {
      toast("image upload failed: " + e.message, true);
    }
  }
  return true;
}

async function sendKeys(keys, label, btn) {
  if (hubBlocked()) return;
  flash(btn);
  toast(label + "…"); // the tap is taken now; the confirmation replaces this
  try {
    await api(`${pathFor(state.selected)}/keys`, {
      method: "POST",
      body: JSON.stringify({ keys }),
    });
    toast(label + " sent");
    state.pollUntil = Date.now() + POLL_AFTER_SEND_MS;
    if (state.chat && !state.chat.terminal) setTimeout(() => loadChat(false), 800);
    else setTimeout(() => refreshOutput(true), 500);
  } catch (e) {
    toast(label + " failed: " + e.message, true);
  }
}

/* ---------- "changed": one event per store ---------- */
//
// The hub says which store has new data (changed{kind} on the stream, issue #143), and the screen that shows it
// reads it again: ledger, todos, pages, parked, releases, usage, transcript:<agent id> (the open chat) and
// job:<id> (a job a screen follows). No screen polls for its data. One slow safety read covers an event lost on
// the way, and a reconnect (or coming back from the background) reads everything that is open.
const SAFETY_MS = 60000;

function changed(kind) {
  // In the background nothing is drawn: read it all when the app is back (resume()).
  if (document.hidden) { state.streamDropped = true; return; }
  if (kind.startsWith("transcript:")) return onTranscriptChanged(kind.slice("transcript:".length));
  if (kind === "job:provision-hosts") { if (prs.route || launch.open) loadProvHosts(false); return; } // the hub dropped its copy
  if (kind.startsWith("job:")) return jobChanged(kind.slice("job:".length));
  switch (kind) {
    case "ledger": loadLedger(); loadArchived(); boardSoon(); return; // Archived is the ledger's
    case "todos": loadTodos(); boardSoon(); return;
    case "pages": if (pgs.route || (window.SP && window.SP.pagesShown())) pagesLoad(); return; // the side panel's Pages tab follows new versions
    case "parked": loadParked(); return;
    case "releases": if (relWanted()) loadReleases(false); return;
    case "usage":
      if (uchip.inflight) afterInflight(uchip, () => { uchip.at = 0; return loadUsageChips(); });
      else { uchip.at = 0; loadUsageChips(); }
      // Not while the price editor is open: the redraw would clear what is typed there (it reads again on Save).
      if (us.route && !($("us-pricedet") && $("us-pricedet").open)) usageLoad();
      return;
  }
}

// boardSoon reads the Status board (the ledger, the to-dos and what the hub did) again where it is on screen.
function boardSoon() { board.at = 0; renderStatus(); }

// afterInflight: a read asked for while one is in flight runs once that one ends, because the one in flight may
// have left before the change its caller (a "changed" event, or a write that awaits the new state) wants to see.
// Callers meanwhile share it. The loaders guarded by an inflight flag use it.
function afterInflight(st, load) {
  if (!st.next) st.next = (async () => { while (st.inflight) await new Promise((r) => setTimeout(r, 50)); st.next = null; return load(); })();
  return st.next;
}

// changedAll reads everything an open screen shows: after a reconnect, back from the background, and as the
// safety poll.
function changedAll() {
  for (const k of ["ledger", "todos", "pages", "parked", "releases", "usage"]) changed(k);
  if (state.selected) onTranscriptChanged(state.selected);
  jobsCatchUp();
}

function startSafetyPoll() {
  if (state.safety) return;
  state.safety = setInterval(() => {
    if (document.hidden) return;
    changedAll();
    if (prs.route) peersLoadAll(); // the provisioner's nodes and each host's settings have no kind of their own
  }, pollMs(SAFETY_MS, SAFETY_MS)); // the same in browser tests: they check that screens follow the events
}

// One job-status helper for every job a screen follows (a host's create, start, stop and destroy, a sign-in,
// the hub's book of host starts): the hub says job:<id> when one moves, and the screen's read runs then, after a
// reconnect and on the safety poll. No job has a timer of its own.
const jobWatch = new Map(); // job id -> read
function watchJob(id, read) {
  if (!id) return;
  const had = jobWatch.has(id);
  jobWatch.set(id, read);
  if (!had) read(); // what moved between the start and now
}
function unwatchJob(id) { jobWatch.delete(id); }
function jobChanged(id) { const read = jobWatch.get(id); if (read) read(); }
function jobsCatchUp() { for (const read of new Set(jobWatch.values())) read(); }

/* ---------- live updates (SSE) ---------- */

const STALE_MS = 45000;

function setConn(ok) {
  const dot = $("conn-list");
  dot.classList.toggle("ok", ok);
  dot.setAttribute("role", "status");
  dot.setAttribute("aria-label", ok ? "Live" : navigator.onLine === false ? "Offline" : "Not connected to the hub");
  if (ok) hubUp(); else hubDown();
}

function scheduleReconnect() {
  if (state.retryTimer) return; // no duplicate timers
  const delay = state.retryDelay;
  state.retryDelay = Math.min(delay * 2, 30000);
  state.retryTimer = setTimeout(() => { state.retryTimer = null; connectEvents(); }, delay);
}

function refreshAgents() {
  return api("/api/agents")
    .then((d) => {
      state.unauthorized = false;
      setAgents(d);
      peersHostsChanged();
      renderList();
      if (state.selected) renderDetail();
      applyPendingRoute();
      scheduleLedger();
    });
}

function connectEvents() {
  clearTimeout(state.retryTimer);
  state.retryTimer = null;
  if (state.es) { state.es.onopen = state.es.onerror = null; state.es.close(); }
  const url = "/api/events";
  const es = new EventSource(url);
  state.es = es;
  state.lastEventAt = Date.now();

  const alive = () => { state.lastEventAt = Date.now(); state.retryDelay = 1000; setConn(true); };
  es.addEventListener("agents", (ev) => {
    alive();
    const data = JSON.parse(ev.data);
    noteVersion(data.version);
    state.unauthorized = false;
    setAgents(data);
    peersHostsChanged();
    renderList();
    scheduleLedger();
    // A host's version moved (an upgrade, a restart): the Releases view shows every host's.
    const vers = JSON.stringify((data.hosts || []).map((h) => [h.name, h.version || "", h.status]));
    if (vers !== state.hostVers) { const first = state.hostVers === undefined; state.hostVers = vers; if (!first) changed("releases"); }
    if (state.selected) {
      const a = agentById(state.selected);
      const prev = state.lastStatus;
      state.lastStatus = a ? a.agent_status : null;
      // The answer card's dialog comes and goes with the agent's own record (the hub sends it only when it changed).
      const rev = a ? JSON.stringify(a) : "";
      if (rev !== state.lastRev) { state.lastRev = rev; answerRefresh(); }
      // When the viewed agent settles (working/blocked -> anything else),
      // the 4s transcript poll stops — fetch once more so the final
      // messages are not left behind.
      const wasActive = prev === "working" || prev === "blocked";
      const isActive = a && (a.agent_status === "working" || a.agent_status === "blocked");
      if (a && prev !== a.agent_status && state.chat && state.chat.terminal && state.chat.auto) retryTranscript();
      if (a && wasActive && !isActive && state.chat) {
        if (state.chat.terminal) refreshOutput();
        else loadChat(false);
      }
      renderDetail();
    }
    applyPendingRoute();
  });
  // The server's heartbeat, every 15 s: it only proves the stream is alive. What changed comes as "changed".
  es.addEventListener("ping", alive);
  // The hub names a store with new data (ledger, todos, pages, parked, releases, usage, transcript:<id>,
  // job:<id>) and the screen that shows it reads it again: no screen polls for it (issue #143).
  es.addEventListener("changed", (ev) => {
    alive();
    let kind = "";
    try { kind = JSON.parse(ev.data).kind || ""; } catch { return; }
    changed(kind);
  });
  es.addEventListener("resync", () => {
    // The server's herdr stream was interrupted; refetch authoritative state.
    state.lastEventAt = Date.now();
    refreshAgents().catch(agentsFailed);
  });
  es.onopen = () => {
    alive();
    // Back after a drop: "changed" events sent meanwhile are lost, so every open screen reads its data again.
    if (state.streamDropped) { state.streamDropped = false; changedAll(); }
  };
  es.onerror = () => {
    // Take over reconnecting so we control backoff and never stack streams.
    agentsFailed(null);
    state.streamDropped = true;
    es.onopen = es.onerror = null;
    es.close();
    if (state.es === es) scheduleReconnect();
    // An EventSource cannot see why it failed: one look tells a signed-out session from a network drop.
    fetch("/api/agents").then((r) => { if (r.status === 401) setUnauthorized(true); }).catch(() => {});
  };
}

// Liveness is the last event of any kind: the server's ping (every 15 s) is an SSE event, so a stream that has
// said nothing for STALE_MS is dead even if the socket looks open, and is recycled (the server sends a fresh
// snapshot on connect, and the reconnect makes every open screen catch up). No fetch: pings already prove the
// hub is there.
function startWatchdog() {
  if (state.watchdog) return;
  state.watchdog = setInterval(() => {
    if (document.hidden) return;
    if (Date.now() - state.lastEventAt > STALE_MS) { setConn(false); state.streamDropped = true; connectEvents(); }
  }, 15000);
}

// suspendEvents closes the stream when the page is hidden for good or put
// in the back/forward cache. Chrome keeps a cached page's EventSource open,
// and each one pins one of the browser's six HTTP/1.1 connections to this
// origin: a few cached copies of the app starve every later request (the
// chat stays empty, keys never send). pageshow -> resume() reconnects.
function suspendEvents() {
  clearTimeout(state.retryTimer);
  state.retryTimer = null;
  if (state.es) { state.es.onopen = state.es.onerror = null; state.es.close(); state.es = null; }
}

let resumeAt = 0;
function resume() {
  if (document.hidden) return;
  const now = Date.now();
  if (now - resumeAt < 500) return; // visibilitychange + pageshow + online often fire together
  resumeAt = now;
  state.retryDelay = 1000;
  state.streamDropped = true; // what changed while the app was away: every open screen reads it on open
  connectEvents();
  refreshAgents().catch(agentsFailed);
  if (state.selected) {
    // A read begun before the app was backgrounded may never settle (iOS
    // drops its socket without failing the fetch); do not wait for it.
    if (outputAbort) outputAbort.abort();
    outputAbort = null;
    outputBusy = false;
    if (state.chat && state.chat.terminal) refreshOutput();
    else loadChat(!state.chat);
  }
}

/* ---------- presence (foreground suppression) ---------- */
//
// Tell the server which agent is on screen so it does not push a
// notification for it. Reports expire on the server (45s), so they are
// refreshed while visible; a hidden page or closed chat clears them.

const presence = {
  id: (crypto.randomUUID ? crypto.randomUUID() : String(Math.random()).slice(2)),
  last: "",
  timer: null,
};

function reportPresence(force = false, gone = false) {
  const pane = gone ? "" : (state.selected || "");
  const visible = !!pane && !document.hidden;
  const sig = visible ? pane : "";
  if (!force && sig === presence.last) return;
  presence.last = sig;
  fetch("/api/push/presence", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ client: presence.id, pane, visible }),
    keepalive: true, // survive the page being hidden or closed
  }).catch(() => { presence.last = "?"; }); // retry on the next tick
  clearInterval(presence.timer);
  presence.timer = visible ? setInterval(() => reportPresence(true), 15000) : null;
  if (visible) clearNotifications(pane);
}

// clearNotifications closes an agent's notification once its chat is
// open: the server holds further ones until then, so the tray then shows
// only agents still waiting on you. Notifications are tagged with the
// same agent ID the presence report carries.
function clearNotifications(tag) {
  if (!("serviceWorker" in navigator)) return;
  navigator.serviceWorker.getRegistration()
    .then((reg) => reg && reg.getNotifications({ tag }))
    .then((list) => { for (const n of list || []) n.close(); })
    .catch(() => {});
}

/* ---------- "Chat about this": pick the agent ---------- */
//
// A sheet over the Page: the host, the agent kind and (optionally) the model
// of the helper. A kind with no read-only mode (pi) is marked, and picking it
// shows what that means; "Start anyway" then sends allow_writable. The one
// tap on Chat is unchanged (the host's default); it opens this sheet only when
// that default has no read-only mode.

const cp = { open: false, page: "", fresh: false, host: "", kind: "", model: "", info: null, cat: null, seq: 0 };

function cpHost() { return ((cp.info && cp.info.hosts) || []).find((h) => h.name === cp.host) || null; }
function cpKindRO(kind) { const h = cpHost(); const k = h && h.kinds.find((x) => x.kind === kind); return !k || !!k.read_only; }

function openChatPick(pageId, fresh) {
  if (!pageId || cp.open || pgs.chatBusy) return;
  Object.assign(cp, { open: true, page: pageId, fresh: !!fresh, info: null, cat: null, model: "", host: "", kind: "" });
  history.pushState({ chatpick: true }, "", location.href);
  $("chatpick").hidden = false;
  document.body.classList.add("sheet-open");
  $("cp-status").textContent = "";
  renderChatPick();
  $("cp-close").focus();
  const seq = ++cp.seq;
  api("/api/pages/" + encodeURIComponent(pageId) + "/chat-options").then((o) => o || {}, () => ({ hosts: [] })).then((o) => {
    if (seq !== cp.seq || !cp.open) return;
    pgsChatInfo.set(pageId, o);
    cp.info = o;
    const hosts = (o.hosts || []).filter((h) => h.ok);
    const h = hosts.find((x) => x.name === o.host) || hosts[0];
    if (h) { cp.host = h.name; cp.kind = h.kinds.some((k) => k.kind === (o.kind || h.default_kind)) ? (o.kind || h.default_kind) : h.kinds[0].kind; }
    cpKindChosen();
  });
}

function cpKindChosen() {
  cp.model = "";
  cp.cat = null;
  const h = cpHost();
  const seq = ++cp.seq;
  if (h && cp.kind && (h.model_kinds || []).includes(cp.kind)) {
    cp.cat = { loading: true };
    api(modelsBase(h.local ? null : h.name) + "?kind=" + encodeURIComponent(cp.kind))
      .then((d) => (d.catalogs || [])[0] || { error: "the host sent no model list" }, (e) => ({ error: e.message }))
      .then((cat) => { if (seq === cp.seq && cp.open) { cp.cat = cat; renderChatPick(); } });
  }
  renderChatPick();
}

function hideChatPick() {
  cp.open = false;
  cp.seq++;
  $("chatpick").hidden = true;
  document.body.classList.remove("sheet-open");
  maybeReload();
}
function closeChatPick() {
  if ($("chatpick").classList.contains("busy")) return;
  if (history.state && history.state.chatpick) history.back();
  else hideChatPick();
}
function syncChatPick() {
  if (cp.open && !(history.state && history.state.chatpick)) hideChatPick();
}

function renderChatPick() {
  const info = cp.info;
  const h = cpHost();
  const hosts = ((info && info.hosts) || []);
  const ex = info && info.existing;
  $("cp-note").textContent = !info ? "Loading the choices…"
    : !hosts.some((x) => x.ok) ? "No host can start an agent right now."
    : ex && !cp.fresh ? `This Page already has a chat (${ex.name}). Starting one here replaces it; the old helper is left running.`
    : "The helper reads this Page and talks it over with you, in a scratch folder, not in your code.";
  const live = hosts.filter((x) => x.ok);
  $("cp-hostblock").hidden = live.length < 2;
  $("cp-hosts").innerHTML = hosts.map((x) =>
    `<button type="button" class="hf-chip${x.ok ? "" : " down"}" data-host="${esc(x.name)}" aria-pressed="${x.name === cp.host}"${x.ok ? "" : ` disabled title="${escAttr(x.reason || "")}"`}>${esc(x.name)}</button>`).join("");
  $("cp-kinds").innerHTML = h ? h.kinds.map((k) =>
    `<button type="button" class="hf-chip${k.read_only ? "" : " cp-rw"}" data-kind="${esc(k.kind)}" aria-pressed="${k.kind === cp.kind}">${esc(k.kind)}<small>${k.read_only ? "read-only" : "no read-only mode"}</small></button>`).join("") : "";
  const mb = $("cp-modelblock");
  const cat = cp.cat;
  mb.hidden = !cat;
  if (cat) {
    const sel = $("cp-model");
    const models = (cat.models || []);
    sel.innerHTML = `<option value="">${cat.loading ? "Loading…" : "Default" + (cat.default ? ` (${esc(cat.default)})` : "")}</option>` +
      models.map((m) => `<option value="${escAttr(m.id)}"${m.id === cp.model ? " selected" : ""}>${esc(m.id)}</option>`).join("");
    sel.value = cp.model;
  }
  const rw = !!h && !!cp.kind && !cpKindRO(cp.kind);
  const warn = $("cp-warn");
  warn.hidden = !rw;
  if (rw) warn.innerHTML = `<b>${esc(cp.kind)} has no read-only mode.</b> This helper can change files and run commands on ${esc(h.name)}. It starts in a scratch folder, not in your code. Start it anyway?`;
  const go = $("cp-go");
  go.textContent = rw ? "Start anyway" : (ex && !cp.fresh) || cp.fresh ? "Start a new chat" : "Start chat";
  go.classList.toggle("warn", rw);
  go.disabled = !h || !cp.kind || $("chatpick").classList.contains("busy");
}

async function submitChatPick() {
  const h = cpHost();
  if (!h || !cp.kind || $("chatpick").classList.contains("busy")) return;
  const pick = { host: h.name, kind: cp.kind };
  if (cp.model) pick.model = cp.model;
  if (!cpKindRO(cp.kind)) pick.allow_writable = true;
  const ex = cp.info && cp.info.existing;
  const page = cp.page;
  const fresh = cp.fresh || !!ex;
  hideChatPick();
  if (history.state && history.state.chatpick) history.replaceState(null, "", location.href); // the sheet's entry is spent
  await pagesChat(fresh, page, pick);
}

function initChatPick() {
  $("cp-close").addEventListener("click", closeChatPick);
  $("chatpick").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.preventDefault(); closeChatPick(); } });
  $("cp-hosts").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-host]");
    if (!b || b.disabled) return;
    cp.host = b.dataset.host;
    const h = cpHost();
    if (!h.kinds.some((k) => k.kind === cp.kind)) cp.kind = h.default_kind || h.kinds[0].kind;
    cpKindChosen();
  });
  $("cp-kinds").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-kind]");
    if (b) { cp.kind = b.dataset.kind; cpKindChosen(); }
  });
  $("cp-model").addEventListener("change", () => { cp.model = $("cp-model").value; });
  $("cp-go").addEventListener("click", submitChatPick);
}

/* ---------- switching a running agent's model ---------- */
//
// "Switch model…" in the agent's menu opens the same list. The server types
// the agent's own slash command (claude: /model, pi: /model and /thinking),
// so the agent must be idle; for a worker the ledger then shows the new model.

const SWITCH_KINDS = ["pi", "claude"];
const sw = { open: false, id: null, kind: null, host: null, cat: null, model: "", thinking: "", q: "", busy: false, seq: 0 };

function switchable(a) { return !!a && SWITCH_KINDS.includes(a.agent); }

function openSwitch() {
  const a = agentById(state.selected);
  toggleDetailMenu(false);
  if (!switchable(a) || sw.open) return;
  Object.assign(sw, { open: true, id: state.selected, kind: a.agent, host: a.host || state.localHost, cat: { loading: true }, model: "", thinking: "", q: "", busy: false });
  const seq = ++sw.seq;
  history.pushState({ switch: true }, "", location.href);
  $("sw-q").value = "";
  $("switch").hidden = false;
  document.body.classList.add("sheet-open");
  renderSwitch();
  $("sw-close").focus();
  api(modelsBase(sw.host) + "?kind=" + encodeURIComponent(sw.kind))
    .then((d) => (d.catalogs || [])[0] || { error: "the host sent no model list" }, (e) => ({ error: e.message }))
    .then((cat) => { if (seq === sw.seq) { sw.cat = cat; renderSwitch(); } });
}

function hideSwitch() {
  sw.open = false;
  sw.seq++;
  $("switch").hidden = true;
  document.body.classList.remove("sheet-open");
  maybeReload();
}

function closeSwitch() {
  if (sw.busy) return;
  if (history.state && history.state.switch) history.back();
  else hideSwitch();
}

function syncSwitch() {
  if (sw.open && !(history.state && history.state.switch)) hideSwitch();
}

function renderSwitch() {
  const a = agentById(sw.id);
  const idle = !!a && a.agent_status === "idle";
  const name = a ? (a.name || a.pane_id) : "this agent";
  $("sw-title").textContent = "Switch model";
  $("sw-note").textContent = !a ? "The agent is gone."
    : idle ? `${name} is idle. It switches by running its own /model command.`
    : `${name} is ${a.agent_status}: switch its model when it is idle.`;
  if (sw.cat && sw.cat.error) $("sw-note").textContent += ` Could not list models (${sw.cat.error}); you can still type a name.`;
  fillModelList($("sw-list"), sw.cat, sw.q, sw.model, false);
  const pi = sw.kind === "pi";
  $("sw-thinking").hidden = !pi;
  if (pi) {
    $("sw-think-chips").innerHTML = ((sw.cat && sw.cat.thinking_levels) || THINKING_LEVELS).map((l) =>
      `<button type="button" class="hf-chip" data-think="${esc(l)}" aria-pressed="${l === sw.thinking}">${esc(l)}</button>`).join("");
  }
  const what = [sw.model, pi && sw.thinking ? `thinking ${sw.thinking}` : ""].filter(Boolean).join(", ");
  $("sw-go").textContent = what ? `Switch to ${what}` : "Switch";
  $("sw-go").disabled = sw.busy || !idle || !(sw.model || sw.thinking);
}

async function submitSwitch() {
  if (sw.busy || !(sw.model || sw.thinking)) return;
  const id = sw.id;
  const body = {};
  if (sw.model) body.model = sw.model;
  if (sw.kind === "pi" && sw.thinking) body.thinking = sw.thinking;
  sw.busy = true;
  $("switch").classList.add("busy");
  $("sw-status").textContent = "Sending the switch to the agent…";
  renderSwitch();
  try {
    await api(`${pathFor(id)}/model`, { method: "POST", body: JSON.stringify(body) });
  } catch (e) {
    toast(e.message, true);
    return;
  } finally {
    sw.busy = false;
    $("switch").classList.remove("busy");
    $("sw-status").textContent = "";
    renderSwitch();
  }
  toast(`Switched to ${[body.model, body.thinking && "thinking " + body.thinking].filter(Boolean).join(", ")}`);
  closeSwitch(); // pops the sheet's history entry; the chat stays open under it
  ledger.loadedAt = 0;
  loadLedger();
}

/* ---------- wiring ---------- */

/* ---------- saved state: the lists (see "Saved state" above) ---------- */

// agents: what the list draws, and the hosts with it. Long strings (a blocked reason) are cut to 300 characters.
cacheItem("agents", {
  src: agentsSrc,
  get: () => (state.agents.length ? { agents: cacheCut(state.agents, 300), hosts: cacheCut(state.hosts, 300) } : null),
  put: (d) => {
    if (!d || !Array.isArray(d.agents) || !d.agents.length) return false;
    state.agents = d.agents;
    for (const a of state.agents) if (!AGENT_STATUSES.has(a.agent_status)) a.agent_status = "unknown";
    if (Array.isArray(d.hosts)) {
      state.hosts = d.hosts;
      const local = d.hosts.find((h) => h.local);
      state.localHost = local ? local.name : null;
    }
  },
  drop: () => { state.agents = []; state.hosts = []; state.localHost = null; },
});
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

/* ---------- new deploys ---------- */
//
// An installed iOS app stays in memory across server deploys, so an old
// copy of the app's scripts would keep talking to a newer API. The server reports its build
// version (a hash of these assets) in X-App-Version on /api responses and
// in each "agents" event. The first version seen is the one this page was
// loaded with; a different one later means a deploy, and the page reloads:
// right away when nothing is in progress, otherwise via a banner (or on
// the next return to the list). Each version gets at most one automatic
// reload per tab session, so a server that keeps changing cannot loop us.

const ver = { loaded: null, pending: null };
const RELOADED_KEY = "herdr-reloaded-for";

function noteVersion(v) {
  if (!v) return;
  if (!ver.loaded) { ver.loaded = v; return; }
  if (v === ver.loaded) return; // e.g. rolled back before we reloaded
  if (v === ver.pending) return;
  ver.pending = v;
  maybeReload();
}

// busy: the user is reading an agent or something would be lost.
function busy() {
  return !!state.selected || state.sending || answer.inflight || !!promptValue().trim() || launch.open || review.open || sw.open || cp.open;
}

function maybeReload() {
  if (!ver.pending) return;
  if (!busy() && reloadOnce(ver.pending)) return;
  const b = $("update-banner");
  if (b) b.hidden = false;
}

function reloadOnce(v) {
  try {
    const done = JSON.parse(sessionStorage.getItem(RELOADED_KEY) || "[]");
    if (done.includes(v)) return false; // already reloaded for it once: banner only
    done.push(v);
    sessionStorage.setItem(RELOADED_KEY, JSON.stringify(done.slice(-10)));
  } catch {
    return false; // no way to remember: never reload unasked
  }
  location.reload();
  return true;
}

// checkVersion runs on resume: iOS can wake a page that slept for hours,
// and the event stream may take a moment to come back.
function checkVersion() {
  if (document.hidden) return;
  api("/api/version").then((d) => { noteVersion(d.version); cacheViewer(d.viewer); }).catch(() => {});
}

window.addEventListener("DOMContentLoaded", () => {
  $("update-banner").addEventListener("click", () => location.reload());
  document.addEventListener("visibilitychange", checkVersion);
  window.addEventListener("pageshow", (ev) => { if (ev.persisted) checkVersion(); });
});

// iOS's blur at the top of the screen (index.html, "#detail header"): the agent's header is the solid bar iOS takes the
// status bar's colour from, so the blur stays off the header. With the keyboard out, iOS pans the page and the header
// leaves the screen: then html.vv-panned makes the header 0 tall (WebKit most likely keeps its colour as the last top box,
// index.html "Floating chrome"). The installed app now starts below the status bar (index.html, the head), where the
// blur does not reach; this is for a browser tab and an install made before.
if (window.visualViewport) {
  const vv = window.visualViewport;
  const pan = () => { const was = document.documentElement.classList.contains("vv-panned"); document.documentElement.classList.toggle("vv-panned", vv.offsetTop > 0.5); if (was && !(vv.offsetTop > 0.5) && typeof floatSync === "function") floatSync(); };
  vv.addEventListener("scroll", pan);
  vv.addEventListener("resize", pan);
}

// The installed app on iOS (standalone) can lose the bottom of its screen after the keyboard closes: WebKit leaves the
// layout viewport short (innerHeight, 100dvh and fixed bottom: 0 all drop, ~59pt on a Pro Max, the top inset) until
// the app is quit, and the chat, 100dvh tall, ends above an empty band. viewportHeal notices innerHeight below the
// tallest seen at this width, after the keyboard was out (something took focus to type) and with nothing being typed
// into now. It first re-lays the page out (a display flip on the screen that shows, which snaps the viewport back for
// others who hit it), then, if it is still short, sets --app-h on <html> to the tallest height, which the full-height screens use in place of 100dvh. A stray window scroll
// left by the keyboard goes back to 0. Only in iOS's installed app (navigator.standalone, which only iOS has): Safari's
// tab, Android and the desktop (whose installed window the user can make shorter) size themselves as before.
// tools/uitest/bottomgap.mjs replays the shrink.
const viewport = { max: new Map(), timer: 0, kb: false };
function viewportTyping() {
  const a = document.activeElement;
  return !!a && a !== document.body && (a.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(a.tagName));
}
function viewportHeal() {
  if (navigator.standalone !== true) return;
  const root = document.documentElement, w = innerWidth, h = innerHeight;
  const max = Math.max(viewport.max.get(w) || 0, h);
  viewport.max.set(w, max);
  if (viewportTyping()) { viewport.kb = true; return; } // the keyboard may be out: a short viewport is right then
  if (max - h <= 4) { viewport.kb = false; root.style.removeProperty("--app-h"); return; }
  if (!viewport.kb) return; // shorter for another reason (a window resized): not the keyboard's leftover
  if (window.scrollY) window.scrollTo(0, 0);
  const scr = $("chat"), top = scr ? scr.scrollTop : 0;
  for (const id of ["detail", "list"]) {
    const el = $(id);
    if (!el || !el.getClientRects().length) continue;
    const d = el.style.display;
    el.style.display = "none"; void el.offsetHeight; el.style.display = d;
  }
  if (scr) scr.scrollTop = top;
  if (max - innerHeight > 4) root.style.setProperty("--app-h", max + "px");
  else root.style.removeProperty("--app-h");
}
function viewportHealSoon() { clearTimeout(viewport.timer); viewport.timer = setTimeout(viewportHeal, 150); }
window.addEventListener("resize", viewportHealSoon);
window.visualViewport?.addEventListener("resize", viewportHealSoon);
document.addEventListener("focusin", () => { if (viewportTyping()) viewport.kb = true; });
document.addEventListener("focusout", viewportHealSoon);
document.addEventListener("visibilitychange", () => { if (!document.hidden) viewportHealSoon(); });
window.addEventListener("pageshow", viewportHealSoon);
window.addEventListener("hashchange", viewportHealSoon);
window.addEventListener("DOMContentLoaded", viewportHeal);

// Floating chrome (index.html): below 1100px a screen with class="fc" has no header bar: its header is two glass
// capsules (.fc-cap) over its content, with chips (.fc-chips) hanging under the left one. floatSync measures where
// they end and sets --fc-top on the screen: the top of its content at rest, and the foot of the blur band. While
// something marked .fc-hold has the focus (the chat's composer: the keyboard is out) --fc-top holds still, so a chip
// that hides then does not move the content; so it does while iOS pans the page. The screen's .fc-scroll (the chat)
// stays at its end when it was there. floatWatch(root) starts watching a screen made after the page loaded.
function floatSync() {
  floatName();
  for (const root of document.querySelectorAll(".fc")) floatTop(root);
}
function floatTop(root) {
  if (!floatMq.matches) { root.style.removeProperty("--fc-top"); return; }
  if (document.documentElement.classList.contains("vv-panned") || root.querySelector(".fc-hold:focus")) return;
  let y = 0;
  for (const e of root.querySelectorAll(":scope > header .fc-cap, :scope > header .fc-chips > *")) if (e.getClientRects().length) y = Math.max(y, e.getBoundingClientRect().bottom);
  if (!y) return; // not on screen
  const top = Math.ceil(y + 10) + "px";
  if (root.style.getPropertyValue("--fc-top") === top) return;
  const c = root.querySelector(".fc-scroll"), end = !!c && c.scrollHeight - c.scrollTop - c.clientHeight < 4;
  root.style.setProperty("--fc-top", top);
  if (end) c.scrollTop = c.scrollHeight; // reading the latest: still the latest
}
const floatRO = typeof ResizeObserver === "function" ? new ResizeObserver(() => floatSync()) : null;
function floatWatch(root) {
  if (floatRO) for (const e of root.querySelectorAll(":scope > header :is(.fc-cap, .fc-chips)")) floatRO.observe(e);
  floatTop(root);
}
// The chat's name is a button below 1100px (it opens the agent menu, as ⋮ does); from 1100px it is plain text again.
function floatName() {
  const name = $("d-name");
  if (!name) return;
  const on = floatMq.matches;
  if (on === (name.getAttribute("role") === "button")) return;
  if (on) { name.setAttribute("role", "button"); name.tabIndex = 0; name.setAttribute("aria-haspopup", "menu"); name.setAttribute("aria-controls", "d-menu"); }
  else { for (const k of ["role", "tabindex", "aria-haspopup", "aria-controls"]) name.removeAttribute(k); }
}
window.addEventListener("DOMContentLoaded", () => {
  for (const root of document.querySelectorAll(".fc")) floatWatch(root);
  floatMq.addEventListener("change", () => { floatSync(); stripSoon(); });
  document.addEventListener("focusout", (ev) => { if (ev.target.closest?.(".fc .fc-hold")) setTimeout(floatSync, 0); });
  const name = $("d-name");
  if (name) {
    const open = (ev) => { if (!floatMq.matches) return; ev.preventDefault(); ev.stopPropagation(); toggleDetailMenu(); };
    name.addEventListener("click", open);
    name.addEventListener("keydown", (ev) => { if (ev.key === "Enter" || ev.key === " ") open(ev); });
  }
  floatSync();
});
