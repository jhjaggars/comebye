// Comebye, Settings: passkeys, appearance (theme and font), vibration and Web Push. One of the app's plain scripts,
// loaded in web.Shell's order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ POPS agentHash agentId api cache cacheBytes cacheForget closePop esc escAttr fleetAction fmtAgo lsGet lsSet
//         patchHTML placePop popClosed popItems popOpened state toast vtLeave
//   removals: agentById fmtBytes
//   summaries: sumsSoon
"use strict";

/* ---------- theme: System or one of the themes in themes.js ---------- */
//
// themes.js (loaded in <head>) owns the data, the saved choice and the
// pre-paint apply; this is the picker, a popover under the ⋯, and the ☀/☾
// button in the header. Hovering or arrowing over a theme previews it
// (CT.preview); Enter or a click keeps it, Escape (or leaving) reverts.
// "System" follows the OS light/dark, each with its own chosen theme, set in
// a second step.

const CT = window.ComebyeThemes;
const tp = { step: 1 };

function themeLabel() {
  const c = CT.choice();
  return c === "system" ? "System (" + CT.byId[CT.resolve()].name + ")" : CT.byId[c].name;
}

function swatch(id) {
  return '<span class="tp-sw" data-theme="' + id + '" aria-hidden="true"><i></i><i></i><i></i><i></i><i></i></span>';
}

const SUN_SVG = '<svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><circle cx="12" cy="12" r="4.2" fill="none" stroke="currentColor" stroke-width="1.8"/><path d="M12 2.5v2.4M12 19.1v2.4M2.5 12h2.4M19.1 12h2.4M5.3 5.3l1.7 1.7M17 17l1.7 1.7M5.3 18.7L7 17M17 7l1.7-1.7" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/></svg>';
const MOON_SVG = '<svg viewBox="0 0 24 24" width="22" height="22" aria-hidden="true"><path d="M20 14.5A8 8 0 1 1 9.5 4a6.5 6.5 0 0 0 10.5 10.5z" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linejoin="round"/></svg>';

function themeHint(id) {
  const h = $("tp-hint");
  if (!h) return;
  h.textContent = id ? "Previewing " + CT.byId[CT.resolve(id)].name + " · Enter keeps · Esc reverts"
    : (window.matchMedia?.("(hover: none)").matches ? "Tap a theme to use it." : "Hover or arrow to preview · Enter keeps · Esc reverts");
}

function renderThemePanel() {
  const choice = CT.choice();
  const row = (id, name, sub, on) =>
    '<button type="button" class="tp-opt" role="menuitemradio" aria-checked="' + on + '" data-theme-id="' + id + '">' +
    swatch(id) + '<span class="tp-name">' + esc(name) + '</span><span class="tp-mode">' + esc(sub) + '</span></button>';
  $("tp-list").innerHTML =
    '<div class="tp-row">' + row("system", "System", "follows device", choice === "system") +
    '<button type="button" class="tp-more" id="tp-more" aria-label="Choose the light and dark themes System uses">light/dark ›</button></div>' +
    CT.THEMES.map((t) => row(t.id, t.name, t.mode, choice === t.id)).join("");
  const sys = CT.sysPair();
  const sel = (mode) => '<select data-sys="' + mode + '" aria-label="Theme when the device is ' + mode + '">' +
    CT.THEMES.filter((t) => t.mode === mode).map((t) => '<option value="' + t.id + '"' + (sys[mode] === t.id ? " selected" : "") + ">" + esc(t.name) + "</option>").join("") + "</select>";
  $("tp-sys").innerHTML = '<label>When the device is light' + sel("light") + "</label><label>When the device is dark" + sel("dark") + "</label>";
  const two = tp.step === 2;
  $("tp-list").hidden = two;
  $("tp-hint").hidden = two;
  $("tp-sys").hidden = !two;
  $("tp-back").hidden = !two;
  $("tp-title").textContent = two ? "System" : "Theme";
  if (!two) themeHint("");
}

function applyTheme() {
  CT.apply();
  const id = CT.resolve();
  const sw = $("f-theme-sw");
  if (sw) patchHTML(sw, swatch(id));
  const v = $("f-theme-val");
  if (v) v.textContent = themeLabel();
  sxRowVals();
  const q = $("btn-theme-q");
  if (q) {
    const t = CT.byId[id], cp = CT.counterpart(id), other = t.mode === "dark" ? "light" : "dark";
    patchHTML(q, t.mode === "dark" ? SUN_SVG : MOON_SVG);
    const label = cp ? "Switch to " + CT.byId[cp].name : t.name + " has no " + other + " version";
    q.setAttribute("aria-label", label);
    q.dataset.tip = label; // the hover/focus label (index.html: [data-tip]::after), not a native title
    q.setAttribute("aria-disabled", String(!cp));
  }
}

// quickTheme flips between the light and dark of the chosen theme's family.
function quickTheme() {
  const id = CT.resolve(), t = CT.byId[id], cp = CT.counterpart(id);
  if (!cp) { toast(t.name + " has no " + (t.mode === "dark" ? "light" : "dark") + " version"); return; }
  CT.set(cp);
  applyTheme();
  toast("Theme: " + CT.byId[cp].name);
}

function toggleThemePanel(show, anchor) {
  const p = $("theme-panel");
  const open = show ?? p.hidden;
  if (open === !p.hidden) return;
  p.hidden = !open;
  if (open) {
    tp.step = 1;
    renderThemePanel();
    placePop("theme", anchor || $("btn-fleet"));
    popOpened("theme");
    (p.querySelector('[aria-checked="true"]') || popItems(p)[0])?.focus();
  } else {
    popClosed("theme");
  }
}

function initThemePanel() {
  const list = $("tp-list");
  const previewable = (ev) => ev.target.closest && ev.target.closest("[data-theme-id]");
  list.addEventListener("click", (ev) => {
    if (ev.target.closest("#tp-more")) { tp.step = 2; renderThemePanel(); $("tp-sys").querySelector("select")?.focus(); return; }
    const b = previewable(ev);
    if (!b) return;
    CT.set(b.dataset.themeId);
    applyTheme();
    toast("Theme: " + themeLabel());
    closePop("theme", true);
  });
  $("tp-back").addEventListener("click", () => { tp.step = 1; renderThemePanel(); $("tp-more")?.focus(); });
  list.addEventListener("pointerover", (ev) => {
    const b = previewable(ev);
    if (b && ev.pointerType === "mouse") { CT.preview(CT.resolve(b.dataset.themeId)); themeHint(b.dataset.themeId); }
  });
  list.addEventListener("pointerleave", (ev) => { if (ev.pointerType === "mouse") { CT.apply(); themeHint(""); } });
  list.addEventListener("focusin", (ev) => {
    const b = previewable(ev);
    if (b) { CT.preview(CT.resolve(b.dataset.themeId)); themeHint(b.dataset.themeId); }
  });
  list.addEventListener("focusout", (ev) => {
    if (!ev.relatedTarget || !list.contains(ev.relatedTarget)) { CT.apply(); themeHint(""); }
  });
  $("tp-sys").addEventListener("change", (ev) => {
    const s = ev.target.closest("select[data-sys]");
    if (!s) return;
    CT.setSystem(s.dataset.sys, s.value);
    applyTheme();
    renderThemePanel();
    $("tp-sys").querySelector('select[data-sys="' + s.dataset.sys + '"]')?.focus();
  });
  $("btn-theme-q").addEventListener("click", quickTheme);
  // Another tab or the OS changed the theme: keep the label and swatches true.
  const sync = () => { applyTheme(); if (!$("theme-panel").hidden) renderThemePanel(); };
  window.addEventListener("storage", sync);
  window.matchMedia?.("(prefers-color-scheme: light)").addEventListener?.("change", sync);
}

/* ---------- font: Sans or Serif (themes.js owns the saved choice; Settings > Appearance is the control) ---------- */

function fontLabel() { return CT.FONTS.find((f) => f.id === CT.fontChoice()).name; }

// Keep the fleet menu's value and the Settings radios true after a change here or in another tab.
function applyFont() {
  CT.fontApply();
  const v = $("f-font-val");
  if (v) v.textContent = fontLabel();
}

function initFontPanel() {
  // The fleet menu's Font entry toggles Sans and Serif; the choice itself lives in Settings > Appearance.
  $("f-font").addEventListener("click", fleetAction(() => {
    CT.fontSet(CT.fontChoice() ? "" : "serif");
    applyFont();
    toast("Font: " + fontLabel());
    if (sx.on()) renderSettings();
  }));
  window.addEventListener("storage", (e) => { if (e.key === CT.KEY_FONT) applyFont(); });
  applyFont();
}

/* ---------- Settings: passkeys ---------- */
//
// A screen of its own (#/settings), like Usage. For now it holds the passkeys
// that approve actions: the hub's list (GET /api/passkeys), and register,
// rename and remove (CSRF token from that list). Any passkey works if it
// supports PRF (Apple Passwords is named as one that does), and PRF is
// required: the browser makes the passkey, then does one assertion asking for
// PRF; with no result it stops and says so (the hub refuses such a
// registration as well). A second and
// later passkey is approved by an existing one first (an approval of action
// passkey-add, answered with a passkey). Nothing secret reaches this page: the
// PRF output of the check is dropped at once and nothing is stored.

const SX_NO_PRF = "This passkey does not support PRF, which comebye needs. Use a passkey that does: Apple Passwords passkeys do (in iOS, turn on Passwords under Settings, General, AutoFill & Passwords, AutoFill From).";
const sx = { route: false, from: null, on: () => !!sxHost(), status: "loading", err: "", list: [], rp: "", csrf: "", max: 16, busy: "", msg: "", msgErr: false, confirm: "", rename: "", renameTo: null, name: "", forgot: false };

// sxHost: where Settings is drawn now. The full-screen #/settings (#sx-view), or the side panel's Settings tab beside an
// agent's chat (sidepanel.js, #sp-sx); never both, so the sx-* ids stay unique: the full screen covers the agent view and
// closes it, which takes the panel's host away, and leaving the full screen empties #sx-view.
function sxHost() {
  if (sx.route) return $("sx-view");
  return window.SP && window.SP.settingsShown() ? $("sp-sx") : null;
}

const sxB64 = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf))).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
const sxUnb64 = (s) => Uint8Array.from(atob(s.replace(/-/g, "+").replace(/_/g, "/")), (c) => c.charCodeAt(0));

function sxSupported() { return !!(window.PublicKeyCredential && navigator.credentials && window.isSecureContext); }

async function sxLoad() {
  try {
    const d = await api("/api/passkeys");
    Object.assign(sx, { list: d.passkeys || [], rp: d.rp_id || "", csrf: d.csrf || "", max: d.max || 16, status: "ok", err: "" });
  } catch (e) {
    sx.status = e.status === 404 || e.status === 503 ? "off" : "err";
    sx.err = e.message;
  }
  renderSettings();
}

const sxCall = (method, path, body) => api(path, { method, headers: { "X-Comebye-Csrf": sx.csrf }, body: JSON.stringify(body || {}) });

// sxSaved: what this device keeps of the hub's lists (the saved state, #136 slice 4), and Forget saved data.
function sxSaved() {
  const n = cacheBytes();
  const now = cache.off ? "This browser does not let the app keep anything here (private browsing, or storage that is blocked or full), so nothing is saved."
    : n ? `About ${esc(fmtBytes(n))} is saved now.` : "Nothing is saved now.";
  return `<h2>Saved on this device</h2><p class="sx-note">So the app opens at once, and still shows where things stood when the hub can’t be reached, this device keeps the last lists it read from this hub, for up to 7 days: agents, To do, Status, Pages, hosts, releases, archived and usage. Messages and page bodies are never saved. Anyone who can open this browser can read it. ${now}</p>
    <div class="sx-acts"><button type="button" class="btn" data-sx="forget" id="sx-forget">Forget saved data</button></div>
    ${sx.forgot ? `<p class="sx-msg" role="status">Forgotten. The app saves the lists again as it reads them from the hub.</p>` : ""}`;
}
async function sxForget() {
  await cacheForget("forget");
  sx.forgot = true;
  renderSettings();
}

/* ---------- Settings: summaries (the hub's alone) ---------- */
//
// The hub's activity summaries: GET /api/summaries says how the loop stands (404 on a host that is not the hub, and
// then there is no card), GET /api/settings holds the block. A choice shows at once (sxSum.opt), is saved behind it
// in order, and is taken back with an error when the hub refuses. The endpoint's address, model name and key never
// reach this page: the hub does not send them.
const sxSum = { state: "loading", st: null, conf: null, opt: {}, pending: 0, seq: 0, chain: Promise.resolve(), draft: {}, msg: "", msgErr: false };
const SX_SUM_NUMS = [["interval_minutes", "Minutes between an agent's summaries"], ["call_tokens", "Most input tokens in one summary"], ["daily_tokens", "Most input tokens in a day"]];
const SX_SUM_ON = [{ id: "", name: "Off", sub: "the default: nothing is sent" }, { id: "on", name: "On", sub: "agents' activity is sent" }];
const SX_SUM_MODELS = {
  homelab: { id: "homelab", name: "Homelab model", sub: "your own endpoint" },
  haiku: { id: "haiku", name: "Haiku", sub: "through claude on the hub" },
  none: { id: "none", name: "None", sub: "not summarised" },
};
const sxTok = (n) => (n >= 1e6 ? (n / 1e6).toFixed(1) + "M" : n >= 1e4 ? (n / 1e3).toFixed(n < 1e5 ? 1 : 0) + "k" : String(n));
const sxSumNum = (v) => v.replace(/[\s,]/g, "");

async function sxSumLoad() {
  const seq = ++sxSum.seq;
  try {
    const [a, s] = await Promise.all([api("/api/summaries"), api("/api/settings")]);
    if (seq !== sxSum.seq) return; // a later read or a save has newer data
    Object.assign(sxSum, { state: "ok", st: a.status, conf: s.summaries });
  } catch (e) {
    if (seq !== sxSum.seq || (sxSum.conf && e.status !== 404)) return; // a read that failed leaves the card as it was
    sxSum.state = e.status === 404 ? "off" : "err";
    if (sxSum.state === "err") sxSum.msg = e.message;
  }
  renderSettings();
}

// sxSumSave changes part of the block. PUT /api/settings replaces the document, so it sends back the one just read,
// with its revision; what it leaves out (the sweep, the rollout, …) the hub keeps.
function sxSumSave(patch, done) {
  Object.assign(sxSum.opt, patch);
  sxSum.pending++; sxSum.msg = ""; sxSum.msgErr = false;
  renderSettings();
  sxSum.chain = sxSum.chain.then(async () => {
    try {
      const s = (await api("/api/settings")).settings || {};
      const body = { default_kind: s.default_kind || "", allowed_kinds: s.allowed_kinds || [], kinds: s.kinds || {}, rev: s.rev || 0, summaries: { ...(s.summaries || {}), ...patch } };
      if (s.max_workers_per_repo != null) body.max_workers_per_repo = s.max_workers_per_repo;
      const v = await api("/api/settings", { method: "PUT", body: JSON.stringify(body) });
      sxSum.seq++;
      sxSum.conf = v.summaries;
      sumsSoon();
      if (done) done();
    } catch (e) {
      for (const k of Object.keys(patch)) if (sxSum.opt[k] === patch[k]) delete sxSum.opt[k];
      sxSum.msg = e.code === "rev_conflict" ? "Someone else changed the settings at the same time. Try again." : "Not saved: " + e.message;
      sxSum.msgErr = true;
    }
    if (--sxSum.pending === 0) { sxSum.opt = {}; renderSettings(); await sxSumLoad(); }
    renderSettings();
  });
}

function sxSumSaveNums() {
  const patch = {};
  for (const [k, label] of SX_SUM_NUMS) {
    if (!(k in sxSum.draft)) continue;
    const v = sxSumNum(sxSum.draft[k]);
    if (!/^\d+$/.test(v)) { sxSum.msg = `${label}: enter a whole number.`; sxSum.msgErr = true; renderSettings(); return; }
    patch[k] = Number(v);
  }
  if (!Object.keys(patch).length) return;
  sxSumSave(patch, () => {
    for (const k of Object.keys(patch)) if (k in sxSum.draft && Number(sxSumNum(sxSum.draft[k])) === patch[k]) delete sxSum.draft[k];
    sxSum.msg = "Saved."; sxSum.msgErr = false;
  });
}

// What is typed is kept as it is typed: a redraw (a late answer from the hub, a resize) builds the fields again.
function sxInput(ev) {
  if (ev.target.id === "sx-name") sx.name = ev.target.value;
  else if (ev.target.id === "sx-rename") sx.renameTo = ev.target.value;
  const k = ev.target.dataset && ev.target.dataset.sxSum;
  if (k) sxSum.draft[k] = ev.target.value;
}

// The last problem, in plain words ("" when there is none).
function sxSumProblem(c) {
  const st = sxSum.st, h = st.homelab || {}, out = [];
  if (c.on && st.day_in >= c.daily_tokens) out.push("Today's cap is reached: nothing is sent until midnight.");
  if (h.problem) out.push("The endpoint in the hub's environment was refused. The hub's log says why.");
  else if (!h.configured) out.push("No endpoint is configured, so the homelab model cannot be used. The hub needs three environment variables: COMEBYE_SUMMARY_URL, COMEBYE_SUMMARY_MODEL and COMEBYE_SUMMARY_KEY_FILE. Set them and restart the hub.");
  else if (h.down) {
    const t = Date.parse(h.next_try || "");
    const when = t > Date.now() ? "at " + new Date(t).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" }) : "at the next call";
    out.push(`The homelab endpoint is failing (${h.failures} calls in a row). It is tried again ${when}. Until it answers, ${c.personal === "homelab" ? "personal agents use Haiku and " : ""}work agents wait.`);
  } else if (h.failures) out.push(`The last ${h.failures === 1 ? "call" : h.failures + " calls"} to the homelab endpoint failed.`);
  return out.map((p) => `<p class="sx-note warn" data-sum="problem" role="status">${esc(p)}</p>`).join("");
}

function sxSummaries() {
  if (sxSum.state === "off" || sxSum.state === "loading") return "";
  const head = "<h2>Summaries</h2>";
  if (sxSum.state === "err") return head + `<p class="sx-msg err" role="alert">${esc(sxSum.msg)}</p>`;
  const c = { ...sxSum.conf, ...sxSum.opt }, st = sxSum.st, M = SX_SUM_MODELS;
  const num = ([k, label]) => `<label class="sx-num"><span>${esc(label)}</span><input type="text" inputmode="numeric" id="sx-sum-${k}" data-sx-sum="${k}" value="${escAttr(sxSum.draft[k] ?? String(c[k]))}" maxlength="12" autocomplete="off" enterkeyhint="done"></label>`;
  return head + `<div id="sx-sum" class="sx-sum">
    <div class="sx-field"><div class="sx-lbl" id="sx-sumon-lbl">Summarise agents' activity</div>
      ${sxRadios("sumon", "sx-sumon-lbl", SX_SUM_ON, c.on ? "on" : "")}
      <p class="sx-note">${c.interval_minutes === 1 ? "Every minute" : `Every ${esc(String(c.interval_minutes))} minutes`} the hub sends each agent's recent activity to the model below and shows a one-line summary.</p>
      <p class="sx-note" data-sum="today">Today: ${esc(sxTok(st.day_in))} of ${esc(sxTok(c.daily_tokens))} input tokens.</p>
      ${sxSumProblem(c)}
      <p class="sx-note">To read exactly what would be sent for an agent, without sending it: <code>comebye summaries --dry-run AGENT</code></p></div>
    <div class="sx-field"><div class="sx-lbl" id="sx-sumpersonal-lbl">Model for personal agents</div>
      ${sxRadios("sumpersonal", "sx-sumpersonal-lbl", [M.homelab, M.haiku, M.none], c.personal)}
      <p class="sx-note">An agent is personal when its host, model and project are all labelled personal. With the homelab model chosen, Haiku stands in while the endpoint is down.</p></div>
    <div class="sx-field"><div class="sx-lbl" id="sx-sumwork-lbl">Model for work agents</div>
      ${sxRadios("sumwork", "sx-sumwork-lbl", [M.homelab, M.none], c.work === "haiku" ? "none" : c.work)}
      <p class="sx-note">Work agents never go to Haiku. An agent with anything labelled work, or not labelled, counts as work.</p></div>
    <div class="sx-field"><div class="sx-lbl">Interval and caps</div>
      <form class="sx-nums" data-sx-form="sumnums">${SX_SUM_NUMS.map(num).join("")}
      <div class="sx-acts"><button type="submit" class="btn" id="sx-sum-save"${sxSum.pending ? " disabled" : ""}>Save</button></div></form></div>
    ${sxSum.msg ? `<p class="sx-msg${sxSum.msgErr ? " err" : ""}" data-sum="msg" role="${sxSum.msgErr ? "alert" : "status"}">${esc(sxSum.msg)}</p>` : ""}</div>`;
}

function sxSay(msg, isErr) { sx.msg = msg; sx.msgErr = !!isErr; renderSettings(); }

function sxAgo(iso) { const t = Date.parse(iso); return Number.isNaN(t) ? "" : fmtAgo(t) + " ago"; }

function sxCard(p) {
  const id = escAttr(p.id);
  if (sx.confirm === p.id) {
    return `<div class="card sx-card" data-id="${id}"><span class="sx-name">${esc(p.name)}</span>
      <div class="sx-confirm" role="group" aria-label="Confirm removing ${escAttr(p.name)}"><div>Remove <b>${esc(p.name)}</b>? It can no longer approve anything here. Also delete it where it is stored (such as the Passwords app). Hosts that pinned it keep trusting it until they are told to drop it.</div>
      <div class="sx-acts"><button type="button" class="btn danger" data-sx="remove-go"${sx.busy ? " disabled" : ""}>Remove ${esc(p.name)}</button><button type="button" class="btn" data-sx="cancel">Cancel</button></div></div></div>`;
  }
  if (sx.rename === p.id) {
    return `<div class="card sx-card" data-id="${id}"><form class="sx-acts" data-sx-form="rename"><input type="text" id="sx-rename" value="${escAttr(sx.renameTo ?? p.name)}" maxlength="60" aria-label="Name of this passkey" autocomplete="off" enterkeyhint="done">
      <button type="submit" class="btn primary"${sx.busy ? " disabled" : ""}>Save</button><button type="button" class="btn" data-sx="cancel">Cancel</button></form></div>`;
  }
  const meta = [
    `<span>Fingerprint <span class="sx-fp">${esc(p.fingerprint)}</span></span>`,
    p.created_at ? `<span>Added ${esc(sxAgo(p.created_at))}</span>` : "",
    `<span>${p.last_used_at ? "Last used " + esc(sxAgo(p.last_used_at)) : "Not used yet"}</span>`,
    p.backed_up ? `<span>Synced</span>` : p.backup_eligible ? `<span>Can sync</span>` : `<span>This device only</span>`,
  ].filter(Boolean).join("");
  return `<div class="card sx-card" data-id="${id}" data-fp="${escAttr(p.fingerprint)}"><span class="sx-name">${esc(p.name)}</span><div class="sx-meta">${meta}</div>
    <div class="sx-acts"><button type="button" class="btn sm" data-sx="rename"${sx.busy ? " disabled" : ""}>Rename</button><button type="button" class="btn sm danger" data-sx="remove"${sx.busy ? " disabled" : ""}>Remove</button></div></div>`;
}

// Vibrate (#135 slice 6): a short buzz on a few key actions, Android only. Safari has no navigator.vibrate, so
// the setting is shown only where it exists. Off by default: native apps do not buzz on a plain tap either.
// haptic(ms) is the one entry point (Send, Answer, tab switches, pull to refresh); it must run inside a
// user gesture, and does nothing with the setting off or without the API.
const VIBRATE_KEY = "comebye-vibrate";
const VIBRATES = [
  { id: "", name: "Off", sub: "the default" },
  { id: "on", name: "On", sub: "a short buzz on Send, Answer and tab switches" },
];
// A touch screen with the API: desktop Chrome and Firefox have navigator.vibrate too, and it does nothing there.
// A touch screen with the API: desktop Chrome and Firefox have navigator.vibrate too, and it does nothing there.
const vibrateOK = () => typeof navigator !== "undefined" && typeof navigator.vibrate === "function" && !!window.matchMedia?.("(pointer: coarse)").matches;
const vibrateOn = () => lsGet(VIBRATE_KEY) === "on";
function vibrateSet(v) { if (v === "on") lsSet(VIBRATE_KEY, "on"); else { try { localStorage.removeItem(VIBRATE_KEY); } catch {} } }
function haptic(ms = 8) {
  if (!vibrateOK() || !vibrateOn()) return;
  try { navigator.vibrate(ms); } catch {}
}
// The key actions that buzz: Send, an answer (a to-do's choice or Answer button, a blocked agent's option), and a switch
// to another tab or segment. A tab that is already the selected one is not a switch. One capture listener, so a
// handler that redraws or stops the click cannot lose it; a click is a user gesture, which vibrate needs.
const HAPTIC_SEL = '#btn-send, .td-answer-btn, .td-opt, #answer .opt, .lf-tab, [role="tab"]';
addEventListener("click", (ev) => {
  const el = ev.target && ev.target.closest && ev.target.closest(HAPTIC_SEL);
  if (!el || el.disabled) return;
  if (el.matches('.lf-tab, [role="tab"]') && (el.getAttribute("aria-selected") === "true" || el.getAttribute("aria-pressed") === "true")) return;
  haptic();
}, true);
function sxTouch() {
  if (!vibrateOK()) return "";
  return `<h3 class="sx-grp">Touch</h3>
    <div class="sx-field"><div class="sx-lbl" id="sx-vibrate-lbl">Vibrate</div>
      ${sxRadios("vibrate", "sx-vibrate-lbl", VIBRATES, vibrateOn() ? "on" : "")}
      <p class="sx-note">A short buzz when you send, answer, switch a tab or pull to refresh.</p></div>`;
}

// A phone on its side: index.html's "phone landscape" rules use the same query.
const PHONE_LANDSCAPE = "(pointer: coarse) and (max-height: 500px) and (min-width: 601px)";

// Settings in the side panel (#sp-sx): the real chat is beside it, so the strip measures that chat and the preview
// card is left out. Full screen, the Settings screen stands in for the conversation pane.
const sxInPanel = () => { const h = sxHost(); return !!h && h.id === "sp-sx"; };
function sxPaneW() {
  const el = sxInPanel() ? document.querySelector("#detail > main") : $("settings");
  return Math.max(1, Math.round((el && el.getBoundingClientRect().width) || window.innerWidth));
}
// A phone on its side: the default column is 72% of the screen (index.html, "phone landscape"), not 820px.
const sxCols = () => matchMedia(PHONE_LANDSCAPE).matches ? CT.COLS.map((c) => (c.id ? c : { ...c, px: Math.round(0.72 * window.innerWidth), sub: "72%, the default" })) : CT.COLS;

// The Reading width strip and its caption: the column to scale on the conversation pane (sxPaneW).
function sxStrip() {
  const pane = sxPaneW(), cols = sxCols();
  const colPx = (c) => (c.px ? Math.min(c.px, pane - 20) : pane - 20);
  const sel = cols.find((c) => c.id === CT.colChoice());
  const w = colPx(sel);
  const pct = (n) => (Math.max(0, Math.min(1, n / pane)) * 100).toFixed(2);
  const same = cols.every((c) => Math.round(colPx(c)) === Math.round(colPx(cols[0])));
  const caption = same ? `On this window the column is always ${Math.round(w)} px: this setting has no effect here.`
    : `On this window the column is ${Math.round(w)} px of the ${pane} px conversation pane.` + (sel.id === "full" ? " Full means very long lines of prose." : "");
  return `<div class="sx-strip" aria-hidden="true"><i class="sx-strip-col" style="left:${pct((pane - w) / 2)}%;width:${pct(w)}%"></i></div>
      <p class="sx-note" role="status">${esc(caption)}</p>`;
}

// The Appearance section: device-level choices kept in localStorage (web/themes.js), applied to <html> before
// first paint. Reading width is four presets; the strip draws the column to scale on this window's conversation pane.
function sxAppearance() {
  const panel = sxInPanel(), follows = panel ? "The chat follows." : "The preview above follows.";
  return `<h2>Appearance</h2>
    <p class="sx-note">Saved on this device only.</p>
    <div class="sx-field"><div class="sx-lbl" id="sx-col-lbl">Reading width</div>
      ${sxRadios("col", "sx-col-lbl", sxCols(), CT.colChoice())}
      <div id="sx-colstrip">${sxStrip()}</div></div>
    <div class="sx-field"><div class="sx-lbl" id="sx-rs-lbl">Text size</div>
      ${sxRadios("rs", "sx-rs-lbl", CT.RSS, CT.rsChoice())}
      <p class="sx-note">Scales the conversation and the box you type in. The header, the list and the menus stay as they are. Wide and Wider pair well with a larger size.</p>
      ${panel ? "" : `<div class="sx-prev-wrap" aria-hidden="true"><div class="sx-prev" inert>
        <div class="msg user"><div class="bubble">Can you make the text easier to read?</div></div>
        <div class="msg assistant"><div class="bubble md"><p>This is how a reply reads on this window. A command such as <code>go test ./...</code> sits inside a sentence.</p><pre><code>func Scale(n int) int {\n\treturn n * 2 // a long comment on one line, longer than a phone is wide: scroll sideways to read it, or wrap it\n}</code></pre></div></div>
        <div class="thinking"><span class="tr-line" aria-expanded="${CT.openThink()}"><span class="tr-dot"></span><span class="tr-txt">Thought for 4s</span><span class="tr-chev">›</span></span><div class="think-body md"${CT.openThink() ? "" : " hidden"}><p>The user wants the text easier to read.</p></div></div>
        <div class="toolrun"><span class="tr-line" aria-expanded="${CT.openTools()}"><span class="tr-dot"></span><span class="tr-txt">Ran 3 commands</span><span class="tr-chev">›</span></span><div class="tr-list"${CT.openTools() ? "" : " hidden"}><div class="tr-item"><span class="tr-row"><span class="tr-v">Bash</span><span class="tr-o">go test ./...</span></span></div></div></div>
      </div></div>
      <p class="sx-note">A preview of the conversation at this window's width.</p>`}</div>
    <div class="sx-field"><div class="sx-lbl" id="sx-sp-lbl">Spacing</div>
      ${sxRadios("sp", "sx-sp-lbl", CT.SPS, CT.spChoice())}
      <p class="sx-note">Line height in replies and thinking, and the space between messages. ${follows}</p></div>
    <h3 class="sx-grp">Code and conversation</h3>
    <div class="sx-field"><div class="sx-lbl" id="sx-wrap-lbl">Wrap long code lines</div>
      ${sxRadios("wrap", "sx-wrap-lbl", CT.WRAPS, CT.wrapChoice())}
      <p class="sx-note">Off scrolls a long line sideways. On wraps it in code blocks and tool output. Copying gives the original text either way. ${follows}</p></div>
    <div class="sx-field"><div class="sx-lbl" id="sx-openthink-lbl">Open thinking by default</div>
      ${sxRadios("openthink", "sx-openthink-lbl", CT.ONOFF, CT.openThink() ? "on" : "")}</div>
    <div class="sx-field"><div class="sx-lbl" id="sx-opentools-lbl">Open tool run lists by default</div>
      ${sxRadios("opentools", "sx-opentools-lbl", CT.ONOFF, CT.openTools() ? "on" : "")}
      <p class="sx-note">Sets only how a line first appears. One you open or close yourself stays as you left it. ${follows}</p></div>
    ${sxTouch()}
    <h3 class="sx-grp">Theme and font</h3>
    <div class="sx-field sx-rows">
      <button type="button" class="sx-row" id="sx-row-theme" data-sx="theme" aria-haspopup="menu"><span class="sx-rl">Theme</span><span class="sx-rv" id="sx-theme-val">${esc(themeLabel())}</span><span class="sx-chev" aria-hidden="true">›</span></button></div>
    <div class="sx-field"><div class="sx-lbl" id="sx-depth-lbl">Surfaces</div>
      ${sxRadios("depth", "sx-depth-lbl", CT.DEPTHS, CT.depthChoice())}
      <p class="sx-note">Layered lifts cards, bars and menus a step above the page with quiet shadows, and tints the row you hover or select. Flat is one surface and a border, as before. Pages follow.</p></div>
    <div class="sx-field"><div class="sx-lbl" id="sx-font-lbl">Font</div>
      ${sxRadios("font", "sx-font-lbl", CT.FONTS, CT.fontChoice())}
      <p class="sx-note">Serif is for the text you read: replies, To do, Markdown and Pages. Code stays monospace; the key bar, action buttons and form fields stay sans.</p></div>
    <div class="sx-field"><button type="button" class="btn" id="sx-reset" data-sx="reset">Reset to defaults</button>
      <p class="sx-note">Puts reading width, text size, spacing, wrapping, open by default and surfaces back to the default. Your theme and font stay.</p></div>`;
}

// The Theme and Font rows open the same panels as the fleet menu, anchored under the row; the panel's trigger
// is the row, so Esc and a pick return the focus to it.
const sxRow = (n) => { const b = $("sx-row-" + n); return b && b.isConnected && b.getClientRects().length ? b : null; };
function sxOpenPanel(which) {
  toggleThemePanel(true, sxRow(which));
}
// A pick, or another tab, changed the theme: keep the row's value true.
function sxRowVals() {
  const t = $("sx-theme-val");
  if (t) t.textContent = themeLabel();
}
function sxReset() {
  CT.resetAppearance();
  renderSettings();
  const b = $("sx-col-default");
  if (b) b.focus({ preventScroll: true });
}

function sxRadios(kind, lbl, list, cur) {
  return `<div class="sx-radios" role="radiogroup" aria-labelledby="${lbl}">${list.map((c) => `<button type="button" class="sx-radio" role="radio" id="sx-${kind}-${c.id || "default"}" aria-checked="${c.id === cur}" tabindex="${c.id === cur ? 0 : -1}" data-sx="${kind}" data-val="${c.id}"><span class="sx-rn">${esc(c.name)}</span><small>${esc(c.sub)}</small></button>`).join("")}</div>`;
}

// The preview is a copy of the conversation drawn at the window's own pane width and scaled down to fit the screen.
function sxFitPreview() {
  const host = sxHost(), wrap = host && host.querySelector(".sx-prev-wrap"), pv = wrap && wrap.firstElementChild;
  if (!pv) return;
  const pane = sxPaneW();
  const k = Math.min(1, wrap.clientWidth / pane);
  pv.style.width = pane + "px"; pv.style.transform = k < 1 ? `scale(${k})` : "";
  wrap.style.height = Math.ceil(pv.offsetHeight * k) + 2 + "px";
}

// The choice for a radio group by its kind ("col", "rs", "sp"): the list, and how to save it.
const SX_PREFS = () => ({ col: [CT.COLS, CT.colSet], rs: [CT.RSS, CT.rsSet], sp: [CT.SPS, CT.spSet], wrap: [CT.WRAPS, CT.wrapSet], depth: [CT.DEPTHS, CT.depthSet], font: [CT.FONTS, CT.fontSet], openthink: [CT.ONOFF, (v) => CT.openPart("think", !!v)], opentools: [CT.ONOFF, (v) => CT.openPart("tools", !!v)], vibrate: [VIBRATES, vibrateSet],
  sumon: [SX_SUM_ON, (v) => sxSumSave({ on: !!v })], sumpersonal: [Object.values(SX_SUM_MODELS), (v) => sxSumSave({ personal: v })], sumwork: [[SX_SUM_MODELS.homelab, SX_SUM_MODELS.none], (v) => sxSumSave({ work: v })] });
function sxPick(kind, val) {
  const p = SX_PREFS()[kind];
  if (!p) return;
  p[1](val);
  renderSettings();
  const r = $(`sx-${kind}-${val || "default"}`);
  if (r) r.focus({ preventScroll: true });
}

function sxColKey(ev) {
  const b = ev.target.closest && ev.target.closest(".sx-radio");
  const p = b && SX_PREFS()[b.dataset.sx];
  if (!p) return;
  const list = p[0], keys = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 };
  let i = list.findIndex((c) => c.id === b.dataset.val);
  if (ev.key in keys) i = (i + keys[ev.key] + list.length) % list.length;
  else if (ev.key === "Home") i = 0;
  else if (ev.key === "End") i = list.length - 1;
  else return;
  ev.preventDefault();
  sxPick(b.dataset.sx, list[i].id);
}

function renderSettings() {
  const el = sxHost();
  if (!el) return;
  let h = sxAppearance() + sxSaved() + sxSummaries() + `<h2>Passkeys</h2><p class="sx-note">A passkey approves a sensitive action. Any passkey works if it supports PRF: Apple Passwords passkeys do (in iOS, turn on Passwords under Settings, General, AutoFill &amp; Passwords, AutoFill From).</p>`;
  if (sx.status === "loading") h += `<div class="empty">Loading…</div>`;
  else if (sx.status === "off") h += `<div class="empty"><b>Passkeys live on the hub</b><span>Open the hub's app to manage them.</span></div>`;
  else if (sx.status === "err") h += `<p class="sx-msg err" role="alert">${esc(sx.err)}</p>`;
  else {
    if (sx.rp && sx.rp !== location.hostname) h += `<p class="sx-note warn" role="alert">These passkeys belong to <b>${esc(sx.rp)}</b>. Open the app at that address to add or use one.</p>`;
    h += sx.list.length ? sx.list.map(sxCard).join("") : `<div class="empty"><b>No passkeys yet</b><span>Add one to approve actions with a passkey.</span></div>`;
    if (!sxSupported()) h += `<p class="sx-note warn">This browser cannot make passkeys here: they need a secure (https) address.</p>`;
    else if (sx.list.length >= sx.max) h += `<p class="sx-note">The list is full: remove a passkey to add another.</p>`;
    else h += `<form class="sx-add" data-sx-form="add"><label class="sx-note" for="sx-name">Name for the new passkey</label>
      <div class="sx-acts"><input type="text" id="sx-name" value="${escAttr(sx.name)}" maxlength="60" placeholder="${escAttr("Passkey " + (sx.list.length + 1))}" autocomplete="off" enterkeyhint="done">
      <button type="submit" class="btn primary" id="sx-add"${sx.busy ? " disabled" : ""}>${sx.busy === "add" ? "Waiting for your passkey…" : "Add a passkey"}</button></div>
      ${sx.list.length ? `<p class="sx-note">An existing passkey approves the new one first.</p>` : ""}</form>`;
  }
  if (sx.msg) h += `<p class="sx-msg${sx.msgErr ? " err" : ""}" role="${sx.msgErr ? "alert" : "status"}">${esc(sx.msg)}</p>`;
  if (el._html === h) return;
  el._html = h;
  const focus = document.activeElement && document.activeElement.id;
  const was = /^sx-(sum-|name$|rename$)/.test(focus || "") ? document.activeElement : null, caret = was && [was.selectionStart, was.selectionEnd];
  el.innerHTML = h;
  const f = (sx.rename && $("sx-rename")) || (focus && $(focus));
  if (focus && /^sx-(col|rs|sp|wrap|openthink|opentools|vibrate|sumon|sumpersonal|sumwork)-/.test(focus)) { const g = $(focus) && $(focus).closest(".sx-radios"), c = g && g.querySelector('.sx-radio[aria-checked="true"]'); if (c) c.focus({ preventScroll: true }); }
  if (/^sx-sum-/.test(focus || "") && $(focus)) { const i = $(focus); i.focus({ preventScroll: true }); if (i.setSelectionRange) i.setSelectionRange(...caret); }
  sxFitPreview();
  if (f && f !== document.activeElement && (sx.rename || focus === "sx-name")) {
    f.focus({ preventScroll: true });
    if (f.id === focus && caret) f.setSelectionRange(...caret); else if (sx.rename) f.select(); // selected as the field opens, not under the typing
  }
}

// sxAssert asks the passkey for an approval and posts the assertion. Resolves
// with the approval's answer; throws a message fit for the user.
async function sxAssert(approvalId, extra) {
  const d = await api(`/api/approvals/${encodeURIComponent(approvalId)}`);
  if (d.approval.state !== "pending") throw new Error("This request is no longer waiting: " + d.approval.state + ".");
  let cred;
  try {
    cred = await navigator.credentials.get({ publicKey: {
      challenge: sxUnb64(d.challenge), rpId: d.rp_id, userVerification: "required", timeout: 60000,
      allowCredentials: (d.credentials || []).map((c) => ({ type: "public-key", id: sxUnb64(c.id) })),
    } });
  } catch (e) { throw new Error(sxWebAuthnMsg(e)); }
  if (!cred) throw new Error("No passkey answered.");
  const r = cred.response;
  return sxCall("POST", `/api/approvals/${encodeURIComponent(approvalId)}/respond`, {
    credential_id: sxB64(cred.rawId), client_data_json: sxB64(r.clientDataJSON), authenticator_data: sxB64(r.authenticatorData), signature: sxB64(r.signature), ...(extra || {}),
  });
}

function sxWebAuthnMsg(e) {
  if (e && (e.name === "NotAllowedError" || e.name === "AbortError")) return "The passkey was cancelled or timed out.";
  if (e && e.name === "InvalidStateError") return "That passkey is already registered here.";
  return (e && e.message) || "The passkey could not be used.";
}

async function sxAdd() {
  if (sx.busy) return;
  const name = ($("sx-name") ? $("sx-name").value : sx.name).trim();
  sx.name = name;
  sx.busy = "add"; sx.msg = ""; renderSettings();
  try {
    let approval = "";
    if (sx.list.length) {
      const a = await sxCall("POST", "/api/approvals", { action: "passkey-add", subject: "Add a passkey" });
      approval = a.approval.id;
      const res = await sxAssert(approval);
      if (!res.approval || res.approval.state !== "approved") throw new Error("The existing passkey did not approve.");
    }
    const begin = await sxCall("POST", "/api/passkeys/register/begin", { approval });
    const o = begin.publicKey;
    // The salt only checks that PRF works: its output is dropped at once.
    const salt = await crypto.subtle.digest("SHA-256", new TextEncoder().encode("comebye-prf-register-check-v1"));
    let cred;
    try {
      cred = await navigator.credentials.create({ publicKey: {
        ...o, challenge: sxUnb64(o.challenge), user: { ...o.user, id: sxUnb64(o.user.id) },
        extensions: { prf: { eval: { first: salt } } },
      } });
    } catch (e) { throw new Error(sxWebAuthnMsg(e)); }
    if (!cred) throw new Error("No passkey was made.");
    const ext = cred.getClientExtensionResults ? cred.getClientExtensionResults() : {};
    let enabled = !!(ext.prf && ext.prf.enabled), result = !!(ext.prf && ext.prf.results && ext.prf.results.first);
    if (enabled && !result) { // one assertion with PRF, as the plan says
      try {
        const g = await navigator.credentials.get({ publicKey: {
          challenge: crypto.getRandomValues(new Uint8Array(32)), rpId: o.rp.id, userVerification: "required", timeout: 60000,
          allowCredentials: [{ type: "public-key", id: cred.rawId }], extensions: { prf: { eval: { first: salt } } },
        } });
        const ge = g && g.getClientExtensionResults ? g.getClientExtensionResults() : {};
        result = !!(ge.prf && ge.prf.results && ge.prf.results.first);
      } catch (e) { throw new Error(sxWebAuthnMsg(e)); }
    }
    if (!enabled || !result) {
      // Nothing is sent: the hub never hears of a passkey that cannot do PRF.
      throw new Error(SX_NO_PRF + " Then delete the passkey that was just made, where it is stored (such as the Passwords app).");
    }
    const fin = await sxCall("POST", "/api/passkeys/register/finish", {
      challenge: o.challenge, id: sxB64(cred.rawId), client_data_json: sxB64(cred.response.clientDataJSON), attestation_object: sxB64(cred.response.attestationObject),
      prf: { enabled, result }, name,
    });
    sx.name = "";
    sx.busy = "";
    await sxLoad();
    sxSay(`Added ${fin.passkey.name}.`, false);
  } catch (e) {
    sx.busy = "";
    sxSay(e.message || "Could not add the passkey.", true);
  }
}

async function sxRenameSave() {
  const input = $("sx-rename");
  if (!input || sx.busy) return;
  sx.busy = "rename";
  try {
    await sxCall("PUT", `/api/passkeys/${encodeURIComponent(sx.rename)}`, { name: input.value });
    sx.rename = ""; sx.busy = "";
    await sxLoad();
    sxSay("Renamed.", false);
  } catch (e) { sx.busy = ""; sxSay(e.message, true); }
}

async function sxRemoveGo() {
  if (sx.busy || !sx.confirm) return;
  sx.busy = "remove";
  try {
    await sxCall("DELETE", `/api/passkeys/${encodeURIComponent(sx.confirm)}`);
    sx.confirm = ""; sx.busy = "";
    await sxLoad();
    sxSay("Removed. Delete it where it is stored too (such as the Passwords app).", false);
  } catch (e) { sx.busy = ""; sxSay(e.message, true); }
}

function settingsClick(ev) {
  const b = ev.target.closest("[data-sx]");
  if (!b) return;
  const id = b.closest("[data-id]") ? b.closest("[data-id]").dataset.id : "";
  switch (b.dataset.sx) {
    case "col": case "rs": case "sp": case "wrap": case "depth": case "font": case "openthink": case "opentools": case "vibrate": sxPick(b.dataset.sx, b.dataset.val); if (b.dataset.sx === "vibrate") haptic(); break;
    case "sumon": case "sumpersonal": case "sumwork": if (b.getAttribute("aria-checked") !== "true") sxPick(b.dataset.sx, b.dataset.val); break;
    case "theme": sxOpenPanel(b.dataset.sx); break;
    case "reset": sxReset(); break;
    case "rename": sx.rename = id; sx.renameTo = null; sx.confirm = ""; sx.msg = ""; renderSettings(); break;
    case "remove": sx.confirm = id; sx.rename = ""; sx.msg = ""; renderSettings(); break;
    case "cancel": sx.rename = ""; sx.confirm = ""; renderSettings(); break;
    case "remove-go": sxRemoveGo(); break;
    case "forget": sxForget(); break;
  }
}

function settingsSubmit(ev) {
  const f = ev.target.closest("[data-sx-form]");
  if (!f) return;
  ev.preventDefault();
  if (f.dataset.sxForm === "add") sxAdd(); else if (f.dataset.sxForm === "rename") sxRenameSave(); else if (f.dataset.sxForm === "sumnums") sxSumSaveNums();
}

function syncSettings() {
  const on = location.hash === "#/settings";
  const el = $("settings");
  const was = !el.hidden;
  sx.route = on;
  el.hidden = !on;
  if (!on) { if (was) { const v = $("sx-view"); v.innerHTML = ""; v._html = ""; } return; } // its ids are free for the panel
  if (!was) {
    // The agent Settings was opened from (route() closes it after this runs): Beside <agent>'s chat goes back to it.
    sx.from = state.selected || null;
    sxBesideSync();
    sxFresh($("sx-view"));
    sxLoad();
    sxSumLoad();
    ($("sx-back").offsetParent ? $("sx-back") : $("sx-body")).focus({ preventScroll: true });
  }
  renderSettings();
}

// sxFresh: Settings is shown anew in a host: no message, typed name, rename or confirm left from before, and the passkeys read again.
function sxFresh(host) {
  sx.status = "loading"; sx.msg = ""; sx.name = ""; sx.rename = ""; sx.confirm = ""; sx.forgot = false;
  sxSum.draft = {}; sxSum.msg = "";
  host._html = "";
}

// sxBind: Settings' handlers on a host: #sx-view once, and each #sp-sx the side panel makes.
function sxBind(host) {
  host.addEventListener("click", settingsClick);
  host.addEventListener("keydown", sxColKey);
  host.addEventListener("submit", settingsSubmit);
  host.addEventListener("input", sxInput);
}

// sxPanel: the side panel made its Settings host (#sp-sx). Bind it, start fresh and read the passkeys, as opening the
// full screen does. Esc in the rename field cancels the rename and stops there, so the panel stays open; the focus goes
// back to the passkey's Rename button, inside the panel, so the next Esc closes the panel.
function sxPanel(host) {
  sxBind(host);
  host.addEventListener("keydown", (ev) => {
    if (ev.key !== "Escape" || !sx.rename || !(ev.target.closest && ev.target.closest("#sx-rename"))) return;
    ev.stopPropagation();
    sxRenameCancel();
  });
  sxFresh(host);
  renderSettings();
  sxLoad();
  sxSumLoad();
}
window.sxPanel = sxPanel;
window.renderSettings = renderSettings;

// sxRenameCancel: leave the rename field; the focus goes back to that passkey's Rename button.
function sxRenameCancel() {
  const id = sx.rename;
  sx.rename = "";
  renderSettings();
  const host = sxHost(), card = host && [...host.querySelectorAll(".sx-card[data-id]")].find((c) => c.dataset.id === id);
  const b = card && card.querySelector('[data-sx="rename"]');
  if (b) b.focus({ preventScroll: true });
}

function closeSettings() {
  vtLeave(location.pathname + location.search);
}

// sxBesideSync: the Settings screen's "Beside <agent>'s chat" shows only when Settings was opened from an agent that is
// still there (from the list, Status or a reload there is no chat to go beside).
function sxBesideSync() {
  const a = sx.from && agentById(sx.from);
  $("sx-beside").hidden = !a;
  if (!a) return;
  const nm = a.name || a.terminal_title_stripped || a.display_agent || a.agent || a.pane_id;
  $("sx-beside-name").textContent = nm; // only the name is cut when the bar is narrow; the label says it whole
  $("sx-beside").setAttribute("aria-label", `Beside ${nm}'s chat`);
  $("sx-beside").title = `Back to ${nm}, with Settings beside the chat`;
}

// sxBeside: back to that agent with the side panel on Settings. The agent's route replaces #/settings (as Back on the
// screen does), so the URL is the agent's and Back goes where it went before Settings; the panel opens on Settings when
// the agent does (SP.besideNext), and its Settings tab takes the focus.
function sxBeside() {
  const a = sx.from && agentById(sx.from);
  if (!a || !window.SP) { sxBesideSync(); return; }
  window.SP.besideNext(agentId(a), "settings");
  vtLeave(agentHash(a));
}

function initSettings() {
  $("sx-back").addEventListener("click", closeSettings);
  $("sx-beside").addEventListener("click", sxBeside);
  $("settings").addEventListener("keydown", (ev) => {
    if (ev.key === "Escape" && !(ev.target.closest && ev.target.closest("input"))) { ev.stopPropagation(); closeSettings(); }
    else if (ev.key === "Escape") { ev.stopPropagation(); if (sx.rename) sxRenameCancel(); }
  });
  sxBind($("sx-view"));
  // The strip is drawn for this window, and another tab can change the width: redraw the open screen (or panel tab).
  window.addEventListener("resize", () => { if (sx.on()) renderSettings(); });
  // In the panel the chat's width changes without the window's (the divider, the panel opening): redraw the strip only.
  const main = document.querySelector("#detail > main");
  if (main && typeof ResizeObserver !== "undefined") new ResizeObserver(() => { const s = sxInPanel() && $("sx-colstrip"); if (s) s.innerHTML = sxStrip(); }).observe(main);
  window.addEventListener("storage", (e) => { if (sx.on() && (e.key === CT.KEY_COL || e.key === CT.KEY_RS || e.key === CT.KEY_SP || e.key === CT.KEY_WRAP || e.key === CT.KEY_OPEN || e.key === CT.KEY_DEPTH || e.key === CT.KEY_FONT)) renderSettings(); });
}

/* ---------- Web Push notifications ---------- */
//
// The server sends an encrypted push when an agent becomes blocked or
// done. Subscribing needs a user gesture (the "Enable" button). On iOS it
// only works in the Home Screen app (16.4+), never in a Safari tab.

const push = {
  key: null,        // server VAPID public key (base64url); null until fetched
  serverOn: null,   // server has Web Push enabled
  sub: null,        // current PushSubscription
  busy: false,
};

function isIOS() {
  return /iPad|iPhone|iPod/.test(navigator.userAgent) ||
    (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1); // iPadOS reports as a Mac
}

function isStandalone() {
  return navigator.standalone === true || window.matchMedia("(display-mode: standalone)").matches;
}

function pushSupported() {
  return "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;
}

function b64ToBytes(s) {
  const pad = "=".repeat((4 - (s.length % 4)) % 4);
  const raw = atob((s + pad).replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(raw, (c) => c.charCodeAt(0));
}

function sameKey(sub, key) {
  const k = sub.options && sub.options.applicationServerKey;
  if (!k || !key) return true; // cannot tell; assume it matches
  const a = new Uint8Array(k), b = b64ToBytes(key);
  return a.length === b.length && a.every((v, i) => v === b[i]);
}

// pushState names what the panel should show.
function pushState() {
  if (isIOS() && !isStandalone()) return "ios-install";
  if (!pushSupported()) return isIOS() ? "ios-old" : "unsupported";
  if (push.serverOn === false) return "server-off";
  if (push.serverOn === null) return "checking";
  if (Notification.permission === "denied") return "denied";
  return push.sub ? "on" : "off";
}

const PUSH_TEXT = {
  "ios-install": "On iPhone and iPad, notifications only work in the Home Screen app. In Safari, tap Share, then “Add to Home Screen”, and open Comebye from your Home Screen.",
  "ios-old": "Notifications need iOS 16.4 or later, in the Home Screen app.",
  unsupported: "This browser does not support Web Push notifications.",
  "server-off": "Web Push is turned off on the server.",
  checking: "Checking…",
  denied: "Notifications are blocked for this app. Allow them in the system or browser settings, then reload.",
  off: "Off. Get a notification when an agent needs input or finishes.",
  on: "On for this device. You are notified when an agent needs input or finishes, unless you are looking at it.",
};

function renderPush() {
  const st = pushState();
  $("notify-status").textContent = PUSH_TEXT[st] || st;
  $("notify-enable").hidden = st !== "off";
  $("notify-test").hidden = st !== "on";
  $("notify-disable").hidden = st !== "on";
  for (const id of ["notify-enable", "notify-test", "notify-disable"]) $(id).disabled = push.busy;
  $("btn-notify").classList.toggle("on", st === "on");
}

async function postSubscription(sub) {
  await api("/api/push/subscribe", { method: "POST", body: JSON.stringify(sub.toJSON()) });
}

// initPush learns the server key and the current subscription, and
// re-registers an existing subscription so the server's copy stays fresh
// (e.g. after its state dir was reset).
async function initPush() {
  if (!pushSupported() || (isIOS() && !isStandalone())) { renderPush(); return; }
  try {
    const k = await api("/api/push/key");
    push.serverOn = !!k.enabled;
    push.key = k.key || null;
  } catch (e) {
    renderPush();
    return;
  }
  try {
    const reg = await navigator.serviceWorker.ready;
    let sub = await reg.pushManager.getSubscription();
    if (sub && push.serverOn && !sameKey(sub, push.key)) {
      // The server's VAPID key changed: the old subscription is useless.
      await sub.unsubscribe().catch(() => {});
      sub = null;
      if (Notification.permission === "granted") {
        sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64ToBytes(push.key) }).catch(() => null);
      }
    }
    push.sub = sub;
    if (sub && push.serverOn) await postSubscription(sub);
  } catch (e) {
    // Leave the state as found; the panel offers Enable again.
  }
  renderPush();
}

async function enablePush() {
  if (push.busy) return;
  push.busy = true;
  renderPush();
  try {
    // Called first, straight from the tap: iOS only shows the permission
    // prompt from a user gesture.
    const perm = await Notification.requestPermission();
    if (perm !== "granted") {
      toast(perm === "denied" ? "notifications blocked" : "notifications not allowed", true);
      return;
    }
    if (!push.key) throw new Error("server key unavailable");
    const reg = await navigator.serviceWorker.ready;
    const sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64ToBytes(push.key) });
    await postSubscription(sub);
    push.sub = sub;
    toast("notifications on");
  } catch (e) {
    toast("could not enable notifications: " + e.message, true);
  } finally {
    push.busy = false;
    renderPush();
  }
}

async function disablePush() {
  if (push.busy || !push.sub) return;
  push.busy = true;
  renderPush();
  const sub = push.sub;
  try {
    await api("/api/push/unsubscribe", { method: "POST", body: JSON.stringify({ endpoint: sub.endpoint }) }).catch(() => {});
    await sub.unsubscribe();
    push.sub = null;
    toast("notifications off");
  } catch (e) {
    toast("could not turn off: " + e.message, true);
  } finally {
    push.busy = false;
    renderPush();
  }
}

async function testPush() {
  if (push.busy || !push.sub) return;
  push.busy = true;
  renderPush();
  try {
    const r = await api("/api/push/test", { method: "POST", body: JSON.stringify({ endpoint: push.sub.endpoint }) });
    if (r.sent > 0) toast("test sent");
    else toast("test failed: " + ((r.results && r.results[0] && r.results[0].error) || "unknown error"), true);
  } catch (e) {
    if (e.code === "not_subscribed") {
      // The server lost this subscription; register it again.
      await postSubscription(push.sub).then(() => toast("re-registered, try again"), () => toast("test failed", true));
    } else {
      toast("test failed: " + e.message, true);
    }
  } finally {
    push.busy = false;
    renderPush();
  }
}

function toggleNotifyPanel(show) {
  const panel = $("notify-panel");
  const open = show ?? panel.hidden;
  if (open === !panel.hidden) return;
  panel.hidden = !open;
  $("btn-notify").setAttribute("aria-expanded", String(open));
  if (open) {
    renderPush();
    if (push.serverOn === null) initPush();
    // Below 1100px the bell is not in the header (it is ⋮'s Notifications): the panel opens from ⋮ then.
    placePop("notify", POPS.notify.trigger());
    popOpened("notify");
    (popItems(panel)[0] || panel.querySelector(".pop-x")).focus();
  } else {
    popClosed("notify");
  }
}
