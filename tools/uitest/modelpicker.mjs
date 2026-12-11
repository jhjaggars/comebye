// The model field in a host's settings (Peers > a host > Model and thinking by agent): a combobox of its own, not a
// <datalist>. A browser filters a datalist by the text already in the field, so a field holding a model showed nothing
// else (nothing at all once that model left the host's list). Checked here, at 1280 and 390:
//   - a saved model the host no longer lists: the field warns, and offers the catalog's default;
//   - opening the list (the arrow, a tap, ArrowDown) shows every model whatever the field holds, the current one marked;
//   - typing filters it, and free text is kept as typed;
//   - the keyboard: ArrowDown/Up move, Enter picks, Escape closes the list (and not the screen);
//   - a pick saves: the PUT carries the model.
// The host's settings and catalog are mocked with neutral fixtures (the settings PUT is answered here and recorded).
//
//   node modelpicker.mjs BASE OUT_DIR      (env: SCHEME=dark|light)
import { launch } from "./lib.mjs";
import fs from "node:fs";

const [base, out] = process.argv.slice(2);
fs.mkdirSync(out, { recursive: true });
const dark = process.env.SCHEME !== "light";
const scheme = dark ? "dark" : "light";
let failed = 0;
async function check(name, fn) {
  try { await fn(); console.log("ok   " + name); }
  catch (e) { failed++; console.log("FAIL " + name + "\n     " + String(e.message).split("\n").join("\n     ")); }
}

const STALE = "example/retired-model";
const CAT = { kind: "pi", source: "fixture", exact: true, default: "example/balanced", default_thinking: "medium",
  thinking_levels: ["off", "low", "medium", "high"],
  models: [
    { id: "example/balanced", provider: "example", name: "balanced" },
    { id: "example/fast", provider: "example", name: "fast" },
    { id: "example/deep", provider: "example", name: "deep", thinking: true },
    { id: "sample-cloud/large-2", provider: "sample-cloud", name: "large-2", thinking: true },
    { id: "sample-cloud/small-2", provider: "sample-cloud", name: "small-2" },
  ] };
const ALL = CAT.models.map((m) => m.id);

const host = (await fetch(base + "/api/settings").then((r) => r.json())).host;
if (!host) { console.log("FAIL the hub sent no host name"); process.exit(1); }

for (const width of [1280, 390]) {
  const tag = `${width}-${scheme}`;
  const { browser, page } = await launch({ width, height: width >= 1100 ? 800 : 844, dark });
  const log = [];
  page.on("pageerror", (e) => log.push("pageerror: " + e.message));
  const shot = (n) => page.screenshot({ path: `${out}/modelpicker-${tag}-${n}.png` }).catch(() => {});
  // The host's settings: a pi model saved that the catalog no longer has.
  let settings = { rev: 3, kinds: { pi: { model: STALE } } };
  const puts = [];
  await page.route(/\/api\/settings$/, async (r) => {
    if (r.request().method() === "PUT") {
      const b = JSON.parse(r.request().postData() || "{}");
      puts.push(b);
      settings = { ...b, rev: settings.rev + 1 };
    }
    r.fulfill({ json: { host, version: "dev", settings, effective: { default_kind: "", default_source: "auto", allowed_kinds: [], allowed_source: "none", max_workers_per_repo: 4, max_workers_per_repo_source: "default" },
      installed_kinds: ["pi"], model_kinds: ["pi"], agent_auth: {}, launch: { enabled: true } } });
  });
  await page.route(/\/api\/models(\?.*)?$/, (r) => r.fulfill({ json: { host, catalogs: [CAT] } }));
  const inp = page.locator("#pr-m-pi"), list = page.locator("#pr-m-pi-list");
  const shown = () => page.$$eval("#pr-m-pi-list [role=option]", (os) => os.map((o) => o.dataset.mcbOpt));
  const selected = () => page.$$eval("#pr-m-pi-list [role=option][aria-selected=true]", (os) => os.map((o) => o.dataset.mcbOpt));
  const same = (a, b) => JSON.stringify(a) === JSON.stringify(b);

  await check(`${tag}: a saved model the host no longer lists warns, with the default offered`, async () => {
    await page.goto(`${base}/#/peers/${encodeURIComponent(host)}`, { waitUntil: "load" });
    await inp.waitFor({ timeout: 8000 });
    await page.locator(".mcb-warn").waitFor({ timeout: 5000 });
    const t = await page.locator(".mcb-warn").innerText();
    if (!t.includes("Not in this host's model list any more") || !t.includes("example/balanced")) throw new Error("warning: " + t);
    if ((await inp.inputValue()) !== STALE) throw new Error("the field lost the saved model");
    if (await page.locator("datalist").count()) throw new Error("a datalist is still drawn");
    await page.locator(".mcb-warn").evaluate((e) => e.scrollIntoView({ block: "center" }));
    await page.waitForTimeout(100);
    await shot("1-warning");
  });

  await check(`${tag}: the arrow shows every model, whatever the field holds`, async () => {
    await page.locator('[data-mcb-toggle="pr-m-pi"]').click();
    await list.waitFor({ state: "visible", timeout: 3000 });
    if (!same(await shown(), ALL)) throw new Error("shown: " + await shown());
    if ((await inp.getAttribute("aria-expanded")) !== "true") throw new Error("aria-expanded not true");
    if (!(await inp.evaluate((e) => e === document.activeElement))) throw new Error("the field lost the focus");
    const box = await list.boundingBox();
    if (!box || box.x < 0 || box.x + box.width > width + 1) throw new Error("the list runs off the screen: " + JSON.stringify(box));
    await page.waitForTimeout(250); // the arrow turns
    await shot("2-open-all");
    await page.keyboard.press("Escape");
    if (await list.isVisible()) throw new Error("Escape left the list open");
    if (!(await page.locator("#pr-form").isVisible())) throw new Error("Escape closed the screen, not the list");
  });

  await check(`${tag}: typing filters; free text is kept`, async () => {
    await inp.fill("");
    await inp.pressSequentially("sample");
    await list.waitFor({ state: "visible", timeout: 3000 });
    const s = await shown();
    if (!same(s, ["sample-cloud/large-2", "sample-cloud/small-2"])) throw new Error("filtered: " + s);
    await shot("3-filtered");
    await inp.pressSequentially("-nothing");
    if ((await shown()).length) throw new Error("no-match still shows options");
    if (!(await list.innerText()).includes("No model matches")) throw new Error("no empty note");
    await page.keyboard.press("Escape");
    if ((await inp.inputValue()) !== "sample-nothing") throw new Error("free text was not kept: " + await inp.inputValue());
    if (!(await page.locator("#pr-save").isEnabled())) throw new Error("Save stayed disabled after typing");
  });

  await check(`${tag}: the keyboard opens the whole list with the current one marked, moves, and picks with Enter`, async () => {
    await inp.fill("example/fast"); // as if it were the model: then ArrowDown shows everything, it marked
    await page.keyboard.press("Escape");
    await page.keyboard.press("ArrowDown");
    await list.waitFor({ state: "visible", timeout: 3000 });
    if (!same(await shown(), ALL)) throw new Error("ArrowDown showed: " + await shown());
    if (!same(await selected(), ["example/fast"])) throw new Error("marked: " + await selected());
    await page.keyboard.press("ArrowDown"); // from the current one to the next
    await page.keyboard.press("ArrowDown");
    const act = await inp.getAttribute("aria-activedescendant");
    const actId = act && await page.locator("#" + act).getAttribute("data-mcb-opt");
    if (actId !== "sample-cloud/large-2") throw new Error("active: " + actId);
    await page.keyboard.press("ArrowUp");
    await page.waitForTimeout(250);
    await shot("4-keyboard");
    await page.keyboard.press("Enter");
    if (await list.isVisible()) throw new Error("Enter left the list open");
    if ((await inp.inputValue()) !== "example/deep") throw new Error("Enter picked " + await inp.inputValue());
    if (puts.length) throw new Error("Enter in the list submitted the form");
  });

  await check(`${tag}: a pick from the list saves`, async () => {
    await inp.click(); // a tap on the field opens it too
    if (await list.isHidden()) { await page.locator('[data-mcb-toggle="pr-m-pi"]').click(); }
    await list.waitFor({ state: "visible", timeout: 3000 });
    if (!same(await shown(), ALL)) throw new Error("a tap showed: " + await shown());
    await page.locator('#pr-m-pi-list [data-mcb-opt="sample-cloud/small-2"]').click();
    if ((await inp.inputValue()) !== "sample-cloud/small-2") throw new Error("pick: " + await inp.inputValue());
    if (await page.locator(".mcb-warn").count()) throw new Error("the warning stayed after a pick");
    await page.locator("#pr-save").click();
    await page.waitForFunction(() => /^Saved/.test(document.querySelector("#toast")?.textContent || ""), null, { timeout: 5000 });
    const b = puts.at(-1);
    if (!b || !b.kinds || !b.kinds.pi || b.kinds.pi.model !== "sample-cloud/small-2") throw new Error("PUT: " + JSON.stringify(b));
    await shot("5-saved");
  });

  await check(`${tag}: "Use the default" fills the catalog's default`, async () => {
    settings = { rev: 9, kinds: { pi: { model: STALE } } };
    await page.reload({ waitUntil: "load" });
    await page.locator(".mcb-use").click();
    if ((await inp.inputValue()) !== "example/balanced") throw new Error("Use: " + await inp.inputValue());
    if (await page.locator(".mcb-warn").count()) throw new Error("the warning stayed");
    if (!(await page.locator("#pr-save").isEnabled())) throw new Error("Save disabled after Use");
  });

  if (log.length) { failed++; console.log("FAIL " + tag + ": page errors\n     " + log.join("\n     ")); }
  await browser.close();
}
console.log(failed ? `modelpicker: ${failed} failed` : "modelpicker: all passed");
process.exit(failed ? 1 : 0);
