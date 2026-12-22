// The access actions of AlignService: reads are ontology.read. Refreshing, deciding and bulk accepting are
// schema-level decisions, ontology.edit (the steward role).

package align

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/align/v1/alignv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r, e := access.OntologyRead, access.OntologyEdit
	access.Register(map[string]string{
		alignv1connect.AlignServiceViewProcedure:             r,
		alignv1connect.AlignServiceSearchTermsProcedure:      r,
		alignv1connect.AlignServiceGetTermProcedure:          r,
		alignv1connect.AlignServiceListVocabulariesProcedure: r,
		alignv1connect.AlignServiceMappingsProcedure:         r,
		alignv1connect.AlignServiceRefreshProcedure:          e,
		alignv1connect.AlignServiceDecideProcedure:           e,
		alignv1connect.AlignServiceBulkAcceptProcedure:       e,
	})
}
