// Package adaptertest helps adapter tests check the JSON bodies they send: Expect compares values at dotted paths
// ("output_config.effort", "tools.0.name") with what a test wants.
package adaptertest

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// Absent is wanted at a path that must not be in the body.
var Absent = absent{}

type absent struct{}

// dig returns the value at a dotted path of decoded JSON, and whether it is there.
func dig(v any, path string) (any, bool) {
	for key := range strings.SplitSeq(path, ".") {
		switch x := v.(type) {
		case map[string]any:
			next, ok := x[key]
			if !ok {
				return nil, false
			}
			v = next
		case []any:
			i, err := strconv.Atoi(key)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			v = x[i]
		default:
			return nil, false
		}
	}
	return v, true
}

// Expect fails the test for every path whose value is not the wanted one, numbers compare as float64.
func Expect(t *testing.T, body any, want map[string]any) {
	t.Helper()
	for path, w := range want {
		got, ok := dig(body, path)
		if w == Absent {
			if ok {
				t.Errorf("%s: want absent, got %v", path, got)
			}
			continue
		}
		if !ok || !reflect.DeepEqual(got, normal(w)) {
			t.Errorf("%s: got %v, want %v", path, got, w)
		}
	}
}

// normal turns Go numbers into the float64 that decoded JSON holds.
func normal(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int32:
		return float64(x)
	case float32:
		return float64(x)
	}
	return v
}
