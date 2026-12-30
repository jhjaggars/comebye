package cli

import (
	"fmt"
	"strings"
)

// Commands that were renamed. The old words keep working, with no end date:
// same flags, output and exit codes, plus a one-line hint for a person at a
// terminal. docs/lifecycle.md's glossary is the one place the docs name them.
var oldNames = map[string]string{
	"archived": "shelved",
	"release":  "handoff start",
}

// startCmd is the one command whose name is two words: `handoff start ID`.
// handoff itself takes no positional argument, so `start` as the word right
// after it cannot be any call that worked before.
const startCmd = "handoff start"

// commandWords rewrites a command line to the current names: the first
// element is then the name the command table has. old is the word typed
// when it was a former name, else "".
func commandWords(args []string) (words []string, old string) {
	if len(args) == 0 {
		return args, ""
	}
	if name, ok := oldNames[args[0]]; ok {
		return append([]string{name}, args[1:]...), args[0]
	}
	if len(args) > 1 && args[0] == "handoff" && args[1] == "start" {
		return append([]string{startCmd}, args[2:]...), ""
	}
	return args, ""
}

// formerName is the old word of a command, or "".
func formerName(name string) string {
	for old, now := range oldNames {
		if now == name {
			return old
		}
	}
	return ""
}

// hintRename tells a person that they typed a former name. It says nothing
// to a program: stdout and stderr must both be a terminal, and --json must
// not be on the line.
func hintRename(e *Env, old string, args []string) {
	if old == "" || !e.TTY || !e.ErrTTY {
		return
	}
	for _, a := range args {
		if a == "--" {
			break
		}
		if f := strings.TrimLeft(a, "-"); f != a && (f == "json" || strings.HasPrefix(f, "json=")) {
			return
		}
	}
	fmt.Fprintf(e.Stderr, "comebye: `%s` is now `%s`; the old name still works.\n", old, oldNames[old])
}
