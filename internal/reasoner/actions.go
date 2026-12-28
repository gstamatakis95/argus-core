// The access actions of ReasonerService: questions read the ontology, statements edit it.

package reasoner

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/reasoner/v1/reasonerv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r := access.OntologyRead
	access.Register(map[string]string{
		reasonerv1connect.ReasonerServiceAskProcedure:            r,
		reasonerv1connect.ReasonerServiceIsAProcedure:            r,
		reasonerv1connect.ReasonerServiceIsPartOfProcedure:       r,
		reasonerv1connect.ReasonerServiceExplainProcedure:        r,
		reasonerv1connect.ReasonerServiceWhyNotProcedure:         r,
		reasonerv1connect.ReasonerServiceDescribeProcedure:       r,
		reasonerv1connect.ReasonerServiceConsistencyProcedure:    r,
		reasonerv1connect.ReasonerServiceValidateProcedure:       r,
		reasonerv1connect.ReasonerServiceListStatementsProcedure: r,
		reasonerv1connect.ReasonerServiceAssertProcedure:         access.OntologyEdit,
		reasonerv1connect.ReasonerServiceImportProcedure:         access.OntologyEdit,
		reasonerv1connect.ReasonerServiceRetractProcedure:        access.OntologyEdit,
	})
}
