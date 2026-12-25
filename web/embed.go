// Package web holds vx-console's page, as built by build.mjs from src/.
package web

import (
	"embed"
	"io/fs"
)

//go:embed dist/index.html dist/app.js dist/app.css dist/replay.jsonl
var dist embed.FS

// Files gives the page's files.
func Files() fs.FS {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return files
}
