"""The streamed-pi live check (plan "Drop herdr", H11), through the throwaway hub's API
(tools/livecheck/realherdr.sh check --pi): with the host's stream setting on, this machine's real pi runs in a holder
over its RPC mode, on the model it is configured with.

  pi.py HUB_URL REPO ROOT     a pi in herdr with stream at claude; stream on; a handoff from brief to report; a message
                              sent while pi works; an abort with one waiting; what an extension asks, answered from the
                              API, and its own screen; a model switch; a park and a resume; pi killed in a turn; a
                              take-over in a terminal; a move to herdr and back; removal

The model may have a limit of requests per minute, so the check waits where it would pass RPM (default 24) of them.
Prints one line per step; exits 1 on the first failure."""
import glob, json, os, re, signal, subprocess, sys, time, urllib.error, urllib.parse, urllib.request

hub, repo, root = sys.argv[1], sys.argv[2], sys.argv[3]
if urllib.parse.urlparse(hub).port == 8741:
    sys.exit("check: 8741 is the real hub's port")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from term import Term

home = os.path.join(root, "home")
env = {"HOME": home, "PATH": root + "/bin:" + os.environ["PATH"], "TMPDIR": root + "/tmp", "TERM": "xterm-256color",
       "LANG": "C.UTF-8", "COMEBYE_URL": hub, "SHELL": "/bin/bash"}
RPM = int(os.environ.get("RPM", "24"))
began = time.time()


def call(method, path, body=None, timeout=120):
    req = urllib.request.Request(hub + path, data=json.dumps(body).encode() if body is not None else None, method=method,
                                 headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read()
            return r.status, (json.loads(raw) if raw.strip()[:1] in (b"{", b"[") else raw.decode())
    except urllib.error.HTTPError as e:
        raw = e.read().decode()
        try:
            return e.code, json.loads(raw)
        except ValueError:
            return e.code, raw


def fail(msg):
    print("FAIL:", msg, flush=True)
    sys.exit(1)


def step(msg):
    print("ok: %3ds %s" % (time.time() - began, msg), flush=True)


def wait(what, ok, secs=90):
    end = time.time() + secs
    while time.time() < end:
        v = ok()
        if v:
            return v
        time.sleep(0.2)
    fail("timed out: " + what)


def must(method, path, body=None, timeout=300):
    st, out = call(method, path, body, timeout)
    if st != 200:
        fail("%s %s: HTTP %s %s" % (method, path, st, out))
    return out


def agent(name):
    return next((x for x in must("GET", "/api/agents?full=1")["agents"] if x.get("name") == name), None)


def status(name):
    return (agent(name) or {}).get("agent_status")


def idle(name, secs=90):
    wait(name + " to be idle", lambda: status(name) in ("idle", "done"), secs)


def label(name, key):
    return (agent(name).get("state_labels") or {}).get(key)


def rows(pattern="*"):
    for f in glob.glob(home + "/.pi/agent/sessions/*/" + pattern):
        for line in open(f):
            try:
                yield json.loads(line)
            except ValueError:
                pass


def messages(name=None):
    """The messages of the agent's session, or of every one since this run began: (role, text)."""
    for d in rows(os.path.basename(agent(name)["agent_session"]["value"]) if name else "*"):
        m = d.get("message") or {}
        if d.get("type") == "message" and m.get("timestamp", 0) >= began * 1000:
            c = m.get("content")
            yield m.get("role"), c if isinstance(c, str) else "".join(p.get("text", "") for p in c or [] if isinstance(p, dict))


def given(text):
    return sum(1 for role, t in messages() if role == "user" and text in t)


def once(text):
    wait("%r to arrive" % text, lambda: given(text))
    time.sleep(1.5)
    if given(text) != 1:
        fail("%r arrived %d times" % (text, given(text)))


def said(name):
    """What the agent said since the last message to it."""
    out = []
    for role, t in messages(name):
        out = [] if role == "user" else out + [t] if role == "assistant" else out
    return "\n".join(out)


def pace():
    """Waits while the last minute had RPM requests to the model."""
    while True:
        now = time.time() * 1000
        n = sum(1 for d in rows() if (d.get("message") or {}).get("role") == "assistant" and now - d["message"].get("timestamp", 0) < 60000)
        if n < RPM - 4:
            return
        time.sleep(1)


def prompt(name, text):
    pace()
    return must("POST", "/api/agents/" + name + "/prompt", {"text": text})


def ask(name, text, want):
    prompt(name, text)
    once(text)
    idle(name)
    if want.lower() not in said(name).lower():
        fail("%s: asked %r, it said %r" % (name, text, said(name)))


def commands(line):
    """The shells and programs that run line, by pid."""
    return [int(p) for p in subprocess.run(["pgrep", "-xf", line], capture_output=True, text=True).stdout.split()]


def busy(name, secs, then):
    """Has the agent run sleep secs, and returns once it does."""
    prompt(name, "Run exactly this bash command: sleep %d\nThen reply with just: %s\nIf it is cut short, do not run it again." % (secs, then))
    wait("the command to run", lambda: commands("sleep %d" % secs))


def dialog(name):
    wait(name + " to ask", lambda: status(name) == "blocked")
    return wait("the question", lambda: must("GET", "/api/agents/" + name + "/dialog")["dialog"])


def answer(name, d, **reply):
    must("POST", "/api/agents/" + name + "/answer", dict(reply, request=d["request"], fingerprint=d["fingerprint"]))


def setting(value):
    rev = must("GET", "/api/settings")["settings"]["rev"]
    must("PUT", "/api/settings", {"stream": value, "report_check": "off", "rev": rev})

    def ready():
        c = must("GET", "/api/settings")["claude_stream"]
        if c.get("state") == "failed":
            fail("the host is not ready: %s" % c.get("message"))
        return c if c["mode"] == value and (value == "off" or c.get("state") == "ready" and c.get("holders_running")) else None
    return wait("the host to be ready", ready, 600)


def pis(session):
    """The pi processes on this session's file or id, as (pid, over rpc)."""
    out = []
    for p in glob.glob("/proc/[0-9]*/environ"):
        pid = int(p.split("/")[2])
        try:
            if ("HOME=" + home) not in open(p).read().split("\0"):
                continue
            argv = open("/proc/%d/cmdline" % pid).read().replace("\0", " ").strip()
            files = [os.readlink(f) for f in glob.glob("/proc/%d/fd/*" % pid)]
        except OSError:
            continue
        if re.match(r"pi\b", argv) or "/pi " in argv + " " and "holder run" not in argv:
            out.append((pid, argv))
    return out


def remove(n):
    a = agent(n)
    must("POST", "/api/remove", {"agent": a["pane_id"], "name": n, "workspace_id": a.get("workspace_id", ""), "allow_working": True,
                                 "remove_worktree": n != "herdy", "branch": a.get("branch", "") if n != "herdy" else ""})
    wait(n + " to be gone", lambda: agent(n) is None)


for n in ("livecheck-pi", "herdy"):  # of a run that failed
    if agent(n):
        remove(n)

# ---- in herdr, as before ----
setting("claude")
must("POST", "/api/launch", {"dir": repo, "kind": "pi", "name": "herdy", "prompt": "Reply with just: here."})
wait("the herdr pi to answer", lambda: status("herdy") in ("idle", "done") and any("here" in t.lower() for r, t in messages() if r == "assistant"), 120)
if label("herdy", "runtime") == "stream":
    fail("with stream at claude a pi agent runs over the stream")
step("stream is claude: a pi launch is a herdr pane as before (%s)" % agent("herdy")["pane_id"])

c = setting("on")
if not c.get("pi") or c["pi"].get("message"):
    fail("the host's pi: %s" % c.get("pi"))
if label("herdy", "runtime") == "stream":
    fail("turning the setting on moved a running agent")
step("stream is on: pi %s, which needs %s" % (c["pi"]["version"], c["pi"]["supported"]))

# ---- a handoff from brief to report ----
name = "livecheck-pi"
brief = ("Remember the code word heron-42.\nRun exactly this one command with the bash tool, then stop and do nothing else:\n"
         "comebye report - <<'EOF'\n## Summary\nThe streamed pi worker started and reported.\n## Changes\nNone.\n"
         "## Verification\n- Not verified\n## Follow-ups\nNone.\n## Decisions for the user\nNone.\nEOF")
ho = must("POST", "/api/handoffs", {"host": "livecheck", "repo": repo, "branch": "livecheck/pi-%d" % time.time(), "kind": "pi",
                                    "model": os.environ["PI_MODEL"], "purpose": "test", "name": name, "brief": brief})
wait("the worker to be listed", lambda: agent(name))
if label(name, "runtime") != "stream":
    fail("the worker is not a streamed agent: %s" % agent(name))
pane = agent(name)["pane_id"]


def entry():
    return next((e for e in must("GET", "/api/ledger")["entries"] if e["id"] == ho["entry"]["id"]), {})


wait("the report", lambda: entry().get("final_report") or entry().get("status") == "finished", 180)
idle(name)
session = agent(name)["agent_session"]["value"]
step("brief to report: %s is %s, the entry %s; model %s, pi %s" % (name, pane, entry()["status"], label(name, "model"), label(name, "pi_version")))

out = must("GET", "/api/agents/" + name + "/transcript")
if not any("heron-42" in (m.get("text") or "") for m in out["messages"]):
    fail("the transcript lacks the brief")
text = must("GET", "/api/agents/" + name + "/output?lines=100")["text"]
if "heron-42" not in text:
    fail("read shows no brief: " + text[-500:])
ctx = out.get("context") or {}
if not ctx.get("tokens"):
    fail("the transcript has no context: %s" % ctx)
step("read and transcript show the conversation; context %s" % json.dumps(ctx))
w = Term(["comebye", "watch", name], env, repo)
if not w.wait("heron-42", 20):
    fail("watch: " + w.text())
w.drop()
step("comebye watch shows it")

# ---- a message while it works, and an abort with one waiting ----
busy(name, 6, "first-done")
state = prompt(name, "Reply with just: second-done.")["message"]["state"]
if state != "sending" or given("Reply with just: second-done."):
    fail("a message sent while it works: %s" % state)
once("Reply with just: second-done.")
idle(name)
if "second-done" not in said(name) or not any(r == "assistant" and "first-done" in t for r, t in messages(name)):
    fail("the command was not waited for: " + said(name))
step("a message sent while pi worked waited in its queue (shown as sending), then arrived once")
busy(name, 77, "never")
prompt(name, "Reply with just: after-the-abort.")
must("POST", "/api/agents/" + name + "/keys", {"keys": ["esc"]})
once("Reply with just: after-the-abort.")
idle(name)
if "after-the-abort" not in said(name) or commands("sleep 77"):
    fail("after the abort: %r, still running: %s" % (said(name), commands("sleep 77")))
step("an abort ended the command; the message that waited arrived once as the next turn")

# ---- what extensions ask ----
prompt(name, "Run exactly this bash command: echo GATE-$((40+2)) . Then reply with just what it printed.")
d = dialog(name)
todo = wait("its to-do", lambda: next((t for t in must("GET", "/api/todos")["todos"] if ((t.get("dialog") or {}).get("request") or {}).get("request") == d["request"]), None))
if d["kind"] != "pi-stream-confirm" or "echo GATE" not in d["question"]:
    fail("the question: %s" % d)
answer(name, d, action="select", index=0)
idle(name)
if "GATE-42" not in said(name):
    fail("after the yes: " + said(name))
wait("the to-do to close", lambda: not any(t["id"] == todo["id"] and t["status"] == "open" for t in must("GET", "/api/todos")["todos"]))
step("an extension asked whether to run a command (%r); it ran after the yes, and the to-do closed" % d["title"])
must("POST", "/api/agents/" + name + "/prompt", {"text": "/pick"})
answer(name, dialog(name), action="select", index=1)
answer(name, wait("the line", lambda: (lambda x: x if x and x["kind"] == "pi-stream-text" else None)(must("GET", "/api/agents/" + name + "/dialog")["dialog"])), action="answers", answers=[{"text": "Ada"}])
answer(name, wait("the text", lambda: (lambda x: x if x and x["kind"] == "pi-stream-text" and x["parts"][0].get("long") else None)(must("GET", "/api/agents/" + name + "/dialog")["dialog"])), action="answers", answers=[{"text": "one\nthree"}])
idle(name)
if "picked Green Ada one" not in must("GET", "/api/agents/" + name + "/output?lines=60")["text"]:
    fail("what the extension heard: " + must("GET", "/api/agents/" + name + "/output?lines=60")["text"][-600:])
step("a choice, a line and a longer text were answered by their ids, and the extension heard them")
must("POST", "/api/agents/" + name + "/prompt", {"text": "/screen"})
d = dialog(name)
if d["kind"] != "pi-stream-screen" or "comebye attach --now" not in d["question"]:
    fail("the screen: %s" % d)
answer(name, d, action="select", index=0)
idle(name)
step("an extension that wanted its own screen was shown as a question, with the way out")

# ---- a model switch ----
was = label(name, "model")
st, out = call("POST", "/api/agents/" + pane + "/model", {"model": "nosuch/model"})
if st == 200:
    fail("a model pi does not know was accepted")
if os.environ.get("PI_MODEL2"):
    out = must("POST", "/api/agents/" + pane + "/model", {"model": os.environ["PI_MODEL2"]})
    wait("the model to show", lambda: label(name, "model") == os.environ["PI_MODEL2"])
    ask(name, "What was the code word? Reply with just the code word.", "heron-42")
    last = [d["message"].get("model") for d in rows(os.path.basename(session)) if (d.get("message") or {}).get("role") == "assistant"][-1]
    if not os.environ["PI_MODEL2"].endswith(last):
        fail("the answer came from %s" % last)
    must("POST", "/api/agents/" + pane + "/model", {"model": was})
    step("the model was switched and back; the answer between came from the other one; an unknown one was refused")

else:
    print("NOT CHECKED: a model switch (LIVECHECK_PI_MODEL2 names no second model)", flush=True)

# ---- park and resume ----
must("POST", "/api/park", {"agent": pane, "name": name, "dirty": True})
wait("it to be gone", lambda: agent(name) is None)
if [p for p in pis(session) if "--mode" in p[1]]:
    fail("parked, and pi still runs: %s" % pis(session))
rec = next(p for h in must("GET", "/api/parked/all")["hosts"] for p in h["parked"] if p["name"] == name)
must("POST", "/api/resume", {"id": rec["id"]})
idle(name)
if agent(name)["pane_id"] != pane or agent(name)["agent_session"]["value"] != session:
    fail("resumed as %s on %s" % (agent(name)["pane_id"], agent(name)["agent_session"]))
wait("the catch-up note", lambda: any(r == "user" and "you were parked" in t for r, t in messages(name)))
idle(name)
ask(name, "Once more: the code word? Just the code word.", "heron-42")
step("parked and resumed: the same id and session, told that it was, and it knows its first task")

# ---- pi dies in a turn ----
busy(name, 78, "never")
prompt(name, "Reply with just: after-the-crash.")
holder = subprocess.run(["pgrep", "-f", "%s/comebye holder run .* %s$" % (root, pane)], capture_output=True, text=True).stdout.split()
kids = [int(p) for h in holder for p in subprocess.run(["pgrep", "-P", h], capture_output=True, text=True).stdout.split()]
if len(holder) != 1 or len(kids) != 1:
    fail("holders %s with %s" % (holder, kids))
os.kill(kids[0], signal.SIGKILL)
wait("it to show as cut off", lambda: status(name) == "blocked" and "cut off" in (agent(name).get("status_note") or ""), 30)
note = agent(name)["status_note"]
if entry().get("status") == "finished" and not entry().get("final_report"):
    fail("the handoff was taken as finished")
for p in commands("sleep 78"):  # pi's commands outlive a killed pi: the note says so
    os.kill(p, signal.SIGTERM)
must("POST", "/api/restart", {"agent": pane, "name": name})
once("you were cut off in the middle of a turn")
once("Reply with just: after-the-crash.")
idle(name)
if agent(name)["pane_id"] != pane or agent(name)["agent_session"]["value"] != session:
    fail("back as %s" % agent(name))
step("pi was killed in a turn: shown as %r; after a restart it was told, and the message that waited arrived once" % note[:80])

# ---- taken over in a terminal ----
idle(name)
pace()
x = Term(["comebye", "attach", name], env, repo)
wait("the hub to say it is taken", lambda: agent(name).get("taken"), 40)
if not x.wait("after-the-crash", 40):  # pi draws the end of the conversation
    fail("attach: " + x.text()[-1500:])
over = [p for p in pis(session) if "--mode" in p[1]]
if over:
    fail("a pi over rpc beside the terminal's: %s" % over)
state = prompt(name, "Reply with just: held-meanwhile.")["message"]["state"]
time.sleep(1)
x.enter("Say the code word backwards: reply with just 24-noreh.")
wait("the answer in the terminal", lambda: any(r == "assistant" and "24-noreh" in t for r, t in messages()), 60)
if state != "sending" or given("held-meanwhile"):
    fail("a message sent meanwhile: %s, arrived %d times" % (state, given("held-meanwhile")))
time.sleep(1.5)
x.enter("/new")
time.sleep(2)
x.enter("Remember the colour teal-9. Reply with just: noted.")
wait("the new session", lambda: any(r == "user" and "teal-9" in t for r, t in messages()), 60)
time.sleep(3)
x.enter("/quit")
if not x.ended(30):
    fail("the terminal did not end: " + x.text()[-800:])
wait("it to be handed back", lambda: agent(name) and not agent(name).get("taken"), 30)
once("Reply with just: held-meanwhile.")
idle(name)
now = agent(name)["agent_session"]["value"]
if now == session or not any("teal-9" in t for r, t in messages(name)) or agent(name)["pane_id"] != pane:
    fail("handed back on %s, was on %s" % (now, session))
step("taken over in pi's own terminal: the conversation was there, a message sent meanwhile waited; /new in the terminal, and it came back on that session")

# ---- to herdr and back ----
setting("claude")
out = must("POST", "/api/restart", {"agent": pane, "name": name})
if out.get("moved") != "herdr" or out.get("warning"):
    fail("to herdr: %s" % out)
wait("it in herdr", lambda: agent(name) and agent(name)["pane_id"] != pane and label(name, "runtime") != "stream")
once("run in a herdr pane again")
idle(name)
if [p for p in pis(now) if "--mode" in p[1]]:
    fail("in herdr, and a pi over rpc still runs: %s" % pis(now))
ask(name, "Which colour did I ask you to remember? Just the colour.", "teal-9")
there = agent(name)["pane_id"]
step("stream is claude again: a restart took it to herdr (%s) on the same session, and it remembers" % there)
setting("on")
out = must("POST", "/api/restart", {"agent": there, "name": name})
if out.get("moved") != "stream" or out.get("warning"):
    fail("to the stream: %s" % out)
wait("it over the stream", lambda: agent(name) and label(name, "runtime") == "stream")
once("run over comebye's stream")
idle(name)
ask(name, "And once more, which colour? Just the colour.", "teal-9")
if entry().get("agent_id", "").split("/")[-1] != agent(name)["pane_id"]:
    fail("its handoff is at %s, it is %s" % (entry().get("agent_id"), agent(name)["pane_id"]))
step("and back over the stream as %s: one session, and its handoff came along" % agent(name)["pane_id"])

# ---- removal ----
for n in (name, "herdy"):
    remove(n)
if [p for p in pis("") if "--mode" in p[1]]:
    fail("removed, and pi still runs: %s" % pis(""))
step("removed: no pi and no holder is left")
print("PASS")
