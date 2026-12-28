// Command llmstxt writes the guides for agents into the public site: llms.txt, llms-full.txt and each guide as
// Markdown. The running program makes the same texts itself, see internal/guides.
package main

import (
	"flag"
	"log"
	"os"
	"path/filepath"

	"github.com/gstamatakis95/argus-knowledge-base/docs"
	"github.com/gstamatakis95/argus-knowledge-base/internal/guides"
)

// main writes the files.
func main() {
	out := flag.String("out", "site/public", "folder to write to")
	origin := flag.String("origin", "http://localhost:4321/", "public address of the site, with a slash at the end")
	platform := flag.String("platform", "", "a checkout of argus-platform, for its guides")
	flag.Parse()
	sets := []guides.Set{{Repository: "argus-knowledge-base", Files: docs.Files}}
	if *platform != "" {
		sets = append(sets, guides.Set{Folder: "platform", Repository: "argus-platform",
			Files: os.DirFS(filepath.Join(*platform, "docs"))})
	}
	if err := guides.Write(*out, *origin, sets); err != nil {
		log.Fatal(err)
	}
}
