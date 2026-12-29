// Tests of the counts behind the pictures: the periods, the shares and what subjects have in common.

package taxonomies

import (
	"slices"
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/taxonomies/shape"
)

// TestCalendar takes periods that are few enough, and counts documents in them.
func TestCalendar(t *testing.T) {
	for _, c := range []struct {
		first, last, every, from string
		n                        int
	}{
		{"2026-03-04", "2026-03-04", "day", "2026-03-04", 1},
		{"2026-03-01", "2026-03-24", "day", "2026-03-01", 24},
		{"2026-03-04", "2026-05-04", "week", "2026-03-02", 10},
		{"2025-03-04", "2026-05-04", "month", "2025-03-01", 15},
		{"2022-02-04", "2026-05-04", "quarter", "2022-01-01", 18},
		{"2010-02-04", "2026-05-04", "year", "2010-01-01", 17},
		{"1800-02-04", "2026-05-04", "year", "2003-01-01", 24},
	} {
		days := map[string]string{"a": c.first, "b": c.last, "c": ""}
		got := calendarOf(days)
		if got.every != c.every || len(got.days) != c.n || got.days[0] != c.from {
			t.Errorf("%s to %s: %v", c.first, c.last, got)
		}
		n := got.count(map[string]bool{"a": true, "b": true, "c": true}, days)
		if sum := n[0] + n[len(n)-1]; sum != 2 && len(n) > 1 || n[len(n)-1] == 0 {
			t.Errorf("%s to %s: counted %v", c.first, c.last, n)
		}
	}
	if got := calendarOf(map[string]string{"a": ""}); len(got.count(map[string]bool{"a": true}, nil)) != 0 {
		t.Error("periods without a day")
	}
}

// TestShared counts a document where its ways through the tree part, once.
func TestShared(t *testing.T) {
	tree := shape.NewTree(shape.Plan{}, []shape.Subject{{ID: "a"}, {ID: "b"}, {ID: "a1", Parent: "a"},
		{ID: "a2", Parent: "a"}}, nil, 0)
	got := sharedIn(tree, map[string][]string{"a1": {"x", "y"}, "a2": {"x", "y"}, "b": {"x"}, "a": {"z"}, "": {"w"}})
	if want := []shared{{"a1", "a2", 2}, {"a", "b", 1}}; !slices.Equal(got, want) {
		t.Errorf("shared %v, not %v", got, want)
	}
}
