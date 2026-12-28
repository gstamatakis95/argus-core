// The access actions of ExtractionService: reading runs and previews is ontology.read, discovery changes the
// ontology (ontology.edit) and population reads the uploaded sources into facts (sources.upload).

package extraction

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/extraction/v1/extractionv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r := access.OntologyRead
	access.Register(map[string]string{
		extractionv1connect.ExtractionServiceGetRunProcedure:          r,
		extractionv1connect.ExtractionServiceListRunsProcedure:        r,
		extractionv1connect.ExtractionServiceWatchRunProcedure:        r,
		extractionv1connect.ExtractionServicePreviewProcedure:         r,
		extractionv1connect.ExtractionServiceStartDiscoveryProcedure:  access.OntologyEdit,
		extractionv1connect.ExtractionServiceStartPopulationProcedure: access.SourcesUpload,
		extractionv1connect.ExtractionServiceCancelRunProcedure:       access.SourcesUpload,
	})
}
