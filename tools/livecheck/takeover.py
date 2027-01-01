"""The take-over live check (plan "Drop herdr", H9; tools/livecheck/realherdr.sh check --takeover): a real claude,
streamed on the throwaway hub, is watched (comebye watch) and taken over (comebye attach) on ptys, typed in, handed
back, dropped and killed, on its own session. Prints a line per step; exits 1 on the first failure. What attach and
watch drew is kept in ROOT/tmp/takeover-{attach,watch}.txt. Of a run that fails, what tells why outlives the throwaway
root, in a directory of its own (under $LIVECHECK_KEEP, else the temporary directory) that the run names: claude's
transcripts, the holders' journals, the hub's log and what the terminals showed.

  takeover.py HUB_URL REPO ROOT"""
import glob, json, os, shutil, signal, subprocess, sys, tempfile, time, traceback, urllib.error, urllib.request

sys.dont_write_bytecode = True
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from term import Term, alive

hub, repo, root = sys.argv[1:4]
if hub.endswith(":8741"):
    sys.exit("check: 8741 is the real hub's port")
name = "livecheck-attach"
env = {"HOME": root + "/home", "PATH": root + "/bin:" + os.environ["PATH"], "TMPDIR": root + "/tmp", "TERM": "xterm-256color",
       "LANG": "C.UTF-8", "COMEBYE_URL": hub, "SHELL": "/bin/bash"}


def call(method, path, body=None):
    req = urllib.request.Request(hub + path, data=json.dumps(body).encode() if body is not None else None, method=method,
                                 headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=120) as r:
            raw = r.read()
            return r.status, (json.loads(raw) if raw.strip()[:1] in (b"{", b"[") else raw.decode())
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()


def agent():
    _, a = call("GET", "/api/agents?full=1")
    return next((x for x in a["agents"] if x["name"] == name), None)


def keep():
    """Copies what tells why a run failed out of the throwaway root."""
    d = tempfile.mkdtemp(prefix="takeover-failed.", dir=os.environ.get("LIVECHECK_KEEP") or None)
    state = root + "/home/.local/state/comebye"
    for src, dst in ((root + "/home/.claude/projects", "transcripts"), (state + "/holders", "holders")):
        if os.path.isdir(src):
            shutil.copytree(src, d + "/" + dst, ignore=lambda at, names: [n for n in names if not (os.path.isdir(at + "/" + n) or os.path.isfile(at + "/" + n))])
    for src in (root + "/hub.log", state + "/messages.json"):
        if os.path.isfile(src):
            shutil.copy(src, d)
    for t in ("x", "y", "w"):  # the newest attach, the second one, watch
        if t in globals():
            open("%s/terminal-%s.txt" % (d, t), "w").write(globals()[t].text())
    print("kept: " + d, flush=True)


def fail(msg):
    try:
        keep()
    except Exception as e:  # the failure itself is still told
        print("not all kept: %s" % e, flush=True)
    print("FAIL:", msg, flush=True)
    sys.exit(1)


sys.excepthook = lambda kind, e, tb: (traceback.print_exception(kind, e, tb), fail("%s: %s" % (kind.__name__, e)))


def step(msg):
    print("ok:", msg, flush=True)


def wait(what, ok, secs=120):
    end = time.time() + secs
    while time.time() < end:
        v = ok()
        if v:
            return v
        time.sleep(0.3)
    try:
        last = texts(session())[-1:]
    except Exception:  # no agent, no session
        last = []
    fail("timed out: %s (claude last said: %s)" % (what, last))


def allow():
    _, d = call("GET", "/api/agents/" + name + "/dialog")
    d = d.get("dialog") if isinstance(d, dict) else None
    if d and d.get("answerable"):
        yes = next(i for i, o in enumerate(d["options"]) if o["label"].lower().startswith("yes"))
        call("POST", "/api/agents/" + name + "/answer", {"action": "select", "index": yes, "fingerprint": d["fingerprint"]})


def idle():
    a = agent()
    if a["agent_status"] == "blocked":
        allow()
    return a["agent_status"] == "idle" and not a.get("taken")


def taken():
    return bool(agent().get("taken"))


def prompt(text):
    st, out = call("POST", "/api/agents/" + name + "/prompt", {"text": text})
    if st != 200:
        fail("prompt: HTTP %s %s" % (st, out))
    return out["message"]["state"]


def session():
    return agent()["agent_session"]["value"]


def rows(sid):
    for f in glob.glob(root + "/home/.claude/projects/*/" + sid + ".jsonl"):
        for line in open(f):
            try:
                yield json.loads(line)
            except ValueError:
                pass


def given(text):
    """How often claude was given text as a message, in every session."""
    n = 0
    for f in glob.glob(root + "/home/.claude/projects/*/*.jsonl"):
        for d in rows(os.path.basename(f)[:-6]):
            att = d.get("attachment") or {}
            if d.get("type") == "user" and not d.get("isMeta"):
                n += text in json.dumps(d["message"]["content"])
            elif d.get("type") == "attachment" and att.get("type") == "queued_command":
                n += text in json.dumps(att.get("prompt", ""))
    return n


def texts(sid):
    return [b["text"] for d in rows(sid) if d.get("type") == "assistant" for b in d["message"]["content"] if b.get("type") == "text"]


def said(text, sid=None):
    return any(d.get("type") == "assistant" and text.lower() in json.dumps(d["message"]["content"]).lower() for d in rows(sid or session()))


def attach(*args):
    return Term(["comebye", "attach", name, *args], env, repo)


def claudes():
    """The claude processes on the agent's session, as (pid, streamed)."""
    out = []
    for p in glob.glob("/proc/[0-9]*/cmdline"):
        try:
            argv = open(p).read().split("\0")
        except OSError:
            continue
        if argv[0].startswith(root + "/claude/") and "auth" not in argv and os.path.exists(p):
            if alive(int(p.split("/")[2])):
                out.append((int(p.split("/")[2]), "-p" in argv))
    return out


def sleeping(n):
    """The sleep commands of this run: another may go on beside it."""
    out = []
    for p in subprocess.run(["pgrep", "-f", "^sleep %d$" % n], capture_output=True, text=True).stdout.split():
        try:
            mine = ("HOME=" + root + "/home").encode() in open("/proc/%s/environ" % p, "rb").read().split(b"\0")
        except OSError:
            continue
        if mine:
            out.append(p)
    return out


READY = "? for shortcuts"

# ---- a streamed agent ----
_, cur = call("GET", "/api/settings")
st, out = call("PUT", "/api/settings", {"claude_stream": True, "report_check": "off", "rev": cur["settings"]["rev"]})
if st != 200:
    fail("setting: HTTP %s %s" % (st, out))
wait("the host ready for streamed agents", lambda: (lambda c: c.get("state") == "ready" and c.get("holders_running"))(call("GET", "/api/settings")[1]["claude_stream"]), 600)
if agent():
    fail(name + " is there already (stop and start the harness)")
st, out = call("POST", "/api/launch", {"dir": repo, "kind": "claude", "model": "haiku", "name": name, "trust": True,
                                       "prompt": "Remember the code word heron-42. Reply with just: noted."})
if st != 200:
    fail("launch: HTTP %s %s" % (st, out))
wait("the first answer", lambda: idle() and said("noted"))
first = session()
step("stream: %s runs over the stream on session %s" % (name, first))

# ---- watch ----
w = Term(["comebye", "watch", name], env, repo)
if not w.wait("noted", 20):
    fail("watch: " + w.text())
w.type("this goes nowhere\r")

# ---- an agent may not ----
r = subprocess.run(["comebye", "attach", name], env=dict(env, COMEBYE_AGENT_ID=agent()["pane_id"]), capture_output=True, text=True)
if r.returncode == 0 or "user's alone" not in r.stderr:
    fail("attach from an agent: %s %s" % (r.returncode, r.stderr))
step("refused: attach from an agent: %s" % r.stderr.strip())

# ---- attach waits for the turn ----
prompt("Run exactly this with the Bash tool: sleep 8; echo slept . Then reply with just: turn-over.")
wait("it to work", lambda: agent()["agent_status"] in ("working", "blocked"))
x = attach()
if not x.wait("waiting for its turn to end", 20):
    fail("attach does not say it waits: " + x.text())
while_waiting = prompt("Sent while attach waited. Reply with just: first-queued.")
wait("the turn to end and the terminal to have it", lambda: taken() or (agent()["agent_status"] == "blocked" and allow()))
if not said("turn-over"):
    fail("attach did not wait for the turn's end")
if not x.wait(READY, 40):
    fail("attach: no claude: " + x.text()[-2000:])
a = agent()
if [s for _, s in claudes()] != [False]:
    fail("not exactly one claude, the terminal's: %s" % claudes())
step("attach: waited for the turn, then opened claude's interface on it; the app shows taken %s, status %s" % (a["taken"], a["agent_status"]))

# ---- while it is taken ----
y = attach()
if not y.ended(20) or not y.shows("already taken over in another terminal"):
    fail("a second attach: " + y.text())
step("two at once: the second is refused: " + y.text().strip().splitlines()[-1])
state = prompt("Sent during the take-over. Reply with just: second-queued.")
if state != "sending" or given("Sent during the take-over") or given("Sent while attach waited"):
    fail("a message during the take-over: state %s" % state)
st, out = call("POST", "/api/agents/" + name + "/keys", {"keys": ["esc"]})
if st != 409 or "taken_over" not in str(out):
    fail("Esc from the app: HTTP %s %s" % (st, out))
time.sleep(2)
at = len(x.raw)
x.enter("Remember a colour too: teal-9. What was the code word? Reply with it twice, joined by a plus sign, nothing else.")
wait("an answer in the terminal", lambda: said("heron-42+heron-42", first), 60)
if not w.wait("heron-42+heron-42", 20):
    fail("watch does not show the terminal's conversation")
step("typed in the terminal: it knew the code word (the same conversation), and watch showed it; messages from the app wait (%s)" % state)

# ---- Ctrl+Z ----
x.type("\x1a")
time.sleep(2)
if not alive(x.pid):
    fail("Ctrl+Z ended attach")
if taken():
    step("Ctrl+Z: still taken over, attach is still there")
else:
    fail("Ctrl+Z gave the agent back")
for pid, _ in claudes():
    os.kill(pid, signal.SIGCONT)
os.kill(x.pid, signal.SIGCONT)
time.sleep(2)

# ---- hand back ----
x.enter("/exit")
if not x.ended(40) or not x.shows("Handed back"):
    fail("quit: " + x.text()[-1500:])
open(root + "/tmp/takeover-attach.txt", "w").write(x.text())
wait("the held messages answered", lambda: idle() and said("first-queued") and said("second-queued"), 180)
time.sleep(4)
n = [given("Sent while attach waited"), given("Sent during the take-over")]
if n != [1, 1] or session() != first or [s for _, s in claudes()] != [True]:
    fail("after the hand-back: given %s, session %s, claudes %s" % (n, session(), claudes()))
step("handed back: the stream has it again on the same session; both messages arrived, once each")
prompt("Which colour did I ask you to remember? Reply with just the colour.")
wait("it to know what was typed", lambda: idle() and said("teal"), 90)
step("stream again: it knows what was typed in the terminal")

# ---- --now, /clear, and the terminal drops ----
prompt("Without any tools, write a 3000-word story about a lighthouse keeper, in full.")
wait("it to work", lambda: agent()["agent_status"] == "working")
time.sleep(3)
x = attach("--now")
t0 = time.time()
if not x.wait(READY, 40):
    fail("--now: " + x.text()[-1500:])
step("--now: interrupted it and had the agent after %.1f s" % (time.time() - t0))
x.enter("/clear")
second = wait("the new session", lambda: session() != first and session(), 30)
time.sleep(1)
x.enter("The new code word is crane-7. Reply with just: kept.")
wait("an answer in the new session", lambda: said("kept", second), 60)
state = prompt("Sent before the terminal dropped. Reply with just: third-queued.")
x.drop()
wait("the holder to take it back", lambda: not taken(), 40)
wait("the held message answered", lambda: idle() and said("third-queued", second), 120)
if given("Sent before the terminal dropped") != 1 or session() != second or [s for _, s in claudes()] != [True]:
    fail("after the drop: given %s, session %s, claudes %s" % (given("Sent before the terminal dropped"), session(), claudes()))
step("/clear then a dropped terminal: the holder took it back by itself on the new session %s; the message arrived once" % second)
prompt("What is the code word? Reply with just the code word.")
wait("the new session's code word", lambda: idle() and said("crane-7", second) and not said("heron-42", second), 90)

# ---- attach killed ----
x = attach()
if not x.wait(READY, 40):
    fail("attach again: " + x.text()[-1500:])
x.kill()
wait("the holder to take it back", lambda: not taken() and [s for _, s in claudes()] == [True], 40)
step("attach killed (kill -9): its claude ended too and the holder took the agent back")

# ---- background work ----
prompt("Use the Bash tool with run_in_background set to true to run exactly: sleep 7171 . Then reply with just: bg-on.")
wait("the background task", lambda: idle() and sleeping(7171) and agent().get("background"))
x = attach()
if not x.wait("[y/N]", 30):
    fail("attach did not ask about the background task: " + x.text())
asked = x.text().strip()
x.enter("n")
if not x.ended(20) or taken() or not sleeping(7171):
    fail("a no changed something: " + x.text())
step("background work: attach asks, and a no leaves it running: " + " / ".join(asked.splitlines()))
x = attach()
x.wait("[y/N]", 30)
x.enter("y")
if not x.wait(READY, 40):
    fail("attach after the yes: " + x.text()[-1500:])
gone = not sleeping(7171)
time.sleep(2)
x.enter("Use the Bash tool with run_in_background set to true to run exactly: sleep 7272 . Then reply with just: bg-two.")
for _ in range(40):
    if sleeping(7272):
        break
    if x.shows("Do you want to proceed?"):
        x.type("\r")
    time.sleep(1)
if not sleeping(7272):
    fail("no background task in the terminal: " + x.text()[-1500:])
wait("the terminal's turn to end", lambda: said("bg-two", second), 60)
time.sleep(1)
x.enter("/exit")
time.sleep(2)
quit_text = x.text()[-700:]
if alive(x.pid) and taken():
    x.type("\r")  # claude asks whether to leave with a task running
if not x.ended(40):
    fail("quit with a background task: " + x.text()[-1500:])
wait("the hand-back", lambda: not taken(), 30)
after = sleeping(7272)
prompt("Is the sleep 7272 background task still running? Say what you were told about it, in one sentence.")
wait("an answer", lambda: idle(), 90)
last = texts(second)[-1]
step("a background task: started on the stream, %s by the take-over; started in the terminal, %s by the hand-back. The agent says: %s"
     % ("stopped" if gone else "SURVIVED", "stopped" if not after else "SURVIVED", last))

# ---- removed while taken ----
x = attach()
if not x.wait(READY, 40):
    fail("attach for the removal: " + x.text()[-1500:])
w.type("\x03")
w.ended(10)
open(root + "/tmp/takeover-watch.txt", "w").write(w.text())
if w.shows("this goes nowhere") or given("this goes nowhere"):
    fail("what was typed at watch went somewhere")
st, out = call("POST", "/api/remove", {"agent": agent()["pane_id"], "name": name, "workspace_id": "", "allow_working": True, "remove_worktree": False, "branch": ""})
if st != 200:
    fail("remove: HTTP %s %s" % (st, out))
wait("it to be gone, its claude too", lambda: agent() is None and not claudes(), 40)
step("removed while taken over: its claude in the terminal was ended")
recs = json.load(open(root + "/home/.local/state/comebye/messages.json"))["notices"]
if any(r["state"] != "sent" or r.get("text") for r in recs):
    fail("messages.json: not all sent")
step("messages.json: %d messages, all sent" % len(recs))
print("PASS")
