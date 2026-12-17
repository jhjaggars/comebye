package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	herdrSHAx86   = "14d9e8bc8b4a9e0118d77c32266f76d461f09b40342eb23752960bd89f59929d"
	herdrSHAarm64 = "17d7536f2da50859523680ef279dffcac8e4a235f4e46fe8da6c2ec44141897c"
)

func TestRenderedBootstrapPinsHerdr(t *testing.T) {
	c := testCfg(t)
	s, err := userScript(c, "w1", "v0.5.12")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"HERDR_VERSION=" + herdrVersion,
		"releases/download/v$HERDR_VERSION/herdr-linux-$herdr_arch",
		herdrSHAx86, herdrSHAarm64,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered bootstrap lacks %q", want)
		}
	}
	if herdrVersion != "0.9.5" {
		t.Errorf("herdrVersion = %q", herdrVersion)
	}
	for _, bad := range []string{"latest.json", "herdr.dev/install.sh", "WK_HERDR"} {
		if strings.Contains(s, bad) {
			t.Errorf("rendered bootstrap still has %q", bad)
		}
	}
}

func TestSandboxImagePinsTheSameHerdr(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("openshell", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	d := string(b)
	for _, want := range []string{"ARG HERDR_VERSION=" + herdrVersion, herdrSHAx86, herdrSHAarm64, "sha256sum -c -"} {
		if !strings.Contains(d, want) {
			t.Errorf("Dockerfile lacks %q", want)
		}
	}
	if strings.Contains(d, "herdr.dev") {
		t.Error("Dockerfile still uses herdr's unpinned installer")
	}
}

// herdrStep runs the bootstrap's herdr install step with a fake curl that
// "downloads" payload, in an empty HOME. sums maps the real SHA-256 to the one
// the step should check against (to exercise the good path with a fake binary).
func herdrStep(t *testing.T, payload string, sums map[string]string, haveHerdr bool) (home, out string, err error) {
	t.Helper()
	i := strings.Index(bootstrapUser, "# herdr-install-begin")
	j := strings.Index(bootstrapUser, "# herdr-install-end")
	if i < 0 || j < i {
		t.Fatal("the user bootstrap has no marked herdr install step")
	}
	step := bootstrapUser[i:j]
	for from, to := range sums {
		step = strings.ReplaceAll(step, from, to)
	}
	home, bin, tmp := t.TempDir(), t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o755)
	os.WriteFile(filepath.Join(tmp, "payload"), []byte(payload), 0o644)
	curl := "#!/bin/sh\n# fake curl: -fsSL URL -o FILE\necho \"$2\" >>\"$HOME/urls\"\ncp \"" + filepath.Join(tmp, "payload") + "\" \"$4\"\n"
	os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755)
	if haveHerdr {
		os.WriteFile(filepath.Join(bin, "herdr"), []byte("#!/bin/sh\necho herdr 0.8.0\n"), 0o755)
	}
	cmd := exec.Command("bash", "-c", "set -euo pipefail\ntmp=$(mktemp -d)\n"+step)
	cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
	o, err := cmd.CombinedOutput()
	return home, string(o), err
}

func TestHerdrInstallChecksTheChecksum(t *testing.T) {
	payload := "#!/bin/sh\necho herdr 0.9.5\n"
	h := sha256.Sum256([]byte(payload))
	sum := hex.EncodeToString(h[:])
	home, out, err := herdrStep(t, payload, map[string]string{herdrSHAx86: sum, herdrSHAarm64: sum}, false)
	if err != nil {
		t.Fatalf("good checksum refused: %v\n%s", err, out)
	}
	urls, _ := os.ReadFile(filepath.Join(home, "urls"))
	if !strings.Contains(string(urls), "github.com/herdrdev/herdr/releases/download/v0.9.5/herdr-linux-") {
		t.Errorf("fetched %q", urls)
	}
	if v, err := exec.Command(filepath.Join(home, ".local", "bin", "herdr")).Output(); err != nil || !strings.Contains(string(v), "0.9.5") {
		t.Errorf("installed herdr: %q %v", v, err)
	}

	// the real sums, a binary that is not 0.9.5's: stop, install nothing
	home, out, err = herdrStep(t, "tampered", nil, false)
	if err == nil {
		t.Fatalf("a wrong checksum was accepted:\n%s", out)
	}
	if !strings.Contains(out, "does not match its SHA-256") {
		t.Errorf("message: %q", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "herdr")); err == nil {
		t.Error("herdr installed despite the wrong checksum")
	}
}

func TestHerdrInstallLeavesAnExistingHerdrAlone(t *testing.T) {
	home, out, err := herdrStep(t, "tampered", nil, true)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, "urls")); err == nil {
		t.Error("downloaded herdr on a host that has it")
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "herdr")); err == nil {
		t.Error("installed herdr on a host that has it")
	}
}

func TestOldHerdrSettingsAreRefused(t *testing.T) {
	for _, k := range []string{"herdr_install_url=https://herdr.dev/install.sh", "herdr_install_sha256=" + herdrSHAx86} {
		p := filepath.Join(t.TempDir(), "config")
		os.WriteFile(p, []byte(k+"\n"), 0o600)
		_, err := LoadConfig(p)
		if err == nil || !strings.Contains(err.Error(), "no longer a setting") || !strings.Contains(err.Error(), "0.9.5") || !strings.Contains(err.Error(), "delete the line") {
			t.Errorf("%s: %v", k, err)
		}
	}
}
