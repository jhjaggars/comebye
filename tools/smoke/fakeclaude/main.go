// Command fakeclaude is the fake claude: it speaks the stream-json
// interface as the pinned claude does, from that version's recorded
// messages, with no sign-in and no model (internal/driver/claude, fake.go).
// `comebye claude fake` is the same program.
package main

import (
	"os"

	"github.com/jhjaggars/comebye/internal/driver/claude"
)

func main() {
	os.Exit(claude.RunFake(claude.FakeOptions{Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}))
}
