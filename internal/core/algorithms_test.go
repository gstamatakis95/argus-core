// A test that the guide on algorithms names every stage, algorithm and parameter with its default. All the domains
// are linked into this package, so the registry is complete here.

package core

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/algo"
)

// TestAlgorithmsAreDocumented compares docs/pages/algorithms.html with the registry.
func TestAlgorithmsAreDocumented(t *testing.T) {
	b, err := os.ReadFile("../../docs/pages/algorithms.html")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	for _, a := range algo.List() {
		row := fmt.Sprintf("<tr><td><code>%s</code></td><td><code>%s</code></td>", a.Stage, a.Name)
		i := strings.Index(doc, row)
		if i < 0 {
			t.Errorf("docs/pages/algorithms.html has no row %s", row)
			continue
		}
		line, _, _ := strings.Cut(doc[i:], "\n")
		for name, v := range a.Params {
			val, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("<code>%s=%s</code>", name, strings.Trim(string(val), `"`))
			if !strings.Contains(line, want) {
				t.Errorf("the row of %s=%s lacks %s", a.Stage, a.Name, want)
			}
		}
	}
}
