package holder

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A line longer than one event goes in and comes out in pieces, cut between
// whole characters, that join back into the line exactly.
func TestLongLinesInPieces(t *testing.T) {
	dir := shortDir(t)
	s := Spec{ID: NewID(), Argv: []string{"cat"}, Dir: dir, State: StateRun, Created: time.Now(), Env: []string{"PIECES=1"}}
	if err := WriteSpec(dir, s); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, Options{Dir: dir, ID: s.ID, Logf: t.Logf}) }()
	defer func() { cancel(); <-done }()
	var c *Conn
	waitFor(t, "the holder", 5*time.Second, func() bool {
		var err error
		c, err = Dial(dir, s.ID, time.Second)
		return err == nil
	})
	defer c.Close()
	long := strings.Repeat("pièce ", 20000) + "end" // ~140 KB, two-byte characters across the cuts
	if _, err := c.SendLine(long); err != nil {
		t.Fatal(err)
	}
	join := func(kind string) (string, int, bool) {
		evs, _, _, err := ReadJournal(JournalPath(dir, s.ID), 0)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		n := 0
		for _, e := range evs {
			switch e.Kind {
			case kind + "+":
				b.WriteString(e.Data)
				n++
			case kind:
				b.WriteString(e.Data)
				return b.String(), n + 1, true
			}
		}
		return b.String(), n, false
	}
	waitFor(t, "the line back", 10*time.Second, func() bool { _, _, ok := join(KindOut); return ok })
	for _, k := range []string{KindIn, KindOut} {
		got, pieces, _ := join(k)
		if got != long || pieces < 4 {
			t.Errorf("%s: %d pieces joined to %d bytes; want the %d-byte line in several", k, pieces, len(got), len(long))
		}
	}
}
