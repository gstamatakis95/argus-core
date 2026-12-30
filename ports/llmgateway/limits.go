// The rate limits. A provider refuses calls that come too fast, and one user of Argus can ask so much that the others
// get nothing. So before a call is made, a Limiter gives it a turn, and the call waits until then. The turns are given
// out in one place for every process that shares the Limiter. When a provider still says that it gets too many calls,
// all calls to that model pause.

package llmgateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"time"

	"google.golang.org/protobuf/proto"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/basic"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// Limiter gives calls their turns.
type Limiter interface {
	// Take books the next turn of a call. When the turn is too far away it books nothing and says when it would be.
	// A call that had to wait comes back when its turn has come, since it may have to wait for something else too.
	Take(ctx context.Context, call *Call, want Want) (Turn, error)
	// Refused pauses the model of a call that its provider refused, for as long as the provider asked, or a time that
	// grows with every refusal when it asked for none.
	Refused(ctx context.Context, call *Call, after time.Duration) error
	// Answered counts the tokens that an answered call used on top of those its turn counted, which may be fewer.
	Answered(ctx context.Context, call *Call, more int) error
}

// Want is what a call asks a Limiter for.
type Want struct {
	Tokens int
	// Within is how far away the turn may be.
	Within time.Duration
	// Moving is a call that goes to another provider rather than wait for the end of a pause.
	Moving bool
	// After is the turn that the call has waited for, nil when it asks for the first time.
	After *Turn
}

// Turn is when a call may be made. One without a wait means now.
type Turn struct {
	Wait   time.Duration
	Booked bool
	// Why names what the call waits for.
	Why string
	// Tokens is what was counted for the call.
	Tokens int
	// State is for the Limiter that gave the turn.
	State any
}

// ErrLimited is wrapped by the error of a call that found no turn in time. That error is a Transient.
var ErrLimited = errors.New("llm: too many calls to models at the moment")

// Patience is how long a call waits for its turn when its context names no other time. Somebody may be watching.
const Patience = time.Minute

// LongPatience is how long the calls of work in the background wait, such as jobs and extraction runs.
const LongPatience = 15 * time.Minute

// patienceKey is the context key of the patience.
type patienceKey struct{}

// WithPatience returns a context whose calls wait up to d for their turn.
func WithPatience(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, patienceKey{}, d)
}

// waitsUntil is when a call that starts now gives up. A turn after the context's deadline is of no use.
func waitsUntil(ctx context.Context) time.Time {
	d, ok := ctx.Value(patienceKey{}).(time.Duration)
	if !ok {
		d = Patience
	}
	until := time.Now().Add(d)
	if end, ok := ctx.Deadline(); ok && end.Before(until) {
		return end
	}
	return until
}

// Limits makes every call wait for its turn. Use it before the Budget, so that no money is set aside for a call that
// waits, and before Backoff, whose waits are too short for a limit.
type Limits struct {
	Limiter Limiter
}

// Name names the hook.
func (Limits) Name() string { return "limits" }

// BeforeRequest waits until the call may be made. The built-in hash of words asks nobody and needs no turn.
func (l Limits) BeforeRequest(ctx context.Context, call *Call) error {
	call.Turn = nil
	if call.Response != nil || call.Provider == HashProvider {
		return nil
	}
	if call.until.IsZero() {
		call.until = waitsUntil(ctx)
	}
	want := Want{Tokens: promptTokens(call.Request), Moving: call.More}
	for {
		want.Within = max(0, time.Until(call.until))
		turn, err := l.Limiter.Take(ctx, call, want)
		if err != nil {
			return fmt.Errorf("the turn of a call cannot be booked: %w", err)
		}
		if !turn.Booked {
			countWait(call, "refused", 0)
			return &Transient{RetryAfter: turn.Wait, Err: fmt.Errorf("%w: %s, the next turn is in %s", ErrLimited,
				turn.Why, turn.Wait.Round(time.Second))}
		}
		if turn.Wait <= 0 {
			call.Turn = &turn
			return nil
		}
		countWait(call, "waited", turn.Wait)
		if err := basic.Sleep(ctx, turn.Wait); err != nil {
			return err
		}
		want.After = &turn
	}
}

// countWait reports a call that could not be made at once.
func countWait(call *Call, outcome string, d time.Duration) {
	tags := map[string]string{"provider": call.Provider, "model": call.ModelID()}
	if d > 0 {
		telemetry.Count("argus.llm.rate_limit_wait_s", d.Seconds(), tags)
	}
	telemetry.Count("argus.llm.rate_limited", 1, map[string]string{"provider": tags["provider"],
		"model": tags["model"], "outcome": outcome})
}

// AfterAttempt counts what an answered call really used. The call is paid by then, so a failure is only logged.
func (l Limits) AfterAttempt(ctx context.Context, call *Call) error {
	if call.Turn == nil || call.Usage == nil {
		return nil
	}
	u := call.Usage
	used := int(u.GetInputTokens()) + int(u.GetCacheReadTokens()) + int(u.GetCacheWriteTokens()) +
		int(u.GetOutputTokens())
	if err := l.Limiter.Answered(ctx, call, used-call.Turn.Tokens); err != nil {
		slog.WarnContext(ctx, "the tokens of a model call are missing from the rate limits", "error", err,
			"provider", call.Provider, "model", call.ModelID())
	}
	return nil
}

// OnError pauses the model that a provider refused because it gets too many calls. The call then moves on to the next
// provider, or gets in line again when there is none.
func (l Limits) OnError(ctx context.Context, call *Call) (Decision, time.Duration) {
	var t *Transient
	if !errors.As(call.Err, &t) || !t.Limited {
		return Fail, 0
	}
	countWait(call, "paused", 0)
	if err := l.Limiter.Refused(context.WithoutCancel(ctx), call, t.RetryAfter); err != nil {
		slog.WarnContext(ctx, "a model that gets too many calls cannot be paused", "error", err, "provider",
			call.Provider, "model", call.ModelID())
		return Fail, 0
	}
	if call.More {
		return Fallback, 0
	}
	return Again, 0
}

// promptTokens says roughly how many tokens a request sends. The answer is counted once it is there.
func promptTokens(req proto.Message) int {
	n := 0
	switch r := req.(type) {
	case *gatewayv1.GenerateRequest:
		return int(EstimatePrompt(r))
	case *gatewayv1.EmbedRequest:
		for _, t := range r.GetTexts() {
			n += int(EstimateTokens(t))
		}
	case *gatewayv1.DecideRequest:
		n = int(EstimateTokens(r.GetQuestion()) + EstimateTokens(r.GetInput()))
		for _, o := range r.GetOptions() {
			n += int(EstimateTokens(o) + EstimateTokens(r.GetOptionsHelp()[o]))
		}
	}
	return n
}

// Rate is a limit of so many a minute, kept with one moment: when everything booked so far is used up. Limiters store
// that moment, however many calls there are.
type Rate int

// burst is how many may come at once after a quiet time: a tenth of the limit.
func (r Rate) burst() float64 { return math.Max(1, math.Floor(float64(r)/10)) }

// span is the time that n take. What may come at once is taken off the rate, so that no minute has more than the limit.
func (r Rate) span(n float64) time.Duration {
	return time.Duration(math.Ceil(n * float64(window) / (float64(r) - r.burst() + 1)))
}

// window is the minute of a limit. It has a second to spare, since calls do not all take the same time to arrive.
const window = time.Minute + time.Second

// Next is when n more may come, given the stored moment. More than a whole minute allows counts as a whole minute.
func (r Rate) Next(full, now time.Time, n int) time.Time {
	at := full.Add(r.span(math.Min(float64(n), float64(r)) - r.burst()))
	if at.Before(now) {
		return now
	}
	return at
}

// Book is the moment to store once n were booked to come at a time.
func (r Rate) Book(full, at time.Time, n int) time.Time {
	if full.Before(at) {
		full = at
	}
	return full.Add(r.span(math.Min(float64(n), float64(r))))
}

// More is the moment to store when a call that was booked turns out to need n more, or fewer when n is negative.
func (r Rate) More(full time.Time, n int) time.Time { return full.Add(r.span(float64(n))) }
