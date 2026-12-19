"""A program on a pty, driven from a script: what a user's terminal is to comebye attach and comebye watch.

Term(argv, env, cwd) starts it in a session of its own with that pty as its terminal, and not as a child of the caller
(comebye attach refuses to run from an agent, and the check itself may run in one: the user's terminal does not).

  term.py PROGRAM ARG...   runs it so, with each line of stdin typed and entered, and prints what it draws
                           (tools/uitest/takeover.mjs); it ends with the program, or with stdin (the terminal drops)"""
import fcntl, os, re, select, signal, struct, sys, termios, threading, time

ESC = re.compile(r"\x1b\[[0-9;?<>=!]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-_=>78]")


def alive(pid):
    try:
        with open("/proc/%d/stat" % pid) as f:
            return f.read().rsplit(")", 1)[1].split()[0] != "Z"
    except OSError:
        return False


class Term:
    def __init__(self, argv, env, cwd=None, rows=40, cols=110):
        self.fd, slave = os.openpty()
        fcntl.ioctl(self.fd, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))
        r, w = os.pipe()
        child = os.fork()
        if child == 0:
            os.setsid()
            pid = os.fork()
            if pid:
                os.write(w, str(pid).encode())
                os._exit(0)
            os.setsid()
            fcntl.ioctl(slave, termios.TIOCSCTTY, 0)
            for fd in (0, 1, 2):
                os.dup2(slave, fd)
            os.closerange(3, 256)
            if cwd:
                os.chdir(cwd)
            os.execvpe(argv[0], argv, env)
        os.waitpid(child, 0)
        os.close(slave)
        self.pid = int(os.read(r, 32))
        os.close(r)
        os.close(w)
        self.raw = b""
        self.open = True
        self.t = threading.Thread(target=self._pump, daemon=True)
        self.t.start()

    def _pump(self):
        while self.open:
            try:
                r, _, _ = select.select([self.fd], [], [], 0.2)
                if r:
                    got = os.read(self.fd, 65536)
                    if not got:
                        break
                    self.raw += got
            except (OSError, ValueError):
                break

    def text(self, since=0):
        """What was drawn since byte since, without the escapes (a full-screen program's redraws run together)."""
        return ESC.sub("", self.raw[since:].decode("utf8", "replace")).replace("\r", "")

    def shows(self, want, since=0):
        """want is on the screen, whatever spaces the program drew with cursor moves."""
        flat = lambda s: re.sub(r"\s+", "", s)
        return flat(want) in flat(self.text(since))

    def wait(self, want, secs=60, since=0):
        end = time.time() + secs
        while time.time() < end:
            if self.shows(want, since):
                return True
            if not alive(self.pid) and not self.shows(want, since):
                time.sleep(0.5)
                return self.shows(want, since)
            time.sleep(0.1)
        return False

    def type(self, s):
        os.write(self.fd, s.encode())

    def enter(self, line):
        """Types line and presses Enter (apart, so that claude does not take it as a paste)."""
        self.type(line)
        time.sleep(0.7)
        self.type("\r")

    def ended(self, secs=30):
        end = time.time() + secs
        while time.time() < end:
            if not alive(self.pid):
                return True
            time.sleep(0.1)
        return False

    def drop(self):
        """The terminal goes away (a dropped ssh): the kernel hangs up on whatever runs in it."""
        self.open = False
        self.t.join()
        os.close(self.fd)

    def kill(self, sig=signal.SIGKILL):
        os.kill(self.pid, sig)


if __name__ == "__main__":
    agents = ("COMEBYE_AGENT_ID", "HERDR_PANE_ID", "COMEBYE_CHAT_TOKEN")
    t = Term(sys.argv[1:], {k: v for k, v in os.environ.items() if k not in agents})

    def keys():
        for line in sys.stdin:
            t.enter(line.rstrip("\n"))
        t.drop()

    threading.Thread(target=keys, daemon=True).start()
    n = 0
    while True:
        over = not alive(t.pid)
        if over:
            time.sleep(0.4)
        if len(t.raw) > n:
            m = len(t.raw)
            sys.stdout.write(ESC.sub("", t.raw[n:m].decode("utf8", "replace")))
            sys.stdout.flush()
            n = m
        if over:
            os._exit(0)
        time.sleep(0.1)
