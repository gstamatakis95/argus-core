// Streaming calls. The hooks run before the first event and after the last. A stream that failed before its first event
// moves on to the next provider of the route when an error hook would try the call again. Once it has sent an event it
// is never moved or tried again, since the caller has already seen part of an answer. One that breaks off ends with its
// error and no done event. What it had used by then is still recorded as spend.

package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// Stream answers a chat request as events, providers that cannot stream answer once, as a single done event.
func (s *Gateway) Stream(ctx context.Context, req *gatewayv1.GenerateRequest, emit func(
	*gatewayv1.StreamEvent) error) error {
	m := s.prepareGenerate(ctx, req)
	cc := withProvider(req.GetContext(), m)
	route := s.route(cc, gatewayv1.Capability_CAPABILITY_GENERATE)
	if len(route) == 0 {
		return ErrNoProvider
	}
	var err error
	for i, p := range route {
		call, got := s.callOf(p, gatewayv1.Capability_CAPABILITY_GENERATE, cc, m.GetModel(), req), &produced{}
		call.Attempt, call.More = 1, i < len(route)-1
		var next Decision
		if next, err = s.streamOnce(ctx, p, call, got, emit); next == Fail || got.some || ctx.Err() != nil {
			return err
		}
	}
	return err
}

// streamOnce streams from one provider. When it fails, the decision is what the error hooks want done.
func (s *Gateway) streamOnce(ctx context.Context, p Provider, call *Call, got *produced,
	emit func(*gatewayv1.StreamEvent) error) (Decision, error) {
	call.Started = time.Now()
	if err := s.before(ctx, call); err != nil {
		call.Err, call.Response = err, nil
		next := Fail
		if errors.Is(err, ErrLimited) {
			next = Fallback
		}
		return next, errors.Join(err, s.finished(ctx, call))
	}
	call.Started = time.Now()
	err := s.streamFrom(ctx, p, call, func(ev *gatewayv1.StreamEvent) error {
		got.note(ev)
		return emit(ev)
	})
	if err != nil {
		return s.brokeOff(ctx, call, got, err)
	}
	call.Response = got.done
	call.Err = s.after(ctx, call)
	return Fail, errors.Join(call.Err, s.finished(ctx, call))
}

// brokeOff ends a call whose stream failed, or whose caller went away. What the provider had used by then is recorded
// also when the caller's context has ended.
func (s *Gateway) brokeOff(ctx context.Context, call *Call, got *produced, err error) (Decision, error) {
	ctx = context.WithoutCancel(ctx)
	call.Err, call.Response, call.Usage = err, nil, usedBy(call, got, err)
	var failed error
	if call.Usage != nil {
		failed = s.afterBroken(ctx, call)
	}
	failed = errors.Join(failed, s.finished(ctx, call))
	next, _ := s.onError(ctx, call)
	if failed != nil {
		return Fail, errors.Join(err, failed)
	}
	return next, err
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

// usedBy is what a failed call has used: what the provider said, in its answer or on the error, else an estimate at the
// price of the model. It is nil when nothing came out, unless the provider had the request and its answer got lost.
func usedBy(call *Call, got *produced, err error) *gatewayv1.Usage {
	paid := paidFor(err)
	switch {
	case got.done != nil:
		return got.done.GetUsage()
	case paid != nil:
		return paid
	case !got.some && !lost(err):
		return nil
	}
	u := &gatewayv1.Usage{InputTokens: tokens32(promptTokens(call.Request)), OutputTokens: tokensIn(got.chars)}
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
