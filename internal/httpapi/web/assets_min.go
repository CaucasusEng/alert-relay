//go:build minassets

package web

import (
	"embed"
	"io/fs"
)

// Release builds embed the minified copy of static/ and a copy of the templates
// that `go run ./internal/httpapi/web/gen dist` (make assets) writes to dist/. dist/ is
// git-ignored: without it a minassets build fails to compile ("pattern dist: no matching
// files"), it never silently falls back to stale files.
//
//go:embed dist
var embedded embed.FS

// assetFS returns the embedded files: static/ and templates/ at its root.
func assetFS() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic("web: embedded dist: " + err.Error()) // cannot happen: the directory is embedded
	}
	return sub
}
