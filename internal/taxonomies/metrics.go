// What the domain reports about its work, besides the requests, jobs and model calls that are measured elsewhere.

package taxonomies

import (
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Who found the place of a document that is under no subject, as the metric says it.
const byNobody = "none"

// What became of an idea to change a tree, besides those that people accepted or rejected.
const (
	wasMade      = "made" // by argus itself
	wasSuggested = "suggested"
)

// countFiled reports the documents that were filed, each once, by the best that found a place for it: a person before
// a model, and a model before argus without one.
func countFiled(rows []store.Row) {
	rank := map[string]int{byNobody: 0, byArgus: 1, byModel: 2, byPerson: 3}
	best := map[string]string{}
	for _, r := range rows {
		by, doc := store.Str(r, "found_by"), store.Str(r, "doc_id")
		if store.Str(r, "subject_id") == "" {
			by = byNobody
		}
		if was, met := best[doc]; !met || rank[by] > rank[was] {
			best[doc] = by
		}
	}
	n := map[string]int{}
	for _, by := range best {
		n[by]++
	}
	for by, docs := range n {
		telemetry.Count("argus.taxonomies.documents", float64(docs), map[string]string{"found_by": by})
	}
}

// countIdea reports what became of an idea to change a tree.
func countIdea(outcome string) {
	telemetry.Count("argus.taxonomies.changes", 1, map[string]string{"outcome": outcome})
}
