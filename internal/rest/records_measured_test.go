// What records report about their work.

package rest

import (
	"testing"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// TestRecordsAreMeasured loads tickets before their customers, so that their links are open at first.
func TestRecordsAreMeasured(t *testing.T) {
	mem := &telemetry.Memory{}
	telemetry.Use(mem)
	defer telemetry.Use(telemetry.Null{})
	d, srv := serve(t)
	l := client{t: t, d: d, srv: srv}
	l.drop("tickets.jsonl", tickets(12)...)
	links := func(outcome string) float64 {
		return mem.Total("argus.records.links", map[string]string{"outcome": outcome})
	}
	before := links("found")
	l.drop("customers.jsonl", customers(6)...)
	l.want(links("found") >= before+12, "%v links were found, %v before the customers", links("found"), before)
	written := mem.Total("argus.records.written", map[string]string{"outcome": "written"})
	l.want(written >= 18, "%v records were written", written)
	k := l.kindCalled("Ticket")
	k.Active = false
	l.setKind(k)
	l.follow()
	removed := mem.Total("argus.records.written", map[string]string{"outcome": "removed"})
	l.want(removed == 12, "%v records were taken out", removed)
}
