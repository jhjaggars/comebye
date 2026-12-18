// Settings in the side panel (#148 slice 1): the panel beside an agent's chat has a fifth tab, Settings, drawn by the
// Settings screen's own code (renderSettings) into #sp-sx. Like Status it has no URL of its own and is not about one
// agent: the agent's route stays, it carries to the next agent's panel (desktop), and each agent remembers it, so a
// reload puts it up again. Only one place holds its markup at a time, so the sx-* ids stay unique. A passkey is added
// from the panel with Chrome's virtual authenticator (as passkeys.mjs does), so the real navigator.credentials and the
// hub's checks run. Esc in the rename field cancels the rename and the panel stays; a second Esc closes it. At 390 the
// tab strip scrolls sideways inside itself with the Diff and Pages badges showing, and the × stays clear of it.
// Slice 2, the way in: the Settings screen's "Beside <agent>'s chat" (opened from an agent; absent with none) goes back to
// that agent with the panel on Settings, replacing #/settings (history.length unchanged); the palette's "Settings beside
// the chat" opens the tab, and the panel bar's Full screen goes to #/settings.
// Slice 3, Appearance: in the panel the Reading width strip measures the chat beside it (#detail > main), follows the
// divider, and the preview card is left out (the real chat is right there).
//
//   (a part of paneljourney.mjs) settingssplit BASE OUT_DIR    (env: PANEL_HOME, COMEBYE_BIN, COMEBYE_STATE_DIR, SCHEME, WIDTHS)
//
// WebAuthn needs a registrable host name: the page is opened as localhost (the hub allows that under -test-mode).
import { launch } from "./lib.mjs";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";

export async function run(process) {
const [rawBase, out] = process.argv.slice(2);
const base = rawBase.replace("127.0.0.1", "localhost");
const home = process.env.PANEL_HOME, bin = process.env.COMEBYE_BIN, stateDir = process.env.COMEBYE_STATE_DIR;
if (!home || !bin || !stateDir) { console.error("settingssplit.mjs: set PANEL_HOME, COMEBYE_BIN and COMEBYE_STATE_DIR"); process.exit(2); }
fs.mkdirSync(out, { recursive: true });
const dark = process.env.SCHEME !== "light";
const tag0 = dark ? "dark" : "light";
const wt = path.join(home, ".worktrees", "proj", "feat");
const live = (await (await fetch(base + "/api/agents")).json()).agents.filter((a) => a.pane_id);
const A = live.find((a) => a.pane_id === "fx7:p1"), B = live.find((a) => a.pane_id !== "fx7:p1");
if (!A || !B) { console.error("settingssplit.mjs: the server needs the \"panel\" agent (fx7:p1) and another"); process.exit(2); }
const route = (a) => "#/agent/" + a.pane_id;

const work = fs.mkdtempSync(path.join(os.tmpdir(), "settingssplit-ui-"));
// publish runs `comebye publish` as the panel agent, so its Pages tab has a badge.
const publish = (title) => {
  const f = path.join(work, "p.html");
  fs.writeFileSync(f, `<!doctype html><title>${title}</title><h1>${title}</h1>`);
  const env = { PATH: "/usr/bin:/bin", HOME: work, COMEBYE_URL: base, COMEBYE_STATE_DIR: stateDir, HERDR_PANE_ID: A.pane_id };
  return execFileSync(bin, ["publish", f, "--title", title], { env, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).match(/pg_[0-9a-f]{10}/)[0];
};
const listKeys = async () => (await fetch(base + "/api/passkeys").then((r) => r.json()));
const dropKeys = async () => { const l = await listKeys(); for (const k of l.passkeys || []) await fetch(base + "/api/passkeys/" + k.id, { method: "DELETE", headers: { "X-Comebye-Csrf": l.csrf } }); };
const addAuth = (cdp) => cdp.send("WebAuthn.addVirtualAuthenticator", { options: {
  protocol: "ctap2", ctap2Version: "ctap2_1", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true,
  automaticPresenceSimulation: true, hasPrf: true } });

// Polls a page function with evaluate: waitForFunction compiles its predicate with eval, which the app's CSP can refuse.
async function until(page, fn, arg, opts = {}) {
  const end = Date.now() + (opts.timeout || 8000);
  for (;;) {
    if (await page.evaluate(fn, arg)) return;
    if (Date.now() > end) throw new Error((opts.what || "timed out waiting for ") + String(fn).slice(0, 140));
    await page.waitForTimeout(50);
  }
}
const same = (got, want, what) => { if (JSON.stringify(got) !== JSON.stringify(want)) throw new Error(`${what}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`); };
const results = [];
async function check(name, fn) {
  try { await fn(); results.push({ name, ok: true }); console.log("ok   " + name); }
  catch (e) { results.push({ name, ok: false }); console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}

const changed = path.join(wt, "settingssplit-note.md");
// Run alone (PARTS=settingssplit) the sidepanel part has not made the checkout yet: make a minimal one.
if (!fs.existsSync(path.join(wt, ".git"))) {
  fs.mkdirSync(wt, { recursive: true });
  const git = (...a) => execFileSync("git", ["-C", wt, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", ...a], { stdio: "pipe" });
  git("init", "-q", "-b", "main");
  fs.writeFileSync(path.join(wt, "README.md"), "# proj\n");
  git("add", "."); git("commit", "-q", "-m", "base");
}
let pageId = "";
try {
  for (const width of (process.env.WIDTHS || "1280,390").split(",").map(Number)) {
    const phone = width < 500, tag = `${width}px ${tag0}`;
    await dropKeys();
    // A change in the panel agent's checkout and a Page it published: the Diff and Pages tabs carry their badges.
    fs.writeFileSync(changed, "# A note\n\nSo the Diff tab has a count.\n");
    if (!pageId) pageId = publish("Settings split badge");
    const { browser, ctx, page } = await launch({ width, height: phone ? 844 : 800, dark, bypassCSP: false });
    page.setDefaultTimeout(8000);
    const errs = [];
    page.on("pageerror", (e) => errs.push(String(e)));
    const cdp = await ctx.newCDPSession(page);
    await cdp.send("WebAuthn.enable");
    await addAuth(cdp);
    const shot = (n) => page.screenshot({ path: `${out}/settingssplit-${n}-${width}-${tag0}.png` }).catch(() => {});
    const panel = () => page.evaluate(() => ({
      open: !!document.querySelector("#detail.sp-open"),
      tab: document.querySelector("#sp .sp-tab[aria-selected=true]")?.dataset.tab || "",
      sx: !!document.querySelector("#sp-sx #sx-name, #sp-sx .sx-card"),
      names: document.querySelectorAll("#sx-name").length,
      hash: decodeURIComponent(location.hash),
    }));
    // Every id in the document once: the panel's Settings and the full screen's never both hold the sx-* ids.
    const dupIds = () => page.evaluate(() => { const seen = new Set(), dup = []; for (const e of document.querySelectorAll("[id]")) { if (seen.has(e.id)) dup.push(e.id); seen.add(e.id); } return dup; });
    const loaded = () => until(page, () => { const h = document.querySelector("#sp-sx"); return !!h && /Passkeys/.test(h.innerText) && !/Loading…/.test(h.innerText); }, null, { what: "Settings never loaded in the panel: " });
    const openAgent = async (a) => {
      await page.goto("about:blank");
      await page.goto(base + "/" + route(a), { waitUntil: "load" });
      await page.waitForSelector("#sp-btn", { state: "visible", timeout: 15000 });
    };
    try {
      await page.goto(base + "/", { waitUntil: "load" });
      await page.evaluate(() => { try { for (const k of Object.keys(localStorage)) if (k.startsWith("cb.sp.")) localStorage.removeItem(k); } catch {} });

      await check(`${tag}: the panel's fifth tab is Settings, drawn beside the chat; the agent's route stays and the ids are unique`, async () => {
        await openAgent(A);
        same((await page.locator("#sp .sp-tab:not([hidden])").allInnerTexts()).map((t) => t.trim().replace(/\d+$/, "")), ["Doc", "Diff", "Status", "Pages", "Settings"], "tabs");
        await page.click("#sp-btn");
        await page.click("#sp-tab-settings");
        await loaded();
        const p = await panel();
        same([p.open, p.tab, p.sx, p.names, p.hash], [true, "settings", true, 1, route(A)], "open on Settings");
        same(await dupIds(), [], "ids in the document more than once");
        if (!(await page.locator("#prompt-text").count())) throw new Error("the chat's prompt box is gone");
        // The field cards keep the screen's card style (the CSS once scoped to #sx-body), and nothing scrolls sideways.
        const g = await page.evaluate(() => {
          const f = document.querySelector("#sp-sx .sx-field:has(> .sx-lbl)"), cs = f && getComputedStyle(f), b = document.querySelector("#sp-body");
          return { radius: cs ? cs.borderTopLeftRadius : "", border: cs ? cs.borderTopStyle : "", over: document.documentElement.scrollWidth - innerWidth, body: b.scrollWidth - b.clientWidth, flat: document.documentElement.dataset.depth === "flat" };
        });
        if (!g.flat) same([g.radius, g.border], ["12px", "solid"], "a field card's style in the panel");
        same([g.over, g.body], [0, 0], "sideways overflow (page, panel body)");
        await shot("open");
      });

      // Slice 3: the strip measures the real chat (#detail > main), not the Settings pane, and the preview card is left
      // out because the chat is right there. On a desktop the strip also follows the divider.
      await check(`${tag}: the Reading width strip measures the chat beside the panel, and no preview card shows there`, async () => {
        const read = () => page.evaluate(() => {
          const cap = [...document.querySelectorAll("#sp-sx #sx-colstrip .sx-note")].map((e) => e.textContent).join(" ");
          const m = /column is (?:always )?(\d+) px(?: of the (\d+) px)?/.exec(cap) || [];
          return {
            cap, col: +m[1] || 0, pane: m[2] ? +m[2] : 0,
            main: Math.round(document.querySelector("#detail > main").getBoundingClientRect().width),
            prev: document.querySelectorAll("#sp-sx .sx-prev, #sp-sx .sx-prev-wrap").length,
            shown: [...document.querySelectorAll(".sx-prev")].filter((e) => e.getClientRects().length).length,
          };
        });
        const fits = (r, what) => {
          if (!r.col) throw new Error(`${what}: no column in the caption ${JSON.stringify(r.cap)}`);
          if (r.pane) same(r.pane, r.main, `${what}: the caption's pane against the chat's width`);
          else same(r.col, r.main - 20, `${what}: the "always" column against the chat's width less its margin`);
          same([r.prev, r.shown], [0, 0], `${what}: preview cards (in the panel, shown anywhere)`);
        };
        const r0 = await read();
        fits(r0, "as opened");
        if (phone) { await shot("strip"); return; }
        // The divider widens the chat without a window resize: the strip follows in place (the panel is not redrawn,
        // so a mark on a radio survives) and still matches the chat.
        const w0 = await page.evaluate(() => { document.querySelector("#sx-col-default").dataset.mark = "1"; return document.querySelector("#sp-grip").getAttribute("aria-valuenow"); });
        const n = Math.floor((+w0 - 25) / 3); // each key is 3%, down to 25%; as many back restores it exactly
        await page.focus("#sp-grip");
        for (let i = 0; i < n; i++) await page.keyboard.press("ArrowRight");
        // Each key resizes the chat once: wait for the caption to match the chat's final width, not a step on the way.
        await until(page, (m0) => {
          const main = Math.round(document.querySelector("#detail > main").getBoundingClientRect().width);
          const m = /column is (?:always )?(\d+) px(?: of the (\d+) px)?/.exec(document.querySelector("#sp-sx #sx-colstrip")?.textContent || "");
          return main > m0 && !!m && (m[2] ? +m[2] === main : +m[1] === main - 20);
        }, r0.main, { what: "the strip never followed the divider: " });
        const r1 = await read();
        fits(r1, "after the divider");
        if (r1.main <= r0.main) throw new Error(`the chat did not widen with the divider: ${r0.main} → ${r1.main}`);
        same(await page.evaluate(() => document.querySelector("#sx-col-default")?.dataset.mark || ""), "1", "the panel redrawn (the strip alone should be)");
        await shot("strip");
        // Put the divider back where it was.
        await page.focus("#sp-grip");
        for (let i = 0; i < n; i++) await page.keyboard.press("ArrowLeft");
        same(await page.evaluate(() => document.querySelector("#sp-grip").getAttribute("aria-valuenow")), w0, "the divider put back");
      });

      await check(`${tag}: a passkey added from the panel (virtual authenticator) reaches the hub, and a rename saves`, async () => {
        const len0 = await page.evaluate(() => history.length);
        await page.fill("#sp-sx #sx-name", "Panel key");
        await page.click("#sp-sx #sx-add");
        await page.waitForSelector("#sp-sx .sx-card[data-fp]", { timeout: 12000 });
        const l = await listKeys();
        same(l.passkeys.map((k) => k.name), ["Panel key"], "the hub's passkeys");
        await page.locator('#sp-sx .sx-card:has-text("Panel key") [data-sx="rename"]').click();
        await page.fill("#sp-sx #sx-rename", "Panel key renamed");
        await page.keyboard.press("Enter");
        await until(page, () => /Panel key renamed/.test(document.querySelector("#sp-sx")?.innerText || ""));
        same((await listKeys()).passkeys.map((k) => k.name), ["Panel key renamed"], "renamed on the hub");
        const p = await panel();
        same([p.open, p.tab, p.hash], [true, "settings", route(A)], "still in the panel, on the agent's route");
        same(await page.evaluate(() => history.length), len0, "history entries added");
        await shot("passkey");
      });

      await check(`${tag}: Esc in the rename field cancels the rename and the panel stays; a second Esc closes it, focus on the panel button`, async () => {
        await page.locator('#sp-sx .sx-card[data-fp] [data-sx="rename"]').click();
        await page.waitForSelector("#sp-sx #sx-rename");
        same(await page.evaluate(() => document.activeElement?.id), "sx-rename", "focus in the rename field");
        await page.keyboard.type(" (not kept)");
        await page.keyboard.press("Escape");
        same(await page.locator("#sx-rename").count(), 0, "the rename field after Esc");
        const p = await panel();
        same([p.open, p.tab], [true, "settings"], "the panel after the first Esc");
        same(await page.evaluate(() => { const a = document.activeElement; return !!(a && a.closest("#sp-sx") && a.dataset.sx === "rename"); }), true, "focus back on the Rename button");
        same((await listKeys()).passkeys.map((k) => k.name), ["Panel key renamed"], "the name after Esc");
        await page.keyboard.press("Escape");
        same((await panel()).open, false, "the panel after the second Esc");
        same(await page.evaluate(() => document.activeElement?.id), "sp-btn", "focus after closing");
        same(await page.locator("#sp-sx").count(), 0, "Settings markup left in the closed panel");
        await page.click("#sp-btn");
        await loaded();
        same((await panel()).tab, "settings", "the button reopens it on Settings");
      });

      await check(`${tag}: a reload keeps it on Settings; ${phone ? "the sheet stays with its agent" : "the next agent keeps Settings beside it"}`, async () => {
        await page.reload({ waitUntil: "load" });
        await loaded();
        same(await panel(), { open: true, tab: "settings", sx: true, names: 1, hash: route(A) }, "after reload");
        if (phone) await page.click("#back");
        await page.waitForSelector(`#agents .agent[data-id="${B.id}"]`, { state: "visible" });
        await page.click(`#agents .agent[data-id="${B.id}"]`);
        // The hash moves first; the agent view follows it (state.selected, the panel's onAgent).
        await until(page, (id) => state.selected === id, B.id, { what: "the second agent never opened: " });
        same(decodeURIComponent(await page.evaluate(() => location.hash)), route(B), "the second agent's route");
        await page.waitForSelector("#sp-btn", { state: "visible" });
        if (phone) {
          // On a phone the list comes between the two agents: the sheet does not follow; the first agent remembers it.
          same((await panel()).open, false, "the sheet followed through the list");
          same(await page.locator("#sx-name").count(), 0, "Settings markup anywhere");
          await page.click("#back");
          await page.click(`#agents .agent[data-id="${A.id}"]`);
          await until(page, (id) => state.selected === id, A.id, { what: "the first agent never opened again: " });
        }
        await loaded();
        const p = await panel();
        same([p.open, p.tab, p.names, p.hash], [true, "settings", 1, route(phone ? A : B)], phone ? "the first agent's sheet" : "beside the second agent");
        same(await page.evaluate(() => state.selected), phone ? A.id : B.id, "the agent shown");
        same(await dupIds(), [], "ids in the document more than once");
        await shot("carried");
        if (!phone) { await page.goBack(); await until(page, (id) => state.selected === id, A.id, { what: "Back never returned to the first agent: " }); await loaded(); }
      });

      await check(`${tag}: with the Diff and Pages badges showing, the tab strip scrolls inside itself when it must, nothing scrolls sideways and the × stays clear`, async () => {
        await page.click("#sp-tab-diff");
        await until(page, () => !document.querySelector("#sp-n").hidden, null, { timeout: 15000, what: "the Diff badge never showed: " });
        await page.click("#sp-tab-pages");
        await until(page, () => !document.querySelector("#sp-pgn").hidden, null, { timeout: 15000, what: "the Pages badge never showed: " });
        await page.click("#sp-tab-settings");
        await loaded();
        const g = await page.evaluate(() => {
          const tl = document.querySelector("#sp .sp-tl"), x = document.querySelector("#sp .sp-x").getBoundingClientRect(), t = tl.getBoundingClientRect();
          const tabs = [...document.querySelectorAll("#sp .sp-tab:not([hidden])")].map((e) => { const r = e.getBoundingClientRect(); return { id: e.id, h: Math.round(r.height), w: Math.round(r.width), l: r.left, r: r.right }; });
          const sel = document.querySelector("#sp-tab-settings").getBoundingClientRect();
          const b = document.querySelector("#sp-body");
          return { over: document.documentElement.scrollWidth - innerWidth, body: b.scrollWidth - b.clientWidth, scrolls: tl.scrollWidth > tl.clientWidth,
            stripR: t.right, xL: x.left, xR: x.right, xH: Math.round(x.height), xW: Math.round(x.width), vw: innerWidth, tabs, selIn: sel.left >= t.left - 1 && sel.right <= t.right + 1,
            badges: [document.querySelector("#sp-n").textContent, document.querySelector("#sp-pgn").textContent] };
        });
        console.log(`     (strip ${g.scrolls ? "scrolls" : "fits"}; badges ${g.badges.join(", ")}; × ${Math.round(g.xL)}–${Math.round(g.xR)} of ${g.vw})`);
        same([g.over, g.body], [0, 0], "sideways overflow (page, panel body)");
        if (g.stripR > g.xL + 0.5) throw new Error(`the tab strip runs into the ×: strip right ${g.stripR}, × left ${g.xL}`);
        if (g.xR > g.vw + 0.5) throw new Error(`the × is off screen: right ${g.xR} of ${g.vw}`);
        if (Math.min(g.xH, g.xW, ...g.tabs.map((t) => t.h)) < 44) throw new Error("a target under 44 px: " + JSON.stringify(g));
        same(g.selIn, true, "the selected Settings tab is in view in the strip");
        if (phone) {
          // Every tab can be reached: scrolled to, it lies inside the strip and left of the ×.
          for (const t of g.tabs) {
            const r = await page.evaluate((id) => { const tl = document.querySelector("#sp .sp-tl"), e = document.getElementById(id); tl.scrollLeft = e.offsetLeft - tl.offsetLeft - 8; const a = e.getBoundingClientRect(), s = tl.getBoundingClientRect(); return a.left >= s.left - 1 && a.right <= s.right + 1; }, t.id);
            same(r, true, `${t.id} reachable in the strip`);
          }
          await page.click("#sp-tab-doc");
          await page.click("#sp-tab-settings");
          await loaded();
          same(await page.evaluate(() => { const tl = document.querySelector("#sp .sp-tl").getBoundingClientRect(), s = document.querySelector("#sp-tab-settings").getBoundingClientRect(); return s.left >= tl.left - 1 && s.right <= tl.right + 1; }), true, "Settings scrolled into view when picked");
        }
        await shot("badges");
      });

      await check(`${tag}: the full-screen Settings is unchanged and takes the ids (the panel's Settings leaves with the agent)`, async () => {
        // In the app, as the palette or g-key would: the full screen covers the agent view and closes it.
        await page.evaluate(() => { location.hash = "#/settings"; });
        await page.waitForSelector("#settings:not([hidden])");
        await until(page, () => /Panel key renamed/.test(document.querySelector("#sx-view")?.innerText || ""), null, { what: "the full screen never listed the passkey: " });
        same([await page.locator("#sp-sx").count(), await page.locator("#sx-name").count()], [0, 1], "panel hosts, sx-name");
        same(await dupIds(), [], "ids in the document more than once");
        await shot("fullscreen");
        // Leaving it frees the ids for the panel again.
        await page.goBack();
        await until(page, (id) => state.selected === id, A.id, { what: "Back never returned to the agent: " });
        await loaded();
        same([await page.locator("#sx-view #sx-name").count(), await page.locator("#sx-name").count()], [0, 1], "after the full screen: full-screen sx-name, all sx-name");
      });

      // Slice 2, the way in: "Beside <agent>'s chat" on the full-screen Settings, the palette's "Settings beside the chat",
      // and Full screen in the panel's bar.
      const nameA = A.name || A.terminal_title_stripped || A.display_agent || A.agent || A.pane_id;
      // parkPanel: the agent's panel on Doc and closed, so the way in has to put Settings up itself.
      const parkPanel = async () => {
        if (!(await panel()).open) await page.click("#sp-btn");
        await page.click("#sp-tab-doc");
        await page.click("#sp-btn");
        same((await panel()).open, false, "the panel closed before the way in");
        same(await page.locator("#sp-sx").count(), 0, "Settings markup left in the closed panel");
      };

      await check(`${tag}: Beside ${nameA}'s chat on the Settings screen goes back to the agent with Settings beside the chat, replacing #/settings`, async () => {
        await parkPanel();
        await page.evaluate(() => { location.hash = "#/settings"; });
        await page.waitForSelector("#settings:not([hidden])");
        await page.waitForSelector("#sx-beside", { state: "visible" });
        same([await page.locator("#sx-beside").textContent(), await page.locator("#sx-beside").getAttribute("aria-label")], [`Beside ${nameA}'s chat`, `Beside ${nameA}'s chat`], "the button's text and label");
        // Only the name is cut when the bar is narrow: "Beside" and "'s chat" show whole.
        same(await page.evaluate(() => [...document.querySelectorAll("#sx-beside > span:not(#sx-beside-name)")].every((e) => e.scrollWidth <= e.clientWidth + 0.5 && e.getBoundingClientRect().right <= document.querySelector("#sx-beside").getBoundingClientRect().right + 0.5)), true, "the words around the name whole");
        const hb = await page.evaluate(() => { const b = document.querySelector("#sx-beside").getBoundingClientRect(), h = document.querySelector("#settings > header").getBoundingClientRect(); return { h: Math.round(b.height), r: b.right, top: b.top, bot: b.bottom, hTop: h.top, hBot: h.bottom, vw: innerWidth }; });
        if (hb.h < 44) throw new Error("the button is under 44 px: " + JSON.stringify(hb));
        if (hb.r > hb.vw + 0.5 || hb.top < hb.hTop - 0.5 || hb.bot > hb.hBot + 0.5) throw new Error("the button leaves the header: " + JSON.stringify(hb));
        same(await dupIds(), [], "ids in the document more than once (the screen)");
        await shot("beside-button");
        const len0 = await page.evaluate(() => history.length);
        await page.click("#sx-beside");
        await until(page, (id) => state.selected === id, A.id, { what: "the agent never opened: " });
        await loaded();
        const p = await panel();
        same([p.open, p.tab, p.names, p.hash], [true, "settings", 1, route(A)], "back beside the agent's chat");
        same(await page.evaluate(() => history.length), len0, "history entries after Beside the chat");
        same(await page.evaluate(() => document.querySelector("#settings").hidden), true, "the Settings screen hidden");
        same(await page.evaluate(() => document.activeElement?.id), "sp-tab-settings", "focus on the Settings tab");
        same(await page.evaluate(() => document.querySelector("#sx-view").childElementCount), 0, "markup left in the full screen");
        same(await dupIds(), [], "ids in the document more than once (the panel)");
        await until(page, () => !document.getAnimations().some((a) => a.playState === "running" && String(a.effect?.pseudoElement || "").startsWith("::view-transition")), null, { what: "the view transition never ended: " });
        await shot("beside");
        // #/settings was replaced: Back never comes back to the full screen.
        await page.evaluate(() => history.back());
        await page.waitForTimeout(400);
        same(await page.evaluate(() => [location.hash === "#/settings", document.querySelector("#settings").hidden]), [false, true], "#/settings, the screen hidden, after Back");
        if (decodeURIComponent(await page.evaluate(() => location.hash)) !== route(A)) {
          await page.evaluate((h) => { location.hash = h; }, route(A));
          await until(page, (id) => state.selected === id, A.id, { what: "the agent never opened again: " });
        }
      });

      await check(`${tag}: with no agent (Settings opened by itself) the Beside button is absent`, async () => {
        await page.goto("about:blank"); // a goto that only changes the hash would keep the app (and the agent it came from)
        await page.goto(base + "/#/settings", { waitUntil: "load" });
        await page.waitForSelector("#settings:not([hidden])");
        await until(page, () => /Passkeys/.test(document.querySelector("#sx-view")?.innerText || ""), null, { what: "the full screen never drew: " });
        same(await page.locator("#sx-beside").isVisible(), false, "the Beside button on a reload of #/settings");
        if (phone) {
          // From the list, in the app: still no agent to go beside.
          await page.click("#sx-back");
          await page.waitForSelector(`#agents .agent[data-id="${B.id}"]`, { state: "visible" });
          await page.evaluate(() => { location.hash = "#/settings"; });
          await page.waitForSelector("#settings:not([hidden])");
          same(await page.locator("#sx-beside").isVisible(), false, "the Beside button opened from the list");
        }
        await shot("nobeside");
      });

      await check(`${tag}: the palette's "Settings beside the chat" opens it, and the panel's Full screen goes to #/settings and back`, async () => {
        await openAgent(A);
        await loaded().catch(() => {}); // A remembers Settings from the Beside step
        await parkPanel();
        await page.evaluate(() => window.CMDK.open());
        await page.keyboard.type("settings beside");
        const item = page.locator('#palette .pal-it[data-key="k:a-panel-settings"]');
        await item.waitFor({ state: "visible" });
        same((await item.locator(".pal-main").innerText()).trim(), "Settings beside the chat", "the palette entry");
        await item.click();
        await loaded();
        let p = await panel();
        same([p.open, p.tab, p.names, p.hash], [true, "settings", 1, route(A)], "after the palette entry");
        const len0 = await page.evaluate(() => history.length);
        await page.waitForSelector("#sp-sxfull", { state: "visible" });
        await shot("panelbar");
        await page.click("#sp-sxfull");
        await page.waitForSelector("#settings:not([hidden])");
        await until(page, () => /Passkeys/.test(document.querySelector("#sx-view")?.innerText || ""), null, { what: "the full screen never drew: " });
        same([await page.locator("#sp-sx").count(), await page.locator("#sx-name").count()], [0, 1], "panel hosts, sx-name after Full screen");
        same(await dupIds(), [], "ids in the document more than once");
        same(await page.evaluate(() => history.length), len0 + 1, "history entries after Full screen");
        // Opened from the agent, the screen offers the way back beside it.
        await page.waitForSelector("#sx-beside", { state: "visible" });
        await page.click("#sx-beside");
        await until(page, (id) => state.selected === id, A.id, { what: "the agent never opened: " });
        await loaded();
        p = await panel();
        same([p.open, p.tab, p.names, p.hash], [true, "settings", 1, route(A)], "Full screen and back beside the chat");
        same(await page.evaluate(() => history.length), len0 + 1, "history entries after the round trip");
        same(await dupIds(), [], "ids in the document more than once (back in the panel)");
      });

      // The Summaries card (the hub's activity summaries, off by default), on the full screen and beside the chat. This hub
      // has no endpoint; the states that need one (the cap reached, the endpoint failing) are laid over the hub's answer.
      const putSum = (b) => fetch(base + "/api/settings").then((r) => r.json()).then(({ settings: s }) => fetch(base + "/api/settings", { method: "PUT", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ default_kind: s.default_kind || "", allowed_kinds: s.allowed_kinds || [], kinds: s.kinds || {}, max_workers_per_repo: s.max_workers_per_repo, summaries: b }) }));
      const hubSum = async () => (await (await fetch(base + "/api/settings")).json()).summaries;
      const openSum = async () => {
        await page.goto("about:blank");
        await page.goto(base + "/#/settings", { waitUntil: "load" });
        await page.waitForSelector("#sx-view #sx-sum");
      };
      const picked = () => page.evaluate(() => Object.fromEntries(["sumon", "sumpersonal", "sumwork"].map((k) => [k, document.querySelector(`#sx-sum [data-sx="${k}"][aria-checked="true"]`)?.dataset.val])));
      const problem = async () => (await page.locator('#sx-sum [data-sum="problem"]').allInnerTexts()).join(" ");
      const saved = async (fn, what) => { const end = Date.now() + 8000; for (;;) { const s = await hubSum(); if (fn(s)) return; if (Date.now() > end) throw new Error(what + ": the hub has " + JSON.stringify(s)); await page.waitForTimeout(50); } };
      const noSide = async (what) => same(await page.evaluate(() => { const b = document.querySelector("#sx-body"); return [document.documentElement.scrollWidth - innerWidth, b.scrollWidth - b.clientWidth]; }), [0, 0], "sideways overflow, " + what);

      await check(`${tag}: the Summaries card is off by default, says what turning it on does and that no endpoint is configured`, async () => {
        await putSum({});
        await openSum();
        same(await picked(), { sumon: "", sumpersonal: "homelab", sumwork: "homelab" }, "the choices");
        const t = await page.locator("#sx-sum").innerText();
        for (const w of ["Every 15 minutes the hub sends each agent's recent activity to the model below and shows a one-line summary", "Today: 0 of 3.0M input tokens", "Work agents never go to Haiku", "comebye summaries --dry-run"]) if (!t.includes(w)) throw new Error(`the card lacks "${w}": ${t}`);
        const p = await problem();
        for (const w of ["No endpoint is configured", "COMEBYE_SUMMARY_URL", "COMEBYE_SUMMARY_MODEL", "COMEBYE_SUMMARY_KEY_FILE"]) if (!p.includes(w)) throw new Error(`the problem lacks "${w}": ${p}`);
        same(await page.locator('#sx-sum [data-sx="sumwork"][data-val="haiku"]').count(), 0, "Haiku offered for work agents");
        await noSide("off");
        await page.locator("#sx-sum").scrollIntoViewIfNeeded();
        await shot("sum-off");
      });

      await check(`${tag}: switching summaries on and off saves and survives a reload, and leaves the other settings alone`, async () => {
        const other = async () => { const s = (await (await fetch(base + "/api/settings")).json()).settings; delete s.summaries; delete s.rev; delete s.updated_at; delete s.updated_by; return s; };
        const before = await other();
        await page.click("#sx-sumon-on");
        same((await picked()).sumon, "on", "the switch at once");
        await saved((s) => s.on === true, "switched on");
        await openSum();
        same((await picked()).sumon, "on", "on after a reload");
        await page.click("#sx-sumon-default");
        await saved((s) => s.on === false, "switched off");
        await openSum();
        same((await picked()).sumon, "", "off after a reload");
        same(await other(), before, "the other settings");
      });

      await check(`${tag}: the interval, the caps and the models save; a refused value says which and is not kept`, async () => {
        await page.click("#sx-sumpersonal-haiku");
        await page.click("#sx-sumwork-none");
        await saved((s) => s.personal === "haiku" && s.work === "none", "the models");
        await page.fill("#sx-sum-interval_minutes", "30");
        await page.fill("#sx-sum-call_tokens", "4000");
        await page.fill("#sx-sum-daily_tokens", "1,000,000");
        await page.click("#sx-sum-save");
        await saved((s) => s.interval_minutes === 30 && s.call_tokens === 4000 && s.daily_tokens === 1000000, "the numbers");
        await openSum();
        same(await picked(), { sumon: "", sumpersonal: "haiku", sumwork: "none" }, "the models after a reload");
        same(await page.evaluate(() => ["interval_minutes", "call_tokens", "daily_tokens"].map((k) => document.querySelector("#sx-sum-" + k).value)), ["30", "4000", "1000000"], "the numbers after a reload");
        if (!(await page.locator("#sx-sum").innerText()).includes("Every 30 minutes")) throw new Error("the line does not follow the interval");
        await page.fill("#sx-sum-interval_minutes", "1");
        await page.press("#sx-sum-interval_minutes", "Enter");
        await until(page, () => /interval_minutes: want 5 to 240/.test(document.querySelector('#sx-sum [data-sum="msg"]')?.textContent || ""), null, { what: "the refusal never showed: " });
        same((await hubSum()).interval_minutes, 30, "the interval after a refused value");
      });

      await check(`${tag}: at the daily cap the card says so, and a failing endpoint says when it is tried next`, async () => {
        await putSum({ on: true });
        const lay = (fn) => page.route(/\/api\/summaries$/, async (r) => { try { const resp = await r.fetch(), j = await resp.json(); fn(j.status); await r.fulfill({ response: resp, json: j }); } catch {} });
        await lay((s) => { s.state = "capped"; s.day_in = 3000400; s.homelab = { configured: true, failures: 0, down: false }; });
        await openSum();
        const cap = await problem();
        if (!cap.includes("Today's cap is reached") || /endpoint/i.test(cap)) throw new Error("at the cap: " + cap);
        if (!(await page.locator('#sx-sum [data-sum="today"]').innerText()).includes("3.0M of 3.0M")) throw new Error("today's use at the cap");
        await noSide("capped");
        await page.unroute(/\/api\/summaries$/);
        await lay((s) => { s.homelab = { configured: true, failures: 3, down: true, next_try: new Date(Date.now() + 420000).toISOString() }; });
        await openSum();
        const down = await problem();
        if (!/failing \(3 calls in a row\)\. It is tried again at \d/.test(down) || !/work agents wait/.test(down)) throw new Error("failing: " + down);
        await noSide("failing");
        await page.unroute(/\/api\/summaries$/);
      });

      await check(`${tag}: beside the chat the Summaries card draws too, with nothing scrolling sideways`, async () => {
        await putSum({});
        await openAgent(A);
        if (!(await panel()).open) await page.click("#sp-btn");
        await page.click("#sp-tab-settings");
        await page.waitForSelector("#sp-sx #sx-sum");
        same(await page.locator("#sx-sum").count(), 1, "cards in the document");
        same(await dupIds(), [], "ids in the document more than once");
        same(await page.evaluate(() => { const b = document.querySelector("#sp-body"); return [document.documentElement.scrollWidth - innerWidth, b.scrollWidth - b.clientWidth]; }), [0, 0], "sideways overflow in the panel");
      });

      await check(`${tag}: no page errors`, async () => { same(errs, [], "page errors"); });
    } finally {
      await browser.close();
    }
  }
} finally {
  await dropKeys().catch(() => {});
  if (pageId) await fetch(base + "/api/pages/" + pageId, { method: "DELETE" }).catch(() => {});
  fs.rmSync(changed, { force: true });
  fs.rmSync(work, { recursive: true, force: true });
}

const bad = results.filter((r) => !r.ok);
console.log(`settingssplit: ${results.length - bad.length}/${results.length} ok`);
process.exit(bad.length ? 1 : 0);
}
