// What the domain reports about its work, besides the requests, jobs and model calls that are measured elsewhere.

package clusters

import (
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// The steps of the work, as the metrics name them.
const (
	stepTake   = "take"   // the wordings of documents are kept
	stepRead   = "read"   // an embedding model read documents
	stepLabel  = "label"  // a language model labelled texts
	stepFollow = "follow" // documents joined a pinned cluster
)

// counted reports how many documents a step was done for.
func counted(step string, n int) {
	if n > 0 {
		telemetry.Count("argus.clusters.documents", float64(n), map[string]string{"step": step})
	}
}

// unusable reports an answer of a language model that cannot be used.
func unusable(step string) {
	telemetry.Count("argus.llm.unusable", 1, map[string]string{"step": step})
}
