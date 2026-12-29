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
		clustersv1connect.ClustersServiceGetClustersProcedure:        access.WorkspaceRead,
		clustersv1connect.ClustersServiceGetClusterProcedure:         access.WorkspaceRead,
		clustersv1connect.ClustersServicePinClusterProcedure:         access.OntologyEdit,
		clustersv1connect.ClustersServiceUnpinClusterProcedure:       access.OntologyEdit,
		clustersv1connect.ClustersServiceChangePinProcedure:          access.OntologyEdit,
		clustersv1connect.ClustersServiceReadPatternProcedure:        access.OntologyEdit,
		clustersv1connect.ClustersServiceFindClustersProcedure:       access.WorkspaceRead,
		clustersv1connect.ClustersServiceExplainClusterProcedure:     access.WorkspaceRead,
		clustersv1connect.ClustersServiceCheckClustersProcedure:      access.WorkspaceRead,
		clustersv1connect.ClustersServiceRegroupClustersProcedure:    access.WorkspaceRead,
		clustersv1connect.ClustersServiceGetClusterNewsProcedure:     access.WorkspaceRead,
		clustersv1connect.ClustersServiceGetClusterMapProcedure:      access.WorkspaceRead,
		clustersv1connect.ClustersServiceGetClusterGrowthProcedure:   access.WorkspaceRead,
		clustersv1connect.ClustersServiceGetClusterLevelsProcedure:   access.WorkspaceRead,
		clustersv1connect.ClustersServiceListClusterSourcesProcedure: access.WorkspaceRead,
		clustersv1connect.ClustersServicePlanLabellingProcedure:      access.WorkspaceRead,
		clustersv1connect.ClustersServiceListLabellingsProcedure:     access.WorkspaceRead,
		clustersv1connect.ClustersServiceStartLabellingProcedure:     access.OntologyEdit,
		clustersv1connect.ClustersServiceChangeLabellingProcedure:    access.OntologyEdit,
		clustersv1connect.ClustersServiceDeleteLabellingProcedure:    access.OntologyEdit,
	})
}
