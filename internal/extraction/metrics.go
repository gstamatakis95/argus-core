// What a finished run reports to telemetry.

package extraction

import (
	"context"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/loose"
	kset "github.com/gstamatakis95/argus-knowledge-base/internal/kit/settings"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// factOutcomes names the statistic of a population run behind each outcome of argus.extraction.facts.
var factOutcomes = map[string]string{"committed": "committed", "flagged": "flagged", "queued": "queued",
	"superseded": "superseded", "conflicts": "conflict", "dropped_ungrounded": "dropped"}

// algorithm names the algorithm that a run of a kind uses.
func algorithm(ctx context.Context, kind string) string {
	if kind == "population" {
		return Populations.Known(kset.Algorithm(ctx, Populations.Name()).Name)
	}
	return Discoveries.Known(kset.Algorithm(ctx, Discoveries.Name()).Name)
}

// report sends a run's metrics. docs is how many documents it was given.
func report(ctx context.Context, kind string, start time.Time, docs int, stats map[string]any, runErr error) {
	outcome := "done"
	if runErr != nil {
		outcome = "failed"
	}
	tags := map[string]string{"kind": kind, "algorithm": algorithm(ctx, kind), "outcome": outcome}
	telemetry.Timed("argus.run.duration", start, tags)
	telemetry.Count("argus.runs", 1, tags)
	if runErr != nil {
		return
	}
	telemetry.Count("argus.run.documents", loose.Number(stats, "documents", float64(docs)),
		map[string]string{"kind": kind})
	if kind == "discovery" {
		telemetry.Count("argus.discovery.ops", loose.Number(stats, "ops", 0), nil)
		return
	}
	for key, out := range factOutcomes {
		if n := loose.Number(stats, key, 0); n > 0 {
			telemetry.Count("argus.extraction.facts", n, map[string]string{"outcome": out})
		}
	}
}
