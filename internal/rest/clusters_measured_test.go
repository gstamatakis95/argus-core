// What clusters report about their work.

package rest

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/internal/documents/clusters"
	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// TestClustersAreMeasured looks at clusters, pins one and adds a document, and reads what was reported.
func TestClustersAreMeasured(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.incidents()
	l.pinned(l.clusters(`{"topics":2}`).Topics[0].Patterns[0].Id, "")
	l.follows(clusters.FollowKind)
	l.report("signin", 50)
	l.follows(clusters.FollowKind)
	for step, want := range map[string]float64{"take": 21, "follow": 1, "read": 0} {
		got := mem.Total("argus.clusters.documents", map[string]string{"step": step})
		l.want(got == want, "%s: %v documents, want %v", step, got, want)
	}
	for _, step := range []string{"take", "load", "group"} {
		took := mem.Total("argus.work.duration", map[string]string{"feature": "clusters", "step": step})
		l.want(took > 0, "%s took no time", step)
	}
	held := mem.Total("argus.clusters.held", nil)
	l.want(held >= 41, "documents in memory: %v", held)
}
