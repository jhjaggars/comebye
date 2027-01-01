package pi

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jhjaggars/comebye/internal/driver/held"
	"github.com/jhjaggars/comebye/internal/holder"
)

// What the real pi said, of each version that TestLive recorded
// (PI_LIVE_RECORD), read as the driver reads it.
func TestRecorded(t *testing.T) {
	files, _ := filepath.Glob("recorded/*/*.jsonl")
	if len(files) != 10 {
		t.Fatalf("%d recordings", len(files))
	}
	for _, f := range files {
		t.Run(strings.TrimPrefix(f, "recorded/"), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			s := held.NewSession(proto{})
			s.OnUnknown = func(key, line string) { t.Errorf("not known: %s: %s", key, line) }
			began := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			asked, cuts, aborted := map[string]bool{}, 0, 0
			results, first := 0, ""
			for i, l := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
				var r recorded
				if err := json.Unmarshal(l, &r); err != nil {
					t.Fatal(err)
				}
				s.Apply(holder.Event{Seq: uint64(i + 1), Time: began.Add(time.Duration(r.MS) * time.Millisecond), Kind: r.Kind, Data: r.Line})
				for _, id := range s.RequestIDs() {
					asked[id] = true
				}
				if s.Cut != nil && r.Kind == holder.KindExit {
					cuts++
				}
				if s.Results != results && s.LastResult == "aborted" {
					aborted++
				}
				results = s.Results
				if first == "" {
					first = s.Model
				}
			}
			if s.Turn || s.Bad > 0 || s.Model == "" || more(&s).File == "" || len(more(&s).queue) > 0 {
				t.Errorf("at the end: turn %v, %d lines not read, model %q, file %q, %d in the queue", s.Turn, s.Bad, s.Model, more(&s).File, len(more(&s).queue))
			}
			said := func(text string) int {
				return len(slices.DeleteFunc(slices.Clone(s.Lines), func(l string) bool { return l != "> "+text }))
			}
			taken := 0
			for _, m := range s.Msgs {
				if m.Taken {
					taken++
				}
			}
			switch strings.TrimSuffix(filepath.Base(f), ".jsonl") {
			case "queue":
				if taken != 3 || said("Say SECOND.") != 1 || said("Say THIRD.") != 1 || s.Results != 1 {
					t.Errorf("%d taken, %d turns, %q", taken, s.Results, s.Lines)
				}
			case "abort":
				if aborted != 2 || said("Say AFTER.") != 1 || said("Say LEFT.") != 1 || taken != 4 {
					t.Errorf("%d aborted, %d taken, %q", aborted, taken, s.Lines)
				}
			case "dialogs":
				if len(asked) != 7 || len(s.RequestIDs()) != 1 || aborted != 1 { // the one with a time limit goes with the clock
					t.Errorf("%d asked, %d open, %d aborted", len(asked), len(s.RequestIDs()), aborted)
				}
			case "crash":
				if cuts != 1 || said("Run the bash command `sleep 3; echo ok`, then say FIRST.") != 1 || !strings.Contains(strings.Join(s.Lines, "\n"), "PLUM") {
					t.Errorf("%d cuts, %q", cuts, s.Lines)
				}
			case "model":
				if first == "" || s.Model == first || !strings.HasPrefix(s.Model, "provider-1/model-") {
					t.Errorf("from %q to %q", first, s.Model)
				}
			}
		})
	}
}
