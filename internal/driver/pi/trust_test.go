package pi

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUntrusted(t *testing.T) {
	home, dir := t.TempDir(), filepath.Join(t.TempDir(), "proj")
	t.Setenv("HOME", home)
	t.Setenv("PI_CODING_AGENT_DIR", "")
	put := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(dir, "README"), "")
	put(filepath.Join(home, ".agents", "skills", "x"), "")
	if got := Untrusted(dir); got != "" {
		t.Errorf("a plain folder: %q", got)
	}
	put(filepath.Join(dir, ".pi", "settings.json"), "{}")
	if got := Untrusted(dir); got != filepath.Join(dir, ".pi") {
		t.Errorf("with .pi: %q", got)
	}
	trust := filepath.Join(home, ".pi", "agent", "trust.json")
	put(trust, `{"`+filepath.Dir(dir)+`":true,"/elsewhere":null}`)
	if got := Untrusted(dir); got != "" {
		t.Errorf("trusted by its parent: %q", got)
	}
	put(trust, `{"`+dir+`":null}`)
	if got := Untrusted(dir); got == "" {
		t.Error("no decision counts as one")
	}
	put(filepath.Join(home, ".pi", "agent", "settings.json"), `{"defaultProjectTrust":"never"}`)
	if got := Untrusted(dir); got != "" {
		t.Errorf("the user decided for all: %q", got)
	}
}
