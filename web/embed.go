// Package web holds the web app of the daemon. Run "npm ci && npm run build" in web/ before "go build".
package web

import (
	"embed"
	"io/fs"
)

// Only dist/.gitkeep is in git, so a build with no Node passes.
//
//go:embed all:dist
var dist embed.FS

// Dist gives the files of the Vite build.
func Dist() fs.FS {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return files
}
