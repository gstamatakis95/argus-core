// Small helpers over sets and strings.

package pipeline

import (
	"sort"
	"strings"
)

// sortedKeys lists a set in order.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// edgeLists writes edge keys as lists, in order.
func edgeLists(m map[string]bool) []any {
	out := []any{}
	for _, k := range sortedKeys(m) {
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
