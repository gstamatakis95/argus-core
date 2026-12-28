// Tests of the rate limits: how a rate gives out turns, and what a call does with the turn it gets.

package llmgateway

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"testing"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// TestNoMinuteHasMoreThanTheLimit books a random crowd and counts every minute that starts with a call.
func TestNoMinuteHasMoreThanTheLimit(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, limit := range []Rate{1, 2, 9, 20, 35, 600} {
		now, full := time.Unix(1e9, 0), time.Time{}
		var at []time.Time
		for range 3000 {
			if r.IntN(3) == 0 {
				now = now.Add(time.Duration(r.Int64N(int64(3 * time.Minute / time.Duration(limit)))))
			}
			next := limit.Next(full, now, 1)
			full = limit.Book(full, next, 1)
			at = append(at, next)
		}
		most, first := 0, 0
		for i, x := range at {
			for !x.Before(at[first].Add(time.Minute)) {
				first++
			}
			most = max(most, i-first+1)
		}
		if most > int(limit) || float64(most) < 0.95*float64(limit)-1 {
			t.Errorf("limit %d: a minute with %d", limit, most)
		}
	}
}

// TestRateOfTokens lets a call larger than the limit through alone, and gives back what was not used.
func TestRateOfTokens(t *testing.T) {
	now, limit := time.Unix(1e9, 0), Rate(1000)
	if at := limit.Next(time.Time{}, now, 5000); !at.Equal(now) {
		t.Errorf("a large call after a quiet time waits %s", at.Sub(now))
	}
	full := limit.Book(time.Time{}, now, 5000)
	if wait := limit.Next(full, now, 1).Sub(now); wait < 50*time.Second || wait > 70*time.Second {
		t.Errorf("the next one waits %s", wait)
	}
	if at := limit.Next(limit.More(full, -1000), now, 1); !at.Equal(now) {
		t.Errorf("tokens given back still count for %s", at.Sub(now))
	}
}

// turns is a limiter that gives out a list of turns, then turns without a wait.
type turns struct {
	list    []Turn
	refused []time.Duration
	more    int
}

// Take gives the next turn.
func (l *turns) Take(_ context.Context, _ *Call, want Want) (Turn, error) {
	if len(l.list) == 0 {
		return Turn{Booked: true, Tokens: want.Tokens}, nil
	}
	next := l.list[0]
	l.list = l.list[1:]
	return next, nil
}

// Refused notes how long the provider asked to wait.
func (l *turns) Refused(_ context.Context, _ *Call, after time.Duration) error {
	l.refused = append(l.refused, after)
	return nil
}

// Answered sums the tokens.
func (l *turns) Answered(_ context.Context, _ *Call, more int) error {
	l.more += more
	return nil
}

// tooMany refuses the first calls because they are too many.
func tooMany(first int64) func(int64) error {
	return func(n int64) error {
		if n <= first {
			return &Transient{Err: errors.New("429"), RetryAfter: 7 * time.Second, Limited: true}
		}
		return nil
	}
}

// TestRefusedCallsGetInLineAgain has a provider refuse a call more often than the gateway would try it.
func TestRefusedCallsGetInLineAgain(t *testing.T) {
	p, l := &paid{cost: 0.1, fail: tooMany(9)}, &turns{}
	s := New(nil)
	s.Register(p)
	s.Use(Limits{Limiter: l}, Backoff{Base: time.Millisecond, Max: 2})
	if _, err := s.Generate(context.Background(), ofRun(10)); err != nil {
		t.Fatal(err)
	}
	if p.calls.Load() != 10 || len(l.refused) != 9 || l.refused[0] != 7*time.Second {
		t.Errorf("%d calls, refusals %v", p.calls.Load(), l.refused)
	}
}

// second is a provider with another name.
type second struct{ paid }

// Info describes the provider.
func (*second) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "second"} }

// TestTheNextProviderTakesOver moves a call on when the first provider refuses it, and when it has no turn in time.
func TestTheNextProviderTakesOver(t *testing.T) {
	for name, c := range map[string]struct {
		turns []Turn
		asked int64
	}{"refused": {nil, 1}, "no turn": {[]Turn{{Wait: time.Hour, Why: "busy"}}, 0}} {
		a, b := &paid{fail: tooMany(100)}, &second{}
		s := New(Routes{"generate": {"paid", "second"}})
		s.Register(a)
		s.Register(b)
		s.Use(Limits{Limiter: &turns{list: c.turns}})
		if _, err := s.Generate(context.Background(), ofRun(10)); err != nil || a.calls.Load() != c.asked ||
			b.calls.Load() != 1 {
			t.Errorf("%s: %d and %d calls: %v", name, a.calls.Load(), b.calls.Load(), err)
		}
	}
}

// TestACallWaitsOnlySoLong refuses a call without a turn, as a Transient that says when to come back.
func TestACallWaitsOnlySoLong(t *testing.T) {
	p, s := &paid{}, New(nil)
	s.Register(p)
	s.Use(Limits{Limiter: &turns{list: []Turn{{Wait: 20 * time.Millisecond, Booked: true}, {Wait: time.Hour}}}})
	start := time.Now()
	_, err := s.Generate(context.Background(), ofRun(10))
	var tr *Transient
	if !errors.Is(err, ErrLimited) || !errors.As(err, &tr) || tr.RetryAfter != time.Hour || p.calls.Load() != 0 {
		t.Errorf("%d calls: %v", p.calls.Load(), err)
	}
	if time.Since(start) < 20*time.Millisecond {
		t.Error("the first turn was not waited for")
	}
}

// TestPatience is short for a person, long for work in the background, and never longer than the call has.
func TestPatience(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for want, ctx := range map[time.Duration]context.Context{Patience: context.Background(),
		LongPatience: WithPatience(context.Background(), LongPatience), time.Second: WithPatience(ctx, time.Hour)} {
		if got := time.Until(waitsUntil(ctx)); got > want || got < want-time.Second {
			t.Errorf("waits %s, want %s", got, want)
		}
	}
}

// TestRetryAfter reads what upstreams send.
func TestRetryAfter(t *testing.T) {
	now := time.Unix(1.8e9, 0)
	for _, c := range []struct {
		name, value string
		want        time.Duration
	}{{"Retry-After", "3", 3 * time.Second}, {"Retry-After", "0.5", time.Second / 2}, {"Retry-After", "soon", 0},
		{"Retry-After", now.Add(time.Minute).UTC().Format(http.TimeFormat), time.Minute},
		{"X-RateLimit-Reset", "1800000020000", 20 * time.Second}, {"X-RateLimit-Reset", "58", 0}} {
		if got := retryAfter(http.Header{http.CanonicalHeaderKey(c.name): {c.value}}, now); got != c.want {
			t.Errorf("%s %s: %s, want %s", c.name, c.value, got, c.want)
		}
	}
}

// TestTokensOfTheAnswerCount corrects the estimate once the usage is known.
func TestTokensOfTheAnswerCount(t *testing.T) {
	l, s := &turns{list: []Turn{{Booked: true, Tokens: 100}}}, New(nil)
	s.Register(used{})
	s.Use(Limits{Limiter: l})
	if _, err := s.Generate(context.Background(), ofRun(10)); err != nil || l.more != 250 {
		t.Errorf("%d more tokens: %v", l.more, err)
	}
}

// used is a provider that reports its tokens.
type used struct{}

// Info describes the provider.
func (used) Info() *gatewayv1.ProviderInfo { return &gatewayv1.ProviderInfo{Name: "used"} }

// Generate answers with a usage.
func (used) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	return &gatewayv1.GenerateResponse{Usage: &gatewayv1.Usage{InputTokens: 100, CacheReadTokens: 50,
		OutputTokens: 200}}, nil
}
