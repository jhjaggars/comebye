package web

import (
	"io/fs"
	"os"
	"path"
	"regexp"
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
	for _, must := range []string{"index.html", "app/core.js", "app/launch.js", "sw.js", "unlockcrypto.js", "keys.js", "vendor/marked.umd.js"} {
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

// workerScripts are the top-level scripts the page does not load with a
// <script> tag, so they are not in Shell: each runs as a worker.
var workerScripts = map[string]string{
	"sw.js":         "the service worker, registered by the app",
	"stt-worker.js": "the speech-to-text worker, started on the first recording",
}

// index.html loads exactly Shell's scripts, in Shell's order, so the page,
// sw.js's cache and the tests that read the app's source (PageSource) all
// name the same scripts.
func TestPageLoadsShellScripts(t *testing.T) {
	idx, err := FS.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	var got, want []string
	for _, m := range regexp.MustCompile(`<script\b[^>]*\bsrc="([^"]+)"`).FindAllSubmatch(idx, -1) {
		got = append(got, string(m[1]))
	}
	for _, s := range Shell {
		if path.Ext(s) == ".js" {
			want = append(want, s)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("index.html loads %q; web.Shell's scripts, in order, are %q", got, want)
	}
	if len(PageScripts()) == 0 || !slices.Contains(PageScripts(), "app/core.js") {
		t.Errorf("PageScripts() = %q", PageScripts())
	}
	for _, s := range PageScripts() {
		if strings.HasPrefix(s, "vendor/") {
			t.Errorf("PageScripts has the vendored %s", s)
		}
	}
}

// Every embedded script (top level and app/) is in Shell (the page loads it)
// or is a worker the page starts: a script added to app/ is in Shell, or no
// list would carry it.
func TestEveryScriptIsShellOrWorker(t *testing.T) {
	top, err := fs.Glob(FS, "*.js")
	if err != nil || len(top) == 0 {
		t.Fatalf("no embedded scripts: %v", err)
	}
	app, err := fs.Glob(FS, "app/*.js")
	if err != nil || len(app) == 0 {
		t.Fatalf("no embedded scripts in app/: %v", err)
	}
	top = append(top, app...)
	for _, name := range top {
		_, worker := workerScripts[name]
		if in := slices.Contains(Shell, name); in == worker {
			t.Errorf("%s: in web.Shell %v, a worker %v (exactly one must hold)", name, in, worker)
		}
	}
	for name := range workerScripts {
		if !slices.Contains(top, name) {
			t.Errorf("workerScripts names %s, which is not embedded", name)
		}
	}
}
