// The generated sets against the committed benchmarks/gold files that the first version's generator wrote.

package gold

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// TestGenerateMatchesTheRecording decodes both and compares them value for value.
func TestGenerateMatchesTheRecording(t *testing.T) {
	for _, name := range []string{"saas_support", "insurance_claims"} {
		s, err := Generate(name, Seed)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(s)
		var got, want any
		_ = json.Unmarshal(b, &got)
		raw, err := os.ReadFile("../../gold/" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(raw, &want)
		g, w := got.(map[string]any), want.(map[string]any)
		for k := range w {
			if !reflect.DeepEqual(g[k], w[k]) {
				t.Errorf("%s: %s differs", name, k)
				diffDocs(t, g[k], w[k])
			}
		}
	}
}

// diffDocs reports the first differing element of two lists.
func diffDocs(t *testing.T, g, w any) {
	gl, ok1 := g.([]any)
	wl, ok2 := w.([]any)
	if !ok1 || !ok2 {
		return
	}
	for i := range min(len(gl), len(wl)) {
		if !reflect.DeepEqual(gl[i], wl[i]) {
			gb, _ := json.Marshal(gl[i])
			wb, _ := json.Marshal(wl[i])
			t.Errorf("first difference at %d:\n got %.1500s\nwant %.1500s", i, gb, wb)
			return
		}
	}
	t.Errorf("lengths %d vs %d", len(gl), len(wl))
}
