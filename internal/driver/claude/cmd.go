package claude

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
)

// Main runs `comebye claude ...`: comebye's own pinned claude.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}
	fs := flag.NewFlagSet("comebye claude "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", Dir(getenv), "where comebye keeps its copies of claude")
	switch args[0] {
	case "install":
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		p, err := Install(ctx, *dir, nil)
		if err != nil {
			fmt.Fprintf(stderr, "comebye claude install: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, p)
		return 0
	case "path":
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		p := BinPath(getenv)
		if *dir != Dir(getenv) {
			p = PathIn(*dir)
		}
		if _, err := os.Stat(p); p == "" || err != nil {
			fmt.Fprintf(stderr, "comebye claude path: claude %s is not installed (comebye claude install)\n", Version)
			return 1
		}
		fmt.Fprintln(stdout, p)
		return 0
	case "version":
		recorded := "recorded"
		if !Recorded(Version) {
			recorded = "NOT recorded: streamed agents will not start"
		}
		installed := "not installed"
		if p := BinPath(getenv); p != "" {
			installed = p
			if err := Verify(p); err != nil {
				installed += " (" + err.Error() + ")"
			}
		}
		fmt.Fprintf(stdout, "claude %s (pinned; %s)\n%s\n", Version, recorded, installed)
		return 0
	case "session":
		// The SessionStart hook of a claude in a terminal (TerminalArgv).
		holders := fs.String("holders", "", "the holders directory")
		if fs.Parse(args[1:]) != nil || fs.NArg() != 1 || *holders == "" {
			return 2
		}
		if err := sessionHook(*holders, fs.Arg(0), stdin); err != nil {
			fmt.Fprintf(stderr, "comebye claude session: %v\n", err)
			return 1
		}
		return 0
	case "fake":
		return RunFake(FakeOptions{Args: args[1:], Stdin: stdin, Stdout: stdout, Stderr: stderr, Getenv: getenv})
	}
	printUsage(stderr)
	return 2
}

func printUsage(w io.Writer) {
	fmt.Fprintf(w, `Usage: comebye claude <command>

comebye's own copy of claude, pinned to %s, which streamed agents run:

  install [--dir DIR]   download it and check its SHA-256 (into %s)
  path                  where it is
  version               the pin, whether it was recorded, and the copy's state
  session ID            records the session a taken-over claude is on (its hook)
  fake ARGS...          the fake claude the tests and the dev server run
`, Version, "~/.local/share/comebye/claude")
}
