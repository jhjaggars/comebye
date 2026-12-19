package cli

import "golang.org/x/sys/unix"

const (
	ttyGet = unix.TCGETS
	ttySet = unix.TCSETSF // drops what was typed and not read
)
