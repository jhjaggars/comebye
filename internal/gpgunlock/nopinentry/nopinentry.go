// Package nopinentry keeps a test's throwaway gpg-agent off the desktop.
//
// A throwaway agent would otherwise run the host's pinentry (on a GNOME
// desktop, pinentry-gnome3, which opens a GCR prompt as it starts) whenever it
// starts one: gpg-agent does so for CLEAR_PASSPHRASE whatever the pinentry
// mode. Install names a recording pinentry in the agent's gpg-agent.conf
// instead; it never shows anything, and the test fails if a pinentry was
// started with a way to reach the desktop or was asked to prompt.
//
// It uses only the standard library, so the gpgunlock package's own tests can
// use it as well as gpgtest.
package nopinentry

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// desktopEnv are the variables through which a pinentry reaches the desktop.
var desktopEnv = []string{"DISPLAY", "WAYLAND_DISPLAY", "DBUS_SESSION_BUS_ADDRESS"}

// Env returns env without the display and session bus variables.
func Env(env []string) []string {
	var out []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		keep := true
		for _, v := range desktopEnv {
			keep = keep && name != v
		}
		if keep {
			out = append(out, kv)
		}
	}
	return out
}

// script is the recording pinentry. It answers the Assuan protocol: OK to
// options and to CLEARPASSPHRASE, a cancel to anything that would prompt.
const script = `#!/bin/sh
# A pinentry for tests (internal/gpgunlock/nopinentry): it never shows anything.
log=@LOG@
printf 'start args=[%s] DISPLAY=[%s] WAYLAND_DISPLAY=[%s] DBUS_SESSION_BUS_ADDRESS=[%s]\n' "$*" "$DISPLAY" "$WAYLAND_DISPLAY" "$DBUS_SESSION_BUS_ADDRESS" >> "$log"
echo "OK nopinentry"
while IFS= read -r line; do
  case "$line" in
    BYE*) echo OK; exit 0 ;;
    GETPIN*|CONFIRM*|MESSAGE*) printf 'prompt %s\n' "$line" >> "$log"; echo "ERR 83886179 Operation cancelled" ;;
    *) echo OK ;;
  esac
done
`

// Install writes the recording pinentry into home, names it in home's
// gpg-agent.conf (before any other line is written there), and starts home's
// agent with no display or session bus in its environment. Call it before
// anything starts that agent, and after registering the cleanup that kills
// it, so that this check runs first. At the end of the test it fails t if a
// pinentry was started with a display, a Wayland socket or a session bus, or
// was asked for a PIN, a confirmation or a message.
func Install(t testing.TB, home string) {
	t.Helper()
	bin := filepath.Join(home, "nopinentry")
	log := Log(home)
	if err := os.WriteFile(bin, []byte(strings.Replace(script, "@LOG@", shellQuote(log), 1)), 0o700); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(home, "gpg-agent.conf")
	old, err := os.ReadFile(conf)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, append([]byte("pinentry-program "+bin+"\n"), old...), 0o600); err != nil {
		t.Fatal(err)
	}
	launch := exec.Command("gpgconf", "--launch", "gpg-agent")
	launch.Env = append(Env(os.Environ()), "GNUPGHOME="+home)
	if out, err := launch.CombinedOutput(); err != nil {
		t.Fatalf("gpgconf --launch gpg-agent: %v\n%s", err, out)
	}
	t.Cleanup(func() {
		if bad := Reached(log); len(bad) > 0 {
			t.Errorf("the throwaway gpg-agent started a pinentry that could reach the desktop or prompt:\n%s", strings.Join(bad, "\n"))
		}
	})
}

// Reached reads the recording pinentry's log and returns its lines that
// show a pinentry able to reach the desktop or asked to prompt.
func Reached(log string) []string {
	b, err := os.ReadFile(log)
	if err != nil {
		return nil
	}
	var bad []string
	for _, ln := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		switch {
		case strings.HasPrefix(ln, "prompt "):
			bad = append(bad, ln)
		case strings.HasPrefix(ln, "start "):
			if strings.Contains(ln, "--display") || !strings.Contains(ln, "DISPLAY=[] WAYLAND_DISPLAY=[] DBUS_SESSION_BUS_ADDRESS=[]") {
				bad = append(bad, ln)
			}
		}
	}
	return bad
}

// Log is the recording pinentry's log in home.
func Log(home string) string { return filepath.Join(home, "nopinentry.log") }

// shellQuote quotes s for sh.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
