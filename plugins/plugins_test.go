// Tests of the plugin: what the skill names exists.

package plugins

import (
	"context"
	"regexp"
	"testing"

	_ "github.com/gstamatakis95/argus-knowledge-base/internal/adapters"
	"github.com/gstamatakis95/argus-knowledge-base/internal/core"
	"github.com/gstamatakis95/argus-knowledge-base/internal/operations"
	"github.com/gstamatakis95/argus-knowledge-base/server"
)

// TestTheSkillNamesRealTools compares every name in the skill with the tools, their parameters and the statuses.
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
		}
	}
	for _, m := range regexp.MustCompile("`([a-z]+_[a-z_]+)`").FindAllStringSubmatch(Skill, -1) {
		tools++
		if !known[m[1]] {
			t.Errorf("the skill names %s, which no tool is or takes", m[1])
		}
	}
	if tools < 15 {
		t.Errorf("only %d names were found", tools)
	}
}
