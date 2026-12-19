package cli

import "golang.org/x/sys/unix"

const (
	ttyGet = unix.TIOCGETA
	ttySet = unix.TIOCSETAF // drops what was typed and not read
)
