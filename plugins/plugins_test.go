// Tests of the plugin: what the skill names exists.

package plugins

import (
	"context"
	"io/fs"
	"regexp"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	_ "github.com/gstamatakis95/argus-knowledge-base/ports/jobs"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// TestTheSkillNamesRealTools compares every name in the skills with the tools, their parameters and the statuses.
func TestTheSkillNamesRealTools(t *testing.T) {
	d, err := core.Open(context.Background(), core.Options{URL: "memory://"})
	if err != nil {
		t.Fatal(err)
	}
	s := server.Of(d, server.Options{})
	defer s.Close()
	known, tools := map[string]bool{}, 0
	for _, x := range append(operations.New(operations.Core()).Tools(), d.Tools()...) {
		known[x.Name] = true
		props, _ := x.InputSchema["properties"].(map[string]any)
		for p := range props {
			known[p] = true
		}
	}
	for _, a := range operations.Core().Areas {
		for _, o := range a.Operations {
			known[o.Name] = true
			takes, _ := o.Input["properties"].(map[string]any)
			for p := range takes {
				known[p] = true
			}
		}
	}
	known["transcript_text"] = true
	files, err := fs.Glob(Skills, "argus-knowledge-base/skills/*/SKILL.md")
	if err != nil || len(files) < 4 {
		t.Fatalf("the skills are %v, %v", files, err)
	}
	for _, file := range files {
		b, err := fs.ReadFile(Skills, file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile("`([a-z]+_[a-z_]+)`").FindAllStringSubmatch(string(b), -1) {
			tools++
			if !known[m[1]] {
				t.Errorf("%s names %s, which no tool is or takes", file, m[1])
			}
		}
	}
	if tools < 15 {
		t.Errorf("only %d names were found", tools)
	}
}
