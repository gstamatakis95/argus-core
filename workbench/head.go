// What a host adds to the workbench page, such as the script of its own monitoring. Core adds nothing.

package workbench

import "bytes"

// WithHead puts HTML at the end of the head of the workbench page, for whoever serves the page: core itself
// (server.Options.Head), or a host that serves the files from elsewhere. The HTML is trusted and goes in as it is.
func WithHead(page []byte, html string) []byte {
	return bytes.Replace(page, []byte("</head>"), []byte(html+"</head>"), 1)
}
