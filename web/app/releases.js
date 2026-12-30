// Comebye, releases: the Releases tab and the rolling rollout. One of the app's plain scripts, loaded in web.Shell's
// order; see the top of core.js.
// Names from the other app scripts (web/crossfile_test.go holds this list to the code):
//   core: $ afterInflight api cacheCut cacheItem cpOut esc escAttr fmtAgo hubErrText multiHost patchHTML renderNav
//         srcFail srcNew srcOk srcStart srcWaitHtml toast
//   list: ledger
//   todo: loadTodos todoLinkHref todos
//   peers: prs renderPeers
//   provisioning: ph
"use strict";

// ---- releases ----
// A "release" to-do carries a version and a full commit id, and is only a
// one-line ping now: its "Open in Peers" button goes to the Releases tab on
// the Peers screen (#/peers/~releases), which holds everything else: the
// release card, the fleet table with its Bump hub and Upgrade buttons, and the
// history. The tab is fed by GET /api/releases. It shows a tagged release
// until every host runs it, even if its item was closed, and the hub closes
// the item itself when they do. Everything the tab shows about a release
// (the commit, CI, the changes) comes from the server's own check of the hub's
// checkout and GitHub, never from the item's text. Approving asks for a
// confirm step that names the version and the commit; each host's Upgrade runs
// `comebye upgrade` there. Agents cannot do either: only this page can.
const RELEASES_HASH = "#/peers/~releases";
// Add host: the wizard, opened from the hosts list. The old Prices tab's link (#/peers/~prices) lands on the hosts.
const ADD_HASH = "#/peers/~add", OLD_PRICES_HASH = "#/peers/~prices";
const rls = { data: null, err: "", loadedAt: 0, inflight: false, confirm: null, busy: false };
const rlsSrc = srcNew("releases", () => loadReleases(false), () => renderPeers(), true);

async function loadReleases(refresh) {
  if (rls.inflight) return afterInflight(rls, () => loadReleases(refresh));
  rls.inflight = true;
  srcStart(rlsSrc);
  try {
    rls.data = await api(`/api/releases${refresh ? "?refresh=1" : ""}`, { timeout: 120000 });
    rls.err = "";
    srcOk(rlsSrc);
  } catch (e) {
    rls.err = hubErrText(e);
    // The hub's own refusal (4xx) is an answer; no answer at all, before any, is "Can't reach the hub".
    if (e.status >= 400 && e.status < 500) srcOk(rlsSrc); else srcFail(rlsSrc, e);
  } finally {
    rls.inflight = false;
    rls.loadedAt = Date.now();
  }
  // The hub may have closed the item itself: bring the To do list along.
  const d = rls.data, mine = d && d.todo && todos.items.find((x) => x.id === d.todo.id);
  if (mine && mine.state !== d.todo.state) { todos.loadedAt = 0; loadTodos(); }
  renderPeers();
  renderReleaseDots();
}

// Does a release need the user? Drives the dots on the Peers entries.
function relNeedsYou() { return !!(rls.data && rls.data.needs_you); }

// The orange dot on the Peers entry of the navigation and of the fleet menu,
// so a release that needs the user shows wherever they are.
function renderReleaseDots() {
  renderNav();
  const f = $("f-peers");
  if (!f) return;
  const need = relNeedsYou();
  let d = f.querySelector(".nv-dot");
  if (need && !d) { d = document.createElement("span"); d.className = "nv-dot"; f.append(d); }
  if (d) { d.hidden = !need; d.setAttribute("aria-label", need ? "a release needs you: " + (rls.data.needs_text || "") : ""); }
}

// Who reads the releases: the Peers screen, and outside it the Peers dot (a hub with peers only: that is where
// releases are managed). They are read again on changed{releases} (the rollout, the deploy, the release's item,
// a host's version on the agents stream) and by the safety poll; a build's CI state is GitHub's, so the safety
// poll is what sees it move.
function relWanted() { return !!prs.route || (ledger.on === true && multiHost()); }
function relBackground() {
  if (document.hidden || !relWanted()) return;
  loadReleases(false);
}

function relShort(sha) { return (sha || "").slice(0, 7); }

function relChip(kind, text, href) {
  const inner = esc(text);
  return `<span class="rel-chip rel-${kind}">${href && todoLinkHref(href) ? `<a href="${escAttr(href)}" target="_blank" rel="noopener noreferrer">${inner}</a>` : inner}</span>`;
}

function relCiChip(ck) {
  if (!ck.ci_status) return relChip("none", "no CI run yet");
  if (ck.ci_status !== "completed") return relChip("wait", "CI " + ck.ci_status.replace("_", " "), ck.ci_url);
  return ck.ci_conclusion === "success" ? relChip("ok", "CI passed", ck.ci_url) : relChip("bad", "CI " + (ck.ci_conclusion || "failed"), ck.ci_url);
}

function relBuildChip(d) {
  if (!d || !d.build) return relChip("none", d && d.build_error ? "build unknown" : "…");
  const b = d.build;
  switch (b.state) {
    case "success": return relChip("ok", "build passed", b.url);
    case "failure": return relChip("bad", "build failed", b.url);
    case "none": return relChip("wait", "build not started yet");
    default: return relChip("wait", "building", b.url);
  }
}

function relRecordText(h) {
  const rc = h.record;
  if (h.unknown) return "not reachable";
  if (!h.enabled) return "upgrading from the app is off on this host";
  if (!rc) return "";
  const when = Date.parse(rc.finished || rc.started);
  const ago = Number.isNaN(when) ? "" : " " + fmtAgo(when) + " ago";
  const verb = rc.rollback ? "roll back" : "upgrade";
  switch (rc.state) {
    case "running": return `${verb} to ${rc.version} running…`;
    case "ok": return `${rc.rollback ? "rolled back" : "upgraded"} to ${rc.to || rc.version} by ${relBy(rc.by) || "?"}${ago}`;
    case "rolled_back": return `${verb} failed its checks and was rolled back${ago}: ${rc.error || ""}`;
    case "dry_run": return `dry run ${rc.version}: nothing installed${ago}`;
    default: return `${verb} failed${ago}: ${rc.error || ""}`;
  }
}

// "me (hub says: by me)" is one person said twice: say it once. A different
// name on the hub's side stays, as "me (hub: them)".
function relBy(by) {
  const m = /^(.*?) \(hub says: (?:by )?(.*)\)$/.exec(String(by || ""));
  if (!m) return String(by || "");
  const a = m[1].trim(), b = m[2].trim();
  return !b || b.toLowerCase() === a.toLowerCase() ? a : `${a} (hub: ${b})`;
}

function relDeployText(dp, version) {
  const rc = dp.record;
  if (!rc || rc.version !== version) return "";
  const when = Date.parse(rc.finished || rc.started);
  const ago = Number.isNaN(when) ? "" : " " + fmtAgo(when) + " ago";
  const by = rc.by ? " by " + relBy(rc.by) : "";
  switch (rc.state) {
    case "running": return `${rc.version} running${by}…`;
    case "ok": return `${rc.version} done${by}${ago}`;
    case "dry_run": return `dry run ${rc.version}: nothing was run${ago}`;
    default: return `${rc.version} failed${ago}`;
  }
}

// The deploy's own words: the headline (FAILED phase=… reason=…, else the
// error; the latest line while it runs; the ok line when it passed) and, for a
// failure, the last lines of output in a monospace block. Plain text only: the
// output is an operator command's, never HTML. A host that predates "headline"
// gets one made here from "output" and "error".
function relDeployOut(rc, label) {
  if (!rc || rc.state === "dry_run") return "";
  const lines = String(rc.output || "").split("\n").map((l) => l.trimEnd()).filter((l) => l.trim());
  let head = rc.headline || "";
  if (!head) {
    const find = (sub) => [...lines].reverse().find((l) => l.includes(sub)) || "";
    head = rc.state === "failed" ? find("FAILED") || rc.error || "" : rc.state === "ok" ? find("bump: ok") || lines[lines.length - 1] || "" : lines[lines.length - 1] || "";
  }
  head = head.slice(0, 300);
  if (!head && !lines.length) return "";
  const cls = rc.state === "failed" ? "bad" : rc.state === "ok" ? "ok" : "run";
  let h = `<div class="rel-depout rel-depout-${cls}" data-deploy-out>`;
  if (head) h += `<div class="rel-dephead" role="${rc.state === "failed" ? "alert" : "status"}">${esc(head)}</div>`;
  if (lines.length) {
    const nm = esc(label.toLowerCase());
    if (rc.state === "failed") {
      const tail = lines.slice(-15), more = lines.length > tail.length;
      h += cpOut(".rel-deptail", "Copy", "Copy the output") + `<pre class="rel-deptail">${esc(tail.join("\n"))}</pre>`;
      if (more) h += `<details class="rel-changes"><summary>Show all ${nm} output (${lines.length} lines)</summary>${cpOut("pre", "Copy", "Copy the output")}<pre>${esc(lines.join("\n"))}</pre></details>`;
    } else if (lines.length > 1 || lines[0] !== head) {
      h += `<details class="rel-changes"><summary>Show ${nm} output</summary>${cpOut("pre", "Copy", "Copy the output")}<pre>${esc(lines.join("\n"))}</pre></details>`;
    }
  }
  return h + `</div>`;
}

// "3 of 4, 1 offline": how far a rollout has got. An offline host that has
// not upgraded is counted apart and holds the release open.
function relCount(ro) {
  return ro ? `${ro.current} of ${ro.total}${ro.offline ? `, ${ro.offline} offline` : ""}` : "";
}

function relWhen(iso) {
  const at = Date.parse(iso);
  return Number.isNaN(at) ? "" : fmtAgo(at) + " ago";
}

// The to-do item: one line and a way to the real thing.
function relPingHtml(t) {
  const rl = t.release, v = esc(rl.version);
  const d = rls.data, live = d && d.todo && d.todo.id === t.id && d.needs_text ? d.needs_text : "";
  const TEXT = {
    pending: `Release ${v} is proposed: approve it in Peers.`,
    tagging: `Tagging ${v}…`,
    failed: `Tagging ${v} failed: see Peers.`,
    tagged: `${v} is tagged: roll it out from Peers. This item closes by itself once the hub and every host run it.`,
  };
  const txt = t.state === "done" || t.state === "dropped" ? `${v} (${esc(t.state)})` : live ? esc(live) : rl.rollout_note ? esc(rl.rollout_note) : TEXT[rl.state] || v;
  return `<div class="rel rel-ping" data-rel-id="${escAttr(t.id)}">
    <div class="rel-pingrow"><span class="rel-pingtxt">${txt}</span>
    <a class="rel-open" href="${RELEASES_HASH}">Open in Peers</a></div></div>`;
}

function relDeployConfirmHtml(d) {
  const c = rls.confirm, rl = d.todo.release, dp = d.deploy;
  if (!c || c.k !== "deploy" || !dp) return "";
  const label = dp.label || "Deploy";
  return `<div class="rel-confirm" role="group" aria-label="Confirm the deploy"><div>Run <code>${esc(dp.command || "the deploy command")}</code> on ${esc(d.release_host || "the release host")} for <b>${esc(rl.version)}</b>${dp.dry_run ? " (dry run: nothing will run)" : ""}? This is a separate step from the release: it changes what is running.</div>
    <div class="td-acts"><button type="button" class="rel-go" data-rel="confirm-deploy"${rls.busy ? " disabled" : ""}>Confirm: ${esc(label.toLowerCase())} ${esc(rl.version)}</button>
    <button type="button" data-rel="cancel"${rls.busy ? " disabled" : ""}>Cancel</button></div></div>`;
}


// ---- the rolling rollout (Roll out to all) ----
// The job is the hub's (release/rollout.json); the page only shows it and
// sends Pause, Resume and Cancel. d.rollout_job is this release's job;
// d.rollout_plan the order the confirm offers.
function roJob(d) { return d && d.todo && d.rollout_job && d.rollout_job.todo === d.todo.id ? d.rollout_job : null; }
function roLive(j) { return !!j && (j.state === "running" || j.state === "paused" || j.state === "stopped"); }
// d.rollout_other is a live job of another release than the one shown (a
// stopped rollout of an older release): its band, with Retry and Cancel, is
// shown too, or nothing on the page could end it.
function roOther(d) { const j = d && d.rollout_other; return roLive(j) && !roJob(d) ? j : null; }
function roState(d) { const j = roJob(d); return j ? j.state : ""; }
const RO_WAVE = { canary: "Canary", peers: "Other peers", hub: "Hub" };
const roWaveName = (w, plan) => (w === "peers" && !(plan || []).some((st) => st.wave === "canary") ? "Peers" : RO_WAVE[w]);
const RO_PHASE = { pending: "waiting", waking: "starting", upgrading: "upgrading", verifying: "verifying", soaking: "soaking", ok: "done", skipped: "skipped", failed: "failed" };

// What a host's step says beside its version. A with_hub step is a peer the
// hub's deploy upgrades (the in-cluster provisioner): it is never started,
// only watched after the hub's step.
function roStepText(st, job) {
  const wh = st.mode === "with_hub";
  switch (st.phase) {
    case "pending": return st.detail || (job.state === "stopped" ? "not touched" : wh ? "upgraded with the hub, after it" : "waiting for its turn");
    case "waking": return st.detail || "starting " + st.host + "…";
    case "upgrading": return (st.mode === "deploy" ? "running the deploy; it restarts the hub" : "upgrading") + (st.detail ? " · " + st.detail : "…");
    case "verifying": return wh ? st.detail || "upgraded with the hub: waiting for it to be back" : (st.mode === "deploy" ? "deploy ok · " : "upgrade ok · ") + (st.detail || "waiting for it to be back");
    case "soaking": return roSoakText(st);
    case "ok": return (st.detail || "") + (st.woke ? (st.detail ? " · " : "") + "woke it" : "");
    case "skipped": return "skipped · " + (st.detail || "") + (st.catch_up ? " · upgrades when it is back" : st.failed ? " · the others went on" : "");
    default: return st.detail || "failed";
  }
}

// The canary's soak and its time left, counted from soak_until (the server's
// own detail is a tick old); a crash loop, a failed health check or a version
// that went back ends it.
function roSoakLeft(st) {
  if (!st.soak_until) return null;
  return Math.max(0, Math.round((Date.parse(st.soak_until) - Date.now()) / 1000));
}
function roDur(sec) {
  const m = Math.floor(sec / 60), x = sec % 60;
  return m ? `${m} min${x ? " " + x + " s" : ""}` : `${x} s`;
}
function roSoakText(st) {
  const left = roSoakLeft(st);
  if (left == null) return st.detail || "soaking";
  const total = st.at ? Math.round((Date.parse(st.soak_until) - Date.parse(st.at)) / 1000) : 0;
  return `soaking: ${roDur(left)} left${total > 0 ? " of " + roDur(total) : ""} · stops on a restart, a failed health check or a version that went back`;
}

// The three gates of a host: its own upgrade finished ok, the hub sees it
// back online, the version is the target (canary: and the soak passed).
function roGatesHtml(st, version) {
  const past = (...ph) => ph.includes(st.phase);
  const g = (label, done, now) => `<span class="rl-gate ${done ? "rl-gate-ok" : now ? "rl-gate-now" : ""}">${done ? "✓" : now ? "…" : "○"} ${esc(label)}</span>`;
  const dep = st.mode === "deploy";
  if (st.mode === "with_hub") {
    return `<div class="rl-gates" aria-label="Gates of ${escAttr(st.host)}">${[
      g("hub deployed", past("verifying", "ok"), false), g("back online", past("ok"), st.phase === "verifying"), g(version + " seen", past("ok"), st.phase === "verifying"),
    ].join("")}</div>`;
  }
  const gates = [
    g(dep ? "deploy ok" : "upgrade ok", past("verifying", "soaking", "ok"), st.phase === "upgrading"),
    g(dep ? "hub back" : "back online", past("soaking", "ok"), st.phase === "verifying"),
    g(version + " seen", past("soaking", "ok"), st.phase === "verifying"),
  ];
  if (st.woke || st.phase === "waking") gates.unshift(g("started", st.phase !== "waking" && st.phase !== "pending", st.phase === "waking"));
  if (st.wave === "canary") gates.push(g("soak", st.phase === "ok", st.phase === "soaking"));
  return `<div class="rl-gates" aria-label="Gates of ${escAttr(st.host)}">${gates.join("")}</div>`;
}

function roBandHtml(d, job) {
  const cur = { version: job.version }, hosts = job.plan || [];
  // Another release's job: say which, and link its item.
  const other = !roJob(d) ? `<div class="rl-band-s" data-rollout-other>This is the rollout of ${esc(job.version)}, not of the release shown here. <a href="#/todo/${encodeURIComponent(job.todo)}">Open the ${esc(job.version)} release</a></div>` : "";
  const doneN = hosts.filter((x) => x.phase === "ok").length;
  const skipped = hosts.filter((x) => x.phase === "skipped");
  const busy = rls.busy ? " disabled" : "";
  const b = (act, label, cls = "") => `<button type="button" class="${cls}" data-rel="${act}"${busy}>${esc(label)}</button>`;
  let title = "", acts = "", cls = job.state, role = "status";
  switch (job.state) {
    case "running":
      title = `Rolling out ${cur.version} · ${doneN} of ${hosts.length} done`;
      acts = job.pause_requested ? b("ro-cancel", "Cancel") : b("ro-pause", "Pause") + b("ro-cancel", "Cancel");
      // A tapped rollout can end its canary's soak now, for an urgent fix; an automatic one always soaks.
      if (!job.auto && hosts.some((x) => x.phase === "soaking")) acts = b("ro-skip-soak", "Skip the soak") + acts;
      break;
    case "paused":
      title = `Paused · ${doneN} of ${hosts.length} done`;
      acts = b("ro-resume", "Resume", "rel-go") + b("ro-cancel", "Cancel");
      break;
    case "stopped": {
      const left = hosts.filter((x) => x.phase === "pending").map((x) => x.host);
      title = `Stopped at ${job.stop ? job.stop.host : "a host"}`;
      acts = b("ro-resume", "Retry", "rel-go") + b("ro-cancel", "Cancel");
      cls = "stopped"; role = "alert";
      return `<div class="rl-band rl-band-${cls}" role="${role}" data-rollout="${escAttr(job.state)}"><div class="rl-band-t">${esc(title)}</div>${other}
        <div class="rl-band-s">${esc(job.stop ? job.stop.reason : "")}</div>
        <div class="rl-band-s">${left.length ? "Not touched: " + esc(left.join(", ")) + "." : "Nothing else was left."} Hosts already done stay on ${esc(cur.version)}.</div>
        <div class="td-acts">${acts}</div></div>`;
    }
    case "done":
      title = skipped.length ? `Rolled out · ${doneN} of ${hosts.length} hosts, ${skipped.length} skipped (${skipped.map((x) => x.host).join(", ")})` : `Rolled out · ${hosts.length} of ${hosts.length} hosts`;
      if (skipped.some((x) => x.catch_up)) return `<div class="rl-band rl-band-${cls}" role="${role}" data-rollout="${escAttr(job.state)}"><div class="rl-band-t">${esc(title)}</div>
        <div class="rl-band-s" data-catch-up>Offline hosts are upgraded by themselves when they are back: ${esc(skipped.filter((x) => x.catch_up).map((x) => x.host).join(", "))}.</div></div>`;
      break;
    default:
      title = "Rollout cancelled · hosts keep the version they have";
  }
  return `<div class="rl-band rl-band-${cls}" role="${role}" data-rollout="${escAttr(job.state)}"><div class="rl-band-t">${esc(title)}</div>${other}
    ${job.state === "running" || job.state === "paused" ? `<div class="rl-band-s">${esc(job.note || "")}</div>` : ""}
    ${acts ? `<div class="td-acts">${acts}</div>` : ""}</div>`;
}

// What the confirm says of a host that is not up: a stopped worker the rollout
// will start (and about how long it then runs), or "offline" with the reason
// when it is stopped but will not be started.
function rlPreviewTag(h) {
  if (h.stopped) return ` <span class="rl-tag rl-tag-stop" data-stopped>stopped, will be started (about ${h.wake_min || 4} min of runtime)</span>`;
  if (!h.offline) return "";
  return ` <span class="rl-tag rl-tag-off">offline</span>${h.wake_note ? ` <span class="rl-note">${esc(h.wake_note)}</span>` : ""}`;
}

// The confirm: version, commit, build, the ordered hosts with what they run,
// who goes first. The click repeats all of it to the server.
function roConfirmHtml(d) {
  const c = rls.confirm;
  if (!c || c.k !== "rollout") return "";
  const rl = d.todo.release, by = new Map((d.hosts || []).map((h) => [h.name, h]));
  const plan = d.rollout_plan || [], skip = new Map(plan.filter((st) => st.phase === "skipped").map((st) => [st.host, st]));
  const order = c.order || [], hubStep = c.hub ? plan.find((st) => st.wave === "hub" && st.mode !== "with_hub" && st.phase !== "skipped") : null, hubH = hubStep ? by.get(hubStep.host) || {} : null;
  // The peers the hub's deploy upgrades come after it; what the app cannot upgrade is listed, skipped, with why.
  const withHub = c.hub ? plan.filter((st) => st.mode === "with_hub") : [], hubSkip = c.hub ? plan.filter((st) => st.wave === "hub" && st.mode !== "with_hub" && st.phase === "skipped") : [];
  // A canary is the opt-in (-release-canary): the server's plan says whether there is one.
  const canary = ((d.rollout_plan || []).find((st) => st.wave === "canary") || {}).host || "";
  const total = order.filter((n) => !skip.has(n)).length + (hubStep ? 1 : 0) + withHub.filter((st) => st.phase !== "skipped").length, hubLabel = d.rollout_hub_label || "Bump hub";
  const skipLi = (st, tag) => `<li class="rl-skipli" data-host="${escAttr(st.host)}" data-skipped>${tag}<b>${esc(st.host)}</b> <span class="rl-ver rl-v-old">${esc((by.get(st.host) || {}).version || "?")}</span> <span class="rl-tag rl-tag-off">skipped</span><div class="rl-sub">${esc(st.detail || "")}</div></li>`;
  const li = order.map((n, i) => {
    const h = by.get(n) || {};
    if (skip.has(n)) return skipLi(skip.get(n), "");
    const role = i === 0 && canary === n ? ' <span class="rl-tag">canary</span>' : "";
    const off = rlPreviewTag(h);
    return `<li data-host="${escAttr(n)}"><b>${esc(n)}</b> <span class="rl-ver rl-v-old">${esc(h.version || "?")}</span> → <span class="rl-to"><b>${esc(rl.version)}</b></span>${role}${off}</li>`;
  }).join("");
  const hubLi = hubStep ? `<li class="rl-hubli" data-host="${escAttr(hubStep.host)}" data-wave="hub"><b>${esc(hubStep.host)}</b> <span class="rl-tag">hub</span> <span class="rl-ver rl-v-old">${esc(hubH.version || "?")}</span> → <span class="rl-to"><b>${esc(rl.version)}</b></span><div class="rl-sub">${hubStep.mode === "deploy" ? `last: <b>${esc(hubLabel)}</b>${d.release_host && d.release_host !== hubStep.host ? ` runs on ${esc(d.release_host)}` : ""}. This changes what is running in the cluster and restarts the hub; it has no automatic undo.` : "last: the hub upgrades itself and restarts."}</div></li>` : "";
  const whLi = withHub.map((st) => st.phase === "skipped" ? skipLi(st, "") : `<li class="rl-hubli" data-host="${escAttr(st.host)}" data-wave="hub" data-with-hub><b>${esc(st.host)}</b> <span class="rl-tag">with the hub</span> <span class="rl-ver rl-v-old">${esc((by.get(st.host) || {}).version || "?")}</span> → <span class="rl-to"><b>${esc(rl.version)}</b></span><div class="rl-sub">upgraded with the hub by ${esc(hubLabel)}; the rollout waits for it to be back on ${esc(rl.version)}.</div></li>`).join("") + hubSkip.map((st) => skipLi(st, '<span class="rl-tag">hub</span> ')).join("");
  const soakFor = roDur(d.rollout_soak_s || 600);
  const soak = canary ? (c.skip_soak ? ` ${esc(canary)} goes first and does not soak; the rest follow one at a time.` : ` ${esc(canary)} goes first, alone, and soaks for ${esc(soakFor)}; the rest follow one at a time only if it stays healthy (no restart, no failed health check, still on ${esc(rl.version)}).`) : order.length > 1 ? " The peers go one at a time." : "";
  const skipBox = canary ? `<label class="pr-check rl-skip-soak"><input type="checkbox" data-rel-skip-soak${c.skip_soak ? " checked" : ""}> Skip the soak (an urgent fix)</label>` : "";
  return `<div class="rel-confirm" role="group" aria-label="Confirm the rollout"><div>Roll out <b>${esc(rl.version)}</b> (<code>${esc(relShort(rl.commit))}</code>, the build passed) to ${total} host${total === 1 ? "" : "s"}${hubStep ? ", the hub last" : ""}, in this order?${soak} ${canary ? `A failure on ${esc(canary)} stops everything and leaves the rest alone; after it, a host whose upgrade fails is skipped and the others go on.` : "The first failure stops everything and leaves the rest alone."} A host that fails rolls itself back. Offline hosts are skipped and upgraded when they are back; a stopped machine is started first.</div>
    <ol class="rl-order">${li}${hubLi}${whLi}</ol>${skipBox}
    <div class="td-acts"><button type="button" class="rel-go" data-rel="confirm-rollout"${rls.busy ? " disabled" : ""}>Confirm: roll out ${esc(rl.version)} to ${total} host${total === 1 ? "" : "s"}</button>
    <button type="button" data-rel="cancel"${rls.busy ? " disabled" : ""}>Cancel</button></div></div>`;
}

// The hosts "Roll out again" would take: skipped by the done job, and ones the
// plan can act on now (not one the app may not upgrade, nor the hub wave's).
function roAgain(d, job) {
  if (!job || job.state !== "done") return [];
  const can = new Set((d.rollout_plan || []).filter((st) => st.phase !== "skipped" && st.wave !== "hub").map((st) => st.host));
  return (job.plan || []).filter((st) => st.phase === "skipped" && can.has(st.host)).map((st) => st.host);
}

// "Done, skip offline hosts": the release item can be closed when every host
// still behind is offline (a laptop away for a while). The server checks it
// again, names them on the item, and a rollout that skipped them still
// upgrades them when they are back.
function roSkipOfflineHtml(d, job) {
  const t = d.todo, behind = (d.hosts || []).filter((x) => !x.current);
  // An automatic rollout closes the item by itself, naming them (issue #141).
  if (t && t.release && t.release.auto_rollout) return "";
  if (!t || !(t.state === "open" || t.state === "answered") || roLive(job) || !behind.length || !behind.every((x) => x.offline && !x.hub)) return "";
  return `<div class="rl-roll" data-skip-offline><button type="button" data-rel="done-skip-offline"${rls.busy ? " disabled" : ""}>Done, skip offline hosts</button>
    <span class="rl-note">${esc(behind.map((x) => x.name).join(", "))} ${behind.length === 1 ? "is" : "are"} offline; ${behind.length === 1 ? "it is" : "they are"} named on the item.</span></div>`;
}

// Roll out to all / Roll out again: next to the card's other buttons.
function roButtonHtml(d, green) {
  const job = roJob(d);
  if (!d.rollout_enabled || !green || roLive(job) || !d.rollout_plan || !d.rollout_plan.length || (d.rollout && d.rollout.complete)) return "";
  const again = roAgain(d, job).length > 0;
  const label = again ? "Roll out again" : "Roll out to all";
  return `<div class="rl-roll"><button type="button" class="rel-up rel-roll" data-rel="${again ? "rollout-again" : "rollout"}"${rls.busy || rls.confirm ? " disabled" : ""}>${label}</button></div>`;
}

// One row of the fleet table.
function relRowHtml(x, d, job, step) {
  const cur = d.current ? d.todo.release : null;
  const tagged = !!cur && cur.state === "tagged";
  const green = !!(tagged && d.build && d.build.state === "success");
  const dp = tagged && d.deploy && d.deploy.enabled ? d.deploy : null;
  // The deploy is the hub's upgrade, though its command runs on the release
  // host: it belongs on the hub's row. The release host's own row is an
  // ordinary host with its own Upgrade (unless it is the hub, as on a
  // single-host setup). Without a hub row, the release host's row carries it.
  const hubName = ((d.hosts || []).find((h) => h.hub) || {}).name || d.release_host;
  const isDeploy = !!dp && x.name === hubName;
  const deployRuns = isDeploy && d.release_host && d.release_host !== x.name ? `runs on ${d.release_host}` : "";
  const rc = x.record && cur && x.record.version === cur.version ? x.record : null;
  const drec = isDeploy && dp.record && dp.record.version === cur.version ? dp.record : null;
  const running = !!(x.record && x.record.state === "running") || !!(isDeploy && dp.record && dp.record.state === "running");
  const locked = roLive(job) || !!roOther(d);
  const btn = (act, label, cls) => `<button type="button" class="${cls}" data-rel="${act}" data-host="${escAttr(x.name)}"${rls.busy || locked ? " disabled" : ""}>${esc(label)}</button>`;
  let act = "", sub = "", err = false, out = "", rowcls = "";
  if (tagged) {
    if (x.current) {
      rowcls = " rl-h-cur";
      act = `<span class="rl-ok">✓ ${esc(x.version)}</span>`;
      if (x.enabled && green && !running && !isDeploy && rc && rc.state === "ok" && !rc.rollback) act += " " + btn("rollback", "Roll back", "rel-rb");
      // An earlier failure for this version is history once the host runs it
      // (it stays in the Record): only a success or a running job is status.
      if (isDeploy && drec) { if (drec.state === "ok" || drec.state === "running") { sub = relDeployText(dp, cur.version); out = relDeployOut(drec, dp.label || "Deploy"); } }
      else if (rc && (rc.state === "ok" || rc.state === "running")) sub = relRecordText(x);
    } else if (x.offline) {
      rowcls = " rl-h-off";
      act = x.with_hub ? "" : `<button type="button" class="rel-up" disabled>Upgrade</button>`;
      sub = `not reachable${x.since ? " since " + relWhen(x.since) : ""}; ${x.with_hub ? "upgraded with the hub" : "upgrade when it is back"}`;
    } else if (running) {
      sub = isDeploy && dp.record && dp.record.state === "running" ? relDeployText(dp, dp.record.version) : relRecordText(x);
    } else if (isDeploy) {
      const failed = !!drec && drec.state === "failed";
      if (failed) { rowcls = " rl-h-fail"; err = true; }
      if (green && !(drec && drec.state === "ok")) act = `<button type="button" class="rel-dep-btn" data-rel="deploy"${rls.busy || locked ? " disabled" : ""}>${esc(failed ? "Retry" : dp.label || "Deploy")}</button>`;
      sub = drec ? relDeployText(dp, cur.version) : dp.record && dp.record.state === "running" ? `another deploy (${dp.record.version}) is running…` : "";
      out = relDeployOut(drec, dp.label || "Deploy");
    } else if (x.with_hub) {
      // The hub's deploy rolls it (the in-cluster provisioner): no button of its own, and not a blocker.
      sub = `upgraded with the hub (${(dp && dp.label) || d.rollout_hub_label || "Bump hub"})`;
    } else if (!x.enabled) {
      sub = relRecordText(x);
    } else {
      const failed = !!rc && (rc.state === "failed" || rc.state === "rolled_back");
      if (failed) { rowcls = " rl-h-fail"; err = true; }
      if (green) act = btn("up", failed ? "Retry" : "Upgrade", "rel-up");
      sub = rc ? relRecordText(x) : "";
    }
  } else if (x.offline) {
    rowcls = " rl-h-off";
  }
  let gates = "";
  if (step) {
    sub = roStepText(step, job);
    err = step.phase === "failed";
    if (err) { rowcls = " rl-h-fail"; if (step.output) out = `<details class="rel-changes"><summary>Show the host's output</summary>${cpOut("pre", "Copy", "Copy the output")}<pre>${esc(step.output)}</pre></details>`; }
    rowcls += ` rl-st-${step.phase}`;
    gates = roGatesHtml(step, cur.version);
    if (step.phase !== "ok") act = act.replace(/<button[^>]*rel-(up|rb)[^>]*>[^<]*<\/button>/g, "");
  }
  const vcls = x.offline && !x.current ? "off" : !cur || x.current || !tagged ? "cur" : "old";
  const to = tagged && !x.current ? ` <span class="rl-to">→ <b>${esc(cur.version)}</b></span>` : "";
  return `<div class="rl-host rel-host${rowcls}" data-host="${escAttr(x.name)}"${isDeploy ? " data-deploy" : ""}>
    <div class="rl-hl"><span class="rel-hn">${esc(x.name)}</span>${x.hub ? '<span class="rl-tag">hub</span>' : ""}${x.stopped && !step ? '<span class="rl-tag rl-tag-stop">stopped</span>' : x.offline && !(step && step.phase === "waking") ? '<span class="rl-tag rl-tag-off">offline</span>' : ""}<span class="rl-ver rl-v-${vcls}">${esc(x.version || "?")}</span>${to}${step ? `<span class="rl-phase rl-ph-${escAttr(step.phase)}">${esc(RO_PHASE[step.phase] || step.phase)}</span>` : ""}</div>
    ${act ? `<div class="rel-ha">${act}</div>` : ""}
    ${sub ? `<div class="rl-sub rel-hs${err ? " rl-err" : ""}">${esc(sub)}</div>` : ""}${gates}${deployRuns && (act || drec) ? `<div class="rl-sub rel-runs">${esc(deployRuns)}</div>` : ""}${out}</div>`;
}

function relFleetHtml(d) {
  const cur = d.current ? d.todo.release : null;
  const tagged = !!cur && cur.state === "tagged";
  const ro = d.rollout, hosts = d.hosts || [];
  const green = !!(tagged && d.build && d.build.state === "success");
  let h = `<div class="rl-card" data-fleet><h3>Fleet${tagged && ro ? ` · <span class="rl-count">${esc(relCount(ro))}</span>` : ""}</h3>`;
  if (tagged && ro) {
    const pct = ro.total ? Math.round((ro.current * 100) / ro.total) : 0;
    h += `<div class="rl-prog" role="progressbar" aria-label="Hosts on ${escAttr(cur.version)}: ${escAttr(relCount(ro))}" aria-valuemin="0" aria-valuemax="${ro.total}" aria-valuenow="${ro.current}"><i style="width:${pct}%"></i></div>`;
    if (ro.complete) h += `<div class="rl-done" role="status"><b>All upgraded</b> · ${ro.total} of ${ro.total} on ${esc(cur.version)}</div>`;
    else if (!green) h += `<div class="rel-note">Hosts can be upgraded once the release build has passed.</div>`;
  }
  const job = tagged ? roJob(d) : null;
  const showJob = !!job && (roLive(job) || (job.state === "done" && !(ro && ro.complete)) || job.state === "cancelled");
  if (tagged) h += roButtonHtml(d, green) + roSkipOfflineHtml(d, job);
  if (tagged && showJob) h += roBandHtml(d, job);
  const other = roOther(d);
  if (other) h += roBandHtml(d, other);
  if (tagged && d.rollout_plan_error && d.rollout_enabled && green && !roLive(job) && !(ro && ro.complete)) h += `<div class="rel-note" data-rollout-plan-error>Roll out to all is not available: ${esc(d.rollout_plan_error)}</div>`;
  if (!hosts.length) h += `<div class="rel-note">${rls.data ? "No hosts." : "Loading…"}</div>`;
  if (tagged && roLive(job)) {
    // Waves group the rows: canary, the other peers, the hub; what the rollout does not touch comes last.
    const byName = new Map(hosts.map((x) => [x.name, x]));
    const inPlan = new Set((job.plan || []).map((st) => st.host));
    for (const w of ["canary", "peers", "hub"]) {
      const steps = (job.plan || []).filter((st) => st.wave === w);
      if (!steps.length) continue;
      h += `<div class="rl-wave" data-wave="${w}"><div class="rl-wave-h">${roWaveName(w, job.plan)}</div><div class="rl-hosts">${steps.map((st) => byName.has(st.host) ? relRowHtml(byName.get(st.host), d, job, st) : "").join("")}</div></div>`;
    }
    const rest = hosts.filter((x) => !inPlan.has(x.name));
    if (rest.length) h += `<div class="rl-wave" data-wave="rest"><div class="rl-wave-h">Not in this rollout</div><div class="rl-hosts">${rest.map((x) => relRowHtml(x, d, job)).join("")}</div></div>`;
  } else {
    h += `<div class="rl-hosts">${hosts.map((x) => relRowHtml(x, d, job && job.state === "done" ? job : null, job && job.state === "done" ? (job.plan || []).find((st) => st.host === x.name && st.phase === "skipped") : null)).join("")}</div>`;
  }
  if (tagged) h += roConfirmHtml(d);
  const c = rls.confirm;
  if (c && c.k === "up" && tagged) {
    const x = hosts.find((y) => y.name === c.host);
    h += `<div class="rel-confirm" role="group" aria-label="Confirm the upgrade"><div>${c.rollback
      ? `Roll back <b>${esc(c.host)}</b> from ${esc(cur.version)} to the binary it had before? comebye restarts on that host.`
      : `Upgrade <b>${esc(c.host)}</b> from ${esc((x && x.version) || "?")} to <b>${esc(cur.version)}</b>? It checks the download, restarts comebye there, and rolls back by itself if the new one fails its checks.`}</div>
      <div class="td-acts"><button type="button" class="rel-go" data-rel="confirm-up"${rls.busy ? " disabled" : ""}>Confirm: ${c.rollback ? "roll back" : "upgrade"} ${esc(c.host)}</button>
      <button type="button" data-rel="cancel"${rls.busy ? " disabled" : ""}>Cancel</button></div></div>`;
  }
  if (tagged) h += relDeployConfirmHtml(d);
  return h + `</div>`;
}

function relCardHtml(d) {
  if (!d.current) {
    const hosts = d.hosts || [], vs = [...new Set(hosts.map((x) => x.version).filter(Boolean))];
    const runs = vs.length === 1 && hosts.length ? `Everything runs <b>${esc(vs[0])}</b>.` : vs.length ? `Hosts run ${vs.map(esc).join(", ")}.` : "";
    return `<div class="rl-card" data-card="none"><h3>Current release</h3><div class="rel-h"><span class="rl-big">No release pending</span>
      <button type="button" class="rel-refresh" data-rel="refresh" aria-label="Check again"${rls.inflight ? " disabled" : ""}>↻</button></div>
      <p class="rl-muted">${runs} A coordinator proposes the next one with <code>comebye todo add --kind release</code>.</p></div>`;
  }
  const t = d.todo, rl = t.release, ck = d.check, ro = d.rollout;
  const tagged = rl.state === "tagged";
  const allDone = tagged && ro && ro.complete;
  const failed = rl.state === "failed" || (ck && !ck.ok && ck.ci_conclusion && ck.ci_conclusion !== "success") || (d.build && d.build.state === "failure");
  const cls = allDone ? " rl-good" : failed ? " rl-bad" : d.needs_you ? " rl-attn" : "";
  const STATE = { pending: "waiting for you", tagging: "tagging…", tagged: "tagged", failed: "failed" };
  let h = `<div class="rl-card${cls}" data-card="release" data-rel-id="${escAttr(t.id)}"><h3>${tagged ? "Release" : "Proposed release"}</h3>
    <div class="rel-h"><span class="rl-big">${esc(rl.version)}</span><code class="rel-sha cp" role="button" tabindex="0" aria-label="Copy commit" data-copy="${escAttr(rl.commit)}" title="${escAttr(rl.commit)}">${esc(relShort(rl.commit))}</code>
    <span class="rel-state rel-s-${esc(rl.state)}">${esc(STATE[rl.state] || rl.state)}</span>
    <button type="button" class="rel-refresh" data-rel="refresh" aria-label="Check again"${rls.inflight ? " disabled" : ""}>↻</button></div>`;
  h += `<div class="rl-chips">`;
  if (ck) h += relCiChip(ck);
  if (tagged) h += relBuildChip(d) + (d.notes_url ? " " + relChip("none", "release notes", d.notes_url) : "");
  h += `</div>`;
  if (d.simulated) h += `<div class="rel-block" role="alert">SIMULATED: this server runs no git, no GitHub and no upgrade. Nothing below is real.</div>`;
  if (d.dry_run) h += `<div class="rel-note rel-dry">Dry run: the checks run for real, but nothing is tagged or installed.</div>`;
  h += `<dl class="rel-facts"><dt>Commit</dt><dd><code class="rel-sha cp" role="button" tabindex="0" aria-label="Copy commit">${esc(rl.commit)}</code></dd>`;
  if (ck && ck.subject) h += `<dt>Subject</dt><dd>${esc(ck.subject)}</dd>`;
  const rhost = rl.host || d.release_host;
  if (rhost) h += `<dt>${tagged ? "Tagged on" : "Tags from"}</dt><dd>${esc(rhost)}</dd>`;
  if (ck) h += `<dt>Last tag</dt><dd>${esc(ck.previous || "none yet")}</dd>`;
  h += `</dl>`;
  if (!d.check && !d.check_error && (rl.state === "pending" || rl.state === "failed")) h += `<div class="rel-note">Checking the commit with GitHub…</div>`;
  if (d.check_error) h += `<div class="rel-block" role="alert">Could not check the commit: ${esc(d.check_error)}</div>`;
  if (ck && ck.problem) h += `<div class="rel-block" role="alert">Blocked: ${esc(ck.problem)}${ck.ci_conclusion && ck.ci_conclusion !== "success" ? ". Fix CI first." : ""}</div>`;
  if (ck && ck.changes && ck.changes.length) {
    h += `<details class="rel-changes"><summary>Release notes: ${ck.changes.length} change${ck.changes.length === 1 ? "" : "s"} since ${esc(ck.previous || "the start")}</summary><ul>${ck.changes.map((c) => `<li>${esc(c)}</li>`).join("")}</ul></details>`;
  }
  if (rl.state === "failed" && rl.error) h += `<div class="rel-block" role="alert">The last try failed: ${esc(rl.error)}</div>`;
  if (rl.dry_run) h += `<details class="rel-changes"><summary>Last dry run</summary>${cpOut("pre", "Copy", "Copy the dry run output")}<pre>${esc(rl.dry_run)}</pre></details>`;
  if (d.build_error) h += `<div class="rel-note">Build status unknown: ${esc(d.build_error)}</div>`;
  if (d.deploy_error) h += `<div class="rel-note">Deploy status unknown: ${esc(d.deploy_error)}</div>`;

  // Approve.
  if (rl.state === "pending" || rl.state === "failed") {
    if (!d.can_tag) {
      h += `<div class="rel-note">This host is not set up to tag releases (it needs <code>-release-repo</code>). Run <code>tools/release/tag ${esc(rl.version)} ${esc(rl.commit)}</code> yourself.</div>`;
    } else if (rls.confirm && rls.confirm.k === "tag") {
      h += `<div class="rel-confirm" role="group" aria-label="Confirm the release">
        <div>Tag <b>${esc(rl.version)}</b> at <code>${esc(rl.commit)}</code> and push the tag${d.dry_run ? " (dry run: nothing will be pushed)" : ""}? The Release workflow then builds and publishes it.</div>
        <div class="td-acts"><button type="button" class="rel-go" data-rel="confirm-tag"${rls.busy ? " disabled" : ""}>Confirm: release ${esc(rl.version)}</button>
        <button type="button" data-rel="cancel"${rls.busy ? " disabled" : ""}>Cancel</button></div></div>`;
    } else {
      const ok = !!(ck && ck.ok);
      h += `<div class="td-acts"><button type="button" class="rel-approve" data-rel="approve"${ok && !rls.busy ? "" : " disabled"}>Approve release</button></div>`;
    }
  }
  if (rl.state === "tagging") h += `<div class="rel-note">The tag is being pushed…</div>`;
  if (tagged && ro && !ro.complete) {
    if (rls.confirm && rls.confirm.k === "dismiss") {
      h += `<div class="rel-confirm" role="group" aria-label="Confirm dismissing the release">
        <div>Dismiss <b>${esc(rl.version)}</b>? The rollout is abandoned: the release leaves this tab, the badge and the automatic close, and the hub stops watching it. Nothing is changed on any host and the tag stays. Recorded in the audit log.</div>
        <div class="td-acts"><button type="button" class="rel-go rel-dismiss-go" data-rel="confirm-dismiss"${rls.busy ? " disabled" : ""}>Confirm: dismiss ${esc(rl.version)}</button>
        <button type="button" data-rel="cancel"${rls.busy ? " disabled" : ""}>Cancel</button></div></div>`;
    } else {
      h += `<div class="td-acts"><button type="button" class="rel-dismiss" data-rel="dismiss"${rls.busy ? " disabled" : ""}>Dismiss release…</button></div>`;
    }
  }
  if (tagged && ro) {
    if (ro.complete) h += `<div class="rl-line"><span class="rel-chip rel-ok">all upgraded</span> <span class="rel-note">${ro.total} of ${ro.total} hosts run ${esc(rl.version)}</span></div>`;
    else h += `<div class="rl-line rel-note">${esc(relCount(ro))} on ${esc(rl.version)}${ro.offline ? ". The release is not done until the offline host is back and upgraded" : ". Buttons stay until each host matches"}.</div>`;
  }
  if (allDone && t.state === "done") h += `<div class="rel-note">The hub closed its to-do item when the last host upgraded.</div>`;
  else if (t.state === "dropped" || t.state === "done") h += `<div class="rel-note">Its to-do item is ${t.state === "dropped" ? "dropped" : "closed"}; the release stays here until every host runs it.</div>`;

  // Who did what.
  const au = d.audit || [];
  if (au.length) {
    h += `<details class="rel-changes rel-audit"><summary>Record (${au.length})</summary><ul>${au.slice(-12).reverse().map((e) => {
      const at = Date.parse(e.at);
      return `<li>${Number.isNaN(at) ? "" : esc(fmtAgo(at)) + " ago · "}${esc(e.by)} · ${esc(e.action)}${e.host ? " · " + esc(e.host) : ""}${e.ok ? "" : " (not done)"} · ${esc(e.detail || "")}</li>`;
    }).join("")}</ul></details>`;
  }
  return h + `</div>`;
}

function relHistoryHtml(d) {
  const hist = d.history || [];
  let h = `<div class="rl-card" data-history><h3>History</h3>`;
  if (!hist.length) return h + `<div class="rel-note">No releases yet.</div></div>`;
  h += `<table class="rl-hist"><tbody>`;
  for (const r of hist) {
    const at = r.tagged_at ? new Date(r.tagged_at) : null;
    const date = at && !Number.isNaN(at.getTime()) ? at.toLocaleDateString(undefined, { month: "short", day: "numeric" }) : "";
    const link = r.notes_url && todoLinkHref(r.notes_url) ? `<a href="${escAttr(r.notes_url)}" target="_blank" rel="noopener noreferrer">notes ↗</a>` : "";
    h += `<tr><td class="rl-hv">${esc(r.version)}</td><td class="rl-hd">${esc(date)}</td><td class="rl-hn2"><code>${esc(relShort(r.commit))}</code> ${link}</td></tr>`;
  }
  return h + `</tbody></table></div>`;
}

function relPaneHtml() {
  const d = rls.data;
  if (!d) return rls.err && rlsSrc.at ? `<div class="rel-block" role="alert">Could not load the releases: ${esc(rls.err)}</div>` : srcWaitHtml(rlsSrc);
  return `${rls.err ? `<div class="rel-block rl-err-top" role="alert">Could not refresh: ${esc(rls.err)}</div>` : ""}
    <div class="rl-wrap"><div class="rl-a-card">${relCardHtml(d)}</div><div class="rl-a-fleet">${relFleetHtml(d)}</div><div class="rl-a-hist">${relHistoryHtml(d)}</div></div>`;
}

function renderReleases() {
  const el = $("pr-releases");
  const html = relPaneHtml();
  if (el._html === html) return;
  // Keep the scroll and the focused button across a redraw.
  const ae = document.activeElement, keep = ae && el.contains(ae) && ae.dataset.rel ? { rel: ae.dataset.rel, host: ae.dataset.host || "" } : null;
  el._html = html;
  patchHTML(el, html);
  if (keep) {
    const b = [...el.querySelectorAll("[data-rel]")].find((x) => x.dataset.rel === keep.rel && (x.dataset.host || "") === keep.host);
    if (b && !b.disabled) b.focus({ preventScroll: true });
  }
}

async function relPost(path, body) {
  rls.busy = true;
  renderReleases();
  try {
    await api(path, { method: "POST", headers: { "X-Comebye-Csrf": (rls.data && rls.data.csrf) || "" }, body: JSON.stringify(body), timeout: 60000 });
    rls.confirm = null;
    return true;
  } catch (e) {
    if (e.code === "csrf") { await loadReleases(false); toast("The page was out of date. Check the details and try again.", true); }
    else toast(e.message, true);
    return false;
  } finally {
    rls.busy = false;
  }
}

async function relClick(act, host) {
  const d = rls.data;
  if (!d || (!d.todo && !(roOther(d) && act.startsWith("ro-")))) { if (act === "refresh") loadReleases(true); return; }
  const t = d.todo || {}, id = encodeURIComponent(t.id || "");
  switch (act) {
    case "refresh": loadReleases(true); return;
    case "approve": rls.confirm = { k: "tag" }; break;
    case "up": rls.confirm = { k: "up", host, rollback: false }; break;
    case "rollback": rls.confirm = { k: "up", host, rollback: true }; break;
    case "deploy": rls.confirm = { k: "deploy" }; break;
    case "dismiss": rls.confirm = { k: "dismiss" }; break;
    case "done-skip-offline":
      if (await relPost(`/api/todos/${id}/done`, { skip_offline: true })) toast(`${t.release.version} done; offline hosts skipped.`);
      todos.loadedAt = 0;
      loadTodos();
      await loadReleases(true);
      return;
    case "confirm-dismiss":
      if (await relPost(`/api/release/${id}/dismiss`, { version: t.release.version, commit: t.release.commit })) toast(`${t.release.version} dismissed.`);
      todos.loadedAt = 0;
      loadTodos();
      await loadReleases(true);
      return;
    case "cancel": rls.confirm = null; break;
    case "rollout": rls.confirm = { k: "rollout", order: (d.rollout_plan || []).filter((st) => st.wave !== "hub").map((st) => st.host), hub: (d.rollout_plan || []).some((st) => st.wave === "hub") }; break;
    case "rollout-again": {
      // Only the hosts the last rollout skipped, still behind (the plan lists only those).
      const order = roAgain(d, roJob(d));
      rls.confirm = { k: "rollout", order, hub: (d.rollout_plan || []).some((st) => st.wave === "hub") };
      break;
    }
    case "confirm-rollout": {
      const c = rls.confirm;
      if (!c || !c.order || (!c.order.length && !c.hub)) return;
      if (await relPost("/api/release/rollout", { todo: t.id, version: t.release.version, commit: t.release.commit, hosts: c.order, hub: !!c.hub, skip_soak: !!c.skip_soak })) toast("Rolling out " + t.release.version + "…");
      await loadReleases(true);
      return;
    }
    case "ro-pause": case "ro-resume": case "ro-cancel": case "ro-skip-soak": {
      const job = roJob(d) || roOther(d);
      if (!job) return;
      const verb = act.slice(3);
      if (await relPost(`/api/release/rollout/${verb}`, { id: job.id })) toast({ pause: "Pausing after the step in flight…", resume: "Resuming…", cancel: "Rollout cancelled. Nothing was reverted.", "skip-soak": "Soak skipped: the other hosts follow." }[verb]);
      await loadReleases(true);
      return;
    }
    case "confirm-deploy":
      if (await relPost(`/api/release/${id}/deploy`, { version: t.release.version, commit: t.release.commit })) toast("Started.");
      await loadReleases(true);
      return;
    case "confirm-tag":
      if (await relPost(`/api/release/${id}/approve`, { version: t.release.version, commit: t.release.commit })) toast("Approved. Tagging…");
      todos.loadedAt = 0;
      loadTodos();
      await loadReleases(true);
      return;
    case "confirm-up": {
      const c = rls.confirm;
      if (!c) return;
      if (await relPost(`/api/hosts/${encodeURIComponent(c.host)}/release/upgrade`, { todo: t.id, version: t.release.version, rollback: !!c.rollback })) toast(`${c.rollback ? "Rolling back" : "Upgrading"} ${c.host}…`);
      await loadReleases(true);
      return;
    }
    default: return;
  }
  renderReleases();
}
cacheItem("releases", {
  src: rlsSrc,
  get: () => (rls.data ? cacheCut(rls.data, 4000) : null),
  put: (d) => { if (!d || typeof d !== "object") return false; rls.data = d; rls.err = ""; },
  drop: () => { rls.data = null; },
});
