"""Claude's sign-in for the real-herdr live check (tools/livecheck/realherdr.sh): what of it is copied into the
throwaway home, how long it has to last, and how a check that lost it is told apart from one that failed.

A renewal token works once: a claude that renewed with a copy of it used up the account's, and signed out the machine.
So the copy holds the access token, its end and what claude needs to know it may use it, never the renewal token; the
check never renews the real sign-in, and does not start when the access token could end before it does. The same
rule as the shepherd evals (internal/shepherdeval).

  signin.py check FROM MINUTES          refuse unless FROM/.claude/.credentials.json's access token lasts MINUTES
  signin.py copy FROM HOME MINUTES      the same, then write the short-lived part to HOME/.claude/.credentials.json
  signin.py run ROOT HUB_URL -- CMD...  run a check; a failure that was the sign-in's is reported as that (exit 3)"""
import glob, json, os, re, subprocess, sys, tempfile, time, urllib.request

# What the copy holds of claude.ai's sign-in. Every other field stays behind, the renewal token first; so do the
# tokens of other services that the file keeps (MCP servers' OAuth).
FIELDS = ("accessToken", "expiresAt", "scopes", "subscriptionType", "rateLimitTier")
EXIT_SIGN_IN = 3

ADVICE = ("The check never renews it: use `claude` on this machine once the token has ended (it renews its own "
          "sign-in then), or sign in again (`claude auth login`), then run this again")

# How a refusal of the sign-in reads in claude's own error records (a transcript's synthetic or API error message).
REFUSED = re.compile(r"(?i)please run /login|not logged in|login expired|invalid api key|authentication[_ ](error|failed)"
                     r"|failed to authenticate|unauthorized|\b401\b|(token|sign-?in)[^.]{0,40}(expired|invalid|revoked)")


class SignInError(Exception):
    pass


def read(home):
    """The short-lived part of the sign-in in home. The file's content is never part of an error."""
    path = os.path.join(home, ".claude", ".credentials.json")
    try:
        with open(path, "rb") as f:
            oauth = json.loads(f.read()).get("claudeAiOauth")
    except FileNotFoundError:
        raise SignInError("Claude is not signed in: there is no %s. Sign in (`claude auth login`), then run this again" % path)
    except (OSError, ValueError, AttributeError):
        raise SignInError("%s cannot be read as Claude's sign-in. %s" % (path, ADVICE))
    cred = {k: oauth[k] for k in FIELDS if k in oauth} if isinstance(oauth, dict) else {}
    if not cred.get("accessToken"):
        raise SignInError("%s holds no claude.ai sign-in. %s" % (path, ADVICE))
    return cred


def check(cred, minutes, now=None):
    """Refuses a sign-in whose access token ends within minutes."""
    end = cred.get("expiresAt")
    if not isinstance(end, (int, float)) or end <= 0:
        raise SignInError("Claude's sign-in does not say when its access token ends. " + ADVICE)
    left = end / 1000 - (time.time() if now is None else now)
    if left < minutes * 60:
        has = "has %d min left" % (left // 60) if left > 0 else "ended %d min ago" % (-left // 60)
        raise SignInError("Claude's access token %s, and this check wants %d min. %s" % (has, minutes, ADVICE))


def copy(source, home, minutes):
    cred = read(source)
    check(cred, minutes)
    d = os.path.join(home, ".claude")
    os.makedirs(d, mode=0o700, exist_ok=True)
    fd, tmp = tempfile.mkstemp(dir=d, prefix=".cred-")  # 0600; renamed in, as a claude may be reading the old one
    with os.fdopen(fd, "w") as f:
        json.dump({"claudeAiOauth": cred}, f)
    os.replace(tmp, os.path.join(d, ".credentials.json"))


def refusal(root, hub, said=""):
    """What says the sign-in was refused (or ended) in the throwaway world, else "". said is the failed step's text."""
    m = re.search(r"(?i)please run /login|not logged in|OAuth token (has expired|revoked)|authentication_error", said)
    if m:
        return "the failed step shows %r" % m.group(0)
    for path in glob.glob(os.path.join(root, "home", ".claude", "projects", "**", "*.jsonl"), recursive=True):
        try:
            with open(path, errors="replace") as f:
                lines = f.readlines()
        except OSError:
            continue
        for line in lines:
            try:
                d = json.loads(line)
                msg = d["message"]
                if msg.get("role") != "assistant":
                    continue
                content = msg.get("content")
                text = content if isinstance(content, str) else " ".join(b.get("text", "") for b in content if b.get("type") == "text")
            except (ValueError, KeyError, TypeError, AttributeError):
                continue
            # Only claude's own errors: an agent that merely writes about a 401 is not one.
            if not (d.get("isApiErrorMessage") or d.get("error") or msg.get("model") == "<synthetic>"):
                continue
            if d.get("error") == "authentication_failed" or REFUSED.search(text):
                return "claude said %r" % (" ".join(text.split())[:200] or d.get("error"))
    try:
        with urllib.request.urlopen(hub + "/api/agents", timeout=10) as r:
            for a in json.load(r).get("agents", []):
                if (a.get("setup") or "") == "sign_in":
                    return "the agent %s is at a sign-in screen" % a.get("name")
    except (OSError, ValueError, AttributeError):
        pass
    try:
        check(read(os.path.join(root, "home")), 0)
    except SignInError as e:
        return str(e)
    return ""


def run(root, hub, cmd):
    """Runs a check, passing its lines on. Its "FAIL:" line, or its ending badly, is looked at first: when the
    sign-in was refused, that is what is said, and no comebye step is reported as failed."""
    p = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace")
    why = ""

    def say(step):
        print("SIGN-IN FAILED: Claude's sign-in was refused, so comebye was not tested: this is not a failed check.\n"
              "  %s\n  (the check stopped at: %s)\n  %s" % (why, step, ADVICE), flush=True)

    for line in p.stdout:
        if line.startswith("FAIL:") and not why:
            why = refusal(root, hub, line)
            if why:
                say(line[5:].strip())
                continue
        sys.stdout.write(line)
        sys.stdout.flush()
    code = p.wait()
    if code and not why:
        why = refusal(root, hub)
        if why:
            say("exit %d" % code)
    return EXIT_SIGN_IN if why else code


def main(argv):
    try:
        if argv[:1] == ["check"] and len(argv) == 3:
            check(read(argv[1]), int(argv[2]))
        elif argv[:1] == ["copy"] and len(argv) == 4:
            copy(argv[1], argv[2], int(argv[3]))
        elif argv[:1] == ["run"] and len(argv) > 4 and argv[3] == "--":
            return run(argv[1], argv[2], argv[4:])
        else:
            print(__doc__, file=sys.stderr)
            return 2
    except SignInError as e:
        print("realherdr: refusing to start: sign-in: %s" % e, file=sys.stderr)
        return EXIT_SIGN_IN
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
