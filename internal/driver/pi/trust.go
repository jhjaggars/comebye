package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// What of a project's pi loads only once the project is trusted
// (trust-manager.js of pi 1.5.0 and 1.10.0).
var gated = []string{"settings.json", "mcp.json", "extensions", "skills", "prompts", "themes", "SYSTEM.md", "APPEND_SYSTEM.md"}

// Untrusted is the directory of dir's own pi settings and resources that a pi
// over RPC passes over, "" when there is none or pi was told what to do about
// it. In a terminal pi would ask.
func Untrusted(dir string) string {
	home, _ := os.UserHomeDir()
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	found := ""
	for _, e := range gated {
		if _, err := os.Stat(filepath.Join(dir, ".pi", e)); err == nil {
			found = filepath.Join(dir, ".pi")
			break
		}
	}
	for d := dir; found == ""; d = filepath.Dir(d) {
		if p := filepath.Join(d, ".agents", "skills"); d != home {
			if _, err := os.Stat(p); err == nil {
				found = p
			}
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if found == "" {
		return ""
	}
	conf := os.Getenv("PI_CODING_AGENT_DIR")
	if conf == "" {
		conf = filepath.Join(home, ".pi", "agent")
	}
	var said map[string]*bool
	if b, err := os.ReadFile(filepath.Join(conf, "trust.json")); err == nil {
		_ = json.Unmarshal(b, &said)
	}
	for d := dir; ; d = filepath.Dir(d) {
		if said[d] != nil {
			return ""
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	var set struct{ DefaultProjectTrust string }
	if b, err := os.ReadFile(filepath.Join(conf, "settings.json")); err == nil {
		_ = json.Unmarshal(b, &set)
	}
	if set.DefaultProjectTrust == "always" || set.DefaultProjectTrust == "never" {
		return ""
	}
	return found
}
