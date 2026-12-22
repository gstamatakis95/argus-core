// The access actions of AskService: asking and calling tools are ask.query, and the starter questions and the tool list
// are workspace.read. A tool that suggests something also needs facts.suggest, which CallTool asks for by itself.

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
