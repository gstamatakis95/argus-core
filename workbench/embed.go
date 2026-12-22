// Package workbench embeds the workbench UI (app/: plain ES modules, no build step), so a binary serves it as it is.
package workbench

import (
	"embed"
	"io/fs"
)

//go:embed app
var files embed.FS

// App returns the UI files rooted at app/ (index.html, js/, vendor/, ...).
func App() fs.FS {
	sub, err := fs.Sub(files, "app")
	if err != nil {
		panic(err)
	}
	return sub
}
