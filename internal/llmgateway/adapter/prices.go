// Prices and the cost of a call, as the Python backend computes them: USD per million tokens, cache reads at a
// tenth of the input price and cache writes at 1.25 times it.

package adapter

import (
	"encoding/json"
	"maps"
	"strings"

	gatewayv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llmgateway/v1"
	"github.com/gstamatakis95/argus-core/internal/kit/config"
)

// Price is what a model costs, in USD per million tokens.
type Price struct {
	Input  float64
	Output float64
}

// Prices maps model ids, or parts of them, to prices.
type Prices map[string]Price

// ClaudePrices are the first-party list prices the Python backend uses (2026-11).
var ClaudePrices = Prices{
	"claude-haiku-5-5":  {0.10, 0.50},
	"claude-sonnet-5-5": {2.0, 10.0},
	"claude-opus-5-5":   {4.0, 20.0},
	"claude-fable-5-2":  {8.0, 40.0},
}

// PricesFromEnv returns base with ARGUS_PRICES on top: JSON {"model": [input, output]}.
func PricesFromEnv(base Prices) Prices {
	out := maps.Clone(base)
	if out == nil {
		out = Prices{}
	}
	var over map[string][2]float64
	if err := json.Unmarshal([]byte(config.Get("PRICES", "")), &over); err == nil {
		for k, v := range over {
			out[k] = Price{v[0], v[1]}
		}
	}
	return out
}

// Of returns a model's price: the longest key the id contains. An unknown id costs the most expensive price when
// assumeMax is set (the Python rule for Claude), else nothing.
func (p Prices) Of(model string, assumeMax bool) Price {
	best, found := "", false
	for k := range p {
		if strings.Contains(model, k) && len(k) > len(best) {
			best, found = k, true
		}
	}
	if found {
		return p[best]
	}
	if !assumeMax {
		return Price{}
	}
	var top Price
	for _, v := range p {
		if v.Input+v.Output > top.Input+top.Output {
			top = v
		}
	}
	return top
}

// Cost fills a usage's cost from its token counts.
func (p Prices) Cost(model string, u *gatewayv1.Usage, assumeMax bool) {
	if u == nil {
		return
	}
	pr := p.Of(model, assumeMax)
	in := float64(u.GetInputTokens()) * pr.Input
	read := float64(u.GetCacheReadTokens()) * pr.Input * 0.1
	write := float64(u.GetCacheWriteTokens()) * pr.Input * 1.25
	u.CostUsd = (in + read + write + float64(u.GetOutputTokens())*pr.Output) / 1e6
}

// Models lists the ids of a price table, for a provider's description.
func (p Prices) Models() []string {
	out := make([]string, 0, len(p))
	for k := range p {
		out = append(out, k)
	}
	return out
}
