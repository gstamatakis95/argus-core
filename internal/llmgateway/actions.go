// The access actions of LLMGatewayService: a call spends the workspace's budget and is ask.query, what is configured
// and what was spent is workspace.read.

package llmgateway

import (
	"github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-core/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		llmgatewayv1connect.LLMGatewayServiceGenerateProcedure:  access.AskQuery,
		llmgatewayv1connect.LLMGatewayServiceStreamProcedure:    access.AskQuery,
		llmgatewayv1connect.LLMGatewayServiceEmbedProcedure:     access.AskQuery,
		llmgatewayv1connect.LLMGatewayServiceDecideProcedure:    access.AskQuery,
		llmgatewayv1connect.LLMGatewayServiceProvidersProcedure: access.WorkspaceRead,
		llmgatewayv1connect.LLMGatewayServiceSpendProcedure:     access.WorkspaceRead,
	})
}
