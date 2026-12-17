package holder

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// FakeAgent is the agent the holder is tested with (`comebye holder
// fake-agent`), until a real one runs in a holder: it says which session it
// is on and that it is idle, takes each line on its standard input as a
// turn, answers it in chunks a delay apart, and is idle again. Its session
// is its $COMEBYE_AGENT_ID and the number of turns it took, kept in
// sessionDir, so after a restart it comes back idle on the same session.
// "exit" ends it.
type FakeAgent struct {
	SessionDir string
	Chunks     int
	Delay      time.Duration
	Getenv     func(string) string
}

// Run runs it on in and out until in ends.
func (f FakeAgent) Run(in io.Reader, out io.Writer) error {
	id := f.Getenv(EnvAgentID)
	if id == "" {
		id = "no-id"
	}
	turnsFile := filepath.Join(f.SessionDir, "fake-agent-"+id+".turns")
	turns := 0
	if b, err := os.ReadFile(turnsFile); err == nil {
		turns, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	pane := f.Getenv("HERDR_PANE_ID")
	if pane == "" {
		pane = "none"
	}
	fmt.Fprintf(out, "fake agent: session %s, %d turns so far, herdr pane %s\n", id, turns, pane)
	fmt.Fprintln(out, "idle")
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), maxData+1)
	for sc.Scan() {
		text := sc.Text()
		if text == "exit" {
			fmt.Fprintln(out, "bye")
			return nil
		}
		turns++
		_ = os.WriteFile(turnsFile, []byte(strconv.Itoa(turns)+"\n"), 0o600)
		fmt.Fprintf(out, "turn %d: %s\n", turns, text)
		for i := 1; i <= f.Chunks; i++ {
			time.Sleep(f.Delay)
			if _, err := fmt.Fprintf(out, "turn %d chunk %d/%d\n", turns, i, f.Chunks); err != nil {
				return err
			}
		}
		fmt.Fprintf(out, "turn %d done\n", turns)
		fmt.Fprintln(out, "idle")
	}
	return sc.Err()
}
