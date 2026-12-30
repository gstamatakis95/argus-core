// Package workbench embeds the workbench UI (app/: plain ES modules, no build step), so a binary serves it as it is.
package workbench

import (
	"bytes"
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

// What a host adds to the workbench page, such as the script of its own monitoring. Core adds nothing.

// WithHead puts HTML at the end of the head of the workbench page, for whoever serves the page: core itself
// (server.Options.Head), or a host that serves the files from elsewhere. The HTML is trusted and goes in as it is.
func WithHead(page []byte, html string) []byte {
	return bytes.Replace(page, []byte("</head>"), []byte(html+"</head>"), 1)
}
