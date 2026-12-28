// Example rules, to start a new rule from.

package rules

import (
	"embed"
	"io/fs"
	"path"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/flow"
)

//go:embed examples/*.yaml
var exampleFiles embed.FS

// Example is a rule to start from.
type Example struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Source  string `json:"source"`
}

// examples lists the examples in the order of their files.
func examples() []Example {
	names, err := fs.Glob(exampleFiles, "examples/*.yaml")
	if err != nil {
		panic(err)
	}
	out := make([]Example, len(names))
	for i, n := range names {
		b, err := exampleFiles.ReadFile(path.Clean(n))
		if err != nil {
			panic(err)
		}
		head, err := flow.Head(string(b))
		if err != nil {
			panic(err)
		}
		out[i] = Example{Title: head.Title, Summary: head.Summary, Source: string(b)}
	}
	return out
}
