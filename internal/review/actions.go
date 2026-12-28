// The access actions of ReviewService: reads, comments and proposals are ontology.read (whoever reads may do them),
// decisions and tags are review.decide, applying a proposal is ontology.edit.

package review

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/review/v1/reviewv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r, d := access.OntologyRead, access.ReviewDecide
	access.Register(map[string]string{
		reviewv1connect.ReviewServiceQueueProcedure:            r,
		reviewv1connect.ReviewServiceLearningProcedure:         r,
		reviewv1connect.ReviewServiceListCommentsProcedure:     r,
		reviewv1connect.ReviewServiceListProposalsProcedure:    r,
		reviewv1connect.ReviewServiceQualityProcedure:          r,
		reviewv1connect.ReviewServiceAddCommentProcedure:       r,
		reviewv1connect.ReviewServiceResolveThreadProcedure:    r,
		reviewv1connect.ReviewServiceProposeProcedure:          r,
		reviewv1connect.ReviewServiceVoteProcedure:             r,
		reviewv1connect.ReviewServiceListSuggestionsProcedure:  r,
		reviewv1connect.ReviewServiceDecideSuggestionProcedure: d,
		reviewv1connect.ReviewServiceDecideProcedure:           d,
		reviewv1connect.ReviewServiceTagProcedure:              d,
		reviewv1connect.ReviewServiceCalibrateProcedure:        d,
		reviewv1connect.ReviewServiceAssignProcedure:           d,
		reviewv1connect.ReviewServiceDecideProposalProcedure:   access.OntologyEdit,
	})
}
