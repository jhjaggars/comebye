//go:build !linux

package holder

import (
	"net"
	"syscall"
)

// peerPID is unknown here.
func peerPID(net.Conn) int { return 0 }

// TermAttr starts an agent in a terminal. (Only Linux can end it when its
// comebye dies.)
func TermAttr() *syscall.SysProcAttr { return nil }

// agentAttr starts the agent leading a process group of its own. (Only Linux
// can kill it when its holder dies; elsewhere it ends when it next writes.)
func agentAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
