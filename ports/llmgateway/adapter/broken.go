// The error of a stream that broke off, with what the provider had used by then.

package adapter

import (
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// BrokenStream puts the usage of a stream that broke off on its error, so that the gateway records what it cost. u is
// the usage the provider has reported, uncounted is generated text which that usage leaves out, and price fills in the
// cost. Tokens the provider has not reported are estimated. The error stays as it is when nothing had come yet.
func BrokenStream(req *gatewayv1.GenerateRequest, u *gatewayv1.Usage, uncounted string,
	price func(*gatewayv1.Usage), err error) error {
	in := u.GetInputTokens() + u.GetCacheReadTokens() + u.GetCacheWriteTokens()
	if in+u.GetOutputTokens() == 0 && uncounted == "" {
		return err
	}
	if u == nil {
		u = &gatewayv1.Usage{}
	}
	if in == 0 {
		u.InputTokens = llmgateway.EstimatePrompt(req)
	}
	u.OutputTokens = max(u.GetOutputTokens(), llmgateway.EstimateTokens(uncounted))
	price(u)
	return &llmgateway.BrokenStream{Err: err, Usage: u}
}
