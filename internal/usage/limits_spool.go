package usage

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// A reader that runs outside the server (`comebye statusline`, run by
// Claude Code after each reply) cannot write limits.json: the server holds
// it in memory and would write over it. It drops its reading in the spool
// directory instead, one file per account (the newest reading replaces the
// last), and the server takes the files in (IngestSpool) before it answers
// or saves.

// LimitsSpoolDir is the spool directory under a state directory.
func LimitsSpoolDir(stateDir string) string { return filepath.Join(stateDir, "limits-in") }

// maxSpoolFiles bounds one ingest: a spool holds one file per account.
const maxSpoolFiles = 64

// WriteLimitsSpool drops one reading in dir (made 0700 if needed), as a
// 0600 file written atomically. The reading is cleaned first: one without
// a provider and an account key, or with no windows, is refused.
func WriteLimitsSpool(dir string, l Limits) error {
	c, err := sanitizeLimits(l, "")
	if err != nil {
		return err
	}
	if len(c.Windows) == 0 && len(c.Extra) == 0 {
		return errors.New("limits: a reading with no windows")
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, c.Provider+"-"+c.Account+".json"), b)
}

// IngestSpool records every reading in dir as this host's and removes its
// file (unless it was replaced while being read: the next ingest takes the
// new one). A file that cannot be read as a reading is removed. It answers
// how many readings were recorded.
func (st *LimitsStore) IngestSpool(dir string) int {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var names []string
	for _, e := range ents {
		n := e.Name()
		if e.Type().IsRegular() && strings.HasSuffix(n, ".json") && !strings.HasPrefix(n, ".") {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) > maxSpoolFiles {
		names = names[:maxSpoolFiles]
	}
	n := 0
	for _, name := range names {
		p := filepath.Join(dir, name)
		before, err := os.Stat(p)
		if err != nil || before.Size() > 64<<10 {
			_ = os.Remove(p)
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var l Limits
		if json.Unmarshal(b, &l) == nil && st.Record(l) == nil {
			n++
		}
		if after, err := os.Stat(p); err == nil && after.ModTime().Equal(before.ModTime()) && after.Size() == before.Size() {
			_ = os.Remove(p)
		}
	}
	return n
}
