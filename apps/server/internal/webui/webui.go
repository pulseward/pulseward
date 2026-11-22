// Package webui embeds the built dashboard (apps/web builds into ./dist).
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// FS is the dashboard build. Holds only .gitkeep until `pnpm run build` has run.
var FS, _ = fs.Sub(dist, "dist")
