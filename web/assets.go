package web

import (
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"
)

// Shell is what the service worker (sw.js, SHELL) keeps for a cold open with
// no network: what index.html loads at start, in load order. The app's own
// code is the scripts in app/: core.js first, then one per screen, launch.js
// last (see the top of app/core.js). The lazy, large files
// (mermaid, highlight.js, the speech-to-text runtime) are left out. sw.js
// and tools/uitest/shell.mjs each hold a copy in a "vocab:begin shell"
// block, which assets_test.go compares with this list.
var Shell = []string{"./", "themes.js", "vendor/marked.umd.js", "vendor/purify.min.js",
	"app/core.js", "app/list.js", "app/chat.js", "app/requests.js", "app/todo.js", "app/removals.js", "app/pages.js", "app/transcripts.js",
	"app/status.js", "app/summaries.js", "app/usage.js", "app/peers.js", "app/provisioning.js", "app/releases.js", "app/settings.js", "app/launch.js",
	"unlockcrypto.js", "keys.js", "sidepanel.js", "stt.js", "manifest.webmanifest", "favicon.svg", "icon-192.png", "icon-512.png"}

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

// PageScripts are the app's own scripts that index.html loads, in load order:
// the .js names in Shell, the vendored libraries left out. index.html's
// <script> tags are Shell's scripts in this order (assets_test.go checks), so
// a script added to the page is added to Shell, and every list of scripts
// (the page, sw.js, the embed, CI's selection, the tests that read the app's
// source) follows from it.
func PageScripts() []string {
	var out []string
	for _, s := range Shell {
		if path.Ext(s) == ".js" && !strings.HasPrefix(s, "vendor/") {
			out = append(out, s)
		}
	}
	return out
}

// PageSource is every page script's text, joined in load order, so a test
// that looks for a function or a pattern finds it in whichever script holds
// it.
func PageSource() ([]byte, error) {
	var b []byte
	for _, s := range PageScripts() {
		src, err := FS.ReadFile(s)
		if err != nil {
			return nil, err
		}
		b = append(append(b, src...), '\n')
	}
	return b, nil
}
