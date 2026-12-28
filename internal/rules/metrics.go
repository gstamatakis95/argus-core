// What automations report to telemetry.

package rules

import (
	"strings"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/ports/telemetry"
)

// ownActions are the actions that come with Argus. The tool of a connected server has a name somebody else chose, with
// an address in it, so all of those are reported as one.
var ownActions = map[string]bool{"log": true, "graph-facts": true, "graph-incoming": true, "ask-model": true,
	"investigate": true, "webhook": true, "slack-post": true}

// actionName is the name of an action for a metric.
func actionName(tool string) string {
	if name, _, ok := strings.Cut(tool, ":"); ok && ownActions[name] {
		return name
	}
	return "connected-tool"
}

// acted reports a call that a run made.
func acted(tool string, start time.Time, err error) {
	tags := map[string]string{"action": actionName(tool), "outcome": "ok"}
	if err != nil {
		tags["outcome"] = "failed"
	}
	telemetry.Count("argus.rules.actions", 1, tags)
	telemetry.Timed("argus.rules.action.latency", start, tags)
}

// came reports runs that came to a state. One that goes on by itself has no outcome yet.
func came(state string, runs int) {
	if runs == 0 || state == "" || state == RunWaiting {
		return
	}
	telemetry.Count("argus.rules.runs", float64(runs), map[string]string{"outcome": state})
}
