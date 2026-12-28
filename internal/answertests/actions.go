// The access actions of AnswerTestsService. Whoever reads the graph reads the tests, and changing or running them
// is a reviewer's work. Which namespaces a caller may test and see results of is asked in the service (sight).

package answertests

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/answertests/v1/answertestsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r, w := access.OntologyRead, access.ReviewDecide
	access.Register(map[string]string{
		answertestsv1connect.AnswerTestsServiceListDatasetsProcedure:    r,
		answertestsv1connect.AnswerTestsServiceListQuestionsProcedure:   r,
		answertestsv1connect.AnswerTestsServiceGetRunProcedure:          r,
		answertestsv1connect.AnswerTestsServiceListRunsProcedure:        r,
		answertestsv1connect.AnswerTestsServiceListResultsProcedure:     r,
		answertestsv1connect.AnswerTestsServiceCompareRunsProcedure:     r,
		answertestsv1connect.AnswerTestsServicePutDatasetProcedure:      w,
		answertestsv1connect.AnswerTestsServiceDeleteDatasetProcedure:   w,
		answertestsv1connect.AnswerTestsServicePutQuestionsProcedure:    w,
		answertestsv1connect.AnswerTestsServiceDeleteQuestionsProcedure: w,
		answertestsv1connect.AnswerTestsServiceImportProcedure:          w,
		answertestsv1connect.AnswerTestsServiceStartRunProcedure:        w,
		answertestsv1connect.AnswerTestsServiceCancelRunProcedure:       w,
		answertestsv1connect.AnswerTestsServiceCorrectVerdictProcedure:  w,
	})
}
