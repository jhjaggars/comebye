// Package claude drives Claude Code over its stream-json interface, each
// agent in a holder (internal/holder), instead of in a herdr pane (plan
// "Drop herdr", issue 166, slice H6).
//
// The stream has no public schema: its flags are documented, but the
// messages for permissions and interrupts are not, and there is no Go SDK
// (the Python and TypeScript SDKs wrap the same stream, and their source is
// the nearest thing to a contract). So comebye speaks it here, in one
// package, against one pinned claude: Version. A message this package does
// not know is logged and passed over, never guessed at.
//
// Pinning: claude updates itself, several times a day. Holders run
// comebye's own copy of the pinned version, by full path, with its updater
// off (BinPath, Install); herdr agents keep the claude they have. The pinned
// version's messages are recorded (recorded/<version>), by the live
// conformance test against that version, and the fake claude (fake.go)
// replays them, so CI tests the same messages without a sign-in. A pin with
// no recording fails the tests, and a build whose pin has none refuses to
// start a streamed agent: a new version is tested before anything uses it.
package claude

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Version is the claude every streamed agent runs. Changing it is a change
// of its own: record the new version with the live conformance test
// (docs/agents.md, "Claude over the stream") and update Checksums.
const Version = "2.1.352"

// Checksums are the SHA-256 of Version's binary per platform, from its
// release manifest (DownloadBase/<version>/manifest.json). Install refuses a
// download that does not match.
var Checksums = map[string]string{
	"linux-x64":        "8bc94a846d365351c589c3e249b3c15de0f4fa7b17e32b903ad137d9cfdfa2fa",
	"linux-arm64":      "c8cb45c2b0d99c8ff8c8d5c82bee3164a367da500de74635afb656278edf8588",
	"linux-x64-musl":   "ab4bf3550a626975d2460a1f779ab86458cb953de7c54e7450af44dee4c5cfcb",
	"linux-arm64-musl": "25faf184d030daada8f53e358b7d54f6b1f57a2e0937d8d7f1423c9213caede4",
	"darwin-arm64":     "366bea1a9845844a54b928f99fb746a1c1924c3eaceac684b9f601e7a65d5148",
	"darwin-x64":       "172c1ec0299008064dc4247800cdfa93099a24d820832b159ca30295f8e4bdc0",
}

// DownloadBase is where Claude Code's releases are published (the address
// its own installer, claude.ai/install.sh, downloads from).
const DownloadBase = "https://downloads.claude.ai/claude-code-releases"

// Platform is this machine's name in the release manifest ("" when Claude
// Code publishes none for it).
func Platform() string {
	arch := map[string]string{"amd64": "x64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" {
		return ""
	}
	switch runtime.GOOS {
	case "linux":
		if musl() {
			return "linux-" + arch + "-musl"
		}
		return "linux-" + arch
	case "darwin":
		return "darwin-" + arch
	}
	return ""
}

// musl reports whether this Linux's C library is musl (Alpine), as Claude
// Code's installer decides it.
func musl() bool {
	for _, p := range []string{"/lib/libc.musl-x86_64.so.1", "/lib/libc.musl-aarch64.so.1"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

// SystemDir is where an image keeps comebye's copy (tools/worker/openshell's
// Dockerfile): BinPath looks there when the user's own copy is missing.
const SystemDir = "/usr/local/lib/comebye/claude"

// Dir is where comebye keeps its own copies of claude, one directory per
// version: $COMEBYE_CLAUDE_DIR, else ~/.local/share/comebye/claude.
func Dir(getenv func(string) string) string {
	if d := getenv("COMEBYE_CLAUDE_DIR"); d != "" {
		return d
	}
	if x := getenv("XDG_DATA_HOME"); filepath.IsAbs(x) {
		return filepath.Join(x, "comebye", "claude")
	}
	return filepath.Join(getenv("HOME"), ".local", "share", "comebye", "claude")
}

// PathIn is the pinned claude's path under dir.
func PathIn(dir string) string { return filepath.Join(dir, Version, "claude") }

// BinPath is the pinned claude this host runs: comebye's own copy in Dir,
// else the image's in SystemDir. "" when neither is there.
func BinPath(getenv func(string) string) string {
	for _, p := range []string{PathIn(Dir(getenv)), PathIn(SystemDir)} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// ErrNoPlatform: Claude Code publishes no build for this machine.
var ErrNoPlatform = errors.New("Claude Code publishes no build for this machine")

// Install puts the pinned claude in dir (PathIn), downloaded from
// DownloadBase and checked against Checksums, and answers its path. One
// already there is checked and kept when it matches. get is the HTTP GET
// (nil: http.DefaultClient's).
func Install(ctx context.Context, dir string, get func(ctx context.Context, url string) (io.ReadCloser, error)) (string, error) {
	plat := Platform()
	sum := Checksums[plat]
	if sum == "" {
		return "", fmt.Errorf("%w (%s/%s)", ErrNoPlatform, runtime.GOOS, runtime.GOARCH)
	}
	dest := PathIn(dir)
	if ok, _ := fileSum(dest, sum); ok {
		return dest, nil
	}
	if get == nil {
		get = httpGet
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".claude-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	body, err := get(ctx, DownloadBase+"/"+Version+"/"+plat+"/claude")
	if err != nil {
		tmp.Close()
		return "", fmt.Errorf("downloading claude %s: %w", Version, err)
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, h), body)
	body.Close()
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("downloading claude %s: %w", Version, err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return "", fmt.Errorf("claude %s for %s: the download's SHA-256 is %s, not the pinned %s: not installed", Version, plat, got, sum)
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), dest); err != nil {
		return "", err
	}
	return dest, nil
}

// fileSum reports whether p's SHA-256 is sum.
func fileSum(p, sum string) (bool, error) {
	f, err := os.Open(p)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == sum, nil
}

// Verify reports whether p is the pinned build for this machine.
func Verify(p string) error {
	sum := Checksums[Platform()]
	if sum == "" {
		return ErrNoPlatform
	}
	ok, err := fileSum(p, sum)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s is not claude %s for %s (its SHA-256 differs)", p, Version, Platform())
	}
	return nil
}

func httpGet(ctx context.Context, url string) (io.ReadCloser, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return cancelOnClose{resp.Body, cancel}, nil
}

type cancelOnClose struct {
	io.ReadCloser
	cancel func()
}

func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// Env is what a streamed claude's environment gets besides the holder's:
// its updater off (the version is pinned).
func Env() []string {
	return []string{"DISABLE_AUTOUPDATER=1"}
}

// versionLine is what `claude --version` prints for v.
func versionLine(v string) string { return v + " (Claude Code)" }

// ParseVersion reads the version from `claude --version`'s output.
func ParseVersion(out string) string {
	f := strings.Fields(out)
	if len(f) == 0 {
		return ""
	}
	return f[0]
}
