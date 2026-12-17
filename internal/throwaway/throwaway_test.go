package throwaway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clean is the environment a harness gives its hub: its own HOME and
// nothing inherited.
func clean(root string) []string {
	return []string{"HOME=" + filepath.Join(root, "home"), "PATH=/usr/bin", "COMEBYE_SCRATCH_DIR=" + filepath.Join(root, "scratch"), "COMEBYE_USAGE_INTERVAL=5s", "COMEBYE_DEV_WEB_DIR=/src/web"}
}

func facts(root string, env []string) Facts {
	return Facts{Root: root, Env: env, AccountHome: "/home/real", Addr: "127.0.0.1:27001", RealAddrs: []string{"127.0.0.1:8741"},
		Paths: map[string]string{"state-dir": filepath.Join(root, "state"), "sock": filepath.Join(root, "h.sock"), "scratch-dir": filepath.Join(root, "tmp")}}
}

func refuses(t *testing.T, f Facts, want string) {
	t.Helper()
	got := Check(f)
	for _, p := range got {
		if strings.Contains(p, want) {
			return
		}
	}
	t.Errorf("Check = %q; want a refusal saying %q", got, want)
}

func TestCleanEnvironmentStarts(t *testing.T) {
	root := t.TempDir()
	if got := Check(facts(root, clean(root))); len(got) != 0 {
		t.Fatalf("a clean throwaway environment was refused: %q", got)
	}
}

func TestRefusesTheRealHome(t *testing.T) {
	root := t.TempDir()
	env := append(clean(root), "HOME=/home/real")
	refuses(t, facts(root, env), "the account's real home")
	refuses(t, facts(root, []string{"HOME=/elsewhere"}), "outside the throwaway root")
	refuses(t, facts(root, []string{"PATH=/usr/bin"}), "HOME is not set")
}

func TestRefusesAVisibleRealAgentToken(t *testing.T) {
	root, real := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "agent-token"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	refuses(t, facts(root, append(clean(root), "COMEBYE_STATE_DIR="+real)), "a real agent token is visible at "+filepath.Join(real, "agent-token"))
	// Through XDG_STATE_HOME too: the CLI's default state directory.
	xdg := t.TempDir()
	os.MkdirAll(filepath.Join(xdg, "comebye"), 0o700)
	os.WriteFile(filepath.Join(xdg, "comebye", "agent-token"), []byte("secret"), 0o600)
	refuses(t, facts(root, append(clean(root), "XDG_STATE_HOME="+xdg)), "a real agent token is visible")
}

func TestRefusesAnInheritedComebyeVariable(t *testing.T) {
	root := t.TempDir()
	refuses(t, facts(root, append(clean(root), "COMEBYE_URL=http://127.0.0.1:8741")), "COMEBYE_URL is set")
	refuses(t, facts(root, append(clean(root), "COMEBYE_CHAT_TOKEN=x")), "COMEBYE_CHAT_TOKEN is set")
	refuses(t, facts(root, append(clean(root), "COMEBYE_WORKTREE_ROOT=/home/real/.worktrees")), "COMEBYE_WORKTREE_ROOT (/home/real/.worktrees) is a path outside")
	refuses(t, facts(root, append(clean(root), "COMEBYE_RELAY=https://hub.example")), "names an address")
}

func TestRefusesHerdrVariables(t *testing.T) {
	root := t.TempDir()
	refuses(t, facts(root, append(clean(root), "HERDR_PANE_ID=w3:p1")), "HERDR_PANE_ID is set")
	refuses(t, facts(root, append(clean(root), "HERDR_SOCKET_PATH=/home/real/.config/herdr/herdr.sock")), "HERDR_SOCKET_PATH is set")
}

func TestRefusesPathsAndTheRealAddress(t *testing.T) {
	root := t.TempDir()
	f := facts(root, clean(root))
	f.Paths["scratch-dir"] = "/tmp"
	refuses(t, f, "-scratch-dir (/tmp) is outside")
	f = facts(root, clean(root))
	f.Addr = "127.0.0.1:8741"
	refuses(t, f, "the real hub's address")
	f = facts(root, append(clean(root), "CLAUDE_CONFIG_DIR=/home/real/.claude"))
	refuses(t, f, "CLAUDE_CONFIG_DIR")
	if got := Check(Facts{Root: "/"}); len(got) != 1 {
		t.Errorf("a root of / = %q; want one refusal", got)
	}
}

func TestUnder(t *testing.T) {
	for _, c := range []struct {
		root, p string
		want    bool
	}{{"/a/b", "/a/b", true}, {"/a/b", "/a/b/c", true}, {"/a/b", "/a/bc", false}, {"/a/b", "/a", false}, {"/", "/x", false}, {"/a/b", "/a/b/../c", false}, {"", "/x", false}} {
		if got := Under(c.root, c.p); got != c.want {
			t.Errorf("Under(%q, %q) = %v; want %v", c.root, c.p, got, c.want)
		}
	}
}
