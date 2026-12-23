// The reranker behind an address: a cross-encoder you host or a reranking API. It speaks the /rerank call that Cohere
// introduced and that vLLM and several gateways answer too, so no text leaves for anywhere but the address you set.

package rerank

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/config"
	"github.com/gstamatakis95/argus-core/ports/llmgateway"
	port "github.com/gstamatakis95/argus-core/ports/rerank"
)

// Service passes the first Top candidates to the reranker that is plugged in.
type Service struct {
	Top int `json:"top"`
	to  port.Reranker
}

// Check refuses a list too short to order or too long to send.
func (s Service) Check() error { return topRange(s.Top) }

// Info is what the reranker behind it says of itself.
func (s Service) Info() port.Info { return s.to.Info() }

// Rerank asks the reranker behind it.
func (s Service) Rerank(ctx context.Context, r port.Request) ([]port.Score, error) {
	r.Candidates = r.Candidates[:min(s.Top, len(r.Candidates))]
	return s.to.Rerank(ctx, r)
}

// HTTP is a reranking service at an address.
type HTTP struct {
	model string
	http  llmgateway.HTTP
}

// NewHTTP makes a client for a base URL, to which /rerank is added, with an optional model name and bearer token.
func NewHTTP(url, model, token string) *HTTP {
	return &HTTP{model: model, http: llmgateway.HTTP{BaseURL: strings.TrimRight(url, "/"),
		Client: &http.Client{Timeout: 10 * time.Second},
		Headers: func(context.Context) (map[string]string, error) {
			if token == "" {
				return nil, nil
			}
			return map[string]string{"Authorization": "Bearer " + token}, nil
		}}}
}

// FromEnv is the service of ARGUS_RERANK_URL, ARGUS_RERANK_MODEL and ARGUS_RERANK_TOKEN, nil when no URL is set.
func FromEnv() port.Reranker {
	url := config.Get("RERANK_URL", "")
	if url == "" {
		return nil
	}
	return NewHTTP(url, config.Get("RERANK_MODEL", ""), config.Get("RERANK_TOKEN", ""))
}

// Info names it.
func (*HTTP) Info() port.Info { return port.Info{Name: "service"} }

// question is the body of the call.
type question struct {
	Model     string   `json:"model,omitempty"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
}

// answer is what comes back: the position of a document in the question and how relevant it is.
type answer struct {
	Results []struct {
		Index     int     `json:"index"`
		Relevance float64 `json:"relevance_score"`
	} `json:"results"`
}

// Rerank makes one call.
func (h *HTTP) Rerank(ctx context.Context, r port.Request) ([]port.Score, error) {
	if len(r.Candidates) < 2 {
		return nil, nil
	}
	q := question{Model: h.model, Query: r.Query}
	for _, c := range r.Candidates {
		q.Documents = append(q.Documents, head(strings.TrimSpace(c.Title+"\n"+c.Text)))
	}
	var a answer
	if err := h.http.PostJSON(ctx, "/rerank", q, &a); err != nil {
		return nil, fmt.Errorf("reranking service: %w", err)
	}
	out := make([]port.Score, 0, len(a.Results))
	for _, x := range a.Results {
		if x.Index < 0 || x.Index >= len(r.Candidates) {
			return nil, fmt.Errorf("reranking service: there is no document %d", x.Index)
		}
		out = append(out, port.Score{ID: r.Candidates[x.Index].ID, Relevance: x.Relevance})
	}
	return out, nil
}
