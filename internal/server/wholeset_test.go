package server

import (
	"flag"
	"path/filepath"
	"strings"
	"testing"
)

// wholeSetHere refuses a plain `go test ./...` on a machine that sends heavy runs to a test VM
// (tools/ci/prefer-vm.sh): tools/ci/gotest.sh goes there, the go command alone cannot. This package is by far the
// longest, so its TestMain is where the check is. It answers only for a run of the whole set: one package, -run or
// -list stay local, and so does everything in CI, on the VM, under the wrappers and with TEST_VM=local. A machine
// with no test VM configured never sees it. It returns what to print, or "".
func wholeSetHere(env func(string) string, parent []string, filtered bool, exists func(string) bool) string {
	for _, k := range []string{"CI", "GITHUB_ACTIONS", "COMEBYE_ON_VM", "COMEBYE_VM_DECIDED"} {
		if env(k) != "" {
			return ""
		}
	}
	if filtered || env("TEST_VM") == "local" || len(parent) < 2 || filepath.Base(parent[0]) != "go" {
		return ""
	}
	whole := false
	for _, a := range parent[1:] {
		whole = whole || a == "all" || strings.HasSuffix(a, "...")
	}
	if !whole {
		return ""
	}
	dir := env("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(env("HOME"), ".config")
	}
	for _, c := range [][2]string{{"TEST_POOL_CONFIG", "test-pool"}, {"TEST_VM_CONFIG", "test-vm"}} {
		f := env(c[0])
		if f == "" {
			f = filepath.Join(dir, "comebye-worker", c[1])
		}
		if exists(f) {
			return "comebye: this machine runs the whole test set on a test VM. Run tools/ci/gotest.sh instead " +
				"(docs/test-tiers.md), or TEST_VM=local go test ... to run it here."
		}
	}
	return ""
}

// parentArgs is the command line of the process that started this one (the go command, under go test); nil where
// there is no /proc.
func parentArgs(read func(string) ([]byte, error), ppid string) []string {
	b, err := read("/proc/" + ppid + "/cmdline")
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
}

// testsFiltered says whether -run or -list narrows this run.
func testsFiltered() bool {
	for _, n := range []string{"test.run", "test.list"} {
		if f := flag.Lookup(n); f != nil && f.Value.String() != "" {
			return true
		}
	}
	return false
}

func TestWholeSetHere(t *testing.T) {
	whole := []string{"/usr/bin/go", "test", "-race", "./..."}
	for _, c := range []struct {
		name     string
		env      map[string]string
		parent   []string
		filtered bool
		config   string
		refused  bool
	}{
		{name: "whole set, a pool", parent: whole, config: "/h/.config/comebye-worker/test-pool", refused: true},
		{name: "whole set, one VM", parent: whole, config: "/h/.config/comebye-worker/test-vm", refused: true},
		{name: "a pattern", parent: []string{"go", "test", "./internal/..."}, config: "/h/.config/comebye-worker/test-vm", refused: true},
		{name: "no VM configured", parent: whole},
		{name: "one package", parent: []string{"go", "test", "./internal/server"}, config: "/h/.config/comebye-worker/test-vm"},
		{name: "-run", parent: whole, filtered: true, config: "/h/.config/comebye-worker/test-vm"},
		{name: "not under go", parent: []string{"bash", "./..."}, config: "/h/.config/comebye-worker/test-vm"},
		{name: "no /proc", config: "/h/.config/comebye-worker/test-vm"},
		{name: "TEST_VM=local", env: map[string]string{"TEST_VM": "local"}, parent: whole, config: "/h/.config/comebye-worker/test-vm"},
		{name: "a wrapper", env: map[string]string{"COMEBYE_VM_DECIDED": "1"}, parent: whole, config: "/h/.config/comebye-worker/test-vm"},
		{name: "on the VM", env: map[string]string{"COMEBYE_ON_VM": "1"}, parent: whole, config: "/h/.config/comebye-worker/test-vm"},
		{name: "CI", env: map[string]string{"CI": "true"}, parent: whole, config: "/h/.config/comebye-worker/test-vm"},
	} {
		env := func(k string) string {
			if k == "HOME" {
				return "/h"
			}
			return c.env[k]
		}
		got := wholeSetHere(env, c.parent, c.filtered, func(f string) bool { return f == c.config })
		if (got != "") != c.refused {
			t.Errorf("%s: %q, want refused=%v", c.name, got, c.refused)
		}
	}
	read := func(string) ([]byte, error) { return []byte("go\x00test\x00./...\x00"), nil }
	if got := parentArgs(read, "1"); len(got) != 3 || got[2] != "./..." {
		t.Errorf("parentArgs: %q", got)
	}
}
