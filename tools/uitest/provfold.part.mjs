// The hub's provisioner is part of the hub: real servers. A hub, a peer "prov" that is the in-cluster provisioner's
// shape (-hub-only -ledger=false -hub, -provision-config with a stand-in worker tool: no herdr, it says it is the
// provisioner), and a peer "quiet" with no herdr that says nothing more (an older provisioner, or any other no-agents
// peer). The Hosts list shows the hub with its provisioner inside it, and "quiet" as a host of its own; the hub's page
// shows the provisioner (what it does, version, health, last seen); when the provisioner stops, the hub's entry says so.
//
//   (a part of fleetjourney.mjs) provfold OUT_DIR       (env: COMEBYE_BIN, FAKE_SOCK; SCHEME=dark|light)
//
// Each check runs at 1280 and at 390.
import { launch, freePort } from "./lib.mjs";
import { spawn } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export async function run(process) {
const [out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, sock = process.env.FAKE_SOCK;
if (!bin || !sock) { console.error("provfold.mjs: set COMEBYE_BIN and FAKE_SOCK"); process.exit(2); }
const dark = process.env.SCHEME !== "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "provfold-ui-"));
const results = [], log = [], procs = {};

// A stand-in for comebye-worker that answers the preflight (nothing here asks it for more).
const wdir = path.join(work, "worker");
fs.mkdirSync(wdir);
fs.writeFileSync(path.join(wdir, "comebye-worker"), `#!/bin/sh
case "$4" in
  preflight) echo '{"v":1,"provider":"kubevirt","region":"","creds":{}}' ;;
  status) echo '{"v":1,"provider":"kubevirt","workers":[]}' ;;
  *) echo '{"v":1,"error":{"class":"unsupported","msg":"not in this test"}}'; exit 1 ;;
esac
`, { mode: 0o755 });
fs.writeFileSync(path.join(work, "worker.conf"), "# stand-in config\n");

async function serve(name, port, args) {
  const logf = path.join(out, `provfold-${name}.log`);
  const p = spawn(bin, ["serve", "-addr", `127.0.0.1:${port}`, "-insecure-no-auth", "-test-mode", "-push=false", "-state-dir", path.join(work, "state-" + name), "-host-name", name, ...args], {
    env: { ...process.env, COMEBYE_TEST_INSECURE_PEERS: "1" }, stdio: ["ignore", fs.openSync(logf, "w"), fs.openSync(logf, "a")] });
  procs[name] = p;
  for (let i = 0; i < 300; i++) {
    try { if ((await fetch(`http://127.0.0.1:${port}/api/agents`)).ok) return; } catch {}
    await new Promise((r) => setTimeout(r, 100));
  }
  throw new Error(name + " did not start");
}
async function check(name, fn) {
  try { await fn(); results.push([name, true, ""]); }
  catch (e) { results.push([name, false, String(e.message).split("\n")[0]]); }
}

const hubPort = await freePort(), provPort = await freePort(), quietPort = await freePort();
const base = `http://127.0.0.1:${hubPort}`;
const hosts = async () => (await (await fetch(base + "/api/agents")).json()).hosts || [];
const waitHosts = async (cond, what) => {
  for (let i = 0; i < 150; i++) { if (cond(await hosts())) return; await new Promise((r) => setTimeout(r, 100)); }
  throw new Error("timed out: " + what + " " + JSON.stringify(await hosts()));
};
let browser;
try {
  await serve("prov", provPort, ["-hub-only", "-ledger=false", "-hub", base, "-provision-config", path.join(work, "worker.conf"), "-provision-worker", path.join(wdir, "comebye-worker")]);
  await serve("quiet", quietPort, ["-hub-only", "-ledger=false", "-hub", base]);
  await serve("hub", hubPort, ["-sock", sock, "-hub-mode", "-peers", `prov=http://127.0.0.1:${provPort},quiet=http://127.0.0.1:${quietPort}`]);
  await waitHosts((hs) => ["prov", "quiet"].every((n) => hs.some((h) => h.name === n && h.status === "ok")), "peers up");

  await check("the raw list keeps every instance; the provisioner is part of the hub, the quiet peer is not", async () => {
    const hs = await hosts(), hub = hs.find((h) => h.local), prov = hs.find((h) => h.name === "prov"), quiet = hs.find((h) => h.name === "quiet");
    if (hs.length !== 3) throw new Error("hosts: " + hs.map((h) => h.name));
    if (prov.role !== "provisioner" || prov.part_of !== hub.name || !prov.no_agents) throw new Error("prov: " + JSON.stringify(prov));
    if (quiet.part_of || quiet.role || !quiet.no_agents) throw new Error("quiet: " + JSON.stringify(quiet));
    if (hub.part_issues) throw new Error("issues while healthy: " + hub.part_issues);
  });

  for (const width of [1280, 390]) {
    const tag = width >= 1100 ? "desktop" : "phone";
    const { browser: b, page } = await launch({ width, height: width >= 1100 ? 900 : 844, dark });
    browser = b;
    page.on("console", (m) => log.push(`console.${m.type()}: ${m.text()}`));
    page.on("pageerror", (e) => log.push(`pageerror: ${e.message}`));
    const shot = (n) => page.screenshot({ path: `${out}/provfold-${tag}-${n}.png` }).catch(() => {});
    const noHScroll = async () => {
      const w = await page.evaluate(() => [document.documentElement.scrollWidth, innerWidth]);
      if (w[0] > w[1]) throw new Error("horizontal overflow " + w.join("/"));
    };

    await check(`${tag}: Hosts lists the hub with its provisioner, not the provisioner as a host`, async () => {
      await page.goto(base + "/#/peers", { waitUntil: "load" });
      await page.waitForSelector('#pr-items .pr-card[data-name="quiet"]', { timeout: 5000 });
      const names = await page.locator("#pr-items .pr-card").evaluateAll((els) => els.map((e) => e.dataset.name));
      if (names.includes("prov")) throw new Error("the provisioner has a row: " + names);
      if (names.length !== 2) throw new Error("rows: " + names);
      const hubCard = page.locator("#pr-items .pr-card").first();
      const t = await hubCard.innerText();
      if (!/With its provisioner · connected/i.test(t)) throw new Error("hub card: " + t);
      if (!(await page.locator("#pr-count").innerText()).startsWith("2 hosts")) throw new Error("count: " + await page.locator("#pr-count").innerText());
      await noHScroll();
      await shot("hosts");
    });

    await check(`${tag}: the hub's page shows the provisioner, what it does, its version and when it was last seen`, async () => {
      await page.locator("#pr-items .pr-card").first().click();
      await page.waitForSelector('#pr-view .pr-partsec[data-part="prov"]', { timeout: 5000 });
      const t = await page.locator('#pr-view .pr-partsec[data-part="prov"]').innerText();
      for (const want of [/provisioner/i, /creates and stops worker VMs/, /Connected/, /Version/, /Last seen/]) if (!want.test(t)) throw new Error(`section lacks ${want}: ${t}`);
      await noHScroll();
      await shot("hub-page");
    });

    await check(`${tag}: the host filter and the launch picker do not offer the provisioner`, async () => {
      await page.goto(base + "/#/", { waitUntil: "load" });
      await page.waitForSelector("#hp-btn", { timeout: 5000 });
      await page.locator("#hp-btn").click();
      await page.waitForSelector("#hp-list .hp-row[data-host='quiet']");
      if (await page.locator("#hp-list .hp-row[data-host='prov']").count()) throw new Error("the picker lists prov");
      await page.keyboard.press("Escape");
    });

    await check(`${tag}: no console errors`, async () => {
      const bad = log.filter((l) => /^(pageerror|console\.error)/.test(l));
      if (bad.length) throw new Error(bad.slice(0, 3).join(" | "));
    });
    await b.close();
    browser = null;
  }

  // The provisioner stops: still part of the hub, and the hub's entry says it is down.
  procs.prov.kill();
  await waitHosts((hs) => (hs.find((h) => h.local).part_issues || []).some((s) => /prov is down/.test(s)), "prov down on the hub entry");
  for (const width of [1280, 390]) {
    const tag = width >= 1100 ? "desktop" : "phone";
    const { browser: b, page } = await launch({ width, height: width >= 1100 ? 900 : 844, dark });
    browser = b;
    const shot = (n) => page.screenshot({ path: `${out}/provfold-${tag}-${n}.png` }).catch(() => {});
    await check(`${tag}: a provisioner that is down is said on the hub's entry and page`, async () => {
      await page.goto(base + "/#/peers", { waitUntil: "load" });
      await page.waitForSelector("#pr-items [data-part-issue]", { timeout: 5000 });
      const t = await page.locator("#pr-items [data-part-issue]").innerText();
      if (!/The provisioner prov is down/.test(t)) throw new Error("hub card: " + t);
      if (await page.locator('#pr-items .pr-card[data-name="prov"]').count()) throw new Error("the down provisioner has a row of its own");
      await shot("down");
      await page.locator("#pr-items .pr-card").first().click();
      await page.waitForSelector('#pr-view .pr-partsec[data-part="prov"]', { timeout: 5000 });
      const v = await page.locator("#pr-view").innerText();
      if (!/Needs attention/.test(v) || !/Down/.test(await page.locator('#pr-view .pr-partsec[data-part="prov"]').innerText())) throw new Error("hub page: " + v.slice(0, 400));
      await shot("down-page");
    });
    await b.close();
    browser = null;
  }
} finally {
  if (browser) await browser.close().catch(() => {});
  for (const p of Object.values(procs)) p.kill();
  fs.writeFileSync(path.join(out, "provfold-console.log"), log.join("\n"));
}
let failed = 0;
for (const [name, ok, why] of results) { console.log(`${ok ? "PASS" : "FAIL"} ${name}${ok ? "" : ": " + why}`); if (!ok) failed++; }
console.log(`provfold: ${results.length - failed}/${results.length} passed`);
process.exit(failed ? 1 : 0);
}
