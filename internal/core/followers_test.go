// Tests of the followers: one at a time, a wait that doubles after each failure, and silence after the end.

package core

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/scope"
)

// TestFollowersTryAgain fails twice and then works.
func TestFollowersTryAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var at []time.Duration
		begin := time.Now()
		f := newFollowers("test", "a test", func(context.Context, scope.Scope) error {
			if at = append(at, time.Since(begin)); len(at) < 3 {
				return errors.New("the queue is away")
			}
			return nil
		})
		f.follow(scope.Default)
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(at) != 3 || at[0] != 0 || at[1] != firstRetry || at[2] != 3*firstRetry {
			t.Errorf("tried after %v", at)
		}
		f.stop()
		f.follow(scope.Default)
		synctest.Wait()
		if len(at) != 3 || len(f.of) != 0 {
			t.Errorf("worked after the end: %v", at)
		}
	})
}

// TestFollowersOneAtATime is told three times during one look, and looks once more.
func TestFollowersOneAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n, busy := 0, false
		f := newFollowers("test", "a test", func(context.Context, scope.Scope) error {
			if busy {
				t.Error("two at a time")
			}
			busy = true
			time.Sleep(time.Second)
			n, busy = n+1, false
			return nil
		})
		for range 3 {
			f.follow(scope.Default)
			time.Sleep(100 * time.Millisecond)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if f.stop(); n != 2 {
			t.Errorf("looked %d times", n)
		}
	})
}

// TestFollowersRest is told all the time, and looks at once and then after each rest. The end does not wait for one.
func TestFollowersRest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var at []time.Duration
		begin := time.Now()
		f := newFollowers("test", "a test", func(context.Context, scope.Scope) error {
			at = append(at, time.Since(begin))
			time.Sleep(time.Millisecond)
			return nil
		})
		f.rest = time.Minute
		for range 100 {
			f.follow(scope.Default)
			time.Sleep(time.Second)
		}
		synctest.Wait()
		if len(at) != 2 || at[0] != 0 || at[1] != time.Minute+time.Millisecond {
			t.Errorf("looked after %v", at)
		}
		end := time.Now()
		if f.stop(); time.Since(end) > time.Second {
			t.Errorf("the end came after %v", time.Since(end))
		}
	})
}
