// Streaming calls. The hooks run before the first event and after the last. A stream that has sent an event is
// never retried or moved to another provider, since the caller has already seen part of an answer. One that breaks off
// ends with its error and no done event. What it had used by then is still recorded as spend.

package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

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
		Provider: p.Info().GetName(), Request: req, Started: time.Now(), Attempt: 1,
		price: s.priceOf(p, gatewayv1.Capability_CAPABILITY_GENERATE), named: namerOf(p)}
	if err := s.before(ctx, call); err != nil {
		call.Err, call.Response = err, nil
		return errors.Join(err, s.finished(ctx, call))
	}
	call.Started = time.Now()
	got := &produced{}
	err := s.streamFrom(ctx, p, call, func(ev *gatewayv1.StreamEvent) error {
		got.note(ev)
		return emit(ev)
	})
	if err != nil {
		return s.brokeOff(ctx, call, got, err)
	}
	call.Response = got.done
	call.Err = s.after(ctx, call)
	return errors.Join(call.Err, s.finished(ctx, call))
}

// brokeOff ends a call whose stream failed, or whose caller went away. What the provider had used by then is recorded
// also when the caller's context has ended.
func (s *Gateway) brokeOff(ctx context.Context, call *Call, got *produced, err error) error {
	ctx = context.WithoutCancel(ctx)
	call.Err, call.Response, call.Usage = err, nil, usedBy(call, got, err)
	if call.Usage != nil {
		if failed := s.afterBroken(ctx, call); failed != nil {
			err = errors.Join(err, failed)
		}
	}
	if failed := s.finished(ctx, call); failed != nil {
		err = errors.Join(err, failed)
	}
	s.onError(ctx, call)
	return err
}

// afterBroken runs the AfterBrokenStream hooks.
func (s *Gateway) afterBroken(ctx context.Context, call *Call) error {
	for _, h := range s.chain() {
		if a, ok := h.(AfterBrokenStream); ok {
			if err := a.AfterBrokenStream(ctx, call); err != nil {
				return fmt.Errorf("%s: %w", h.Name(), err)
			}
		}
	}
	return nil
}

// usedBy is what a broken stream has used: what the provider said, in its answer or on the error, else an estimate at
// the price of the model. It is nil when nothing came out.
func usedBy(call *Call, got *produced, err error) *gatewayv1.Usage {
	paid := paidFor(err)
	switch {
	case got.done != nil:
		return got.done.GetUsage()
	case paid != nil:
		return paid
	case !got.some:
		return nil
	}
	u := &gatewayv1.Usage{InputTokens: EstimatePrompt(call.Request.(*gatewayv1.GenerateRequest)),
		OutputTokens: tokensIn(got.chars)}
	call.priced(u)
	return u
}

// produced is what came out of a stream so far.
type produced struct {
	done  *gatewayv1.GenerateResponse
	some  bool
	chars int
}

// note counts one event.
func (g *produced) note(ev *gatewayv1.StreamEvent) {
	g.some = true
	g.chars += utf8.RuneCountInString(ev.GetTextDelta())
	if d := ev.GetDone(); d != nil {
		g.done = d
	}
}

// streamFrom streams from one provider. The last event is the final response.
func (s *Gateway) streamFrom(ctx context.Context, p Provider, call *Call,
	emit func(*gatewayv1.StreamEvent) error) error {
	req := call.Request.(*gatewayv1.GenerateRequest)
	if r, ok := call.Response.(*gatewayv1.GenerateResponse); ok {
		return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: r}})
	}
	st, ok := p.(Streamer)
	if !ok {
		r, err := p.(Generator).Generate(ctx, req)
		if err != nil {
			return err
		}
		return emit(&gatewayv1.StreamEvent{Event: &gatewayv1.StreamEvent_Done{Done: r}})
	}
	return st.Stream(ctx, req, emit)
}
