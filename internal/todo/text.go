package todo

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/jhjaggars/comebye/internal/textclip"
)

// oneLine collapses s to one line of printable text, cut to n runes.
func oneLine(s string, n int) string { return textclip.OneLine(s, n) }

// block cleans multi-line markdown: valid UTF-8, no control characters
// except newline and tab, cut to n bytes.
func block(s string, n int) string { return textclip.Block(s, n) }

// writeFileAtomic writes v as JSON to path (temp file, fsync, rename),
// mode 0600.
func writeFileAtomic(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func contains(list []string, id string) bool {
	for _, x := range list {
		if x == id {
			return true
		}
	}
	return false
}
