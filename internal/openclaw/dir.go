package openclaw

import (
	"os"
	"path/filepath"
)

// DefaultDir is where OpenClaw sessions are mirrored when nothing else is
// set: beside the OpenCode and goose mirrors, in comebye's state directory.
func DefaultDir() string {
	if d := os.Getenv("COMEBYE_OPENCLAW_MIRROR_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("COMEBYE_STATE_DIR"); d != "" {
		return filepath.Join(d, "openclaw-sessions")
	}
	if x := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, "comebye", "openclaw-sessions")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "comebye", "openclaw-sessions")
}
