// Package studio embeds the full Studio SPA: buildytech/studio build:desktop (apps/studio/dist), copied into dist by
// scripts/build-shell.sh from the pinned studio submodule. The app serves it on the connected window's origin, since
// factory-server answers only the /v1 API.
package studio

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Frontend is the built Studio (empty until scripts/build-shell.sh ran).
func Frontend() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
