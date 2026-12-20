"""The ssh hop live check (tools/livecheck/realherdr.sh check --hop): comebye attach and watch from a machine other than
the agent's own, on the throwaway hub with a real claude. There is no second machine: a small proxy in front of the hub
tells the client that the agent runs on a peer called "far", and a fake ssh (first on PATH) runs the command it is given
on the same machine, in the same pty, as a real ssh -t would hand it. What it cannot show is a real ssh to a real host.

  hop.py HUB_URL REPO ROOT"""
import glob, http.server, json, os, subprocess, sys, threading, time, urllib.request

sys.dont_write_bytecode = True
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from term import Term, alive

hub, repo, root = sys.argv[1:4]
if hub.endswith(":8741"):
    sys.exit("check: 8741 is the real hub's port")
name = "livecheck-hop"
READY = "? for shortcuts"


def fail(msg):
    print("FAIL:", msg, flush=True)
    sys.exit(1)


def step(msg):
    print("ok:", msg, flush=True)


def call(method, path, body=None):
    req = urllib.request.Request(hub + path, data=json.dumps(body).encode() if body is not None else None, method=method,
                                 headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=120) as r:
        raw = r.read()
        return json.loads(raw) if raw.strip()[:1] in (b"{", b"[") else raw.decode()


def wait(what, ok, secs=120):
    end = time.time() + secs
    while time.time() < end:
        v = ok()
        if v:
            return v
        time.sleep(0.3)
    fail("timed out: " + what)


def agent():
    return next((x for x in call("GET", "/api/agents?full=1")["agents"] if x["name"] == name), None)


# ---- the proxy: the agent is on a peer called "far" ----
class Proxy(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_GET(self):
        req = urllib.request.Request(hub + self.path, headers={k: v for k, v in self.headers.items() if k.lower() not in ("host", "accept-encoding")})
        with urllib.request.urlopen(req, timeout=60) as r:
            body = r.read()
        if self.path.split("?")[0] == "/api/agents":
            d = json.loads(body)
            local = next(h["name"] for h in d["hosts"] if h.get("local"))
            for a in d["agents"]:
                if a.get("host") == local:
                    a["host"], a["id"] = "far", "far/" + a["pane_id"]
            for h in d["hosts"]:
                if h.get("local"):
                    h["name"], h["local"] = "far", False
            d["hosts"].append({"name": "near", "local": True, "status": "ok"})
            body = json.dumps(d).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    do_POST = do_GET


srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Proxy)
threading.Thread(target=srv.serve_forever, daemon=True).start()
proxy = "http://127.0.0.1:%d" % srv.server_address[1]

# ---- the fake ssh: what a remote shell would do, here ----
os.makedirs(root + "/tmp/no-holders-here", mode=0o700, exist_ok=True)
os.makedirs(root + "/fakebin", exist_ok=True)
os.makedirs(root + "/home/.local/bin", exist_ok=True)
real = os.path.realpath(root + "/bin/comebye")
if not os.path.lexists(root + "/home/.local/bin/comebye"):
    os.symlink(real, root + "/home/.local/bin/comebye")
log = root + "/tmp/hop-ssh.log"
open(log, "w").close()
open(root + "/fakebin/ssh", "w").write("""#!/bin/sh
echo "$*" >> %s
[ -e %s/tmp/ssh-down ] && { echo "ssh: connect to host far port 22: Connection refused" >&2; exit 255; }
while [ $# -gt 0 ]; do case "$1" in -F) shift 2;; -t|-T) shift;; --) shift; break;; *) break;; esac; done
shift  # the host
cd "$HOME" && exec env COMEBYE_URL=%s COMEBYE_HOLDERS_DIR=%s "$@"
""" % (log, root, hub, root + "/home/.local/state/comebye/holders"))
os.chmod(root + "/fakebin/ssh", 0o755)
env = {"HOME": root + "/home", "PATH": root + "/fakebin:" + root + "/bin:" + os.environ["PATH"], "TMPDIR": root + "/tmp",
       "TERM": "xterm-256color", "LANG": "C.UTF-8", "COMEBYE_URL": proxy, "SHELL": "/bin/bash",
       "COMEBYE_HOLDERS_DIR": root + "/tmp/no-holders-here"}  # this machine holds none: the agent is on far


def sshlog():
    return open(log).read()


def rows(sid):
    for f in glob.glob(root + "/home/.claude/projects/*/" + sid + ".jsonl"):
        for line in open(f):
            try:
                yield json.loads(line)
            except ValueError:
                pass


def said(text):
    sid = agent()["agent_session"]["value"]
    return any(d.get("type") == "assistant" and text.lower() in json.dumps(d["message"]["content"]).lower() for d in rows(sid))


def idle():
    a = agent()
    return a["agent_status"] == "idle" and not a.get("taken")


def streamed_claudes():
    n = 0
    for p in glob.glob("/proc/[0-9]*/cmdline"):
        try:
            argv = open(p).read().split("\0")
        except OSError:
            continue
        if argv[0].startswith(root + "/claude/") and "auth" not in argv and "-p" in argv and alive(int(p.split("/")[2])):
            n += 1
    return n


cur = call("GET", "/api/settings")
call("PUT", "/api/settings", {"claude_stream": True, "report_check": "off", "rev": cur["settings"]["rev"]})
wait("the host ready for streamed agents", lambda: (lambda c: c.get("state") == "ready" and c.get("holders_running"))(call("GET", "/api/settings")["claude_stream"]), 600)
if agent():
    fail(name + " is there already (stop and start the harness)")
call("POST", "/api/launch", {"dir": repo, "kind": "claude", "model": "haiku", "name": name, "trust": True,
                             "prompt": "Remember the code word heron-42. Reply with just: noted."})
wait("the first answer", lambda: idle() and said("noted"))
step("%s runs over the stream" % name)

# ---- an agent may not: refused before ssh ----
import subprocess as sp
r = sp.run(["comebye", "attach", name], env=dict(env, COMEBYE_AGENT_ID=agent()["pane_id"]), capture_output=True, text=True)
if r.returncode == 0 or "user's alone" not in r.stderr or sshlog():
    fail("attach from an agent: %s %r ssh log %r" % (r.returncode, r.stderr, sshlog()))
step("an agent is refused before any ssh: " + r.stderr.strip())

# ---- attach through the hop ----
x = Term(["comebye", "attach", name], env, repo)
if not x.wait(READY, 60):
    fail("attach through the hop: " + x.text()[-1500:])
if "attach --here" not in sshlog() or agent()["pane_id"] not in sshlog() or name in sshlog():
    fail("what ssh was given: " + sshlog())
step("attach on 'far' opened claude's interface; ssh was given: " + sshlog().strip())
x.enter("The code word again, reversed, nothing else.")
wait("the answer in the terminal", lambda: said("24-noreh"), 90)
x.enter("/exit")
if not x.ended(40) or not x.shows("Handed back"):
    fail("quit: " + x.text()[-1500:])
step("typed in the terminal (it knew the code word), quit: " + x.text().strip().splitlines()[-1])
wait("it idle again", idle, 60)
time.sleep(2)
if streamed_claudes() != 1:
    fail("the agent did not go on under its holder: %d" % streamed_claudes())
step("the agent goes on: the stream has it again")

# ---- list and pick ----
x = Term(["comebye", "attach"], env, repo)
if not x.wait("which?", 20) or not x.shows(name) or not x.shows("far"):
    fail("list: " + x.text())
step("no name: the list shows %s on far; picked 1" % name)
x.enter("1")
if not x.wait(READY, 60):
    fail("picked: " + x.text()[-1500:])
x.enter("/exit")
if not x.ended(40) or not x.shows("Handed back"):
    fail("quit after pick: " + x.text()[-1500:])
wait("it idle again", idle, 60)
step("picked by number: taken over and handed back")

# ---- watch through the hop, Ctrl+C ----
w = Term(["comebye", "watch", name, "--lines", "5"], env, repo)
if not w.wait("noted", 30) or "watch --here --lines 5" not in sshlog():
    fail("watch: " + w.text() + sshlog())
w.type("\x03")
if not w.ended(10):
    fail("Ctrl+C did not end watch")
step("watch through the hop showed the conversation and Ctrl+C ended it")

# ---- ssh cannot get there ----
open(root + "/tmp/ssh-down", "w").close()
d = Term(["sh", "-c", "comebye watch %s; echo status=$?" % name], env, repo)
d.wait("status=", 20)
os.remove(root + "/tmp/ssh-down")
if not d.shows("status=1") or not d.shows("could not reach far over ssh (tried `ssh far`)"):
    fail("ssh down: " + d.text())
step("ssh down: " + " ".join(d.text().split()))

call("POST", "/api/remove", {"agent": agent()["pane_id"], "name": name, "workspace_id": "", "allow_working": True, "remove_worktree": False, "branch": ""})
print("PASS")
