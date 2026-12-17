package holder

import "syscall"

// agentAttr starts the agent leading a process group of its own, and killed
// if its holder dies: an agent nobody holds has nobody to read it, and the
// next holder starts it again.
func agentAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
