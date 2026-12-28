// Small helpers over sets and strings.

package pipeline

import (
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
)

// edgeLists writes edge keys as lists, in order.
func edgeLists(m map[string]bool) []any {
	out := []any{}
	for _, k := range basic.SortedKeys(m) {
		parts := strings.Split(k, "|")
		l := make([]any, len(parts))
		for i, p := range parts {
			l[i] = p
		}
		out = append(out, l)
	}
	return out
}

// containsStr tells whether s contains sub.
func containsStr(s, sub string) bool {
	return strings.Contains(s, sub)
}
