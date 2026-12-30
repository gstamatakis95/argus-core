// The access actions of ClustersService. Clusters show lines of the documents, so they take the right that reading the
// documents takes. A call that has a language model answer needs the right to ask as well (ask.go). Pinning adds
// a class and an entity, which is an edit of the ontology.

package clusters

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/clusters/v1/clustersv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		clustersv1connect.ClustersServiceGetClustersProcedure:        access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterProcedure:         access.OntologyRead,
		clustersv1connect.ClustersServicePinClusterProcedure:         access.OntologyEdit,
		clustersv1connect.ClustersServiceUnpinClusterProcedure:       access.OntologyEdit,
		clustersv1connect.ClustersServiceChangePinProcedure:          access.OntologyEdit,
		clustersv1connect.ClustersServiceReadPatternProcedure:        access.OntologyEdit,
		clustersv1connect.ClustersServiceFindClustersProcedure:       access.OntologyRead,
		clustersv1connect.ClustersServiceExplainClusterProcedure:     access.OntologyRead,
		clustersv1connect.ClustersServiceCheckClustersProcedure:      access.OntologyRead,
		clustersv1connect.ClustersServiceRegroupClustersProcedure:    access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterNewsProcedure:     access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterMapProcedure:      access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterGrowthProcedure:   access.OntologyRead,
		clustersv1connect.ClustersServiceGetClusterLevelsProcedure:   access.OntologyRead,
		clustersv1connect.ClustersServiceListClusterSourcesProcedure: access.OntologyRead,
		clustersv1connect.ClustersServicePlanLabellingProcedure:      access.OntologyRead,
		clustersv1connect.ClustersServiceListLabellingsProcedure:     access.OntologyRead,
		clustersv1connect.ClustersServiceStartLabellingProcedure:     access.OntologyEdit,
		clustersv1connect.ClustersServiceChangeLabellingProcedure:    access.OntologyEdit,
		clustersv1connect.ClustersServiceDeleteLabellingProcedure:    access.OntologyEdit,
	})
}
