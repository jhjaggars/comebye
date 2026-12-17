package pages

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Two of the server's helpers, copied as they are (the server keeps its own),
// as push, usage and openclaw keep their own writeFileAtomic.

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

// sameHost compares host names; an unknown host is nobody's.
func sameHost(a, b string) bool { return a != "" && strings.EqualFold(a, b) }
