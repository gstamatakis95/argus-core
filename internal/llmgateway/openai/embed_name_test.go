// Test of the name under which an index keeps the vectors of an OpenAI-compatible server.

package openai

import (
	"testing"

	commonv1 "github.com/gstamatakis95/argus-knowledge-base/gen/go/argus/common/v1"
	"github.com/gstamatakis95/argus-knowledge-base/ports/llmgateway"
)

// TestEmbedsWith names the model of the server when the settings name none, and theirs when they do.
func TestEmbedsWith(t *testing.T) {
	s := llmgateway.New(nil)
	s.Register(New(Config{Name: "local", BaseURL: "http://127.0.0.1:1", EmbedModel: "bge-m3"}))
	for asked, want := range map[string]string{"": "bge-m3", "other": "other"} {
		p, m := s.EmbedsWith(t.Context(), &commonv1.ModelSpec{Model: asked})
		if p != "local" || m != want {
			t.Errorf("%q: %s %s", asked, p, m)
		}
	}
}
