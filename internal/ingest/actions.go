// The access actions of IngestService: reading documents and uploads is ontology.read, adding them sources.upload
// and deleting them sources.delete.

package ingest

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ingest/v1/ingestv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r, w := access.OntologyRead, access.SourcesUpload
	access.Register(map[string]string{
		ingestv1connect.IngestServiceGetDocumentProcedure:    r,
		ingestv1connect.IngestServiceListDocumentsProcedure:  r,
		ingestv1connect.IngestServiceListUploadsProcedure:    r,
		ingestv1connect.IngestServiceWatchProcedure:          r,
		ingestv1connect.IngestServiceSearchProcedure:         r,
		ingestv1connect.IngestServiceUploadProcedure:         w,
		ingestv1connect.IngestServiceParseProcedure:          w,
		ingestv1connect.IngestServicePutDocumentProcedure:    w,
		ingestv1connect.IngestServiceDeleteDocumentProcedure: access.SourcesDelete,
	})
}
