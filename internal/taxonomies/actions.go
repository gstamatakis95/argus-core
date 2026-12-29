// The access actions of TaxonomiesService. A taxonomy shows lines of the documents, so whoever may read the workspace
// reads it. Changing one is an edit of the ontology's kind: it decides how everybody finds things.

package taxonomies

import (
	c "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1/taxonomiesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		c.TaxonomiesServiceListTaxonomiesProcedure:      access.WorkspaceRead,
		c.TaxonomiesServiceGetTaxonomyProcedure:         access.WorkspaceRead,
		c.TaxonomiesServiceGetSubjectProcedure:          access.WorkspaceRead,
		c.TaxonomiesServiceGetDocumentSubjectsProcedure: access.WorkspaceRead,
		c.TaxonomiesServiceListSuggestionsProcedure:     access.WorkspaceRead,
		c.TaxonomiesServiceListChangesProcedure:         access.WorkspaceRead,
		c.TaxonomiesServiceExportTaxonomyProcedure:      access.WorkspaceRead,
		c.TaxonomiesServiceCreateTaxonomyProcedure:      access.OntologyEdit,
		c.TaxonomiesServiceUpdateTaxonomyProcedure:      access.OntologyEdit,
		c.TaxonomiesServiceDeleteTaxonomyProcedure:      access.OntologyEdit,
		c.TaxonomiesServiceChangeTaxonomyProcedure:      access.OntologyEdit,
		c.TaxonomiesServicePlaceDocumentProcedure:       access.OntologyEdit,
		c.TaxonomiesServiceDecideSuggestionProcedure:    access.OntologyEdit,
		c.TaxonomiesServiceAskForChangesProcedure:       access.OntologyEdit,
		c.TaxonomiesServiceUndoChangeProcedure:          access.OntologyEdit,
	})
}
