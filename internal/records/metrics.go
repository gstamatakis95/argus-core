// What the domain reports about its work, besides the requests and jobs that are measured elsewhere.

package records

import "github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"

// report counts a record that was written to the graph, or taken out of it when its kind is off, and the links to other
// records in it. A link without its record leads to a thing with the name that the field has.
func report(e Entry, on bool) {
	outcome := "written"
	if !on {
		outcome = "removed"
	}
	telemetry.Count("argus.records.written", 1, map[string]string{"outcome": outcome})
	n := map[string]int{}
	for _, t := range e.Things {
		switch {
		case t.Rule.Of == "":
		case t.Entity != "" || t.Self:
			n["found"]++
		default:
			n["open"]++
		}
	}
	for outcome, links := range n {
		telemetry.Count("argus.records.links", float64(links), map[string]string{"outcome": outcome})
	}
}
