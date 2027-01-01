// Command fakepi is the fake pi: it speaks pi's RPC mode, and plays pi in a
// terminal, with no sign-in and no model (internal/driver/pi, fake.go).
// `comebye pi fake` is the same program.
package main

import (
	"os"

	"github.com/jhjaggars/comebye/internal/driver/pi"
)

func main() {
	os.Exit(pi.RunFake(pi.FakeOptions{Args: os.Args[1:], Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}))
}
