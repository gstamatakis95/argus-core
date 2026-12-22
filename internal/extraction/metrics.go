// What a finished run reports to telemetry.

package extraction

import (
	"time"

	"github.com/gstamatakis95/argus-core/ports/telemetry"
)

// factOutcomes names the statistic of a population run behind each outcome of argus.extraction.facts.
var factOutcomes = map[string]string{"committed": "committed", "flagged": "flagged", "queued": "queued",
	"superseded": "superseded", "conflicts": "conflict", "dropped_ungrounded": "dropped"}

// report sends a run's metrics.
func report(kind string, start time.Time, stats map[string]any, runErr error) {
	outcome := "done"
	if runErr != nil {
		outcome = "failed"
	}
	telemetry.Timed("argus.run.duration", start, map[string]string{"kind": kind, "outcome": outcome})
	telemetry.Count("argus.runs", 1, map[string]string{"kind": kind, "outcome": outcome})
	if runErr != nil {
		return
	}
	telemetry.Count("argus.run.documents", fnum(stats, "documents", 0), map[string]string{"kind": kind})
	if kind == "discovery" {
		telemetry.Count("argus.discovery.ops", fnum(stats, "ops", 0), nil)
		return
	}
	for key, out := range factOutcomes {
		if n := fnum(stats, key, 0); n > 0 {
			telemetry.Count("argus.extraction.facts", n, map[string]string{"outcome": out})
		}
	}
}
