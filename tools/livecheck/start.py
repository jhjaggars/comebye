"""How a streamed claude starts (tools/livecheck/realherdr.sh check --start): the permission mode an interactive claude
of the same user has on this host, and comebye by its bare name.

  start.py HUB_URL REPO ROOT

On the throwaway hub with claude_stream on, for a host with no mode in its settings and for one set to manual: the
pinned claude on a pty says which mode it starts in; then a streamed agent runs comebye whoami and a command that
claude's manual mode asks about. In auto it must not ask; in manual it must. Prints one line per step; exits 1 on the
first failure."""
import glob, json, os, re, sys, time, urllib.error, urllib.parse, urllib.request

hub, repo, root = sys.argv[1:4]
if urllib.parse.urlparse(hub).port == 8741:
    sys.exit("check: 8741 is the real hub's port")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from term import Term

home = os.path.join(root, "home")
settings = os.path.join(home, ".claude", "settings.json")
pinned = glob.glob(os.path.join(root, "claude", "*", "claude"))


def call(method, path, body=None):
    req = urllib.request.Request(hub + path, data=json.dumps(body).encode() if body is not None else None, method=method,
                                 headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=120) as r:
            raw = r.read()
            return r.status, (json.loads(raw) if raw.strip()[:1] in (b"{", b"[") else raw.decode())
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()


def fail(msg):
    print("FAIL:", msg, flush=True)
    sys.exit(1)


def step(msg):
    print("ok:", msg, flush=True)


def wait(what, ok, secs=240):
    end = time.time() + secs
    while time.time() < end:
        v = ok()
        if v:
            return v
        time.sleep(0.5)
    fail(what)


def agent(name):
    _, a = call("GET", "/api/agents")
    return next((x for x in a.get("agents", []) if x.get("name") == name), None) if isinstance(a, dict) else None


def interactive(claude):
    """The mode the pinned claude's own status bar shows when a user starts it here."""
    with open(os.path.join(home, ".claude.json")) as f:
        conf = json.load(f)
    conf.setdefault("projects", {}).setdefault(repo, {})["hasTrustDialogAccepted"] = True
    with open(os.path.join(home, ".claude.json"), "w") as f:
        json.dump(conf, f)
    t = Term([claude], {"HOME": home, "PATH": os.environ["PATH"], "TERM": "xterm-256color", "TMPDIR": os.path.join(root, "tmp"),
                        "DISABLE_AUTOUPDATER": "1"}, repo)
    try:
        def mode():
            m = re.findall(r"(manual|auto)modeon", re.sub(r"\s+", "", t.text()))
            return m[-1] if m else None
        return wait("an interactive claude shows no mode: " + t.text()[-300:], mode, 40)
    finally:
        t.kill()
        t.drop()


_, cur = call("GET", "/api/settings")
st, out = call("PUT", "/api/settings", {"claude_stream": True, "rev": cur["settings"]["rev"]})
if st != 200:
    fail("setting: HTTP %s %s" % (st, out))
wait("the host never got ready", lambda: call("GET", "/api/settings")[1]["claude_stream"].get("state") == "ready", 600)
pinned = pinned or glob.glob(os.path.join(root, "claude", "*", "claude"))

with open(settings) as f:
    was = f.read()
try:
    for name, conf, want in (("no-mode-set", {}, "auto"), ("set-to-manual", {"permissions": {"defaultMode": "default"}}, "manual")):
        with open(settings, "w") as f:
            json.dump(conf, f)
        got = interactive(pinned[0])
        if got != want:
            fail("%s: an interactive claude starts in %s, not %s: its built-in mode changed (internal/driver/claude/mode.go)" % (name, got, want))
        step("%s: an interactive claude starts in %s mode" % (name, got))
        who = "livecheck-" + name
        st, out = call("POST", "/api/launch", {"dir": repo, "kind": "claude", "name": who, "trust": True, "prompt":
                       "Run these two commands with Bash, each in a call of its own, and reply with what they print: "
                       "`comebye whoami` and `python3 -c 'print(6*7*1000+1)'`"})
        if st != 200:
            fail("%s: launch: HTTP %s %s" % (name, st, out))
        pane, asked = out["agent"]["pane_id"], []

        def done():
            a = agent(who)
            if a and a.get("agent_status") == "blocked":
                _, d = call("GET", "/api/agents/" + who + "/dialog")
                d = d.get("dialog") if isinstance(d, dict) else None
                if d and d.get("answerable"):
                    asked.append(d.get("command") or d.get("title") or "?")
                    yes = next(i for i, o in enumerate(d["options"]) if o["label"].lower().startswith("yes"))
                    call("POST", "/api/agents/" + who + "/answer", {"action": "select", "index": yes, "fingerprint": d["fingerprint"]})
            return a and a.get("agent_status") in ("idle", "done")
        wait("%s: the agent never finished" % name, done)
        _, out = call("GET", "/api/agents/" + who + "/output?lines=200")
        text = out.get("text", "") if isinstance(out, dict) else str(out)
        if pane not in text or not ("42001" in text.split("print(6*7*1000+1)")[-1]):
            fail("%s: the commands did not run: %s" % (name, text[-800:]))
        step("%s: the streamed agent ran comebye whoami by its bare name (it is %s)" % (name, pane))
        if want == "auto" and asked:
            fail("%s: the agent asked: %s" % (name, asked))
        if want == "manual" and not asked:
            fail("%s: the agent did not ask" % name)
        step("%s: it asked %s" % (name, "%d times: %s" % (len(asked), asked) if asked else "nothing"))
        a = agent(who)
        call("POST", "/api/remove", {"agent": a["pane_id"], "name": who, "workspace_id": "", "allow_working": True, "remove_worktree": False, "branch": ""})
        wait("%s: still listed" % who, lambda: agent(who) is None, 60)
finally:
    with open(settings, "w") as f:
        f.write(was)
print("all ok")
