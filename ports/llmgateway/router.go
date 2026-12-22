// Routing: which providers serve a capability, for a step and a scope. A route is an ordered list of provider
// names; the first is used and the rest are fallbacks. Routes are plain settings: ARGUS_LLM_ROUTES holds entries
// such as "generate=anthropic,bedrock;embed=bedrock;decide=internal;judge=anthropic", where a step name overrides
// its capability. The platform installs a per-tenant RouteFunc.

package llmgateway

import (
	"strings"

	commonv1 "github.com/gstamatakis95/argus-core/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
)

// RouteFunc returns the providers for a capability and step in a scope, or nil to use the static routes.
type RouteFunc func(scope *commonv1.Scope, c gatewayv1.Capability, step string) []string

// Routes is the static routing table.
type Routes map[string][]string

// RoutesFromEnv reads ARGUS_LLM_ROUTES.
func RoutesFromEnv() Routes {
	return ParseRoutes(config.Get("LLM_ROUTES", ""))
}

// ParseRoutes reads routes from their setting form.
func ParseRoutes(s string) Routes {
	out := Routes{}
	for _, entry := range strings.Split(s, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(entry), "=")
		if !ok || k == "" {
			continue
		}
		var names []string
		for _, n := range strings.Split(v, ",") {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		out[strings.TrimSpace(k)] = names
	}
	return out
}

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
