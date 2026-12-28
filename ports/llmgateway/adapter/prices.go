// Prices and the cost of a call: USD per million tokens, cache reads at a share of the input price and cache writes at
// 1.25 times it.

package adapter

import (
	"cmp"
	"maps"
	"strings"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// longPrompt is the number of prompt tokens above which a model with a Long price charges it.
const longPrompt = 100_000

// Price is what a model costs, in USD per million tokens. CacheRead is the share of the input price that a token read
// from the cache costs, a tenth when it is not set. Long is how many times as much a request with a long prompt costs,
// for models that charge more for one.
type Price struct {
	Input     float64
	Output    float64
	CacheRead float64
	Long      float64
}

// Prices maps model ids, or parts of them, to prices.
type Prices map[string]Price

// ClaudePrices are the first-party list prices (2026-12).
var ClaudePrices = Prices{
	"claude-haiku-5-5":  {Input: 0.10, Output: 0.50, Long: 5},
	"claude-sonnet-5-5": {Input: 2, Output: 10, CacheRead: 0.05},
	"claude-sonnet-5-6": {Input: 2, Output: 10, CacheRead: 0.05},
	"claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.05},
	"claude-opus-5-6":   {Input: 4, Output: 20, CacheRead: 0.05},
	"claude-fable-5-2":  {Input: 8, Output: 40, CacheRead: 0.025},
}

// With returns the prices with others on top, each as dollars per million tokens, input and output. What
// is known of a model's cache and long prompts stays.
func (p Prices) With(over map[string][2]float64) Prices {
	out := maps.Clone(p)
	if out == nil {
		out = Prices{}
	}
	for k, v := range over {
		own := out[k]
		own.Input, own.Output = v[0], v[1]
		out[k] = own
	}
	return out
}

// Of returns a model's price: the longest key the id contains. An unknown id costs the most expensive price when
// assumeMax is set, else nothing.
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
	read := float64(u.GetCacheReadTokens()) * pr.Input * cmp.Or(pr.CacheRead, 0.1)
	write := float64(u.GetCacheWriteTokens()) * pr.Input * 1.25
	u.CostUsd = (in + read + write + float64(u.GetOutputTokens())*pr.Output) / 1e6
	if pr.Long > 0 && u.GetInputTokens()+u.GetCacheReadTokens()+u.GetCacheWriteTokens() > longPrompt {
		u.CostUsd *= pr.Long
	}
}

// Models lists the ids of a price table, for a provider's description.
func (p Prices) Models() []string {
	out := make([]string, 0, len(p))
	for k := range p {
		out = append(out, k)
	}
	return out
}
