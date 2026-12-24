// Building the domain from its config: which providers are registered, the routes, the hooks and the ledger.

package llmgateway

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1/llmgatewayv1connect"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/internal/kit/db"
	"github.com/gstamatakis95/argus-core/internal/kit/rpc"
	kset "github.com/gstamatakis95/argus-core/internal/kit/settings"
	"github.com/gstamatakis95/argus-core/internal/kit/store"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/adapter"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/anthropic"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/bedrock"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/hash"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/httpjson"
	"github.com/gstamatakis95/argus-core/internal/llmgateway/openai"
	port "github.com/gstamatakis95/argus-core/ports/llmgateway"
)

// Options are what the domain is built with.
type Options struct {
	Models     config.Models
	DB         db.DB
	HTTPClient connect.HTTPClient
}

// Domain is the built domain.
type Domain struct {
	Gateway *port.Gateway
	Ledger  Ledger
	Handler *Handler
}

// Build registers the providers of the config, its routes and the hooks (telemetry, retries with backoff, the budget
// cap), after the settings guard that refuses steps a namespace or request turns off. With a database the ledger is in
// Postgres, else in memory.
func Build(ctx context.Context, o Options) (*Domain, error) {
	s := port.New(o.Models.Routes)
	if err := register(ctx, s, o); err != nil {
		return nil, err
	}
	var ledger Ledger = &memoryLedger{}
	if o.DB != nil {
		if err := o.DB.Migrate(ctx, store.Migrations(), Migrations()); err != nil {
			return nil, err
		}
		ledger = dbLedger{DB: o.DB, Lease: max(lease, adapter.Timeout+lease/3)}
	}
	budget := cmp.Or(o.Models.BudgetUSD, defaultCap)
	s.Use(kset.Guard{}, port.Telemetry{}, port.Backoff{Base: time.Second, Max: 4},
		port.Budget{Ledger: &softLedger{Ledger: ledger}, DefaultCap: budget})
	prices := adapter.ClaudePrices.With(o.Models.Prices)
	s.PriceWith(func(model string, u *gatewayv1.Usage) {
		prices.Cost(adapter.ClaudeAliases.Lookup(model), u, false)
	})
	return &Domain{Gateway: s, Ledger: ledger, Handler: &Handler{Gateway: s, Ledger: ledger, Cap: budget}}, nil
}

// defaultCap is what a run may spend in dollars when nothing else is said.
const defaultCap = 10

// register adds the offline embedder, which is always there, and every provider of the config.
func register(ctx context.Context, s *port.Gateway, o Options) error {
	s.Register(hash.New(0))
	for _, c := range o.Models.Providers {
		p, err := provider(ctx, c, o)
		if err != nil {
			return fmt.Errorf("model provider %s: %w", cmp.Or(c.Name, c.Kind), err)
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
	case config.Bedrock:
		return bedrock.New(ctx, bedrock.Config{Region: c.Region, Endpoint: c.URL, Models: c.Models,
			ModelPrefix: c.ModelPrefix, EmbedModel: c.EmbedModel, EmbedDim: c.EmbedDim, Prices: claude})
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
