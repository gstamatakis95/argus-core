// The prompts of this package. Each is a file in prompts/, so that it can be read and changed without looking at code.

package ask

import (
	"embed"
	"strings"
)

//go:embed prompts/*.txt
var prompts embed.FS

// prompt is a prompt by the name of its file.
func prompt(name string) string {
	b, err := prompts.ReadFile("prompts/" + name + ".txt")
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(b))
}
