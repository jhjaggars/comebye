"""The steward pass against a real, throwaway hub (internal/cli/steward_e2e_test.go).

Run with `comebye api run tests/pass_check.py` from tools/steward, with the
fake gh (tests/fake_gh.py) first on PATH: the test starts a hub on its own
state dir, seeds the ledger and the to-dos, then runs this file. Nothing here
sends: --post's sender is replaced by a recorder (the Go test runs the real
one against the hub).
"""

import datetime
import importlib.util
import json
import os
import tempfile
import types
import unittest

import comebye as cb

HERE = os.path.dirname(os.path.abspath(__file__))
spec = importlib.util.spec_from_file_location("steward_pass", os.path.join(HERE, "..", "pass.py"))
sp = importlib.util.module_from_spec(spec)
spec.loader.exec_module(sp)

TMP = tempfile.mkdtemp(prefix="steward-test")
CONF = {
    "coordinator": "needs-input",
    "sent": os.path.join(TMP, "sent.json"),
    "prs": [
        {"repo": "OWNER/REPO"},
        {"repo": "OWNER/OTHER", "ignore_authors": ["app/renovate*"]},
        {"repo": "ORG/UP", "author": "@me", "flag_after_hours": 72},
    ],
    "plans": [{"repo": "OWNER/REPO"}],
    "comment_watches": [{"repo": "ORG/UP", "number": 5, "stale_hours": 24}],
    "run_watches": [{"repo": "ORG/UP", "branch": "main", "workflow": "Tests", "event": "push", "jobs": ["E2E"]}],
}


def conf(**over):
    c = dict(sp.DEFAULTS)
    c.update(CONF)
    c.update(over)
    return c


def run_pass(cls=None, **over):
    sp.CONF.clear()
    sp.CONF.update(conf(**over))
    return (cls or sp.Pass)(sp.CONF, posting=True).run()


def titles(p):
    return [f["title"] for f in p.findings] + [f["title"] for f in p.watch]


class StewardPass(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.p = run_pass()
        cls.f = {f["title"]: f for f in cls.p.findings}
        cls.w = {f["title"]: f for f in cls.p.watch}

    def find(self, needle, where=None):
        hits = [f for t, f in (where or self.f).items() if needle in t]
        self.assertEqual(len(hits), 1, "%r in %s" % (needle, json.dumps(list((where or self.f)), indent=1)))
        return hits[0]

    def absent(self, needle, p=None):
        self.assertFalse([t for t in titles(p or self.p) if needle in t], "%r found" % needle)

    def test_no_errors(self):
        self.assertEqual(self.p.errors, [])

    def test_prs(self):
        red = self.find("OWNER/REPO#13")
        self.assertEqual(red["who"], "user")
        self.assertEqual(red["id"], "prs:OWNER/REPO#13:red")
        self.assertIn("CI red (test)", red["evidence"])
        self.assertIn("worker: none", red["evidence"])
        self.assertIn("by me,", red["evidence"])
        idle = self.find("OWNER/REPO#16")   # green, but no worker: the user decides
        self.assertEqual(idle["who"], "user")
        self.assertEqual(idle["id"], "prs:OWNER/REPO#16:open")
        self.assertIn("by someone,", idle["evidence"])
        self.assertIn("CI green", idle["evidence"])
        self.assertEqual(red["url"], "https://github.com/OWNER/REPO/pull/13")
        self.assertTrue(red["age"].startswith("2h") or red["age"].startswith("3h"), red["age"])
        # A to-do already asks about #12: watched, not a finding.
        covered = self.find("OWNER/REPO#12", self.w)
        self.assertEqual(covered["why_watch"], "covered")
        self.assertTrue(covered["covered"][0].startswith("t"), covered["covered"])
        self.find("OWNER/REPO#14", self.w)  # under an hour
        on = self.find("OWNER/REPO#15")
        self.assertEqual(on["who"], "coord")
        self.assertIn("worker: retry-me (running)", on["evidence"])
        # Ignored author: only the red one.
        self.find("OWNER/OTHER#31")
        self.absent("OWNER/OTHER#30")
        # The user's drafts: old or red only.
        self.find("ORG/UP#20")
        self.find("ORG/UP#22")
        self.absent("ORG/UP#21")

    def test_plans(self):
        self.find("OWNER/REPO#40 All done: every slice is ticked (2/2)")
        # #42 is named by an open release to-do (t0000000008): a release lists
        # the issues it ships and says nothing about the next slice, so the
        # slice is still flagged (#143 slice 6 was hidden this way).
        due = self.find("OWNER/REPO#42")
        self.assertIn("the next slice", due["evidence"])
        self.assertIn("body says: The user approved all slices", due["evidence"])
        self.assertEqual(due["covered"], [])
        self.assertTrue(due["id"].startswith("plans:OWNER/REPO#42:slice:"), due["id"])
        self.assertTrue(any("OWNER/REPO#41: 1/3 ticked, the rest marked later" in q for q in self.p.quiet), self.p.quiet)
        # A slice a running worker names is watched, not flagged.
        on = self.find("OWNER/REPO#44", self.w)
        self.assertEqual(on["why_watch"], "a worker is running on it")
        self.assertIn("retry-me (running)", on["evidence"])

    def test_plan_with_a_live_shepherd_is_its_own(self):
        # #47 is the tracking issue of a plan whose shepherd runs (#151): the
        # shepherd hands off its slices and closes it, so it is quiet here.
        self.absent("OWNER/REPO#47")
        self.assertTrue(any("plans OWNER/REPO#47: 1/2 ticked, owned by plan pa47 (shepherd shepherd-pa47)" == q
                            for q in self.p.quiet), self.p.quiet)
        # #48's shepherd has ended: the issue is the steward's again.
        due = self.find("OWNER/REPO#48")
        self.assertIn("the second", due["evidence"])

    def test_issue_key(self):
        self.assertEqual(sp.issue_key("http://GitHub.com/O/R/issues/7/#issuecomment-1"), "https://github.com/o/r/issues/7")
        self.assertEqual(sp.issue_key(""), "")

    def test_plan_waits_an_hour_after_a_slice_lands(self):
        w = self.find("OWNER/REPO#45", self.w)
        self.assertEqual(w["why_watch"], "under 1h old")
        self.assertIn("last report on it", w["evidence"])

    def test_plan_in_flight_while_its_worker_waits_to_land(self):
        w = self.find("OWNER/REPO#46", self.w)
        self.assertEqual(w["why_watch"], "a worker on it reported and is not landed yet")
        self.assertIn("s46-one (finished)", w["evidence"])

    def test_plan_covered_only_by_an_open_item(self):
        p = sp.Pass(conf())
        p.todos_all = [types.SimpleNamespace(
            id="t1", kind="decision", state="done", question="Approve the plan OWNER/REPO#42?", context="", links=[],
            created_at=cb.now(), updated_at=cb.now(), closed_at=cb.now())]
        self.assertTrue(p.covered(["OWNER/REPO#42"]))  # a PR finding: an answer this week covers it
        self.assertEqual(p.covered(["OWNER/REPO#42"], open_only=True), [])
        p.todos_all[0].state = "open"
        self.assertTrue(p.covered(["OWNER/REPO#42"], open_only=True))
        p.todos_all[0].kind = "release"
        self.assertEqual(p.covered(["OWNER/REPO#42"], open_only=True, skip_kinds=sp.Pass.PLAN_NOT_COVERED_BY), [])

    def test_agents(self):
        loop = self.find("standing loop nap-loop")
        self.assertEqual(loop["id"], "agents:loop:h00000abc002")
        self.find("handoff h00000abc009 (launch-fail) failed to start")
        self.assertTrue(any("was retried as retry-me" in q for q in self.p.quiet), self.p.quiet)
        # Its worker gone and the item still open a day on: the coordinator's to close.
        never = self.find("to-do t0000000002 was answered")
        self.assertIn("is not closed; ghost-worker is gone", never["title"])
        self.assertEqual(never["id"], "agents:unclosed:t0000000002")
        self.assertIn("Land PR #7?", never["evidence"])
        # The to-do whose worker landed afterwards counts as acted on.
        self.absent("landed-worker")
        # An approved review has nothing left to do; one asking for changes still has.
        self.absent("approved-worker")
        self.find("to-do t0000000005 was answered")
        # The coordinator's own queue is not reported to the coordinator.
        self.absent("queued prompt")
        self.absent("a prompt queued for needs-input")
        self.assertTrue(any(q.startswith("to-dos: 2 open; t0000000001 followup") for q in self.p.quiet), self.p.quiet)

    def test_answered_followups(self):
        # A follow-up answered "Looks good" is acknowledged: skipped, like an approved review.
        self.absent("t0000000006")
        self.absent("ack-worker")
        # One answered with a request is still flagged.
        self.find("to-do t0000000007 was answered")

    def test_own_loop_not_flagged(self):
        nap = next(e for e in self.p.entries if e.agent_name == "nap-loop")

        class AsTheLoop(sp.Pass):
            def load_hub(self):
                super().load_hub()
                self.me = types.SimpleNamespace(agent=nap.agent_id, hub="", public_url="", version=self.me.version)

        p = run_pass(AsTheLoop)
        self.absent("nap-loop", p)
        self.assertTrue(any("loop nap-loop: the caller's own loop" in q for q in p.quiet), p.quiet)

    def test_never_flag(self):
        p = run_pass(never_flag=["OWNER/REPO#13", "t0000000005", "h00000abc009"])
        self.absent("OWNER/REPO#13", p)
        self.absent("t0000000005", p)
        self.absent("h00000abc009", p)
        self.assertTrue(any(q.startswith("never flagged (OWNER/REPO#13)") for q in p.quiet), p.quiet)
        # #13 never matches inside #130, nor t00 inside a longer id.
        self.assertFalse(sp.mentions("OWNER/REPO#13", "OWNER/REPO#130"))
        self.assertTrue(sp.mentions("t0000000005", "to-do t0000000005, and"))

    def test_dropped_checks_are_gone(self):
        # 1. a running worker with no progress (quiet-worker: 6h, agent not seen): the hub's quiet mark
        self.absent("quiet-worker")
        # 2. an agent blocked at a dialog (needs-input): hub-blocked to-dos
        self.absent("blocked")
        # 3. a finished worker with decisions (decider): hub-report to-dos
        self.absent("decider")
        # 4. a release item over a day old (t0000000008), hosts on different versions: the release loop
        self.absent("release")
        self.absent("t0000000008")
        self.absent("different versions")
        # 5. the pile-up count: the janitor
        self.assertNotIn("counts", self.p.as_dict())
        self.assertNotIn("PILE-UP", self.p.text())
        for gone in ("stuck", "releases", "pileup"):
            self.assertFalse(hasattr(sp.Pass, gone), gone)
        checks = {f["check"] for f in self.p.findings + self.p.watch}
        self.assertTrue(checks <= {"prs", "plans", "agents", "hosts", "watch"}, checks)
        # An old config with the gone checks' keys still loads.
        path = os.path.join(TMP, "old.json")
        with open(path, "w") as f:
            json.dump({"quiet_hours": 3, "release_hours": 24, "decisions_window_hours": 72, "notes": "n.md"}, f)
        c = sp.load_config(path)
        self.assertNotIn("quiet_hours", c)
        self.assertEqual(c["notes"], os.path.join(TMP, "n.md"))
        self.assertEqual(c["sent"], os.path.join(TMP, "steward-sent.json"))

    def test_example_config_loads(self):
        c = sp.load_config(os.path.join(HERE, "..", "config.example.json"))
        self.assertEqual(c["coordinator"], "coordinator")
        self.assertTrue(c["sent"].endswith(os.path.join("steward", "steward-sent.json")), c["sent"])

    def test_watches(self):
        c = self.find("ORG/UP#5: a maintainer's comment has had no reply")
        self.assertIn("by maintainer", c["evidence"])
        self.assertIn("head abcdef01", c["evidence"])
        self.assertEqual(c["id"], "watch:ORG/UP#5:IC_kwDOtest30")
        g = self.find("ORG/UP main Tests/E2E is GREEN")
        self.assertEqual(g["url"], "https://github.com/ORG/UP/actions/runs/777")

    def test_text(self):
        out = self.p.text()
        self.assertIn("FINDINGS (%d)" % len(self.p.findings), out)
        self.assertNotIn("ERRORS", out)
        d = json.loads(json.dumps(self.p.as_dict(), default=str))
        self.assertGreater(d["calls"]["gh"], 0)

    def test_helpers(self):
        self.assertEqual(sp.clip("fix(gateway): drop below-floor values", 24), "fix(gateway): drop...")
        self.assertEqual(sp.clip("short", 24), "short")
        for not_due in ("2. Later: maybe", "3. two (not approved)", "2. X. To be confirmed with the user", "4. on hold"):
            self.assertTrue(sp.Pass.NOT_DUE.search(not_due), not_due)
        self.assertFalse(sp.Pass.NOT_DUE.search("2. the next slice"))
        self.assertEqual(sp.dur(70), "2d22h")
        self.assertEqual(sp.dur(0.5), "30m")
        self.assertEqual(sp.dur(5.25), "5h15m")
        self.assertEqual(sp.ci_state([]), ("none", []))
        self.assertEqual(sp.ci_state([{"name": "a", "status": "IN_PROGRESS"}])[0], "pending")


class Host:
    def __init__(self, name, status="unreachable", since_h=5):
        self.name, self.status, self.error, self.version = name, status, "dial tcp: timeout", ""
        self.since = cb.now() - datetime.timedelta(hours=since_h)


class Hosts(unittest.TestCase):
    def test_idle_vm_is_not_flagged(self):
        p = sp.Pass(conf(host_probes={"kv9": ["echo", "kv9 5d Stopped False"], "kv8": ["echo", "kv8 5d Running True"]},
                         host_idle=r"\bStopped\b"))
        p.todos_all = []
        p.hosts = [Host("kv9"), Host("kv8"), Host("laptop"), Host("young", since_h=0.2), Host("up", status="ok")]
        p.hosts_check()
        f = {x["title"].split()[1]: x for x in p.findings}
        self.assertNotIn("kv9", f)   # Stopped: the idle stop
        self.assertTrue(any(q.startswith("host kv9 unreachable: idle") for q in p.quiet), p.quiet)
        self.assertEqual(f["kv8"]["who"], "coord")   # probed, and not idle: worth a note
        self.assertEqual(f["laptop"]["who"], "info")  # no probe: printed, never sent
        self.assertEqual(sorted(f), ["kv8", "laptop"])
        self.assertEqual([w["title"] for w in p.watch], ["host young unreachable"])
        # Without the rule, the stopped VM is a finding again.
        p = sp.Pass(conf(host_probes={"kv9": ["echo", "kv9 Stopped"]}))
        p.todos_all, p.hosts = [], [Host("kv9")]
        p.hosts_check()
        self.assertEqual([x["title"].split()[1] for x in p.findings], ["kv9"])


def ns(**kw):
    return types.SimpleNamespace(**kw)


def ago_h(h):
    return cb.now() - datetime.timedelta(hours=h)


def answered_todo(id, agent, state="answered", answered_h=3, parked=False):
    return ns(id=id, question="Land the fix?", context="", links=[], kind="decision", source="", state=state,
              answer=ns(text="ok 1", at=ago_h(answered_h)), waiting=ns(id="devbox/" + agent, name=agent, parked=parked),
              review=None, relay=None, created_at=ago_h(answered_h + 1), updated_at=ago_h(answered_h), closed_at=None)


def handoff(id, agent, status="finished", branch="fix/it", repo="REPO", created_h=5, **times):
    e = dict(id=id, agent_id="devbox/" + agent, agent_name=agent, status=status, branch=branch, repo_name=repo,
             created_at=ago_h(created_h), finished_at=None, report_at=None, last_pass_report_at=None, removed_at=None,
             progress=None, loop=False, previous_branches=[], brief="")
    e.update({k: ago_h(v) for k, v in times.items()})
    return ns(**e)


class AnsweredTodos(unittest.TestCase):
    """The answered to-do check on a made-up hub: live agents the test hub cannot have."""

    def check(self, todos, entries=(), live=()):
        p = sp.Pass(conf())
        p.me = ns(agent="", hub="", public_url="https://hub.example")
        p.agents = {"devbox/" + a: ns(id="devbox/" + a, agent_status="idle", last_active=ago_h(h)) for a, h in live}
        p.entries, p.todos_all, p.queue, p.coord_ids = list(entries), list(todos), [], set()
        p.agents_check()
        return [f for f in p.findings if f["check"] == "agents"], p

    def test_done_or_dropped_is_never_flagged(self):
        for state in ("done", "dropped"):
            f, _ = self.check([answered_todo("t00000000a1", "w1:p1", state=state, answered_h=30)],
                              [handoff("h1", "w1:p1")], live=[("w1:p1", 10)])
            self.assertEqual(f, [], state)
            f, _ = self.check([answered_todo("t00000000a1", "gone:p1", state=state, answered_h=30)])
            self.assertEqual(f, [], state)

    def test_gone_agent_answered_under_a_day(self):
        f, p = self.check([answered_todo("t00000000a2", "gone:p1", answered_h=5)], [handoff("h2", "gone:p1", status="removed")])
        self.assertEqual(f, [])
        self.assertTrue(any("t00000000a2: answered 5h ago, its agent gone:p1 gone" in q for q in p.quiet), p.quiet)

    def test_gone_agent_answered_over_a_day_is_flagged_once(self):
        f, _ = self.check([answered_todo("t00000000a3", "gone:p1", answered_h=30)])
        self.assertEqual(len(f), 1, f)
        self.assertEqual(f[0]["id"], "agents:unclosed:t00000000a3")
        self.assertEqual(f[0]["who"], "coord")
        self.assertIn("answered 30h ago and is not closed; gone:p1 is gone", f[0]["title"])
        self.assertEqual(f[0]["url"], "https://hub.example/#/todo/t00000000a3")
        self.assertTrue(f[0]["once"])
        # An archived handoff counts as gone even if a pane answers at its old id.
        f, _ = self.check([answered_todo("t00000000a3", "w3:p1", answered_h=30)], [handoff("h3", "w3:p1", status="archived")],
                          live=[("w3:p1", 40)])
        self.assertEqual([x["id"] for x in f], ["agents:unclosed:t00000000a3"])
        # Sent once, never reminded.
        sent = sp.Sent(os.path.join(TMP, "once.json"))
        now = cb.now()
        new, remind = sp.plan(sent, f, [], now, conf())
        self.assertEqual(len(new), 1)
        sent.items[f[0]["id"]] = {"title": f[0]["title"], "sent_at": sp._iso(now - datetime.timedelta(hours=30)), "reminders": 0}
        new, remind = sp.plan(sent, f, [], now, conf())
        self.assertEqual((new, remind), ([], []))

    def test_live_agent_idle_since_the_answer_is_flagged(self):
        f, _ = self.check([answered_todo("t00000000a4", "w4:p1", answered_h=3)], [handoff("h4", "w4:p1", finished_at=4)],
                          live=[("w4:p1", 4)])
        self.assertEqual([x["id"] for x in f], ["agents:answered:t00000000a4"])
        self.assertIn("w4:p1 has not acted on it since", f[0]["title"])
        # Its own session active after the answer: acted.
        f, _ = self.check([answered_todo("t00000000a4", "w4:p1", answered_h=3)], [handoff("h4", "w4:p1", finished_at=4)],
                          live=[("w4:p1", 1)])
        self.assertEqual(f, [])
        # Its handoff reported after the answer: acted.
        f, _ = self.check([answered_todo("t00000000a4", "w4:p1", answered_h=3)], [handoff("h4", "w4:p1", report_at=2)],
                          live=[("w4:p1", 4)])
        self.assertEqual(f, [])

    def test_a_later_handoff_on_the_same_branch_acted(self):
        todo = answered_todo("t00000000a5", "w5:p1", answered_h=3)
        mine = handoff("h5", "w5:p1", finished_at=4)
        other = handoff("h6", "w6:p1", status="landed", created_h=2, finished_at=1)
        f, _ = self.check([todo], [mine, other], live=[("w5:p1", 4)])
        self.assertEqual(f, [])
        # The same branch name in another repo is not the same work.
        other.repo_name = "OTHER"
        f, _ = self.check([todo], [mine, other], live=[("w5:p1", 4)])
        self.assertEqual([x["id"] for x in f], ["agents:answered:t00000000a5"])


def finding(id, who="coord", title=None, url=""):
    return {"id": id, "check": id.split(":")[0], "who": who, "title": title or "Finding " + id,
            "evidence": "evidence for " + id, "url": url, "age": "2h", "covered": []}


class Recorder:
    def __init__(self):
        self.calls = []

    def __call__(self, args, stdin):
        self.calls.append((args, stdin))
        if args[0] == "prompt":
            return {"queued": {"id": "q%010d" % len(self.calls)}}
        raise AssertionError("the steward sends only prompts, not %r" % (args,))

    def prompts(self):
        return [s for a, s in self.calls if a[0] == "prompt"]

    def todos(self):
        return [a for a, s in self.calls if a[:2] == ["todo", "add"]]


class Post(unittest.TestCase):
    def setUp(self):
        self.c = conf(sent=os.path.join(tempfile.mkdtemp(dir=TMP), "sent.json"))
        self.t0 = datetime.datetime(2026, 11, 28, 15, 0, tzinfo=datetime.timezone.utc)
        self.p = types.SimpleNamespace(findings=[], watch=[])

    def post(self, hours, *findings, rec=None, **kw):
        self.p.findings = list(findings)
        rec = rec or Recorder()
        s = sp.post(self.p, self.c, send=rec, now=self.t0 + datetime.timedelta(hours=hours), **kw)
        return rec, s

    def test_sent_once_then_reminded_once(self):
        a = finding("plans:OWNER/REPO#42:slice:abc", url="https://github.com/OWNER/REPO/issues/42")
        b = finding("agents:failed:h1")
        rec, s = self.post(0, a, b)
        self.assertEqual(len(rec.prompts()), 1)   # one batched message
        msg = rec.prompts()[0]
        self.assertIn("New:", msg)
        self.assertIn("Finding plans:OWNER/REPO#42:slice:abc", msg)
        self.assertIn("https://github.com/OWNER/REPO/issues/42", msg)
        self.assertEqual(rec.calls[0][0], ["prompt", "needs-input", "-", "--queue", "--json"])
        with open(self.c["sent"]) as f:
            d = json.load(f)
        self.assertEqual(d["items"][a["id"]]["via"], "q0000000001")
        # Inside the window: nothing, however many passes.
        for h in (1, 2, 12, 23.9):
            rec, s = self.post(h, a, b)
            self.assertEqual(rec.calls, [], h)
        # After it: one reminder for what is still there (b has gone).
        rec, s = self.post(24, a)
        self.assertEqual(len(rec.prompts()), 1)
        self.assertIn("Still true, a reminder", rec.prompts()[0])
        self.assertIn("first sent 11-28 15:00Z", rec.prompts()[0])
        self.assertNotIn("agents:failed:h1", rec.prompts()[0])
        self.assertEqual(s["reminders"], 1)
        # And never again.
        for h in (25, 48, 49, 71):
            rec, s = self.post(h, a)
            self.assertEqual(rec.calls, [], h)

    def test_new_and_reminder_in_one_message(self):
        a, b = finding("prs:X#1:open"), finding("prs:X#2:open")
        self.post(0, a)
        rec, s = self.post(30, a, b)
        self.assertEqual(len(rec.prompts()), 1)
        msg = rec.prompts()[0]
        self.assertLess(msg.index("New:"), msg.index("Finding prs:X#2:open"))
        self.assertLess(msg.index("Still true"), msg.index("Finding prs:X#1:open"))

    def test_gone_long_enough_is_forgotten_and_new_again(self):
        a = finding("hosts:kv8")
        self.post(0, a)
        rec, s = self.post(50)            # gone: kept for forget_after_hours
        self.assertEqual(s["forgot"], [])
        rec, s = self.post(73)            # gone 73h: forgotten
        self.assertEqual(s["forgot"], ["hosts:kv8"])
        rec, s = self.post(74, a)         # back: new news
        self.assertIn("New:", rec.prompts()[0])

    def test_a_watched_finding_stays_remembered(self):
        a = finding("prs:X#1:open")
        self.post(0, a)
        w = dict(a, why_watch="covered")
        self.p.watch = [w]
        rec, s = self.post(80)            # covered by a to-do for 80h: still seen, not forgotten
        self.assertEqual(s["forgot"], [])
        self.assertEqual(rec.calls, [])

    def test_user_findings_go_to_the_coordinator_not_todos(self):
        red = finding("prs:R#1:red", who="user", title="PR R#1 \"Fix\" is open with red CI",
                      url="https://github.com/R/pull/1")
        idle = finding("prs:R#2:open", who="user", title="PR R#2 \"Idle\" is open", url="https://github.com/R/pull/2")
        more = [finding("prs:R#%d:red" % i, who="user", url="https://github.com/R/pull/%d" % i) for i in range(3, 8)]
        c = finding("plans:R#9:ticked")
        rec, s = self.post(0, red, idle, c, *more)
        self.assertEqual(rec.todos(), [])           # never a to-do
        self.assertEqual(len(rec.prompts()), 1)     # all in the one message, no cap
        self.assertEqual(s["new"], 8)
        self.assertNotIn("todos", s)
        msg = rec.prompts()[0]
        self.assertIn("Needs a decision (yours to ask the user):", msg)
        self.assertLess(msg.index("Needs a decision"), msg.index("R#1"))
        self.assertLess(msg.index("R#7"), msg.index("New:"))
        self.assertLess(msg.index("New:"), msg.index("Finding plans:R#9:ticked"))
        for u in ("https://github.com/R/pull/1", "https://github.com/R/pull/2", "evidence for prs:R#1:red"):
            self.assertIn(u, msg)
        with open(self.c["sent"]) as f:
            self.assertEqual(json.load(f)["items"]["prs:R#1:red"]["via"], "q0000000001")
        # Once, then one reminder, still marked as needing a decision.
        for h in (1, 23):
            rec, s = self.post(h, red)
            self.assertEqual(rec.calls, [], h)
        rec, s = self.post(24, red)
        self.assertIn("needs a decision, yours to ask the user", rec.prompts()[0])
        rec, s = self.post(60, red)
        self.assertEqual(rec.calls, [])

    def test_only_coord_findings_have_no_decision_heading(self):
        rec, s = self.post(0, finding("plans:R#9:ticked"))
        self.assertNotIn("Needs a decision", rec.prompts()[0])

    def test_old_max_todos_key_is_accepted(self):
        path = os.path.join(tempfile.mkdtemp(dir=TMP), "c.json")
        with open(path, "w") as f:
            json.dump({"coordinator": "x", "max_todos_per_pass": 3}, f)
        self.assertNotIn("max_todos_per_pass", sp.load_config(path))

    def test_info_is_never_sent(self):
        rec, s = self.post(0, finding("hosts:laptop", who="info"))
        self.assertEqual(rec.calls, [])

    def test_dry_run_changes_nothing(self):
        import io
        out = io.StringIO()
        rec, s = self.post(0, finding("prs:X#1:open"), out=out, dry_run=True)
        self.assertEqual(rec.calls, [])
        self.assertIn("would send to needs-input:", out.getvalue())
        self.assertFalse(os.path.exists(self.c["sent"]))

    def test_a_failed_send_is_not_recorded(self):
        def fail(args, stdin):
            raise RuntimeError("hub down")
        self.p.findings = [finding("prs:X#1:open")]
        s = sp.post(self.p, self.c, send=fail, now=self.t0)
        self.assertEqual(s["errors"], ["hub down"])
        rec, s = self.post(1, finding("prs:X#1:open"))
        self.assertEqual(len(rec.prompts()), 1)   # sent on the next pass

    def test_a_covered_user_finding_is_never_filed_later(self):
        a = finding("prs:R#7:red", who="user")
        self.p.watch = [dict(a, why_watch="covered", covered=["t0000000042 done 11-21 12:37Z"])]
        rec, s = self.post(0)
        self.assertEqual(rec.calls, [])
        with open(self.c["sent"]) as f:
            self.assertEqual(json.load(f)["items"]["prs:R#7:red"]["via"], "covered by t0000000042")
        # A week on, that to-do no longer covers it: it is not filed again.
        self.p.watch = []
        for h in (170, 200):
            rec, s = self.post(h, a)
            self.assertEqual(rec.calls, [], h)

    def test_baseline_sends_nothing_now_or_later(self):
        a, b = finding("prs:R#1:red", who="user"), finding("plans:R#2:ticked")
        self.p.findings = [a, b, finding("hosts:laptop", who="info")]
        n = sp.baseline(self.p, self.c, now=self.t0)
        self.assertEqual(n, 2)
        for h in (1, 25, 49):
            rec, s = self.post(h, a, b)
            self.assertEqual(rec.calls, [], h)    # not sent, and no reminder either
        rec, s = self.post(50, a, b, finding("plans:R#3:ticked"))
        self.assertEqual(len(rec.prompts()), 1)   # a new one after the baseline goes out
        self.assertIn("R#3", rec.prompts()[0])
        self.assertNotIn("R#2", rec.prompts()[0])

    def test_message_wording(self):
        f1 = finding("plans:X", title="OWNER/REPO#9 Plan: 1/2 slices ticked", url="https://github.com/OWNER/REPO/issues/9")
        f2 = finding("agents:failed:h1", title="handoff h1 (x) failed to start")
        rec, s = self.post(0, f1, f2)
        msg = rec.prompts()[0]
        self.assertIn("1. OWNER/REPO#9 Plan", msg)      # a ref is left as it is
        self.assertIn("2. Handoff h1 (x) failed", msg)  # a sentence starts with a capital
        self.assertIn("https://github.com/OWNER/REPO/issues/9", msg)
        self.assertTrue(msg.startswith("Steward check, 2026-11-28 15:00 UTC."), msg)

    def test_needs_a_coordinator(self):
        self.c["coordinator"] = ""
        with self.assertRaises(SystemExit):
            self.post(0, finding("prs:X#1:open"))


if __name__ == "__main__":
    unittest.main(verbosity=2)
