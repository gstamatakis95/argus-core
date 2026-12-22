// The access actions of SearchService: searching and reading the index are workspace.read. A rebuild of the index
// changes nothing anyone can see but costs a scan, so it asks for ontology.edit.

package search

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/search/v1/searchv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r := access.WorkspaceRead
	access.Register(map[string]string{
		searchv1connect.SearchServiceSearchProcedure:  r,
		searchv1connect.SearchServiceSimilarProcedure: r,
		searchv1connect.SearchServiceStatusProcedure:  r,
		searchv1connect.SearchServiceEmbedProcedure:   r,
		searchv1connect.SearchServiceReindexProcedure: access.OntologyEdit,
	})
}
