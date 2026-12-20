// The hub's activity summaries on Status (web/app/summaries.js): the muted "hub summary" line on an agent's card, under
// the worker's own note, and the "Last hour" section after Needs you. They are hints from a model: never a state, a
// count or a colour, always escaped, and nothing at all while the feature is off.
//
//   node summaries.mjs BASE OUT_DIR       (env: SCHEME)
//
// The answers of GET /api/summaries, /api/settings and /api/board are laid over in the browser, and the agents and the
// ledger are edited in the page the way the hub would send them, so every state is there at once. Everything is made up.
import { launch, clickStable } from "./lib.mjs";

const [base, out] = process.argv.slice(2);
const dark = process.env.SCHEME !== "light", scheme = dark ? "dark" : "light";
const results = [];
async function check(name, fn) {
  if (process.env.ONLY && !new RegExp(process.env.ONLY).test(name)) return;
  try { await fn(); results.push(true); console.log("ok   " + name); }
  catch (e) { results.push(false); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}
const same = (got, want, what) => { if (JSON.stringify(got) !== JSON.stringify(want)) throw new Error(`${what}: ${JSON.stringify(got)}, want ${JSON.stringify(want)}`); };

const ago = (m) => new Date(Date.now() - m * 60000).toISOString();
const LONG = "averyveryverylongunbrokenword".repeat(6);
const HTML = `<img src=x onerror="window.__pwned=1"><b>bold</b> **stars** [a link](http://example.com/) ${LONG}`;
// pane, name, the agent's real status, its project, and its ledger entry's status and age in minutes ("" : none, so no card).
const FLEET = [
  ["fx81:p1", "api-retry", "working", "shop-api", "running", 180],
  ["fx82:p1", "docs-sweep", "working", "handbook", "running", 240],
  ["fx83:p1", "cache-layer", "blocked", "shop-api", "running", 90],
  ["fx84:p1", "schema-check", "idle", "shop-api", "finished", 300],
  ["fx85:p1", "planner", "idle", "shop-api", "", 0],
  ["fx86:p1", "notes-helper", "working", "handbook", "", 0],
  ["fx87:p1", "quiet-one", "idle", "handbook", "", 0],
  ["fx88:p1", "new-tenant", "working", "handbook", "running", 10],
  ["fx89:p1", "odd-text", "working", "handbook", "running", 120],
];
const SUMS = [
  ["fx81:p1", 4, "Adding a retry with back-off to the payment client", "wrote the failing test first", "none"],
  ["fx81:p1", 21, "Reading the payment client", "found where time-outs are dropped", "none"],
  ["fx81:p1", 38, "Reading the payment client", "Found where time-outs are dropped", "none"],
  ["fx82:p1", 44, "Re-running the same link check on the handbook, with the same failure", "", "stuck"],
  ["fx83:p1", 6, "Comparing two stores for the cache", "measured both with the sample load", "none"],
  ["fx84:p1", 50, "Checked the schema against the live one", "listed three columns nobody reads", "waiting"],
  ["fx85:p1", 8, "Waiting for a choice between two release plans", "handed out two slices", "waiting"],
  ["fx86:p1", 12, "Sorting last week's notes by project", "", "none"],
  ["fx87:p1", 75, "Tidied the reading list", "", "none"],
  ["fx88:p1", 20, "EARLIER TENANT of this pane", "", "none"],
  ["fx89:p1", 3, HTML, HTML, "<i>flag</i>"],
];

// What the laid-over API answers; each check sets what it needs.
const fresh = () => ({ mode: "ok", on: true, state: "running", homelab: { configured: true, failures: 0, down: false }, personal: "homelab", work: "homelab", sums: SUMS, session: (pane) => "s1-" + pane });
let api = fresh(), hits = 0;

async function lay(page, host) {
  await page.route(/\/api\/summaries$/, async (r) => {
    hits++;
    if (api.mode === "404") return r.fulfill({ status: 404, json: { code: "summaries_off", message: "summaries are made on the hub only" } });
    if (api.mode === "500") return r.fulfill({ status: 500, body: "broken" });
    if (api.mode === "junk") return r.fulfill({ json: { summaries: [null, 7, { agent: "x" }, { agent: "y", at: "no", doing: "z" }], status: { on: true } } });
    r.fulfill({ json: { summaries: api.sums.map(([p, m, doing, finished, flag, session]) => ({ agent: host + "/" + p, at: ago(m), doing, finished, flag, model: "homelab", side: "work", session: session || api.session(p) })),
      status: { on: api.on, state: api.on ? api.state : "off", why: "", day_in: 1200, daily_tokens: 3000000, homelab: api.homelab } } });
  });
  await page.route(/\/api\/settings$/, async (r) => {
    if (r.request().method() !== "GET") return r.continue();
    try { const resp = await r.fetch(), j = await resp.json(); await r.fulfill({ response: resp, json: { ...j, summaries: { on: api.on, interval_minutes: 15, call_tokens: 5000, daily_tokens: 3000000, personal: api.personal, work: api.work } } }); } catch {}
  });
  const item = (i, type, extra) => ({ id: "hs-" + FLEET[i][0], type, title: FLEET[i][1], project: FLEET[i][3], state: FLEET[i][4], since: ago(FLEET[i][5]), agent: host + "/" + FLEET[i][0], ...extra });
  const needs = [{ id: "td-1", type: "todo", title: "Which release plan should the planner follow?", project: "shop-api", kind: "decision", state: "open", since: ago(30) },
    item(2, "dialog", { detail: "stuck on a dialog: it needs an answer" })];
  const lanes = [["needs_you", "Needs you", needs], ["running", "Running", [item(0, "handoff"), item(1, "handoff"), item(7, "handoff"), item(8, "handoff")]], ["landing", "Ready to land, or landing", [item(3, "handoff")]]];
  await page.route(/\/api\/board$/, (r) => r.fulfill({ json: { at: ago(0), lanes: lanes.map(([key, name, items]) => ({ key, name, rule: "", count: items.length, items })), loose: {} } }));
}

// In the page: the fleet above in place of the hub's, kept across the live polls.
const SETUP = ([fleet, extra]) => {
  window.loadLedger = async () => {};
  window.setAgents = () => {};
  const back = (m) => new Date(Date.now() - m * 60000).toISOString();
  const host = state.localHost, proto = state.agents[0];
  state.agents = fleet.map(([pane, name, st, project]) => ({ ...proto, host, pane_id: pane, id: host + "/" + pane, name, session: "s1-" + pane, agent_status: st, status_since: back(30), last_active: back(1),
    cwd: "/home/u/code/" + project, worktree: undefined, quiet_since: undefined, background: undefined, blocked_on: undefined, setup: undefined }));
  for (let i = 0; i < extra; i++) state.agents.push({ ...state.agents[5], pane_id: "fy" + i + ":p1", session: "s1-fy" + i + ":p1", id: host + "/fy" + i + ":p1", name: "helper-" + i });
  const entries = fleet.filter((f) => f[4]).map(([pane, name, , project, status, age]) => ({ id: "hs-" + pane, agent_id: host + "/" + pane, agent_name: name, host, repo_name: project, status, created_at: back(age),
    progress: status === "running" ? { text: "Note from " + name + ": the tests come next.", at: back(9) } : undefined }));
  setLedger({ entries, marks: [], roles: {} });
  board.open.add("running"); board.open.add("landing");
  renderList();
};
const REDRAW = () => { for (const el of [$("ps-body"), $("ss-body")]) if (el) el._html = ""; renderStatus(); };
// In the page: what Status shows of the summaries, read in one go.
const READ = (box) => {
  const el = document.querySelector(box), t = (n) => (n ? n.textContent.replace(/\s+/g, " ").trim() : "");
  const line = (n) => n && { text: t(n), tag: t(n.querySelector(".sum-tag")), age: t(n.querySelector(".sum-a")), old: n.classList.contains("old"), color: getComputedStyle(n).color, style: getComputedStyle(n).fontStyle };
  const cards = {};
  for (const li of el.querySelectorAll(".bd-lane:not([data-lane=last_hour]) li")) {
    const s = li.querySelector(".sum-line"), note = li.querySelector(".st-note");
    if (li.querySelector(".bd-n")) cards[t(li.querySelector(".bd-n"))] = { lane: li.closest(".bd-lane").dataset.lane, sum: line(s), note: t(note), n: li.querySelectorAll(".sum-line").length,
      noteFirst: !!(s && note && note.compareDocumentPosition(s) & Node.DOCUMENT_POSITION_FOLLOWING) };
  }
  const hour = el.querySelector(".sum-hour"), groups = {};
  if (hour) for (const g of hour.querySelectorAll(".bd-g")) groups[t(g)] = [...g.nextElementSibling.children].map((li) => ({ name: t(li.querySelector(".sum-open, .bd-n")), project: t(li.querySelector(".sum-p")), line: line(li.querySelector(".sum-line")), more: t(li.querySelector(".sum-more > summary")) }));
  const px = document.createElement("i"); el.append(px);
  const tok = (v) => { px.style.color = `var(--${v})`; return getComputedStyle(px).color; };
  const colors = Object.fromEntries(["muted", "dim", "orange", "red", "yellow", "green", "blue"].map((v) => [v, tok(v)]));
  px.remove();
  return { cards, groups, hour: hour && { open: !!hour.querySelector("details[open]"), head: t(hour.querySelector("summary")), notes: [...hour.querySelectorAll(".sum-note")].map(t), h: hour.getBoundingClientRect().height },
    order: [...el.querySelector(".bd").children].map((c) => c.dataset.lane || c.className), colors,
    sum: t(el.querySelector(".st-sum")), needs: t(el.querySelector('.bd-lane[data-lane="needs_you"] .bd-chip')), todo: t(document.querySelector("#todo .count, #btn-todo .badge")),
    sideways: document.documentElement.scrollWidth > innerWidth || [el, ...el.querySelectorAll(".bd-lane, .sum-hour, li")].some((e) => e.scrollWidth > e.clientWidth + 1) };
};

for (const width of [390, 1280]) {
  const desk = width > 500, box = desk ? "#ps-body" : "#ss-body", tag = `summaries at ${width}px`;
  const { browser, page } = await launch({ width, height: desk ? 900 : 844, dark });
  const errs = [];
  page.on("pageerror", (e) => errs.push(e.message));
  // show: Status with the API as api says, once the read it asks for has been answered and drawn.
  const show = async (over = {}, extra = 0) => {
    api = { ...fresh(), ...over };
    await page.evaluate(SETUP, [FLEET, extra]);
    const n = hits;
    await page.evaluate(() => { sums.none = false; sumsSoon(); });
    for (const end = Date.now() + 15000; hits === n; await new Promise((r) => setTimeout(r, 50))) if (Date.now() > end) throw new Error("Status did not read /api/summaries");
    await page.waitForFunction(() => !sums.inflight && board.data && board.data.lanes.some((l) => l.items.some((i) => i.title === "api-retry")), null, { timeout: 15000 });
    await page.evaluate(REDRAW);
  };
  const read = () => page.evaluate(READ, box);
  const unfold = async () => {
    if (!(await page.evaluate((b) => document.querySelector(b + ' [data-lane="last_hour"]').open, box))) await clickStable(page, `${box} [data-lane="last_hour"] > summary`);
    await page.waitForFunction((b) => document.querySelector(b + ' [data-lane="last_hour"]').open && board.open.has("last_hour"), box, { timeout: 5000 });
  };
  await page.goto(base + "/", { waitUntil: "load" });
  await page.waitForFunction(() => state.agents.length > 0 && ledger.on === true, null, { timeout: 15000 });
  await lay(page, await page.evaluate(() => state.localHost));
  await page.evaluate(() => loadBoard()); // the app may have read the hub's own board before it was laid over, and keeps it for 20 s
  await page.evaluate(() => { location.hash = "#/status"; });
  await page.waitForSelector(box + " .st", { timeout: 15000 });

  let offView;
  await check(`${tag}: off, a 404, an error and a malformed answer draw nothing, and Status still works`, async () => {
    for (const over of [{ on: false }, { mode: "404" }, { mode: "500" }]) {
      await show(over);
      const v = await read();
      if (v.hour || Object.values(v.cards).some((c) => c.sum)) throw new Error(JSON.stringify(over) + " drew " + JSON.stringify(v));
      if (!v.cards["api-retry"] || !/Note from api-retry/.test(v.cards["api-retry"].note)) throw new Error(JSON.stringify(over) + ": no board: " + JSON.stringify(v.cards));
      offView = v;
    }
    await show({ mode: "junk" });
    const v = await read();
    if (!v.hour || Object.keys(v.groups).length || !v.cards["api-retry"]) throw new Error("junk: " + JSON.stringify(v));
  });
  await check(`${tag}: after a 404 it does not ask again at the board's pace`, async () => {
    await show({ mode: "404" });
    const n = hits;
    await page.evaluate(() => { sums.at = Date.now() - 60000; sumsSoon(); renderStatus(); });
    same(await page.evaluate(() => sums.inflight), false, "reading");
    same(hits, n, "reads");
  });
  await check(`${tag}: the card shows the newest summary under the worker's note, tagged, with its age`, async () => {
    await show();
    const { cards, colors } = await read(), c = cards["api-retry"];
    same(c.sum && [c.sum.tag, c.n, c.noteFirst], ["hub summary", 1, true], "tag, lines, note first");
    if (!/^hub summary · Adding a retry with back-off to the payment client · finished: wrote the failing test first · [45]m ago$/.test(c.sum.text)) throw new Error(c.sum.text);
    same(c.sum.color, colors.muted, "colour");
    for (const [n, x] of Object.entries(cards)) if (x.sum && (x.sum.tag !== "hub summary" || !/^\d+[smh] ago$/.test(x.sum.age))) throw new Error(n + ": " + JSON.stringify(x.sum));
  });
  await check(`${tag}: stuck and waiting are words in the muted line; no state colour, no to-do, no count`, async () => {
    await show();
    const v = await read();
    if (!/ · looks stuck · /.test(v.cards["docs-sweep"].sum.text)) throw new Error(v.cards["docs-sweep"].sum.text);
    if (!/ · looks like it is waiting on you · /.test(v.cards["schema-check"].sum.text)) throw new Error(v.cards["schema-check"].sum.text);
    const used = await page.evaluate((b) => [...document.querySelectorAll(b + " .sum-line, " + b + " .sum-line *")].map((e) => getComputedStyle(e).color), box);
    for (const c of new Set(used)) if (c !== v.colors.muted && c !== v.colors.dim) throw new Error("a summary is drawn in " + c + ": " + JSON.stringify(v.colors));
    if (await page.evaluate((b) => document.querySelectorAll(b + " :is(.sum-line, .sum-note) :is(.chip, .lg-chip, .dot, .bd-chip, .badge)").length, box)) throw new Error("a chip or dot in a summary");
    same([v.sum, v.needs, v.todo], [offView.sum, offView.needs, offView.todo], "the counts, with the summaries off and on");
    same(Object.entries(v.cards).map(([n, c]) => [n, c.lane]), Object.entries(offView.cards).map(([n, c]) => [n, c.lane]), "the lanes");
  });
  await check(`${tag}: a line over 30 minutes old is dimmed on a working agent, not on a stopped one`, async () => {
    await show(); await unfold();
    const { cards, groups, colors } = await read();
    same([cards["docs-sweep"].sum.old, cards["docs-sweep"].sum.color, cards["docs-sweep"].sum.style], [true, colors.dim, "italic"], "working, 44 min");
    same([cards["schema-check"].sum.old, cards["schema-check"].sum.color], [false, colors.muted], "stopped, 50 min");
    same(cards["api-retry"].sum.old, false, "working, 4 min");
    same(groups.Running.find((r) => r.name === "docs-sweep").line.old, true, "in the section");
    if (colors.dim === colors.muted) throw new Error("--dim is --muted");
  });
  await check(`${tag}: Last hour comes after Needs you, folded, and groups every summarised agent by its real state`, async () => {
    await page.evaluate(() => board.open.delete("last_hour"));
    await show();
    let v = await read();
    same(v.order.slice(0, 3), ["needs_you", "sum-hour", "bd-bar"], "the order");
    same(v.hour.open, false, "open");
    if (!/^7\s?Last hour\s?1 needs input · 4 running · 2 stopped$/.test(v.hour.head)) throw new Error("head: " + v.hour.head);
    await unfold();
    v = await read();
    same(Object.fromEntries(Object.entries(v.groups).map(([g, rows]) => [g, rows.map((r) => r.name).sort()])),
      { "Needs input": ["cache-layer"], Running: ["api-retry", "docs-sweep", "notes-helper", "odd-text"], Stopped: ["planner", "schema-check"] }, "groups");
    for (const r of Object.values(v.groups).flat()) if (r.line.tag !== "hub summary" || !/ ago$/.test(r.line.age) || !r.project) throw new Error(JSON.stringify(r));
    // planner has no card, quiet-one's is over an hour old, new-tenant's was made before its handoff began.
    if (v.cards.planner || v.cards["notes-helper"]) throw new Error("a card for an agent with none");
    if (v.cards["new-tenant"].sum) throw new Error("an earlier agent's line on new-tenant: " + v.cards["new-tenant"].sum.text);
    same(v.cards["cache-layer"].lane, "needs_you", "the blocked agent's lane");
  });
  await check(`${tag}: a session cleared in place takes its lines away at once, and the new session's line shows`, async () => {
    await show(); await unfold();
    const rows = (v) => Object.values(v.groups).flat().map((r) => r.name);
    let v = await read();
    if (!v.cards["api-retry"].sum || !rows(v).includes("api-retry") || !rows(v).includes("planner")) throw new Error("before: " + JSON.stringify(v));
    // The hub's next agents event says both have a new session: no read of the summaries is needed.
    const n = hits;
    await page.evaluate(() => {
      for (const a of state.agents) if (a.name === "api-retry" || a.name === "planner") a.session = "s2-" + a.pane_id;
      renderList();
    });
    await page.waitForFunction((b) => !document.querySelector(b + ' .sum-open[data-agent$="/fx81:p1"]'), box, { timeout: 5000 });
    same(hits, n, "reads");
    v = await read();
    same([v.cards["api-retry"].sum, v.cards["api-retry"].note.startsWith("Note from api-retry")], [null, true], "the cleared agent's line, its own note");
    same(rows(v).sort(), ["cache-layer", "docs-sweep", "notes-helper", "odd-text", "schema-check"], "Last hour");
    if (!v.cards["docs-sweep"].sum) throw new Error("another agent lost its line");
    await page.screenshot({ path: `${out}/summaries-cleared-${width}-${scheme}.png` });
    // The new session is summarised: its line alone, and nothing of the old one under "Finished earlier".
    api = { ...fresh(), sums: [["fx81:p1", 0, "Writing the release notes", "", "none", "s2-fx81:p1"], ...SUMS] };
    await page.evaluate(() => changed("summaries"));
    await page.waitForFunction((b) => document.querySelector(b + ' .sum-open[data-agent$="/fx81:p1"]'), box, { timeout: 10000 });
    v = await read();
    if (!/Writing the release notes/.test(v.cards["api-retry"].sum.text)) throw new Error(v.cards["api-retry"].sum.text);
    same(v.groups.Running.find((r) => r.name === "api-retry").more, "", "finished earlier");
  });
  await check(`${tag}: where a session is not known, on either side, the line stays`, async () => {
    await show({ session: () => undefined });
    if (!(await read()).cards["api-retry"].sum) throw new Error("an older hub's summary is gone");
    await show();
    await page.evaluate(() => { for (const a of state.agents) delete a.session; });
    await page.evaluate(REDRAW);
    if (!(await read()).cards["api-retry"].sum) throw new Error("an agent that reports no session lost its line");
  });
  await check(`${tag}: a blocked agent stays under Needs input whatever its flag says`, async () => {
    for (const flag of ["none", "stuck", "waiting"]) {
      await show({ sums: SUMS.map((s) => (s[0] === "fx83:p1" || s[0] === "fx86:p1" ? [...s.slice(0, 4), flag] : s)) });
      const v = await read();
      same([v.groups["Needs input"].map((r) => r.name), v.cards["cache-layer"].lane], [["cache-layer"], "needs_you"], flag);
      if (!v.groups.Running.some((r) => r.name === "notes-helper")) throw new Error(flag + ": the working agent moved: " + JSON.stringify(v.groups));
    }
  });
  await check(`${tag}: what it finished earlier in the hour is in a disclosure, once, and stays open across a redraw`, async () => {
    await show(); await unfold();
    const row = `${box} .sum-hour details[data-id$="/fx81:p1"]`;
    same((await read()).groups.Running.find((r) => r.name === "api-retry").more, "Finished earlier · 1", "the disclosure");
    await clickStable(page, row + " > summary");
    await page.waitForSelector(row + "[open] .sum-line", { timeout: 5000 });
    await page.evaluate(REDRAW);
    const t = await page.evaluate((q) => { const d = document.querySelector(q); return [d.open, [...d.querySelectorAll(".sum-line")].map((n) => n.textContent.replace(/\s+/g, " "))]; }, row);
    if (!t[0] || t[1].length !== 1 || !/^found where time-outs are dropped · 2\dm ago$/.test(t[1][0])) throw new Error(JSON.stringify(t));
  });
  if (!desk) await check(`${tag}: the names and the disclosures are 44 px to a finger`, async () => {
    await show(); await unfold();
    const small = await page.evaluate((b) => [...document.querySelectorAll(b + " .sum-hour :is(.sum-open, summary)")].map((e) => [e.textContent, e.getBoundingClientRect()]).filter(([, r]) => r.width < 44 || r.height < 44).map(([t, r]) => `${t} ${r.width}x${r.height}`), box);
    same(small, [], "too small");
  });
  await check(`${tag}: HTML, Markdown and links in a summary show as text, and a long word does not scroll sideways`, async () => {
    await show(); await unfold();
    const g = await page.evaluate((b) => {
      const ls = [...document.querySelectorAll(b + " .sum-line")].filter((l) => l.textContent.includes("onerror"));
      return { n: ls.length, text: ls.every((l) => l.querySelector(".sum-t").textContent.startsWith('<img src=x onerror="window.__pwned=1"><b>bold</b> **stars** [a link](http://example.com/)')),
        bad: ls.reduce((n, l) => n + l.querySelectorAll("img, b, i, a, strong, script").length, 0), flag: ls.some((l) => l.textContent.includes("flag")), pwned: window.__pwned };
    }, box);
    same(g, { n: 2, text: true, bad: 0, flag: false }, "the odd text");
    if ((await read()).sideways) throw new Error("it scrolls sideways");
  });
  await check(`${tag}: the gaps are said, also while folded`, async () => {
    const notes = async (over) => { await show(over); return (await read()).hour.notes; };
    await page.evaluate(() => board.open.delete("last_hour"));
    same(await notes({}), [], "all well");
    same(await notes({ work: "none" }), ["not summarised: work"], "work none");
    same(await notes({ work: "haiku" }), ["not summarised: work"], "work haiku");
    same(await notes({ personal: "none" }), ["not summarised: personal"], "personal none");
    same(await notes({ personal: "haiku" }), [], "personal haiku");
    same(await notes({ homelab: { configured: true, failures: 3, down: true } }), ["The homelab model is not answering: Haiku stands in for personal agents, work agents wait."], "down");
    same(await notes({ homelab: { configured: false, failures: 0, down: false }, personal: "haiku" }), ["No homelab model is set up on the hub: work agents are not summarised."], "none set up");
    same(await notes({ state: "capped" }), ["Today's token cap is reached: no new summaries until midnight."], "capped");
    same(await notes({ sums: [] }), ["Last hour · no summaries yet."], "nothing yet");
    same(await notes({ sums: SUMS.filter((s) => s[1] > 60) }), ["Last hour · no agent was summarised in the last hour."], "nothing this hour");
  });
  await check(`${tag}: with 35 agents the board below stays in reach`, async () => {
    await page.evaluate(() => board.open.delete("last_hour"));
    const many = Array.from({ length: 28 }, (_, i) => ["fy" + i + ":p1", 5, "Sorting a batch of made-up notes", "", "none"]);
    await show({ sums: [...SUMS, ...many], work: "none" }, 28);
    const v = await read();
    if (!/^35/.test(v.hour.head) || v.hour.h > 120) throw new Error(JSON.stringify(v.hour));
    if (v.sideways) throw new Error("it scrolls sideways");
    await page.evaluate((b) => { document.querySelector(b).scrollTop = 0; }, box);
    const y = await page.evaluate((b) => document.querySelector(b + " .bd-bar").getBoundingClientRect().top, box);
    if (y > (desk ? 900 : 844)) throw new Error("the board starts at " + y);
  });
  await check(`${tag}: new summaries show on the hub's word, and switching off takes both away`, async () => {
    await show({ sums: [] });
    api = fresh();
    await page.evaluate(() => changed("summaries"));
    await page.waitForFunction((b) => document.querySelectorAll(b + " .sum-line").length > 0 && document.querySelector(b + " .sum-hour details"), box, { timeout: 10000 });
    api = { ...fresh(), on: false };
    await page.evaluate(() => changed("summaries"));
    await page.waitForFunction((b) => !document.querySelector(b + " .sum-line") && !document.querySelector(b + " .sum-hour") && document.querySelector(b + " .bd-lane"), box, { timeout: 10000 });
  });
  await check(`${tag}: nothing of a summary is kept on the device`, async () => {
    await show();
    await page.evaluate(() => cacheFlush(true));
    const kept = await page.evaluate(async () => {
      const db = await new Promise((res) => { const q = indexedDB.open("comebye-cache"); q.onsuccess = () => res(q.result); q.onerror = () => res(null); });
      const rows = db && db.objectStoreNames.contains("src") ? await new Promise((res) => { const g = db.transaction("src").objectStore("src").getAll(); g.onsuccess = () => res(g.result); g.onerror = () => res([]); }) : [];
      db?.close();
      return JSON.stringify(rows) + JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage });
    });
    if (kept.includes("back-off to the payment client") || kept.includes("Comparing two stores")) throw new Error("a summary is in the device's storage");
  });
  // The pictures: the top of Status with the section open, its gap, and the cards below. No odd text in them, and nothing held.
  const still = async () => { await page.mouse.move(1, 1); await page.waitForFunction(() => !document.querySelector(".is-pressed, .is-released"), null, { timeout: 5000 }); };
  await show({ sums: SUMS.filter((s) => s[0] !== "fx89:p1"), work: "none" });
  await unfold();
  await page.evaluate((b) => { document.querySelector(b).scrollTop = 0; document.querySelector(b + " .sum-hour").scrollIntoView({ block: desktopMQ.matches ? "nearest" : "start" }); }, box);
  await still();
  await page.screenshot({ path: `${out}/summaries-hour-${width}-${scheme}.png` });
  await page.evaluate((b) => { board.open.delete("last_hour"); for (const el of [$("ps-body"), $("ss-body")]) if (el) el._html = ""; renderStatus(); document.querySelector(b).scrollTop = 0; }, box);
  await page.waitForFunction((b) => !document.querySelector(b + ' [data-lane="last_hour"]').open, box, { timeout: 5000 });
  await still();
  await page.screenshot({ path: `${out}/summaries-cards-${width}-${scheme}.png` });

  await check(`${tag}: the agent's name in the section opens it`, async () => {
    // A real agent of this hub (the made-up ones have no session to open).
    await page.reload({ waitUntil: "load" });
    await page.waitForFunction(() => state.agents.length > 0 && ledger.on === true, null, { timeout: 15000 });
    const [id, session] = await page.evaluate(() => [agentId(state.agents[0]), state.agents[0].session]);
    api = { ...fresh(), session: () => session, sums: [[id.split("/").slice(1).join("/"), 2, "Answering a made-up question", "", "none"]] };
    await page.evaluate(() => { location.hash = "#/status"; sumsSoon(); });
    await page.waitForSelector(`${box} .sum-open[data-agent="${id}"]`, { state: "attached", timeout: 15000 });
    await unfold();
    await clickStable(page, `${box} .sum-open[data-agent="${id}"]`);
    await page.waitForFunction((x) => state.selected === x && document.querySelector("#detail").style.display === "flex", id, { timeout: 5000 });
  });
  await check(`${tag}: no page errors`, async () => same(errs, [], "errors"));
  await browser.close();
}
const bad = results.filter((ok) => !ok).length;
console.log(`summaries: ${results.length - bad}/${results.length} passed`);
process.exit(bad ? 1 : 0);
