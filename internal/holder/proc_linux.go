package holder

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// peerPID is the process at the other end of a unix socket (0: unknown).
func peerPID(c net.Conn) int {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return 0
	}
	pid := 0
	_ = rc.Control(func(fd uintptr) {
		if cr, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); err == nil {
			pid = int(cr.Pid)
		}
	})
	return pid
}

// TermAttr starts an agent in a terminal: in the terminal's foreground group
// with comebye, and told to end if comebye dies.
func TermAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM} }

// agentAttr starts the agent leading a process group of its own, and killed
// if its holder dies: an agent nobody holds has nobody to read it, and the
// next holder starts it again.
func agentAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
