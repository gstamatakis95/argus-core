// Tests of the limiter: limits that hold for several processes, workspaces that do not hold each other up, pauses, and
// who may set a limit.

package llmgateway

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/ports/access"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// scratch is an empty database with the domain's tables.
func scratch(t *testing.T) db.DB {
	t.Helper()
	return dbtest.Schema(t, store.Migrations(), Migrations())
}

// fixed makes the limits of an operator.
func fixed(t *testing.T, limits ...config.Limit) []rule {
	t.Helper()
	out, err := fixedRules(limits, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// from is a call of a workspace to a model of the provider p.
func from(tenant, model string) *port.Call {
	return &port.Call{Provider: "p", Model: model, Started: time.Now(), Context: &gatewayv1.CallContext{
		Scope: &commonv1.Scope{Tenant: tenant, Namespace: "main"}}}
}

// take asks for a turn within an hour.
func take(t *testing.T, l *Limiter, call *port.Call, want port.Want) port.Turn {
	t.Helper()
	if want.Within == 0 {
		want.Within = time.Hour
	}
	got, err := l.Take(context.Background(), call, want)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// about wants a wait of roughly so many seconds.
func about(t *testing.T, what string, got port.Turn, seconds float64) {
	t.Helper()
	if s := got.Wait.Seconds(); !got.Booked || s > seconds+0.1 || s < seconds-2 {
		t.Errorf("%s: %+v, want about %v seconds", what, got, seconds)
	}
}

// TestALimitHoldsAcrossProcesses books from two limiters at once that share only the database.
func TestALimitHoldsAcrossProcesses(t *testing.T) {
	d, rules := scratch(t), fixed(t, config.Limit{Provider: "p", Model: "m", RequestsPerMinute: 20})
	var mu sync.Mutex
	var wg sync.WaitGroup
	first, last := 0, time.Duration(0)
	for range 2 {
		l := &Limiter{DB: d, Fixed: rules}
		for range 20 {
			wg.Go(func() {
				got, err := l.Take(context.Background(), from("acme", "m"), port.Want{Within: time.Hour})
				mu.Lock()
				defer mu.Unlock()
				if err != nil || !got.Booked {
					t.Error(got, err)
				}
				if got.Wait < time.Minute-5*time.Second {
					first++
				}
				last = max(last, got.Wait)
			})
		}
	}
	wg.Wait()
	if first > 20 || last < time.Minute || last > 130*time.Second {
		t.Errorf("%d calls in the first minute, the last after %s", first, last)
	}
}

// TestAWorkspaceDoesNotHoldUpTheOthers fills the limit of one workspace. Another one goes on.
func TestAWorkspaceDoesNotHoldUpTheOthers(t *testing.T) {
	l := &Limiter{DB: scratch(t), Fixed: fixed(t, config.Limit{RequestsPerMinute: 1, EachWorkspace: true},
		config.Limit{Provider: "p", RequestsPerMinute: 1000})}
	about(t, "the first", take(t, l, from("acme", "m"), port.Want{}), 0)
	about(t, "the second", take(t, l, from("acme", "m"), port.Want{}), 61)
	about(t, "the third", take(t, l, from("acme", "m"), port.Want{}), 122)
	about(t, "another workspace", take(t, l, from("other", "m"), port.Want{}), 0)
	call := from("acme", "m")
	if got := take(t, l, call, port.Want{Within: time.Second}); got.Booked || !strings.Contains(got.Why, "1 times") {
		t.Errorf("a turn after %s: %+v", got.Wait, got)
	}
	about(t, "what was not booked does not count", take(t, l, call, port.Want{}), 183)
}

// TestAPauseHoldsForEverybody has a provider refuse a model. All wait for it, and the calls to others go on.
func TestAPauseHoldsForEverybody(t *testing.T) {
	d, ctx := scratch(t), context.Background()
	l, other := &Limiter{DB: d}, &Limiter{DB: d}
	for range 3 {
		if err := l.Refused(ctx, from("acme", "m"), 0); err != nil {
			t.Fatal(err)
		}
	}
	first := take(t, other, from("other", "m"), port.Want{})
	about(t, "refusals at the same time count once", first, 5)
	about(t, "one after the other", take(t, other, from("other", "m"), port.Want{}), 6)
	about(t, "another model", take(t, other, from("other", "n"), port.Want{}), 0)
	if got := take(t, other, from("other", "m"), port.Want{Moving: true}); got.Booked {
		t.Errorf("a call with another provider waits: %+v", got)
	}
	about(t, "still paused when its turn came", take(t, other, from("other", "m"), port.Want{After: &first}), 7)
	if err := l.Refused(ctx, from("acme", "m"), 40*time.Second); err != nil {
		t.Fatal(err)
	}
	about(t, "as long as the provider says", take(t, l, from("acme", "m"), port.Want{}), 40)
	shown, err := l.Show(ctx, scope.Default)
	if err != nil || len(shown.GetPauses()) != 1 || shown.GetPauses()[0].GetModel() != "m" {
		t.Errorf("shows %v: %v", shown, err)
	}
}

// TestPausesGrow doubles the pause while a provider goes on refusing, and starts over after an answer.
func TestPausesGrow(t *testing.T) {
	l, ctx, call := &Limiter{DB: scratch(t)}, context.Background(), from("acme", "m")
	over := func() {
		err := l.DB.InTx(ctx, everybody, func(ctx context.Context, tx db.Tx) error {
			_, err := tx.Set(ctx, turn, nil, db.Row{"paused_until": time.Now(), "full_at": time.Now()})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []float64{5, 10, 20, 40, 60, 60} {
		if err := l.Refused(ctx, call, 0); err != nil {
			t.Fatal(err)
		}
		about(t, "a longer pause", take(t, l, call, port.Want{}), want)
		over()
	}
	got := take(t, l, call, port.Want{})
	call.Turn = &got
	if err := l.Answered(ctx, call, 0); err != nil {
		t.Fatal(err)
	}
	if err := l.Refused(ctx, call, 0); err != nil {
		t.Fatal(err)
	}
	about(t, "after an answer", take(t, l, call, port.Want{}), 5)
}

// TestTokensAreLimited counts the prompt at first and the answer once it is there.
func TestTokensAreLimited(t *testing.T) {
	l := &Limiter{DB: scratch(t), Fixed: fixed(t, config.Limit{Model: "m", TokensPerMinute: 1000})}
	call := from("acme", "m")
	got := take(t, l, call, port.Want{Tokens: 100})
	about(t, "the first", got, 0)
	call.Turn = &got
	if err := l.Answered(context.Background(), call, 900); err != nil {
		t.Fatal(err)
	}
	about(t, "after a long answer", take(t, l, call, port.Want{Tokens: 1}), 61)
	about(t, "another model", take(t, l, from("acme", "n"), port.Want{Tokens: 100}), 0)
}

// owner is an authorizer that lets somebody manage one namespace, and not the workspace.
type owner struct{}

// Check allows what names a namespace.
func (owner) Check(_ context.Context, _ access.Principal, _ string, r access.Resource) (bool, string, error) {
	return r.Namespace != "", "only here", nil
}

// TestSetLimits sets limits through the handler, for a workspace and for a namespace, and reads them elsewhere.
func TestSetLimits(t *testing.T) {
	d, err := Build(context.Background(), Options{DB: scratch(t), Models: config.Models{
		Limits: []config.Limit{{Provider: "hash", RequestsPerMinute: 9}}}})
	if err != nil {
		t.Fatal(err)
	}
	here := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "main"})
	next := scope.With(context.Background(), scope.Scope{Tenant: "acme", Namespace: "next"})
	away := scope.With(context.Background(), scope.Scope{Tenant: "other", Namespace: "main"})
	set := func(ctx context.Context, reach gatewayv1.Reach, limits ...*gatewayv1.Limit) error {
		_, err := d.Handler.SetLimits(ctx, connect.NewRequest(&gatewayv1.SetLimitsRequest{Reach: reach,
			Limits: limits}))
		return err
	}
	count := func(what string, ctx context.Context, want int) {
		t.Helper()
		got, err := d.Handler.Limits(ctx, connect.NewRequest(&gatewayv1.LimitsRequest{}))
		if err != nil || len(got.Msg.GetLimits()) != want {
			t.Errorf("%s: %v %v, want %d limits", what, got, err, want)
		}
	}
	ns, limit := gatewayv1.Reach_REACH_NAMESPACE, &gatewayv1.Limit{RequestsPerMinute: 5}
	if err := errors.Join(set(here, 0, limit), set(here, ns, limit)); err != nil {
		t.Fatal(err)
	}
	count("the namespace", here, 3)
	count("its neighbour", next, 2)
	count("another workspace", away, 1)
	for name, err := range map[string]error{
		"no number":       set(here, 0, &gatewayv1.Limit{}),
		"no provider":     set(here, 0, &gatewayv1.Limit{Provider: "nobody", RequestsPerMinute: 1}),
		"twice":           set(here, 0, limit, limit),
		"below zero":      set(here, 0, &gatewayv1.Limit{RequestsPerMinute: -1}),
		"everybody":       set(here, gatewayv1.Reach_REACH_EVERYBODY, limit),
		"no right to all": set(access.WithAuthorizer(here, owner{}), 0, limit),
	} {
		if err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := set(access.WithAuthorizer(here, owner{}), ns, limit); err != nil {
		t.Error("the owner of a namespace was refused:", err)
	}
	if err := errors.Join(d.Erase(here, scope.Scope{Tenant: "acme", Namespace: "main"}),
		d.EraseTenant(here, "acme")); err != nil {
		t.Fatal(err)
	}
	count("after erasing", here, 1)
}

// TestFixedLimitsAreChecked refuses to start with a limit that cannot work.
func TestFixedLimitsAreChecked(t *testing.T) {
	_, err := Build(context.Background(), Options{Models: config.Models{Limits: []config.Limit{{Provider: "typo",
		RequestsPerMinute: 1}}}})
	if err == nil || !strings.Contains(err.Error(), "typo") {
		t.Error(err)
	}
}
