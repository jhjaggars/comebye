package web

import (
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/jhjaggars/comebye/internal/vocab"
)

// Every embedded script (and page, and the manifest) defines the app
// version, unless a named exception covers it; each exception still covers
// an embedded file, so none is left behind by a rename.
func TestVersionFilesCoverEveryScript(t *testing.T) {
	vf := VersionFiles()
	if !slices.IsSorted(vf) || len(vf) == 0 {
		t.Fatalf("VersionFiles() = %q: empty or not sorted", vf)
	}
	var all []string
	if err := fs.WalkDir(FS, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			all = append(all, name)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range all {
		in, ex := slices.Contains(vf, name), exempt(name) != ""
		switch ext := path.Ext(name); {
		case in == ex:
			t.Errorf("%s: in VersionFiles %v, exempt %v (exactly one must hold)", name, in, ex)
		case ex && (ext == ".js" || ext == ".html" || ext == ".webmanifest"):
			t.Errorf("%s is exempt from the version, but it is a script or page: a change to it would not reload open pages", name)
		}
	}
	for _, x := range versionExempt {
		if !slices.ContainsFunc(all, func(n string) bool { ok, _ := path.Match(x.Pattern, n); return ok }) {
			t.Errorf("exception %q (%s) matches no embedded file", x.Pattern, x.Why)
		}
	}
	for _, must := range []string{"index.html", "app.js", "sw.js", "unlockcrypto.js", "keys.js", "vendor/marked.umd.js"} {
		if !slices.Contains(vf, must) {
			t.Errorf("%s is not in VersionFiles", must)
		}
	}
}

// sw.js's SHELL is web.Shell, and every name in it is embedded.
func TestShellBlocks(t *testing.T) {
	for _, c := range []struct{ file, prefix string }{{"sw.js", ""}, {"../tools/uitest/shell.mjs", "/"}} {
		var b []byte
		var err error
		if strings.HasPrefix(c.file, "..") {
			b, err = os.ReadFile(c.file)
		} else {
			b, err = FS.ReadFile(c.file)
		}
		if err != nil {
			t.Fatal(err)
		}
		got, err := vocab.Block(string(b), "shell")
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		want := make([]string, len(Shell))
		for i, s := range Shell {
			want[i] = s
			if c.prefix != "" {
				want[i] = c.prefix + strings.TrimPrefix(s, "./")
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s SHELL = %q, web.Shell gives %q", c.file, got, want)
		}
	}
	for _, s := range Shell {
		if s == "./" {
			continue
		}
		if _, err := FS.ReadFile(s); err != nil {
			t.Errorf("Shell has %s, which is not embedded", s)
		}
	}
}
