"""The real-herdr live check, through the throwaway hub's API only (tools/livecheck/realherdr.sh check):
hand off a Claude worker, prompt it, read its screen, optionally answer a permission it asks, interrupt it, remove it.
Usage: check.py HUB_URL REPO [--answer]. Prints one line per step; exits 1 on the first failure."""
import json, sys, time, urllib.error, urllib.parse, urllib.request

hub, repo = sys.argv[1], sys.argv[2]
answer = "--answer" in sys.argv[3:]
if urllib.parse.urlparse(hub).port == 8741:
    sys.exit("check: 8741 is the real hub's port")


def call(method, path, body=None, timeout=120):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(hub + path, data=data, method=method, headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            raw = r.read()
            return r.status, (json.loads(raw) if raw.strip().startswith(b"{") else raw.decode())
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode()


def agent(name):
    _, a = call("GET", "/api/agents")
    return next((x for x in a.get("agents", []) if x.get("name") == name), None)


def wait(name, ok, what, secs=180):
    end = time.time() + secs
    while time.time() < end:
        a = agent(name)
        if ok(a):
            return a
        time.sleep(1)
    fail(what + " (status " + str((agent(name) or {}).get("agent_status")) + ")")


def screen(name, lines=60):
    _, out = call("GET", "/api/agents/" + name + "/output?lines=" + str(lines))
    return out.get("text", "") if isinstance(out, dict) else str(out)


def fail(msg):
    print("FAIL:", msg)
    sys.exit(1)


def step(msg):
    print("ok:", msg, flush=True)


name = "livecheck-probe"
st, ho = call("POST", "/api/handoffs", {"host": "livecheck", "repo": repo, "branch": "livecheck/probe", "kind": "claude",
                                         "model": "haiku", "purpose": "test", "brief": "Reply with the single word ready, then stop. Do nothing else."}, 300)
if st != 200:
    fail("hand off: HTTP %s %s" % (st, ho))
a = wait(name, lambda a: a and (a.get("agent_status") in ("idle", "done") or a.get("setup")), "hand off: the worker never settled")
if a.get("setup") == "auto_mode":
    # A fresh HOME's first claude (2.1.353) asks whether to make auto mode the default: decline it, as a user would in
    # the app. The brief waited on the prompt queue and goes once the dialog is gone.
    note = ho.get("worker", {}).get("prompt_note", "")
    if "queued" not in note:
        fail("auto mode: the brief was not queued: %s" % ho)
    _, d = call("GET", "/api/agents/" + name + "/dialog")
    d = d.get("dialog") if isinstance(d, dict) else None
    no = next((i for i, o in enumerate((d or {}).get("options", [])) if o["label"].startswith("No")), None)
    if no is None:
        fail("auto mode: no answerable dialog: %s" % d)
    st, out = call("POST", "/api/agents/" + name + "/answer", {"action": "select", "index": no, "fingerprint": d["fingerprint"]})
    if st != 200:
        fail("auto mode: HTTP %s %s" % (st, out))
    wait(name, lambda a: a and a.get("agent_status") in ("idle", "done") and "⏺ ready" in screen(name).lower().replace("●", "⏺"),
         "auto mode: the brief was not answered after the dialog")
    step("auto mode: the startup dialog showed as blocked, %r answered it, and the queued brief was delivered" % d["options"][no]["label"])
    a = agent(name)
elif a.get("setup"):
    fail("hand off: the worker is at a setup screen: %s" % a.get("status_note"))
step("hand off: %s in pane %s (entry %s)" % (name, a.get("pane_id"), ho.get("entry", {}).get("id")))

st, out = call("POST", "/api/agents/" + name + "/prompt", {"text": "Reply with exactly the word pong and nothing else."})
if st != 200:
    fail("prompt: HTTP %s %s" % (st, out))
wait(name, lambda a: a and a.get("agent_status") in ("idle", "done") and "pong" in screen(name).lower(), "prompt: no pong")
step("prompt: the worker answered pong")

text = screen(name)
if "pong" not in text.lower():
    fail("read: the screen does not show the answer")
step("read: /output gives the screen (%d lines)" % len(text.splitlines()))

if answer:
    call("POST", "/api/agents/" + name + "/prompt", {"text": "Use the Bash tool to run exactly this command: touch answered.txt"})
    wait(name, lambda a: a and a.get("agent_status") == "blocked", "answer: the worker never asked permission", 120)
    _, d = call("GET", "/api/agents/" + name + "/dialog")
    d = d.get("dialog") if isinstance(d, dict) else None
    if not d or not d.get("answerable"):
        fail("answer: no answerable dialog: %s" % d)
    yes = next((i for i, o in enumerate(d["options"]) if o["label"].lower().startswith("yes")), 0)
    st, out = call("POST", "/api/agents/" + name + "/answer", {"action": "select", "index": yes, "fingerprint": d["fingerprint"]})
    if st != 200:
        fail("answer: HTTP %s %s" % (st, out))
    wait(name, lambda a: a and a.get("agent_status") in ("idle", "done"), "answer: the worker did not go on", 120)
    step("answer: a %s dialog (%s) answered with %r" % (d.get("kind"), d.get("title") or d.get("question"), d["options"][yes]["label"]))

call("POST", "/api/agents/" + name + "/prompt", {"text": "Count from 1 to 100 slowly: for each number, run the Bash command sleep 2 and then say the number."})
wait(name, lambda a: a and a.get("agent_status") in ("working", "blocked"), "interrupt: the worker never started working", 60)
time.sleep(3)
st, out = call("POST", "/api/agents/" + name + "/keys", {"keys": ["esc"]})
if st != 200:
    fail("interrupt: HTTP %s %s" % (st, out))
wait(name, lambda a: a and a.get("agent_status") not in ("working",), "interrupt: still working", 60)
step("interrupt: esc stopped it (screen says Interrupted: %s)" % ("interrupted" in screen(name).lower()))

a = agent(name)
st, out = call("POST", "/api/remove", {"agent": a["pane_id"], "name": name, "workspace_id": a.get("workspace_id", ""), "allow_working": True})
if st != 200:
    fail("remove: HTTP %s %s" % (st, out))
wait(name, lambda a: a is None, "remove: the worker is still listed", 60)
step("remove: the worker's pane is closed and it is gone from the list")
print("PASS")
