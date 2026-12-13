"""The steward's pass: its checks in one script, and with --post, acting on them.

    comebye steward pass --config STEWARD.json [--post [--dry-run]] [--json]
    comebye api run tools/steward/pass.py --config STEWARD.json [...]   (a checkout's copy)

No model is called. The pass reads the hub and GitHub, and prints the
findings with their evidence (ids, ages, URLs), what it is watching and what
was quiet. With --post it acts on them itself:

  - every new finding for the coordinator goes in one message, queued for the
    agent the config names (`comebye prompt NAME - --queue`), so the hub's
    typing guard holds;
  - a finding for the user (a PR with red CI or no worker on it) becomes a
    to-do, as the old brief did, at most max_todos_per_pass a pass;
  - the sent record (`sent`, a JSON file next to the config) keeps what went
    out and when, so a finding goes out once, then one reminder after
    remind_after_hours if it is still there, and nothing after that.

--dry-run prints the message and to-dos it would send and changes nothing.
--baseline records every finding there is now as sent, and sends nothing: run
it once when the steward starts, so its first pass does not send the backlog.
The server runs `comebye steward pass --post` hourly as a janitor stage on the
host started with -steward CONFIG (see README.md); nothing else schedules it.

The checks:
  1. prs      open PRs per configured repo: age, CI, a to-do about it, a worker on it
  2. plans    open issues with a Slices checklist: due unticked slices, fully ticked but open;
              an issue that is the tracking issue of a plan whose shepherd runs is the shepherd's
  3. agents   overdue standing loops (not the caller's own), prompts queued over an hour,
              failed handoffs, answered to-dos whose agent never acted (or, its agent
              gone, that the coordinator has not closed after a day)
  4. hosts    a host down, unless its probe says it is idle (host_idle)
  plus the standing watches the config lists: maintainer comments on a PR with no
  reply, and named jobs of a branch's latest workflow run.

Gone, because the hub does them itself now:
  - a running worker with no progress: the hub's quiet mark files "Is NAME stuck?"
    (internal/server/quiet.go);
  - an agent blocked at a dialog with no to-do: the hub files a hub-blocked to-do
    (autotodo.go);
  - a finished worker with decisions and no to-do: the hub files its decisions as
    hub-report to-dos (reportdecisions.go);
  - stale release items and hosts on different versions: the release loop rolls out
    and closes its own items, and the Releases tab shows the spread (releases.go,
    rollout_auto.go);
  - a standing worker quiet for a week: the janitor's stillneeded stage files one
    "Is NAME still needed?" to-do (stillneeded.go);
  - the pile-up count: the janitor cleans, removes, sweeps and archives (janitor.go).

All times are UTC. Repos, ids and thresholds live in the config (see
config.example.json), never here: this file is public.
"""

import argparse
import concurrent.futures
import contextlib
import datetime as _dt
import fnmatch
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time

import comebye as cb

DEFAULTS = {
    "coordinator": "",            # the agent --post messages (a name or id); required for --post
    "sent": "steward-sent.json",  # the sent record, relative to the config's directory
    "min_age_hours": 1,           # younger than this: watch, don't flag
    "remind_after_hours": 24,     # a finding still there this long after it was sent gets one reminder
    "max_reminders": 1,
    "forget_after_hours": 72,     # a finding gone this long is forgotten: if it comes back it is new
    "max_todos_per_pass": 3,
    "never_flag": [],             # ids or refs (t0123456789, OWNER/REPO#12, a handoff id) never to flag
    "prs": [],                    # [{repo, author?, ignore_authors?, flag_after_hours?}]
    "plans": [],                  # [{repo}]
    "inflight_hours": 24,         # a plan's worker that reported and is not landed: its slice is in flight this long
    "queue_hours": 1,
    "answered_window_hours": 48,  # answered to-dos this recent are checked for an agent that acted
    "answered_open_hours": 24,    # an answered to-do whose agent is gone, still open this long: the coordinator's to close
    "followup_done": r"^\s*(looks good|lgtm|ok|ok 1|okay|thanks|thank you|done|fine|good)\s*[.!]?\s*$",
    "failed_window_hours": 48,
    "host_down_hours": 1,
    "host_probes": {},            # {host: [argv]}: a read-only command whose output explains a down host
    "host_idle": "",              # a regex: a probe output that matches it is an idle stop, not flagged
    "comment_watches": [],        # [{repo, number, stale_hours}]: a maintainer's comment with no reply
    "run_watches": [],            # [{repo, branch, workflow, event?, jobs: [names]}]
    "gh_timeout": 60,
    "notes": "",                  # the old model steward's notes: keys found there count as covered (not with --post)
}

# Keys of checks that are gone: still accepted, so an old config runs, and ignored.
OBSOLETE = {"quiet_hours", "decisions_window_hours", "release_hours"}

STATS = {"hub": 0, "gh": 0, "gh_seconds": 0.0}


# ---- small helpers ----

def hours(t):
    a = cb.age(t)
    return None if a is None else a.total_seconds() / 3600


def dur(h):
    """An age in hours as 45m, 5h10m or 3d2h: never rounded up (70h is 2d22h, not 3d)."""
    if h is None:
        return "?"
    m = int(h * 60)
    if m < 60:
        return "%dm" % max(m, 0)
    if m < 48 * 60:
        return "%dh%02dm" % (m // 60, m % 60) if m % 60 else "%dh" % (m // 60)
    return "%dd%dh" % (m // 1440, (m % 1440) // 60)


def utc(t):
    t = cb.parse_time(t)
    return t.strftime("%m-%d %H:%MZ") if t else "-"


def mentions(key, hay):
    """key appears in hay as a whole ref (t012 not inside t0123, #14 not inside #143)."""
    return bool(key) and re.search(r"(?<![\w/-])%s(?![\w-])" % re.escape(key), hay or "") is not None


def clip(s, n):
    """s cut to at most n characters at a word, with "..." when cut."""
    s = " ".join((s or "").split())
    if len(s) <= n:
        return s
    cut = s[:n - 3].rsplit(" ", 1)[0] if " " in s[:n - 3] else s[:n - 3]
    return cut.rstrip(" ,;:(") + "..."


def issue_key(url):
    """An issue URL in one form, to compare a plan's issue with gh's url."""
    u = (url or "").strip().split("#", 1)[0].rstrip("/").lower()
    return "https://" + u[len("http://"):] if u.startswith("http://") else u


def short_hash(s):
    return hashlib.sha1(s.encode()).hexdigest()[:8]


class GhFail(Exception):
    pass


def gh(*args, timeout=None):
    if shutil.which("gh") is None:
        raise GhFail("gh is not on PATH")
    t0 = time.time()
    STATS["gh"] += 1
    try:
        p = subprocess.run(["gh"] + [str(a) for a in args], capture_output=True, text=True,
                           timeout=timeout or CONF["gh_timeout"])
    except subprocess.TimeoutExpired:
        raise GhFail("gh %s: timed out" % " ".join(map(str, args[:4])))
    finally:
        STATS["gh_seconds"] += time.time() - t0
    if p.returncode != 0:
        raise GhFail("gh %s: %s" % (" ".join(map(str, args[:4])), (p.stderr or p.stdout).strip()[:200]))
    out = p.stdout.strip()
    return json.loads(out) if out else None


def hub(fn, *a, **k):
    STATS["hub"] += 1
    return fn(*a, **k)


def ci_state(rollup):
    """green, red, pending or none from a statusCheckRollup, with the failing names."""
    if not rollup:
        return "none", []
    red, pending = [], False
    for c in rollup:
        concl = (c.get("conclusion") or c.get("state") or "").upper()
        status = (c.get("status") or "").upper()
        name = c.get("name") or c.get("context") or "?"
        if concl in ("FAILURE", "ERROR", "TIMED_OUT", "CANCELLED", "ACTION_REQUIRED", "STARTUP_FAILURE"):
            red.append(name)
        elif status in ("IN_PROGRESS", "QUEUED", "PENDING", "WAITING") or concl in ("PENDING", "EXPECTED", ""):
            pending = True
    if red:
        return "red", red
    return ("pending" if pending else "green"), []


# ---- findings ----

class Pass:
    def __init__(self, conf, posting=False):
        self.conf = conf
        self.findings = []   # things to act on now
        self.watch = []      # young, or covered: recheck next pass
        self.quiet = []      # checked and fine
        self.errors = []     # a check that could not run
        self.notes = ""
        self.shepherds = {}  # issue_key -> the plan whose running shepherd owns it
        if conf.get("notes") and not posting:
            try:
                with open(os.path.expanduser(conf["notes"])) as f:
                    self.notes = f.read()
            except OSError as e:
                self.errors.append("notes: %s" % e)

    def covered(self, keys, open_only=False, skip_kinds=()):
        """Where a finding is already handled: open to-dos, the user's recent answers or drops, the notes.

        open_only: only an item still open or answered counts (a plan slice is
        not handled by an answer the user gave days ago). skip_kinds: kinds
        that never count (a release item names the issues it ships, which
        says nothing about the next slice having a worker)."""
        out = []
        keys = [k for k in keys if k]
        for t in self.todos_all:
            if t.kind in skip_kinds:
                continue
            live = t.state in ("open", "answered")
            if open_only and not live:
                continue
            if not live and (hours(t.closed_at or t.updated_at) or 1e9) > 7 * 24:
                continue
            hay = " ".join([t.question, t.context] + [l.url for l in t.links])
            if any(mentions(k, hay) for k in keys):
                out.append("%s %s %s" % (t.id, t.state, utc(t.created_at)))
        out = out[::-1]   # newest first
        if len(out) > 3:
            out = out[:3] + ["+%d older" % (len(out) - 3)]
        if self.notes and any(mentions(k, self.notes) for k in keys):
            out.append("in notes")
        return out

    def never(self, f, keys):
        hay = " ".join([f["title"], f["evidence"], f["url"]] + list(keys))
        return next((n for n in self.conf["never_flag"] if mentions(n, hay)), None)

    def add(self, check, who, title, evidence, keys=(), at=None, url="", id=None, open_only=False, skip_kinds=(), once=False):
        """who: "user" (a to-do), "coord" (a note to the coordinator) or "info" (printed, never sent).

        id is the finding's key in the sent record: stable from pass to pass
        (no ages in it), and new when the finding is new news. once: sent
        once, never reminded."""
        keys = [k for k in keys if k]
        f = {"id": id or "%s:%s" % (check, keys[0] if keys else short_hash(title)),
             "check": check, "who": who, "title": title, "evidence": evidence, "url": url,
             "age": dur(hours(at)) if at else ""}
        if once:
            f["once"] = True
        n = self.never(f, keys)
        if n:
            self.quiet.append("never flagged (%s): %s" % (n, title))
            return
        f["covered"] = self.covered(keys + ([url] if url else []), open_only, skip_kinds) if who != "info" else []
        young = at is not None and (hours(at) or 0) < self.conf["min_age_hours"]
        if young:
            f["why_watch"] = "under %sh old" % self.conf["min_age_hours"]
            self.watch.append(f)
        elif f["covered"] and who != "info":
            f["why_watch"] = "covered"
            self.watch.append(f)
        else:
            self.findings.append(f)

    # ---- the hub ----

    def load_hub(self):
        self.me = hub(cb.whoami)
        self.agents = {a.id: a for a in hub(cb.agents)}
        self.hosts = hub(cb.hosts)
        self.entries = hub(cb.entries)
        self.shepherds = self.live_shepherds(hub(lambda: cb.ledger().plans))
        self.todos_all = hub(cb.todos, "all")
        self.queue = hub(cb.queue)
        coord = self.conf.get("coordinator") or ""
        self.coord_ids = {a.id for a in self.agents.values() if coord and (a.id == coord or a.name == coord)}

    def live_shepherds(self, plans):
        """{issue URL (issue_key): "plan ID (shepherd NAME)"} for each plan whose shepherd runs.

        A plan's shepherd owns its tracking issue while it runs (#151): it
        hands off the slices, ticks them and closes the issue, so the plans
        check leaves that issue to it.
        """
        by_id = {e.id: e for e in self.entries}
        out = {}
        for p in plans or []:
            e = by_id.get(p.shepherd or "")
            if p.issue and e is not None and e.status == "running":
                out[issue_key(p.issue)] = "plan %s (shepherd %s)" % (p.id, e.agent_name or e.id)
        return out

    def active_on(self, branch=None, needle=None):
        """Live workers on a branch, or whose brief names needle (an issue)."""
        out = []
        for e in self.entries:
            if e.status not in ("running", "finished", "landing", "waiting"):
                continue
            if branch and (e.branch == branch or branch in e.previous_branches):
                out.append("%s (%s)" % (e.agent_name or e.id, e.status))
            elif needle and needle.search(e.brief or ""):
                out.append("%s (%s)" % (e.agent_name or e.id, e.status))
        return out

    # ---- 1. PRs ----

    def prs(self, w):
        repo = w["repo"]
        args = ["pr", "list", "-R", repo, "--state", "open", "--limit", "100", "--json",
                "number,title,url,author,isDraft,createdAt,headRefName,reviewDecision,statusCheckRollup"]
        if w.get("author"):
            args += ["--author", w["author"]]
        prs = gh(*args) or []
        ignore = w.get("ignore_authors", [])  # glob patterns: "app/renovate*"
        shown = 0
        for p in prs:
            login = (p.get("author") or {}).get("login", "")
            ci, red = ci_state(p.get("statusCheckRollup"))
            h = hours(p["createdAt"])
            ref = "%s#%d" % (repo, p["number"])
            if any(fnmatch.fnmatchcase(login, pat) or fnmatch.fnmatchcase("app/" + login, pat) for pat in ignore):
                if ci == "red":
                    self.add("prs", "user", "PR %s by %s has red CI (this author is normally ignored)" % (ref, login),
                             "failing: %s" % ", ".join(red[:4]), keys=[ref], at=p["createdAt"], url=p["url"],
                             id="prs:%s:red" % ref)
                continue
            fa = w.get("flag_after_hours")
            if fa is not None and ci != "red" and (h or 0) < fa:
                continue   # waits on the user by design: flag only when old or red
            shown += 1
            workers = self.active_on(branch=p.get("headRefName"))
            ev = "opened %s (%s ago); CI %s%s; %s; review %s; worker: %s" % (
                utc(p["createdAt"]), dur(h), ci, (" (" + ", ".join(red[:4]) + ")") if red else "",
                "draft" if p.get("isDraft") else "ready", p.get("reviewDecision") or "none yet",
                ", ".join(workers) or "none")
            self.add("prs", "user" if not workers or ci == "red" else "coord",
                     "PR %s \"%s\" is open%s" % (ref, clip(p["title"], 70), " with red CI" if ci == "red" else ""), ev,
                     keys=[ref, "pull/%d" % p["number"]], at=p["createdAt"], url=p["url"],
                     id="prs:%s:%s" % (ref, "red" if ci == "red" else "open"))
        skipped = len(prs) - shown
        self.quiet.append("prs %s: %d open%s" % (repo, len(prs), ", %d not due (ignored author, or young and green)" % skipped if skipped else ""))

    # ---- 2. plans ----

    SLICE = re.compile(r"^\s*[-*]\s+\[([ xX])\]\s+(.*)$")
    NOT_DUE = re.compile(r"\blater\b|not approved|to be confirmed|on hold", re.I)
    # A to-do of these kinds names an issue without handling its plan: a
    # release lists the issues it ships, an approval is the user's passkey.
    PLAN_NOT_COVERED_BY = ("release", "approval")

    def plans(self, w):
        repo = w["repo"]
        issues = gh("issue", "list", "-R", repo, "--state", "open", "--limit", "100",
                    "--json", "number,title,url,body,updatedAt") or []
        n = 0
        for i in issues:
            body = i.get("body") or ""
            if not re.search(r"(?im)^#+.*slices", body):
                continue
            n += 1
            slices = [(m.group(1) != " ", m.group(2).strip()) for m in map(self.SLICE.match, body.splitlines()) if m]
            if not slices:
                continue
            due = [s for done, s in slices if not done and not self.NOT_DUE.search(s)]
            later = [s for done, s in slices if not done and self.NOT_DUE.search(s)]
            ticked = sum(1 for done, _ in slices if done)
            ref = "%s#%d" % (repo, i["number"])
            owner = self.shepherds.get(issue_key(i["url"]))
            if owner:
                self.quiet.append("plans %s: %d/%d ticked, owned by %s" % (ref, ticked, len(slices), owner))
                continue
            if not due and not later:
                self.add("plans", "coord", "%s %s: every slice is ticked (%d/%d) but the issue is still open" % (
                    ref, clip(i["title"], 60), ticked, len(slices)),
                         "updated %s; close it, or say what it still waits for" % utc(i["updatedAt"]),
                         keys=[ref, i["url"]], url=i["url"], id="plans:%s:ticked" % ref,
                         open_only=True, skip_kinds=self.PLAN_NOT_COVERED_BY)
                continue
            if not due:
                self.quiet.append("plans %s: %d/%d ticked, the rest marked later/not approved" % (ref, ticked, len(slices)))
                continue
            needle = re.compile(r"(issues/|#)%d\b" % i["number"])
            workers = self.active_on(needle=needle)
            # The finding's age runs from the last report of a worker on the issue:
            # a slice that just landed leaves the next one an hour (min_age_hours)
            # to get its worker before it is news.
            since = self.last_report(needle)
            approval = self.approval(repo, i["number"], body)
            title = "%s %s: %d/%d slices ticked; the next unticked slice has no worker running" % (
                ref, clip(i["title"], 60), ticked, len(slices))
            ev = "next unticked: %s; workers naming the issue: %s; %s" % (
                clip(due[0], 100), ", ".join(workers) or "none", approval)
            if any(x.endswith("(running)") for x in workers):
                self.watch.append({"check": "plans", "title": title, "why_watch": "a worker is running on it",
                                   "evidence": ev, "url": i["url"]})
                continue
            # A worker that reported and is not landed yet (finished, landing, waiting):
            # its slice is in flight for a day; after that the plan is news.
            if any(not x.endswith("(running)") for x in workers) and since and \
                    hours(since) < self.conf["inflight_hours"]:
                self.watch.append({"check": "plans", "title": title, "age": dur(hours(since)),
                                   "why_watch": "a worker on it reported and is not landed yet", "evidence": ev,
                                   "url": i["url"]})
                continue
            # The id names the slice: when it lands and the next one waits, that is new news.
            if since:
                ev += "; last report on it %s" % utc(since)
            self.add("plans", "coord", title, ev, keys=[ref, i["url"]], url=i["url"], at=since,
                     id="plans:%s:slice:%s" % (ref, short_hash(due[0])),
                     open_only=True, skip_kinds=self.PLAN_NOT_COVERED_BY)
        self.quiet.append("plans %s: %d open issues, %d with Slices" % (repo, len(issues), n))

    def last_report(self, needle):
        """When a worker whose brief names the issue last reported or finished, or None."""
        ts = [t for e in self.entries if needle.search(e.brief or "")
              for t in (e.report_at, e.finished_at) if t]
        return max(ts) if ts else None

    def approval(self, repo, number, body=""):
        said = [l.strip() for l in body.splitlines() if re.search(r"approv", l, re.I) and not self.SLICE.match(l)]
        if said:
            m = re.search(r"[^.]*approv[^.]*\.?", said[-1], re.I)
            return "body says: " + (m.group(0).strip() if m else said[-1])[:110]
        try:
            d = gh("issue", "view", number, "-R", repo, "--json", "comments") or {}
        except GhFail as e:
            return "approval: not read (%s)" % e
        hits = [c for c in d.get("comments", []) if re.search(r"approv", c.get("body", ""), re.I)]
        if not hits:
            return "neither the body nor a comment mentions approval"
        c = hits[-1]
        return "last approval comment %s by %s: %s" % (utc(c.get("createdAt")), (c.get("author") or {}).get("login", "?"),
                                                      " ".join(c.get("body", "").split())[:100])

    # ---- 3. agents ----

    def agents_check(self):
        c = self.conf
        for e in self.entries:
            a = self.agents.get(e.agent_id)
            if e.status == "running" and e.loop:
                if self.me.agent and e.agent_id == self.me.agent:
                    self.quiet.append("loop %s: the caller's own loop, not checked" % e.agent_name)
                    continue
                every = e.loop_every_minutes
                if every and e.last_pass_at:
                    late = hours(e.last_pass_at) * 60 - every
                    if late > max(10, every / 4):
                        self.add("agents", "coord", "standing loop %s has not run a pass for %dm past its interval" % (e.agent_name, late),
                                 "every %dm, last pass ended %s; agent %s" % (every, utc(e.last_pass_at), a.agent_status if a else "not seen"),
                                 keys=[e.id, e.agent_name], id="agents:loop:%s" % e.id)
                continue
            if e.status == "failed" and (hours(e.created_at) or 0) < c["failed_window_hours"]:
                retried = [x for x in self.entries if x is not e and x.created_at > e.created_at
                           and (x.agent_name == e.agent_name or x.branch == e.branch) and x.status != "failed"]
                if retried:
                    self.quiet.append("failed handoff %s (%s) was retried as %s" % (e.id, e.agent_name or e.branch, retried[0].agent_name or retried[0].id))
                else:
                    self.add("agents", "coord", "handoff %s (%s) failed to start and was not retried" % (e.id, e.agent_name or e.branch),
                             "created %s; error: %s" % (utc(e.created_at), (e.error or "?")[:120]), keys=[e.id], at=e.created_at,
                             id="agents:failed:%s" % e.id)
        pend = [q for q in self.queue if not q.settled_at]
        for q in pend:
            if q.agent_id in self.coord_ids:
                continue   # telling the coordinator about its own queue through the same queue helps nobody
            if (hours(q.at) or 0) >= c["queue_hours"]:
                tgt = self.agents.get(q.agent_id)
                self.add("agents", "coord", "a prompt queued for %s has waited %s" % (q.name, dur(hours(q.at))),
                         "queue id %s, from %s at %s; target %s%s%s" % (q.id, q.from_, utc(q.at), tgt.agent_status if tgt else "not seen",
                                                                     ", parked" if q.parked else "", (", held: " + q.held) if q.held else ""),
                         keys=[q.id], id="agents:queue:%s" % q.id)
            else:
                self.watch.append({"check": "agents", "title": "queued prompt %s to %s" % (q.id, q.name), "age": dur(hours(q.at)),
                                   "why_watch": "pending under %sh" % c["queue_hours"], "evidence": "from %s" % q.from_})
        n = 0
        done_re = re.compile(c["followup_done"], re.I) if c.get("followup_done") else None
        for t in self.todos_all:
            if not (t.answer and t.answer.at and t.waiting and t.waiting.id) or t.state in ("done", "dropped"):
                continue  # closed: whoever closed it handled the answer
            if t.source == "hub-blocked" or t.kind in ("approval", "release"):
                continue
            if t.kind in ("review", "followup") and t.review and t.review.verdict and t.review.verdict.verdict == "good":
                continue  # approved: nothing is left for its worker to do
            if t.kind == "followup" and done_re and done_re.search(t.answer.text or ""):
                continue  # a follow-up answered "Looks good" or "ok": acknowledged, nothing to act on
            h = hours(t.answer.at)
            if h is None or h > c["answered_window_hours"]:
                continue
            n += 1
            a = self.agents.get(t.waiting.id)
            e = next((x for x in reversed(self.entries) if x.agent_id == t.waiting.id), None)
            url = self.todo_url(t.id)
            if (a is None and not t.waiting.parked) or (e is not None and e.status in ("removed", "archived")):
                # Its agent is gone: the coordinator relays and closes answers, so
                # an item left open is the coordinator's to close, not a stalled agent.
                if h > c["answered_open_hours"]:
                    self.add("agents", "coord", "to-do %s was answered %s ago and is not closed; %s is gone" % (
                                 t.id, dur(h), t.waiting.name or t.waiting.id),
                             "question \"%s\", answered %s: \"%s\"; state %s; handoff %s%s" % (
                                 t.question[:70], utc(t.answer.at), " ".join(t.answer.text.split())[:50], t.state,
                                 ("%s %s" % (e.id, e.status)) if e else "none", ("; " + url) if url else ""),
                             keys=[t.id], at=t.answer.at, url=url, id="agents:unclosed:%s" % t.id, once=True)
                else:
                    self.quiet.append("to-do %s: answered %s ago, its agent %s gone: the coordinator's to close" % (
                        t.id, dur(h), t.waiting.name or t.waiting.id))
                continue
            acted = a is not None and (a.agent_status == "working" or (a.last_active and a.last_active > t.answer.at))
            if not acted and e is not None:
                # Its handoff moved on after the answer: it landed, or reported, or the hub removed it;
                # or a later handoff on the same repo and branch did something since.
                same = [x for x in self.entries if x is e or (x.branch and x.branch == e.branch and x.repo_name == e.repo_name)]
                moved = [y for x in same for y in (x.finished_at, x.report_at, x.last_pass_report_at, x.removed_at,
                                                    x.progress.at if x.progress else None,
                                                    x.created_at if x is not e else None) if y and y > t.answer.at]
                acted = bool(moved) or e.status in ("landed", "removed", "ready_to_remove", "archived")
            relay = (" relay %s" % t.relay.state) if t.relay else ""
            if not acted:
                self.add("agents", "coord", "the user answered to-do %s, and %s has not acted on it since" % (t.id, t.waiting.name or t.waiting.id),
                         "question \"%s\", answered %s: \"%s\"; agent %s, last active %s; handoff %s%s%s" % (
                             t.question[:70], utc(t.answer.at), " ".join(t.answer.text.split())[:50],
                             (a.agent_status if a else "parked"),
                             utc(a.last_active) if a else "-", ("%s %s" % (e.id, e.status)) if e else "none", relay,
                             "; " + url if url else ""),
                         keys=[t.id], at=t.answer.at, id="agents:answered:%s" % t.id)
        opened = [t for t in self.todos_all if t.state == "open"]
        self.quiet.append("to-dos: %d open%s" % (len(opened), "".join(
            "; %s %s %s \"%s\"" % (t.id, t.kind, utc(t.created_at), t.question[:50]) for t in opened[:5])))
        self.quiet.append("agents: %d running, %d queued pending, %d answered to-dos checked for an agent that acted" % (
            sum(1 for e in self.entries if e.status == "running"), len(pend), n))

    def todo_url(self, id):
        base = self.me.hub if self.me.hub and self.me.hub != "self" else self.me.public_url
        return (base.rstrip("/") + "/#/todo/" + id) if base else ""

    # ---- 4. hosts ----

    def hosts_check(self):
        c = self.conf
        idle = re.compile(c["host_idle"]) if c.get("host_idle") else None
        for h in self.hosts:
            if h.status == "ok":
                continue
            probe, out, argv = "", None, c["host_probes"].get(h.name)
            if argv:
                try:
                    p = subprocess.run(argv, capture_output=True, text=True, timeout=30)
                    out = " ".join((p.stdout or p.stderr).split())
                    probe = "; probe: " + out[:80]
                except (OSError, subprocess.TimeoutExpired) as e:
                    probe = "; probe failed: %s" % e
            ev = "%s since %s: %s%s" % (h.status, utc(h.since), h.error[:80], probe)
            if out is not None and idle and idle.search(out):
                self.quiet.append("host %s %s: idle (probe: %s)" % (h.name, h.status, out[:60]))
                continue
            if (hours(h.since) or 0) >= c["host_down_hours"]:
                # A host with a probe that does not say "idle" is worth a note; one without
                # (a laptop that sleeps) is only printed.
                self.add("hosts", "coord" if out is not None else "info",
                         "host %s has been %s for %s" % (h.name, h.status, dur(hours(h.since))), ev,
                         keys=[h.name], id="hosts:%s" % h.name)
            else:
                self.watch.append({"check": "hosts", "title": "host %s %s" % (h.name, h.status), "age": dur(hours(h.since)),
                                   "why_watch": "down under %sh" % c["host_down_hours"], "evidence": ev})
        self.quiet.append("hosts: %s" % ", ".join("%s %s" % (h.name, h.version or h.status) for h in self.hosts))

    # ---- standing watches ----

    def comments(self, w):
        repo, num = w["repo"], w["number"]
        d = gh("pr", "view", num, "-R", repo, "--json", "author,comments,reviews,headRefOid,url,state") or {}
        me = {self.gh_user(), (d.get("author") or {}).get("login")}
        items = []
        for c in d.get("comments", []) + d.get("reviews", []):
            login = (c.get("author") or {}).get("login", "")
            at = c.get("createdAt") or c.get("submittedAt")
            if login.endswith("[bot]") or login in ("github-actions",) or not at:
                continue
            items.append((cb.parse_time(at), login, " ".join((c.get("body") or c.get("state") or "").split()), c.get("id") or ""))
        items.sort()
        theirs = [i for i in items if i[1] not in me]
        mine = [i for i in items if i[1] in me]
        ref = "%s#%s" % (repo, num)
        if not theirs:
            self.quiet.append("watch %s: no maintainer comments" % ref)
            return
        last = theirs[-1]
        ev = "last maintainer comment %s by %s: \"%s\"; my last reply %s; head %s; state %s" % (
            utc(last[0]), last[1], last[2][:80], utc(mine[-1][0]) if mine else "none", (d.get("headRefOid") or "")[:8], d.get("state"))
        if mine and mine[-1][0] > last[0]:
            self.quiet.append("watch %s: answered (%s)" % (ref, ev))
            return
        stale = w.get("stale_hours", 24)
        h = hours(last[0])
        if h >= stale:
            # The id names the comment: a later unanswered one is new news.
            self.add("watch", "coord", "%s: a maintainer's comment has had no reply for %s" % (ref, dur(h)), ev, keys=[ref],
                     url=d.get("url", ""), id="watch:%s:%s" % (ref, last[3] or last[0].strftime("%Y%m%dT%H%M")))
        else:
            self.watch.append({"check": "watch", "title": "%s comment by %s" % (ref, last[1]), "age": dur(h),
                               "why_watch": "unanswered, flag after %sh" % stale, "evidence": ev, "url": d.get("url", "")})

    def runs(self, w):
        repo = w["repo"]
        args = ["run", "list", "-R", repo, "--branch", w["branch"], "--workflow", w["workflow"], "-L", "1",
                "--json", "databaseId,headSha,conclusion,status,createdAt,url"]
        if w.get("event"):
            args += ["--event", w["event"]]
        rs = gh(*args) or []
        if not rs:
            self.errors.append("run watch %s %s: no runs" % (repo, w["workflow"]))
            return
        r = rs[0]
        jobs = (gh("run", "view", r["databaseId"], "-R", repo, "--json", "jobs") or {}).get("jobs", [])
        want = w.get("jobs") or [j["name"] for j in jobs]
        got = {j["name"]: j for j in jobs}
        states = ["%s %s" % (n, (got[n].get("conclusion") or got[n].get("status")) if n in got else "missing") for n in want]
        green = all(n in got and got[n].get("conclusion") == "success" for n in want)
        red_all = sorted(j["name"] for j in jobs if j.get("conclusion") == "failure")
        ev = "run %s on %s at %s (%s ago): %s; failing jobs: %s" % (
            r["databaseId"], r["headSha"][:8], utc(r["createdAt"]), dur(hours(r["createdAt"])), "; ".join(states), ", ".join(red_all) or "none")
        title = "%s %s %s/%s" % (repo, w["branch"], w["workflow"], "+".join(want))
        if green:
            # Once per watch: the first green run is the news, later ones are not.
            self.add("watch", "coord", title + " is GREEN", ev, keys=[str(r["databaseId"])], url=r["url"],
                     id="watch:run:%s:%s:%s" % (repo, w["branch"], w["workflow"]))
        else:
            self.quiet.append("watch %s: not green (%s)" % (title, ev))

    _gh_user = None

    def gh_user(self):
        if self._gh_user is None:
            try:
                self._gh_user = (gh("api", "user") or {}).get("login", "")
            except GhFail as e:
                self.errors.append("gh user: %s" % e)
                self._gh_user = ""
        return self._gh_user

    # ---- run ----

    def run(self):
        t0 = time.time()
        self.load_hub()
        jobs = [("prs " + w["repo"], self.prs, w) for w in self.conf["prs"]]
        jobs += [("plans " + w["repo"], self.plans, w) for w in self.conf["plans"]]
        jobs += [("watch %s#%s" % (w["repo"], w["number"]), self.comments, w) for w in self.conf["comment_watches"]]
        jobs += [("run watch %s %s" % (w["repo"], w["workflow"]), self.runs, w) for w in self.conf["run_watches"]]
        with concurrent.futures.ThreadPoolExecutor(max_workers=4) as ex:
            futs = {ex.submit(fn, w): name for name, fn, w in jobs}
            for name, fn in (("agents", self.agents_check), ("hosts", self.hosts_check)):
                try:
                    fn()
                except Exception as e:  # one broken check must not hide the others
                    self.errors.append("%s: %s: %s" % (name, type(e).__name__, e))
            for f in concurrent.futures.as_completed(futs):
                try:
                    f.result()
                except Exception as e:
                    self.errors.append("%s: %s" % (futs[f], e))
        self.seconds = time.time() - t0
        order = {"user": 0, "coord": 1, "info": 2}
        self.findings.sort(key=lambda f: (order.get(f["who"], 3), f["check"], f["id"]))
        return self

    def as_dict(self):
        return {"at": cb.now().isoformat(), "hub_version": self.me.version,
                "findings": self.findings, "watch": self.watch, "quiet": self.quiet,
                "errors": self.errors, "calls": dict(STATS), "seconds": round(self.seconds, 1)}

    def text(self):
        L = []
        L.append("steward pass %s (hub %s; %d hub + %d gh calls, %.1fs)" % (
            cb.now().strftime("%Y-%m-%d %H:%MZ"), self.me.version, STATS["hub"], STATS["gh"], self.seconds))
        L.append("")
        L.append("FINDINGS (%d) - who = user (a to-do) / coord (a note to the coordinator) / info" % len(self.findings))
        for i, f in enumerate(self.findings, 1):
            L.append("%d. [%s] %s: %s%s" % (i, f["who"], f["check"], f["title"], (" (%s)" % f["age"]) if f["age"] else ""))
            L.append("   " + f["evidence"])
            if f["url"]:
                L.append("   " + f["url"])
            if f["covered"]:
                L.append("   seen: " + "; ".join(f["covered"]))
        if not self.findings:
            L.append("none")
        L.append("")
        L.append("WATCH (%d) - recheck next pass" % len(self.watch))
        for f in self.watch:
            L.append("- %s: %s%s [%s]" % (f["check"], f["title"], (" (%s)" % f["age"]) if f.get("age") else "", f["why_watch"]))
            if f.get("evidence"):
                L.append("  " + f["evidence"])
            if f.get("covered"):
                L.append("  seen: " + "; ".join(f["covered"]))
            if f.get("url"):
                L.append("  " + f["url"])
        L.append("")
        L.append("QUIET")
        L.extend("- " + q for q in self.quiet)
        if self.errors:
            L.append("")
            L.append("ERRORS - these checks did not run")
            L.extend("- " + e for e in self.errors)
        return "\n".join(L)


# ---- acting on the findings (--post) ----

def _iso(t):
    return t.astimezone(_dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


class Sent:
    """The sent record: {"version": 1, "items": {finding id: {...}}}.

    An item: title, first_seen, last_seen, sent_at, via (q... or t...), and
    reminders (how many went out, the last at reminded_at). Held under an
    flock on PATH.lock for the whole pass, so two passes never both send."""

    def __init__(self, path):
        self.path = path
        self.items = {}
        self._lock = None

    def __enter__(self):
        import fcntl
        os.makedirs(os.path.dirname(os.path.abspath(self.path)), exist_ok=True)
        self._lock = open(self.path + ".lock", "a")
        fcntl.flock(self._lock, fcntl.LOCK_EX)
        try:
            with open(self.path) as f:
                d = json.load(f)
            self.items = d.get("items", {}) if isinstance(d, dict) else {}
        except FileNotFoundError:
            self.items = {}
        return self

    def __exit__(self, *exc):
        self._lock.close()
        return False

    def save(self):
        d = os.path.dirname(os.path.abspath(self.path))
        fd, tmp = tempfile.mkstemp(prefix=".steward-sent.", dir=d)
        with os.fdopen(fd, "w") as f:
            json.dump({"version": 1, "items": self.items}, f, indent=1, sort_keys=True)
            f.write("\n")
        os.replace(tmp, self.path)


def plan(sent, findings, watch, now, conf):
    """What to send this pass: (new, reminders). Marks every finding seen.

    A finding for the user that a to-do already covers is recorded as handled
    by it: the user saw it there, so when that to-do ages out of the cover
    window (a week after it closed) it is not filed again."""
    new, remind = [], []
    for f in findings + [w for w in watch if w.get("id")]:
        it = sent.items.get(f["id"])
        if it is not None:
            it["last_seen"] = _iso(now)
        elif f.get("who") == "user" and f.get("why_watch") == "covered" and f.get("covered"):
            sent.items[f["id"]] = {"title": f["title"], "first_seen": _iso(now), "last_seen": _iso(now),
                                   "sent_at": _iso(now), "via": "covered by " + f["covered"][0].split()[0],
                                   "reminders": conf["max_reminders"], "reminded_at": _iso(now)}
    for f in findings:
        if f["who"] not in ("user", "coord"):
            continue
        it = sent.items.get(f["id"])
        if it is None or not it.get("sent_at"):
            new.append(f)
            continue
        last = cb.parse_time(it.get("reminded_at") or it["sent_at"])
        if not f.get("once") and it.get("reminders", 0) < conf["max_reminders"] and last and \
                (now - last).total_seconds() >= conf["remind_after_hours"] * 3600:
            remind.append(f)
    return new, remind


def forget(sent, now, conf):
    gone = []
    for k, it in list(sent.items.items()):
        seen = cb.parse_time(it.get("last_seen") or it.get("sent_at"))
        if seen is None or (now - seen).total_seconds() > conf["forget_after_hours"] * 3600:
            gone.append(k)
            del sent.items[k]
    return gone


def message(p, new, remind, sent, now):
    """The one message to the coordinator: plain, standalone, with full URLs."""
    L = ["Steward check, %s UTC. This is a rule-based check (tools/steward/pass.py), not a model: "
         "check each item before you act on it. Each item is sent once, with one reminder later if it is still true." %
         now.strftime("%Y-%m-%d %H:%M")]
    n = 0

    def item(f, extra=""):
        nonlocal n
        n += 1
        L.append("")
        t = f["title"]
        if "/" not in t.split(" ", 1)[0]:
            t = t[:1].upper() + t[1:]   # a sentence, not a ref (OWNER/REPO#1 stays as it is)
        L.append("%d. %s%s%s" % (n, t, (" (%s old)" % f["age"]) if f.get("age") else "", extra))
        L.append("   " + f["evidence"])
        if f.get("url"):
            L.append("   " + f["url"])

    if new:
        L.append("")
        L.append("New:")
        for f in new:
            item(f)
    if remind:
        L.append("")
        L.append("Still true, a reminder (the last one about each):")
        for f in remind:
            it = sent.items.get(f["id"], {})
            via = it.get("via", "")
            item(f, " (first sent %s%s)" % (utc(it.get("sent_at")), ", as to-do " + via if via.startswith("t") else ""))
    L.append("")
    L.append("Nothing needs a reply. File a to-do for the user only for what they must decide.")
    return "\n".join(L)


def todo_args(f):
    q = "Steward: %s" % f["title"]
    ctx = ("Filed by the steward, a rule-based check (no model), because a PR is open with red CI or with no "
           "worker on it, and only you can decide what happens to it (fix it, land it, close it or leave it).\n\n"
           "- %s\n- %s\n" % (f["evidence"], f["url"] or "(no link)"))
    args = ["todo", "add", q[:200], "--kind", "action", "--no-wait", "--context", "-", "--json"]
    if f.get("url"):
        args += ["--link", f["url"]]
    return args, ctx


def comebye_cli(args, stdin):
    exe = os.environ.get("COMEBYE_API_BIN") or shutil.which("comebye") or "comebye"
    p = subprocess.run([exe] + args, input=stdin, capture_output=True, text=True, timeout=120)
    if p.returncode != 0:
        raise RuntimeError("comebye %s: %s" % (" ".join(args[:2]), (p.stderr or p.stdout).strip()[:300]))
    try:
        return json.loads(p.stdout)
    except ValueError:
        return {}


def baseline(p, conf, now=None):
    """Record every finding there is now as sent and reminded, sending nothing.

    Run once when the steward starts (or takes over from the model steward,
    which already judged them all), so its first pass does not send the
    whole backlog. A finding new after this is sent as usual."""
    now = now or cb.now()
    n = 0
    with Sent(conf["sent"]) as sent:
        for f in p.findings + [w for w in p.watch if w.get("id")]:
            if f.get("who") == "info" or f["id"] in sent.items:
                continue
            sent.items[f["id"]] = {"title": f["title"], "first_seen": _iso(now), "last_seen": _iso(now),
                                   "sent_at": _iso(now), "via": "baseline", "reminders": conf["max_reminders"],
                                   "reminded_at": _iso(now)}
            n += 1
        sent.save()
    return n


def post(p, conf, dry_run=False, send=comebye_cli, now=None, out=sys.stdout):
    """Act on the pass: one message to the coordinator, to-dos for the user. Returns a summary."""
    now = now or cb.now()
    if not conf["coordinator"]:
        raise SystemExit("steward pass: --post needs \"coordinator\" in the config (the agent to message)")
    path = conf["sent"]
    summary = {"new": 0, "reminders": 0, "todos": [], "message": None, "forgot": [], "errors": []}
    with Sent(path) as sent:
        new, remind = plan(sent, p.findings, p.watch, now, conf)
        to_file = [f for f in new if f["who"] == "user"][:conf["max_todos_per_pass"]]
        # A user finding over the to-do limit waits for a later pass (it is not recorded as sent).
        msg_new = [f for f in new if f["who"] == "coord"]
        summary["new"], summary["reminders"] = len(to_file) + len(msg_new), len(remind)
        for f in to_file:
            args, ctx = todo_args(f)
            if dry_run:
                out.write("would file: comebye %s\n%s\n" % (" ".join(args[:3]), ctx))
                continue
            try:
                r = send(args, ctx)
            except Exception as e:
                summary["errors"].append(str(e))
                continue
            tid = (r.get("todo") or {}).get("id", "")
            summary["todos"].append(tid)
            sent.items[f["id"]] = {"title": f["title"], "first_seen": _iso(now), "last_seen": _iso(now),
                                   "sent_at": _iso(now), "via": tid, "reminders": 0}
        if msg_new or remind:
            text = message(p, msg_new, remind, sent, now)
            summary["message"] = text
            if dry_run:
                out.write("would send to %s:\n%s\n" % (conf["coordinator"], text))
            else:
                try:
                    r = send(["prompt", conf["coordinator"], "-", "--queue", "--json"], text)
                except Exception as e:
                    summary["errors"].append(str(e))
                else:
                    qid = (r.get("queued") or r).get("id", "") if isinstance(r, dict) else ""
                    for f in msg_new:
                        sent.items[f["id"]] = {"title": f["title"], "first_seen": _iso(now), "last_seen": _iso(now),
                                               "sent_at": _iso(now), "via": qid, "reminders": 0}
                    for f in remind:
                        it = sent.items[f["id"]]
                        it["reminders"] = it.get("reminders", 0) + 1
                        it["reminded_at"] = _iso(now)
        summary["forgot"] = forget(sent, now, conf)
        if not dry_run:
            sent.save()
    return summary


CONF = dict(DEFAULTS)


def load_config(path):
    conf = dict(DEFAULTS)
    if path:
        with open(os.path.expanduser(path)) as f:
            user = json.load(f)
        unknown = set(user) - set(DEFAULTS) - OBSOLETE - {"_comment"}
        if unknown:
            raise SystemExit("steward pass: unknown config keys: %s" % ", ".join(sorted(unknown)))
        old = sorted(set(user) & OBSOLETE)
        if old:
            sys.stderr.write("steward pass: config keys no longer used (the hub does those checks): %s\n" % ", ".join(old))
        for k in OBSOLETE:
            user.pop(k, None)
        conf.update(user)
        base = os.path.dirname(os.path.abspath(os.path.expanduser(path)))
        for k in ("notes", "sent"):
            if conf[k] and not os.path.isabs(os.path.expanduser(conf[k])):
                conf[k] = os.path.join(base, conf[k])
            elif conf[k]:
                conf[k] = os.path.expanduser(conf[k])
    else:
        conf["sent"] = os.path.abspath(conf["sent"])
    for k in ("host_idle", "followup_done"):
        if conf.get(k):
            try:
                re.compile(conf[k])
            except re.error as e:
                raise SystemExit("steward pass: %s is not a valid regex: %s" % (k, e))
    return conf


def main(argv=None):
    ap = argparse.ArgumentParser(prog="pass.py", description="The steward's pass (see the module doc).")
    ap.add_argument("--config", help="the steward's config (JSON; see tools/steward/config.example.json)")
    ap.add_argument("--json", action="store_true", help="print the result as JSON")
    ap.add_argument("--post", action="store_true", help="act on the findings: message the coordinator, file to-dos, keep the sent record")
    ap.add_argument("--dry-run", action="store_true", help="with --post: print what it would send, change nothing")
    ap.add_argument("--baseline", action="store_true",
                    help="record every finding there is now as already sent (and reminded), sending nothing: once, at the start")
    a = ap.parse_args(argv)
    CONF.clear()
    CONF.update(load_config(a.config))
    p = Pass(CONF, posting=a.post or a.baseline).run()
    if a.baseline:
        n = baseline(p, CONF)
        print("steward pass: baseline: %d findings recorded as sent in %s; nothing was sent%s" % (
            n, CONF["sent"], "; %d checks failed: %s" % (len(p.errors), "; ".join(p.errors)) if p.errors else ""))
        return 1 if p.errors else 0
    if not a.post:
        print(json.dumps(p.as_dict(), indent=1, default=str) if a.json else p.text())
        return 0
    s = post(p, CONF, dry_run=a.dry_run)
    if a.json:
        d = p.as_dict()
        d["post"] = s
        print(json.dumps(d, indent=1, default=str))
    else:
        # One line for the server's log; the errors, if any, after it.
        print("steward pass: %d findings, %d new sent, %d reminders, %d to-dos filed%s%s%s" % (
            len(p.findings), s["new"], s["reminders"], len(s["todos"]),
            " (dry run)" if a.dry_run else "", "; %d checks failed" % len(p.errors) if p.errors else "",
            "; %d sends failed" % len(s["errors"]) if s["errors"] else ""))
        for e in p.errors + s["errors"]:
            print("- " + e)
    return 1 if s["errors"] else 0


if __name__ == "__main__":
    sys.exit(main())
