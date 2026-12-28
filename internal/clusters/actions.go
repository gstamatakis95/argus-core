// The access actions of ClustersService. Clusters show lines of the documents, so whoever may read the workspace reads
// them. Pinning adds a class and an entity, which is an edit of the ontology.

package clusters

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1/clustersv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		clustersv1connect.ClustersServiceGetClustersProcedure:  access.WorkspaceRead,
		clustersv1connect.ClustersServiceGetClusterProcedure:   access.WorkspaceRead,
		clustersv1connect.ClustersServicePinClusterProcedure:   access.OntologyEdit,
		clustersv1connect.ClustersServiceUnpinClusterProcedure: access.OntologyEdit,
	})
}
