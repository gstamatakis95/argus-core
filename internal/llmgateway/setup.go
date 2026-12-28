// Building the domain from its config: which providers are registered, the routes, the hooks and the ledger.

package llmgateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/config"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/db/mem"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/rpc"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/anthropic"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/hash"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/httpjson"
	"github.com/gstamatakis95/argus-knowledge-base/internal/llmgateway/openai"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway/adapter"
)

// Options are what the domain is built with.
type Options struct {
	Models     config.Models
	Own        []port.Provider // those of the host, next to the ones that Models names
	DB         db.DB
	HTTPClient connect.HTTPClient
}

// Domain is the built domain.
type Domain struct {
	Gateway *port.Gateway
	Ledger  Ledger
	Limiter *Limiter
	Handler *Handler
}

// Build registers the providers of the config, its routes and the hooks (telemetry, rate limits, retries with
// backoff, the budget cap), after the settings guard that refuses steps a namespace or request turns off. With a
// database the ledger and the limits are in it, else in memory.
func Build(ctx context.Context, o Options) (*Domain, error) {
	s := port.New(o.Models.Routes)
	if err := register(ctx, s, o); err != nil {
		return nil, err
	}
	fixed, err := fixedRules(o.Models.Limits, s.Has)
	if err != nil {
		return nil, err
	}
	var ledger Ledger = &memoryLedger{}
	limiter := &Limiter{DB: o.DB, Fixed: fixed}
	if o.DB != nil {
		if err := o.DB.Migrate(ctx, store.Migrations(), Migrations()); err != nil {
			return nil, err
		}
		ledger = dbLedger{DB: o.DB, Lease: max(lease, port.Timeout+lease/3)}
	} else {
		limiter.DB = mem.Open("memory://llm-"+rand.Text(), Schema)
	}
	budget := cmp.Or(o.Models.BudgetUSD, defaultCap)
	s.Use(kset.Guard{}, port.Telemetry{}, port.Limits{Limiter: limiter}, port.Backoff{Base: time.Second, Max: 5},
		port.Budget{Ledger: &softLedger{Ledger: ledger}, DefaultCap: budget})
	prices := adapter.ClaudePrices.With(o.Models.Prices)
	s.PriceWith(func(model string, u *gatewayv1.Usage) {
		prices.Cost(adapter.ClaudeAliases.Lookup(model), u, false)
	})
	return &Domain{Gateway: s, Ledger: ledger, Limiter: limiter,
		Handler: &Handler{Gateway: s, Ledger: ledger, Limiter: limiter, Cap: budget}}, nil
}

// defaultCap is what a run may spend in dollars when nothing else is said.
const defaultCap = 10

// register adds the offline embedder, which is always there, every provider of the config and those of the host.
func register(ctx context.Context, s *port.Gateway, o Options) error {
	s.Register(hash.New(0))
	for _, c := range o.Models.Providers {
		p, err := provider(ctx, c, o)
		if err != nil {
			return fmt.Errorf("model provider %s: %w", cmp.Or(c.Name, c.Kind), err)
		}
		s.Register(p)
	}
	for _, p := range o.Own {
		if name := p.Info().GetName(); s.Has(name) {
			return fmt.Errorf("two model providers are called %q, give one another name", name)
		}
		s.Register(p)
	}
	return nil
}

// provider makes one provider.
func provider(ctx context.Context, c config.Provider, o Options) (port.Provider, error) {
	claude := adapter.ClaudePrices.With(o.Models.Prices)
	switch c.Kind {
	case config.Anthropic:
		a := anthropic.Config{BaseURL: c.URL, APIKey: c.Key, Models: c.Models, Prices: claude, Fallbacks: true}
		if c.Bearer {
			a.APIKey, a.AuthToken = "", c.Key
		}
		return anthropic.New(a), nil
	case config.OpenAI:
		return openai.New(openai.Config{Name: c.Name, BaseURL: c.URL, APIKey: c.Key, Models: c.Models,
			EmbedModel: c.EmbedModel, MaxTokensField: c.MaxTokensField, SendEffort: !c.NoEffort,
			Prices: adapter.Prices{}.With(o.Models.Prices)}), nil
	case config.HTTP:
		return httpjson.New(cmp.Or(c.Name, config.HTTP), c.URL, c.Key), nil
	case config.Plugin:
		client := o.HTTPClient
		if client == nil {
			client = rpc.HTTPClient()
		}
		return port.DialPlugin(ctx, client, c.URL, rpc.ClientOptions()...)
	}
	return nil, fmt.Errorf("unknown kind %q", c.Kind)
}

// Mount serves the domain's handler, for rpc.Server.Mount.
func (d *Domain) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return llmgatewayv1connect.NewLLMGatewayServiceHandler(d.Handler, opts...)
}

// Erase deletes the rate limits of a namespace. What was spent stays, since the bill for it does.
func (d *Domain) Erase(ctx context.Context, s scope.Scope) error {
	if d.Limiter == nil {
		return nil
	}
	return d.Limiter.Set(ctx, s, gatewayv1.Reach_REACH_NAMESPACE, nil, "")
}

// EraseTenant deletes the rate limits of a workspace.
func (d *Domain) EraseTenant(ctx context.Context, tenant string) error {
	if d.Limiter == nil {
		return nil
	}
	return d.Limiter.Set(ctx, scope.Scope{Tenant: tenant}, gatewayv1.Reach_REACH_WORKSPACE, nil, "")
}
