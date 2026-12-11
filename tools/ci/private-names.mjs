#!/usr/bin/env node
// Fails when a tracked file names something private: a host, a person's login, an internal service. The list itself is
// never in the repo: it is a set of sha256 hashes of the lowercased names, one per line, in the PRIVATE_NAME_HASHES
// environment variable (a GitHub Actions secret in CI) or in the file PRIVATE_NAME_HASHES_FILE names (a local pre-push
// hook, CONTRIBUTING.md). With neither, the check skips with a note: forks and pull requests from forks have no secret.
//
// What is hashed, for every tracked text file (web/vendor/ is third-party and skipped) and every tracked path:
//   - each word or hostname label: a run of letters, digits and '-', split at '.', '_', '/' and anything else, with
//     camelCase split into its parts (so a test named after a host is found);
//   - every run of up to 4 neighbouring '-' parts of it (a name inside "coord-NAME-1"), and of up to 6 neighbouring
//     '.' labels of a dotted run (a whole hostname or address).
// A hit is reported as file:line, never with the word or its hash: the log is public.
//
//   node tools/ci/private-names.mjs            check the repository this runs in
//   node tools/ci/private-names.mjs --dir D    check the git repository at D (the self-test)
import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const SKIP_PREFIXES = ["web/vendor/"];
const MAX_DASH_PARTS = 4, MAX_DOT_LABELS = 6;

let dir = process.cwd();
for (let i = 2; i < process.argv.length; i++) {
  if (process.argv[i] === "--dir") dir = process.argv[++i];
  else { console.error(`private-names: unknown argument ${process.argv[i]}`); process.exit(2); }
}

let raw = process.env.PRIVATE_NAME_HASHES || "";
if (!raw && process.env.PRIVATE_NAME_HASHES_FILE) {
  try { raw = readFileSync(process.env.PRIVATE_NAME_HASHES_FILE, "utf8"); }
  catch (e) { console.error(`private-names: cannot read PRIVATE_NAME_HASHES_FILE: ${e.code || e.message}`); process.exit(2); }
}
if (!raw.trim()) {
  console.log("private-names: skipped (no PRIVATE_NAME_HASHES: a fork, or a pull request from one)");
  process.exit(0);
}
const hashes = new Set();
let badLines = 0;
for (const line of raw.split(/\r?\n/)) {
  const s = line.trim().toLowerCase();
  if (!s || s.startsWith("#")) continue;
  if (/^[0-9a-f]{64}$/.test(s)) hashes.add(s); else badLines++;
}
if (hashes.size === 0) {
  console.error("private-names: PRIVATE_NAME_HASHES is set but holds no sha256 hex lines");
  process.exit(2);
}
if (badLines) console.log(`private-names: ignored ${badLines} line(s) of the list that are not sha256 hex`);

const seen = new Map();
function isPrivate(tok) {
  let v = seen.get(tok);
  if (v === undefined) {
    v = hashes.has(createHash("sha256").update(tok).digest("hex"));
    seen.set(tok, v);
  }
  return v;
}

// runs of neighbouring parts, joined by sep: a-b-c gives a, b, c, a-b, b-c, a-b-c
function* runs(parts, sep, max) {
  for (let i = 0; i < parts.length; i++)
    for (let j = i + 1; j <= Math.min(parts.length, i + max); j++) yield parts.slice(i, j).join(sep);
}

function lineHits(line) {
  // camelCase and digit-to-letter case boundaries become '-' before lowercasing
  const s = line.replace(/([a-z0-9])([A-Z])/g, "$1-$2").replace(/([A-Z])([A-Z][a-z])/g, "$1-$2").toLowerCase();
  for (const m of s.matchAll(/[a-z0-9][a-z0-9.-]*/g)) {
    const dotted = m[0].replace(/[.-]+$/, "");
    const labels = dotted.split(".").filter(Boolean);
    for (const r of runs(labels, ".", MAX_DOT_LABELS)) if (isPrivate(r)) return true;
    for (const label of labels) {
      const parts = label.split("-").filter(Boolean);
      for (const r of runs(parts, "-", MAX_DASH_PARTS)) if (isPrivate(r)) return true;
    }
  }
  return false;
}

const files = execFileSync("git", ["-C", dir, "ls-files", "-z"], { maxBuffer: 1 << 28 }).toString("utf8").split("\0").filter(Boolean);
const hits = [];
for (const f of files) {
  if (lineHits(f)) hits.push(`${f}: the path`);
  if (SKIP_PREFIXES.some((p) => f.startsWith(p))) continue;
  let buf;
  try { buf = readFileSync(join(dir, f)); } catch { continue; } // a submodule, or deleted in the worktree
  if (buf.subarray(0, 8000).includes(0)) continue; // binary
  const lines = buf.toString("utf8").split("\n");
  for (let i = 0; i < lines.length; i++) if (lineHits(lines[i])) hits.push(`${f}:${i + 1}`);
}

if (hits.length) {
  console.error(`private-names: ${hits.length} line(s) name something on the private list (the word is not shown; the log is public):`);
  for (const h of hits) console.error(`  ${h}`);
  console.error("Replace each with a neutral name (CONTRIBUTING.md, \"Private names\").");
  process.exit(1);
}
console.log(`private-names: ok (${files.length} files, ${hashes.size} names)`);
