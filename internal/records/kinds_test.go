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

// TestOddRecordsDoNotStarveAKind has three records that are alike behind two hundred that are like nothing.
func TestOddRecordsDoNotStarveAKind(t *testing.T) {
	var loose []store.Row
	for i := range mostKinds {
		loose = append(loose, shaped(i, 1, 2)...)
	}
	loose = append(loose, shaped(1000, 3, 2)...)
	if got, _ := group(nil, loose, true); len(got) != 1 {
		t.Errorf("the three records that are alike became %d kinds, want 1", len(got))
	}
}

// TestWideRecordsAreOfAKind has three records with the same 10,001 fields.
func TestWideRecordsAreOfAKind(t *testing.T) {
	if got, _ := group(nil, shaped(1, 3, 2*mostPaths+1), true); len(got) != 1 {
		t.Errorf("three records with the same fields became %d kinds, want 1", len(got))
	}
}

// TestRecordsWithManyFieldsAreReadApart cuts a page where its records have too many fields together, and always takes
// at least one record.
func TestRecordsWithManyFieldsAreReadApart(t *testing.T) {
	some := []store.Row{{"size": int64(50)}, {"size": int64(5)}, {"size": int64(5)}, {"size": int64(5)}}
	for most, want := range map[int]int{10: 1, 55: 2, 60: 3, 100: 4} {
		if got := within(some, most); got != want {
			t.Errorf("%d records have %d fields, want %d", got, most, want)
		}
	}
}
