// The Agents filter box also searches Recently closed: a query narrows the closed agents (name, host, kind, branch, and
// through the ledger the repo and purpose), opens the section for the search without touching the saved collapse
// state, and puts the match count in its heading; when no running agent matches but closed ones do, the empty state
// says so; a status tab (not All) hides the section. Recently closed is grouped by project (heading and count, the
// project with the newest closed session first, "Other" last), and while the box has text it also lists the archived
// sessions that match, in their project's group and marked "archived" (a tap leads to the Archived screen), by one word
// of the name or by the project's name; Ctrl/⌘+K finds the same closed sessions. Light and dark at 390 and 1280.
//
//   node parkfilter.mjs BASE OUT_DIR
// The hub's parked list and ledger are mocked, and the running fleet is set in the page, so the shared hub is untouched.
import { launch, settled } from "./lib.mjs";

const [base, out] = process.argv.slice(2);
const results = [];
async function check(name, fn) {
  try { await fn(); results.push(true); console.log("ok   " + name); }
  catch (e) { results.push(false); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}

const ago = (h) => new Date(Date.now() - h * 3600e3).toISOString();
const rec = (id, name, kind, extra = {}) => ({ id, name, kind, session_kind: "id", session: "c3eb8f54-1111-4222-8333-444455556666",
  worktree: `/home/u/.worktrees/proj/${name}`, branch: `feat/${name}`, why: "manual", parked_at: ago(30), ...extra });
const PARKED = [
  { host: "uitest", online: true, local: true, parked: [rec("pk_aaaaaaaaaa", "netpol-guard-impl", "claude"), rec("pk_bbbbbbbbbb", "api-gateway-old", "pi", { parked_at: ago(60) })] },
  { host: "peerbox", online: false, seen: ago(2), error: "dial failed", parked: [rec("pk_cccccccccc", "spike-sandbox", "opencode", { parked_at: ago(90) })] },
];
// A research session in another project: parked, then archived by the hub (its park record is folded out of Recently closed).
PARKED[0].parked.push(rec("pk_dddddddddd", "research-shed-heater", "claude", { worktree: "/home/u/.worktrees/workshop/research-shed-heater", branch: "feat/research-shed-heater", parked_at: ago(72), why: "archive" }));
const ARCH = { archived: [{ id: "h0000000000a1", name: "research-shed-heater", agent_id: "uitest/h0000000000a1:p1", host: "uitest", project: "workshop", branch: "feat/research-shed-heater", purpose: "research",
  worktree: "/home/u/.worktrees/workshop/research-shed-heater", archive: { at: ago(1), by: "hub", from: "finished", unmerged: 0, unpushed: 0, why: "Archived after 3 days with no progress.", park_id: "pk_dddddddddd" } }], count: 1, build_freed: 0, worktree_bytes: 0 };
const LEDGER = { plans: [], marks: [], roles: {}, entries: [{ id: "h_1", host: "uitest", agent_name: "netpol-guard-impl", worktree: "/home/u/.worktrees/proj/netpol-guard-impl",
  repo_name: "openshell", branch: "feat/netpol-guard-impl", purpose: "Guard egress rules", status: "done", created_at: ago(40) }] };
function fleet() {
  const now = new Date().toISOString();
  const hosts = [{ name: "uitest", local: true, status: "ok", version: "v1.2.0", agents: 2 }];
  const agents = [["api-server", "server", "working"], ["web-ui", "ui", "idle"]].map(([name, repo, st], k) => ({ id: `uitest/w${k}:p1`, host: "uitest", pane_id: `w${k}:p1`, name,
    agent: "claude", display_agent: "Claude", agent_status: st, cwd: `/home/u/code/${repo}`, worktree: { repo, checkout: "/x" }, last_active: now, status_since: now }));
  return { agents, hosts };
}

async function open(width, dark, store = {}) {
  const { browser, page } = await launch({ width, height: width < 500 ? 844 : 900, dark });
  page.setDefaultTimeout(8000);
  const errs = [];
  page.on("pageerror", (e) => errs.push(e.message));
  await page.route(/\/api\/parked\/all$/, (r) => r.fulfill({ json: { hosts: PARKED } }));
  await page.route(/\/api\/ledger$/, (r) => r.fulfill({ json: LEDGER }));
  await page.route(/\/api\/archived$/, (r) => r.fulfill({ json: ARCH }));
  await page.goto(base + "/", { waitUntil: "load" });
  await page.waitForSelector("#agents .agent");
  await page.evaluate(([f, store]) => {
    for (const k of ["herdr-host-filter", "herdr-list-tab", "herdr-list-q", "comebye-collapsed-projects"]) try { localStorage.removeItem(k); } catch {}
    for (const [k, v] of Object.entries(store)) try { localStorage.setItem(k, v); } catch {}
    state.hostFilter = null; state.listTab = null; state.listQ = null; collapsedProjects = null;
    state.hosts = f.hosts; setAgents(f); window.setAgents = () => {};
    renderList(); route();
  }, [fleet(), store]);
  await page.waitForSelector(".parked-sec", { state: "attached", timeout: 15000 });
  await page.waitForFunction(() => ledger.entries.length > 0 && arch.data);
  await settled(page);
  return { browser, page, errs };
}
const type = async (page, q) => { await page.fill("#lf-q", q); await settled(page); };
const view = (page) => page.evaluate(() => {
  const sec = document.querySelector(".parked-sec");
  const body = sec && sec.querySelector(".proj-body");
  return {
    running: [...document.querySelectorAll("#agents .agent[data-id]")].map((e) => e.dataset.id),
    closed: sec ? [...sec.querySelectorAll(".parked-row")].map((r) => r.querySelector(".name").textContent) : null,
    groups: sec ? [...sec.querySelectorAll(".pk-grp")].map((g) => g.querySelector(".proj-name").textContent + ":" + g.querySelector(".proj-counts").textContent + ":" + [...g.querySelectorAll(".parked-row")].map((r) => r.querySelector(".name").textContent).join("+")) : null,
    archivedRows: sec ? [...sec.querySelectorAll(".archived-row")].map((r) => r.querySelector(".name").textContent + "|" + r.querySelector(".chip").textContent + "|" + r.closest(".pk-grp").querySelector(".proj-name").textContent) : null,
    link: sec ? (sec.querySelector(".pk-arch") || {}).textContent || "" : "",
    open: !!body && !body.hidden && body.getBoundingClientRect().height > 0,
    head: sec ? sec.querySelector(".proj-head").textContent.replace(/\s+/g, " ").trim() : "",
    empty: (document.querySelector("#agents .empty")?.textContent || "").replace(/\s+/g, " ").trim(),
    saved: localStorage.getItem("comebye-collapsed-projects"),
    scroll: document.documentElement.scrollWidth > innerWidth,
  };
});

for (const dark of [false, true]) {
  const scheme = dark ? "dark" : "light";
  for (const w of [390, 1280]) {
    await check(`${scheme} @${w}: a query that matches only a closed agent lists it, and the empty state says so`, async () => {
      const { browser, page, errs } = await open(w, dark);
      try {
        let v = await view(page);
        if (v.closed.length !== 3 || !/Recently closed 3$/.test(v.head)) throw new Error("before: " + JSON.stringify(v));
        await type(page, "netpol");
        v = await view(page);
        if (v.running.length) throw new Error("running rows " + v.running);
        if (v.closed.join() !== "netpol-guard-impl" || !v.open || !/Recently closed 1 match$/.test(v.head)) throw new Error("closed: " + JSON.stringify(v));
        if (!/No running agents match/.test(v.empty) || !/1 closed one does, below\./.test(v.empty)) throw new Error("empty: " + v.empty);
        if (v.scroll) throw new Error("sideways scroll");
        await page.screenshot({ path: `${out}/parkfilter-only-closed-${scheme}-${w}.png` });
        // Through the ledger: the repo and the purpose; and the host, the kind.
        for (const [q, want] of [["egress", "netpol-guard-impl"], ["openshell", "netpol-guard-impl"], ["peerbox", "spike-sandbox"], ["opencode", "spike-sandbox"]]) {
          await type(page, q);
          v = await view(page);
          if (v.closed.join() !== want) throw new Error(`${q}: ${JSON.stringify(v.closed)}`);
        }
        await type(page, "zzznothing");
        v = await view(page);
        // Nothing closed matches (the archived one stays out too); the section keeps its "N archived" link.
        if (v.closed.length || v.archivedRows.length || !/0 matches$/.test(v.head) || !/1 archived/.test(v.link) || !/No agents match/.test(v.empty)) throw new Error("no match: " + JSON.stringify(v));
        if (errs.length) throw new Error("page errors: " + errs.join("; "));
      } finally { await browser.close(); }
    });

    await check(`${scheme} @${w}: a query that matches both lists the running and the closed ones; a status tab hides Recently closed`, async () => {
      const { browser, page, errs } = await open(w, dark);
      try {
        await type(page, "api");
        let v = await view(page);
        if (v.running.join() !== "uitest/w0:p1" || v.closed.join() !== "api-gateway-old" || !/Recently closed 1 match$/.test(v.head) || v.empty) throw new Error(JSON.stringify(v));
        await type(page, "e"); // every name has an e
        v = await view(page);
        if (v.running.length !== 2 || v.closed.length !== 4 || !/4 matches$/.test(v.head)) throw new Error("e: " + JSON.stringify(v));
        await type(page, "api");
        await page.screenshot({ path: `${out}/parkfilter-both-${scheme}-${w}.png` });
        await page.click('#lf-tabs [data-tab="working"]');
        await settled(page);
        v = await view(page);
        if (v.closed !== null || v.running.join() !== "uitest/w0:p1") throw new Error("working tab: " + JSON.stringify(v));
        await page.click('#lf-tabs [data-tab="done"]'); // nothing running is done and matches: the plain empty state, no closed count
        await settled(page);
        v = await view(page);
        if (v.closed !== null || !/No agents match/.test(v.empty) || /closed/.test(v.empty)) throw new Error("done tab: " + JSON.stringify(v));
        await page.click('#lf-tabs [data-tab="all"]');
        await settled(page);
        v = await view(page);
        if (v.closed.join() !== "api-gateway-old") throw new Error("back to all: " + JSON.stringify(v));
        if (errs.length) throw new Error("page errors: " + errs.join("; "));
      } finally { await browser.close(); }
    });

    await check(`${scheme} @${w}: a search opens a collapsed Recently closed, and clearing it brings the saved state back`, async () => {
      const { browser, page, errs } = await open(w, dark);
      try {
        await page.click(".parked-sec .proj-head"); // the user collapses it
        await settled(page);
        let v = await view(page);
        const saved = v.saved;
        if (v.open || !/Recently closed/.test(saved || "")) throw new Error("collapse: " + JSON.stringify(v));
        await type(page, "spike");
        v = await view(page);
        if (!v.open || v.closed.join() !== "spike-sandbox" || v.saved !== saved) throw new Error("search: " + JSON.stringify(v));
        // Closing it during the search lasts for that search only.
        await page.click(".parked-sec .proj-head");
        await settled(page);
        v = await view(page);
        if (v.open || v.saved !== saved) throw new Error("closed for the search: " + JSON.stringify(v));
        await type(page, "sandbox");
        v = await view(page);
        if (!v.open) throw new Error("a new search opens it again: " + JSON.stringify(v));
        await type(page, "");
        v = await view(page);
        if (v.open || v.saved !== saved || v.closed.length !== 3 || !/Recently closed 3$/.test(v.head)) throw new Error("cleared: " + JSON.stringify(v));
        await page.screenshot({ path: `${out}/parkfilter-restored-${scheme}-${w}.png` });
        // And the other way: open stays open.
        await page.click(".parked-sec .proj-head");
        await settled(page);
        await type(page, "spike"); await type(page, "");
        v = await view(page);
        if (!v.open || /Recently closed/.test(v.saved || "")) throw new Error("open kept: " + JSON.stringify(v));
        if (errs.length) throw new Error("page errors: " + errs.join("; "));
      } finally { await browser.close(); }
    });

    await check(`${scheme} @${w}: Recently closed is grouped by project, newest project first, and an archived session is not listed without a search`, async () => {
      const { browser, page, errs } = await open(w, dark);
      try {
        const v = await view(page);
        const want = "openshell:1:netpol-guard-impl,proj:2:api-gateway-old+spike-sandbox";
        if (v.groups.join() !== want) throw new Error("groups " + JSON.stringify(v.groups));
        if (v.archivedRows.length || v.closed.includes("research-shed-heater") || !/1 archived/.test(v.link)) throw new Error("empty box: " + JSON.stringify(v));
        if (v.scroll) throw new Error("sideways scroll");
        // A group folds on its own key, apart from the running list's group of the same name and from the section.
        await page.click('.parked-sec .pk-head[aria-expanded="true"]');
        await settled(page);
        const f = await page.evaluate(() => ({ open: [...document.querySelectorAll(".parked-sec .pk-head")].map((b) => b.getAttribute("aria-expanded")), saved: localStorage.getItem("comebye-collapsed-projects") }));
        if (f.open.join() !== "false,true" || /^\["openshell"/.test(f.saved || "") || !/closed/.test(f.saved || "")) throw new Error("fold " + JSON.stringify(f));
        await page.screenshot({ path: `${out}/parkfilter-grouped-${scheme}-${w}.png` });
        if (errs.length) throw new Error("page errors: " + errs.join("; "));
      } finally { await browser.close(); }
    });

    await check(`${scheme} @${w}: one word of an archived session's name, or its project's name, finds it in Recently closed, marked archived; a tap leads to Archived`, async () => {
      const { browser, page, errs } = await open(w, dark);
      try {
        for (const q of ["heater", "workshop", "research heater"]) {
          await type(page, q);
          const v = await view(page);
          if (v.archivedRows.join() !== "research-shed-heater|archived|workshop" || v.groups.join() !== "workshop:1:research-shed-heater" || !/Recently closed 1 match$/.test(v.head) || !v.open)
            throw new Error(q + ": " + JSON.stringify(v));
          if (!/No running agents match/.test(v.empty) || !/1 closed one does/.test(v.empty)) throw new Error(q + " empty: " + v.empty);
          if (!/1 archived/.test(v.link) || v.scroll) throw new Error(q + ": " + JSON.stringify(v));
        }
        // The project's name finds a parked session too: openshell is netpol-guard-impl's repo in its handoff.
        await type(page, "openshell");
        let v = await view(page);
        if (v.closed.join() !== "netpol-guard-impl" || v.archivedRows.length) throw new Error("openshell: " + JSON.stringify(v));
        await type(page, "heater");
        await page.screenshot({ path: `${out}/parkfilter-archived-${scheme}-${w}.png` });
        await page.click(".parked-sec .archived-row");
        await page.waitForSelector("#archived:not([hidden])");
        const g = await page.evaluate(() => ({ hash: location.hash, q: document.querySelector("#ar-q").value }));
        if (g.hash !== "#/archived" || g.q !== "research-shed-heater") throw new Error("tap: " + JSON.stringify(g));
        if (errs.length) throw new Error("page errors: " + errs.join("; "));
      } finally { await browser.close(); }
    });

    await check(`${scheme} @${w}: Ctrl/⌘+K finds parked and archived sessions in a Closed group below the live agents, only once something is typed`, async () => {
      const { browser, page, errs } = await open(w, dark);
      try {
        const pal = () => page.evaluate(() => ({ secs: [...document.querySelectorAll("#pal-list .pal-sec")].map((e) => e.textContent),
          items: [...document.querySelectorAll("#pal-list .pal-it")].map((e) => e.querySelector(".pal-main").textContent + "|" + e.querySelector(".pal-meta")?.textContent) }));
        await page.keyboard.press("Control+k");
        await page.waitForSelector("#palette:not([hidden])");
        let v = await pal();
        if (v.secs.includes("Closed")) throw new Error("empty palette: " + JSON.stringify(v));
        for (const [q, want] of [["spike", "spike-sandbox|proj · closed"], ["heater", "research-shed-heater|workshop · archived"], ["workshop", "research-shed-heater|workshop · archived"]]) {
          await page.fill("#pal-q", q);
          v = await pal();
          if (v.secs[v.secs.length - 1] !== "Closed" || !v.items.includes(want)) throw new Error(q + ": " + JSON.stringify(v));
        }
        await page.fill("#pal-q", "api"); // a live agent and a closed one: the live agent is above
        v = await pal();
        const ia = v.items.findIndex((x) => /^api-server/.test(x)), ic = v.items.findIndex((x) => /^api-gateway-old/.test(x));
        if (ia < 0 || ic < ia) throw new Error("api: " + JSON.stringify(v));
        await page.screenshot({ path: `${out}/parkfilter-palette-${scheme}-${w}.png` });
        // Enter on a parked one opens its sheet (Resume), on an archived one the Archived screen.
        await page.fill("#pal-q", "gateway");
        await page.keyboard.press("Enter");
        await page.waitForSelector("#pk:not([hidden])");
        const n = await page.evaluate(() => document.querySelector("#pk-name").textContent);
        if (n !== "api-gateway-old") throw new Error("sheet " + n);
        await page.click("#pk-close");
        await page.waitForFunction(() => document.querySelector("#pk").hidden);
        await page.keyboard.press("Control+k");
        await page.fill("#pal-q", "heater"); // a to-do's text may match too and rank first: choose the closed row
        await page.click('#pal-list .pal-it:has-text("research-shed-heater")');
        await page.waitForSelector("#archived:not([hidden])");
        const q = await page.evaluate(() => document.querySelector("#ar-q").value);
        if (q !== "research-shed-heater") throw new Error("archived screen search " + q);
        if (errs.length) throw new Error("page errors: " + errs.join("; "));
      } finally { await browser.close(); }
    });
  }
}
const bad = results.filter((r) => !r).length;
console.log(`parkfilter: ${results.length - bad}/${results.length} passed`);
process.exit(bad ? 1 : 0);
