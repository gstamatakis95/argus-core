// Building the domain from settings: which providers are registered, the routes, the hooks and the ledger.

package llmgateway

import (
	"context"
	"fmt"
	"net/http"
	"strings"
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

// Options are what the domain is built with besides the settings.
type Options struct {
	DB         db.DB
	HTTPClient connect.HTTPClient
}

// Domain is the built domain.
type Domain struct {
	Gateway *port.Gateway
	Ledger  Ledger
	Handler *Handler
}

// Build registers the configured providers, the routes of ARGUS_LLM_ROUTES and the hooks (telemetry, retries
// with backoff, the budget cap of ARGUS_BUDGET_USD), after the settings guard that refuses steps a namespace or
// request turns off. With a database the ledger is in Postgres, else in memory.
func Build(ctx context.Context, o Options) (*Domain, error) {
	s := port.New(port.RoutesFromEnv())
	if err := Register(ctx, s, o.HTTPClient); err != nil {
		return nil, err
	}
	var ledger Ledger = &MemoryLedger{}
	if o.DB != nil {
		if err := o.DB.Migrate(ctx, store.Migrations(), Migrations()); err != nil {
			return nil, err
		}
		ledger = DBLedger{DB: o.DB, Lease: max(lease, adapter.Timeout()+lease/3)}
	}
	budget := config.Float("BUDGET_USD", 10)
	s.Use(kset.Guard{}, port.Telemetry{},
		port.Backoff{Base: config.Duration("LLM_RETRY_BASE", time.Second), Max: config.Int("LLM_RETRIES", 4)},
		port.Budget{Ledger: &softLedger{Ledger: ledger}, DefaultCap: budget})
	prices := adapter.PricesFromEnv(adapter.ClaudePrices)
	s.PriceWith(func(model string, u *gatewayv1.Usage) {
		prices.Cost(adapter.ClaudeAliases.Lookup(model), u, false)
	})
	return &Domain{Gateway: s, Ledger: ledger, Handler: &Handler{Gateway: s, Ledger: ledger, Cap: budget}}, nil
}

// Register adds every provider the settings configure: hash always, anthropic, openai, bedrock and the generic
// HTTP provider when their settings are present, and each plug-in of ARGUS_LLM_PLUGINS.
func Register(ctx context.Context, s *port.Gateway, hc connect.HTTPClient) error {
	s.Register(hash.FromEnv())
	if c := anthropic.ConfigFromEnv(); c.Configured() {
		s.Register(anthropic.New(c))
	}
	if c := openai.ConfigFromEnv(); c.Configured() {
		s.Register(openai.New(c))
	}
	if c := bedrock.ConfigFromEnv(); c.Configured() {
		p, err := bedrock.New(ctx, c)
		if err != nil {
			return fmt.Errorf("bedrock: %w", err)
		}
		s.Register(p)
	}
	if p := httpjson.FromEnv(); p != nil {
		s.Register(p)
	}
	if hc == nil {
		hc = rpc.HTTPClient()
	}
	for _, u := range strings.Split(config.Get("LLM_PLUGINS", ""), ",") {
		if u = strings.TrimSpace(u); u == "" {
			continue
		}
		p, err := port.DialPlugin(ctx, hc, u, rpc.ClientOptions()...)
		if err != nil {
			return fmt.Errorf("plug-in %s: %w", u, err)
		}
		s.Register(p)
	}
	return nil
}

// Mount serves the domain's handler, for rpc.Server.Mount.
func (d *Domain) Mount(opts ...connect.HandlerOption) (string, http.Handler) {
	return llmgatewayv1connect.NewLLMGatewayServiceHandler(d.Handler, opts...)
}
