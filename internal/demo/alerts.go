// The calls of the alerts demo, read as any other call is.

package demo

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/gstamatakis95/argus-knowledge-base/internal/alerts"
	"github.com/gstamatakis95/argus-knowledge-base/internal/extraction"
)

// callReader reads the alerts demo's calls through ingest and population, and accepts facts through review.
type callReader struct {
	d seeder
}

var _ alerts.Pipeline = callReader{}

// Read ingests one call and extracts facts from it.
func (p callReader) Read(ctx context.Context, c alerts.DemoCall) error {
	g, err := p.d.IngestIn(ctx)
	if err != nil {
		return err
	}
	turn := map[string]any{"speaker": c.Speaker, "role": c.Role, "text": c.Text}
	b, _ := json.Marshal(map[string]any{"id": c.Ref, "date": c.Date, "title": c.Title, "turns": []any{turn}})
	id, err := g.Content(ctx, string(b), "transcript_json", c.Ref, "", nil)
	if err != nil {
		return err
	}
	_, err = p.d.Extraction.Run(ctx, nil, "population", []string{id}, &extraction.RunParams{Author: "demo"})
	return err
}

// Accept tags a fact accepted on a person's word.
func (p callReader) Accept(ctx context.Context, factID, by string) error {
	r, err := p.d.ReviewIn(ctx)
	if err != nil {
		return err
	}
	_, err = r.Tag(ctx, "fact", factID, "ACCEPTED", strings.TrimSpace(by))
	return err
}
