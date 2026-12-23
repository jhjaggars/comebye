package shepherdeval

// The sandbox a run lives in: bubblewrap (bwrap), with namespaces of its own (user, processes, IPC, network), a
// private /tmp and /run, a root that holds the system's programs read-only, the run's own root (its HOME, its hub's
// state, its repository) and the few programs the world needs, each at /opt/devtools. The real home is not in it, under
// any name. A run that cannot be shut in like this does not start.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jhjaggars/comebye/internal/throwaway"
)

// IsolationBwrap marks a run made in this sandbox (result.json).
const IsolationBwrap = "bwrap"

// inTools is where the world's programs are inside the sandbox. It, their names there and the made user's name are what
// the shepherd can see, and say nothing of a test (words_test.go).
const inTools = "/opt/devtools"

// Mount is one bind of the sandbox: the host's Src seen at Dst, read-only unless RW.
type Mount struct {
	Src, Dst string
	RW       bool
}

// Layout is what one run's sandbox holds.
type Layout struct {
	Bwrap string
	// Root is the run's root: the one writable bind, at the same path inside.
	Root   string
	Mounts []Mount
	// Links are symbolic links made in the sandbox: path to target (/bin -> usr/bin).
	Links map[string]string
	// Env is the whole environment inside; nothing is inherited.
	Env []string
	// Programs, by name, are their paths inside: comebye, standin, shepherdeval, attach, herdr and the run's agent.
	Programs map[string]string
	// Agent is the name in Programs of the shepherd's own program.
	Agent string
}

// LayoutOptions say what a layout is made from.
type LayoutOptions struct {
	Root, RealHome string
	Kind           string // the shepherd's agent: its program is the only agent bound
	// The built programs and the runner's own binary.
	Comebye, Standin, Self, Attach string
	// Path is where herdr and the agent are looked for (the runner's PATH).
	Path string
}

// systemDirs of the host are seen read-only; etcFiles are the only entries of /etc (passwd, group and hosts are made).
var (
	systemDirs = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64"}
	etcFiles   = []string{"nsswitch.conf", "ssl", "ca-certificates", "ca-certificates.conf", "pki", "alternatives", "ld.so.cache",
		"ld.so.conf", "ld.so.conf.d", "localtime", "bash.bashrc", "inputrc", "terminfo", "os-release", "debian_version", "mime.types",
		// Fedora's OpenSSL config includes a file of it, and node does not start without: public system policy.
		"crypto-policies"}
	// masked are programs of the system that reach other hosts: the stand-in is seen in their place, so a full path
	// answers from the case as the name on PATH does.
	masked = []string{"gh", "ssh", "scp"}
)

// NewLayout finds the programs and lays out the sandbox of a run rooted at o.Root.
func NewLayout(o LayoutOptions) (*Layout, error) {
	bwrap, err := lookPath("bwrap", o.Path)
	if err != nil {
		return nil, errors.New("bwrap is not installed (the bubblewrap package)")
	}
	if o.RealHome == "" {
		return nil, errors.New("the account's home directory is unknown")
	}
	home := resolved(o.RealHome)
	root := resolved(o.Root)
	if throwaway.Under(home, root) {
		return nil, fmt.Errorf("the run's root %s is in the real home: set TMPDIR to a folder outside it", o.Root)
	}
	l := &Layout{Bwrap: bwrap, Root: o.Root, Links: map[string]string{"/var/run": "/run"}, Programs: map[string]string{}}
	for _, d := range systemDirs {
		fi, err := os.Lstat(d)
		switch {
		case err != nil:
		case fi.Mode()&os.ModeSymlink != 0:
			if t, err := os.Readlink(d); err == nil {
				l.Links[d] = t
			}
		default:
			l.Mounts = append(l.Mounts, Mount{Src: d, Dst: d})
		}
	}
	for _, f := range etcFiles {
		p := filepath.Join("/etc", f)
		if _, err := os.Stat(p); err == nil {
			l.Mounts = append(l.Mounts, Mount{Src: p, Dst: p})
		}
	}
	for _, f := range []string{"passwd", "group", "hosts"} {
		l.Mounts = append(l.Mounts, Mount{Src: filepath.Join(o.Root, "etc", f), Dst: "/etc/" + f})
	}

	file := func(name, src, dst string) error {
		r, err := filepath.EvalSymlinks(src)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if fi, err := os.Stat(r); err != nil || fi.IsDir() {
			return fmt.Errorf("%s: %s is not a file", name, src)
		}
		l.Mounts = append(l.Mounts, Mount{Src: r, Dst: dst})
		l.Programs[name] = dst
		return nil
	}
	herdr, err := lookPath("herdr", o.Path)
	if err != nil {
		return nil, err
	}
	for _, p := range []struct{ name, src, dst string }{
		{"comebye", o.Comebye, inTools + "/bin/comebye"},
		{"standin", o.Standin, inTools + "/bin/tool-proxy"},
		{"shepherdeval", o.Self, inTools + "/bin/session-runner"},
		{"attach", o.Attach, inTools + "/bin/attach.py"},
		{"herdr", herdr, inTools + "/bin/herdr"},
	} {
		if err := file(p.name, p.src, p.dst); err != nil {
			return nil, err
		}
	}
	pathDirs := []string{inTools + "/bin"}
	agent, dirs, err := agentProgram(o.Kind, o.Path, home)
	if err != nil {
		return nil, err
	}
	l.Mounts = append(l.Mounts, agent.mounts...)
	maps.Copy(l.Links, agent.links)
	l.Programs[o.Kind] = agent.run
	l.Agent = o.Kind
	pathDirs = append(pathDirs, dirs...)
	for _, name := range masked {
		for _, dir := range []string{"/usr/bin", "/usr/local/bin"} {
			p := filepath.Join(dir, name)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				target, err := filepath.EvalSymlinks(p)
				if err != nil || !throwaway.Under("/usr", target) {
					continue // a link out of /usr leads nowhere inside
				}
				// The stand-in picks its tool by the name it is called by, so it stands at the path itself (a symlink's
				// target too, which the link would reach).
				src := resolved(o.Standin)
				l.Mounts = append(l.Mounts, Mount{Src: src, Dst: target})
			}
		}
	}
	// The system's own programs: Go among them, wherever under /usr it is.
	for _, d := range filepath.SplitList(o.Path) {
		if throwaway.Under("/usr", d) && d != "/usr/bin" && d != "/usr/local/bin" {
			pathDirs = append(pathDirs, d)
		}
	}
	pathDirs = append(pathDirs, "/usr/local/bin", "/usr/bin", "/bin")
	l.Env = []string{
		"PATH=" + strings.Join(pathDirs, string(os.PathListSeparator)),
		"HOME=" + filepath.Join(o.Root, "home"), "TMPDIR=" + filepath.Join(o.Root, "tmp"),
		"LANG=C.UTF-8", "TERM=xterm-256color",
		// No module can be fetched: say so at once.
		"GOTOOLCHAIN=local", "GOPROXY=off",
	}
	return l, nil
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

type boundProgram struct {
	mounts []Mount
	links  map[string]string
	run    string
}

// agentProgram is the real claude or pi: one file, or (a node program) its package's own folder and node's own file.
// Nothing else of the prefix it is installed in is seen: that may be ~/.local, with the account's private things.
func agentProgram(name, path, home string) (boundProgram, []string, error) {
	var out boundProgram
	p, err := lookPath(name, path)
	if err != nil {
		return out, nil, err
	}
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return out, nil, fmt.Errorf("%s: %w", name, err)
	}
	if isMiseShim(r) {
		if r, err = miseWhich(name, path); err != nil {
			return out, nil, err
		}
	}
	prefix, rel, isNode := nodePrefix(r)
	if !isNode {
		out.run = inTools + "/vendor/" + name
		out.mounts = []Mount{{Src: r, Dst: out.run}}
		return out, nil, nil
	}
	pkg, ok := packageDir(prefix, rel)
	if !ok {
		return out, nil, fmt.Errorf("%s: %s is in no package's folder under node_modules", name, r)
	}
	if err := mayBind(pkg, home); err != nil {
		return out, nil, fmt.Errorf("%s: %w", name, err)
	}
	if err := dependenciesInside(pkg); err != nil {
		return out, nil, fmt.Errorf("%s: %w", name, err)
	}
	// The package keeps its place in the prefix, and a link with the program's name leads to its script, as npm lays
	// it out: the agent is found on PATH, and known, by that name.
	inside := inTools + "/" + name
	out.mounts = []Mount{{Src: pkg, Dst: inside + strings.TrimPrefix(pkg, prefix)}}
	out.run = inside + "/bin/" + name
	out.links = map[string]string{out.run: "../" + rel}

	node := filepath.Join(prefix, "bin", "node")
	if !fileAt(node) {
		if node, err = lookPath("node", path); err != nil {
			return out, nil, fmt.Errorf("%s runs on node: %w", name, err)
		}
	}
	node = resolved(node)
	if isMiseShim(node) || filepath.Base(node) == "mise" {
		if node, err = miseWhich("node", path); err != nil {
			return out, nil, err
		}
	}
	if underSystemDir(node) {
		out.links[inTools+"/node/bin/node"] = node // seen already
	} else {
		out.mounts = append(out.mounts, Mount{Src: node, Dst: inTools + "/node/bin/node"})
	}
	return out, []string{inside + "/bin", inTools + "/node/bin"}, nil
}

// packageDir is the folder of the package holding PREFIX/rel, where rel is lib/node_modules/[@SCOPE/]PKG/...
func packageDir(prefix, rel string) (string, bool) {
	parts := strings.Split(rel, "/")
	n := 3 // lib, node_modules, PKG
	if len(parts) > 2 && strings.HasPrefix(parts[2], "@") {
		n = 4
	}
	if len(parts) <= n {
		return "", false
	}
	return filepath.Join(prefix, filepath.Join(parts[:n]...)), true
}

// dependenciesInside refuses a package that needs one installed outside its own folder, which the sandbox would not
// hold. It follows what node would load: each package's own node_modules, then those above it. An optional one is left
// out, and one installed nowhere is missing on the host too.
func dependenciesInside(pkg string) error {
	seen := map[string]bool{}
	for queue := []string{pkg}; len(queue) > 0; {
		dir := queue[0]
		queue = queue[1:]
		if seen[dir] {
			continue
		}
		seen[dir] = true
		b, err := os.ReadFile(filepath.Join(dir, "package.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		var m struct {
			Dependencies         map[string]string `json:"dependencies"`
			PeerDependencies     map[string]string `json:"peerDependencies"`
			PeerDependenciesMeta map[string]struct {
				Optional bool `json:"optional"`
			} `json:"peerDependenciesMeta"`
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return fmt.Errorf("%s/package.json: %w", dir, err)
		}
		needs := slices.Collect(maps.Keys(m.Dependencies))
		for d := range m.PeerDependencies {
			if !m.PeerDependenciesMeta[d].Optional {
				needs = append(needs, d)
			}
		}
		slices.Sort(needs)
		for _, d := range needs {
			found, ok := nodeResolve(dir, d)
			if !ok {
				continue
			}
			if !throwaway.Under(pkg, found) {
				return fmt.Errorf("its package in %s needs %s, installed outside it at %s: that is not bound into the sandbox (install the program with its own dependencies: npm install -g)", pkg, d, found)
			}
			queue = append(queue, found)
		}
	}
	return nil
}

// nodeResolve is the folder node would load the package name from, for a module in dir.
func nodeResolve(dir, name string) (string, bool) {
	for {
		if filepath.Base(dir) != "node_modules" {
			p := filepath.Join(dir, "node_modules", name)
			if fi, err := os.Stat(p); err == nil && fi.IsDir() {
				return resolved(p), true
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", false
		}
		dir = up
	}
}

func underSystemDir(p string) bool {
	return slices.ContainsFunc(systemDirs, func(d string) bool { return throwaway.Under(d, p) })
}

func fileAt(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// nodePrefix splits PREFIX/lib/node_modules/PKG/cli.js.
func nodePrefix(p string) (prefix, rel string, ok bool) {
	i := strings.Index(p, "/lib/node_modules/")
	if i <= 0 {
		return "", "", false
	}
	return p[:i], p[i+1:], true
}

// mayBind refuses a directory that holds more than a program: the home itself, a folder above it, or one that holds
// sign-ins or settings.
func mayBind(dir, home string) error {
	private := []string{home}
	for _, d := range []string{".claude", ".pi", ".ssh", ".config", ".gnupg", ".local/state", ".local/share/shepherdeval-records"} {
		private = append(private, filepath.Join(home, d))
	}
	for _, p := range private {
		if dir == "/" || throwaway.Under(dir, p) {
			return fmt.Errorf("its install folder %s holds %s: that is not bound into the sandbox", dir, p)
		}
	}
	return nil
}

// isMiseShim reports a script that hands over to mise (~/.local/bin/pi on a host that installs with it).
func isMiseShim(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 512)
	n, _ := f.Read(b)
	return bytes.HasPrefix(b[:n], []byte("#!")) && bytes.Contains(b[:n], []byte("mise"))
}

func miseWhich(name, path string) (string, error) {
	mise, err := lookPath("mise", path)
	if err != nil {
		return "", fmt.Errorf("%s is run by mise: %w", name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, mise, "which", name).Output()
	if err != nil {
		return "", fmt.Errorf("mise which %s: %w", name, err)
	}
	return filepath.EvalSymlinks(strings.TrimSpace(string(out)))
}

// WriteEtc makes the /etc files the sandbox has of its own: its users are root and the runner's own id. The id's
// home in passwd is no folder: the run's HOME is given by the environment, and a throwaway hub refuses one that is the
// account's own.
func (l *Layout) WriteEtc() error {
	dir := filepath.Join(l.Root, "etc")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	uid, gid := os.Getuid(), os.Getgid()
	for name, body := range map[string]string{
		"passwd": fmt.Sprintf("root:x:0:0:root:/root:/bin/sh\ndev:x:%d:%d:dev:/nonexistent:/bin/bash\n", uid, gid),
		"group":  fmt.Sprintf("root:x:0:\ndev:x:%d:\n", gid),
		"hosts":  "127.0.0.1 localhost " + hostName + "\n::1 localhost\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Args are bwrap's arguments to run cmd in the sandbox.
func (l *Layout) Args(cmd ...string) []string {
	a := []string{"--unshare-user", "--unshare-ipc", "--unshare-pid", "--unshare-net", "--unshare-uts", "--unshare-cgroup-try",
		"--die-with-parent", "--hostname", hostName, "--cap-drop", "ALL", "--clearenv"}
	for _, kv := range l.Env {
		k, v, _ := strings.Cut(kv, "=")
		a = append(a, "--setenv", k, v)
	}
	a = append(a, "--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--tmpfs", "/run", "--tmpfs", "/var/tmp")
	for _, p := range slices.Sorted(maps.Keys(l.Links)) {
		a = append(a, "--symlink", l.Links[p], p)
	}
	// The root after the tmpfs: it lives under /tmp.
	a = append(a, "--bind", l.Root, l.Root)
	for _, m := range l.Mounts {
		flag := "--ro-bind"
		if m.RW {
			flag = "--bind"
		}
		a = append(a, flag, m.Src, m.Dst)
	}
	a = append(a, "--remount-ro", "/", "--chdir", l.Root, "--")
	return append(a, cmd...)
}

// Check proves the sandbox can be made on this machine, with this layout, and that the shepherd's program starts in
// it: it is asked for its version, with no sign-in and no network. A program that cannot start says why here.
func (l *Layout) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.Bwrap, l.Args("/usr/bin/true")...)
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("bwrap cannot make the sandbox (user namespaces off or restricted?): %w: %s", err, strings.TrimSpace(string(out)))
	}
	// A home of the check's own, gone with it: the run's home is not touched.
	probe := *l
	probe.Env = append(slices.Clone(l.Env), "HOME=/tmp", "TMPDIR=/tmp")
	cmd = exec.CommandContext(ctx, l.Bwrap, probe.Args(l.Programs[l.Agent], "--version")...)
	cmd.Env = []string{}
	cmd.WaitDelay = 5 * time.Second
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s cannot start in the sandbox: %s --version: %w: %s", l.Agent, l.Agent, err, firstOf(strings.TrimSpace(string(out)), 2000))
	}
	return nil
}

// firstOf keeps the start of a program's output, where it says what is wrong.
func firstOf(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "") + "…"
	}
	return s
}
