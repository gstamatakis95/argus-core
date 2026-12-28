// Tests of the relay's lag: it is the time a change has waited, so it grows while the index cannot be written.

package search_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/expr"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/index"
	"github.com/gstamatakis95/argus-knowledge-base/internal/kit/store"
	"github.com/gstamatakis95/argus-knowledge-base/internal/knowledge"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search"
	"github.com/gstamatakis95/argus-knowledge-base/internal/search/searchtest"
	port "github.com/gstamatakis95/argus-knowledge-base/ports/search"
)

// flaky is an index that refuses writes while down is set.
type flaky struct {
	*index.Local
	down atomic.Bool
}

// Put fails while the index is down.
func (f *flaky) Put(ctx context.Context, s port.Scope, kind string, docs []port.Doc) error {
	if f.down.Load() {
		return errors.New("the index is down")
	}
	return f.Local.Put(ctx, s, kind, docs)
}

// Replace fails while the index is down.
func (f *flaky) Replace(ctx context.Context, s port.Scope, kind string, docs []port.Doc) error {
	if f.down.Load() {
		return errors.New("the index is down")
	}
	return f.Local.Replace(ctx, s, kind, docs)
}

// lagOf runs the relay once, checks whether it failed and returns the lag it reports.
func lagOf(t *testing.T, env *searchtest.Env, svc *search.Service, fails bool) float64 {
	t.Helper()
	_, lag, err := svc.RelayOnce(env.Ctx)
	if (err != nil) != fails {
		t.Fatalf("relay: %v", err)
	}
	return lag
}

// TestLagGrowsWhileTheIndexIsDown takes the index away before the first build and again after it.
func TestLagGrowsWhileTheIndexIsDown(t *testing.T) {
	env := searchtest.Load(t)
	ix := &flaky{Local: index.NewLocal()}
	svc := search.New(search.Options{Knowledge: env.K, Registry: search.StaticRegistry{S: env.Schema},
		Docs: env.Library, Index: ix})
	const wait = 30 * time.Millisecond
	for _, built := range []bool{false, true} {
		ix.down.Store(true)
		if built {
			if _, err := env.K.Store().Update(env.Ctx, knowledge.Entities, expr.Ge("id", ""), "",
				store.Row{"name": "Zenith Industrial"}); err != nil {
				t.Fatal(err)
			}
		}
		lagOf(t, env, svc, true)
		time.Sleep(wait)
		if lag := lagOf(t, env, svc, true); lag < wait.Seconds() || lag > 30 {
			t.Errorf("built %v: %v s behind after %v", built, lag, wait)
		}
		ix.down.Store(false)
		if lag := lagOf(t, env, svc, false); lag != 0 {
			t.Errorf("built %v: %v s behind once the index is back", built, lag)
		}
	}
}
