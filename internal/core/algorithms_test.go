// A test that the guide on algorithms names every stage, algorithm and parameter with its default. All the domains
// are linked into this package, so the registry is complete here.

package core

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-core/internal/algo"
)

// TestAlgorithmsAreDocumented compares docs/algorithms.md with the registry.
func TestAlgorithmsAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/algorithms.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, a := range algo.List() {
		row := fmt.Sprintf("| `%s` | `%s` |", a.Stage, a.Name)
		i := strings.Index(doc, row)
		if i < 0 {
			t.Errorf("docs/algorithms.md has no row %s", row)
			continue
		}
		line, _, _ := strings.Cut(doc[i:], "\n")
		for name, v := range a.Params {
			val, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("`%s=%s`", name, strings.Trim(string(val), `"`))
			if !strings.Contains(line, want) {
				t.Errorf("the row of %s=%s lacks %s", a.Stage, a.Name, want)
			}
		}
	}
}
