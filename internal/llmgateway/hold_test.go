// Tests of what the ledgers set aside for calls under way: one cap for all processes that share a database, holds
// that end with their call or, when a process died, with their lease, and prices known before a call.

package llmgateway

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/db/dbtest"
	"github.com/gstamatakis95/argus-core/internal/kit/scope"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/anthropic"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/bedrock"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/openai"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// slow is a provider whose calls take a while. Each costs $0.30 and could cost $0.40.
type slow struct {
	echo
	calls atomic.Int64
}

// Generate answers after a while.
func (p *slow) Generate(context.Context, *gatewayv1.GenerateRequest) (*gatewayv1.GenerateResponse, error) {
	p.calls.Add(1)
	time.Sleep(20 * time.Millisecond)
	return &gatewayv1.GenerateResponse{Provider: "echo", Usage: &gatewayv1.Usage{CostUsd: 0.3}}, nil
}

// Price gives every call the same.
func (*slow) Price(_ gatewayv1.Capability, _ string, u *gatewayv1.Usage) { u.CostUsd = 0.4 }

// TestTheCapHoldsAcrossProcesses runs calls of one run through two gateways that share only the ledger's data.
func TestTheCapHoldsAcrossProcesses(t *testing.T) {
	database, memory := dbLedger{DB: dbtest.Schema(t, store.Migrations(), Migrations())}, &memoryLedger{}
	for name, ledgers := range map[string][2]Ledger{"database": {database, dbLedger{DB: database.DB}},
		"memory": {memory, memory}} {
		p := &slow{}
		var refused atomic.Int64
		var wg sync.WaitGroup
		for _, l := range ledgers {
			s := port.New(nil)
			s.Register(p)
			s.Use(port.Budget{Ledger: &softLedger{Ledger: l}, DefaultCap: 1})
			for range 10 {
				wg.Go(func() {
					_, err := s.Generate(context.Background(), &gatewayv1.GenerateRequest{
						Context: &gatewayv1.CallContext{RunId: "r"}})
					if errors.Is(err, port.ErrBudget) {
						refused.Add(1)
					} else if err != nil {
						t.Error(name, err)
					}
				})
			}
		}
		wg.Wait()
		spent, err := ledgers[0].Spent(context.Background(), "r")
		if err != nil || p.calls.Load() != 3 || refused.Load() != 17 || math.Abs(spent-0.9) > 1e-9 {
			t.Errorf("%s: %d calls, %d refused, spent $%v: %v", name, p.calls.Load(), refused.Load(), spent, err)
		}
	}
}

// TestHoldsAreKeptApart sets money aside for one run. Other runs, scopes and calls without a run have their own.
func TestHoldsAreKeptApart(t *testing.T) {
	other, err := scope.New("other", "ns")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, l := range map[string]Ledger{"memory": &memoryLedger{},
		"database": dbLedger{DB: dbtest.Schema(t, store.Migrations(), Migrations())}} {
		take := func(ctx context.Context, run string) (*port.Call, port.Room) {
			call := &port.Call{Context: &gatewayv1.CallContext{RunId: run}}
			room, err := l.Reserve(ctx, call, 0.7, 1)
			if err != nil {
				t.Fatal(name, err)
			}
			return call, room
		}
		first, room := take(ctx, "r")
		if !room.OK || first.Hold == "" {
			t.Fatalf("%s: %+v", name, room)
		}
		if _, room := take(ctx, "r"); room.OK || room.Held != 0.7 || room.Spent != 0 {
			t.Errorf("%s: the same run got %+v", name, room)
		}
		for _, x := range []struct {
			ctx context.Context
			run string
		}{{ctx, "s"}, {ctx, ""}, {scope.With(ctx, other), "r"}} {
			if _, room := take(x.ctx, x.run); !room.OK || room.Held != 0 {
				t.Errorf("%s: run %q got %+v", name, x.run, room)
			}
		}
		if err := l.Release(ctx, first); err != nil {
			t.Fatal(name, err)
		}
		if _, room := take(ctx, "r"); !room.OK {
			t.Errorf("%s: after the release: %+v", name, room)
		}
	}
}

// TestAHoldOfADeadProcessEnds never settles a call. Its money is free once the lease is over.
func TestAHoldOfADeadProcessEnds(t *testing.T) {
	l := dbLedger{DB: dbtest.Schema(t, store.Migrations(), Migrations()), Lease: 200 * time.Millisecond}
	ctx, cc := context.Background(), &gatewayv1.CallContext{RunId: "r"}
	if room, err := l.Reserve(ctx, &port.Call{Context: cc}, 0.7, 1); err != nil || !room.OK {
		t.Fatal(room, err)
	}
	if room, err := l.Reserve(ctx, &port.Call{Context: cc}, 0.7, 1); err != nil || room.OK {
		t.Fatal(room, err)
	}
	time.Sleep(250 * time.Millisecond)
	if room, err := l.Reserve(ctx, &port.Call{Context: cc}, 0.7, 1); err != nil || !room.OK || room.Held != 0 {
		t.Fatal(room, err)
	}
}

// TestNoCallWithoutItsHold refuses a call when the ledger cannot set its money aside.
func TestNoCallWithoutItsHold(t *testing.T) {
	p, s := &slow{}, port.New(nil)
	s.Register(p)
	s.Use(port.Budget{Ledger: &softLedger{Ledger: dbLedger{
		DB: brokenDB{dbtest.Schema(t, store.Migrations(), Migrations()), hold}}}, DefaultCap: 1})
	if _, err := s.Generate(context.Background(), &gatewayv1.GenerateRequest{}); err == nil || p.calls.Load() != 0 {
		t.Fatalf("got %v after %d calls", err, p.calls.Load())
	}
}

// TestProvidersKnowTheirPrices prices a model by the name a request gives it, as each provider prices its answers.
func TestProvidersKnowTheirPrices(t *testing.T) {
	chat, embed := gatewayv1.Capability_CAPABILITY_GENERATE, gatewayv1.Capability_CAPABILITY_EMBED
	open := openai.New(openai.Config{EmbedModel: "small", Models: adapter.ModelMap{"*": "large"},
		Prices: adapter.Prices{"large": {Input: 3, Output: 7}, "small": {Input: 1}}})
	for name, c := range map[string]struct {
		p     port.Pricer
		of    gatewayv1.Capability
		model string
		want  float64
	}{
		"claude":         {anthropic.New(anthropic.Config{}), chat, "strong", 24},
		"unknown claude": {anthropic.New(anthropic.Config{}), chat, "claude-new", 48},
		"bedrock":        {bedrock.WithClient(bedrock.Config{}, nil), chat, "claude-haiku-5-5", 0.6},
		"mapped":         {open, chat, "claude-haiku-5-5", 10},
		"embedding":      {open, embed, "claude-haiku-5-5", 1},
	} {
		u := &gatewayv1.Usage{InputTokens: 1e6, OutputTokens: 1e6}
		if c.p.Price(c.of, c.model, u); math.Abs(u.CostUsd-c.want) > 1e-9 {
			t.Errorf("%s: $%v, want $%v", name, u.CostUsd, c.want)
		}
	}
}
