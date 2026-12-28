// The access actions of LLMGatewayService: a call names its own prompt, provider and budget, so it needs the right to
// manage settings. People who ask reach a model through the domains, which make their calls inside the process. What is
// configured and what was spent is workspace.read.

package llmgateway

import (
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
)

// init registers the actions of the service's procedures.
func init() {
	access.Register(map[string]string{
		llmgatewayv1connect.LLMGatewayServiceGenerateProcedure:  access.SettingsManage,
		llmgatewayv1connect.LLMGatewayServiceStreamProcedure:    access.SettingsManage,
		llmgatewayv1connect.LLMGatewayServiceEmbedProcedure:     access.SettingsManage,
		llmgatewayv1connect.LLMGatewayServiceDecideProcedure:    access.SettingsManage,
		llmgatewayv1connect.LLMGatewayServiceProvidersProcedure: access.WorkspaceRead,
		llmgatewayv1connect.LLMGatewayServiceSpendProcedure:     access.WorkspaceRead,
		llmgatewayv1connect.LLMGatewayServiceLimitsProcedure:    access.WorkspaceRead,
		llmgatewayv1connect.LLMGatewayServiceSetLimitsProcedure: access.SettingsManage,
	})
}
