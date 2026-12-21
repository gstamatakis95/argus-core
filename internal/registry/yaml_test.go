// The YAML writer against PyYAML's safe_dump on strings that exercise every scalar style and the folding.

package registry

import (
	"strings"
	"testing"
)

// TestYAMLMatchesPyYAML writes each recorded value as a value, a list item and a key (simple keys only: the
// LinkML export's keys are slugs, so the complex \"? key\" form is not written).
func TestYAMLMatchesPyYAML(t *testing.T) {
	var cases []struct {
		Value string `json:"value"`
		YAML  string `json:"yaml"`
	}
	golden(t, "yaml_cases.json", &cases)
	for _, c := range cases {
		got := toYAML(yamlMap{{"k", yamlMap{{"description", c.Value}, {"list", []string{c.Value}}}}, {c.Value, true}})
		if a := analyze(c.Value); a.empty || a.multiline || len([]rune(c.Value)) >= 100 {
			got = toYAML(yamlMap{{"k", yamlMap{{"description", c.Value}, {"list", []string{c.Value}}}}})
			c.YAML = c.YAML[:strings.LastIndex(c.YAML, "\n? ")+1]
		}
		if got != c.YAML {
			t.Errorf("%q\n got:\n%s\nwant:\n%s", c.Value, got, c.YAML)
		}
	}
}
