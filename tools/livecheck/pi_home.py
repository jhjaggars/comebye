"""What check --pi takes from the real home into the throwaway one (tools/livecheck/realherdr.sh):

  pi_home.py REAL_HOME ROOT [PI]

pi's settings and models, and of auth.json the entries that are plain API keys: never one that renews itself, as a
renewal by the copy would sign this machine out. ROOT/bin/pi runs the pi of REAL_HOME (or PI), which is not changed.
Prints PI_MODEL, the configured model, as a shell assignment."""
import json, os, shlex, shutil, subprocess, sys

real, root = sys.argv[1], sys.argv[2]
src, dst = os.path.join(real, ".pi", "agent"), os.path.join(root, "home", ".pi", "agent")


def read(name):
    try:
        with open(os.path.join(src, name)) as f:
            return json.load(f)
    except OSError:
        return {}


def write(name, data):
    fd = os.open(os.path.join(dst, name), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        json.dump(data, f)


def out(argv):
    try:
        return subprocess.run(argv, env=dict(os.environ, HOME=real), capture_output=True, text=True).stdout.strip()
    except OSError:
        return ""


os.makedirs(os.path.join(dst, "extensions"), mode=0o700, exist_ok=True)
settings, models = read("settings.json"), read("models.json")
auth = {k: v for k, v in read("auth.json").items() if v.get("type") == "api_key"}
provider, model = settings.get("defaultProvider"), settings.get("defaultModel")
if not provider or not model:
    sys.exit("realherdr: pi has no configured model on this machine")
# The project's trust question, and packages of the real home, have no place here.
write("settings.json", {"defaultProvider": provider, "defaultModel": model, "lastChangelogVersion": settings.get("lastChangelogVersion"), "defaultProjectTrust": "never"})
write("models.json", models)
write("auth.json", auth)
pi = (sys.argv[3] if len(sys.argv) > 3 and sys.argv[3] else "") or out(["mise", "which", "pi"]) or shutil.which("pi")
node = out(["mise", "which", "node"]) or shutil.which("node")
if not pi or not node:
    sys.exit("realherdr: pi is not installed on this machine")
with open(os.path.join(root, "bin", "pi"), "w") as f:
    f.write("#!/bin/sh\nPATH=%s:$PATH exec %s \"$@\"\n" % (shlex.quote(os.path.dirname(node)), shlex.quote(pi)))
os.chmod(os.path.join(root, "bin", "pi"), 0o755)
print("PI_MODEL=" + shlex.quote(provider + "/" + model))
