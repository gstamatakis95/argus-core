// Streaming calls. The hooks run before the first event and after the last; a stream that has sent an event is
// never retried or moved to another provider, since the caller has already seen part of an answer.

package llm

import (
	"context"
	"time"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
)

// Stream answers a chat request as events; providers that cannot stream answer once, as a single done event.
func (s *Service) Stream(ctx context.Context, req *llmv1.GenerateRequest, emit func(*llmv1.StreamEvent) error) error {
	m := s.prepareGenerate(ctx, req)
	route := s.route(withProvider(req.GetContext(), m), llmv1.Capability_CAPABILITY_GENERATE)
	if len(route) == 0 {
		return ErrNoProvider
	}
	p := route[0]
	call := &Call{Capability: llmv1.Capability_CAPABILITY_GENERATE, Context: req.GetContext(), Model: m.GetModel(),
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
func (s *Service) streamFrom(ctx context.Context, p Provider, call *Call, emit func(*llmv1.StreamEvent) error) (
	*llmv1.GenerateResponse, error) {
	req := call.Request.(*llmv1.GenerateRequest)
	if r, ok := call.Response.(*llmv1.GenerateResponse); ok {
		return r, emit(&llmv1.StreamEvent{Event: &llmv1.StreamEvent_Done{Done: r}})
	}
	st, ok := p.(Streamer)
	if !ok {
		r, err := p.(Generator).Generate(ctx, req)
		if err != nil {
			return nil, err
		}
		return r, emit(&llmv1.StreamEvent{Event: &llmv1.StreamEvent_Done{Done: r}})
	}
	var done *llmv1.GenerateResponse
	err := st.Stream(ctx, req, func(ev *llmv1.StreamEvent) error {
		if d := ev.GetDone(); d != nil {
			done = d
		}
		return emit(ev)
	})
	return done, err
}
