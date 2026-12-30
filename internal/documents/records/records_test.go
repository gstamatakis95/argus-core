// Tests of how records are sorted into kinds when there are many of them, many kinds or many fields.

package records

import (
	"fmt"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
)

// shaped are n records with fields of their own, which the number tells from other shapes.
func shaped(shape, n, fields int) []store.Row {
	out := make([]store.Row, n)
	for i := range out {
		all := map[string]any{}
		for f := range fields {
			all[fmt.Sprintf("f%d_%d", shape, f)] = []any{"x"}
		}
		out[i] = store.Row{"id": fmt.Sprintf("d%d-%d", shape, i), "fields": all}
	}
	return out
}

// TestTheLimitOfKindsHolds has one kind more than argus makes on its own, as after a person made one, and three new
// records that are alike. No new kind may come of them.
func TestTheLimitOfKindsHolds(t *testing.T) {
	var ks []*kind
	for i := range mostKinds + 1 {
		k := &kind{id: fmt.Sprintf("knd_%d", i), author: argus}
		k.profile.add(store.Map(shaped(i, 1, 2)[0], "fields"))
		ks = append(ks, k)
	}
	if got, _ := group(ks, shaped(1000, 3, 2), true); len(got) != 0 {
		t.Errorf("%d kinds are there and argus made %d more", len(ks), len(got))
	}
}
