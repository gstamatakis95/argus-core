// Tests of the durations.

package flow

import (
	"encoding/json"
	"testing"
	"time"
)

// TestLongWaits: a wait of up to 100 years ends when it should, and a longer one is refused. It would overflow and end
// at once, or end in a year that cannot be written down.
func TestLongWaits(t *testing.T) {
	now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	for _, v := range []any{"PT2562048H", "PT4000000000H", "P9000Y", "P1201M", "P99999999999999999999D", "P99Y400D",
		map[string]any{"hours": 2562048}, map[string]any{"days": 40000}, map[string]any{"milliseconds": 1e300},
		map[string]any{"days": 36525, "seconds": 1}} {
		if d, err := spanOf(v); err == nil {
			t.Errorf("%v from now ends at %s", v, d.after(now))
		}
	}
	for want, vs := range map[string][]any{
		`"2126-12-27T00:00:00Z"`:     {"P100Y", "P1200M"},
		`"2126-12-28T00:00:00Z"`:     {"P36525D", "PT876600H", map[string]any{"hours": 876600}},
		`"2026-12-28T01:00:00.007Z"`: {"P1DT1H0.007S", map[string]any{"days": 1, "hours": 1, "milliseconds": 7}},
	} {
		for _, v := range vs {
			d, err := spanOf(v)
			if err != nil {
				t.Fatal(v, err)
			}
			if got, err := json.Marshal(d.after(now)); string(got) != want {
				t.Errorf("%v ends at %s, %v, want %s", v, got, err, want)
			}
		}
	}
}
