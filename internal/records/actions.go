// The access actions of RecordsService. Records are documents, so whoever may read the workspace reads them. Changing a
// kind adds classes and properties, which is an edit of the ontology.

package records

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/records/v1/recordsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		recordsv1connect.RecordsServiceFindRecordsProcedure: access.WorkspaceRead,
		recordsv1connect.RecordsServiceGetFieldsProcedure:   access.WorkspaceRead,
		recordsv1connect.RecordsServiceGetRecordProcedure:   access.WorkspaceRead,
		recordsv1connect.RecordsServiceListKindsProcedure:   access.WorkspaceRead,
		recordsv1connect.RecordsServiceSetKindProcedure:     access.OntologyEdit,
	})
}
