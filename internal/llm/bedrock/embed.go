// Embeddings on Bedrock through InvokeModel: Titan Text Embeddings v2 takes one text per call, Cohere Embed takes
// a batch and a purpose.

package bedrock

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"

	llmv1 "github.com/gstamatakis95/argus-core/gen/go/argus/llm/v1"
	"github.com/gstamatakis95/argus-core/internal/llm/adapter"
)

// Embed turns texts into vectors.
func (p *Provider) Embed(ctx context.Context, req *llmv1.EmbedRequest) (*llmv1.EmbedResponse, error) {
	model := adapter.EmbedModel(p.cfg.Models.Lookup(req.GetModel().GetModel()), p.cfg.EmbedModel)
	out := &llmv1.EmbedResponse{Model: model, Provider: Name, Usage: &llmv1.Usage{}}
	var err error
	if strings.Contains(model, "cohere.") {
		out.Vectors, err = p.cohere(ctx, model, req)
	} else {
		out.Vectors, out.Usage.InputTokens, err = p.titan(ctx, model, req.GetTexts())
	}
	if err != nil {
		return nil, err
	}
	p.cfg.Prices.Cost(model, out.Usage, false)
	return out, nil
}

// invoke calls a model with a JSON body and decodes its JSON answer.
func (p *Provider) invoke(ctx context.Context, model string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	resp, err := p.client.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{ModelId: aws.String(model), Body: body,
		ContentType: aws.String("application/json"), Accept: aws.String("application/json")})
	if err != nil {
		return classify(err)
	}
	return json.Unmarshal(resp.Body, out)
}

// titan embeds one text per call.
func (p *Provider) titan(ctx context.Context, model string, texts []string) ([]*llmv1.Vector, int32, error) {
	vecs := make([]*llmv1.Vector, 0, len(texts))
	var tokens int32
	for _, t := range texts {
		var out struct {
			Embedding           []float32 `json:"embedding"`
			InputTextTokenCount int32     `json:"inputTextTokenCount"`
		}
		in := map[string]any{"inputText": t, "dimensions": p.cfg.EmbedDim, "normalize": true}
		if p.cfg.EmbedDim <= 0 {
			delete(in, "dimensions")
		}
		if err := p.invoke(ctx, model, in, &out); err != nil {
			return nil, 0, err
		}
		vecs = append(vecs, &llmv1.Vector{Values: out.Embedding})
		tokens += out.InputTextTokenCount
	}
	return vecs, tokens, nil
}

// cohere embeds a batch, as a search query or as documents.
func (p *Provider) cohere(ctx context.Context, model string, req *llmv1.EmbedRequest) ([]*llmv1.Vector, error) {
	kind := "search_document"
	if req.GetPurpose() == "query" {
		kind = "search_query"
	}
	var out struct {
		Embeddings [][]float32 `json:"embeddings"`
	}
	in := map[string]any{"texts": req.GetTexts(), "input_type": kind, "truncate": "END"}
	if err := p.invoke(ctx, model, in, &out); err != nil {
		return nil, err
	}
	if len(out.Embeddings) != len(req.GetTexts()) {
		return nil, fmt.Errorf("bedrock: %d vectors for %d texts", len(out.Embeddings), len(req.GetTexts()))
	}
	vecs := make([]*llmv1.Vector, len(out.Embeddings))
	for i, e := range out.Embeddings {
		vecs[i] = &llmv1.Vector{Values: e}
	}
	return vecs, nil
}
