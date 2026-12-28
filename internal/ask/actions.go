// The access actions of AskService: asking is ask.query, the starter questions are ontology.read and the tool list
// is workspace.read. CallTool also needs the right of the tool it runs, which it asks for by itself.

package ask

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/ask/v1/askv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		askv1connect.AskServiceAskProcedure:       access.AskQuery,
		askv1connect.AskServiceCallToolProcedure:  access.WorkspaceRead,
		askv1connect.AskServiceSuggestProcedure:   access.OntologyRead,
		askv1connect.AskServiceListToolsProcedure: access.WorkspaceRead,
	})
}
