// The access actions of AskService: asking and calling the read tools are ask.query; the starter questions and the
// tool list are workspace.read.

package ask

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/ask/v1/askv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		askv1connect.AskServiceAskProcedure:       access.AskQuery,
		askv1connect.AskServiceCallToolProcedure:  access.AskQuery,
		askv1connect.AskServiceSuggestProcedure:   access.WorkspaceRead,
		askv1connect.AskServiceListToolsProcedure: access.WorkspaceRead,
	})
}
