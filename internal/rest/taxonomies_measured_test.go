// What taxonomies report about their work.

package rest

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// TestTaxonomiesAreMeasured drafts a tree, has argus add a subject to it, and reads what was reported.
func TestTaxonomiesAreMeasured(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	tax := l.drafted()
	filed := mem.Total("argus.taxonomies.documents", map[string]string{"found_by": "words"})
	l.want(filed >= 45, "%v documents were filed", filed)
	l.letters("garden", 0, 25)
	l.taxonomy(tax.Id)
	made := mem.Total("argus.taxonomies.changes", nil)
	l.want(made > 0, "no change of the tree was reported")
	none := mem.Total("argus.taxonomies.documents", map[string]string{"found_by": "none"})
	l.want(none > 0, "no document was without a subject")
}
