// The access actions of KnowledgeService: reading is ontology.read, deciding what is one entity or what holds is
// review.decide and writing facts is sources.upload.

package knowledge

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/knowledge/v1/knowledgev1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r, d := access.OntologyRead, access.ReviewDecide
	access.Register(map[string]string{
		knowledgev1connect.KnowledgeServiceGetEntityProcedure:       r,
		knowledgev1connect.KnowledgeServiceListEntitiesProcedure:    r,
		knowledgev1connect.KnowledgeServiceListFactsProcedure:       r,
		knowledgev1connect.KnowledgeServiceFactHistoryProcedure:     r,
		knowledgev1connect.KnowledgeServiceNeighboursProcedure:      r,
		knowledgev1connect.KnowledgeServicePathsProcedure:           r,
		knowledgev1connect.KnowledgeServiceMergeCandidatesProcedure: r,
		knowledgev1connect.KnowledgeServiceContradictionsProcedure:  r,
		knowledgev1connect.KnowledgeServiceDuplicatesProcedure:      r,
		knowledgev1connect.KnowledgeServiceSummaryProcedure:         r,
		knowledgev1connect.KnowledgeServiceSnapshotProcedure:        r,
		knowledgev1connect.KnowledgeServiceDiffProcedure:            r,
		knowledgev1connect.KnowledgeServiceTimelineProcedure:        r,
		knowledgev1connect.KnowledgeServiceWatchProcedure:           r,
		knowledgev1connect.KnowledgeServiceEditFactProcedure:        d,
		knowledgev1connect.KnowledgeServiceSetValidityProcedure:     d,
		knowledgev1connect.KnowledgeServiceRetypeProcedure:          d,
		knowledgev1connect.KnowledgeServiceMergeProcedure:           d,
		knowledgev1connect.KnowledgeServiceUndoMergeProcedure:       d,
		knowledgev1connect.KnowledgeServiceWriteFactsProcedure:      access.SourcesUpload,
	})
}
