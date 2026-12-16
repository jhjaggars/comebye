package web

import (
	"io/fs"
	"path"
	"slices"
	"sync"
)

// Shell is what the service worker (sw.js, SHELL) keeps for a cold open with
// no network: what index.html loads at start. The lazy, large files
// (mermaid, highlight.js, the speech-to-text runtime) are left out. sw.js
// and tools/uitest/shell.mjs each hold a copy in a "vocab:begin shell"
// block, which assets_test.go compares with this list.
var Shell = []string{"./", "themes.js", "vendor/marked.umd.js", "vendor/purify.min.js", "app.js", "unlockcrypto.js",
	"keys.js", "sidepanel.js", "stt.js", "manifest.webmanifest", "favicon.svg", "icon-192.png", "icon-512.png"}

// versionExempt names the embedded files whose content does not define the
// app version: a change to one of them does not reload open pages. Every
// other embedded file does (VersionFiles). A script must never be here
// (assets_test.go checks it).
var versionExempt = []struct{ Pattern, Why string }{
	{"*.png", "icons: the browser fetches them again on its own schedule"},
	{"*.svg", "icons: the browser fetches them again on its own schedule"},
	{"vendor/LICENSE-*.txt", "license texts, never loaded by the app"},
}

// exempt is the reason name is left out of the version, or "".
func exempt(name string) string {
	for _, x := range versionExempt {
		if ok, _ := path.Match(x.Pattern, name); ok {
			return x.Why
		}
	}
	return ""
}

var versionFiles = sync.OnceValue(func() []string {
	var out []string
	_ = fs.WalkDir(FS, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && exempt(name) == "" {
			out = append(out, name)
		}
		return err
	})
	slices.Sort(out)
	return out
})

// VersionFiles are the embedded files whose content defines the app
// version, sorted: every embedded file but the exceptions in versionExempt.
// It comes from the embedded files themselves, so a script added to the
// embed is part of the version without anyone listing it.
func VersionFiles() []string { return slices.Clone(versionFiles()) }
