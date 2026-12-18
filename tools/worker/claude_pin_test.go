package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/driver/claude"
)

// The sandbox image carries comebye's own claude at the version comebye
// pins, checked against the pin's checksums, where BinPath looks for it.
func TestSandboxImagePinsComebyesClaude(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("openshell", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	d := string(b)
	for _, want := range []string{
		"ARG CLAUDE_VERSION=" + claude.Version,
		claude.Checksums["linux-x64"], claude.Checksums["linux-arm64"],
		claude.DownloadBase + "/${CLAUDE_VERSION}/linux-${narch}/claude",
		claude.SystemDir + "/${CLAUDE_VERSION}",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("Dockerfile lacks %q", want)
		}
	}
}

// A worker VM installs comebye's own claude with the comebye it runs, which
// pins the version and checks it.
func TestRenderedBootstrapInstallsComebyesClaude(t *testing.T) {
	s, err := userScript(testCfg(t), "w1", "v0.5.12")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, `"$HOME/.local/bin/comebye" claude install`) {
		t.Error("the rendered bootstrap does not install comebye's claude")
	}
}
