// Independent parts of an evaluation run at the same time: each works in a namespace of its own, and most of its time
// is spent waiting for the store.

package pipeline

import "golang.org/x/sync/errgroup"

// Parallel runs functions that do not depend on each other and returns the first error.
func Parallel(fns ...func() error) error {
	var g errgroup.Group
	for _, f := range fns {
		g.Go(f)
	}
	return g.Wait()
}
