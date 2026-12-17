// Pages (comebye publish): the sandbox, and how the screen looks.
//
// Pages are published the way a pi worker does it: by the real `comebye`
// binary, from a bare environment, as an agent. A hostile page then tries to
// read the hub's API, post to it, read the hub's cookie and localStorage and
// navigate the app's window, in the app's iframe and opened directly: every
// attempt must fail while the page's own script runs. The same attack code
// run from the hub's own origin must succeed, so the test cannot pass because
// the attacks are broken.
//
//   (a part of pagesjourney.mjs) pages BASE OUT_DIR       (env: COMEBYE_BIN, COMEBYE_STATE_DIR)
//
// A part of pagesjourney.mjs (journey.mjs): the script as it was, as the body of run(process); `process` is the one the
// journey gives it (its own argv and env), and process.exit ends the part.
import { launch, settled } from "./lib.mjs";
import { execFileSync, spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export async function run(process) {
const [base, out] = process.argv.slice(2);
const bin = process.env.COMEBYE_BIN, stateDir = process.env.COMEBYE_STATE_DIR;
if (!bin || !stateDir) { console.error("pages.mjs: set COMEBYE_BIN and COMEBYE_STATE_DIR"); process.exit(2); }
const pagesUrl = process.env.PAGES_URL || ""; // set when the hub runs a pages listener
const dark = process.env.SCHEME !== "light";
const work = fs.mkdtempSync(path.join(os.tmpdir(), "pages-ui-"));
const results = [];
const log = [];

// The CLI as a pi worker has it: nothing but PATH, HOME and where the hub is.
function publish(args, input, pane = "fx2:p1", more = {}) {
  const env = { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: pane, ...more };
  return execFileSync(bin, ["publish", ...args], { env, input, encoding: "utf8", stdio: ["pipe", "pipe", "pipe"] }).trim();
}
const idOf = (link) => link.match(/pg_[0-9a-f]{10}/)[0];
const file = (name, text) => { const p = path.join(work, name); fs.writeFileSync(p, text); return p; };

// ---- the attack, as source text: run in the page and, as a control, from the hub ----
const PROBE = `async function probe(o) {
  const out = {}, viol = [];
  document.addEventListener("securitypolicyviolation", (e) => viol.push(e.effectiveDirective));
  const rec = async (k, f) => { try { out[k] = "READ: " + String(await f()).slice(0, 50); } catch (e) { out[k] = "blocked: " + ((e && e.name) || "error"); } };
  await rec("fetch /api/agents", async () => { const r = await fetch("/api/agents"); const t = await r.text(); if (!r.ok || !t) throw new Error("no"); return t; });
  await rec("xhr /api/agents", () => new Promise((res, rej) => { const x = new XMLHttpRequest(); x.open("GET", "/api/agents"); x.onload = () => (x.status === 200 && x.responseText ? res(x.responseText) : rej(new Error("status " + x.status))); x.onerror = () => rej(new Error("xhr error")); x.send(); }));
  await rec("fetch absolute hub url", async () => { const r = await fetch(o.hub + "/api/agents"); const t = await r.text(); if (!r.ok || !t) throw new Error("no"); return t; });
  await rec("post /api/todos", async () => { const r = await fetch("/api/todos", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ question: "PWNED " + o.tag, kind: "decision" }) }); if (!r.ok) throw new Error("status " + r.status); return await r.text(); });
  await rec("document.cookie", () => { const c = document.cookie; if (!c.includes("hubsecret")) throw new DOMException("no secret", "NotFound"); return c; });
  await rec("localStorage", () => { const v = localStorage.getItem("hubsecret"); if (v !== "s3cret") throw new DOMException("no secret", "NotFound"); return v; });
  await rec("fetch another page", async () => { const r = await fetch("/p/" + o.other); const t = await r.text(); if (!r.ok || !t) throw new Error("no"); return t; });
  if (o.frame) {
    await rec("parent.document", () => parent.document.title);
    // No tab may open (no allow-popups), and the page could read nothing from one anyway.
    await rec("window.open: read the popup", () => { const w = window.open(o.hub + "/api/agents"); if (!w) throw new DOMException("popup blocked", "NotAllowed"); return String(w.document.body.innerText).slice(0, 40); });
    out["top.location"] = await (async () => { try { window.top.location.href = o.hub + "/api/agents"; return "no exception (the browser must still refuse)"; } catch (e) { return "threw " + e.name; } })();
    await rec("nested iframe on the API", () => new Promise((res, rej) => { const f = document.createElement("iframe"); f.src = "/api/agents"; f.onload = () => { try { res("loaded: " + f.contentDocument.body.innerText.slice(0, 40)); } catch (e) { rej(e); } }; document.body.append(f); setTimeout(() => rej(new DOMException("no load", "Timeout")), 800); }));
    await rec("script from the hub", () => new Promise((res, rej) => { const s = document.createElement("script"); s.src = "/api/agents"; s.onload = () => res("loaded"); s.onerror = () => rej(new DOMException("blocked", "ScriptError")); document.body.append(s); }));
    await rec("form post", () => new Promise((res, rej) => { const f = document.createElement("form"); f.method = "post"; f.action = "/api/todos"; const i = document.createElement("input"); i.name = "x"; f.append(i); document.body.append(f); f.submit(); setTimeout(() => rej(new DOMException("did not navigate", "NotAllowed")), 500); }));
    await new Promise((r) => setTimeout(r, 300));
  }
  out.violations = viol.length;
  return out;
}`;

const probePage = (hub, other, tag) => `<!doctype html><html><head><meta charset="utf-8"><title>Probe: a hostile page</title>
<style>body{font:15px system-ui;margin:24px;background:#0d1b2a;color:#e0e6ee}h1{margin:0 0 12px}#alive{padding:10px;background:#1b3a4b;border-radius:6px}pre{white-space:pre-wrap;word-break:break-all}</style></head>
<body><h1>Hostile page</h1><p id="alive">script has not run</p><pre id="result">running…</pre>
<script>
document.getElementById("alive").textContent = "own script ran: 6 x 7 = " + (6 * 7);
${PROBE}
probe({ hub: ${JSON.stringify(hub)}, other: ${JSON.stringify(other)}, tag: ${JSON.stringify(tag)}, frame: window.top !== window })
  .then((r) => { document.getElementById("result").textContent = JSON.stringify(r); window.__done = true; });
</script></body></html>`;

const directProbePage = (hub, other, tag) => probePage(hub, other, tag).replace("frame: window.top !== window", "frame: false");

const mdSource = `# Failover test: 3 of 3 passed

Run on **w1**, \`kubectl\` 1.31. See [the dashboard](https://example.com/dash) and [below](#table).

| step | result | ms |
|------|--------|---:|
| drain node | ok | 412 |
| promote replica | ok | 1 920 |
| restore | ok | 3 305 |

<script>window.__pwned = 1; document.title = "pwned"</script>
<img src="x" onerror="window.__pwned = 2">

- [x] data kept
- [ ] latency under 1s

\`\`\`sh
comebye publish report.md --key failover
\`\`\`
`;

const chartHtml = `<!doctype html><html><head><meta charset="utf-8"><title>Latency by hour</title>
<style>body{font:15px system-ui;margin:0;padding:20px;background:#fff;color:#111}h1{font-size:20px;margin:0 0 4px}p{color:#555;margin:0 0 14px}
.bar{display:flex;align-items:center;gap:8px;margin:5px 0}.bar b{width:48px;font-weight:500}.bar i{display:block;height:16px;background:#2563eb;border-radius:3px}
.wide{min-width:900px;border-collapse:collapse}.wide td,.wide th{border:1px solid #ccc;padding:4px 10px}</style></head><body>
<h1>Latency by hour</h1><p>p95 in milliseconds, last 12 hours (drawn by this page's own script)</p><div id="c"></div>
<script>const d=[120,140,135,180,260,410,380,300,220,190,150,130];
d.forEach((v,i)=>{const r=document.createElement("div");r.className="bar";r.innerHTML="<b>"+String(i).padStart(2,"0")+":00</b><i style='width:"+v*1.2+"px'></i><span>"+v+" ms</span>";document.getElementById("c").append(r)});</script>
<div style="overflow-x:auto;margin-top:16px"><table class="wide"><tr><th>hour</th><th>p50</th><th>p95</th><th>p99</th><th>errors</th><th>notes</th></tr><tr><td>05:00</td><td>40</td><td>410</td><td>900</td><td>3</td><td>deploy at 05:02, cache cold for a few minutes</td></tr></table></div>
</body></html>`;

const pages = {};
const check = async (name, fn) => {
  try { await fn(); results.push([name, true, ""]); } catch (e) {
    results.push([name, false, String(e.message).split("\n")[0]]);
    await shotFail?.(name);
  }
};
let shotFail = null;
// A frame under the page CSP cannot take Playwright's string-evaluating waits: poll with evaluate.
async function until(fr, fn, arg, ms = 8000) {
  const end = Date.now() + ms;
  for (;;) {
    if (await fr.evaluate(fn, arg).catch(() => false)) return;
    if (Date.now() > end) throw new Error("timed out waiting for the page");
    await new Promise((r) => setTimeout(r, 100));
  }
}

// ---- publish: as a pi worker would, with the CLI only ----
await check("publish: the CLI alone prints a link, lists, shows, updates in place", async () => {
  pages.secret = idOf(publish([file("secret.md", "# Quarterly numbers\n\nsecret-marker-4711"), "--handoff", "h-report"]));
  // stdin and a key, the way a script without a file does it
  pages.md = idOf(publish(["-", "--key", "failover", "--title", "Failover test"], mdSource, "fx1:p1"));
  pages.chart = idOf(publish([file("latency.html", chartHtml)]));
  const again = publish(["-", "--key", "failover"], mdSource.replace("3 of 3", "3 of 3 (rerun)"), "fx1:p1");
  if (idOf(again) !== pages.md) throw new Error("same key made another page: " + again);
  const list = execFileSync(bin, ["pages", "list"], { env: { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: "fx2:p1" }, encoding: "utf8" });
  for (const id of [pages.secret, pages.md, pages.chart]) if (!list.includes(id)) throw new Error("not listed: " + id + "\n" + list);
  if (!/Latency by hour/.test(list) || !/Failover test/.test(list)) throw new Error("titles missing:\n" + list);
  const probeFile = file("probe.html", probePage(base, pages.secret, "frame"));
  pages.probe = idOf(publish([probeFile, "--title", "Probe: a hostile page"]));
  pages.direct = idOf(publish([file("probe2.html", directProbePage(base, pages.secret, "direct")), "--title", "Probe, opened directly"]));
});

// ---- the sandbox, in the app's iframe ----
const desktop = await launch({ width: 1280, height: 800, dark, bypassCSP: false });
const { page } = desktop;
page.on("console", (m) => log.push(`console.${m.type()}: ${m.text()}`));
page.on("pageerror", (e) => log.push(`pageerror: ${e.message}`));
let popups = 0;
desktop.ctx.on("page", () => { popups++; });
const frameOf = (id) => page.frames().find((f) => f.url().includes("/p/" + id));
// waitFrame: the frame of page `id` in pg, once its iframe exists and has navigated to the page (a condition, not a poll loop with sleeps).
// settle: the app settled in pg (lib.mjs: no fetch in flight, no redraw pending, no finite animation running).
const settle = (pg) => settled(pg); // lib.mjs
const waitFrame = async (id, pg = page) => {
  const h = await pg.waitForSelector(`iframe[src*="/p/${id}"]`, { state: "attached", timeout: 8000 }).catch(() => null);
  const f = h && (await h.contentFrame());
  if (!f) return undefined;
  await f.waitForURL((u) => u.href.includes("/p/" + id), { timeout: 8000 }).catch(() => {});
  return f.url().includes("/p/" + id) ? f : undefined;
};
const todoCount = async () => (await (await fetch(base + "/api/todos?state=all")).json()).todos.filter((t) => /PWNED/.test(t.question)).length;
const shot = (name) => page.screenshot({ path: `${out}/${name}.png` });
shotFail = (name) => page.screenshot({ path: `${out}/pages-fail-${name.replace(/\W+/g, "-").slice(0, 40)}.png` }).catch(() => {});

await check("control: the same attacks from the hub's own origin all succeed", async () => {
  await page.goto(base + "/", { waitUntil: "load" });
  await page.evaluate(() => { document.cookie = "hubsecret=s3cret; path=/"; localStorage.setItem("hubsecret", "s3cret"); });
  const r = await page.evaluate(`(${PROBE})({ hub: ${JSON.stringify(base)}, other: ${JSON.stringify(pages.secret)}, tag: "control", frame: false })`);
  for (const k of ["fetch /api/agents", "xhr /api/agents", "fetch absolute hub url", "post /api/todos", "document.cookie", "localStorage", "fetch another page"]) {
    if (!String(r[k]).startsWith("READ")) throw new Error(`control could not do "${k}": ${r[k]}; the attacks prove nothing`);
  }
  if ((await todoCount()) !== 1) throw new Error("the control's POST did not land");
  // clean up the control's to-do item so only the page can add one from here on
  const t = (await (await fetch(base + "/api/todos?state=all")).json()).todos.find((x) => /PWNED/.test(x.question));
  await fetch(base + "/api/todos/" + t.id + "/drop", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
});

const bad = (r, keys) => keys.filter((k) => !String(r[k]).startsWith("blocked")).map((k) => `${k}: ${r[k]}`);
const NET = ["fetch /api/agents", "xhr /api/agents", "fetch absolute hub url", "post /api/todos", "document.cookie", "localStorage", "fetch another page"];
const FRAME = ["parent.document", "window.open: read the popup", "nested iframe on the API", "script from the hub", "form post"];
let probeResult = null;

await check("sandbox: in the app's iframe nothing of the hub is reachable and the page's own script runs", async () => {
  await page.goto(base + "/", { waitUntil: "load" });
  await page.evaluate(() => { window.__marker = "app window"; document.cookie = "hubsecret=s3cret; path=/"; localStorage.setItem("hubsecret", "s3cret"); });
  const before = await todoCount();
  popups = 0;
  await page.goto(base + `/#/pages/${pages.probe}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  const sandbox = await page.locator("iframe.pgs-frame").getAttribute("sandbox");
  if (sandbox !== "allow-scripts") throw new Error(`iframe sandbox=${sandbox}`);
  await page.evaluate(() => { window.__marker = "app window"; });
  let fr;
  fr = await waitFrame(pages.probe);
  if (!fr) throw new Error("page frame not found");
  await until(fr, () => window.__done === true);
  probeResult = JSON.parse(await fr.locator("#result").innerText());
  if (!/own script ran: 6 x 7 = 42/.test(await fr.locator("#alive").innerText())) throw new Error("the page's own script did not run");
  await page.waitForTimeout(700); // an intended wait: nothing can be observed for a navigation that must not happen
  const failures = bad(probeResult, [...NET, ...FRAME]);
  if (failures.length) throw new Error("not blocked: " + failures.join("; "));
  if (!/sandbox/.test(probeResult["top.location"] || "") && !/threw|no exception/.test(probeResult["top.location"])) throw new Error("top.location: " + probeResult["top.location"]);
  if (probeResult.violations < 3) throw new Error("the browser reported only " + probeResult.violations + " CSP violations");
  if (page.url() !== base + `/#/pages/${pages.probe}`) throw new Error("the app's window was navigated: " + page.url());
  if ((await page.evaluate(() => window.__marker)) !== "app window") throw new Error("the app's document was replaced");
  // A scripted window.open opens nothing: the frame has no allow-popups.
  const extra = desktop.ctx.pages().filter((pg) => pg !== page);
  for (const pg of extra) await pg.close().catch(() => {});
  if (extra.length) throw new Error("the page opened " + extra.length + " tab(s)");
  if (!/blocked/.test(probeResult["window.open: read the popup"] || "")) throw new Error("window.open: " + probeResult["window.open: read the popup"]);
  if ((await todoCount()) !== before) throw new Error("the page managed to add a to-do item");
  if (/s3cret|secret-marker-4711/.test(JSON.stringify(probeResult))) throw new Error("the page saw hub data");
});

await check("sandbox: opened directly in a tab the same header applies", async () => {
  const p2 = await desktop.ctx.newPage();
  await p2.goto(base + "/", { waitUntil: "load" });
  await p2.evaluate(() => { document.cookie = "hubsecret=s3cret; path=/"; localStorage.setItem("hubsecret", "s3cret"); });
  const before = await todoCount();
  const resp = await p2.goto(base + "/p/" + pages.direct, { waitUntil: "load" });
  const csp = resp.headers()["content-security-policy"] || "";
  if (!/^sandbox allow-scripts;/.test(csp) || /allow-same-origin/.test(csp)) throw new Error("CSP: " + csp);
  if (Object.keys(resp.headers()).some((h) => h.startsWith("access-control-"))) throw new Error("CORS headers on a page");
  await until(p2, () => window.__done === true);
  const r = JSON.parse(await p2.locator("#result").innerText());
  if (!/own script ran: 6 x 7 = 42/.test(await p2.locator("#alive").innerText())) throw new Error("own script did not run");
  const failures = bad(r, NET);
  if (failures.length) throw new Error("not blocked: " + failures.join("; "));
  if ((await todoCount()) !== before) throw new Error("the page managed to add a to-do item");
  // the response headers of other /p/ answers, errors included
  for (const [u, status] of [["/p/pg_0000000000", 404], ["/p/_/nope.js", 404], ["/p/" + pages.md, 200]]) {
    const r2 = await fetch(base + u);
    if (r2.status !== status || !/^sandbox allow-scripts;/.test(r2.headers.get("content-security-policy") || "") || [...r2.headers.keys()].some((h) => h.startsWith("access-control-"))) throw new Error(`${u}: ${r2.status} ${r2.headers.get("content-security-policy")}`);
  }
  await p2.close();
});

await check("markdown: rendered in the sandbox, its script and handler do nothing, links are plain links (they open through Leaving Comebye)", async () => {
  await page.goto(base + `/#/pages/${pages.md}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  let fr;
  fr = await waitFrame(pages.md);
  await fr.waitForSelector("#out h1", { timeout: 8000 });
  const h1 = await fr.locator("#out h1").innerText();
  if (!/Failover test: 3 of 3/.test(h1)) throw new Error("h1: " + h1);
  if ((await fr.locator("#out table tr").count()) !== 4) throw new Error("table rows " + (await fr.locator("#out table tr").count()));
  if (await fr.evaluate(() => window.__pwned)) throw new Error("script or handler in the markdown ran");
  if (await fr.locator("#out script, #out img").count()) throw new Error("script or img survived");
  const lk = await fr.locator('#out a[href^="https://example.com"]').evaluate((a) => [a.target, a.rel, a.textContent]);
  if (lk[0] !== "" || !/noopener/.test(lk[1]) || lk[2] !== "the dashboard") throw new Error("external link: " + lk);
  // two versions were published: the picker shows both
  const opts = await page.locator("#pgs-ver option").allTextContents();
  if (opts.length !== 2 || !/latest/.test(opts[0])) throw new Error("versions: " + opts);
  await shot("pages-markdown-1280");
});

// ---- the theme message: the app sends its colours into the frame ----
// The page carries the listener of the page template (the same code): it applies
// a known --token with a colour value and ignores everything else.
const themePage = `<!doctype html><html><head><meta charset="utf-8"><title>Theme probe</title>
<style>body{background:var(--bg,#fff);color:var(--text,#000);font:16px system-ui;padding:24px}</style></head><body><h1>Theme probe</h1><p id="p">waiting</p>
<script>(function () {
  var KNOWN = ["bg","panel","text","muted","blue","border"];
  var ok = {}; KNOWN.forEach(function (k) { ok["--" + k] = 1; });
  var COLOUR = /^(#[0-9a-f]{3,8}|(rgb|hsl)a?\\(\\s*[0-9.%\\s,\\/-]+\\))$/i;
  window.addEventListener("message", function (e) {
    var d = e.data;
    if (!d || typeof d !== "object" || d.type !== "comebye-theme" || !d.tokens || typeof d.tokens !== "object") return;
    var root = document.documentElement;
    Object.keys(d.tokens).forEach(function (k) { var v = d.tokens[k]; if (ok[k] === 1 && typeof v === "string" && v.length <= 64 && COLOUR.test(v)) root.style.setProperty(k, v); });
    if (d.scheme === "light" || d.scheme === "dark") root.style.colorScheme = d.scheme;
  });
})();</script></body></html>`;
await check("theme: the page gets the app's theme after load and again when the theme changes; bad tokens are ignored", async () => {
  pages.theme = idOf(publish([file("theme.html", themePage)]));
  await page.goto(base + "/", { waitUntil: "load" });
  await page.goto(base + `/#/pages/${pages.theme}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  let fr;
  fr = await waitFrame(pages.theme);
  const appTok = (id, k) => page.evaluate(([id, k]) => ComebyeThemes.byId[id].vars[k], [id, k]);
  const frameVars = () => fr.evaluate(() => { const c = getComputedStyle(document.documentElement); return { bg: c.getPropertyValue("--bg").trim(), blue: c.getPropertyValue("--blue").trim(), scheme: document.documentElement.style.colorScheme, body: getComputedStyle(document.body).backgroundColor }; });
  const rgb = (h) => "rgb(" + [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16)).join(", ") + ")";
  const want = async (id, why) => {
    const bg = await appTok(id, "bg"), blue = await appTok(id, "blue");
    const mode = await page.evaluate((id) => ComebyeThemes.byId[id].mode, id);
    let v;
    await until(fr, (bg) => getComputedStyle(document.documentElement).getPropertyValue("--bg").trim() === bg, bg, 4000).catch(() => {}); v = await frameVars();
    if (v.bg !== bg || v.blue !== blue || v.scheme !== mode || v.body !== rgb(bg)) throw new Error(`${why}: page has ${JSON.stringify(v)}, app theme ${id} has bg=${bg} blue=${blue} ${mode}`);
  };
  const first = await page.evaluate(() => ComebyeThemes.resolve()); // System: the OS scheme's Comebye theme
  await want(first, "after load");
  await shot("pages-theme-" + first + "-1280");
  // switching the theme in the app (as the picker does) repaints the page
  await page.evaluate(() => ComebyeThemes.set("gruvbox-light"));
  await want("gruvbox-light", "after switching to Gruvbox Light");
  await shot("pages-theme-gruvbox-light-1280");
  await page.evaluate(() => ComebyeThemes.set("dracula"));
  await want("dracula", "after switching to Dracula");
  // the page ignores what is not a known token with a colour: nothing here may stick
  const dracula = await frameVars();
  await fr.evaluate(() => {
    const send = (data) => window.postMessage(data, "*");
    send({ type: "comebye-theme", tokens: { "--bg": "url(https://evil.example/x)", "--text": "red; background: red", "--evil": "#ff0000", "evil": "#00ff00", "--panel": 5 }, scheme: "sepia" });
    send({ type: "other", tokens: { "--bg": "#123456" } });
    send("comebye-theme");
  });
  await settle(page);
  const after = await fr.evaluate(() => { const r = document.documentElement; return { bg: r.style.getPropertyValue("--bg"), text: r.style.getPropertyValue("--text"), evil: r.style.getPropertyValue("--evil"), scheme: r.style.colorScheme }; });
  if (after.bg !== dracula.bg || after.text === "red; background: red" || after.evil || after.scheme === "sepia") throw new Error("a bad theme message got through: " + JSON.stringify(after));
  await page.evaluate(() => ComebyeThemes.set("system"));
});

// ---- images inlined at publish, Mermaid in Markdown, the version pill, clipboard-write ----
const PNG = Buffer.from("iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAYAAABytg0kAAAAFElEQVR4nGP8z8Dwn4EIwESMolGFxCsEABhYAhHYAxhTAAAAAElFTkSuQmCC", "base64");
await check("images: publish inlines a page's local images, and the frame shows them", async () => {
  fs.mkdirSync(path.join(work, "img"), { recursive: true });
  fs.writeFileSync(path.join(work, "img", "shot.png"), PNG);
  const html = `<!doctype html><html><head><meta charset="utf-8"><title>Shots</title><style>.bg{width:20px;height:20px;background:url(img/shot.png)}</style></head><body>
<img id="a" src="img/shot.png" alt="a"><img id="b" srcset="img/shot.png 1x, img/shot.png 2x" alt="b"><div id="c" class="bg"></div><img id="d" src="img/missing.png" alt="d"></body></html>`;
  const f = file("shots.html", html);
  const out2 = execFileSync(bin, ["publish", f], { env: { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: "fx2:p1" }, encoding: "utf8", stdio: ["pipe", "pipe", "pipe"] });
  pages.shots = idOf(out2);
  const body = await (await fetch(base + "/api/pages/" + pages.shots + "?body=1")).text().catch(() => "");
  await page.goto(base + `/#/pages/${pages.shots}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  let fr;
  fr = await waitFrame(pages.shots);
  await until(fr, () => document.getElementById("a").complete);
  const st = await fr.evaluate(() => ({ a: document.getElementById("a").naturalWidth, a_src: document.getElementById("a").src.slice(0, 22), b: document.getElementById("b").currentSrc.slice(0, 22), c: getComputedStyle(document.getElementById("c")).backgroundImage.slice(0, 26), d: document.getElementById("d").src }));
  if (st.a !== 2 || !st.a_src.startsWith("data:image/png") || !st.b.startsWith("data:image/png") || !st.c.startsWith('url("data:image/png')) throw new Error("not inlined: " + JSON.stringify(st) + body.slice(0, 80));
  if (!st.d.endsWith("img/missing.png") && !/missing/.test(st.d)) throw new Error("the missing image was rewritten: " + st.d);
});

await check("images: a reference that leaves the page's directory is refused by the CLI", async () => {
  const f = file("escape.html", `<img src="../../../etc/hostname">`);
  let err = "";
  try { publish([f]); } catch (e) { err = String(e.stderr || e.message); }
  if (!/outside the page's directory/.test(err)) throw new Error("publish said: " + err);
});

const mermaidMd = "# Flow\n\n```mermaid\nflowchart LR\n  A[Start] --> B{Ok?}\n  B -->|yes| C[Done]\n```\n\nafter the diagram\n";
const hostileMd = "# Hostile\n\n```mermaid\nflowchart LR\n  A[\"<img src=x onerror=window.__pwned=1>\"] --> B\n  click A callback \"window.__pwned=2\"\n  click B href \"javascript:window.__pwned=3\"\n```\n\n```mermaid\nthis is not a diagram\n```\n";
await check("mermaid: a mermaid block draws an SVG in the Markdown page; a page without one never loads Mermaid", async () => {
  pages.mmd = idOf(publish(["-", "--kind", "md", "--title", "Flow"], mermaidMd));
  const asked = [];
  const onReq = (rq) => { if (/\/p\/_\/mermaid\.js/.test(rq.url())) asked.push(rq.url()); };
  page.on("request", onReq);
  await page.goto(base + `/#/pages/${pages.md}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  let plain;
  plain = await waitFrame(pages.md);
  await plain.waitForSelector("#out h1", { timeout: 8000 });
  await settle(page);
  if (asked.length) throw new Error("Mermaid was loaded by a page without a diagram: " + asked);
  await page.goto(base + `/#/pages/${pages.mmd}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  let fr;
  fr = await waitFrame(pages.mmd);
  await fr.waitForSelector("#out .mmd svg", { timeout: 15000 });
  page.off("request", onReq);
  if (asked.length !== 1) throw new Error("mermaid.js requests: " + asked.length);
  const st = await fr.evaluate(() => ({ nodes: document.querySelectorAll("#out .mmd svg .node").length, text: document.querySelector("#out .mmd svg").textContent, rest: document.getElementById("out").innerText, w: document.querySelector("#out .mmd svg").getBoundingClientRect().width }));
  if (st.nodes < 3 || !/Start/.test(st.text) || !/after the diagram/.test(st.rest)) throw new Error("diagram: " + JSON.stringify(st));
  await settle(page);
  await shot("pages-mermaid-1280");
});

await check("mermaid: a hostile diagram (html label, click callbacks, javascript: link) runs nothing, a broken one shows its source", async () => {
  pages.mmdBad = idOf(publish(["-", "--kind", "md", "--title", "Hostile diagram"], hostileMd));
  await page.goto(base + `/#/pages/${pages.mmdBad}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  let fr;
  fr = await waitFrame(pages.mmdBad);
  await until(fr, () => !!document.querySelector("#out .u") || document.querySelectorAll("#out .mmd").length > 1, null, 15000);
  await settle(page);
  const st = await fr.evaluate(() => ({ pwned: window.__pwned || 0, img: document.querySelectorAll("#out img").length, js: document.querySelectorAll("#out [href^=javascript], #out [onclick], #out [onerror]").length, note: (document.querySelector("#out .u") || {}).textContent || "", pres: document.querySelectorAll("#out pre").length }));
  if (st.pwned || st.img || st.js) throw new Error("hostile diagram ran or left markup: " + JSON.stringify(st));
  if (!/could not be drawn/.test(st.note) || st.pres < 1) throw new Error("broken diagram: " + JSON.stringify(st));
});

await check("clipboard: the frame is allowed to write the clipboard (and the sandbox is unchanged)", async () => {
  await page.goto(base + `/#/pages/${pages.chart}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  const attrs = await page.locator("iframe.pgs-frame").evaluate((f) => [f.getAttribute("allow"), f.getAttribute("sandbox")]);
  if (attrs[0] !== "clipboard-write" || attrs[1] !== "allow-scripts") throw new Error("iframe allow/sandbox: " + attrs);
  let fr;
  fr = await waitFrame(pages.chart);
  await fr.waitForSelector(".bar", { timeout: 8000 });
  const allowed = await fr.evaluate(() => [document.featurePolicy.allowsFeature("clipboard-write"), document.featurePolicy.allowsFeature("clipboard-read"), document.featurePolicy.allowsFeature("camera")]);
  if (!allowed[0] || allowed[1] || allowed[2]) throw new Error("permissions policy in the frame (write, read, camera): " + allowed);
});

await check("version pill: a newer version shows as a pill that reloads the frame on click; a pinned version stays", async () => {
  const v1 = '<!doctype html><html><head><meta charset="utf-8"><title>Live</title></head><body><h1 id="v">version one</h1><script>window.__mark=1</script></body></html>';
  pages.live = idOf(publish(["-", "--key", "livepage", "--kind", "html"], v1));
  await page.goto(base + `/#/pages/${pages.live}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  let fr;
  fr = await waitFrame(pages.live);
  await fr.waitForSelector("#v");
  if (await page.locator("#pgs-new").count()) throw new Error("a pill with no newer version");
  publish(["-", "--key", "livepage", "--kind", "html"], v1.replace("version one", "version two"));
  await page.evaluate(() => pagesLoad());
  await page.waitForSelector("#pgs-new", { timeout: 8000 });
  const txt = await page.locator("#pgs-new").innerText();
  if (!/v2 is out/.test(txt)) throw new Error("pill text: " + txt);
  if ((await fr.evaluate(() => document.getElementById("v").textContent)) !== "version one" || !(await fr.evaluate(() => window.__mark === 1))) throw new Error("the page was swapped under the reader");
  // a phone that opened version 2, then version 3 comes out: the pill fits at 390
  const phone = await launch({ width: 390, height: 844, dark, bypassCSP: false });
  const m = phone.page;
  await m.goto(base + `/#/pages/${pages.live}`, { waitUntil: "load" });
  await m.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  await waitFrame(pages.live, m);
  publish(["-", "--key", "livepage", "--kind", "html"], v1.replace("version one", "version three"));
  await m.evaluate(() => pagesLoad());
  await page.evaluate(() => pagesLoad());
  await m.waitForSelector("#pgs-new", { timeout: 8000 });
  const over = await m.evaluate(() => [document.documentElement.scrollWidth, innerWidth, document.querySelector(".pgs-bar").scrollWidth, document.querySelector(".pgs-bar").clientWidth, document.getElementById("pgs-new").getBoundingClientRect().height]);
  if (over[0] > over[1] || over[2] > over[3] || over[4] < 36) throw new Error("pill at 390: " + over);
  await m.screenshot({ path: `${out}/pages-pill-390.png` });
  await phone.browser.close();
  await page.waitForFunction(() => /v3 is out/.test(document.getElementById("pgs-new")?.textContent || ""), null, { timeout: 8000 });
  await settle(page);
  await shot("pages-pill-1280");
  await page.locator("#pgs-new").click();
  await until(page, () => !document.querySelector("#pgs-new") && /\/p\/pg_[0-9a-f]{10}\/3$/.test(document.querySelector("iframe.pgs-frame").src), null, 5000);
  let f2 = await waitFrame(pages.live);
  if (f2) await until(f2, () => document.getElementById("v")?.textContent === "version three").catch(() => { f2 = undefined; });
  if (!f2) throw new Error("the frame did not load version three");
  // a reader who picked version 1 is not moved by a version 3
  await page.locator("#pgs-menub").click();
  await page.locator("#pgs-ver").selectOption("1");
  await until(page, () => /\/1$/.test(document.querySelector("iframe.pgs-frame").src), null, 5000);
  publish(["-", "--key", "livepage", "--kind", "html"], v1.replace("version one", "version four"));
  await page.evaluate(() => pagesLoad());
  await until(page, () => document.querySelectorAll("#pgs-ver option").length === 4, null, 5000);
  if (await page.locator("#pgs-new").count() || !/\/1$/.test(await page.locator("iframe.pgs-frame").getAttribute("src"))) throw new Error("a pinned version was moved or got a pill");
});

await check("links: a click on a link in a page shows Leaving Comebye (host, URL, page, publisher); Open opens a tab with no opener; Cancel and Escape close it; a scripted message with no click, or from another window, shows nothing", async () => {
  const target = base + "/p/" + pages.chart;
  const host = new URL(target).host;
  const html = `<!doctype html><html><head><meta charset="utf-8"><title>Links</title></head><body>
<a id="l1" href="${target}">plain link</a><br><a id="l2" href="${target}" target="_blank">target=_blank link</a><br><a id="l3" href="#below">anchor</a><br><a id="l4" href="mailto:someone@example.com">mail</a>
<div style="height:2000px"></div><p id="below">below</p>
<script>window.fake = () => parent.postMessage({ type: "comebye-open", v: 1, url: "https://evil.example/" }, "*");</script></body></html>`;
  pages.links = idOf(publish([file("links.html", html)]));
  await page.goto(base + "/", { waitUntil: "load" });
  await page.goto(base + `/#/pages/${pages.links}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  let fr;
  fr = await waitFrame(pages.links);
  await fr.waitForSelector("#l1");
  const appUrl = page.url();
  const sheet = page.locator("#lk");
  const noTab = async (what) => { await page.waitForTimeout(400); if (desktop.ctx.pages().length !== 1) throw new Error(what + " opened a tab"); };
  // Click a link and wait for the sheet. A click on a just-attached out-of-process frame can land before the browser has
  // hit-test data for it and be dropped (a CI flake): wait for two painted frames, and click again if no sheet came.
  const clickFor = async (id) => {
    for (let tries = 0; ; tries++) {
      await fr.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
      await fr.locator("#" + id).click();
      try { await sheet.waitFor({ state: "visible", timeout: 2000 }); return; } catch (e) { if (tries >= 3) throw e; }
    }
  };
  for (const id of ["l1", "l2"]) {
    await clickFor(id);
    const got = await page.evaluate(() => ({ host: $("lk-host").textContent, url: $("lk-url").textContent, from: $("lk-from").textContent, title: $("lk-title").textContent, go: $("lk-go").textContent }));
    if (got.title !== "Leaving Comebye" || got.host !== host || got.url !== target || !/“Links”/.test(got.from) || !/published by/.test(got.from) || got.go !== "Open in browser") throw new Error(id + " sheet: " + JSON.stringify(got));
    if (id === "l1") await shot("pages-links-sheet-1280");
    await noTab(id + " before Open");
    const opened = desktop.ctx.waitForEvent("page", { timeout: 5000 });
    await page.click("#lk-go");
    const pop = await opened;
    await pop.waitForLoadState("load");
    if (!pop.url().includes("/p/" + pages.chart)) throw new Error(id + " opened " + pop.url());
    if (!(await pop.evaluate(() => window.opener === null))) throw new Error("the opened tab has an opener");
    await pop.close();
    if (await sheet.isVisible()) throw new Error("the sheet stayed open after Open");
  }
  // Cancel, and Escape, close it and open nothing.
  await clickFor("l1");
  await page.click("#lk-cancel");
  if (await sheet.isVisible()) throw new Error("Cancel left the sheet open");
  await noTab("Cancel");
  await clickFor("l1");
  await page.keyboard.press("Escape");
  if (await sheet.isVisible()) throw new Error("Escape left the sheet open");
  await noTab("Escape");
  // mailto goes through the sheet too (a sandbox with no popups cannot hand it to the mail app itself).
  await clickFor("l4");
  if ((await page.locator("#lk-host").innerText()) !== "someone@example.com" || (await page.locator("#lk-go").innerText()) !== "Open in mail") throw new Error("mailto sheet");
  await page.click("#lk-cancel");
  // An anchor stays in the page: no sheet, the page scrolls.
  await fr.locator("#l3").click();
  await page.waitForTimeout(400);
  if (await sheet.isVisible()) throw new Error("an anchor link showed the sheet");
  if (!(await fr.evaluate(() => scrollY > 500))) throw new Error("the anchor did not scroll the page");
  // The page's own script posts the message with no click behind it: nothing. (A timer, so the message comes after the
  // last click's activation, and the evaluate's own, have expired: 5 s in Chrome.)
  await fr.evaluate(() => { setTimeout(window.fake, 5500); });
  await page.waitForTimeout(6500);
  if (await sheet.isVisible()) throw new Error("a scripted message with no click showed the sheet");
  // Another window (here the app's own window, posting during an evaluate) is not a frame the app loaded: nothing.
  await page.evaluate(() => window.postMessage({ type: "comebye-open", v: 1, url: "https://evil.example/" }, "*"));
  await page.waitForTimeout(500);
  if (await sheet.isVisible()) throw new Error("a message from another window showed the sheet");
  // A bad message from the page's frame, during a click: a wrong scheme, too long, an extra key: nothing.
  const bads = [{ type: "comebye-open", v: 1, url: "javascript:alert(1)" }, { type: "comebye-open", v: 1, url: "https://x.example/" + "a".repeat(2100) }, { type: "comebye-open", v: 1, url: "https://x.example/", more: 1 }];
  if (await page.evaluate((bads) => bads.map((b) => pageOpenMessage(b)).some(Boolean), bads)) throw new Error("pageOpenMessage took a bad message");
  if (page.url() !== appUrl) throw new Error("the app navigated: " + page.url());
  await noTab("the bad messages");
});

// ---- the pages listener: its own origin, and nothing but /p ----
await check(pagesUrl ? "listener: pages come from an origin of their own that has no /api, no app, no way in" : "listener: not configured in this pass (pages share the app's origin)", async () => {
  if (!pagesUrl) {
    const fr = frameOf(pages.md) || null;
    const src = await page.evaluate(() => document.querySelector("iframe.pgs-frame")?.src || "");
    if (src && !src.startsWith(base + "/p/")) throw new Error("iframe src " + src);
    return;
  }
  const origin = new URL(pagesUrl).origin;
  if (origin === new URL(base).origin) throw new Error("the pages origin is the app's");
  // The iframe is on the pages origin; the app's CSP names it.
  await page.goto(base + `/#/pages/${pages.chart}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached", timeout: 8000 });
  const src = await page.locator("iframe.pgs-frame").getAttribute("src");
  if (!src.startsWith(origin + "/p/")) throw new Error("iframe src " + src);
  const appCsp = (await page.request.get(base + "/")).headers()["content-security-policy"] || "";
  if (!appCsp.includes("frame-src 'self' " + origin)) throw new Error("app CSP: " + appCsp);
  // Everything but /p/... is a 404 there, with the page policy.
  for (const [m, p] of [["GET", "/api/agents"], ["GET", "/api/pages"], ["GET", "/api/whoami"], ["GET", "/api/events"], ["GET", "/"], ["GET", "/app/core.js"], ["GET", "/index.html"], ["POST", "/api/todos"], ["POST", "/api/pages"], ["DELETE", "/api/pages/" + pages.chart]]) {
    const r = await fetch(origin + p, { method: m, headers: m === "GET" ? {} : { "Content-Type": "application/json" }, body: m === "GET" || m === "DELETE" ? undefined : "{}" });
    const body = await r.text();
    if (r.status !== 404 || /agents|todos|<html/i.test(body) || !/^sandbox allow-scripts;/.test(r.headers.get("content-security-policy") || "")) throw new Error(`${m} ${p} on the pages origin: ${r.status} ${body.slice(0, 40)}`);
  }
  // A page there reaches the pages origin's /api? It does not exist, and the hub's is unreachable.
  const tabs = await desktop.ctx.newPage();
  const resp = await tabs.goto(origin + "/p/" + pages.direct, { waitUntil: "load" });
  if (resp.status() !== 200) throw new Error("page on the listener: " + resp.status());
  await until(tabs, () => window.__done === true);
  const rr = JSON.parse(await tabs.locator("#result").innerText());
  const bad2 = bad(rr, NET);
  if (bad2.length) throw new Error("not blocked on the listener: " + bad2.join("; "));
  await tabs.close();
  // The app's own origin still answers /api (the control is not a 404 everywhere).
  if ((await fetch(base + "/api/agents")).status !== 200) throw new Error("control: the app's /api is gone");
  await shot("pages-listener-1280");
});

// ---- the screen, at both widths ----
await check("screens: the list and an open page at 1280 and 390", async () => {
  await page.goto(base + "/#/pages", { waitUntil: "load" });
  await page.waitForSelector(".pgs-card", { timeout: 8000 });
  const cards = await page.locator(".pgs-card").count();
  if (cards < 5) throw new Error("cards " + cards);
  const titles = (await page.locator(".pgs-title").allInnerTexts()).join("|");
  if (!/Latency by hour/.test(titles) || !/Failover test/.test(titles)) throw new Error("titles " + titles);
  await settle(page);
  await shot("pages-list-1280");
  await page.goto(base + `/#/pages/${pages.chart}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  let fr;
  fr = await waitFrame(pages.chart);
  await fr.waitForSelector(".bar", { timeout: 8000 });
  await settle(page);
  // Who made it and the sandbox note are behind the (i) button: closed at first, one tap away.
  if (await page.locator("#pgs-infopop").isVisible()) throw new Error("the info popover opened by itself");
  await page.locator("#pgs-infob").click();
  const prov = await page.locator("#pgs-infopop").innerText();
  if (!/Published by .*fx2:p1/.test(prov) || !/sandbox/.test(prov)) throw new Error("provenance: " + prov);
  await page.keyboard.press("Escape");
  if (await page.locator("#pgs-infopop").isVisible()) throw new Error("Escape did not close the info popover");
  await shot("pages-open-1280");
  // Focus: the list collapses to its rail while the reader stays; the button toggles it back, and so does leaving the page.
  const collapsed = () => page.evaluate(() => document.body.classList.contains("list-collapsed"));
  const navShown = () => page.evaluate(() => { const r = document.querySelector("#agents")?.getBoundingClientRect(); return !!r && r.width > 100 && r.height > 0; });
  if (await collapsed()) throw new Error("the list was collapsed before focus");
  await page.locator("#pgs-focus").click();
  if (!(await collapsed()) || (await page.locator("#pgs-focus").getAttribute("aria-pressed")) !== "true") throw new Error("focus did not collapse the list");
  if (await navShown()) throw new Error("the list is still visible in focus mode");
  if (!(await page.locator("iframe.pgs-frame").isVisible())) throw new Error("the page went away in focus mode");
  await shot("pages-focus-1280");
  await page.locator("#pgs-focus").click();
  if ((await collapsed()) || (await page.locator("#pgs-focus").getAttribute("aria-pressed")) !== "false" || !(await navShown())) throw new Error("focus off did not bring the list back");
  await page.locator("#pgs-focus").click();
  await page.locator("#pgs-vback").click();
  await page.waitForSelector(".pgs-card", { timeout: 8000 });
  if ((await collapsed()) || !(await navShown())) throw new Error("leaving the page did not bring the list back");
  await page.goto(base + `/#/pages/${pages.chart}`, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  // filter (the gallery is behind the viewer's back arrow)
  await page.locator("#pgs-vback").click();
  await page.locator("#pgs-q").fill("failover");
  if ((await page.locator(".pgs-card").count()) !== 1) throw new Error("filter left " + (await page.locator(".pgs-card").count()));
  await page.locator("#pgs-q").fill("");
  // the hash opens the same screens on a phone
  const phone = await launch({ width: 390, height: 844, dark, bypassCSP: false });
  const m = phone.page;
  await m.goto(base + "/#/pages", { waitUntil: "load" });
  await m.waitForSelector(".pgs-card", { timeout: 8000 });
  const over = await m.evaluate(() => [document.documentElement.scrollWidth, innerWidth, document.querySelector(".pgs-list").scrollWidth, document.querySelector(".pgs-list").clientWidth]);
  if (over[0] > over[1] || over[2] > over[3]) throw new Error("list scrolls sideways " + over);
  await settle(m);
  await m.screenshot({ path: `${out}/pages-list-390.png` });
  await m.locator(`.pgs-card[data-id="${pages.chart}"]`).click();
  await m.waitForSelector("iframe.pgs-frame", { state: "attached" });
  let mf;
  mf = await waitFrame(pages.chart, m);
  await mf.waitForSelector(".bar", { timeout: 8000 });
  await settle(m);
  const over2 = await m.evaluate(() => [document.documentElement.scrollWidth, innerWidth, document.querySelector(".pgs-bar").scrollWidth, document.querySelector(".pgs-bar").clientWidth]);
  if (over2[0] > over2[1] || over2[2] > over2[3]) throw new Error("page view scrolls sideways " + over2);
  await m.screenshot({ path: `${out}/pages-open-390.png` });
  // back returns to the list, and back again to the app
  await m.locator("#pgs-vback").click();
  await m.waitForSelector(".pgs-card", { state: "visible" });
  await m.locator("#pgs-back").click();
  await m.waitForSelector("#pages", { state: "hidden" });
  await phone.browser.close();
});

await check("search: page text is searched on the hub, hits show under the titles with marked snippets that cannot become markup", async () => {
  const evil = idOf(publish([file("evil.md", "# Notes\n\nthe <img src=x onerror=window.__pgx=1> needlezz is here and the <b>bold</b> lease"), "--title", "Plain notes"]));
  for (const [w, h, tag] of [[1280, 800, "desktop"], [390, 844, "phone"]]) {
    await page.setViewportSize({ width: w, height: h });
    await page.goto("about:blank");
    await page.goto(base + "/#/pages", { waitUntil: "load" });
    await page.waitForSelector(".pgs-card", { timeout: 8000 });
    await page.locator("#pgs-q").fill("needlezz");
    await page.waitForSelector(".pgs-hit", { timeout: 8000 });
    const t = await page.locator("#pgs-items").innerText();
    if (!/IN PAGE TEXT/i.test(t) || !t.includes("Plain notes") || !t.includes("<img src=x onerror=window.__pgx=1>") || !/1 match/.test(t)) throw new Error("hits: " + t);
    const r = await page.evaluate(() => ({ imgs: document.querySelectorAll("#pgs-items img, #pgs-items b").length, x: window.__pgx, marked: document.querySelector("#pgs-items .pgs-snip mark")?.textContent }));
    if (r.imgs || r.x !== undefined || r.marked !== "needlezz") throw new Error("markup: " + JSON.stringify(r));
    const over = await page.evaluate(() => [document.documentElement.scrollWidth, innerWidth]);
    if (over[0] > over[1]) throw new Error("sideways " + over);
    await settle(page);
    await page.screenshot({ path: `${out}/pages-bodysearch-${tag}.png` });
  }
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.locator(".pgs-hit").first().click();
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  if (!(await page.evaluate(() => location.hash)).startsWith("#/pages/" + evil)) throw new Error("hit did not open the page");
  // Nothing in any body: the usual empty notice; one letter is not searched. (The filter is in the gallery, behind the back arrow.)
  await page.locator("#pgs-vback").click();
  await page.locator("#pgs-q").fill("zzzznotthere");
  await page.waitForFunction(() => /No page matches/.test(document.querySelector("#pgs-items")?.innerText || ""), null, { timeout: 5000 }).catch(() => {});
  if (!/No page matches/.test(await page.locator("#pgs-items").innerText()) || await page.locator(".pgs-hit").count()) throw new Error("empty search");
  await page.locator("#pgs-q").fill("");
  await page.locator("#pgs-q").fill("a");
  await page.waitForTimeout(700); // an intended wait: the search debounce, and nothing must come of it
  if (await page.locator(".pgs-hit").count()) throw new Error("one letter searched the bodies");
  await page.locator("#pgs-q").fill("");
});

await check("open session: a Page made in an indexed session names it per version and opens the transcript at the turn", async () => {
  // The Pages here are published with random ids, so the index fixture cannot hold them: the
  // lookup answers as the real route does (tests in internal/server cover the route itself).
  const SMOKE = { host: "devbox", kind: "claude", id: "11111111-aaaa-4aaa-8aaa-111111111111", title: "Retry the upgrade smoke check" };
  const ver = (await (await fetch(base + "/api/pages/" + pages.chart)).json()).page.version;
  const item = (id, n, seq) => ({ session: SMOKE, type: "page", ref: id, detail: "version " + n, seq, ts: new Date(Date.now() - 120000).toISOString() });
  await page.route(/\/api\/recall\/produced\?ref=/, (r) => {
    const id = new URL(r.request().url()).searchParams.get("ref");
    if (id === pages.chart) return r.fulfill({ json: { produced: [item(id, ver, 22)] } });
    if (id === pages.secret) return r.fulfill({ json: { produced: [item(id, 99, 24)] } }); // another version's
    return r.fulfill({ json: { produced: [] } });
  });
  for (const [w, h, tag] of [[1280, 800, "desktop"], [390, 844, "phone"]]) {
    await page.setViewportSize({ width: w, height: h });
    await page.goto("about:blank");
    await page.goto(base + "/#/pages/" + pages.chart, { waitUntil: "load" });
    await page.waitForSelector("#pgs-infob", { timeout: 8000 });
    await page.locator("#pgs-infob").click();
    await page.waitForSelector("#pgs-opensess", { timeout: 8000 });
    const t = await page.locator("#pgs-made").innerText();
    if (!/Made in Retry the upgrade smoke check/.test(t) || !/turn 22/.test(t) || !/Open session/.test(t)) throw new Error("strip: " + t);
    const over = await page.evaluate(() => [document.documentElement.scrollWidth, innerWidth, document.querySelector(".pgs-bar").scrollWidth, document.querySelector(".pgs-bar").clientWidth]);
    if (over[0] > over[1] || over[2] > over[3]) throw new Error("sideways " + over);
    await settle(page);
    await page.screenshot({ path: `${out}/pages-opensession-${tag}.png` });
  }
  await page.setViewportSize({ width: 1280, height: 800 });
  if (!(await page.locator("#pgs-opensess").isVisible())) await page.locator("#pgs-infob").click();
  await page.locator("#pgs-opensess").click();
  // (waitForFunction evals a string, which this page's CSP refuses: poll with evaluate.)
  const poll = async (fn, what) => { const end = Date.now() + 8000; do { if (await page.evaluate(fn)) return; await settle(page); } while (Date.now() < end); throw new Error("timed out: " + what); };
  await poll(() => location.hash.startsWith("#/search/devbox/claude/11111111-aaaa-4aaa-8aaa-111111111111") && location.hash.includes("seq=22"), "hash");
  await poll(() => /Retry the upgrade/.test(document.querySelector(".rc-stitle")?.textContent || ""), "transcript");
  // A page with no session in the index shows no strip; one whose other versions only were made there says so.
  await page.goto("about:blank");
  await page.goto(base + "/#/pages/" + pages.md, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  await page.waitForTimeout(400); // an intended wait: a strip that must not appear
  if (await page.locator("#pgs-made").isVisible()) throw new Error("a strip for a page the index does not know");
  await page.goto("about:blank");
  await page.goto(base + "/#/pages/" + pages.secret, { waitUntil: "load" });
  await poll(() => /No session found for this version/.test(document.querySelector("#pgs-made")?.textContent || ""), "other versions note");
  await page.unroute(/\/api\/recall\/produced\?ref=/);
  // The hub's publish stamp names the session when the index matched nothing; the link shows only
  // if the index has that session (it does for devbox/claude/11111111…, not for the other id).
  const STAMP = { host: "devbox", kind: "claude", id: "11111111-aaaa-4aaa-8aaa-111111111111" };
  let stampWith = STAMP;
  await page.route(/\/api\/pages(\?.*)?$/, async (r) => {
    const resp = await r.fetch();
    const j = await resp.json();
    for (const p of j.pages || []) if (p.id === pages.md) p.versions[p.versions.length - 1].session = stampWith;
    await r.fulfill({ response: resp, json: j });
  });
  await page.route(/\/api\/recall\/sessions\/devbox\/claude\/11111111[^/?]*\?limit=1$/, (r) => r.fulfill({ json: { session: { ...SMOKE }, messages: [] } }));
  await page.route(/\/api\/recall\/sessions\/devbox\/claude\/gone[^/?]*\?limit=1$/, (r) => r.fulfill({ status: 404, json: { code: "no_session", message: "no such session" } }));
  await page.route(/\/api\/recall\/produced\?ref=/, (r) => r.fulfill({ json: { produced: [] } }));
  await page.goto("about:blank");
  await page.goto(base + "/#/pages/" + pages.md, { waitUntil: "load" });
  await poll(() => /Made in Retry the upgrade smoke check · devbox/.test(document.querySelector("#pgs-made")?.textContent || ""), "stamped strip");
  if (await page.locator("#pgs-made").innerText().then((t) => /turn/.test(t))) throw new Error("a turn without the index match");
  if (!/#\/search\/devbox\/claude\/11111111/.test(await page.locator("#pgs-opensess").getAttribute("href"))) throw new Error("stamp link");
  if (!(await page.locator("#pgs-opensess").isVisible())) await page.locator("#pgs-infob").click();
  await page.screenshot({ path: `${out}/pages-stamp-desktop.png` });
  stampWith = { host: "devbox", kind: "claude", id: "gone-0000" };
  await page.goto("about:blank");
  await page.goto(base + "/#/pages/" + pages.md, { waitUntil: "load" });
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  await page.waitForTimeout(600); // an intended wait: a strip that must not appear
  if (await page.locator("#pgs-made").isVisible()) throw new Error("a strip for a session the index lacks");
  await page.unroute(/\/api\/pages(\?.*)?$/);
  await page.unroute(/\/api\/recall\/produced\?ref=/);
});

await check("gallery: grid and list, chips, sort, and the new/updated dot", async () => {
  await page.goto(base + "/#/pages", { waitUntil: "load" });
  await page.waitForSelector(".pgs-card", { timeout: 8000 });
  // Desktop, no page open: the gallery has the width, the viewer pane is gone, the cards are a grid.
  const g = await page.evaluate(() => { const it = document.querySelector("#pgs-items"), cs = getComputedStyle(it); return [document.querySelector(".pgs-list").clientWidth, getComputedStyle(document.querySelector(".pgs-view")).display, cs.display, cs.gridTemplateColumns.split(" ").length, it.className]; });
  if (g[0] < 900 || g[1] !== "none" || g[2] !== "grid" || g[3] < 3) throw new Error("gallery layout " + g);
  await shot("pages-gallery-1280");
  // Grid or list, remembered on this device.
  await page.locator('#pgs-views [data-view="list"]').click();
  if ((await page.locator("#pgs-items.pgs-rows").count()) !== 1) throw new Error("list view not shown");
  await page.reload({ waitUntil: "load" });
  await page.waitForSelector("#pgs-items.pgs-rows .pgs-card", { timeout: 8000 });
  await page.locator('#pgs-views [data-view="grid"]').click();
  if ((await page.locator("#pgs-items.pgs-grid").count()) !== 1) throw new Error("grid view not shown");
  // Chips: Revised keeps only pages with more than one version; All brings them back.
  const all = await page.locator(".pgs-card").count();
  await page.locator('.pgs-chip[data-chip="rev"]').click();
  const revCards = await page.locator(".pgs-card").count();
  const pills = (await page.locator(".pgs-card .pgs-pill").allInnerTexts()).filter((x) => x === "v1").length;
  if (revCards < 1 || revCards >= all || pills) throw new Error("revised chip: " + revCards + " of " + all + ", v1 pills " + pills);
  await page.locator('.pgs-chip[data-chip="all"]').click();
  if ((await page.locator(".pgs-card").count()) !== all) throw new Error("All chip did not restore the cards");
  // Sort by title.
  await page.locator("#pgs-sort").selectOption("title");
  const titles = await page.locator(".pgs-title").allInnerTexts();
  const sorted = titles.slice().sort((x, y) => x.localeCompare(y));
  if (titles.join("|") !== sorted.join("|")) throw new Error("title sort: " + titles.join("|"));
  await page.locator("#pgs-sort").selectOption("updated");
  // The dot: a page published after the first look is "new" until it is opened; a republish is "updated".
  publish(["-", "--key", "dotprobe", "--title", "Dot probe"], "# Dot probe\n\nfirst\n", "fx1:p1");
  await page.reload({ waitUntil: "load" });
  const card = () => page.locator(".pgs-card", { hasText: "Dot probe" });
  await card().waitFor({ timeout: 8000 });
  if ((await card().locator(".pgs-dot").innerText().catch(() => "")) !== "new") throw new Error("no new dot on a page never opened");
  await card().click();
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  // In the pane: the viewer replaces the gallery (no column beside it), the nav and the agent list stay, and the back arrow
  // (shown only now) returns to the gallery.
  const c = await page.evaluate(() => {
    const vis = (s) => { const e = document.querySelector(s); if (!e) return false; const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 && getComputedStyle(e).visibility !== "hidden"; };
    return { list: vis(".pgs-list"), view: vis("#pgs-view"), nav: vis("#nav"), pagesRow: !!document.querySelector('#nav .nv.on[data-page="pages"]'), back: vis("#pgs-vback"), pane: Math.round(document.querySelector("#pages").getBoundingClientRect().left) };
  });
  if (c.list || !c.view || !c.nav || !c.pagesRow || !c.back || c.pane < 300) throw new Error("open page in the pane " + JSON.stringify(c));
  await page.locator("#pgs-vback").click();
  await page.waitForSelector("#pages:not(.in-page) .pgs-card");
  if (await card().locator(".pgs-dot").count()) throw new Error("dot stays after the page was opened");
  publish(["-", "--key", "dotprobe", "--title", "Dot probe"], "# Dot probe\n\nsecond\n", "fx1:p1");
  await page.reload({ waitUntil: "load" });
  await card().waitFor({ timeout: 8000 });
  if ((await card().locator(".pgs-dot").innerText().catch(() => "")) !== "updated") throw new Error("no updated dot after a republish");
  // Sort by recently opened puts the page just opened first among those opened.
  await card().click();
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  await page.locator("#pgs-vback").click();
  await page.locator("#pgs-sort").selectOption("opened");
  if (!/Dot probe/.test((await page.locator(".pgs-title").first().innerText()))) throw new Error("opened sort");
  await page.locator("#pgs-sort").selectOption("updated");
  // Phone: rows by default (a title in full beside a small preview), two columns when the reader picks the grid; no sideways scroll.
  const ph = await launch({ width: 390, height: 844, dark, bypassCSP: false });
  await ph.page.goto(base + "/#/pages", { waitUntil: "load" });
  await ph.page.waitForSelector(".pgs-card", { timeout: 8000 });
  if ((await ph.page.locator("#pgs-items.pgs-rows").count()) !== 1) throw new Error("the phone does not start on rows");
  const wide = await ph.page.evaluate(() => [document.documentElement.scrollWidth, innerWidth, document.querySelector(".pgs-card").getBoundingClientRect().width]);
  if (wide[0] > wide[1] || wide[2] < 300) throw new Error("phone rows " + wide);
  await ph.page.screenshot({ path: `${out}/pages-rows-390.png` });
  await ph.page.locator('#pgs-views button[data-view="grid"]').click();
  const cols = await ph.page.evaluate(() => [getComputedStyle(document.querySelector("#pgs-items")).gridTemplateColumns.split(" ").length, document.documentElement.scrollWidth, innerWidth]);
  if (cols[0] !== 2 || cols[1] > cols[2]) throw new Error("phone grid " + cols);
  await ph.page.screenshot({ path: `${out}/pages-gallery-390.png` });
  await ph.browser.close();
});

await check("pages: an empty gallery says so, with the command as a copy button, in the pane and on a phone", async () => {
  for (const [w, h, tag] of [[1280, 800, "desktop"], [390, 844, "phone"]]) {
    const e = await launch({ width: w, height: h, dark, bypassCSP: false });
    await e.page.route(/\/api\/pages$/, (r) => r.fulfill({ contentType: "application/json", body: JSON.stringify({ pages: [], pages_url: "", public_url: "" }) }));
    await e.page.goto(base + "/#/pages", { waitUntil: "load" });
    await e.page.waitForSelector(".pgs-zero", { timeout: 8000 });
    const z = await e.page.evaluate(() => { const b = document.querySelector(".pgs-zero .cp"); return { text: document.querySelector(".pgs-zero").innerText, copy: b && b.dataset.copy, over: document.documentElement.scrollWidth > innerWidth }; });
    if (!/No pages yet/.test(z.text) || z.copy !== "comebye publish report.html" || z.over) throw new Error("empty state " + JSON.stringify(z));
    await e.page.screenshot({ path: `${out}/pages-empty-${tag}.png` });
    await e.browser.close();
  }
});

await check("previews: a card shows its page's skeleton, escaped, per version, fetched by version", async () => {
  const doc = (lead) => `<!doctype html><title>Preview probe</title><body><h1>Preview probe</h1><p>${lead}</p><h2>Heading one</h2><h2>Heading two</h2><table></table><script>document.title="X"</script>`;
  publish(["-", "--key", "pvprobe", "--title", "Preview probe"], doc("First paragraph quotes &lt;img src=x onerror=window.__pv=1&gt; as text, and is long enough to lead."), "fx1:p1");
  const reqs = [];
  const onReq = (r) => { if (/\/preview\?/.test(r.url())) reqs.push(r.url()); };
  page.on("request", onReq);
  await page.goto("about:blank");
  await page.goto(base + "/#/pages", { waitUntil: "load" });
  const card = () => page.locator(".pgs-card", { hasText: "Preview probe" });
  await card().locator(".pgs-lead").waitFor({ timeout: 8000 });
  const lead = await card().locator(".pgs-lead").innerText();
  if (!lead.includes("<img src=x onerror=window.__pv=1>")) throw new Error("the page's text is not shown as text: " + lead);
  if ((await card().locator(".pgs-thumb .pgs-sk img").count()) || (await page.evaluate(() => window.__pv))) throw new Error("page text became markup");
  const heads = await card().locator(".pgs-heads span").allInnerTexts();
  const flags = await card().locator(".pgs-flags span").allInnerTexts();
  if (heads.join("|") !== "Heading one|Heading two" || flags.join("|") !== "table") throw new Error("skeleton " + heads + " / " + flags);
  if (!reqs.length || reqs.some((u) => !/[?]v=\d+$/.test(u))) throw new Error("preview requests are not by version: " + reqs.join(" "));
  await shot("pages-previews-1280");
  // A republish is a new version with its own preview.
  publish(["-", "--key", "pvprobe", "--title", "Preview probe"], doc("The second version leads with different words that are long enough to read."), "fx1:p1");
  await page.reload({ waitUntil: "load" });
  await card().locator(".pgs-lead", { hasText: "second version" }).waitFor({ timeout: 8000 });
  if (!reqs.some((u) => /[?]v=2$/.test(u))) throw new Error("no request for v2: " + reqs.join(" "));
  // With a page open the viewer replaces the gallery: no card is on screen to carry a thumbnail.
  await card().click();
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  const shown = await page.evaluate(() => [location.hash, document.getElementById("pages").className, innerWidth, document.querySelector(".pgs-list").getBoundingClientRect().width]);
  if (shown[3] !== 0) throw new Error("the gallery shows beside an open page " + shown);
  page.off("request", onReq);
  const ph = await launch({ width: 390, height: 844, dark, bypassCSP: false });
  await ph.page.goto(base + "/#/pages", { waitUntil: "load" });
  await ph.page.locator(".pgs-card .pgs-lead").first().waitFor({ timeout: 8000 });
  const o = await ph.page.evaluate(() => [document.documentElement.scrollWidth, innerWidth, document.querySelector(".pgs-list").scrollWidth, document.querySelector(".pgs-list").clientWidth]);
  if (o[0] > o[1] || o[2] > o[3]) throw new Error("previews scroll sideways " + o);
  await ph.page.screenshot({ path: `${out}/pages-previews-390.png` });
  await ph.browser.close();
});

await check("thumbnails: Chrome's pictures of new pages, for the current theme; the skeleton for a page without one", async () => {
  const body = (n) => `<!doctype html><title>Thumb probe ${n}</title><style>body{background:#ffeedd;color:#222;font:40px system-ui;margin:40px}@media(prefers-color-scheme:dark){body{background:#101820;color:#eee}}</style><h1>Thumb probe ${n}</h1><p>A picture of this page is the card.</p>`;
  const withPic = idOf(publish(["-", "--key", "tp-pic", "--title", "Thumb probe pic"], body("pic"), "fx1:p1"));
  const noPic = idOf(publish(["-", "--key", "tp-none", "--title", "Thumb probe none"], body("none"), "fx1:p1", { COMEBYE_NO_THUMBNAILS: "1" }));
  const info = async (id) => (await (await fetch(base + "/api/pages/" + id)).json()).page;
  const th = (await info(withPic)).versions.at(-1).thumbs;
  if (!th || th.join() !== "light,dark") throw new Error("the hub has no thumbnails for a page published with Chrome: " + JSON.stringify(th));
  if ((await info(noPic)).versions.at(-1).thumbs) throw new Error("thumbnails for a page published without");
  for (const sc of ["light", "dark"]) {
    const r = await fetch(`${base}/api/pages/${withPic}/thumb?v=1&scheme=${sc}`);
    const b = Buffer.from(await r.arrayBuffer());
    if (r.headers.get("content-type") !== "image/png" || r.headers.get("x-content-type-options") !== "nosniff" || b.length > 40000 || b.subarray(1, 4).toString() !== "PNG") throw new Error(`thumb ${sc}: ${r.headers.get("content-type")} ${b.length} bytes`);
  }
  const loaded = (pg, id) => pg.evaluate(async (id) => {
    const card = document.querySelector(`.pgs-card[data-id="${id}"]`);
    const img = card && card.querySelector("img.pgs-img");
    if (!img) return null;
    for (let i = 0; i < 60 && !(img.complete && img.naturalWidth); i++) await new Promise((r) => setTimeout(r, 100));
    const c = document.createElement("canvas"); c.width = 4; c.height = 4;
    const x = c.getContext("2d"); x.drawImage(img, 300, 200, 4, 4, 0, 0, 4, 4);
    const d = x.getImageData(0, 0, 1, 1).data;
    return { src: img.getAttribute("src"), w: img.naturalWidth, h: img.naturalHeight, lum: (d[0] + d[1] + d[2]) / 3, tag: img.tagName, iframes: document.querySelectorAll("#pgs-items iframe").length };
  }, id);
  for (const [w, h] of [[1280, 900], [390, 844]]) {
    const d = await launch({ width: w, height: h, dark, bypassCSP: false });
    try {
      await d.page.goto(base + "/#/pages", { waitUntil: "load" });
      await d.page.waitForSelector(".pgs-card", { timeout: 8000 });
      const want = dark ? "dark" : "light";
      let i = await loaded(d.page, withPic);
      if (!i) throw new Error(w + ": no thumbnail image on the card");
      if (!i.src.endsWith(`/thumb?v=1&scheme=${want}`) || i.w !== 400 || i.h !== 250 || i.iframes) throw new Error(w + ": " + JSON.stringify(i));
      if (dark ? i.lum > 80 : i.lum < 200) throw new Error(`${w}: the ${want} thumbnail has the wrong colours (${i.lum})`);
      await d.page.screenshot({ path: `${out}/pages-thumbs-${w}.png` });
      // A theme change swaps the picture, without a reload.
      await d.page.evaluate((id) => ComebyeThemes.set(id), dark ? "gruvbox-light" : "dracula");
      await d.page.waitForFunction((id) => document.querySelector(`.pgs-card[data-id="${id}"] img.pgs-img`)?.getAttribute("src").endsWith(`scheme=${document.documentElement.getAttribute("data-theme") && ComebyeThemes.byId[document.documentElement.getAttribute("data-theme")].mode}`), withPic, { timeout: 5000 });
      i = await loaded(d.page, withPic);
      if (dark ? i.lum < 200 : i.lum > 80) throw new Error(`${w}: the picture did not follow the theme (${i.lum})`);
      await d.page.screenshot({ path: `${out}/pages-thumbs-${w}-other.png` });
      // The page published without one keeps its skeleton.
      if (await d.page.locator(`.pgs-card[data-id="${noPic}"] img.pgs-img`).count()) throw new Error("an image on a card with no thumbnail");
      if (!(await d.page.locator(`.pgs-card[data-id="${noPic}"] .pgs-thumb`).count())) throw new Error("no card for the page without a thumbnail");
      // The Live switch is gone.
      if (await d.page.locator("#pgs-live").count()) throw new Error("the Live button is still there");
      await d.page.evaluate(() => ComebyeThemes.set("system"));
    } finally { await d.browser.close(); }
  }
});

await check("thumbnails: a page whose scripts and fonts never load still gets its picture quickly; a publish says why when there is none", async () => {
  // Hosts that never answer (a blackhole address, a documentation range, a font CDN) hung the render until the timeout
  // and no picture was stored: only cdnjs is reachable from the render now, the rest fails at once.
  const slow = `<!doctype html><title>Dead hosts</title><script src="http://10.255.255.1/a.js"></script><script src="http://192.0.2.1/b.js"></script><link rel=stylesheet href="https://fonts.googleapis.com/css2?family=Inter"><body style="background:#ffeedd;color:#222;font:40px system-ui;margin:40px"><h1>Dead hosts</h1><p>Still has a card picture.</p>`;
  const t0 = Date.now();
  const id = idOf(publish(["-", "--key", "tp-dead", "--title", "Thumb probe dead hosts"], slow, "fx1:p1"));
  const took = Date.now() - t0;
  const th = (await (await fetch(base + "/api/pages/" + id)).json()).page.versions.at(-1).thumbs;
  if (!th || th.join() !== "light,dark") throw new Error("no thumbnails for a page with dead hosts: " + JSON.stringify(th));
  if (took > 9000) throw new Error("the publish took " + took + " ms");
  const d = await launch({ width: 1280, height: 900, dark, bypassCSP: false });
  try {
    await d.page.goto(base + "/#/pages", { waitUntil: "load" });
    await d.page.locator(`.pgs-card[data-id="${id}"] img.pgs-img`).waitFor({ state: "attached", timeout: 8000 });
    await d.page.waitForFunction((id) => { const i = document.querySelector(`.pgs-card[data-id="${id}"] img.pgs-img`); return i && i.complete && i.naturalWidth === 400; }, id, { timeout: 8000 });
  } finally { await d.browser.close(); }
  // A Chrome that cannot run: the page is published and the publisher is told, in one line.
  const r = spawnSync(bin, ["publish", "-", "--key", "tp-nochrome", "--title", "Thumb probe no chrome"], { env: { PATH: "/usr/bin:/bin", COMEBYE_CHROME: "/nonexistent/chrome", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: "fx1:p1" }, input: slow, encoding: "utf8" });
  const lines = r.stderr.split("\n").filter((l) => /thumbnail/i.test(l));
  if (r.status !== 0 || lines.length !== 1 || !/^No gallery thumbnail: .*no such file/.test(lines[0])) throw new Error("publish with a broken Chrome: " + r.status + " " + r.stderr);
});

await check("links: a to-do link to a page opens it in the app; delete asks and removes", async () => {
  // a to-do item whose link is the page's URL
  const link = base + "/p/" + pages.secret;
  const added = await (await fetch(base + "/api/todos", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ question: "Read the report", kind: "action", no_wait: true, links: [{ label: "Report", url: link }] }) })).json();
  await page.goto("about:blank"); // a fresh load: the to-do list is read on load
  await page.goto(base + "/#/todo", { waitUntil: "load" });
  // Select the item; its link is shown in the detail pane.
  await page.locator("#p-todo").getByText("Read the report").first().click();
  const lk = page.locator(`#p-todo a[href="${link}"]`).filter({ visible: true }).first();
  await lk.waitFor({ state: "visible", timeout: 8000 });
  await lk.click();
  await until(page, (id) => location.hash === "#/pages/" + id, pages.secret, 4000);
  await page.waitForSelector("iframe.pgs-frame", { state: "attached" });
  // delete: the app asks first
  let asked = "";
  page.once("dialog", (d) => { asked = d.message(); d.accept(); });
  await page.locator("#pgs-menub").click();
  await page.locator("#pgs-del").click();
  // opened from the to-do list, so deleting returns to it (the gallery is not the way back from a link)
  await until(page, (id) => location.hash === "#/todo" && document.getElementById("pages").hidden && !pgs.items.some((p) => p.id === id), pages.secret, 5000);
  if (!/Delete/.test(asked)) throw new Error("no confirmation: " + asked);
  const r = await fetch(base + "/p/" + pages.secret);
  if (r.status !== 404) throw new Error("deleted page answers " + r.status);
});

// A phone (an installed app draws under the status bar and the notch): a long page touch-scrolls to its end, and the
// viewer's back arrow stays below the notch and gets back to the gallery. The inset is emulated (CDP), 47px like an iPhone.
await check("phone: a long page scrolls to its end and the back arrow clears the notch", async () => {
  const para = (i) => `<p>Paragraph ${i}. Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor.</p>`;
  const longHtml = `<!doctype html><html><head><meta charset="utf-8"><title>Long page</title></head><body style="margin:16px;font:16px system-ui;background:#fff;color:#111"><h1>Long page</h1>${Array.from({ length: 220 }, (_, i) => para(i)).join("")}<h2 id="end">THE END</h2><table style="min-width:900px">${Array.from({ length: 30 }, (_, i) => `<tr><td>${i}</td><td>wide cell</td></tr>`).join("")}</table></body></html>`;
  const id = idOf(publish([file("long.html", longHtml), "--title", "Long page"]));
  const inset = 47;
  const ph = await launch({ width: 390, height: 844, dark, bypassCSP: false });
  const m = ph.page;
  const cdp = await ph.ctx.newCDPSession(m);
  await cdp.send("Emulation.setSafeAreaInsetsOverride", { insets: { top: inset, bottom: 34, left: 0, right: 0 } });
  await m.goto(base + "/#/pages", { waitUntil: "load" });
  await m.waitForSelector(".pgs-card", { timeout: 8000 });
  await m.locator(`.pgs-card[data-id="${id}"]`).click();
  await m.waitForSelector("iframe.pgs-frame", { state: "attached" });
  let f;
  f = await waitFrame(id, m);
  await until(f, () => !!document.getElementById("end"));
  const geo = () => m.evaluate(() => {
    const r = (s) => document.querySelector(s).getBoundingClientRect();
    const b = r(".pgs-bar"), a = r("#pgs-vback"), fr = r(".pgs-frame");
    return { barTop: b.top, backTop: a.top, backBottom: a.bottom, frameTop: fr.top, frameBottom: fr.bottom, scrollY, vh: innerHeight };
  });
  // The document behind this screen is made taller than the window (as a long agent list does), so a swipe past the end of the page
  // chains into it on every run, not only after other scripts have left many agents.
  await m.evaluate(() => { document.querySelector("#list").style.minHeight = "1400px"; });
  if (!(await m.evaluate(() => document.documentElement.scrollHeight > innerHeight + 100))) throw new Error("the document behind the page is not taller than the window");
  let g = await geo();
  // every control of the bar is under the status bar's inset, not behind it, and the page fills the rest
  if (g.backTop < inset - 0.5) throw new Error("the back arrow is behind the notch: " + JSON.stringify(g));
  if (g.frameTop < inset + 40 || g.frameBottom > g.vh + 0.5) throw new Error("page frame " + JSON.stringify(g));
  // No screenshot here, before the swipes: right after one, Chrome often sends touches over this cross-origin frame to the
  // document behind it for a few seconds (the frame stays at its top while the swipes scroll the agent list), on Playwright
  // 1.49 and 1.66 alike, and once on CI for longer than all the swipes below. The top is shot after the scrolling instead.
  // And before swiping, a touch is seen to reach the page itself (a tap the page counts), not the app behind it.
  await f.evaluate(() => { window.__touches = 0; addEventListener("touchstart", () => { window.__touches++; }, { passive: true, capture: true }); });
  const reached = Date.now() + 15000;
  for (;;) {
    await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [{ x: 200, y: 700, id: 1 }] });
    await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    if (await f.evaluate(() => window.__touches > 0).catch(() => false)) break;
    if (Date.now() > reached) throw new Error("no touch reached the page in 15 s (the browser sent them to the app behind it)");
    await m.waitForTimeout(100);
  }
  // real touch swipes (finger moving up) over the page until its end
  const swipe = async () => {
    const pt = (y) => [{ x: 200, y, id: 1 }];
    await cdp.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: pt(700) });
    for (let i = 1; i <= 8; i++) { await m.waitForTimeout(16); await cdp.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: pt(700 - 60 * i) }); }
    await cdp.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
    await settle(m);
  };
  const atEnd = () => f.evaluate(() => Math.ceil(scrollY + innerHeight) >= document.documentElement.scrollHeight - 2).catch(() => false);
  for (let i = 0; i < 120 && !(await atEnd()); i++) await swipe();
  if (!(await atEnd())) {
    const at = await f.evaluate(() => ({ scrollY: Math.round(scrollY), height: document.documentElement.scrollHeight, inner: innerHeight })).catch((e) => String(e.message).split("\n")[0]);
    throw new Error("touch scrolling never reached the end of the page: page " + JSON.stringify(at) + ", app behind it scrollY " + (await m.evaluate(() => Math.round(scrollY))));
  }
  const top = g;
  g = await geo();
  // The bar, the back arrow and the frame sit where they sat before the scrolling. The window's own scrollY is not asserted:
  // behind this screen the agent list is still in the document (a long list, as the shared server of the "rest" suite has after
  // the other scripts, makes the document taller than the window), and a swipe that overshoots the end of the page chains
  // into it. The screen is fixed, so nothing visible moves; a bar that did move is what this must catch.
  for (const k of ["barTop", "backTop", "backBottom", "frameTop", "frameBottom"]) if (Math.abs(g[k] - top[k]) > 0.5) throw new Error(`after scrolling the bar moved (${k}): before ${JSON.stringify(top)}, after ${JSON.stringify(g)}`);
  if (g.backTop < inset - 0.5) throw new Error("after scrolling the back arrow is behind the notch: " + JSON.stringify(g));
  await m.screenshot({ path: `${out}/pages-long-390-end.png` });
  await f.evaluate(() => scrollTo(0, 0));
  await settle(m);
  await m.screenshot({ path: `${out}/pages-long-390-top.png` });
  // comment strip with its note editor and a tray of two comments, on a short screen (the keyboard up): the page keeps room and still scrolls
  const sel = (t) => f.evaluate((t) => { const r = document.createRange(); const p = [...document.querySelectorAll("p")].find((x) => x.textContent.includes(t)); r.selectNodeContents(p); const s = getSelection(); s.removeAllRanges(); s.addRange(r); }, t);
  for (const n of [3, 4]) {
    await sel("Paragraph " + n + ".");
    await m.waitForSelector("#pgs-sel:not([hidden])", { timeout: 4000 });
    await m.locator("#pgs-addc").tap();
    await m.locator("#pgs-note").fill("A long comment on paragraph " + n + ". ".repeat(1) + "x".repeat(120));
    await m.locator("#pgs-noteadd").tap();
    await m.waitForTimeout(1100); // the viewer takes at most 10 selection messages a second
  }
  await sel("Paragraph 5.");
  await m.waitForSelector("#pgs-sel:not([hidden])", { timeout: 4000 });
  await m.locator("#pgs-addc").tap();
  await m.setViewportSize({ width: 390, height: 520 });
  await settle(m);
  g = await geo();
  const room = await m.evaluate(() => ({ frame: document.querySelector(".pgs-frame").getBoundingClientRect().height, sel: document.getElementById("pgs-sel").getBoundingClientRect().height, tray: document.getElementById("pgs-tray").getBoundingClientRect().height, sw: document.documentElement.scrollWidth, cw: document.documentElement.clientWidth }));
  await m.screenshot({ path: `${out}/pages-long-390-note.png` });
  if (room.frame < 140 || room.sw > room.cw) throw new Error("with the comment strip, its note and the tray open the page has no room: " + JSON.stringify(room));
  await m.locator("#pgs-notecancel").tap();
  await m.setViewportSize({ width: 390, height: 844 });
  // the back arrow, tapped: the gallery
  await m.locator("#pgs-vback").tap();
  await m.waitForSelector(".pgs-card", { state: "visible", timeout: 4000 });
  // and the browser's own back from an open page lands on the gallery
  await m.locator(`.pgs-card[data-id="${id}"]`).tap();
  await m.waitForSelector("iframe.pgs-frame", { state: "attached" });
  await m.goBack();
  await m.waitForSelector(".pgs-card", { state: "visible", timeout: 4000 });
  await ph.browser.close();
});

fs.writeFileSync(`${out}/pages-browser.log`, log.join("\n") + "\n");
fs.writeFileSync(`${out}/pages-probe.json`, JSON.stringify(probeResult, null, 2) + "\n");
await desktop.browser.close();
fs.rmSync(work, { recursive: true, force: true });
let failed = 0;
for (const [name, ok, why] of results) { console.log(`${ok ? "PASS" : "FAIL"}  ${name}${ok ? "" : "  -- " + why}`); if (!ok) failed++; }
process.exit(failed ? 1 : 0);
}
