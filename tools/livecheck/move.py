"""The move live check (docs/agents.md, "Moving an agent to the pin"; tools/livecheck/realherdr.sh check --move): a
real claude streamed on the throwaway hub, whose session is begun on an earlier pin, keeps that copy while it runs and
while the pinned one is missing, moves to the pin when its holder starts it again and at the hand-back from comebye
attach, and still knows what it was told. The earlier copy is downloaded into the throwaway root. Prints a line per
step; exits 1 on the first failure.

  move.py HUB_URL REPO ROOT"""
import glob, hashlib, json, os, platform, signal, subprocess, sys, time, urllib.error, urllib.request

sys.dont_write_bytecode = True
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from term import Term, alive

hub, repo, root = sys.argv[1:4]
if hub.endswith(":8741"):
    sys.exit("check: 8741 is the real hub's port")
name = "livecheck-move"
word = "heron-42"
env = {"HOME": root + "/home", "PATH": root + "/bin:" + os.environ["PATH"], "TMPDIR": root + "/tmp", "TERM": "xterm-256color",
       "LANG": "C.UTF-8", "COMEBYE_URL": hub, "SHELL": "/bin/bash"}
holders = root + "/home/.local/state/comebye/holders"
# The pin before this check was written (git log internal/driver/claude/version.go has its checksums).
EARLIER = "2.1.352"
SUMS = {"x86_64": ("linux-x64", "8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa"),
        "aarch64": ("linux-arm64", "c8cb45c2b0d99c8ff8c8d5c82bee3164a367da500de74635afb656278edf8588")}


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


def wait(what, ok, secs=120):
    end = time.time() + secs
    while time.time() < end:
        v = ok()
        if v:
            return v
        time.sleep(0.3)
    fail("timed out: " + what)


def agent():
    _, a = call("GET", "/api/agents?full=1")
    return next((x for x in a["agents"] if x["name"] == name), None)


def idle():
    a = agent()
    return a["agent_status"] == "idle" and not a.get("taken")


def version():
    return agent()["state_labels"]["claude_version"]


def spec():
    with open("%s/%s.json" % (holders, ident)) as f:
        return json.load(f)


def said(text):
    """How often claude has said text in the agent's session."""
    n = 0
    for f in glob.glob(root + "/home/.claude/projects/*/" + session + ".jsonl"):
        for line in open(f):
            d = json.loads(line)
            if d.get("type") == "assistant":
                n += text in json.dumps(d["message"]["content"]).lower()
    return n


def ask(text, answer):
    before = said(answer)
    st, out = call("POST", "/api/agents/" + name + "/prompt", {"text": text})
    if st != 200:
        fail("prompt: HTTP %s %s" % (st, out))
    wait("an answer with %r" % answer, lambda: said(answer) > before and idle())


def recall(where):
    ask("What was the code word I gave you? Reply with just the word.", word)
    if spec()["labels"]["session"] != session:
        fail(where + ": another session")


def claudes():
    """The versions of the claude processes on the agent's session."""
    out = []
    for p in glob.glob("/proc/[0-9]*/cmdline"):
        try:
            argv = open(p).read().split("\0")
        except OSError:
            continue
        if argv[0].startswith(root + "/claude/") and session in argv and alive(int(p.split("/")[2])):
            out.append((argv[0].split("/")[-2], int(p.split("/")[2])))
    return out


def holder():
    r = subprocess.run(["pgrep", "-f", "%s/comebye holder run .* %s$" % (root, ident)], capture_output=True, text=True)
    return int(r.stdout.split()[0]) if r.stdout.split() else 0


def restart_holder(sig, want):
    """Ends the holder, and waits for the one the service starts to run want."""
    was = holder()
    if not was:
        fail("no holder")
    os.kill(was, sig)

    def up():
        c = claudes()
        return holder() not in (0, was) and [v for v, _ in c] == [want]
    wait("the holder to run claude %s again (runs %s)" % (want, claudes()), up)


def begun_on_earlier():
    """Names the earlier copy in the spec, as an agent started before the pin moved has it."""
    s = spec()
    for cmd in (s["argv"], s.get("resume") or []):
        if cmd:
            cmd[0] = old
    with open("%s/%s.json" % (holders, ident), "w") as f:
        json.dump(s, f)


def logged(text):
    try:
        with open("%s/%s.log" % (holders, ident)) as f:
            return f.read().count(text)
    except OSError:
        return 0


# ---- the copies ----
plat, want = SUMS.get(platform.machine(), (None, None))
if not plat:
    fail("no checksum of claude %s for %s" % (EARLIER, platform.machine()))
old = "%s/claude/%s/claude" % (root, EARLIER)
if not os.path.exists(old):
    os.makedirs(os.path.dirname(old), exist_ok=True)
    urllib.request.urlretrieve("https://downloads.claude.ai/claude-code-releases/%s/%s/claude" % (EARLIER, plat), old + ".part")
    with open(old + ".part", "rb") as f:
        if hashlib.sha256(f.read()).hexdigest() != want:
            fail("claude %s: the download's checksum differs" % EARLIER)
    os.chmod(old + ".part", 0o755)
    os.rename(old + ".part", old)

_, cur = call("GET", "/api/settings")
st, out = call("PUT", "/api/settings", {"claude_stream": True, "report_check": "off", "rev": cur["settings"]["rev"]})
if st != 200:
    fail("setting: HTTP %s %s" % (st, out))
cs = wait("the host ready", lambda: (lambda c: c if c.get("state") == "ready" and c.get("holders_running") else None)(call("GET", "/api/settings")[1]["claude_stream"]), 600)
pin = cs["claude_version"]
new = "%s/claude/%s/claude" % (root, pin)
if pin == EARLIER or not os.path.exists(new):
    fail("the pin is %s: need another than %s, installed at %s" % (pin, EARLIER, new))
if agent():
    fail(name + " is there already (stop and start the harness)")


def hide():
    os.rename(new, new + ".hidden")


def restore():
    os.rename(new + ".hidden", new)


# ---- begun on the earlier pin ----
st, out = call("POST", "/api/launch", {"dir": repo, "kind": "claude", "model": "haiku", "name": name, "trust": True})
if st != 200:
    fail("launch: HTTP %s %s" % (st, out))
ident = wait("the agent", agent)["pane_id"]
session = spec()["labels"]["session"]
wait("it to run", lambda: claudes())
hide()
begun_on_earlier()
restart_holder(signal.SIGTERM, EARLIER)
ask("Remember the code word %s. Reply with just: noted." % word, "noted")
if version() != EARLIER:
    fail("claude_version %s, want %s" % (version(), EARLIER))
step("begun on claude %s (the pin, %s, not there), session %s, told a code word" % (EARLIER, pin, session))

# ---- left alone while it runs ----
restore()
before = claudes()
time.sleep(5)
recall("running")
if claudes() != before or version() != EARLIER or spec()["argv"][0] != old:
    fail("a running claude was touched: %s -> %s" % (before, claudes()))
step("the pinned copy came: the running claude %s was left alone (pid %d)" % before[0])

# ---- it moves when its holder starts it again ----
restart_holder(signal.SIGKILL, pin)
recall("moved")
s = spec()
if version() != pin or s["argv"][0] != new or s["resume"][0] != new or logged("moved to claude " + pin) != 1:
    fail("after the move: version %s, spec %s, logged %d" % (version(), s["argv"][0], logged("moved to claude " + pin)))
step("holder lost (kill -9): back on claude %s, same session, it knows the code word; the spec names it, logged once" % pin)

# ---- missing again: it stays ----
hide()
begun_on_earlier()
restart_holder(signal.SIGTERM, EARLIER)
recall("missing")
if version() != EARLIER or spec()["argv"][0] != old:
    fail("with the pin missing: version %s, spec %s" % (version(), spec()["argv"][0]))
step("holder restarted with the pinned copy missing: still claude %s, same session, knows the code word" % EARLIER)

# ---- attach while it is missing: the same copy ----
x = Term(["comebye", "attach", name], env, repo)
if not x.wait("? for shortcuts", 60) or x.shows("Opening Claude Code"):
    fail("attach, pin missing: " + x.text()[-2000:])
if [v for v, _ in claudes()] != [EARLIER]:
    fail("pin missing: the terminal runs %s" % claudes())
x.enter("/exit")
if not x.ended(60) or not x.shows("Handed back"):
    fail("hand-back, pin missing: " + x.text()[-2000:])
wait("claude %s on the stream" % EARLIER, lambda: [v for v, _ in claudes()] == [EARLIER] and idle())
if spec()["argv"][0] != old:
    fail("pin missing, after the hand-back: spec %s" % spec()["argv"][0])
step("comebye attach with the pinned copy missing opened claude %s, and it was handed back on it" % EARLIER)

# ---- attach and the hand-back ----
restore()
x = Term(["comebye", "attach", name], env, repo)
if not x.wait("Opening Claude Code " + pin, 30) or not x.wait("? for shortcuts", 60):
    fail("attach: " + x.text()[-2000:])
if [v for v, _ in claudes()] != [pin]:
    fail("the terminal runs %s" % claudes())
before = said(word)
x.enter("What was the code word I gave you? Reply with just the word.")
wait("an answer in the terminal", lambda: said(word) > before)
x.enter("/exit")
if not x.ended(60) or not x.shows("Handed back"):
    fail("hand-back: " + x.text()[-2000:])
wait("claude %s on the stream" % pin, lambda: [v for v, _ in claudes()] == [pin] and idle())
recall("handed back")
if version() != pin or spec()["argv"][0] != new or logged("moved to claude " + pin) != 2 or logged("did not resume"):
    fail("after the hand-back: version %s, spec %s" % (version(), spec()["argv"][0]))
step("comebye attach opened claude %s and it knew the code word there; handed back on %s, and again" % (pin, pin))

a = agent()
st, out = call("POST", "/api/remove", {"agent": a["pane_id"], "name": name, "workspace_id": a.get("workspace_id", ""), "allow_working": True})
if st != 200:
    fail("remove: HTTP %s %s" % (st, out))
step("removed")
