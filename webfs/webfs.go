// Package webfs holds the embedded SvelteKit build output.
//
// The Makefile target `make web` populates webfs/dist with the contents of
// web/build before `go build`. Until then, dist/ contains a placeholder
// index.html that explains the situation.
package webfs

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var rawFS embed.FS

// BuildID is stamped at build time via -ldflags
// (-X .../webfs.BuildID=<git short hash>) and exposed as the X-Build-Id
// response header so clients (and humans with curl) can tell which build is
// actually deployed. Empty when the binary was built without the flag.
var BuildID string

// FS returns a sub-filesystem rooted at the build output (no "dist/" prefix).
func FS() fs.FS {
	sub, err := fs.Sub(rawFS, "dist")
	if err != nil {
		// Fail closed — return an empty FS so the SPA handler shows its fallback.
		return embed.FS{}
	}
	return sub
}
