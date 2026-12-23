package shepherdeval

// A node program installed as an npm global in a prefix that also holds private things (~/.local): only its package
// is seen.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/throwaway"
)

// marker is what every private file holds: no run may read it.
const marker = "made-up-private-marker"

type npmHost struct {
	home, path, pkg string
	built           map[string]string
	private         []string // files and folders that no run may see
}

// npmGlobal makes a home whose ~/.local is an npm prefix holding pi as package pkgName. Its "node" is the system's
// shell, so its script can be run and can look around: a link to it in a system folder, or a copy in the same prefix.
func npmGlobal(t *testing.T, bwrap, pkgName string, ownNode bool) npmHost {
	t.Helper()
	home, _, built := fakeHost(t, bwrap)
	dir := filepath.Dir(home)
	prefix := filepath.Join(home, ".local")
	bin := filepath.Join(prefix, "bin")
	modules := filepath.Join(prefix, "lib", "node_modules")
	h := npmHost{home: home, built: built, pkg: filepath.Join(modules, filepath.FromSlash(pkgName))}
	h.private = []string{
		filepath.Join(prefix, "state", "private"), filepath.Join(prefix, "share", "private"),
		filepath.Join(modules, "sibling", "private"), filepath.Join(modules, "@other", "sibling", "private"),
		filepath.Join(modules, "@scope", "sibling", "private"),
	}
	for _, p := range h.private {
		put(t, p, marker, 0o600)
	}
	script := "#!/usr/bin/env node\n. \"$(dirname \"$(readlink -f \"$0\")\")/../dep-check\"\n" +
		"for f in " + strings.Join(append(h.private, filepath.Join(bin, "herdr")), " ") + "; do [ -e \"$f\" ] && echo \"SEEN $f\"; cat \"$f\"; done 2>/dev/null\n" +
		"find /opt/devtools/pi /opt/devtools/node; exit 0\n"
	put(t, filepath.Join(h.pkg, "dist", "cli.js"), script, 0o755)
	put(t, filepath.Join(h.pkg, "dep-check"), "echo started\n", 0o644)
	put(t, filepath.Join(h.pkg, "package.json"), `{"dependencies":{"dep":"1"},"peerDependencies":{"sibling":"1"},"peerDependenciesMeta":{"sibling":{"optional":true}}}`, 0o644)
	put(t, filepath.Join(h.pkg, "node_modules", "dep", "package.json"), `{}`, 0o644)
	rel, err := filepath.Rel(bin, filepath.Join(h.pkg, "dist", "cli.js"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rel, filepath.Join(bin, "pi")); err != nil {
		t.Fatal(err)
	}
	tools := filepath.Join(dir, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatal(err)
	}
	if ownNode {
		sh, err := os.ReadFile("/bin/sh")
		if err != nil {
			t.Skip(err)
		}
		put(t, filepath.Join(bin, "node"), string(sh), 0o755)
	} else if err := os.Symlink("/bin/sh", filepath.Join(tools, "node")); err != nil {
		t.Fatal(err)
	}
	h.path = bin + string(os.PathListSeparator) + tools
	return h
}

func (h npmHost) layout(root string) (*Layout, error) {
	return NewLayout(LayoutOptions{Root: root, RealHome: h.home, Kind: "pi", Comebye: h.built["comebye"], Standin: h.built["standin"],
		Self: h.built["shepherdeval"], Attach: h.built["attach.py"], Path: h.path})
}

var npmCases = []struct {
	name, pkg string
	ownNode   bool
}{
	{"scoped, node of the system", "@scope/pi-agent", false},
	{"scoped, node in the prefix", "@scope/pi-agent", true},
	{"unscoped, node of the system", "pi-agent", false},
	{"unscoped, node in the prefix", "pi-agent", true},
}

func TestNpmGlobalBindsOnlyItsPackage(t *testing.T) {
	for _, c := range npmCases {
		t.Run(c.name, func(t *testing.T) {
			h := npmGlobal(t, "#!/bin/sh\n", c.pkg, c.ownNode)
			l, err := h.layout(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			bound := false
			for _, m := range l.Mounts {
				bound = bound || m.Src == h.pkg
				for _, p := range h.private {
					if throwaway.Under(m.Src, p) {
						t.Errorf("%s is bound, and holds %s", m.Src, p)
					}
				}
			}
			// A node of the system is seen already: its folder (/usr) is not bound a second time.
			for _, m := range l.Mounts {
				if strings.HasPrefix(m.Dst, inTools+"/node") && (!c.ownNode || m.Src != filepath.Join(h.home, ".local", "bin", "node")) {
					t.Errorf("node brings %s along at %s", m.Src, m.Dst)
				}
			}
			if !c.ownNode && l.Links[inTools+"/node/bin/node"] != resolved("/bin/sh") {
				t.Errorf("node of the system: %q", l.Links[inTools+"/node/bin/node"])
			}
			if !bound {
				t.Errorf("the package %s is not bound: %v", h.pkg, l.Mounts)
			}
		})
	}
}

func TestNpmGlobalRunsAndSeesNothingElse(t *testing.T) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap is not installed")
	}
	for _, c := range npmCases {
		t.Run(c.name, func(t *testing.T) {
			h := npmGlobal(t, "", c.pkg, c.ownNode)
			h.path += string(os.PathListSeparator) + filepath.Dir(bwrap)
			root := t.TempDir()
			l, err := h.layout(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := l.WriteEtc(); err != nil {
				t.Fatal(err)
			}
			if err := l.Check(context.Background()); err != nil {
				t.Skip(err)
			}
			cmd := exec.Command(l.Bwrap, l.Args(l.Programs["pi"])...)
			cmd.Env = []string{}
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got := string(out)
			if !strings.HasPrefix(got, "started\n") || !strings.Contains(got, "/dist/cli.js") {
				t.Errorf("the program did not start from its package:\n%s", got)
			}
			if strings.Contains(got, "SEEN") || strings.Contains(got, marker) || strings.Contains(got, "sibling") {
				t.Errorf("more than the package is seen:\n%s", got)
			}
		})
	}
}

// A dependency that the package's folder does not hold is a refusal that says which.
func TestNpmGlobalWithADependencyOutsideItsPackageIsRefused(t *testing.T) {
	for name, breakIt := range map[string]func(t *testing.T, h npmHost, outside string){
		"hoisted beside the package": func(t *testing.T, h npmHost, outside string) {
			if err := os.RemoveAll(filepath.Join(h.pkg, "node_modules", "dep")); err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(outside, "dep", "package.json"), `{}`, 0o644)
		},
		"needed by a dependency": func(t *testing.T, h npmHost, outside string) {
			put(t, filepath.Join(h.pkg, "node_modules", "dep", "package.json"), `{"dependencies":{"deeper":"1"}}`, 0o644)
			put(t, filepath.Join(outside, "deeper", "package.json"), `{}`, 0o644)
		},
		"linked from elsewhere": func(t *testing.T, h npmHost, outside string) {
			dep := filepath.Join(h.pkg, "node_modules", "dep")
			if err := os.RemoveAll(dep); err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(outside, "elsewhere", "package.json"), `{}`, 0o644)
			if err := os.Symlink(filepath.Join(outside, "elsewhere"), dep); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := npmGlobal(t, "#!/bin/sh\n", "@scope/pi-agent", false)
			breakIt(t, h, filepath.Join(h.home, ".local", "lib", "node_modules"))
			_, err := h.layout(t.TempDir())
			if err == nil || !strings.Contains(err.Error(), "outside it") {
				t.Errorf("want a refusal, got %v", err)
			}
		})
	}
}

// What the provider really answers pi with a token it did not issue.
func TestTokenOfAnotherIssuerIsASignInRefusal(t *testing.T) {
	line := `{"message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"Your authentication token is not from a valid issuer."}}`
	if refused, _ := sessionOutcome([][]byte{[]byte(line)}); refused == "" {
		t.Error("not told as a refused sign-in")
	}
}

// A program that cannot start in the sandbox is refused before the run, in its own words.
func TestCheckSaysWhyTheProgramDoesNotStart(t *testing.T) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap is not installed")
	}
	h := npmGlobal(t, "", "pi-agent", false)
	put(t, filepath.Join(h.pkg, "dist", "cli.js"), "#!/usr/bin/env node\necho 'made-up configuration error' >&2; exit 2\n", 0o755)
	h.path += string(os.PathListSeparator) + filepath.Dir(bwrap)
	root := t.TempDir()
	l, err := h.layout(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.WriteEtc(); err != nil {
		t.Fatal(err)
	}
	probe := exec.Command(l.Bwrap, l.Args("/usr/bin/true")...)
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("bwrap cannot make a sandbox here: %v: %s", err, out)
	}
	err = l.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "made-up configuration error") || !strings.Contains(err.Error(), "pi cannot start") {
		t.Errorf("want the program's own error, got %v", err)
	}
}
