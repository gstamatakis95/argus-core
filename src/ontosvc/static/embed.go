// Package static embeds the workbench UI (app/: plain ES modules, no build step) so the argus binary serves it
// unchanged. The files stay where the Python lab serves them from.
package static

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
