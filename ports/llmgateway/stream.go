// Streaming calls. The hooks run before the first event and after the last. A stream that has sent an event is
// never retried or moved to another provider, since the caller has already seen part of an answer.

package llmgateway

import (
	"context"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
)

// Stream answers a chat request as events, providers that cannot stream answer once, as a single done event.
func (s *Gateway) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	m := s.prepareGenerate(ctx, req)
	route := s.route(withProvider(req.GetContext(), m), gatewayv1.Capability_CAPABILITY_GENERATE)
	if len(route) == 0 {
		return ErrNoProvider
	}
	p := route[0]
	call := &Call{Capability: gatewayv1.Capability_CAPABILITY_GENERATE, Context: req.GetContext(), Model: m.GetModel(),
		Provider: p.Info().GetName(), Request: req, Started: time.Now(), Attempt: 1}
	if err := s.before(ctx, call); err != nil {
		return err
	}
	done, err := s.streamFrom(ctx, p, call, emit)
	if err != nil {
		call.Err = err
		s.onError(ctx, call)
		return err
	}
	call.Response = done
	return s.after(ctx, call)
}

// streamFrom streams from one provider and returns the final response.
func (s *Gateway) streamFrom(ctx context.Context, p Provider, call *Call, emit func(*gatewayv1.StreamEvent) error) (
	*gatewayv1.GenerateResponse, error) {
	req := call.Request.(*gatewayv1.GenerateRequest)
	if r, ok := call.Response.(*gatewayv1.GenerateResponse); ok {
		return r, emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: r}})
	}
	st, ok := p.(Streamer)
	if !ok {
		r, err := p.(Generator).Generate(ctx, req)
		if err != nil {
			return nil, err
		}
		return r, emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: r}})
	}
	var done *gatewayv1.GenerateResponse
	err := st.Stream(ctx, req, func(ev *gatewayv1.StreamEvent) error {
		if d := ev.GetDone(); d != nil {
			done = d
		}
		return emit(ev)
	})
	return done, err
}
