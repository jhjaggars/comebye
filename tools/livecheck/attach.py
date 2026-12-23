"""Run a terminal program (herdr's client) attached to a pty in the background, draining its output, until it ends
or is killed: herdr's server starts from its client, which needs a terminal. Usage: attach.py PROGRAM [ARGS...]"""
import fcntl, os, pty, select, signal, struct, sys, termios

pid, fd = pty.fork()
if pid == 0:
    # The size first: a program that starts before its terminal has one (herdr's client, on a loaded machine) gives up.
    fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack("HHHH", 50, 200, 0, 0))
    os.execvp(sys.argv[1], sys.argv[1:])
signal.signal(signal.SIGTERM, lambda *_: (os.kill(pid, signal.SIGTERM), sys.exit(0)))
while True:
    r, _, _ = select.select([fd], [], [], 5)
    if r:
        try:
            if not os.read(fd, 65536):
                break
        except OSError:
            break
    done, _ = os.waitpid(pid, os.WNOHANG)
    if done:
        break
