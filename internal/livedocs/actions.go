// The access actions of LiveDocsService. Whoever may ask reads documents and tries them out, because both answer from
// the sources. Changing and refreshing them is a reviewer's work.

package livedocs

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/livedocs/v1/livedocsv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	r, w := access.AskQuery, access.ReviewDecide
	access.Register(map[string]string{
		livedocsv1connect.LiveDocsServiceGetDocumentProcedure:     r,
		livedocsv1connect.LiveDocsServiceListDocumentsProcedure:   r,
		livedocsv1connect.LiveDocsServiceListVersionsProcedure:    r,
		livedocsv1connect.LiveDocsServicePreviewDocumentProcedure: r,
		livedocsv1connect.LiveDocsServiceListTemplatesProcedure:   r,
		livedocsv1connect.LiveDocsServicePutDocumentProcedure:     w,
		livedocsv1connect.LiveDocsServiceDeleteDocumentProcedure:  w,
		livedocsv1connect.LiveDocsServiceRefreshDocumentProcedure: w,
		livedocsv1connect.LiveDocsServiceEditSectionProcedure:     w,
	})
}
