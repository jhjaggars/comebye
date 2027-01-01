package pi

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// Main runs `comebye pi ...`: what comebye's extension for pi and the tests call.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	if len(args) > 0 && args[0] == "fake" {
		return RunFake(FakeOptions{Args: args[1:], Stdin: stdin, Stdout: stdout, Stderr: stderr, Getenv: getenv})
	}
	if len(args) > 0 && args[0] == "session" {
		fs := flag.NewFlagSet("comebye pi session", flag.ContinueOnError)
		fs.SetOutput(stderr)
		holders := fs.String("holders", "", "the holders directory")
		if fs.Parse(args[1:]) != nil || fs.NArg() != 3 || *holders == "" {
			return 2
		}
		if err := SetSession(*holders, fs.Arg(0), fs.Arg(1), fs.Arg(2)); err != nil {
			fmt.Fprintf(stderr, "comebye pi session: %v\n", err)
			return 1
		}
		return 0
	}
	if len(args) == 2 && args[0] == "gone" {
		b, _ := json.Marshal(Line{Type: "comebye_error", Error: goneText(args[1])})
		fmt.Fprintf(stdout, "%s\n", b)
		return 1
	}
	fmt.Fprint(stderr, `Usage: comebye pi <command>

What comebye's own extension and tests call for pi agents over the stream:

  session ID SESSION FILE   records the session a taken-over pi is on
  gone FILE                 runs in the place of pi when its session's file is gone, and says so
  fake ARGS...              the fake pi the tests and the dev server run
`)
	return 2
}

func goneText(file string) string {
	return "pi's session file " + file + " is gone: pi would begin an empty session in its place"
}

// SetSession records that id's pi, in a terminal, is on session sid in file now.
func SetSession(dir, id, sid, file string) error {
	return held.SetSession(dir, id, sid, func(s *holder.Spec) { s.Labels[LabelFile] = file })
}
