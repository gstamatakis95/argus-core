// The route of a request, told by the inner mux that matched it to the outer middleware that measures and logs it.

package rpc

import "context"

// routeKey is the context key of the route slot.
type routeKey struct{}

// WithRoute returns a context with a slot for the matched route, and the slot. A context that has one keeps it.
func WithRoute(ctx context.Context) (context.Context, *string) {
	if slot, ok := ctx.Value(routeKey{}).(*string); ok {
		return ctx, slot
	}
	slot := new(string)
	return context.WithValue(ctx, routeKey{}, slot), slot
}

// SetRoute fills the context's slot, when it has one.
func SetRoute(ctx context.Context, route string) {
	if slot, ok := ctx.Value(routeKey{}).(*string); ok {
		*slot = route
	}
}

// RouteOf reads the context's slot. It is empty until a route matched.
func RouteOf(ctx context.Context) string {
	if slot, ok := ctx.Value(routeKey{}).(*string); ok {
		return *slot
	}
	return ""
}
