// Tests of the shared adapter helpers: model maps and aliases, prices and their override, and the event reader.

package adapter

import (
	"strings"
	"testing"
)

// TestModelMap reads the setting form and looks up ids, aliases and the catch-all.
func TestModelMap(t *testing.T) {
	m := ClaudeAliases.With(ParseModelMap(" fast = small ; *=big;bad"))
	if m.Lookup("fast") != "small" || m.Lookup("strong") != "claude-opus-5-5" || m.Lookup("other") != "big" {
		t.Fatalf("%v", m)
	}
}

// TestEmbedModel never picks a chat model: neither the one asked for, nor the one the map or its catch-all names for
// it.
func TestEmbedModel(t *testing.T) {
	m := ParseModelMap("claude-haiku-5-5=chat;*=chat;y=mapped")
	for asked, want := range map[string]string{"": "e", "claude-haiku-5-5": "e", "fast": "e", "x": "x", "y": "mapped"} {
		if got := EmbedModel(asked, "e", m); got != want {
			t.Errorf("%q embeds with %q, want %q", asked, got, want)
		}
	}
	if got := EmbedModel("", "e", ModelMap{"e": "deployed"}); got != "deployed" {
		t.Errorf("the default is mapped to %q", got)
	}
}

// TestPrices matches the longest key, assumes the top price for unknown Claude ids, and reads ARGUS_PRICES.
func TestPrices(t *testing.T) {
	p := Prices{"claude-opus-5": {5, 25}, "claude-opus-5-5": {4, 20}}
	if p.Of("anthropic.claude-opus-5-5", false).Input != 4 || p.Of("nope", false).Input != 0 ||
		p.Of("nope", true).Input != 5 {
		t.Fatal("price lookup")
	}
	t.Setenv("ARGUS_PRICES", `{"local-model": [1, 2]}`)
	got := PricesFromEnv(ClaudePrices)
	if got["local-model"].Output != 2 || got["claude-haiku-5-5"].Input != 0.10 || len(ClaudePrices) != 4 {
		t.Fatalf("%v", got)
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
