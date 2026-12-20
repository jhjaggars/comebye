// The Usage screen against a real hub and a real peer, with fixture session
// files for both (usagefix.mjs: counts only, no text) and a fake herdr whose
// coordinator is "lab". The hub counts its own files, gathers the peer's,
// and labels sessions from the ledger. Run under the servers' real
// Content-Security-Policy (the charts are drawn by hand, nothing is loaded).
//
//   node usage.mjs OUT_DIR   (env: COMEBYE_BIN, FAKE_HERDR, SCHEME=dark|light)
//
// Each check runs at 1280 (desktop) and 390 (phone).
import { launch, freePort, settled, shotOf } from "./lib.mjs";
import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const [out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, fakeHerdr = process.env.FAKE_HERDR;
if (!bin || !fakeHerdr) { console.error("usage.mjs: set COMEBYE_BIN and FAKE_HERDR"); process.exit(2); }
const here = path.dirname(fileURLToPath(import.meta.url));
const dark = process.env.SCHEME !== "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "usage-ui-"));
const results = [], log = [], procs = [];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
// launchUsage: lib.mjs's launch, with a page that does not read usage again by itself. The hub says "usage changed" when
// a count moved, and the page has a slow safety read of its own: the screen is then rebuilt, a bar focused for the
// keyboard loses its focus before the Enter, and a click can press one node and release on another. The event is not what
// those checks are about (one check below is, with a plain launch); every read they ask for (opening, a switch, Save)
// still happens.
const launchUsage = async (opts) => {
  const l = await launch(opts);
  await l.page.addInitScript(() => document.addEventListener("DOMContentLoaded", () => {
    if (typeof changed !== "function") return;
    const real = changed;
    changed = (kind) => { if (kind !== "usage") real(kind); };
  }));
  return l;
};

spawnSync("node", [path.join(here, "usagefix.mjs"), path.join(work, "usage")], { stdio: "ignore" });
fs.mkdirSync(path.join(work, "state-hub"), { recursive: true });
fs.copyFileSync(path.join(work, "usage/ledger.json"), path.join(work, "state-hub/ledger.json"));
// Plan limits (#158): each host's own readings; the hub merges the shared Claude account and gathers the peer's Codex one.
fs.copyFileSync(path.join(work, "usage/hub/limits.json"), path.join(work, "state-hub/limits.json"));
fs.mkdirSync(path.join(work, "state-kube"), { recursive: true });
fs.copyFileSync(path.join(work, "usage/peer/limits.json"), path.join(work, "state-kube/limits.json"));

function start(name, args, env) {
  const f = fs.openSync(path.join(out, `usage-${name}.log`), "w");
  const p = spawn(args[0], args.slice(1), { env: { ...process.env, COMEBYE_TEST_INSECURE_PEERS: "1", COMEBYE_USAGE_INTERVAL: "2s", ...env }, stdio: ["ignore", f, f] });
  procs.push(p);
  return p;
}
const up = async (url) => { for (let i = 0; i < 80; i++) { try { if ((await fetch(url)).ok) return; } catch {} await sleep(100); } throw new Error(url + " did not start"); };

// A stub model endpoint for the hub's activity summaries (off until the last check): a fixed answer, and a count.
let stubCalls = 0;
const stub = http.createServer((q, r) => {
  q.resume();
  q.on("end", () => {
    stubCalls++;
    r.setHeader("Content-Type", "application/json");
    r.end(JSON.stringify({ model: "stub", choices: [{ message: { role: "assistant", content: JSON.stringify({ doing: "the fixture task is in progress", finished: "", flag: "none" }) } }], usage: { prompt_tokens: 40000, completion_tokens: 20 } }));
  });
});
await new Promise((r) => stub.listen(0, "127.0.0.1", r));

const hubPort = await freePort(), kubePort = await freePort();
const base = `http://127.0.0.1:${hubPort}`;
let browser;
try {
  start("herdr", [fakeHerdr, "-sock", path.join(work, "h.sock"), "-dir", path.join(work, "tx"), "-fixtures"]);
  for (let i = 0; i < 50 && !fs.existsSync(path.join(work, "h.sock")); i++) await sleep(100);
  start("kube", [bin, "serve", "-sock", path.join(work, "h.sock"), "-addr", `127.0.0.1:${kubePort}`, "-insecure-no-auth", "-test-mode", "-push=false", "-state-dir", path.join(work, "state-kube"), "-host-name", "kube", "-ledger=false"],
    { COMEBYE_ARCHIVE_CLAUDE_DIR: path.join(work, "usage/peer/claude"), COMEBYE_ARCHIVE_PI_DIR: path.join(work, "usage/peer/pi") });
  await up(`http://127.0.0.1:${kubePort}/api/agents`);
  start("hub", [bin, "serve", "-sock", path.join(work, "h.sock"), "-addr", `127.0.0.1:${hubPort}`, "-insecure-no-auth", "-test-mode", "-push=false", "-state-dir", path.join(work, "state-hub"), "-host-name", "devbox", "-peers", `kube=http://127.0.0.1:${kubePort}`, "-test-summary-every", "2s"],
    { COMEBYE_SUMMARY_URL: `http://127.0.0.1:${stub.address().port}/v1`, COMEBYE_SUMMARY_MODEL: "stub", COMEBYE_ARCHIVE_CLAUDE_DIR: path.join(work, "usage/hub/claude"), COMEBYE_ARCHIVE_PI_DIR: path.join(work, "usage/hub/pi") });
  await up(base + "/api/agents");
  const j = (m, p, body) => fetch(base + p, { method: m, headers: { "Content-Type": "application/json" }, body: body && JSON.stringify(body) }).then(async (r) => ({ status: r.status, body: await r.json().catch(() => ({})) }));
  // The hub's own lab: the peer runs on the same fake herdr, so it has one too, and a hub that has just started can list
  // the peer's agents before its own. A coordinator on the peer would leave the hub's sessions unlabelled for good.
  let lah;
  for (let i = 0; i < 100 && !lah; i++) {
    lah = ((await j("GET", "/api/agents")).body.agents || []).find((a) => a.name === "lab" && a.host === "devbox");
    if (!lah) await sleep(100);
  }
  if (!lah) throw new Error("fixture agent lab missing on the hub");
  const role = await j("POST", "/api/roles", { agent_id: lah.id, role: "coordinator" });
  if (role.status !== 200) throw new Error("making lab the coordinator: " + JSON.stringify(role));
  // wait until the hub has gathered the peer and labelled the coordinator
  let ready = false, seen = "";
  for (let i = 0; i < 100 && !ready; i++) {
    const r = await j("GET", "/api/usage?by=role&since=14d");
    const gs = Object.fromEntries((r.body.groups || []).map((g) => [g.key, g.fresh]));
    const kube = (r.body.hosts || []).find((h) => h.name === "kube");
    const prov = new Set((r.body.limits || []).map((l) => l.provider));
    ready = !!(gs.coordinator && gs.worker && kube && kube.gathered && prov.has("codex"));
    seen = JSON.stringify({ roles: Object.keys(gs), kube, limits: [...prov] });
    if (!ready) await sleep(200);
  }
  if (!ready) throw new Error("the hub never gathered the peer and labelled the coordinator: " + seen);

  async function check(name, fn) {
    try { await fn(); results.push([name, true, ""]); }
    catch (e) { results.push([name, false, String(e.message).split("\n")[0]]); }
  }
  const api = (p) => fetch(base + p).then((r) => r.json());

  for (const width of [1280, 390]) {
    const tag = width >= 1100 ? "desktop" : "phone";
    // The first check runs under the server's real Content-Security-Policy (script-src 'self'): the charts are drawn
    // by hand and nothing is loaded. The driver's own waits need eval, so the rest run with the policy bypassed.
    let { browser: b, page } = await launchUsage({ width, height: width >= 1100 ? 900 : 844, dark, bypassCSP: false });
    browser = b;
    page.on("console", (m) => log.push(`console.${m.type()}: ${m.text()}`));
    page.on("pageerror", (e) => log.push(`pageerror: ${e.message}`));
    const shot = (n, full) => page.screenshot({ path: `${out}/usage-${tag}-${n}.png` }).catch(() => {});
    const tall = async (n) => { const h = await page.evaluate(() => document.querySelector("#us-view").scrollHeight + 120); await page.setViewportSize({ width, height: Math.min(h, 4000) }); await shot(n); await page.setViewportSize({ width, height: width >= 1100 ? 900 : 844 }); };
    const noHScroll = async () => {
      const w = await page.evaluate(() => [document.documentElement.scrollWidth, innerWidth, document.querySelector("#us-body").scrollWidth, document.querySelector("#us-body").clientWidth]);
      if (w[0] > w[1] || w[2] > w[3]) throw new Error("horizontal overflow " + w.join("/"));
    };
    // press a switch and wait for the read it starts: the next click or key would otherwise meet the redraw it ends with
    const press = async (name) => { await page.getByRole("button", { name, exact: true }).click(); await settled(page); };
    const legend = () => page.locator("#us-legend").innerText();
    const open = async (hash) => { await page.goto(base + "/" + hash, { waitUntil: "load" }); await page.waitForSelector("#us-chart svg"); await settled(page); };

    await check(`${tag}: the screen opens with tiles, a stacked chart and the numbers match the API`, async () => {
      await open("#/usage");
      const a = await api(`/api/usage?by=kind&since=14d&tz=${-new Date().getTimezoneOffset()}`); // the browser buckets days in its own zone
      const tiles = await page.locator(".us-tile").allInnerTexts();
      if (tiles.length !== 4) throw new Error("tiles: " + tiles.length);
      const fmt = (n) => (n >= 1e6 ? (n / 1e6).toFixed(n >= 1e8 ? 0 : 1) + "M" : (n / 1e3).toFixed(n >= 1e5 ? 0 : 1) + "k");
      if (!tiles[0].includes(fmt(a.totals.fresh))) throw new Error(`fresh tile ${JSON.stringify(tiles[0])} vs ${fmt(a.totals.fresh)}`);
      if (!tiles[1].includes(fmt(a.totals.cr))) throw new Error("cache reads tile: " + tiles[1]);
      if (!/no price/.test(tiles[3])) throw new Error("the cost tile does not say pi has no price: " + tiles[3]);
      const bars = await page.locator("#us-chart g[data-i]").count();
      if (bars !== a.buckets.length) throw new Error(`bars ${bars} vs buckets ${a.buckets.length}`);
      const lg = await legend();
      if (!lg.includes("claude") || !lg.includes("pi")) throw new Error("legend: " + lg);
      await noHScroll();
      await tall("overview");
    });

    await check(`${tag}: no Content-Security-Policy violation drew the screen`, async () => {
      if (log.some((l) => /Content Security Policy|Refused to/.test(l))) throw new Error(log.find((l) => /Content Security Policy|Refused to/.test(l)));
      await page.close(); await browser.close();
      ({ browser: b, page } = await launchUsage({ width, height: width >= 1100 ? 900 : 844, dark }));
      browser = b;
      page.on("console", (m) => log.push(`console.${m.type()}: ${m.text()}`));
      page.on("pageerror", (e) => log.push(`pageerror: ${e.message}`));
      await open("#/usage");
    });

    await check(`${tag}: the Plan limits card has a box per account, a bar per window, and its states`, async () => {
      const a = await api("/api/usage?since=14d");
      const lim = a.limits || [];
      if (lim.length !== 3) throw new Error("the fixture has 3 accounts, the API answers " + lim.length);
      const card = page.locator(".us-limits");
      // the card is the first card of the screen, above the controls
      const first = await page.evaluate(() => document.querySelector("#us-view .us-card")?.classList.contains("us-limits"));
      if (!first) throw new Error("the Plan limits card is not at the top");
      const boxes = card.locator(".us-acct");
      if ((await boxes.count()) !== 3) throw new Error("boxes: " + (await boxes.count()));
      // the account both hosts read shows once, with both hosts and the newer reading of its 5-hour window
      const shared = card.locator('.us-acct[data-account="3f9a1c0e5b7d2a41"]');
      const st = await shared.innerText();
      if (!/Claude/.test(st) || !/Max 5x/.test(st) || !/devbox/.test(st) || !/kube/.test(st)) throw new Error("shared account: " + st);
      if (!/38%/.test(await shared.locator('[data-win="five_hour"] .val').innerText())) throw new Error("the 5-hour window is not the newest reading");
      if (!(await shared.locator('[data-win="five_hour"] .pace').count())) throw new Error("no pace mark");
      if (!(await shared.locator('[data-win="seven_day"]').getAttribute("class")).includes("ahead")) throw new Error("82% against a 71% pace is not ahead");
      // Codex: provider-neutral, limited
      const cx = card.locator('.us-acct[data-provider="codex"]');
      const ct = await cx.innerText();
      if (!/Codex/.test(ct) || !/Plus/.test(ct) || !/limited/.test(ct)) throw new Error("codex: " + ct);
      if (!(await cx.locator('[data-win="primary"]').getAttribute("class")).includes("limited")) throw new Error("100% is not limited");
      if (await cx.locator('[data-win="primary"] .pace').count()) throw new Error("a limited window has a pace mark");
      // the stale account, whose 5-hour window has reset since its reading
      const old = card.locator('.us-acct[data-account="8d42e6b0c1f3a957"]');
      if (!(await old.getAttribute("class")).includes("stale") || !/stale/.test(await old.innerText())) throw new Error("not stale");
      const gone = old.locator('[data-win="five_hour"]');
      if (!(await gone.getAttribute("class")).includes("gone") || !/reset since/.test(await gone.innerText())) throw new Error("the passed window is not gone: " + (await gone.innerText()));
      // never an email, and the account shows only a short hash
      if (/@/.test(await card.innerText())) throw new Error("an @ in the card");
      await noHScroll();
      // Not card.screenshot: it holds the element, and a rebuild of the screen meanwhile (see launchUsage) failed this
      // check with "Element is not attached to the DOM".
      await shotOf(page, ".us-limits", `${out}/usage-${tag}-limits.png`);
    });

    await check(`${tag}: the category switcher regroups the chart (model, host, token type)`, async () => {
      await press("Model");
      await page.waitForFunction(() => document.querySelector("#us-legend").innerText.includes("claude-opus-5-5"));
      let lg = await legend();
      if (!lg.includes("homelab/glm-5-3")) throw new Error("model legend: " + lg);
      await press("Host");
      await page.waitForFunction(() => document.querySelector("#us-legend").innerText.includes("kube"));
      lg = await legend();
      if (!lg.includes("devbox")) throw new Error("host legend: " + lg);
      await press("Token type");
      await page.waitForFunction(() => document.querySelector("#us-legend").innerText.includes("cache write"));
      lg = await legend();
      if (!lg.includes("input") || !lg.includes("output")) throw new Error("token legend: " + lg);
      if (!(await page.url()).includes("d=token")) throw new Error("the URL does not follow the switcher: " + page.url());
      await press("Role");
      await page.waitForFunction(() => document.querySelector("#us-legend").innerText.includes("coordinator"));
      await press("Purpose");
      await page.waitForFunction(() => /build/.test(document.querySelector("#us-legend").innerText));
      lg = await legend();
      if (!lg.includes("review")) throw new Error("the handoff --purpose review is missing: " + lg);
      await press("Agent");
    });

    await check(`${tag}: a bar can be picked for its numbers (tap or keyboard)`, async () => {
      await page.locator("#us-chart g[data-i]").nth(5).click();
      await page.waitForFunction(() => /:\s+\d/.test(document.querySelector("#us-read").textContent));
      const r1 = await page.locator("#us-read").innerText();
      await page.locator("#us-chart g[data-i]").nth(6).focus();
      await page.keyboard.press("Enter");
      await page.waitForFunction((x) => document.querySelector("#us-read").textContent !== x, r1);
    });

    await check(`${tag}: the measure switch shows all tokens and dollars`, async () => {
      await press("All tokens");
      await page.waitForFunction(() => /\d(\.\d)?[MB]/.test(document.querySelector("#us-legend").innerText));
      await press("Est. dollars");
      await page.waitForFunction(() => /\$/.test(document.querySelector("#us-legend").innerText));
      if (!(await page.url()).includes("m=cost")) throw new Error("URL: " + page.url());
      await press("Fresh tokens");
    });

    await check(`${tag}: drill down project, handoff, session and back`, async () => {
      await page.locator('button.us-row[data-us-down="comebye"]').click();
      await page.waitForFunction(() => document.querySelector(".us-crumbs").innerText.includes("comebye"));
      const t = await page.locator(".us-rows").first().innerText();
      for (const want of ["usage-collector", "usage-screen", "fix-detail-menu", "research-cache"]) if (!t.includes(want)) throw new Error(`handoffs lack ${want}: ${t.slice(0, 200)}`);
      await page.locator('button.us-row', { hasText: "usage-collector" }).click();
      await page.waitForFunction(() => document.querySelector(".us-crumbs").innerText.includes("usage-collector"));
      const s = await page.locator(".us-rows").first().innerText();
      if (!/claude/.test(s) || !s.includes("00000000")) throw new Error("sessions: " + s.slice(0, 200));
      if (!(await page.url()).includes("p=comebye") || !(await page.url()).includes("h=")) throw new Error("URL: " + page.url());
      await noHScroll();
      await tall("drill");
      await page.locator('[data-us-crumb="1"]').click();
      await page.waitForFunction(() => !document.querySelector(".us-crumbs").innerText.includes("usage-collector"));
      await page.locator('[data-us-crumb="0"]').click();
      await page.waitForFunction(() => document.querySelector('button.us-row[data-us-down="comebye"]'));
    });

    await check(`${tag}: the coordinator is called out with its context per request`, async () => {
      const t = await page.locator(".us-coord").innerText();
      if (!/context sent per request/.test(t) || !/replies/.test(t)) throw new Error("coordinator card: " + t.slice(0, 200));
      const ro = await api("/api/usage?by=role&since=14d");
      const c = ro.groups.find((g) => g.key === "coordinator");
      if (!c || !t.includes(c.fresh >= 1e6 ? (c.fresh / 1e6).toFixed(1) + "M" : (c.fresh / 1e3).toFixed(0) + "k")) throw new Error("the card does not show the coordinator's fresh tokens");
      if (!(await page.locator(".us-coord svg polyline").count())) throw new Error("no context line");
    });

    await check(`${tag}: cache efficiency lists each model with hit rate`, async () => {
      const t = await page.locator('[aria-label="Cache efficiency"]').innerText();
      if (!t.includes("claude-opus-5-5") || !/9\d%/.test(t) || !/reads per write/.test(t)) throw new Error(t.slice(0, 200));
    });

    await check(`${tag}: a range switch reloads (24 hours is by the hour)`, async () => {
      await press("24h");
      await page.waitForFunction(() => document.querySelectorAll("#us-chart g[data-i]").length >= 24);
      await press("14 days");
      await page.waitForFunction(() => document.querySelectorAll("#us-chart g[data-i]").length < 24);
    });

    await check(`${tag}: a deep link restores the state`, async () => {
      await open("#/usage?d=model&p=comebye&r=7");
      await page.waitForFunction(() => document.querySelector("#us-legend").innerText.includes("claude-opus-5-5"));
      if ((await page.locator('[data-us-r="7"]').getAttribute("aria-pressed")) !== "true") throw new Error("range not restored");
      if (!(await page.locator(".us-crumbs").innerText()).includes("comebye")) throw new Error("drill not restored");
      await open("#/usage");
    });

    await check(`${tag}: a price for a Pi model turns tokens into dollars`, async () => {
      const before = await api("/api/usage?by=kind&since=14d");
      if (!(before.totals.unpriced > 0)) throw new Error("fixture has no unpriced tokens");
      await page.locator("#us-pricedet summary").click();
      await page.waitForSelector('#us-pricebody tr[data-model="claude-opus-5-5"]');
      await page.locator("#us-newmodel").fill("homelab/glm-5-3");
      await page.locator('#us-newrow input[data-f="in"]').fill("1");
      await page.locator('#us-newrow input[data-f="out"]').fill("4");
      await shot("prices");
      await page.locator("#us-saveprices").click();
      await page.waitForFunction(() => /Saved/.test(document.querySelector("#us-pricemsg")?.textContent || ""), null, { timeout: 5000 });
      const after = await api("/api/usage?by=kind&since=14d");
      if (!(after.totals.usd > before.totals.usd) || !(after.totals.unpriced < before.totals.unpriced)) throw new Error(`usd ${before.totals.usd} -> ${after.totals.usd}`);
      const p = await api("/api/usage/prices");
      if (!p.custom["homelab/glm-5-3"] || p.custom["homelab/glm-5-3"].out !== 4) throw new Error("custom: " + JSON.stringify(p.custom));
      await page.locator("#us-resetprices").click();
      await page.waitForFunction(() => /defaults/.test(document.querySelector("#us-pricemsg")?.textContent || ""), null, { timeout: 5000 });
    });

    await check(`${tag}: an agent and the Status page carry the handoff's usage chip, and it opens the drilled screen`, async () => {
      const th = (await api("/api/usage?by=kind&since=14d&limit=100")).top_handoffs;
      const row = th.find((h) => h.name === "usage-collector");
      if (!row) throw new Error("no usage-collector handoff in the API");
      const { agents } = await api("/api/agents");
      const live = agents.find((x) => x.name !== "lab");
      // The fixture ledger only holds removed workers: make one of them the live agent's running handoff, in the browser only
      // (in the ledger, and on the board, which is all the Status page draws).
      await page.route(/\/api\/ledger$/, async (r) => {
        const resp = await r.fetch(); const j = await resp.json();
        const e = j.entries.find((x) => x.id === row.handoff);
        if (e) { e.agent_id = live.id; e.status = "running"; e.finished_at = null; e.created_at = new Date(Date.now() - 3600000).toISOString(); }
        await r.fulfill({ response: resp, json: j });
      });
      // A navigation can cancel the request while the hub answers it: then there is nothing left to fulfill.
      await page.route(/\/api\/board$/, async (r) => {
        try {
          const resp = await r.fetch(); const j = await resp.json();
          const l = j.lanes.find((x) => x.key === "running");
          l.items.unshift({ id: row.handoff, type: "handoff", title: "usage-collector", project: "comebye", state: "running", agent: live.id, since: new Date(Date.now() - 3600000).toISOString() });
          l.count++;
          await r.fulfill({ response: resp, json: j });
        } catch {}
      });
      const want = (n) => (n >= 1e6 ? (n / 1e6).toFixed(n >= 1e8 ? 0 : 1) + "M" : (n / 1e3).toFixed(n >= 1e5 ? 0 : 1) + "k");
      await page.goto(base + "/", { waitUntil: "load" });
      await page.waitForFunction((id) => document.querySelector(`#agents .agent[data-id="${id}"] .us-chip`), live.id, { timeout: 15000 });
      const rowChip = await page.locator(`#agents .agent[data-id="${live.id}"] .us-chip`).innerText();
      if (!rowChip.startsWith(want(row.fresh) + " tokens")) throw new Error(`row chip "${rowChip}" vs ${want(row.fresh)}`);
      if (!/cache \d+%/.test(rowChip)) throw new Error("no cache hit in " + rowChip);
      if (await page.locator(`#agents .agent[data-id="${live.id}"] a.us-chip`).count()) throw new Error("a link inside a row that is itself a button");
      await shot("chip-row");
      await page.locator(`#agents .agent[data-id="${live.id}"]`).click();
      await page.waitForSelector("#d-usage a.us-chip", { state: "visible" });
      const box = await page.locator("#d-usage a.us-chip").boundingBox();
      if (await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw new Error("page scrolls sideways");
      await shot("chip-detail");
      await page.locator("#d-usage a.us-chip").click();
      // A chart is no sign the drill has loaded: the screen draws what it already holds (the view opened before, All
      // projects) at once, and the handoff's name reaches the crumbs only with the drill's own load. Wait for that.
      await page.waitForSelector("#us-chart svg");
      await page.waitForFunction(() => /usage-collector/.test(document.querySelector(".us-crumbs")?.innerText || ""), null, { timeout: 8000 }).catch(() => {});
      const crumbs = await page.locator(".us-crumbs").innerText();
      if (!crumbs.includes("comebye") || !crumbs.includes("usage-collector")) throw new Error("crumbs " + crumbs);
      const val = (await page.locator(".us-rows .us-row .val").first().innerText()).split(/\s/)[0];
      if (val !== want(row.fresh)) throw new Error(`the drill row says ${val}, the chip ${want(row.fresh)}`);
      await noHScroll();
      // The same chip links from the Status page.
      if (width >= 1100) {
        await page.goto(base + "/#/status", { waitUntil: "load" });
        await page.evaluate(() => { board.open.add("running"); renderStatus(); });
        await page.waitForSelector("#ps-body a.us-chip", { timeout: 15000 });
        await shot("chip-status");
      }
      await page.unroute(/\/api\/ledger$/);
      await page.unroute(/\/api\/board$/);
    });

    await check(`${tag}: Back leaves the screen and Escape does too`, async () => {
      await open("#/usage");
      if (width >= 1100) {
        // In the pane: the nav and the agent list stay, Usage is the active row, and there is no back arrow to need.
        const s = await page.evaluate(() => { const v = (q) => { const e = document.querySelector(q); if (!e) return false; const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0; }; return { nav: v("#nav"), list: v("#agents"), row: !!document.querySelector('#nav .nv.on[data-page="usage"]'), back: v("#us-back"), left: Math.round(document.querySelector("#usage").getBoundingClientRect().left) }; });
        if (!s.nav || !s.list || !s.row || s.back || s.left < 300) throw new Error("Usage does not sit in the pane: " + JSON.stringify(s));
      } else {
        await page.locator("#us-back").click();
        await page.waitForSelector("#usage", { state: "hidden" });
        await open("#/usage");
      }
      await page.keyboard.press("Escape");
      await page.waitForSelector("#usage", { state: "hidden" });
    });
    await page.close();
    await browser.close();
    browser = null;
  }

  // "usage changed" comes when a count moved, and only then: an open screen is left alone by gathers that bring nothing
  // new, and shows new tokens of the peer without being touched.
  await check("an open screen is not redrawn by gathers with nothing new, and is when the peer's counts move", async () => {
    const gathered = async () => (await api("/api/usage?since=1d")).hosts.find((h) => h.name === "kube").gathered;
    const session = path.join(work, "usage/peer/claude/-home-p--worktrees-hypershell-feat-gitops/d0000000-0000-4000-8000-000000000001.jsonl");
    for (const width of [1280, 390]) {
      const { browser: b, page } = await launch({ width, height: 844, dark });
      browser = b;
      await page.goto(base + "/#/usage", { waitUntil: "load" });
      await page.waitForSelector("#us-chart svg");
      await settled(page);
      await page.evaluate(() => { document.querySelector("#us-chart svg").dataset.kept = "1"; });
      const tile = () => page.locator(".us-tile").first().innerText();
      const t0 = await tile(), g0 = await gathered();
      for (let i = 0; i < 100 && (await gathered()) < g0 + 6; i++) await sleep(200); // three gathers, 2 s apart
      if ((await gathered()) < g0 + 6) throw new Error("the hub stopped gathering");
      await settled(page);
      if (!(await page.locator('#us-chart svg[data-kept="1"]').count())) throw new Error(`${width}px: redrawn, and no count moved`);
      await page.screenshot({ path: `${out}/usage-${width}-live-before.png` });
      fs.appendFileSync(session, JSON.stringify({ type: "assistant", timestamp: new Date().toISOString(), cwd: "/home/p/.worktrees/hypershell/feat-gitops", gitBranch: "feat/gitops", isSidechain: false,
        message: { id: "msg_live_" + width, model: "claude-sonnet-5-5", usage: { input_tokens: 3000000, output_tokens: 1000, cache_creation_input_tokens: 0, cache_read_input_tokens: 0 } } }) + "\n");
      await page.waitForFunction((x) => document.querySelector(".us-tile").innerText !== x, t0, { timeout: 15000 });
      await settled(page);
      const a = await api(`/api/usage?by=kind&since=14d&tz=${-new Date().getTimezoneOffset()}`);
      const now = await tile();
      if (!now.includes((a.totals.fresh / 1e6).toFixed(a.totals.fresh >= 1e8 ? 0 : 1) + "M")) throw new Error(`${width}px: the tile says ${JSON.stringify(now)}, the API ${a.totals.fresh}`);
      await page.screenshot({ path: `${out}/usage-${width}-live-after.png` });
      await b.close();
      browser = null;
    }
  });

  // The hub's activity summaries: each call is counted under role hub, purpose summaries, and the screen shows the row.
  await check("the summaries purpose shows on the Usage screen, on both widths", async () => {
    if (stubCalls) throw new Error(`${stubCalls} model calls with summaries off`);
    const put = await j("PUT", "/api/settings", { summaries: { on: true } });
    if (put.status !== 200) throw new Error("switching on: " + JSON.stringify(put));
    let row;
    for (let i = 0; i < 150 && !row; i++) { row = ((await api("/api/usage?by=purpose&since=14d")).groups || []).find((g) => g.key === "summaries"); if (!row) await sleep(200); }
    await j("PUT", "/api/settings", { summaries: { on: false } });
    if (!row || !row.fresh || !stubCalls) throw new Error("no summaries row in the API: " + JSON.stringify(row));
    for (const width of [1280, 390]) {
      const { browser: b, page } = await launchUsage({ width, height: 844, dark });
      browser = b;
      await page.goto(base + "/#/usage", { waitUntil: "load" });
      await page.waitForSelector("#us-chart svg");
      await page.getByRole("button", { name: "Purpose", exact: true }).click();
      await page.waitForFunction(() => /summaries/.test(document.querySelector("#us-view").innerText), null, { timeout: 8000 });
      if (await page.evaluate(() => document.documentElement.scrollWidth > innerWidth)) throw new Error(`${width}px: the page scrolls sideways`);
      await page.screenshot({ path: `${out}/usage-${width}-summaries.png` }).catch(() => {});
      await b.close();
      browser = null;
    }
  });
  await check("the transcript text never reaches the hub's store", async () => {
    const f = fs.readFileSync(path.join(work, "state-hub/usage.json"), "utf8");
    if (/"text"|"content"|"message"/.test(f)) throw new Error("usage.json has message fields");
  });
  await check("a bad agent token is refused", async () => {
    const c = await fetch(base + "/api/usage", { headers: { "X-Comebye-Agent-Token": "nope" } });
    if (c.status !== 401 && c.status !== 403) throw new Error("a bad agent token got " + c.status);
  });
} finally {
  if (browser) await browser.close().catch(() => {});
  for (const p of procs) p.kill();
  stub.close();
  fs.rmSync(work, { recursive: true, force: true });
}

fs.writeFileSync(`${out}/usage-console.log`, log.join("\n") + "\n");
let failed = 0;
for (const [name, ok, why] of results) { console.log(`${ok ? "PASS" : "FAIL"} ${name}${ok ? "" : ": " + why}`); if (!ok) failed++; }
const errs = log.filter((l) => /pageerror|console\.error/.test(l) && !/Failed to load resource/.test(l));
if (errs.length) { console.log("FAIL console errors:\n  " + errs.join("\n  ")); failed++; }
process.exit(failed ? 1 : 0);
