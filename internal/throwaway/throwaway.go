// Package throwaway keeps a throwaway hub (a live check, a browser check,
// the dev harness) away from the real hub and the real host's state, by
// code: comebye serve -throwaway ROOT runs Check before anything starts and
// refuses on any problem, and every clean-up it does is confined to ROOT
// (Under). See tools/throwaway.sh for the scripts' side.
package throwaway

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Under reports whether p is root or inside it (both cleaned; ~ is not
// expanded here).
func Under(root, p string) bool {
	if root == "" || p == "" || !filepath.IsAbs(root) || !filepath.IsAbs(p) {
		return false
	}
	root, p = filepath.Clean(root), filepath.Clean(p)
	if root == "/" {
		return false // a root of / confines nothing
	}
	return p == root || strings.HasPrefix(p, root+"/")
}

// reach are COMEBYE_* variables that name a hub, a login or a credential:
// inherited, they would point a throwaway hub (or its agents) at the real
// one.
var reach = map[string]bool{
	"COMEBYE_URL": true, "COMEBYE_LOGIN": true, "COMEBYE_CHAT_TOKEN": true, "COMEBYE_PEERS": true,
	"COMEBYE_PUBLIC_URL": true, "COMEBYE_PAGES_URL": true, "COMEBYE_NTFY_URL": true, "COMEBYE_NTFY_TOPIC": true,
	"COMEBYE_RELEASES_URL": true, "COMEBYE_PROVISION_CONFIG": true, "COMEBYE_SOCK": true, "COMEBYE_PUSH_SUBJECT": true,
}

// readOnly are COMEBYE_* variables that may name a path outside the root:
// the hub only reads it (the web app served from a checkout, a browser).
var readOnly = map[string]bool{"COMEBYE_DEV_WEB_DIR": true, "COMEBYE_CHROME": true}

// confined are other variables that move state or credentials: set, they
// must lie under the root.
var confined = []string{"XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "CLAUDE_CONFIG_DIR", "GNUPGHOME"}

// Facts are what Check looks at.
type Facts struct {
	// Root is the throwaway root: every path the hub writes lies under it.
	Root string
	// Env is the hub's environment (os.Environ()).
	Env []string
	// AccountHome is the account's real home directory (from the password
	// database, not $HOME).
	AccountHome string
	// Paths are the hub's path flags by name (expanded): each must lie
	// under Root. Empty values are skipped.
	Paths map[string]string
	// Addr is the listen address; RealAddrs are the real hub's.
	Addr      string
	RealAddrs []string
}

// Check returns why a throwaway hub with these facts must not start, one
// sentence each; none means it may.
func Check(f Facts) []string {
	var out []string
	if !filepath.IsAbs(f.Root) || filepath.Clean(f.Root) == "/" {
		return []string{"the throwaway root " + quote(f.Root) + " is not an absolute directory below /"}
	}
	env := map[string]string{}
	for _, kv := range f.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	home := env["HOME"]
	switch {
	case home == "":
		out = append(out, "HOME is not set: give the hub a home of its own under "+f.Root)
	case f.AccountHome != "" && filepath.Clean(home) == filepath.Clean(f.AccountHome):
		out = append(out, "HOME is the account's real home ("+home+"): the hub would find the real agent token, Claude's config and the real hub's state there; give it a home under "+f.Root)
	case !Under(f.Root, home):
		out = append(out, "HOME ("+home+") is outside the throwaway root "+f.Root)
	}
	expand := func(p string) string {
		if p == "~" {
			return home
		}
		if strings.HasPrefix(p, "~/") && home != "" {
			return filepath.Join(home, p[2:])
		}
		return p
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := env[k]
		switch {
		case strings.HasPrefix(k, "HERDRPHONE_"):
			out = append(out, k+" is set: it is a pre-rename name of a COMEBYE_* setting from the real environment; start the harness with a clean environment (env -i)")
		case strings.HasPrefix(k, "HERDR_"):
			out = append(out, k+" is set: it is the real herdr's (an agent pane's identity or socket); start the harness with a clean environment (env -i)")
		case strings.HasPrefix(k, "COMEBYE_"):
			switch {
			case reach[k] || strings.Contains(k, "TOKEN"):
				out = append(out, k+" is set: it names a hub, login or credential, so the hub or its agents could reach the real hub; start the harness with a clean environment (env -i)")
			case strings.Contains(v, "://"):
				out = append(out, k+" names an address ("+v+"): an inherited address could be the real hub's")
			case readOnly[k]:
			case looksLikePath(v) && !Under(f.Root, expand(v)):
				out = append(out, k+" ("+v+") is a path outside the throwaway root "+f.Root)
			}
		}
	}
	for _, k := range confined {
		if v, ok := env[k]; ok && v != "" && !Under(f.Root, expand(v)) {
			out = append(out, k+" ("+v+") is outside the throwaway root "+f.Root)
		}
	}
	// The agent token an agent's CLI would read, and the state the hub's
	// own defaults would use.
	tokenDir := env["COMEBYE_STATE_DIR"]
	if tokenDir == "" {
		if x := env["XDG_STATE_HOME"]; filepath.IsAbs(x) {
			tokenDir = filepath.Join(x, "comebye")
		} else if home != "" {
			tokenDir = filepath.Join(home, ".local", "state", "comebye")
		}
	}
	if tokenDir = expand(tokenDir); tokenDir != "" && !Under(f.Root, tokenDir) {
		tok := filepath.Join(tokenDir, "agent-token")
		if _, err := os.Stat(tok); err == nil {
			out = append(out, "a real agent token is visible at "+tok+": an agent's comebye CLI would use it to reach the real hub")
		} else {
			out = append(out, "the agent CLI's state directory ("+tokenDir+") is outside the throwaway root "+f.Root)
		}
	}
	names := make([]string, 0, len(f.Paths))
	for k := range f.Paths {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := expand(f.Paths[k])
		if v != "" && !Under(f.Root, v) {
			out = append(out, "-"+k+" ("+v+") is outside the throwaway root "+f.Root)
		}
	}
	for _, a := range f.RealAddrs {
		if sameAddr(f.Addr, a) {
			out = append(out, "-addr "+f.Addr+" is the real hub's address: agents and the CLI reach the real hub there by default")
		}
	}
	return out
}

func looksLikePath(v string) bool { return strings.HasPrefix(v, "/") || strings.HasPrefix(v, "~") }

func sameAddr(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(s)
		if strings.HasPrefix(s, ":") {
			s = "127.0.0.1" + s
		}
		return strings.Replace(s, "localhost:", "127.0.0.1:", 1)
	}
	return a != "" && norm(a) == norm(b)
}

func quote(s string) string { return "\"" + s + "\"" }
