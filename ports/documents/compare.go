// Following a store that keeps no feed: its documents are compared with what was read from it last. The comparison
// runs when somebody asks for it and reads ids and stamps only.

package documents

import (
	"context"
	"sort"
)

// Seen is what is remembered of a document between two comparisons.
type Seen struct {
	SourceRef string
	Stamp     string
}

// Compare lists the changes that lead from what was seen to what the store holds now, deletions first. The changes
// carry no cursor.
func Compare(ctx context.Context, st Store, s Scope, seen map[string]Seen) ([]Change, error) {
	docs, err := st.List(ctx, s, Query{Order: Oldest})
	if err != nil {
		return nil, err
	}
	here, newest := map[string]bool{}, map[string]string{}
	var puts []Change
	for _, d := range docs {
		here[d.ID] = true
		if old, ok := seen[d.ID]; !ok || old.Stamp != d.Stamp {
			c := Change{Kind: Put, DocID: d.ID, SourceRef: d.SourceRef, ByKind: "agent", By: st.Name()}
			if ok {
				c.Previous = d.ID
			} else {
				c.Previous = newest[d.SourceRef]
			}
			puts = append(puts, c)
		}
		newest[d.SourceRef] = d.ID
	}
	var out []Change
	for id, old := range seen {
		if !here[id] {
			out = append(out, Change{Kind: Deleted, DocID: id, SourceRef: old.SourceRef, ByKind: "agent",
				By: st.Name()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.SourceRef < b.SourceRef || (a.SourceRef == b.SourceRef && a.DocID < b.DocID)
	})
	return append(out, puts...), nil
}
