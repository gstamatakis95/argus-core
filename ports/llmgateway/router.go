// Routing: which providers serve a capability, for a step and a scope. A route is an ordered list of provider
// names. The first is used and the rest are fallbacks. The key is a capability, such as generate, embed or decide, or
// the name of a step, which overrides its capability. The platform installs a per-tenant RouteFunc.

package llmgateway

import (
	"strings"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// RouteFunc returns the providers for a capability and step in a scope, or nil to use the static routes.
type RouteFunc func(scope *commonv1.Scope, c gatewayv1.Capability, step string) []string

// Routes is the static routing table.
type Routes map[string][]string

// capabilityKey is the route key of a capability.
func capabilityKey(c gatewayv1.Capability) string {
	return strings.ToLower(strings.TrimPrefix(c.String(), "CAPABILITY_"))
}

// pick returns the providers for a call: the step's route, else the capability's.
func (r Routes) pick(c gatewayv1.Capability, step string) []string {
	if step != "" {
		if names, ok := r[step]; ok {
			return names
		}
	}
	return r[capabilityKey(c)]
}
