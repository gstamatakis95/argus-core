// Tests of trying again: one timer per scope, a wait that doubles, and silence after the end.

package rest

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/gstamatakis95/argus-core/internal/kit/scope"
)

// TestRetries fails three times and counts the tries.
func TestRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var r retries
		var waits []time.Duration
		begin := time.Now()
		var try func(next time.Duration)
		try = func(next time.Duration) {
			waits = append(waits, time.Since(begin))
			if len(waits) < 3 {
				r.later(scope.Default, next, try)
			}
		}
		r.later(scope.Default, firstRetry, try)
		r.later(scope.Default, time.Second, func(time.Duration) { t.Error("a second timer for the same scope") })
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(waits) != 3 || waits[0] != firstRetry || waits[1] != 3*firstRetry || waits[2] != 7*firstRetry {
			t.Errorf("tried after %v", waits)
		}
		r.later(scope.Default, time.Minute, func(time.Duration) { t.Error("ran after the end") })
		r.stop()
		r.later(scope.Default, time.Minute, func(time.Duration) { t.Error("started after the end") })
		time.Sleep(time.Hour)
	})
}
