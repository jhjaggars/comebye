// Comebye, launching an agent (the + sheet, a Page's chat) and starting the app (the wiring that runs at
// DOMContentLoaded). It loads last. One of the app's plain scripts, loaded in web.Shell's order; see the top of
// core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ PAGE_HASH TEST_POLL_MS UNAUTHORIZED_MSG agentId agentsFailed api baseName cacheFlush cacheRestore
//         cacheViewer connectEvents copySrc esc escAttr fleetAction fleetRefresh gate gateEnd hostStatus initPopovers
//         listedHosts lsGet lsSet maybeReload multiListed noteVersion onNavClick patchHTML refreshAgents reportPresence
//         resume route routedAgent setConn setView startSafetyPoll startWatchdog state stripSoon suspendEvents
//         testReady toast toggleFleetMenu viewFromHash vt vtKey vtRoute vtRun
//   list: LIST_COLLAPSED_KEY desktopMQ hostSel initHostPicker initListFilter isDesktop ledger loadLedger
//         markSelectedRow onListArrow renderList setListCollapsed
//   chat: activity attachImages cancelRestart closeDetail closeFresh closeMark closeRestart closeRowMenu closeSwitch
//         ctxDetail detailTranscript hideSubview initChatPick loadChat normalizeComposer onComposerDrop onComposerPaste
//         onToolKey openChatPick openDetail openFresh openRestart openSubview openSwitch outputAbort outputBusy
//         pasteImageFromClipboard refreshOutput refreshView renderPlanStrip renderSwitch rowMenuMark rowMenuTranscript
//         sendKeys sendPrompt showTerminal stopMode subagentTimer submitFresh submitMark submitRestart submitSwitch sw
//         syncTermButton toggleAttachMenu toggleDetailMenu toggleKeypad toggleMark toggleRole unmarkAgent
//         updateSendButton
//   todo: RV_CHAT_TITLE initPlanScreen initPlans onTodoChange onTodoClick onTodoInput onTodoKey renderTodos rsActive
//         rsPlace rsTeardown todos
//   removals: closeParkAll closeParkSheet closeReview initArchived loadParked openReview parkAgentUI parkAll
//             renderParkAll renderReview review reviewAction reviewOpenIds runSweep sendParkToRemoval submitParkAll
//             submitResume sweep sweepAction togglePin
//   pages: initPages pgs
//   transcripts: initRecall
//   status: closeRunLog initStatusScreen onStatusClick onStatusToggle openRunLog openStatusScreen runHistOpen
//           syncStatusScreen
//   usage: initUsage
//   peers: initPeers
//   provisioning: apiWake phEnsure wakeAction wakeOf
//   releases: relBackground
//   settings: applyFont applyTheme disablePush enablePush initFontPanel initPush initSettings initThemePanel testPush
//             toggleNotifyPanel toggleThemePanel
"use strict";

/* ---------- launching a new agent ---------- */
//
// "+" in the list header opens a sheet: pick a host (on a hub), browse to
// a directory inside that host's launch roots, pick an agent kind, and
// optionally name it and give it a first prompt. The server opens a
// workspace there and starts the agent; the app then opens its chat once
// it shows up in the agent list. Like "View steps", the sheet is a
// history entry, so Back (or Escape) closes it.

const launch = {
  open: false,
  host: null,   // host the sheet launches on
  opts: null,   // /launch/options answer for that host
  path: "",     // directory being browsed ("" = the roots)
  pathLabel: "",
  dir: null,    // chosen directory (dirLabel: as shown, with ~)
  dirLabel: "",
  kind: null,
  busy: false,
  seq: 0,       // bumped per host/listing, so a slow answer for an old one is dropped
  mode: null,   // "agent" (in a directory) or "worker" (a handoff: new branch and worktree)
  repos: null,  // the host's git repositories, for worker mode
  repoSeq: 0,
  model: "",    // chosen model ("" = the agent's own default: no flag is passed)
  thinking: "", // chosen pi thinking level ("" = pi's default)
  cat: null,    // the host's model catalog for the kind ({loading} or {error} while not known)
  catSeq: 0,
  picking: false, // the model list is open
  q: "",        // its search text
  scope: "",    // coordinator mode: the chosen scope ("" = none: read-only once labels exist)
  scopeKey: "", // host|kind|model the scope options are for
  scopeOpts: null, // GET /api/labels/scopes answer ({enabled:false}: no labels, no scope asked)
};

const LAUNCH_MODE_KEY = "comebye-launch-mode";

// workerMode: the sheet hands work to a new worker (needs the ledger).
function workerMode() { return ledger.on === true && launch.mode === "worker"; }
// coordMode: the sheet starts a coordinator (the hub records its role).
function coordMode() { return ledger.on === true && launch.mode === "coordinator"; }
const LAUNCH_MODES = new Set(["agent", "worker", "coordinator"]);

// harnessFor mirrors the server's playbook flavor for an agent kind.
function harnessFor(kind) { return kind === "pi" || kind === "claude" ? kind : "generic"; }

// validBranch mirrors the server's conservative branch-name rule.
function validBranch(b) {
  if (!/^[A-Za-z0-9][A-Za-z0-9._\/-]{0,99}$/.test(b) || b === "HEAD" || b.includes("..") || b.includes("//") || /[/.]$/.test(b)) return false;
  return b.split("/").every((p) => !p.startsWith(".") && !p.startsWith("-") && !p.endsWith(".lock"));
}

/* ---- the model picker ---- */
//
// After the agent kind, the sheet offers the models that kind can start
// with on the chosen host (GET .../models?kind=K). "Default" is the
// default: no flag is passed and the agent uses its own configured model.
// The last choice per host and kind is remembered on this device: model
// names are a host's own (pi's providers are what that host's pi is set up
// with), so a choice made for one host is never sent to another.

const MODEL_KEY = "comebye-model-";
// modelKey is where the choice for the sheet's host and kind is kept.
function modelKey() { return MODEL_KEY + (launch.host || state.localHost || "") + ":" + launch.kind; }
// listOnly: only a listed model can be used. pi's list is exact, and the
// server refuses a pi model its host does not list whenever it has a list.
function listOnly(cat) { return !!cat && (cat.exact || (cat.kind === "pi" && (cat.models || []).length > 0)); }
const MODEL_RE = /^[A-Za-z0-9][A-Za-z0-9._:\/@+-]{0,127}$/;
const THINKING_LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];

// supportsModel: the host's server says this kind takes a model.
// hostKindDefault: the model and thinking level this host starts a kind with
// when the request names none (its settings).
function hostKindDefault() {
  const o = launch.opts;
  return (o && o.kind_settings && launch.kind && o.kind_settings[launch.kind]) || {};
}

function supportsModel() {
  const o = launch.opts;
  return !!(o && o.enabled && launch.kind && (o.model_kinds || []).includes(launch.kind));
}

function modelsBase(host) {
  return !host || host === state.localHost ? "/api/models" : `/api/hosts/${encodeURIComponent(host)}/models`;
}

function rememberModel() {
  if (!launch.kind) return;
  try {
    if (!launch.model && !launch.thinking) localStorage.removeItem(modelKey());
    else localStorage.setItem(modelKey(), JSON.stringify({ model: launch.model, thinking: launch.thinking }));
  } catch {}
}

// kindChosen restores the kind's remembered model and fetches its catalog.
async function kindChosen() {
  launch.model = "";
  launch.thinking = "";
  launch.picking = false;
  launch.q = "";
  launch.cat = null;
  const seq = ++launch.catSeq;
  if (!supportsModel()) { renderLaunchForm(); return; }
  try {
    const m = JSON.parse(lsGet(modelKey()) || "null");
    if (m && typeof m.model === "string" && MODEL_RE.test(m.model)) launch.model = m.model;
    if (m && THINKING_LEVELS.includes(m.thinking) && launch.kind === "pi") launch.thinking = m.thinking;
  } catch {}
  launch.cat = { loading: true };
  renderLaunchForm();
  const kind = launch.kind;
  let cat;
  try {
    const d = await api(modelsBase(launch.host) + "?kind=" + encodeURIComponent(kind));
    cat = (d.catalogs || [])[0] || { error: "the host sent no model list" };
  } catch (e) {
    cat = { error: e.message };
  }
  if (seq !== launch.catSeq) return;
  launch.cat = cat;
  // A remembered model this host does not have (a different host, or
  // removed since): back to the default rather than failing the launch.
  if (launch.model && listOnly(cat) && !(cat.models || []).some((m) => m.id === launch.model)) {
    launch.model = "";
    toast(`That model is not available on ${launch.host || "this host"}: using the default`);
  }
  renderLaunchForm();
}

function pickModel(id) {
  launch.model = id;
  launch.picking = false;
  launch.q = "";
  rememberModel();
  renderLaunchForm();
  $("ln-model-btn").focus();
}

function togglePicker() {
  launch.picking = !launch.picking;
  launch.q = "";
  $("ln-model-q").value = "";
  renderLaunchForm();
  if (launch.picking) {
    // Bring the list up under the header so it has room above the keyboard.
    $("ln-model-label").scrollIntoView({ block: "start" });
    $("ln-model-q").focus({ preventScroll: true });
  }
}

// modelRow is one row of the list; note is a second line.
function modelRow(id, label, selected, { note = "", badge = "", plain = false } = {}) {
  return `<button type="button" class="ln-model${plain ? " plain" : ""}" role="option" aria-selected="${id === selected}" data-model="${esc(id)}">` +
    `<span class="ln-mname">${esc(label)}${note ? `<span class="ln-mnote">${esc(note)}</span>` : ""}</span>${badge}</button>`;
}

// fillModelList draws a catalog into list: grouped by provider, filtered by
// the search text, the host's default marked. withDefault adds the
// "Default: pass no flag" row (a launch has one, a running agent does not).
function fillModelList(list, cat, query, selected, withDefault) {
  cat = cat || {};
  if (cat.loading) { list.innerHTML = '<div class="ln-empty">Loading models…</div>'; return; }
  const q = query.trim().toLowerCase();
  const terms = q.split(/\s+/).filter(Boolean);
  const models = (cat.models || []).filter((m) => {
    const hay = `${m.provider || ""} ${m.id} ${m.name || ""}`.toLowerCase();
    return terms.every((t) => hay.includes(t));
  });
  let html = "";
  if (withDefault && !q) {
    const dn = cat.default ? `currently ${cat.default}` : "the agent's own setting";
    html += modelRow("", "Default", selected, { note: `No flag is passed: ${dn}`, plain: true });
  }
  let prov = null;
  for (const m of models) {
    const p = m.provider || "Models";
    if (p !== prov) { html += `<div class="ln-head">${esc(p)}</div>`; prov = p; }
    const badges = (m.id === cat.default ? '<span class="ln-badge dflt">default</span>' : "") +
      (m.thinking ? '<span class="ln-badge" title="reasoning model">thinking</span>' : "");
    html += modelRow(m.id, m.provider && m.id.startsWith(m.provider + "/") ? m.id.slice(m.provider.length + 1) : m.id, selected, { note: m.note, badge: badges });
  }
  // A name that is not listed can still be typed unless the list is exact.
  const typed = query.trim();
  const canType = typed && !listOnly(cat) && MODEL_RE.test(typed) && !(cat.models || []).some((m) => m.id === typed);
  if (canType) html += `<div class="ln-head">Other</div>` + modelRow(typed, `Use “${typed}”`, selected, { plain: true });
  if (!html || (q && !models.length && !canType)) html = `<div class="ln-empty">No model matches “${esc(typed)}”</div>`;
  list.innerHTML = html;
}

function renderModelList() { fillModelList($("ln-mlist"), launch.cat, launch.q, launch.model, true); }

function renderModelBlock() {
  const block = $("ln-model-block");
  const show = supportsModel();
  block.hidden = !show;
  if (!show) return;
  const cat = launch.cat || {};
  const val = $("ln-model-val");
  if (launch.model) {
    val.textContent = launch.model;
    val.classList.add("set");
  } else {
    const hd = hostKindDefault();
    val.textContent = hd.model ? `Host default (${hd.model})` : cat.default ? `Default (${cat.default})` : "Default";
    val.classList.remove("set");
  }
  // Like a model pill with its effort beside it: pi's thinking level, muted.
  $("ln-model-think").textContent = launch.kind === "pi" ? (launch.thinking || hostKindDefault().thinking || cat.default_thinking || "") : "";
  $("ln-model-btn").setAttribute("aria-expanded", String(launch.picking));
  $("ln-picker").hidden = !launch.picking;
  if (launch.picking) renderModelList();
  let note = "";
  if (cat.error) note = `Could not list models (${cat.error}). ${launch.kind === "pi" ? "" : "You can still type a name. "}Default still works.`;
  else if (!launch.model && hostKindDefault().model) note = `${launch.host || "This host"} starts ${launch.kind} with ${hostKindDefault().model} unless you choose another model. Change it under Peers.`;
  else if (!launch.model) note = "Default passes no flag: the agent uses its own setting.";
  else {
    const m = (cat.models || []).find((x) => x.id === launch.model);
    if (m && launch.kind === "pi" && !m.thinking && launch.thinking && launch.thinking !== "off") note = "This model does not reason: the thinking level has no effect.";
  }
  $("ln-model-note").textContent = note;
  const think = launch.kind === "pi";
  $("ln-thinking").hidden = !think;
  if (think) {
    const hdt = hostKindDefault().thinking, dt = hdt || cat.default_thinking;
    const dflt = dt ? `${hdt ? "Host default" : "Default"} (${dt})` : "Default";
    $("ln-think-chips").innerHTML = [["", dflt], ...(cat.thinking_levels || THINKING_LEVELS).map((l) => [l, l])].map(([v, label]) =>
      `<button type="button" class="hf-chip" data-think="${esc(v)}" aria-pressed="${v === launch.thinking}">${esc(label)}</button>`).join("");
  }
}

// withModel adds the chosen model (and pi's thinking level) to a request.
function withModel(body) {
  if (!supportsModel()) return body;
  if (launch.model) body.model = launch.model;
  if (launch.kind === "pi" && launch.thinking) body.thinking = launch.thinking;
  return body;
}

function setLaunchMode(mode) {
  if (!LAUNCH_MODES.has(mode)) return;
  launch.mode = mode;
  lsSet(LAUNCH_MODE_KEY, mode);
  if (mode === "worker" && !launch.repos) loadRepos(launch.host);
  renderLaunchForm();
}

async function loadRepos(host) {
  const seq = ++launch.repoSeq;
  launch.repos = null;
  renderLaunchForm();
  const base = !host || host === state.localHost ? "/api/repos" : `/api/hosts/${encodeURIComponent(host)}/repos`;
  let d;
  try {
    d = await api(base);
  } catch (e) {
    if (seq !== launch.repoSeq) return;
    launch.repos = [];
    $("hw-repo-note").textContent = e.message;
    renderLaunchForm();
    return;
  }
  if (seq !== launch.repoSeq) return;
  launch.repos = Array.isArray(d.repos) ? d.repos : [];
  $("hw-repo-note").textContent = launch.repos.length ? "" : "No git repositories in this host's launch roots";
  renderLaunchForm();
}

function chosenRepo() {
  const p = $("hw-repo").value;
  return (launch.repos || []).find((r) => r.path === p) || null;
}

function renderWorkerFields() {
  const sel = $("hw-repo");
  const repos = launch.repos;
  const keep = sel.value;
  const sig = repos ? repos.map((r) => r.path).join("\n") : "loading";
  if (sel.dataset.sig !== sig) {
    sel.dataset.sig = sig;
    sel.innerHTML = !repos ? "<option value=\"\">Loading…</option>"
      : '<option value="">Choose a repository</option>' + repos.map((r) =>
        `<option value="${esc(r.path)}">${esc(r.name)} — ${esc(r.label || r.path)}</option>`).join("");
    if (repos && repos.some((r) => r.path === keep)) sel.value = keep;
  }
  const repo = chosenRepo();
  $("hw-base").placeholder = repo && repo.default_branch ? `Default: ${repo.default_branch}` : "Default: the default branch";
  const branch = $("hw-branch").value.trim();
  const branchOk = !branch || validBranch(branch);
  $("hw-branch").setAttribute("aria-invalid", String(!branchOk));
  $("hw-branch-hint").hidden = branchOk;
  const base = $("hw-base").value.trim();
  const baseOk = !base || validBranch(base);
  $("hw-base").setAttribute("aria-invalid", String(!baseOk));
  $("hw-base-hint").hidden = baseOk;
  $("hw-path").textContent = repo && branch && branchOk
    ? `New worktree ~/.worktrees/${repo.name}/${branch.replace(/\//g, "-")}, branch ${branch} from ${base || repo.default_branch || "the default branch"}`
    : "";
  return !!repo && !!branch && branchOk && baseOk && !!$("hw-brief").value.trim();
}

const AGENT_NAME_RE = /^[a-z][a-z0-9_-]{0,31}$/;

// launchBase is the API base for launching on host.
function launchBase(host) {
  return !host || host === state.localHost ? "/api/launch" : `/api/hosts/${encodeURIComponent(host)}/launch`;
}

// defaultLaunchName mirrors the server's default name (before any -2
// suffix for a name that is taken).
function defaultLaunchName(dir) {
  let n = baseName(dir).toLowerCase().replace(/[^a-z0-9_]+/g, "-").replace(/^[-_]+|[-_]+$/g, "");
  if (!/^[a-z]/.test(n)) n = ("agent-" + n).replace(/-+$/, "");
  return n.length > 28 ? n.slice(0, 28).replace(/[-_]+$/, "") : n;
}

function openLaunch() {
  if (launch.open) return;
  launch.open = true;
  history.pushState({ launch: true }, "", location.href);
  const f = hostSel();
  launch.host = f.length === 1 ? f[0] : state.localHost;
  // A hub-only hub starts nothing itself: begin on the first host that can.
  const hosting = (state.hosts || []).find((h) => h.name === launch.host);
  if (hosting && hosting.no_agents) {
    const other = state.hosts.find((h) => !h.no_agents && (h.local || h.status === "ok"));
    if (other) launch.host = other.name;
  }
  if (!launch.mode) {
    const m = lsGet(LAUNCH_MODE_KEY);
    launch.mode = LAUNCH_MODES.has(m) ? m : "agent";
  }
  $("ln-name").value = "";
  $("ln-prompt").value = "";
  $("hw-branch").value = "";
  $("hw-base").value = "";
  $("hw-brief").value = "";
  $("launch").hidden = false;
  document.body.classList.add("sheet-open");
  setLaunchHost(launch.host);
  $("ln-close").focus();
}

function hideLaunch() {
  launch.open = false;
  launch.seq++;
  launch.catSeq++;
  launch.picking = false;
  $("launch").hidden = true;
  document.body.classList.remove("sheet-open");
  if (!state.selected) $("btn-launch").focus();
  maybeReload(); // a deploy noticed while the sheet was open
}

// closeLaunch pops the sheet's history entry (popstate -> syncLaunch).
function closeLaunch() {
  if (launch.busy) return;
  if (history.state && history.state.launch) history.back();
  else hideLaunch();
}

function syncLaunch() {
  if (launch.open && !(history.state && history.state.launch)) hideLaunch();
}

function renderLaunchHosts() {
  const nav = $("ln-hosts");
  if (!multiListed()) { nav.hidden = true; nav.innerHTML = ""; return; }
  if (state.hosts.some((h) => !h.local && h.status !== "ok")) phEnsure(); // is a down host stopped? (the tag and Start follow)
  patchHTML(nav, listedHosts().map((h) => { // patched: a poll keeps each chip the same element (a tap on one lands)
    const wx = wakeOf(h); // a stopped worker can be picked: launching starts it (issue #66)
    const down = !h.local && h.status !== "ok" && !wx;
    const off = down || h.no_agents; // a hub-only hub starts nothing itself
    const tag = wx ? ` <small class="ln-wk ${esc(wx.kind)}">${esc(wx.kind === "stopped" ? "stopped" : wx.kind === "starting" ? "starting…" : "failed to start")}</small>` : "";
    return `<button type="button" class="hf-chip${down ? " down" : ""}${wx ? " wk-" + esc(wx.kind) : ""}" data-host="${esc(h.name)}"` +
      `${h.no_agents ? ' title="This hub hosts no agents"' : ""}` +
      ` aria-pressed="${launch.host === h.name}"${off ? " disabled" : ""}>${esc(h.name)}${tag}</button>`;
  }).join(""));
  nav.hidden = false;
}

// A stopped worker has no folders to list: its disk is off. Picking it shows
// that, with a Start button; launching on it (after the folder list is back,
// or from a folder chosen before it stopped) starts it through the wake.
function launchHostStopped(host) {
  const h = hostStatus(host);
  return !!h && !!wakeOf(h);
}
function renderLaunchStopped(host) {
  const h = hostStatus(host), x = h && wakeOf(h);
  if (!x) return;
  const msg = x.kind === "starting" ? `Starting ${host}…` : x.kind === "failed" ? `${host} did not start: ${x.reason}` : `${host} is stopped. Start it to choose a folder; launching on it also starts it (about 2 minutes).`;
  // Patched: the wake's poll redraws this every 1.5 s, and the Start button stays the same element through it.
  patchHTML($("ln-list"), `<div class="ln-empty wk-launch" data-wk-launch="${esc(host)}"><p>${esc(msg)}</p>${wakeAction(h, x)}</div>`);
}

async function setLaunchHost(host) {
  launch.host = host;
  launch.opts = null;
  launch.dir = null;
  launch.kind = null;
  launch.path = "";
  launch.repos = null;
  launch.cat = null;
  launch.catSeq++;
  if (workerMode()) loadRepos(host);
  const seq = ++launch.seq;
  renderLaunchHosts();
  renderLaunchForm();
  $("ln-crumb").textContent = "";
  if (launchHostStopped(host)) { renderLaunchStopped(host); return; }
  $("ln-list").innerHTML = '<div class="ln-empty">Loading…</div>';
  let o;
  try {
    o = await api(launchBase(host) + "/options");
  } catch (e) {
    if (seq !== launch.seq) return;
    $("ln-list").innerHTML = `<div class="ln-empty">${esc(e.message)}</div>`;
    return;
  }
  if (seq !== launch.seq) return;
  launch.opts = o;
  launch.kind = o.default_kind || (o.kinds || [])[0] || null;
  kindChosen();
  if (!o.enabled) {
    $("ln-list").innerHTML = `<div class="ln-empty">${esc(o.reason || "Launching is not available on this host")}</div>`;
    return;
  }
  // One root: start inside it rather than on a list of one.
  browseLaunch(o.roots.length === 1 ? o.roots[0].path : "");
}

function dirRow(d, recent) {
  const git = d.git ? '<span class="ln-git" title="git repository">git</span>' : "";
  const name = recent ? (d.label || d.path) : (d.name || d.label || d.path);
  return `<button type="button" class="ln-dir${recent ? " recent" : ""}" data-path="${esc(d.path)}" data-label="${esc(d.label || d.path)}">` +
    `<span class="ln-dname">${esc(name)}</span>${git}<span class="ln-chev" aria-hidden="true">›</span></button>`;
}

async function browseLaunch(path) {
  const o = launch.opts;
  if (!o || !o.enabled) return;
  const seq = ++launch.seq;
  launch.path = path;
  const startPath = o.roots.length === 1 ? o.roots[0].path : "";
  const recent = path === startPath && o.recent && o.recent.length
    ? '<div class="ln-head">Recent</div>' + o.recent.map((d) => dirRow(d, true)).join("") +
      `<div class="ln-head">${path ? esc(o.roots[0].label) : "Roots"}</div>`
    : "";
  let d;
  if (!path) {
    d = { path: "", entries: o.roots };
  } else {
    try {
      d = await api(launchBase(launch.host) + "/dirs?path=" + encodeURIComponent(path));
    } catch (e) {
      if (seq !== launch.seq) return;
      toast(e.message, true);
      return;
    }
  }
  if (seq !== launch.seq) return;
  launch.path = d.path;
  const atRoot = !d.parent;
  const canUp = !!d.parent || (d.path && o.roots.length > 1);
  $("ln-up").disabled = !canUp;
  $("ln-up").dataset.path = d.parent || "";
  launch.pathLabel = d.label || d.path;
  // Right-to-left so a long path is cut at its start, with the text itself
  // isolated left-to-right so "~/code" is not reordered.
  $("ln-crumb").innerHTML = `<bdi dir="ltr">${esc(d.path ? launch.pathLabel : "Launch roots")}</bdi>`;
  $("ln-crumb").title = d.path || "";
  $("ln-use").hidden = !d.path;
  const rows = (d.entries || []).map((e) => dirRow(e, false)).join("");
  $("ln-list").innerHTML = recent + (rows ||
    `<div class="ln-empty">${atRoot && !d.path ? "No launch roots" : "No subdirectories"}</div>`) +
    (d.truncated ? '<div class="ln-empty">Only the first entries are shown</div>' : "");
  $("ln-list").scrollTop = 0;
  renderLaunchForm();
}

function chooseLaunchDir(path, label) {
  launch.dir = path;
  launch.dirLabel = label || path;
  renderLaunchForm();
}

function renderLaunchForm() {
  const o = launch.opts;
  const kinds = (o && o.enabled && o.kinds) || [];
  // The host's own default agent is marked, so a choice of another is deliberate.
  const hostDefault = o && (o.default_source === "setting" || o.default_source === "flag") ? o.default_kind : "";
  $("ln-kinds").innerHTML = kinds.map((k) =>
    `<button type="button" class="hf-chip" data-kind="${esc(k)}" aria-pressed="${k === launch.kind}"${k === hostDefault ? ' title="This host\'s default agent"' : ""}>${esc(k)}${k === hostDefault ? ' <small class="ln-defmark">default</small>' : ""}</button>`).join("") ||
    '<span class="ln-muted">—</span>';
  const chosen = $("ln-chosen");
  if (launch.dir) {
    chosen.textContent = launch.dirLabel;
    chosen.title = launch.dir;
    chosen.classList.add("set");
  } else {
    chosen.textContent = "No directory chosen yet";
    chosen.title = "";
    chosen.classList.remove("set");
  }
  $("ln-use").setAttribute("aria-pressed", String(!!launch.path && launch.dir === launch.path));
  $("ln-use").textContent = launch.path && launch.dir === launch.path ? "✓ Using this directory" : "Use this directory";
  $("ln-name").placeholder = launch.dir ? defaultLaunchName(launch.dir) : "Default: the directory's name";
  const name = $("ln-name").value.trim();
  const nameOk = !name || AGENT_NAME_RE.test(name);
  $("ln-name").setAttribute("aria-invalid", String(!nameOk));
  $("ln-name-hint").hidden = nameOk;
  renderModelBlock();
  const worker = workerMode();
  const coord = coordMode();
  $("ln-mode").hidden = ledger.on !== true;
  $("ln-mode").querySelectorAll("button[data-mode]").forEach((b) =>
    b.setAttribute("aria-pressed", String(b.dataset.mode === (worker ? "worker" : coord ? "coordinator" : "agent"))));
  $("ln-dir-block").hidden = worker || coord;
  $("ln-agent-extra").hidden = worker || coord;
  $("hw-top").hidden = !worker;
  $("hw-bottom").hidden = !worker;
  $("co-block").hidden = !coord;
  $("ln-title").textContent = worker ? "Hand off to a worker" : coord ? "Start a coordinator" : "New agent";
  $("ln-go").textContent = worker ? "Hand off" : coord ? "Start coordinator" : "Launch";
  if (coord) {
    const host = launch.host || state.localHost || "this host";
    const dir = (o && o.coordinator_dir) || "~";
    $("co-note").innerHTML = `Starts an agent named <b>coordinator</b> in <code>${esc(dir)}</code> on <b>${esc(host)}</b> ` +
      `and asks it to run <code>comebye playbook --harness ${esc(harnessFor(launch.kind))}</code>. ` +
      "It hands work to workers and follows them in the ledger; " +
      "removing anything stays with you.";
    renderCoordScope();
    $("ln-go").disabled = launch.busy || !launch.kind || !(o && o.enabled);
    return;
  }
  if (worker) {
    const ready = renderWorkerFields();
    $("ln-go").disabled = launch.busy || !ready || !launch.kind || !(o && o.enabled);
    return;
  }
  $("ln-go").disabled = launch.busy || !launch.dir || !launch.kind || !nameOk;
}

async function submitLaunch() {
  if (workerMode()) return submitHandoff();
  if (coordMode()) return submitCoordinator();
  if (launch.busy || !launch.dir || !launch.kind) return;
  const host = launch.host;
  const kind = launch.kind;
  const body = withModel({ dir: launch.dir, kind });
  const name = $("ln-name").value.trim();
  if (name) body.name = name;
  const prompt = $("ln-prompt").value;
  if (prompt.trim()) body.prompt = prompt;
  launch.busy = true;
  $("launch").classList.add("busy");
  $("ln-status").textContent = `Creating workspace and starting ${kind}…`;
  renderLaunchForm();
  let r;
  try {
    const post = () => apiWake(host, launchBase(host), { method: "POST", timeout: 180000, body: JSON.stringify(body) }, (h) => { $("ln-status").textContent = `Starting ${h}…`; });
    try { r = await post(); } catch (e) {
      // A folder new to the host: asked about once, then the same launch again with the yes.
      if (e.code !== "folder_not_trusted") throw e;
      if (!confirm("Trust this folder?\n\n" + e.message)) { $("ln-status").textContent = ""; return; }
      body.trust = true;
      r = await post();
    }
  } catch (e) {
    toast(e.message, true);
    $("ln-status").textContent = "";
    return;
  } finally {
    launch.busy = false;
    $("launch").classList.remove("busy");
    renderLaunchForm();
  }
  $("ln-status").textContent = "";
  if (r.prompt_error) toast(r.prompt_error, true);
  else if (r.prompt_note) toast(r.prompt_note);
  // Leave the sheet in place of its history entry, then open the chat.
  if (history.state && history.state.launch) history.replaceState(null, "", location.pathname + location.search);
  hideLaunch();
  const pane = r.agent && r.agent.pane_id;
  if (pane) openLaunched(host, pane, r.agent.name || kind);
}

// submitHandoff hands the brief to a new worker on the chosen host: the hub
// creates (or reopens) the branch's worktree there, starts the agent in it,
// sends the brief in the handoff template and records it in the ledger.
async function submitHandoff() {
  const repo = chosenRepo();
  const branch = $("hw-branch").value.trim();
  const brief = $("hw-brief").value;
  if (launch.busy || !repo || !launch.kind || !validBranch(branch) || !brief.trim()) return;
  const host = launch.host || state.localHost;
  const kind = launch.kind;
  // The hub refuses a claude or pi handoff that names no model: say so before the round trip.
  if (!launch.model && (kind === "claude" || kind === "pi")) {
    toast("Choose a model first: Sonnet for ordinary work, Opus for hard design or debugging", true);
    return;
  }
  const body = withModel({ host, repo: repo.path, branch, kind, brief });
  const base = $("hw-base").value.trim();
  if (base) body.base = base;
  launch.busy = true;
  $("launch").classList.add("busy");
  $("ln-status").textContent = `Creating the worktree and starting ${kind}…`;
  renderLaunchForm();
  let r;
  try {
    r = await api("/api/handoffs", { method: "POST", body: JSON.stringify(body) });
  } catch (e) {
    toast(e.message, true);
    $("ln-status").textContent = "";
    return;
  } finally {
    launch.busy = false;
    $("launch").classList.remove("busy");
    renderLaunchForm();
  }
  $("ln-status").textContent = "";
  if (r.entry && r.entry.error) toast(r.entry.error, true);
  if (history.state && history.state.launch) history.replaceState(null, "", location.pathname + location.search);
  hideLaunch();
  ledger.loadedAt = 0;
  loadLedger();
  const a = r.worker && r.worker.agent;
  if (a && a.pane_id) openLaunched(host, a.pane_id, a.name || branch);
}

// renderCoordScope draws the coordinator's scope choice: the hub says which
// scopes suit the chosen host's and model's side (GET /api/labels/scopes), and
// the ones that do not are off with the reason. With no labels the hub checks
// no scope, and the form asks for none.
function renderCoordScope() {
  const host = launch.host || state.localHost || "";
  const key = `${host}|${launch.kind || ""}|${launch.model || ""}`;
  if (launch.scopeKey !== key) {
    launch.scopeKey = key;
    launch.scopeOpts = null;
    const q = new URLSearchParams({ host, kind: launch.kind || "", model: launch.model || "" });
    api(`/api/labels/scopes?${q}`).then((d) => {
      if (launch.scopeKey !== key) return;
      launch.scopeOpts = d || { enabled: false };
      renderCoordScope();
    }).catch(() => {
      if (launch.scopeKey !== key) return;
      launch.scopeOpts = { enabled: false };
      renderCoordScope();
    });
  }
  const d = launch.scopeOpts;
  const box = $("co-scope");
  box.hidden = !d || !d.enabled;
  if (box.hidden) return;
  const opts = Array.isArray(d.options) ? d.options : [];
  if (launch.scope && !opts.some((o) => o.ok && o.scope === launch.scope)) launch.scope = "";
  if (!launch.scope) {
    const first = opts.find((o) => o.ok && o.scope !== "read-only");
    launch.scope = first ? first.scope : "read-only";
  }
  $("co-scope-chips").innerHTML = opts.map((o) =>
    `<button type="button" class="hf-chip" data-scope="${escAttr(o.scope)}" aria-pressed="${String(o.scope === launch.scope)}"${o.ok ? "" : ` disabled title="${escAttr(o.why || "")}"`}>${esc(o.label)}</button>`).join("");
  $("co-scope-chips").querySelectorAll("button[data-scope]").forEach((b) => b.addEventListener("click", () => {
    launch.scope = b.dataset.scope;
    renderCoordScope();
  }));
  const off = opts.filter((o) => !o.ok).map((o) => o.label);
  let note = `This agent is ${esc(d.side || "")}-side: ${esc(d.why || "")}.`;
  if (off.length) note += ` ${esc(off.join(", "))} ${off.length === 1 ? "is" : "are"} off for it.`;
  if (launch.scope === "read-only") note += " Read-only: it may read, but every handoff and prompt it sends is refused.";
  note += " To scope it to some projects, use <code>comebye coordinator scope NAME project:…</code>.";
  $("co-scope-note").innerHTML = note;
}

// submitCoordinator starts a coordinator on the chosen host: the server
// picks the directory (-coordinator-dir), the name, the harness's
// permission arguments and a first prompt that points at the playbook,
// and the hub records the coordinator role.
async function submitCoordinator() {
  if (launch.busy || !launch.kind) return;
  const host = launch.host || state.localHost;
  const kind = launch.kind;
  launch.busy = true;
  $("launch").classList.add("busy");
  $("ln-status").textContent = `Starting a ${kind} coordinator…`;
  renderLaunchForm();
  let r;
  try {
    const body = withModel({ coordinator: true, kind });
    if (launch.scopeOpts && launch.scopeOpts.enabled && launch.scope) body.scope = launch.scope;
    r = await api(launchBase(host), { method: "POST", timeout: 180000, body: JSON.stringify(body) });
  } catch (e) {
    toast(e.message, true);
    $("ln-status").textContent = "";
    return;
  } finally {
    launch.busy = false;
    $("launch").classList.remove("busy");
    renderLaunchForm();
  }
  $("ln-status").textContent = "";
  if (r.prompt_error) toast(r.prompt_error, true);
  else if (r.prompt_note) toast(r.prompt_note);
  if (history.state && history.state.launch) history.replaceState(null, "", location.pathname + location.search);
  hideLaunch();
  ledger.loadedAt = 0;
  loadLedger(); // the new role
  const pane = r.agent && r.agent.pane_id;
  if (pane) openLaunched(host, pane, r.agent.name || "coordinator");
}

// pagesChat: "Chat about this" in the viewer. One tap starts the read-only
// helper (POST /api/pages/{id}/chat) and opens its conversation. A second tap
// while the first is starting does nothing.
const PAGE_CHAT_SAYS = {
  chat_no_readonly: "That kind of agent has no read-only mode. Pick it in “Chat with another agent…” and confirm to start it anyway.",
  chat_override_user_only: "Only you can start a helper that is not read-only.",
  chat_no_host: "No host can start a chat right now. Check that a computer running agents is online, then try again.",
  chat_rate: "You started several chats a moment ago. Wait a minute, then try again.",
  chat_host_away: "The computer that runs this page's chat is not answering. Try again in a moment, or start a new chat.",
};
// pgsChatGate: "Chat about this" is off, with its reason, for a Page whose
// helper would be a kind with no read-only mode (the route refuses it too).
// The answer is asked once per Page and kept until the view is left.
const pgsChatOff = new Map(); // page id -> reason ("" = on)
function pgsChatShow(id) {
  const why = pgsChatOff.get(id) || "";
  for (const sel of ["#pgs-chat", "#pgs-chatmi", "#pgs-chatnew", "#pgs-chatpick"]) {
    const b = $(sel.slice(1));
    if (!b) continue;
    if (why) { b.setAttribute("aria-disabled", "true"); b.title = why; b.classList.add("pgs-chatoff"); }
    else { b.removeAttribute("aria-disabled"); b.classList.remove("pgs-chatoff"); }
  }
  document.querySelectorAll(`.rv-chat[data-page="${id}"]`).forEach((b) => {
    if (why) { b.setAttribute("aria-disabled", "true"); b.title = why; b.classList.add("pgs-chatoff"); }
    else { b.removeAttribute("aria-disabled"); b.classList.remove("pgs-chatoff"); b.title = RV_CHAT_TITLE; }
  });
  const main = $("pgs-chat");
  if (main && !why) main.title = "Chat about this page: start a read-only helper";
}
// What the options route said about a Page: the host and kind a plain tap
// uses, whether that kind needs the user's say-so (needs_override), and every
// host with its kinds. The button is never greyed for a kind with no
// read-only mode: a tap asks first.
const pgsChatInfo = new Map(); // page id -> chat-options answer
function pgsChatGate(id) {
  if (pgsChatInfo.has(id)) { pgsChatShow(id); return; }
  api("/api/pages/" + encodeURIComponent(id) + "/chat-options").then((o) => {
    pgsChatInfo.set(id, o || {});
    pgsChatOff.set(id, "");
    pgsChatShow(id);
  }, () => {});
}
async function pagesChat(fresh, pageId, pick) {
  const pid = pageId || (pgs.route && pgs.route.id);
  if (!pid || pgs.chatBusy) return;
  if (pgsChatOff.get(pid)) { toast(pgsChatOff.get(pid), true); return; }
  // A plain tap that would start a kind with no read-only mode asks first.
  const info = pgsChatInfo.get(pid);
  if (!pick && info && info.needs_override && (fresh || !info.existing)) { openChatPick(pid, fresh); return; }
  pgs.chatBusy = true;
  $("pgs-chat")?.setAttribute("aria-busy", "true");
  document.querySelectorAll(".rv-chat").forEach((b) => b.setAttribute("aria-busy", "true"));
  toast(fresh ? "Starting a new chat about this page…" : "Opening the chat about this page…");
  try {
    const r = await api("/api/pages/" + encodeURIComponent(pid) + "/chat", { method: "POST", body: JSON.stringify(Object.assign(fresh ? { new: true } : {}, pick || {})), timeout: 180000 });
    const pane = r.agent && r.agent.pane_id;
    const label = r.name || "chat";
    let note = "";
    let done = "";
    if (r.reused === "open") done = r.page_note ? `Opened ${label}. ${r.page_note}` : `Opened ${label}`;
    else if (r.reused === "resumed") done = r.page_note ? `Resumed ${label}. ${r.page_note}` : `Resumed ${label}`;
    else if (r.replaced) done = `The earlier chat was closed, so ${label} is a new one.`;
    if (r.writable) done = (done ? done + " " : "") + `${label} is not read-only.`;
    if (r.prompt_error) note = "The chat started, but its first message did not go in: " + r.prompt_error;
    else if (r.prompt_note) note = "The chat started but is waiting at a prompt. Open it and answer the prompt, and it will read the page.";
    if (pane) openLaunched(r.host, pane, label, note || "", done, pid);
    else toast("The chat started, but its conversation could not be opened. Look for " + label + " in Agents.", true);
  } catch (e) {
    toast(PAGE_CHAT_SAYS[e.code] || (e.status === 429 ? PAGE_CHAT_SAYS.chat_rate : "Could not start a chat: " + (e.message || "the host did not answer") + "."), true);
  } finally {
    pgs.chatBusy = false;
    $("pgs-chat")?.removeAttribute("aria-busy");
    document.querySelectorAll(".rv-chat").forEach((b) => b.removeAttribute("aria-busy"));
  }
}

// openLaunched opens the new agent's chat as soon as the agent list (SSE)
// has it; herdr reports it within a second or two. A note replaces "Started".
// page: a chat about that Page, which opens beside the chat (the side panel's Pages tab).
function openLaunched(host, pane, label, note, said, page) {
  const r = { host: host && host !== state.localHost ? host : null, pane };
  const until = Date.now() + 15000;
  const tick = () => {
    const a = routedAgent(r);
    if (a) {
      if (!state.selected && !launch.open) {
        if (page && window.SP) window.SP.besideNext(agentId(a), "pages", null, page);
        openDetail(agentId(a));
      }
      return;
    }
    if (Date.now() > until) { toast(`${label} started, but has not appeared in the list yet`, true); return; }
    if (Date.now() > until - 10000) refreshAgents().catch(() => {});
    setTimeout(tick, 500);
  };
  toast(note || said || `Started ${label}`, !!note);
  tick();
}
// What waits to be written goes when the page is hidden (a phone may not bring it back).
document.addEventListener("visibilitychange", () => { if (document.hidden) cacheFlush(true); });
window.addEventListener("pagehide", () => cacheFlush(true));

window.addEventListener("DOMContentLoaded", () => {
  renderList();
  renderTodos(); // the phone's To do card says it is waiting, rather than nothing
  // What this device saved shows at once, marked old, while the hub is asked (and who is asking: the viewer).
  cacheRestore();
  api("/api/version").then((d) => { noteVersion(d.version); cacheViewer(d.viewer); }).catch(() => {});
  // Probe first so a 401 is reported to the user (EventSource alone would
  // just fail and retry silently).
  // Its answer draws the list at once (the stream's first snapshot may come later on a slow link).
  refreshAgents()
    .catch((e) => { if (e.status === 401) toast(UNAUTHORIZED_MSG, true); agentsFailed(e); })
    .finally(connectEvents);
  startWatchdog();
  startSafetyPoll();
  setInterval(() => { if (!document.hidden && (!state.selected || isDesktop())) renderList(); }, 60000);
  document.addEventListener("visibilitychange", resume);
  // In the background nothing is shown: close the live connection and the
  // timers so the radio and CPU can sleep (notifications arrive by push
  // regardless). resume() reconnects and catches up when visible again.
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden) return;
    suspendEvents();
    clearInterval(activity.timer);
    activity.timer = null;
    clearInterval(subagentTimer);
    subagentTimer = null;
  });
  window.addEventListener("pageshow", (ev) => { if (ev.persisted) resume(); }); // skip the initial load
  window.addEventListener("online", resume);
  document.addEventListener("keydown", onListArrow);
  $("chat").addEventListener("keydown", onToolKey);
  document.addEventListener("keydown", onTodoKey);
  $("btn-collapse").addEventListener("click", () => setListCollapsed(true));
  $("list-rail").addEventListener("click", () => setListCollapsed(false));
  if (lsGet(LIST_COLLAPSED_KEY) === "1") setListCollapsed(true, false);
  desktopMQ.addEventListener("change", () => { setView(viewFromHash()); renderList(); markSelectedRow(); syncStatusScreen(); renderPlanStrip(); });
  window.addEventListener("offline", () => setConn(false));
  window.addEventListener("resize", stripSoon);
  // The strip follows the screen in front: look again once a screen has slid in.
  window.addEventListener("hashchange", () => { stripSoon(); setTimeout(stripSoon, 400); });

  $("back").addEventListener("click", () => {
    // Pop our own history entry (popstate then closes the view); a deep
    // link has no list entry behind it, so just close in place.
    if (state.pushedRoute) history.back();
    else vtRun("back", closeDetail);
  });
  $("sv-back").addEventListener("click", () => {
    if (history.state && history.state.subagent) history.back(); // popstate -> syncSubview
    else hideSubview();
  });
  document.addEventListener("click", (ev) => {
    const b = ev.target.closest(".sa-steps");
    const card = b && b.closest(".subrun");
    if (card && card._m) openSubview(card._m);
  });
  window.addEventListener("popstate", vtRoute);
  window.addEventListener("hashchange", vtRoute);
  initStatusScreen();
  initRecall();
  initPlans();
  initPlanScreen();
  initPages();
  initPeers();
  initUsage();
  initSettings();
  initArchived();
  vt.hash = vtKey(location.hash);
  route(); // cold start on #/agent/[<host>/]<pane>
  $("btn-terminal").addEventListener("click", () => {
    const chat = state.chat;
    if (chat && chat.terminal && !chat.auto) {
      // "Show chat": back from a raw view chosen by hand.
      chat.terminal = false;
      if (outputAbort) outputAbort.abort();
      outputAbort = null;
      outputBusy = false;
      $("output").style.display = "none";
      $("btn-copy-screen").hidden = true;
      copySrc.delete("term-screen");
      $("chat").style.display = "";
      syncTermButton();
      loadChat(false);
      return;
    }
    // Show the raw pane by hand; the chat view stays behind it.
    if (chat) { chat.terminal = true; chat.auto = false; }
    showTerminal();
    refreshOutput();
  });
  $("attach-keys").addEventListener("click", () => { toggleAttachMenu(false); toggleKeypad(); });
  $("keypad").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-key]");
    if (b) sendKeys([b.dataset.key], b.textContent, b);
  });
  $("btn-send").addEventListener("click", () => {
    if (stopMode()) sendKeys(["esc"], "Stop");
    else sendPrompt();
  });
  $("prompt-text").addEventListener("input", () => { normalizeComposer(); updateSendButton(); });
  $("prompt-text").addEventListener("paste", onComposerPaste);
  $("prompt-text").addEventListener("drop", onComposerDrop);
  $("btn-attach").addEventListener("click", (ev) => { ev.stopPropagation(); toggleAttachMenu(); });
  $("attach-paste").addEventListener("click", pasteImageFromClipboard);
  $("attach-pick").addEventListener("click", () => { toggleAttachMenu(false); $("attach-file").click(); });
  document.addEventListener("click", (ev) => {
    if (!$("attach-menu").hidden && !$("attach-menu").contains(ev.target)) toggleAttachMenu(false);
  });
  $("attach-file").addEventListener("change", (ev) => {
    attachImages(ev.target.files);
    ev.target.value = ""; // picking the same file again still fires change
  });
  $("prompt-text").addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); sendPrompt(); }
  });

  // The service worker makes the app installable and receives Web Push.
  if ("serviceWorker" in navigator) {
    navigator.serviceWorker.register("sw.js").catch(() => {});
    // A notification tap while the app is open: route in place.
    navigator.serviceWorker.addEventListener("message", (ev) => {
      if (!ev.data || ev.data.type !== "navigate") return;
      let u;
      try { u = new URL(ev.data.url, location.origin); } catch { return; }
      if (u.origin !== location.origin) return;
      if (u.hash.startsWith("#/agent/")) {
        if (location.hash !== u.hash) location.hash = u.hash; // hashchange -> route()
      } else if (state.selected) {
        closeDetail();
      }
    });
  }

  $("btn-launch").addEventListener("click", openLaunch);
  $("ln-close").addEventListener("click", closeLaunch);
  $("launch").addEventListener("keydown", (ev) => {
    if (ev.key !== "Escape") return;
    ev.preventDefault();
    // Escape closes the open model list first, then the sheet.
    if (launch.picking) { launch.picking = false; renderLaunchForm(); $("ln-model-btn").focus(); } else closeLaunch();
  });
  $("ln-hosts").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-host]");
    if (b && !launch.busy && b.dataset.host !== launch.host) setLaunchHost(b.dataset.host);
  });
  $("ln-kinds").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-kind]");
    if (b && !launch.busy && b.dataset.kind !== launch.kind) { launch.kind = b.dataset.kind; kindChosen(); }
  });
  $("ln-model-btn").addEventListener("click", () => { if (!launch.busy) togglePicker(); });
  $("ln-model-q").addEventListener("input", () => { launch.q = $("ln-model-q").value; renderModelList(); });
  $("ln-mlist").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-model]");
    if (b && !launch.busy) pickModel(b.dataset.model);
  });
  $("ln-think-chips").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-think]");
    if (b && !launch.busy) { launch.thinking = b.dataset.think; rememberModel(); renderLaunchForm(); }
  });
  $("ln-list").addEventListener("click", (ev) => {
    const b = ev.target.closest("button.ln-dir");
    if (!b) return;
    // A recent directory is usually the one you want: choose it as well.
    if (b.classList.contains("recent")) chooseLaunchDir(b.dataset.path, b.dataset.label);
    browseLaunch(b.dataset.path);
  });
  $("ln-up").addEventListener("click", () => browseLaunch($("ln-up").dataset.path || ""));
  $("ln-use").addEventListener("click", () => chooseLaunchDir(launch.path, launch.pathLabel));
  $("ln-name").addEventListener("input", renderLaunchForm);
  $("ln-go").addEventListener("click", submitLaunch);
  $("ln-mode").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-mode]");
    if (b && !launch.busy) setLaunchMode(b.dataset.mode);
  });
  for (const id of ["hw-repo", "hw-branch", "hw-base", "hw-brief"]) {
    $(id).addEventListener(id === "hw-repo" ? "change" : "input", renderLaunchForm);
  }

  $("rtr-banner").addEventListener("click", openReview);
  $("lf-rtr").addEventListener("click", openReview);
  $("rv-close").addEventListener("click", closeReview);
  $("rv-sweep").addEventListener("click", () => { if (!sweep.busy && !review.busy) runSweep(true); });
  $("rv-sweepbox").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-act]");
    if (b) sweepAction(b.dataset.act);
  });
  $("rv-list").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-act]");
    if (b) reviewAction(b.dataset.act, b.dataset.id, b.dataset.item);
  });
  $("rv-auto").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-act]");
    if (b) reviewAction(b.dataset.act, b.dataset.id);
  });
  $("rv-bulk").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-act]");
    if (b) reviewAction(b.dataset.act, b.dataset.id);
  });
  const rvSelect = (ev) => {
    const c = ev.target.closest("input.rv-chk, #rv-selall");
    if (!c) return;
    if (c.id === "rv-selall") review.sel = c.checked ? new Set(reviewOpenIds()) : new Set();
    else if (c.checked) review.sel.add(c.dataset.id); else review.sel.delete(c.dataset.id);
    review.confirm = null;
    renderReview();
  };
  $("rv-list").addEventListener("change", rvSelect);
  $("rv-bulk").addEventListener("change", rvSelect);
  $("d-refresh").addEventListener("click", refreshView);
  // The menu's stand-ins for the header controls hidden below 1100px: each does what its header control does.
  $("d-mx-term").addEventListener("click", () => { toggleDetailMenu(false); $("btn-terminal").click(); });
  $("d-mx-refresh").addEventListener("click", () => { toggleDetailMenu(false); refreshView(); });
  for (const id of ["d-mx-ctx", "d-mx-model"]) $(id).addEventListener("click", () => {
    toggleDetailMenu(false);
    const d = ctxDetail(state.chat && state.chat.ctx);
    if (d) toast(d);
  });
  $("d-more").addEventListener("click", (ev) => { ev.stopPropagation(); toggleDetailMenu(); });
  $("d-mark").addEventListener("click", toggleMark);
  $("d-transcript").addEventListener("click", detailTranscript);
  $("d-markbar").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-mb]");
    if (!b || !state.selected) return;
    if (b.dataset.mb === "unmark") unmarkAgent(state.selected);
  });
  $("row-mark").addEventListener("click", rowMenuMark);
  $("row-restart").addEventListener("click", () => { const id = $("row-menu").dataset.id; closeRowMenu(); if (id) openRestart(id); });
  $("rt-close").addEventListener("click", closeRestart);
  $("rt-go").addEventListener("click", submitRestart);
  $("rt-cancel").addEventListener("click", cancelRestart);
  $("rt").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.preventDefault(); closeRestart(); } });
  $("gate").addEventListener("keydown", (ev) => { if (ev.key === "Escape" && gate.cur && !gate.cur.busy) { ev.preventDefault(); ev.stopPropagation(); gateEnd(new Error("Not approved: nothing was done.")); } });
  $("row-park").addEventListener("click", () => { const id = $("row-menu").dataset.id; closeRowMenu(); if (id) parkAgentUI(id); });
  $("ps-close").addEventListener("click", closeParkAll);
  $("ps-go").addEventListener("click", submitParkAll);
  $("ps-list").addEventListener("change", (ev) => { const i = ev.target.dataset && ev.target.dataset.i; if (i != null) { parkAll.list[+i].on = ev.target.checked; renderParkAll(); } });
  $("ps").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.preventDefault(); closeParkAll(); } });
  $("pk-close").addEventListener("click", closeParkSheet);
  $("pk-go").addEventListener("click", submitResume);
  $("pk-pin").addEventListener("click", togglePin);
  $("pk-rm").addEventListener("click", sendParkToRemoval);
  $("pk").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.preventDefault(); closeParkSheet(); } });
  // A finished test run's log, and the Recent runs lists' open state (kept across re-renders).
  $("tl-close").addEventListener("click", closeRunLog);
  $("tl").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.preventDefault(); closeRunLog(); } });
  $("pr-items").addEventListener("click", (ev) => {
    const b = ev.target.closest && ev.target.closest(".tr-log");
    if (b) { ev.preventDefault(); openRunLog(b.dataset.trHost, b.dataset.trId); }
  });
  $("pr-items").addEventListener("toggle", (ev) => {
    const d = ev.target;
    if (!d.matches || !d.matches("details.tr-hist")) return;
    runHistOpen[d.dataset.trHist] = d.open;
    // The list's HTML says whether it is open: the next render writes it afresh with the new state.
    $("pr-items")._html = null;
  }, true);
  loadParked(); // later reads: changed{parked}, changed{ledger} (Archived) and the safety poll
  $("row-transcript").addEventListener("click", rowMenuTranscript);
  initPopovers();
  initHostPicker();
  initListFilter();
  $("mk-close").addEventListener("click", closeMark);
  $("mk-go").addEventListener("click", submitMark);
  $("d-fresh").addEventListener("click", openFresh);
  $("fs-close").addEventListener("click", closeFresh);
  $("fs-go").addEventListener("click", submitFresh);
  $("fs").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.preventDefault(); closeFresh(); } });
  $("mk").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.preventDefault(); closeMark(); } });
  $("btn-fleet").addEventListener("click", (ev) => { ev.stopPropagation(); toggleFleetMenu(); });
  $("nav").addEventListener("click", onNavClick);
  for (const id of ["ps-body", "ss-body"]) {
    $(id).addEventListener("click", onStatusClick);
    $(id).addEventListener("toggle", onStatusToggle, true);
  }
  $("f-status").addEventListener("click", fleetAction(() => openStatusScreen(true)));
  $("f-pages").addEventListener("click", fleetAction(() => { location.hash = "#/pages"; }));
  $("f-usage").addEventListener("click", fleetAction(() => { location.hash = "#/usage"; }));
  $("f-peers").addEventListener("click", fleetAction(() => { location.hash = "#/peers"; }));
  $("f-settings").addEventListener("click", fleetAction(() => { location.hash = "#/settings"; }));
  $("f-notify").addEventListener("click", fleetAction(() => toggleNotifyPanel(true)));
  // From ⋮ the palette gives the focus back to ⋮ when it closes (the item it was opened from is gone with the menu).
  $("f-cmds").addEventListener("click", fleetAction(() => { $("btn-fleet").focus(); if (window.CMDK) window.CMDK.open(); }));
  $("f-refresh").addEventListener("click", fleetAction(fleetRefresh));
  $("f-theme").addEventListener("click", fleetAction(() => toggleThemePanel(true)));
  initThemePanel();
  applyTheme();
  initFontPanel();
  applyFont();
  $("btn-fleet").addEventListener("keydown", (ev) => { if (ev.key === "ArrowDown" && $("f-menu").hidden) { ev.preventDefault(); toggleFleetMenu(true); } });
  $("d-model").addEventListener("click", openSwitch);
  initChatPick();
  $("sw-close").addEventListener("click", closeSwitch);
  $("switch").addEventListener("keydown", (ev) => { if (ev.key === "Escape") { ev.preventDefault(); closeSwitch(); } });
  $("sw-q").addEventListener("input", () => { sw.q = $("sw-q").value; renderSwitch(); });
  $("sw-list").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-model]");
    if (b && !sw.busy) { sw.model = b.dataset.model; renderSwitch(); }
  });
  $("sw-think-chips").addEventListener("click", (ev) => {
    const b = ev.target.closest("button[data-think]");
    if (b && !sw.busy) { sw.thinking = sw.thinking === b.dataset.think ? "" : b.dataset.think; renderSwitch(); }
  });
  $("sw-go").addEventListener("click", submitSwitch);
  // The first look at the releases (for the Peers dot); later ones follow changed{releases} and the safety poll.
  testReady.then(() => setTimeout(relBackground, TEST_POLL_MS || 4000));
  $("d-role").addEventListener("click", toggleRole);
  // The split review mode closes when the app goes somewhere else, and starts over when the layout changes.
  window.addEventListener("hashchange", () => { if (rsActive() && !(isDesktop() && location.hash === PAGE_HASH.todo) && !location.hash.startsWith("#/todo/")) { todos.openId = null; renderTodos(true); } });
  desktopMQ.addEventListener("change", () => { rsTeardown(); renderTodos(true); });
  window.addEventListener("resize", rsPlace);
  for (const id of ["todo", "pt-body"]) {
    const el = $(id);
    if (!el) continue;
    el.addEventListener("click", onTodoClick);
    el.addEventListener("input", onTodoInput);
    el.addEventListener("change", onTodoChange);
  }
  loadLedger();

  $("btn-notify").addEventListener("click", () => toggleNotifyPanel());
  $("notify-enable").addEventListener("click", enablePush);
  $("notify-disable").addEventListener("click", disablePush);
  $("notify-test").addEventListener("click", testPush);
  initPush();

  document.addEventListener("visibilitychange", () => reportPresence());
  window.addEventListener("pagehide", () => { reportPresence(false, true); suspendEvents(); });
});
