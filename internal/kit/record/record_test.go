// Tests of the text of a record: it is written, read back and quoted, whatever the fields hold.

package record

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestRefused refuses what is no record that a person could use.
func TestRefused(t *testing.T) {
	deep := strings.Repeat(`{"a":`, 70) + "1" + strings.Repeat("}", 70)
	for _, raw := range []string{deep, `{"a": 1`, `{"a": }`} {
		if _, err := Flatten(json.RawMessage(raw)); err == nil {
			t.Errorf("%.20s is taken", raw)
		}
	}
	if _, ok := Of(map[string]any{}); ok {
		t.Error("a document without fields is a record")
	}
}
