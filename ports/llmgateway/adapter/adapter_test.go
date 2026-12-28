// Tests of the shared adapter helpers: model maps and aliases, prices and their override, and the event reader.

package adapter

import (
	"math"
	"strings"
	"testing"

	gatewayv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/llmgateway/v1"
)

// TestModelMap reads the setting form and looks up ids, aliases and the catch-all.
func TestModelMap(t *testing.T) {
	m := ClaudeAliases.With(ModelMap{"fast": "small", "*": "big"})
	if m.Lookup("fast") != "small" || m.Lookup("strong") != "claude-opus-5-5" || m.Lookup("other") != "big" {
		t.Fatalf("%v", m)
	}
}

// TestEmbedModel never picks a chat model: neither the one asked for, nor the one the map or its catch-all names for
// it.
func TestEmbedModel(t *testing.T) {
	m := ModelMap{"claude-haiku-5-5": "chat", "*": "chat", "y": "mapped"}
	for asked, want := range map[string]string{"": "e", "claude-haiku-5-5": "e", "fast": "e", "x": "x", "y": "mapped"} {
		if got := EmbedModel(asked, "e", m); got != want {
			t.Errorf("%q embeds with %q, want %q", asked, got, want)
		}
	}
	if got := EmbedModel("", "e", ModelMap{"e": "deployed"}); got != "deployed" {
		t.Errorf("the default is mapped to %q", got)
	}
}

// TestPrices matches the longest key, assumes the top price for unknown Claude ids, and takes others on top.
func TestPrices(t *testing.T) {
	p := Prices{"claude-opus-5": {Input: 5, Output: 25}, "claude-opus-5-5": {Input: 4, Output: 20}}
	if p.Of("anthropic.claude-opus-5-5", false).Input != 4 || p.Of("nope", false).Input != 0 ||
		p.Of("nope", true).Input != 5 {
		t.Fatal("price lookup")
	}
	got := ClaudePrices.With(map[string][2]float64{"local-model": {1, 2}})
	if got["local-model"].Output != 2 || got["claude-haiku-5-5"].Input != 0.10 || got["claude-opus-5-6"].Input != 4 ||
		len(ClaudePrices) != 6 {
		t.Fatalf("%v", got)
	}
}

// TestACallCostsWhatItsModelCharges prices cache reads by model and long prompts at their own price.
func TestACallCostsWhatItsModelCharges(t *testing.T) {
	own := ClaudePrices.With(map[string][2]float64{"claude-opus-5-6": {40, 200}, "local": {1, 2}})
	for _, c := range []struct {
		model                string
		in, read, write, out int32
		want                 float64
	}{
		{"claude-opus-5-6", 1e5, 1e6, 1e5, 1e5, 4 + 2 + 5 + 20},
		{"claude-fable-5-2", 0, 1e6, 0, 0, 0.2},
		{"claude-haiku-5-5", 1e5, 0, 0, 1e5, 0.01 + 0.05},
		{"claude-haiku-5-5", 1e5, 1e5, 0, 1e5, 0.05 + 0.005 + 0.25},
		{"local", 0, 1e6, 0, 1e6, 0.1 + 2},
	} {
		u := &gatewayv1.Usage{InputTokens: c.in, CacheReadTokens: c.read, CacheWriteTokens: c.write,
			OutputTokens: c.out}
		if own.Cost(c.model, u, false); math.Abs(u.CostUsd-c.want) > 1e-9 {
			t.Errorf("%s costs %v, not %v", c.model, u.CostUsd, c.want)
		}
	}
}

// TestReadSSE reads named events, multi-line data and a last event without a blank line.
func TestReadSSE(t *testing.T) {
	var got []Event
	err := ReadSSE(strings.NewReader(": comment\nevent: a\ndata: 1\ndata: 2\n\n\ndata: last"), func(e Event) (
		bool, error) {
		got = append(got, e)
		return false, nil
	})
	if err != nil || len(got) != 2 || got[0].Name != "a" || got[0].Data != "1\n2" || got[1].Data != "last" {
		t.Fatalf("%v %v", got, err)
	}
}
