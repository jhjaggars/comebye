package claude

import (
	"bufio"
	"embed"
	"encoding/json"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// recorded holds, per claude version, what that version wrote and was sent
// in each scenario of the live conformance test (live_test.go), one JSON
// object per line: {"dir":"in"|"out","line":"<the stream's line>"}, with the
// machine's paths and ids replaced. The fake claude replays them.
//
//go:embed recorded
var recorded embed.FS

// RecLine is one recorded line.
type RecLine struct {
	Dir  string `json:"dir"`
	Line string `json:"line"`
}

// Recorded reports whether version has a recording.
func Recorded(version string) bool {
	_, err := fs.Stat(recorded, path.Join("recorded", version, "meta.json"))
	return err == nil
}

// Scenarios are the names of version's recorded scenarios, sorted.
func Scenarios(version string) []string {
	ents, _ := fs.ReadDir(recorded, path.Join("recorded", version))
	var out []string
	for _, e := range ents {
		if n, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// Recording is one scenario of version, in order.
func Recording(version, scenario string) ([]RecLine, error) {
	f, err := recorded.Open(path.Join("recorded", version, scenario+".jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []RecLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		var l RecLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, sc.Err()
}
