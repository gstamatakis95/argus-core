// The access actions of TaxonomiesService. A taxonomy shows lines of the documents, so it takes the right that
// reading the documents takes, and its files take the right to export. Changing one is an edit of the
// ontology's kind: it decides how everybody finds things.

package taxonomies

import (
	c "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/taxonomies/v1/taxonomiesv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		c.TaxonomiesServiceListTaxonomiesProcedure:      access.OntologyRead,
		c.TaxonomiesServiceGetTaxonomyProcedure:         access.OntologyRead,
		c.TaxonomiesServiceGetSubjectProcedure:          access.OntologyRead,
		c.TaxonomiesServiceGetDocumentSubjectsProcedure: access.OntologyRead,
		c.TaxonomiesServiceListSuggestionsProcedure:     access.OntologyRead,
		c.TaxonomiesServiceListChangesProcedure:         access.OntologyRead,
		c.TaxonomiesServiceExportTaxonomyProcedure:      access.ExportRun,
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
