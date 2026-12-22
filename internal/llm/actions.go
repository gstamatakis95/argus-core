// The access actions of LLMService: a call spends the workspace's budget and is ask.query; what is configured and
// what was spent is workspace.read.

package llm

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1/llmv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		llmv1connect.LLMServiceGenerateProcedure:  access.AskQuery,
		llmv1connect.LLMServiceStreamProcedure:    access.AskQuery,
		llmv1connect.LLMServiceEmbedProcedure:     access.AskQuery,
		llmv1connect.LLMServiceDecideProcedure:    access.AskQuery,
		llmv1connect.LLMServiceProvidersProcedure: access.WorkspaceRead,
		llmv1connect.LLMServiceSpendProcedure:     access.WorkspaceRead,
	})
}
