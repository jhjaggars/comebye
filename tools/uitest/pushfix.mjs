// Push fixtures (#3 slice 5c): a repository that a hub with -passkey-gate push can push, and the handoff that owns it.
// Written before that hub starts; its -launch-root (COMEBYE_LAUNCH_ROOTS) must be DIR.
//   DIR/remote.git      a bare remote holding main (origin, a file:// URL: no SSH agent is asked)
//   DIR/proj            the clone, on main
//   DIR/wt              a worktree of it on BRANCH, with three commits of its own
// The ledger entry ENTRY (a running handoff on HOST) names that worktree and branch, so POST /api/push {entry} files a
// push approval for it, as `comebye push request` does from the worker's pane.
//
//   node pushfix.mjs DIR LEDGER_JSON HOST      (HOST: the hub's -host-name)
//   node pushfix.mjs request BASE              ENTRY's push, as the CLI asks it: files the approval, waits for the
//                                              passkey, then sends the call again with it (the host pushes once)
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const ENTRY = "h5eed0000e01", BRANCH = "feat/retry-budget";

const env = { ...process.env, GIT_AUTHOR_NAME: "Fixture", GIT_AUTHOR_EMAIL: "fixture@example.com", GIT_COMMITTER_NAME: "Fixture",
  GIT_COMMITTER_EMAIL: "fixture@example.com", GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_NOSYSTEM: "1" };
const git = (cwd, ...args) => execFileSync("git", args, { cwd, env, stdio: ["ignore", "pipe", "pipe"] }).toString().trim();

export function addPushRepo(dir, ledgerFile, host) {
  fs.rmSync(dir, { recursive: true, force: true });
  fs.mkdirSync(dir, { recursive: true });
  const remote = path.join(dir, "remote.git"), proj = path.join(dir, "proj"), wt = path.join(dir, "wt");
  git(dir, "init", "-q", "--bare", "-b", "main", remote);
  git(dir, "init", "-q", "-b", "main", proj);
  fs.writeFileSync(path.join(proj, "README.md"), "# proj\n\nA fixture repository.\n");
  fs.mkdirSync(path.join(proj, "internal", "fetch"), { recursive: true });
  fs.writeFileSync(path.join(proj, "internal", "fetch", "fetch.go"), "package fetch\n\nfunc Get() error { return nil }\n");
  git(proj, "add", ".");
  git(proj, "commit", "-q", "-m", "proj: a start");
  git(proj, "remote", "add", "origin", "file://" + remote);
  git(proj, "push", "-q", "origin", "main");
  git(proj, "fetch", "-q", "origin");
  git(proj, "worktree", "add", "-q", "-b", BRANCH, wt, "main");
  const commit = (files, msg) => {
    for (const [f, body] of Object.entries(files)) { fs.mkdirSync(path.dirname(path.join(wt, f)), { recursive: true }); fs.writeFileSync(path.join(wt, f), body); }
    git(wt, "add", ".");
    git(wt, "commit", "-q", "-m", msg);
  };
  commit({ "internal/fetch/budget.go": "package fetch\n\n// Budget is how many retries a fetch may spend.\ntype Budget struct {\n\tLeft int\n}\n\nfunc (b *Budget) Spend() bool {\n\tif b.Left == 0 {\n\t\treturn false\n\t}\n\tb.Left--\n\treturn true\n}\n" },
    "fetch: a retry budget per request");
  commit({ "internal/fetch/fetch.go": "package fetch\n\n// Get fetches, retrying while the budget lasts.\nfunc Get(b *Budget) error {\n\tfor b.Spend() {\n\t}\n\treturn nil\n}\n",
    "internal/fetch/budget_test.go": "package fetch\n\nimport \"testing\"\n\nfunc TestSpend(t *testing.T) {\n\tb := Budget{Left: 1}\n\tif !b.Spend() || b.Spend() {\n\t\tt.Fatal(\"budget\")\n\t}\n}\n" },
    "fetch: Get spends the budget; a test");
  commit({ "README.md": "# proj\n\nA fixture repository. Fetches retry within a budget.\n" }, "docs: the retry budget");
  git(wt, "config", "branch." + BRANCH + ".remote", "origin");

  let d = { version: 1, entries: [], marks: [] };
  try { d = JSON.parse(fs.readFileSync(ledgerFile, "utf8")); } catch {}
  d.entries = (d.entries || []).filter((e) => e.id !== ENTRY);
  d.entries.push({ id: ENTRY, host, repo: proj, repo_name: "proj", branch: BRANCH, base: "main", kind: "claude", agent_name: "retry-budget",
    agent_id: `${host}/fx88:p1`, worktree: wt, brief: "fixture: a retry budget", status: "running", created_at: new Date(Date.now() - 50 * 60e3).toISOString() });
  fs.writeFileSync(ledgerFile, JSON.stringify(d));
  return { remote, proj, wt, tip: git(wt, "rev-parse", "HEAD") };
}

// moveRemote puts a commit on the remote's BRANCH that the worktree does not have, so the next push is rejected.
export function moveRemote(dir) {
  const other = path.join(dir, "other");
  fs.rmSync(other, { recursive: true, force: true });
  git(dir, "clone", "-q", "file://" + path.join(dir, "remote.git"), other);
  git(other, "checkout", "-q", "-b", BRANCH);
  fs.writeFileSync(path.join(other, "OTHER.md"), "someone else's change\n");
  git(other, "add", ".");
  git(other, "commit", "-q", "-m", "other: a change pushed first");
  git(other, "push", "-q", "-f", "origin", BRANCH);
}

// resetRemote takes BRANCH off the remote, so the next push makes it anew.
export function resetRemote(dir) {
  try { git(path.join(dir, "remote.git"), "update-ref", "-d", "refs/heads/" + BRANCH); } catch {}
}

// addCommit puts one more commit on the worktree's BRANCH (a new tip, so a new approval) and returns its sha.
export function addCommit(dir, msg) {
  const wt = path.join(dir, "wt"), f = path.join(wt, "CHANGES.md");
  fs.appendFileSync(f, "- " + msg + "\n");
  git(wt, "add", ".");
  git(wt, "commit", "-q", "-m", msg);
  return git(wt, "rev-parse", "HEAD");
}

export const remoteTip = (dir) => { try { return git(path.join(dir, "remote.git"), "rev-parse", "refs/heads/" + BRANCH); } catch { return ""; } };

// requestPush is `comebye push request` for ENTRY: the first call files the approval (onFiled gets the 428's body); it
// waits while the approval is pending, then sends the call once more with it and resolves with the hub's answer.
export async function requestPush(base, onFiled = () => {}) {
  const call = (apid) => fetch(base + "/api/push", { method: "POST", body: JSON.stringify({ entry: ENTRY }),
    headers: { "Content-Type": "application/json", "User-Agent": "comebye-cli/fixture", ...(apid ? { Approval: apid } : {}) } });
  let r = await call(), b = await r.json().catch(() => ({}));
  if (r.status !== 428) return { status: r.status, body: b };
  onFiled(b);
  const id = b.approval.id;
  for (;;) {
    await new Promise((res) => setTimeout(res, 500));
    const a = (await (await fetch(base + "/api/approvals/" + encodeURIComponent(id))).json()).approval;
    if (a.state !== "pending") break;
  }
  r = await call(id);
  return { status: r.status, body: await r.json().catch(() => ({})) };
}

if (process.argv[1] === fileURLToPath(import.meta.url) && process.argv[2] === "request") {
  const res = await requestPush(process.argv[3], (b) => console.log("filed: " + b.text + "\nwaiting for the passkey in To do…"));
  console.log(res.status + " " + JSON.stringify(res.body, null, 1));
} else if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [dir, file, host] = process.argv.slice(2);
  if (!dir || !file || !host) { console.error("usage: node pushfix.mjs DIR LEDGER_JSON HOST"); process.exit(2); }
  console.log(JSON.stringify(addPushRepo(dir, file, host)));
}
