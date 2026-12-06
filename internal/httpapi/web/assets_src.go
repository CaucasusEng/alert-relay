//go:build !minassets

package web

import (
	"embed"
	"io/fs"
)

// The default build embeds the readable sources, so `go build ./...`, `go test ./...`
// and `make dev` need no extra step and serve files you can read in the browser.
// Release builds use the minassets tag instead (assets_min.go).
//
//go:embed static templates
var embedded embed.FS

// assetFS returns the embedded files: static/ and templates/ at its root.
func assetFS() fs.FS { return embedded }
