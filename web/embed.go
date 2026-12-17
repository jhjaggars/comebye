// Package web embeds the phone app's static assets.
package web

import "embed"

// FS holds the static files served at /. Every script at the top level and
// in app/ is embedded (*.js, app/*.js), so a script added to the page needs
// only its place in Shell (assets.go); assets_test.go checks that each one is
// in Shell or is one of the scripts loaded later (workerScripts).
//
//go:embed index.html *.js app/*.js manifest.webmanifest icon-192.png icon-512.png favicon.svg vendor/*.js vendor/hljs/*.js vendor/LICENSE-*.txt
var FS embed.FS
