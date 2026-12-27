// Independent parts of an evaluation run at the same time: each works in a namespace of its own, and most of its time
// is spent waiting for the store.

package pipeline

import (
	"errors"
	"sync"
)

// Parallel runs functions that do not depend on each other and returns their errors.
func Parallel(fns ...func() error) error {
	return ParallelUpTo(len(fns), fns...)
}

// ParallelUpTo is Parallel with at most n functions at the same time.
func ParallelUpTo(n int, fns ...func() error) error {
	errs, room := make([]error, len(fns)), make(chan struct{}, n)
	var wg sync.WaitGroup
	for i, f := range fns {
		room <- struct{}{}
		wg.Go(func() {
			errs[i] = f()
			<-room
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
