package holder

import (
	"os"
	"strings"
	"testing"
)

// Lines the spec says to skip are not journalled, however long; what follows is.
func TestPumpSkips(t *testing.T) {
	p := JournalPath(t.TempDir(), NewID())
	j, err := OpenJournal(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	h := &holder{j: j, spec: Spec{Skip: []string{`{"type":"delta"`}}}
	h.o.Logf = t.Logf
	in := `{"type":"delta","x":"` + strings.Repeat("a", 3*maxData) + "\"}\nkept\n{\"type\":\"delta\"}\n" + strings.Repeat("b", maxData+10) + "\nlast"
	h.pump(strings.NewReader(in), KindOut)
	h.pump(strings.NewReader("{\"type\":\"delta\"}\n"), KindErr)
	evs, _, _, err := ReadJournal(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, e := range evs {
		got += e.Data
		if !strings.HasSuffix(e.Kind, "+") {
			got += "|"
		}
	}
	if want := "kept|" + strings.Repeat("b", maxData+10) + "|last|{\"type\":\"delta\"}|"; got != want {
		t.Fatalf("journalled %.60q… (%d bytes), want %d", got, len(got), len(want))
	}
	_ = os.Remove(p)
}
