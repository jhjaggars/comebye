//go:build !linux

package holder

import "syscall"

// agentAttr starts the agent leading a process group of its own. (Only Linux
// can kill it when its holder dies; elsewhere it ends when it next writes.)
func agentAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
